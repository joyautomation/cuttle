package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/goahead"
)

// commitWith puts a version on a's repo that has this system.yaml, after parents, and gives it. No ref names it.
func (p *pair) commitWith(system string, parents ...string) string {
	p.t.Helper()
	sys := filepath.Join(p.t.TempDir(), "system.yaml")
	if err := os.WriteFile(sys, []byte(system), 0o600); err != nil {
		p.t.Fatal(err)
	}
	args := []string{"-c", "user.name=x", "-c", "user.email=x@example.com", "commit-tree", "-m", "system"}
	for _, c := range parents {
		args = append(args, "-p", c)
	}
	return gitOut(p.t, p.repo, append(args, p.treeWith(parents[0], "system.yaml", gitOut(p.t, p.repo, "hash-object", "-w", sys)))...)
}

// holds has a hold that go-ahead, and main there.
func (p *pair) holds(main, goAhead string) {
	p.t.Helper()
	gitOut(p.t, p.repo, "update-ref", "refs/heads/main", main)
	gitOut(p.t, p.repo, "update-ref", "refs/reef/go", goAhead)
}

// startsJust has a's serve start, and run n controllers and no more for some time; then it ends.
func (p *pair) startsJust(n int, when string) string {
	p.t.Helper()
	p.startBuilder()
	waitFor(p.t, "the start to be through, "+when, 60*time.Second, func() bool {
		return strings.Contains(p.builder.out.String(), "reef serve: instance a on ") && runningIn(p.t, p.e2e.state) == n
	})
	for range 10 {
		if got := runningIn(p.t, p.e2e.state); got != n {
			p.t.Fatalf("%s: %d controllers run, want %d: %s", when, got, n, p.builder.out)
		}
		time.Sleep(200 * time.Millisecond)
	}
	p.ends(p.builder)
	return p.builder.out.String()
}

// well goes from b to a, which builds. Whenever a is started before b has let go, it runs without well.
func TestABuilderThatGetsAUnitWaitsForTheOtherOne(t *testing.T) {
	p := newPair(t)
	p.signed()
	p.ends(p.builder)
	old := gitOut(t, p.repo, "rev-parse", "main")
	moved := p.commitWith(strings.Replace(followedSystem, "{unit: well, on: b}", "{unit: well, on: a}", 1), old)
	p.startsJust(1, "before")

	gitOut(t, p.repo, "update-ref", "refs/heads/main", moved)
	gitOut(t, p.repo, "push", "-q", p.server, moved+":refs/heads/main")
	p.startsJust(1, "merged, and no go-ahead has it")

	order := goahead.Move{Unit: "well", From: "b", To: "a", State: goahead.Ordered}
	p.holds(moved, p.signsFor(old, moved, 20, "", order))
	p.startsJust(1, "ordered")
	p.startsJust(1, "ordered, and started once more")

	order.State, order.Order, order.Values = goahead.Released, strings.Repeat("1", 64), goahead.NoValues
	p.holds(moved, p.signsFor(moved, moved, 21, "", order))
	p.startsJust(2, "released")

	// And the other way: a has let go of lift, and no version brings it back.
	away := goahead.Move{Unit: "lift", From: "a", To: "b", State: goahead.Ordered}
	p.holds(moved, p.signsFor(moved, moved, 22, "", away, order))
	p.startsJust(1, "lift is ordered away")
}

// A unit that the history has on another name too, which no go-ahead moved, starts as it always did: by main, with the last
// go-ahead, without one, and on the instance that follows.
func TestARenamedInstanceStartsAsBefore(t *testing.T) {
	p := newPair(t)
	p.signed()
	p.ends(p.builder)
	old := gitOut(t, p.repo, "rev-parse", "main")
	side := p.commitWith(strings.NewReplacer("{name: a}", "{name: old}", "on: a", "on: old").Replace(followedSystem), old)
	main := p.commitWith(followedSystem, old, side)
	p.holds(main, p.signsAt(main, 9, ""))
	p.startsJust(1, "with a go-ahead")
	if _, err := os.Stat(filepath.Join(p.e2e.state, "units-have-moved")); !os.IsNotExist(err) {
		t.Errorf("it says that units have moved: %v", err)
	}
	p.add(true, "b", "b.join")
	p.join()
	f, _ := p.follow()
	waitFor(t, "well to run", 60*time.Second, func() bool { return runningIn(t, p.state) == 1 })
	p.ends(f)
	// No go-ahead, as where none was ever signed.
	gitOut(t, p.repo, "update-ref", "-d", "refs/reef/go")
	gitOut(t, p.server, "update-ref", "-d", "refs/reef/go")
	p.build = []string{"--fake-agent", p.script("agent-2", "#!/bin/sh\n")}
	p.startsJust(1, "without a git server, a key or a go-ahead")
}
