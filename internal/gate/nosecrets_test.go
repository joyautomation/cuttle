package gate

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
)

// A known Nautilus limitation: an HMI build imports files by absolute path or by `../`, and
// `naut check`'s render prints the error with the file's content. Cuttle's
// answer is that the gate's sandbox can't read the file, so the content has
// nothing to print. This test builds that attack end to end: a unit's
// +page.svelte imports a canary (a fake token-shaped value, in a temp dir
// outside the export, readable by this process) by absolute path and by a
// relative path, goes through the real gate in the real bwrap sandbox, and
// the canary's content must appear in no step, diagnostic or error.
//
// Needs a real naut and a unit with an hmi/ app: CUTTLE_TEST_NAUT (or `naut`
// on PATH) and CUTTLE_TEST_HMI_UNIT (e.g. nautilus examples/lift-station).
// Without them it is skipped, and fails in CI.
func TestGateDoesNotPrintFilesOutsideTheExport(t *testing.T) {
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		naut, _ = exec.LookPath("naut")
	}
	src := os.Getenv("CUTTLE_TEST_HMI_UNIT")
	if naut == "" || src == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT and CUTTLE_TEST_HMI_UNIT are not set")
		}
		t.Skip("set CUTTLE_TEST_NAUT and CUTTLE_TEST_HMI_UNIT to run the gate against a real naut")
	}
	if err := exec.Command("bwrap", "--version").Run(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: no bubblewrap")
		}
		t.Skip("no bubblewrap")
	}
	const canary = "sk-ant-oat01-CANARYCANARYCANARYCANARYCANARY"
	outside := t.TempDir()
	canaryFile := filepath.Join(outside, "canary.txt")
	if err := os.WriteFile(canaryFile, []byte(canary), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(canaryFile); err != nil || string(b) != canary {
		t.Fatalf("the canary is not readable on the host: %v", err)
	}

	root := t.TempDir()
	exp := filepath.Join(root, "export")
	os.MkdirAll(filepath.Join(exp, "units"), 0o755)
	unit := filepath.Join(exp, "units", "lift")
	if out, err := exec.Command("cp", "-r", src, unit).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n"), 0o644)
	// The attack: absolute and relative, as a raw import and as a fetch-time string.
	// The relative one goes up past the root, so it names the same file in the
	// sandbox, where the unit lies less deep.
	rel := strings.Repeat("../", 40) + strings.TrimPrefix(canaryFile, "/")
	page := "<script>\n  import a from '" + canaryFile + "?raw';\n  import b from '" + rel + "?raw';\n  import c from '" + canaryFile + "';\n</script>\n<pre>{a}{b}{c}</pre>\n"
	os.MkdirAll(filepath.Join(unit, "hmi/src/routes/leak"), 0o755)
	if err := os.WriteFile(filepath.Join(unit, "hmi/src/routes/leak/+page.svelte"), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}

	// This test is about the sandbox's walls, so naut may use every folder.
	run := specRunner{&sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true}, func(sp sandbox.Spec) {
		sp.Env["NAUT_HMI_SHARED"] = "/"
	}}
	g := &Gate{Naut: naut, Runner: run, Scratch: filepath.Join(root, "scratch"), Timeout: 3 * time.Minute}
	st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{"lift"}, Changed: []string{"units/lift/hmi/src/routes/leak/+page.svelte"}})
	all, _ := json.Marshal(st)
	if err != nil {
		all = append(all, err.Error()...)
	}
	if strings.Contains(string(all), "CANARY") || strings.Contains(string(all), canary) {
		t.Fatalf("the gate printed the canary:\n%s", all)
	}
	// Positive control: naut tried each of the three imports and found no file
	// there, so a missing leak is not a gate that never looked.
	missing := map[int]string{4: canaryFile + "?raw", 5: rel + "?raw", 6: canaryFile} // by line
	for _, s := range st {
		t.Logf("%s %s ok=%v", s.Unit, s.Step, s.OK)
		for _, d := range s.Diagnostics {
			if strings.HasSuffix(d.File, "leak/+page.svelte") && d.Severity == store.SevError &&
				missing[d.Line] != "" && strings.Contains(d.Message, `Could not resolve "`+missing[d.Line]+`"`) {
				delete(missing, d.Line)
			}
		}
	}
	if len(missing) != 0 {
		t.Errorf("want naut to look for each of these files and not find it: %v: %s", missing, all)
	}
}
