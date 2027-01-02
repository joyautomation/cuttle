package remote

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
)

// goFixture is a system repo with a key, and a git server that has its main.
type goFixture struct {
	*fixture
	t          *testing.T
	key, other *goahead.PrivateKey // plc-1, which this Reef is, and plc-2
	repo       *gitws.Repo
	log        []string
	main       string // local main
	alone      bool   // no --builder-key: nothing says that another builder can exist
}

const (
	oneInstance  = "version: 1\ninstances: [{name: plc-1}]\nassign: []\n"
	twoInstances = "version: 1\ninstances: [{name: plc-1}, {name: plc-2}]\nassign: []\nroles: [{role: builder, on: plc-1}]\n"
)

func newGoFixture(t *testing.T, systemYAML string) *goFixture {
	t.Helper()
	g := &goFixture{t: t, fixture: newFixture(t, func(c *Config) { c.NoCI, c.Checks, c.APIBase, c.Repo = true, nil, "", "" })}
	var err error
	if g.key, err = goahead.NewKey("plc-1", ""); err != nil {
		t.Fatal(err)
	}
	if g.other, err = goahead.NewKey("plc-2", g.key.System); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(g.sys, 0o700); err != nil {
		t.Fatal(err)
	}
	g.alone = systemYAML == oneInstance
	g.open()
	g.merge("system.yaml", systemYAML)
	g.server("fetch", "-q", g.sys, g.main+":refs/heads/main")
	return g
}

// open is a start of Reef: nothing in memory is kept.
func (g *goFixture) open() {
	g.t.Helper()
	var err error
	if g.repo, err = gitws.Open(ctx, g.sys, filepath.Join(filepath.Dir(g.sys), "git"), nil); err != nil {
		g.t.Fatal(err)
	}
	old := g.r
	if g.r, err = New(old.cfg); err != nil {
		g.t.Fatal(err)
	}
	g.r.trace = old.trace
	others := []goahead.PublicKey{g.other.Public()}
	if g.alone {
		others = nil
	}
	if err := g.r.Sign(g.repo, g.key, others, func(f string, a ...any) {
		g.log = append(g.log, fmt.Sprintf(f, a...))
	}); err != nil {
		g.t.Fatal(err)
	}
}

// merge puts a new commit on local main.
func (g *goFixture) merge(file, content string) string {
	g.t.Helper()
	g.main = g.commit(g.t, g.main, file, content)
	git(g.t, g.sys, "update-ref", "refs/heads/main", g.main)
	return g.main
}

func (g *goFixture) server(args ...string) string { g.t.Helper(); return git(g.t, g.remote, args...) }

// at is what the server's ref names, "" for nothing.
func (g *goFixture) at(ref string) string {
	g.t.Helper()
	return g.server("for-each-ref", "--format=%(objectname)", ref)
}

func (g *goFixture) goRefs() map[string]string {
	g.t.Helper()
	m, err := g.repo.GoRefs(ctx)
	if err != nil {
		g.t.Fatal(err)
	}
	return m
}

func (g *goFixture) record(dir, oid string) (goahead.Record, []byte) {
	g.t.Helper()
	data := []byte(git(g.t, dir, "cat-file", "blob", oid+":go.json") + "\n")
	sig := []byte(git(g.t, dir, "cat-file", "blob", oid+":go.sig") + "\n")
	keys, err := goahead.NewKeys(g.key.Public(), g.other.Public())
	if err != nil {
		g.t.Fatal(err)
	}
	r, err := keys.Open(data, sig)
	if err != nil {
		g.t.Fatal(err)
	}
	return r, data
}

// has checks that the server has commit and a go-ahead for it, that every go-ahead there
// follows the one before, and that no number was given out twice.
func (g *goFixture) has(commit string) goahead.Record {
	g.t.Helper()
	if got := g.at(mainRef); got != commit {
		g.t.Fatalf("the server's main is %q, want %s", got, commit)
	}
	tip := g.at(goRef)
	if tip == "" {
		g.t.Fatal("the server has no go-ahead")
	}
	top, _ := g.record(g.remote, tip)
	names, err := g.repo.InstancesAt(ctx, commit)
	if err != nil {
		g.t.Fatal(err)
	}
	sum, err := g.repo.FilesSum(ctx, commit)
	if err != nil {
		g.t.Fatal(err)
	}
	if len(top.Instances) != len(names) {
		g.t.Errorf("it names %v, want %v", top.Instances, names)
	}
	for _, n := range names {
		if i, _ := top.For(n); i.Commit != commit || i.Files != sum {
			g.t.Errorf("for %s: %+v, want %s %s", n, i, commit, sum)
		}
	}
	made := map[uint64]string{}
	above := top
	for oid := tip; ; {
		r, data := g.record(g.remote, oid)
		made[r.Number] = oid
		if oid != tip && (above.Prev != goahead.Hash(data) || r.Number >= above.Number) {
			g.t.Errorf("number %d doesn't follow %d", above.Number, r.Number)
		}
		above = r
		if r.Prev == "" {
			break
		}
		oid = g.server("rev-parse", oid+"^1")
	}
	for name, oid := range g.goRefs() {
		r, _ := g.record(g.sys, oid)
		if was := made[r.Number]; was != "" && was != oid {
			g.t.Errorf("number %d was given out twice: %s has %s", r.Number, name, oid)
		}
		made[r.Number] = oid
	}
	if g.goRefs()["go"] != tip {
		g.t.Errorf("saved as last: %s, the server has %s", g.goRefs()["go"], tip)
	}
	return top
}

func (g *goFixture) ok(err error) {
	g.t.Helper()
	if err != nil {
		g.t.Fatalf("%v\n%s", err, strings.Join(g.log, "\n"))
	}
}

func (g *goFixture) refused(err error, want string) {
	g.t.Helper()
	var ref *builder.RefusedError
	if !errors.As(err, &ref) || !strings.Contains(ref.Why, want) {
		g.t.Errorf("got %v, want a refusal with %q", err, want)
	}
}

// change is a whole change: the look before, the merge, the push.
func (g *goFixture) change(content string) {
	g.t.Helper()
	g.ok(g.r.CheckMain(ctx, g.main))
	g.ok(g.r.PushMain(ctx, g.merge("f", content)))
}

func (g *goFixture) hook(name, script string) {
	g.t.Helper()
	p := filepath.Join(g.remote, "hooks", name)
	if script == "" {
		os.Remove(p)
	} else if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		g.t.Fatal(err)
	}
}

const refuseGo = `case "$1" in refs/reef/*) echo "no such refs here" >&2; exit 1;; esac`

func (g *goFixture) logged(want string) {
	g.t.Helper()
	if !strings.Contains(strings.Join(g.log, "\n"), want) {
		g.t.Errorf("the log doesn't say %q:\n%s", want, strings.Join(g.log, "\n"))
	}
}

func TestEachPushTakesAGoAheadAlong(t *testing.T) {
	t.Parallel()
	for name, sys := range map[string]string{"one": oneInstance, "two": twoInstances} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGoFixture(t, sys)
			if warn, err := g.r.StartSigning(ctx, g.main); warn != "" || err != nil {
				t.Fatal(warn, err)
			}
			if r := g.has(g.main); r.Number != 1 || r.Term != 1 || r.Prev != "" || r.Builder != "plc-1" {
				t.Errorf("the first: %+v", r)
			}
			g.change("one")
			g.change("two")
			if r := g.has(g.main); r.Number != 3 {
				t.Errorf("the third: %+v", r)
			}
			before := g.at(goRef)
			g.ok(g.r.PushMain(ctx, g.main)) // again, as after a crash
			g.open()
			g.ok(g.r.PushMain(ctx, g.main))
			g.ok(g.r.CheckMain(ctx, g.main))
			if g.at(goRef) != before {
				t.Error("a push that was through made another go-ahead")
			}
			// One fetch of the ref brings all the versions named.
			dir := t.TempDir()
			git(t, dir, "init", "-q", "--bare")
			git(t, dir, "fetch", "-q", g.remote, goRef)
			git(t, dir, "cat-file", "-e", g.main)
			if len(g.goRefs()) != 1 {
				t.Errorf("left behind: %v", g.goRefs())
			}
			g.noSecretAnywhere(t)
		})
	}
}

