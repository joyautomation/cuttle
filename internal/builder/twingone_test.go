package builder

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/runnerapi"
	"github.com/joyautomation/reef/internal/store"
)

const idled = "Reef stopped this twin after 30 minutes without use."

// A twin that ended though the builder didn't stop it: the list says none, the card why, and a click starts one.
func TestATwinThatIsGone(t *testing.T) {
	for name, end := range map[string]func(e *env, s *Service, id string) string{
		"no use": func(e *env, _ *Service, id string) string { e.twins.gone(id, idled); return idled },
		"found by a value": func(e *env, s *Service, id string) string {
			e.twins.setErr = contract.ErrNoTwin
			if l := mustSet(e.t, e, s, id, levelSP, "61"); l.Twin != api.TwinNone || e.twinState(l, levelSP) != "" {
				e.t.Errorf("it says %q of a twin that isn't there", l.Twin)
			}
			delete(e.twins.has, id)
			return "This twin has stopped, so it no longer answers."
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, s, id, _ := twinEnv(t)
			told := 0
			e.b.TwinChanged = func(string) { told++ }
			why := end(e, s, id)
			if l := e.b.TwinLinks(id); len(l) != 1 || l[0].URL != "" || l[0].Notes[0].Text != why || told != 1 {
				t.Errorf("told %d times: %+v", told, l)
			}
			n := len(e.twins.sets)
			if l := mustSet(t, e, s, id, levelSP, "62"); l.Twin != api.TwinNone || e.isDue(id) || len(e.twins.sets) != n {
				t.Errorf("%q", l.Twin)
			}
			if got, err := s.StartTwin(e.ctx, front, id); err != nil || !got.Starts {
				t.Fatalf("%+v, %v", got, err)
			}
			if e.step(); e.twins.started[id] != 2 || e.b.TwinLinks(id)[0].URL == "" {
				t.Errorf("%d starts, %+v", e.twins.started[id], e.b.TwinLinks(id))
			}
		})
	}
}

// It can be gone before its start has returned, and the end of an earlier one is nothing to the one that runs.
func TestATwinThatIsGoneAtOnce(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	first := e.twins.specs[0]
	mustSet(t, e, s, id, levelMax, "120")
	e.twins.entered, e.twins.release = make(chan string, 1), make(chan struct{})
	done := make(chan struct{})
	go func() { e.step(); close(done) }()
	<-e.twins.entered
	first.Gone(contract.TwinNote{Text: "old"})
	close(e.twins.release)
	<-done
	e.twins.entered = nil
	if l := list(t, e, s, id); l.Twin != api.TwinRuns || e.b.TwinLinks(id)[0].URL == "" {
		t.Errorf("the end of the one before it: %q", l.Twin)
	}
	mustSet(t, e, s, id, levelMax, "125")
	e.step()
	e.twins.specs[1].Gone(contract.TwinNote{Text: "old"})
	if l := list(t, e, s, id); l.Twin != api.TwinRuns || e.b.TwinLinks(id)[0].URL == "" {
		t.Errorf("the end of the one before, while this one runs: %q", l.Twin)
	}
	run := &twinRun{}
	e.b.twinGone(id, run, contract.TwinNote{Text: "early"})
	if l := run.apply([]contract.TwinLink{{Unit: "tank", URL: "x"}}); l[0].URL != "" || l[0].Notes[0].Text != "early" {
		t.Errorf("%+v", l)
	}
	e.twins.onStart = func(s contract.TwinSpec) { s.Gone(contract.TwinNote{Text: "early"}) }
	mustSet(t, e, s, id, levelMax, "130")
	e.step()
	if l := list(t, e, s, id); l.Twin != api.TwinNone || e.b.TwinLinks(id)[0].Notes[0].Text != "early" {
		t.Errorf("%q, %+v", l.Twin, e.b.TwinLinks(id))
	}
}

// A new start that waits for its time when the twin ends isn't one that takes the place of a twin anymore.
func TestANewStartWhoseTwinIsGoneWaitsInLine(t *testing.T) {
	e, x := lineSetup(t, 1, 3)
	e.runs(x[0])
	e.b.mu.Lock()
	run := e.b.twinNow[x[0]]
	e.b.twinDue[x[0]] = dueTwin{spec: run.spec, again: true, at: time.Now().Add(time.Hour)}
	e.b.mu.Unlock()
	e.twins.gone(x[0], idled)
	e.runs(x[1])
	e.b.mu.Lock()
	due := e.b.twinDue[x[0]]
	due.at = time.Time{}
	e.b.twinDue[x[0]] = due
	e.b.mu.Unlock()
	e.b.stopTwin(x[1])
	e.runs(x[2])
	e.waits(x[0], "")
}

