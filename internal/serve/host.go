package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/links"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/system"
)

// ExportFunc writes a plain copy of a commit's tree (no .git, no .reef,
// regular files only) into a missing or empty directory. It is
// builder.Workspace.Export.
type ExportFunc func(ctx context.Context, commit, dst string) error

// retainFile is the retain file name every unit manifest uses today; the
// host carries it from one export to the next so operator setpoints survive
// a restart. (The manifest's retain key is a protected path.)
//
// STOPGAP: copying a file out of the export is a workaround for Nautilus
// keeping state inside the project dir. A state dir outside
// the project in Nautilus would replace it.
const retainFile = "retain.json"

// NautHost runs each unit as a supervised `naut run` from a plain export of
// the commit. It implements reconcile.Host.
type NautHost struct {
	Naut     string // path to the naut binary
	StateDir string // exports/, retain/, units/ live under it
	Export   ExportFunc
	Sup      *Supervisor
	Ctx      context.Context // the children's lifetime
	Client   *http.Client
	// Grace is what a controller gets between SIGTERM and SIGKILL, default 10 s.
	Grace time.Duration
	// Pick, when there is one, gives the file that a unit's controller is started from, at every
	// start and restart; failed is the file that couldn't be executed at the start before, or "".
	// Without one it is Naut.
	Pick func(failed string) string
	// Changes lists the files that differ between two commits, as Reconciler.Changes does. Wrote
	// asks it. Nil: nobody compares.
	Changes func(ctx context.Context, from, to string) (map[string][]string, error)
	// Gaps are the times that main was without unit between two of its versions, oldest first; an error
	// when that can't be told. Nil: nobody knows.
	Gaps func(ctx context.Context, from, to, unit string) ([]reconcile.Gap, error)
	// LinkBroker is where the units of this box publish their tags and read each other's, "" for
	// nowhere: links are cut off then, and nothing about a unit without any changes.
	LinkBroker string
	// LinksFit says whether the naut at path can do links: a unit can be started from another file than the
	// one that LinkBroker was set for. Nil: each one can.
	LinksFit func(ctx context.Context, path string) bool
	// CheckFields runs the naut at naut with links.FieldsArgs on a private copy of unit's folder, in a sandbox. Nil,
	// where there is none: it runs as the units do. Once units run, only SetCheckFields sets it.
	CheckFields func(ctx context.Context, naut, unit, dir string) (out []byte, code int, err error)
	// MayStart says why unit must not start here at commit, nil when it may: another instance can have it (unitmoves.Check).
	// Each start asks it. Nil: nobody can, for a host that isn't an instance's.
	MayStart func(ctx context.Context, unit, commit string) error
	// SystemLocks is how the names of the locks begin that the runs of every state folder on this machine share
	// (SharedLocks), "" for none.
	SystemLocks string
	// LinksOldNaut: a broker was asked for, and naut is too old for links. LinkBroker is "" then.
	LinksOldNaut bool
	// Repeat: results are kept nowhere but in memory, so a unit's first one says again what the version
	// before it didn't take over.
	Repeat bool

	mu      sync.Mutex
	units   map[string]string      // unit -> commit it runs
	roots   map[string]string      // unit -> the unit dir inside its export
	places  map[string]savesAnswer // unit -> whether the version that it runs saves, by its files before the start
	exports map[string]string      // unit -> the export dir this host made for the run
	warned  map[string]string      // unit -> the last reason logged for not starting it
	saved   map[string]*sync.Mutex // unit -> the lock on its saved file and the copies (saved.go)
	carried map[string]os.FileInfo // unit -> the saved file that its run started from, as it was then
	// notCopied are the units whose saved values aren't copied, and why.
	notCopied map[string]contract.NotCopied
	linked    map[string]*linkRun   // unit -> what its run reads of others (links.go)
	holds     map[string][]string   // unit -> the owners whose link is cut at its starts, whatever they have
	versions  map[string]string     // unit -> a hash of the files that its run was started from
	watch     *links.Watch          // of LinkBroker
	nauts     map[string]nautRun    // unit -> the naut that its run was started from
	asking    map[string]*fieldJob  // unit -> the look at its fields that is under way (fields.go)
	read      map[string]bool       // unit -> the lines of its load in its log were read
	began     map[string]time.Time  // unit -> when its run was started
	asides    map[string]int        // unit -> how often its saved values were set aside
	trials    map[string]bool       // unit -> its trial copy is of the run that just ended
	unmarked  map[string][]unmarked // unit -> its last runs that no copy and no mark names
	repeated  sync.Map              // the units whose first result of this process was given
	told      sync.Map              // the units of which this process gave a roll-back's list
	puts      map[string]*putUse    // unit -> what a start on one commit puts back (putback.go)
	starts    map[string]startCount // unit -> its starts, for Claim

	sumMu sync.Mutex
	sums  map[string]nautFile // by path (nautSum)
}