// Without a key nothing is new on the wire.
func TestWithoutAKeyThePushIsTodays(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	c := f.commit(t, "", "a", "one")
	if err := f.r.CheckMain(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := f.r.PushMain(ctx, c); err != nil {
		t.Fatal(err)
	}
	if f.r.Signs() || f.r.CanSign(ctx, "nonsense", true) != nil {
		t.Error("it signs")
	}
	last := f.calls[len(f.calls)-1]
	want := []string{"push", "--porcelain", "--no-verify", pushedSide, "--no-follow-tags", "file://" + f.remote, c + ":refs/heads/main"}
	if len(f.calls) != 2 || !slices.Equal(last[len(last)-len(want):], want) {
		t.Errorf("%d calls, the last %v", len(f.calls), last)
	}
}

// What landed is the server's, not what is on its way there.
func TestLanded(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	if _, err := g.r.Landed(ctx); !errors.Is(err, ErrNoGoAhead) {
		t.Errorf("before any push: %v", err)
	}
	first := g.main
	g.ok(g.r.PushMain(ctx, first))
	g.merge("a", "two")
	r, err := g.r.Landed(ctx)
	if err != nil || r.Number != 1 || len(r.Instances) != 2 || r.Instances[1].Commit != first {
		t.Fatalf("%+v %v", r, err)
	}
	g.open() // known after a restart, without the server
	if again, err := g.r.Landed(ctx); err != nil || again.Number != 1 {
		t.Errorf("after a restart: %+v %v", again, err)
	}
	g.ok(g.r.PushMain(ctx, g.main))
	if r, err := g.r.Landed(ctx); err != nil || r.Number != 2 || r.Instances[1].Commit != g.main {
		t.Errorf("%+v %v", r, err)
	}
	if _, err := newFixture(t, nil).r.Landed(ctx); err == nil || errors.Is(err, ErrNoGoAhead) {
		t.Errorf("where nothing is signed: %v", err)
	}
}

// Reef ends after any step of a push, starts again, and pushes the same version or,
// after a change of mind, another one.
func TestACrashAtEachStep(t *testing.T) {
	t.Parallel()
	type crash struct{ step string }
	for _, start := range []string{"no go-ahead yet", "one before"} {
		for _, step := range []string{"main alone", "given up", "written", "pending", "pushed", "saved"} {
			if step == "main alone" && start == "one before" {
				continue // that step is for the first only
			}
			for _, then := range []string{"the same", "another"} {
				t.Run(start+"/"+step+"/"+then, func(t *testing.T) {
					t.Parallel()
					g := newGoFixture(t, oneInstance)
					if start == "one before" {
						g.ok(g.r.CheckMain(ctx, g.main))
					}
					if step == "given up" {
						// A push that the server's disk refused leaves one that waits.
						g.hook("pre-receive", "exit 1")
						if start == "no go-ahead yet" {
							g.hook("pre-receive", `while read o n r; do case $r in refs/reef/*) kill -9 $PPID;; esac; done`)
						}
						if err := g.r.PushMain(ctx, g.merge("f", "refused")); err == nil {
							t.Fatal("it went through")
						}
						g.hook("pre-receive", "")
						if g.goRefs()["pending"] == "" {
							t.Fatal("nothing waits")
						}
					}
					hit := false
					g.r.sign.step = func(s string) {
						if s == step {
							hit = true
							panic(crash{s})
						}
					}
					func() {
						defer func() {
							if x := recover(); x != nil {
								if _, ok := x.(crash); !ok {
									panic(x)
								}
							}
						}()
						g.r.PushMain(ctx, g.merge("f", "one"))
					}()
					if !hit {
						t.Fatal("no crash there")
					}
					waited := g.goRefs()["pending"]
					g.open()
					if then == "another" {
						g.merge("f", "two")
					}
					g.ok(g.r.PushMain(ctx, g.main))
					g.has(g.main)
					if then == "the same" && (step == "pending" || step == "pushed" || step == "saved") && g.at(goRef) != waited {
						t.Errorf("it pushed %s, not the one that it had saved, %s", g.at(goRef), waited)
					}
					g.change("three")
					g.has(g.main)
				})
			}
		}
	}
}

// A push whose answer is lost isn't a refusal, and nor is it another builder.
func TestALostAnswer(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	// The hook ends the server's git after both refs moved.
	g.hook("post-receive", "kill -9 $PPID")
	g.ok(g.r.PushMain(ctx, g.merge("f", "one")))
	g.hook("post-receive", "")
	g.has(g.main)
	g.change("two")
	g.has(g.main)
}

// One that was given up arrives late: the next one follows it.
func TestAGivenUpOneArrivesLate(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, oneInstance)
	g.ok(g.r.CheckMain(ctx, g.main))
	g.hook("pre-receive", "exit 1")
	first := g.merge("f", "one")
	g.refused(g.r.PushMain(ctx, first), "pre-receive")
	late := g.goRefs()["pending"]
	second := g.merge("f", "two")
	g.refused(g.r.PushMain(ctx, second), "pre-receive")
	g.hook("pre-receive", "")
	if g.goRefs()["given-up/2"] != late {
		t.Fatalf("not kept: %v", g.goRefs())
	}
	g.server("fetch", "-q", g.sys, late+":"+goRef, first+":refs/heads/main")
	g.open()
	g.ok(g.r.PushMain(ctx, second))
	if r := g.has(second); r.Number != 4 {
		t.Errorf("number %d", r.Number) // 3 follows 1, and stays given up
	}
	// One of ours that is older than the last isn't taken up again.
	third := g.goRefs()["given-up/3"]
	g.server("fetch", "-q", g.sys, "+"+third+":"+goRef)
	g.refused(g.r.CheckMain(ctx, second), "an older one, number 3")
}

// main is on the server and its go-ahead isn't: somebody let the change in by hand.
func TestMainIsThereAlone(t *testing.T) {
	t.Parallel()
	for _, sys := range []string{oneInstance, twoInstances} {
		g := newGoFixture(t, sys)
		g.ok(g.r.CheckMain(ctx, g.main))
		c := g.merge("f", "one")
		g.server("fetch", "-q", g.sys, c+":refs/heads/main")
		g.ok(g.r.PushMain(ctx, c))
		g.has(c)
		// And seen by the look before the next change.
		c = g.merge("f", "two")
		g.server("fetch", "-q", g.sys, c+":refs/heads/main")
		g.ok(g.r.CheckMain(ctx, c))
		g.has(c)
	}
}

// With the go-ahead refused, main alone there isn't enough for several instances.
func TestMainAloneIsNotPushed(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	g.hook("update", refuseGo)
	c := g.merge("f", "one")
	g.server("fetch", "-q", g.sys, c+":refs/heads/main")
	g.refused(g.r.PushMain(ctx, c), "several instances")
	// A start then isn't refused, since go-aheads had landed there.
	g.open()
	if warn, err := g.r.StartSigning(ctx, c); err != nil || !strings.Contains(warn, "several instances") {
		t.Errorf("%q %v", warn, err)
	}
}

// A server that takes no go-aheads: one instance goes on as today, several stop, and
// never does main go up alone.
func TestAServerThatTakesNone(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(g *goFixture){
		"no atomic push": func(g *goFixture) { g.server("config", "receive.advertiseAtomic", "false") },
		"a hook":         func(g *goFixture) { g.hook("update", refuseGo) },
		"a hidden ref":   func(g *goFixture) { g.server("config", "receive.hideRefs", "refs/reef") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGoFixture(t, oneInstance)
			set(g)
			if warn, err := g.r.StartSigning(ctx, g.main); err != nil || !strings.Contains(warn, "without one") {
				t.Errorf("one instance: %q %v", warn, err)
			}
			for _, x := range []string{"one", "two"} {
				g.change(x)
				if g.at(mainRef) != g.main || g.at(goRef) != "" {
					t.Errorf("%s: main %s, go-ahead %s", x, g.at(mainRef), g.at(goRef))
				}
			}
			g.logged("without a go-ahead")
			// A change to two instances is refused before it is on main.
			g.refused(g.r.CanSign(ctx, g.commit(t, g.main, "system.yaml", twoInstances), true), "several instances")

			g = newGoFixture(t, twoInstances)
			set(g)
			before := g.main
			if _, err := g.r.StartSigning(ctx, g.main); err == nil {
				t.Error("several instances: it starts")
			} else {
				g.refused(err, "several instances")
			}
			g.refused(g.r.CheckMain(ctx, g.main), "several instances")
			if err := g.r.PushMain(ctx, g.merge("f", "one")); err == nil {
				t.Error("several instances: pushed")
			}
			if g.at(mainRef) != before {
				t.Error("main went up alone")
			}
		})
	}
}

