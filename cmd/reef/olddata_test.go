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
	for _, f := range olddata.Serve {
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
		d := old("serve.lock")
		for _, a := range [][]string{{"add", "--state", d, "--name", "x", "--out", filepath.Join(t.TempDir(), "x")}, {"list", "--state", d}, {"revoke", "--state", d, "--name", "x"}} {
			var out bytes.Buffer
			if code := run(a, &out); code != 1 || !strings.Contains(out.String(), olddata.ErrOld.Error()) {
				t.Errorf("%s %s: %d %s", name, a[0], code, out.String())
			}
		}
		left(name, d)
	}
	d := old("serve.lock")
	if err := instanceConfirm(d, true, strings.NewReader(""), io.Discard); !errors.Is(err, olddata.ErrOld) {
		t.Errorf("instance confirm: %v", err)
	}
	left("instance confirm", d)
	d = old("lock")
	if _, err := newRunner(context.Background(), runnerOpts{State: d, Script: "/bin/true"}); !errors.Is(err, olddata.ErrOld) {
		t.Errorf("runner: %v", err)
	}
	left("runner", d)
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
