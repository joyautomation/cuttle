package builder

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// failed is a plant whose lift didn't take the last change, which changes both units: lift was
// put back on good, and tank runs the change.
func failed(t *testing.T) (e *crashEnv, good, id string) {
	e = &crashEnv{orderEnv: orderSetup(t)}
	e.serve(false)
	e.starts()()
	good = e.get(e.onPlant(lift("good"))).Merge
	id = e.inReview(both)
	e.ok(e.approve(id))
	e.one()
	r := e.want(id, store.ApplyFailed)
	e.runs("after the change", good, r.Merge)
	return e, good, id
}

// tryAgain is the click on what the card shows now.
func (e *orderEnv) tryAgain(id string) error {
	e.t.Helper()
	seen := e.get(id).Results
	_, err := e.b.ApplyAgain(e.ctx, id, "ben", &seen)
	return err
}

func (e *orderEnv) offered(id string) bool {
	e.t.Helper()
	o, err := e.b.AgainOffer(e.ctx, e.get(id))
	e.ok(err)
	return o != nil
}

func refusedState(err error) bool {
	var wrong *store.WrongStateError
	return errors.As(err, &wrong)
}

// The click has the same merge applied to the unit that didn't take it, and to no other. The
// new result counts, also when it is no better, and it can be tried again after that.
func TestAChangeThatAUnitDidNotTakeIsTriedAgain(t *testing.T) {
	for _, well := range []bool{true, false} {
		e, good, id := failed(t)
		was := e.get(id)
		o, err := e.b.AgainOffer(e.ctx, was)
		e.ok(err)
		want := []api.AgainUnit{{Unit: "lift", Commit: good}, {Unit: "tank", Commit: was.Merge, Has: true}}
		if o == nil || o.Result != 1 || !slices.Equal(o.Units, want) || o.Ticked {
			t.Fatalf("the offer: %+v", o)
		}
		e.h.well = well
		at := time.Now() // two clicks can have the same time: a result is still only its own click's
		e.b.Now = func() time.Time { return at }
		lifts, tanks := e.tries("lift"), e.tries("tank")
		e.ok(e.tryAgain(id))
		if r := e.want(id, store.Applying); !r.AppliesAgain() || r.Again.By != "ben" || e.offered(id) {
			t.Fatalf("after the click: %+v", r.Again)
		}
		e.one()
		if !well {
			r := e.want(id, store.ApplyFailed)
			e.runs("no better", good, r.Merge)
			if r.Results != 2 || r.Again != nil || !e.offered(id) || e.tries("lift") != lifts+2 {
				t.Errorf("no better: %+v, tries %v", r.Apply, e.h.got)
			}
			e.h.well = true
			e.ok(e.tryAgain(id))
			e.one()
			if r := e.want(id, store.Applied); r.Results != 3 {
				t.Errorf("the third try: %+v", r.Apply)
			}
			continue
		}
		r := e.want(id, store.Applied)
		e.runs("then", r.Merge, r.Merge)
		if !r.Apply.OK || r.Results != 2 || r.Again != nil || e.tries("lift") != lifts+1 || e.tries("tank") != tanks || e.offered(id) || e.last != r.Merge {
			t.Errorf("%+v, tries %v, last %q", r.Apply, e.h.got, e.last)
		}
		// Tank wasn't touched, so its line is that of the first try.
		if a, b := r.Apply.Units[1], was.Apply.Units[1]; a.Action != b.Action || !a.At.Equal(b.At) {
			t.Errorf("tank's line: %+v, before %+v", a, b)
		}
	}
}

// Where the button isn't there, the click is refused too, and nothing changes.
func TestWhenItCannotBeTriedAgain(t *testing.T) {
	set := func(e *crashEnv, id string, f func(*store.Request)) {
		_, err := e.st.Update(id, func(x *store.Request) error { f(x); return nil })
		e.ok(err)
	}
	for name, c := range map[string]struct {
		do  func(e *crashEnv, id string)
		can bool
	}{
		"failed":             {func(*crashEnv, string) {}, true},
		"every unit runs it": {func(e *crashEnv, id string) { e.h.runs["lift"] = e.get(id).Merge }, false},
		"every unit runs it, one by a record above": {func(e *crashEnv, id string) {
			e.h.runs["lift"], e.h.runs["tank"] = e.record(), e.get(id).Merge
		}, false},
		"the unit is down":    {func(e *crashEnv, _ string) { delete(e.h.runs, "lift") }, true},
		"only a record above": {func(e *crashEnv, _ string) { e.h.runs["tank"] = e.record() }, true},
		"a newer change is on the plant": {func(e *crashEnv, _ string) {
			e.onPlant(map[string]string{"units/tank/programs/x.st": "y", "units/lift/programs/main.st": "better"})
		}, false},
		"a newer change failed": {func(e *crashEnv, _ string) {
			n := e.inReview(map[string]string{"units/tank/programs/x.st": "y"})
			e.ok(e.approve(n))
			e.one()
			e.want(n, store.ApplyFailed) // the lift gets the first change with it, and is sick
		}, false},
		"a newer change is merged, and only main says so": {func(e *crashEnv, _ string) { e.merged() }, false},
		"a revert of it is open":                          {func(e *crashEnv, id string) { e.revert(id) }, false},
		"that revert was rejected": {func(e *crashEnv, id string) {
			_, err := e.st.Transition(e.revert(id), store.Rejected, nil)
			e.ok(err)
		}, true},
		"main doesn't hold it": {func(e *crashEnv, id string) { set(e, id, func(x *store.Request) { x.Merge = "gone" }) }, false},
		"a git server that has it": {func(e *crashEnv, id string) {
			e.b.Remote = newFakeRemote()
			set(e, id, func(x *store.Request) { x.Remote = &store.RemoteGate{MainPushed: true} })
		}, true},
		"a git server that lacks it": {func(e *crashEnv, id string) {
			e.b.Remote = newFakeRemote()
			set(e, id, func(x *store.Request) { x.Remote = &store.RemoteGate{} })
		}, false},
		"from a time without a git server": {func(e *crashEnv, _ string) { e.b.Remote = newFakeRemote() }, false},
		"its push was refused, and there is no git server now": {func(e *crashEnv, id string) {
			set(e, id, func(x *store.Request) { x.Remote = &store.RemoteGate{} })
		}, false},
		"pushed, and there is no git server now": {func(e *crashEnv, id string) {
			set(e, id, func(x *store.Request) { x.Remote = &store.RemoteGate{MainPushed: true} })
		}, true},
		"a newer one never left Cuttle":                               {func(e *crashEnv, _ string) { e.unpushed() }, true},
		"a newer one never left Cuttle, and a start put it on a unit": {func(e *crashEnv, _ string) { e.h.runs["tank"] = e.unpushed() }, false},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, id := failed(t)
			c.do(e, id)
			if got := e.offered(id); got != c.can {
				t.Errorf("offered: %v", got)
			}
			was := e.get(id)
			err := e.tryAgain(id)
			if c.can && err != nil || !c.can && !refusedState(err) {
				t.Errorf("the click: %v", err)
			}
			if r := e.get(id); (r.State == store.Applying) != c.can || !c.can && !r.UpdatedAt.Equal(was.UpdatedAt) {
				t.Errorf("then: %s", r.State)
			}
		})
	}
}

