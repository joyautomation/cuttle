package builder

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/store"
)

const (
	wellOnly    = "units/well/programs/main.st"
	boosterOnly = "units/booster/programs/main.st"
)

// heldBox is an instance at which a person went back, as a follower does it: it stays on what it ran until a go-ahead has
// other files for it than the version that was left.
type heldBox struct {
	w        *world
	name     string
	hold     *rollout.Hold
	restarts int
}

// goesBackAt has ann go back at an instance to the version before.
func (w *world) goesBackAt(name, before string) *heldBox {
	x := &heldBox{w: w, name: name, hold: &rollout.Hold{By: "ann", At: w.ck.now(), Left: w.landed.Commits[name]}}
	for u := range w.runs[name] {
		w.runs[name][u] = before
	}
	w.off[name] = x.report
	return x
}

func (x *heldBox) report(s *rollout.Seen) {
	now := x.w.landed.Commits[x.name]
	if x.hold != nil && x.w.b.endsHold(x.w.ctx, x.name, x.hold.Left, now) {
		x.hold = nil
	}
	s.Held = x.hold
	if x.hold != nil {
		return
	}
	for u, c := range x.w.runs[x.name] {
		if x.w.b.alters(x.w.ctx, c, now, u) {
			x.restarts++
		}
		x.w.runs[x.name][u] = now
		s.Units[u] = rollout.Unit{Commit: now, Healthy: true}
	}
}

// approvesSeeing is a person's click that takes along the holds that the card said the change ends.
func (w *world) approvesSeeing(id string) {
	w.t.Helper()
	d := w.card(id)
	var holds []rollout.KnownHold
	for _, x := range d.RolloutPlan.Boxes {
		if x.Held != nil && x.Held.Does == api.HoldEnds {
			holds = append(holds, rollout.KnownHold{Name: x.Name, Hold: x.Held.Hold})
		}
	}
	_, err := w.service().Approve(w.ctx, front, id, api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree, Holds: holds})
	w.ok(err)
}

func (w *world) holdAt(id, name string) *api.PlanHold {
	w.t.Helper()
	for _, x := range w.plan(id).Boxes {
		if x.Name == name {
			return x.Held
		}
	}
	w.t.Fatalf("%s isn't in the plan", name)
	return nil
}

func (w *world) isOut(id string) *store.Rollout {
	w.t.Helper()
	w.until(func() bool { o := w.get(id).Rollout; return o != nil && o.End == store.RolloutDone })
	return w.get(id).Rollout
}

// The whole way: h is out, somebody goes back from it at b, a change elsewhere passes b by, and then h is reverted:
// nobody is held any more, and nothing at b started again.
func TestAHoldFromItsClickToTheRevert(t *testing.T) {
	w := newWorld(t)
	before := w.main()
	h := w.outEverywhere(map[string]string{every: "h"})
	b := w.goesBackAt("b", before)

	y := w.inReview(map[string]string{boosterOnly: "y"})
	if got := w.holdAt(y, "b"); got == nil || got.Does != api.HoldStays || got.By != "ann" || got.Title != w.get(h).Title {
		t.Errorf("the card: %+v", got)
	}
	w.ok(w.approve(y))
	o := w.isOut(y)
	if len(o.Held) != 1 || o.Held[0].Name != "b" || o.Held[0].By != "ann" || o.Held[0].At.IsZero() {
		t.Errorf("at the end: %+v", o.Held)
	}
	if b.hold == nil || b.restarts != 0 {
		t.Errorf("%+v", b)
	}
	if x := o.Try().Boxes[1]; x.Name == "b" && len(x.Runs)+len(x.Stops) > 0 {
		t.Errorf("waited for: %+v", x)
	}

	rv := w.revertInReview(h)
	if got := w.holdAt(rv, "b"); got == nil || got.Does != api.HoldEndsItself {
		t.Errorf("the card: %+v", got)
	}
	w.ok(w.approves(rv, ""))
	o = w.isOut(rv)
	if b.hold != nil || b.restarts != 0 || len(o.Held) != 0 {
		t.Errorf("%+v, %+v", b, o.Held)
	}
	if x := o.Try().Boxes[1]; x.Name != "b" || len(x.Runs) != 2 { // somebody can let go before its turn, and then they restart
		t.Errorf("nobody watched b: %+v", x)
	}
	w.allAt(rv)
}

