package builder

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/store"
)

// withoutRan is for a test that only asks who has what to do.
func withoutRan(boxes []rollout.Box) []rollout.Box {
	for i := range boxes {
		boxes[i].Ran = nil
	}
	return boxes
}

// outEverywhere has a change go to every instance.
func (w *world) outEverywhere(change map[string]string) string {
	w.t.Helper()
	id := w.approved(change)
	w.until(func() bool { o := w.get(id).Rollout; return o != nil && o.End == store.RolloutDone })
	return id
}

// revertOfAll is a revert in review that takes out all of ids, the newest first.
func (w *world) revertOfAll(ids ...string) string {
	w.t.Helper()
	r, err := w.st.CreateNew(store.Request{Title: "Revert", Text: "Revert", By: "ana", State: store.Queued, RevertOf: store.Reverts(ids...), Where: store.Where{Unit: "lift"}})
	w.ok(err)
	w.b.Wake()
	for range 5 {
		if w.get(r.ID).State != store.Review {
			w.one()
		}
	}
	w.want(r.ID, store.Review)
	return r.ID
}

// revertEverywhere takes id out again at every instance.
func (w *world) revertEverywhere(id string) string {
	w.t.Helper()
	rv := w.revertInReview(id)
	w.ok(w.approves(rv, ""))
	w.until(func() bool { o := w.get(rv).Rollout; return o != nil && o.End == store.RolloutDone })
	return rv
}

// backs are the instances that a revert in review would bring back first, as its card says it.
func (w *world) backs(rv string) (out []string) {
	w.t.Helper()
	for _, x := range w.plan(rv).Boxes {
		if x.Back {
			out = append(out, x.Name)
		}
	}
	return out
}

// A revert of a change that has been everywhere for long goes out a minute apart, as each gets files that it ran well.
func TestARevertOfWhatIsOutEverywhere(t *testing.T) {
	w := newWorld(t)
	h := w.outEverywhere(map[string]string{every: "h"})
	w.turns(time.Hour)
	rv := w.revertInReview(h)
	if got := w.backs(rv); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("the card: %v", got)
	}
	w.ok(w.approves(rv, ""))
	w.until(func() bool { return w.get(rv).Rollout != nil && w.get(rv).Rollout.End == store.RolloutDone })
	w.allAt(rv)
	b, c := w.at["b "+rv], w.at["c "+rv]
	if apart := c.Sub(b); apart < time.Minute || apart > 2*time.Minute {
		t.Errorf("c came %v after b", apart)
	}
	if slow := w.at["c "+h].Sub(w.at["b "+h]); slow < 5*time.Minute {
		t.Errorf("the change itself: c came %v after b", slow)
	}
}

// One that doesn't go back keeps none of the others on the change, and nothing is called done.
func TestOneThatStaysOnWhatWasEverywhere(t *testing.T) {
	w := newWorld(t)
	h := w.outEverywhere(map[string]string{every: "h"})
	rv := w.revertInReview(h)
	w.refuses("b", func() string { return w.get(rv).Merge })
	w.ok(w.approves(rv, ""))
	w.turns(30 * time.Minute)
	w.stopped(rv, "b", rollout.Refused)
	w.allAt(rv)
}

// Nobody hears b. The others get back what they ran all the same, c after the short wait, and then the revert stops at b.
func TestASilentOneDoesNotHoldUpTheWayBack(t *testing.T) {
	w := newWorld(t)
	h := w.outEverywhere(map[string]string{every: "h"})
	w.turns(time.Hour)
	rv := w.revertInReview(h)
	w.off["b"] = silent
	if got := w.backs(rv); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("the card: %v", got)
	}
	w.ok(w.approves(rv, ""))
	w.until(func() bool { return slices.Contains(w.named, "c "+rv) })
	if apart := w.at["c "+rv].Sub(w.at["b "+rv]); apart < time.Minute || apart > 2*time.Minute {
		t.Errorf("c came %v after b", apart)
	}
	w.isStopped(rv, "b", rollout.Silent)
	w.allAt(rv)
}