var _ reconcile.Host = (*NautHost)(nil)

func (h *NautHost) init() {
	if h.units == nil {
		h.units = map[string]string{}
		h.roots = map[string]string{}
		h.places = map[string]savesAnswer{}
		h.exports = map[string]string{}
		h.carried = map[string]os.FileInfo{}
		h.read = map[string]bool{}
		h.linked = map[string]*linkRun{}
		h.versions = map[string]string{}
		h.nauts = map[string]nautRun{}
		h.began = map[string]time.Time{}
	}
	if h.Client == nil {
		h.Client = &http.Client{Timeout: 5 * time.Second}
	}
}

// export makes a fresh plain export of commit in a new directory under
// exports/. A run writes into its export (retain, audit, HMI build), so
// every Start gets its own, and a rollback never runs from a dirtied one.
func (h *NautHost) export(ctx context.Context, commit string) (string, error) {
	root := filepath.Join(h.StateDir, "exports")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	// The directory must be missing or empty for Export: take a unique name
	// and let Export create it.
	tmp, err := os.MkdirTemp(root, short(commit)+"-")
	if err != nil {
		return "", err
	}
	if err := h.Export(ctx, commit, tmp); err != nil {
		os.RemoveAll(tmp)
		return "", fmt.Errorf("export %s: %w", commit, err)
	}
	return tmp, nil
}

func short(c string) string {
	if len(c) > 12 {
		return c[:12]
	}
	return c
}

// System reads system.yaml from a throwaway export of commit.
func (h *NautHost) System(commit string) (*system.System, error) {
	dir, err := h.export(h.Ctx, commit)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	return system.Load(filepath.Join(dir, "system.yaml"))
}

// Running lists the units this host runs and their commits.
func (h *NautHost) Running() map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]string, len(h.units))
	for k, v := range h.units {
		out[k] = v
	}
	return out
}

// Relabel records a running unit as running commit, with no restart: the
// caller found nothing the controller reads changed between its commit and
// this one.
func (h *NautHost) Relabel(unit, commit string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.units[unit]; ok {
		h.units[unit] = commit
	}
}

// runArgs are naut's arguments for a unit's controller.
var runArgs = []string{"run", "-m", "nautilus.yaml"}

func (h *NautHost) lock(unit string) RunLock {
	l := RunLock{Path: filepath.Join(h.StateDir, "units", unit+".lock"),
		Exports: filepath.Join(h.StateDir, "exports"), Unit: unit}
	if h.SystemLocks != "" && unit != "" {
		l.Shared = h.SystemLocks + unit + ".lock"
	}
	return l
}

func (h *NautHost) recordPath(unit string) string {
	return filepath.Join(h.StateDir, "units", unit+".run.json")
}

func (h *NautHost) grace() time.Duration {
	if h.Grace == 0 {
		return 10 * time.Second
	}
	return h.Grace
}

// runRecord says where a unit's run keeps its files. It is written before the
// run starts and only points at them: it proves nothing about a process (the
// lock does). At the end of the run it is renamed to <unit>.last, so that the
// next run knows which one it came after (kept.go).
type runRecord struct {
	Export string `json:"export"` // a directory name under exports/
	// After is the export of the run before this one, empty when that isn't known.
	After string `json:"after,omitempty"`
	// Saved is written once the run has ended, and before its export goes: the saved file has all that it saved
	// (savedCopied), or its version saves nothing (savedNone). Without it a release doesn't take the saved file for the
	// run's last values. A record of an older Reef has none.
	Saved string `json:"saved,omitempty"`
}

const (
	savedCopied = "copied"
	savedNone   = "none"
)

func (h *NautHost) lastPath(unit string) string {
	return filepath.Join(h.StateDir, "units", unit+".last")
}

func readRecord(path string) (r runRecord, err error) {
	b, err := readRegular(path)
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if err != nil {
		return runRecord{}, err
	}
	return r, nil
}

