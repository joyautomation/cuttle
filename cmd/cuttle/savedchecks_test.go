package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/instance"
	"github.com/joyautomation/cuttle/internal/serve"
	"github.com/joyautomation/cuttle/internal/twin"
)

// The card has a line for a unit that could lose something, and none for one that couldn't.
func TestSavedChecksSaysWhatItIsAbout(t *testing.T) {
	pool, _ := serve.NewPool(18700, 18750)
	sup := serve.NewSupervisor(pool)
	ctx, cancel := context.WithCancel(context.Background())
	naut := filepath.Join(t.TempDir(), "naut")
	os.WriteFile(naut, []byte("#!/bin/sh\nexec sleep 300\n"), 0o755)
	change := t.TempDir()
	os.MkdirAll(filepath.Join(change, "units", "lift"), 0o755)
	os.WriteFile(filepath.Join(change, "units", "lift", "nautilus.yaml"), []byte("name: lift\nretain: { file: other.json }\n"), 0o644)
	h := &serve.NautHost{Naut: naut, StateDir: t.TempDir(), Sup: sup, Ctx: ctx,
		Export: func(_ context.Context, _, dir string) error { return os.CopyFS(dir, os.DirFS(change)) }}
	t.Cleanup(func() { h.StopAll(); sup.StopAll(); cancel() })
	if err := h.Start(ctx, "lift", "c1"); err != nil {
		t.Fatal(err)
	}
	s := savedChecks{&instance.Instance{Nauts: h, Twins: &twin.Manager{StateDir: t.TempDir()}}}
	if c, vs, ok := s.Check(ctx, "r-1", "lift", change); ok {
		t.Errorf("nothing saved: %+v %v", c, vs)
	}
	os.MkdirAll(filepath.Join(h.StateDir, "retain"), 0o700)
	os.WriteFile(filepath.Join(h.StateDir, "retain", "lift.json"), []byte(`{"tags":{"SP":71.5}}`), 0o600)
	if c, _, ok := s.Check(ctx, "r-1", "lift", change); !ok || c.Unit != "lift" || c.Why != contract.SavedNotLoaded {
		t.Errorf("something saved: %+v %v", c, ok)
	}
}
