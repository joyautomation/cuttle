package serve

// What a unit is after main was without it, over whole histories in real git: the card, before and after
// the change is on main, and the start give the same answer.

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/gitws"
)

// unitFiles are the versions of the unit's own files; "|" is main without it.
var unitFiles = map[string]map[string]string{
	"A":     {"nautilus.yaml": "name: u\nretain: {}\n", "main.st": "a"},
	"X":     {"nautilus.yaml": "name: u\nretain: {}\n", "main.st": "x"},
	"B":     {"nautilus.yaml": "name: b\nretain: {}\n", "main.st": "b"},
	"half":  {"nautilus.yaml": "name: u\nretain: {}\n"},
	"notes": {"nautilus.yaml": "name: u\nretain: {}\n", "main.st": "a", "README.md": "n"},
	"|":     {},
}

// mainWith makes a repo whose main goes through hist, and gives its versions.
func mainWith(t *testing.T, hist []string) (*gitws.Repo, []string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "system.git")
	if err := gitws.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	git := func(stdin string, args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		c.Stdin = strings.NewReader(stdin)
		out, err := c.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	var all []string
	for _, v := range hist {
		top := "100644 blob " + git("version: 1\n", "hash-object", "-w", "--stdin") + "\tsystem.yaml\n"
		if files := unitFiles[v]; len(files) > 0 {
			var in strings.Builder
			for name, text := range files {
				in.WriteString("100644 blob " + git(text, "hash-object", "-w", "--stdin") + "\t" + name + "\n")
			}
			units := git("040000 tree "+git(in.String(), "mktree")+"\tu\n", "mktree")
			top += "040000 tree " + units + "\tunits\n"
		}
		args := []string{"commit-tree", "-m", v, git(top, "mktree")}
		if len(all) > 0 {
			args = append(args, "-p", all[len(all)-1])
		}
		all = append(all, git("", args...))
	}
	git("", "update-ref", "refs/heads/main", all[len(all)-1])
	r, err := gitws.Open(t.Context(), dir, filepath.Join(t.TempDir(), "scratch"), t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	return r, all
}

func TestWhichUnitCameBack(t *testing.T) {
	for _, c := range []struct {
		hist  string
		by    int // which of them saved the values
		fresh bool
	}{
		{hist: "A X"},
		{hist: "A | A"},
		{hist: "A | B", fresh: true},
		{hist: "A | A X"},
		{hist: "A X | X"},
		{hist: "A | B | A"},
		{hist: "A | B A"},
		{hist: "A X | B | X"},
		{hist: "A X | B X"},
		{hist: "A | A X | X"},
		{hist: "A | B | A X"},
		{hist: "A | B | B", fresh: true},
		{hist: "A | B X", fresh: true},
		{hist: "A | B | X", fresh: true},
		{hist: "A | notes"},
		// The one case where two instances differ: it is back as the one that A saved the values of, not as X.
		{hist: "A X | A"},
		{hist: "A X | A", by: 1, fresh: true},
		{hist: "A half | A"},
		{hist: "A X half | X", fresh: true}, // not covered: deleted in two steps after a change
	} {
		t.Run(strings.ReplaceAll(c.hist, " ", "-")+map[int]string{1: "-by-the-second"}[c.by], func(t *testing.T) {
			t.Parallel()
			repo, all := mainWith(t, strings.Fields(c.hist))
			s := newSavedHost(t)
			s.h.Gaps, s.h.Changes = repo.Gaps, repo.Changes
			if _, err := s.h.StartKeep(s.h.Ctx, "u", all[c.by], false); err != nil {
				t.Fatal(err)
			}
			s.saves(stateA)
			if err := s.h.Stop("u"); err != nil {
				t.Fatal(err)
			}
			last := all[len(all)-1]
			for _, head := range all[len(all)-2:] { // the change is in review, or on main
				if head == all[c.by] {
					continue
				}
				if got, _ := s.h.SavedByEarlier(context.Background(), "u", head, last); got != c.fresh {
					t.Errorf("the card, main at %s: another unit %v", head, got)
				}
			}
			k, err := s.h.StartKeep(s.h.Ctx, "u", last, false)
			if err != nil || k.Remade != c.fresh || k.Untold || (s.has() != stateA) != c.fresh {
				t.Errorf("the start: %+v %v, on %s", k, err, s.has())
			}
		})
	}
}