// nextAfter is the export of the run that a run which starts now comes after: the
// one whose record is still there, else the one that ended last. A record that
// can't be read says nothing, and hides the older one.
func (h *NautHost) nextAfter(unit string) string {
	export, _ := h.lastRun(unit)
	return export
}

// lastRun is nextAfter, with an error for a record that can't be read; "" alone says that there was no run.
func (h *NautHost) lastRun(unit string) (string, error) {
	r, err := h.lastRecord(unit)
	return r.Export, err
}

// lastRecord is the whole record that lastRun goes by.
func (h *NautHost) lastRecord(unit string) (runRecord, error) {
	r, err := readRecord(h.recordPath(unit))
	if errors.Is(err, os.ErrNotExist) {
		r, err = readRecord(h.lastPath(unit))
	}
	if errors.Is(err, os.ErrNotExist) {
		return runRecord{}, nil
	}
	if err == nil && !exportName(r.Export) {
		err = errors.New("it names no run")
	}
	return r, err
}

func (h *NautHost) writeRecord(unit, export string) error {
	b, err := json.Marshal(runRecord{Export: filepath.Base(export), After: h.nextAfter(unit)})
	if err != nil {
		return err
	}
	// Synced: a record that a power cut loses would let the run after it count as coming
	// right after an older one.
	return writeSynced(h.recordPath(unit), b)
}

// noteSaved writes runRecord.Saved for the run in export, which has ended and is copied, or had nothing to copy.
func (h *NautHost) noteSaved(unit, export string, place savesAnswer) error {
	r, err := readRecord(h.recordPath(unit))
	if err == nil && r.Export != filepath.Base(export) {
		err = errors.New("it is of another run")
	}
	if err == nil {
		if r.Saved = savedCopied; place == savesNot {
			r.Saved = savedNone
		}
		var b []byte
		if b, err = json.Marshal(r); err == nil {
			err = writeSynced(h.recordPath(unit), b)
		}
	}
	if err != nil {
		log.Printf("reef: WARNING: %s: that its last saved values are copied can't be noted in the record of its run: %v", unit, h.plain(err))
	}
	return err
}

// wasCopied says that noteSaved did that for the run in export. What is in the folder since can only be older: a power cut
// can bring it back.
func (h *NautHost) wasCopied(unit, export string) bool {
	r, err := readRecord(h.recordPath(unit))
	return err == nil && r.Export == filepath.Base(export) && (r.Saved == savedCopied || r.Saved == savedNone)
}

// dropRecord takes back the record of the run in export, whose controller was never started: the run before it is then the
// last one again, if its record is the one that is still there.
func (h *NautHost) dropRecord(unit, export string) {
	r, err := readRecord(h.recordPath(unit))
	if err != nil || r.Export != filepath.Base(export) {
		return
	}
	last, err := readRecord(h.lastPath(unit))
	if err != nil && !errors.Is(err, os.ErrNotExist) || last.Export != r.After {
		return
	}
	if err := os.Remove(h.recordPath(unit)); err != nil {
		log.Printf("reef: %s: removing the record of a run that never started: %v", unit, h.plain(err))
	}
}

// endRecord keeps the record of a run that is over under its other name. It is
// never only removed: the record of an older run would then pass for the last one.
func (h *NautHost) endRecord(unit string) {
	err := testHookWrite(h.lastPath(unit))
	if err == nil {
		err = os.Rename(h.recordPath(unit), h.lastPath(unit))
	}
	if err == nil {
		err = syncDir(filepath.Dir(h.lastPath(unit)))
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("reef: WARNING: %s: the record of its ended run could not be kept: %v", unit, h.plain(err))
	}
}

// recordedExport is the export the unit's record names, "" without a sound
// record or when that directory is gone.
func (h *NautHost) recordedExport(unit string) string {
	b, err := readRegular(h.recordPath(unit))
	if err != nil {
		return ""
	}
	var r runRecord
	if json.Unmarshal(b, &r) != nil || r.Export == "" || r.Export == "." || r.Export == ".." || filepath.Base(r.Export) != r.Export {
		log.Printf("reef: %s: the record of its last run is damaged; its retained state is the last copy", unit)
		return ""
	}
	dir := filepath.Join(h.StateDir, "exports", r.Export)
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return ""
	}
	return dir
}

