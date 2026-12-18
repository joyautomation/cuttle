package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
	if rc := runInit([]string{"--repo", filepath.Join(t.TempDir(), "x.git"), "--example", "nope"}); rc != 2 {
		t.Errorf("unknown example: exit %d", rc)
	}
}