// record is a commit on main that isn't a merge.
func (e *crashEnv) record() string {
	head, _ := e.ws.Head(e.ctx)
	c, err := e.ws.Record(e.ctx, MergeSpec{ID: "r-withdrawn", Onto: head, Record: Record(store.Request{ID: "r-withdrawn"}), Message: "Withdrawn"})
	e.ok(err)
	return c
}

// merged is an approved change that is on main, as after a crash before that was saved.
func (e *crashEnv) merged() (id, commit string) {
	e.t.Helper()
	id = e.inReview(map[string]string{"units/tank/programs/x.st": "y"})
	return id, e.lands(id)
}

// lands approves id and has its merge on main, and no word of that in the store.
func (e *crashEnv) lands(id string) string {
	e.t.Helper()
	e.ok(e.approve(id))
	r := e.get(id)
	head, _ := e.ws.Head(e.ctx)
	tr, err := mergeTrailers(r)
	e.ok(err)
	commit, err := e.ws.Merge(e.ctx, MergeSpec{ID: id, Onto: head, Commit: r.Latest().Commit, Tree: r.Latest().Tree, Record: Record(r), Message: "m", Trailers: tr})
	e.ok(err)
	return commit
}

// unpushed is a merge whose push of main was refused, so no unit got it.
func (e *crashEnv) unpushed() string {
	e.t.Helper()
	id, m := e.merged()
	_, err := e.st.Transition(id, store.Applying, func(x *store.Request) error {
		x.Merge, x.Remote = m, &store.RemoteGate{}
		return nil
	})
	e.ok(err)
	_, err = e.st.Transition(id, store.ApplyFailed, func(x *store.Request) error {
		x.SetResult(contract.ApplyResult{Commit: m, Units: []contract.UnitApply{}})
		return nil
	})
	e.ok(err)
	return m
}

// Two tabs, a card from before the last try, and one from before an upgrade.
func TestAStaleClickChangesNothing(t *testing.T) {
	e, _, id := failed(t)
	seen := e.get(id).Results
	if _, err := e.b.ApplyAgain(e.ctx, id, "ben", nil); !refusedState(err) {
		t.Errorf("a tab that names no result: %v", err)
	}
	e.ok(e.tryAgain(id))
	if _, err := e.b.ApplyAgain(e.ctx, id, "ana", &seen); !refusedState(err) {
		t.Errorf("the other tab, meanwhile: %v", err)
	}
	e.one()
	e.want(id, store.ApplyFailed)
	n := e.tries("lift")
	if _, err := e.b.ApplyAgain(e.ctx, id, "ana", &seen); !refusedState(err) {
		t.Errorf("the other tab, after it: %v", err)
	}
	if did, err := e.b.Step(e.ctx); did || err != nil || e.tries("lift") != n {
		t.Errorf("then: %v %v, tries %v", did, err, e.h.got)
	}
	// In an old store nothing is counted yet: 0 is a number like any other.
	_, err := e.st.Update(id, func(x *store.Request) error { x.Results = 0; return nil })
	e.ok(err)
	if _, err := e.b.ApplyAgain(e.ctx, id, "ben", nil); !refusedState(err) {
		t.Errorf("no number, and none counted: %v", err)
	}
	e.ok(e.tryAgain(id))
}

// A newer change gets onto main between the click and the apply: the click isn't followed, the
// old result stays, and the request says why.
func TestANewerChangeEndsTheClick(t *testing.T) {
	e, _, id := failed(t)
	was := e.get(id).Apply
	newer := e.inReview(map[string]string{"units/tank/programs/x.st": "y"})
	e.ok(e.tryAgain(id))
	e.lands(newer)
	n := e.tries("lift")
	for range 2 {
		if e.get(id).State == store.Applying {
			e.one()
		}
	}
	r := e.want(id, store.ApplyFailed)
	if r.Again != nil || r.Results != 2 || r.Apply.Units[0].Error != was.Units[0].Error || !strings.Contains(e.saidOf(), newer) || e.tries("lift") != n {
		t.Errorf("%+v, tries %v, said %s", r.Apply, e.h.got, e.saidOf())
	}
}

func (e *orderEnv) saidOf() (said string) {
	for _, ev := range e.sink.events {
		said += ev.Text + "\n"
	}
	return said
}

