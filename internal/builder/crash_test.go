package builder

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// frail is a host whose lift isn't healthy on a commit with a sick program. As on the real
// host, no unit takes a program while it runs.
type frail struct {
	*units
	dies bool // Cuttle ends the first time that it finds the lift sick
	well bool // it isn't sick any more
	dead bool // the lift doesn't start, on any commit
	ends bool // Cuttle is told to stop while it finds the lift sick
	over bool
}

func (f *frail) Ending() bool { return f.over }

func (f *frail) Start(ctx context.Context, unit, c string) error {
	if f.dead && unit == "lift" {
		f.got[unit] = append(f.got[unit], "started")
		return errors.New("it doesn't start")
	}
	return f.units.Start(ctx, unit, c)
}

func (f *frail) Activate(context.Context, string, string) error { return reconcile.ErrNotActivatable }
func (f *frail) Health(_ context.Context, unit string) error {
	f.ws.mu.Lock()
	sick := !f.well && unit == "lift" && strings.Contains(f.ws.commits[f.runs[unit]].files["units/lift/programs/main.st"], "sick")
	f.ws.mu.Unlock()
	if sick && f.dies {
		runtime.Goexit() // nothing after this line runs, as after a kill: no roll-back, no result
	}
	if sick {
		f.over = f.ends
		return errors.New("no scans")
	}
	return nil
}

// crashEnv is one Cuttle after another on the same store, main and saved values.
type crashEnv struct {
	*orderEnv
	h    *frail
	last string // instance.Instance notes this one after an apply that is OK everywhere
	say  []string
	// wrote is the version that each unit was started on last, which outlives a Cuttle.
	wrote map[string]string
}

func (e *crashEnv) hasWritten(unit, commit string) bool { return e.wrote[unit] == commit }

// serve is a new Cuttle, on a machine where nothing runs.
func (e *crashEnv) serve(dies bool) {
	old := e.b
	if e.wrote == nil {
		e.wrote = map[string]string{}
	}
	e.h = &frail{units: &units{runs: map[string]string{}, ws: e.ws, got: map[string][]string{}, wrote: e.wrote}, dies: dies}
	rec := &reconcile.Reconciler{Host: e.h, Instance: "dev-1", HealthWait: time.Millisecond, Changes: e.changes}
	e.b = &Builder{Store: old.Store, WS: old.WS, Remote: old.Remote, Gate: old.Gate, Twins: old.Twins, Sink: old.Sink, ContextBuilder: old.ContextBuilder,
		State: old.State, Attachments: old.Attachments, NautVersion: old.NautVersion, Timeout: old.Timeout, Now: old.Now,
		RemoteTimes: old.RemoteTimes, Runs: rec.Runs, Ran: rec.Ran, Wanted: rec.Wanted,
		Logf: func(f string, a ...any) { e.say = append(e.say, fmt.Sprintf(f, a...)) },
		Applier: applyFunc(func(q contract.ApplyRequest) (contract.ApplyResult, error) {
			res, err := rec.Apply(e.ctx, q)
			if err == nil && res.OK {
				e.last = q.Commit
			}
			return res, err
		})}
	e.b.init()
}

func (e *crashEnv) changes(ctx context.Context, from, to string) (map[string][]string, error) {
	d, err := e.ws.Diff(ctx, from, to)
	var ps []string
	for _, f := range d {
		ps = append(ps, f.Path)
	}
	return ChangedByUnit(ps), err
}

