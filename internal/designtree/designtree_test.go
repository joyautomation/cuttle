package designtree

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func runGit(dir string, args ...string) error {
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		return fmt.Errorf("git %v: %v %s", args, err, out)
	}
	return nil
}

func repo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	sh(t, root, "init", "-q")
	sh(t, root, "config", "user.email", "t@t")
	sh(t, root, "config", "user.name", "t")
	d := filepath.Join(root, "site", "cuttle", "units", "u1")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(d, "nautilus.yaml"), []byte("name: u1\n"), 0o644)
	sh(t, root, "add", "-A")
	sh(t, root, "commit", "-qm", "x")
	return root
}

func TestCommittedUnitGivesGitsTreeID(t *testing.T) {
	root := repo(t)
	got := Units(filepath.Join(root, "site"), []string{"u1"})["u1"]
	want := sh(t, root, "rev-parse", "HEAD:site/cuttle/units/u1")
	if got.ID != want || got.Problem != "" {
		t.Errorf("got %+v, want %s", got, want)
	}
}

// The id is the committed tree, so anything the working folder holds beyond it is no id.
func TestUncommittedChangesGiveNoID(t *testing.T) {
	root := repo(t)
	site := filepath.Join(root, "site")
	unit := filepath.Join(site, "cuttle", "units", "u1")
	for name, change := range map[string]func(){
		"modified":  func() { os.WriteFile(filepath.Join(unit, "nautilus.yaml"), []byte("name: other\n"), 0o644) },
		"untracked": func() { os.WriteFile(filepath.Join(unit, "new.st"), []byte("x"), 0o644) },
	} {
		change()
		got := Units(site, []string{"u1"})["u1"]
		if got.ID != "" || !strings.Contains(got.Problem, "not committed") {
			t.Errorf("%s: %+v", name, got)
		}
		sh(t, root, "checkout", "--", ".")
		sh(t, root, "clean", "-fdq")
	}
	if got := Units(site, []string{"u1"})["u1"]; got.ID == "" {
		t.Errorf("clean again: %+v", got)
	}
}

func TestNoIDWhenGitCannotAnswer(t *testing.T) {
	for name, tc := range map[string]struct{ dir, unit string }{
		"not a repository": {t.TempDir(), "u1"},
		"no such unit":     {filepath.Join(repo(t), "site"), "u2"},
		"not a unit name":  {filepath.Join(repo(t), "site"), "../u1"},
		"no such folder":   {filepath.Join(t.TempDir(), "nope"), "u1"},
	} {
		got := Units(tc.dir, []string{tc.unit})[tc.unit]
		if got.ID != "" || got.Problem == "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