// Cuttle ends in the middle of the try. The start makes it, with the way back to what the unit
// ran, and its result is the click's: no unit is changed over once more after it. That is so with
// a record on main above the merge as well, and when the start leaves the unit down.
func TestADeathInTheTry(t *testing.T) {
	for name, c := range map[string]struct{ well, record, down bool }{
		"well": {well: true}, "sick": {}, "well, a record above": {well: true, record: true}, "sick, a record above": {record: true},
		"sick, and it was down before": {down: true}, "both": {record: true, down: true},
	} {
		e, good, id := failed(t)
		if c.down {
			delete(e.h.runs, "lift")
			_, err := e.st.Update(id, func(x *store.Request) error {
				x.Apply.Units[0].RolledBack, x.Apply.Units[0].Commit = false, ""
				return nil
			})
			e.ok(err)
		}
		if c.record {
			e.record()
		}
		e.ok(e.tryAgain(id))
		e.h.dies = true
		e.untilDeath(func() { e.b.Step(e.ctx) })
		if r := e.want(id, store.Applying); !r.AppliesAgain() {
			t.Fatalf("%s: %+v", name, r)
		}
		head, _ := e.ws.Head(e.ctx)
		e.serve(false)
		e.h.well = c.well
		e.starts()()
		end, lift, tries := store.ApplyFailed, good, 2
		switch {
		case c.well:
			end, lift, tries = store.Applied, head, 1
		case c.down:
			lift, tries = "", 1
		}
		r := e.ends(id, end)
		if e.h.runs["lift"] != lift || e.h.runs["tank"] != head {
			t.Errorf("%s: runs %v", name, e.h.runs)
		}
		if !r.Apply.AtStart || r.Apply.Commit != r.Merge || r.Results != 2 || r.Again != nil || e.tries("lift") != tries || e.tries("tank") != 1 {
			t.Errorf("%s: %+v, tries %v", name, r.Apply, e.h.got)
		}
		if u := r.Apply.Units[1]; u.Commit != r.Merge || !onPlant(r) && !c.well {
			t.Errorf("%s: tank's line: %+v", name, u)
		}
	}
}

// A result that can't be saved isn't made a second time: that would stop the unit again.
func TestAResultThatCannotBeSavedIsKept(t *testing.T) {
	e, _, id := failed(t)
	e.ok(e.tryAgain(id))
	full := &noEnd{Store: e.b.Store, on: true}
	e.b.Store = full
	n := e.tries("lift")
	for range MaxErrors + 1 {
		if _, err := e.b.Step(e.ctx); err == nil {
			t.Fatal("it was saved")
		}
	}
	if e.want(id, store.Applying); e.tries("lift") != n+2 {
		t.Errorf("tries: %v", e.h.got)
	}
	full.on = false
	e.b.Step(e.ctx)
	if r := e.want(id, store.ApplyFailed); r.Results != 2 || len(r.Apply.Units) != 2 || e.tries("lift") != n+2 {
		t.Errorf("%+v, tries %v", r.Apply, e.h.got)
	}
}

type noEnd struct {
	store.Store
	on bool
}

func (s *noEnd) Transition(id string, to store.State, fn func(*store.Request) error) (store.Request, error) {
	if s.on {
		return store.Request{}, errDisk
	}
	return s.Store.Transition(id, to, fn)
}

// The step itself keeps failing before any unit was tried: the request ends, and what each unit
// runs is still said by the old result.
func TestGivingUpKeepsTheOldResult(t *testing.T) {
	e, good, id := failed(t)
	e.ok(e.tryAgain(id))
	e.b.WS = noDiff{e.b.WS}
	for range MaxErrors {
		e.b.Step(e.ctx)
	}
	if r := e.want(id, store.ApplyFailed); r.Again != nil || r.Results != 2 || len(r.Apply.Units) != 2 || r.Apply.Units[0].Commit != good {
		t.Errorf("%+v", r.Apply)
	}
}

type noDiff struct{ Workspace }

func (noDiff) Diff(context.Context, string, string) ([]api.FileDiff, error) { return nil, errDisk }

// A revert that ran on some unit, in a time without a git server, is still on the plant while it
// is tried again. A start that then has a git server must not take it off.
func TestARevertThatIsTriedAgainIsOnThePlant(t *testing.T) {
	r := half(done(2, nil), "m1")
	if !onPlant(r) {
		t.Fatal("it shows nothing")
	}
	r.State, r.Again = store.Applying, &store.Again{By: "ben", At: time.Now()}
	r.Decision = &store.Decision{Kind: store.Approve}
	if !onPlant(r) {
		t.Error("a revert that is tried again counts as not on the plant")
	}
}

// The first try's list of lost values stays with a unit that the second one leaves alone.
func TestKeptLines(t *testing.T) {
	at := time.Unix(100, 0)
	old := contract.ApplyResult{Commit: "m2", Units: []contract.UnitApply{
		{Unit: "lift", Action: contract.ActionRestart, OK: true, Commit: "m2", At: at, Lost: &contract.Lost{N: 2}},
		{Unit: "tank", Action: contract.ActionRestart, RolledBack: true, Commit: "m1", At: at}}}
	now := func(action contract.Action, ok, start bool) contract.ApplyResult {
		return contract.ApplyResult{Commit: "m2", AtStart: start, Units: []contract.UnitApply{
			{Unit: "lift", Action: action, OK: ok, Commit: "m2"}, {Unit: "tank", Action: contract.ActionRestart, OK: true, Commit: "m2"}}}
	}
	for name, c := range map[string]struct {
		res  contract.ApplyResult
		kept bool
	}{
		"not touched": {now(contract.ActionNone, true, false), true}, "started by the start": {now(contract.ActionStart, true, true), true},
		"restarted": {now(contract.ActionRestart, true, false), false}, "sick now": {now(contract.ActionStart, false, true), false},
	} {
		keepLines(&c.res, &old)
		if kept := c.res.Units[0].Lost != nil; kept != c.kept || c.res.Units[1].Action != contract.ActionRestart || !c.res.Units[1].OK {
			t.Errorf("%s: %+v", name, c.res.Units)
		}
	}
}