// starts is the start apply; tell is what cmd/cuttle does with it.
func (e *crashEnv) starts() (tell func()) {
	e.t.Helper()
	head, err := e.ws.Head(e.ctx)
	e.ok(err)
	p, err := Start{Remote: e.b.Remote, Head: head, Last: e.last, List: e.st.List, Merges: func() ([]Merge, error) { return e.ws.Merges(e.ctx, "") },
		Exists: func(c string) bool { return e.ws.commits[c] != nil }, Holds: e.ws.holds, Wants: func(string, string) bool { return true }, Wrote: e.hasWritten,
		Units: func(string) ([]string, error) { return []string{"lift", "tank"}, nil }, Logf: e.t.Logf}.Plan(e.ctx)
	e.ok(err)
	var res contract.ApplyResult
	e.untilDeath(func() { res, err = e.b.Applier.Apply(e.ctx, p.Request()) })
	e.ok(err)
	return func() { e.b.Started(p, res); e.ok(e.b.Recover(e.ctx)) }
}

func (e *crashEnv) untilDeath(f func()) {
	ended := make(chan struct{})
	go func() { defer close(ended); f() }()
	<-ended
}

func (e *crashEnv) ends(id string, s store.State) store.Request {
	e.t.Helper()
	for i := 0; i < 8 && !e.get(id).State.Terminal(); i++ {
		e.b.Step(e.ctx)
	}
	return e.want(id, s)
}

func (e *crashEnv) runs(when, lift, tank string) {
	e.t.Helper()
	if want := map[string]string{"lift": lift, "tank": tank}; !maps.Equal(e.h.runs, want) {
		e.t.Errorf("%s: runs %v, want %v", when, e.h.runs, want)
	}
}

func (e *crashEnv) tries(unit string) (n int) {
	for _, g := range e.h.got[unit] {
		if g == "started" {
			n++
		}
	}
	return n
}

var both = map[string]string{"units/lift/programs/main.st": "sick", "units/tank/programs/x.st": "x"}

// crashed is a plant that ran good everywhere when Cuttle ended in the health wait of id,
// which changes both units, and which the lift can't run.
func crashed(t *testing.T, change map[string]string) (e *crashEnv, good, id string) {
	e = &crashEnv{orderEnv: orderSetup(t)}
	e.serve(true)
	e.starts()()
	good = e.get(e.onPlant(lift("good"))).Merge
	if e.runs("before the change", good, good); e.last != good {
		t.Fatalf("last %q", e.last)
	}
	id = e.inReview(change)
	e.ok(e.approve(id))
	e.untilDeath(func() { e.b.Step(e.ctx) })
	if r := e.want(id, store.Applying); r.Apply != nil || e.h.runs["lift"] != r.Merge {
		t.Fatalf("it died in the health wait: %+v, runs %v", r.Apply, e.h.runs)
	}
	return e, good, id
}

// Cuttle dies while it waits for a changed unit to become healthy, and the unit never does.
// The next start puts the unit back on what it ran before, as Cuttle would have done, and that
// is the change's result: the unit isn't stopped for one more try.
func TestADeathInTheHealthWaitLeavesNoUnitDown(t *testing.T) {
	e, good, id := crashed(t, both)
	bad := e.get(id).Merge
	e.serve(false)
	tell := e.starts()
	e.runs("the start", good, bad)
	tell()
	r := e.ends(id, store.ApplyFailed)
	e.runs("after the change's end", good, bad)
	if e.tries("lift") != 2 || e.tries("tank") != 1 { // the change and the way back
		t.Errorf("tries: %v", e.h.got)
	}
	if a := r.Apply; !a.AtStart || a.Commit != bad || len(a.Units) != 2 || !a.Units[0].RolledBack || a.Units[0].Commit != good || !a.Units[1].OK {
		t.Errorf("the result: %+v", r.Apply)
	}
	log := strings.Join(e.say, "\n")
	if !strings.Contains(log, "lift runs "+good+", as before the change") || !strings.Contains(log, "This result is from the start after that") {
		t.Errorf("the log: %s", log)
	}
	// The start after that goes by the saved result.
	e.serve(false)
	e.starts()()
	e.runs("the start after that", good, bad)
}

