package remote

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/rollout"
)

const (
	threeInstances = "version: 1\ninstances: [{name: plc-1}, {name: plc-2}, {name: plc-3}]\nassign: []\nroles: [{role: builder, on: plc-1}]\n"
	withoutThree   = "version: 1\ninstances: [{name: plc-1}, {name: plc-2}]\nassign: []\nroles: [{role: builder, on: plc-1}]\n"
	fourInstances  = "version: 1\ninstances: [{name: plc-1}, {name: plc-2}, {name: plc-3}, {name: plc-4}]\nassign: []\nroles: [{role: builder, on: plc-1}]\n"
)

func only(names ...string) may { return func(n string) bool { return slices.Contains(names, n) } }

// names checks that the server has main, and a go-ahead that has just these instances run these versions,
// with the hash that each version has; and that one fetch of it brings the last one and every version.
func (g *goFixture) names(main string, want map[string]string) {
	g.t.Helper()
	if got := g.at(mainRef); got != main {
		g.t.Fatalf("the server's main is %q, want %s", got, main)
	}
	tip := g.at(goRef)
	r, _ := g.record(g.remote, tip)
	got := map[string]string{}
	for _, i := range r.Instances {
		got[i.Name] = i.Commit
		sum, err := g.repo.FilesSum(ctx, i.Commit)
		g.ok(err)
		if i.Files != sum {
			g.t.Errorf("for %s: the hash %s, want %s", i.Name, i.Files, sum)
		}
	}
	if !maps.Equal(got, want) {
		g.t.Fatalf("number %d names %v, want %v", r.Number, got, want)
	}
	parents := strings.Fields(g.server("rev-parse", tip+"^@"))
	if r.Prev != "" {
		if _, data := g.record(g.remote, parents[0]); goahead.Hash(data) != r.Prev {
			g.t.Errorf("its first parent isn't the one before it")
		}
		parents = parents[1:]
	}
	versions := slices.Compact(slices.Sorted(maps.Values(want)))
	slices.Sort(parents)
	if !slices.Equal(parents, versions) {
		g.t.Errorf("its parents are the versions %v, want %v", parents, versions)
	}
	if g.goRefs()["go"] != tip {
		g.t.Errorf("saved as last: %s, the server has %s", g.goRefs()["go"], tip)
	}
}

// rollout pushes main, which just these may have. Every later question gets the same answer, also after open.
func (g *goFixture) rollout(to ...string) error {
	g.r.Order(says(to...))
	return g.r.PushMain(ctx, g.main)
}

func says(names ...string) Who {
	return func(context.Context, string, rollout.Landed) (func(string) bool, error) { return only(names...), nil }
}

func all(names, commit string) map[string]string {
	m := map[string]string{}
	for _, n := range strings.Fields(names) {
		m[n] = commit
	}
	return m
}

func TestOneInstanceAtATime(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, threeInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	v1 := g.main
	g.names(v1, all("plc-1 plc-2 plc-3", v1))
	v2 := g.merge("f", "two")

	// Nobody may have it: main stays too.
	g.refused(g.rollout(), "no instance may have this version yet")
	g.names(v1, all("plc-1 plc-2 plc-3", v1))

	g.ok(g.rollout("plc-1"))
	g.names(v2, map[string]string{"plc-1": v2, "plc-2": v1, "plc-3": v1})
	// Nothing but a push with more of them brings it further: no start, no look before a change, and no push again.
	tip := g.at(goRef)
	for range 2 {
		if warn, err := g.r.StartSigning(ctx, g.main); warn != "" || err != nil {
			t.Fatal(warn, err)
		}
		g.ok(g.r.CheckMain(ctx, g.main))
		g.ok(g.rollout("plc-1"))
		g.ok(g.rollout())
		g.open()
	}
	if g.at(goRef) != tip {
		t.Fatal("another go-ahead was made")
	}
	g.ok(g.rollout("plc-3")) // plc-1 isn't taken back
	g.names(v2, map[string]string{"plc-1": v2, "plc-2": v1, "plc-3": v2})

	// Another version before all have this one: who may not have it stays where it is.
	v3 := g.merge("f", "three")
	g.ok(g.rollout("plc-1"))
	g.names(v3, map[string]string{"plc-1": v3, "plc-2": v1, "plc-3": v2})

	g.r.Order(nil)
	g.ok(g.r.PushMain(ctx, v3)) // today's push has them all
	g.names(v3, all("plc-1 plc-2 plc-3", v3))
	g.has(v3)
}

