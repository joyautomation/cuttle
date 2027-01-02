package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/unitmoves"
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

// sharesLock fails unless some run of unit has the lock that every state folder of this machine knows.
func (p *pair) sharesLock(unit string) {
	p.t.Helper()
	key, err := goahead.ReadPrivate(p.key)
	if err != nil {
		p.t.Fatal(err)
	}
	if fi, err := os.Stat("/run/lock"); err != nil || fi.Mode()&os.ModeSticky == 0 {
		p.t.Errorf("no /run/lock that everybody can write, which the tests' namespace makes: %v", err)
		return
	}
	path := "/run/lock/reef-" + key.System + "-" + unit + ".lock"
	p.t.Cleanup(func() { os.Remove(path) })
	f, err := os.Open(path)
	if err != nil {
		p.t.Error(err)
		return
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != syscall.EWOULDBLOCK {
		p.t.Errorf("the lock of %s can be had alone while it runs: %v", unit, err)
	}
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
	if slices.Contains(p.build, "--signing-key") { // without a key there is no id of the system
		p.sharesLock("lift")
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

	// From here on main is there too, so the start is on the version that gives well to a.
	lands := func(goAhead string) {
		t.Helper()
		p.holds(moved, goAhead)
		gitOut(t, p.repo, "push", "-q", p.server, moved+":refs/heads/main")
	}
	order := goahead.Move{Unit: "well", From: "b", To: "a", State: goahead.Ordered}
	lands(p.signsFor(old, moved, 20, "", order))
	if said := p.startsJust(1, "ordered"); !strings.Contains(said, "well can't run "+moved) || !strings.Contains(said, "it was on b, which may run it still") {
		t.Errorf("it doesn't say why well is down: %s", said)
	}
	p.startsJust(1, "ordered, and started once more")

	order.State, order.Order, order.Values = goahead.Released, strings.Repeat("1", 64), goahead.NoValues
	lands(p.signsFor(moved, moved, 21, "", order))
	p.startsJust(2, "released")

	// The next go-ahead is one that serve signs itself at its start. It carries the move, and that is noted here first.
	mark := filepath.Join(p.e2e.state, "units-have-moved")
	if _, err := os.Stat(mark); !os.IsNotExist(err) {
		t.Fatalf("noted before: %v", err)
	}
	was := gitOut(t, p.repo, "rev-parse", "refs/reef/go")
	next := p.commitWith(strings.Replace(followedSystem, "{unit: well, on: b}", "{unit: well, on: a}", 1)+"# more\n", moved)
	gitOut(t, p.repo, "update-ref", "refs/heads/main", next)
	gitOut(t, p.repo, "push", "-q", p.server, next+":refs/heads/main")
	p.startsJust(2, "signed by serve")
	if gitOut(t, p.repo, "rev-parse", "refs/reef/go") == was {
		t.Error("serve signed no go-ahead")
	}
	if _, err := os.Stat(mark); err != nil {
		t.Error(err)
	}
	moved = next

	// And the other way: a has let go of lift, and no version brings it back.
	away := goahead.Move{Unit: "lift", From: "a", To: "b", State: goahead.Ordered}
	before := gitOut(t, p.repo, "rev-parse", "refs/reef/go")
	lands(p.signsFor(moved, moved, 30, "", away, order))
	p.startBuilder()
	waitFor(t, "well to run", 60*time.Second, func() bool { return runningIn(t, p.e2e.state) == 1 })
	p.sharesLock("well")
	p.ends(p.builder)
	if said := p.builder.out.String(); !strings.Contains(said, "it went from here to b, by the go-ahead number 30") {
		t.Errorf("it doesn't say why lift is down: %s", said)
	}

	// Killed before it saved that this one landed, serve takes it up at its start, and notes that lift ran here.
	goAhead := gitOut(t, p.repo, "rev-parse", "refs/reef/go")
	gitOut(t, p.repo, "update-ref", "refs/reef/pending", goAhead)
	gitOut(t, p.repo, "update-ref", "refs/reef/go", before)
	p.startBuilder()
	waitFor(t, "well to run once more", 60*time.Second, func() bool { return runningIn(t, p.e2e.state) == 1 })
	p.ends(p.builder)
	if got := gitOut(t, p.repo, "rev-parse", "refs/reef/go"); got != goAhead {
		t.Errorf("it holds %s, not %s", got, goAhead)
	}
	if here, err := unitmoves.WasHere(p.e2e.state, "lift"); !here || err != nil {
		t.Errorf("lift was here: %v %v", here, err)
	}
	if here, _ := unitmoves.WasHere(p.e2e.state, "well"); here {
		t.Error("well isn't ordered away from here")
	}
}

// A unit that the history has on another name too, which no go-ahead moved, starts as it always did: by main, with the last
// go-ahead, without one, and on the instance that follows.
func TestARenamedInstanceStartsAsBefore(t *testing.T) {
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	p := newPairOf(t, followedSystem, []string{"lift", "well"}, "--runner-addr", addr)
	p.reports(addr)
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
	f, fc := p.follow()
	waitFor(t, "well to run", 60*time.Second, func() bool { return runningIn(t, p.state) == 1 })
	p.sharesLock("well")

	// A change restarts lift on a and well on b. The fake naut isn't well with the next one, so lift goes back.
	p.startBuilder()
	c := p.login(p.origin, p.frontToken)
	lift := func() string { return unitCommit(t, c, "lift") }
	waitFor(t, "lift to run", 60*time.Second, func() bool { return lift() == main })
	id, _ := p.approve(c)
	waitFor(t, "both units to run the change", 2*time.Minute, func() bool { return lift() == c.detail(id).Merge && p.edits(fc) == 1 })
	first := c.detail(id).Merge
	id, _ = p.approve(c)
	waitFor(t, "the second change to be refused", 2*time.Minute, func() bool { a := c.detail(id).Apply; return a != nil && !a.OK && len(a.Units) > 0 })
	back := false
	for _, u := range c.detail(id).Apply.Units {
		back = back || u.Unit == "lift" && !u.OK && u.RolledBack && !u.Untouched && u.Commit == first
	}
	if !back {
		t.Errorf("lift wasn't tried and put back: %+v", c.detail(id).Apply.Units)
	}
	waitFor(t, "lift to be back", 30*time.Second, func() bool { return lift() == first && runningIn(t, p.e2e.state) == 1 })
	p.ends(p.builder)
	p.ends(f)
	// No go-ahead, as where none was ever signed.
	gitOut(t, p.repo, "update-ref", "-d", "refs/reef/go")
	gitOut(t, p.server, "update-ref", "-d", "refs/reef/go")
	p.build = []string{"--fake-agent", p.script("agent-2", "#!/bin/sh\n")}
	p.startsJust(1, "without a git server, a key or a go-ahead")
}

// The go-aheads are taken away while b was to let go of well, as for a start over with new keys. The state folder still knows.
func TestAStartOverInTheMiddleOfAMove(t *testing.T) {
	p := newPair(t)
	p.signed()
	p.ends(p.builder)
	old := gitOut(t, p.repo, "rev-parse", "main")
	mark := filepath.Join(p.e2e.state, "units-have-moved")
	note := `{"about": "", "moves": [{"unit": "well", "from": "b", "to": "a", "state": "ordered", "order": "", "by": "", "values": ""}]}`
	if err := os.WriteFile(mark, []byte(note), 0o600); err != nil {
		t.Fatal(err)
	}
	moved := p.commitWith(strings.Replace(followedSystem, "{unit: well, on: b}", "{unit: well, on: a}", 1), old)
	gitOut(t, p.repo, "update-ref", "refs/heads/main", moved)
	gitOut(t, p.repo, "push", "-q", p.server, moved+":refs/heads/main")
	gitOut(t, p.repo, "update-ref", "-d", "refs/reef/go")
	gitOut(t, p.server, "update-ref", "-d", "refs/reef/go")
	if said := p.startsJust(1, "after the start over"); !strings.Contains(said, "by the go-aheads before it b was to let go of it") || !strings.Contains(said, "well can't run "+moved) {
		t.Errorf("it doesn't say why well is down: %s", said)
	}
	if got := gitOut(t, p.server, "for-each-ref", "refs/reef/go"); got != "" {
		t.Errorf("it signed %s", got)
	}
}

// A copy of the builder takes over a go-ahead that moves a unit, and notes that before it holds it.
func TestCatchUpNotesThatUnitsHaveMoved(t *testing.T) {
	p := newPair(t)
	p.signed()
	p.ends(p.builder)
	putBack, main := p.copyOf(), gitOut(t, p.repo, "rev-parse", "main")
	p.signsFor(main, main, 9, "", goahead.Move{Unit: "well", From: "a", To: "b", State: goahead.Released, Order: strings.Repeat("1", 64), Values: goahead.NoValues})
	putBack()
	p.catchesUp(true, "a")
	if _, err := os.Stat(filepath.Join(p.e2e.state, "units-have-moved")); err != nil {
		t.Error(err)
	}
}

// unitCommit is the version that the instance at c runs the unit on and is well with, "" for none.
func unitCommit(t *testing.T, c *client, unit string) string {
	t.Helper()
	var st api.InstanceStatus
	if code, b := c.do("GET", "/_reef/api/instance", "", nil); code != http.StatusOK || json.Unmarshal(b, &st) != nil {
		t.Fatalf("instance: %d %s", code, b)
	}
	for _, u := range st.Units {
		if u.Unit == unit && u.Healthy {
			return u.Commit
		}
	}
	return ""
}