func TestWhoGetsBackWhatItRanWell(t *testing.T) {
	const well = "units/well/programs/main.st"
	for name, c := range map[string]struct {
		change map[string]string
		before func(w *world)                    // as the change begins
		after  func(w *world, h string)          // once it is everywhere
		takes  func(w *world, h string) []string // what the revert takes out, when it isn't just the change
		want   []string
	}{
		"all":                         {change: map[string]string{every: "h"}, want: []string{"a", "b", "c"}},
		"only who has to do with it":  {change: map[string]string{well: "h"}, want: []string{"b"}},
		"something newer is above it": {change: map[string]string{every: "h"}, after: func(w *world, _ string) { w.outEverywhere(map[string]string{well: "newer"}) }, want: []string{"a", "c"}},
		"something newer elsewhere": {change: map[string]string{well: "h"}, after: func(w *world, _ string) {
			w.outEverywhere(map[string]string{"units/booster/programs/main.st": "newer"})
		}, want: []string{"b"}},
		"it was ill before": {change: map[string]string{every: "h"}, before: func(w *world) {
			w.off["b"] = func(s *rollout.Seen) {
				u := s.Units["well"]
				u.Healthy = false
				s.Units["well"] = u
			}
		}, want: []string{"a", "c"}},
		"nobody heard it before": {change: map[string]string{every: "h"}, before: func(w *world) { w.off["b"] = silent }, want: []string{"a", "c"}},
		"two said so":            {change: map[string]string{every: "h"}, before: func(w *world) { w.off["b"] = func(s *rollout.Seen) { s.Twice = true } }, want: []string{"a", "c"}},
		// All were healthy with h, and a person took it out all the same.
		"a revert": {change: map[string]string{every: "h"}, takes: func(w *world, h string) []string { return []string{w.revertEverywhere(h)} }},
		"a revert among others": {change: map[string]string{every: "h"}, takes: func(w *world, h string) []string {
			rv := w.revertEverywhere(h)
			return []string{w.outEverywhere(map[string]string{every: "newer"}), rv}
		}},
		"a revert of an older Cuttle": {change: map[string]string{every: "h"}, takes: func(w *world, h string) []string {
			rv := w.revertEverywhere(h)
			_, err := w.st.Update(rv, func(x *store.Request) error { x.Rollout = nil; return nil })
			w.ok(err)
			return []string{w.outEverywhere(map[string]string{every: "newer"}), rv}
		}},
		"of an older Cuttle": {change: map[string]string{every: "h"}, after: func(w *world, h string) {
			_, err := w.st.Update(h, func(x *store.Request) error {
				for i := range x.Rollout.Tries[0].Boxes {
					x.Rollout.Tries[0].Boxes[i].Ran = nil
				}
				return nil
			})
			w.ok(err)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			h := w.approved(c.change)
			if c.before != nil {
				c.before(w)
			}
			w.until(func() bool { return w.get(h).Rollout != nil })
			clear(w.off)
			w.until(func() bool { return w.get(h).Rollout.End == store.RolloutDone })
			if c.after != nil {
				c.after(w, h)
			}
			ids := []string{h}
			if c.takes != nil {
				ids = c.takes(w, h)
			}
			rv := w.revertOfAll(ids...)
			if got := w.backs(rv); !slices.Equal(got, c.want) {
				t.Errorf("%v, want %v", got, c.want)
			}
			if got := w.plan(rv).BringsBack; got != (c.takes != nil) {
				t.Errorf("the card says that it brings back what somebody took out: %v", got)
			}
		})
	}
}

// A revert that takes a unit off an instance again: nobody ever said that it is well without.
func TestARevertThatStopsAUnitIsNotQuick(t *testing.T) {
	w := newWorld(t)
	ran := map[string][]string{"well": {w.main()}}
	x := rollout.Box{Name: "b", Runs: []string{"well"}}
	if !w.b.goesBack(w.ctx, x, w.main(), ran) {
		t.Error("the same files aren't the same")
	}
	x.Stops = []string{"tank"}
	if w.b.goesBack(w.ctx, x, w.main(), ran) || w.b.goesBack(w.ctx, rollout.Box{Name: "b"}, w.main(), ran) {
		t.Error("one that loses a unit, or has nothing to do, goes back")
	}
}

// What ran before the change is that before the first try, as an instance can run the change itself by the second.
func TestTheSecondTryKnowsWhatRanBefore(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.until(func() bool { return w.get(h).Rollout != nil })
	first := w.get(h).Rollout.Try().Boxes
	w.refuses("c", func() string { return w.get(h).Merge })
	w.isStopped(h, "c", rollout.Refused)
	delete(w.off, "c")
	w.press(h, "again")
	if got := w.get(h).Rollout; len(got.Tries) != 2 || !reflect.DeepEqual(got.Try().Boxes[1].Ran, first[1].Ran) || len(first[1].Ran) != 2 {
		t.Fatalf("%+v, first %+v", got, first)
	}
	w.until(func() bool { return w.get(h).Rollout.End == store.RolloutDone })
	if got := w.backs(w.revertInReview(h)); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("%v", got)
	}
}

// h was wrong, and its revert is at a and b when somebody takes that out. So h comes back to them, as slowly as any
// change, and the card says it.
func TestARevertOfARevertOnItsWay(t *testing.T) {
	w := newWorld(t)
	h := w.outEverywhere(map[string]string{every: "h"})
	rv := w.revertInReview(h)
	w.ok(w.approves(rv, ""))
	w.until(func() bool { return slices.Contains(w.named, "b "+rv) })
	w.press(rv, api.RolloutStop)
	again := w.revertInReview(rv)
	p := w.plan(again)
	want := []api.RolloutPlanBox{{Name: "a", Own: true, Runs: []string{"lift"}}, {Name: "b", Runs: []string{"tank", "well"}}, {Name: "c"}}
	if p.Ends != rv || !p.BringsBack || !reflect.DeepEqual(p.Boxes, want) {
		t.Errorf("the card: %+v", p)
	}
	w.ok(w.approves(again, ""))
	w.until(func() bool { o := w.get(again).Rollout; return o != nil && o.End == store.RolloutDone })
	w.allAt(again)
	if apart := w.at["b "+again].Sub(w.at["a "+again]); apart < 5*time.Minute {
		t.Errorf("b came %v after a", apart)
	}
}

// A revert among them counts wherever it stands in the list.
func TestTakesOutSeesARevertAnywhere(t *testing.T) {
	x, rv, y := store.Request{ID: "x"}, store.Request{ID: "rv", RevertOf: store.Reverts("x")}, store.Request{ID: "y"}
	r := store.Request{ID: "r", RevertOf: store.Reverts("rv", "y")}
	for _, all := range [][]store.Request{{x, rv, y, r}, {r, y, rv, x}} {
		if !takesOut(all, r).again {
			t.Errorf("not seen in %v", all)
		}
	}
	// Another revert that it doesn't take out, and the change that one took out, are nothing to it.
	if takesOut([]store.Request{x, rv, y}, store.Request{ID: "r", RevertOf: store.Reverts("y")}).again {
		t.Error("seen where there is none")
	}
}