// The setting changed after go-aheads had landed: the start isn't refused.
func TestTheServerStopsTakingThem(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	g.change("one")
	on := g.main
	g.server("config", "receive.advertiseAtomic", "false")
	g.open()
	if warn, err := g.r.StartSigning(ctx, g.main); err != nil || !strings.Contains(warn, "atomic") {
		t.Errorf("%q %v", warn, err)
	}
	g.refused(g.r.CanSign(ctx, g.main, true), "atomic")
	if err := g.r.CanSign(ctx, g.main, false); err != nil {
		t.Errorf("the server was asked: %v", err)
	}
	g.refused(g.r.PushMain(ctx, g.merge("f", "two")), "atomic")
	if g.at(mainRef) != on {
		t.Error("main went up alone")
	}

	// One instance: with a hook, a go-ahead goes nowhere alone, so nothing proves that the
	// ref is refused for good. main isn't pushed alone.
	g = newGoFixture(t, oneInstance)
	g.ok(g.r.CheckMain(ctx, g.main))
	on = g.main
	g.hook("update", refuseGo)
	g.refused(g.r.PushMain(ctx, g.merge("f", "one")), "hook declined")
	if g.at(mainRef) != on {
		t.Error("main went up alone")
	}
}

func TestTheGoAheadIsGone(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, oneInstance)
	g.ok(g.r.CheckMain(ctx, g.main))
	g.change("one")
	last := g.at(goRef)
	g.server("update-ref", "-d", goRef)
	g.ok(g.r.CheckMain(ctx, g.main))
	if g.at(goRef) != last {
		t.Error("it wasn't put back")
	}
	g.logged("is gone from the git server")
	g.server("update-ref", "-d", goRef)
	g.change("two")
	g.has(g.main)
	// Gone, and refused from now on: today's push.
	g.server("update-ref", "-d", goRef)
	g.hook("update", refuseGo)
	g.ok(g.r.CheckMain(ctx, g.main))
	g.ok(g.r.PushMain(ctx, g.merge("f", "three")))
	if g.at(mainRef) != g.main || g.at(goRef) != "" {
		t.Error("not as today")
	}

	g = newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	on := g.main
	g.server("update-ref", "-d", goRef)
	g.refused(g.r.CheckMain(ctx, g.main), "gone from the git server")
	g.logged("If no other builder has taken over since")
	g.refused(g.r.PushMain(ctx, g.merge("f", "one")), "gone from the git server")
	if g.at(mainRef) != on || g.at(goRef) != "" {
		t.Error("something was pushed")
	}
	// The line in the log puts it right.
	line := g.log[0][strings.Index(g.log[0], "git --git-dir"):]
	if err := typed(t, t.TempDir(), line); err != nil {
		t.Fatal(err)
	}
	g.ok(g.r.PushMain(ctx, g.main))
	g.has(g.main)
}

// put makes a go-ahead by k that follows what the server has, and puts it there.
func (g *goFixture) put(k *goahead.PrivateKey, term, number uint64) string {
	g.t.Helper()
	sum, _ := g.repo.FilesSum(ctx, g.main)
	data, sig, err := k.Sign(goahead.Record{Term: term, Number: number, At: "2026-01-02T03:04:05Z", Complete: true,
		Instances: []goahead.Instance{{Name: "plc-1", Commit: g.main, Files: sum}, {Name: "plc-2", Commit: g.main, Files: sum}}})
	g.ok(err)
	return g.putFiles(map[string][]byte{"go.json": data, "go.sig": sig})
}

func (g *goFixture) putFiles(files map[string][]byte) string {
	g.t.Helper()
	wt := g.t.TempDir()
	git(g.t, wt, "init", "-q")
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(wt, n), b, 0o600); err != nil {
			g.t.Fatal(err)
		}
	}
	git(g.t, wt, "add", "-A")
	git(g.t, wt, "commit", "-q", "-m", "x")
	git(g.t, wt, "push", "-q", "--force", g.remote, "HEAD:"+goRef)
	return git(g.t, wt, "rev-parse", "HEAD")
}

func TestAnotherBuilderTookOver(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before the look", "between the look and the push", "at the start", "with nothing saved here"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			g := newGoFixture(t, twoInstances)
			if when != "with nothing saved here" {
				g.ok(g.r.CheckMain(ctx, g.main))
			}
			on := g.main
			theirs := ""
			took := func() { theirs = g.put(g.other, 2, 9) }
			const says = "plc-2 is the builder now (term 2)"
			switch when {
			case "between the look and the push":
				g.r.sign.step = func(s string) {
					if s == "pending" {
						took()
					}
				}
			case "at the start":
				took()
				g.open()
				if warn, err := g.r.StartSigning(ctx, g.main); err != nil || !strings.Contains(warn, says) {
					t.Errorf("%q %v", warn, err)
				}
			default:
				took()
				g.refused(g.r.CheckMain(ctx, g.main), says)
			}
			g.refused(g.r.PushMain(ctx, g.merge("f", "one")), says)
			if s := g.r.TakenOver(); !strings.Contains(s, says) {
				t.Errorf("the standing notice: %q", s)
			}
			if who, err := Leader(ctx, g.r.sign.store); who != "plc-2" || err != nil {
				t.Errorf("the leader is %q, %v", who, err)
			}
			g.open()
			// Also when the server is back at what this builder wrote last, or empty.
			g.server("update-ref", "-d", goRef)
			g.refused(g.r.PushMain(ctx, g.main), says)
			if g.at(mainRef) != on || g.at(goRef) != "" || theirs == "" {
				t.Error("something was pushed")
			}
		})
	}
}

// What the server has instead of ours, and isn't a newer builder's: Reef stops, writes
// nothing over it, and doesn't step down for good.
func TestAGoAheadThatIsNotOurs(t *testing.T) {
	t.Parallel()
	stranger, err := goahead.NewKey("plc-2", "")
	if err != nil {
		t.Fatal(err)
	}
	junk := map[string][]byte{"go.json": []byte("{}\n"), "go.sig": []byte("x\n")}
	for name, tc := range map[string]struct {
		put         func(g *goFixture)
		want, tells string
	}{
		"a stranger's":           {func(g *goFixture) { g.put(stranger, 9, 9) }, "no key held here signed it", "somebody else"},
		"no signature":           {func(g *goFixture) { g.putFiles(junk) }, "signature can't be read", "somebody else"},
		"a third file":           {func(g *goFixture) { x := maps.Clone(junk); x["more"] = nil; g.putFiles(x) }, "isn't this Reef's last one", "somebody else"},
		"one far too large":      {func(g *goFixture) { g.putFiles(map[string][]byte{"go.json": make([]byte, 1<<20), "go.sig": nil}) }, "isn't this Reef's last one", "somebody else"},
		"the other's, my term":   {func(g *goFixture) { g.put(g.other, 1, 9) }, "it is of plc-2, term 1", "put the last one back"},
		"an older one of ours":   {func(g *goFixture) { g.server("update-ref", goRef, g.goRefs()["go"]+"^1") }, "an older one, number 1", "restored from a copy"},
		"our key, not from here": {func(g *goFixture) { g.put(g.key, 1, 9) }, "didn't make it", "copy of the key"},
		"our key, a higher term": {func(g *goFixture) { g.put(g.key, 2, 9) }, "didn't make it", "copy of the key"},
		"a blob": {func(g *goFixture) {
			p := filepath.Join(g.t.TempDir(), "x")
			g.ok(os.WriteFile(p, []byte("junk"), 0o600))
			g.server("update-ref", goRef, g.server("hash-object", "-w", p))
		}, "isn't this Reef's last one", "somebody else"},
		"a tree":                  {func(g *goFixture) { g.server("update-ref", goRef, g.server("rev-parse", g.main+"^{tree}")) }, "isn't this Reef's last one", "somebody else"},
		"a version of the system": {func(g *goFixture) { g.server("update-ref", goRef, g.main) }, "isn't this Reef's last one", "somebody else"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGoFixture(t, twoInstances)
			g.ok(g.r.CheckMain(ctx, g.main))
			g.change("one")
			last, on := g.at(goRef), g.main
			tc.put(g)
			there := g.at(goRef)
			g.refused(g.r.CheckMain(ctx, g.main), tc.want)
			g.logged(tc.tells)
			g.open()
			g.refused(g.r.PushMain(ctx, g.merge("f", "two")), tc.want)
			if g.at(mainRef) != on || g.at(goRef) != there {
				t.Error("something was pushed")
			}
			if left, _ := filepath.Glob(filepath.Join(g.r.cfg.Scratch, "look-*")); len(left) > 0 {
				t.Errorf("left behind: %v", left)
			}
			// A person puts the last one back, and it goes on.
			git(t, g.sys, "push", "-q", "--force", g.remote, last+":"+goRef)
			g.ok(g.r.PushMain(ctx, g.main))
			g.has(g.main)
		})
	}
}

