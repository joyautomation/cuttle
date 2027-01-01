package builder

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/store"
)

func (w *world) offer(id string) *api.RolloutOffer {
	w.t.Helper()
	d, err := w.service().Get(w.ctx, front, id)
	w.ok(err)
	return d.RolloutOffer
}

// press is a person's click on what the card offers.
func (w *world) press(id, do string) {
	w.t.Helper()
	o := w.offer(id)
	if o == nil || !slices.Contains(o.Can, do) {
		w.t.Fatalf("%s isn't offered: %+v, %+v", do, o, w.get(id).Rollout)
	}
	body := api.RolloutBody{Do: do, Seen: o.Seen}
	for _, h := range o.Holds {
		body.Holds = append(body.Holds, rollout.KnownHold{Name: h.Name, Hold: h.Hold})
	}
	_, err := w.service().Rollout(w.ctx, front, id, body)
	w.ok(err)
}

// refusedClick is one that the card doesn't offer, and that does nothing.
func (w *world) refusedClick(id, do string) {
	w.t.Helper()
	o, main, seen := w.offer(id), w.main(), rolloutSeen(w.get(id).Rollout)
	if o != nil && slices.Contains(o.Can, do) {
		w.t.Errorf("%s is offered", do)
	}
	if _, err := w.service().Rollout(w.ctx, front, id, api.RolloutBody{Do: do, Seen: seen}); code(err) != api.CodeWrongState {
		w.t.Errorf("%s: %v", do, err)
	}
	if w.main() != main || rolloutSeen(w.get(id).Rollout) != seen {
		w.t.Errorf("%s did something", do)
	}
}

// wayOn wants something that brings each open rollout further: Cuttle itself, a revert that is approved or can be, or a click.
func (w *world) wayOn() {
	w.t.Helper()
	if !w.b.leads() {
		return
	}
	all := w.all()
	for _, r := range all {
		if !r.Rollout.Open() || !r.State.Terminal() || canBring(r) || goingOut(all, r) ||
			slices.ContainsFunc(all, func(x store.Request) bool { return endsRollout(x, r) && x.State == store.Review }) {
			continue
		}
		d, err := w.service().Get(w.ctx, front, r.ID)
		w.ok(err)
		if d.ApplyAgain == nil && (d.RolloutOffer == nil || len(d.RolloutOffer.Can) == 0 && !strings.Contains(d.RolloutOffer.NotAgain, "Revert this change") && !strings.Contains(d.RolloutOffer.NotAgain, "let go there first")) {
			w.t.Fatalf("%s, %s: nothing brings it further, and the card offers and says nothing: %+v", r.ID, r.State, r.Rollout)
		}
	}
}

func (w *world) main() string { c, _ := w.ws.Head(w.ctx); return c }

func (w *world) until(done func() bool) {
	w.t.Helper()
	for range 400 {
		if done() {
			return
		}
		w.turn()
	}
	w.t.Fatal("never")
}

func (w *world) isStopped(id, box string, why rollout.Why) {
	w.t.Helper()
	w.until(func() bool { return w.get(id).Rollout.Stopped() })
	w.stopped(id, box, why)
}

// nowAt is the version of the current try, which is called "again" from now on.
func (w *world) nowAt(id string) string {
	c := w.get(id).Rollout.Try().Commit
	w.letter[c] = "again"
	return c
}

// A person stops it after the builder's own units. Nobody gets it, over a start too, until it goes on where it stood.
func TestStopByHand(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	w.refusedClick(h, api.RolloutAgain)
	w.refusedClick(h, api.RolloutWithout)
	w.press(h, api.RolloutStop)
	w.stopped(h, "", rollout.ByHand)
	if o := w.get(h).Rollout; o.Stop.By != "admin" || o.Stop.Next != "b" {
		t.Errorf("%+v", o.Stop)
	}
	w.refusedClick(h, api.RolloutStop)
	w.refusedClick(h, api.RolloutWithout)
	w.turns(20 * time.Minute)
	w.again()
	w.turns(20 * time.Minute)
	w.brought("a " + h)
	main := w.main()
	w.press(h, api.RolloutAgain)
	w.turns(20 * time.Minute)
	w.brought("a "+h, "b "+h, "c "+h)
	if o := w.get(h).Rollout; o.End != store.RolloutDone || len(o.Tries) != 1 || w.main() != main {
		t.Errorf("%+v", o)
	}
	if o := w.offer(h); o != nil {
		t.Errorf("offered at the end: %+v", o)
	}
}

