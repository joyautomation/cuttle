package builder

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/store"
)

type lineEnv struct {
	*withdrawEnv
	logged []string
}

// lineSetup is an env whose twins have most places, and n requests in review.
func lineSetup(t *testing.T, most, n int) (*lineEnv, []string) {
	t.Helper()
	e := &lineEnv{withdrawEnv: withdrawSetup(t)}
	e.twins.most, e.twins.freed, e.twins.big = most, e.b.TwinFreed, map[string]bool{}
	e.b.Logf = func(f string, a ...any) { e.logged = append(e.logged, fmt.Sprintf(f, a...)) }
	var ids []string
	for i := range n {
		ids = append(ids, e.inReview(over(fmt.Sprint(i))))
	}
	return e, ids
}

// runs checks who has a twin once the loop has nothing more to do.
func (e *lineEnv) runs(want ...string) {
	e.t.Helper()
	for range 20 {
		did, err := e.b.Step(e.ctx)
		e.ok(err)
		if !did {
			break
		}
	}
	e.has(want...)
}

func (e *lineEnv) has(want ...string) {
	e.t.Helper()
	for _, id := range want {
		if !e.twins.has[id] || e.b.TwinLinks(id)[0].URL == "" {
			e.t.Errorf("%s has no twin: %+v", id, e.b.TwinLinks(id))
		}
	}
	if len(e.twins.has) != len(want) {
		e.t.Errorf("twins: %v, want %v", e.twins.has, want)
	}
}

func (e *lineEnv) waits(id, say string) {
	e.t.Helper()
	l := e.b.TwinLinks(id)
	if len(l) != 1 || l[0].URL != "" || !strings.HasPrefix(l[0].Notes[0].Text, "No twin yet for this request: "+say) ||
		!strings.Contains(l[0].Notes[0].Text, "starts by itself") {
		e.t.Errorf("%s: %+v", id, l)
	}
}

// anew has id's twin start as a gate does.
func (e *lineEnv) anew(id string) {
	e.b.stopTwin(id)
	e.b.startTwin(e.ctx, e.get(id), contract.TwinSpec{RequestID: id, Commit: lastCommit(e.get(id)), Units: []string{"overview"}})
}

func (e *lineEnv) lines(id, say string) (n int) {
	for _, l := range e.logged {
		if strings.Contains(l, id+": its twin waits: "+say) {
			n++
		}
	}
	return n
}

func TestTheFifthRequestGetsItsTwinWhenAPlaceIsFree(t *testing.T) {
	e, x := lineSetup(t, 4, 5)
	e.runs(x[:4]...)
	e.waits(x[4], "at most 4.")
	asked := len(e.twins.asked)
	e.runs(x[:4]...)
	if len(e.twins.asked) != asked {
		t.Error("it is tried though no place got free")
	}
	e.ok(e.approve(x[1]))
	e.runs(x[0], x[2], x[3], x[4])
	if e.twins.started[x[4]] != 1 || len(e.b.twinDue) != 0 {
		t.Errorf("%d starts, %d due", e.twins.started[x[4]], len(e.b.twinDue))
	}
}

func TestWhoWaitedLongestGetsTheTwinFirst(t *testing.T) {
	e, x := lineSetup(t, 2, 4)
	e.runs(x[0], x[1])
	e.waits(x[3], "at most 2.") // looked at, though no place got free since it joined
	e.anew(x[0])                // gives its place up, and is the last in the line, though its request is the oldest
	e.waits(x[0], "others wait for one too")
	e.has(x[1])
	e.runs(x[1], x[2])
	e.waits(x[0], "at most 2.")
	e.b.stopTwin(x[1])
	e.runs(x[2], x[3])
	e.twins.Stop(x[2]) // as an idle one ends: the loop hears of it from the runner alone
	e.runs(x[3], x[0])
	if n := e.lines(x[3], ""); n != 2 { // behind the third, and then as there was no place
		t.Errorf("%d lines of the log: %q", n, e.logged)
	}
}

func TestTwoPlacesThatGetFreeAtOnce(t *testing.T) {
	e, x := lineSetup(t, 2, 4)
	e.b.stopTwin(x[0])
	e.b.stopTwin(x[1])
	e.runs(x[2], x[3])
}