// clear makes sure that no controller of unit is left from an earlier serve
// on this state directory, then takes over what that run left: its retained
// state, newer than our copy since it ran on while reef was down, and its
// export, which goes away. An error means the unit must not start; it says
// what a person has to do, and is logged here, once as long as it stays the
// same.
func (h *NautHost) clear(ctx context.Context, unit string) error {
	err := h.clearRun(ctx, unit)
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil {
		delete(h.warned, unit)
	} else if h.warned[unit] != err.Error() {
		if h.warned == nil {
			h.warned = map[string]string{}
		}
		h.warned[unit] = err.Error()
		log.Printf("reef: WARNING: unit %s: %v", unit, err)
	}
	return err
}

func (h *NautHost) clearRun(ctx context.Context, unit string) error {
	lf, err := lockRun(ctx, h.lock(unit), h.grace())
	if err != nil {
		return err
	}
	defer lf.Close()
	if s, found := strangers(h.lock(unit)); len(s) > 0 {
		return errors.New("the unit is NOT started: a controller that this reef didn't start is already running for it. It may be left from an older reef, or started by hand. Reef doesn't stop it. If nothing assigns the unit to this instance any more, it shouldn't run here at all." +
			listed(s, "What to do: run \"kill %[1]s\", check that it is gone (\"ps -p %[2]s\" lists no process), then restart reef serve."))
	} else if found {
		return errors.New("the unit is NOT started: a controller that this reef didn't start was running for it a moment ago, but none was there long enough to be named. It may have just ended, or something may be starting it again and again.\nWhat to do: restart reef serve. If this comes back, look for what starts the controller (an older reef, a service, a script) and stop that first.")
	}
	if dir := h.recordedExport(unit); dir != "" {
		l := h.savedLock(unit)
		l.Lock()
		root := filepath.Join(dir, "units", unit)
		err := h.dropExport(unit, root, dir, saves(root))
		l.Unlock()
		if err != nil {
			log.Printf("reef: %s: removing the last run's export: %v", unit, err)
		}
	}
	h.endRecord(unit)
	return nil
}

// EndLeftovers ends every controller an earlier serve on this state directory
// left running: serve calls it before it starts any unit, once it knows that
// it can (a leftover is better than no controller). It goes by the lock files
// and by the controllers that run in this state's exports, not by the units
// that will start: a unit may have been unassigned meanwhile, and an older
// reef made no lock file. What can't or mustn't be ended is logged with its
// pid, and Start refuses its unit.
func (h *NautHost) EndLeftovers(ctx context.Context) {
	units := controllers(h.lock("").Exports)
	dir := filepath.Dir(h.lock("").Path)
	ents, err := os.ReadDir(dir) // not a glob: the state's path may hold any character
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("reef: WARNING: looking for controllers an earlier serve left running: %v. One may be running unseen. What to do: let the user that runs reef serve read and write %s, then restart reef serve.", err, dir)
	}
	for _, e := range ents {
		if unit, ok := strings.CutSuffix(e.Name(), ".lock"); ok && unit != "" {
			units[unit] = nil
		}
	}
	var wg sync.WaitGroup
	for unit := range units {
		wg.Go(func() { h.clear(ctx, unit) })
	}
	wg.Wait()
}

// Start runs unit from commit, carrying its retain file forward.
func (h *NautHost) Start(ctx context.Context, unit, commit string) error {
	_, err := h.StartKeep(ctx, unit, commit, false)
	return err
}

// Allowed implements reconcile.Allower.
func (h *NautHost) Allowed(ctx context.Context, unit, commit string) error {
	if h.MayStart == nil {
		return nil
	}
	return h.MayStart(ctx, unit, commit)
}