// The click comes while b's go-ahead is on its way: b gets it still, and nobody after b.
func TestStopDuringAPush(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	push := w.fr.onPush
	w.fr.onPush = func(ctx context.Context, c string) error {
		w.fr.onPush = push
		err := push(ctx, c)
		w.press(h, api.RolloutStop)
		return err
	}
	w.turns(30 * time.Minute)
	w.brought("a "+h, "b "+h)
	w.stopped(h, "", rollout.ByHand)
	if o := w.get(h).Rollout; o.Stop.Next != "b" || !slices.Contains(o.Has, "b") { // the card says that b got it
		t.Errorf("%+v %+v", o, o.Stop)
	}
}

// b went back from the change. Tried again it is a version of its own with the same files, so b takes it, and c gets it
// after b was well for its window. The request's merge is what it was.
func TestTryAgainAfterARefusal(t *testing.T) {
	for _, above := range []bool{false, true} {
		w := newWorld(t)
		h := w.approved(map[string]string{every: "h"})
		w.refuses("b", func() string { return w.get(h).Merge })
		w.isStopped(h, "b", rollout.Refused)
		w.refusedClick(h, api.RolloutWithout)
		merge := w.get(h).Merge
		if above { // a record of Cuttle's
			_, err := w.ws.Record(w.ctx, MergeSpec{ID: "r-0", Onto: w.main(), Record: []byte("no"), Message: "Rejected"})
			w.ok(err)
		}
		delete(w.off, "b")
		w.named = nil
		// An old page's click puts no version on main either.
		main := w.main()
		if _, err := w.service().Rollout(w.ctx, front, h, api.RolloutBody{Do: api.RolloutAgain, Seen: "1-0"}); code(err) != api.CodeWrongState || w.main() != main {
			t.Errorf("an old page: %v, main moved: %v", err, w.main() != main)
		}
		w.press(h, api.RolloutAgain)
		r, c := w.get(h), w.nowAt(h)
		if len(r.Rollout.Tries) != 2 || c == merge || c != w.main() || r.Merge != merge || r.Rollout.Stop != nil || len(r.Rollout.Has) != 0 ||
			r.Rollout.Try().By != "admin" || r.Shown() != store.RollingOut {
			t.Fatalf("%+v", r.Rollout)
		}
		calls := len(w.ap.calls)
		w.turns(20 * time.Minute)
		if len(w.named) == 0 || w.named[0] != "b again" {
			t.Errorf("%v", w.named)
		}
		if d := w.at["c again"].Sub(w.at["b again"]); d < 5*time.Minute {
			t.Errorf("c after %v", d)
		}
		if o := w.get(h).Rollout; o.End != store.RolloutDone || len(w.ap.calls) != calls {
			t.Errorf("%+v, %d applies here", o, len(w.ap.calls)-calls)
		}
		if !maps.Equal(w.landed.Commits, map[string]string{"a": c, "b": c, "c": c}) {
			t.Errorf("%v", w.landed.Commits)
		}
	}
}

// b runs the change and is ill. Worked out again it has nothing to do, and still it is waited for: c gets nothing.
func TestTryAgainWaitsForOneThatIsIll(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.until(func() bool { return slices.Contains(w.named, "b "+h) })
	w.turn()
	w.off["b"] = func(s *rollout.Seen) {
		for u := range w.runs["b"] {
			s.Units[u] = rollout.Unit{Commit: w.landed.Commits["b"]}
		}
	}
	w.isStopped(h, "b", rollout.Unwell)
	w.press(h, api.RolloutAgain)
	w.nowAt(h)
	w.isStopped(h, "b", rollout.NotTaken)
	if slices.ContainsFunc(w.named, func(s string) bool { return strings.HasPrefix(s, "c ") }) {
		t.Errorf("c got it: %v", w.named)
	}
}

// Somebody's own commit lies on main: it would go out with the change, so there is no new try, and the card says why.
func TestNoNewTryWithACommitAbove(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.refuses("b", func() string { return w.get(h).Merge })
	w.isStopped(h, "b", rollout.Refused)
	w.env.onMain(map[string]string{"units/well/programs/main.st": "by hand"})
	w.refusedClick(h, api.RolloutAgain)
	if o := w.offer(h); !strings.Contains(o.NotAgain, "Revert this change instead") {
		t.Errorf("%+v", o)
	}
}