// Nothing is saved here and the server has a go-ahead of this key: the repo was lost.
func TestNothingSavedAndOursIsThere(t *testing.T) {
	t.Parallel()
	for _, sys := range []string{oneInstance, twoInstances} {
		g := newGoFixture(t, sys)
		g.ok(g.r.CheckMain(ctx, g.main))
		g.change("one")
		there := g.at(goRef)
		g.ok(g.repo.DropGoRef(ctx, "go"))
		g.open()
		g.log = nil
		warn, err := g.r.StartSigning(ctx, g.main)
		if sys == twoInstances { // no start at all
			g.refused(err, "didn't make it")
		} else if err != nil || !strings.Contains(warn, "didn't make it") {
			t.Errorf("%q %v", warn, err)
		}
		g.refused(g.r.PushMain(ctx, g.merge("f", "two")), "didn't make it")
		if g.at(goRef) != there {
			t.Error("it was signed over")
		}
		git(t, g.sys, "fetch", "-q", g.remote, "+"+goRef+":"+goRef)
		g.ok(g.r.PushMain(ctx, g.main))
		g.has(g.main)
	}
}

func TestTheFirstGoAheadNeedsTheSameMain(t *testing.T) {
	t.Parallel()
	for _, server := range []string{"behind", "changed by hand", "empty"} {
		t.Run(server, func(t *testing.T) {
			t.Parallel()
			set := func(g *goFixture) {
				switch server {
				case "behind":
					g.merge("f", "one")
				case "changed by hand":
					c := g.commit(t, g.main, "hand", "x")
					g.server("fetch", "-q", g.sys, "+"+c+":refs/heads/main")
				case "empty":
					g.server("update-ref", "-d", mainRef)
				}
			}
			g := newGoFixture(t, oneInstance)
			set(g)
			if _, err := g.r.StartSigning(ctx, g.main); err != nil {
				t.Fatal(err)
			}
			if g.at(goRef) != "" {
				t.Error("one was signed")
			}
			if server != "changed by hand" {
				g.ok(g.r.PushMain(ctx, g.main))
				g.has(g.main)
			}

			g = newGoFixture(t, twoInstances)
			set(g)
			before := g.at(mainRef)
			if warn, err := g.r.StartSigning(ctx, g.main); err != nil || !strings.Contains(warn, "by hand once") {
				t.Errorf("%q %v", warn, err)
			}
			line := g.log[0][strings.Index(g.log[0], "git --git-dir"):]
			if err := g.r.CheckMain(ctx, g.main); err == nil {
				t.Error("taken")
			}
			if err := g.r.PushMain(ctx, g.main); err == nil || g.at(mainRef) != before || g.at(goRef) != "" {
				t.Errorf("%v; main %s", err, g.at(mainRef))
			}
			// The line in the log puts it right, and never over a main that isn't Reef's.
			err := typed(t, t.TempDir(), line)
			if server == "changed by hand" {
				if err == nil || g.at(mainRef) != before {
					t.Errorf("%v; main %s", err, g.at(mainRef))
				}
				return
			}
			g.ok(err)
			g.ok(g.r.PushMain(ctx, g.main))
			g.has(g.main)
		})
	}
}

func TestWhatCannotBeSigned(t *testing.T) {
	t.Parallel()
	bad := func(g *goFixture) string {
		wt := t.TempDir()
		git(t, wt, "init", "-q", "-b", "x")
		git(t, wt, "fetch", "-q", g.sys, g.main)
		git(t, wt, "checkout", "-q", "--detach", g.main)
		os.Symlink("system.yaml", filepath.Join(wt, "link"))
		git(t, wt, "add", "-A")
		git(t, wt, "commit", "-q", "-m", "x")
		git(t, wt, "push", "-q", g.sys, "HEAD:refs/heads/tmp-link")
		return git(t, wt, "rev-parse", "HEAD")
	}
	for _, sys := range []string{oneInstance, twoInstances} {
		g := newGoFixture(t, sys)
		g.ok(g.r.CheckMain(ctx, g.main))
		c := bad(g)
		for _, ask := range []bool{true, false} {
			g.refused(g.r.CanSign(ctx, c, ask), `"link" is a symlink`)
		}
		g.ok(g.r.CanSign(ctx, g.main, true))
		on := g.main
		g.refused(g.r.PushMain(ctx, c), "symlink")
		if g.at(mainRef) != on {
			t.Error("pushed")
		}
	}
	// It is on both mains from before the key: one instance goes on, and the change that
	// repairs it gets the first go-ahead.
	g := newGoFixture(t, oneInstance)
	g.main = bad(g)
	git(t, g.sys, "update-ref", "refs/heads/main", g.main)
	g.server("fetch", "-q", g.sys, g.main+":refs/heads/main")
	if warn, err := g.r.StartSigning(ctx, g.main); warn != "" || err != nil {
		t.Errorf("%q %v", warn, err)
	}
	g.logged("is a symlink")
	// It is on local main only: it goes up without a go-ahead, and that is all of it.
	h := newGoFixture(t, oneInstance)
	h.main = bad(h)
	git(t, h.sys, "update-ref", "refs/heads/main", h.main)
	for range 2 {
		h.log = nil
		h.ok(h.r.PushMain(ctx, h.main))
		h.logged("is a symlink")
		if h.at(mainRef) != h.main || h.at(goRef) != "" {
			t.Errorf("main %s, go-ahead %q", h.at(mainRef), h.at(goRef))
		}
	}
	h = newGoFixture(t, twoInstances) // several: not without one
	h.main = bad(h)
	h.server("fetch", "-q", h.sys, h.main+":refs/heads/main")
	h.refused(h.r.PushMain(ctx, h.main), "is a symlink")
	wt := t.TempDir()
	git(t, wt, "clone", "-q", g.sys, "w")
	wt = filepath.Join(wt, "w")
	git(t, wt, "rm", "-q", "link")
	git(t, wt, "commit", "-q", "-m", "x")
	git(t, wt, "push", "-q", "origin", "HEAD:main")
	g.main = git(t, wt, "rev-parse", "HEAD")
	g.ok(g.r.PushMain(ctx, g.main))
	g.has(g.main)
}

// A second instance comes with a change: the push names both.
func TestASecondInstanceComes(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, oneInstance)
	c := g.commit(t, g.main, "system.yaml", twoInstances)
	g.refused(g.r.CanSign(ctx, c, true), "no go-ahead yet")
	g.ok(g.r.CheckMain(ctx, g.main))
	g.ok(g.r.CanSign(ctx, c, true))
	g.ok(g.r.PushMain(ctx, g.merge("system.yaml", twoInstances)))
	if r := g.has(g.main); len(r.Instances) != 2 {
		t.Errorf("%+v", r)
	}
}

