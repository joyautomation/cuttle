package builder

import (
	"errors"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/store"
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
