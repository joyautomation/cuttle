package builder

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// notTaken is a revert that a person sent onto the plant and that its unit put back. The
// remote is down, and the unit could run the revert now.
func notTaken(t *testing.T) *cutEnv {
	e := aheadCase(t, "checkmain")
	e.p.sick = true
	e.ok(e.click(e.rv))
	e.one()
	if r := e.want(e.rv, store.Applying); !r.Ahead() || r.Apply.OK {
		t.Fatalf("%+v", r.Apply)
	}
	e.p.sick, e.p.swaps = false, map[string]int{}
	return e
}

func (e *cutEnv) again() error {
	e.t.Helper()
	seen := e.get(e.rv).Results
	_, err := e.b.ApplyAgain(e.ctx, e.rv, "ben", &seen)
	return err
}

// saveAgain is the click without its call to the loop.
func (e *cutEnv) saveAgain() {
	e.t.Helper()
	_, err := e.st.UpdateApplyNow(e.rv, func(x *store.Request) error {
		d, a := *x.Decision, *x.Decision.ApplyNow
		a.Again = &store.Again{By: "ben"}
		d.ApplyNow = &a
		x.Decision = &d
		return nil
	})
	e.ok(err)
}

func (e *cutEnv) said() string {
	var said string
	for _, ev := range e.sink.events {
		said += ev.Text + "\n"
	}
	return said
}

// A revert that a unit didn't take goes there once more at a person's word. It stays ahead
// all the time, and the new result is the one that counts, also when it is no better.
func TestARevertGoesOntoThePlantOnceMore(t *testing.T) {
	for _, sick := range []bool{false, true} {
		e := notTaken(t)
		e.p.sick = sick
		was := e.get(e.rv)
		e.ck.add(time.Second)
		e.ok(e.again())
		r := e.get(e.rv)
		if a := r.Decision.ApplyNow; !r.Ahead() || !holdsMain(r) || r.Again == nil || r.Again.By != "ben" || a.By != "ana" || stoppable(r) {
			t.Fatalf("after the click: %+v", a)
		}
		if n := e.service().WithRunners(api.InstanceStatus{}).Ahead; len(n) != 1 || n[0].Again == nil || n[0].Again.By != "ben" {
			t.Errorf("the notice: %+v", n)
		}
		if remoteStep(r) == remoteStep(was) {
			t.Error("the card isn't told")
		}
		e.one() // at once: its next try at the push isn't due
		r = e.want(e.rv, store.Applying)
		if a := r.Decision.ApplyNow; !r.Ahead() || r.AgainBy() != nil || !a.AppliedAt.After(*was.Decision.ApplyNow.AppliedAt) || r.Apply.OK == sick || e.p.swaps[r.Merge] != 1 {
			t.Fatalf("sick %v: %+v %+v, applied %v", sick, a, r.Apply, e.p.swaps)
		}
		if can := r.CanApplyAgain(); can != sick {
			t.Errorf("sick %v: offered once more: %v", sick, can)
		}
		if !strings.Contains(e.said(), "ben puts this revert on the plant once more") {
			t.Errorf("said:\n%s", e.said())
		}
		e.fr.down(nil)
		e.ck.add(6 * time.Minute)
		e.one()
		if r = e.want(e.rv, endState(&contract.ApplyResult{OK: !sick})); !r.Remote.MainPushed || e.p.swaps[r.Merge] != 1 {
			t.Errorf("sick %v: %+v, applied %v", sick, r.Remote, e.p.swaps)
		}
	}
}

// Cut off at any write or call of the way, it gets there and ends by the new result.
func TestCutOffAnywhereOnceMoreEndsRight(t *testing.T) {
	for _, back := range []int{0, 4} { // the remote is there again at once, or later
		for _, how := range []string{"died after", "failed before", "done, reported failed"} {
			shards(t, fmt.Sprint("back at ", back, ", ", how), func(t *testing.T, at int) bool {
				e := notTaken(t)
				e.ok(e.again())
				c := e.cutAt(at, how)
				e.drive(fmt.Sprint("cut at ", at), back, true)
				failed := how != "died after" && c.at > 0 && c.what[at-1] == "apply"
				r := e.want(e.rv, endState(&contract.ApplyResult{OK: !failed}))
				if !r.Remote.MainPushed || r.Apply.OK == failed || r.AgainBy() != nil {
					t.Fatalf("cut at %d: %+v %+v %+v", at, r.Remote, r.Apply, r.Decision.ApplyNow)
				}
				e.want(e.x, store.Applied)
				if c.at < 0 && at < 5 {
					t.Fatalf("only %d places: %v", at, c.what)
				}
				return c.at >= 0
			})
		}
	}
}