// Cut off at any write or call after the click, with a git server and without, and with a record
// on main above the merge: it gets there, and no Cuttle changes the unit over twice.
func TestATryCutOffAnywhereEndsRight(t *testing.T) {
	for _, on := range []string{"no remote", "remote", "a record above"} {
		for _, how := range []string{"died after", "failed before", "done, reported failed"} {
			shards(t, on+", "+how, func(t *testing.T, at int) bool {
				e, _, id := failed(t)
				if on == "a record above" {
					e.record()
				}
				if on == "remote" {
					fr := newFakeRemote()
					fr.remoteMain, _ = e.ws.Head(e.ctx)
					e.b.Remote = fr
					_, err := e.st.Update(id, func(x *store.Request) error { x.Remote = &store.RemoteGate{MainPushed: true}; return nil })
					e.ok(err)
				}
				e.h.well = true
				e.ok(e.tryAgain(id))
				tries := e.tries("lift")
				c := &cutter{at: at, how: how}
				real := e.b.Applier
				e.b.Store, e.b.WS = cutStore{e.st, c}, cutGit{e.ws, c}
				e.b.Applier = applyFunc(func(q contract.ApplyRequest) (res contract.ApplyResult, err error) {
					cut := c.do("apply", func() error { res, err = real.Apply(e.ctx, q); return err })
					return res, cut
				})
				for i := 0; i < 12 && !e.get(id).State.Terminal(); i++ {
					e.b.Step(e.ctx)
					if n := e.tries("lift") - tries; n > 1 {
						t.Fatalf("cut at %d: the lift was changed over %d times", at, n)
					}
					if c.gone() != nil {
						e.b.Store, e.b.WS = e.st, e.ws
						e.serve(false)
						e.h.well = true
						e.starts()()
						c, tries = &cutter{}, 0
					}
				}
				hit := c.at > 0 && c.n >= c.at || how == "died after" && c.at == 0
				// An apply that says that it failed is a result like any other.
				end := store.Applied
				if how != "died after" && c.at > 0 && len(c.what) >= at && c.what[at-1] == "apply" {
					end = store.ApplyFailed
				}
				if r := e.want(id, end); r.Again != nil || r.Results != 2 || len(r.Apply.Units) != 2 {
					t.Fatalf("cut at %d: %+v", at, r)
				}
				if !hit && at < 2 {
					t.Fatalf("only %d places: %v", at, c.what)
				}
				return hit
			})
		}
	}
}

// The card offers it to a person at the front page only, with what is needed for the click. A
// marker that an older Cuttle saved is shown in the one place.
func TestTheCardOffersToTryAChangeAgain(t *testing.T) {
	e, _, id := failed(t)
	s := e.service()
	d, err := s.Get(e.ctx, front, id)
	e.ok(err)
	if !slices.Contains(d.Can, api.CanApplyAgain) || d.ApplyAgain == nil || d.ApplyAgain.Result != 1 {
		t.Fatalf("%v %+v", d.Can, d.ApplyAgain)
	}
	if a, err := s.Get(e.ctx, agent, id); err != nil || a.ApplyAgain != nil || len(a.Can) != 0 {
		t.Errorf("an agent: %v %+v, %v", a.Can, a.ApplyAgain, err)
	}
	if _, err := s.ApplyAgain(e.ctx, agent, id, api.ApplyAgainBody{Result: &d.ApplyAgain.Result}); code(err) != api.CodeForbidden {
		t.Errorf("an agent's click: %v", err)
	}
	if d, err = s.ApplyAgain(e.ctx, front, id, api.ApplyAgainBody{Result: &d.ApplyAgain.Result}); err != nil || d.Again == nil || d.ApplyAgain != nil {
		t.Errorf("the click: %v %+v", err, d.Again)
	}
	if _, err := s.Revert(e.ctx, front, id, api.RevertBody{}); code(err) != api.CodeWrongState {
		t.Errorf("a revert meanwhile: %v", err)
	}
	at := time.Now()
	old := store.Request{State: store.Applying, Decision: &store.Decision{Kind: store.Approve, ApplyNow: &store.ApplyNow{AppliedAt: &at, Again: &store.Again{By: "ben"}}}}
	if d := s.bare(front, old); d.Again == nil || d.Again.By != "ben" || d.Decision.ApplyNow.Again != nil || old.Decision.ApplyNow.Again == nil {
		t.Errorf("an old marker: %+v", d.Again)
	}
}

// Cuttle ends in the middle of the try, and is started with a git server that it didn't have
// before. The start has made the try: what it came to is saved, whatever else has changed.
func TestATryThatTheStartMadeIsSaved(t *testing.T) {
	e, _, id := failed(t)
	e.ok(e.tryAgain(id))
	e.h.dies = true
	e.untilDeath(func() { e.b.Step(e.ctx) })
	fr := newFakeRemote()
	fr.remoteMain, _ = e.ws.Head(e.ctx)
	e.b.Remote = fr
	e.serve(false)
	e.h.well = true
	e.starts()()
	if r := e.ends(id, store.Applied); !r.Apply.AtStart || !r.Apply.OK {
		t.Errorf("%+v", r.Apply)
	}
}

// clickBetween has do happen right after the first read of a request.
type clickBetween struct {
	store.Store
	do func()
}

func (s *clickBetween) Get(id string) (store.Request, error) {
	r, err := s.Store.Get(id)
	if do := s.do; do != nil {
		s.do = nil
		do()
	}
	return r, err
}