// A change that ends the hold with other files, and a person who read that.
func TestAChangeThatEndsAHold(t *testing.T) {
	w := newWorld(t)
	before := w.main()
	h := w.outEverywhere(map[string]string{every: "h"})
	b := w.goesBackAt("b", before)
	y := w.inReview(map[string]string{wellOnly: "y"})
	if got := w.holdAt(y, "b"); got == nil || got.Does != api.HoldEnds || got.Title != w.get(h).Title {
		t.Errorf("the card: %+v", got)
	}
	w.approvesSeeing(y)
	w.isOut(y)
	if b.hold != nil || b.restarts != 2 { // both of its units lacked h
		t.Errorf("%+v", b)
	}
}

// One that the approval didn't know of stops the change before the instance is told.
func TestAHoldThatNobodyKnewOf(t *testing.T) {
	for name, known := range map[string]bool{"none was there": false, "another one was": true} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			before := w.main()
			w.outEverywhere(map[string]string{every: "h"})
			if known {
				w.goesBackAt("b", before)
			}
			y := w.inReview(map[string]string{wellOnly: "y"})
			if known {
				w.approvesSeeing(y)
			} else {
				w.ok(w.approves(y, ""))
			}
			w.ck.add(time.Second)
			b := w.goesBackAt("b", before)
			w.isStopped(y, "b", rollout.HeldThere)
			if s := w.get(y).Rollout.Stop; !s.Hold.Is(b.hold) || b.hold == nil || slices.Contains(w.named, "b "+y) {
				t.Fatalf("%+v, told %v", s, w.named)
			}
			o := w.offer(y)
			if slices.Contains(o.Can, api.RolloutWithout) || o.NewTry || len(o.Holds) != 1 || o.Holds[0].Name != "b" || !o.Holds[0].Is(b.hold) || o.Holds[0].Does != api.HoldEnds {
				t.Errorf("offered: %+v", o)
			}
			// A click that says nothing of it stops there again.
			_, err := w.service().Rollout(w.ctx, front, y, api.RolloutBody{Do: api.RolloutAgain, Seen: o.Seen})
			w.ok(err)
			w.isStopped(y, "b", rollout.HeldThere)
			w.press(y, api.RolloutAgain)
			w.isOut(y)
			if b.hold != nil || len(w.get(y).Rollout.Tries) != 1 {
				t.Errorf("%+v, %+v", b, w.get(y).Rollout.Tries)
			}
		})
	}
}

// Somebody goes back from the change itself, while its window runs there and after that.
func TestAHoldAgainstTheChangeOnItsWay(t *testing.T) {
	for name, at := range map[string]string{"in its window": "b ", "after it": "c "} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			before := w.main()
			h := w.approved(map[string]string{every: "h"})
			w.until(func() bool { return slices.Contains(w.named, at+h) })
			b := w.goesBackAt("b", before)
			w.isStopped(h, "b", rollout.HeldThere)
			o := w.offer(h)
			if slices.Contains(o.Can, api.RolloutAgain) || slices.Contains(o.Can, api.RolloutWithout) || !strings.Contains(o.NotAgain, "ann holds the units of b") {
				t.Errorf("offered: %+v", o)
			}
			w.refusedClick(h, api.RolloutAgain)
			b.hold = nil // let go
			w.press(h, api.RolloutAgain)
			w.isOut(h)
			w.allAt(h)
		})
	}
}

// A new try of the change doesn't end the hold, and doesn't pass that instance by.
func TestANewTryOfWhatIsHeld(t *testing.T) {
	w := newWorld(t)
	before := w.main()
	h := w.approved(map[string]string{every: "h"})
	w.refuses("c", func() string { return w.get(h).Merge })
	w.isStopped(h, "c", rollout.Refused)
	w.goesBackAt("b", before)
	delete(w.off, "c")
	w.press(h, api.RolloutAgain)
	w.isStopped(h, "b", rollout.HeldThere)
	if n := len(w.get(h).Rollout.Tries); n != 2 {
		t.Errorf("%d tries", n)
	}
}

