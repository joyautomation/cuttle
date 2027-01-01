package twin

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/links"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/serve"
)

const (
	// SavedDir is the folder under the state folder for the loads of CheckSaved. What the units
	// have saved is in it while one runs.
	SavedDir = "saved-check"
	// defaultSave is how long naut may take for its first save, which it makes 2 s after its
	// start, before it builds the screens. With saveEnd it is 20 s at the most for a unit.
	defaultSave = 17 * time.Second
	saveEnd     = 3 * time.Second
	maxDryLog   = 4 << 20
	maxDrySave  = serve.MaxSaved
)

// dryLog keeps what naut says, in memory alone: values are in it. Past maxDryLog it is no use.
type dryLog struct {
	mu   sync.Mutex
	b    bytes.Buffer
	over bool
}

func (l *dryLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.over = l.over || l.b.Len()+len(p) > maxDryLog; !l.over {
		l.b.Write(p)
	}
	return len(p), nil
}

func (l *dryLog) all() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.over {
		return nil
	}
	return bytes.Clone(l.b.Bytes())
}

// CheckSaved says which of unit's saved values the change in exportDir would lose: it runs the
// change as a twin does, with a copy of what the unit has saved, until naut has saved once. It has
// no port and no socket. What it prints, and any error's text, can hold the plant's values: they
// go nowhere, the log gets Cuttle's own words only.
//
// It also says which new initial values the unit won't use. For that the version that runs may
// have to be loaded too, once: that is as long again.
func (m *Manager) CheckSaved(ctx context.Context, h *serve.NautHost, id, unit, exportDir string) serve.DryAnswer {
	a := m.loadSaved(ctx, h, id, unit, exportDir, nil)
	h.AddStays(ctx, &a, unit, exportDir, func(runs string) serve.DryAnswer {
		x, step := m.checkSaved(ctx, h, id, unit, runs, nil)
		if x.Why != "" && ctx.Err() == nil {
			log.Printf("cuttle: %s: the initial values of what the unit runs couldn't be found out: %s%s", id, x.Why, step)
		}
		return *x
	})
	return a
}

// CheckPutBack is CheckSaved with vs, old values of the unit, in the copy: which of them the change
// in exportDir takes, by their Fit. nil: that couldn't be found out.
func (m *Manager) CheckPutBack(ctx context.Context, h *serve.NautHost, id, unit, exportDir string, vs []serve.PutValue) map[string]contract.PutFit {
	var fits func(serve.DryAnswer) map[string]contract.PutFit
	a := m.loadSaved(ctx, h, id, unit, exportDir, func(saved []byte) (b []byte, err error) {
		b, fits, err = serve.DryPutBack(saved, vs, filepath.Join(exportDir, "units", unit))
		return b, err
	})
	if fits == nil {
		return nil
	}
	return fits(a)
}

func (m *Manager) loadSaved(ctx context.Context, h *serve.NautHost, id, unit, exportDir string, with func([]byte) ([]byte, error)) serve.DryAnswer {
	a, step := m.checkSaved(ctx, h, id, unit, exportDir, with)
	if a.Why != "" && ctx.Err() == nil {
		log.Printf("cuttle: %s: what it does to the saved values of a unit couldn't be checked: %s%s", id, a.Why, step)
	}
	return *a
}

