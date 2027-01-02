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
	"strings"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/reconcile"
)

var _ reconcile.Releaser = (*NautHost)(nil)

var (
	errHalfFile = errors.New("is damaged: it isn't whole JSON")
	errGone     = errors.New("is gone, and there is an older copy")
	errNoWord   = errors.New("nothing says that what its last run saved was copied. That run ended under an older Reef, or its folder was gone, or it couldn't be noted")
)

// releasedCopy is what is in the file.
type releasedCopy struct {
	// Run is the export of the run that saved the values: a later run of the unit makes the file void.
	Run string `json:"run"`
	// First: it is from just before the stop, so it lacks what the controller saved at its end. No release goes by it.
	First bool `json:"first,omitempty"`
	// Damaged: what the run saved last was no whole JSON, and is gone with it. There are no values here, and the saved file
	// has older ones.
	Damaged bool `json:"damaged,omitempty"`
	// Gone is Damaged for a run whose file wasn't there at its end, while the saved file had been copied from it before.
	Gone bool `json:"gone,omitempty"`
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

// lostLast reports whether the run in root, which has ended, has no file of saved values although there is an older copy, or
// one that can't be looked at.
func (h *NautHost) lostLast(unit, root string, place savesAnswer) bool {
	if place == savesNot {
		return false
	}
	if _, err := os.Lstat(filepath.Join(root, retainFile)); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	_, err := os.Lstat(h.retainPath(unit))
	return !errors.Is(err, os.ErrNotExist)
}

// noteDamaged keeps why the values that the run in export saved last aren't copied, for the words of a release: its file is
// damaged, or gone. What holds the release back is that the run's record doesn't say that they are (runRecord.Saved). The
// caller holds the unit's savedLock.
func (h *NautHost) noteDamaged(unit, export string, gone bool) {
	run := filepath.Base(export)
	if c := h.readReleased(unit, run); c != nil && !c.First && !c.Damaged {
		return // released already, and a power cut brought the run's folder back with less than was copied from it
	}
	b, err := json.Marshal(releasedCopy{Run: run, Damaged: true, Gone: gone, At: time.Now().UTC(), Salt: make([]byte, saltLen)})
	if err == nil {
		err = writeSynced(h.releasedPath(unit), b)
	}
	if err != nil {
		log.Printf("reef: %s: that its last saved values are damaged or gone can't be noted: %v", unit, h.plain(err))
	}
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
	if h.lostLast(unit, root, place) { // saveRetain lets that pass, and keeps the copy from before
		return savedValues{}, fmt.Errorf("%s %w", filepath.Join(root, retainFile), errGone)
	}
	if err := h.saveRetain(unit, root, place); errors.Is(err, errNotWhole) || errors.Is(err, errNotWholeUnread) {
		return savedValues{}, damaged
	} else if err != nil {
		return savedValues{}, err
	}
	v, err := h.savedFile(unit)
	if err == nil && v.b != nil && h.lostLast(unit, root, place) { // it went meanwhile
		return savedValues{}, fmt.Errorf("%s %w", filepath.Join(root, retainFile), errGone)
	}
	return v, err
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
		if lost := errors.Is(err, errHalfFile) || errors.Is(err, errGone); !lost || !h.takesPlace(unit, export) {
			h.markKept(unit, export) // these values may be nowhere else
		} else {
			h.noteDamaged(unit, export, errors.Is(err, errGone))
			h.removeExport(unit, export) // it holds nothing that can be used, and the kept run that would go for it does
		}
		return reconcile.Released{}, h.noLastCopy(err, first)
	}
	// From here on the saved file has them too, for another try.
	c, err := h.writeReleased(unit, filepath.Base(export), v, false, clean)
	testHookStep("last copy")
	if nerr := h.noteSaved(unit, export, place); err != nil && nerr != nil {
		h.markKept(unit, export) // nothing says yet that they are copied, and another try goes by this folder
	} else {
		h.removeExport(unit, export)
	}
	if err != nil {
		return reconcile.Released{}, h.noLastCopy(err, first)
	}
	return c.released(), nil
}

