package gitws

import (
	"errors"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
)

func stageFixture(t *testing.T) (*Repo, string, builder.Ingested, builder.MergeSpec) {
	t.Helper()
	r, main := newRepo(t, map[string]string{"units/a/a.st": "a1\n", ".cuttle/requests/old.md": "old\n"})
	dir := export(t, r, main)
	write(t, dir, "units/a/a.st", "a2\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r, main, ing, builder.MergeSpec{ID: id1, Onto: main, Commit: ing.Commit, Tree: ing.Tree, Record: []byte("rec\n"),
		Message: "a2 (request " + id1 + ")", Trailers: [][2]string{{"Cuttle-Request", id1}, {"Cuttle-Approved-By", "admin"}}}
}

// Stage builds the commit Merge would, with main left alone; Land moves
// main to that commit and no other, so the commit CI saw is the one on main.
func TestStageThenLandIsTheStagedCommit(t *testing.T) {
	r, main, _, spec := stageFixture(t)
	staged, err := r.Stage(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if h, _ := r.Head(ctx); h != main {
		t.Fatal("Stage moved main")
	}
	got, err := r.Land(ctx, spec, staged)
	if err != nil || got != staged {
		t.Fatalf("land %s %v, staged %s", got, err, staged)
	}
	if h, _ := r.Head(ctx); h != staged {
		t.Fatal("main is not the staged commit")
	}
	sameMap(t, "landed", treeFiles(t, r, staged), map[string]string{
		"units/a/a.st": "a2\n", ".cuttle/requests/old.md": "old\n", ".cuttle/requests/" + id1 + ".md": "rec\n"})
	// Merge builds the same tree and message as Stage did.
	r2, _, _, spec2 := stageFixture(t)
	m, err := r2.Merge(ctx, spec2)
	if err != nil {
		t.Fatal(err)
	}
	a, b := treeFiles(t, r, staged), treeFiles(t, r2, m)
	sameMap(t, "merge vs stage", a, b)
}

func TestLandRefusals(t *testing.T) {
	r, main, ing, spec := stageFixture(t)
	staged, err := r.Stage(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	// Another commit with a tree CI never saw, built the way Stage would.
	other := spec
	other.Record = []byte("different record\n")
	forged, err := r.Stage(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Land(ctx, spec, forged); err == nil {
		t.Error("landed a commit with another tree than Stage builds for this spec")
	}
	// A commit with another message.
	msg := spec
	msg.Message = "something else"
	if _, err := r.Land(ctx, msg, staged); err == nil {
		t.Error("landed a commit with another message")
	}
	// Not a Stage commit at all: the round's own commit, and main.
	for name, c := range map[string]string{"round commit": ing.Commit, "main": main} {
		if _, err := r.Land(ctx, spec, c); err == nil {
			t.Errorf("landed the %s", name)
		}
	}
	// No approver: refused like Merge.
	noAppr := spec
	noAppr.Trailers = [][2]string{{"Cuttle-Request", id1}}
	if _, err := r.Land(ctx, noAppr, staged); err == nil {
		t.Error("landed with no approver")
	}
	if _, err := r.Stage(ctx, noAppr); err == nil {
		t.Error("staged with no approver")
	}
	// The gated tree is checked: a commit with a different tree is refused.
	badTree := spec
	badTree.Tree = main[:0] + "0000000000000000000000000000000000000000"
	if _, err := r.Stage(ctx, badTree); err == nil {
		t.Error("staged a commit that isn't the gated tree")
	}
	if h, _ := r.Head(ctx); h != main {
		t.Fatal("a refusal moved main")
	}
}

// The hard rule: if main moved, the staged commit never lands. Land
// refuses, even though the staged commit is itself valid, and a new Stage
// (a new commit, a new CI run) is the way on.
func TestLandNeverLandsAfterMainMoved(t *testing.T) {
	r, main, _, spec := stageFixture(t)
	staged, err := r.Stage(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	dir := export(t, r, main)
	write(t, dir, "units/a/other.st", "o\n")
	o, err := r.Ingest(ctx, id2, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := r.Merge(ctx, builder.MergeSpec{ID: id2, Onto: main, Commit: o.Commit, Tree: o.Tree, Record: []byte("r2\n"),
		Message: "o", Trailers: [][2]string{{"Cuttle-Request", id2}, {"Cuttle-Approved-By", "admin"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Land(ctx, spec, staged); !errors.Is(err, ErrMoved) {
		t.Fatalf("landed on a main that moved: %v", err)
	}
	if h, _ := r.Head(ctx); h != m2 {
		t.Fatal("main isn't where the other merge left it")
	}
	// Even asked for with Onto at the new main, the old staged commit
	// (parent: the old main) is refused.
	moved := spec
	moved.Onto = m2
	if _, err := r.Land(ctx, moved, staged); err == nil {
		t.Fatal("landed a staged commit whose parent is not main")
	}
}

// DropStage deletes the staged ref of a request that ended, and is fine
// when there is none.
func TestDropStage(t *testing.T) {
	r, _, _, spec := stageFixture(t)
	staged, err := r.Stage(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	ref := "refs/heads/cuttle-stage/" + id1
	if _, err := r.run(ctx, nil, nil, "rev-parse", "--verify", "-q", ref); err != nil {
		t.Fatalf("no staged ref for %s: %v", staged, err)
	}
	for i := 0; i < 2; i++ {
		if err := r.DropStage(ctx, id1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.run(ctx, nil, nil, "rev-parse", "--verify", "-q", ref); err == nil {
		t.Error("the staged ref is still there")
	}
	if err := r.DropStage(ctx, "../x"); err == nil {
		t.Error("a bad id was taken")
	}
}
