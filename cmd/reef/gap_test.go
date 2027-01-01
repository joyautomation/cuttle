package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var gapNow = func() time.Time { return time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC) }

func gapArgs(c string, extra ...string) []string {
	d := filepath.Join("..", "..", "internal", "gap", "testdata", c)
	return append([]string{filepath.Join(d, "design"), "--captures", filepath.Join(d, "captures"), "--results", filepath.Join(d, "results")}, extra...)
}

func gapExec(args []string) (int, string, string) {
	var o, e bytes.Buffer
	c := runGap(args, &o, &e, gapNow)
	return c, o.String(), e.String()
}

func TestExitCodes(t *testing.T) {
	if c, _, _ := gapExec(gapArgs("allok", "--at", "2026-12-12T12:00:00Z")); c != 0 {
		t.Errorf("allok = %d", c)
	}
	if c, _, _ := gapExec(gapArgs("mixed", "--at", "2026-12-12T12:00:00Z")); c != 1 {
		t.Errorf("mixed = %d", c)
	}
	for name, a := range map[string][]string{
		"no arguments": {},
		"bad at":       gapArgs("allok", "--at", "yesterday"),
		"no results":   {"x", "--captures", "y"},
		"missing dir":  {"/nonexistent", "--captures", "/nonexistent", "--results", "/nonexistent"},
		"bad design":   {t.TempDir(), "--captures", t.TempDir(), "--results", t.TempDir()},
	} {
		if c, _, _ := gapExec(a); c != 2 {
			t.Errorf("%s = %d, want 2", name, c)
		}
	}
}

func TestOnlyOneFolderMissingIsExit2(t *testing.T) {
	d := filepath.Join("..", "..", "internal", "gap", "testdata", "allok")
	design, caps, res := filepath.Join(d, "design"), filepath.Join(d, "captures"), filepath.Join(d, "results")
	missing := filepath.Join(t.TempDir(), "nope")
	for name, a := range map[string][]string{
		"captures missing": {design, "--captures", missing, "--results", res},
		"results missing":  {design, "--captures", caps, "--results", missing},
		"design missing":   {missing, "--captures", caps, "--results", res},
	} {
		if c, _, e := gapExec(a); c != 2 || !strings.Contains(e, "not a directory") {
			t.Errorf("%s = %d %q", name, c, e)
		}
	}
	if c, _, _ := gapExec([]string{design, "--captures", caps, "--results", res, "--at", "2026-12-12T12:00:00Z"}); c != 0 {
		t.Errorf("control = %d", c)
	}
}

func TestAtDefaultsToClockAndIsPrinted(t *testing.T) {
	_, out, _ := gapExec(gapArgs("allok"))
	if !strings.Contains(out, "at:     2026-12-12T12:00:00Z") {
		t.Errorf("clock time not printed:\n%s", out)
	}
}

func TestJSONOutputMatchesGolden(t *testing.T) {
	_, out, _ := gapExec(gapArgs("mixed", "--at", "2026-12-12T12:00:00Z", "--json"))
	want, _ := os.ReadFile("../../internal/gap/testdata/mixed/want.json")
	if out != string(want) {
		t.Error("CLI JSON differs from golden")
	}
}

func TestInvalidDesignListsFindingsExit2(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "site.yaml"), []byte("argonaut: 1\nsite: {}\ndevices: {a: {kind: toaster}}\n"), 0o644)
	os.WriteFile(filepath.Join(d, "tests.yaml"), []byte("tests:\n - {id: t1, mode: auto, covers: [ghost]}\n"), 0o644)
	c, _, e := gapExec([]string{d, "--captures", t.TempDir(), "--results", t.TempDir()})
	if c != 2 || !strings.Contains(e, "site.id") || !strings.Contains(e, "devices.a") {
		t.Errorf("exit %d, stderr %q", c, e)
	}
	// covers naming an undeclared entity is exit 2 on its own
	os.WriteFile(filepath.Join(d, "site.yaml"), []byte("argonaut: 1\nsite: {id: t}\n"), 0o644)
	c, _, e = gapExec([]string{d, "--captures", t.TempDir(), "--results", t.TempDir()})
	if c != 2 || !strings.Contains(e, `covers "ghost"`) {
		t.Errorf("exit %d, stderr %q", c, e)
	}
}