// Of a click and a revert at the same moment, one is first and the other is refused.
func TestAClickAndARevertAtOnce(t *testing.T) {
	e, _, id := failed(t)
	s := e.service()
	e.b.clickMu.Lock() // the click has it
	reverted := make(chan error, 1)
	go func() { _, err := s.Revert(e.ctx, front, id, api.RevertBody{}); reverted <- err }()
	time.Sleep(100 * time.Millisecond) // it has read the request by now
	_, err := e.st.Transition(id, store.Applying, func(x *store.Request) error { x.Again = &store.Again{By: "ben"}; return nil })
	e.ok(err)
	e.b.clickMu.Unlock()
	if err := <-reverted; code(err) != api.CodeWrongState {
		t.Errorf("a revert after the click: %v", err)
	}
	e, _, id = failed(t)
	seen := e.get(id).Results
	e.b.Store = &clickBetween{e.st, func() { e.revert(id) }}
	if _, err := e.b.ApplyAgain(e.ctx, id, "ben", &seen); !refusedState(err) {
		t.Errorf("a click after the revert: %v", err)
	}
}

// A revert that never went ahead of the git server, and one that did and ended after its push,
// are tried again like any other change: nothing is pushed, and main isn't held.
func TestARevertThatHasEndedIsTriedAgain(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	for name, now := range map[string]*store.ApplyNow{"never ahead": nil, "ahead, then pushed": {By: "ana", At: at, AppliedAt: &at}} {
		for _, well := range []bool{true, false} {
			e, _, id := failed(t)
			fr := newFakeRemote()
			fr.remoteMain, _ = e.ws.Head(e.ctx)
			e.b.Remote = fr
			// The store lets only an approval change ApplyNow: written past that.
			_, err := e.st.Transition(id, store.Applying, func(x *store.Request) error {
				d := *x.Decision
				d.ApplyNow = now
				x.RevertOf, x.Remote, x.Decision, x.Again = "r-gone", &store.RemoteGate{MainPushed: true}, &d, &store.Again{By: "ana"}
				return nil
			})
			e.ok(err)
			_, err = e.st.Transition(id, store.ApplyFailed, func(x *store.Request) error { x.EndAgain(); return nil })
			e.ok(err)
			e.h.well = well
			e.ok(e.tryAgain(id))
			if r := e.get(id); holdsMain(r) || r.PushOwed() || r.GoesNow() || r.Ahead() || !r.AppliesAgain() {
				t.Errorf("%s: after the click: %+v", name, r.Remote)
			}
			e.one()
			end := store.ApplyFailed
			if well {
				end = store.Applied
			}
			r := e.want(id, end)
			if a := r.Decision.ApplyNow; r.Again != nil || r.Results != 3 || (a == nil) != (now == nil) || a != nil && !a.AppliedAt.Equal(at) || fr.count("pushmain") != 0 {
				t.Errorf("%s: %+v, the git server: %v", name, a, fr.log)
			}
		}
	}
}

// revertUnderLock files a revert of id when the click, which has its lock, reads the requests.
type revertUnderLock struct {
	store.Store
	b  *Builder
	do func()
}

func (s *revertUnderLock) List() ([]store.Request, error) {
	if s.b.clickMu.TryLock() {
		s.b.clickMu.Unlock()
	} else if do := s.do; do != nil {
		s.do = nil
		do()
	}
	return s.Store.List()
}

// The click looks for a revert once more under its lock: one that was filed since the offer was
// read is first.
func TestAClickAfterARevertThatItsOfferDidNotSee(t *testing.T) {
	e, _, id := failed(t)
	seen, filed := e.get(id).Results, false
	e.b.Store = &revertUnderLock{e.st, e.b, func() { filed = true; e.revert(id) }}
	if _, err := e.b.ApplyAgain(e.ctx, id, "ben", &seen); !refusedState(err) || !filed {
		t.Errorf("%v, filed %v", err, filed)
	}
	if r := e.want(id, store.ApplyFailed); r.Again != nil {
		t.Errorf("%+v", r.Again)
	}
}

// endsBefore has do happen between the click's read and its write.
type endsBefore struct {
	store.Store
	do func()
}

func (s *endsBefore) Update(id string, fn func(*store.Request) error) (store.Request, error) {
	if do := s.do; do != nil {
		s.do = nil
		do()
	}
	return s.Store.Update(id, fn)
}

// The push of a revert that is ahead gets through beside a click, and the revert ends by the
// result that the click names. A click on a request that has ended is another one: it is refused,
// as nothing would apply this one.
func TestAClickOnARevertThatEndsMeanwhile(t *testing.T) {
	e := notTaken(t)
	e.b.Store = &endsBefore{e.b.Store, func() {
		_, err := e.st.Transition(e.rv, store.ApplyFailed, func(x *store.Request) error { x.Remote.MainPushed = true; return nil })
		e.ok(err)
	}}
	if err := e.again(); !refusedState(err) {
		t.Errorf("the click: %v", err)
	}
	if r := e.want(e.rv, store.ApplyFailed); r.Again != nil || !r.CanApplyAgain() {
		t.Errorf("%+v", r.Again)
	}
}

// What the start came to is one click's result, also for a second click at the same time by the
// clock.
func TestAResultOfTheStartIsTakenOnce(t *testing.T) {
	e, _, id := failed(t)
	at := time.Now()
	e.b.Now = func() time.Time { return at }
	e.ok(e.tryAgain(id))
	e.h.dies = true
	e.untilDeath(func() { e.b.Step(e.ctx) })
	e.serve(false)
	e.starts()()
	if r := e.ends(id, store.ApplyFailed); !r.Apply.AtStart || r.Results != 2 {
		t.Fatalf("%+v", r.Apply)
	}
	n := e.tries("lift")
	e.h.well = true
	e.ok(e.tryAgain(id))
	if r := e.ends(id, store.Applied); r.Apply.AtStart || e.tries("lift") != n+1 {
		t.Errorf("the second click: %+v, tries %d, before %d", r.Apply, e.tries("lift"), n)
	}
}

