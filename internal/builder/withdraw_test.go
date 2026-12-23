package builder

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

// The record of an approval keeps its bytes. Land builds it again for a commit that was
// staged before an update of Cuttle, and lands only the same one.
func TestAnApprovalsRecordKeepsItsBytes(t *testing.T) {
	at := time.Date(2026, 12, 9, 18, 0, 0, 0, time.UTC)
	r := store.Request{ID: "r-20261209-0001", Title: "Raise the trip", Text: "Raise the trip.\nTwo lines.", By: "ana", CreatedAt: at,
		State: store.Approved, Where: store.Where{Instance: "dev-1", Unit: "lift", Page: "/"}, Base: "b1",
		Rounds: []store.Round{{N: 1, Kind: store.RoundFirst, Runner: "box", Agent: "fake", Model: "m", StartedAt: at, EndedAt: &at, CostUSD: 0.5,
			Commit: "c1", Tree: "t1", Questions: []string{"Which trip?"},
			Gate:  []store.GateStep{{Unit: "lift", Step: store.StepCheck, OK: true, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}},
			Final: &store.FinalMessage{Summary: "Raised.", Assumptions: []string{}, Overrides: []string{}, UnitsChanged: []string{"lift"}}}},
		Answers:  []store.Answer{{Round: 1, Q: "Which trip?", A: "The high one.", By: "ana"}},
		Comments: []store.Comment{{Round: 1, By: "ben", At: at, Text: "Fine."}},
		Decision: &store.Decision{Kind: store.Approve, By: "ben", At: at, Round: 1, Commit: "c1", Tree: "t1"}}
	want, err := os.ReadFile("testdata/record_approved.md")
	if err != nil {
		t.Error(err)
	}
	if got := Record(r); string(got) != string(want) {
		t.Errorf("the record changed:\n%s", got)
	}
}

// withdrawEnv is orderEnv with the service on top: a withdrawal is a person's click.
type withdrawEnv struct {
	*orderEnv
	s *Service
}

func withdrawSetup(t *testing.T) *withdrawEnv {
	base, s := svcSetup(t, editLift)
	return &withdrawEnv{withOrderGate(base), s}
}

func (e *withdrawEnv) click(id, phase string, round int) error {
	_, err := e.s.Stop(e.ctx, front, id, api.StopBody{Phase: phase, Round: round, Reason: "not now"})
	return err
}

// ended checks that id was withdrawn as said, and that main gets its record and nothing
// else: no commit that reads as its merge.
func (e *withdrawEnv) ended(id, said string) {
	e.t.Helper()
	r := e.want(id, store.Rejected)
	d := r.Decision
	if d == nil || d.Kind != store.Reject || d.By != front.User || d.Reason != "not now" || d.Withdrawn != said {
		e.t.Fatalf("decision %+v", d)
	}
	if e.b.errs[id] != 0 {
		e.t.Error("it counts as an error")
	}
	before, _ := e.ws.Head(e.ctx)
	merges := e.ws.merges
	for e.get(id).Record == "" {
		e.one()
	}
	head, _ := e.ws.Head(e.ctx)
	c := e.ws.commits[head]
	if p := diffPaths(e.ws.commits[before].files, c.files); e.get(id).Record != head || c.parent != before || !slices.Equal(p, []string{".cuttle/requests/" + id + ".md"}) {
		e.t.Errorf("the record's commit changes %v", p)
	}
	if !strings.HasPrefix(c.message, "Withdrawn: ") || trailer(c, "Cuttle-Rejected-By") != front.User || trailer(c, "Cuttle-Approved-By") != "" {
		e.t.Errorf("the record's commit: %q %v", c.message, c.trailers)
	}
	if rec := c.files[".cuttle/requests/"+id+".md"]; !strings.Contains(rec, "\n## Withdrawn\n\nBy "+front.User+", "+said+".\n") {
		e.t.Errorf("the record: %s", rec)
	}
	if _, merged, _ := e.ws.Merged(e.ctx, id); merged || e.ws.merges != merges {
		e.t.Error("it reads as merged")
	}
}