// A unit that ended holds up no other one's values.
func TestAValueForAUnitThatEnded(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	e.twins.setErr = contract.ErrUnitEnded
	if l := mustSet(t, e, s, id, levelSP, "62"); l.Twin != api.TwinRuns || e.isDue(id) || e.b.TwinLinks(id)[0].URL == "" {
		t.Errorf("%q: the twin itself is there", l.Twin)
	}
}

func TestANewStartThatFailedIsTriedAgainWithTheNextValue(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	e.twins.err = &contract.TwinRefused{Unit: "tank", Why: "no such limit."}
	mustSet(t, e, s, id, levelMax, "120")
	e.step()
	for range 3 {
		if did, _ := e.b.Step(e.ctx); did || e.twins.started[id] != 2 {
			t.Fatalf("%d starts by itself", e.twins.started[id])
		}
	}
	e.twins.err = nil
	mustSet(t, e, s, id, levelMax, "100")
	if e.step(); e.twins.started[id] != 3 || e.b.TwinLinks(id)[0].URL == "" {
		t.Fatalf("%d starts", e.twins.started[id])
	}
	// Set back while the start goes that fails for it: that is the next value.
	e.twins.err = &contract.TwinRefused{Unit: "tank", Why: "no such limit."}
	mustSet(t, e, s, id, levelMax, "120")
	e.twins.entered, e.twins.release = make(chan string, 1), make(chan struct{})
	done := make(chan struct{})
	go func() { e.step(); close(done) }()
	<-e.twins.entered
	mustSet(t, e, s, id, levelMax, "100")
	close(e.twins.release)
	<-done
	e.twins.entered, e.twins.err = nil, nil
	if e.step(); e.twins.started[id] != 5 || e.b.TwinLinks(id)[0].URL == "" {
		t.Errorf("%d starts", e.twins.started[id])
	}
}

// A twin that answers slowly costs the callers for its own request time, and nobody else.
func TestASlowTwinHoldsUpItsOwnRequestAlone(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	e.b.twinTell = 300 * time.Millisecond
	in, out := make(chan struct{}, 5), make(chan struct{})
	e.twins.onSet = func() { in <- struct{}{}; <-out }
	first := make(chan struct{})
	go func() { mustSet(t, e, s, id, levelSP, "62"); close(first) }()
	<-in
	other := make(chan struct{})
	go func() { e.b.tellAlone("r-other")(); close(other) }()
	select {
	case <-other:
	case <-time.After(20 * time.Second):
		t.Fatal("another request waits for it")
	}
	second := make(chan struct{})
	go func() { e.b.tellTwin(e.ctx, id); close(second) }() // finds nothing to do, or has all of its time
	e.twins.mu.Lock()
	e.twins.onSet = nil
	e.twins.mu.Unlock()
	if _, err := s.Store.Update(id, func(r *store.Request) error { r.Values[0].Value = "63"; return nil }); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond) // longer than one caller's time
	select {
	case <-second:
		t.Error("two callers at once for one request")
	default:
	}
	close(out)
	<-first
	<-second
	if n := len(e.twins.sets); n != 2 || e.isDue(id) {
		t.Errorf("%d sets; a new start is due: %v", n, e.isDue(id))
	}
	if len(e.b.tellOne) != 0 {
		t.Errorf("%d locks are left", len(e.b.tellOne))
	}
}

