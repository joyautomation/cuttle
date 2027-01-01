package main

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/store"
)

const goBackSystem = "version: 1\ninstances: [{name: a}, {name: b}, {name: c}]\n" +
	"assign: [{unit: lift, on: a}, {unit: well, on: b}, {unit: pump, on: b}, {unit: tank, on: c}]\nroles: [{role: builder, on: a}]\n"

// hold is a click on "Go back" or "Let go" on this one's page.
func (p *pair) hold(c *client, what, commit string) {
	p.t.Helper()
	body, _ := json.Marshal(api.HoldBody{Commit: commit})
	if st, out := c.do("POST", "/_cuttle/api/instance/"+what, "application/json", strings.NewReader(string(body))); st != http.StatusOK {
		p.t.Fatalf("%s: %d %s", what, st, out)
	}
}

// agentEdits starts the builder again with an agent that edits just these units: serve reads the script at its start.
func (w *trio) agentEdits(units ...string) *client {
	edit := "#!/bin/sh\ncat >/dev/null\n"
	for _, u := range units {
		edit += "echo '(* edited *)' >> units/" + u + "/programs/main.st\n"
	}
	w.script("agent", edit+"echo '@cost 0.01'\n")
	return w.restart("2s")
}

// A person at b goes back from a change, with three cuttle serves. b's other unit isn't touched, and c isn't either. It
// outlives a change for c alone, and a start without the git server. A change that would end it stops at b, as nobody who
// approved it knew, until it is tried again with the hold on the card. Then the same once more with the git server away.
func TestAPersonGoesBackAtOneInstance(t *testing.T) {
	w := newTrioOf(t, goBackSystem, []string{"well", "tank", "pump"}, true)
	a := w.agentEdits("well", "tank")
	f, page := w.bProc, w.login(w.bOrigin, w.token)
	w.onB = func() int { return w.edits(page) }
	over := func(id string) {
		t.Helper()
		waitFor(t, "the end of the change", 90*time.Second, func() bool { o := a.detail(id).Rollout; return o != nil && !o.Open() })
		if o := a.detail(id).Rollout; o.End != store.RolloutDone {
			t.Fatalf("%+v", o)
		}
	}
	news := func() *api.Follows { return w.status(page).Follows }
	away := func(yes bool) {
		t.Helper()
		from, to := w.server, w.server+".away"
		if !yes {
			from, to = to, from
		}
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "b to see it", 60*time.Second, func() bool { return (news().Trouble != "") == yes })
	}
	// back clicks, and looks that it is well alone that gets other files.
	back := func(edits int) (left string) {
		t.Helper()
		waitFor(t, "the offer", 30*time.Second, func() bool { return news().GoBack != nil })
		o := news().GoBack
		if len(o.Units) != 1 || o.Units[0].Unit != "well" {
			t.Fatalf("the offer: %+v", o)
		}
		was := pidsIn(t, w.state)
		w.hold(page, "go-back", o.Leaves)
		waitFor(t, "b to be back", 60*time.Second, func() bool { return w.onB() == edits && len(pidsIn(t, w.state)) == 2 })
		same := 0
		for _, p := range pidsIn(t, w.state) {
			if slices.Contains(was, p) {
				same++
			}
		}
		if len(was) != 2 || same != 1 {
			t.Errorf("of %v runs %v", was, pidsIn(t, w.state))
		}
		h := news().Held
		if h == nil || h.By == "" || h.Left != o.Leaves || len(h.Units) != 1 || h.Units[0] != o.Units[0] {
			t.Fatalf("held: %+v", h)
		}
		return o.Leaves
	}

	one, _ := w.approve(a)
	over(one)
	if b, c := w.onB(), w.onC(); b != 1 || c != 1 {
		t.Fatalf("b has %d edits and c %d", b, c)
	}
	left := back(0)
	if left != a.detail(one).Merge {
		t.Errorf("it left %s, and the change is %s", left, a.detail(one).Merge)
	}

	// A change for c alone goes past b, and b stays.
	a = w.agentEdits("tank")
	n := news().Number
	two, _ := w.approve(a)
	over(two)
	waitFor(t, "b to have heard of it", 30*time.Second, func() bool { return news().Number > n })
	if b, c := w.onB(), w.onC(); b != 0 || c != 2 || news().Held == nil {
		t.Errorf("b has %d edits and c %d, held: %+v", b, c, news().Held)
	}

	// b is killed, and comes up with no git server.
	away(true)
	syscall.Kill(-f.cmd.Process.Pid, syscall.SIGKILL)
	<-f.done
	f, page = w.follow()
	waitFor(t, "b to be back as it was", 60*time.Second, func() bool { return w.onB() == 0 && len(pidsIn(t, w.state)) == 2 })
	if n := news(); n.Held == nil || n.Held.Left != left || !n.WithoutServer {
		t.Errorf("after the start: %+v", n)
	}
	away(false)

	// The approval of this one says nothing of the hold that it ends.
	a = w.agentEdits("well", "tank")
	three, _ := w.approve(a)
	waitFor(t, "it to stop at b", 90*time.Second, func() bool { return a.detail(three).Rollout.Stopped() })
	if s := a.detail(three).Rollout.Stop; s.Box != "b" || s.Why != rollout.HeldThere || s.Hold == nil || s.Hold.Left != left {
		t.Errorf("the stop: %+v", s)
	}
	if b, c := w.onB(), w.onC(); b != 0 || c != 2 {
		t.Errorf("b has %d edits and c %d", b, c)
	}
	o := a.detail(three).RolloutOffer
	if o == nil || !slices.Contains(o.Can, api.RolloutAgain) || len(o.Holds) != 1 {
		t.Fatalf("what can be done: %+v", o)
	}
	body, _ := json.Marshal(api.RolloutBody{Do: api.RolloutAgain, Seen: o.Seen, Holds: []rollout.KnownHold{{Name: o.Holds[0].Name, Hold: o.Holds[0].Hold}}})
	if st, out := a.do("POST", "/_cuttle/api/requests/"+three+"/rollout", "application/json", strings.NewReader(string(body))); st != http.StatusOK {
		t.Fatalf("again: %d %s", st, out)
	}
	over(three)
	waitFor(t, "both to run it", 30*time.Second, func() bool { return w.onB() == 2 && w.onC() == 3 && news().Held == nil })

	// Back and forth with the git server away. well ran the files of before the first change until now.
	away(true)
	left = back(0)
	w.hold(page, "let-go", left)
	waitFor(t, "b to run what is approved", 60*time.Second, func() bool { return w.onB() == 2 && news().Held == nil })
	away(false)
	if c := w.onC(); c != 3 {
		t.Errorf("c has %d edits", c)
	}
}