func TestAResultIsKeptUntilItsOwnRequestHasOne(t *testing.T) {
	b := &Builder{unsaved: &startApply{id: "r-1"}, startApply: &startApply{id: "r-1"}}
	if b.saved("r-2"); b.unsaved == nil || b.startApply == nil {
		t.Error("another request's took it away")
	}
	if b.saved("r-1"); b.unsaved != nil || b.startApply != nil {
		t.Error("it is still kept")
	}
}

// The step of a revert that went ahead, was pushed and is tried again keeps failing: it gives up
// as any other does, with the old result, and holds nothing back.
func TestATryAfterThePushGivesUp(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	e, good, id := failed(t)
	fr := newFakeRemote()
	fr.remoteMain, _ = e.ws.Head(e.ctx)
	e.b.Remote = fr
	_, err := e.st.Transition(id, store.Applying, func(x *store.Request) error {
		d := *x.Decision
		d.ApplyNow = &store.ApplyNow{By: "ana", At: at, AppliedAt: &at}
		x.RevertOf, x.Remote, x.Decision, x.Again = "r-gone", &store.RemoteGate{MainPushed: true}, &d, &store.Again{By: "ana"}
		return nil
	})
	e.ok(err)
	ws := e.b.WS
	e.b.WS = noDiff{ws}
	for range MaxErrors {
		e.b.Step(e.ctx)
	}
	if r := e.want(id, store.ApplyFailed); r.Again != nil || r.Results != 2 || len(r.Apply.Units) != 2 || r.Apply.Units[0].Commit != good || !e.offered(id) {
		t.Errorf("%+v", r.Apply)
	}
}

// neverTried has the result of id say that the lift was never started on it: that it wasn't
// stopped for it, or, at a start, that there was no copy.
func (e *crashEnv) neverTried(id string, atStart bool) {
	e.t.Helper()
	_, err := e.st.Update(id, func(x *store.Request) error {
		u := &x.Apply.Units[0]
		u.Untouched, u.NotTried, u.Error = !atStart, atStart, "no room"
		u.PutBack = []contract.UndoneLine{{Kind: contract.PutNoStart, Names: []string{"SP"}}}
		return nil
	})
	e.ok(err)
}

// After a change that the lift didn't take, starts leave it on what it ran. The click still has
// the change tried, and a start that ends that try is the one that tries it.
func TestOnlyAClickTriesAFailedChangeAfterAStart(t *testing.T) {
	for _, cut := range []string{"", "in the try", "before the try"} {
		e, good, id := failed(t)
		bad := e.get(id).Merge
		for range 2 {
			e.serve(false)
			e.starts()()
			e.runs("a start", good, bad)
			if e.tries("lift") != 1 || e.last != good || !e.offered(id) {
				t.Fatalf("tries %v, last %q", e.h.got, e.last)
			}
		}
		if cut != "" {
			e.ok(e.tryAgain(id))
			if cut == "in the try" {
				e.h.dies = true
				e.untilDeath(func() { e.b.Step(e.ctx) })
			}
			e.serve(false)
			e.starts()()
			if r := e.ends(id, store.ApplyFailed); !r.Apply.AtStart || e.tries("lift") != 2 {
				t.Errorf("%s: the start after the click: %+v, tries %v", cut, r.Apply, e.h.got)
			}
			e.serve(false)
			e.starts()()
			if e.runs("the start after that", good, bad); e.tries("lift") != 1 {
				t.Errorf("the start after that: %v", e.h.got)
			}
		}
		e.h.well = true
		e.ok(e.tryAgain(id))
		e.ends(id, store.Applied)
		e.runs("the click", bad, bad)
		e.serve(false)
		e.h.well = true
		e.starts()()
		e.runs("the start after it worked", bad, bad)
	}
}

// Another version wrote what the lift has saved since its result: the old one can't start on
// that, so the change is tried once, with the way back.
func TestAStartWithAnothersValuesTriesTheChange(t *testing.T) {
	e, good, id := failed(t)
	e.wrote["lift"] = "another"
	for i, want := range []int{2, 1} { // the way back is the old version's start: it wrote them now
		e.serve(false)
		e.starts()()
		if e.runs("the start", good, e.get(id).Merge); e.tries("lift") != want {
			t.Errorf("start %d: %v", i, e.h.got)
		}
	}
}