// Started again without a remote before the second apply: it is made, and the revert ends
// by its result.
func TestOnceMoreWithoutTheRemote(t *testing.T) {
	e := notTaken(t)
	e.ok(e.again())
	e.restart(false)
	for range 3 {
		_, err := e.b.Step(e.ctx)
		e.ok(err)
	}
	if r := e.want(e.rv, store.Applied); r.Remote.MainPushed || !r.Apply.OK || r.AgainBy() != nil {
		t.Errorf("%+v %+v", r.Remote, r.Decision.ApplyNow)
	}
}

// A click during the push. One that goes through all the same ends the revert only after
// the second apply, and one that is refused is not waited out.
func TestOnceMoreDuringItsPush(t *testing.T) {
	for _, refused := range []bool{false, true} {
		for _, late := range []bool{false, true} { // saved, but the call isn't ended yet
			e := notTaken(t)
			e.fr.down(nil)
			h := &midPush{fakeRemote: e.fr, do: func() { e.ok(e.again()) }}
			if late {
				h.do = e.saveAgain
			}
			if refused {
				h.err = &RefusedError{Why: "protected branch"}
			}
			e.b.Remote = h
			e.ck.add(6 * time.Minute)
			e.one()
			e.b.Remote = e.fr
			if refused {
				if r := e.want(e.rv, store.Applying); !r.AppliesAgain() || len(e.p.swaps) != 0 {
					t.Fatalf("late %v: %+v, applied %v", late, r.Decision.ApplyNow, e.p.swaps)
				}
				e.one() // no waiting for the next try at the push
			}
			r := e.want(e.rv, store.Applied)
			if !r.Remote.MainPushed || !r.Apply.OK || r.AgainBy() != nil || e.p.swaps[r.Merge] != 1 {
				t.Errorf("refused %v, late %v: %+v %+v, applied %v", refused, late, r.Remote, r.Decision.ApplyNow, e.p.swaps)
			}
			if after := strings.Contains(e.said(), "On the plant.\n"); after == refused {
				t.Errorf("refused %v, late %v: a push that is through is still to come:\n%s", refused, late, e.said())
			}
		}
	}
}

// hungPush is a push that ends only when its caller gives it up.
type hungPush struct {
	*fakeRemote
	do func()
}

func (h hungPush) PushMain(ctx context.Context, _ string) error {
	go h.do()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(10 * time.Second):
		return errors.New("nobody ended the push")
	}
}

func TestOnceMoreEndsThePushThatHangs(t *testing.T) {
	e := notTaken(t)
	e.fr.down(nil)
	clicked := make(chan error, 1)
	seen := e.get(e.rv).Results
	e.b.Remote = hungPush{e.fr, func() { _, err := e.b.ApplyAgain(e.ctx, e.rv, "ben", &seen); clicked <- err }}
	e.ck.add(6 * time.Minute)
	began := time.Now()
	e.one()
	e.ok(<-clicked)
	if d := time.Since(began); d > 5*time.Second {
		t.Fatalf("it took %s", d)
	}
	e.b.Remote = e.fr
	e.one()
	if r := e.want(e.rv, store.Applied); !r.Apply.OK || e.p.swaps[r.Merge] != 1 {
		t.Errorf("%+v, applied %v", r.Apply, e.p.swaps)
	}
}

// What the card showed is what is sent again, and only a revert that is ahead and that a
// unit didn't take.
func TestOnceMoreRefuses(t *testing.T) {
	e := notTaken(t)
	refused := func(what string, seen int) {
		t.Helper()
		var wrong *store.WrongStateError
		if _, err := e.b.ApplyAgain(e.ctx, e.rv, "ben", &seen); !errors.As(err, &wrong) {
			t.Errorf("%s: %v", what, err)
		}
	}
	first := e.get(e.rv).Results
	refused("another result", first+1)
	remote := e.b.Remote
	e.b.Remote = nil
	refused("no remote", first)
	e.b.Remote = remote
	if e.get(e.rv).AppliesAgain() {
		t.Fatal("a refused click was saved")
	}
	e.p.sick = true
	e.ck.add(time.Second)
	e.ok(e.again())
	refused("a second click", first)
	e.one()
	refused("the result before the last one", first)
	e.p.sick = false
	e.ok(e.again())
	e.one()
	refused("every unit runs it", e.get(e.rv).Results)
	for id, want := range map[string]bool{e.x: true, "r-none": false} {
		var wrong *store.WrongStateError
		if _, err := e.b.ApplyAgain(e.ctx, id, "ben", &first); err == nil || errors.As(err, &wrong) != want {
			t.Errorf("%s: %v", id, err)
		}
	}
	e.fr.down(nil)
	e.ck.add(6 * time.Minute)
	e.one()
	e.want(e.rv, store.Applied)
	refused("one that has ended", first)
}