// The go-ahead names several versions and none is main: a main that somebody let in by hand brings nobody to it.
func TestAMainByHandWidensNothing(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, threeInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	v1 := g.main
	v2 := g.merge("f", "two")
	g.ok(g.rollout("plc-1"))
	v3 := g.merge("f", "three")
	g.server("fetch", "-q", g.sys, v3+":refs/heads/main")
	g.open()
	g.ok(g.r.CheckMain(ctx, v3))
	g.names(v3, map[string]string{"plc-1": v2, "plc-2": v1, "plc-3": v1})
	g.ok(g.rollout("plc-1"))
	g.names(v3, map[string]string{"plc-1": v3, "plc-2": v1, "plc-3": v1})
}

// Before any instance has the change, somebody pushes main by hand. The next start, and the look before a
// change, bring it to those that may have it, and to nobody when that can't be told.
func TestAMainByHandAsksWhoMayHaveIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		who  Who
		want []string
		err  bool
	}{
		"nobody":          {says(), nil, false},
		"the first":       {says("plc-1"), []string{"plc-1"}, false},
		"one that is new": {says("plc-4"), []string{"plc-4"}, false},
		"it can't be told": {func(context.Context, string, rollout.Landed) (func(string) bool, error) {
			return only("plc-1"), errors.New("no answer")
		}, nil, true},
		"nothing is said":   {func(context.Context, string, rollout.Landed) (func(string) bool, error) { return nil, nil }, nil, true},
		"nobody ever asked": {nil, []string{"plc-1", "plc-2", "plc-3"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGoFixture(t, threeInstances)
			g.ok(g.r.CheckMain(ctx, g.main))
			v1 := g.main
			v2 := g.merge("system.yaml", fourInstances)
			g.server("fetch", "-q", g.sys, v2+":refs/heads/main")
			want := all("plc-1 plc-2 plc-3", v1)
			if c.want != nil {
				want["plc-4"] = v2 // it has no older version
			}
			for _, n := range c.want {
				want[n] = v2
			}
			for range 2 {
				g.open()
				var asked []string
				if c.who != nil {
					g.r.Order(func(ctx context.Context, commit string, last rollout.Landed) (func(string) bool, error) {
						asked = append(asked, commit)
						return c.who(ctx, commit, last)
					})
				}
				warn, err := g.r.StartSigning(ctx, v2)
				if err != nil || (warn != "") != c.err {
					t.Errorf("a start: %q, %v", warn, err)
				}
				if err := g.r.CheckMain(ctx, v2); (err != nil) != c.err {
					t.Errorf("before a change: %v", err)
				}
				if c.err {
					if err := g.r.PushMain(ctx, v2); err == nil {
						t.Error("a push went through")
					}
				}
				if c.who != nil && (len(asked) < 2 || slices.ContainsFunc(asked, func(a string) bool { return a != v2 })) {
					t.Errorf("asked about %v", asked)
				}
				g.names(v2, want)
			}
		})
	}
}

// Who is told the go-ahead that the next one follows, also when that is one whose push had seemed to fail.
func TestWhoIsToldWhatLanded(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, threeInstances)
	var told []rollout.Landed
	g.r.Order(func(_ context.Context, _ string, last rollout.Landed) (func(string) bool, error) {
		told = append(told, last)
		return only("plc-1"), nil
	})
	g.ok(g.r.PushMain(ctx, g.main))
	v1, first := g.main, g.goRefs()["go"]
	v2 := g.merge("f", "two")
	g.ok(g.r.PushMain(ctx, v2))
	second := g.goRefs()["go"]
	// The answer to that push was lost.
	g.ok(g.r.sign.store.SetGoRef(ctx, "go", first))
	g.ok(g.r.sign.store.SetGoRef(ctx, "pending", second))
	g.ok(g.r.PushMain(ctx, v2))

	want := []rollout.Landed{{Commits: map[string]string{}}}
	for _, oid := range []string{first, second} {
		k, err := g.r.sign.mine(ctx, oid)
		g.ok(err)
		l := rollout.Landed{Term: 1, Number: k.rec.Number, Hash: k.hash, Commits: all("plc-1 plc-2 plc-3", v1)}
		if oid == second {
			l.Commits["plc-1"] = v2
		}
		want = append(want, l)
	}
	if !reflect.DeepEqual(told, want) {
		t.Errorf("told %+v, want %+v", told, want)
	}
}

