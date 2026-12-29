package gitws

import (
	"os"
	"path/filepath"
	"testing"
)

// The branch of a request is where its card is, also after a round was set aside.
func TestBackPutsTheBranchOnAnEarlierRound(t *testing.T) {
	r, main, _, _ := stageFixture(t)
	round := func(parent, text string) string {
		dir := t.TempDir()
		if err := r.Export(ctx, parent, filepath.Join(dir, "x")); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, "x", "units/a/a.st"), []byte(text), 0o644)
		ing, err := r.Ingest(ctx, id1, parent, filepath.Join(dir, "x"), nil)
		if err != nil {
			t.Fatal(err)
		}
		return ing.Commit
	}
	at := func() string {
		out, err := r.line(ctx, "rev-parse", "refs/heads/req/"+id1)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	one := round(main, "one\n")
	two := round(one, "two\n")
	if at() != two {
		t.Fatal("the branch isn't on the newest round")
	}
	for range 2 { // after a crash it is done again
		if err := r.Back(ctx, id1, one); err != nil || at() != one {
			t.Fatalf("%v, at %s", err, at())
		}
	}
	if h, _ := r.Head(ctx); h != main {
		t.Error("main moved")
	}
	for _, bad := range [][2]string{{"../x", one}, {id1, "main"}, {id1, ""}} {
		if r.Back(ctx, bad[0], bad[1]) == nil || at() != one {
			t.Errorf("%q", bad)
		}
	}
}
