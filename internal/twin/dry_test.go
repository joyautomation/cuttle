package twin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/serve"
)

const (
	drySaved = `{"tags":{"SP":71.5,"Old":8.5}}`
	dryLoad  = "sim-only: started from the project's retain.json: 2 tags, 0 instances with retained members, 0 tasks with retained locals\n"
)

// dryRunner is a sandbox whose naut does what the test says, in the folder that it can write to.
type dryRunner struct {
	naut func(scratch string, out io.Writer) (ended bool)
	err  error
	spec sandbox.Spec
	done chan struct{}
	left atomic.Bool // something of it doesn't end
}

func (r *dryRunner) Start(_ context.Context, s sandbox.Spec) (sandbox.Handle, error) {
	r.spec, r.done = s, make(chan struct{})
	if r.err != nil {
		return nil, r.err
	}
	go func() {
		if r.naut(s.ReadWrite[0].Src, s.Stderr) {
			close(r.done)
		}
	}()
	return r, nil
}
func (r *dryRunner) Wait() (int, error)       { <-r.done; return 0, nil }
func (r *dryRunner) Stop(time.Duration) error { return nil }
func (r *dryRunner) Gone() bool               { return !r.left.Load() }

// runningUnit is a host whose unit lift runs, and has saved what is given. Its naut only waits.
func runningUnit(t *testing.T, naut, saved, exportDir string) *serve.NautHost {
	t.Helper()
	if naut == "" {
		naut = filepath.Join(t.TempDir(), "naut")
		if err := os.WriteFile(naut, []byte("#!/bin/sh\nexec sleep 300\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pool, _ := serve.NewPool(19100, 19150)
	sup := serve.NewSupervisor(pool)
	ctx, cancel := context.WithCancel(context.Background())
	h := &serve.NautHost{Naut: naut, StateDir: t.TempDir(), Sup: sup, Ctx: ctx,
		Export: func(_ context.Context, _, dir string) error { return copyTree(exportDir, dir) }}
	t.Cleanup(func() { h.StopAll(); sup.StopAll(); cancel() })
	os.MkdirAll(filepath.Join(h.StateDir, "retain"), 0o700)
	if err := os.WriteFile(filepath.Join(h.StateDir, "retain", "lift.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.Start(ctx, "lift", "c1"); err != nil {
		t.Fatal(err)
	}
	return h
}

func dryExport(t *testing.T, manifest string) string {
	d := export(t)
	os.WriteFile(filepath.Join(d, "units", "lift", "nautilus.yaml"), []byte(manifest), 0o644)
	return d
}

// nautSave writes a save as naut does, the copy of what it was given too: beside it, and then in its
// place at once. A file that is seen while it is written would count as naut's own save.
func nautSave(st, b string) {
	os.WriteFile(filepath.Join(st, "retain.json.tmp"), []byte(b), 0o600)
	os.Rename(filepath.Join(st, "retain.json.tmp"), filepath.Join(st, "retain.json"))
}

// saves is naut: it takes the project's file into its state folder, and then its own save takes
// that one's place.
func saves(say, first string) func(string, io.Writer) bool {
	return func(scratch string, out io.Writer) bool {
		st := filepath.Join(scratch, "state")
		os.MkdirAll(st, 0o700)
		b, _ := os.ReadFile(filepath.Join(scratch, "project", "units", "lift", "retain.json"))
		if string(b) != drySaved {
			return true // it didn't get what the unit has saved
		}
		nautSave(st, string(b))
		io.WriteString(out, say)
		time.Sleep(100 * time.Millisecond)
		nautSave(st, first)
		return false
	}
}

// logged is what Cuttle's log gets during the test.
func logged(t *testing.T) *bytes.Buffer {
	var b bytes.Buffer
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &b
}

func TestCheckSaved(t *testing.T) {
	const keeps = "name: lift\nretain: {}\n"
	secret := filepath.Join(t.TempDir(), "retain.json") // the name that is looked for
	os.WriteFile(secret, []byte(`{"tags":{"SP":71.5,"Old":8.5}}`), 0o600)
	said := "71.5 is what the plant has\n"
	for name, c := range map[string]struct {
		naut  func(string, io.Writer) bool
		err   error
		why   string
		lines string
	}{
		"fits":                      {naut: saves(said+dryLoad, drySaved)},
		"removed":                   {naut: saves(said+dryLoad, `{"tags":{"SP":71.5}}`), lines: contract.LostGone + " Old"},
		"ends":                      {naut: func(_ string, out io.Writer) bool { io.WriteString(out, said); return true }, why: contract.SavedEnded},
		"ends right after its save": {naut: func(s string, out io.Writer) bool { saves(said+dryLoad, drySaved)(s, out); return true }},
		"never saves": {naut: func(s string, out io.Writer) bool {
			os.MkdirAll(filepath.Join(s, "state"), 0o700)
			nautSave(filepath.Join(s, "state"), drySaved)
			io.WriteString(out, said+dryLoad)
			return false
		}, why: contract.SavedNoSave},
		"another file":     {naut: saves(said, drySaved), why: contract.SavedNotLoaded},
		"says too much":    {naut: saves(dryLoad+strings.Repeat("71.5\n", maxDryLog/5), drySaved), why: contract.SavedNotLoaded},
		"no sandbox":       {err: errors.New("71.5: no sandbox"), why: contract.SavedTrouble},
		"a link leads out": {naut: linked(said+dryLoad, secret), why: contract.SavedNoSave},
	} {
		t.Run(name, func(t *testing.T) {
			exp := dryExport(t, keeps)
			h := runningUnit(t, "", drySaved, exp)
			out := logged(t)
			r := &dryRunner{naut: c.naut, err: c.err}
			m := &Manager{Runner: r, Naut: "/nonexistent/naut", StateDir: t.TempDir(), saveLimit: time.Second}
			a := m.CheckSaved(context.Background(), h, "r-1", "lift", exp)
			var lines []string
			for _, l := range a.Lines {
				lines = append(lines, l.Kind+" "+strings.Join(l.Names, " "))
			}
			if a.Quiet || a.Why != c.why || strings.Join(lines, "; ") != c.lines {
				t.Errorf("%+v", a)
			}
			// What the sandbox prints, and any error, stays here.
			if s := out.String(); strings.Contains(s, "71.5") || strings.Contains(s, "Old") || (c.why != "") != strings.Contains(s, "couldn't be checked: "+c.why) {
				t.Errorf("the log says %q", s)
			}
			if ents, _ := os.ReadDir(filepath.Join(m.StateDir, SavedDir)); len(ents) != 0 {
				t.Errorf("left behind: %v", ents)
			}
			if b, _ := os.ReadFile(filepath.Join(h.StateDir, "retain", "lift.json")); string(b) != drySaved {
				t.Errorf("the unit's saved file is now %s", b)
			}
			s := r.spec
			if s.Profile != sandbox.Twin || len(s.Forwards) != 0 || s.Stdout != io.Discard || !slices.Contains(s.Argv, "--sim-only") ||
				!slices.Contains(s.Argv, "--retain-from-project") || len(s.ReadWrite) != 1 || !strings.HasPrefix(s.ReadWrite[0].Src, filepath.Join(m.StateDir, SavedDir)) {
				t.Errorf("%+v", s)
			}
		})
	}
}

// The unit has nothing saved: the old values alone are loaded, and one that doesn't fit is seen.
func TestCheckPutBackOfAUnitThatSavesNothing(t *testing.T) {
	h := runningUnit(t, "", drySaved, dryExport(t, "name: lift\n"))
	file := filepath.Join(h.StateDir, "retain", "lift.json")
	for i := 0; ; i++ { // it is set aside once the unit's process runs
		if _, err := os.Lstat(file); errors.Is(err, os.ErrNotExist) {
			break
		} else if i == 1000 {
			t.Fatal("the saved file is still there")
		}
		time.Sleep(5 * time.Millisecond)
	}
	given := ""
	r := &dryRunner{naut: func(scratch string, out io.Writer) bool {
		b, _ := os.ReadFile(filepath.Join(scratch, "project", "units", "lift", "retain.json"))
		given = string(b)
		st := filepath.Join(scratch, "state")
		os.MkdirAll(st, 0o700)
		nautSave(st, string(b))
		io.WriteString(out, dryLoad)
		time.Sleep(100 * time.Millisecond)
		nautSave(st, `{"tags":{"SP":71.5}}`)
		return false
	}}
	m := &Manager{Runner: r, Naut: "/nonexistent/naut", StateDir: t.TempDir(), saveLimit: 5 * time.Second}
	put := func(name, was string) serve.PutValue {
		return serve.PutValue{Name: name, Place: []string{"tags", name}, Was: json.RawMessage(was)}
	}
	fits := m.CheckPutBack(context.Background(), h, "r-1", "lift", dryExport(t, "name: lift\nretain: {}\n"), []serve.PutValue{put("SP", "71.5"), put("Old", "8.5")})
	takes := 0
	for _, f := range fits {
		if f.Takes {
			takes++
		}
	}
	if len(fits) != 2 || takes != 1 || !strings.Contains(given, "71.5") || !strings.Contains(given, "8.5") {
		t.Errorf("%+v, given %s", fits, given)
	}
	given = ""
	if a := m.CheckSaved(context.Background(), h, "r-1", "lift", dryExport(t, "name: lift\nretain: {}\n")); !a.Fresh || a.Why != "" || given != "" {
		t.Errorf("without old values there is nothing to load: %+v, given %s", a, given)
	}
}

// linked puts a link to a file outside in the place of naut's save.
func linked(say, to string) func(string, io.Writer) bool {
	return func(scratch string, out io.Writer) bool {
		saves(say, "{")(scratch, out)
		st := filepath.Join(scratch, "state")
		os.Rename(st, st+"2")
		os.Symlink(filepath.Dir(to), st)
		os.Symlink(to, filepath.Join(scratch, "retain.json"))
		return false
	}
}

// An approval doesn't wait for it, and nothing is said of a check that was cut short.
func TestCheckSavedIsCutShort(t *testing.T) {
	exp := dryExport(t, "name: lift\nretain: {}\n")
	h := runningUnit(t, "", drySaved, exp)
	out := logged(t)
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{Runner: &dryRunner{naut: func(string, io.Writer) bool { cancel(); return false }}, Naut: "/nonexistent/naut", StateDir: t.TempDir()}
	begun := time.Now()
	m.CheckSaved(ctx, h, "r-1", "lift", exp)
	if took := time.Since(begun); took > 2*time.Second || out.Len() != 0 {
		t.Errorf("took %s, log %q", took, out)
	}
}

// What doesn't end holds nobody up, and its folder goes once it has.
func TestCheckSavedLeavesWhatDoesNotEnd(t *testing.T) {
	exp := dryExport(t, "name: lift\nretain: {}\n")
	h := runningUnit(t, "", drySaved, exp)
	logged(t)
	r := &dryRunner{naut: func(s string, out io.Writer) bool {
		locked := filepath.Join(s, "locked")
		os.MkdirAll(filepath.Join(locked, "in"), 0o700)
		os.Chmod(locked, 0)
		return saves(dryLoad, drySaved)(s, out)
	}}
	r.left.Store(true)
	m := &Manager{Runner: r, Naut: "/nonexistent/naut", StateDir: t.TempDir(), stopLimit: 100 * time.Millisecond}
	if a := m.CheckSaved(context.Background(), h, "r-1", "lift", exp); a.Why != "" {
		t.Errorf("%+v", a)
	}
	if _, err := os.Stat(filepath.Join(m.StateDir, SavedDir, "r-1", "lift")); err == nil {
		t.Error("its folder is in the way of the next check")
	}
	if ents, _ := os.ReadDir(filepath.Join(m.StateDir, SavedDir, "r-1")); len(ents) != 1 {
		t.Errorf("%v", ents)
	}
	// It has ended: all of it goes, also a folder that the change locked.
	r.left.Store(false)
	for begun := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if ents, _ := os.ReadDir(filepath.Join(m.StateDir, SavedDir, "r-1")); len(ents) == 0 {
			break
		}
		if time.Since(begun) > 5*time.Second {
			t.Fatal("what was left of it stays")
		}
	}
}

func TestSweepSaved(t *testing.T) {
	m := &Manager{StateDir: t.TempDir()}
	if err := m.SweepSaved(); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(m.StateDir, SavedDir, "r-1", "lift", "project", "locked")
	os.MkdirAll(locked, 0o700)
	os.WriteFile(filepath.Join(locked, "retain.json"), []byte(drySaved), 0o600)
	os.Chmod(locked, 0)
	if err := m.SweepSaved(); err != nil {
		t.Fatal(err)
	}
	if ents, err := os.ReadDir(filepath.Join(m.StateDir, SavedDir)); err != nil || len(ents) != 0 {
		t.Fatalf("%v %v", ents, err)
	}
}