// The server refuses a push for one instance and has its main all the same. The next start names that version for
// nobody else, and the go-ahead that waited is the one that lands.
func TestAServerThatKeepsMainOfARefusedPush(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, threeInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	v1 := g.main
	v2 := g.merge("f", "two")
	g.hook("pre-receive", "exit 1")
	if g.rollout("plc-1") == nil {
		t.Fatal("it went through")
	}
	g.hook("pre-receive", "")
	waits := g.goRefs()["pending"]
	g.server("fetch", "-q", g.sys, v2+":refs/heads/main")
	g.open()
	g.r.Order(says("plc-1"))
	if warn, err := g.r.StartSigning(ctx, v2); warn != "" || err != nil {
		t.Fatal(warn, err)
	}
	g.names(v2, map[string]string{"plc-1": v2, "plc-2": v1, "plc-3": v1})
	if waits == "" || g.at(goRef) != waits {
		t.Errorf("the go-ahead is %s, and %s waited", g.at(goRef), waits)
	}
}

// One that comes with a change that nobody may have doesn't take main to the git server.
func TestAnInstanceThatComesTakesNoMainAlong(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, threeInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	v1 := g.main
	g.merge("system.yaml", fourInstances)
	g.refused(g.rollout(), "no instance may have this version yet")
	g.names(v1, all("plc-1 plc-2 plc-3", v1))
}

// A version is tried again as a new commit with the same files. Reef ends when that is on main here, and nothing is
// signed for it: a start leaves everybody where it was, and the next push names it for those that may have it.
func TestAKillBetweenANewTryAndItsGoAhead(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, threeInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	v1 := g.main
	v2 := g.merge("f", "two")
	g.ok(g.rollout("plc-1", "plc-2"))
	v3 := git(t, g.sys, "-c", "user.name=t", "-c", "user.email=t@t", "commit-tree", v2+"^{tree}", "-p", v2, "-m", "again")
	git(t, g.sys, "update-ref", "refs/heads/main", v3)
	g.main = v3
	if v3 == v2 || git(t, g.sys, "rev-parse", v2+"^{tree}") != git(t, g.sys, "rev-parse", v3+"^{tree}") {
		t.Fatal("it isn't a new commit with the same files")
	}
	for range 2 {
		g.open()
		g.r.Order(says("plc-1", "plc-2"))
		if warn, err := g.r.StartSigning(ctx, v3); warn != "" || err != nil {
			t.Fatal(warn, err)
		}
		g.ok(g.r.CheckMain(ctx, v3))
		g.names(v2, map[string]string{"plc-1": v2, "plc-2": v2, "plc-3": v1})
	}
	g.ok(g.rollout("plc-1", "plc-2"))
	g.names(v3, map[string]string{"plc-1": v3, "plc-2": v3, "plc-3": v1})
}

func TestAnInstanceThatIsTakenOutGoesLast(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, threeInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	v1 := g.main
	v2 := g.merge("system.yaml", withoutThree)
	g.ok(g.rollout("plc-1", "plc-3"))
	g.names(v2, map[string]string{"plc-1": v2, "plc-2": v1, "plc-3": v1})
	g.ok(g.rollout("plc-1", "plc-2"))
	g.names(v2, map[string]string{"plc-1": v2, "plc-2": v2, "plc-3": v1})
	g.ok(g.rollout("plc-3"))
	g.names(v2, all("plc-1 plc-2", v2))
}

// One from the middle of the list, so that the go-ahead still has them by name.
func TestAnInstanceFromTheMiddleIsTakenOut(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, threeInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	v1 := g.main
	v2 := g.merge("system.yaml", strings.Replace(threeInstances, "{name: plc-2}, ", "", 1))
	g.ok(g.rollout("plc-1"))
	g.names(v2, map[string]string{"plc-1": v2, "plc-2": v1, "plc-3": v1})
	g.r.Order(nil)
	g.ok(g.r.PushMain(ctx, v2))
	g.names(v2, all("plc-1 plc-3", v2))
}

// git leaves a parent out that is there twice, so that it is looked at here.
func TestEachVersionIsAParentOnce(t *testing.T) {
	t.Parallel()
	named := []goahead.Instance{{Name: "a", Commit: "2"}, {Name: "b", Commit: "1"}, {Name: "c", Commit: "1"}, {Name: "d", Commit: "2"}}
	if p := parents(known{oid: "last"}, "2", named); !slices.Equal(p, []string{"last", "2", "1"}) {
		t.Errorf("%v", p)
	}
	if p := parents(known{}, "2", named[:1]); !slices.Equal(p, []string{"2"}) {
		t.Errorf("the first: %v", p)
	}
}

