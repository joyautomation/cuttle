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
	"context"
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

// keepEmpty is how many of the empty copies since the newest one with values stay: they name the
// versions that ran since, and a roll-back takes those values only if it knows them all.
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
// empty ones since (see ownCopy). Of versions that failed it
// keeps the newest, and since the pin the first (see earlier) and the last keepCopies: they hold what
// people changed there.
func (h *NautHost) prune(unit string) {
	cs := h.copies(unit)
	named := []string{h.named(unit, pinFile), h.named(unit, noteFile)}
	_, first := h.firstPutBack(unit)
	starts, failed, empty := 0, 0, 0
	values := slices.ContainsFunc(cs, savedCopy.values)
	for i, c := range slices.Backward(cs) {
		keep := i == len(cs)-1 || slices.Contains(named, c.name)
		if values && starts == 0 && c.size == 0 {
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
	root := h.roots[unit]
	h.mu.Unlock()
	var err error
	if root != "" {
		err = h.saveRetain(unit, root)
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
	if _, err := os.Lstat(h.retainPath(unit)); errors.Is(err, os.ErrNotExist) {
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

// remade says whether version has another unit under the name of unit than the one that by saved values
// of: main was without it since, up to head, and its files aren't the same as then. The one that comes
// back as it was, by a revert of its deletion, goes on with its values. An error: it can't be told.
func (h *NautHost) remade(ctx context.Context, unit, by, head, version string) (bool, error) {
	if h.Deleted == nil || h.Changes == nil || by == "" || by == label("") || by == version {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if gone, err := h.Deleted(ctx, by, head, unit); err != nil || !gone {
		return false, err
	}
	differ, err := h.Changes(ctx, by, version)
	own, _ := reconcile.Touches(differ, unit)
	return err == nil && own, err
}

// startsRemade says whether unit's start on commit has to leave out b, what is saved, as an earlier
// unit's. That is only so with a copy of it from before this version's first start. A start that a
// kill cut off comes here again, and finds the same. One whose result is kept is over: what
// is saved is this version's, also if an older Cuttle had it start with that.
func (h *NautHost) startsRemade(unit, commit string, b []byte) bool {
	cs := h.copies(unit)
	if len(cs) == 0 || !cs[len(cs)-1].values() || cs[len(cs)-1].to != label(commit) {
		return false
	}
	c := cs[len(cs)-1]
	if _, err := os.Lstat(h.lostPath(unit, c.n)); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if kept, err := readSavedFile(filepath.Join(h.beforeDir(unit), c.name)); err != nil || !bytes.Equal(kept, b) {
		return false
	}
	yes, err := h.remade(h.Ctx, unit, c.from, commit, commit)
	if err != nil {
		log.Printf("cuttle: %s: whether it was deleted and made again since its values were saved can't be told, so it starts with them: %v", unit, err)
	}
	return yes
}

// DownSaved is for unit, which doesn't run and has something saved: whether it starts from its initial
// values all the same on version, which is made of main at head, and when the saved file was written.
func (h *NautHost) DownSaved(ctx context.Context, unit, head, version string) (remade bool, written time.Time) {
	l := h.savedLock(unit)
	l.Lock()
	by := wrote(h.copies(unit))
	if fi, err := os.Lstat(h.retainPath(unit)); err == nil {
		written = fi.ModTime().UTC()
	}
	l.Unlock()
	remade, _ = h.remade(ctx, unit, by, head, version) // as the start will say
	return remade, written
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

// ownCopy is for a roll-back to commit: own is the copy of what commit itself saved last, when the
// file isn't that any more. After it only versions without a place to save may have run, any number of
// them, and all have to be known: the copies since name them. The first one that has a place and ran
// ends it, also if it saved nothing. The version that fails now is no such one if this try is its first
// start. k is from that start. When own is nil, old is the newest copy with values: what the unit had,
// should commit now start with nothing. Both are nil when there is nothing to say.
func (h *NautHost) ownCopy(ctx context.Context, unit, commit string, k reconcile.Kept) (own, old *savedCopy) {
	cs := h.copies(unit)
	at := h.copyFor(unit, k)
	if _, err := os.Lstat(h.retainPath(unit)); !errors.Is(err, os.ErrNotExist) && (at == nil || at.size > 0) {
		return nil, nil // the file is commit's, or the one that at is held against
	}
	n := len(cs) - 1
	for n >= 0 && !cs[n].values() {
		n--
	}
	if n < 0 {
		return nil, nil
	}
	c, last := cs[n], cs[len(cs)-1]
	if c.name == k.Copy {
		return &c, nil
	}
	no := func(why string) (own, old *savedCopy) {
		log.Printf("cuttle: WARNING: %s: the values in the copy %s are not taken for %s: %s", unit, c.name, short(commit), why)
		return nil, &c
	}
	ran := []string{c.to}
	for _, x := range cs[n+1:] {
		if x.from != ran[len(ran)-1] {
			return no("not every version that ran since is known")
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
	seen := map[string]bool{}
	for _, v := range slices.Backward(ran) {
		if seen[v] {
			continue
		}
		seen[v] = true
		switch h.savedBefore(look, unit, v) {
		case savesUnknown:
			return no("whether " + short(v) + " saved values can't be read")
		case savesSome:
			if h.sameVersion(unit, v, commit) {
				return nil, nil // it ran since, and saved nothing
			}
			return no(short(v) + " ran since, and has a place to save")
		}
	}
	if !h.sameVersion(unit, c.from, commit) {
		return no("another version saved them")
	}
	return &c, nil
}

// bringBack undoes setAside for a roll-back to the version that saved c, whatever the copy's age. It is
// a link, which takes no room on a full disk, and nothing writes into either file.
func (h *NautHost) bringBack(unit string, c savedCopy) {
	l := h.savedLock(unit)
	l.Lock()
	defer l.Unlock()
	if _, err := os.Lstat(h.retainPath(unit)); !errors.Is(err, os.ErrNotExist) {
		return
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
}

// startedOnNothing is what a roll-back's result says when the unit now runs a version that saves, and
// that one had nothing to load although c has values: u otherwise.
func (h *NautHost) startedOnNothing(unit string, c savedCopy, u *contract.Undone) *contract.Undone {
	h.mu.Lock()
	root, carried := h.roots[unit], h.carried[unit]
	h.mu.Unlock()
	if root == "" || carried != nil || saves(root) != savesSome {
		return u
	}
	out := &contract.Undone{}
	if b, err := readSavedFile(filepath.Join(h.beforeDir(unit), c.name)); err != nil {
		out.Lines = []contract.UndoneLine{{Kind: contract.UndoneUnknown}}
	} else if x := undone(b, nil, time.Now()); x != nil {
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
		return reconcile.Kept{None: true}, nil
	}
	return reconcile.Kept{Copy: name}, nil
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
	if len(cs) == 0 || cs[len(cs)-1].to != label(commit) {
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
// of it. Each step can be done twice. It reports whether a copy was put back.
func (h *NautHost) finishRestore(unit string) bool {
	note := filepath.Join(h.beforeDir(unit), noteFile)
	name := h.named(unit, noteFile)
	if name == "" {
		os.Remove(note)
		return false
	}
	err := func() error {
		b, err := readSavedFile(filepath.Join(h.beforeDir(unit), name))
		if err != nil {
			return err
		}
		cs := h.copies(unit)
		c := cs[slices.IndexFunc(cs, func(c savedCopy) bool { return c.name == name })]
		last := cs[len(cs)-1]
		if last.n == c.n || last.to != c.from || last.kind == kindStart {
			// The file is still the failed version's. From here on it is the old one's again.
			if _, err := h.addCopy(unit, c.from, kindFailed, false); err != nil {
				log.Printf("cuttle: %s: what the failed version saved could not be copied: %v", unit, err)
			}
		}
		testHookStep("set aside")
		if len(b) == 0 { // the old version had saved nothing
			if err := os.Remove(h.retainPath(unit)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return syncDir(filepath.Dir(h.retainPath(unit)))
		}
		return writeSynced(h.retainPath(unit), b)
	}()
	testHookStep("put back")
	if err != nil {
		log.Printf("cuttle: WARNING: %s: its saved values from before the change that failed could not be put back (%v): it starts on what that version left. The copy is %s", unit, err, filepath.Join(h.beforeDir(unit), name))
	}
	os.Remove(note)
	return err == nil
}

// StartKeep implements reconcile.Keeper.
func (h *NautHost) StartKeep(ctx context.Context, unit, commit string, need bool) (reconcile.Kept, error) {
	k, _, err := h.start(ctx, unit, commit, kindStart, need)
	return k, err
}

// StartBack implements reconcile.Keeper: the start of a roll-back.
func (h *NautHost) StartBack(ctx context.Context, unit, commit string, k reconcile.Kept) (*contract.Undone, error) {
	own, old := h.ownCopy(ctx, unit, commit, k)
	if own != nil {
		h.bringBack(unit, *own)
		old = own // should that have failed
	}
	testHookStep("brought back")
	l := h.savedLock(unit)
	l.Lock()
	var u *contract.Undone
	kind := kindStart
	if from := h.copyFor(unit, k); from != nil {
		kind = kindFailed
		thisTry := k.Copy != "" || k.Own && h.ofThisTry(unit, *from, time.Now())
		if own != nil {
			from = own
		}
		before, berr := readSavedFile(filepath.Join(h.beforeDir(unit), from.name))
		after, aerr := h.readSaved(unit)
		u = undone(h.withoutPuts(unit, commit, before), h.withoutPuts(unit, commit, after), time.Now())
		if berr != nil || aerr != nil {
			u = &contract.Undone{Lines: []contract.UndoneLine{{Kind: contract.UndoneUnknown}}}
		}
		putBack := thisTry && putBackWhole
		if putBack {
			u = h.addEarlier(unit, u)
		}
		if u != nil {
			u.At = from.at
		}
		if putBack {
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
	}
	l.Unlock()
	testHookStep("noted")
	_, back, err := h.start(ctx, unit, commit, kind, false)
	h.logRead(unit) // no list of lost values is made after a roll-back
	if u != nil {
		u.Back = back
	}
	if old != nil && err == nil {
		u = h.startedOnNothing(unit, *old, u)
	}
	return u, err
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
	h.keepPuts(unit)
}