// A person's click doesn't go past those that wait, and a second one changes nothing.
func TestAClickJoinsTheLine(t *testing.T) {
	e, x := lineSetup(t, 1, 2)
	e.b.stopTwin(x[0])
	for range 2 {
		if got, err := e.s.StartTwin(e.ctx, front, x[0]); err != nil || !got.Starts {
			t.Fatalf("%+v %v", got, err)
		}
	}
	e.runs(x[1])
	e.waits(x[0], "at most 1.")
	if got, err := e.s.StartTwin(e.ctx, front, x[0]); err != nil || !got.Starts {
		t.Errorf("%+v %v", got, err)
	}
	e.runs(x[1])
	e.waits(x[0], "at most 1.")
	out := api.ValuesResponse{Commit: lastCommit(e.get(x[0])), Unit: "overview"}
	if e.b.twinView(x[0], &out); out.Twin != api.TwinWaits {
		t.Errorf("%q", out.Twin)
	}
	e.b.stopTwin(x[1])
	e.runs(x[0])
}

func TestMemoryIsLookedAtOnceAMinute(t *testing.T) {
	e, x := lineSetup(t, 3, 1)
	told := 0
	e.b.TwinChanged = func(string) { told++ }
	big := e.checked(over("big"))
	e.twins.big[big] = true
	before := time.Now()
	e.one()
	e.waits(big, "too little memory: 0.")
	at := e.b.nextTwin()
	if at.Before(before.Add(lookForMemory)) || at.After(time.Now().Add(lookForMemory)) {
		t.Errorf("the next look: %v after", at.Sub(before))
	}
	asked := len(e.twins.asked)
	e.b.TwinFreed()
	e.runs(x[0])
	if len(e.twins.asked) != asked {
		t.Error("looked at before the minute is over")
	}
	minute := func() {
		e.b.mu.Lock()
		e.b.twinsAt = time.Now()
		e.b.mu.Unlock()
	}
	was := told
	for i := range 3 {
		e.twins.free = i / 2 // the card gets another number once
		minute()
		e.runs(x[0])
	}
	if n := len(e.twins.asked) - asked; n != 3 || e.lines(big, "") != 1 || told != was+1 {
		t.Errorf("%d looks in three minutes, %d lines of the log, the card told %d times", n, e.lines(big, ""), told-was)
	}
	// One that needs less doesn't wait for it, but for the look.
	small := e.inReview(over("small"))
	e.runs(x[0])
	e.waits(small, "others wait for one too")
	minute()
	e.runs(x[0], small)
	e.waits(big, "too little memory: 1.")
	delete(e.twins.big, big)
	minute()
	e.runs(x[0], small, big)
}

// Whoever waits starts after a revert and after the checks of another request.
func TestTheLineGoesAfterARevertAndAGate(t *testing.T) {
	e, x := lineSetup(t, 2, 1)
	target := e.onPlant(lift("new"))
	y := e.inReview(over("y"))
	z := e.inReview(over("z"))
	e.waits(z, "at most 2.")
	e.b.stopTwin(y)
	g := e.checked(over("g"))
	rv := e.revert(target)
	e.one()
	e.want(rv, store.Review)
	if e.twins.started[z] != 0 {
		t.Error("before the revert's checks")
	}
	e.one()
	e.want(g, store.Review)
	if e.twins.started[z] != 0 {
		t.Error("before the checks")
	}
	e.runs(x[0], z)
	e.waits(g, "at most 2.")
}

// It doesn't even try while a revert goes first that the loop can't take yet.
func TestTheLineStandsStillForARevert(t *testing.T) {
	e, x := lineSetup(t, 1, 1)
	target := e.onPlant(lift("new"))
	y := e.inReview(over("y"))
	e.b.stopTwin(x[0])
	e.revert(target)
	all, err := e.st.List()
	e.ok(err)
	if e.b.startWaiting(e.ctx, e.b.live(all)) {
		t.Error("it tried")
	}
	e.runs(y)
}