// Withdrawn while its checks run: they stop at once, and whatever they returned is dropped.
func TestWithdrawDuringTheChecks(t *testing.T) {
	for name, run := range map[string]func(context.Context) ([]store.GateStep, error){
		"stopped":         untilStopped,
		"a complete pass": func(ctx context.Context) ([]store.GateStep, error) { <-ctx.Done(); return pass(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			e := withdrawSetup(t)
			x := e.checked(over("x"))
			e.g.held.Store(x, run)
			e.stopped(x, func() { e.ok(e.click(x, api.StopChecks, 1)) })
			if r := e.get(x); len(r.Latest().Gate) != 0 {
				t.Errorf("a result was kept: %+v", r.Latest().Gate)
			}
			e.ended(x, "while round 1 was being checked")
		})
	}
	t.Run("a revert's", func(t *testing.T) {
		e := withdrawSetup(t)
		rv := e.revert(e.onPlant(lift("new")))
		e.g.held.Store(rv, untilStopped)
		e.stopped(rv, func() { e.ok(e.click(rv, api.StopChecks, 1)) })
		e.ended(rv, "while round 1 was being checked")
	})
	t.Run("before they start", func(t *testing.T) {
		e := withdrawSetup(t)
		x := e.checked(over("x"))
		e.ok(e.click(x, api.StopChecks, 1))
		// The loop had picked it already.
		var wrong *store.WrongStateError
		if err := e.b.gate(e.ctx, x); !errors.As(err, &wrong) || len(e.g.runs) != 0 {
			t.Errorf("its checks ran: %v %v", err, e.g.runs)
		}
		e.ok(e.b.Recover(e.ctx)) // a restart before the record
		e.ended(x, "while round 1 was being checked")
	})
}

// The withdrawal and the end of the checks: the first one counts.
func TestWithdrawAgainstTheChecksEnd(t *testing.T) {
	t.Run("withdrawn first", func(t *testing.T) {
		e := withdrawSetup(t)
		x := e.checked(over("x"))
		e.g.held.Store(x, func(ctx context.Context) ([]store.GateStep, error) {
			time.Sleep(50 * time.Millisecond) // the watcher has had its first look
			// Straight to the store, so that nothing wakes the watcher: only the save can tell.
			_, err := e.b.withdrawNow(e.ctx, x, front.User, api.StopBody{Phase: api.StopChecks, Round: 1, Reason: "not now"})
			if err != nil {
				t.Error(err)
			}
			return pass(ctx)
		})
		e.one()
		e.ended(x, "while round 1 was being checked")
	})
	t.Run("checked first", func(t *testing.T) {
		e := withdrawSetup(t)
		x := e.inReview(over("x"))
		if err := e.click(x, api.StopChecks, 1); code(err) != api.CodeWrongState {
			t.Errorf("withdrawn after the verdict: %v", err)
		}
		if r := e.want(x, store.Review); r.Decision != nil || len(r.Latest().Gate) == 0 {
			t.Errorf("changed: %+v", r)
		}
	})
}

// hookWS calls a function once, when the loop reads main's head or merges.
type hookWS struct {
	*memWS
	head, merge func()
	mergedErr   error
}

func (w *hookWS) Head(ctx context.Context) (string, error) {
	if f := w.head; f != nil {
		w.head = nil
		f()
	}
	return w.memWS.Head(ctx)
}

func (w *hookWS) Merge(ctx context.Context, m MergeSpec) (string, error) {
	if w.merge != nil {
		w.merge()
	}
	return w.memWS.Merge(ctx, m)
}

func (w *hookWS) Merged(ctx context.Context, id string) (string, bool, error) {
	if w.mergedErr != nil {
		return "", false, w.mergedErr
	}
	return w.memWS.Merged(ctx, id)
}

const approvedByAdmin = "before it was merged; approved by admin (round 1)"

