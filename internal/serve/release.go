package serve

// A unit that goes to another instance: this one stops it, and keeps what it had saved for the other one.
//
// It differs from a plain Stop in that nothing is let through. Stop is there to have a unit off, and logs a copy that
// fails. Here the unit runs on when its values can't be copied, and it counts as released only once the copy from after its
// end is on the disk, in retain/<unit>.released.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/reconcile"
)

var _ reconcile.Releaser = (*NautHost)(nil)

var errHalfFile = errors.New("is damaged: it isn't whole JSON")

// releasedCopy is what is in the file.
type releasedCopy struct {
	// Run is the export of the run that saved the values: a later run of the unit makes the file void.
	Run string `json:"run"`
	// First: it is from just before the stop, so it lacks what the controller saved at its end. No release goes by it.
	First bool `json:"first,omitempty"`
	// Damaged: what the run saved last was no whole JSON, and is gone with it. There are no values here, and the saved file
	// has older ones.
	Damaged bool `json:"damaged,omitempty"`
	// Clean: the controller ended by itself when it was told to, so it had the time to save.
	Clean bool      `json:"clean,omitempty"`
	At    time.Time `json:"at"` // of the values
	// Salt goes into the hash before the values: those of a few setpoints could be guessed by it.
	Salt   []byte `json:"salt"`
	Values []byte `json:"values"` // empty: the unit has none
}

// maxReleased is for MaxSaved bytes of values as JSON has them.
const maxReleased = MaxSaved/3*4 + 4<<10

func (c releasedCopy) released() reconcile.Released {
	r := reconcile.Released{Values: goahead.NoValues, At: c.At, Clean: c.Clean}
	if len(c.Values) > 0 {
		h := sha256.New()
		h.Write(c.Salt)
		h.Write(c.Values)
		r.Values = hex.EncodeToString(h.Sum(nil))
	}
	return r
}

func (h *NautHost) releasedPath(unit string) string {
	return filepath.Join(h.StateDir, "retain", unit+".released")
}

// readReleased is the copy of what run saved, nil for none: one that can't be read is made again.
func (h *NautHost) readReleased(unit, run string) *releasedCopy {
	b, err := readCapped(h.releasedPath(unit), maxReleased)
	var c releasedCopy
	if err != nil || json.Unmarshal(b, &c) != nil || c.Run != run || len(c.Salt) != saltLen {
		return nil
	}
	return &c
}

const saltLen = 32

// writeReleased makes the copy of values, which run saved.
func (h *NautHost) writeReleased(unit, run string, v savedValues, first, clean bool) (releasedCopy, error) {
	c := releasedCopy{Run: run, First: first, Clean: clean, At: v.at, Values: v.b, Salt: make([]byte, saltLen)}
	rand.Read(c.Salt)
	b, err := json.Marshal(c)
	if err != nil {
		return c, err
	}
	return c, writeSynced(h.releasedPath(unit), b)
}

// noteDamaged has no later release take the saved file for what the run in export saved last, as the run and its damaged
// file go. Not noted, the run has to stay, where releaseEnded finds it. The caller holds the unit's savedLock.
func (h *NautHost) noteDamaged(unit, export string) bool {
	if h.wasKept(unit, export) {
		return true // the file stays, and a release looks at it
	}
	b, err := json.Marshal(releasedCopy{Run: filepath.Base(export), Damaged: true, At: time.Now().UTC(), Salt: make([]byte, saltLen)})
	if err == nil {
		err = writeSynced(h.releasedPath(unit), b)
	}
	if err != nil {
		log.Printf("reef: WARNING: %s: that its saved values were damaged can't be noted (%v), so its last run is kept", unit, h.plain(err))
		h.markKept(unit, export)
	}
	return err == nil
}

type savedValues struct {
	b  []byte
	at time.Time
}

// copyOf copies what the run in root has saved, and gives it. Unlike saveRetain it gives an error for each doubt. The caller
// holds the unit's savedLock.
func (h *NautHost) copyOf(unit, root string, place savesAnswer) (savedValues, error) {
	if place == savesNot {
		return savedValues{at: time.Now().UTC()}, nil
	}
	// The run's own file first: with no copy from before, saveRetain takes a damaged one too.
	damaged := fmt.Errorf("%s %w", filepath.Join(root, retainFile), errHalfFile)
	if b, err := readRun(root, retainFile, MaxSaved); err == nil && !json.Valid(b) {
		return savedValues{}, damaged
	}
	if err := h.saveRetain(unit, root, place); errors.Is(err, errNotWhole) || errors.Is(err, errNotWholeUnread) {
		return savedValues{}, damaged
	} else if err != nil {
		return savedValues{}, err
	}
	v, err := h.savedFile(unit)
	if err != nil || v.b == nil {
		return v, err
	}
	// saveRetain lets a run without the file pass, and keeps the copy from before.
	if _, err := os.Lstat(filepath.Join(root, retainFile)); err != nil {
		return savedValues{}, fmt.Errorf("its controller's file of them can't be looked at, and there is an older copy: %w", err)
	}
	return v, nil
}