func TestAMainChangedByHandTakesNoGoAhead(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	before := g.at(goRef)
	hand := g.commit(t, g.main, "hand", "x")
	g.server("fetch", "-q", g.sys, hand+":refs/heads/main")
	g.refused(g.r.PushMain(ctx, g.merge("f", "one")), "rejected")
	var ref *builder.RefusedError
	if err := g.r.CheckMain(ctx, g.main); !errors.As(err, &ref) || !ref.Diverged {
		t.Errorf("%v", err)
	}
	if g.at(goRef) != before || g.at(mainRef) != hand {
		t.Error("something was pushed")
	}
}

func TestAnotherKeyInTheSameTerm(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	// The other builder's key, given to this one: the keys held are the same two.
	g.key, g.other = g.other, g.key
	g.open()
	g.refused(g.r.CheckMain(ctx, g.main), "one term belongs to one key")
}

func TestAServerThatIsDownIsNoRefusal(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	away := g.remote + ".away"
	// The hook's death is git's own "hung up": nothing is known of the push.
	g.hook("pre-receive", "mv "+g.remote+" "+away+"; kill -9 $PPID")
	err := g.r.PushMain(ctx, g.merge("f", "one"))
	if err == nil {
		t.Fatal("pushed")
	}
	if err := os.Rename(away, g.remote); err != nil {
		t.Fatal(err)
	}
	g.hook("pre-receive", "")
	g.ok(g.r.PushMain(ctx, g.main))
	g.has(g.main)
}

func TestTheLookHasALimitOnSize(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, oneInstance)
	g.putFiles(map[string][]byte{"go.json": make([]byte, goahead.MaxRecord+1), "go.sig": []byte("x")})
	if at, rec, _, err := g.r.fetchGoAhead(ctx); err != nil || rec != nil || at != g.at(goRef) {
		t.Errorf("a record that is too large was read: %d bytes at %s, %v", len(rec), at, err)
	}
	_, err := g.r.runLimited(ctx, g.r.look, lookBlocks, "hash-object", "--stdin-paths")
	if err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(t.TempDir(), "big")
	f, _ := os.Create(big)
	f.Close()
	// Bytes that don't compress, more than the limit in either shell's unit.
	b := make([]byte, 24<<20)
	x := uint32(1)
	for i := range b {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		b[i] = byte(x)
	}
	os.WriteFile(big, b, 0o600)
	data, _ := os.ReadFile(big)
	g.putFiles(map[string][]byte{"go.json": data, "go.sig": nil})
	if _, _, _, err := g.r.fetchGoAhead(ctx); err == nil {
		t.Error("a file over the limit was fetched")
	}
}

func TestKeyPlace(t *testing.T) {
	t.Parallel()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	os.MkdirAll(filepath.Join(dir, "state", "x"), 0o700)
	os.MkdirAll(filepath.Join(dir, "state-keys"), 0o700)
	os.Symlink("state/x", filepath.Join(dir, "in"))
	os.Symlink("state", filepath.Join(dir, "st"))
	for p, ok := range map[string]bool{
		"state/k": false, "state/x/k": false, "in/k": false, "state-keys/../state/k": false, "state-keys/k": true, "k": true,
	} {
		for _, d := range []string{"state", "st"} {
			if err := KeyPlace(filepath.Join(dir, p), []string{filepath.Join(dir, d), "/usr"}); (err == nil) != ok {
				t.Errorf("%s with %s: %v", p, d, err)
			}
		}
	}
	wd, _ := os.Getwd()
	rel, err := filepath.Rel(wd, filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(dir, "state", "k"), filepath.Join(rel, "k")} {
		if err := KeyPlace(p, []string{rel}); err == nil {
			t.Errorf("%s in the relative %s", p, rel)
		}
	}
	if err := KeyPlace(filepath.Join(rel, "..", "k"), []string{rel}); err != nil {
		t.Error(err)
	}
	if err := KeyPlace("/usr/k", []string{"/usr"}); err == nil {
		t.Error("/usr/k")
	}
}

// The hidden ref is why (TestAServerThatTakesNone): with a lease on nothing, a server can
// take main and refuse the go-ahead.
func TestMainNeverGoesWithALeaseOnNothing(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, oneInstance)
	c := g.merge("f", "one")
	k, err := g.r.sign.next(ctx, known{}, c, targets(known{}, c, []string{"plc-1"}, everyone))
	g.ok(err)
	if err := g.r.pushGo(ctx, k, known{}, c, false); err == nil || g.at(mainRef) == c {
		t.Errorf("%v", err)
	}
}

// The number of one that was given up isn't used again, whatever else is left of it.
func TestTheNumberOfOneGivenUp(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, oneInstance)
	g.ok(g.r.CheckMain(ctx, g.main))
	g.hook("pre-receive", "exit 1")
	g.r.PushMain(ctx, g.merge("f", "one"))
	g.r.PushMain(ctx, g.merge("f", "two"))
	g.hook("pre-receive", "")
	g.ok(g.repo.DropGoRef(ctx, "pending"))
	if g.goRefs()["given-up/2"] == "" {
		t.Fatal(g.goRefs())
	}
	g.ok(g.r.PushMain(ctx, g.main))
	if r := g.has(g.main); r.Number != 3 {
		t.Errorf("number %d", r.Number)
	}
}

func TestRefusedForGood(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]bool{
		"[remote rejected] (hook declined)":                     true,
		"[remote rejected] (pre-receive hook declined)":         true,
		"[remote rejected] (deny updating a hidden ref)":        true,
		"[remote rejected] (unpacker error)":                    false,
		"[remote rejected] (atomic push failure)":               false,
		"[remote rejected] (cannot lock ref 'refs/reef/go': x)": false,
		"[remote rejected] (failed to update ref)":              false,
		"[remote rejected] (missing necessary objects)":         false,
		"[rejected] (stale info)":                               false,
		"":                                                      false,
	} {
		if refusedForGood(line) != want {
			t.Errorf("%q: %v", line, !want)
		}
	}
	if l := goLine("To x\n!\tabc:refs/heads/main\t[a]\n!\tabc:refs/reef/go\t[b]\nDone"); l != "[b]" {
		t.Errorf("%q", l)
	}
}

// noKey is a start of Reef without the key that it had.
func (g *goFixture) noKey() (warn string) {
	g.t.Helper()
	g.open()
	g.r.sign = nil
	g.r.WithoutKey(g.repo, func(f string, a ...any) { g.log = append(g.log, fmt.Sprintf(f, a...)) })
	warn, err := g.r.StartWithoutKey(ctx, g.main)
	g.ok(err)
	return warn
}

// To leave the key out doesn't undo a step-down: main stays the new builder's.
func TestWithoutTheKeyAStepDownHolds(t *testing.T) {
	t.Parallel()
	for name, sys := range map[string]string{"one": oneInstance, "two": twoInstances} {
		for _, saved := range []string{"readable", "not readable"} {
			t.Run(name+"/"+saved, func(t *testing.T) {
				t.Parallel()
				g := newGoFixture(t, sys)
				g.alone = false
				g.open()
				g.ok(g.r.CheckMain(ctx, g.main))
				g.put(g.other, 2, 9)
				says := "plc-2 is the builder now (term 2)"
				g.refused(g.r.CheckMain(ctx, g.main), says)
				if saved == "not readable" {
					g.ok(g.repo.SetGoRef(ctx, "replaced-by", g.main))
					says = "another builder has taken over"
				}
				on, there := g.at(mainRef), g.at(goRef)
				if warn := g.noKey(); !strings.Contains(warn, says) || !strings.Contains(warn, "no change goes") {
					t.Errorf("%q", warn)
				}
				g.refused(g.r.CheckMain(ctx, g.main), says)
				g.refused(g.r.CanSign(ctx, g.main, true), says)
				g.ok(g.r.CanSign(ctx, g.main, false)) // a revert may still go onto the units
				g.refused(g.r.PushMain(ctx, g.merge("f", "one")), says)
				if g.at(mainRef) != on || g.at(goRef) != there {
					t.Error("something was pushed")
				}
				// The new builder's main has moved on: that isn't somebody's hand.
				g.server("fetch", "-q", g.sys, g.commit(t, on, "theirs", "x")+":refs/heads/main")
				g.refused(g.r.CheckMain(ctx, g.main), says)
			})
		}
	}
}

