package instance

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/serve"
)

// The status, which the front page reads, holds what the host says of a unit's saved values.
func TestStatusSaysWhatOfTheSavedValuesIsNotCopied(t *testing.T) {
	dir := t.TempDir()
	naut := filepath.Join(dir, "naut")
	if err := os.WriteFile(naut, []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	export := func(_ context.Context, _, dst string) error {
		u := filepath.Join(dst, "units", "u")
		if err := os.MkdirAll(u, 0o700); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(u, "nautilus.yaml"), []byte("name: u\nretain: {}\n"), 0o600)
	}
	pool, _ := serve.NewPool(18900, 18950)
	sup := serve.NewSupervisor(pool)
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); sup.StopAll() }()
	h := &serve.NautHost{Naut: naut, StateDir: filepath.Join(dir, "state"), Export: export, Sup: sup, Ctx: ctx}
	i := &Instance{Nauts: h, Rec: &reconcile.Reconciler{Host: h, Instance: "dev-1"}}
	status := func() (nc *contract.NotCopied, kept []contract.KeptValues) {
		t.Helper()
		st := i.Status(ctx)
		if len(st.Units) != 1 {
			t.Fatalf("%+v", st.Units)
		}
		return st.Units[0].NotCopied, st.Units[0].Kept
	}
	if err := h.Start(ctx, "u", "c1"); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(h.StateDir, "exports", "*", "units", "u"))
	if len(files) != 1 {
		t.Fatalf("%v", files)
	}
	if err := os.WriteFile(filepath.Join(files[0], "retain.json"), make([]byte, serve.MaxSaved+1), 0o600); err != nil {
		t.Fatal(err)
	}
	h.SaveRetain()
	if nc, kept := status(); nc == nil || nc.Why != contract.NotCopiedTooBig || kept != nil {
		t.Fatalf("running: %+v %+v", nc, kept)
	}
	if err := h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	if err := h.Start(ctx, "u", "c1"); err != nil {
		t.Fatal(err)
	}
	if nc, kept := status(); nc != nil || len(kept) != 1 {
		t.Errorf("after the next start: %+v %+v", nc, kept)
	}
}