// It dies again, in the start or after it, before anything is saved: the next one is as the first.
func TestASecondDeathChangesNothing(t *testing.T) {
	for _, inTheStart := range []bool{true, false} {
		e, good, id := crashed(t, both)
		e.serve(inTheStart)
		e.starts() // and nobody is told
		if r := e.want(id, store.Applying); r.Apply != nil {
			t.Fatalf("saved: %+v", r.Apply)
		}
		e.serve(false)
		e.starts()()
		if r := e.ends(id, store.ApplyFailed); !r.Apply.AtStart {
			t.Errorf("the result: %+v", r.Apply)
		}
		e.runs("the second start", good, e.get(id).Merge)
	}
}

// The unit can run it after all: the start's result is the change's, and all is well.
func TestAStartThatIsOKEndsTheApply(t *testing.T) {
	e, _, id := crashed(t, both)
	e.serve(false)
	e.h.well = true
	e.starts()()
	r := e.ends(id, store.Applied)
	if !r.Apply.AtStart || !r.Apply.OK || e.last != r.Merge || e.tries("lift") != 1 {
		t.Errorf("%+v, last %q, %v", r.Apply, e.last, e.h.got)
	}
	e.runs("then", r.Merge, r.Merge)
}

// A start's result is the change's only if it says of every unit what it runs now. When a
// unit is down, or what should run isn't known, the change is applied as ever.
func TestAStartThatLeftAUnitDownIsNoResult(t *testing.T) {
	for _, what := range []string{"down", "not known"} {
		e, _, id := crashed(t, both)
		e.serve(false)
		if what == "down" {
			e.last = "" // and no record of the merge before
			e.ok(e.forget(id))
		} else {
			e.b.Runs = func(string) (map[string]string, error) { return nil, errors.New("no system.yaml") }
		}
		e.starts()()
		if r := e.ends(id, store.ApplyFailed); r.Apply.AtStart {
			t.Errorf("%s: %+v", what, r.Apply)
		}
	}
}

// What was decided before Cuttle ended goes on after the start: a second change is applied on
// what the start left, and brings the lift forward; a withdrawn one leaves its record on main,
// above the merge, so the start isn't that merge's apply. The unit still finds its way back.
func TestOthersGoOnAfterACutApply(t *testing.T) {
	e, good, id := crashed(t, both)
	e.serve(false)
	next := e.checked(lift("better"))
	e.starts()()
	e.ends(id, store.ApplyFailed)
	e.runs("the cut one's end", good, e.get(id).Merge)
	for i := 0; i < 8 && e.get(next).State != store.Review; i++ {
		e.b.Step(e.ctx)
	}
	e.want(next, store.Review)
	e.ok(e.approve(next))
	r := e.ends(next, store.Applied)
	if r.Apply.AtStart {
		t.Errorf("the second one took the start's result: %+v", r.Apply)
	}
	e.runs("the second one", r.Merge, r.Merge)

	e, good, id = crashed(t, both)
	head, _ := e.ws.Head(e.ctx)
	_, err := e.ws.Record(e.ctx, MergeSpec{ID: "r-withdrawn", Onto: head, Record: Record(store.Request{ID: "r-withdrawn"}), Message: "Withdrawn"})
	e.ok(err)
	e.serve(false)
	tell := e.starts()
	head, _ = e.ws.Head(e.ctx)
	e.runs("with a record on top", good, head)
	tell()
	if r := e.ends(id, store.ApplyFailed); r.Apply.AtStart {
		t.Errorf("the start ran another commit: %+v", r.Apply)
	}
	if e.h.runs["lift"] != good {
		t.Errorf("then: %v", e.h.runs)
	}
}

