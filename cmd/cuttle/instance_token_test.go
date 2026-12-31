package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/runner"
	"github.com/joyautomation/cuttle/internal/runnertoken"
)

func TestInstanceTokenCLI(t *testing.T) {
	state, dir := t.TempDir(), t.TempDir()
	var o, e bytes.Buffer
	run := func(args ...string) int {
		o.Reset()
		e.Reset()
		return instanceToken(args, &o, &e)
	}
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if code := run("add", "--state", state, "--name", "plc-2", "--out", a); code != 0 {
		t.Fatalf("add: %d %s", code, e.String())
	}
	tok, err := runner.ReadInstanceTokenFile(a) // as the instance reads it
	if err != nil || strings.Contains(o.String()+e.String(), tok) {
		t.Fatalf("%v, or the token is printed", err)
	}
	if kept, _ := os.ReadFile(filepath.Join(state, runnertoken.InstanceFileName)); strings.Contains(string(kept), tok) {
		t.Error("the token itself is kept")
	}
	if code := run("add", "--state", state, "--name", "plc-2", "--out", b); code != 1 || !strings.Contains(e.String(), "revoke it first") {
		t.Errorf("a second one: %d %s", code, e.String())
	}
	if code := run("revoke", "--state", state, "--name", "plc-2"); code != 0 {
		t.Errorf("revoke: %d %s", code, e.String())
	}
	if code := run("add", "--state", state, "--name", "plc-2", "--out", b); code != 0 {
		t.Errorf("add again: %d %s", code, e.String())
	}
	if code := run("list", "--state", state); code != 0 || strings.Count(o.String(), "plc-2") != 2 {
		t.Errorf("list: %d %s", code, o.String())
	}
	// The right to requests is asked for by name, and the list shows who has it.
	if code := run("add", "--state", state, "--name", "plc-4", "--requests", "--out", filepath.Join(dir, "d")); code != 0 || !strings.Contains(o.String(), "20 a day") {
		t.Errorf("add --requests: %d %s %s", code, o.String(), e.String())
	}
	run("list", "--state", state)
	for _, l := range strings.Split(o.String(), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] != "INSTANCE" && (f[1] == "yes") != (f[0] == "plc-4") {
			t.Errorf("the list: %s", l)
		}
	}
	reg := runnertoken.OpenInstanceRegistry(state)
	if _, err := reg.Lookup(tok); err == nil || !reg.Named("plc-2") || reg.Named("plc-3") {
		t.Errorf("the registry: %v", err)
	}
	for _, args := range [][]string{{}, {"make"}, {"add", "--state", state}, {"add", "--state", state, "--name", "x"}, {"revoke", "--state", state}, {"list"}, {"list", "--state", state, "x"}} {
		if code := run(args...); code != 2 {
			t.Errorf("%v: %d", args, code)
		}
	}
	os.Mkdir(filepath.Join(state, "follow"), 0o700)
	if code := run("add", "--state", state, "--name", "plc-3", "--out", filepath.Join(dir, "c")); code != 2 || !strings.Contains(e.String(), "on the builder") {
		t.Errorf("on an instance: %d %s", code, e.String())
	}
}
