package serve

// A unit that main was without for a while, and that is there again: as the one that saved the values,
// or as another one of the same name, which starts from its own initial values.
//
// What a start found out is written down beside its copy, before that is made, and every later start of
// the same version goes by it. So a copy without it is of an older Cuttle, which had the unit start with
// the values: they are its own since. Every start also writes down there whether its version has a place
// to save: an instance that follows another can't read the files of a version that was cut off any more.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/joyautomation/cuttle/internal/reconcile"
)

// startNote is <n>.start beside the copies; n is that of the copy.
type startNote struct {
	Commit string `json:"commit"` // both as the copy's name has them
	From   string `json:"from"`
	Remade bool   `json:"remade"`           // the values are an earlier unit's
	Untold bool   `json:"untold,omitempty"` // that couldn't be told
	Aside  bool   `json:"aside,omitempty"`  // they are out of the way: what is saved now is this version's own
	Well   bool   `json:"well,omitempty"`   // an apply of it was OK
	Back   bool   `json:"back,omitempty"`   // it was that of a roll-back, whose result says what was set aside
	Place  string `json:"place,omitempty"`  // whether Commit has a place to save: placeYes, placeNo, "" for unknown
}

const (
	placeYes = "yes"
	placeNo  = "no"
)

// place is what a startNote says of the files in dir.
func place(dir string) string {
	switch saves(dir) {
	case savesSome:
		return placeYes
	case savesNot:
		return placeNo
	}
	return ""
}

// placeOf says whether version, a label, has a place to save: by what a start of it wrote down, else by
// its files.
func (h *NautHost) placeOf(ctx context.Context, unit, version string) savesAnswer {
	for _, c := range slices.Backward(h.copies(unit)) {
		if c.to != version {
			continue
		}
		switch h.noteOf(unit, c).Place {
		case placeYes:
			return savesSome
		case placeNo:
			return savesNot
		}
	}
	return h.savedBefore(ctx, unit, version)
}

// inDoubt: the values are an earlier unit's, or can be.
func (n startNote) inDoubt() bool { return n.Remade || n.Untold }

func (h *NautHost) notePath(unit string, n int) string {
	return filepath.Join(h.beforeDir(unit), fmt.Sprintf("%06d.start", n))
}

// noteOf is what the start that made c wrote down. One that is missing, can't be read or is of another
// start says nothing.
func (h *NautHost) noteOf(unit string, c savedCopy) startNote {
	n, _ := h.readNote(unit, c)
	return n
}

// readNote is noteOf. An error: the note is there, and what it says isn't known. A damaged one says nothing.
func (h *NautHost) readNote(unit string, c savedCopy) (n startNote, err error) {
	b, err := readRegular(h.notePath(unit, c.n))
	if errors.Is(err, os.ErrNotExist) {
		return startNote{}, nil
	}
	if err != nil || json.Unmarshal(b, &n) != nil || n.Commit != c.to || n.From != c.from {
		return startNote{}, err
	}
	return n, nil
}

func (h *NautHost) writeNote(unit string, num int, n startNote) error {
	b, err := json.Marshal(n)
	if err == nil {
		err = writeSynced(h.notePath(unit, num), b)
	}
	return err
}

// newest is the unit's newest copy, the zero one for none.
func (h *NautHost) newest(unit string) (c savedCopy) {
	if cs := h.copies(unit); len(cs) > 0 {
		c = cs[len(cs)-1]
	}
	return c
}

