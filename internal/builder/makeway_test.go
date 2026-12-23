package builder

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

var (
	green = []CIResult{{State: CIPass, Seen: true}}
	red   = []CIResult{{State: CIFail, Seen: true, Detail: "no"}}
)

// wayEnv has a change on the plant, and h, approved, whose commit is out for CI.
type wayEnv struct {
	*orderEnv
	fr     *fakeRemote
	ck     *clock
	target string
	h      string
	staged string // h's commit
}

func waySetup(t *testing.T) *wayEnv {
	e, fr, ck, target := remoteOrder(t)
	w := &wayEnv{orderEnv: e, fr: fr, ck: ck, target: target, h: e.inReview(over("h"))}
	return w
}

// out approves h and steps until it is staged, or until it waits for CI.
func (e *wayEnv) out(phase store.RemotePhase) {
	e.t.Helper()
	e.ok(e.approve(e.h))
	e.one()
	if phase == store.RemoteWaiting {
		e.one()
	}
	r := e.get(e.h)
	if r.Remote == nil || r.Remote.Phase != phase {
		e.t.Fatalf("h: %+v", r.Remote)
	}
	e.staged = r.Remote.Staged
}

// reviewed is a revert of target that waits for its approval.
func (e *wayEnv) reviewed() string {
	e.t.Helper()
	rv := e.revert(e.target)
	for e.get(rv).State != store.Review {
		e.one()
	}
	return rv
}

func (e *wayEnv) quiet(what string) {
	e.t.Helper()
	if did, err := e.b.Step(e.ctx); did || err != nil {
		e.t.Errorf("%s: %v %v", what, did, err)
	}
}

// back checks that h was put back for rv, as a whole: approved as before, with nothing
// of its commit left to land, no error and no interruption.
func (e *wayEnv) back(rv string, was store.Request) {
	e.t.Helper()
	r := e.want(e.h, store.Approved)
	if r.Remote == nil || r.Remote.Phase != store.RemoteFailed || r.Remote.Staged != "" || r.Remote.Onto != "" ||
		r.Remote.Detail != "its wait for CI was ended for the revert "+rv+", which "+e.get(rv).Decision.By+" approved" {
		e.t.Errorf("h: %+v", r.Remote)
	}
	if err := stillApproved(r, was); err != nil || len(r.Rounds) != len(was.Rounds) || len(r.Flags) != len(was.Flags) {
		e.t.Errorf("it isn't as it was approved: %v %+v", err, r)
	}
	if e.b.errs[e.h] != 0 || r.Interrupted != was.Interrupted {
		e.t.Errorf("errors %d, interruptions %d", e.b.errs[e.h], r.Interrupted)
	}
	if _, due := e.b.ciDue[e.h]; due {
		e.t.Error("its CI is still due")
	}
}

// approveBy is approve by another person than admin.
func (e *wayEnv) approveBy(id, who string) {
	e.t.Helper()
	r := e.get(id)
	l := r.Latest()
	_, err := e.st.Transition(id, store.Approved, store.Approval(who, time.Now(), l.N, l.Commit, l.Tree, ""))
	e.ok(err)
}

// lands steps id, green, from wherever its approval is until it is on the plant.
func (e *wayEnv) lands(id string) {
	e.t.Helper()
	for i := 0; e.get(id).State != store.Applied; i++ {
		if i > 9 {
			e.t.Fatalf("%s doesn't land: %+v", id, e.get(id))
		}
		e.ck.add(11 * time.Second)
		e.one()
	}
}

// neverLanded checks that h's first commit isn't on main.
func (e *wayEnv) neverLanded() {
	e.t.Helper()
	for c := e.ws.main; c != ""; c = e.ws.commits[c].parent {
		if c == e.staged {
			e.t.Error("the commit that was put back is on main")
		}
	}
}

// says is what the card of id says of its wait.
func (e *wayEnv) says(id string) string {
	all, _ := e.st.List()
	if w := waitingTurn(all, e.get(id), e.b.turnView(all, id)); w != nil {
		return w.Text
	}
	return ""
}