// The withdrawal and the merge: a request is on main or withdrawn, never both.
func TestWithdrawAgainstTheMerge(t *testing.T) {
	t.Run("withdrawn first", func(t *testing.T) {
		e := withdrawSetup(t)
		x := e.inReview(over("x"))
		e.ok(e.approve(x))
		// The step has begun, and has asked whether x is merged.
		e.b.WS = &hookWS{memWS: e.ws, head: func() { e.ok(e.click(x, api.StopMerge, 1)) }}
		e.one()
		e.ended(x, approvedByAdmin)
	})
	t.Run("merged first", func(t *testing.T) {
		e := withdrawSetup(t)
		x := e.inReview(over("x"))
		e.ok(e.approve(x))
		clicked := make(chan error, 1)
		e.b.WS = &hookWS{memWS: e.ws, merge: func() {
			go func() { clicked <- e.click(x, api.StopMerge, 1) }()
			select {
			case err := <-clicked:
				t.Errorf("the click didn't wait for the merge: %v", err)
				clicked <- err
			case <-time.After(100 * time.Millisecond):
			}
		}}
		e.one()
		if err := <-clicked; code(err) != api.CodeWrongState {
			t.Errorf("withdrawn after the merge: %v", err)
		}
		e.want(x, store.Applied)
	})
	t.Run("while it is checked again", func(t *testing.T) {
		e := withdrawSetup(t)
		x := e.inReview(over("x"))
		e.ok(e.approve(x))
		e.ws.commitOnMain(map[string]string{"AGENTS.md": "other"})
		e.g.held.Store(x, untilStopped)
		e.stopped(x, func() { e.ok(e.click(x, api.StopMerge, 1)) })
		if r := e.get(x); len(r.Rounds) != 1 {
			t.Errorf("a rebase round was kept: %+v", r.Rounds)
		}
		e.ended(x, approvedByAdmin)
	})
}

// slowApplier tells when an apply begins, and waits.
type slowApplier struct {
	contract.Applier
	do func()
}

func (a slowApplier) Apply(ctx context.Context, r contract.ApplyRequest) (contract.ApplyResult, error) {
	a.do()
	return a.Applier.Apply(ctx, r)
}

// An apply can take minutes: a withdrawal doesn't wait for it.
func TestWithdrawDuringAnApply(t *testing.T) {
	e := withdrawSetup(t)
	x := e.inReview(over("x"))
	y := e.checked(lift("y"))
	e.ok(e.approve(x))
	e.b.Applier = slowApplier{e.b.Applier, func() {
		clicked := make(chan error, 1)
		go func() { clicked <- e.click(y, api.StopChecks, 1) }()
		select {
		case err := <-clicked:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("the click waits for the apply")
		}
	}}
	e.one()
	e.want(x, store.Applied)
	e.ended(y, "while round 1 was being checked")
}

// slowTwins tells when a twin is being stopped, and waits.
type slowTwins struct {
	contract.Twins
	stop func(id string)
}

func (s slowTwins) Stop(id string) error {
	s.stop(id)
	return s.Twins.Stop(id)
}

// A twin can take 40 s to end: a withdrawal doesn't wait for the one of a request that
// is about to merge.
func TestWithdrawDuringATwinsStop(t *testing.T) {
	e := withdrawSetup(t)
	x := e.inReview(over("x"))
	y := e.checked(lift("y"))
	e.ok(e.approve(x))
	if len(e.b.TwinLinks(x)) == 0 {
		t.Fatal("x has no twin")
	}
	stops := 0
	e.b.Twins = slowTwins{e.b.Twins, func(id string) {
		if stops++; id != x || stops > 1 {
			t.Errorf("stop %d is of %s", stops, id)
			return
		}
		clicked := make(chan error, 1)
		go func() { clicked <- e.click(y, api.StopChecks, 1) }()
		select {
		case err := <-clicked:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("the click waits for the twin of another request")
		}
	}}
	e.one()
	e.want(x, store.Applied)
	if stops != 1 {
		t.Errorf("%d stops", stops)
	}
	e.ended(y, "while round 1 was being checked")
}

// lateStore changes a request just before the write that rejects it.
type lateStore struct {
	store.Store
	before func()
}

func (s *lateStore) Transition(id string, to store.State, fn func(*store.Request) error) (store.Request, error) {
	if f := s.before; f != nil && to == store.Rejected {
		s.before = nil
		f()
	}
	return s.Store.Transition(id, to, fn)
}

