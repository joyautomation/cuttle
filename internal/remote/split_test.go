package remote

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/goahead"
)

// A server that refuses main and takes the go-ahead, --atomic or not: git's own does that
// when it hides main from a push. The change never counts as pushed, also after a restart
// and when it was tried often, and is through once main is allowed.
func TestTheGoAheadLandsWithoutMain(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	was := g.main
	g.server("config", "receive.hideRefs", mainRef)
	c := g.merge("f", "one")
	landed := ""
	for range 3 {
		if err := g.r.PushMain(ctx, c); err == nil || !strings.Contains(err.Error(), "took the go-ahead and not main") {
			t.Fatalf("PushMain: %v", err)
		}
		if g.at(mainRef) != was {
			t.Fatal("main moved: this isn't the case that it is for")
		}
		if r, _ := g.record(g.remote, g.at(goRef)); r.Instances[0].Commit != c {
			t.Fatal("the go-ahead didn't land: this isn't the case that it is for")
		}
		if landed == "" {
			landed = g.at(goRef)
		} else if at := g.at(goRef); at != landed {
			t.Errorf("another go-ahead for the same thing: %s after %s", at, landed)
		}
		if held, err := g.r.MainHolds(ctx, c); held || err != nil {
			t.Errorf("the server's main has it: %v %v", held, err)
		}
		g.open()
	}
	g.server("config", "--unset", "receive.hideRefs")
	g.ok(g.r.PushMain(ctx, c))
	g.has(c)
	if at := g.at(goRef); at != landed {
		t.Errorf("main went there with another go-ahead: %s after %s", at, landed)
	}
	g.change("two")
	if r := g.has(g.main); r.Number != 3 {
		t.Errorf("the next change has the number %d", r.Number)
	}
}

// Somebody changes the server's main while it lacks a change whose go-ahead is there. No try
// can get through any more, and that is said together with who can run the change. Once their
// commit is gone, the same go-ahead does.
func TestMainMovesAfterTheGoAheadLanded(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	was := g.main
	g.server("config", "receive.hideRefs", mainRef)
	c := g.merge("f", "one")
	if err := g.r.PushMain(ctx, c); err == nil {
		t.Fatal("it went through")
	}
	landed := g.at(goRef)
	g.server("config", "--unset", "receive.hideRefs")
	theirs := g.server("commit-tree", was+"^{tree}", "-p", was, "-m", "by hand")
	g.server("update-ref", mainRef, theirs)
	for range 2 {
		err := g.r.PushMain(ctx, c)
		var told *builder.AnnouncedError
		var ref *builder.RefusedError
		if !errors.As(err, &told) || !errors.As(err, &ref) || !ref.Diverged || ref.Theirs != theirs {
			t.Fatalf("PushMain: %v", err)
		}
		if g.at(goRef) != landed || g.at(mainRef) != theirs {
			t.Fatal("something moved")
		}
		if got, err := g.r.Reached(ctx, c); err != nil || got.Main || !got.GoAhead {
			t.Errorf("reached: %+v %v", got, err)
		}
		g.open()
	}
	g.server("update-ref", mainRef, was)
	g.ok(g.r.PushMain(ctx, c))
	g.has(c)
	if g.at(goRef) != landed {
		t.Error("another go-ahead went along")
	}
}

// Cuttle ends after a step of the try that takes main to a go-ahead that is there already.
func TestACrashAsMainFollowsItsGoAhead(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"pushed", "saved"} {
		g := newGoFixture(t, twoInstances)
		g.ok(g.r.CheckMain(ctx, g.main))
		g.server("config", "receive.hideRefs", mainRef)
		c := g.merge("f", "one")
		if err := g.r.PushMain(ctx, c); err == nil {
			t.Fatal("it went through")
		}
		landed := g.at(goRef)
		g.server("config", "--unset", "receive.hideRefs")
		g.r.sign.step = func(s string) {
			if s == step {
				panic(step)
			}
		}
		func() {
			defer func() {
				if recover() != step {
					t.Errorf("no crash at %s", step)
				}
			}()
			g.r.PushMain(ctx, c)
		}()
		g.open()
		g.ok(g.r.PushMain(ctx, c))
		g.has(c)
		if g.at(goRef) != landed {
			t.Errorf("%s: another go-ahead", step)
		}
		g.change("two")
		g.has(g.main)
	}
}

// Any field that is signed makes another go-ahead of it, but the three that say which one it is.
func TestTheSameGoAhead(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	s := g.r.sign
	k, err := s.mine(ctx, g.at(goRef))
	g.ok(err)
	other := strings.Repeat("0", 40)
	for name, c := range map[string]struct {
		change func(*goahead.Record)
		same   bool
	}{
		"nothing": {func(*goahead.Record) {}, true},
		"which one it is": {func(r *goahead.Record) {
			r.Number, r.Prev, r.At = 9, strings.Repeat("0", 64), "2026-01-01T00:00:00Z"
		}, true},
		"the term":           {func(r *goahead.Record) { r.Term++ }, false},
		"a commit":           {func(r *goahead.Record) { r.Instances[1].Commit = other }, false},
		"the files":          {func(r *goahead.Record) { r.Instances[1].Files = strings.Repeat("0", 64) }, false},
		"an instance less":   {func(r *goahead.Record) { r.Instances = r.Instances[:1] }, false},
		"an instance's name": {func(r *goahead.Record) { r.Instances[1].Name = "plc-3" }, false},
		"not signable":       {func(r *goahead.Record) { r.Complete = false }, false},
	} {
		rec := k.rec
		rec.Instances = slices.Clone(rec.Instances)
		c.change(&rec)
		if got := s.same(k, rec); got != c.same {
			t.Errorf("%s: %v", name, got)
		}
	}
	s.key = g.other
	if s.same(k, k.rec) {
		t.Error("another key's is the same")
	}
	if s.same(known{}, k.rec) {
		t.Error("none is the same")
	}
}