// start is Start. It first finishes a restore that is under way, and keeps a copy of the
// saved file if another commit wrote it (saved.go). back: a copy was put back.
func (h *NautHost) start(ctx context.Context, unit, commit, kind string, need bool) (kept reconcile.Kept, back bool, err error) {
	h.mu.Lock()
	h.init()
	_, runs := h.units[unit]
	h.starting(unit)
	h.mu.Unlock()
	defer h.startOver(unit)
	if runs {
		return kept, back, fmt.Errorf("unit %s already runs", unit)
	}
	if err := h.clear(ctx, unit); err != nil { // first: a controller that is left over ends, also of a unit that went away
		return kept, back, err
	}
	if err := h.Allowed(ctx, unit, commit); err != nil {
		return kept, back, err
	}
	l := h.savedLock(unit)
	l.Lock()
	back, berr := h.finishRestore(unit)
	l.Unlock()
	defer func() {
		if berr != nil {
			kept.NotBack = h.plain(berr).Error()
		}
	}()
	dir, err := h.export(ctx, commit)
	if err != nil {
		return kept, back, err
	}
	udir := filepath.Join(dir, "units", unit)
	if _, err := os.Stat(filepath.Join(udir, "nautilus.yaml")); err != nil {
		os.RemoveAll(dir)
		return kept, back, fmt.Errorf("unit %s at %s: no nautilus.yaml", unit, commit)
	}
	defer func() {
		if err != nil {
			kept, err = h.neverRan(unit, commit, kept), h.plain(err)
		}
	}()
	var on loaded
	if kept, on, err = h.carry(unit, commit, kind, need, udir); err != nil {
		os.RemoveAll(dir)
		return kept, back, err
	}
	// Export has checked the files against what was signed, where that is so. From here on this
	// copy is only looked into for the saved values.
	version, fields := h.fieldsToLearn(dir, unit)
	src, err := h.takeLinks(udir, unit)
	if err != nil {
		os.RemoveAll(dir)
		return kept, back, err
	}
	testHookStep("copied")
	if err := h.writeRecord(unit, dir); err != nil {
		os.RemoveAll(dir)
		return kept, back, err
	}
	testHookStep("recorded")
	if h.Ending() { // the supervisor would start nothing, and say no error
		h.dropRecord(unit, dir)
		os.RemoveAll(dir)
		return kept, back, h.Ctx.Err()
	}
	if !kept.Own { // else the lines of this version's first load are still in it
		h.newLog(unit)
	}
	carried, _ := os.Lstat(filepath.Join(udir, retainFile))
	place := saves(udir) // from here on the unit can write there
	lock := h.lock(unit)
	h.mu.Lock()
	delete(h.nauts, unit) // link says which one this run has
	h.mu.Unlock()
	var failed string // only the supervisor's goroutine for this unit uses it
	err = h.Sup.Start(h.Ctx, Spec{
		Name:  "unit:" + unit,
		Port:  true,
		Lock:  &lock,
		Log:   h.logPath(unit),
		Grace: h.grace(),
		Cmd: func(ctx context.Context, port int) *exec.Cmd {
			naut := h.Naut
			if h.Pick != nil {
				naut, failed = h.Pick(failed), ""
			}
			if err := h.link(ctx, unit, src, naut); err != nil {
				log.Printf("reef: unit %s isn't started now: %v", unit, h.plain(err))
				return nil // the supervisor tries again
			}
			c := exec.CommandContext(ctx, naut, runArgs...)
			c.Dir = udir
			c.Env = Env([]string{"PATH", "HOME", "TMPDIR"}, map[string]string{
				"NAUTILUS_ADDR": fmt.Sprintf("127.0.0.1:%d", port),
			})
			return c
		},
		ExecFailed: func(path string) { failed = path },
		Started: func() {
			if place == savesNot {
				h.setAside(unit, commit, false)
			} else if kept.Remade {
				h.setAside(unit, commit, true)
			}
		},
	})
	if err != nil {
		h.dropRecord(unit, dir)
		os.RemoveAll(dir)
		return kept, back, err
	}
	h.mu.Lock()
	h.units[unit], h.roots[unit], h.exports[unit], h.carried[unit] = commit, udir, dir, carried
	h.places[unit] = place
	h.read[unit], h.began[unit] = false, time.Now()
	h.versions[unit] = version
	h.mu.Unlock()
	h.learnFields(unit, fields)
	h.noteStart(unit, dir, on)
	return kept, back, nil
}

