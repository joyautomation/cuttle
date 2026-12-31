package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/instance"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/serve"
	"github.com/joyautomation/cuttle/internal/twin"
)

// The card has a line for a unit that could lose something, and none for one that couldn't.
func TestSavedChecksSaysWhatItIsAbout(t *testing.T) {
	pool, _ := serve.NewPool(19300, 19350)
	sup := serve.NewSupervisor(pool)
	ctx, cancel := context.WithCancel(context.Background())
	naut := filepath.Join(t.TempDir(), "naut")
	os.WriteFile(naut, []byte("#!/bin/sh\nexec sleep 300\n"), 0o755)
	change := t.TempDir()
	os.MkdirAll(filepath.Join(change, "units", "lift"), 0o755)
	os.WriteFile(filepath.Join(change, "units", "lift", "nautilus.yaml"), []byte("name: lift\nretain: { file: ./retain.json }\n"), 0o644)
	os.WriteFile(filepath.Join(change, "system.yaml"), []byte("version: 1\ninstances: [{name: a}, {name: b}]\nassign: [{unit: lift, on: a}, {unit: tank, on: b}]\nroles: [{role: builder, on: a}]\n"), 0o644)
	h := &serve.NautHost{Naut: naut, StateDir: t.TempDir(), Sup: sup, Ctx: ctx,
		Export: func(_ context.Context, _, dir string) error { return os.CopyFS(dir, os.DirFS(change)) }}
	t.Cleanup(func() { h.StopAll(); sup.StopAll(); cancel() })
	if err := h.Start(ctx, "lift", "c1"); err != nil {
		t.Fatal(err)
	}
	s := savedChecks{&instance.Instance{Nauts: h, Twins: &twin.Manager{StateDir: t.TempDir()}, Rec: &reconcile.Reconciler{Instance: "a"}}}
	if us, err := s.Wants("c1"); err != nil || !slices.Equal(us, []string{"lift"}) {
		t.Errorf("the units here: %v %v", us, err)
	}
	if _, ok := s.Has("lift"); ok {
		t.Error("nothing saved, and it says that something is")
	}
	if c, vs, _, ok := s.Check(ctx, "r-1", "lift", change); ok {
		t.Errorf("nothing saved: %+v %v", c, vs)
	}
	os.MkdirAll(filepath.Join(h.StateDir, "retain"), 0o700)
	os.WriteFile(filepath.Join(h.StateDir, "retain", "lift.json"), []byte(`{"tags":{"SP":71.5}}`), 0o600)
	if why, ok := s.Has("lift"); !ok || why != "" {
		t.Errorf("something saved: %q %v", why, ok)
	}
	none := func([]contract.LostList) (int, error) { return -1, nil }
	if err := s.KeepPutBack(ctx, "lift", "r-1", time.Now(), []func([]contract.LostList) (int, error){none}, nil, []string{"x"}); err != builder.ErrPutChanged {
		t.Errorf("a tick that isn't offered: %v", err)
	}
	fails := func([]contract.LostList) (int, error) { return 0, errors.New("git") }
	if err := s.KeepPutBack(ctx, "lift", "r-1", time.Now(), []func([]contract.LostList) (int, error){fails}, nil, []string{"x"}); err == nil || err == builder.ErrPutChanged {
		t.Errorf("git's trouble: %v", err)
	}
	if fits := s.Fits(ctx, "r-1", "lift", change, fails); fits != nil {
		t.Errorf("git's trouble, and it knows what fits: %v", fits)
	}
	if c, _, _, ok := s.Check(ctx, "r-1", "lift", change); !ok || c.Unit != "lift" || c.Why != contract.SavedNotLoaded {
		t.Errorf("something saved: %+v %v", c, ok)
	}
}