// The result is the request's for the apply that was cut off, not for a click after the start.
func TestAClickAfterTheStartIsAppliedAnew(t *testing.T) {
	at := time.Unix(100, 0)
	click := func(again *store.Again) store.Request {
		return store.Request{ID: "r-1", Merge: "m1", State: store.Applying, Decision: &store.Decision{Kind: store.Approve,
			ApplyNow: &store.ApplyNow{AppliedAt: &at, Again: again}}}
	}
	first := click(&store.Again{At: at})
	b := &Builder{startApply: &startApply{id: "r-1", again: againAt(first), res: contract.ApplyResult{Commit: "m1"}}}
	for range 2 { // a save that failed asks for it again
		if res := startResult(b, first); res == nil || !res.AtStart {
			t.Fatalf("the click that the start answered: %+v", res)
		}
	}
	if startResult(b, click(&store.Again{At: at.Add(time.Minute)})) != nil || startResult(b, first) != nil {
		t.Error("a later click has the start's result, or that is still kept")
	}
	b.startApply = &startApply{id: "r-1", res: contract.ApplyResult{Commit: "m1"}}
	if startResult(b, store.Request{ID: "r-2", Merge: "m1"}) != nil || b.startApply != nil {
		t.Error("another request has it")
	}
	b.startApply = &startApply{id: "r-1", res: contract.ApplyResult{Commit: "m1"}}
	if startResult(b, store.Request{ID: "r-1", Merge: "m2"}) != nil {
		t.Error("another merge has it")
	}
}

