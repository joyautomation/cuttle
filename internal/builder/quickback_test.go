package builder

import (
	"reflect"
	"slices"
	"testing"
	"time"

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
		before func(w *world)           // as the change begins
		after  func(w *world, h string) // once it is everywhere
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
			if got := w.backs(w.revertInReview(h)); !slices.Equal(got, c.want) {
				t.Errorf("%v, want %v", got, c.want)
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
