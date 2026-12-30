package builder

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// seen is what a card shows of id now.
func (e *orderEnv) seen(id string) ApplySeen {
	e.t.Helper()
	r := e.get(id)
	s := ApplySeen{Round: r.Decision.Round, Commit: r.Decision.Commit, Tree: r.Decision.Tree, At: r.Decision.At}
	if r.Remote != nil {
		s.Why = r.Remote.Trouble
	}
	g, _, err := e.b.goesAlong(e.ctx, r)
	e.ok(err)
	s.Along, s.Starts, s.Named = g.along, g.starts, g.named
	return s
}

func (e *orderEnv) click(id string) error {
	e.t.Helper()
	_, err := e.b.ApplyNow(e.ctx, id, "ana", e.seen(id))
	return err
}

// down is a remote that gives no answer to anything, or answers again.
func (f *fakeRemote) down(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mainErr, f.pushErr, f.ciErr, f.pushMain, f.holdsErr, f.deleteErr = err, err, err, err, err, err
}

// ----- a crash, or a failure, at every write and call of the way -----

var errCut = errors.New("cut off here")

// cutter counts what the builder does to the world, and cuts it off at one of them.
type cutter struct {
	mu    sync.Mutex
	n, at int
	how   string // "died after", "failed before", "done, reported failed"
	dead  bool
	what  []string
}

func (c *cutter) gone() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		return errCut
	}
	return nil
}

func (c *cutter) do(what string, f func() error) error {
	if err := c.gone(); err != nil {
		return err
	}
	c.mu.Lock()
	c.n++
	c.what = append(c.what, what)
	hit := c.n == c.at
	c.mu.Unlock()
	if hit && c.how == "failed before" {
		return errCut
	}
	err := f()
	if hit {
		c.mu.Lock()
		c.dead = c.how == "died after"
		c.mu.Unlock()
		return errCut
	}
	return err
}

type cutStore struct {
	store.Store
	c *cutter
}

func (s cutStore) Get(id string) (store.Request, error) {
	if err := s.c.gone(); err != nil {
		return store.Request{}, err
	}
	return s.Store.Get(id)
}
func (s cutStore) List() ([]store.Request, error) {
	if err := s.c.gone(); err != nil {
		return nil, err
	}
	return s.Store.List()
}
func (s cutStore) Update(id string, fn func(*store.Request) error) (r store.Request, err error) {
	cut := s.c.do("update", func() error { r, err = s.Store.Update(id, fn); return err })
	return r, cut
}
func (s cutStore) UpdateApplyNow(id string, fn func(*store.Request) error) (r store.Request, err error) {
	cut := s.c.do("apply now", func() error { r, err = s.Store.UpdateApplyNow(id, fn); return err })
	return r, cut
}
func (s cutStore) Transition(id string, to store.State, fn func(*store.Request) error) (r store.Request, err error) {
	cut := s.c.do("to "+string(to), func() error { r, err = s.Store.Transition(id, to, fn); return err })
	return r, cut
}

type cutGit struct {
	*memWS
	c *cutter
}

func (w cutGit) Merge(ctx context.Context, m MergeSpec) (s string, err error) {
	return s, w.c.do("merge", func() error { s, err = w.memWS.Merge(ctx, m); return err })
}
func (w cutGit) Land(ctx context.Context, m MergeSpec, staged string) (s string, err error) {
	return s, w.c.do("land", func() error { s, err = w.memWS.Land(ctx, m, staged); return err })
}

type cutRemote struct {
	*fakeRemote
	c *cutter
}

func (r cutRemote) PushMain(ctx context.Context, m string) error {
	return r.c.do("push", func() error { return r.fakeRemote.PushMain(ctx, m) })
}
func (r cutRemote) MainHolds(ctx context.Context, m string) (ok bool, err error) {
	return ok, r.c.do("holds", func() error { ok, err = r.fakeRemote.MainHolds(ctx, m); return err })
}

// plant remembers what its unit runs, as the reconciler does: a commit that is there
// already changes nothing.
type plant struct {
	c     *cutter
	runs  string
	swaps map[string]int // by commit, those of the running Cuttle
	sick  bool           // the unit can't run anything new: it is put back
}

func (p *plant) Apply(ctx context.Context, q contract.ApplyRequest) (contract.ApplyResult, error) {
	res := contract.ApplyResult{Commit: q.Commit, OK: true}
	err := p.c.do("apply", func() error {
		if p.runs != q.Commit {
			p.swaps[q.Commit]++
			if p.sick {
				res.OK = false
			} else {
				p.runs = q.Commit
			}
		}
		res.Units = []contract.UnitApply{{Unit: "lift", OK: res.OK, Commit: p.runs}}
		return nil
	})
	return res, err
}

type cutEnv struct {
	*orderEnv
	fr *fakeRemote
	ck *clock
	c  *cutter
	p  *plant
	rv string
	x  string // approved, and behind rv
}

// cutAt cuts the builder off at the at-th thing that it does from now on.
func (e *cutEnv) cutAt(at int, how string) *cutter {
	e.c.mu.Lock()
	defer e.c.mu.Unlock()
	e.c.n, e.c.at, e.c.how, e.c.what = 0, at, how, nil
	return e.c
}

func (e *cutEnv) wire(c *cutter, remote bool) {
	e.c, e.p.c = c, c
	e.b.Store, e.b.WS, e.b.Applier = cutStore{e.st, c}, cutGit{e.ws, c}, e.p
	e.b.Runs = func(string) (map[string]string, error) { return map[string]string{"lift": e.p.runs}, nil }
	e.b.Remote = nil
	if remote {
		e.b.Remote = cutRemote{e.fr, c}
	}
}

// behind puts the unit back to before id, as a start on an older commit does, or an apply
// that failed.
func (e *cutEnv) behind(id string) { e.p.runs = e.ws.commits[e.get(id).Merge].parent }

// restart is a new Cuttle on what is on disk: the start's commit, then Recover.
func (e *cutEnv) restart(remote bool) {
	e.t.Helper()
	old := e.b
	e.b = &Builder{Gate: old.Gate, Twins: old.Twins, Sink: old.Sink, ContextBuilder: old.ContextBuilder, State: old.State,
		Attachments: old.Attachments, NautVersion: old.NautVersion, Timeout: old.Timeout, Now: old.Now, Logf: old.Logf, RemoteTimes: old.RemoteTimes}
	e.wire(&cutter{}, remote)
	s := Start{Remote: e.b.Remote, List: e.st.List, Merges: func() ([]Merge, error) { return e.ws.Merges(e.ctx, "") },
		Exists: func(c string) bool { return e.ws.commits[c] != nil }, Holds: e.ws.holds, Wants: func(string, string) bool { return true }, Logf: e.t.Logf}
	s.Head, _ = e.ws.Head(e.ctx)
	plan, err := s.Plan(e.ctx)
	e.ok(err)
	e.p.swaps = map[string]int{}
	was := e.p.runs
	res := contract.ApplyResult{OK: true}
	e.p.runs = plan.Commit
	if m, merged, _ := e.ws.Merged(e.ctx, e.rv); e.p.sick && merged && e.ws.holds(plan.Commit, m) {
		e.p.runs, res.OK = plan.Back["lift"], false // it can't run the revert
	}
	res.Units = []contract.UnitApply{{Unit: "lift", OK: res.OK, Commit: e.p.runs, RolledBack: !res.OK && e.p.runs != ""}}
	e.b.Started(plan, res)
	if r := e.get(e.rv); r.Ahead() && was == r.Merge && e.p.runs != r.Merge {
		e.t.Fatalf("the restart took the revert off the plant: %s, on %s", was, e.p.runs)
	}
	e.ok(e.b.Recover(e.ctx))
}

// check holds after every step, whatever was cut off.
func (e *cutEnv) check(at string) {
	e.t.Helper()
	r := e.get(e.rv)
	head, _ := e.ws.Head(e.ctx)
	m, merged, _ := e.ws.Merged(e.ctx, e.rv)
	pushed := merged && e.fr.remoteMain == m
	switch {
	case r.Remote != nil && r.Remote.MainPushed && e.fr.remoteMain != m && e.get(e.x).Merge == "": // the other one, once merged, moves it on
		e.t.Fatalf("%s: it says pushed, and the remote has %q", at, e.fr.remoteMain)
	case merged && !pushed && e.b.Remote != nil && head != m && !r.State.Terminal():
		e.t.Fatalf("%s: something landed on the revert before its push", at)
	case merged && !pushed && e.b.Remote != nil && r.State == store.Applying && !holdsMain(r):
		e.t.Fatalf("%s: it doesn't hold main: %+v", at, r.Remote)
	case r.State == store.Failed || r.State == store.Review:
		e.t.Fatalf("%s: it ended as %s (%s)", at, r.State, r.FailedReason)
	case r.State.Terminal() && !pushed && e.b.Remote != nil && !r.Remote.MainPushed:
		e.t.Fatalf("%s: it ended as %s, and the remote doesn't have it", at, r.State)
	case r.Ahead() && r.Apply == nil:
		e.t.Fatalf("%s: applied, with no result", at)
	case e.p.swaps[m] > 1 && !e.p.sick:
		e.t.Fatalf("%s: applied %d times", at, e.p.swaps[m])
	}
}