// The whole way: the request in front is put back at once, the revert goes to the plant,
// and then the other one goes on by itself, in its old turn, with a commit and a CI run
// of its own.
func TestARevertGoesPastCI(t *testing.T) {
	for _, phase := range []store.RemotePhase{store.RemoteStaged, store.RemoteWaiting} {
		t.Run(string(phase), func(t *testing.T) {
			e := waySetup(t)
			y := e.inReview(map[string]string{"units/overview/hmi/src/y.svelte": "y"})
			rv := e.reviewed()
			e.out(phase)
			e.ok(e.approve(y))
			e.b.Step(e.ctx) // the card of y says what it waits for
			if phase == store.RemoteWaiting {
				e.quiet("CI not due")
			}
			was, reads := e.get(e.h), e.fr.count("ci")
			e.staged = was.Remote.Staged
			e.sink.events = nil

			e.approveBy(rv, "bea")
			if s := e.says(rv); s != "ending the wait for CI of "+e.h+"; this goes first" {
				t.Errorf("the revert's card before the step: %q", s)
			}
			e.one() // CI isn't due
			e.back(rv, was)
			if r := e.want(rv, store.Approved); r.Remote == nil || r.Remote.Phase != store.RemoteStaged {
				t.Errorf("the revert: %+v", r.Remote)
			}
			if e.fr.count("ci") != reads || e.fr.branches[e.h] != "" || !slices.Contains(e.ws.drops, e.h) {
				t.Errorf("left: %v %v", e.fr.branches, e.ws.drops)
			}
			if len(e.sink.events) != 1 || e.sink.events[0].Text != "The wait for CI was ended: the revert "+rv+", which bea approved, goes first. CI starts again after it." {
				t.Errorf("the activity: %+v", e.sink.events)
			}
			goesFirst := func(when string) {
				t.Helper()
				e.back(rv, was)
				if s := e.says(e.h); s != "waiting for the revert "+rv+", which goes first; its CI starts again after it" {
					t.Errorf("%s, h's card: %q", when, s)
				}
				if s := e.says(rv); s != "" {
					t.Errorf("%s, the revert's card: %q", when, s)
				}
			}
			goesFirst("staged")
			e.one()
			e.quiet("the revert waits for CI")
			goesFirst("waiting for CI")
			e.fr.ci = green
			e.lands(rv)
			e.neverLanded()

			// h before y, though y's approval was saved before h was put back.
			for e.get(e.h).Remote.Phase != store.RemoteStaged {
				e.one()
			}
			r := e.get(e.h)
			if r.Remote.Staged == e.staged || r.Remote.Onto != e.ws.main || r.Latest().Kind != store.RoundRebase || len(r.Latest().Gate) == 0 {
				t.Errorf("h goes on: %+v %+v", r.Remote, r.Latest())
			}
			e.lands(e.h)
			if m := e.get(e.h).Merge; m != r.Remote.Staged || !slices.Contains(e.fr.ciAsked, m) || e.fr.remoteMain != m {
				t.Errorf("landed %s, staged %s, CI asked for %v", m, r.Remote.Staged, e.fr.ciAsked)
			}
			e.want(y, store.Approved)
			e.lands(y)
			e.neverLanded()
		})
	}
}