// carry keeps a copy of the unit's saved file, if that is due, and puts the file into udir.
func (h *NautHost) carry(unit, commit, kind string, need bool, udir string) (kept reconcile.Kept, on loaded, err error) {
	l := h.savedLock(unit)
	l.Lock()
	defer l.Unlock()
	none := saves(udir) == savesNot
	h.markLate(unit) // the copies have to say who wrote the file before anything goes by them
	maybe := h.noteStarts(unit, commit, kind, udir)
	if kept, err = h.keepBefore(unit, commit, kind, need); err != nil {
		return kept, on, err
	}
	// A version that doesn't load the file gets none: what its folder has under that name isn't
	// what the unit saved, and would be copied as that.
	if none {
		if err := os.RemoveAll(filepath.Join(udir, retainFile)); err != nil {
			return kept, on, err
		}
	}
	b, err := readSavedFile(h.retainPath(unit))
	// Not for a version without a place to save: putIn is barred for that one, below, and wouldn't be here.
	if err == nil && !none && kind == kindStart && h.startsRemade(unit, commit, b) {
		kept.Remade = true // from here on as a unit that never saved anything
		if b = h.putIn(unit, commit, udir, nil, kept.Own, false); len(b) == 0 {
			return kept, on, nil
		}
		return kept, on, writeSynced(filepath.Join(udir, retainFile), b)
	}
	kept.Untold = maybe && err == nil
	if err != nil {
		if kept.Unread = !errors.Is(err, os.ErrNotExist); kept.Unread {
			log.Printf("reef: WARNING: unit %s starts without its saved values: they can't be read: %v", unit, h.plain(err))
		}
		on.unread = kept.Unread
		if kind == kindStart {
			b = h.putIn(unit, commit, udir, nil, kept.Own, kept.Unread || none)
		}
		if len(b) == 0 {
			return kept, on, nil
		}
		return kept, on, writeSynced(filepath.Join(udir, retainFile), b) // the chosen values alone
	}
	if fi, err := os.Lstat(h.retainPath(unit)); err == nil { // before a put-back writes it anew: it says how old the values are
		t := fi.ModTime().UTC()
		on.copy = &t
	} else {
		on.unread = true
	}
	followed := ""
	if kind == kindStart {
		if u, _, ok := h.putFor(unit, commit); ok {
			followed = u.request
		}
		b = h.putIn(unit, commit, udir, b, kept.Own, none)
	}
	b = h.undoPut(unit, commit, followed, b)
	if none {
		return kept, loaded{}, nil
	}
	// Synced, as the record of the run is: a power cut must not leave it empty or cut off
	// beside a record that is safe. Its folders need no sync: a file that is gone with
	// them holds nothing that is taken over.
	return kept, on, writeSynced(filepath.Join(udir, retainFile), b)
}

// MaxSaved caps a unit's saved values: the run's retain file and our copies of it.
const MaxSaved = 16 << 20

// maxRegular caps the other files that we read.
const maxRegular = 4 << 20

var errTooBig = errors.New("too large")

// readRegular reads a regular file (never through a symlink), capped.
func readRegular(path string) ([]byte, error) { return readCapped(path, maxRegular) }

// readSavedFile is readRegular for a file of saved values.
func readSavedFile(path string) ([]byte, error) { return readCapped(path, MaxSaved) }

// readCapped is for the files that are Reef's own, readRun for those in a unit's folder. It takes one that has a
// second name: bringBack links a copy to the saved file, and a unit that is rolled back starts on that.
func readCapped(path string, most int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENXIO) { // a link, or a socket
		return nil, notRegular(path)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readOpen(f, path, most)
}

func notRegular(path string) error { return fmt.Errorf("%s is not a regular file", path) }