// The machine had the memory a moment ago, and the start itself finds too little.
func TestAStartThatIsRefusedItsPlaceJoinsTheLine(t *testing.T) {
	e, _ := lineSetup(t, 2, 0)
	e.twins.err = &contract.TwinRefused{Unit: "overview", Wait: contract.WaitMemory, Why: "too little memory."}
	x := e.inReview(over("x"))
	e.waits(x, "too little memory.")
	e.twins.err = nil
	e.runs()
	e.b.twinsAt = time.Now()
	e.runs(x)
}

// Its request moved on as the twin of the line started, and can come back with the same commit.
func TestAStartCutForACommentStaysInTheLine(t *testing.T) {
	e, x := lineSetup(t, 1, 2)
	e.b.stopTwin(x[0])
	e.held()
	e.cutStart(x[1], func() { e.comment(x[1], "more"); e.b.Wake() })
	e.letGo()
	if l := e.b.line(); len(l) != 1 || l[0] != x[1] {
		t.Errorf("the line: %v", l)
	}
}

// A revert that cuts the start short: it starts after it, and is still the first.
func TestACutStartKeepsItsPlaceInTheLine(t *testing.T) {
	e, x := lineSetup(t, 2, 1)
	target := e.onPlant(lift("new"))
	y, z, z2 := e.inReview(over("y")), e.inReview(over("z")), e.inReview(over("z2"))
	e.b.stopTwin(y)
	e.held()
	e.cutStart(z, func() { e.revert(target) })
	e.letGo()
	e.noTwinYet(z)
	e.runs(x[0], z)
	e.waits(z2, "at most 2.")
}

// Only a request in review at the same commit gets the twin that it waits for.
func TestTheLineIsForARequestInReview(t *testing.T) {
	e, x := lineSetup(t, 1, 3)
	e.ok(e.approve(x[1]))
	e.b.stopTwin(x[0])
	e.runs(x[2])
	if e.twins.started[x[1]] != 0 || len(e.b.twinDue) != 0 || e.get(x[1]).State != store.Applied {
		t.Errorf("%d starts, %d due", e.twins.started[x[1]], len(e.b.twinDue))
	}

	e, x = lineSetup(t, 1, 3)
	set := func(s store.State) {
		t.Helper()
		_, err := e.st.Transition(x[1], s, func(*store.Request) error { return nil })
		e.ok(err)
	}
	e.comment(x[1], "more")
	set(store.Working)
	e.b.stopTwin(x[0])
	e.b.startWaiting(e.ctx, nil)
	e.has(x[2])
	e.anew(x[0])
	e.b.startWaiting(e.ctx, nil) // it says again that there is no place, and nobody loses theirs in the line
	set(store.Gating)
	set(store.Review)
	e.runs(x[2])
	e.b.stopTwin(x[2])
	e.runs(x[1])
}

// A place got free while the only one that waits was out of its review: it gets it as it comes back.
func TestTheLineIsLookedAtAfterAReturnToReview(t *testing.T) {
	e, x := lineSetup(t, 1, 2)
	to := func(s store.State) {
		t.Helper()
		_, err := e.st.Transition(x[1], s, func(*store.Request) error { return nil })
		e.ok(err)
	}
	e.comment(x[1], "more")
	to(store.Working)
	e.b.stopTwin(x[0])
	if e.b.startWaiting(e.ctx, nil) {
		t.Error("started out of its review")
	}
	to(store.Gating)
	to(store.Review)
	e.runs(x[1])
}

// A look that finds no place leaves the line as it is, also past one that is out of its review meanwhile.
func TestALookKeepsTheOrderOfTheLine(t *testing.T) {
	e, x := lineSetup(t, 1, 3)
	e.runs(x[0])
	to := func(s store.State) {
		t.Helper()
		_, err := e.st.Transition(x[2], s, func(*store.Request) error { return nil })
		e.ok(err)
	}
	e.comment(x[2], "more")
	to(store.Working)
	e.b.TwinFreed()
	e.b.startWaiting(e.ctx, nil)
	to(store.Gating)
	to(store.Review)
	e.b.stopTwin(x[0])
	e.runs(x[1])
}