// A call whose time runs out before the twin was asked leaves it a new start.
func TestACallThatRanOutMarksTheTwin(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	if _, err := s.Store.Update(id, func(r *store.Request) error {
		r.Values = []store.SetValue{{Unit: "tank", ID: levelSP, Value: "62"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.b.WS = ctxWS{e.b.WS}
	ctx, cancel := context.WithCancel(e.ctx)
	cancel()
	e.b.tellTwin(ctx, id)
	if !e.isDue(id) {
		t.Error("the twin isn't told, and nothing is due")
	}
}

type ctxWS struct{ Workspace }

func (w ctxWS) File(ctx context.Context, commit, path string, most int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return w.Workspace.File(ctx, commit, path, most)
}

// One start for a person goes between two pieces of other work, and with no other work they just go on.
func TestStartsForAPersonLetOtherWorkPass(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	step := func(what string, starts int) {
		t.Helper()
		if _, err := e.b.Step(e.ctx); err != nil {
			t.Fatal(err)
		}
		if n := e.twins.started[id]; n != starts {
			t.Errorf("%s: %d starts, want %d", what, n, starts)
		}
	}
	other := e.create("another", "")
	// A runner that waits gets its work.
	mustSet(t, e, s, id, levelMax, "110")
	e.b.twinTurn = true
	took := make(chan error, 1)
	go func() {
		wait := 5
		l, err := e.b.Take(e.ctx, e.run.c, runnerapi.TakeBody{WaitS: &wait, Process: e.run.process, Runner: e.run.info()})
		if err == nil && l == nil {
			err = errors.New("the runner got nothing")
		}
		if err == nil {
			err = e.run.run(e.ctx, l.Lease, l.Round)
		}
		took <- err
	}()
	for waits := false; !waits; time.Sleep(time.Millisecond) {
		e.b.l.mu.Lock()
		waits = len(e.b.l.waiters) > 0
		e.b.l.mu.Unlock()
	}
	step("a runner waits", 1)
	if err := <-took; err != nil {
		t.Fatal(err)
	}
	// The other one's round has ended, and its checks are the loop's.
	step("after it", 2)
	before := e.get(other)
	mustSet(t, e, s, id, levelMax, "120")
	step("the checks of the other one", 2)
	if after := e.get(other); after.State == before.State {
		t.Errorf("the other one is still %s", after.State)
	}
	step("its turn comes", 3)
	for range 20 {
		if did, err := e.b.Step(e.ctx); err != nil || !did {
			break
		}
	}
	for i, v := range []string{"140", "150"} {
		mustSet(t, e, s, id, levelMax, v)
		step("nothing else to do", 4+i)
	}
}

func TestOnlyWhoHasTheRequestStartsItsTwin(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	e.twins.gone(id, idled)
	set := func(f func(*store.Request)) {
		if _, err := s.Store.Update(id, func(r *store.Request) error { f(r); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	set(func(r *store.Request) { r.PickedBy = "somebody" })
	if _, err := s.StartTwin(e.ctx, front, id); code(err) != api.CodeForbidden || e.isDue(id) {
		t.Errorf("another picked it up: %v", err)
	}
	set(func(r *store.Request) { r.PickedBy, r.Personal, r.By = "", true, "somebody" })
	if _, err := s.StartTwin(e.ctx, front, id); code(err) != api.CodeForbidden || e.isDue(id) {
		t.Errorf("another keeps it: %v", err)
	}
}

func TestTheTwinsExportGoesWithTheRequest(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	e.twins.gone(id, idled)
	if _, err := s.StartTwin(e.ctx, front, id); err != nil {
		t.Fatal(err)
	}
	e.step()
	dir := filepath.Join(e.b.State, "export", id, "twin")
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reject(e.ctx, front, id, api.RejectBody{Reason: "no"}); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		e.b.Step(e.ctx) //nolint:errcheck // until it has ended
	}
	if _, err := os.Stat(dir); !e.get(id).State.Terminal() || !os.IsNotExist(err) {
		t.Errorf("%s: %v", e.get(id).State, err)
	}
}

// One that only waited goes on waiting from when it did, through its checks.
func TestChecksKeepThePlaceInTheLine(t *testing.T) {
	e, x := lineSetup(t, 1, 4)
	e.runs(x[0])
	checks := func(id string, before func()) {
		t.Helper()
		e.b.keepPlace(id, false)
		e.b.stopTwin(id)
		before()
		e.b.startTwin(e.ctx, e.get(id), contract.TwinSpec{RequestID: id, Commit: lastCommit(e.get(id)), Units: []string{"overview"}})
	}
	checks(x[2], func() { e.b.stopTwin(x[0]) })
	e.runs(x[1]) // who waited longer, though the place is free as the checks end
	e.b.stopTwin(x[1])
	e.runs(x[2]) // and not behind the fourth
	checks(x[3], func() { e.b.stopTwin(x[2]) })
	e.runs(x[3])
	checks(x[3], func() {}) // it had a twin: that place is given up
	if _, ok := e.b.twinKept[x[3]]; ok {
		t.Error("kept")
	}
	// The checks of the loop itself keep it too.
	e.waitsAgain(x[0])
	since := e.b.twinDue[x[0]].since
	if _, err := e.b.runGate(e.ctx, e.get(x[0]), e.get(x[0])); err != nil {
		t.Fatal(err)
	}
	if got := e.b.twinKept[x[0]]; !got.since.Equal(since) {
		t.Errorf("since %v, and it waited since %v", got.since, since)
	}
	e.b.endFiles(x[0])
	if len(e.b.twinKept) != 0 {
		t.Error("one that ended keeps its place")
	}
}

// A place that was kept through checks that didn't pass is over once the request has a twin, however it got that.
func TestAKeptPlaceEndsWithATwin(t *testing.T) {
	e, x := lineSetup(t, 1, 3)
	e.runs(x[0])
	e.b.keepPlace(x[1], false) // its checks begin, and don't pass: no start follows
	e.b.stopTwin(x[1])
	e.b.stopTwin(x[2])
	e.b.stopTwin(x[0])
	e.b.mu.Lock()
	e.b.twinDue[x[1]] = dueTwin{spec: contract.TwinSpec{RequestID: x[1], Commit: lastCommit(e.get(x[1])), Units: []string{"overview"}}, fresh: true} // a click
	e.b.mu.Unlock()
	e.runs(x[1])
	e.waitsAgain(x[2])
	e.b.keepPlace(x[1], false) // its checks run again, and pass
	e.anew(x[1])
	e.runs(x[2])
	e.waits(x[1], "")
}

// The start after the checks fails for a person's value: the next one that they set tries again. With none of theirs
// nothing does, but after a click.
func TestAFirstStartThatFailedForAValue(t *testing.T) {
	for name, c := range map[string]struct{ with, click, again bool }{"with a value": {true, false, true}, "with none": {false, false, false}, "a click, with none": {false, true, true}} {
		t.Run(name, func(t *testing.T) {
			e, s, id, _ := twinEnv(t)
			if c.with {
				mustSet(t, e, s, id, levelMax, "120")
			}
			e.b.stopTwin(id)
			e.twins.err = &contract.TwinRefused{Unit: "tank", Why: "no such limit."}
			before := e.twins.started[id]
			spec := contract.TwinSpec{RequestID: id, Commit: lastCommit(e.get(id)), Units: []string{"tank"}}
			if c.click {
				e.b.startTwinOf(e.ctx, e.get(id), dueTwin{spec: spec, fresh: true})
			} else {
				e.b.startTwin(e.ctx, e.get(id), spec)
			}
			for range 3 {
				if did, _ := e.b.Step(e.ctx); did || e.twins.started[id] != before+1 {
					t.Fatalf("%d starts by itself", e.twins.started[id]-before)
				}
			}
			e.twins.err = nil
			mustSet(t, e, s, id, levelMax, "100")
			want := before + 1
			if c.again {
				e.step()
				want++
			}
			if did, _ := e.b.Step(e.ctx); did || e.twins.started[id] != want || (e.b.TwinLinks(id)[0].URL != "") != c.again {
				t.Errorf("%d starts, %+v", e.twins.started[id]-before, e.b.TwinLinks(id))
			}
		})
	}
}

func (e *lineEnv) waitsAgain(id string) {
	e.t.Helper()
	e.anew(id)
	e.waits(id, "")
}

// Its plan is approved while the loop starts its twin: nothing is left of that, whoever sees it first.
func TestAStartForARequestThatMovedOn(t *testing.T) {
	for name, cut := range map[string]bool{"the start returned": false, "the start was cut": true} {
		t.Run(name, func(t *testing.T) {
			e, s, id, _ := twinEnv(t)
			mustSet(t, e, s, id, levelMax, "120")
			to := func(states ...store.State) {
				t.Helper()
				for _, st := range states {
					if _, err := e.st.Transition(id, st, func(*store.Request) error { return nil }); err != nil {
						t.Fatal(err)
					}
				}
			}
			to(store.Queued, store.Working, store.Questions)
			was := e.get(id)
			e.twins.onStart = func(contract.TwinSpec) {
				e.b.stopTwin(id) // as dropFiles does, and finds nothing
				to(store.Planned)
			}
			e.b.mu.Lock()
			due := e.b.twinDue[id]
			delete(e.b.twinDue, id)
			e.b.mu.Unlock()
			if cut {
				e.twins.onStart(contract.TwinSpec{})
				e.b.putOffTwin(was, due, &gateStopped{why: "the request has moved on"})
			} else {
				e.b.startTwinOf(e.ctx, was, due)
			}
			if n := len(e.b.TwinLinks(id)); n != 0 || e.isDue(id) || e.twins.has[id] && !cut || e.b.twinNow[id] != nil {
				t.Errorf("%d links, due %v, runs %v", n, e.isDue(id), e.twins.has[id])
			}
		})
	}
}