// The phase and the round are checked in the write itself: what changes just before it
// still counts.
func TestWithdrawChecksInTheWrite(t *testing.T) {
	for name, change := range map[string]func(e *withdrawEnv, x string) error{
		"the phase": func(e *withdrawEnv, x string) error {
			_, err := e.st.Transition(x, store.Review, nil)
			return err
		},
		"the round": func(e *withdrawEnv, x string) error {
			_, err := e.st.Update(x, func(r *store.Request) error {
				n := *r.Latest()
				n.N = 2
				r.Rounds = append(r.Rounds, n)
				return nil
			})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := withdrawSetup(t)
			x := e.checked(over("x"))
			changed := false
			e.b.Store = &lateStore{e.b.Store, func() { changed = true; e.ok(change(e, x)) }}
			if err := e.click(x, api.StopChecks, 1); code(err) != api.CodeWrongState {
				t.Errorf("the click: %v", err)
			}
			if r := e.get(x); !changed || r.State == store.Rejected || r.Decision != nil {
				t.Errorf("changed %v, then %s %+v", changed, r.State, r.Decision)
			}
		})
	}
}

// What the card showed must still hold: the phase and the round, and that it isn't
// merged. Else the answer is wrong_state and nothing changes.
func TestWithdrawRefuses(t *testing.T) {
	e := withdrawSetup(t)
	refuse := func(what, id, phase string, round int) {
		t.Helper()
		was := e.get(id)
		if err := e.click(id, phase, round); code(err) != api.CodeWrongState {
			t.Errorf("%s: %v", what, err)
		}
		if now := e.get(id); !reflect.DeepEqual(now, was) {
			t.Errorf("%s changed it: %+v", what, now)
		}
	}
	q := e.create("q", "lift")
	refuse("queued", q, api.StopChecks, 0)
	refuse("queued, as approved", q, api.StopMerge, 0)

	x := e.checked(over("x"))
	refuse("another round's checks", x, api.StopChecks, 2)
	refuse("no round", x, api.StopChecks, 0)
	refuse("in its checks, as approved", x, api.StopMerge, 1)
	e.one()
	refuse("in review", x, api.StopChecks, 1)
	refuse("in review, as approved", x, api.StopMerge, 1)

	e.ok(e.approve(x))
	refuse("approved, as in its checks", x, api.StopChecks, 1)
	// A rebase added a round. The card names the one that was approved.
	if _, err := e.st.Update(x, func(r *store.Request) error {
		n := *r.Latest()
		n.N, n.Kind = 2, store.RoundRebase
		r.Rounds = append(r.Rounds, n)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	refuse("a round nobody approved", x, api.StopMerge, 2)
	ws := &hookWS{memWS: e.ws, mergedErr: errors.New("git is broken")}
	e.b.WS = ws
	if err := e.click(x, api.StopMerge, 1); err == nil {
		t.Error("withdrawn, though nobody knows whether it is merged")
	}
	e.want(x, store.Approved)
	ws.mergedErr = nil
	// A crash came between the merge and the save.
	head, _ := e.ws.Head(e.ctx)
	e.ws.main = e.ws.put(head, e.ws.commits[head].files, "x", [][2]string{{"Cuttle-Request", x}, {"Cuttle-Approved-By", "admin"}})
	refuse("merged already", x, api.StopMerge, 1)
	e.ws.main = head
	e.ok(e.click(x, api.StopMerge, 1))
	refuse("withdrawn already", x, api.StopMerge, 1)
	e.ended(x, approvedByAdmin)

	if _, err := e.s.Stop(e.ctx, front, x, api.StopBody{Phase: "working", Round: 1}); code(err) != api.CodeValidation {
		t.Errorf("a phase there isn't: %v", err)
	}
}

// Only a person who is signed in on the front page withdraws.
func TestWhoMayWithdraw(t *testing.T) {
	e := withdrawSetup(t)
	x := e.inReview(over("x"))
	e.ok(e.approve(x))
	y := e.checked(lift("y"))
	for name, c := range map[string]struct {
		c    api.Caller
		code string
	}{
		"an agent":             {agent, api.CodeForbidden},
		"front with a token":   {api.Caller{User: "admin", From: authz.Front, Token: "laptop"}, api.CodeForbidden},
		"a service":            {api.Caller{From: authz.Service, Service: "reef"}, api.CodeForbidden},
		"a unit page":          {unitPage, api.CodeForbidden},
		"a twin":               {api.Caller{User: "admin", From: authz.Twin}, api.CodeForbidden},
		"no kind":              {api.Caller{User: "admin"}, api.CodeForbidden},
		"nobody, on the front": {api.Caller{From: authz.Front}, api.CodeUnauthenticated},
	} {
		for id, phase := range map[string]string{x: api.StopMerge, y: api.StopChecks} {
			if _, err := e.s.Stop(e.ctx, c.c, id, api.StopBody{Phase: phase, Round: 1}); code(err) != c.code {
				t.Errorf("%s, %s: %v", name, phase, err)
			}
		}
	}
	e.want(x, store.Approved)
	e.want(y, store.Gating)
	// The control, and anyone: not only who filed or approved it. The decision names both
	// people, and the reason is cleaned and cut as any text of a person.
	reason := "a\x00b\u202e\n" + strings.Repeat("é", maxReasonText)
	kept := "ab\n" + strings.Repeat("é", maxReasonText-3)
	for _, w := range []struct{ id, phase, said string }{
		{x, api.StopMerge, approvedByAdmin},
		{y, api.StopChecks, "while round 1 was being checked"},
	} {
		d, err := e.s.Stop(e.ctx, asUser("carol"), w.id, api.StopBody{Phase: w.phase, Round: 1, Reason: reason})
		if err != nil || len(d.Can) != 0 {
			t.Errorf("%s by a person: can %v, %v", w.phase, d.Can, err)
		}
		if got := e.want(w.id, store.Rejected).Decision; got.By != "carol" || got.Withdrawn != w.said || got.Reason != kept {
			t.Errorf("%s by a person: by %q, %q, a reason of %d bytes", w.phase, got.By, got.Withdrawn, len(got.Reason))
		}
	}
}

// With a remote: what is out for CI isn't withdrawn, what waits behind it is, and one
// withdrawn while its commit is staged isn't pushed.
func TestWithdrawWithARemote(t *testing.T) {
	base, fr, _ := remoteEnv(t)
	e := &withdrawEnv{withOrderGate(base), stopSvc(t, base)}
	x := e.inReview(over("x"))
	b := e.inReview(lift("b"))
	e.ok(e.approve(x))
	e.b.WS = &hookWS{memWS: e.ws, head: func() { e.ok(e.click(x, api.StopMerge, 1)) }}
	e.one()
	if r := e.get(x); r.Remote != nil || !slices.Contains(e.ws.drops, x) {
		t.Errorf("its staged commit is left: %+v %v", r.Remote, e.ws.drops)
	}
	e.ended(x, approvedByAdmin)
	if len(fr.branches) != 0 {
		t.Errorf("pushed: %v", fr.branches)
	}

	h := e.inReview(map[string]string{"units/overview/hmi/src/h.svelte": "h"})
	e.ok(e.approve(h))
	for _, phase := range []store.RemotePhase{store.RemoteStaged, store.RemoteWaiting} {
		for e.get(h).Remote == nil || e.get(h).Remote.Phase != phase {
			e.one()
		}
		if err := e.click(h, api.StopMerge, 1); code(err) != api.CodeWrongState {
			t.Errorf("%s: %v", phase, err)
		}
		if got := canOf(t, e.s, front, h); !slices.Equal(got, []string{api.CanStopCI}) {
			t.Errorf("%s: can %v", phase, got)
		}
	}
	e.want(h, store.Approved)
	e.ok(e.approve(b))
	e.b.Step(e.ctx) // notes that b waits
	if r := e.get(b); r.Remote == nil || r.Remote.Phase != store.RemoteFailed {
		t.Fatalf("b doesn't wait: %+v", r.Remote)
	}
	e.ok(e.click(b, api.StopMerge, 1))
	e.want(b, store.Rejected)
}

// The runner whose round is checked hears that the request ended, and takes other work.
func TestWithdrawFreesTheRunner(t *testing.T) {
	e := withdrawSetup(t)
	x, l := e.lease()
	e.fetch(l)
	if _, err := e.upload1(l, upBody(t, liftFiles, runnerapi.Result{})); err != nil {
		t.Fatal(err)
	}
	beat := func() runnerapi.Status {
		a, err := e.b.Heartbeat(e.ctx, e.run.c, l.Lease, runnerapi.HeartbeatBody{Round: 1})
		e.ok(err)
		return a.Status
	}
	e.g.held.Store(x, untilStopped)
	e.stopped(x, func() {
		if s := beat(); s == runnerapi.StatusEnded {
			t.Errorf("before: %s", s)
		}
		e.ok(e.click(x, api.StopChecks, 1))
	})
	if s := beat(); s != runnerapi.StatusEnded {
		t.Errorf("after: %s", s)
	}
	e.ended(x, "while round 1 was being checked")
	y, n := e.lease()
	if n.Request != y {
		t.Errorf("the next lease: %+v", n)
	}
}

// Errors of the steps before a withdrawal don't keep its record from being written.
func TestWithdrawAfterErrors(t *testing.T) {
	e := withdrawSetup(t)
	x := e.inReview(over("x"))
	e.ok(e.approve(x))
	was := e.get(x)
	e.b.errs[x], e.b.skip[x] = MaxErrors-1, true
	e.ok(e.click(x, api.StopMerge, 1))
	if e.b.errs[x] != 0 || e.b.skip[x] {
		t.Errorf("errors %d, skipped %v", e.b.errs[x], e.b.skip[x])
	}
	e.b.giveUp(was, errors.New("the step that ran meanwhile")) // its third error
	e.ended(x, approvedByAdmin)
}

// can offers the withdrawal exactly when the call takes it.
func TestCanWithdraw(t *testing.T) {
	e := withdrawSetup(t)
	x := e.checked(over("x"))
	want := func(w ...string) {
		t.Helper()
		if got := canOf(t, e.s, front, x); !slices.Equal(got, w) {
			t.Errorf("can %v, want %v", got, w)
		}
	}
	want(api.CanStopChecks)
	if got := canOf(t, e.s, agent, x); len(got) != 0 {
		t.Errorf("an agent can %v", got)
	}
	e.one()
	want()
	e.ok(e.approve(x))
	want(api.CanStopMerge)
	e.one()
	e.want(x, store.Applied)
	want()
	x, _ = e.lease()
	e.want(x, store.Working)
	want()
}

// A write for an approval is refused when it isn't that approval any more, and the
// merge names nobody but an approver.
func TestStillApproved(t *testing.T) {
	e := withdrawSetup(t)
	x := e.inReview(over("x"))
	e.ok(e.approve(x))
	was := e.get(x)
	if err := stillApproved(e.get(x), was); err != nil {
		t.Error(err)
	}
	for name, edit := range map[string]func(*store.Request){
		"withdrawn":      func(r *store.Request) { r.State = store.Rejected },
		"a reject":       func(r *store.Request) { r.Decision.Kind = store.Reject },
		"no decision":    func(r *store.Request) { r.Decision = nil },
		"another person": func(r *store.Request) { r.Decision.By = "ben" },
		"later":          func(r *store.Request) { r.Decision.At = r.Decision.At.Add(time.Second) },
		"another round":  func(r *store.Request) { r.Decision.Round = 2 },
		"a new commit":   func(r *store.Request) { r.Latest().Commit = "other" },
	} {
		cur := e.get(x)
		edit(&cur)
		if stillApproved(cur, was) == nil {
			t.Errorf("%s: still approved", name)
		}
	}
	was.Decision.Kind = store.Reject
	if tr, err := mergeTrailers(was); err == nil {
		t.Errorf("a merge that names who rejected it: %v", tr)
	}
}