// Nobody chooses by the beginning of a value.
func TestSavedChecksGivesACutValueNoTick(t *testing.T) {
	long := []byte(`"` + strings.Repeat("x", 4000) + `"`)
	for name, c := range map[string]struct {
		was, now []byte
		tick     bool
	}{
		"both short":      {[]byte("71.5"), []byte("62"), true},
		"nothing now":     {[]byte("71.5"), nil, true},
		"the old one cut": {long, []byte("62"), false},
		"the new one cut": {[]byte("71.5"), long, false},
	} {
		v := serve.WasLost{Now: c.now, Tick: "t", Fit: "f"}
		v.Was = c.was
		if x := revertedValue(v); (x.Tick == "t") != c.tick || (x.Fit == "f") != c.tick || x.Cut == c.tick {
			t.Errorf("%s: tick %q, fit %q, cut %v", name, x.Tick, x.Fit, x.Cut)
		}
	}
}

// The same of a new initial value: the tick is there only when both values are shown in full.
func TestACutValueCannotBeSetToItsInitialValue(t *testing.T) {
	long := []byte(`"` + strings.Repeat("x", 4000) + `"`)
	for name, c := range map[string]struct {
		was, init []byte
		tick      bool
	}{"both whole": {[]byte("70"), []byte("75"), true}, "the saved one cut": {long, []byte("75"), false}, "the new one cut": {[]byte("70"), long, false}} {
		v := cardValues([]serve.LostValue{{Kind: contract.StaysValue, What: "tag", Name: "SP", Was: c.was, Started: c.init, Tick: "t"}})[0]
		if (v.Tick != "") != c.tick || v.What != "tag" {
			t.Errorf("%s: %q %q", name, v.What, v.Tick)
		}
	}
}

// A crash of the unit's process within one run can set what is saved aside: that is the same run with
// another count behind it.
func TestSavedChecksRunSaysWhatWasSetAside(t *testing.T) {
	pool, err := serve.NewPool(18760, 18769)
	if err != nil {
		t.Fatal(err)
	}
	sup := serve.NewSupervisor(pool)
	ctx, cancel := context.WithCancel(context.Background())
	crash := filepath.Join(t.TempDir(), "crash")
	naut := filepath.Join(t.TempDir(), "naut")
	os.WriteFile(naut, []byte("#!/bin/sh\nwhile [ ! -e '"+crash+"' ]; do sleep 0.05; done\nrm '"+crash+"'\nexit 1\n"), 0o755)
	repo := t.TempDir()
	os.MkdirAll(filepath.Join(repo, "units", "lift"), 0o755)
	os.WriteFile(filepath.Join(repo, "units", "lift", "nautilus.yaml"), []byte("name: lift\n"), 0o644)
	h := &serve.NautHost{Naut: naut, StateDir: t.TempDir(), Sup: sup, Ctx: ctx,
		Export: func(_ context.Context, _, dir string) error { return os.CopyFS(dir, os.DirFS(repo)) }}
	t.Cleanup(func() { h.StopAll(); sup.StopAll(); cancel() })
	if err := h.Start(ctx, "lift", "c1"); err != nil {
		t.Fatal(err)
	}
	s := savedChecks{&instance.Instance{Nauts: h}}
	first, commit, _ := s.Run("lift")
	root, ok := strings.CutSuffix(first, "#0")
	if !ok || root == "" || commit != "c1" {
		t.Fatalf("%q on %q", first, commit)
	}
	saved := filepath.Join(h.StateDir, "retain", "lift.json")
	os.MkdirAll(filepath.Dir(saved), 0o700)
	os.WriteFile(saved, []byte(`{"tags":{"SP":71.5}}`), 0o600)
	os.WriteFile(crash, nil, 0o600)
	for range 200 {
		if run, _, _ := s.Run("lift"); run != first {
			if run != root+"#1" {
				t.Errorf("%q, then %q", first, run)
			}
			if _, err := os.Stat(saved); !os.IsNotExist(err) {
				t.Errorf("the file is there: %v", err)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error("nothing was set aside")
}