// Nobody hears b. A person has it go on without b, and c gets it.
func TestGoOnWithout(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.off["b"] = silent
	w.isStopped(h, "b", rollout.Silent)
	w.press(h, api.RolloutWithout)
	if x := w.get(h).Rollout.Try().Boxes; x[0].Without || !x[1].Without || x[2].Without {
		t.Errorf("%+v", x)
	}
	w.turns(6 * time.Minute)
	w.brought("a "+h, "b "+h, "c "+h)
	w.turns(6 * time.Minute)
	if o := w.get(h).Rollout; o.End != store.RolloutDone {
		t.Errorf("%+v", o)
	}

	// Not when it loses a unit: it may run that one still.
	w = newWorld(t)
	h = w.approved(map[string]string{every: "h"})
	w.off["b"] = silent
	w.isStopped(h, "b", rollout.Silent)
	w.st.Update(h, func(x *store.Request) error { x.Rollout.Tries[0].Boxes[1].Stops = []string{"tank"}; return nil }) //nolint:errcheck // seen in the click
	w.refusedClick(h, api.RolloutWithout)

	// One that is waited for once more has its whole time again.
	w.press(h, api.RolloutAgain)
	w.turns(9 * time.Minute)
	if w.get(h).Rollout.Stopped() {
		t.Error("stopped at once again")
	}
	w.isStopped(h, "b", rollout.Silent)
	if n := len(w.get(h).Rollout.Tries); n != 1 {
		t.Errorf("%d tries", n)
	}
}

// The units here didn't take it, so nobody has it. Once they take it, it goes on by itself; a stop by hand stays.
func TestApplyAgainGoesOn(t *testing.T) {
	for _, hand := range []bool{false, true} {
		w := newWorld(t)
		w.failed = true
		h := w.approved(map[string]string{every: "h"})
		w.isStopped(h, "a", rollout.OwnFailed)
		w.refusedClick(h, api.RolloutAgain)
		if hand {
			w.st.Update(h, func(x *store.Request) error { x.Rollout.Stop.Why = rollout.ByHand; return nil }) //nolint:errcheck // seen below
		}
		again := func() {
			t.Helper()
			seen := w.get(h).Results
			_, err := w.service().ApplyAgain(w.ctx, front, h, api.ApplyAgainBody{Result: &seen})
			w.ok(err)
			w.turn()
		}
		again() // they don't take it once more
		if w.want(h, store.ApplyFailed); !w.get(h).Rollout.Stopped() {
			t.Error("not stopped again")
		}
		w.failed = false
		again()
		w.want(h, store.Applied)
		w.turns(20 * time.Minute)
		if hand {
			w.brought("a " + h)
			w.press(h, api.RolloutAgain)
			w.turns(20 * time.Minute)
		}
		w.brought("a "+h, "b "+h, "c "+h)
	}
}

// An older change that some unit didn't take isn't put on the plant while a newer one is on its way.
// Nobody could work out the instances as it was given up. The units here take it at the second try, and then it stands
// still until a new try, which works them out.
func TestTryAgainWithoutAListOfInstances(t *testing.T) {
	w := newWorld(t)
	w.failed = true
	h := w.approved(map[string]string{every: "h"})
	w.isStopped(h, "a", rollout.OwnFailed)
	_, err := w.st.Update(h, func(x *store.Request) error {
		x.Rollout.Tries[0].Boxes, x.Rollout.Stop.Box = nil, ""
		return nil
	})
	w.ok(err)
	w.failed = false
	seen := w.get(h).Results
	_, err = w.service().ApplyAgain(w.ctx, front, h, api.ApplyAgainBody{Result: &seen})
	w.ok(err)
	w.turns(20 * time.Minute)
	w.want(h, store.Applied)
	w.stopped(h, "", rollout.OwnFailed)
	w.brought("a " + h)
	w.press(h, api.RolloutAgain)
	w.nowAt(h)
	w.turns(30 * time.Minute)
	w.brought("a "+h, "b again", "a again", "c again") // the units here have those files already, so nobody waits for them
	if d := w.at["c again"].Sub(w.at["b again"]); d < 5*time.Minute {
		t.Errorf("c came %s after b", d)
	}
	if o := w.get(h).Rollout; o.End != store.RolloutDone || len(o.Tries) != 2 {
		t.Errorf("%+v", o)
	}
}