func TestAnInstanceThatComesIsNamedAtItsVersion(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, threeInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	v1 := g.main
	v2 := g.merge("system.yaml", fourInstances)
	g.ok(g.rollout("plc-1"))
	g.names(v2, map[string]string{"plc-1": v2, "plc-2": v1, "plc-3": v1, "plc-4": v2})
}

// Today's push, with Reef ended after any step of it: every instance has the one version or every one the other.
func TestACrashLeavesAllAtOneVersion(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"given up", "written", "pending", "pushed", "saved"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			g := newGoFixture(t, threeInstances)
			g.ok(g.r.CheckMain(ctx, g.main))
			has := g.main
			if step == "given up" { // another version waits
				g.hook("pre-receive", "exit 1")
				if g.r.PushMain(ctx, g.merge("f", "refused")) == nil {
					t.Fatal("it went through")
				}
				g.hook("pre-receive", "")
			}
			v2 := g.merge("f", "two")
			g.r.sign.step = func(s string) {
				if s == step {
					panic(step)
				}
			}
			func() {
				defer func() {
					if x := recover(); x != step {
						t.Fatalf("no crash there: %v", x)
					}
				}()
				g.r.PushMain(ctx, v2)
			}()
			if step == "pushed" || step == "saved" {
				has = v2
			}
			for range 2 {
				g.open()
				if warn, err := g.r.StartSigning(ctx, g.main); warn != "" || err != nil {
					t.Fatal(warn, err)
				}
				g.ok(g.r.CheckMain(ctx, g.main))
				g.names(has, all("plc-1 plc-2 plc-3", has))
			}
			g.ok(g.r.PushMain(ctx, v2))
			g.names(v2, all("plc-1 plc-2 plc-3", v2))
			g.has(v2)
		})
	}
}

// Reef ends after any step of any push of a change that goes to one instance at a time, and starts
// again. What the server has then names nobody that it wasn't to, and goes on from there.
func TestACrashAtEachStepOfOneAtATime(t *testing.T) {
	t.Parallel()
	order := []string{"plc-1", "plc-2", "plc-3"}
	for n := 1; n <= 3; n++ { // the push that brings it to the n-th
		for _, step := range []string{"given up", "written", "pending", "pushed", "saved"} {
			if step == "given up" && n == 3 {
				continue // no other one could wait then: the last push names everybody
			}
			t.Run(fmt.Sprintf("%d/%s", n, step), func(t *testing.T) {
				t.Parallel()
				g := newGoFixture(t, threeInstances)
				g.ok(g.r.CheckMain(ctx, g.main))
				v1 := g.main
				if step == "given up" && n == 1 { // another version waits
					g.hook("pre-receive", "exit 1")
					g.merge("f", "refused")
					if g.rollout("plc-1") == nil {
						t.Fatal("it went through")
					}
					g.hook("pre-receive", "")
				}
				v2 := g.merge("f", "two")
				state := func(k int) map[string]string { // the first k have it
					m := all("plc-1 plc-2 plc-3", v1)
					for _, x := range order[:k] {
						m[x] = v2
					}
					return m
				}
				for k := 1; k < n; k++ {
					g.ok(g.rollout(order[:k]...))
				}
				if step == "given up" && n > 1 { // one that names the next two waits
					g.hook("pre-receive", "exit 1")
					if g.rollout("plc-1", "plc-2", "plc-3") == nil {
						t.Fatal("it went through")
					}
					g.hook("pre-receive", "")
				}
				g.r.sign.step = func(s string) {
					if s == step {
						panic(step)
					}
				}
				func() {
					defer func() {
						if x := recover(); x != step {
							t.Fatalf("no crash there: %v", x)
						}
					}()
					g.rollout(order[:n]...)
				}()
				waits := g.goRefs()["pending"]
				landed := step == "pushed" || step == "saved"
				before, main := n-1, v2
				if landed {
					before = n
				} else if n == 1 {
					main = v1
				}
				for range 2 { // two starts, with a look before a change
					g.open()
					if warn, err := g.r.StartSigning(ctx, g.main); warn != "" || err != nil {
						t.Fatal(warn, err)
					}
					g.ok(g.r.CheckMain(ctx, g.main))
					g.names(main, state(before))
				}
				g.ok(g.rollout(order[:n]...))
				g.names(v2, state(n))
				if step != "given up" && step != "written" && g.at(goRef) != waits {
					t.Errorf("it pushed %s, not the one that it had saved, %s", g.at(goRef), waits)
				}
				for k := n + 1; k <= 3; k++ {
					g.ok(g.rollout(order[:k]...))
					g.names(v2, state(k))
				}
				g.has(v2)
			})
		}
	}
}