// aheadCase is a revert that waits for a dead remote in one of the places it can, with
// another approval behind it, and a person who sends it onto the plant.
func aheadCase(t *testing.T, where string) *cutEnv {
	o, fr, ck, target := remoteOrder(t)
	e := &cutEnv{orderEnv: o, fr: fr, ck: ck, p: &plant{swaps: map[string]int{}}}
	x := e.inReview(map[string]string{"units/lift/programs/x.st": "x"})
	e.rv = e.revert(target)
	e.one()
	e.x = x
	e.want(e.rv, store.Review)
	head, _ := e.ws.Head(e.ctx)
	fr.remoteMain, e.p.runs = head, head
	e.wire(&cutter{}, true)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	e.ok(e.approve(e.rv))
	ck.add(time.Second)
	steps := map[string]int{"nothing tried": 0, "checkmain": 0, "refused": 0, "out for CI": 2, "red CI": 2, "merged": 2, "merged, refused": 2}[where]
	for range steps {
		e.one()
	}
	fr.down(errDown)
	switch where {
	case "merged":
		fr.mainErr, fr.ciErr = nil, nil
	case "merged, refused":
		fr.down(nil)
		fr.pushMain = &RefusedError{Why: "protected branch"}
	case "refused":
		fr.down(&RefusedError{Why: "the token is bad"})
	case "red CI":
		fr.down(nil)
		fr.ci = []CIResult{{State: CIFail, Seen: true}}
	}
	ck.add(11 * time.Second)
	if where != "nothing tried" {
		e.one()
	}
	fr.down(errDown)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	if s := e.get(e.rv).State; (s == store.Applying) != strings.HasPrefix(where, "merged") {
		t.Fatalf("%s: %s", where, s)
	}
	e.ok(e.approve(x))
	return e
}

// shards runs f for every place to cut at, 1, 2, 3 and so on, until it says that there
// are no more. Places are independent, so they run beside each other.
func shards(t *testing.T, name string, f func(t *testing.T, at int) (more bool)) {
	t.Helper()
	const n = 6
	if os.Getenv(sandbox.UnsafeEnv) != "1" { // t.Setenv allows no parallel subtests
		os.Setenv(sandbox.UnsafeEnv, "1")
		t.Cleanup(func() { os.Unsetenv(sandbox.UnsafeEnv) })
	}
	for s := range n {
		t.Run(fmt.Sprintf("%s/%d", name, s), func(t *testing.T) {
			t.Parallel()
			for at := s + 1; f(t, at); at += n {
			}
		})
	}
}

var waits = []string{"nothing tried", "checkmain", "refused", "out for CI", "red CI", "merged", "merged, refused"}

// drive steps until both requests have ended. The remote is down until step back.
func (e *cutEnv) drive(at string, back int, restartWith bool) {
	e.t.Helper()
	for i := range 60 {
		if i == back {
			e.fr.down(nil)
		}
		e.b.Step(e.ctx)
		if e.c.gone() != nil {
			e.restart(restartWith)
		} else if e.get(e.rv).State.Terminal() && e.c.at > e.c.n {
			e.c.at = -1 // it ended before the place to cut: the rest is the other request's
		}
		e.check(fmt.Sprint(at, ", step ", i))
		if i > back && e.get(e.rv).State.Terminal() && e.get(e.x).State.Terminal() {
			return
		}
		e.ck.add(6 * time.Minute)
	}
	e.t.Fatalf("%s: it doesn't end: %+v %+v", at, e.get(e.rv).State, e.get(e.x).State)
}

// Cut off at any write or call of the way, by a crash or a failure, a revert that a person
// sent onto the plant gets there once, holds main until its push is through, and ends as
// what it is.
func TestCutOffAnywhereARevertAheadEndsRight(t *testing.T) {
	for _, where := range waits {
		for _, how := range []string{"died after", "failed before", "done, reported failed"} {
			if how != "died after" && where != "checkmain" {
				continue // from the merge on it is one way, and this is the one with the most before it
			}
			shards(t, where+", "+how, func(t *testing.T, at int) bool {
				e := aheadCase(t, where)
				e.ok(e.click(e.rv))
				c := e.cutAt(at, how)
				e.drive(fmt.Sprint("cut at ", at), 4, true)
				// An apply that gave an error is one that failed, and stays that.
				failed := how != "died after" && c.at > 0 && c.what[at-1] == "apply"
				r := e.want(e.rv, endState(&contract.ApplyResult{OK: !failed}))
				if !r.Remote.MainPushed || r.Apply == nil || r.Apply.OK == failed || r.Decision.ApplyNow == nil || r.Decision.ApplyNow.AppliedAt == nil {
					t.Fatalf("cut at %d: %+v %+v", at, r.Remote, r.Decision.ApplyNow)
				}
				e.want(e.x, store.Applied)
				if c.at < 0 {
					if at < 8 {
						t.Fatalf("only %d places: %v", at, c.what)
					}
					return false
				}
				return true
			})
		}
	}
}

// The same when the unit can't run the revert: it is put back, and that is what it says
// to the end, after the push too.
func TestCutOffAnywhereARevertThatDoesNotRunSaysSo(t *testing.T) {
	shards(t, "at", func(t *testing.T, at int) bool {
		e := aheadCase(t, "checkmain")
		e.p.sick = true
		e.ok(e.click(e.rv))
		c := e.cutAt(at, "died after")
		e.drive(fmt.Sprint("cut at ", at), 4, true)
		if r := e.want(e.rv, store.ApplyFailed); !r.Remote.MainPushed || len(r.Apply.Units) == 0 {
			t.Fatalf("cut at %d: %+v %+v", at, r.Remote, r.Apply)
		}
		return c.at >= 0
	})
}

// Started again without a remote, it ends as what the plant says, and never as pushed.
func TestARevertAheadWithoutTheRemote(t *testing.T) {
	for _, where := range waits {
		shards(t, where, func(t *testing.T, at int) bool {
			e := aheadCase(t, where)
			e.ok(e.click(e.rv))
			c := e.cutAt(at, "died after")
			for range 2 {
				e.b.Step(e.ctx)
				if e.c.gone() != nil {
					break
				}
				e.ck.add(6 * time.Minute)
			}
			e.restart(false)
			for range 6 {
				if _, err := e.b.Step(e.ctx); err != nil {
					t.Fatalf("%s, cut at %d: %v", where, at, err)
				}
			}
			r := e.want(e.rv, store.Applied)
			if r.Remote == nil || r.Remote.MainPushed || !strings.Contains(r.Remote.Detail, "not known to be on the git server") || !r.Apply.OK || e.b.errs[e.rv] != 0 {
				t.Fatalf("%s, cut at %d: %+v", where, at, r.Remote)
			}
			if e.p.swaps[r.Merge] > 1 {
				t.Fatalf("%s, cut at %d: applied %d times", where, at, e.p.swaps[r.Merge])
			}
			// With the remote again: it stays on the plant, and that is said. The next push
			// carries it, and it says so.
			e.fr.down(nil)
			e.restart(true)
			if v := e.b.unpushed; e.p.runs != r.Merge || v == nil || v.Request != e.rv || v.Why != api.UnpushedBehind {
				t.Fatalf("%s, cut at %d: with the remote again: runs %s, %+v", where, at, e.p.runs, v)
			}
			e.b.markCarried(e.ctx, "r-later")
			if r = e.get(e.rv); !r.Remote.MainPushed || strings.Contains(r.Remote.Detail, "goes live") {
				t.Fatalf("carried: %+v", r.Remote)
			}
			return c.n >= at
		})
	}
}

// ----- the click -----

