package remote

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/olddata"
)

// A server with a go-ahead of the old name is refused by everyone who looks, and nothing is pushed to it: read by the
// new name alone it looks like one that never had any.
func TestServerWithOldGoAhead(t *testing.T) {
	refused := func(what string, err error) {
		t.Helper()
		var ref *builder.RefusedError
		if !errors.As(err, &ref) || ref.Diverged || !strings.Contains(err.Error(), olddata.Server(olddata.Refs+"go")) {
			t.Errorf("%s: %v", what, err)
		}
	}

	g := newGoFixture(t, twoInstances)
	g.main = git(t, g.sys, "rev-parse", "main")
	g.server("fetch", "-q", g.sys, g.main+":refs/heads/main")
	g.server("update-ref", olddata.Refs+"go", g.main)
	before := g.server("for-each-ref")
	_, err := g.r.HeldHead(ctx, g.main)
	refused("the builder's look at the start", err)
	refused("the builder's check", g.r.CheckMain(ctx, g.main))
	refused("the builder's push", g.r.PushMain(ctx, g.main))

	dir := filepath.Join(t.TempDir(), "follow.git")
	if err := gitws.Init(ctx, dir); err != nil {
		t.Fatal(err)
	}
	d, err := NewReader(g.r.cfg.URL, g.r.cfg.TokenFile, dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tip, err := d.Tip(ctx)
	refused("an instance that follows", err)
	if now := g.server("for-each-ref"); now != before || tip != "" {
		t.Errorf("tip %q, the server has %s, it had %s", tip, now, before)
	}

	// Where it came into a sound repo, its removal is the cure, as the sentence says.
	g.server("update-ref", "-d", olddata.Refs+"go")
	if _, err := g.r.HeldHead(ctx, g.main); err != nil {
		t.Errorf("the look, with the old ref deleted: %v", err)
	}
	if err := g.r.PushMain(ctx, g.main); err != nil {
		t.Errorf("the push, with the old ref deleted: %v", err)
	}
	if _, err := d.Tip(ctx); err != nil {
		t.Errorf("an instance that follows, with the old ref deleted: %v", err)
	}

	// A builder without a key, whose look at the start may have failed.
	f := newFixture(t, nil)
	c := f.commit(t, "", "a", "a")
	git(t, f.remote, "fetch", "-q", f.sys, c+":"+olddata.Refs+"go")
	before = git(t, f.remote, "for-each-ref")
	refused("a request's branch", f.r.PushBranch(ctx, id1, c))
	refused("main", f.r.PushMain(ctx, c))
	_, err = f.r.MainHolds(ctx, c)
	refused("whether main holds it", err)
	if now := git(t, f.remote, "for-each-ref"); now != before {
		t.Errorf("the server has %s, it had %s", now, before)
	}

	// The name is the server's word.
	git(t, f.remote, "update-ref", "-d", olddata.Refs+"go")
	git(t, f.remote, "update-ref", olddata.Refs+secret, c)
	if _, err := f.r.HeldHead(ctx, c); err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), olddata.Refs) {
		t.Errorf("a ref with the token in its name: %v", err)
	}
}