// valuesGate has id's checks run as after a round for values.
func (e *lineEnv) valuesGate(id string, before func()) {
	e.t.Helper()
	r := e.get(id)
	tree := r.Latest().Tree
	if _, err := e.st.Transition(id, store.Queued, func(x *store.Request) error { x.NextRound = store.RoundValues; return nil }); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.Transition(id, store.Working, func(x *store.Request) error { x.NextRound = ""; return nil }); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.Transition(id, store.Gating, func(x *store.Request) error {
		x.Rounds = append(x.Rounds, store.Round{N: 2, Kind: store.RoundValues, Agent: ReefAgent, Commit: lastCommit(*x), Tree: tree})
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
	if before != nil {
		before()
	}
}

func TestARoundForValuesKeepsThePlaceOfItsTwin(t *testing.T) {
	e, x := lineSetup(t, 1, 3)
	e.runs(x[0])
	e.valuesGate(x[0], nil)
	e.runs(x[0])
	e.waits(x[1], "")
	if e.twins.started[x[0]] != 2 {
		t.Errorf("%d starts", e.twins.started[x[0]])
	}
	// Also when the checks were cut, and something else kept them from starting again at once.
	e.valuesGate(x[0], func() { e.gate.err = errors.New("cut") })
	if _, err := e.b.Step(e.ctx); err == nil {
		t.Fatal("no cut")
	}
	if e.b.startWaiting(e.ctx, nil) || len(e.twins.has) != 0 {
		t.Errorf("somebody took the place: %v", e.twins.has)
	}
	e.runs(x[0])
	// One that comes out of them without a start leaves it too.
	e.valuesGate(x[0], func() { e.gate.err = errors.New("cut") })
	e.b.Step(e.ctx) //nolint:errcheck // as above
	if _, err := e.st.Transition(x[0], store.Review, func(*store.Request) error { return nil }); err != nil {
		t.Fatal(err)
	}
	e.runs(x[1])
	// Other checks give the place of a twin up.
	e.b.keepPlace(x[1], false)
	if _, ok := e.b.twinKept[x[1]]; ok {
		t.Error("kept through other checks")
	}
	e.b.stopTwin(x[1])
	e.runs(x[2])
	e.b.stopTwin(x[2])
	e.anew(x[0])
	e.anew(x[1])
	e.runs(x[0])
	// One that is withdrawn in them leaves it.
	e.valuesGate(x[0], func() { e.gate.err = errors.New("cut") })
	e.b.Step(e.ctx) //nolint:errcheck // as above
	if _, err := e.st.Transition(x[0], store.Rejected, func(r *store.Request) error {
		r.Decision = &store.Decision{Kind: store.Reject, By: "admin", Round: 2}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.runs(x[1])
}

// A click for another request, with nobody in the line, doesn't take it either.
func TestAClickLeavesAKeptPlace(t *testing.T) {
	e, x := lineSetup(t, 1, 2)
	e.runs(x[0])
	e.b.stopTwin(x[1]) // out of the line
	e.valuesGate(x[0], func() { e.gate.err = errors.New("cut") })
	if _, err := e.b.Step(e.ctx); err == nil {
		t.Fatal("no cut")
	}
	e.b.startTwinOf(e.ctx, e.get(x[1]), dueTwin{spec: contract.TwinSpec{RequestID: x[1], Commit: lastCommit(e.get(x[1])), Units: []string{"overview"}}, fresh: true})
	e.waits(x[1], whyKept)
	e.runs(x[0])
	e.b.stopTwin(x[0])
	e.runs(x[1])
}

func TestARoundForValuesKeepsThePlaceInTheLine(t *testing.T) {
	e, x := lineSetup(t, 1, 4)
	e.runs(x[0])
	e.valuesGate(x[2], func() { e.b.stopTwin(x[0]) })
	e.runs(x[1]) // who waited longest, though the place is free as those checks end
	e.b.stopTwin(x[1])
	e.runs(x[2]) // and not behind the fourth
	// At the front of the line, with a place that gets free meanwhile, it starts at once.
	e.valuesGate(x[3], func() { e.b.stopTwin(x[2]) })
	e.runs(x[3])
}