// The word goes into the commit and the record, whichever way the revert waited.
func TestTheCommitSaysThatItWasAppliedFirst(t *testing.T) {
	for where, why := range map[string]string{"nothing tried": "not known to be pushed", "checkmain": "remote down", "refused": "remote refused",
		"out for CI": "remote down", "red CI": "CI failed"} {
		e := aheadCase(t, where)
		e.ok(e.click(e.rv))
		calls := len(e.fr.log)
		e.one()
		r := e.want(e.rv, store.Applying)
		c := e.ws.commits[r.Merge]
		if got := trailer(c, "Cuttle-Sent-Before-Push"); got != "ana (at the click: "+why+")" {
			t.Errorf("%s: %q", where, got)
		}
		if rec := c.files[".cuttle/requests/"+e.rv+".md"]; !strings.Contains(rec, `"apply_now"`) || strings.Contains(rec, "i/o timeout") || strings.Contains(rec, "token is bad") {
			t.Errorf("%s: the record: %s", where, rec)
		}
		// The push that it owes is on its record.
		if g := r.Remote; g.Branch != remoteBranch(e.rv) || g.Onto != r.Base || g.Staged != r.Merge {
			t.Errorf("%s: %+v, from %s to %s", where, g, r.Base, r.Merge)
		}
		// The plant had it before the remote was asked for anything.
		if e.p.runs != r.Merge || r.Decision.ApplyNow.AppliedAt == nil || e.fr.log[calls] != "mainholds" {
			t.Errorf("%s: runs %s, %+v, asked %v", where, e.p.runs, r.Decision.ApplyNow, e.fr.log[calls:])
		}
		// Only this revert is ahead: its merge is main's head, which is what is pushed.
		if h, _ := e.ws.Head(e.ctx); h != r.Merge {
			t.Errorf("%s: main is at %s, the merge is %s", where, h, r.Merge)
		}
	}
	// An approval without the click has neither line nor field.
	e, _, _, rv := approvedRevert(t)
	if rec := string(Record(e.get(rv))); strings.Contains(rec, "apply_now") {
		t.Error(rec)
	}
}

func TestApplyNowRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		change func(e *cutEnv, s *ApplySeen)
		why    string
	}{
		"another round":    {func(_ *cutEnv, s *ApplySeen) { s.Round++ }, "moved on"},
		"another commit":   {func(_ *cutEnv, s *ApplySeen) { s.Commit = "x" }, "moved on"},
		"another tree":     {func(_ *cutEnv, s *ApplySeen) { s.Tree = "x" }, "moved on"},
		"another approval": {func(_ *cutEnv, s *ApplySeen) { s.At = s.At.Add(1) }, "moved on"},
		"another trouble":  {func(_ *cutEnv, s *ApplySeen) { s.Why = store.TroubleDiverged }, "moved on"},
		"more goes along":  {func(e *cutEnv, _ *ApplySeen) { e.behind(string(e.get(e.rv).RevertOf)) }, "goes along"},
		"no remote":        {func(e *cutEnv, _ *ApplySeen) { e.b.Remote = nil }, "without a git server"},
		"twice":            {func(e *cutEnv, _ *ApplySeen) { e.ok(e.click(e.rv)) }, "already"},
		"in review": {func(e *cutEnv, _ *ApplySeen) {
			_, err := e.st.Transition(e.rv, store.Review, nil)
			e.ok(err)
		}, "doesn't wait"},
		"no revert": {func(e *cutEnv, _ *ApplySeen) {
			_, err := e.st.Update(e.rv, func(x *store.Request) error { x.RevertOf = ""; return nil })
			e.ok(err)
		}, "only a revert"},
		"not a plain undo": {func(e *cutEnv, _ *ApplySeen) {
			_, err := e.st.Update(e.rv, func(x *store.Request) error {
				x.Latest().Tree = "other"
				return nil
			})
			e.ok(err)
		}, "plain undo"},
	} {
		e := aheadCase(t, "checkmain")
		s := e.seen(e.rv)
		c.change(e, &s)
		before := e.get(e.rv)
		_, err := e.b.ApplyNow(e.ctx, e.rv, "ana", s)
		var wrong *store.WrongStateError
		if !errors.As(err, &wrong) || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", name, err)
		}
		if after := e.get(e.rv); !after.UpdatedAt.Equal(before.UpdatedAt) {
			t.Errorf("%s: it was changed", name)
		}
	}
	// Another request is merged, and its push is pending: it would be applied later, over
	// the revert.
	e, fr, ck, target := remoteOrder(t)
	h := e.inReview(map[string]string{"units/lift/programs/h.st": "h"})
	rv := e.revert(target)
	e.one()
	fr.ci, fr.pushMain = []CIResult{{State: CIPass, Seen: true}}, errDown
	e.ok(e.approve(h))
	e.one()
	e.one()
	ck.add(11 * time.Second)
	e.one()
	e.want(h, store.Applying)
	e.ok(e.approve(rv))
	if err := e.click(rv); err == nil || !strings.Contains(err.Error(), h+" is merged") {
		t.Errorf("behind a pending push: %v", err)
	}
}

// A dead remote doesn't hold the click, and the click ends the call that hangs, whichever
// request's it is.
func TestApplyNowEndsTheCallThatHangs(t *testing.T) {
	for _, where := range waits {
		e := aheadCase(t, where)
		h := &hangs{fakeRemote: e.fr, in: make(chan string, 9)}
		e.b.Remote = h
		e.ck.add(6 * time.Minute)
		s := e.seen(e.rv)
		done := make(chan error, 1)
		go func() { _, err := e.b.Step(e.ctx); done <- err }()
		<-h.in
		t0 := time.Now()
		_, err := e.b.ApplyNow(e.ctx, e.rv, "ana", s)
		e.ok(err)
		if err := <-done; err != nil || time.Since(t0) > 5*time.Second {
			t.Fatalf("%s: %v after %v", where, err, time.Since(t0))
		}
		e.b.Remote = e.fr
		e.one() // at once: no wait, and no error counted
		if r := e.get(e.rv); !r.Ahead() || e.b.errs[e.rv] != 0 {
			t.Errorf("%s: %s %+v", where, r.State, r.Decision.ApplyNow)
		}
	}
	// Another's: that one is put back, and isn't blamed.
	e, fr, _, target := remoteOrder(t)
	rv := e.revert(target)
	e.one()
	x := e.inReview(map[string]string{"units/lift/programs/x.st": "x"})
	e.ok(e.approve(x))
	h := &hangs{fakeRemote: fr, in: make(chan string, 9)}
	e.b.Remote = h
	done := make(chan error, 1)
	go func() { _, err := e.b.Step(e.ctx); done <- err }()
	<-h.in
	e.ok(e.approve(rv))
	e.ok(e.click(rv))
	if err := <-done; err != nil || e.b.errs[x] != 0 {
		t.Errorf("the other's step: %v, %d errors", err, e.b.errs[x])
	}
	e.b.Remote = fr
	e.one()
	if a := e.get(rv).Decision.ApplyNow; a.AppliedAt == nil {
		t.Error("the revert wasn't next")
	}
	e.want(x, store.Approved)
}

// The call that the click ends says nothing of the remote: whichever call it is, the
// request it was for has no trouble on its record, no wait and no error.
func TestTheClickBlamesNobody(t *testing.T) {
	for _, what := range []string{"checkmain", "pushbranch", "ci", "checkmain after ci"} {
		for _, ordinary := range []bool{false, true} {
			e, fr, ck, target := remoteOrder(t)
			var w string
			if ordinary {
				w = e.inReview(map[string]string{"units/lift/programs/w.st": "w"})
			} else {
				e.b.Remote = nil
				t2 := e.onPlant(map[string]string{"units/lift/programs/z.st": "z"})
				e.b.Remote = fr
				w = e.revert(t2)
				e.one()
			}
			rv := e.revert(target)
			e.one()
			fr.ci = []CIResult{{State: CIPass, Seen: true}}
			e.ok(e.approve(w))
			for range map[string]int{"checkmain": 0, "pushbranch": 1, "ci": 2, "checkmain after ci": 2}[what] {
				e.one()
			}
			ck.add(11 * time.Second)
			before := e.get(w)
			h := &hangs{fakeRemote: fr, in: make(chan string, 9), not: what}
			e.b.Remote = h
			done := make(chan error, 1)
			go func() { _, err := e.b.Step(e.ctx); done <- err }()
			in := <-h.in
			if !strings.HasPrefix(what, in) {
				t.Fatalf("%s: it hangs in %s", what, in)
			}
			e.ok(e.approve(rv))
			// The approval of a revert may not touch w; only the click does.
			e.ok(e.click(rv))
			if err := <-done; err != nil {
				t.Errorf("%s, ordinary %v: %v", what, ordinary, err)
			}
			r := e.get(w)
			if fmt.Sprintf("%+v", r.Remote) != fmt.Sprintf("%+v", before.Remote) && (r.Remote == nil || before.Remote == nil || r.Remote.Trouble != "" || r.Remote.Detail != before.Remote.Detail) {
				t.Errorf("%s, ordinary %v: %+v, was %+v", what, ordinary, r.Remote, before.Remote)
			}
			if e.b.pushTries[w] != 0 || e.b.errs[w] != 0 {
				t.Errorf("%s, ordinary %v: %d tries, %d errors", what, ordinary, e.b.pushTries[w], e.b.errs[w])
			}
		}
	}
}

