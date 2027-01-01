package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/olddata"
)

// Every command that takes a state folder refuses one of the old name, and leaves its mode and files alone.
func TestOldStateFolderIsRefused(t *testing.T) {
	old := func(file string) string {
		d := t.TempDir()
		if err := errors.Join(os.WriteFile(filepath.Join(d, file), []byte("{}"), 0o600), os.Chmod(d, 0o755)); err != nil {
			t.Fatal(err)
		}
		return d
	}
	left := func(what, d string) {
		t.Helper()
		ents, err := os.ReadDir(d)
		fi, serr := os.Stat(d)
		if err != nil || serr != nil || len(ents) != 1 || fi.Mode().Perm() != 0o755 {
			t.Errorf("%s: the folder has %v, mode %v", what, ents, fi.Mode())
		}
	}
	all := []string{"serve.lock", "runners.json", "services.json", "pats.json", "instances.json", "lock"}
	for _, f := range all { // a runner's too: a command can be given the wrong folder
		d := old(f)
		if _, _, err := openState(d); !errors.Is(err, olddata.ErrOld) {
			t.Errorf("openState, %s: %v", f, err)
		}
		left("openState", d)
	}
	cmds := map[string]func(args []string, out io.Writer) int{
		"runner-token":   func(a []string, out io.Writer) int { return runnerToken(a, out, out) },
		"service-token":  func(a []string, out io.Writer) int { return serviceToken(a, out, out) },
		"instance-token": func(a []string, out io.Writer) int { return instanceToken(a, out, out) },
		"pat":            func(a []string, out io.Writer) int { return pat(a, out, out) },
	}
	for name, run := range cmds {
		for _, f := range []string{"serve.lock", "lock"} {
			d := old(f)
			for _, a := range [][]string{{"add", "--state", d, "--name", "x", "--out", filepath.Join(t.TempDir(), "x")}, {"list", "--state", d}, {"revoke", "--state", d, "--name", "x"}} {
				var out bytes.Buffer
				if code := run(a, &out); code != 1 || !strings.Contains(out.String(), olddata.ErrOld.Error()) {
					t.Errorf("%s %s: %d %s", name, a[0], code, out.String())
				}
			}
			left(name, d)
		}
		d := t.TempDir()
		var out bytes.Buffer
		if code := run([]string{"list", "--state", d}, &out); code != 0 {
			t.Errorf("%s list: %d %s", name, code, out.String())
		}
		if ents, err := os.ReadDir(d); err != nil || len(ents) != 0 {
			t.Errorf("%s list wrote: %v %v", name, ents, err)
		}
	}
	d := old("serve.lock")
	if err := instanceConfirm(d, true, strings.NewReader(""), io.Discard); !errors.Is(err, olddata.ErrOld) {
		t.Errorf("instance confirm: %v", err)
	}
	left("instance confirm", d)
	if err := instanceLetGo(d, "ann", true, strings.NewReader(""), io.Discard); !errors.Is(err, olddata.ErrOld) {
		t.Errorf("instance let-go: %v", err)
	}
	left("instance let-go", d)
	for _, f := range all {
		d := old(f)
		if _, err := newRunner(context.Background(), runnerOpts{State: d, Script: "/bin/true"}); !errors.Is(err, olddata.ErrOld) {
			t.Errorf("runner, %s: %v", f, err)
		}
		left("runner", d)
	}
}

// A new folder is Reef's from its first moment, so what a stop left behind is opened again.
func TestNewStateFolderOpensAgain(t *testing.T) {
	d := filepath.Join(t.TempDir(), "s")
	for range 2 {
		_, lock, err := openState(d)
		if err != nil {
			t.Fatal(err)
		}
		lock.Close()
	}
}