// A person stopped the push, or the server refused it, when others had been told or nobody knew. The next approval waits,
// so it can be pushed again, and goes round as if nothing had been.
func TestAPushThatWasStoppedIsMadeAgain(t *testing.T) {
	for name, c := range map[string]struct {
		change        string
		told, refused bool
		lost          bool // nobody could work out the instances as it was given up
		say           string
	}{
		"others were told":      {change: every, told: true, say: "Trying it again takes it there"},
		"b alone, and was told": {change: "units/well/programs/main.st", told: true, say: "Trying it again takes it there"},
		"nobody knows":          {change: every, say: "Tried again, it goes out"},
		"refused":               {change: every, told: true, refused: true, say: "Trying it again takes it there"},
		"without a list":        {change: every, lost: true, say: "Tried again, it goes out"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			push := w.fr.onPush
			w.fr.onPush = func(ctx context.Context, commit string) error {
				if c.told {
					push(ctx, commit) //nolint:errcheck // the go-ahead landed, main didn't
				}
				if c.refused {
					return &RefusedError{Why: "a rule"}
				}
				return errors.New("no answer")
			}
			if w.fr.reached = (Reached{GoAhead: c.told}); !c.told {
				w.fr.reachedErr = errors.New("gone")
			}
			h := w.approved(map[string]string{c.change: "h"})
			w.turn()
			if !c.refused {
				_, err := w.b.Stop(w.ctx, h, "ana", api.StopBody{Phase: api.StopPush})
				w.ok(err)
			}
			w.stopped(h, "a", rollout.OwnFailed)
			if c.lost {
				_, err := w.st.Update(h, func(x *store.Request) error { x.Rollout.Tries[0].Boxes, x.Rollout.Stop.Box = nil, ""; return nil })
				w.ok(err)
			}
			if r := w.get(h); r.Shown() != store.Unconfirmed || !strings.Contains(r.Remote.Detail, c.say) || strings.Contains(r.Remote.Detail, "next approval") {
				t.Errorf("%s: %s", r.Shown(), r.Remote.Detail)
			}
			next := w.approved(map[string]string{"units/booster/programs/main.st": "next"})
			w.turns(5 * time.Minute)
			w.want(next, store.Approved)

			w.fr.onPush, w.fr.reached, w.fr.reachedErr = push, Reached{}, nil
			w.press(h, api.RolloutAgain)
			w.until(func() bool { return w.get(h).Rollout.End == store.RolloutDone })
			if r := w.want(h, store.Applied); len(r.Rollout.Tries) != 1 || !r.Remote.MainPushed || r.Apply == nil || !r.Apply.OK {
				t.Errorf("%+v %+v", r.Rollout, r.Remote)
			}
			if c.change == every {
				w.brought("a "+h, "b "+h, "c "+h)
				if d := w.at["c "+h].Sub(w.at["b "+h]); d < 5*time.Minute {
					t.Errorf("c came %s after b", d)
				}
			}
			w.until(func() bool { return w.get(next).Rollout.Open() || w.get(next).State == store.Applied })
			w.turns(20 * time.Minute)
			w.want(next, store.Applied)
			w.allAt(next)
		})
	}
}

func TestNoOlderOneDuringARollout(t *testing.T) {
	w := newWorld(t)
	w.failed = true
	old := w.approved(map[string]string{every: "old"})
	w.isStopped(old, "a", rollout.OwnFailed)
	w.st.Update(old, func(x *store.Request) error { x.Rollout.End = store.RolloutDone; return nil }) //nolint:errcheck // seen below
	w.failed = false
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	w.want(h, store.Applied)
	seen := w.get(old).Results
	if _, err := w.service().ApplyAgain(w.ctx, front, old, api.ApplyAgainBody{Result: &seen}); code(err) != api.CodeWrongState {
		t.Errorf("%v", err)
	}
}