// Nor does it when it ends a push of main.
func TestAPushThatTheClickEndsLeavesNoWord(t *testing.T) {
	e := aheadCase(t, "merged")
	e.ck.add(6 * time.Minute)
	was := e.get(e.rv).Remote
	tries := e.b.pushTries[e.rv]
	h := &hangs{fakeRemote: e.fr, in: make(chan string, 9)}
	e.b.Remote = h
	s := e.seen(e.rv)
	done := make(chan error, 1)
	go func() { _, err := e.b.Step(e.ctx); done <- err }()
	<-h.in
	_, err := e.b.ApplyNow(e.ctx, e.rv, "ana", s)
	e.ok(err)
	e.ok(<-done)
	if r := e.get(e.rv); r.Remote.Detail != was.Detail || e.b.pushTries[e.rv] != tries {
		t.Errorf("%+v, was %+v, %d tries", r.Remote, was, e.b.pushTries[e.rv])
	}
}

// hangs gives no answer until its caller gives up.
type hangs struct {
	*fakeRemote
	in  chan string
	not string // "checkmain after ci": CI answers
}

func (h *hangs) hang(ctx context.Context, what string) error {
	h.in <- what
	<-ctx.Done()
	return ctx.Err()
}
func (h *hangs) CheckMain(ctx context.Context, _ string) error     { return h.hang(ctx, "checkmain") }
func (h *hangs) PushBranch(ctx context.Context, _, _ string) error { return h.hang(ctx, "pushbranch") }
func (h *hangs) PushMain(ctx context.Context, _ string) error      { return h.hang(ctx, "pushmain") }
func (h *hangs) CI(ctx context.Context, c string) (CIResult, error) {
	if h.not == "checkmain after ci" {
		return h.fakeRemote.CI(ctx, c)
	}
	return CIResult{}, h.hang(ctx, "ci")
}

// midLand calls do between Land's checks and the move of main.
type midLand struct {
	*memWS
	do func()
}

func (w *midLand) Land(ctx context.Context, m MergeSpec, staged string) (string, error) {
	w.do()
	return w.memWS.Land(ctx, m, staged)
}