// It is the first thing to do again, and a gate run makes way for it. While it only owes
// its push, neither is so.
func TestOnceMoreGoesFirst(t *testing.T) {
	e := notTaken(t)
	next := func() (string, string) {
		all, err := e.st.List()
		e.ok(err)
		ids := [2]string{}
		for i, r := range []*store.Request{e.b.revertFirst(all), e.b.firstRevert(all, e.b.waitsForRemote)} {
			if r != nil {
				ids[i] = r.ID
			}
		}
		return ids[0], ids[1]
	}
	if a, b := next(); a != "" || b != "" {
		t.Fatalf("while it owes its push: %q %q", a, b)
	}
	if r := e.get(e.rv); r.Remote.Trouble == "" {
		t.Fatal("the remote isn't in trouble: this shows nothing")
	}
	e.ok(e.again())
	if a, b := next(); a != e.rv || b != e.rv {
		t.Errorf("after the click: %q %q", a, b)
	}
}

// Its step keeps failing here: it rests, says so, and nothing lands on it meanwhile: the later
// change would go off the plant again. After its push it ends instead, with a remote and
// without, by what the try came to, and the later change goes on. A click ends an earlier rest.
func TestNothingLandsBeforeOnceMoreIsDone(t *testing.T) {
	for _, c := range []struct{ pushed, remote bool }{{false, true}, {true, true}, {true, false}} {
		e := notTaken(t)
		e.fr.down(nil)
		ns := &noSaveAgain{Store: e.b.Store}
		e.b.Store = ns
		e.b.rest[e.rv] = true
		e.b.setDue(e.rv, e.ck.now().Add(time.Hour))
		e.ok(e.again())
		if e.b.pushWaits(e.get(e.rv)) {
			t.Fatalf("%+v: it rests on after the click", c)
		}
		if c.pushed {
			_, err := e.st.Update(e.rv, func(x *store.Request) error { x.Remote.MainPushed = true; return nil })
			e.ok(err)
		}
		if !c.remote {
			e.b.Remote = nil
		}
		ns.on = true
		for i := range MaxErrors {
			if did, err := e.b.Step(e.ctx); !did || err == nil {
				t.Fatalf("%+v, error %d: %v %v", c, i, did, err)
			}
		}
		if c.pushed {
			if r := e.want(e.rv, store.Applied); r.AgainBy() != nil || !r.Apply.OK || e.p.swaps[r.Merge] != 1 {
				t.Errorf("%+v: %+v, applied %v", c, r.Apply, e.p.swaps)
			}
			ns.on = false
			for i := 0; i < 8 && !e.get(e.x).State.Terminal(); i++ {
				e.b.Step(e.ctx)
				e.ck.add(time.Minute)
			}
			e.want(e.x, store.Applied)
			continue
		}
		e.quiet(fmt.Sprintf("%+v: it rests, and nothing gets past it", c))
		if r := e.want(e.rv, store.Applying); !r.AppliesAgain() || e.get(e.x).Merge != "" {
			t.Fatalf("%+v: %+v", c, r.Decision.ApplyNow)
		}
		if w := e.b.resting(e.get(e.rv)); w == nil || w.Why != api.WaitLocal {
			t.Errorf("%+v: the card doesn't say why: %+v", c, w)
		}
		// Nor does the record of a rejection, which is a commit on main as well.
		_, err := e.st.Transition(e.x, store.Rejected, func(x *store.Request) error {
			x.Decision = &store.Decision{Kind: store.Reject, By: "ana", At: e.b.now(), Round: 1, Reason: "no"}
			return nil
		})
		e.ok(err)
		e.quiet(fmt.Sprintf("%+v: it rests, and no record gets past it", c))
		ns.on = false
		e.ck.add(e.b.ciDue[e.rv].Sub(e.ck.now()))
		e.one()
		if r := e.want(e.rv, store.Applied); !r.Apply.OK {
			t.Errorf("%+v: %+v", c, r.Apply)
		}
	}
}

