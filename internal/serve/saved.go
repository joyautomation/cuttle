package serve

// Copies of a unit's saved state, so that a change that fails loses nothing.
//
// A controller overwrites its saved state 2 s after its start, with what it made of it: a
// value that doesn't fit a retyped tag is gone then, and a program may have written others.
// So Start keeps a copy when another commit than the one that wrote the file is about to
// run, and a roll-back starts the old version on that copy, whole.
//
// The copies are in retain/<unit>.before/, each named
//
//	<number>-<when, in seconds since 1970>.<wrote it>.<was to run>.<kind>.json
//
// The newest one also says whose file retain/<unit>.json is now: the commit that was to run.
// Name and copy are there in one rename, so nothing can come between the two. An empty file
// says that there was no saved state, or, of kind "nocopy", that no copy could be made, or, of
// kind "notrun", that the version that was to run didn't start.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
)

var _ reconcile.Keeper = (*NautHost)(nil)

// putBackWhole is the one place that decides what a roll-back starts on: the copy from
// before the failed version's start, whole. False: the file that the failed version left,
// and people get the list of what differs.
const putBackWhole = true

// sameTry is how old the copy may be for a roll-back whose failed version started more than
// once: Cuttle was killed while it was tried, or the power failed. The old version starts on the
// copy then too, if Cuttle was back soon. Later, people may have worked with the failed version
// for hours: it starts on what that left, and people get the list. The time that the machine was
// off counts.
const sameTry = 10 * time.Minute

// keepCopies is how many copies of a version that was replaced stay.
const keepCopies = 5

// keepEmpty is how many empty copies between and after those with values stay: they name the versions
// that ran since, and a roll-back takes a version's values only if it knows them all.
const keepEmpty = 50

const (
	kindStart  = "start"  // from before a start; counted
	kindFailed = "failed" // what a version that failed left; see prune
	kindNoCopy = "nocopy" // only says who writes the file from here on
	kindNotRun = "notrun" // the same: the version named before it never ran
)

const (
	trialFile = "trial.json"
	noteFile  = "restoring" // names the copy that is being put back
	pinFile   = "pinned"    // names the first copy put back since the last apply that was OK
)

// Test hooks: a write that fails, and a crash between two steps.
var (
	testHookWrite = func(path string) error { return nil }
	testHookStep  = func(step string) {}
)

type savedCopy struct {
	name     string
	n        int
	from, to string
	kind     string
	size     int64
	at       time.Time // of the file
	made     time.Time // as the name says it, which a copied state folder keeps; zero without
}

func (h *NautHost) beforeDir(unit string) string {
	return filepath.Join(h.StateDir, "retain", unit+".before")
}

// savedLock serialises everything that touches retain/<unit>.json and its copies.
func (h *NautHost) savedLock(unit string) *sync.Mutex {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.saved == nil {
		h.saved = map[string]*sync.Mutex{}
	}
	if h.saved[unit] == nil {
		h.saved[unit] = &sync.Mutex{}
	}
	return h.saved[unit]
}

var notInLabel = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// label is commit as a copy's name holds it.
func label(commit string) string {
	if commit == "" {
		return "unknown"
	}
	return notInLabel.ReplaceAllString(commit, "_")
}

// copies are the unit's copies, oldest first.
func (h *NautHost) copies(unit string) []savedCopy {
	ents, _ := os.ReadDir(h.beforeDir(unit))
	var out []savedCopy
	for _, e := range ents {
		p := strings.Split(e.Name(), ".")
		if len(p) != 5 || p[4] != "json" || !e.Type().IsRegular() {
			continue
		}
		num, when, _ := strings.Cut(p[0], "-")
		n, err := strconv.Atoi(num)
		fi, ferr := e.Info()
		if err != nil || ferr != nil {
			continue
		}
		c := savedCopy{name: e.Name(), n: n, from: p[1], to: p[2], kind: p[3], size: fi.Size(), at: fi.ModTime()}
		if s, err := strconv.ParseInt(when, 10, 64); err == nil {
			c.made = time.Unix(s, 0)
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b savedCopy) int { return a.n - b.n })
	return out
}

// wrote is the label of the commit whose controller writes the saved file, "" for unknown.
func wrote(cs []savedCopy) string {
	if len(cs) == 0 {
		return ""
	}
	return cs[len(cs)-1].to
}