// A revert is tried again after b didn't take it. b has the bad change still, so it goes back, though what the revert took
// out has ended.
func TestARevertTriedAgainGoesBack(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.until(func() bool { return slices.Contains(w.named, "b "+h) })
	w.turn() // b runs it
	rv := w.approvedRevert(h)
	w.refuses("b", func() string { return w.get(rv).Merge })
	w.isStopped(rv, "b", rollout.Refused)
	if w.get(h).Rollout.End != store.RolloutReverted {
		t.Fatalf("%+v", w.get(h).Rollout)
	}
	delete(w.off, "b")
	w.press(rv, api.RolloutAgain)
	w.nowAt(rv)
	if x := w.get(rv).Rollout.Try().Boxes; len(x) != 3 || x[1].Name != "b" || !x[1].Back || x[2].Back {
		t.Errorf("%+v", x)
	}
	w.turns(20 * time.Minute)
	if o := w.get(rv).Rollout; o.End != store.RolloutDone {
		t.Errorf("%+v", o)
	}
}

// Cuttle ends at each write of a click. The next start has the stop as it was or the new try, and nobody gets anything
// by the start.
func TestAKillDuringAClick(t *testing.T) {
	for die := 1; die <= 2; die++ {
		w := newWorld(t)
		h := w.approved(map[string]string{every: "h"})
		w.refuses("b", func() string { return w.get(h).Merge })
		w.isStopped(h, "b", rollout.Refused)
		delete(w.off, "b")
		main := w.main()
		w.named, w.steps, w.die = nil, 0, die
		func() {
			defer func() {
				if x := recover(); x != (killed{}) {
					t.Fatalf("it didn't end there: %v", x)
				}
			}()
			w.press(h, api.RolloutAgain)
		}()
		w.die = 0
		w.again()
		w.brought()
		if w.main() == main {
			t.Error("no new version")
		}
		if n := len(w.get(h).Rollout.Tries); n != die {
			t.Fatalf("%d tries", n)
		}
		if die == 1 { // only a version that nobody has
			if to, err := w.b.MayHave(w.ctx, w.main(), w.landed); err != nil || to("a") || to("b") || to("c") {
				t.Errorf("somebody may have it: %v", err)
			}
			w.turns(20 * time.Minute)
			w.brought()
			w.stopped(h, "b", rollout.Refused)
			w.press(h, api.RolloutAgain)
		}
		w.nowAt(h)
		w.turns(20 * time.Minute)
		if o := w.get(h).Rollout; o.End != store.RolloutDone {
			t.Errorf("%+v", o)
		}
	}
}

// Before main is pushed the card has another stop. From then on it can be stopped, also while the units here are at it.
func TestWhenARolloutCanBeStopped(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	all := w.all()
	for name, c := range map[string]struct {
		state  store.State
		pushed bool
		want   bool
	}{
		"not pushed":        {store.Applying, false, false},
		"at the units here": {store.Applying, true, true},
		"at the others":     {store.Applied, true, true},
	} {
		r := w.get(h)
		r.State, r.Remote.MainPushed = c.state, c.pushed
		if why, err := w.b.mayRollout(w.ctx, all, r, api.RolloutStop); err != nil || (why == "") != c.want {
			t.Errorf("%s: %q, %v", name, why, err)
		}
	}
	r := w.get(h)
	r.State, r.Rollout.Stop = store.Applying, &store.RolloutStop{Stop: rollout.Stop{Why: rollout.ByHand}}
	if why, _ := w.b.mayRollout(w.ctx, all, r, api.RolloutStop); why == "" {
		t.Error("stopped twice")
	}
	if why, _ := w.b.mayRollout(w.ctx, all, w.get(h), "other"); why == "" {
		t.Error("another word does something")
	}
	w.fr.signs = false
	w.refusedClick(h, api.RolloutStop)
}

// movesOn is a store in which something else is written just before a click's write.
type movesOn struct {
	store.Store
	first func()
}

func (m movesOn) Update(id string, fn func(*store.Request) error) (store.Request, error) {
	m.first()
	return m.Store.Update(id, fn)
}

// whileApplying does something while the units here are at it.
type whileApplying struct {
	*world
	do func()
}

func (a whileApplying) Apply(ctx context.Context, req contract.ApplyRequest) (contract.ApplyResult, error) {
	a.do()
	return a.world.Apply(ctx, req)
}