// One refused the change, and then somebody went back from it there.
func TestARefusalWhereItIsHeld(t *testing.T) {
	w := newWorld(t)
	before := w.main()
	h := w.approved(map[string]string{every: "h"})
	w.refuses("b", func() string { return w.get(h).Merge })
	w.isStopped(h, "b", rollout.Refused)
	w.goesBackAt("b", before)
	if o := w.offer(h); slices.Contains(o.Can, api.RolloutAgain) || !strings.Contains(o.NotAgain, "let go there first") {
		t.Errorf("offered: %+v", o)
	}
}

// One that can't read whether it is held.
func TestAHoldThatCantBeRead(t *testing.T) {
	unread := func(s *rollout.Seen) { s.HoldUnread = true }
	w := newWorld(t)
	w.off["b"] = unread
	y := w.inReview(map[string]string{boosterOnly: "y"})
	w.ok(w.approve(y))
	if o := w.isOut(y); len(o.Held) != 1 || o.Held[0] != (store.RolloutHeld{Name: "b"}) {
		t.Errorf("elsewhere: %+v", o.Held)
	}
	h := w.inReview(map[string]string{every: "h"})
	if x := w.plan(h).Boxes[1]; x.Name != "b" || x.Trouble != string(rollout.Unread) {
		t.Errorf("the card: %+v", x)
	}
	w.ok(w.approve(h))
	w.isStopped(h, "b", rollout.Unread)
	if slices.Contains(w.named, "b "+h) {
		t.Error("b was told")
	}
	if o := w.offer(h); slices.Contains(o.Can, api.RolloutWithout) || !strings.Contains(o.NotAgain, "let go there first") {
		t.Errorf("offered: %+v", o)
	}
	delete(w.off, "b")
	w.press(h, api.RolloutAgain)
	w.isOut(h)
}

// What a held instance runs well is no "ran it well" for a later revert, as it isn't what was approved.
func TestAHeldOneDoesNotCountAsWell(t *testing.T) {
	w := newWorld(t)
	before := w.main()
	w.outEverywhere(map[string]string{every: "h"})
	w.goesBackAt("b", before)
	y := w.inReview(map[string]string{every: "y"})
	w.approvesSeeing(y)
	w.isOut(y)
	if x := w.get(y).Rollout.Try().Boxes[1]; x.Name != "b" || x.Ran != nil {
		t.Errorf("%+v", x)
	}
}

// Silent and held: first somebody has to know of the hold, and then that nobody hears it.
func TestASilentOneThatIsHeld(t *testing.T) {
	w := newWorld(t)
	before := w.main()
	w.outEverywhere(map[string]string{every: "h"})
	b := w.goesBackAt("b", before)
	w.off["b"] = func(s *rollout.Seen) { s.Heard, s.Held = false, b.hold }
	y := w.inReview(map[string]string{wellOnly: "y"})
	w.ok(w.approves(y, ""))
	w.isStopped(y, "b", rollout.HeldThere)
	w.press(y, api.RolloutAgain)
	w.isStopped(y, "b", rollout.Silent)
	w.press(y, api.RolloutWithout)
	if o := w.isOut(y); len(o.Unheard) != 1 || len(o.Held) != 0 { // what it said last is no news by now
		t.Errorf("at the end: %+v, %+v", o.Unheard, o.Held)
	}
}

// A hold ends by a unit more or less there too, and not by what another instance gets.
func TestWhatEndsAHold(t *testing.T) {
	w := newWorld(t)
	for _, c := range []struct {
		name   string
		change map[string]string
		ends   bool
	}{
		{"a unit of it", map[string]string{wellOnly: "x"}, true},
		{"what all read", map[string]string{every: "x"}, true},
		{"a unit of another instance", map[string]string{boosterOnly: "x"}, false},
		{"a unit less", map[string]string{"system.yaml": strings.Replace(threeBoxes, "{unit: tank, on: b}", "{unit: tank, on: c}", 1)}, true},
		{"a unit more", map[string]string{"system.yaml": threeBoxes}, true},
	} {
		left := w.main()
		if got := w.b.endsHold(w.ctx, "b", left, w.env.onMain(c.change)); got != c.ends {
			t.Errorf("%s: %v", c.name, got)
		}
		if w.b.endsHold(w.ctx, "b", w.main(), w.main()) {
			t.Errorf("%s: the same version ends it", c.name)
		}
	}
	if !w.b.endsHold(w.ctx, "b", strings.Repeat("0", 40), w.main()) {
		t.Error("a version that isn't known here was called the same")
	}
}
