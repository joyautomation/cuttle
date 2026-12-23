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

func runIn(t *testing.T, dir, name string, args ...string) string {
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

// commitAll writes files, by name, and commits all that is in dir.
func commitAll(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
		os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644)
	}
	runIn(t, dir, "git", "add", ".")
	runIn(t, dir, "git", "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "x")
}

// goBuild makes a small Go program, with naut's path, in a repository of its own, and says
// at which commit.
func goBuild(t *testing.T, dir, out string, args ...string) string {
	t.Helper()
	return goBuildAt(t, "./cmd/naut", dir, out, args...)
}

func goBuildAt(t *testing.T, pkg, dir, out string, args ...string) string {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		runIn(t, dir, "git", "init", "-q")
		commitAll(t, dir, map[string]string{
			"go.mod":            "module github.com/joyautomation/nautilus\n\ngo 1.24\n",
			"cmd/naut/main.go":  aNaut,
			"cmd/other/main.go": aNaut,
		})
	}
	runIn(t, dir, "go", append(append([]string{"build", "-o", out}, args...), pkg)...)
	return runIn(t, dir, "git", "rev-parse", "HEAD")[:40]
}

// What naut was built from is read from the file, and is nothing when that isn't sure.
func TestReadNaut(t *testing.T) {
	src, bin := t.TempDir(), t.TempDir()
	at := func(n string) string { return filepath.Join(bin, n) }
	commit := goBuild(t, src, at("clean"), "-buildvcs=true")
	goBuild(t, src, at("without"), "-buildvcs=false")
	goBuild(t, src, at("said"), "-buildvcs=false", "-ldflags=-X main.Version="+commit)
	goBuild(t, src, at("tags"), "-buildvcs=true", "-tags=x")
	goBuildAt(t, "./cmd/other", src, at("other"), "-buildvcs=true")
	os.WriteFile(filepath.Join(src, "cmd/naut/main.go"), []byte("package main\n\nfunc main() { println() }\n"), 0o644)
	goBuild(t, src, at("edited"), "-buildvcs=true")
	commitAll(t, src, map[string]string{ // all of it committed: only the replacement is wrong
		"go.mod":           "module github.com/joyautomation/nautilus\n\ngo 1.24\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ./dep\n",
		"dep/go.mod":       "module example.com/dep\n\ngo 1.24\n",
		"dep/dep.go":       "package dep\n\nfunc F() {}\n",
		"cmd/naut/main.go": "package main\n\nimport \"example.com/dep\"\n\nfunc main() { dep.F() }\n",
	})
	goBuild(t, src, at("replaced"), "-buildvcs=true")
	os.WriteFile(at("script"), []byte("#!/bin/sh\nexec "+at("clean")+" \"$@\"\n"), 0o755)
	os.Symlink(at("clean"), at("link"))
	for name, want := range map[string]string{"clean": commit, "link": commit, "without": "", "said": "", "edited": "", "tags": "", "other": "", "replaced": "", "script": "", "gone": "", ".": ""} {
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