// The lift wasn't stopped for the change, for want of room for a copy, say. The next start tries
// it, as the result said, and notes that it failed: the start after that doesn't.
func TestAStartTriesOnceWhatWasNeverTried(t *testing.T) {
	for name, down := range map[string]bool{"put back": false, "down after it": true, "no copy at a start": false} {
		e, good, id := failed(t)
		bad := e.get(id).Merge
		e.neverTried(id, name == "no copy at a start")
		was := e.get(id)
		e.serve(false)
		tell := e.starts()
		if e.runs(name, good, bad); e.tries("lift") != 2 {
			t.Fatalf("%s: the first start: %v", name, e.h.got)
		}
		if down {
			e.b.Started(StartPlan{Commit: bad, Back: map[string]string{"lift": good}, failed: &was, untried: map[string]bool{"lift": true}},
				contract.ApplyResult{Commit: bad, Units: []contract.UnitApply{{Unit: "lift", Action: contract.ActionStart, Error: "neither"}, {Unit: "tank", OK: true, Commit: bad}}})
		} else {
			tell()
		}
		r := e.want(id, store.ApplyFailed)
		if u := r.Apply.Units; len(u) != 2 || u[0].Untouched || u[0].OK || u[0].RolledBack == down || u[0].NotTried || u[0].Commit != good || len(u[0].PutBack) != 1 || !reflect.DeepEqual(u[1], was.Apply.Units[1]) || r.Results != was.Results+1 {
			t.Errorf("%s: the result: %+v", name, r.Apply)
		}
		if n := strings.Count(e.saidOf(), "later starts don't try it again"); n != 1 {
			t.Errorf("%s: said %d times", name, n)
		}
		stale := was.Results
		if _, err := e.b.ApplyAgain(e.ctx, id, "ben", &stale); !refusedState(err) {
			t.Errorf("%s: a click on the old card: %v", name, err)
		}
		for range 2 {
			e.serve(false)
			e.starts()()
			if e.runs(name, good, bad); e.tries("lift") != 1 {
				t.Errorf("%s: a later start: %v", name, e.h.got)
			}
		}
	}
	// It runs it now: the change is on the plant, and nothing is noted as failed.
	e, _, id := failed(t)
	e.neverTried(id, false)
	n := e.get(id).Results
	e.serve(false)
	e.h.well = true
	e.starts()()
	if r := e.get(id); e.h.runs["lift"] != r.Merge || r.Results != n || e.offered(id) {
		t.Errorf("well: runs %v, %+v", e.h.runs, r.Apply)
	}
	// There was no room at the start either: the next one tries it.
	e, good, id := failed(t)
	e.neverTried(id, false)
	was := e.get(id)
	e.b.Started(StartPlan{Commit: was.Merge, Back: map[string]string{"lift": good}, failed: &was, untried: map[string]bool{"lift": true}},
		contract.ApplyResult{Commit: was.Merge, Units: []contract.UnitApply{{Unit: "lift", Commit: good, RolledBack: true, NotTried: true}}})
	if r := e.get(id); r.Results != was.Results || !r.Apply.Units[0].Untouched {
		t.Errorf("no room at the start: %+v", r.Apply)
	}
	// The outcome can't be saved: the start after that tries once more.
	e, good, id = failed(t)
	e.neverTried(id, false)
	e.serve(false)
	real := e.b.Store
	e.b.Store = noUpdate{real}
	e.starts()()
	e.serve(false)
	e.b.Store = real
	e.starts()()
	if e.runs("not saved", good, e.get(id).Merge); e.tries("lift") != 2 || e.get(id).Apply.Units[0].Untouched {
		t.Errorf("not saved: %v", e.h.got)
	}
}

type noUpdate struct{ store.Store }

func (noUpdate) Update(string, func(*store.Request) error) (store.Request, error) {
	return store.Request{}, errDisk
}

// The change failed on the lift, and the click after that didn't get to try it, as there was no
// room. The next start tries it, once.
func TestAStartAfterAClickThatTriedNothing(t *testing.T) {
	e, good, id := failed(t)
	bad := e.get(id).Merge
	real := e.b.Applier
	e.b.Applier = applyFunc(func(q contract.ApplyRequest) (contract.ApplyResult, error) {
		return contract.ApplyResult{Commit: bad, Units: []contract.UnitApply{{Unit: "lift", Action: contract.ActionRestart, Commit: good, RolledBack: true, Untouched: true, Error: "no room"},
			{Unit: "tank", Action: contract.ActionNone, OK: true, Commit: bad}}}, nil
	})
	e.ok(e.tryAgain(id))
	if r := e.ends(id, store.ApplyFailed); !r.Apply.Units[0].Untouched {
		t.Fatalf("%+v", r.Apply)
	}
	e.b.Applier = real
	for i, want := range []int{2, 1, 1} {
		e.serve(false)
		e.starts()()
		if e.runs("a start", good, bad); e.tries("lift") != want {
			t.Errorf("start %d: %v, want %d", i, e.h.got, want)
		}
	}
}

// Cuttle ended in a click's try, and at the start neither version ran on the lift. The result
// names the old one still, so the next start knows what to start.
func TestAResultOfAStartNamesTheOldVersionOfAUnitThatIsDown(t *testing.T) {
	e, good, id := failed(t)
	bad := e.get(id).Merge
	e.ok(e.tryAgain(id))
	e.serve(false)
	r := e.get(id)
	e.h.runs["tank"] = bad
	e.b.Started(StartPlan{Commit: bad, Back: map[string]string{"lift": good}, cut: &r, failed: &r},
		contract.ApplyResult{Commit: bad, Units: []contract.UnitApply{{Unit: "lift", Action: contract.ActionStart, Error: "neither"}, {Unit: "tank", OK: true, Commit: bad}}})
	if r = e.ends(id, store.ApplyFailed); !r.Apply.AtStart || r.Apply.Units[0].Commit != good {
		t.Fatalf("%+v", r.Apply)
	}
	e.serve(false)
	e.wrote["lift"] = good
	e.starts()()
	if e.runs("the next start", good, bad); e.tries("lift") != 1 {
		t.Errorf("%v", e.h.got)
	}
}

