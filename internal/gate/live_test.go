package gate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// TestLiveGate runs the real gate in the real bwrap sandbox on a project.
// LIVE_SRC is a unit directory and LIVE_NAUT a naut; without them it takes
// examples/lift-station of CUTTLE_TEST_NAUT_SRC and CUTTLE_TEST_NAUT.
func TestLiveGate(t *testing.T) {
	src, naut := os.Getenv("LIVE_SRC"), os.Getenv("LIVE_NAUT")
	if at := os.Getenv("CUTTLE_TEST_NAUT_SRC"); src == "" && at != "" {
		src = filepath.Join(at, "examples", "lift-station")
	}
	if naut == "" {
		naut = os.Getenv("CUTTLE_TEST_NAUT")
	}
	if src == "" || naut == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT or CUTTLE_TEST_NAUT_SRC is not set")
		}
		t.Skip("set CUTTLE_TEST_NAUT and CUTTLE_TEST_NAUT_SRC to run the gate on a real unit")
	}
	root := t.TempDir()
	exp := filepath.Join(root, "export")
	os.MkdirAll(filepath.Join(exp, "units"), 0o755)
	if out, err := exec.Command("cp", "-r", src, filepath.Join(exp, "units", "lift")).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n"), 0o644)
	g := &Gate{Naut: naut, Runner: &sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true}, Scratch: filepath.Join(root, "scratch"), Timeout: 3 * time.Minute}
	st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{"lift"}, Changed: []string{"units/lift/sim.st", "system.yaml"}})
	if err != nil {
		t.Fatal(err)
	}
	if !allOK(st) {
		t.Error("the gate failed a sound project")
	}
	for _, s := range st {
		t.Logf("%s %s ok=%v", s.Unit, s.Step, s.OK)
		for i, d := range s.Diagnostics {
			if i < 4 {
				t.Logf("   %s %s %.150s", d.Severity, d.ID, d.Message)
			}
		}
	}
}
