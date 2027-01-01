package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/adapter/claude"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/runnerapi"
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
	for _, p := range append([]string{"units/lift/new.st", "units/fresh/a.st", "units/lift/MAIN.st", "units/lift/sub/b.st", "units/lift.st"}, old...) {
		put(filepath.Join(root, p))
	}
	put(filepath.Join(top, "outside"))
	for l, to := range map[string]string{"units/link": "lift", "units/lift/l.st": "main.st", "units/lift/far": "../../..", "out": ".."} {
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
	say(system.Given{Cuttle: cuttleVersion(), Files: old, Units: []string{"lift"}})
	refuse("units/lift", "didn't say what has to stay")
	say(system.Given{Cuttle: cuttleVersion(), Files: old, Units: []string{"lift"}, Stays: []string{"units/LIFT/hmi/build/a.js"}})
	refuse("units/lift", `holds "units/LIFT/hmi/build/a.js", which only a person can take away`)
	say(system.Given{Cuttle: cuttleVersion(), Files: old, Units: []string{"lift"}, Stays: []string{"units/lifter/.gitignore", "units/lift.x"}})
	for p, why := range map[string]string{
		"units/lift/main.st": "was there when the round began", "units/lift/MAIN.st": "was there when the round began",
		"units/lift/l.st": "is no file", "units/link/main.st": "is no folder", "units/link/new.st": "is no folder", "out/outside": "is no folder",
		"../outside": "no plain path", filepath.Join(top, "outside"): "no plain path", "units/../units/lift/new.st": "no plain path", "": "no plain path", ".": "no plain path",
		"units": "is no file", "units/lift/sub": "is no file", "units/link": "is no file", "units/lift/far": "is no file", "units/lift//": "no plain path", "units/lift/new.st/": "no plain path", "units/fresh": "is no unit", "units/": "no plain path", "out": "is no file", "units/lift/none.st": "there is no", "none/a": "there is no", "-rf": "there is no", "units/*": "there is no",
	} {
		refuse(p, why)
	}
	if err := removeNew(root, "", "units/lift/new.st"); err == nil {
		t.Error("without a file of what was there")
	}
	for _, p := range []string{"units/lift/new.st", "units/fresh/a.st", "units/lift.st"} {
		if err := removeNew(root, given, p); err != nil {
			t.Error(err)
		}
		if strings.Contains(files(), p) {
			t.Errorf("%s is still there", p)
		}
	}
	// A whole unit goes, also what was there before, and nothing that a link in it names.
	put(filepath.Join(root, "units/lifter/a.st"))
	if err := removeNew(root, given, "units/lift/"); err != nil {
		t.Error(err)
	}
	if got := files(); got != "out system.yaml units/lifter/a.st units/link" {
		t.Errorf("left: %s", got)
	}
	if _, err := os.Lstat(filepath.Join(root, "units/lift")); err == nil {
		t.Error("its folder is still there")
	}
	if _, err := os.Stat(filepath.Join(top, "outside")); err != nil {
		t.Error(err)
	}
	// So does one that an earlier round made.
	put(filepath.Join(root, "units/lifter/nautilus.yaml"))
	say(system.Given{Cuttle: cuttleVersion(), Files: old, Units: []string{"lift"}, Stays: []string{}})
	if err := removeNew(root, given, "units/lifter"); err != nil {
		t.Error(err)
	}
}

// The command doesn't say that nothing was removed when a part may be gone.
func TestRemoveOfAPart(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may remove anything")
	}
	root := t.TempDir()
	sub := filepath.Join(root, "units/lift/sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "a.st"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(sub, 0o700) //nolint:errcheck // for the folder's own clean-up
	at := filepath.Join(t.TempDir(), "check.json")
	b, err := json.Marshal(system.Given{Cuttle: cuttleVersion(), Files: []string{}, Units: []string{"lift"}, Stays: []string{}})
	if err == nil {
		err = os.WriteFile(at, b, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	t.Setenv(runnerapi.CheckEnv, at)
	code, s := printed(t, func() int { return runRemove([]string{"units/lift"}) })
	if code != 1 || !strings.Contains(s, `"units/lift" is NOT gone, and a part of it may be: `) || strings.Contains(s, "NOTHING") {
		t.Errorf("%d: %s", code, s)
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
	for _, c := range append([]string{builder.CheckCommand, builder.LinksCommand, builder.RemoveCommand + " units/lift/x.st", builder.RemoveCommand + " units/lift"}, builder.AgentCommands...) {
		if !allowed(c) {
			t.Errorf("%q is refused", c)
		}
	}
	for _, c := range []string{"rm x", "cuttle", "cuttle serve", "cuttle check x", "cuttle links x", "cuttle removes x"} {
		if allowed(c) {
			t.Errorf("%q is allowed", c)
		}
	}
}
