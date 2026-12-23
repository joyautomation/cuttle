package gate

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/store"
)

// aNaut fails at everything, and changes its own file if there is one beside it that asks.
const aNaut = `package main

import (
	"os"
	"time"
)

func main() {
	exe, _ := os.Executable()
	if _, err := os.Stat(exe + ".touch"); err == nil {
		os.Chtimes(exe, time.Now(), time.Now().Add(time.Hour))
	}
	os.Exit(1)
}
`

// goBuild makes a small Go program in a repository of its own, and says at which commit.
func goBuild(t *testing.T, dir, out string, args ...string) string {
	t.Helper()
	do := func(name string, args ...string) string {
		t.Helper()
		c := exec.Command(name, args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GOFLAGS=", "GOWORK=off", "CGO_ENABLED=0")
		b, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, b)
		}
		return string(b)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/naut\n\ngo 1.24\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "main.go"), []byte(aNaut), 0o644)
		do("git", "init", "-q")
		do("git", "add", ".")
		do("git", "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "x")
	}
	do("go", append([]string{"build", "-o", out}, args...)...)
	return do("git", "rev-parse", "HEAD")[:40]
}

// What naut was built from is read from the file, and is nothing when that isn't sure.
func TestReadNaut(t *testing.T) {
	src, bin := t.TempDir(), t.TempDir()
	at := func(n string) string { return filepath.Join(bin, n) }
	commit := goBuild(t, src, at("clean"), "-buildvcs=true")
	goBuild(t, src, at("without"), "-buildvcs=false")
	goBuild(t, src, at("said"), "-buildvcs=false", "-ldflags=-X main.Version="+commit)
	os.WriteFile(filepath.Join(src, "main.go"), []byte("package main\n\nfunc main() { println() }\n"), 0o644)
	goBuild(t, src, at("edited"), "-buildvcs=true")
	os.WriteFile(at("script"), []byte("#!/bin/sh\nexec "+at("clean")+" \"$@\"\n"), 0o755)
	os.Symlink(at("clean"), at("link"))
	for name, want := range map[string]string{"clean": commit, "link": commit, "without": "", "said": "", "edited": "", "script": "", "gone": "", ".": ""} {
		if got := readNaut(at(name)); got.commit != want {
			t.Errorf("%s: %q, want %q", name, got.commit, want)
		}
	}

	// One answer for a whole run: the same file before and after.
	before := readNaut(at("link"))
	if got := before.during(readNaut(at("link"))); got != commit {
		t.Errorf("nothing changed: %q", got)
	}
	b, err := os.ReadFile(at("clean"))
	if err != nil {
		t.Fatal(err)
	}
	for what, change := range map[string]func(){
		"another file with the same content": func() {
			was, _ := os.Stat(at("clean"))
			os.WriteFile(at("new"), b, 0o755)
			os.Chtimes(at("new"), was.ModTime(), was.ModTime()) // its time and size say nothing
			os.Rename(at("new"), at("clean"))
		},
		"written again":           func() { os.Chtimes(at("clean"), time.Now(), time.Now().Add(time.Hour)) },
		"the link goes elsewhere": func() { os.Remove(at("link")); os.Symlink(at("edited"), at("link")) },
		"it is gone":              func() { os.Remove(at("link")) },
	} {
		os.Remove(at("link"))
		os.Symlink(at("clean"), at("link"))
		before := readNaut(at("link"))
		change()
		if got := before.during(readNaut(at("link"))); got != "" {
			t.Errorf("%s: %q", what, got)
		}
	}
	if got := (nautFile{}).during(nautFile{}); got != "" {
		t.Errorf("no file: %q", got)
	}
}

// The gate says it on the steps that failed. A naut that isn't a Go program, as the
// tests' own, is no fault: it checks as always, and nothing can be overridden.
func TestTheGateSaysWhatNautWasBuiltFrom(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"u": {"check.json": fails1("no-hmi", aRule), "check.exit": "1"}})
	for _, s := range gateAs(t, true, g, exp, []string{"units/u/x"}, "u") {
		if s.Naut != "" || s.CanOverride() || s.Step == store.StepCheck && !s.OnlyRules() {
			t.Errorf("%+v", s)
		}
	}
}

// Of a whole run: the failed steps name the commit, unless the file changed meanwhile.
func TestTheGateReadsNautBeforeAndAfter(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"u": {}})
	g.Naut = filepath.Join(t.TempDir(), "naut")
	commit := goBuild(t, t.TempDir(), g.Naut, "-buildvcs=true")
	for _, want := range []string{commit, ""} {
		failed := 0
		for _, s := range gateAs(t, true, g, exp, []string{"units/u/x"}, "u") {
			if !s.OK {
				failed++
			}
			if !s.OK && s.Naut != want || s.OK && s.Naut != "" {
				t.Errorf("%s ok=%v names %q, want %q", s.Step, s.OK, s.Naut, want)
			}
		}
		if failed == 0 {
			t.Error("nothing failed")
		}
		os.WriteFile(g.Naut+".touch", nil, 0o644)
	}
}