// CI is green and the commit lands just when a person clicks: it lands as CI saw it, and
// the click is refused. No commit that was sent ahead lacks its line.
func TestApplyNowWhileItLands(t *testing.T) {
	e, fr, ck, rv := approvedRevert(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	e.one()
	e.one()
	ck.add(11 * time.Second)
	s := e.seen(rv)
	clicked := make(chan error, 1)
	e.b.WS = &midLand{e.ws, func() {
		go func() { _, err := e.b.ApplyNow(e.ctx, rv, "ana", s); clicked <- err }()
		select {
		case err := <-clicked:
			t.Errorf("the click got between: %v", err)
			clicked <- err
		case <-time.After(200 * time.Millisecond):
		}
	}}
	e.one()
	if err := <-clicked; err == nil {
		t.Error("the click was taken")
	}
	if r := e.want(rv, store.Applied); r.Decision.ApplyNow != nil {
		t.Errorf("%+v", r.Decision.ApplyNow)
	}
}

// midCI calls do inside CI, which answers all the same.
type midCI struct {
	*fakeRemote
	do func()
}

func (m *midCI) CI(ctx context.Context, c string) (CIResult, error) {
	m.do()
	return m.fakeRemote.CI(ctx, c)
}

// The click comes with CI's green answer: what CI saw doesn't land, for it lacks the line.
func TestApplyNowWithTheGreenAnswer(t *testing.T) {
	e, fr, ck, rv := approvedRevert(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	e.one()
	e.one()
	ck.add(11 * time.Second)
	e.b.Remote = &midCI{fr, func() { e.ok(e.click(rv)) }}
	e.one()
	e.b.Remote = fr
	if r := e.want(rv, store.Approved); !r.GoesNow() {
		t.Fatalf("%+v", r.Decision.ApplyNow)
	}
	e.one()
	r := e.want(rv, store.Applied)
	if got := trailer(e.ws.commits[r.Merge], "Cuttle-Sent-Before-Push"); got != "ana (at the click: not known to be pushed)" {
		t.Errorf("%q", got)
	}
}

// The click is saved a moment before it is signalled (hurry). A write of the step that is
// refused in between is no error of the revert's.
func TestAStepThatAClickOvertookIsNoError(t *testing.T) {
	e := aheadCase(t, "out for CI")
	was := e.get(e.rv)
	wrong := &store.WrongStateError{State: store.Approved, Why: "it goes onto the plant now"}
	if e.b.personEnded(was, wrong) {
		t.Error("nobody clicked")
	}
	e.ok(e.click(e.rv))
	e.b.noHurry()
	if !e.b.personEnded(was, wrong) {
		t.Error("it counts as an error")
	}
	if e.b.personEnded(e.get(e.rv), wrong) {
		t.Error("a step after the click has its own errors")
	}
}

// A step that fails by itself while the click comes in: the click hides no error.
func TestTheClickHidesNoError(t *testing.T) {
	e := aheadCase(t, "nothing tried")
	e.b.WS = &clickAndFail{memWS: e.ws, do: func() { e.ok(e.click(e.rv)) }}
	if did, err := e.b.Step(e.ctx); !did || !errors.Is(err, errDisk) || e.b.errs[e.rv] != 1 {
		t.Errorf("%v %v, %d errors", did, err, e.b.errs[e.rv])
	}
}

var errDisk = errors.New("no space left on device")

// clickAndFail calls do inside the first Merged, then fails.
type clickAndFail struct {
	*memWS
	do func()
}

func (w *clickAndFail) Merged(ctx context.Context, id string) (string, bool, error) {
	if do := w.do; do != nil {
		w.do = nil
		do()
		return "", false, errDisk
	}
	return w.memWS.Merged(ctx, id)
}

// midPush calls do inside PushMain, then gives err.
type midPush struct {
	*fakeRemote
	do  func()
	err error
}

func (p *midPush) PushMain(ctx context.Context, c string) error {
	p.do()
	if p.err != nil {
		return p.err
	}
	return p.fakeRemote.PushMain(ctx, c)
}

// A push that is under way at the click: one that goes through is a push like any other,
// one that is refused ends nothing.
func TestApplyNowDuringItsPush(t *testing.T) {
	for _, refused := range []bool{false, true} {
		e := aheadCase(t, "merged")
		e.fr.down(nil)
		h := &midPush{fakeRemote: e.fr, do: func() { e.ok(e.click(e.rv)) }}
		if refused {
			h.err = &RefusedError{Why: "protected branch"}
		}
		e.b.Remote = h
		e.ck.add(6 * time.Minute)
		e.one()
		e.b.Remote = e.fr
		if refused {
			if r := e.want(e.rv, store.Applying); !r.GoesNow() {
				t.Fatalf("%+v", r.Decision.ApplyNow)
			}
			e.one()
		}
		r := e.want(e.rv, store.Applied)
		if !r.Remote.MainPushed || !r.Apply.OK || e.p.swaps[r.Merge] != 1 {
			t.Errorf("refused %v: %+v, applied %v", refused, r.Remote, e.p.swaps)
		}
		// The record says what came first, and so does the activity.
		var said string
		for _, ev := range e.sink.events {
			said += ev.Text + "\n"
		}
		if first := r.Decision.ApplyNow != nil && r.Decision.ApplyNow.AppliedAt != nil; first != refused || r.Decision.ApplyNow != nil != refused ||
			strings.Contains(said, "took it first after all") == refused {
			t.Errorf("refused %v: %+v, said:\n%s", refused, r.Decision.ApplyNow, said)
		}
	}
	// Refused just after the click was saved, and before it ended the call.
	e := aheadCase(t, "merged")
	e.fr.down(nil)
	e.b.Remote = &midPush{fakeRemote: e.fr, err: &RefusedError{Why: "protected branch"}, do: func() {
		_, err := e.st.UpdateApplyNow(e.rv, func(x *store.Request) error {
			d := *x.Decision
			d.ApplyNow = &store.ApplyNow{By: "ana"}
			x.Decision = &d
			return nil
		})
		e.ok(err)
	}}
	e.ck.add(6 * time.Minute)
	e.one()
	if r := e.want(e.rv, store.Applying); !r.GoesNow() {
		t.Errorf("%+v", r.Decision.ApplyNow)
	}
}

// Whatever takes the approval back takes the click with it, and a new approval waits for
// the remote like the first.
func TestApplyNowGoesWithTheApproval(t *testing.T) {
	e := aheadCase(t, "checkmain")
	e.ok(e.click(e.rv))
	r := e.get(e.rv)
	if _, err := e.b.Stop(e.ctx, e.rv, "ana", api.StopBody{Phase: api.StopMerge, Round: r.Decision.Round}); err != nil {
		t.Fatal(err)
	}
	if r = e.want(e.rv, store.Rejected); r.Decision.ApplyNow != nil {
		t.Error("withdrawn, and still on its way")
	}
	e = aheadCase(t, "checkmain")
	e.ok(e.click(e.rv))
	_, err := e.st.Transition(e.rv, store.Review, func(x *store.Request) error { x.Decision = nil; return nil })
	e.ok(err)
	e.ok(e.approve(e.rv))
	e.ck.add(6 * time.Minute)
	e.one()
	if r = e.want(e.rv, store.Approved); r.Decision.ApplyNow != nil || e.p.swaps[r.Merge] != 0 {
		t.Errorf("%+v", r.Decision)
	}
}

// ----- what goes along -----

// stoppedPush leaves a change on main that was approved, and whose push was stopped.
func (e *cutEnv) stoppedPush(path string) string {
	e.t.Helper()
	y := e.inReview(map[string]string{path: "y"})
	e.fr.down(nil)
	e.fr.pushMain, e.fr.ci = errDown, []CIResult{{State: CIPass, Seen: true}}
	e.ok(e.approve(y))
	for range 3 {
		e.one()
		e.ck.add(11 * time.Second)
	}
	e.want(y, store.Applying)
	if _, err := e.b.Stop(e.ctx, y, "ana", api.StopBody{Phase: api.StopPush}); err != nil {
		e.t.Fatal(err)
	}
	e.want(y, store.ApplyFailed)
	return y
}

// What lies on main and isn't on its unit is named, whatever became of it. The push of
// the revert carries what wasn't pushed.
func TestWhatGoesAlongIsNamed(t *testing.T) {
	o, fr, ck, target := remoteOrder(t) // target was applied without a remote
	e := &cutEnv{orderEnv: o, fr: fr, ck: ck, p: &plant{swaps: map[string]int{}}}
	e.wire(&cutter{}, true)
	y := e.stoppedPush("units/lift/programs/y.st")
	rv := e.revert(target)
	e.one()
	e.ok(e.approve(rv))
	fr.down(errDown)
	runs, on := e.b.Runs, e.get(target).Merge
	own := e.get(rv).Decision.Commit
	main, _ := e.ws.Head(e.ctx)
	at := func(commit string, m map[string]string, err error) func(string) (map[string]string, error) {
		return func(c string) (map[string]string, error) {
			if c == commit {
				return m, err
			}
			return map[string]string{"lift": on}, nil
		}
	}
	for what, f := range map[string]func(string) (map[string]string, error){
		"nobody knows":     nil,
		"it can't be read": func(string) (map[string]string, error) { return nil, errors.New("no") },
		"one doesn't run":  func(string) (map[string]string, error) { return map[string]string{"lift": on, "tank": ""}, nil },
		"one is behind": func(string) (map[string]string, error) {
			return map[string]string{"lift": on, "tank": e.ws.commits[on].parent}, nil
		},
		"main can't be read":            at(main, nil, errors.New("no")),
		"its own can't be read":         at(own, nil, errors.New("no")),
		"one that main wants is down":   at(main, map[string]string{"lift": on, "tank": ""}, nil),
		"one that it wants is down":     at(own, map[string]string{"lift": on, "tank": ""}, nil),
		"one went down between the two": at(own, map[string]string{"lift": ""}, nil),
		"one is down only the 2nd time": at(main, map[string]string{"lift": ""}, nil),
		"an unknown commit":             func(string) (map[string]string, error) { return map[string]string{"lift": "gone"}, nil },
	} {
		e.b.Runs = f
		if got := e.seen(rv).Along; !slices.Equal(got, []string{y, target}) {
			t.Errorf("%s: goes along: %v, want %s and %s", what, got, y, target)
		}
	}
	e.p.runs, e.b.Runs = on, runs
	e.b.WS = noHead{e.ws}
	if got := e.seen(rv).Along; !slices.Equal(got, []string{y, target}) {
		t.Errorf("main's head is unknown: goes along: %v, want %s and %s", got, y, target)
	}
	e.b.WS = e.ws
	if got := e.seen(rv).Along; !slices.Equal(got, []string{y}) {
		t.Fatalf("goes along: %v, want %s", got, y)
	}
	e.ok(e.click(rv))
	e.one()
	if r := e.want(rv, store.Applying); !slices.Equal(r.Decision.ApplyNow.Along, []string{y}) {
		t.Errorf("%+v", r.Decision.ApplyNow)
	}
	fr.down(nil)
	ck.add(6 * time.Minute)
	e.one()
	e.want(rv, store.Applied)
	if r := e.get(y); !r.Remote.MainPushed || !strings.Contains(r.Remote.Detail, rv) {
		t.Errorf("not told that it was carried: %+v", r.Remote)
	}
	// The unit runs it all: nothing goes along any more.
	rv2 := e.revert(y)
	e.one()
	e.ok(e.approve(rv2))
	if got := e.seen(rv2).Along; len(got) != 0 {
		t.Errorf("goes along after the push: %v", got)
	}
}

type noHead struct{ *memWS }

func (noHead) Head(context.Context) (string, error) { return "", errors.New("no") }

// Something that wasn't in the warning came onto main between the click and the merge:
// nothing is merged, and the revert waits for the remote as before.
func TestSomethingElseGoesAlong(t *testing.T) {
	e := aheadCase(t, "checkmain")
	e.ok(e.click(e.rv))
	e.behind(string(e.get(e.rv).RevertOf))
	merges := e.ws.merges
	e.one()
	if r := e.want(e.rv, store.Approved); r.Decision == nil || r.Decision.ApplyNow != nil || e.ws.merges != merges || r.Merge != "" {
		t.Fatalf("%+v, %d merges", r.Decision, e.ws.merges-merges)
	}
	if ev := e.sink.events; !strings.Contains(ev[len(ev)-1].Text, "wasn't in the warning") {
		t.Errorf("%+v", ev[len(ev)-1])
	}
	e.one()
	if r := e.want(e.rv, store.Approved); r.Remote.Trouble != store.TroubleDown {
		t.Errorf("it doesn't wait for the remote: %+v", r.Remote)
	}
	// One that is merged and still on its way, though it was named.
	for _, runsIt := range []bool{false, true} { // its unit may have it already, when only the end wasn't saved
		e = aheadCase(t, "checkmain")
		along := string(e.get(e.rv).RevertOf)
		if !runsIt {
			e.behind(along)
		}
		e.ok(e.click(e.rv))
		_, err := e.st.Update(along, func(x *store.Request) error { x.Remote = &store.RemoteGate{MainPushed: true}; return nil })
		e.ok(err)
		e.b.Store = unended{e.b.Store, along}
		if ok, err := e.b.stillAlone(e.ctx, e.get(e.rv)); ok || err != nil || e.get(e.rv).GoesNow() {
			t.Errorf("behind one on its way, which its unit runs %v: %v %v", runsIt, ok, err)
		}
	}
}

// pushedCase is x, pushed, and a revert of something older that waits for a dead remote.
// The unit doesn't run x: it was put back, or the start was on a remote's older commit.
func pushedCase(t *testing.T, putBack bool) (e *cutEnv, x string) {
	o, fr, ck, target := remoteOrder(t)
	e = &cutEnv{orderEnv: o, fr: fr, ck: ck, p: &plant{swaps: map[string]int{}}}
	before, _ := e.ws.Head(e.ctx)
	fr.remoteMain, e.p.runs, e.p.sick = before, before, putBack
	e.wire(&cutter{}, true)
	x = e.inReview(map[string]string{"units/lift/programs/x.st": "x"})
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	e.ok(e.approve(x))
	for i := 0; i < 8 && !e.get(x).State.Terminal(); i++ {
		e.b.Step(e.ctx)
		ck.add(11 * time.Second)
	}
	e.p.sick = false
	if r := e.get(x); !r.State.Terminal() || !r.Remote.MainPushed || (e.p.runs == before) != putBack {
		t.Fatalf("%s %+v, runs %s", r.State, r.Remote, e.p.runs)
	}
	fr.remoteMain, e.p.runs = before, before
	e.rv = e.revert(target)
	e.one()
	e.ok(e.approve(e.rv))
	fr.down(errDown)
	return e, x
}

// A change that is recorded as pushed, and that its unit doesn't run, goes along too.
func TestWhatWasPushedAndDoesNotRunIsNamed(t *testing.T) {
	for _, putBack := range []bool{false, true} {
		e, x := pushedCase(t, putBack)
		if got := e.seen(e.rv).Along; !slices.Equal(got, []string{x}) {
			t.Errorf("put back %v: goes along: %v, want %s", putBack, got, x)
		}
		e.ok(e.click(e.rv))
		e.one()
		if r := e.want(e.rv, store.Applying); !r.Ahead() || !slices.Equal(r.Decision.ApplyNow.Along, []string{x}) {
			t.Errorf("put back %v: %+v", putBack, r.Decision.ApplyNow)
		}
	}
}

// units is a host whose units note what each one got: a start, a stop, or files.
type units struct {
	runs map[string]string
	ws   *memWS
	got  map[string][]string
	// wrote, when it is there, gets the version that each unit is started on.
	wrote map[string]string
}

func (u *units) System(c string) (*system.System, error) {
	sys := &system.System{Version: 1, Instances: []system.Instance{{Name: "dev-1"}},
		Assign: []system.Assign{{Unit: "lift", On: "dev-1"}, {Unit: "tank", On: "dev-1"}}}
	if u.ws != nil {
		u.ws.mu.Lock()
		defer u.ws.mu.Unlock()
		if cm := u.ws.commits[c]; cm != nil && cm.files["drop-lift"] != "" { // a commit that takes the lift off this instance
			sys.Assign = sys.Assign[1:]
		}
	}
	return sys, nil
}
func (u *units) Running() map[string]string { return maps.Clone(u.runs) }
func (u *units) Relabel(unit, c string)     { u.runs[unit] = c }
func (u *units) Start(_ context.Context, unit, c string) error {
	u.got[unit] = append(u.got[unit], "started")
	u.runs[unit] = c
	if u.wrote != nil {
		u.wrote[unit] = c
	}
	return nil
}
func (u *units) Stop(unit string) error {
	u.got[unit] = append(u.got[unit], "stopped")
	delete(u.runs, unit)
	return nil
}
func (u *units) Activate(ctx context.Context, unit, c string) error {
	d, err := u.ws.Diff(ctx, u.runs[unit], c)
	for _, f := range d {
		if UnitOf(f.Path) == unit {
			u.got[unit] = append(u.got[unit], f.Path)
		}
	}
	u.runs[unit] = c
	return err
}
func (u *units) Health(context.Context, string) error { return nil }

// real puts the real reconciler on the host h.
func (e *cutEnv) real(h reconcile.Host) {
	rec := &reconcile.Reconciler{Host: h, Instance: "dev-1", Changes: func(ctx context.Context, from, to string) (map[string][]string, error) {
		d, err := e.ws.Diff(ctx, from, to)
		var ps []string
		for _, f := range d {
			ps = append(ps, f.Path)
		}
		return ChangedByUnit(ps), err
	}}
	e.b.Applier, e.b.Runs = rec, rec.Runs
}

// newTank is units on a plant that has tank only since the commit that added its program.
type newTank struct {
	*units
	sick bool // tank doesn't start
}

func (u *newTank) System(c string) (*system.System, error) {
	sys, _ := u.units.System(c)
	u.ws.mu.Lock()
	defer u.ws.mu.Unlock()
	if _, ok := u.ws.commits[c].files["units/tank/programs/x.st"]; !ok {
		sys.Assign = sys.Assign[:1]
	}
	return sys, nil
}
func (u *newTank) Start(ctx context.Context, unit, c string) error {
	if u.sick {
		return errors.New("it doesn't start")
	}
	return u.units.Start(ctx, unit, c)
}

// A unit that main has only since the revert was made, and that is down, is started with
// the revert: what it gets is named at the click, or nothing is merged when it went down
// after that.
func TestAUnitThatIsNewerThanTheRevertIsNamed(t *testing.T) {
	for _, later := range []bool{false, true} {
		o, fr, ck, target := remoteOrder(t)
		e := &cutEnv{orderEnv: o, fr: fr, ck: ck, p: &plant{swaps: map[string]int{}}}
		e.wire(&cutter{}, true)
		before, _ := e.ws.Head(e.ctx)
		h := &newTank{&units{runs: map[string]string{"lift": before}, ws: e.ws, got: map[string][]string{}}, !later}
		e.real(h)
		fr.remoteMain, fr.ci = before, []CIResult{{State: CIPass, Seen: true}}
		rv := e.revert(target)
		e.one()
		x := e.inReview(map[string]string{"units/tank/programs/x.st": "x"})
		e.ok(e.approve(x))
		for i := 0; i < 8 && !e.get(x).State.Terminal(); i++ {
			e.b.Step(e.ctx)
			ck.add(11 * time.Second)
		}
		if r := e.get(x); (r.State == store.Applied) != later || !r.State.Terminal() || !r.Remote.MainPushed || (h.runs["tank"] != "") != later {
			t.Fatalf("later %v: %s, runs %v", later, r.State, h.runs)
		}
		h.sick, h.got = false, map[string][]string{}
		e.ok(e.approve(rv))
		fr.down(errDown)
		along := e.seen(rv).Along
		e.ok(e.click(rv))
		if later {
			if len(along) != 0 {
				t.Errorf("all run it all, and it names %v", along)
			}
			delete(h.runs, "tank")
			e.one()
			if r := e.want(rv, store.Approved); r.GoesNow() || len(h.got) != 0 {
				t.Errorf("tank went down after the click: %+v, got %v", r.Decision.ApplyNow, h.got)
			}
			continue
		}
		e.one()
		if r := e.want(rv, store.Applying); !r.Ahead() || !slices.Contains(along, x) || !slices.Equal(r.Decision.ApplyNow.Starts, []string{"tank"}) || !slices.Equal(h.got["tank"], []string{"started"}) {
			t.Errorf("tank or %s isn't named: %v, %+v, got %v", x, along, r.Decision.ApplyNow, h.got)
		}
	}
}

// With the real reconciler: what is named is what the units get besides the revert.
func TestWhatIsNamedIsWhatTheUnitsGet(t *testing.T) {
	for name, back := range map[string][]string{"all behind": {"lift", "tank"}, "only its unit": {"tank"}, "only another": {"lift"}, "none": nil} {
		o, fr, ck, target := remoteOrder(t)
		e := &cutEnv{orderEnv: o, fr: fr, ck: ck, p: &plant{swaps: map[string]int{}}}
		e.wire(&cutter{}, true)
		before, _ := e.ws.Head(e.ctx)
		h := &units{runs: map[string]string{"lift": before, "tank": before}, ws: e.ws, got: map[string][]string{}}
		e.real(h)
		fr.remoteMain, fr.ci = before, []CIResult{{State: CIPass, Seen: true}}
		x := e.inReview(map[string]string{"units/tank/programs/x.st": "x"})
		e.ok(e.approve(x))
		for i := 0; i < 8 && !e.get(x).State.Terminal(); i++ {
			e.b.Step(e.ctx)
			ck.add(11 * time.Second)
		}
		if r := e.want(x, store.Applied); h.runs["lift"] != r.Merge || h.runs["tank"] != r.Merge {
			t.Fatalf("%s: %v", name, h.runs)
		}
		for _, u := range back {
			h.runs[u] = before
		}
		h.got = map[string][]string{}
		rv := e.revert(target)
		e.one()
		e.ok(e.approve(rv))
		fr.down(errDown)
		var want []string
		if back != nil {
			want = []string{x}
		}
		if got := e.seen(rv).Along; !slices.Equal(got, want) {
			t.Errorf("%s: goes along: %v, want %v", name, got, want)
		}
		e.ok(e.click(rv))
		e.one()
		if r := e.want(rv, store.Applying); !r.Ahead() || h.runs["lift"] != r.Merge || h.runs["tank"] != r.Merge {
			t.Fatalf("%s: %+v, runs %v", name, r.Decision.ApplyNow, h.runs)
		}
		if got := len(h.got["tank"]) > 0; got != slices.Contains(back, "tank") || len(h.got["lift"]) == 0 {
			t.Errorf("%s: the units got %v", name, h.got)
		}
	}
}

// It is no plain undo any more when it is to be merged: it doesn't go ahead, and keeps its
// approval, which was of a result that passed.
func TestApplyNowIsForAPlainUndoAtTheMergeToo(t *testing.T) {
	e := aheadCase(t, "checkmain")
	e.ok(e.click(e.rv))
	_, err := e.st.Update(string(e.get(e.rv).RevertOf), func(x *store.Request) error { x.Merge = "another"; return nil })
	e.ok(err)
	merges := e.ws.merges
	e.one()
	if r := e.want(e.rv, store.Approved); r.Decision.ApplyNow != nil || e.ws.merges != merges || len(e.p.swaps) != 0 {
		t.Errorf("%+v, %d merges", r.Decision, e.ws.merges-merges)
	}
}

// unended shows one request as merged and on its way.
type unended struct {
	store.Store
	id string
}

func (u unended) List() ([]store.Request, error) {
	all, err := u.Store.List()
	for i := range all {
		if all[i].ID == u.id {
			all[i].State = store.Applying
		}
	}
	return all, err
}

// ----- the push, and what holds meanwhile -----

// No answer of the remote's ends a revert that is on the plant. Each is said by what the
// remote's main is, not by its words, and tried again less and less often.
func TestNothingEndsARevertAheadButItsPush(t *testing.T) {
	refused := &RefusedError{Why: "protected branch"}
	for name, c := range map[string]struct {
		set  func(*fakeRemote)
		want store.Trouble
	}{
		"down":      {func(f *fakeRemote) { f.down(errDown) }, store.TroubleDown},
		"the push":  {func(f *fakeRemote) { f.pushMain = errDown }, store.TroubleDown},
		"protected": {func(f *fakeRemote) { f.pushMain = refused }, store.TroubleRefused},
		"the token": {func(f *fakeRemote) { f.down(&RefusedError{Why: "401"}) }, store.TroubleRefused},
		"main, moved": {func(f *fakeRemote) {
			f.pushMain, f.mainErr = refused, &RefusedError{Why: "it holds abc", Diverged: true}
		}, store.TroubleDiverged},
	} {
		e := aheadCase(t, "checkmain")
		e.ok(e.click(e.rv))
		e.fr.down(nil)
		c.set(e.fr)
		wait := 10 * time.Second
		for i := range 7 {
			e.one()
			r := e.want(e.rv, store.Applying)
			if !r.Ahead() || r.Remote.Trouble != c.want || !strings.Contains(r.Remote.Detail, "on the plant") || r.Remote.MainPushed || e.b.errs[e.rv] != 0 {
				t.Fatalf("%s, try %d: %+v", name, i+1, r.Remote)
			}
			if _, err := e.b.Stop(e.ctx, e.rv, "ana", api.StopBody{Phase: api.StopPush}); err == nil || e.b.remoteWait(r) != "" {
				t.Fatalf("%s: its push can be stopped", name)
			}
			e.ck.add(wait - time.Second)
			e.quiet(name + ": not due yet") // the approval behind it doesn't move
			e.ck.add(time.Second)
			wait = min(2*wait, 5*time.Minute)
		}
		e.fr.down(nil)
		e.one()
		if r := e.want(e.rv, store.Applied); !r.Remote.MainPushed || r.Remote.Trouble != "" || e.p.swaps[r.Merge] != 1 {
			t.Errorf("%s: %+v, applied %v", name, r.Remote, e.p.swaps)
		}
	}
}

// A push that arrived and was reported as failed: the next try asks, and doesn't push.
func TestAPushThatArrivedIsNotMadeTwice(t *testing.T) {
	e := aheadCase(t, "checkmain")
	e.ok(e.click(e.rv))
	e.one()
	r := e.want(e.rv, store.Applying)
	e.fr.down(nil)
	e.fr.remoteMain = r.Merge
	pushes := e.fr.count("pushmain")
	e.ck.add(6 * time.Minute)
	e.one()
	if r = e.want(e.rv, store.Applied); !r.Remote.MainPushed || e.fr.count("pushmain") != pushes {
		t.Errorf("%+v, %d more pushes", r.Remote, e.fr.count("pushmain")-pushes)
	}
}

// A revert that is on the plant and waits for its push holds main, and no one's checks.
// One that is on its way there stops them.
func TestChecksGoOnWhileARevertIsAhead(t *testing.T) {
	e := aheadCase(t, "checkmain")
	if _, err := e.b.Stop(e.ctx, e.x, "ana", api.StopBody{Phase: api.StopMerge, Round: 1}); err != nil {
		t.Fatal(err)
	}
	y := e.checked(map[string]string{"units/lift/programs/y.st": "y"})
	e.g.held.Store(y, untilStopped)
	e.stopped(y, func() { e.ok(e.click(e.rv)) })
	e.g.held.Delete(y)
	e.one()
	if !e.get(e.rv).Ahead() {
		t.Fatal("not on the plant")
	}
	e.one()
	e.want(y, store.Review)
	no := e.checked(map[string]string{"units/lift/programs/z.st": "z"})
	e.one()
	head, _ := e.ws.Head(e.ctx)
	_, err := e.st.Transition(no, store.Rejected, func(x *store.Request) error {
		x.Decision = &store.Decision{Kind: store.Reject, By: "ana", At: time.Now(), Round: 1}
		return nil
	})
	e.ok(err)
	e.quiet("a rejection's record moves main too")
	if h, _ := e.ws.Head(e.ctx); h != head {
		t.Error("main moved")
	}
	// Nor when the next try of its push is due.
	e.ck.add(6 * time.Minute)
	all, err := e.st.List()
	e.ok(err)
	if r := e.get(e.rv); !r.Ahead() || e.b.pushWaits(r) {
		t.Fatalf("no try is due: %+v", r.Remote)
	}
	if first := e.b.revertFirst(all); first != nil {
		t.Errorf("%s goes before the checks of others", first.ID)
	}
}

// The click goes past another revert that waits for the same dead remote.
func TestApplyNowGoesPastARevertThatWaits(t *testing.T) {
	e := aheadCase(t, "out for CI")
	rv2 := e.revert(e.x)
	_, err := e.st.Update(e.x, func(x *store.Request) error { x.Merge = "x"; return nil })
	e.ok(err)
	// The second one, approved, is made from the first: another request, the same undo.
	first := e.get(e.rv)
	for _, to := range []store.State{store.Working, store.Gating, store.Review, store.Approved} {
		_, err := e.st.Transition(rv2, to, func(x *store.Request) error {
			x.RevertOf, x.Base, x.Rounds = first.RevertOf, first.Base, first.Rounds
			if to == store.Approved {
				d := *first.Decision
				d.At = d.At.Add(time.Second)
				x.Decision = &d
			}
			return nil
		})
		e.ok(err)
	}
	e.ok(e.click(rv2))
	e.one()
	if !e.get(rv2).Ahead() {
		t.Errorf("%s waits behind %s", rv2, e.rv)
	}
	e.want(e.rv, store.Approved)
}

// ----- failures that stay -----

// noSave refuses the write that says the plant has it, as a full disk would.
type noSave struct {
	store.Store
	on bool
}

func (s *noSave) UpdateApplyNow(id string, fn func(*store.Request) error) (store.Request, error) {
	return s.Store.UpdateApplyNow(id, func(x *store.Request) error {
		if err := fn(x); err != nil {
			return err
		}
		if s.on && x.Ahead() {
			return errors.New("no space left on device")
		}
		return nil
	})
}
func (s *noSave) Transition(id string, to store.State, fn func(*store.Request) error) (store.Request, error) {
	if s.on && to == store.Applying {
		return store.Request{}, errors.New("no space left on device")
	}
	return s.Store.Transition(id, to, fn)
}

// A store that can't save where the revert is never makes it end as something else, and
// the loop rests longer and longer between its tries.
func TestAFullDiskEndsNothingAndDoesNotSpin(t *testing.T) {
	for _, where := range waits {
		e := aheadCase(t, where)
		no := e.checked(map[string]string{"units/lift/programs/z.st": "z"})
		_, err := e.st.Transition(no, store.Rejected, func(x *store.Request) error {
			x.Decision = &store.Decision{Kind: store.Reject, By: "ana", At: time.Now(), Round: 1}
			return nil
		})
		e.ok(err)
		ns := &noSave{Store: e.b.Store, on: true}
		e.b.Store = ns
		e.ok(e.click(e.rv))
		state := e.get(e.rv).State
		var rests []time.Duration
		for range 4 {
			for i := range MaxErrors {
				if did, err := e.b.Step(e.ctx); !did || err == nil {
					t.Fatalf("%s, error %d: %v %v", where, i, did, err)
				}
			}
			e.want(e.rv, state)
			due := e.b.ciDue[e.rv].Sub(e.ck.now())
			rests = append(rests, due)
			e.quiet(where + ": it rests, and nothing gets past it")
			m, _, _ := e.ws.Merged(e.ctx, e.rv)
			if head, _ := e.ws.Head(e.ctx); head != m || e.get(no).Record != "" {
				t.Fatalf("%s: main moved past it: %s, not %s", where, head, m)
			}
			if d, ok := e.b.ciWait(); !ok || d <= 0 {
				t.Errorf("%s: nobody comes back to it: %v %v", where, d, ok)
			}
			e.ck.add(due)
		}
		first := 20 * time.Second
		if where == "nothing tried" {
			first /= 2
		}
		if !slices.Equal(rests, []time.Duration{first, 2 * first, 4 * first, 8 * first}) {
			t.Errorf("%s: after a first try that failed: %v", where, rests)
		}
		ns.on = false
		e.one()
		if r := e.get(e.rv); !r.Ahead() {
			t.Errorf("%s: %s %+v", where, r.State, r.Decision.ApplyNow)
		}
	}
	// A merge that never succeeds isn't on main: that one still ends.
	e := aheadCase(t, "checkmain")
	e.ok(e.click(e.rv))
	e.b.WS = noMerge{e.ws}
	for range MaxErrors {
		e.b.Step(e.ctx)
	}
	e.want(e.rv, store.Failed)
}

// Only a revert whose push is owed, or whose result is saved, is kept for ever: one that
// was pushed first ends like any other when its step keeps failing.
func TestARevertThatWasPushedFirstEndsAsAnyOther(t *testing.T) {
	e := aheadCase(t, "checkmain")
	e.ok(e.click(e.rv))
	e.one()
	r := e.want(e.rv, store.Applying)
	pushed := *r.Remote
	pushed.MainPushed = true
	notYet := *r.Decision
	notYet.ApplyNow = &store.ApplyNow{By: "ana"}
	for _, c := range []struct {
		d     *store.Decision
		g     *store.RemoteGate
		keeps bool
	}{{r.Decision, r.Remote, true}, {r.Decision, &pushed, true}, {&notYet, r.Remote, true}, {&notYet, &pushed, false}} {
		x := r
		x.Decision, x.Remote = c.d, c.g
		if got := e.b.keepsGoing(e.ctx, x); got != c.keeps {
			t.Errorf("%+v, pushed %v: kept %v", c.d.ApplyNow, c.g.MainPushed, got)
		}
	}
}

type noMerge struct{ *memWS }

func (noMerge) Merge(context.Context, MergeSpec) (string, error) { return "", errors.New("no") }

// A shutdown while the units change is no result: nothing is saved, and the next start
// applies again.
func TestAShutdownDuringTheApplyIsNoResult(t *testing.T) {
	e := aheadCase(t, "checkmain")
	e.ok(e.click(e.rv))
	ctx, cancel := context.WithCancel(e.ctx)
	e.b.Applier = shut(cancel)
	e.b.Step(ctx)
	if r := e.want(e.rv, store.Applying); r.Decision.ApplyNow.AppliedAt != nil || r.Apply != nil {
		t.Fatalf("saved %+v %+v", r.Decision.ApplyNow, r.Apply)
	}
	e.restart(true)
	if r := e.get(e.rv); !r.Ahead() || !r.Apply.OK {
		t.Errorf("%+v", r.Apply)
	}
}

type shut func()

func (s shut) Apply(ctx context.Context, _ contract.ApplyRequest) (contract.ApplyResult, error) {
	s()
	return contract.ApplyResult{}, ctx.Err()
}

// The start takes the newest of them by main's history, not by any time in the store.
func TestStartOnTheNewestAhead(t *testing.T) {
	at := time.Now()
	r := func(id string, age time.Duration, pushed bool) store.Request {
		return store.Request{ID: id, Merge: "m-" + id, State: store.Applying, UpdatedAt: at.Add(-age), Remote: &store.RemoteGate{MainPushed: pushed},
			Decision: &store.Decision{Kind: store.Approve, ApplyNow: &store.ApplyNow{}}}
	}
	main := func() ([]Merge, error) { return []Merge{{"c", "m-c"}, {"b", "m-b"}, {"a", "m-a"}}, nil }
	got, err := StartOn([]store.Request{r("a", 0, false), r("b", time.Hour, false), r("c", 0, true)}, main)
	if err != nil || got == nil || got.ID != "b" {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := StartOn([]store.Request{r("c", 0, true)}, func() ([]Merge, error) { t.Error("asked"); return nil, nil }); got != nil || err != nil {
		t.Errorf("all pushed: %+v %v", got, err)
	}
	if _, err := StartOn([]store.Request{r("a", 0, false)}, func() ([]Merge, error) { return nil, errDown }); err == nil {
		t.Error("main unread, and it guesses")
	}
	// Main was moved back: no page says which commit it needs, so the error does.
	if _, err := StartOn([]store.Request{r("z", 0, false), r("y", 0, false)}, main); err == nil || !strings.Contains(err.Error(), "(y, commit m-y; z, commit m-z)") {
		t.Errorf("main doesn't hold them: %v", err)
	}
}

// With a key, main alone on the server isn't all of a push: somebody let it in by hand.
func TestARevertThatArrivedWithoutItsGoAhead(t *testing.T) {
	e := aheadCase(t, "checkmain")
	e.fr.signs = true
	e.ok(e.click(e.rv))
	e.one()
	r := e.want(e.rv, store.Applying)
	e.fr.down(nil)
	e.fr.remoteMain = r.Merge
	pushes := e.fr.count("pushmain")
	e.ck.add(6 * time.Minute)
	e.one()
	if r = e.want(e.rv, store.Applied); !r.Remote.MainPushed || e.fr.count("pushmain") != pushes+1 {
		t.Errorf("%+v, %d more pushes", r.Remote, e.fr.count("pushmain")-pushes)
	}
}

// A revert that can't get a go-ahead doesn't go onto the plant first, and says why. One
// whose server can't be asked does: nothing here asks it.
func TestARevertThatCannotBeSignedWaits(t *testing.T) {
	e := aheadCase(t, "checkmain")
	e.fr.canSign = &RefusedError{Here: true, Why: "units/x is a symlink"}
	e.ok(e.click(e.rv))
	merges := e.ws.merges
	e.one()
	if r := e.want(e.rv, store.Approved); r.Decision.ApplyNow != nil || e.ws.merges != merges {
		t.Fatalf("%+v, %d merges", r.Decision, e.ws.merges-merges)
	}
	if ev := e.sink.events; !strings.Contains(ev[len(ev)-1].Text, "is a symlink") {
		t.Errorf("%+v", ev[len(ev)-1])
	}
	if a := e.fr.askedServer; len(a) == 0 || a[len(a)-1] {
		t.Errorf("the server was asked: %v", a)
	}
}

// Cuttle had a key, runs without it now, and holds main back: main being there already,
// let in by hand, doesn't end the wait of a revert.
func TestARevertHeldBackWithoutAGoAheadKey(t *testing.T) {
	e := aheadCase(t, "checkmain")
	e.ok(e.click(e.rv))
	e.one()
	r := e.want(e.rv, store.Applying)
	e.fr.down(nil)
	e.fr.remoteMain = r.Merge
	e.fr.canSign = &RefusedError{Here: true, Why: "plc-2 is the builder now"}
	pushes := e.fr.count("pushmain")
	e.ck.add(6 * time.Minute)
	e.one()
	if r = e.want(e.rv, store.Applying); r.Remote.MainPushed || !strings.Contains(r.Remote.Detail, "plc-2 is the builder now") || e.fr.count("pushmain") != pushes {
		t.Errorf("%+v", r.Remote)
	}
	e.fr.canSign = nil
	e.ck.add(time.Hour)
	e.one()
	if r = e.want(e.rv, store.Applied); !r.Remote.MainPushed {
		t.Errorf("%+v", r.Remote)
	}
}

// When Cuttle itself holds main back, the card gives nobody a command that moves main, also
// when a refusal of the server's had put the branch there before.
func TestNoGitFixForAGoAheadRefusal(t *testing.T) {
	for _, before := range []bool{false, true} {
		e := aheadCase(t, "merged")
		e.fr.down(nil)
		step := func() store.Request {
			e.ck.add(time.Hour)
			e.one()
			return e.want(e.rv, store.Applying)
		}
		if before {
			e.fr.pushMain = &RefusedError{Why: "protected branch"}
			if r := step(); GitFix(r, "") == "" || r.Remote.AtBranch != r.Merge {
				t.Fatalf("no branch: %+v", r.Remote)
			}
		}
		branches := e.fr.count("pushbranch")
		e.fr.pushMain = &RefusedError{Here: true, Why: "plc-2 is the builder now"}
		r := step()
		if r.Remote.AtBranch != "" || GitFix(r, r.Merge) != "" || e.fr.count("pushbranch") != branches {
			t.Errorf("before %v: %+v, %d more branches", before, r.Remote, e.fr.count("pushbranch")-branches)
		}
		if d := r.Remote.Detail; !strings.Contains(d, "plc-2 is the builder now") || strings.Contains(d, "git commands") {
			t.Errorf("before %v: %q", before, d)
		}
	}
}
