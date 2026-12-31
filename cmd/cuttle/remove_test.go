package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/adapter/claude"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/system"
)

func TestRemoveNew(t *testing.T) {
	top := t.TempDir()
	root, given := filepath.Join(top, "work"), filepath.Join(top, "check.json")
	put := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := []string{"system.yaml", "units/lift/main.st"}
	for _, p := range append([]string{"units/lift/new.st", "units/fresh/a.st", "units/lift/MAIN.st"}, old...) {
		put(filepath.Join(root, p))
	}
	put(filepath.Join(top, "outside"))
	for l, to := range map[string]string{"units/link": "lift", "units/lift/l.st": "main.st", "out": ".."} {
		if err := os.Symlink(to, filepath.Join(root, l)); err != nil {
			t.Fatal(err)
		}
	}
	say := func(g any) {
		t.Helper()
		b, err := json.Marshal(g)
		if err == nil {
			err = os.WriteFile(given, b, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	files := func() string {
		all, err := system.FilesIn(root)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(all, " ")
	}
	all := files()
	refuse := func(p, why string) {
		t.Helper()
		if err := removeNew(root, given, p); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%q: %v", p, err)
		}
		if got := files(); got != all {
			t.Fatalf("%q took something: %s", p, got)
		}
		if _, err := os.Stat(filepath.Join(top, "outside")); err != nil {
			t.Fatal(err)
		}
	}
	refuse("units/lift/new.st", "can't be read")
	say(system.Given{Cuttle: "v0.0.9-other", Files: old})
	refuse("units/lift/new.st", "v0.0.9-other gave the round")
	say(system.Given{Cuttle: cuttleVersion()})
	refuse("units/lift/new.st", "didn't say")
	say(system.Given{Cuttle: cuttleVersion(), Files: old})
	for p, why := range map[string]string{
		"units/lift/main.st": "was there when the round began", "units/lift/MAIN.st": "was there when the round began",
		"units/lift/l.st": "is no file", "units/link/main.st": "is no folder", "units/link/new.st": "is no folder", "out/outside": "is no folder",
		"../outside": "no plain path", filepath.Join(top, "outside"): "no plain path", "units/../units/lift/new.st": "no plain path", "": "no plain path", ".": "no plain path",
		"units/fresh": "is no file", "units/lift": "is no file", "units/lift/none.st": "there is no", "none/a": "there is no", "-rf": "there is no", "units/*": "there is no",
	} {
		refuse(p, why)
	}
	if err := removeNew(root, "", "units/lift/new.st"); err == nil {
		t.Error("without a file of what was there")
	}
	for _, p := range []string{"units/lift/new.st", "units/fresh/a.st"} {
		if err := removeNew(root, given, p); err != nil {
			t.Error(err)
		}
		if strings.Contains(files(), p) {
			t.Errorf("%s is still there", p)
		}
	}
}

func TestRemoveIsForAgents(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Dir(p))
	if code := runRemove([]string{"x"}); code != 2 {
		t.Errorf("outside a sandbox: %d", code)
	}
	if _, err := os.Stat(p); err != nil {
		t.Error(err)
	}
}

// Each command that the brief names is one that the real adapter lets the agent run.
func TestTheAgentMayRunWhatTheBriefNames(t *testing.T) {
	allowed := func(cmd string) bool {
		for _, a := range claude.AllowedTools {
			in, ok := strings.CutPrefix(strings.TrimSuffix(a, ")"), "Bash(")
			if !ok {
				continue
			}
			if pre, any := strings.CutSuffix(in, ":*"); any && (cmd == pre || strings.HasPrefix(cmd, pre+" ")) || cmd == in {
				return true
			}
		}
		return false
	}
	for _, c := range append([]string{builder.CheckCommand, builder.RemoveCommand + " units/lift/x.st"}, builder.AgentCommands...) {
		if !allowed(c) {
			t.Errorf("%q is refused", c)
		}
	}
	for _, c := range []string{"rm x", "cuttle", "cuttle serve", "cuttle check x", "cuttle removes x"} {
		if allowed(c) {
			t.Errorf("%q is allowed", c)
		}
	}
}