// removeExport removes the folder of a run that has ended, if it is one that this host made, as Stop does.
func (h *NautHost) removeExport(unit, export string) {
	if filepath.Dir(export) != filepath.Join(h.StateDir, "exports") {
		return
	}
	if err := os.RemoveAll(export); err != nil {
		log.Printf("reef: %s: removing the last run's export: %v", unit, h.plain(err))
	}
}

// releaseEnded is Release for a unit that doesn't run: it ended before, or its serve did in the middle of a release.
func (h *NautHost) releaseEnded(ctx context.Context, unit string) (reconcile.Released, error) {
	if err := h.clearRun(ctx, unit); err != nil { // one that is left over ends, and its values are copied
		return reconcile.Released{}, &notEnded{err}
	}
	l := h.savedLock(unit)
	l.Lock()
	defer l.Unlock()
	r, err := h.lastRecord(unit)
	if err != nil { // whose values the saved file has isn't known then
		return reconcile.Released{}, h.noLastCopy(fmt.Errorf("the record of its last run, units/%s.run.json or else units/%[1]s.last in the state folder, can't be read: %w", unit, err), releasedCopy{})
	}
	run := r.Export
	c := h.readReleased(unit, run)
	if c != nil && !c.First && !c.Damaged {
		return c.released(), nil
	}
	if c == nil {
		c = &releasedCopy{}
	}
	var v savedValues
	dir := filepath.Join(h.StateDir, "exports", run)
	root := filepath.Join(dir, "units", unit)
	_, gone := os.Lstat(root)
	switch {
	case r.Saved == savedNone:
		v = savedValues{at: time.Now().UTC()}
	case r.Saved == savedCopied:
		v, err = h.savedFile(unit)
	case exportName(run) && (h.wasKept(unit, dir) || !errors.Is(gone, os.ErrNotExist)):
		v, err = h.copyOf(unit, root, saves(root)) // what couldn't be copied at its end
	case c.Damaged:
		why := errHalfFile
		if c.Gone {
			why = errGone
		}
		err = fmt.Errorf("its controller's file of them %w", why)
	default:
		// A unit that never ran here and has no saved file has no values.
		if v, err = h.savedFile(unit); err == nil && (run != "" || v.b != nil) {
			err = errNoWord
		}
	}
	if err == nil {
		var done releasedCopy
		if done, err = h.writeReleased(unit, run, v, false, false); err == nil {
			return done.released(), nil
		}
	}
	var older releasedCopy
	if c.First { // the time of a note that the file was damaged is no copy's
		older = *c
	} else if errors.Is(err, errHalfFile) || errors.Is(err, errGone) || errors.Is(err, errNoWord) {
		older = h.olderCopy(unit)
	}
	return reconcile.Released{}, h.noLastCopy(err, older)
}

// olderCopy is the saved file as the copy from before the end of the last run, empty when it can't be used.
func (h *NautHost) olderCopy(unit string) releasedCopy {
	v, err := h.savedFile(unit)
	if err != nil || v.b == nil {
		return releasedCopy{}
	}
	return releasedCopy{At: v.at}
}

// notEnded: a controller of the unit may still run, as clearRun found. Its words are for a start.
type notEnded struct{ err error }

func (e *notEnded) Unwrap() error { return e.err }

func (e *notEnded) Error() string {
	return "a controller of it may still run here. " + strings.NewReplacer("the unit is NOT started: ", "", ", then restart reef serve", ". Reef tries again in about a minute, without a restart",
		"restart reef serve. If this comes back", "nothing at first: Reef tries again in about a minute. If this comes back").Replace(e.err.Error())
}

// noLastCopy is the error when a unit that has ended can't be released; first is the copy from before its end, if any.
func (h *NautHost) noLastCopy(err error, first releasedCopy) error {
	return &reconcile.NoCopyError{Err: h.plain(err), First: first.At}
}
