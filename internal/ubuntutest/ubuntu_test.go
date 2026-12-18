// Package ubuntutest runs the real gate on an Ubuntu whose limit on user
// namespaces is on, after the setup (internal/sandbox/ubuntu-setup.sh). It is
// a package of its own because internal/gate's tests run in a user namespace
// (internal/testns), where the copy of bubblewrap doesn't look like root's.
// Only CI's job "ubuntu-limit" runs it.
package ubuntutest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/gate"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

func TestGateRunsAUnitWithTheLimitOn(t *testing.T) {
	if os.Getenv("CUTTLE_TEST_UBUNTU_LIMIT") != "1" {
		t.Skip("only for CI's job with Ubuntu's limit on")
	}
	if b, err := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns"); err != nil || strings.TrimSpace(string(b)) != "1" {
		t.Fatalf("the limit isn't on: %q %v", b, err)
	}
	naut, err := filepath.EvalSymlinks(os.Getenv("CUTTLE_TEST_NAUT"))
	if err != nil {
		t.Fatal("CUTTLE_TEST_NAUT:", err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exp := filepath.Join(root, "export")
	write := func(name, body string) {
		p := filepath.Join(exp, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const manifest = "name: u\ntasks:\n  - { program: main.st, scan: 100ms }\n"
	write("system.yaml", "version: 1\ninstances: [{name: a}]\nassign: [{unit: good, on: a}, {unit: bad, on: a}]\n")
	write("units/good/nautilus.yaml", manifest)
	write("units/good/main.st", "PROGRAM Main\nVAR x : BOOL; END_VAR\nx := TRUE;\nEND_PROGRAM\n")
	write("units/bad/nautilus.yaml", manifest)
	write("units/bad/main.st", "PROGRAM Main\nVAR x : BOOL; END_VAR\nx := nothing_by_this_name;\nEND_PROGRAM\n")
	g := &gate.Gate{Naut: naut, Runner: &sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true},
		Scratch: filepath.Join(root, "scratch"), Timeout: 3 * time.Minute}
	// The bad unit shows that naut ran and its answer counts.
	for unit, want := range map[string]bool{"good": true, "bad": false} {
		st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{unit}, Changed: []string{"units/" + unit + "/main.st"}})
		if err != nil {
			t.Fatalf("%s: %v", unit, err)
		}
		ok := len(st) > 0
		for _, s := range st {
			ok = ok && s.OK
		}
		if ok != want {
			t.Errorf("%s: passed = %v, want %v: %+v", unit, ok, want, st)
		}
	}
}