// What a unit goes back to when the newest merge's apply was cut off.
func TestTheWayBackFromACutApply(t *testing.T) {
	cut := func(i int, remote *bool) store.Request {
		r := done(i, remote)
		r.State, r.Apply = store.Applying, nil
		return r
	}
	now := cut(2, &no) // a revert that goes onto the plant before its push
	now.RevertOf, now.Decision = "r-1", &store.Decision{Kind: store.Approve, ApplyNow: &store.ApplyNow{}}
	ahead := now // it went there, and only its push is owed
	ahead.Apply, ahead.Decision = done(2, nil).Apply, &store.Decision{Kind: store.Approve, ApplyNow: &store.ApplyNow{AppliedAt: &time.Time{}}}
	again := half(now, "m1") // and once more, for the tank
	again.State, again.Decision = store.Applying, &store.Decision{Kind: store.Approve, ApplyNow: &store.ApplyNow{AppliedAt: &time.Time{}, Again: &store.Again{}}}
	lost := done(2, nil)
	lost.Apply = nil
	down := done(2, nil)
	down.State = store.ApplyFailed
	down.Apply = &contract.ApplyResult{Commit: "m2", Units: []contract.UnitApply{{Unit: "lift", OK: true, Commit: "m2"}, {Unit: "tank", Error: "no"}}}
	all := func(c string) map[string]string { return map[string]string{"lift": c, "tank": c} }
	for name, c := range map[string]struct {
		h    history
		want map[string]string
		cut  bool
	}{
		"by the result below":            {history{n: 2, reqs: []store.Request{done(1, nil), cut(2, nil)}}, all("m1"), true},
		"by the last that ran":           {history{n: 2, reqs: []store.Request{cut(2, nil)}, last: "m1"}, all("m1"), true},
		"nobody knows":                   {history{n: 2, reqs: []store.Request{cut(2, nil)}}, nil, true},
		"pushed":                         {history{n: 2, reqs: []store.Request{done(1, &yes), cut(2, &yes)}, last: "m1", remote: asked{held: "m2"}}, all("m1"), true},
		"before its push":                {history{n: 2, reqs: []store.Request{done(1, &yes), now}, last: "m1", remote: asked{held: "m1"}}, all("m1"), true},
		"one was put back below":         {history{n: 3, reqs: []store.Request{done(1, nil), half(done(2, nil), "m1"), cut(3, nil)}, last: "m1"}, map[string]string{"lift": "m2", "tank": "m1"}, true},
		"and a start ran that later":     {history{n: 3, reqs: []store.Request{done(1, nil), half(done(2, nil), "m1"), cut(3, nil)}, last: "m2"}, all("m2"), true},
		"one was down below":             {history{n: 3, reqs: []store.Request{done(1, nil), down, cut(3, nil)}, last: "m1"}, map[string]string{"lift": "m2"}, true},
		"one below changed nothing":      {history{n: 3, reqs: []store.Request{done(1, nil), nothing(2), cut(3, nil)}}, all("m1"), true},
		"the one below has no result":    {history{n: 3, reqs: []store.Request{done(1, nil), lost, cut(3, nil)}, last: "m1"}, nil, true},
		"but it all ran":                 {history{n: 3, reqs: []store.Request{done(1, nil), lost, cut(3, nil)}, last: "m2"}, all("m2"), true},
		"it all ran, only not saved":     {history{n: 2, reqs: []store.Request{done(1, nil), cut(2, nil)}, last: "m2"}, all("m1"), true},
		"it all ran, and nothing below":  {history{n: 2, reqs: []store.Request{cut(2, nil)}, last: "m2"}, nil, true},
		"a record on top, and all ran":   {history{n: 3, reqs: []store.Request{done(1, nil), cut(2, nil)}, last: "m3"}, all("m1"), false},
		"a record on top":                {history{n: 3, reqs: []store.Request{done(1, nil), cut(2, nil)}, last: "m1"}, all("m1"), false},
		"a record on top, and it ran":    {history{n: 3, reqs: []store.Request{done(1, nil), cut(2, nil)}, last: "m2"}, all("m2"), false},
		"the last is above the start":    {history{n: 3, reqs: []store.Request{done(1, &yes), cut(2, &yes)}, last: "m3", remote: asked{held: "m2"}}, all("m1"), true},
		"ahead of its push":              {history{n: 2, reqs: []store.Request{done(1, &yes), ahead}, remote: asked{held: "m1"}}, nil, false},
		"sent there once more":           {history{n: 2, reqs: []store.Request{done(1, &yes), again}, remote: asked{held: "m1"}}, map[string]string{"tank": "m1"}, true},
		"its push waits":                 {history{n: 2, reqs: []store.Request{done(1, nil), waiting(2)}, last: "m1"}, nil, false},
		"it ended with no result":        {history{n: 2, reqs: []store.Request{done(1, nil), lost}, last: "m1"}, nil, false},
		"last isn't on main":             {history{n: 2, reqs: []store.Request{cut(2, nil)}, last: "x"}, nil, true},
		"the tank isn't in the last one": {history{n: 2, reqs: []store.Request{cut(2, nil)}, last: "m1", wants: func(_, u string) bool { return u == "lift" }}, map[string]string{"lift": "m1"}, true},
	} {
		h := c.h
		h.t = t
		if p := h.must(); !maps.Equal(p.Back, c.want) || (p.cut != nil) != c.cut {
			t.Errorf("%s: back %v, want %v; cut %v", name, p.Back, c.want, p.cut != nil)
		}
	}
}

func startResult(b *Builder, r store.Request) *contract.ApplyResult {
	res, _ := b.byStart(r)
	return res
}

// A save that fails is tried again; whose result it is stands in the activity once.
func TestTheStartsResultIsToldOnce(t *testing.T) {
	b := &Builder{startApply: &startApply{id: "r-1", res: contract.ApplyResult{Commit: "m1"}}}
	for i := range 3 {
		if res, first := b.byStart(store.Request{ID: "r-1", Merge: "m1"}); res == nil || first != (i == 0) {
			t.Errorf("try %d: %+v, first %v", i, res, first)
		}
	}
}