func TestWithoutTheKeyAfterAGoAhead(t *testing.T) {
	t.Parallel()
	// Several instances: main waits for the key.
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	on, there := g.main, g.at(goRef)
	const says = "Start it with the key again"
	if warn := g.noKey(); !strings.Contains(warn, says) {
		t.Errorf("%q", warn)
	}
	g.refused(g.r.CheckMain(ctx, g.main), says)
	g.refused(g.r.CanSign(ctx, g.main, true), says)
	g.refused(g.r.PushMain(ctx, g.merge("f", "one")), says)
	if g.at(mainRef) != on || g.at(goRef) != there {
		t.Error("something was pushed")
	}
	g.open() // the key is back
	g.ok(g.r.PushMain(ctx, g.main))
	g.has(g.main)

	// One: as without a key, and the log warns.
	g = newGoFixture(t, oneInstance)
	g.ok(g.r.CheckMain(ctx, g.main))
	there = g.at(goRef)
	if warn := g.noKey(); !strings.Contains(warn, "signed go-aheads before") || strings.Contains(warn, "no change goes") {
		t.Errorf("%q", warn)
	}
	g.log = nil
	g.change("one")
	if g.at(mainRef) != g.main || g.at(goRef) != there {
		t.Error("main isn't there alone")
	}
	g.logged("WARNING: main goes to the git server without a go-ahead")
	// The change that brings the second instance is refused before it is on main.
	two := g.commit(t, g.main, "system.yaml", twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	g.refused(g.r.CanSign(ctx, two, true), says)
	g.refused(g.r.PushMain(ctx, two), says)
}

// A go-ahead that never landed binds nothing, with several instances too.
func TestWithoutTheKeyAndNoneLanded(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.hook("update", refuseGo)
	if _, err := g.r.StartSigning(ctx, g.main); err == nil {
		t.Fatal("it starts")
	}
	if r := g.goRefs(); r["pending"] == "" || r["go"] != "" {
		t.Fatalf("%v", r)
	}
	if warn := g.noKey(); !strings.Contains(warn, "no other instance can follow") {
		t.Errorf("%q", warn)
	}
	g.log = nil
	g.change("one")
	if g.at(mainRef) != g.main || len(g.log) > 0 {
		t.Errorf("not as without a key: %v", g.log)
	}
}

// The new builder pushed before this one looked: main has moved away, and that must not
// read as a change by hand, for which the card has a command that puts ours back.
func TestAnotherBuilderTookOverAndPushed(t *testing.T) {
	t.Parallel()
	for name, sys := range map[string]string{"one": oneInstance, "two": twoInstances} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGoFixture(t, sys)
			g.alone = false
			g.open()
			g.ok(g.r.CheckMain(ctx, g.main))
			g.put(g.other, 2, 9)
			g.server("fetch", "-q", g.sys, g.commit(t, g.main, "theirs", "x")+":refs/heads/main")
			for range 2 { // found on the server, then as saved
				g.refused(g.r.CheckMain(ctx, g.main), "plc-2 is the builder now (term 2)")
				g.server("update-ref", "-d", goRef)
				g.alone = sys == oneInstance // and as saved with the other key left out
				g.open()
			}
		})
	}
}

// This machine was restored from a copy: the server is ahead, with this Reef's own key.
// That isn't somebody's hand, for which the card has a command that puts the older main back.
func TestARestoredMachineIsNotAChangeByHand(t *testing.T) {
	t.Parallel()
	for name, sys := range map[string]string{"one": oneInstance, "two": twoInstances} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGoFixture(t, sys)
			g.ok(g.r.CheckMain(ctx, g.main))
			old, oldGo := g.main, g.goRefs()["go"]
			g.change("one")
			g.change("two")
			git(t, g.sys, "update-ref", "refs/heads/main", old)
			git(t, g.sys, "update-ref", "refs/reef/go", oldGo)
			on := g.main
			g.main = old
			g.open()
			says := func(want string) {
				t.Helper()
				err := g.r.CheckMain(ctx, old)
				g.refused(err, want)
				var ref *builder.RefusedError
				if errors.As(err, &ref) && (ref.Diverged || !ref.Here || ref.Theirs != "") {
					t.Errorf("%+v", ref)
				}
			}
			says("didn't make it")
			g.logged("restored from a copy")
			g.logged("reef builder catch-up")
			git(t, g.sys, "fetch", "-q", g.remote, "+"+goRef+":"+goRef) // the go-ahead alone, as a catch-up that was killed leaves it
			says("this Reef signed it")
			git(t, g.sys, "fetch", "-q", g.remote, mainRef+":"+mainRef)
			g.ok(g.r.CheckMain(ctx, on))
			git(t, g.sys, "update-ref", "refs/heads/main", old)
			if sys == twoInstances {
				// Nobody's key, and none at all: neither says that a person moved main.
				g.putFiles(map[string][]byte{"go.json": []byte("{}\n"), "go.sig": []byte("x\n")})
				says("isn't this Reef's last one")
				g.server("update-ref", "-d", goRef)
				says("gone from the git server")
			}
			if g.at(mainRef) != on {
				t.Error("main was moved")
			}
		})
	}
}

// One instance in the system, and another builder's key: that builder may have taken over
// before the go-ahead went missing, so this Reef doesn't put its own back.
func TestABuilderKeyCountsAsSeveral(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, oneInstance)
	g.alone = false
	g.open()
	g.ok(g.r.CheckMain(ctx, g.main))
	g.change("one")
	on := g.main
	g.put(g.other, 2, 9)
	g.server("update-ref", "-d", goRef)
	g.refused(g.r.CheckMain(ctx, g.main), "gone from the git server")
	g.refused(g.r.PushMain(ctx, g.merge("f", "two")), "gone from the git server")
	if g.at(goRef) != "" || g.at(mainRef) != on {
		t.Error("something was pushed")
	}

	// And main never goes up alone.
	for _, set := range []func(g *goFixture){
		func(g *goFixture) { g.hook("update", refuseGo) },
		func(g *goFixture) { g.server("config", "receive.advertiseAtomic", "false") },
	} {
		g = newGoFixture(t, oneInstance)
		g.alone = false
		g.open()
		on = g.main
		set(g)
		if _, err := g.r.StartSigning(ctx, g.main); err == nil {
			t.Error("it starts")
		}
		g.refused(g.r.CheckMain(ctx, g.main), "--builder-key")
		if err := g.r.PushMain(ctx, g.merge("f", "one")); err == nil || g.at(mainRef) != on {
			t.Errorf("%v; main %s", err, g.at(mainRef))
		}
	}
}

// The look at the server's go-ahead was cut off: nothing is known, and that isn't junk.
func TestALookThatIsCutOffIsNoVerdict(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"ls-tree", "cat-file"} {
		g := newGoFixture(t, twoInstances)
		g.ok(g.r.CheckMain(ctx, g.main))
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		hit := false
		g.r.trace = func(argv, _ []string) {
			if slices.Contains(argv, at) {
				hit = true
				cancel()
			}
		}
		if _, _, _, err := g.r.fetchGoAhead(cctx); err == nil || !hit {
			t.Errorf("cut off at %s (%v): no error", at, hit)
		}
	}
	if unlessJunk(ctx, &gitErr{code: -1}) == nil {
		t.Error("a git that was killed counts as an answer")
	}
}