// The lift is down, as neither version ran at a start, and a click or the next change doesn't bring
// it up either. The result still names the version that it ran last, so later starts find that.
func TestAUnitThatIsDownKeepsItsOldVersion(t *testing.T) {
	for _, how := range []string{"a click", "the next change"} {
		// A failed version that started wrote the saved values: one start tries it, with the way back.
		for fails, tries := range map[string][]int{"it doesn't start": {1, 1}, "it isn't healthy": {2, 1}} {
			t.Run(how+", "+fails, func(t *testing.T) {
				e, good, id := failed(t)
				bad := e.get(id).Merge
				e.serve(false)
				e.h.dead = true
				e.starts()()
				if _, runs := e.h.runs["lift"]; runs || e.get(id).Apply.Units[0].Commit != good {
					t.Fatalf("runs %v, %+v", e.h.runs, e.get(id).Apply)
				}
				e.h.dead = fails == "it doesn't start"
				head := bad
				if how == "a click" {
					e.ok(e.tryAgain(id))
				} else {
					id = e.inReview(map[string]string{"units/tank/programs/y.st": "y"})
					e.ok(e.approve(id))
				}
				r := e.ends(id, store.ApplyFailed)
				if head = r.Merge; r.Apply.AtStart || r.Apply.Units[0].OK || r.Apply.Units[0].RolledBack || r.Apply.Units[0].Commit != good {
					t.Errorf("the result: %+v", r.Apply)
				}
				// It is still down for everybody who asks.
				o, err := e.b.AgainOffer(e.ctx, r)
				if err != nil || o == nil || o.Units[0].Commit != "" || o.Units[0].Has {
					t.Errorf("the offer: %+v %v", o, err)
				}
				if _, runs := e.h.runs["lift"]; runs {
					t.Errorf("runs %v", e.h.runs)
				}
				for i, want := range tries {
					e.serve(false)
					e.starts()()
					if e.runs("a start", good, head); e.tries("lift") != want {
						t.Errorf("start %d: %v, want %d", i, e.h.got, want)
					}
				}
			})
		}
	}
}

// What a unit that is down ran last is never the version that just failed, and nothing is said
// of one that never ran, or of a line that names a version.
func TestWhatADownUnitRanLast(t *testing.T) {
	line := func(c string, ok bool) *contract.ApplyResult {
		return &contract.ApplyResult{Commit: "m2", Units: []contract.UnitApply{{Unit: "lift", OK: ok, Commit: c}}}
	}
	for name, c := range map[string]struct {
		res, old  *contract.ApplyResult
		ran, want string
	}{
		"it ran":                      {line("", false), nil, "m1", "m1"},
		"it never ran":                {line("", false), nil, "", ""},
		"the version that failed":     {line("", false), nil, "m2", ""},
		"and the click's old line":    {line("", false), line("m1", false), "m2", "m1"},
		"only the old line knows":     {line("", false), line("m1", false), "", "m1"},
		"the old line has the failed": {line("", false), line("m2", true), "", ""},
		"taken off":                   {line("", true), nil, "m1", ""},
		"put back":                    {line("m0", false), nil, "m1", "m0"},
	} {
		b := &Builder{Ran: func(string) string { return c.ran }}
		given := c.res.Units
		b.nameLast(c.res, c.old)
		if c.res.Units[0].Commit != c.want || c.want == "m1" && given[0].Commit != "" {
			t.Errorf("%s: %q, want %q; the given %+v", name, c.res.Units[0].Commit, c.want, given)
		}
	}
}

// The request got another result meanwhile: what the start came to isn't written over that.
func TestAStartWritesNothingOverANewerResult(t *testing.T) {
	e, _, id := failed(t)
	e.neverTried(id, false)
	e.serve(false)
	tell := e.starts()
	_, err := e.st.Update(id, func(x *store.Request) error { x.Results++; return nil })
	e.ok(err)
	was := e.get(id)
	tell()
	if r := e.get(id); e.tries("lift") != 2 || r.Results != was.Results || !reflect.DeepEqual(r.Apply, was.Apply) {
		t.Errorf("results %d, before %d; %+v", r.Results, was.Results, r.Apply)
	}
}

// What each unit runs of a change that didn't get onto all of them stands on the card also where
// it can't be tried again, and only for a person. Where nobody can say what runs, nothing does.
func TestTheCardSaysWhatRunsWithoutTheOffer(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(e *crashEnv, id string)
		lift string // what lift runs: "good", or "" for down
	}{
		"failed":                  {func(*crashEnv, string) {}, "good"},
		"a revert of it is open":  {func(e *crashEnv, id string) { e.revert(id) }, "good"},
		"a newer change is on it": {func(e *crashEnv, _ string) { e.merged() }, "good"},
		"the unit is down":        {func(e *crashEnv, _ string) { delete(e.h.runs, "lift") }, ""},
	} {
		e, good, id := failed(t)
		c.do(e, id)
		d, err := e.service().Get(e.ctx, front, id)
		e.ok(err)
		want := c.lift
		if want == "good" {
			want = good
		}
		if len(d.ApplyRuns) != 2 || d.ApplyRuns[0] != (api.AgainUnit{Unit: "lift", Commit: want}) || !d.ApplyRuns[1].Has {
			t.Errorf("%s: %+v", name, d.ApplyRuns)
		}
		if offered := d.ApplyAgain != nil; offered != (name == "failed" || name == "the unit is down") {
			t.Errorf("%s: offered %v", name, offered)
		}
		if a, err := e.service().Get(e.ctx, agent, id); err != nil || a.ApplyRuns != nil {
			t.Errorf("%s, an agent: %+v, %v", name, a.ApplyRuns, err)
		}
	}
	e, _, id := failed(t)
	for name, runs := range map[string]func(string) (map[string]string, error){
		"nobody knows": nil,
		"it is unread": func(string) (map[string]string, error) { return nil, errors.New("no system.yaml") },
	} {
		e.b.Runs = runs
		d, err := e.service().Get(e.ctx, front, id)
		e.ok(err)
		if d.ApplyRuns != nil {
			t.Errorf("%s: %+v", name, d.ApplyRuns)
		}
	}
	// While it is being put there again, the card shows the try before and says so.
	e, _, id = failed(t)
	e.ok(e.tryAgain(id))
	if d, err := e.service().Get(e.ctx, front, id); err != nil || d.ApplyRuns != nil {
		t.Errorf("during a try: %+v, %v", d.ApplyRuns, err)
	}
}