// Nothing but an approved revert goes past, and never past a merge.
func TestWhatGoesPastNoCI(t *testing.T) {
	e := waySetup(t)
	e.out(store.RemoteWaiting)
	quiet := func(what string) {
		t.Helper()
		if r := e.get(e.h); r.Remote.Phase != store.RemoteWaiting || r.Remote.Staged != e.staged {
			t.Errorf("%s: %+v", what, r.Remote)
		}
	}
	rv := e.revert(e.target)
	e.one()
	quiet("queued, then in its checks")
	e.quiet("in review")
	e.want(rv, store.Review)
	quiet("in review")
	z := e.create("x", "lift")
	if _, err := e.st.Transition(z, store.Rejected, func(x *store.Request) error {
		x.Decision = &store.Decision{Kind: store.Reject, By: "ana"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	quiet("a rejection")

	// CI turned green first. h is on main and its push is pending: the revert waits.
	e.fr.ci, e.fr.pushMain = green, errors.New("no network")
	e.ck.add(11 * time.Second)
	e.one()
	e.want(e.h, store.Applying)
	e.ok(e.approve(rv))
	for range 3 {
		e.b.Step(e.ctx)
	}
	if r := e.want(e.h, store.Applying); r.Merge != e.staged || e.ws.main != e.staged {
		t.Errorf("h: %+v", r)
	}
	if r := e.want(rv, store.Approved); r.Remote == nil || r.Remote.Detail != "waits for "+e.h+" to reach the remote" {
		t.Errorf("the revert: %+v", r.Remote)
	}
	e.fr.pushMain = nil
	e.ck.add(time.Hour)
	e.lands(e.h)
	e.lands(rv)
	if r := e.get(rv); r.Base != e.staged {
		t.Error("the revert wasn't checked against what landed")
	}
}

// A revert whose step can't go on before a restart puts nothing back, and h lands.
func TestARevertThatIsSkippedGoesPastNothing(t *testing.T) {
	e := waySetup(t)
	rv := e.reviewed()
	e.out(store.RemoteWaiting)
	e.ok(e.approve(rv))
	e.b.skip[rv] = true
	e.b.Step(e.ctx)
	if r := e.get(e.h); r.Remote.Staged != e.staged {
		t.Errorf("h: %+v", r.Remote)
	}
	e.fr.ci = green
	e.ck.add(11 * time.Second)
	e.one()
	if r := e.want(e.h, store.Applied); r.Merge != e.staged {
		t.Errorf("merge %s", r.Merge)
	}
}

// The approval of the revert and a CI that turns green: h lands whole or not at all.
func TestARevertAgainstAGreenCI(t *testing.T) {
	t.Run("approved first", func(t *testing.T) {
		e := waySetup(t)
		rv := e.reviewed()
		e.out(store.RemoteWaiting)
		was, main := e.get(e.h), e.ws.main
		e.fr.ci = green
		e.fr.onCI = func() { e.fr.onCI = nil; e.ok(e.approve(rv)) }
		e.ck.add(11 * time.Second)
		e.one()
		if e.want(e.h, store.Approved); e.ws.main != main {
			t.Fatal("h landed")
		}
		e.one()
		e.back(rv, was)
		e.lands(rv)
		e.neverLanded()
		e.lands(e.h)
		e.neverLanded()
	})
	t.Run("landed first", func(t *testing.T) {
		e := waySetup(t)
		rv := e.reviewed()
		e.out(store.RemoteWaiting)
		e.fr.ci = green
		// Between Land and the move to applying.
		e.b.WS = &landWS{memWS: e.ws, landed: func() { e.ok(e.approve(rv)) }}
		e.ck.add(11 * time.Second)
		e.one()
		if r := e.want(e.h, store.Applied); r.Merge != e.staged {
			t.Errorf("merge %s", r.Merge)
		}
		e.lands(rv)
		if e.get(rv).Base != e.staged {
			t.Error("the revert wasn't checked against what landed")
		}
	})
	t.Run("landed, and then a crash", func(t *testing.T) {
		e := waySetup(t)
		rv := e.reviewed()
		e.out(store.RemoteWaiting)
		e.ws.main = e.staged // the store write is lost
		e.ok(e.approve(rv))
		e.one()
		if r := e.want(e.h, store.Applied); r.Merge != e.staged || e.fr.remoteMain != e.staged {
			t.Errorf("h: %+v", r)
		}
		e.fr.ci = green
		e.lands(rv)
	})
}

// landWS calls landed once Land has moved main, and fails DropStage with dropErr.
type landWS struct {
	*memWS
	landed    func()
	merged    func()
	mergedErr error
	dropErr   error
}

func (w *landWS) Land(ctx context.Context, m MergeSpec, staged string) (string, error) {
	c, err := w.memWS.Land(ctx, m, staged)
	if f := w.landed; f != nil && err == nil {
		w.landed = nil
		f()
	}
	return c, err
}

func (w *landWS) Merged(ctx context.Context, id string) (string, bool, error) {
	if f := w.merged; f != nil {
		w.merged = nil
		f()
	}
	if w.mergedErr != nil {
		return "", false, w.mergedErr
	}
	return w.memWS.Merged(ctx, id)
}

func (w *landWS) DropStage(ctx context.Context, id string) error {
	if w.dropErr != nil {
		return w.dropErr
	}
	return w.memWS.DropStage(ctx, id)
}

// The remote doesn't delete the branch and git doesn't drop the ref, or a restart comes
// before both: the revert goes, and what was left lands nothing.
func TestAPutBackThatLeavesSomething(t *testing.T) {
	e := waySetup(t)
	rv := e.reviewed()
	e.out(store.RemoteWaiting)
	was := e.get(e.h)
	e.fr.deleteErr = errors.New("no network")
	e.b.WS = &landWS{memWS: e.ws, dropErr: errors.New("git is broken")}
	e.ok(e.approve(rv))
	e.one()
	e.back(rv, was)
	if e.fr.branches[e.h] != e.staged {
		t.Fatal("nothing is left: this tests nothing")
	}
	if e.fr.deleteIn <= 0 || e.fr.deleteIn > dropTime {
		t.Errorf("the revert waits %s for the remote", e.fr.deleteIn)
	}
	e.b.ciDue = map[string]time.Time{} // a restart
	e.ok(e.b.Recover(e.ctx))
	e.fr.ci = green // for the old commit too
	e.lands(rv)
	e.neverLanded()
	e.lands(e.h)
	e.neverLanded()
	if m := e.get(e.h).Merge; e.fr.branches[e.h] != m {
		t.Errorf("the branch that was left is at %s, not at %s", e.fr.branches[e.h], m)
	}
}

// updStore fails, or runs before, the writes that change no state.
type updStore struct {
	store.Store
	before func()
	err    error
}

func (s *updStore) Update(id string, fn func(*store.Request) error) (store.Request, error) {
	if f := s.before; f != nil {
		s.before = nil
		f()
	}
	if s.err != nil {
		return store.Request{}, s.err
	}
	return s.Store.Update(id, fn)
}

// The put-back itself fails: nothing has changed, the loop doesn't spin, h doesn't land,
// and it is tried again.
func TestAPutBackThatFails(t *testing.T) {
	e := waySetup(t)
	rv := e.reviewed()
	e.out(store.RemoteWaiting)
	was := e.get(e.h)
	st := &updStore{Store: e.b.Store, err: errors.New("the disk is full")}
	e.b.Store = st
	e.ok(e.approve(rv))
	e.quiet("the disk is full")
	e.fr.ci = green
	e.ck.add(11 * time.Second)
	e.one()
	e.quiet("green, but the revert goes first")
	if r := e.want(e.h, store.Approved); r.Remote.Staged != e.staged || e.fr.branches[e.h] != e.staged {
		t.Errorf("h changed: %+v", r.Remote)
	}
	st.err = nil
	ws := &landWS{memWS: e.ws, mergedErr: errors.New("git is broken")}
	e.b.WS = ws
	e.quiet("nobody knows whether it is merged")
	ws.mergedErr = nil
	e.one()
	e.back(rv, was)
	e.lands(rv)
}

// A person ends the wait of the one in front at the same moment: that counts, and the
// revert goes.
func TestAPersonStopsWhatIsPutBack(t *testing.T) {
	e := waySetup(t)
	rv := e.reviewed()
	e.out(store.RemoteWaiting)
	e.ok(e.approve(rv))
	stop := func() {
		_, err := e.b.Stop(e.ctx, e.h, "ana", api.StopBody{Phase: api.StopCI})
		e.ok(err)
	}
	e.b.WS = &landWS{memWS: e.ws, merged: stop}
	e.sink.events = nil
	e.one()
	if r := e.want(e.h, store.Review); !strings.Contains(r.Remote.Detail, "stopped by ana") || e.b.errs[e.h] != 0 || len(e.sink.events) != 0 {
		t.Errorf("h: %+v, %d errors, %+v", r.Remote, e.b.errs[e.h], e.sink.events)
	}
	if r := e.get(rv); r.Remote == nil || r.Remote.Phase != store.RemoteStaged {
		t.Errorf("the revert: %+v", r.Remote)
	}

	// Stopped, approved again and staged again before the write: another commit.
	e = waySetup(t)
	rv = e.reviewed()
	e.out(store.RemoteWaiting)
	e.ok(e.approve(rv))
	e.b.Store = &updStore{Store: e.b.Store, before: func() {
		_, err := e.st.Update(e.h, func(x *store.Request) error { x.Remote.Staged = "another"; return nil })
		e.ok(err)
	}}
	all, _ := e.st.List()
	e.b.makeWay(e.ctx, all)
	if r := e.get(e.h); r.Remote.Staged != "another" || e.fr.branches[e.h] == "" {
		t.Errorf("another commit was put back: %+v", r.Remote)
	}
	// Approved by someone else before the write: another approval.
	e.b.Store = &updStore{Store: e.st, before: func() {
		_, err := e.st.Transition(e.h, store.Review, nil)
		e.ok(err)
		was := e.get(e.h)
		l := was.Latest()
		_, err = e.st.Transition(e.h, store.Approved, store.Approval("ben", time.Now(), l.N, l.Commit, l.Tree, ""))
		e.ok(err)
	}}
	all, _ = e.st.List()
	e.b.makeWay(e.ctx, all)
	if r := e.get(e.h); r.Remote.Staged != "another" || e.fr.branches[e.h] == "" {
		t.Errorf("another approval was put back: %+v", r.Remote)
	}
	// Put back, the request can be withdrawn, and stopping its CI is over.
	e.one()
	if err := func() error {
		_, err := e.b.Stop(e.ctx, e.h, "ana", api.StopBody{Phase: api.StopCI})
		return err
	}(); err == nil {
		t.Error("a wait was stopped that is over")
	}
	if _, err := e.b.Stop(e.ctx, e.h, "ana", api.StopBody{Phase: api.StopMerge, Round: 1}); err != nil {
		t.Error(err)
	}
	e.fr.ci = green
	e.lands(rv)
	e.neverLanded()
}

// Two approved reverts go in the order of their approvals, and the second one doesn't
// go past the first.
func TestTwoRevertsGoPastCI(t *testing.T) {
	e := waySetup(t)
	target2 := func() string { // a second change on the plant
		id := e.inReview(map[string]string{"units/overview/hmi/src/t2.svelte": "2"})
		e.ok(e.approve(id))
		e.fr.ci = green
		e.lands(id)
		e.fr.ci = nil
		return id
	}()
	r1 := e.reviewed()
	e.target = target2
	r2 := e.reviewed()
	e.out(store.RemoteWaiting)
	was := e.get(e.h)
	e.ok(e.approve(r2))
	e.ok(e.approve(r1))
	e.one()
	// What happened stays on the card; what it waits for is the revert that is next.
	card := func(next string) {
		t.Helper()
		e.back(r2, was)
		if s := e.says(e.h); s != "waiting for the revert "+next+", which goes first; its CI starts again after it" {
			t.Errorf("h's card: %q", s)
		}
	}
	card(r2)
	e.one()
	e.quiet("the first one waits for CI")
	card(r2)
	if a, b := e.get(r2).Remote, e.get(r1).Remote; a.Phase != store.RemoteWaiting || b == nil || b.Detail != "waits for "+r2+" to reach the remote" {
		t.Errorf("first %+v, second %+v", a, b)
	}
	e.fr.ci = green
	e.lands(r2)
	e.want(r1, store.Approved)
	card(r1)
	if s := e.says(r1); s != "" {
		t.Errorf("the second revert is next, and its card says %q", s)
	}
	e.lands(r1)
	if e.want(e.h, store.Approved); e.get(e.h).Remote.Staged != "" {
		t.Error("h went before the second revert")
	}
	e.lands(e.h)
	e.neverLanded()
}

// Put back, then back in review and approved again while another request holds main: the
// card says which one it waits for, not what happened to the approval before.
func TestAPutBackIsNotSaidOfTheNextApproval(t *testing.T) {
	e := waySetup(t)
	y := e.inReview(map[string]string{"units/overview/hmi/src/y.svelte": "y"})
	rv := e.reviewed()
	e.out(store.RemoteWaiting)
	e.ok(e.approve(rv))
	e.one()
	e.fr.ci = green
	e.lands(rv)
	e.g.held.Store(e.h, func(context.Context) ([]store.GateStep, error) {
		return []store.GateStep{{Unit: "lift", Step: store.StepTest, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}}, nil
	})
	for i := 0; e.get(e.h).State != store.Review; i++ {
		if i > 9 {
			t.Fatalf("h isn't sent back: %+v", e.get(e.h))
		}
		e.ck.add(11 * time.Second)
		e.b.Step(e.ctx)
	}
	e.g.held.Delete(e.h)
	e.fr.ci = nil

	// Its next round, on main as it is now.
	head, err := e.ws.Head(e.ctx)
	e.ok(err)
	files := clone(e.ws.commits[head].files)
	files["units/overview/hmi/src/h2.svelte"] = "h2"
	e.ws.mu.Lock()
	c := e.ws.put(head, files, "round", nil)
	e.ws.mu.Unlock()
	now := time.Now()
	_, err = e.st.Transition(e.h, store.Queued, store.From(store.Review, func(x *store.Request) error {
		x.NextRound = store.RoundComment
		return nil
	}))
	e.ok(err)
	_, err = e.st.Transition(e.h, store.Working, func(x *store.Request) error {
		x.Base = head
		x.Rounds = append(x.Rounds, store.Round{N: len(x.Rounds) + 1, Kind: store.RoundComment, Agent: "fake", StartedAt: now, EndedAt: &now})
		return nil
	})
	e.ok(err)
	_, err = e.st.Transition(e.h, store.Gating, func(x *store.Request) error {
		x.Latest().Commit, x.Latest().Tree = c, treeOf(files)
		x.Flags = nil
		return nil
	})
	e.ok(err)
	for i := 0; e.get(e.h).State != store.Review; i++ {
		if i > 9 {
			t.Fatalf("h isn't in review again: %+v", e.get(e.h))
		}
		e.one()
	}

	e.ok(e.approve(y))
	for i := 0; e.get(y).Remote == nil || e.get(y).Remote.Phase != store.RemoteWaiting; i++ {
		if i > 9 {
			t.Fatalf("y isn't out: %+v", e.get(y))
		}
		e.one()
	}
	e.ok(e.approve(e.h))
	e.quiet("the card of h says what it waits for")
	if r := e.want(e.h, store.Approved); r.Remote == nil || r.Remote.Detail != "waits for "+y+" to reach the remote" {
		t.Errorf("h's card: %+v", r.Remote)
	}
	if s := e.says(e.h); s != "" {
		t.Errorf("and beside it: %q", s)
	}
}

// The revert doesn't land after all: h goes on by itself, before one approved later.
func TestARevertThatWentPastDoesNotLand(t *testing.T) {
	for name, end := range map[string]func(e *wayEnv, rv string){
		"withdrawn": func(e *wayEnv, rv string) {
			if _, err := e.b.Stop(e.ctx, rv, "ana", api.StopBody{Phase: api.StopMerge, Round: 1}); err != nil {
				e.t.Error(err)
			}
		},
		"its checks fail": func(e *wayEnv, rv string) {},
	} {
		t.Run(name, func(t *testing.T) {
			e := waySetup(t)
			y := e.inReview(map[string]string{"units/overview/hmi/src/y.svelte": "y"})
			rv := e.reviewed()
			e.ws.commitOnMain(map[string]string{"AGENTS.md": "other"}) // the revert is checked again
			e.ok(e.approve(e.h))
			for e.get(e.h).Remote == nil || e.get(e.h).Remote.Phase != store.RemoteWaiting {
				e.one()
			}
			e.staged = e.get(e.h).Remote.Staged
			e.ok(e.approve(y))
			e.quiet("the card of y says what it waits for")
			was := e.get(e.h)
			e.g.held.Store(rv, func(context.Context) ([]store.GateStep, error) {
				e.back(rv, was)
				if s := e.says(e.h); s != "waiting for the revert "+rv+", which goes first; its CI starts again after it" {
					t.Errorf("h's card: %q", s)
				}
				end(e, rv)
				return []store.GateStep{{Unit: "lift", Step: store.StepTest, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}}, nil
			})
			e.ok(e.approve(rv))
			e.one()
			if s := e.get(rv).State; s == store.Approved || s == store.Applied {
				t.Fatalf("the revert is %s", s)
			}
			e.fr.ci = green
			e.lands(e.h)
			e.neverLanded()
			e.want(y, store.Approved)
		})
	}
	t.Run("withdrawn before the loop saw it", func(t *testing.T) {
		e := waySetup(t)
		rv := e.reviewed()
		e.out(store.RemoteWaiting)
		e.ok(e.approve(rv))
		_, err := e.b.Stop(e.ctx, rv, "ana", api.StopBody{Phase: api.StopMerge, Round: 1})
		e.ok(err)
		e.quiet("nothing to do")
		if r := e.get(e.h); r.Remote.Staged != e.staged || r.Remote.Phase != store.RemoteWaiting {
			t.Errorf("h: %+v", r.Remote)
		}
		e.fr.ci = red
		e.ck.add(11 * time.Second)
		e.one()
		e.want(e.h, store.Review)
	})
}