// savedFile is the unit's saved file as it is now.
func (h *NautHost) savedFile(unit string) (savedValues, error) {
	b, err := h.readSaved(unit)
	if err != nil {
		return savedValues{}, err
	}
	if b == nil { // there is no file. An empty one is damaged
		return savedValues{at: time.Now().UTC()}, nil
	}
	if !json.Valid(b) {
		return savedValues{}, fmt.Errorf("%s %w", h.retainPath(unit), errHalfFile)
	}
	fi, err := os.Lstat(h.retainPath(unit))
	if err != nil {
		return savedValues{}, err
	}
	return savedValues{b, fi.ModTime().UTC()}, nil
}

// Release implements reconcile.Releaser. Each step can be done again, by this process or the next one, and once the unit is
// released the answer stays the same until it runs again.
func (h *NautHost) Release(ctx context.Context, unit string) (reconcile.Released, error) {
	h.mu.Lock()
	root, export, place := h.roots[unit], h.exports[unit], h.places[unit]
	h.mu.Unlock()
	if h.Ending() {
		return reconcile.Released{}, contract.ErrCutOff
	}
	if root == "" {
		return h.releaseEnded(ctx, unit)
	}
	l := h.savedLock(unit)
	l.Lock()
	v, err := h.copyOf(unit, root, place)
	var first releasedCopy
	if err == nil {
		first, err = h.writeReleased(unit, filepath.Base(export), v, true, false)
	}
	l.Unlock()
	if errors.Is(err, errHalfFile) { // naut saves nothing while the values are those that it saved last
		err = fmt.Errorf("%w. Its controller writes it anew once one of the values changes, and not before", err)
	}
	if err != nil {
		return reconcile.Released{}, &reconcile.NoCopyError{Runs: true, Err: h.plain(err)}
	}
	testHookStep("first copy")
	clean := h.Sup.Halt("unit:" + unit)
	testHookStep("stopped")
	if root, export, place = h.forget(unit); root == "" { // serve ends, and its Stop was quicker
		return h.releaseEnded(ctx, unit)
	}
	l.Lock()
	defer l.Unlock()
	defer h.forgetCopies(unit)
	defer h.endRecord(unit)
	if v, err = h.copyOf(unit, root, place); err != nil {
		h.markKept(unit, export) // these values may be nowhere else
		return reconcile.Released{}, h.noLastCopy(err, first)
	}
	// From here on the saved file has them too, for another try.
	c, err := h.writeReleased(unit, filepath.Base(export), v, false, clean)
	testHookStep("last copy")
	if filepath.Dir(export) == filepath.Join(h.StateDir, "exports") { // as in Stop
		if err := os.RemoveAll(export); err != nil {
			log.Printf("reef: %s: removing the last run's export: %v", unit, h.plain(err))
		}
	}
	if err != nil {
		return reconcile.Released{}, h.noLastCopy(err, first)
	}
	return c.released(), nil
}

// releaseEnded is Release for a unit that doesn't run: it ended before, or its serve did in the middle of a release.
func (h *NautHost) releaseEnded(ctx context.Context, unit string) (reconcile.Released, error) {
	if err := h.clear(ctx, unit); err != nil { // one that is left over ends, and its values are copied
		return reconcile.Released{}, err
	}
	l := h.savedLock(unit)
	l.Lock()
	defer l.Unlock()
	run, err := h.lastRun(unit)
	if err != nil { // whose values the saved file has isn't known then
		return reconcile.Released{}, h.noLastCopy(fmt.Errorf("the record of its last run can't be read: %w", err), releasedCopy{})
	}
	c := h.readReleased(unit, run)
	switch {
	case c == nil || c.First:
	case c.Damaged:
		old := releasedCopy{}
		if v, err := h.savedFile(unit); err == nil && v.b != nil {
			old = releasedCopy{Run: run, At: v.at}
		}
		return reconcile.Released{}, h.noLastCopy(fmt.Errorf("its controller's file of them %w", errHalfFile), old)
	default:
		return c.released(), nil
	}
	if c == nil {
		c = &releasedCopy{}
	}
	var v savedValues
	dir := filepath.Join(h.StateDir, "exports", run)
	root := filepath.Join(dir, "units", unit)
	if _, gone := os.Lstat(filepath.Join(root, retainFile)); exportName(run) && (h.wasKept(unit, dir) || !errors.Is(gone, os.ErrNotExist)) {
		v, err = h.copyOf(unit, root, saves(root)) // what couldn't be copied at its end
	} else {
		v, err = h.savedFile(unit)
	}
	if err == nil {
		var done releasedCopy
		if done, err = h.writeReleased(unit, run, v, false, false); err == nil {
			return done.released(), nil
		}
	}
	return reconcile.Released{}, h.noLastCopy(err, *c)
}

// noLastCopy is the error when a unit that has ended can't be released; first is the copy from before its end, if any.
func (h *NautHost) noLastCopy(err error, first releasedCopy) error {
	e := &reconcile.NoCopyError{Err: h.plain(err)}
	if first.Run != "" {
		e.First = first.At
	}
	return e
}
