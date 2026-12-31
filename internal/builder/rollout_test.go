package builder

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

func twoBoxes(tries int) *store.Rollout {
	o := &store.Rollout{}
	for range tries {
		o.Tries = append(o.Tries, store.RolloutTry{Commit: "m", Boxes: []rollout.Box{{Name: "a"}, {Name: "b"}}})
	}
	return o
}

// The card and the list read a request again when its rollout goes on, and a program that filed it is told
// neither that it was applied before the last instance has it, nor to wait for ever after a stop.
func TestWhoHearsOfARollout(t *testing.T) {
	e, s := svcSetup(t, editLift)
	made, err := s.Create(e.ctx, reef, api.CreateInput{Text: "mine", Refs: refs(gap)})
	if err != nil {
		t.Fatal(err)
	}
	e.ends(made.ID, store.Applied, func(r *store.Request) {
		r.SetResult(contract.ApplyResult{Commit: "m", OK: true})
		r.Rollout = twoBoxes(1)
	})
	f, _ := s.Subscribe(e.ctx, front, "")
	stop := &store.RolloutStop{Stop: rollout.Stop{Box: "b", Why: rollout.Silent}}
	for _, c := range []struct {
		do        func(*store.Rollout)
		shown, v1 store.State
		applied   int // 0: no such event, 1: ok, -1: not ok
	}{
		{func(o *store.Rollout) { o.Has = []string{"a"} }, store.RollingOut, store.Applying, 0},
		{func(o *store.Rollout) { o.Stop = stop }, store.Stopped, store.ApplyFailed, -1},
		{func(o *store.Rollout) { o.Stop, o.Tries = nil, twoBoxes(2).Tries }, store.RollingOut, store.Applying, 0}, // a person had it tried again
		{func(o *store.Rollout) { o.Stop, o.End = nil, store.RolloutDone }, store.Applied, store.Applied, 1},
	} {
		if _, err := e.st.Update(made.ID, func(r *store.Request) error { c.do(r.Rollout); return nil }); err != nil {
			t.Fatal(err)
		}
		if ev, _ := recv(t, f); ev.Name != api.EventState || ev.State.State != c.shown {
			t.Errorf("the stream says %+v, want %s", ev, c.shown)
		}
		st, err := s.Request(e.ctx, reef, made.ID)
		if err != nil {
			t.Fatal(err)
		}
		lc, err := s.Lifecycle(e.ctx, reef, made.ID)
		if err != nil {
			t.Fatal(err)
		}
		if st.State != c.v1 || lc.State != c.v1 || st.Apply.OK != (c.applied == 1) {
			t.Errorf("%s: a program is told %s, %s, ok %v", c.shown, st.State, lc.State, st.Apply.OK)
		}
		got := 0
		if last := lc.Events[len(lc.Events)-1]; last.Kind == api.LifeApplied {
			got = -1
			if *last.OK {
				got = 1
			}
		}
		if got != c.applied {
			t.Errorf("%s: applied %d, want %d", c.shown, got, c.applied)
		}
	}
}

// A push that ends the request ends the rollout only when it is known that no instance was told.
func TestAPushThatIsRefusedEndsTheRollout(t *testing.T) {
	for name, c := range map[string]struct {
		tries   int
		reached Reached
		err     error
		end     store.RolloutEnd
	}{
		"nobody was told":     {1, Reached{}, nil, store.RolloutNever},
		"somebody was":        {1, Reached{GoAhead: true}, nil, ""},
		"it can't be asked":   {1, Reached{}, errors.New("no answer"), ""},
		"an earlier try went": {2, Reached{}, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			e, fr, ck := remoteEnv(t)
			fr.ci = []CIResult{{State: CIPass, Seen: true}}
			fr.pushMain = &RefusedError{Why: "HTTP 403"}
			fr.signs, fr.reached, fr.reachedErr = true, c.reached, c.err
			id := toWaiting(t, e)
			if _, err := e.st.Update(id, func(r *store.Request) error { r.Rollout = twoBoxes(c.tries); return nil }); err != nil {
				t.Fatal(err)
			}
			ck.add(11 * time.Second)
			e.step()
			o := e.want(id, store.ApplyFailed).Rollout
			if o.End != c.end || o.Stopped() != (c.end == "") || o.Stopped() && o.Stop.Why != rollout.OwnFailed {
				t.Errorf("%+v", o)
			}
		})
	}
}

