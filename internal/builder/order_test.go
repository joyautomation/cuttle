package builder

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

// orderGate is fakeGate, but a run of a held request blocks until it is stopped or
// let go, and it can have something left of an earlier run.
type orderGate struct {
	*fakeGate
	busy    atomic.Bool // something is left
	held    sync.Map    // request id → func(ctx) ([]store.GateStep, error), what the run does
	entered chan string
}

func (g *orderGate) Idle() bool { return !g.busy.Load() }

func (g *orderGate) Run(ctx context.Context, s GateSpec) ([]store.GateStep, error) {
	if f, ok := g.held.Load(s.RequestID); ok {
		g.entered <- s.RequestID
		return f.(func(context.Context) ([]store.GateStep, error))(ctx)
	}
	return g.fakeGate.Run(ctx, s)
}

// untilStopped is a run that ends when it is told to, with what a real one gives then.
func untilStopped(ctx context.Context) ([]store.GateStep, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type orderEnv struct {
	*env
	g *orderGate
}

func orderSetup(t *testing.T) *orderEnv { return withOrderGate(setup(t, editLift)) }

func withOrderGate(e *env) *orderEnv {
	g := &orderGate{fakeGate: e.gate, entered: make(chan string, 99)}
	e.b.Gate = g
	e.b.init()
	return &orderEnv{e, g}
}

// checked is a request whose round is over and whose checks are next.
func (e *orderEnv) checked(change map[string]string) string {
	e.t.Helper()
	head, _ := e.ws.Head(e.ctx)
	files := clone(e.ws.commits[head].files)
	for k, v := range change {
		files[k] = v
	}
	e.ws.mu.Lock()
	c := e.ws.put(head, files, "round", nil)
	e.ws.mu.Unlock()
	id := e.create("x", "lift")
	now := time.Now()
	if _, err := e.st.Transition(id, store.Working, func(x *store.Request) error {
		x.Base = head
		x.Rounds = []store.Round{{N: 1, Kind: store.RoundFirst, Agent: "fake", StartedAt: now, EndedAt: &now}}
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.Transition(id, store.Gating, func(x *store.Request) error {
		x.Latest().Commit, x.Latest().Tree = c, treeOf(files)
		x.Flags = Flags(*x, diffPaths(e.ws.commits[head].files, files), Ingested{}, *x.Latest(), nil)
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// inReview is a request whose checks passed.
func (e *orderEnv) inReview(change map[string]string) string {
	e.t.Helper()
	id := e.checked(change)
	e.one()
	e.want(id, store.Review)
	return id
}

func (e *orderEnv) onPlant(change map[string]string) string {
	e.t.Helper()
	id := e.inReview(change)
	e.ok(e.approve(id))
	e.one()
	e.want(id, store.Applied)
	return id
}

func (e *orderEnv) ok(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *orderEnv) one() {
	e.t.Helper()
	if did, err := e.b.Step(e.ctx); err != nil || !did {
		e.t.Fatalf("step: %v %v", did, err)
	}
}

func (e *orderEnv) revert(target string) string {
	e.t.Helper()
	r, err := e.st.CreateNew(store.Request{Title: "Revert", Text: "Revert", By: "ana", State: store.Queued, RevertOf: store.Reverts(target),
		Where: store.Where{Unit: "lift"}})
	e.ok(err)
	e.b.Wake()
	return r.ID
}

// during steps, and calls do while the gate runs for id. It gives what the step did.
func (e *orderEnv) during(id string, do func()) (bool, error) {
	e.t.Helper()
	type res struct {
		did bool
		err error
	}
	ch := make(chan res, 1)
	go func() { d, err := e.b.Step(e.ctx); ch <- res{d, err} }()
	select {
	case got := <-e.g.entered:
		if got != id {
			e.t.Fatalf("the gate runs for %s, not %s", got, id)
		}
	case r := <-ch:
		e.t.Fatalf("the step ended without a gate run for %s: %+v", id, r)
	case <-time.After(10 * time.Second):
		e.t.Fatal("no gate run")
	}
	do()
	select {
	case r := <-ch:
		return r.did, r.err
	case <-time.After(10 * time.Second):
		e.t.Fatal("the gate run wasn't stopped")
	}
	return false, nil
}

// stopped is a gate run for id that do, a click, stops: at once, not when the watcher
// looks by itself.
func (e *orderEnv) stopped(id string, do func()) {
	e.t.Helper()
	var clicked time.Time
	if did, err := e.during(id, func() { do(); clicked = time.Now() }); !did || err != nil {
		e.t.Fatalf("a stopped step: %v %v", did, err)
	}
	if d := time.Since(clicked); d > watchEvery/2 {
		e.t.Errorf("the stop took %v", d)
	}
	if e.b.errs[id] != 0 {
		e.t.Errorf("the stop counts as an error")
	}
}

var (
	pass = func(context.Context) ([]store.GateStep, error) { return []store.GateStep{{OK: true}}, nil }
	lift = func(v string) map[string]string { return map[string]string{"units/lift/programs/main.st": v} }
	over = func(v string) map[string]string { return map[string]string{"units/overview/hmi/src/page.svelte": v} }
)

// A revert stops the checks of another request, goes first, and the other's start
// again. Whatever the stopped run returned, nothing of it is kept.
func TestARevertStopsTheChecks(t *testing.T) {
	for name, end := range map[string]func() ([]store.GateStep, error){
		"stopped":          func() ([]store.GateStep, error) { return nil, context.Canceled },
		"a pass, too late": func() ([]store.GateStep, error) { return []store.GateStep{{OK: true}}, nil },
		"a fail, too late": func() ([]store.GateStep, error) { return []store.GateStep{{OK: false}}, nil },
		"a fault":          func() ([]store.GateStep, error) { return nil, errors.New("gate: start naut check: no") },
	} {
		t.Run(name, func(t *testing.T) {
			e := orderSetup(t)
			target := e.onPlant(lift("new"))
			x := e.checked(over("x"))
			e.g.held.Store(x, func(ctx context.Context) ([]store.GateStep, error) { <-ctx.Done(); return end() })
			var rv string
			e.stopped(x, func() { rv = e.revert(target) })
			if r := e.want(x, store.Gating); len(r.Latest().Gate) != 0 || len(r.Rounds) != 1 || r.Interrupted != 0 {
				t.Errorf("the stopped request: %+v", r)
			}
			e.one()
			e.want(rv, store.Review)
			e.ok(e.approve(rv))
			e.one()
			e.want(rv, store.Applied)
			e.g.held.Delete(x)
			e.one()
			e.want(x, store.Review)
			said := 0
			for _, ev := range e.sink.events {
				if ev.Kind == runnerapi.EventNote && strings.Contains(ev.Text, rv) && strings.Contains(ev.Text, "ana") {
					said++
				}
			}
			if said != 1 {
				t.Errorf("%d lines in the activity: %+v", said, e.sink.events)
			}
		})
	}
}

// Many stops never fail a request.
func TestStopsDoNotCount(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	x := e.checked(over("x"))
	e.g.held.Store(x, untilStopped)
	for range MaxErrors + 2 {
		var rv string
		e.stopped(x, func() { rv = e.revert(target) })
		e.one()
		e.want(rv, store.Review)
	}
	if r := e.want(x, store.Gating); r.Interrupted != 0 {
		t.Errorf("%d interruptions", r.Interrupted)
	}
}

// A re-check that was stopped leaves the request as it was approved. The next one
// starts from what was approved, so a change that main had too, and that the revert
// took out again, is still in what merges.
func TestAStoppedReCheckLosesNothing(t *testing.T) {
	e := orderSetup(t)
	both := lift("new")
	for k, v := range over("mine") {
		both[k] = v
	}
	x := e.inReview(both)
	other := e.inReview(lift("new")) // the same edit
	e.ok(e.approve(other))
	e.one()
	e.want(other, store.Applied)
	e.ok(e.approve(x)) // older than any revert below
	was := e.get(x)
	e.g.held.Store(x, untilStopped)
	var rv string
	same := func() {
		t.Helper()
		r := e.want(x, store.Approved)
		if len(r.Rounds) != 1 || r.Base != was.Base || r.Latest().Commit != was.Latest().Commit || r.Decision == nil || len(r.Latest().Gate) == 0 {
			t.Fatalf("not as it was approved: %+v", r)
		}
	}
	e.stopped(x, func() { rv = e.revert(other) })
	same()
	e.one()
	e.want(rv, store.Review)
	e.stopped(x, func() { e.ok(e.approve(rv)); e.b.Wake() })
	same()
	e.one()
	e.want(rv, store.Applied)
	e.g.held.Delete(x)
	e.one()
	r := e.want(x, store.Applied)
	if got := e.ws.file(r.Merge, "units/lift/programs/main.st"); got != "new" {
		t.Errorf("an approved change was lost: %q", got)
	}
	if got := e.ws.file(r.Merge, "units/overview/hmi/src/page.svelte"); got != "mine" {
		t.Errorf("the other one: %q", got)
	}
	if len(r.Rounds) != 2 || r.Latest().Kind != store.RoundRebase || len(r.Latest().Gate) == 0 {
		t.Errorf("rounds %+v", r.Rounds)
	}
}

// A re-check that fails is saved as a round of its own, not on the approved one.
func TestAFailedReCheckIsItsOwnRound(t *testing.T) {
	e := orderSetup(t)
	x := e.inReview(lift("new"))
	e.ok(e.approve(x))
	e.ws.commitOnMain(map[string]string{"units/lift/FAIL": "broken"})
	e.one()
	r := e.want(x, store.Review)
	head, _ := e.ws.Head(e.ctx)
	if len(r.Rounds) != 2 || !r.Rounds[0].Gate[0].OK || r.Rounds[1].Gate[0].OK || r.Base != head || r.Decision != nil || !hasFlag(r, store.FlagGateFailed) {
		t.Errorf("%+v", r)
	}
}

// Neither a second revert nor what the runner does stops a gate run, however often
// the loop is woken.
func TestWhatStopsNoChecks(t *testing.T) {
	e := orderSetup(t)
	a, b := e.onPlant(lift("new")), e.onPlant(over("new"))
	wait := func(do func()) func(context.Context) ([]store.GateStep, error) {
		return func(ctx context.Context) ([]store.GateStep, error) {
			do()
			for range 200 {
				e.b.Wake()
				time.Sleep(time.Millisecond)
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return pass(ctx)
		}
	}
	first := e.revert(a)
	e.g.held.Store(first, wait(func() { e.revert(b) }))
	e.one()
	e.want(first, store.Review)
	e.one() // the second

	x := e.checked(over("x"))
	e.g.held.Store(x, wait(func() {
		for _, l := range []*store.Lease{{ID: "l", SeenAt: time.Now()}, {ID: "l", SeenAt: time.Now().Add(time.Second)}, nil} {
			_, err := e.st.Update(x, func(r *store.Request) error { r.Lease = l; return nil })
			e.ok(err)
		}
		e.create("another", "lift")
	}))
	e.one()
	e.want(x, store.Review)
}

// A revert that fails frees the way, and one that is filed again stops the checks again.
func TestARevertThatFails(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	x := e.checked(over("x"))
	e.g.held.Store(x, untilStopped)
	for range 2 {
		var rv string
		e.stopped(x, func() { rv = e.revert(target) })
		e.g.held.Store(rv, func(context.Context) ([]store.GateStep, error) { return nil, errors.New("no") })
		for range MaxErrors {
			if _, err := e.b.Step(e.ctx); err == nil {
				t.Fatal("no error")
			}
			<-e.g.entered
		}
		e.want(rv, store.Failed)
	}
	e.g.held.Delete(x)
	e.one()
	e.want(x, store.Review)
}

// The upload of a round that was out beside a revert is taken, and is gated after it.
func TestARevertBesideARound(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	id, l := e.lease()
	e.fetch(l)
	rv := e.revert(target)
	e.one()
	e.want(rv, store.Review)
	e.ok(e.approve(rv))
	e.one()
	e.want(rv, store.Applied)
	if r := e.want(id, store.Working); r.Lease == nil {
		t.Fatal("the lease is gone")
	}
	if _, err := e.upload1(l, upBody(t, liftFiles, runnerapi.Result{})); err != nil {
		t.Fatal(err)
	}
	e.steps()
	e.want(id, store.Review)
}

// A restart with two requests in their checks and a revert: the revert is first.
func TestRecoverPutsTheRevertFirst(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	x, y := e.checked(over("x")), e.checked(over("y"))
	rv := e.revert(target)
	runs := len(e.gate.runs)
	var log []string
	e.b.Logf = func(f string, a ...any) { log = append(log, f) }
	e.ok(e.b.Recover(e.ctx))
	if len(e.gate.runs) != runs {
		t.Error("it gated")
	}
	if slices.ContainsFunc(log, func(l string) bool { return strings.Contains(l, "recover") }) {
		t.Errorf("logged as an error: %q", log)
	}
	e.one()
	e.want(rv, store.Review)
	for _, id := range []string{x, y} {
		if r := e.want(id, store.Gating); r.Interrupted != 0 {
			t.Errorf("%s: %d interruptions", id, r.Interrupted)
		}
	}
}

// A shutdown that comes during a stop is a shutdown.
func TestShutdownDuringAStop(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	x := e.checked(over("x"))
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	e.ctx = ctx
	e.g.held.Store(x, func(gctx context.Context) ([]store.GateStep, error) {
		<-gctx.Done()
		cancel()
		return nil, gctx.Err()
	})
	if _, err := e.during(x, func() { e.revert(target) }); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
	e.want(x, store.Gating)
}

// If pick ever gave what mayGate refuses, the second refusal would be slow and loud,
// and fail nobody. A step for a revert in between, or a stop of a gate run that had
// started, is progress.
func TestARefusalThatRepeatsIsAnError(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	x := e.checked(over("x"))
	rv := e.revert(target)
	// What Step does when pick is wrong.
	refused := func() error {
		t.Helper()
		var stop *gateStopped
		if err := e.b.resume(e.ctx, e.get(x), false); !errors.As(err, &stop) || stop.running {
			t.Fatalf("not refused: %v", err)
		}
		return e.b.afterStop(e.get(x), stop)
	}
	if err := refused(); err != nil {
		t.Errorf("the first: %v", err)
	}
	for range 2 {
		if refused() == nil {
			t.Error("a repeat is no error")
		}
	}
	if err := e.b.afterStop(e.get(x), &gateStopped{revert: &store.Request{ID: rv, State: store.Queued}, running: true}); err != nil {
		t.Errorf("a stop: %v", err)
	}
	if err := refused(); err != nil {
		t.Errorf("after a stop: %v", err)
	}
	// The revert has its step, and is queued once more: the same refusal as before it.
	e.one()
	e.want(rv, store.Review)
	if _, err := e.st.Transition(rv, store.Queued, func(r *store.Request) error { r.NextRound = store.RoundRebase; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := refused(); err != nil {
		t.Errorf("after a step for the revert: %v", err)
	}
	if e.b.errs[x] != 0 {
		t.Error("it counts")
	}
}

// Checks that were stopped for a revert start again behind a pending push of main.
// "Stop the push" makes the revert the first again: a second stop, and no error.
func TestASecondStopAfterStopThePush(t *testing.T) {
	e, fr, ck, target := remoteOrder(t)
	h := e.inReview(over("h"))
	e.ok(e.approve(h))
	e.one() // staged
	e.one() // pushed
	x := e.checked(over("x"))
	e.g.held.Store(x, untilStopped)
	var rv string
	e.stopped(x, func() { rv = e.revert(target) })
	e.one()
	e.want(rv, store.Review)
	fr.ci, fr.pushMain = []CIResult{{State: CIPass, Seen: true}}, errors.New("no network")
	ck.add(11 * time.Second)
	e.one()
	e.want(h, store.Applying)
	e.ok(e.approve(rv)) // waits for the push
	e.stopped(x, func() {
		if _, err := e.b.Stop(e.ctx, h, "ana", api.StopBody{Phase: api.StopPush}); err != nil {
			t.Error(err)
		}
		e.b.Wake()
	})
	e.want(x, store.Gating)
}

// A revert that waits for a restart stops nothing.
func TestARevertThatIsSkippedStopsNothing(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	x := e.checked(over("x"))
	rv := e.revert(target)
	e.b.mu.Lock()
	e.b.skip[rv] = true
	e.b.mu.Unlock()
	e.one()
	e.want(x, store.Review)
	e.want(rv, store.Queued)
}

// A request that moves on while it is checked again keeps what it has then, and
// doesn't merge, though its checks pass.
func TestAReCheckOfWhatMovedOnIsDropped(t *testing.T) {
	for name, move := range map[string]func(e *orderEnv, id string) error{
		"back to review": func(e *orderEnv, id string) error {
			_, err := e.st.Transition(id, store.Review, func(x *store.Request) error { x.Decision = nil; return nil })
			return err
		},
		"another commit": func(e *orderEnv, id string) error {
			_, err := e.st.Update(id, func(x *store.Request) error { x.Latest().Commit = "other"; return nil })
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := orderSetup(t)
			x := e.inReview(over("x"))
			e.ok(e.approve(x))
			e.ws.commitOnMain(map[string]string{"AGENTS.md": "other"})
			head, _ := e.ws.Head(e.ctx)
			var moved store.Request
			e.g.held.Store(x, func(ctx context.Context) ([]store.GateStep, error) {
				time.Sleep(50 * time.Millisecond) // the watcher has had its first look: only the save can tell
				if err := move(e, x); err != nil {
					t.Error(err)
				}
				moved = e.get(x)
				return pass(ctx)
			})
			e.b.Step(e.ctx)
			r := e.get(x)
			if r.State != moved.State || len(r.Rounds) != 1 || r.Base != moved.Base || lastCommit(r) != lastCommit(moved) {
				t.Errorf("not as it was moved: %+v", r)
			}
			if now, _ := e.ws.Head(e.ctx); now != head {
				t.Error("it merged")
			}
		})
	}
}

// For every mix of requests: with a revert under way or next, pick gives no other
// request a step that gates.
func TestPickAgreesWithRevertFirst(t *testing.T) {
	e := orderSetup(t)
	e.b.Remote = newFakeRemote()
	now := e.b.Now()
	head, _ := e.ws.Head(e.ctx)
	gate := []store.GateStep{{OK: true}}
	rounds := func(gate []store.GateStep, ended bool) []store.Round {
		r := store.Round{N: 1, Commit: "c", Gate: gate}
		if ended {
			r.EndedAt = &now
		}
		return []store.Round{r}
	}
	ci, push := &store.RemoteGate{Phase: store.RemoteWaiting, Onto: head}, &store.RemoteGate{Phase: store.RemoteWaiting}
	kinds := map[string]store.Request{
		"queued": {State: store.Queued}, "gating": {State: store.Gating, Rounds: rounds(nil, true)},
		"ended":    {State: store.Working, Rounds: rounds(nil, true)},
		"out":      {State: store.Working, Lease: &store.Lease{}, Rounds: rounds(nil, false)},
		"approved": {State: store.Approved, Base: head, Rounds: rounds(gate, true)},
		"moved":    {State: store.Approved, Base: "old", Rounds: rounds(gate, true)},
		"ci":       {State: store.Approved, Base: head, Rounds: rounds(gate, true), Remote: ci},
		"push":     {State: store.Applying, Base: head, Rounds: rounds(gate, true), Remote: push},
		"rejected": {State: store.Rejected, Decision: &store.Decision{Kind: store.Reject}},
		"review":   {State: store.Review, Rounds: rounds(gate, true)},
	}
	var names []string
	for k := range kinds {
		names = append(names, k)
	}
	slices.Sort(names)
	counts := map[string]bool{"queued": true, "gating": true, "ended": true, "approved": true, "moved": true, "ci": true, "push": true}
	for _, rk := range names {
		if rk == "out" {
			continue // no runner takes a revert
		}
		for _, ak := range names {
			for _, bk := range names {
				holders := 0
				for _, k := range []string{rk, ak, bk} {
					if k == "ci" || k == "push" {
						holders++
					}
				}
				if holders > 1 {
					continue // one at a time holds main
				}
				for _, due := range []bool{true, false} {
					for _, busy := range []bool{false, true} {
						rv, x, y := kinds[rk], kinds[ak], kinds[bk]
						rv.ID, rv.RevertOf, x.ID, y.ID = "rv", "t", "x", "y"
						rv.UpdatedAt = now // the youngest
						e.b.ciDue = map[string]time.Time{}
						if !due {
							for _, id := range []string{"rv", "x", "y"} {
								e.b.ciDue[id] = now.Add(time.Hour)
							}
						}
						e.g.busy.Store(busy)
						all := []store.Request{x, rv, y}
						first, got := e.b.revertFirst(all), (*store.Request)(nil)
						got, _ = e.b.pick(all)
						what := []any{rk, ak, bk, "due", due, "busy", busy}
						want := counts[rk] && !((rk == "approved" || rk == "moved") && (ak == "push" || bk == "push"))
						if (first != nil) != want {
							t.Fatalf("%v: a revert is first: %v", what, first != nil)
						}
						if got == nil || got.RevertOf != "" {
							continue
						}
						if (first != nil || busy) && wouldGate(*got, head) {
							t.Fatalf("%v: pick gives %s, in %s", what, got.ID, got.State)
						}
						if first != nil && got.State != store.Applying && got.Remote == nil && first.Remote == nil && due {
							t.Fatalf("%v: pick gives %s, in %s, before a revert", what, got.ID, got.State)
						}
					}
				}
			}
		}
	}
}

// While something of an earlier run is left, no checks start but a revert's. What
// needs none goes on.
func TestWhileSomethingIsLeft(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	moved := e.inReview(over("a"))
	no := e.inReview(over("b"))
	e.ws.commitOnMain(map[string]string{"AGENTS.md": "other"})
	fits := e.inReview(over("c"))
	e.ok(e.approve(moved))
	e.g.busy.Store(true)
	ck := e.clock()
	if did, err := e.b.Step(e.ctx); did || err != nil {
		t.Fatalf("%v %v", did, err)
	}
	if e.b.lookAgain.IsZero() {
		t.Error("nobody looks again")
	}
	text := func() string {
		all, _ := e.st.List()
		if w := waitingTurn(all, e.get(moved), e.b.turnView(all, moved)); w != nil {
			return w.Text
		}
		return ""
	}
	if s := text(); s != "" {
		t.Errorf("said at once: %q", s)
	}
	ck.add(leftSay)
	if did, _ := e.b.Step(e.ctx); did || !strings.Contains(text(), "hasn't ended yet") {
		t.Errorf("%v, the card: %q", did, text())
	}
	rv := e.revert(target)
	e.one()
	e.want(rv, store.Review)
	e.ok(e.approve(fits))
	e.one()
	e.want(fits, store.Applied)
	if _, err := e.st.Transition(no, store.Rejected, func(x *store.Request) error {
		x.Decision = &store.Decision{Kind: store.Reject, By: "ana", At: time.Now(), Round: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.one()
	if e.get(no).Record == "" {
		t.Error("the rejection isn't recorded")
	}
	id, _ := e.lease()
	e.want(id, store.Working)
	e.want(moved, store.Approved)
}

// The loop looks again soon once nothing is left, and nobody has to wake it.
func TestTheLoopLooksAgain(t *testing.T) {
	e := orderSetup(t)
	x := e.checked(over("x"))
	e.g.busy.Store(true)
	e.b.Times.Sweep = time.Hour
	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan struct{})
	go func() { e.b.Run(ctx); close(done) }()
	time.Sleep(100 * time.Millisecond)
	e.want(x, store.Gating)
	e.g.busy.Store(false)
	for end := time.Now().Add(10 * time.Second); e.get(x).State != store.Review; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it never looked again")
		}
	}
	cancel()
	<-done
}

func remoteOrder(t *testing.T) (*orderEnv, *fakeRemote, *clock, string) {
	base, fr, ck := remoteEnv(t)
	base.b.Remote = nil
	e := withOrderGate(base)
	target := e.onPlant(lift("new"))
	e.b.Remote = fr
	return e, fr, ck, target
}

// While a revert waits for the remote, no other checks start between two reads, and
// the same holds after a restart.
func TestARevertAtTheRemote(t *testing.T) {
	e, fr, ck, target := remoteOrder(t)
	rv := e.revert(target)
	e.one()
	e.ok(e.approve(rv))
	e.one() // staged
	e.one() // pushed
	x := e.checked(over("x"))
	quiet := func(what string) {
		t.Helper()
		if did, err := e.b.Step(e.ctx); did || err != nil {
			t.Errorf("%s: %v %v", what, did, err)
		}
		e.want(x, store.Gating)
	}
	quiet("CI not due")
	ck.add(11 * time.Second)
	e.one()
	quiet("read, and pending")
	e.b.ciDue = map[string]time.Time{} // a restart
	e.ok(e.b.Recover(e.ctx))
	e.want(x, store.Gating)
	e.one()
	quiet("after a restart")
	// Its own push of main counts too, when it is due, and the card names the way out.
	fr.ci, fr.pushMain = []CIResult{{State: CIPass, Seen: true}}, errors.New("no network")
	ck.add(11 * time.Second)
	e.one()
	e.want(rv, store.Applying)
	ck.add(time.Hour)
	all, _ := e.st.List()
	if w := waitingTurn(all, e.get(x), e.b.turnView(all, x)); w == nil || w.Why != api.WaitRevert || !strings.Contains(w.Text, "Stop the push") {
		t.Errorf("the card: %+v", w)
	}
	fr.pushMain = nil
	e.one()
	e.want(rv, store.Applied)
	e.one()
	e.want(x, store.Review)
}

// An approved revert behind a request that waits for CI stops other checks too, and goes
// past that request. Behind a pending push of main it does neither.
func TestARevertBehindTheHolderOfMain(t *testing.T) {
	for _, pushing := range []bool{false, true} {
		e, fr, ck, target := remoteOrder(t)
		h := e.inReview(over("h"))
		rv := e.revert(target)
		e.one()
		e.want(rv, store.Review)
		e.ok(e.approve(h))
		e.one() // staged
		e.one() // pushed
		x := e.checked(over("x"))
		if !pushing {
			e.g.held.Store(x, untilStopped)
			e.stopped(x, func() { e.ok(e.approve(rv)); e.b.Wake() })
			e.one()
			if a, b := e.get(h), e.get(rv); a.State != store.Approved || holdsMain(a) || !holdsMain(b) {
				t.Errorf("h %+v, the revert %+v", a.Remote, b.Remote)
			}
			continue
		}
		fr.ci, fr.pushMain = []CIResult{{State: CIPass, Seen: true}}, errors.New("no network")
		ck.add(11 * time.Second)
		e.one()
		e.want(h, store.Applying)
		e.ok(e.approve(rv))
		e.one()
		e.want(x, store.Review)
		e.want(rv, store.Approved)
	}
}

// pushHook calls do inside a push of a branch.
type pushHook struct {
	*fakeRemote
	do func()
}

func (p pushHook) PushBranch(ctx context.Context, id, c string) error {
	p.do()
	return p.fakeRemote.PushBranch(ctx, id, c)
}

// A step that fails because a person ended the request's wait meanwhile isn't an error.
func TestAPersonEndsItDuringAStep(t *testing.T) {
	e, fr, _, _ := remoteOrder(t)
	x := e.inReview(over("x"))
	e.ok(e.approve(x))
	e.one() // staged
	e.b.Remote = pushHook{fr, func() {
		if _, err := e.b.Stop(e.ctx, x, "ana", api.StopBody{Phase: api.StopCI}); err != nil {
			t.Error(err)
		}
	}}
	e.one()
	e.want(x, store.Review)
	if e.b.errs[x] != 0 {
		t.Error("it counts as an error")
	}
	wrong := &store.WrongStateError{}
	if was := e.get(x); e.b.personEnded(was, wrong) || e.b.personEnded(store.Request{ID: x, State: store.Approved}, errors.New("other")) {
		t.Error("an error of the loop's own is taken for a person's")
	}
	// Moves that no person makes.
	if q := e.create("q", "lift"); e.b.personEnded(store.Request{ID: q, State: store.Approved}, wrong) || e.b.personEnded(store.Request{ID: x, State: store.Gating}, wrong) {
		t.Error("any other state is taken for a person's end")
	}
}

func TestWaitingTurn(t *testing.T) {
	ended := time.Now()
	gating := store.Request{ID: "g", State: store.Gating}
	working := store.Request{ID: "w", State: store.Working, Lease: &store.Lease{}, Rounds: []store.Round{{N: 1}}}
	uploaded := store.Request{ID: "w", State: store.Working, Lease: &store.Lease{}, Rounds: []store.Round{{N: 1, EndedAt: &ended}}}
	approved := store.Request{ID: "me", State: store.Approved}
	checking := store.Request{ID: "me", State: store.Gating}
	revert := store.Request{ID: "me", State: store.Queued, RevertOf: "x"}
	other := store.Request{ID: "rv", State: store.Gating, RevertOf: "x"}
	pushing := store.Request{ID: "rv", State: store.Applying, RevertOf: "x", Remote: &store.RemoteGate{Phase: store.RemoteWaiting}}
	ci := store.Request{ID: "h", State: store.Approved, Remote: &store.RemoteGate{Phase: store.RemoteWaiting}}
	out, behind, approvedRevert := approved, approved, approved
	out.Remote = &store.RemoteGate{Phase: store.RemoteStaged}
	behind.Remote = &store.RemoteGate{Phase: store.RemoteFailed}
	approvedRevert.RevertOf = "x"
	rolls := store.Request{ID: "h", State: store.Applied, Rollout: twoBoxes(1)}
	stopped, owes, failed := rolls, rolls, rolls
	stopped.Rollout = twoBoxes(1)
	stopped.Rollout.Stop = &store.RolloutStop{Stop: rollout.Stop{Box: "b", Why: rollout.ByHand}}
	owes.State, owes.Remote = store.Applying, ci.Remote
	failed.State, failed.Rollout = store.ApplyFailed, stopped.Rollout
	itsRevert := store.Request{ID: "rv", State: store.Approved, RevertOf: "h"}
	mine, inTrouble := approvedRevert, approvedRevert
	mine.RevertOf = "h"
	inTrouble.Remote = &store.RemoteGate{Phase: store.RemoteFailed, Trouble: store.TroubleDown}
	for _, c := range []struct {
		what   string
		r      store.Request
		others []store.Request
		v      turnView
		why    string
		text   string
	}{
		{"an approval, checks", approved, []store.Request{working, gating}, turnView{gating: "g"}, api.WaitChecks, "the checks of g to end"},
		{"an approval, a round", approved, []store.Request{working}, turnView{}, api.WaitRound, "works on w"},
		{"an approval, a round that is over", approved, []store.Request{uploaded}, turnView{}, "", ""},
		{"an approval, nothing", approved, nil, turnView{}, "", ""},
		{"an approval, its own checks", approved, []store.Request{gating}, turnView{gating: "me"}, api.WaitChecks, "main moved"},
		{"an approval, a revert", approved, []store.Request{other}, turnView{first: &other, gating: "rv"}, api.WaitRevert, "waiting for the revert rv, which goes first"},
		{"an approval, a revert's push", approved, []store.Request{pushing}, turnView{first: &pushing}, api.WaitRevert, "Stop the push"},
		{"with a remote record", behind, []store.Request{other}, turnView{first: &other}, api.WaitRevert, "waiting for the revert rv"},
		{"behind the holder of main", behind, []store.Request{ci}, turnView{}, "", ""},
		{"a stopped re-check", approved, []store.Request{other}, turnView{first: &other, stopped: "rv"}, api.WaitRevert, "its checks were stopped for the revert rv, and start again from the beginning after it"},
		{"stopped checks", checking, []store.Request{other}, turnView{first: &other, stopped: "rv"}, api.WaitRevert, "its checks were stopped for the revert rv"},
		{"stopped, and another revert is first now", checking, []store.Request{other}, turnView{first: &other, stopped: "old"}, api.WaitRevert, "stopped for the revert old, and start again from the beginning after the revert rv"},
		{"stopped, and the revert is over", checking, nil, turnView{stopped: "rv"}, api.WaitChecks, "start again from the beginning"},
		{"checks that wait", checking, []store.Request{other}, turnView{first: &other}, api.WaitRevert, "its checks wait for the revert rv"},
		{"checks that run", checking, nil, turnView{gating: "me"}, "", ""},
		{"something is left", checking, nil, turnView{left: true}, api.WaitChecks, "something of an earlier check hasn't ended yet"},
		{"a revert, checks", revert, []store.Request{gating}, turnView{first: &revert, gating: "g"}, api.WaitChecks, "stopping the checks of g; this goes first"},
		{"a revert, a revert's checks", revert, []store.Request{other}, turnView{first: &other, gating: "rv"}, api.WaitChecks, "the checks of the revert rv to end"},
		{"a revert, checks that stop for another", revert, []store.Request{gating}, turnView{first: &other, gating: "g"}, api.WaitRevert, "waiting for the revert rv, which goes first"},
		{"a revert, a revert at the remote", revert, []store.Request{pushing}, turnView{first: &pushing}, api.WaitRevert, "waiting for the revert rv"},
		{"a revert, a round", revert, []store.Request{working}, turnView{first: &revert}, "", ""},
		{"an approved revert, a round", approvedRevert, []store.Request{working}, turnView{first: &approvedRevert}, "", ""},
		{"an approved revert behind CI", approvedRevert, []store.Request{ci}, turnView{first: &approvedRevert}, api.WaitRevert, "ending the wait for CI of h; this goes first"},
		{"an approved revert behind CI, and another is first", approvedRevert, []store.Request{ci}, turnView{first: &other}, "", ""},
		{"an approved revert behind a push", approvedRevert, []store.Request{{ID: "h", State: store.Applying, Remote: ci.Remote}}, turnView{}, "", ""},
		{"on its way through a remote", out, []store.Request{gating}, turnView{gating: "g"}, "", ""},
		{"behind a rollout", approved, []store.Request{rolls}, turnView{}, api.WaitRollout, "waiting for h, which is on its way from one instance to the next"},
		{"behind one that stopped", behind, []store.Request{stopped}, turnView{}, api.WaitRollout, "waiting for h, which stopped at b: try that again or revert it"},
		{"behind one that stopped here", approved, []store.Request{failed}, turnView{}, api.WaitRollout, "which stopped at b"},
		{"behind one that owes its push", behind, []store.Request{owes}, turnView{}, "", ""},
		{"behind the revert of a rollout", approved, []store.Request{stopped, itsRevert}, turnView{first: &itsRevert}, api.WaitRevert, "waiting for the revert rv"},
		{"an older revert behind a rollout", approvedRevert, []store.Request{rolls}, turnView{}, api.WaitRollout, "revert h first, then this one"},
		{"and the git server didn't answer it", inTrouble, []store.Request{stopped}, turnView{}, api.WaitRollout, "revert h first, then this one: it waits for h, which stopped at b"},
		{"the rollout's own revert", mine, []store.Request{stopped}, turnView{first: &mine}, "", ""},
		{"checks beside a rollout", checking, []store.Request{rolls}, turnView{gating: "me"}, "", ""},
		{"a request for an agent", store.Request{ID: "me", State: store.Queued}, []store.Request{gating}, turnView{gating: "g"}, "", ""},
		{"in review", store.Request{ID: "me", State: store.Review}, []store.Request{gating}, turnView{gating: "g"}, "", ""},
	} {
		w := waitingTurn(append(c.others, c.r), c.r, c.v)
		if w == nil {
			w = &api.Waiting{}
		}
		if w.Why != c.why || !strings.Contains(w.Text, c.text) || (w.Request == "h") != (c.why == api.WaitRollout) {
			t.Errorf("%s: %+v", c.what, w)
		}
	}
}

// The card tells it while the checks are being stopped, and after.
func TestTheCardSaysWhatGoesFirst(t *testing.T) {
	base, s := svcSetup(t, editLift)
	e := withOrderGate(base)
	target := e.onPlant(lift("new"))
	x := e.checked(over("x"))
	text := func(id string) string {
		d, err := s.Get(e.ctx, front, id)
		if err != nil {
			t.Error(err)
		}
		if d.Waiting == nil {
			return ""
		}
		return d.Waiting.Text
	}
	var rv string
	e.g.held.Store(x, func(ctx context.Context) ([]store.GateStep, error) {
		if s := text(x); s != "" {
			t.Errorf("while its checks run: %q", s)
		}
		<-ctx.Done()
		all, _ := e.st.List()
		for _, r := range all {
			if r.RevertOf != "" && text(r.ID) != "stopping the checks of "+x+"; this goes first" {
				t.Errorf("the revert's card: %q", text(r.ID))
			}
		}
		return nil, ctx.Err()
	})
	e.stopped(x, func() { rv = e.revert(target) })
	if s := text(x); !strings.Contains(s, "were stopped for the revert "+rv) {
		t.Errorf("the stopped card: %q", s)
	}
}