// The docs' lines for a stolen or lost key, as they are written: from a builder that
// refuses every change to a push that works.
func TestTheDocsLinesForANewKey(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile("../../docs/Git-server.md")
	if err != nil {
		t.Fatal(err)
	}
	_, part, ok := strings.Cut(string(doc), "### A key was stolen or lost")
	part, _, _ = strings.Cut(part, "\n## ")
	// The other blocks are for a repo made anew (TestTheListOfARepoMadeAnew).
	block := func(begins string) string {
		_, after, found := strings.Cut(part, "```sh\n"+begins)
		text, _, ends := strings.Cut(after, "```")
		if !ok || !found || !ends || strings.Contains(after, "```sh\n"+begins) {
			t.Fatalf("the docs haven't one block that begins with %q: %s", begins, part)
		}
		return begins + text
	}
	look, push, _ := strings.Cut(block("git ls-remote "), "\n") // for several instances
	lines := strings.TrimPrefix(block("git --git-dir ~/system.git for-each-ref --format='delete "), "git ")
	for name, sys := range map[string]string{"one": oneInstance, "two": twoInstances} {
		for _, lost := range []bool{false, true} { // the system repo's go-aheads too
			t.Run(fmt.Sprint(name, " lost ", lost), func(t *testing.T) {
				t.Parallel()
				var err error
				g := newGoFixture(t, sys)
				g.ok(g.r.CheckMain(ctx, g.main))
				g.change("one")
				g.hook("pre-receive", "exit 1") // leaves one that waits and one given up
				for _, c := range []string{"x", "y"} {
					if g.r.PushMain(ctx, g.merge("f", c)) == nil {
						t.Fatal("pushed")
					}
				}
				g.hook("pre-receive", "")
				git(t, g.sys, "update-ref", "refs/heads/main", g.at(mainRef))
				g.main = g.at(mainRef)
				if lost {
					for n := range g.goRefs() {
						g.ok(g.repo.DropGoRef(ctx, n))
					}
				}
				if g.key, err = goahead.NewKey("plc-1", g.key.System); err != nil {
					t.Fatal(err)
				}
				g.open()
				if err := g.r.CheckMain(ctx, g.main); err == nil {
					t.Fatal("no refusal")
				}
				do := strings.NewReplacer("~/system.git", g.sys, "https://git.example.com/plant.git", "file://"+g.remote).Replace("git " + lines)
				g.ok(typed(t, t.TempDir(), "set -e\n"+do))
				g.open()
				if warn, err := g.r.StartSigning(ctx, g.main); warn != "" || err != nil {
					t.Fatalf("%q %v", warn, err)
				}
				g.change("two")
				if r := g.has(g.main); r.Key != g.key.ID() || r.Number != 2 {
					t.Errorf("%+v", r)
				}
			})
		}
	}
	// Who stole the key has moved the server's main too, or taken it away.
	moved := func(t *testing.T, sys string, gone bool) {
		t.Parallel()
		g := newGoFixture(t, sys)
		g.ok(g.r.CheckMain(ctx, g.main))
		g.change("one")
		mine := g.main
		theirs := g.server("commit-tree", mine+"^{tree}", "-p", mine, "-m", "theirs") // Reef's repo doesn't have it
		if g.server("update-ref", "refs/heads/main", theirs); gone {
			g.server("update-ref", "-d", "refs/heads/main")
			theirs = ""
		}
		var err error
		if g.key, err = goahead.NewKey("plc-1", g.key.System); err != nil {
			t.Fatal(err)
		}
		do := func(what, id string) error {
			return typed(t, t.TempDir(), "set -e\n"+strings.NewReplacer("~/system.git", g.sys, "https://git.example.com/plant.git", "file://"+g.remote, "ID-THAT-IT-PRINTED", id).Replace(what))
		}
		g.ok(do(look, ""))
		if do(push, mine) == nil || g.at(mainRef) != theirs {
			t.Error("main was pushed over what nobody looked at")
		}
		g.ok(do(push, theirs))
		g.ok(do("git "+lines, ""))
		g.open()
		if warn, err := g.r.StartSigning(ctx, g.main); warn != "" || err != nil {
			t.Fatalf("%q %v", warn, err)
		}
		g.change("two")
		if r := g.has(g.main); r.Key != g.key.ID() || r.Number != 2 {
			t.Errorf("%+v", r)
		}
	}
	for name, sys := range map[string]string{"one": oneInstance, "two": twoInstances} {
		t.Run("main was moved "+name, func(t *testing.T) { moved(t, sys, false) })
		t.Run("main is gone "+name, func(t *testing.T) { moved(t, sys, true) })
	}
	// They don't undo a step-down.
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	g.put(g.other, 2, 9)
	g.refused(g.r.CheckMain(ctx, g.main), "is the builder now")
	g.ok(typed(t, t.TempDir(), strings.NewReplacer("~/system.git", g.sys, "https://git.example.com/plant.git", "file://"+g.remote).Replace("git "+lines)))
	g.refused(g.r.CheckMain(ctx, g.main), "is the builder now")
}

// The log has the address in its commands, so an address with a login in it is refused.
func TestNoLoginInTheAddress(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	for _, u := range []string{"https://me:s3cret@git.example.com/a/b.git", "https://s3cret@git.example.com/a/b.git", "https://git.example.com/a/b.git?token=s3cret"} {
		cfg := f.r.cfg
		cfg.URL = u
		if _, err := New(cfg); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: %v", u, err)
		}
	}
}