// remade says whether version has another unit under the name of unit than the one that by, a version of
// main, saved values of. head is main's: version is that, or what would be made of it. The card and the
// start both ask this. Each time that main was without the unit, it came back as the old one if its files
// are those from before that deletion or an earlier one of the old unit, or those that saved the
// values. So it is with version itself. An error: it can't be told.
func (h *NautHost) remade(ctx context.Context, unit, by, head, version string) (bool, error) {
	if h.Gaps == nil || h.Changes == nil || by == "" || by == label("") || by == version {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	gaps, err := h.Gaps(ctx, by, head, unit)
	if err != nil || len(gaps) == 0 {
		return false, err
	}
	was, old := []string{by}, true // the versions that had the old unit, and whether it is there
	back := func(v string) error {
		old = false
		for _, w := range was {
			differ, err := h.Changes(ctx, w, v)
			if err != nil {
				return err
			}
			if own, _ := reconcile.Touches(differ, unit); !own {
				old = true
				return nil
			}
		}
		return nil
	}
	for _, g := range gaps {
		if old {
			was = append(was, g.Before)
		}
		if g.Back == "" { // version brings it
			old = false
		} else if err := back(g.Back); err != nil {
			return false, err
		}
	}
	if !old {
		err = back(version)
	}
	return err == nil && !old, err
}

// decide finds out whether unit's first start on commit has to leave out what is saved.
func (h *NautHost) decide(unit, commit string) (remade, untold bool) {
	c := h.newest(unit)
	if b, err := readSavedFile(h.retainPath(unit)); err != nil || len(b) == 0 {
		return false, false
	}
	yes, err := h.remade(h.Ctx, unit, c.to, commit, commit)
	if err != nil {
		yes, err = h.remade(h.Ctx, unit, c.to, commit, commit) // git can be slow just once
	}
	if err != nil {
		log.Printf("cuttle: %s: whether it was deleted and made again since its values were saved can't be told, so it starts with them: %v", unit, err)
	}
	return yes, err != nil
}

// noteStarts writes down what is known of unit's start on commit, whose files are in udir, before its copy
// is made. maybe: it may have to leave out what is saved, and the caller goes by the note. The caller
// holds the savedLock.
func (h *NautHost) noteStarts(unit, commit, kind, udir string) (maybe bool) {
	c, at := h.newest(unit), place(udir)
	if c.to == label(commit) { // it has its copy
		h.noteOn(unit, func(n *startNote) { n.Place = at })
		return false
	}
	n := startNote{Commit: label(commit), From: label(c.to), Place: at}
	if at != placeNo && kind == kindStart {
		n.Remade, n.Untold = h.decide(unit, commit)
	}
	if err := h.writeNote(unit, c.n+1, n); err != nil {
		log.Printf("cuttle: WARNING: %s: what is known of its start on %s can't be written down: %v", unit, short(commit), h.plain(err))
	}
	return n.inDoubt()
}

// startsRemade says whether unit's start on commit has to leave out b, what is saved, as an earlier
// unit's. That is only so with a copy of it from before this version's first start.
func (h *NautHost) startsRemade(unit, commit string, b []byte) bool {
	c := h.newest(unit)
	if n := h.noteOf(unit, c); c.to != label(commit) || !c.values() || !n.Remade || n.Aside {
		return false
	}
	kept, err := readSavedFile(filepath.Join(h.beforeDir(unit), c.name))
	return err == nil && bytes.Equal(kept, b)
}

// SavedByEarlier says of unit, which has something saved, whether version, which is made of main at head,
// starts from its initial values all the same, and when Cuttle wrote the saved file last.
func (h *NautHost) SavedByEarlier(ctx context.Context, unit, head, version string) (remade bool, written time.Time) {
	l := h.savedLock(unit)
	l.Lock()
	by := h.newest(unit).to
	if fi, err := os.Lstat(h.retainPath(unit)); err == nil {
		written = fi.ModTime().UTC()
	}
	l.Unlock()
	remade, err := h.remade(ctx, unit, by, head, version)
	if err != nil && ctx.Err() == nil {
		log.Printf("cuttle: %s: whether it was deleted and made again since its values were saved can't be told: %v", unit, err)
	}
	return remade, written
}

// GiveBack implements reconcile.Keeper: a unit that was made again as another one failed at its first
// start, so what the earlier one had saved goes back, by the steps of a roll-back. So it does when that
// start couldn't tell whether it is another one: else a revert of the deletion would be held against the
// version that failed. After a kill that is so only for as long as in a roll-back: later, people may have
// worked with the new one.
func (h *NautHost) GiveBack(unit, commit string, k reconcile.Kept) (bool, error) {
	l := h.savedLock(unit)
	l.Lock()
	defer l.Unlock()
	c := h.newest(unit)
	if n := h.noteOf(unit, c); c.to != label(commit) || !c.values() || !n.inDoubt() || n.Well {
		return false, nil
	}
	if k.Copy != c.name && !(k.Own && c.recent(time.Now())) {
		return false, nil
	}
	if _, err := h.readCopy(unit, c.name); err != nil {
		log.Printf("cuttle: WARNING: %s: the values of the earlier unit are not put back: %v. The copy is %s", unit, err, c.name)
		return false, h.plain(err)
	}
	if err := writeSynced(filepath.Join(h.beforeDir(unit), noteFile), []byte(c.name)); err != nil {
		log.Printf("cuttle: WARNING: %s: the values of the earlier unit are not put back: %v. They are in the copy %s", unit, err, c.name)
		return false, h.plain(err)
	}
	testHookStep("noted")
	back, err := h.finishRestore(unit)
	return back, h.plain(err)
}

// pruneNotes: one stays with its copy, or for as long as no newer copy is there.
func (h *NautHost) pruneNotes(unit string) {
	cs := h.copies(unit)
	all, _ := filepath.Glob(filepath.Join(escapeGlob(h.beforeDir(unit)), "*.start"))
	for _, p := range all {
		of := func(c savedCopy) bool { return filepath.Base(p) == filepath.Base(h.notePath(unit, c.n)) }
		if filepath.Base(p) < filepath.Base(h.notePath(unit, h.newest(unit).n)) && !slices.ContainsFunc(cs, of) {
			os.Remove(p)
		}
	}
}

// noteOn changes the note of the start that made the newest copy, and makes one if there is none, or if it
// is damaged: that one says nothing, and would hide what comes now. One that just can't be read stays: it can
// be whole, and be read again later.
func (h *NautHost) noteOn(unit string, set func(*startNote)) {
	c := h.newest(unit)
	if c.n == 0 {
		return
	}
	n, err := h.readNote(unit, c)
	if err != nil {
		log.Printf("cuttle: WARNING: %s: what is known of its last start can't be read, so nothing is added to it: %v", unit, h.plain(err))
		return
	}
	was := n
	n.Commit, n.From = c.to, c.from
	if set(&n); n == was {
		return
	}
	if err := h.writeNote(unit, c.n, n); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("cuttle: %s: %v", unit, h.plain(err))
	}
}