// A plan that a person stopped says what its step does, and none files a step while another one of its steps
// is on its way: that one may stand on it.
func TestAPlanWaitsForARollout(t *testing.T) {
	e, s, id, one := runEnv(t)
	if _, err := s.SteerPlan(e.ctx, front, id, api.PlanSteerBody{Do: api.PlanStop}); err != nil {
		t.Fatal(err)
	}
	e.ends(one, store.Applied, func(r *store.Request) { r.Merge, r.Rollout = "m", twoBoxes(1) })
	d, err := s.Get(e.ctx, front, id)
	if err != nil || d.PlanView.Why != "Step 1 is on its way from one instance to the next." || d.PlanView.Resume != 1 || d.PlanView.Next != 0 {
		t.Errorf("%v %+v", err, d.PlanView)
	}

	two := e.get(one)
	two.ID, two.OfPlan, two.Text = "r-20200101-0002", &store.OfPlan{Wish: id, Step: 2, Of: 3}, threeSteps[1]
	e.put(two)
	e.ends(one, store.Rejected, func(r *store.Request) { r.Merge, r.Rollout = "", nil })
	e.ends(id, store.Planned, func(r *store.Request) { r.Plan.Steps[1].Request = two.ID })
	if n := nextOf(e.get(id), e.all()); n.file || !n.stop || n.why != "Step 2 hasn't got to every instance yet. See its card." {
		t.Errorf("%+v", n)
	}
	e.ends(two.ID, store.Applied, func(r *store.Request) { r.Rollout.End = store.RolloutDone })
	if n := nextOf(e.get(id), e.all()); !n.file || n.i != 0 {
		t.Errorf("after its end: %+v", n)
	}
}

// After a stop, a change that no unit here runs isn't "not confirmed": it is known not to be everywhere.
func TestAStopIsNoUnconfirmedEnd(t *testing.T) {
	e, s := svcSetup(t, editLift)
	made, err := s.Create(e.ctx, reef, api.CreateInput{Text: "mine", Refs: refs(gap)})
	if err != nil {
		t.Fatal(err)
	}
	e.ends(made.ID, store.Applied, func(r *store.Request) {
		r.SetResult(contract.ApplyResult{Commit: "m", OK: true, NoneHere: true, Elsewhere: []contract.Elsewhere{{Unit: "lift", On: "b"}}})
		r.Rollout = twoBoxes(1)
		r.Rollout.Stop = &store.RolloutStop{}
	})
	lc, err := s.Lifecycle(e.ctx, reef, made.ID)
	if err != nil {
		t.Fatal(err)
	}
	if last := lc.Events[len(lc.Events)-1]; last.Kind != api.LifeApplied || last.OK == nil || *last.OK {
		t.Errorf("%+v", last)
	}
}

