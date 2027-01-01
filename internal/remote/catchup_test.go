package remote

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/goahead"
)

func (g *goFixture) newer() (Newer, error) {
	g.t.Helper()
	d, err := NewReader(g.r.cfg.URL, g.r.cfg.TokenFile, g.sys, filepath.Join(g.t.TempDir(), "look"))
	if err != nil {
		g.t.Fatal(err)
	}
	ks, err := goahead.NewKeys(g.key.Public(), g.other.Public())
	if err != nil {
		g.t.Fatal(err)
	}
	return d.Newer(ctx, g.repo, g.key.Public(), ks, g.main)
}

// What a start and a catch-up say of a repo from a copy, by what the server has.
func TestTheServerIsAheadOfACopy(t *testing.T) {
	t.Parallel()
	for name, sys := range map[string]string{"one": oneInstance, "two": twoInstances} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGoFixture(t, sys)
			g.ok(g.r.CheckMain(ctx, g.main))
			old, oldGo := g.main, g.goRefs()["go"]
			g.change("one")
			on, newGo := g.main, g.at(goRef)
			starts := func(ahead bool) {
				t.Helper()
				g.open()
				warn, err := g.r.StartSigning(ctx, g.main)
				var x *AheadError
				if several := sys == twoInstances; errors.As(err, &x) != (ahead && several) || (warn != "") != (ahead && !several) {
					t.Errorf("%q %v", warn, err)
				}
				if g.at(goRef) != newGo || g.at(mainRef) != on {
					t.Error("the server was changed")
				}
			}
			starts(false)
			if n, err := g.newer(); err != nil || n.Tip != "" || n.Main != "" || n.Over {
				t.Errorf("%+v %v", n, err)
			}
			// Saved as pending, and killed before or after its push: no copy.
			git(t, g.sys, "update-ref", "refs/reef/pending", newGo)
			git(t, g.sys, "update-ref", "refs/reef/go", oldGo)
			if n, err := g.newer(); err != nil || n.Tip != "" || n.Main != "" || n.Record.Number != 2 {
				t.Errorf("%+v %v", n, err)
			}
			starts(false) // which saves it as landed
			// The whole repo is older.
			git(t, g.sys, "update-ref", "-d", "refs/reef/pending")
			git(t, g.sys, "update-ref", "refs/reef/go", oldGo)
			git(t, g.sys, "update-ref", "refs/heads/main", old)
			g.main = old
			starts(true)
			if n, err := g.newer(); err != nil || n.Tip != newGo || n.Main != on || n.Known != 1 || n.Record.Number != 2 {
				t.Errorf("%+v %v", n, err)
			}
			// Only main is.
			git(t, g.sys, "update-ref", "refs/reef/go", newGo)
			starts(true)
			if n, err := g.newer(); err != nil || n.Tip != "" || n.Main != on {
				t.Errorf("%+v %v", n, err)
			}
			if !strings.Contains(strings.Join(g.log, "\n"), "reef builder catch-up") {
				t.Errorf("the log: %q", g.log)
			}
		})
	}
}

// A server that isn't simply ahead is for a person.
func TestACatchUpTakesNothingElse(t *testing.T) {
	t.Parallel()
	refuses := func(g *goFixture, want string) {
		t.Helper()
		if n, err := g.newer(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("no %q: %+v %v", want, n, err)
		}
	}
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	first := g.at(goRef)
	g.change("one")
	last := g.at(goRef)
	g.server("update-ref", goRef, first)
	refuses(g, "is behind")
	g.server("update-ref", "-d", goRef)
	refuses(g, "has no go-ahead")
	stranger, err := goahead.NewKey("plc-1", g.key.System)
	if err != nil {
		t.Fatal(err)
	}
	g.put(stranger, 1, 9)
	refuses(g, "isn't signed with a key that was given")
	g.put(g.other, 1, 9)
	refuses(g, "isn't a newer one")
	g.put(g.other, 2, 9)
	if n, err := g.newer(); err != nil || !n.Over || n.Tip != "" || n.Main != "" {
		t.Errorf("%+v %v", n, err)
	}
	g.server("update-ref", goRef, last)
	byHand := strings.TrimSpace(g.server("-c", "user.name=x", "-c", "user.email=x@example.com", "commit-tree", "-p", "main", "-m", "x", "main^{tree}"))
	g.server("update-ref", mainRef, byHand)
	refuses(g, "by hand")
}