// What the server has of a change is asked of it, and never taken from how the push ended.
func TestReached(t *testing.T) {
	t.Parallel()
	is := func(t *testing.T, g *goFixture, c string, main, told bool) {
		t.Helper()
		if got, err := g.r.Reached(ctx, c); err != nil || got != (builder.Reached{Main: main, GoAhead: told}) {
			t.Errorf("%+v %v, want main %v, go-ahead %v", got, err, main, told)
		}
	}
	start := func(t *testing.T) *goFixture {
		t.Parallel()
		g := newGoFixture(t, twoInstances)
		g.ok(g.r.CheckMain(ctx, g.main))
		return g
	}
	t.Run("nothing, and all", func(t *testing.T) {
		g := start(t)
		c := g.merge("f", "one")
		is(t, g, c, false, false)
		g.ok(g.r.PushMain(ctx, c))
		is(t, g, c, true, true)
		g.change("two")
		is(t, g, c, true, true)
	})
	// The answer is lost and the server is gone after it: Cuttle saved nothing of what landed.
	for _, main := range []bool{true, false} {
		t.Run(fmt.Sprint("a lost answer, main landed ", main), func(t *testing.T) {
			g := start(t)
			if !main {
				g.server("config", "receive.hideRefs", mainRef)
			}
			c, gone := g.merge("f", "one"), filepath.Join(t.TempDir(), "gone")
			real := g.r.git
			g.r.git = filepath.Join(filepath.Dir(gone), "git")
			if err := os.WriteFile(g.r.git, []byte(fmt.Sprintf(
				"#!/bin/sh\ncase \"$*\" in *file://*) [ -e %[1]q ] && { echo no route >&2; exit 128; };; esac\ncase \"$*\" in *\" push \"*) %[2]q \"$@\" >/dev/null 2>&1; : > %[1]q; echo hung up >&2; exit 128;; esac\nexec %[2]q \"$@\"\n", gone, real)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := g.r.PushMain(ctx, c); err == nil {
				t.Fatal("it was answered")
			}
			if got, err := g.r.Reached(ctx, c); err == nil {
				t.Errorf("the server is gone, and it says %+v", got)
			}
			tip := g.at(goRef)
			if g.goRefs()["go"] == tip || g.goRefs()["pending"] != tip {
				t.Fatal("this isn't the case that it is for")
			}
			g.open()
			is(t, g, c, main, true)
			if !main {
				g.server("config", "--unset", "receive.hideRefs")
			}
			g.ok(g.r.PushMain(ctx, c))
			g.has(c)
			if g.at(goRef) != tip {
				t.Error("another go-ahead went there after the restart")
			}
		})
	}
	t.Run("somebody's commit on main", func(t *testing.T) {
		g := start(t)
		was := g.main
		c := g.merge("f", "one")
		by := func(on string) {
			g.server("update-ref", mainRef, g.server("commit-tree", was+"^{tree}", "-p", on, "-m", "by hand"))
		}
		by(was)
		is(t, g, c, false, false)
		g.server("update-ref", mainRef, was)
		g.ok(g.r.PushMain(ctx, c))
		by(c)
		is(t, g, c, true, true)
	})
	t.Run("another builder's go-ahead", func(t *testing.T) {
		g := start(t)
		c := g.merge("f", "one")
		_, first := g.record(g.remote, g.at(goRef))
		put := func(prev string) {
			t.Helper()
			rec, sig, err := g.other.Sign(goahead.Record{Term: 2, Number: 9, Prev: prev, At: "2026-01-01T00:00:00Z", Complete: true,
				Instances: []goahead.Instance{{Name: "plc-1", Commit: strings.Repeat("1", 40), Files: strings.Repeat("0", 64)}}})
			g.ok(err)
			g.server("update-ref", goRef, g.putFiles(map[string][]byte{goahead.RecordFile: rec, goahead.SignatureFile: sig}))
		}
		put(goahead.Hash(first))
		is(t, g, c, false, false)
		put(strings.Repeat("5", 64))
		if got, err := g.r.Reached(ctx, c); err == nil {
			t.Errorf("nobody can know, and it says %+v", got)
		}
	})
	t.Run("without a key", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, nil)
		c := f.commit(t, "", "a", "one")
		if got, err := f.r.Reached(ctx, c); err != nil || got != (builder.Reached{}) {
			t.Errorf("%+v %v", got, err)
		}
		git(t, f.sys, "update-ref", "refs/heads/main", c)
		if err := f.r.PushMain(ctx, c); err != nil {
			t.Fatal(err)
		}
		if got, err := f.r.Reached(ctx, c); err != nil || got != (builder.Reached{Main: true}) {
			t.Errorf("%+v %v", got, err)
		}
	})
}
