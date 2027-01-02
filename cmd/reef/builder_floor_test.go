package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/store"
)

func (p *pair) floor() string {
	p.t.Helper()
	f, err := follow.OpenRepoMark(p.repo, p.e2e.state).Floor()
	if err != nil {
		p.t.Fatal(err)
	}
	return f
}

// stateFromCopy puts a's state folder back from the copy beside it.
func (p *pair) stateFromCopy() {
	p.t.Helper()
	if err := os.RemoveAll(p.e2e.state); err != nil {
		p.t.Fatal(err)
	}
	copied(p.t, p.e2e.state+".copy", p.e2e.state)
	if blindHere(p.repo) {
		p.t.Skip("NOT TESTED: this file system shows no copy")
	}
}

// startsWithNone has a's serve get through its start, with no controller then and for some time after it.
func (p *pair) startsWithNone(when string) (said string) {
	p.t.Helper()
	p.startBuilder()
	waitFor(p.t, "the start to be through, "+when, 60*time.Second, func() bool {
		return strings.Contains(p.builder.out.String(), "reef serve: instance a on ")
	})
	for range 15 {
		if n := runningIn(p.t, p.e2e.state); n != 0 {
			p.t.Fatalf("%s: %d controllers run, and lift is b's: %s", when, n, p.builder.out)
		}
		time.Sleep(200 * time.Millisecond)
	}
	p.ends(p.builder)
	return p.builder.out.String()
}