// Between two instances somebody pushes the server's main on by hand. The next go-ahead goes there alone: main stays
// as they left it, and one fetch of the go-ahead brings each version that it names (names).
func TestTheNextInstanceUnderAMainByHand(t *testing.T) {
	t.Parallel()
	for _, known := range []bool{true, false} {
		t.Run(fmt.Sprint("taken over here ", known), func(t *testing.T) {
			t.Parallel()
			g := newGoFixture(t, threeInstances)
			g.ok(g.r.CheckMain(ctx, g.main))
			v1 := g.main
			v2 := g.merge("f", "two")
			g.ok(g.rollout("plc-1"))
			hand := g.server("-c", "user.name=t", "-c", "user.email=t@t", "commit-tree", v2+"^{tree}", "-p", v2, "-m", "by hand")
			g.server("update-ref", mainRef, hand)
			if known {
				git(t, g.sys, "fetch", "-q", g.remote, mainRef)
			}
			g.open()
			g.ok(g.rollout("plc-1")) // nothing new for anybody
			g.names(hand, map[string]string{"plc-1": v2, "plc-2": v1, "plc-3": v1})
			g.ok(g.rollout("plc-1", "plc-2"))
			g.names(hand, map[string]string{"plc-1": v2, "plc-2": v2, "plc-3": v1})
			g.ok(g.rollout("plc-1", "plc-2", "plc-3"))
			g.names(hand, all("plc-1 plc-2 plc-3", v2))
		})
	}
}

// A main by hand that doesn't have the change isn't pushed over, and no instance gets the change beside it.
func TestTheNextInstanceBesideAMainByHand(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, threeInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	v1 := g.main
	v2 := g.merge("f", "two")
	g.ok(g.rollout("plc-1"))
	hand := g.server("-c", "user.name=t", "-c", "user.email=t@t", "commit-tree", v1+"^{tree}", "-p", v1, "-m", "by hand")
	g.server("update-ref", mainRef, hand)
	if err := g.rollout("plc-1", "plc-2"); err == nil {
		t.Error("it went through")
	}
	g.names(hand, map[string]string{"plc-1": v2, "plc-2": v1, "plc-3": v1})
}

func TestLandedFor(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, threeInstances)
	if l, err := g.r.LandedFor(ctx); err != nil || l.Hash != "" || len(l.Commits) != 0 {
		t.Errorf("before any push: %+v %v", l, err)
	}
	g.ok(g.r.PushMain(ctx, g.main))
	v1 := g.main
	v2 := g.merge("f", "two")
	g.ok(g.rollout("plc-2"))
	k, err := g.r.sign.mine(ctx, g.at(goRef))
	g.ok(err)
	want := rollout.Landed{Term: 1, Number: 2, Hash: k.hash, Commits: map[string]string{"plc-1": v1, "plc-2": v2, "plc-3": v1}}
	if l, err := g.r.LandedFor(ctx); err != nil || !reflect.DeepEqual(l, want) {
		t.Errorf("%+v %v, want %+v", l, err, want)
	}
	if _, err := newFixture(t, nil).r.LandedFor(ctx); err == nil {
		t.Error("where nothing is signed")
	}
}

// The newest go-ahead has plc-2 on v3, and the others on v2. Somebody asks for v2 on plc-2 too, as a card from a copy does: nothing
// is signed. A revert of v3 is a version on top, and goes there.
func TestNobodyIsTakenBackToAnOlderVersion(t *testing.T) {
	g := newGoFixture(t, threeInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	v2 := g.merge("f", "two")
	g.ok(g.rollout("plc-1", "plc-2", "plc-3"))
	v3 := g.merge("f", "three")
	g.ok(g.rollout("plc-2"))
	halfway := map[string]string{"plc-1": v2, "plc-2": v3, "plc-3": v2}
	g.names(v3, halfway)
	before := g.at(goRef)
	g.r.Order(says("plc-1", "plc-2"))
	g.refused(g.r.PushMain(ctx, v2), "plc-2 may run "+v3+" already")
	g.names(v3, halfway)
	if g.at(goRef) != before {
		t.Error("the go-ahead moved")
	}
	back := g.merge("f", "two")
	g.ok(g.rollout("plc-2"))
	g.names(back, map[string]string{"plc-1": v2, "plc-2": back, "plc-3": v2})
}