// A change that takes the last other instance out of the system is news for it: main never
// goes there without the go-ahead that says so, with the key or, later, without it.
func TestAnInstanceThatIsTakenOutHearsOfIt(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.server("update-ref", "refs/heads/main", g.main)
	g.ok(g.r.CheckMain(ctx, g.main))
	was := g.main
	out := g.merge("system.yaml", oneInstance)
	g.hook("pre-receive", `while read o n r; do case $r in refs/reef/*) echo no such refs here >&2; exit 1;; esac; done`)
	if err := g.r.PushMain(ctx, out); err == nil {
		t.Error("main went there alone")
	}
	if got := g.server("rev-parse", "refs/heads/main"); strings.TrimSpace(got) != was {
		t.Errorf("the server's main is %s", got)
	}
	r, err := New(g.r.cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.WithoutKey(g.repo, func(string, ...any) {})
	if err := r.CanSign(ctx, out, true); err == nil {
		t.Error("without the key it may go there alone")
	}
	g.hook("pre-receive", "")
	g.ok(g.r.PushMain(ctx, out))
	g.has(out)
	if told, err := g.r.Announced(ctx, was); err != nil || !told {
		t.Errorf("the version before: %v, %v", told, err)
	}
	if told, err := g.r.Announced(ctx, g.merge("f", "later")); err != nil || told {
		t.Errorf("one that nobody pushed: %v, %v", told, err)
	}
}

// The same where no --builder-key says that there can be several: the last go-ahead does.
func TestTheLastGoAheadSaysThatThereWereSeveral(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.alone = true
	g.open()
	g.ok(g.r.CheckMain(ctx, g.main))
	was := g.main
	out := g.merge("system.yaml", oneInstance)
	g.server("config", "receive.advertiseAtomic", "false") // it can take no go-ahead any more
	if err := g.r.PushMain(ctx, out); err == nil || g.at(mainRef) != was {
		t.Errorf("%v; the server's main is %s, it was %s", err, g.at(mainRef), was)
	}
	g.server("config", "--unset", "receive.advertiseAtomic")
	g.ok(g.r.PushMain(ctx, out))
	g.has(out)
}

// Another builder takes over inside a push that moves main alone: the go-ahead for it was there before. The
// server doesn't see that, so the builder looks once more, and doesn't go on with the change.
func TestAnotherBuilderTakesOverAsMainMoves(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	first := g.main
	c := g.merge("f", "one")
	g.ok(g.r.PushMain(ctx, c))
	g.server("update-ref", "refs/heads/main", first) // the go-ahead landed, and main didn't
	g.r.sign.step = func(s string) {
		if s == "main pushed" {
			g.put(g.other, 2, 9)
		}
	}
	// That one is shown before it is saved, and isn't saved when that fails.
	full, shown := errors.New("the disk is full"), uint64(0)
	g.r.NoteMoves(func(x goahead.Record) error {
		if x.Builder == "plc-2" {
			shown = x.Term
			return full
		}
		return nil
	}, func() ([]goahead.Move, error) { return nil, nil })
	if err := g.r.PushMain(ctx, c); !errors.Is(err, full) || g.goRefs()["replaced-by"] != "" {
		t.Errorf("%v, refs %v", err, g.goRefs())
	}
	full = nil
	if x, mine, err := Landed(ctx, g.repo); err != nil || !mine || x.Builder != "plc-1" {
		t.Errorf("its own: %+v, mine %v, %v", x, mine, err)
	}
	g.refused(g.r.PushMain(ctx, c), "plc-2 is the builder now (term 2)")
	if x, mine, err := Landed(ctx, g.repo); err != nil || mine || x.Builder != "plc-2" {
		t.Errorf("that of the one that took over: %+v, mine %v, %v", x, mine, err)
	}
	if g.at(mainRef) != c || g.goRefs()["replaced-by"] == "" || shown != 2 {
		t.Errorf("main %s, refs %v, shown %d", g.at(mainRef), g.goRefs(), shown)
	}
	// And with nobody else there it goes on.
	g = newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	first = g.main
	c = g.merge("f", "one")
	g.ok(g.r.PushMain(ctx, c))
	g.server("update-ref", "refs/heads/main", first)
	looked := false
	g.r.sign.step = func(s string) { looked = looked || s == "main pushed" }
	g.ok(g.r.PushMain(ctx, c))
	g.has(c)
	if !looked {
		t.Error("main didn't go alone")
	}
}

// The same with a look after the push that the server refuses, or that finds the go-ahead gone: main is there, so the
// first is no refusal, which would end the request. The next try goes through.
func TestTheLookAfterMainMovedFails(t *testing.T) {
	t.Parallel()
	start := func(sys string, at func(g *goFixture)) (*goFixture, string, error) {
		g := newGoFixture(t, sys)
		g.ok(g.r.CheckMain(ctx, g.main))
		first := g.main
		c := g.merge("f", "one")
		g.ok(g.r.PushMain(ctx, c))
		g.server("update-ref", "refs/heads/main", first)
		g.r.sign.step = func(s string) {
			if s == "main pushed" {
				at(g)
			}
		}
		err := g.r.PushMain(ctx, c)
		g.r.sign.step = func(string) {}
		return g, c, err
	}
	for name, at := range map[string]func(g *goFixture){
		"refs": func(g *goFixture) { g.ok(os.Rename(g.remote, g.remote+".away")) },
		// The refs are read, and then the newer go-ahead isn't given.
		"go-ahead": func(g *goFixture) {
			g.put(g.other, 2, 9)
			g.r.trace = func(argv, _ []string) {
				if slices.Contains(argv, "fetch") {
					g.r.trace = nil
					g.ok(os.Rename(g.remote, g.remote+".away"))
				}
			}
		},
	} {
		g, c, err := start(twoInstances, at)
		if ref := (*builder.RefusedError)(nil); err == nil || errors.As(err, &ref) || !strings.Contains(err.Error(), "isn't known") {
			t.Errorf("%s: %v", name, err)
		}
		if g.goRefs()["replaced-by"] != "" {
			t.Errorf("%s: it stepped down", name)
		}
		g.ok(os.Rename(g.remote+".away", g.remote))
		if name == "go-ahead" {
			g.refused(g.r.PushMain(ctx, c), "plc-2 is the builder now (term 2)")
			continue
		}
		g.ok(g.r.PushMain(ctx, c))
		g.has(c)
	}

	gone := func(g *goFixture) { g.server("update-ref", "-d", goRef) }
	g, c, err := start(oneInstance, gone)
	g.ok(err)
	g.has(c) // put back
	g, _, err = start(twoInstances, gone)
	g.refused(err, "gone from the git server")
	if g.at(goRef) != "" {
		t.Error("it was put back, though another builder can have taken over")
	}
}

// Another instance was made the builder while the server had an old go-ahead: whoever obeys this builder's last one
// refuses it. So this builder doesn't step down, writes nothing over it, and names no command.
func TestAnotherBuilderTookOverAnOldGoAhead(t *testing.T) {
	t.Parallel()
	for name, n := range map[string]int{"below": -1, "the same number": 0, "above": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGoFixture(t, twoInstances)
			g.ok(g.r.CheckMain(ctx, g.main))
			g.change("one")
			g.change("two")
			last, on := g.goRefs()["go"], g.main
			r, _ := g.record(g.sys, last)
			// One of ours that waits doesn't count: nobody has it.
			g.hook("pre-receive", "exit 1")
			if g.r.PushMain(ctx, g.merge("f", "three")) == nil || g.goRefs()["pending"] == "" {
				t.Fatal("none waits")
			}
			g.hook("pre-receive", "")
			theirs := g.put(g.other, 2, uint64(int(r.Number)+n))
			g.log = nil
			for range 2 {
				if n > 0 {
					g.refused(g.r.PushMain(ctx, g.main), "plc-2 is the builder now (term 2)")
				} else {
					err := g.r.PushMain(ctx, g.main)
					g.refused(err, "plc-2 was made the builder (term 2) over an old go-ahead")
					if err != nil && builder.CutText(err.Error()) != err.Error() {
						t.Errorf("a card cuts it: %v", err)
					}
				}
				g.open()
			}
			if stepped := g.goRefs()["replaced-by"] != ""; stepped != (n > 0) {
				t.Errorf("stepped down: %v", stepped)
			}
			if g.at(goRef) != theirs || g.at(mainRef) != on || g.goRefs()["go"] != last {
				t.Error("something was pushed or saved")
			}
			if said := strings.Join(g.log, "\n"); strings.Contains(said, "git --git-dir") {
				t.Errorf("a command: %s", said)
			}
		})
	}
}

// BeforeFirst is told once the git server was heard and neither it nor this repo has a go-ahead, before the first one
// is signed; never while the server can't be heard, nor when it has one that this repo lacks.
func TestBeforeTheFirstGoAhead(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	calls := 0
	watch := func() {
		g.r.BeforeFirst(func(context.Context) {
			calls++
			if g.at(goRef) != "" || len(g.goRefs()) > 0 {
				t.Errorf("told with a go-ahead there: %q %v", g.at(goRef), g.goRefs())
			}
		})
	}
	away := g.remote + ".away"
	if err := os.Rename(g.remote, away); err != nil {
		t.Fatal(err)
	}
	watch()
	if _, err := g.r.StartSigning(ctx, g.main); err != nil || calls != 0 {
		t.Errorf("the server can't be heard: told %d times, %v", calls, err)
	}
	if err := os.Rename(away, g.remote); err != nil {
		t.Fatal(err)
	}
	if warn, err := g.r.StartSigning(ctx, g.main); warn != "" || err != nil || calls != 1 || g.at(goRef) == "" {
		t.Errorf("a new system: told %d times, %q %v", calls, warn, err)
	}
	g.change("one")
	g.open()
	watch()
	if warn, err := g.r.StartSigning(ctx, g.main); warn != "" || err != nil || calls != 1 {
		t.Errorf("one is saved here: told %d times, %q %v", calls, warn, err)
	}
	// The repo was lost: the server has one that this repo lacks.
	g.ok(g.repo.DropGoRef(ctx, "go"))
	g.open()
	watch()
	if warn, err := g.r.StartSigning(ctx, g.main); err == nil || !strings.Contains(err.Error(), "didn't make it") || calls != 1 {
		t.Errorf("the server has one that this repo lacks: told %d times, %q %v", calls, warn, err)
	}
	g.refused(g.r.PushMain(ctx, g.merge("f", "two")), "didn't make it")
	if calls != 1 {
		t.Errorf("told %d times", calls)
	}
}

// A person copies the line into a shell.
func TestTheLineForThePushByHandIsQuoted(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	log := ""
	g.r.sign.logf = func(format string, a ...any) { log += fmt.Sprintf(format, a...) }
	g.r.cfg.GitDir, g.r.cfg.URL = "/home/ann/it's here/system.git", "https://git.example.com:8443/plant.git"
	if err := g.r.firstByHand(); err == nil {
		t.Error("no error")
	}
	if want := `git --git-dir '/home/ann/it'\''s here/system.git' push https://git.example.com:8443/plant.git refs/heads/main:refs/heads/main`; !strings.HasSuffix(log, want) {
		t.Errorf("%s\nwant at its end %s", log, want)
	}
	if got := quote("-x;y"); got != "'-x;y'" {
		t.Error(got)
	}
}