// writeSynced puts b at path in one step that a power cut can't halve.
func writeSynced(path string, b []byte) error {
	if err := testHookWrite(path); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// readSaved is the unit's saved file, empty when there is none.
func (h *NautHost) readSaved(unit string) ([]byte, error) {
	b, err := readSavedFile(h.retainPath(unit))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// nextCopy is the name of the copy after cs, of a file that from wrote.
func nextCopy(cs []savedCopy, from, to, kind string, now time.Time) string {
	n := 1
	if len(cs) > 0 {
		n = cs[len(cs)-1].n + 1
	}
	return fmt.Sprintf("%06d-%d.%s.%s.%s.json", n, now.Unix(), label(from), label(to), kind)
}

// addCopy keeps the saved file under the next number and returns the copy's name. With
// trial, a copy made a moment ago takes its place if that fails.
func (h *NautHost) addCopy(unit, to, kind string, trial bool) (string, error) {
	cs, now := h.copies(unit), time.Now()
	name := func(kind string) string { return nextCopy(cs, wrote(cs), to, kind, now) }
	dir := h.beforeDir(unit)
	b, err := h.readSaved(unit)
	if err == nil {
		err = writeSynced(filepath.Join(dir, name(kind)), b)
	}
	if err != nil && trial {
		if rerr := os.Rename(filepath.Join(dir, trialFile), filepath.Join(dir, name(kind))); rerr == nil {
			log.Printf("cuttle: %s: its saved values could not be copied after the stop (%v): the copy from just before it is used", unit, err)
			err = syncDir(dir)
		}
	}
	if err != nil {
		// Still say who writes the file from here on: this takes no room on a full disk.
		if merr := writeSynced(filepath.Join(dir, name(kindNoCopy)), nil); merr != nil {
			log.Printf("cuttle: WARNING: %s: %v", unit, merr)
		}
		return "", err
	}
	h.prune(unit)
	return name(kind), nil
}

// prune keeps the newest copy of any kind, the last keepCopies from before a start, and those
// that the pin and the note name. Empty ones don't count, and a version without a place to save makes
// no others: while such versions run, the values from before them stay, and so do the last keepEmpty
// empty ones that are newer than the oldest of those with values (see onlyTried). Of versions that failed it
// keeps the newest, and since the pin the first (see earlier) and the last keepCopies: they hold what
// people changed there.
func (h *NautHost) prune(unit string) {
	cs := h.copies(unit)
	named := []string{h.named(unit, pinFile), h.named(unit, noteFile)}
	_, first := h.firstPutBack(unit)
	starts, failed, empty := 0, 0, 0
	oldest := slices.IndexFunc(cs, savedCopy.values)
	for i, c := range slices.Backward(cs) {
		keep := i == len(cs)-1 || slices.Contains(named, c.name)
		if oldest >= 0 && i > oldest && starts < keepCopies && c.size == 0 {
			empty++
			keep = keep || empty <= keepEmpty
		}
		switch {
		case c.kind == kindFailed:
			failed++
			keep = keep || failed == 1 || first != nil && (c.n == first.n || c.n > first.n && failed <= keepCopies)
		case c.values():
			starts++
			keep = keep || starts <= keepCopies
		}
		if !keep {
			os.Remove(filepath.Join(h.beforeDir(unit), c.name))
		}
	}
	h.pruneNotes(unit)
}

// values: c is from before a start, and there was something saved.
func (c savedCopy) values() bool { return c.kind == kindStart && c.size > 0 }

// named is the copy that a note or a pin names, "" for none.
func (h *NautHost) named(unit, file string) string {
	b, err := readRegular(filepath.Join(h.beforeDir(unit), file))
	if err != nil {
		return ""
	}
	name := strings.TrimSpace(string(b))
	if !slices.ContainsFunc(h.copies(unit), func(c savedCopy) bool { return c.name == name }) {
		return ""
	}
	return name
}

// firstPutBack is the pinned copy and what the failed version left when that was put back: nil
// when nothing is pinned.
func (h *NautHost) firstPutBack(unit string) (pin, left *savedCopy) {
	name := h.named(unit, pinFile)
	for _, c := range h.copies(unit) {
		if c.name == name {
			pin = &c
		} else if pin != nil && c.kind == kindFailed {
			return pin, &c
		}
	}
	return nil, nil
}

// addEarlier adds to u what the first roll-back since the pin undid. Cuttle may have died before
// that result was saved; so not after sameTry, and only in this process's first list of the unit.
func (h *NautHost) addEarlier(unit string, u *contract.Undone) *contract.Undone {
	_, told := h.told.LoadOrStore(unit, true)
	pin, left := h.firstPutBack(unit)
	if told || pin == nil || !left.recent(time.Now()) {
		return u
	}
	before, berr := readSavedFile(filepath.Join(h.beforeDir(unit), pin.name))
	if left.size == 0 { // it was set aside, or there was nothing: what another version saved in between is it
		for _, c := range h.copies(unit) {
			if c.values() && c.n > pin.n && c.n < left.n {
				left = &c
			}
		}
	}
	after, aerr := readSavedFile(filepath.Join(h.beforeDir(unit), left.name))
	if berr != nil || aerr != nil {
		return u
	}
	return addUndone(u, undone(before, after, time.Now()))
}

// TryKeep implements reconcile.Keeper: it copies what the running unit has saved, so that a
// disk without room is noticed while the unit still runs.
func (h *NautHost) TryKeep(unit string) error {
	l := h.savedLock(unit)
	l.Lock()
	defer l.Unlock()
	h.mu.Lock()
	root, place := h.roots[unit], h.places[unit]
	h.mu.Unlock()
	var err error
	if root != "" {
		err = h.saveRetain(unit, root, place)
		h.noteCopy(unit, err)
		// naut writes whole files, so one that isn't was damaged, and the copy made before
		// is the last good one. The change goes on and the unit starts from that, as it
		// would after a stop.
		if errors.Is(err, errNotWhole) {
			err = nil
		}
	}
	var b []byte
	if err == nil {
		b, err = h.readSaved(unit)
	}
	if err == nil {
		err = writeSynced(filepath.Join(h.beforeDir(unit), trialFile), b)
	}
	if err == nil { // here, as the unit still runs: after the stop some version has to start
		_, err = h.markLate(unit)
	}
	switch {
	case err == nil:
	case errors.Is(err, errTooBig):
		then := "and the unit then starts from its initial values, as there is no copy"
		switch fi, serr := os.Lstat(h.retainPath(unit)); {
		case serr == nil:
			then = "and the unit then starts from the copy written " + fi.ModTime().Format("2006-01-02 15:04 MST")
		case !errors.Is(serr, os.ErrNotExist):
			then = "but the copy made before can't be read now, so what the unit then starts from isn't known"
		}
		return fmt.Errorf("its saved values are over %d MiB, so no copy of them can be made. Restarting Cuttle applies the change, %s. Write down what matters of what was set since, before you restart", MaxSaved>>20, then)
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT), errors.Is(err, syscall.EROFS):
		return h.plain(fmt.Errorf("%w for a copy of its saved values (%w). Make room there. A restart of Cuttle then tries this again, and the next change brings it along", reconcile.ErrNoRoom, err))
	default:
		return h.plain(fmt.Errorf("its saved values could not be copied: %w", err))
	}
	h.setTrial(unit, true)
	return nil
}

// setTrial notes whether the trial copy is of the run that ends now, and returns what it was.
func (h *NautHost) setTrial(unit string, on bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	was := h.trials[unit]
	if h.trials == nil {
		h.trials = map[string]bool{}
	}
	h.trials[unit] = on
	return was
}

// Wrote says whether commit is known to be the version that wrote the unit's saved file last.
// Cuttle's start goes by it (builder.Start.Wrote): only that version can start on the file as it is.
// A unit that was relabelled runs commit under the name of an earlier one, so that one counts too
// if nothing that the unit reads differs between them. What can't be compared is a no.
func (h *NautHost) Wrote(unit, commit string) bool {
	l := h.savedLock(unit)
	l.Lock()
	by := wrote(h.copies(unit))
	l.Unlock()
	return h.sameVersion(unit, by, commit)
}

// sameVersion: by, a copy's label, and commit are the same version of unit, as far as is known.
func (h *NautHost) sameVersion(unit, by, commit string) bool {
	switch {
	case commit == "" || by == "":
		return false
	case by == label(commit):
		return true
	case h.Changes == nil:
		return false
	}
	ctx, cancel := context.WithTimeout(h.Ctx, 10*time.Second)
	defer cancel()
	differ, err := h.Changes(ctx, by, commit)
	if err != nil {
		log.Printf("cuttle: %s: whether %s and %s are the same to it can't be read: %v", unit, short(by), short(commit), err)
		return false
	}
	own, root := reconcile.Touches(differ, unit)
	return !own && !root
}

// setAside takes away the saved file of unit, which now runs commit, a version that doesn't load it:
// from here on it is out of date, and a later version that saves again starts from its initial values.
// The values stay in the copy from before the start. Without a copy that is proven to have them the
// file stays. Every start of such a version comes here, so one that a power cut stopped is finished
// by the next.
//
// remade: the version does save, and the values are those of a unit that was deleted (see remade).
// Then the file goes only while it is still the one that was copied: it can be this version's own.
func (h *NautHost) setAside(unit, commit string, remade bool) {
	l := h.savedLock(unit)
	l.Lock()
	defer l.Unlock()
	gone := func() {
		if remade {
			h.noteOn(unit, func(n *startNote) { n.Aside = true })
		}
	}
	if remade && h.noteOf(unit, h.newest(unit)).Aside {
		return
	}
	if _, err := os.Lstat(h.retainPath(unit)); errors.Is(err, os.ErrNotExist) {
		gone() // a kill came between the two
		return
	}
	why, own := "it runs a version that doesn't use its saved values", false
	if remade {
		why = "it was deleted and made again as another unit"
	}
	err := func() error {
		b, err := readSavedFile(h.retainPath(unit))
		if err != nil {
			return err
		}
		cs := h.copies(unit)
		has := func(name string) bool {
			c, err := readSavedFile(filepath.Join(h.beforeDir(unit), name))
			return err == nil && bytes.Equal(c, b)
		}
		name, from, kind := "", wrote(cs), kindStart
		if from == label(commit) { // the start came to it already: the values are from the version before
			last := cs[len(cs)-1]
			name, from = last.name, last.from
			if last.kind == kindFailed {
				kind = kindFailed
			}
		}
		if remade && (name == "" || !has(name)) {
			own = true
			return nil
		}
		if name == "" || !has(name) {
			name = nextCopy(cs, from, commit, kind, time.Now())
			if err := writeSynced(filepath.Join(h.beforeDir(unit), name), b); err != nil {
				return err
			}
			testHookStep("aside written")
			h.prune(unit)
			if !has(name) {
				return errors.New("the copy of it is not the same")
			}
		}
		if err := syncCopy(filepath.Join(h.beforeDir(unit), name)); err != nil {
			return err
		}
		testHookStep("aside copied")
		if err := os.Remove(h.retainPath(unit)); err != nil {
			return err
		}
		return syncDir(filepath.Dir(h.retainPath(unit)))
	}()
	testHookStep("aside")
	if err != nil {
		log.Printf("cuttle: WARNING: %s: %s, and the values from before could not be set aside (%v): a later version that saves can start with these old ones", unit, why, h.plain(err))
		return
	}
	gone()
	if own {
		return
	}
	h.mu.Lock()
	if h.asides == nil {
		h.asides = map[string]int{}
	}
	h.asides[unit]++
	h.mu.Unlock()
	log.Printf("cuttle: %s: %s: the values from before are set aside, in its newest copy", unit, why)
}

// syncCopy has a copy, its folder and that one's own entry on the disk.
func syncCopy(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Sync(); err != nil {
		return err
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return err
	}
	return syncDir(filepath.Dir(filepath.Dir(path)))
}

// wayBack is what a roll-back starts on.
type wayBack struct {
	own   *savedCopy // the copy of what the version gone back to saved last itself, when it is due
	older bool       // other versions saved something since: that goes to a copy, and the list is against it
	left  []byte     // that, with older
	// Without own: what the unit had, should it now start with nothing.
	old *savedCopy
	// others: it starts with what another version saved. by is that one's label, and mine the copy that own
	// would have been, nil for none.
	others bool
	by     string
	mine   *savedCopy
}

// goBack is for a roll-back to commit; k is from the start of the version that failed, and put says that
// the copy at is put back, whole, if own is nil. commit gets what it saved last itself if every version since
// then is known, and has no place to save, or never got a result (see onlyTried). The version that
// fails now doesn't count if this try is its first start.
func (h *NautHost) goBack(ctx context.Context, unit, commit string, k reconcile.Kept, at *savedCopy, put bool) (w wayBack) {
	cs := h.copies(unit)
	if len(cs) == 0 {
		return w
	}
	file, err := h.readSaved(unit)
	_, serr := os.Lstat(h.retainPath(unit))
	none := errors.Is(serr, os.ErrNotExist)
	is := map[string]bool{}
	mine := func(by string) bool {
		if _, ok := is[by]; !ok {
			// Of an unknown one nothing else is known: it is the version that ran before Cuttle kept copies.
			is[by] = by == "" || by == label("") || h.sameVersion(unit, by, commit)
		}
		return is[by]
	}
	if at != nil && at.size > 0 && mine(at.from) && h.whole(unit, *at) {
		if none && at.name == k.Copy {
			w.own, w.old = at, at
			return w
		} else if !none {
			return w // the list is held against its own copy
		}
	}
	by := wrote(cs)
	if put {
		by = at.from
	}
	if !none && !(put && at.size == 0) && mine(by) {
		return w
	}
	last, o := -1, -1 // the newest copy with values, and the newest of commit's own
	for i, c := range slices.Backward(cs) {
		if c.values() {
			last = max(last, i)
			if c.from != label("") && mine(c.from) {
				o = i
				break
			}
		}
	}
	has := !none && !put || put && at.size > 0
	if o >= 0 {
		w.mine = &cs[o]
		why, nothing := h.onlyTried(ctx, unit, cs, o, k, mine)
		if nothing && !has {
			return wayBack{} // it ran since, and saved nothing
		}
		if why == "" && !h.whole(unit, *w.mine) {
			why = "that copy can't be read"
		}
		if why == "" {
			w.own, w.old, w.older = w.mine, w.mine, o < last || !none
			if w.older && none {
				w.left, err = readSavedFile(filepath.Join(h.beforeDir(unit), cs[last].name))
			} else if w.older {
				// Its values, or what the failed one made of them, have to get into a copy before.
				w.left = file
				trial := filepath.Join(h.beforeDir(unit), trialFile)
				if err == nil {
					err = writeSynced(trial, file)
				}
				os.Remove(trial)
			}
			if err == nil {
				return w
			}
			why = "what was saved since can't be copied: " + h.plain(err).Error()
			w.own, w.old, w.older, w.left = nil, nil, false, nil
		}
		log.Printf("cuttle: WARNING: %s: the values in the copy %s are not taken for %s: %s", unit, w.mine.name, short(commit), why)
	}
	if has {
		w.others, w.by = true, by
	} else if w.old = w.mine; w.old == nil && last >= 0 {
		w.old = &cs[last]
		log.Printf("cuttle: WARNING: %s: the values in the copy %s are not taken for %s: another version saved them", unit, w.old.name, short(commit))
	}
	return w
}

// whole: c can be read, and isn't cut off or damaged. Whether naut takes it is naut's to say.
func (h *NautHost) whole(unit string, c savedCopy) bool {
	_, err := h.readCopy(unit, c.name)
	return err == nil
}

// readCopy reads a copy that is to be put back. Its error says of it why it can't be, as a result says it:
// errDamaged, or what the disk said.
func (h *NautHost) readCopy(unit, name string) ([]byte, error) {
	b, err := readSavedFile(filepath.Join(h.beforeDir(unit), name))
	if err != nil {
		return nil, fmt.Errorf("their copy can't be read: %w", err)
	}
	if len(b) > 0 && !json.Valid(b) {
		return nil, errDamaged
	}
	return b, nil
}

// onlyTried says why the values in cs[o] can't be taken for the version that saved them, "" when they can:
// every version that ran since is known, and has no place to save, or has one and never got a result. That
// is one that Cuttle's end cut off in its first try, not longer ago than sameTry: its controller may have
// outlived Cuttle, and people may have worked with it. No result wrote a list for it (lostFile) or that it
// was well, and nothing was rolled back to it. nothing: the version of cs[o] itself ran since, and saved nothing.
func (h *NautHost) onlyTried(ctx context.Context, unit string, cs []savedCopy, o int, k reconcile.Kept, mine func(string) bool) (why string, nothing bool) {
	since, last := cs[o+1:], cs[len(cs)-1]
	if len(since) >= keepEmpty {
		return "too many versions ran since", false // older copies may be gone
	}
	ran, n := []string{cs[o].to}, cs[o].n
	for _, x := range since {
		// A number that is missing is a copy that was removed.
		if n++; x.n != n || x.from != ran[len(ran)-1] {
			return "not every version that ran since is known", false
		}
		if x.kind == kindNotRun { // the one before it goes on
			ran = ran[:len(ran)-1]
		}
		if len(ran) == 0 || ran[len(ran)-1] != x.to {
			ran = append(ran, x.to)
		}
	}
	if last.name == k.Copy || k.None && last.kind == kindNoCopy {
		ran = ran[:len(ran)-1]
	}
	look, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	seen, now := map[string]bool{}, time.Now()
	for _, v := range slices.Backward(ran) {
		if seen[v] {
			continue
		}
		seen[v] = true
		switch h.placeOf(look, unit, v) {
		case savesUnknown:
			return "whether " + short(v) + " saved values can't be read", false
		case savesNot:
			continue
		}
		if mine(v) {
			return "it ran since", true
		}
		first := true
		for _, x := range cs[o:] {
			if x.to != v {
				continue
			}
			if x.kind == kindFailed || h.noteOf(unit, x).Well {
				return short(v) + " ran since, and was well", false
			}
			if _, err := os.Lstat(h.lostPath(unit, x.n)); !errors.Is(err, os.ErrNotExist) {
				return short(v) + " ran since, and had a result", false
			}
			if first && !x.recent(now) {
				return short(v) + " ran since, and has a place to save", false
			}
			first = false
		}
	}
	return "", false
}

// bringBack undoes setAside for a roll-back to the version that saved c, whatever the copy's age. It is
// a link, which takes no room on a full disk, and nothing writes into either file.
func (h *NautHost) bringBack(unit string, c savedCopy) bool {
	l := h.savedLock(unit)
	l.Lock()
	defer l.Unlock()
	if _, err := os.Lstat(h.retainPath(unit)); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	from := filepath.Join(h.beforeDir(unit), c.name)
	err := os.Link(from, h.retainPath(unit))
	if err == nil {
		err = syncDir(filepath.Dir(h.retainPath(unit)))
	} else if b, rerr := readSavedFile(from); rerr == nil { // a disk without links
		err = writeSynced(h.retainPath(unit), b)
	}
	if err != nil {
		log.Printf("cuttle: WARNING: %s: its saved values from before the version that failed could not be brought back: %v. They are in the copy %s", unit, err, from)
	}
	return err == nil
}

// startedOnNothing is what a roll-back's result says when the unit now runs a version that saves, and
// nothing that the unit had saved was there for it although c has values: u otherwise.
func (h *NautHost) startedOnNothing(unit string, c savedCopy, u *contract.Undone) *contract.Undone {
	h.mu.Lock()
	root := h.roots[unit]
	h.mu.Unlock()
	if _, err := os.Lstat(h.retainPath(unit)); root == "" || err == nil || h.runSaves(unit) != savesSome {
		return u
	}
	// Its folder can have a file all the same: the project's own, or the values that a person ticked.
	with, err := readRun(root, retainFile, MaxSaved)
	if err != nil {
		with = nil
	}
	out := &contract.Undone{}
	if b, err := readSavedFile(filepath.Join(h.beforeDir(unit), c.name)); err != nil {
		out.Lines = []contract.UndoneLine{{Kind: contract.UndoneUnknown}}
	} else if x := undone(b, with, time.Now()); x != nil {
		out = x
	}
	out.At = c.at
	out.Lines = append([]contract.UndoneLine{{Kind: contract.UndoneInitial}}, out.Lines...)
	return out
}

// keepBefore makes the copy that belongs before unit's start on commit, if another commit
// wrote the file. need: without a copy it is an error. Every way to have a unit run another
// version has to come through here: Wrote goes by the copies' labels.
func (h *NautHost) keepBefore(unit, commit, kind string, need bool) (reconcile.Kept, error) {
	trial := h.setTrial(unit, false)
	defer os.Remove(filepath.Join(h.beforeDir(unit), trialFile))
	if by, err := h.markLate(unit); err != nil && (by != label(commit) || by == wrote(h.copies(unit))) {
		// commit may be the one that the copies name: the file isn't its own all the same, and a
		// copy would have the wrong name.
		if need {
			return reconcile.Kept{}, fmt.Errorf("the unit is not started on %s: %w: %w", short(commit), reconcile.ErrNotCopied, err)
		}
		log.Printf("cuttle: WARNING: unit %s starts on %s without a copy of its saved values, as it can't be noted that %s wrote them: %v. A value that this version can't take is lost.", unit, short(commit), short(by), err)
		h.runsUnmarked(unit, commit)
		return reconcile.Kept{None: true}, nil
	}
	if wrote(h.copies(unit)) == label(commit) {
		return reconcile.Kept{Own: true}, nil
	}
	if need {
		// Whether there is room, before anything says that commit writes the file now.
		b, err := h.readSaved(unit)
		if err == nil {
			err = writeSynced(filepath.Join(h.beforeDir(unit), trialFile), b)
		}
		if err != nil {
			return reconcile.Kept{}, fmt.Errorf("the unit is not started on %s: %w: %w", short(commit), reconcile.ErrNotCopied, err)
		}
		trial = true
	}
	name, err := h.addCopy(unit, commit, kind, trial)
	if err != nil {
		log.Printf("cuttle: WARNING: unit %s starts on %s and no copy of its saved values could be made: %v. A value that this version can't take is lost.", unit, short(commit), err)
		if wrote(h.copies(unit)) != label(commit) {
			h.runsUnmarked(unit, commit)
		}
		return reconcile.Kept{None: true}, nil
	}
	return reconcile.Kept{Copy: name}, nil
}

// unmarked is a run that writes the saved file, though the disk took neither a copy nor a mark that says so.
type unmarked struct {
	by    string // the version's label
	at    time.Time
	after string // the newest copy then: with another one this is out of date
}

// runsUnmarked remembers that commit writes unit's saved file from here on, which the copies don't say. For
// this process only: the first start of the next one makes the copy under the name that is there.
func (h *NautHost) runsUnmarked(unit, commit string) {
	u := unmarked{label(commit), time.Now(), h.newest(unit).name}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unmarked == nil {
		h.unmarked = map[string][]unmarked{}
	}
	h.unmarked[unit] = append(h.unmarked[unit], u)
}

// markLate writes the marks that the last starts on unit's saved file had no room for, in their order. Without
// them, a version that failed and is tried again would count as the one that wrote the file, and the copy from
// before its first try would be put back over what the unit saved since. by is the version that wrote the file
// last, with the error why the copies still don't say so.
func (h *NautHost) markLate(unit string) (by string, err error) {
	h.mu.Lock()
	us := h.unmarked[unit]
	delete(h.unmarked, unit)
	h.mu.Unlock()
	if len(us) == 0 || us[len(us)-1].after != h.newest(unit).name {
		return "", nil
	}
	for i, u := range us {
		cs := h.copies(unit)
		if u.by == wrote(cs) {
			continue
		}
		name := nextCopy(cs, wrote(cs), u.by, kindNoCopy, u.at)
		if err := writeSynced(filepath.Join(h.beforeDir(unit), name), nil); err != nil {
			left := slices.Clone(us[i:])
			left[len(left)-1].after = h.newest(unit).name
			h.mu.Lock()
			h.unmarked[unit] = left
			h.mu.Unlock()
			return left[len(left)-1].by, err
		}
	}
	return "", nil
}

// neverUnmarked forgets the last run if it is one of commit: it never came to be.
func (h *NautHost) neverUnmarked(unit, commit string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	us := h.unmarked[unit]
	if len(us) == 0 || us[len(us)-1].by != label(commit) {
		return false
	}
	h.unmarked[unit] = us[:len(us)-1]
	return true
}

// neverRan takes the mark back that keepBefore made for a version whose start then failed: the
// file is still that of the version before. It returns what is left of k.
func (h *NautHost) neverRan(unit, commit string, k reconcile.Kept) reconcile.Kept {
	if k.Copy == "" && !k.None || h.hasPutIn(unit, commit) {
		return k // with values put back it isn't that any more: the roll-back takes the copy
	}
	l := h.savedLock(unit)
	l.Lock()
	defer l.Unlock()
	cs := h.copies(unit)
	if k.None && h.neverUnmarked(unit, commit) || len(cs) == 0 || cs[len(cs)-1].to != label(commit) {
		return k
	}
	last := cs[len(cs)-1]
	name := fmt.Sprintf("%06d.%s.%s.%s.json", last.n+1, last.to, last.from, kindNotRun)
	if err := writeSynced(filepath.Join(h.beforeDir(unit), name), nil); err != nil {
		log.Printf("cuttle: WARNING: %s: %v", unit, err)
		return k
	}
	return reconcile.Kept{}
}

// plainErr is an error without the path of the state folder in its text.
type plainErr struct {
	text string
	err  error
}

func (e plainErr) Error() string { return e.text }
func (e plainErr) Unwrap() error { return e.err }

// plain is err as an apply result may say it, which reaches main and the git server: it names
// files as they are called in the state folder, not where that is.
func (h *NautHost) plain(err error) error {
	if err == nil || h.StateDir == "" || !strings.Contains(err.Error(), h.StateDir) {
		return err
	}
	s := strings.ReplaceAll(err.Error(), strings.TrimSuffix(h.StateDir, "/")+"/", "")
	return plainErr{strings.ReplaceAll(s, h.StateDir, "the state folder"), err}
}

// finishRestore puts back the copy that the note names, also when Cuttle died in the middle
// of it. Each step can be done twice. It reports whether a copy was put back, and why the one that is named
// was not. The saved file then counts as the failed version's, which left it.
func (h *NautHost) finishRestore(unit string) (bool, error) {
	note := filepath.Join(h.beforeDir(unit), noteFile)
	name := h.named(unit, noteFile)
	if name == "" {
		os.Remove(note)
		return false, nil
	}
	err := func() error {
		cs := h.copies(unit)
		c := cs[slices.IndexFunc(cs, func(c savedCopy) bool { return c.name == name })]
		// named: a mark after c says that the file is the old version's again.
		named := func(last savedCopy) bool { return last.n != c.n && last.to == c.from && last.kind != kindStart }
		last := cs[len(cs)-1]
		aside := named(last)
		b, err := h.readCopy(unit, name)
		if err != nil { // before the failed version's file gets the old one's name
			if aside && h.isBack(unit, last) {
				return nil
			}
			if aside {
				h.stillOf(unit, last)
			}
			return err
		}
		if !aside {
			// The file is still the failed version's. From here on it is the old one's again.
			if _, err := h.addCopy(unit, c.from, kindFailed, false); err != nil {
				if !named(h.newest(unit)) { // the old values would count as the failed version's
					return fmt.Errorf("what the failed version saved can't be copied: %w", err)
				}
				log.Printf("cuttle: %s: what the failed version saved could not be copied: %v", unit, err)
			}
		}
		testHookStep("set aside")
		if err = h.putSaved(unit, b); err == nil {
			return nil
		}
		if now, rerr := h.readSaved(unit); rerr == nil && bytes.Equal(now, b) {
			log.Printf("cuttle: WARNING: %s: its saved values are put back, and a power cut now can undo that: %v", unit, err)
			return nil
		}
		// Without room for the copy above or its mark, the file never got the old one's name.
		if last := h.newest(unit); named(last) {
			h.stillOf(unit, last)
		}
		return err
	}()
	testHookStep("put back")
	if err != nil {
		log.Printf("cuttle: WARNING: %s: its saved values from before the change that failed could not be put back (%v): it starts on what that version left. The copy is %s", unit, err, filepath.Join(h.beforeDir(unit), name))
	}
	os.Remove(note)
	return err == nil, err
}

// putSaved makes b the saved file. Empty: the version had saved nothing, so there is none.
func (h *NautHost) putSaved(unit string, b []byte) error {
	path := h.retainPath(unit)
	if len(b) > 0 {
		return writeSynced(path, b)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// errDamaged: a copy that was to be put back isn't whole.
var errDamaged = errors.New("their copy is damaged")

// isBack: Cuttle was killed after the put-back that made the copy last, of what the failed version left, had
// replaced the saved file: that is another one by now.
func (h *NautHost) isBack(unit string, last savedCopy) bool {
	if last.kind != kindFailed {
		return false
	}
	left, err := readSavedFile(filepath.Join(h.beforeDir(unit), last.name))
	now, nerr := h.readSaved(unit)
	return err == nil && nerr == nil && !bytes.Equal(left, now)
}

// stillOf takes back that the saved file is of the version last.to again: the one that failed left it. Without
// room for a mark that says so, last goes, which said the other: what it holds is in the saved file too.
func (h *NautHost) stillOf(unit string, last savedCopy) {
	dir := h.beforeDir(unit)
	err := writeSynced(filepath.Join(dir, fmt.Sprintf("%06d.%s.%s.%s.json", last.n+1, last.to, last.from, kindNotRun)), nil)
	if err == nil {
		return
	}
	path := filepath.Join(dir, last.name)
	left, lerr := readSavedFile(path)
	now, nerr := h.readSaved(unit)
	if last.kind == kindNoCopy || lerr == nil && nerr == nil && bytes.Equal(left, now) {
		if err = os.Remove(path); err == nil {
			err = syncDir(dir)
		}
	}
	if err != nil {
		log.Printf("cuttle: WARNING: %s: its saved values are those that a version that failed left, and that can't be noted: %v", unit, err)
	}
}

// StartKeep implements reconcile.Keeper.
func (h *NautHost) StartKeep(ctx context.Context, unit, commit string, need bool) (reconcile.Kept, error) {
	k, _, err := h.start(ctx, unit, commit, kindStart, need)
	return k, err
}

// StartBack implements reconcile.Keeper: the start of a roll-back.
func (h *NautHost) StartBack(ctx context.Context, unit, commit string, k reconcile.Kept) (_ *contract.Undone, noCopy bool, _ error) {
	sl := h.savedLock(unit)
	sl.Lock()
	h.markLate(unit) // what is put back goes by the copies' names
	sl.Unlock()
	from := h.copyFor(unit, k)
	kind := kindStart
	if from != nil {
		kind = kindFailed
	}
	put := putBackWhole && from != nil && h.whole(unit, *from) && (k.Copy != "" || k.Own && h.ofThisTry(unit, *from, time.Now()))
	w := h.goBack(ctx, unit, commit, k, from, put)
	brought := false
	if w.own != nil && !w.older {
		brought = h.bringBack(unit, *w.own)
	}
	testHookStep("brought back")
	l := h.savedLock(unit)
	l.Lock()
	if w.own != nil && (from != nil || w.older) {
		from, kind = w.own, kindFailed
	}
	put = put || w.older
	var u *contract.Undone
	var theirs []byte // with w.others: what the unit starts with
	if from != nil {
		before, berr := readSavedFile(filepath.Join(h.beforeDir(unit), from.name))
		after, aerr := h.readSaved(unit)
		if w.older {
			after, aerr = w.left, nil
		}
		if theirs = after; put {
			theirs = before
		}
		u = undone(h.withoutPuts(unit, commit, before), h.withoutPuts(unit, commit, after), time.Now())
		if berr != nil || aerr != nil {
			u = &contract.Undone{Lines: []contract.UndoneLine{{Kind: contract.UndoneUnknown}}}
		}
		if put {
			u = h.addEarlier(unit, u)
		}
		if u != nil {
			u.At = from.at
		}
		if put {
			dir := h.beforeDir(unit)
			if h.named(unit, pinFile) == "" {
				if err := writeSynced(filepath.Join(dir, pinFile), []byte(from.name)); err != nil {
					log.Printf("cuttle: %s: %v", unit, err)
				}
			}
			if err := writeSynced(filepath.Join(dir, noteFile), []byte(from.name)); err != nil {
				log.Printf("cuttle: WARNING: %s: its saved values from before the change that failed are not put back: %v", unit, err)
			}
		}
	} else if w.others {
		theirs, _ = h.readSaved(unit)
	}
	l.Unlock()
	testHookStep("noted")
	if w.older && h.named(unit, noteFile) == "" { // no room for the note: a link needs none
		brought = h.bringBack(unit, *w.own)
	}
	if put && !brought && h.named(unit, noteFile) == "" {
		w, theirs = h.notPutBack(unit, commit, w, *from)
	}
	now, back, err := h.start(ctx, unit, commit, kind, false)
	h.logRead(unit) // no list of lost values is made after a roll-back
	back = back || w.older && brought
	if u != nil {
		u.Back = back
	}
	if w.others {
		u = h.startedOnOthers(unit, w, from, theirs, u, back)
	} else if w.old != nil && err == nil {
		u = h.startedOnNothing(unit, *w.old, u)
	}
	if err == nil && w.old != nil {
		l.Lock()
		h.noteOn(unit, func(n *startNote) { n.Back = true })
		l.Unlock()
	}
	return u, now.None && err == nil, err
}

// notPutBack is the way back when from was to be put back and there was no room to say so: the unit goes on
// with now, what is saved, which another version wrote if the last one to start isn't commit itself.
func (h *NautHost) notPutBack(unit, commit string, w wayBack, from savedCopy) (_ wayBack, now []byte) {
	now, _ = h.readSaved(unit)
	mine := w.mine
	if from.size > 0 && from.from != label("") && h.sameVersion(unit, from.from, commit) {
		mine = &from
	}
	if len(now) == 0 {
		return wayBack{old: cmp.Or(mine, w.old)}, nil
	}
	by := wrote(h.copies(unit))
	return wayBack{others: !h.sameVersion(unit, by, commit), by: by, mine: mine}, now
}

// startedOnOthers adds to u that the unit runs with theirs, which another version saved, and what of the
// own values of the version that it went back to is something else in them. back: a copy was put back.
func (h *NautHost) startedOnOthers(unit string, w wayBack, from *savedCopy, theirs []byte, u *contract.Undone, back bool) *contract.Undone {
	if u == nil {
		u = &contract.Undone{Back: back}
		if c := cmp.Or(from, w.mine); c != nil {
			u.At = c.at
		}
	}
	whose := contract.UndoneLine{Kind: contract.UndoneOthers}
	if w.by != "" && w.by != label("") {
		whose.Names = []string{w.by}
	}
	u.Lines = append(u.Lines, whose)
	if w.mine == nil {
		return u
	}
	var own, now savedState
	b, err := readSavedFile(filepath.Join(h.beforeDir(unit), w.mine.name))
	if err != nil || parseSaved(b, &own) != nil || parseSaved(theirs, &now) != nil {
		u.Lines = append(u.Lines, contract.UndoneLine{Kind: contract.UndoneOwn})
		return u
	}
	var names []string
	is := saved(now)
	for key, v := range flat(own) {
		if !same(v, is[key]) {
			_, name, _ := strings.Cut(key, " ")
			names = append(names, name)
		}
	}
	if len(names) > 0 {
		u.Lines = append(u.Lines, nameLine(contract.UndoneOwn, names))
	}
	return u
}

// copyFor is the copy to hold a failed version's file against: the one its start made, or,
// if it ran on a file of its own, the newest from before a start. Nil when the start ended
// before it touched anything.
func (h *NautHost) copyFor(unit string, k reconcile.Kept) *savedCopy {
	for _, c := range slices.Backward(h.copies(unit)) {
		if c.name == k.Copy || k.Copy == "" && (k.Own || k.None) && c.kind == kindStart {
			return &c
		}
	}
	return nil
}

// ofThisTry: c is from before the first start of the version that writes the file now, with
// nothing in between, and that was less than sameTry ago. A clock that went back says no.
func (h *NautHost) ofThisTry(unit string, c savedCopy, now time.Time) bool {
	cs := h.copies(unit)
	return cs[len(cs)-1].name == c.name && c.recent(now)
}

// recent: c was made less than sameTry ago, by its name and by its file's time. One without a
// time in its name is of an older Cuttle and counts as old.
func (c savedCopy) recent(now time.Time) bool {
	made, file := now.Sub(c.made), now.Sub(c.at)
	return made > -time.Second && made < sameTry && file >= 0 && file < sameTry
}

// Well implements reconcile.Keeper: an apply was OK, so the copy that a roll-back once
// started on counts like any other.
func (h *NautHost) Well(unit string) {
	l := h.savedLock(unit)
	l.Lock()
	defer l.Unlock()
	os.Remove(filepath.Join(h.beforeDir(unit), pinFile))
	h.noteOn(unit, func(n *startNote) { n.Well = true })
	h.keepPuts(unit)
}
