package remote

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/gitws"
)

// A follower's side of the server, with enough files that git keeps a pack and not single
// objects, as with a real plant.
func TestReader(t *testing.T) {
	g := newGoFixture(t, twoInstances)
	work := filepath.Join(t.TempDir(), "work")
	git(t, "", "clone", "-q", g.sys, work)
	for i := range 150 {
		if err := os.WriteFile(filepath.Join(work, fmt.Sprintf("f%d", i)), []byte(fmt.Sprint(i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, work, "add", "-A")
	git(t, work, "-c", "user.name=x", "-c", "user.email=x@x", "commit", "-qm", "many")
	git(t, work, "push", "-q", "origin", "HEAD:main")

	dir := filepath.Join(t.TempDir(), "follow.git")
	if err := gitws.Init(ctx, dir); err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	open := func(url string) *Reader {
		t.Helper()
		d, err := NewReader(url, g.r.cfg.TokenFile, dir, scratch)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := open(g.r.cfg.URL)
	if tip, err := d.Tip(ctx); tip != "" || err != nil {
		t.Fatalf("a server without a go-ahead: %q %v", tip, err)
	}
	if err := d.Fetch(ctx); err == nil {
		t.Error("nothing to fetch, and no error")
	}

	g.main = git(t, g.sys, "rev-parse", "main")
	g.server("fetch", "-q", g.sys, g.main+":refs/heads/main") // the first one is by hand
	g.ok(g.r.PushMain(ctx, g.main))
	g.has(g.main)
	want := g.at(goRef)
	before := g.server("for-each-ref")
	if tip, err := d.Tip(ctx); tip != want || err != nil {
		t.Fatalf("tip %q %v, want %s", tip, err, want)
	}
	at, rec, sig, err := d.Look(ctx)
	if err != nil || at != want || !strings.Contains(string(rec), g.main) || len(sig) == 0 {
		t.Fatalf("look: %s %s %v", at, rec, err)
	}
	repo, err := gitws.OpenFollowing(ctx, dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := repo.Fetched(ctx); err == nil {
		t.Errorf("a look alone left %s in the repo", got)
	}
	if err := d.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.Fetched(ctx); err != nil || got != want {
		t.Fatalf("fetched %s %v", got, err)
	}
	packs := func(want string) {
		t.Helper()
		own, _ := filepath.Glob(filepath.Join(dir, "objects", "pack", "*.pack"))
		in, _ := filepath.Glob(filepath.Join(gitws.IncomingObjects(dir), "pack", "*.pack"))
		if got := fmt.Sprintf("own %d, incoming %d", len(own), len(in)); got != want {
			t.Errorf("packs: %s, want %s", got, want)
		}
	}
	packs("own 0, incoming 1")
	if _, err := repo.FilesSum(ctx, g.main); err != nil {
		t.Errorf("what was fetched can't be read before it is kept: %v", err)
	}
	if err := repo.SweepFetch(ctx); err != nil {
		t.Fatal(err)
	}
	packs("own 0, incoming 0")
	if _, err := repo.FilesSum(ctx, g.main); err == nil {
		t.Error("what was swept can still be read")
	}
	if err := d.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	if err := repo.KeepFetched(ctx, want); err != nil {
		t.Fatal(err)
	}
	packs("own 1, incoming 1")
	if err := repo.SweepFetch(ctx); err != nil {
		t.Fatal(err)
	}
	packs("own 1, incoming 0")
	// All of it is here, held by what is obeyed alone.
	git(t, dir, "gc", "-q", "--prune=now")
	git(t, dir, "fsck", "--strict")
	if a, err := repo.FilesSum(ctx, g.main); err != nil {
		t.Error(err)
	} else if b, err := g.repo.FilesSum(ctx, g.main); err != nil || a != b {
		t.Errorf("the files are %s here and %s there (%v)", a, b, err)
	}
	if after := g.server("for-each-ref"); after != before {
		t.Errorf("reading changed the server:\n%s\n%s", before, after)
	}
	if _, err := open("file:///nowhere/at/all.git").Tip(ctx); err == nil {
		t.Error("a server that isn't there: no error")
	}
	if _, err := NewReader("http://git.example.com/x.git", g.r.cfg.TokenFile, dir, scratch); err == nil || strings.Contains(err.Error(), "--remote") {
		t.Errorf("what it says of a bad address: %v", err)
	}
}