func (m *Manager) checkSaved(ctx context.Context, h *serve.NautHost, id, unit, exportDir string, with func([]byte) ([]byte, error)) (*serve.DryAnswer, string) {
	trouble := func(step string) (*serve.DryAnswer, string) {
		return &serve.DryAnswer{Why: contract.SavedTrouble}, ", " + step
	}
	if validName(id) != nil || validName(unit) != nil {
		return trouble("its name")
	}
	saved, known := h.DryBefore(unit, filepath.Join(exportDir, "units", unit))
	if known != nil && !(known.Fresh && with != nil) { // old values can go into a file with nothing in it
		return known, ""
	}
	if with != nil {
		var err error
		if saved, err = with(saved); err != nil {
			return trouble("putting old values in")
		}
	}
	run := &unitRun{dir: filepath.Join(m.StateDir, SavedDir, id, unit)}
	if wipe(run.dir) != nil {
		return trouble("removing an earlier folder")
	}
	defer run.clear(m)
	proj := filepath.Join(run.dir, "project")
	udir := filepath.Join(proj, "units", unit)
	if os.MkdirAll(run.dir, 0o700) != nil || copyTree(filepath.Join(exportDir, "units", unit), udir) != nil ||
		copyTree(filepath.Join(exportDir, "system.yaml"), filepath.Join(proj, "system.yaml")) != nil {
		return trouble("copying the change")
	}
	if links.Prepare(udir, unit, "") != nil {
		return trouble("making the manifest for its links")
	}
	file := filepath.Join(udir, "retain.json")
	if os.RemoveAll(file) != nil || os.WriteFile(file, saved, 0o600) != nil {
		return trouble("copying what it saved")
	}
	naut, err := m.nautPath()
	if err != nil {
		return trouble("finding naut")
	}
	root, err := os.OpenRoot(run.dir) // no link in there leads out of it
	if err != nil {
		return trouble("opening its folder")
	}
	defer root.Close()
	limit, cancel := context.WithTimeout(ctx, cmp.Or(m.saveLimit, defaultSave))
	defer cancel()
	out := &dryLog{}
	run.h, err = m.Runner.Start(limit, sandbox.Spec{
		Profile:   sandbox.Twin,
		Argv:      simArgs(),
		Stdout:    io.Discard,
		Stderr:    out,
		ReadOnly:  []sandbox.Bind{{Src: naut, Dst: NautPath}},
		Env:       map[string]string{"NAUTILUS_ADDR": "127.0.0.1:18080"}, // of its own network, that nobody reaches
		ReadWrite: []sandbox.Bind{{Src: run.dir, Dst: "/scratch"}},
		Dir:       "/scratch/project/units/" + unit,
	})
	if err != nil {
		return trouble("starting the sandbox")
	}
	exited := make(chan struct{})
	go func(h sandbox.Handle) { h.Wait(); close(exited) }(run.h)
	first, why := firstSave(limit, root, exited)
	run.end(m)
	if why != "" {
		return &serve.DryAnswer{Why: why}, ""
	}
	return serve.DryAfter(saved, first, out.all()), ""
}

// firstSave waits for naut's own first save. Its state folder first gets a copy of the file that
// it was given; its save then takes that one's place.
func firstSave(ctx context.Context, root *os.Root, exited <-chan struct{}) (b []byte, why string) {
	var given fs.FileInfo
	for {
		ended := false
		select {
		case <-exited:
			ended = true
		default:
		}
		if fi, err := root.Lstat("state/retain.json"); err == nil && fi.Mode().IsRegular() {
			if given == nil {
				given = fi
			} else if !os.SameFile(given, fi) || !given.ModTime().Equal(fi.ModTime()) {
				if b := readSave(root); b != nil {
					return b, ""
				}
			}
		}
		if ended {
			return nil, contract.SavedEnded
		}
		select {
		case <-ctx.Done():
			return nil, contract.SavedNoSave
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func readSave(root *os.Root) []byte {
	f, err := root.OpenFile("state/retain.json", os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Size() > maxDrySave {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(f, maxDrySave))
	if err != nil || !serve.IsSaved(b) {
		return nil
	}
	return b
}

// unitRun is one load, and its folder.
type unitRun struct {
	dir  string
	h    sandbox.Handle
	left *sandbox.Left
}

// end stops it at once: nothing of it is kept.
func (r *unitRun) end(m *Manager) {
	if r.h == nil {
		return
	}
	r.left, _ = sandbox.End(r.h, 0, cmp.Or(m.stopLimit, saveEnd))
	r.h = nil
}

// clear removes the folder, once nothing can write there any more.
func (r *unitRun) clear(m *Manager) {
	r.end(m)
	if r.left != nil {
		m.leave(&unit{name: filepath.Base(r.dir), scr: r.dir}, r.left)
		return
	}
	if wipe(r.dir) != nil {
		log.Printf("cuttle: a folder of a check of saved values couldn't be removed: %s", r.dir)
	}
	os.Remove(filepath.Dir(r.dir)) // the request's, when it is empty
}

// SweepSaved removes what a Cuttle that was killed left of its checks.
func (m *Manager) SweepSaved() error {
	dir := filepath.Join(m.StateDir, SavedDir)
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	for _, e := range ents {
		if werr := wipe(filepath.Join(dir, e.Name())); err == nil {
			err = werr
		}
	}
	return err
}

// wipe removes dir, also with folders in it that the change made unreadable.
func wipe(dir string) error {
	if os.RemoveAll(dir) == nil {
		return nil
	}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// nautPath is naut's real path: the Bwrap runner binds a tool only without a symlink in it.
func (m *Manager) nautPath() (string, error) {
	naut := m.Naut
	if !filepath.IsAbs(naut) {
		var err error
		if naut, err = exec.LookPath(naut); err != nil {
			return "", err
		}
	}
	if real, err := filepath.EvalSymlinks(naut); err == nil {
		naut = real
	}
	return naut, nil
}