// readOpen reads f, which was opened at path, if it is a regular file that isn't larger than most.
func readOpen(f *os.File, path string, most int64) ([]byte, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, notRegular(path)
	}
	tooBig := fmt.Errorf("%s is %w: more than %d bytes", path, errTooBig, most)
	if fi.Size() > most {
		return nil, tooBig
	}
	// A file that grows after the look above must not be read past the cap.
	b, err := io.ReadAll(io.LimitReader(f, most+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > most {
		return nil, tooBig
	}
	return b, nil
}

// SaveRetain copies each running unit's retain file out of its export. It
// runs on a timer and at shutdown. Known limit: a kill -9
// loses what the controller saved since the last copy.
func (h *NautHost) SaveRetain() {
	h.mu.Lock()
	roots := make(map[string]string, len(h.roots))
	for u, r := range h.roots {
		roots[u] = r
	}
	h.mu.Unlock()
	for u, r := range roots {
		h.saveRunning(u, r)
	}
}

// saveRunning copies the retain file of the unit's run in root, unless that run ended
// meanwhile: Stop has saved it then, and an older copy may be back in its place.
func (h *NautHost) saveRunning(unit, root string) {
	l := h.savedLock(unit)
	l.Lock()
	defer l.Unlock()
	h.mu.Lock()
	now, place := h.roots[unit], h.places[unit]
	h.mu.Unlock()
	if now == root { // only a run that goes on is said to be copied, or not
		h.noteCopy(unit, h.saveRetain(unit, root, place))
	}
}

// errNotWhole: the run's retain file is not whole, and the copy is. errNotWholeUnread: it is
// not whole, and the copy can't be read, so it isn't known to be good.
var (
	errNotWhole       = errors.New("is not whole JSON, and the copy made before is")
	errNotWholeUnread = errors.New("is not whole JSON, and the copy made before can't be read")
)

// saveRetain copies the retain file of a run in root, whose version has place; the caller holds the
// unit's savedLock. An error means root
// holds a retain file that we have no copy of.
func (h *NautHost) saveRetain(unit, root string, place savesAnswer) error {
	b, err := readRun(root, retainFile, MaxSaved)
	if errors.Is(err, os.ErrNotExist) && place == savesNot {
		return nil // it has none to copy; what is still saved is an older version's
	}
	if err != nil {
		if _, perr := os.Stat(h.retainPath(unit)); perr == nil && os.IsNotExist(err) {
			log.Printf("reef: WARNING: %s: the run had no %s but the previous one did; its operator setpoints are not updated (the earlier copy is kept)", unit, retainFile)
		}
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	old, oerr := readSavedFile(h.retainPath(unit))
	if oerr == nil && bytes.Equal(old, b) {
		return nil // the timer asks every few seconds, and unchanged is no new copy
	}
	if place == savesNot {
		return nil // naut didn't write it, and a version that saves would start from it
	}
	// A file that was not synced can be empty or cut off after a power cut.
	if !json.Valid(b) {
		if oerr != nil && !os.IsNotExist(oerr) {
			return fmt.Errorf("%s %w: %v", retainFile, errNotWholeUnread, oerr)
		}
		if json.Valid(old) {
			return fmt.Errorf("%s %w", retainFile, errNotWhole)
		}
	}
	if err := writeSynced(h.retainPath(unit), b); err != nil {
		return err
	}
	return nil
}

// NotCopied is nil while the saved values of the unit's run are copied.
func (h *NautHost) NotCopied(unit string) *contract.NotCopied {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n, ok := h.notCopied[unit]; ok {
		return &n
	}
	return nil
}

// noteCopy keeps what the last copy came to, and logs it when that changes.
func (h *NautHost) noteCopy(unit string, err error) {
	why := ""
	switch {
	case errors.Is(err, errTooBig):
		why = contract.NotCopiedTooBig
	case errors.Is(err, errNotWhole):
		why = contract.NotCopiedDamaged
	case err != nil:
		why = contract.NotCopiedFailed
	}
	var at *time.Time
	unread := false
	if why != "" {
		switch fi, serr := os.Lstat(h.retainPath(unit)); {
		case serr == nil:
			t := fi.ModTime().UTC()
			at = &t
		default:
			unread = !errors.Is(serr, os.ErrNotExist)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.notCopied[unit].Why == why {
		return
	}
	if why == "" {
		delete(h.notCopied, unit)
		log.Printf("reef: %s: its saved values are copied again", unit)
		return
	}
	if h.notCopied == nil {
		h.notCopied = map[string]contract.NotCopied{}
	}
	h.notCopied[unit] = contract.NotCopied{Why: why, Copy: at, Unread: unread}
	log.Printf("reef: WARNING: %s: its saved values are not copied (%v). The copy made before is kept, and a later start loads that one", unit, err)
}

// dropExport saves what the ended run in export retained and removes the
// export, or keeps it when the copy failed: it is then the only one. A file that
// is not whole is not kept: a run starts on the copy, or on what is written over
// it, and naut saves in one step, so it holds nothing that the copy lacks.
//
// For a release the record then says that the values are copied (noteSaved). For a file that isn't whole, or is gone, it
// doesn't, and noteDamaged has the reason. Neither keeps a folder when it can't be written.
func (h *NautHost) dropExport(unit, root, export string, place savesAnswer) error {
	if !h.wasCopied(unit, export) {
		switch err := h.saveRetain(unit, root, place); {
		case err == nil && h.lostLast(unit, root, place):
			h.noteDamaged(unit, export, true)
		case err == nil:
			testHookStep("copied at its end")
			h.noteSaved(unit, export, place)
		case !errors.Is(err, errNotWhole) && !errors.Is(err, errNotWholeUnread):
			log.Printf("reef: WARNING: %s: its retained state could not be copied (%v); the next run starts from the copy before it, and %s is kept", unit, err, root)
			h.markKept(unit, export)
			return nil
		default:
			log.Printf("reef: WARNING: %s: the ended run's %v; the copy stays as it is", unit, h.plain(err))
			h.noteDamaged(unit, export, false)
		}
	}
	if h.wasKept(unit, export) {
		return nil // an earlier serve marked it and ended before it forgot the run
	}
	return os.RemoveAll(export)
}

// Ending implements reconcile.Ender: the children's lifetime is over.
func (h *NautHost) Ending() bool { return h.Ctx != nil && h.Ctx.Err() != nil }

// StopAll saves every running unit's retain file, then stops them all.
func (h *NautHost) StopAll() {
	for u := range h.Running() {
		h.Stop(u)
	}
}

func (h *NautHost) retainPath(unit string) string {
	return filepath.Join(h.StateDir, "retain", unit+".json")
}

// Stop stops the unit's child, keeps its retain file for the next start and
// removes the run's export.
func (h *NautHost) Stop(unit string) error {
	h.Sup.Stop("unit:" + unit)
	root, export, place := h.forget(unit)
	defer h.forgetCopies(unit)
	if root == "" {
		return nil
	}
	l := h.savedLock(unit)
	l.Lock()
	defer l.Unlock()
	// Only a directory this host made under exports/ is ever removed.
	if export == "" || filepath.Dir(export) != filepath.Join(h.StateDir, "exports") {
		h.saveRetain(unit, root, place)
		return nil
	}
	if err := h.dropExport(unit, root, export, place); err != nil {
		h.setTrial(unit, false) // no start follows
		return h.plain(err)
	}
	h.endRecord(unit)
	return nil
}

// forget takes unit off those that run, and gives what its run had, "" when another call was quicker.
func (h *NautHost) forget(unit string) (root, export string, place savesAnswer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	root, export, place = h.roots[unit], h.exports[unit], h.places[unit]
	delete(h.units, unit)
	delete(h.roots, unit)
	delete(h.places, unit)
	delete(h.exports, unit)
	delete(h.carried, unit)
	delete(h.linked, unit)
	delete(h.versions, unit)
	return root, export, place
}

// forgetCopies drops what is said of the copies of a run that is over. Not before the last copy: one that the timer
// began can still say something.
func (h *NautHost) forgetCopies(unit string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.notCopied, unit)
}

// Activate: not available. A live unit runs from a plain export with no git
// around it, and naut's activate needs git history. The
// reconciler restarts instead. A swap that works has to note who writes the saved file from
// then on, as keepBefore does at a start: NautHost.Wrote goes by that.
func (h *NautHost) Activate(ctx context.Context, unit, commit string) error {
	return fmt.Errorf("this host can't swap a running program yet (no git around the export): %w", reconcile.ErrNotActivatable)
}

// Port returns the unit's current naut port, 0 if it isn't running.
func (h *NautHost) Port(unit string) int {
	for _, st := range h.Sup.Statuses() {
		if st.Name == "unit:"+unit && st.Running {
			return st.Port
		}
	}
	return 0
}

// Health: /api/meta answers and every program has scanned without error.
// Assumption: a program that never scans within HealthWait counts as sick.
// Every program the manifests declare today runs on a task with a scan
// period, so a scan within HealthWait is expected.
func (h *NautHost) Health(ctx context.Context, unit string) error {
	h.mu.Lock()
	h.init()
	client := h.Client
	h.mu.Unlock()
	port := h.Port(unit)
	if port == 0 {
		return errors.New("not running")
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	if err := get(ctx, client, base+"/api/meta", nil); err != nil {
		return err
	}
	var p struct {
		Scans    uint64 `json:"scans"`
		Error    string `json:"error"`
		Programs []struct {
			Task  string `json:"task"`
			Scans uint64 `json:"scans"`
			Error string `json:"error"`
		} `json:"programs"`
	}
	if err := get(ctx, client, base+"/api/program", &p); err != nil {
		return err
	}
	if p.Error != "" || p.Scans == 0 {
		return fmt.Errorf("main program: scans=%d error=%q", p.Scans, p.Error)
	}
	for _, q := range p.Programs {
		if q.Error != "" || q.Scans == 0 {
			return fmt.Errorf("program %s: scans=%d error=%q", q.Task, q.Scans, q.Error)
		}
	}
	return nil
}

func get(ctx context.Context, c *http.Client, url string, into any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	if into == nil {
		io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(into)
}