// The git server has lift on b. main here has one commit more, which never got there and has lift on a.
func TestWhatOnlyMainHereHasIsNoFloor(t *testing.T) {
	p := newPair(t)
	p.signed()
	p.ends(p.builder)
	copied(t, p.e2e.state, p.e2e.state+".copy")
	before := gitOut(t, p.server, "rev-parse", "main")
	p.liftGoesToB()
	served := gitOut(t, p.server, "rev-parse", "main")
	sys := filepath.Join(t.TempDir(), "system.yaml")
	if err := os.WriteFile(sys, []byte(followedSystem), 0o600); err != nil {
		t.Fatal(err)
	}
	tree := p.treeWith(served, "system.yaml", gitOut(t, p.repo, "hash-object", "-w", sys))
	ahead := gitOut(t, p.repo, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit-tree", "-p", served, "-m", "lift comes back to a", tree)
	gitOut(t, p.repo, "update-ref", "refs/heads/main", ahead)
	p.stateFromCopy()
	if said := p.catchesUp(true, "a\n"); !containsAll(said, "MAIN HERE IS AHEAD", ahead, served) {
		t.Errorf("it doesn't say that main here is ahead: %s", said)
	}
	if f := p.floor(); f != served {
		t.Fatalf("the floor is %s; the git server has %s, and here is %s", f, served, ahead)
	}
	if said := p.startsWithNone("with the git server"); !strings.Contains(said, "starting on the remote's "+served) {
		t.Errorf("%s", said)
	}

	// The git server's main goes back, as from a copy, and its go-ahead doesn't. A second catch-up lowers nothing.
	gitOut(t, p.server, "update-ref", "refs/heads/main", before)
	p.catchesUp(true, "a\n")
	if f := p.floor(); f != served {
		t.Fatalf("the floor went to %s, from %s", f, served)
	}
	p.startsWithNone("with a git server that went back")
}

// A change of a's landed on main here, and its push died. Then the state folder is put back from a copy.
func TestAChangeWhosePushDiedIsNoFloor(t *testing.T) {
	p := newPairOf(t, followedSystem, []string{"lift", "well"})
	p.signed()
	served := gitOut(t, p.server, "rev-parse", "main")
	dies := "#!/bin/sh\nwhile read old new ref; do [ \"$ref\" = refs/heads/main ] && kill -9 $PPID; done\nexit 0\n"
	if err := os.WriteFile(filepath.Join(p.server, "hooks", "pre-receive"), []byte(dies), 0o755); err != nil {
		t.Fatal(err)
	}
	c := p.login(p.origin, p.frontToken)
	id, _ := p.approve(c)
	waitFor(t, "the push to wait", 90*time.Second, func() bool {
		d := c.detail(id)
		return d.State == store.Applying && d.Remote != nil && strings.Contains(d.Remote.Detail, "push pending")
	})
	p.ends(p.builder)
	ahead := gitOut(t, p.repo, "rev-parse", "main")
	if r := readRequest(t, filepath.Join(p.e2e.state, "requests", id+".json")); r.Merge != ahead || ahead == served || gitOut(t, p.server, "rev-parse", "main") != served {
		t.Fatalf("its merge is %s, main here %s, the git server's %s: this isn't the case that it is for", r.Merge, ahead, served)
	}
	copied(t, p.e2e.state, p.e2e.state+".copy")
	p.stateFromCopy()
	said := p.catchesUp(false, "a\n") // its way to the instances began when it landed
	mv := mvLine.FindStringSubmatch(said)
	if mv == nil || !strings.Contains(said, id+" is on its way from one instance to the next here") {
		t.Fatalf("%s", said)
	}
	moved(t, mv[1], mv[2])
	if said := p.catchesUp(true, "a\n"); !strings.Contains(said, "MAIN HERE IS AHEAD") {
		t.Errorf("%s", said)
	}
	if f := p.floor(); f != served {
		t.Fatalf("the floor is %s; the git server has %s, and here is %s", f, served, ahead)
	}
	p.startBuilder()
	waitFor(t, "lift to run", 60*time.Second, func() bool { return runningIn(t, p.e2e.state) == 1 })
	if said := p.builder.out.String(); !strings.Contains(said, "starting on the remote's "+served) {
		t.Errorf("%s", said)
	}
}

// After a catch-up the repo goes back to an older main with nothing that shows it, and the git server is gone for good.
func TestMainLacksTheFloorAndTheServerIsGone(t *testing.T) {
	p := newPair(t)
	p.signed()
	p.ends(p.builder)
	old, oldGo := gitOut(t, p.repo, "rev-parse", "main"), gitOut(t, p.repo, "rev-parse", "refs/reef/go")
	copied(t, p.e2e.state, p.e2e.state+".copy")
	p.liftGoesToB()
	p.stateFromCopy()
	p.catchesUp(true, "a\n")
	floor := p.floor()
	gitOut(t, p.repo, "update-ref", "refs/heads/main", old)
	gitOut(t, p.repo, "update-ref", "refs/reef/go", oldGo)
	moved(t, p.server, p.server+".away")
	p.startsNone(p.once(), p.e2e.state, "doesn't have "+floor, "--server-gone")
	if said := p.catchesUp(false, "\n", "--server-gone"); !containsAll(said, "doesn't have "+floor, "lift runs nowhere else") || strings.Contains(said, "from a copy:") {
		t.Errorf("%s", said)
	}
	p.startsNone(p.once(), p.e2e.state, "doesn't have "+floor)
	p.catchesUp(true, "lift\n", "--server-gone")
	if f := p.floor(); f != old {
		t.Errorf("the floor is %s, and the version that was shown %s", f, old)
	}
	p.runsAgain(1)
}

// The floor after a catch-up, by what main here, the git server and the floor from before have: v1 to v4 in a row, and side beside v2.
func TestTheNextFloor(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "system.git")
	if err := gitws.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	seedRepo(t, dir, map[string]string{"system.yaml": followedSystem})
	v := map[string]string{"v1": gitOut(t, dir, "rev-parse", "main"), "": "", "unknown": strings.Repeat("ab", 20)}
	on := func(name, parent string) {
		v[name] = gitOut(t, dir, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit-tree", "-p", v[parent], "-m", name, "main^{tree}")
	}
	on("v2", "v1")
	on("v3", "v2")
	on("v4", "v3")
	on("side", "v1")
	repo, err := gitws.Open(t.Context(), dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		old, head, server string
		over              bool
		want              string
	}{
		"both the same":                                  {"", "v3", "v3", false, "v3"},
		"main here is ahead":                             {"", "v3", "v2", false, "v2"},
		"no server was asked, or it is empty":            {"", "v3", "", false, "v3"},
		"the server went on":                             {"v2", "v4", "v4", false, "v4"},
		"the server went back":                           {"v3", "v4", "v2", false, "v3"},
		"no server, and an older one":                    {"v2", "v3", "", false, "v3"},
		"main here lost it":                              {"v4", "v3", "v3", false, "v3"},
		"main here lost it, and is ahead":                {"side", "v3", "v2", false, "v2"},
		"the repo doesn't know it":                       {"unknown", "v3", "v3", false, "v3"},
		"taken over, the server has main":                {"", "v2", "v3", true, "v2"},
		"taken over, main is ahead":                      {"", "v3", "v2", true, "v2"},
		"taken over, parted":                             {"", "v3", "side", true, "v1"},
		"taken over, not fetched":                        {"", "v3", "unknown", true, ""},
		"taken over, no main there":                      {"", "v3", "", true, ""},
		"taken over, not fetched, and one from before":   {"v2", "v3", "unknown", true, "v2"},
		"taken over, parted, and one from before":        {"v2", "v3", "side", true, "v2"},
		"taken over, not fetched, and main here lost it": {"v4", "v3", "unknown", true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			mark := follow.OpenRepoMark(t.TempDir(), t.TempDir())
			if err := mark.CaughtUp(true, v[c.old]); err != nil {
				t.Fatal(err)
			}
			got, err := nextFloor(t.Context(), repo, mark, v[c.head], remote.Newer{Over: c.over, Server: v[c.server]})
			if err != nil || got != v[c.want] {
				t.Errorf("%q %v, want %s %q", got, err, c.want, v[c.want])
			}
			if got != "" && !repo.Holds(t.Context(), v[c.head], got) {
				t.Error("main here doesn't have it, so no start gets through")
			}
		})
	}
}
