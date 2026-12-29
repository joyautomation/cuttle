package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/example"
	"github.com/joyautomation/cuttle/internal/gitws"
)

func TestInitMakesTheExampleRepo(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "system.git")
	t.Setenv("HOME", t.TempDir()) // no git identity, as on a clean machine
	if rc := runInit([]string{"--repo", dir, "--example", "remote-fleet"}); rc != 0 {
		t.Fatalf("init exited %d", rc)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("repo mode: %v %v", fi, err)
	}
	git := func(a ...string) string {
		out, err := exec.Command("git", append([]string{"--git-dir", dir}, a...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", a, err, out)
		}
		return string(out)
	}
	if n := strings.Count(git("rev-list", "main"), "\n"); n != 1 {
		t.Fatalf("want one commit on main, got %d", n)
	}
	files := git("ls-tree", "-r", "--name-only", "main")
	for _, want := range []string{"system.yaml", "AGENTS.md", "units/scada/nautilus.yaml", "units/well-1/nautilus.yaml"} {
		if !strings.Contains(files, want+"\n") {
			t.Errorf("no %s in %s", want, files)
		}
	}
	if strings.Contains(files, "\nREADME.md\n") {
		t.Errorf("a top-level README.md")
	}
	if rc := runInit([]string{"--repo", dir}); rc == 0 {
		t.Errorf("init into a repo that exists succeeded")
	}
}

func TestInitLeavesWhatItDidNotMake(t *testing.T) {
	// An empty directory that exists: refused, not chmodded, not removed.
	empty := t.TempDir()
	if err := os.Chmod(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if rc := runInit([]string{"--repo", empty}); rc == 0 {
		t.Fatal("init into an existing directory succeeded")
	}
	if fi, err := os.Stat(empty); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("the directory was touched: %v %v", fi, err)
	}
	// The person's GIT_* variables don't send the commit elsewhere.
	elsewhere := t.TempDir()
	t.Setenv("GIT_OBJECT_DIRECTORY", elsewhere)
	t.Setenv("GIT_NAMESPACE", "other")
	dir := filepath.Join(t.TempDir(), "s.git")
	if rc := runInit([]string{"--repo", dir}); rc != 0 {
		t.Fatalf("init exited %d", rc)
	}
	if ents, _ := os.ReadDir(elsewhere); len(ents) != 0 {
		t.Errorf("objects went to GIT_OBJECT_DIRECTORY: %v", ents)
	}
	out, _ := exec.Command("git", "--git-dir", dir, "rev-parse", "refs/heads/main").Output()
	if len(out) < 40 {
		t.Errorf("main is not at the top level of the repo: %q", out)
	}
}

func TestInitWithoutAnExample(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s.git")
	if rc := runInit([]string{"--repo", dir}); rc != 0 {
		t.Fatalf("init exited %d", rc)
	}
	out, _ := exec.Command("git", "--git-dir", dir, "ls-tree", "-r", "--name-only", "main").Output()
	if string(out) != "AGENTS.md\nsystem.yaml\n" {
		t.Fatalf("files: %q", out)
	}
	// An agent takes AGENTS.md for the plant it works on: nothing in it is of the example's plant.
	agents, err := exec.Command("git", "--git-dir", dir, "show", "main:AGENTS.md").Output()
	if err != nil || !strings.Contains(string(agents), "QUESTIONS.md") {
		t.Fatalf("AGENTS.md: %v: %s", err, agents)
	}
	units, err := example.Plants.ReadDir("remote-fleet/units")
	if err != nil || len(units) == 0 {
		t.Fatalf("the example's units: %v %v", units, err)
	}
	words := []string{"remote-fleet", "scada", "sim.st"}
	for _, u := range units {
		words = append(words, u.Name())
	}
	for _, w := range words {
		if strings.Contains(strings.ToLower(string(agents)), w) {
			t.Errorf("the AGENTS.md of an empty plant speaks of the example's %q:\n%s", w, agents)
		}
	}
	if rc := runInit([]string{"--repo", filepath.Join(t.TempDir(), "x.git"), "--example", "nope"}); rc != 2 {
		t.Errorf("unknown example: exit %d", rc)
	}
}

// init is on the disk when it says so: git syncs each object and the ref, and
// after the last of them the disk is synced, for what git init itself leaves.
func TestInitSyncsWhatItMakes(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "trace")
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nGIT_TRACE2_EVENT='"+log+"' exec '"+git+"' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Cleanup(func() { syncStore = gitws.Sync })
	dir := filepath.Join(t.TempDir(), "system.git")
	bad := errors.New("bad disk")
	var synced []string
	fail := true
	syncStore = func(d string) error {
		if _, err := os.Stat(filepath.Join(d, "refs/heads/main")); err != nil {
			t.Errorf("synced before main is there: %v", err)
		}
		synced = append(synced, d)
		if fail {
			return bad
		}
		return nil
	}
	if code := runInit([]string{"--repo", dir}); code != 1 {
		t.Errorf("a disk that can't be synced: exit %d", code)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("it left a repo that may not last")
	}
	fail = false
	os.Remove(log)
	if code := runInit([]string{"--repo", dir}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if len(synced) != 2 || synced[1] != dir {
		t.Errorf("synced %q", synced)
	}
	objects, _ := filepath.Glob(filepath.Join(dir, "objects/??/*"))
	b, _ := os.ReadFile(log)
	n := 0
	// A counter, and before git 2.41 or so a data event.
	flushes := regexp.MustCompile(`"category":"fsync",(?:"name":"|"key":"fsync/)hardware-flush","(?:count|value)":"?(\d+)`)
	for _, m := range flushes.FindAllSubmatch(b, -1) {
		c, _ := strconv.Atoi(string(m[1]))
		n += c
	}
	if len(objects) < 4 || n < len(objects)+1 {
		t.Errorf("git synced %d files, want at least %d objects and the ref:\n%s", n, len(objects), b)
	}
}