// noSaveAgain refuses the write of the second result.
type noSaveAgain struct {
	store.Store
	on bool
}

func (s *noSaveAgain) UpdateApplyNow(id string, fn func(*store.Request) error) (store.Request, error) {
	if s.on {
		return store.Request{}, errDisk
	}
	return s.Store.UpdateApplyNow(id, fn)
}

// A shutdown during the second apply saves nothing, and the next start makes it.
func TestAShutdownDuringOnceMoreIsNoResult(t *testing.T) {
	e := notTaken(t)
	e.ok(e.again())
	ctx, cancel := context.WithCancel(e.ctx)
	e.b.Applier = shut(cancel)
	e.b.Step(ctx)
	if r := e.want(e.rv, store.Applying); !r.AppliesAgain() || len(r.Apply.Units) != 1 {
		t.Fatalf("saved %+v %+v", r.Decision.ApplyNow, r.Apply)
	}
	e.restart(true)
	if r := e.get(e.rv); r.AppliesAgain() || !r.Ahead() || !r.Apply.OK {
		t.Errorf("%+v", r.Apply)
	}
}

// The card offers it to a person at the front page while it can be done, and the click
// goes the same way as the first one: behind two walls.
func TestOnlyAPersonAppliesAgain(t *testing.T) {
	e := notTaken(t)
	s := e.service()
	offered := func(c api.Caller) bool {
		t.Helper()
		d, err := s.Get(e.ctx, c, e.rv)
		e.ok(err)
		return slices.Contains(d.Can, api.CanApplyAgain)
	}
	if !offered(front) || offered(agent) {
		t.Errorf("offered: front %v, agent %v", offered(front), offered(agent))
	}
	seen := e.get(e.rv).Results
	b := api.ApplyAgainBody{Result: &seen}
	for name, c := range map[string]api.Caller{"agent": agent, "unit page": unitPage,
		"service": {From: authz.Service, Service: "reef"}, "twin": {User: "admin", From: authz.Twin}, "runner": {User: "admin", From: authz.Runner}} {
		for wall, w := range map[string]*[]authz.Kind{"none": nil, "its own": &onCard, "the second": &decides} {
			var was []authz.Kind
			if w != nil {
				was, *w = *w, []authz.Kind{authz.Front, c.From}
			}
			_, err := s.ApplyAgain(e.ctx, c, e.rv, b)
			if w != nil {
				*w = was
			}
			if code(err) != api.CodeForbidden && !(c.User == "" && code(err) == api.CodeUnauthenticated) {
				t.Errorf("%s, open wall: %s: %v", name, wall, err)
			}
		}
	}
	if _, err := s.ApplyAgain(e.ctx, api.Caller{From: authz.Front}, e.rv, b); code(err) != api.CodeUnauthenticated {
		t.Errorf("nobody: %v", err)
	}
	if _, err := s.ApplyAgain(e.ctx, front, "../x", b); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a malformed id: %v", err)
	}
	if e.get(e.rv).AppliesAgain() {
		t.Fatal("somebody got through")
	}
	remote := e.b.Remote
	e.b.Remote = nil
	if offered(front) {
		t.Error("offered without a git server, where it is refused")
	}
	e.b.Remote = remote
	d, err := s.ApplyAgain(e.ctx, front, e.rv, b)
	e.ok(err)
	if a := d.Again; a == nil || a.By != "admin" || slices.Contains(d.Can, api.CanApplyAgain) {
		t.Errorf("after the click: %+v, can %v", a, d.Can)
	}
	if _, err := s.ApplyAgain(e.ctx, front, e.rv, b); code(err) != api.CodeWrongState {
		t.Errorf("a second click: %v", err)
	}
}

type noApply struct{}

func (noApply) Apply(context.Context, contract.ApplyRequest) (contract.ApplyResult, error) {
	return contract.ApplyResult{}, errors.New("system.yaml can't be read")
}

// When no unit could even be tried, the card still says what each one runs, and why.
func TestOnceMoreThatCannotBeMade(t *testing.T) {
	e := notTaken(t)
	was := e.get(e.rv).Apply.Units
	e.ck.add(time.Second)
	e.ok(e.again())
	e.b.Applier = noApply{}
	e.b.Step(e.ctx)
	r := e.want(e.rv, store.Applying)
	if len(was) == 0 || !reflect.DeepEqual(r.Apply.Units, was) || r.Apply.OK || r.Apply.Error != "system.yaml can't be read" || r.AgainBy() != nil {
		t.Errorf("%+v, before it %+v", r.Apply, was)
	}
}