// The units here are through between a person's look and the write of the stop: it stops all the same. When they
// didn't take it, the stop that this left is what counts.
func TestAStopAsTheUnitsHereAreThrough(t *testing.T) {
	for _, to := range []store.State{store.Applied, store.ApplyFailed} {
		w := newWorld(t)
		h, clicked := w.approved(map[string]string{every: "h"}), false
		w.b.Applier = whileApplying{w, func() {
			clicked = true
			w.want(h, store.Applying)
			seen, moved := w.offer(h).Seen, error(nil)
			w.b.Store = movesOn{w.st, sync.OnceFunc(func() {
				_, moved = w.st.Transition(h, to, func(*store.Request) error { return nil })
			})}
			_, err := w.b.Rollout(w.ctx, h, "admin", api.RolloutBody{Do: api.RolloutStop, Seen: seen})
			w.ok(moved)
			if to == store.Applied {
				w.ok(err)
				w.stopped(h, "", rollout.ByHand)
				return
			}
			if code(err) != api.CodeWrongState {
				t.Errorf("%v", err)
			}
			w.stopped(h, "a", rollout.OwnFailed)
		}}
		for range 20 {
			if w.b.Step(w.ctx); clicked { //nolint:errcheck // its own end of the apply comes second here
				break
			}
		}
		if !clicked {
			t.Fatal("no apply")
		}
	}
}

// A row of the list says how far the change got.
func TestTheListSaysHowFarARolloutIs(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	row := func() *api.RolloutBrief {
		t.Helper()
		l, err := w.service().List(w.ctx, front, api.ListQuery{})
		w.ok(err)
		i := slices.IndexFunc(l.Requests, func(r api.Summary) bool { return r.ID == h })
		return l.Requests[i].Rollout
	}
	if o := row(); o != nil {
		t.Errorf("before its merge: %+v", o)
	}
	w.turn()
	w.turn()
	if o := row(); o == nil || *o != (api.RolloutBrief{Has: 1, Of: 3}) {
		t.Errorf("on its way: %+v", o)
	}
	w.refuses("b", func() string { return w.get(h).Merge })
	w.isStopped(h, "b", rollout.Refused)
	if o := row(); o == nil || *o != (api.RolloutBrief{Has: 2, Of: 3, Stopped: true, StoppedAt: "b"}) {
		t.Errorf("stopped: %+v", o)
	}
	delete(w.off, "b")
	w.press(h, api.RolloutAgain)
	w.until(func() bool { return w.get(h).Rollout.End == store.RolloutDone })
	if o := row(); o != nil {
		t.Errorf("at its end: %+v", o)
	}
}

func TestOnlyAPersonStopsARollout(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	s := w.service()
	if d, err := s.Get(w.ctx, agent, h); err != nil || d.RolloutOffer != nil {
		t.Errorf("an agent is offered it: %v", err)
	}
	b := api.RolloutBody{Do: api.RolloutStop, Seen: w.offer(h).Seen}
	for name, c := range map[string]api.Caller{"agent": agent, "unit page": unitPage,
		"service": {From: authz.Service, Service: "reef"}, "twin": {User: "admin", From: authz.Twin}, "runner": {User: "admin", From: authz.Runner}} {
		for wall, x := range map[string]*[]authz.Kind{"none": nil, "its own": &onCard, "the second": &decides} {
			var was []authz.Kind
			if x != nil {
				was, *x = *x, []authz.Kind{authz.Front, c.From}
			}
			_, err := s.Rollout(w.ctx, c, h, b)
			if x != nil {
				*x = was
			}
			if code(err) != api.CodeForbidden && !(c.User == "" && code(err) == api.CodeUnauthenticated) {
				t.Errorf("%s, open wall: %s: %v", name, wall, err)
			}
		}
	}
	if _, err := s.Rollout(w.ctx, front, "../x", b); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a malformed id: %v", err)
	}
	if w.get(h).Rollout.Stopped() {
		t.Fatal("somebody got through")
	}
	// A page that is behind: it goes on again since, and was stopped once more.
	w.press(h, api.RolloutStop)
	old := w.offer(h).Seen
	w.press(h, api.RolloutAgain)
	w.ck.add(time.Second)
	w.press(h, api.RolloutStop)
	if _, err := s.Rollout(w.ctx, front, h, api.RolloutBody{Do: api.RolloutAgain, Seen: old}); code(err) != api.CodeWrongState {
		t.Errorf("an old page: %v", err)
	}
}

// A revert of it is approved: the change goes to nobody any more, so nothing is offered on its card.
func TestNoClickOnceItsRevertIsApproved(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	w.approvedRevert(h)
	w.refusedClick(h, api.RolloutStop)
}