// A change that is on its way holds main, stopped or not: nothing else lands and no record is committed, but
// checks go on. Its own revert passes, and after it what waited. So an older change can always go: the card
// of its revert says what to revert first.
func TestOnlyItsRevertPassesARollout(t *testing.T) {
	for name, stop := range map[string]*store.RolloutStop{
		"on its way": nil,
		"by hand":    {Stop: rollout.Stop{Box: "b", Why: rollout.ByHand}, By: "ana"},
		"silent":     {Stop: rollout.Stop{Box: "b", Why: rollout.Silent}},
		"the revert goes from one to the next too": nil,
	} {
		t.Run(name, func(t *testing.T) {
			base, fr, ck := remoteEnv(t)
			fr.ci = []CIResult{{State: CIPass, Seen: true}}
			base.b.Remote = nil
			e := withOrderGate(base)
			old := e.onPlant(lift("new"))
			h := e.onPlant(over("h"))
			e.b.Remote = fr
			fleet := strings.HasPrefix(name, "the revert")
			if fleet {
				fr.signs = true
				e.b.Instance, e.b.Fleet = "a", &fakeFleet{}
				e.b.System = func(string) (*system.System, error) { return system.Parse([]byte(threeBoxes)) }
			}
			s := e.service()
			if _, err := e.st.Update(h, func(r *store.Request) error {
				r.Rollout = twoBoxes(1)
				r.Rollout.Tries[0].Commit, r.Rollout.Stop = r.Merge, stop
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			settle := func() {
				t.Helper()
				for range 25 {
					ck.add(11 * time.Second)
					if _, err := e.b.Step(e.ctx); err != nil {
						t.Fatal(err)
					}
				}
			}
			main := func() string { c, _ := e.ws.Head(e.ctx); return c }
			was := main()

			x, no, oldRv := e.inReview(over("x")), e.inReview(over("no")), e.revert(old)
			settle()
			e.want(oldRv, store.Review)
			e.ok(e.approve(x))
			e.ok(e.approve(oldRv))
			if _, err := e.st.Transition(no, store.Rejected, func(r *store.Request) error {
				r.Decision = &store.Decision{Kind: store.Reject, By: "ana", At: time.Now()}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			late := e.checked(over("late"))
			// What was said while the change still owed its push is no news any more.
			if _, err := e.st.Update(x, func(r *store.Request) error {
				r.Remote = &store.RemoteGate{Phase: store.RemoteFailed, Detail: waitsNote + "for " + h + " to reach the remote"}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			settle()
			e.want(late, store.Review)
			e.want(x, store.Approved)
			e.want(oldRv, store.Approved)
			if main() != was || e.get(no).Record != "" || e.get(x).Remote.Detail != "" {
				t.Errorf("main moved: %v, a record: %q, the note: %q", main() != was, e.get(no).Record, e.get(x).Remote.Detail)
			}
			d, err := s.Get(e.ctx, front, oldRv)
			if err != nil || d.Waiting == nil || d.Waiting.Request != h || !strings.HasPrefix(d.Waiting.Text, "revert "+h+" first, then this one") {
				t.Errorf("the older revert's card: %v %+v", err, d.Waiting)
			}
			if err := e.click(oldRv); err == nil || !strings.Contains(err.Error(), "revert "+h+" first") {
				t.Errorf("onto the plant past it: %v", err)
			}

			made, err := s.Revert(e.ctx, front, h, api.RevertBody{})
			if err != nil {
				t.Fatal(err)
			}
			settle()
			e.want(made.ID, store.Review)
			e.ok(e.approve(made.ID))
			for range 25 {
				if o := e.get(h).Rollout; o.End != "" {
					break
				}
				if r := e.get(oldRv); r.State != store.Approved || r.Remote != nil && r.Remote.Phase != store.RemoteFailed {
					t.Fatalf("the older one goes first: %+v", r.Remote)
				}
				ck.add(11 * time.Second)
				e.b.Step(e.ctx)
			}
			if o := e.get(h).Rollout; o.End != store.RolloutReverted || e.get(made.ID).State != store.Applied {
				t.Fatalf("%+v, its revert is %s", o, e.get(made.ID).State)
			}
			if fleet { // each one holds main until all have it
				for _, id := range []string{made.ID, oldRv} {
					settle()
					n := 0
					for _, r := range e.all() {
						if r.Rollout.Open() {
							n++
						}
					}
					if n != 1 || !e.get(id).Rollout.Open() || e.get(no).Record != "" {
						t.Fatalf("%d are open, %s: %+v", n, id, e.get(id).Rollout)
					}
					e.ends(id, store.Applied, func(r *store.Request) { r.Rollout.End = store.RolloutDone })
				}
			}
			settle()
			settle()
			e.want(oldRv, store.Applied)
			if e.get(no).Record == "" {
				t.Error("no record after it")
			}
		})
	}
}

// What takes the change out ends the rollout by what is saved of it, so a kill in between leaves nothing open.
// One that is on main ends it also when its push was stopped: nothing could be approved any more.
func TestWhatEndsARollout(t *testing.T) {
	for name, c := range map[string]struct {
		rv   store.Request
		ends bool
	}{
		"applied":             {store.Request{State: store.Applied, RevertOf: "h", Merge: "m"}, true},
		"on main, not pushed": {store.Request{State: store.ApplyFailed, RevertOf: "h", Merge: "m"}, true},
		"with others":         {store.Request{State: store.Applied, RevertOf: store.Reverts("h", "old"), Merge: "m"}, true},
		"still on its way":    {store.Request{State: store.Applying, RevertOf: "h", Merge: "m"}, false},
		"rejected":            {store.Request{State: store.Rejected, RevertOf: "h"}, false},
		"of another":          {store.Request{State: store.Applied, RevertOf: "old", Merge: "m"}, false},
		"another change":      {store.Request{State: store.Applied, Merge: "m"}, false},
	} {
		e := setup(t, editLift)
		h, rv := e.create("h", "lift"), e.create("rv", "lift")
		c.rv.RevertOf = store.RevertList(strings.ReplaceAll(string(c.rv.RevertOf), "h", h))
		e.ends(h, store.ApplyFailed, func(r *store.Request) { r.Merge, r.Rollout = "m0", twoBoxes(1); r.Rollout.Stop = &store.RolloutStop{} })
		e.ends(rv, c.rv.State, func(r *store.Request) { r.RevertOf, r.Merge = c.rv.RevertOf, c.rv.Merge })
		if did := e.b.endReverted(e.all()); did != c.ends || (e.get(h).Rollout.End == store.RolloutReverted) != c.ends {
			t.Errorf("%s: %v, %+v", name, did, e.get(h).Rollout)
		}
		if e.b.endReverted(e.all()) {
			t.Errorf("%s: again", name)
		}
	}
}

// For every state that a change with an open rollout can be in: pick lands only what takes it out, and no
// other approved revert counts as first, which would stop all checks for as long as the rollout takes.
func TestWhoLandsBesideARollout(t *testing.T) {
	e := orderSetup(t)
	head, _ := e.ws.Head(e.ctx)
	now := e.b.Now()
	for _, remote := range []bool{true, false} {
		e.b.Remote = nil
		if remote {
			e.b.Remote = newFakeRemote()
		}
		for _, st := range []store.State{store.Applied, store.ApplyFailed} {
			for name, c := range map[string]struct {
				of    store.RevertList
				lands bool
			}{"a change": {"", false}, "an older one's revert": {"old", false}, "its own": {"h", true}, "with others": {store.Reverts("h", "old"), true}} {
				h := store.Request{ID: "h", State: st, Rollout: twoBoxes(1), Remote: &store.RemoteGate{MainPushed: true}}
				r := store.Request{ID: "r", State: store.Approved, RevertOf: c.of, Base: head, Rounds: []store.Round{{N: 1, Commit: "c", EndedAt: &now, Gate: []store.GateStep{{OK: true}}}}}
				gone := store.Request{ID: "no", State: store.Rejected, Decision: &store.Decision{Kind: store.Reject}}
				all := []store.Request{gone, r, h}
				got, _ := e.b.pick(all)
				if (got != nil) != c.lands || got != nil && got.ID != "r" {
					t.Errorf("%s beside %s, remote %v: pick gives %+v", name, st, remote, got)
				}
				if first := e.b.revertFirst(all); (first != nil) != c.lands {
					t.Errorf("%s beside %s, remote %v: first is %+v", name, st, remote, first)
				}
				if id := landHolder(all, r); (id == "h") == c.lands {
					t.Errorf("%s: held by %q", name, id)
				}
			}
		}
	}
}

// A person's word that came just before the change landed is given back: it was about how things were then.
// Kept, it would hold back the very revert that ends the rollout.
func TestAClickBeforeTheRolloutIsGivenBack(t *testing.T) {
	e := aheadCase(t, "checkmain")
	e.ok(e.click(e.rv))
	h := e.create("h", "lift")
	e.ends(h, store.Applied, func(r *store.Request) { r.Merge, r.Rollout = "m0", twoBoxes(1) })
	if w := e.b.heldUp(e.get(e.rv)); w == nil || w.Why != api.WaitHeld || !strings.Contains(w.Text, "revert "+h+" first") {
		t.Errorf("the card: %+v", w)
	}
	var st api.InstanceStatus
	if e.b.aheadNews(&st); len(st.Ahead) != 0 {
		t.Errorf("the page says it is ahead: %+v", st.Ahead)
	}
	e.b.Step(e.ctx)
	if r := e.want(e.rv, store.Approved); r.GoesNow() {
		t.Errorf("%+v", r.Decision)
	}
}