// Which units the last good commit had can't be read: the log says why nothing goes back.
func TestNoWayBackIsLogged(t *testing.T) {
	r := done(2, nil)
	r.State, r.Apply = store.Applying, nil
	var said []string
	p, err := Start{Head: "m2", Last: "m1", List: func() ([]store.Request, error) { return []store.Request{r}, nil },
		Merges: func() ([]Merge, error) { return []Merge{{ID: "r-2", Commit: "m2"}, {ID: "r-1", Commit: "m1"}}, nil },
		Exists: func(string) bool { return true }, Holds: func(c, old string) bool { return c >= old }, Wants: func(string, string) bool { return true },
		Units: func(string) ([]string, error) { return nil, errors.New("system.yaml: no such file") },
		Logf:  func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) }}.Plan(t.Context())
	if err != nil || p.Back != nil || len(said) != 1 || !strings.Contains(said[0], "no such file") || !strings.Contains(said[0], "nothing to go back to") {
		t.Fatalf("%+v %v, said %q", p, err, said)
	}
}

// Cuttle is told to stop in the health wait. That is no result: the request stays applying,
// and the next start goes back and ends it.
func TestAStopInTheHealthWaitIsNoResult(t *testing.T) {
	e := &crashEnv{orderEnv: orderSetup(t)}
	e.serve(false)
	e.starts()()
	good := e.get(e.onPlant(lift("good"))).Merge
	e.h.ends = true
	id := e.inReview(both)
	e.ok(e.approve(id))
	e.b.Step(e.ctx)
	if r := e.want(id, store.Applying); r.Apply != nil {
		t.Fatalf("it has a result: %+v", r.Apply)
	}
	e.serve(false)
	e.starts()()
	if r := e.ends(id, store.ApplyFailed); r.Apply == nil || !r.Apply.AtStart {
		t.Fatalf("%+v", r.Apply)
	}
	e.runs("after the next start", good, e.get(id).Merge)
}

// Cuttle is told to stop when the apply has only begun: no unit was touched yet. That is no
// result either, whatever error comes of it, and whichever comes first, the error or the stop.
func TestAStopBeforeTheFirstUnitIsNoResult(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error // nil: what the reconciler says
		late time.Duration
	}{
		"system.yaml can't be read": {},
		"another error":             {err: errors.New("no")},
		"git went first":            {err: errors.New("git: exit -1"), late: 20 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			e := &crashEnv{orderEnv: orderSetup(t)}
			e.serve(false)
			e.starts()()
			good := e.get(e.onPlant(lift("good"))).Merge
			id := e.inReview(both)
			e.ok(e.approve(id))
			ctx, stop := context.WithCancel(e.ctx)
			defer stop()
			rec := &reconcile.Reconciler{Host: endedHost{e.h}, Instance: "dev-1", Changes: e.changes}
			e.b.Applier = applyFunc(func(q contract.ApplyRequest) (contract.ApplyResult, error) {
				if tc.late > 0 {
					time.AfterFunc(tc.late, stop)
				} else {
					stop()
				}
				if tc.err != nil {
					return contract.ApplyResult{}, tc.err
				}
				e.h.over = true
				return rec.Apply(e.ctx, q)
			})
			e.b.Step(ctx)
			if r := e.want(id, store.Applying); r.Apply != nil {
				t.Fatalf("it has a result: %+v", r.Apply)
			}
			e.serve(false)
			e.starts()()
			if r := e.ends(id, store.ApplyFailed); r.Apply == nil || !r.Apply.AtStart {
				t.Fatalf("%+v", r.Apply)
			}
			e.runs("after the next start", good, e.get(id).Merge)
		})
	}
}

// endedHost reads system.yaml as the real one does: not any more once Cuttle ends.
type endedHost struct{ *frail }

func (h endedHost) System(c string) (*system.System, error) {
	if h.over {
		return nil, fmt.Errorf("export %s: %w", c, context.Canceled)
	}
	return h.frail.System(c)
}

// forget is a store that lost what the merges below id did.
func (e *crashEnv) forget(id string) error {
	all, err := e.st.List()
	for _, r := range all {
		if r.ID != id && r.Apply != nil && err == nil {
			_, err = e.st.Update(r.ID, func(x *store.Request) error { x.Apply = nil; return nil })
		}
	}
	return err
}
