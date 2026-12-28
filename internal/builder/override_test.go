package builder

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

func ruleFailed(ids ...string) []store.GateStep {
	s := store.GateStep{Unit: "lift", Step: store.StepTest, Finished: true, Naut: store.NautPin, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}
	for _, id := range ids {
		s.Diagnostics = append(s.Diagnostics, store.Diagnostic{Severity: store.SevError, ID: id, Message: "m"})
	}
	return []store.GateStep{s}
}

const testFailed = "cuttle/test-failed"

// overrideEnv is a plant with a change on it, and its revert in review. The gate says
// gives to every check of a revert.
func overrideEnv(t *testing.T, gives []store.GateStep) (e *orderEnv, s *Service, target, rv string) {
	t.Helper()
	base, s := svcSetup(t, editLift)
	e = withOrderGate(base)
	target = e.onPlant(lift("new"))
	e.says(gives)
	rv = e.revert(target)
	e.one()
	e.want(rv, store.Review)
	return e, s, target, rv
}

func (e *orderEnv) says(gives []store.GateStep) {
	e.g.mu.Lock()
	defer e.g.mu.Unlock()
	e.g.fakeGate.says = func(s GateSpec) []store.GateStep {
		if s.Revert {
			return gives
		}
		return nil
	}
}

func last(r store.Request) *store.Round { return r.Latest() }

func approveBody(d api.Detail) api.ApproveBody {
	b := api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree}
	if d.Override != nil {
		b.Override = d.Override.Hash
	}
	return b
}

func (e *orderEnv) detail(s *Service, id string) api.Detail {
	e.t.Helper()
	d, err := s.Get(e.ctx, front, id)
	e.ok(err)
	return d
}

// The whole way: the card offers it, the approval names the result, and the commit, its
// record and the plant have it.
func TestARevertIsApprovedAlthoughChecksFailed(t *testing.T) {
	e, s, target, rv := overrideEnv(t, ruleFailed(testFailed, testFailed))
	// With a system.yaml that serve can start on, the last look at it lets this through.
	sys := liftElsewhere(t, "a")
	e.b.Instance, e.b.System = "a", func(string) (*system.System, error) { return sys, nil }
	d := e.detail(s, rv)
	if d.Override == nil || d.Override.Hash == "" || d.Override.Blocked != "" || len(d.Override.Failed) != 1 || d.Override.Failed[0].Errors != 2 {
		t.Fatalf("the card: %+v", d.Override)
	}
	plain := approveBody(d)
	plain.Override = ""
	if _, err := s.Approve(e.ctx, front, rv, plain); code(err) != api.CodeWrongState {
		t.Errorf("approved without a word about the checks: %v", err)
	}
	wrong := approveBody(d)
	wrong.Override = strings.Repeat("0", 64)
	if _, err := s.Approve(e.ctx, front, rv, wrong); code(err) != api.CodeStaleRound {
		t.Errorf("approved with another result: %v", err)
	}
	if _, err := s.Approve(e.ctx, agent, rv, approveBody(d)); code(err) != api.CodeForbidden {
		t.Errorf("approved by an agent: %v", err)
	}
	if ad, err := s.Get(e.ctx, agent, rv); err != nil || ad.Override != nil {
		t.Errorf("an agent is offered it: %v %+v", err, ad.Override)
	}
	if nd, err := s.Get(e.ctx, api.Caller{From: authz.Front}, rv); err != nil || nd.Override != nil {
		t.Errorf("offered with nobody signed in: %v %+v", err, nd.Override)
	}
	e.want(rv, store.Review)
	_, err := s.Approve(e.ctx, front, rv, approveBody(d))
	e.ok(err)
	e.one()
	r := e.want(rv, store.Applied)
	c := e.ws.commits[r.Merge]
	if trailer(c, "Cuttle-Overrode") != "the tests of lift (2 errors)" || !strings.Contains(e.ws.file(r.Merge, ".cuttle/requests/"+rv+".md"), d.Override.Hash) {
		t.Errorf("the commit: %v", c.trailers)
	}
	if trailer(e.ws.commits[e.get(target).Merge], "Cuttle-Overrode") != "" {
		t.Error("an ordinary merge says that something was overridden")
	}
	if e.detail(s, rv).Override != nil {
		t.Error("offered on a request that is on the plant")
	}
}

func TestWhatCantBeOverridden(t *testing.T) {
	other := ruleFailed(testFailed)
	other[0].Naut = ""
	for what, c := range map[string]struct {
		gives []store.GateStep
		say   string
	}{
		"an error of the build": {ruleFailed(testFailed, "cuttle/no-json"), "cuttle/no-json"},
		"another naut":          {other, "clean clone"},
	} {
		e, s, _, rv := overrideEnv(t, c.gives)
		d := e.detail(s, rv)
		if d.Override == nil || d.Override.Hash != "" || !strings.Contains(d.Override.Blocked, c.say) {
			t.Errorf("%s: %+v", what, d.Override)
		}
		b := approveBody(d)
		b.Override = last(e.get(rv)).GateHash()
		if _, err := s.Approve(e.ctx, front, rv, b); code(err) != api.CodeWrongState {
			t.Errorf("%s: %v", what, err)
		}
		e.want(rv, store.Review)
	}
	// Nor is it offered where there is nothing to approve.
	re, rs, _, rv := overrideEnv(t, ruleFailed(testFailed))
	_, err := re.st.Update(rv, func(x *store.Request) error {
		x.Flags = append(x.Flags, store.Flag{Kind: store.FlagNoChange, Severity: store.Red})
		return nil
	})
	re.ok(err)
	if d := re.detail(rs, rv); d.Override != nil {
		t.Errorf("a revert that changes nothing: %+v", d.Override)
	}
	// An ordinary request that fails in the same way has no such offer.
	e, s := svcSetup(t, editLift)
	e.gate.says = func(GateSpec) []store.GateStep { return ruleFailed(testFailed) }
	e.b.MaxRounds = 1
	id := e.create("x", "lift")
	e.step()
	r := e.want(id, store.Review)
	d, err := s.Get(e.ctx, front, id)
	if err != nil || d.Override != nil {
		t.Errorf("an ordinary request: %v %+v", err, d.Override)
	}
	b := approveBody(d)
	b.Override = r.Latest().GateHash()
	if _, err := s.Approve(e.ctx, front, id, b); code(err) != api.CodeWrongState {
		t.Errorf("an ordinary request was approved: %v", err)
	}
}

// Main moved: the revert is made again and checked again, and the person looks again,
// whatever the checks say now.
func TestAnOverrideIsOfOneResultWhenMainMoves(t *testing.T) {
	for what, now := range map[string][]store.GateStep{
		"the same failure": ruleFailed(testFailed), "another": ruleFailed(testFailed, testFailed),
		"it passes": {{Unit: "lift", Step: store.StepTest, OK: true, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}},
	} {
		e, s, _, rv := overrideEnv(t, ruleFailed(testFailed))
		_, err := s.Approve(e.ctx, front, rv, approveBody(e.detail(s, rv)))
		e.ok(err)
		e.ws.commitOnMain(map[string]string{"units/overview/hmi/src/page.svelte": "<div>new</div>\n"})
		e.says(now)
		e.one()
		r := e.want(rv, store.Review)
		l := r.Latest()
		if l.N != 2 || l.Kind != store.RoundRebase || r.Decision != nil || !strings.HasPrefix(l.Final.Summary, "Reverted again") {
			t.Errorf("%s: %+v, decision %+v", what, l, r.Decision)
		}
		if !hasFlag(r, store.FlagRebaseMoved) && !hasFlag(r, store.FlagGateFailed) {
			t.Errorf("%s: nothing says why: %+v", what, r.Flags)
		}
		// Approved once more, it goes.
		_, err = s.Approve(e.ctx, front, rv, approveBody(e.detail(s, rv)))
		e.ok(err)
		e.one()
		e.want(rv, store.Applied)
	}
}

// A revert on a moved main is the undo made again: what main has got since stays, and a
// rebase, which would carry anything else along, isn't used.
func TestARevertIsMadeAgainAndNotRebased(t *testing.T) {
	e, _, _, rv := overrideEnv(t, nil)
	e.ws.commitOnMain(map[string]string{"units/overview/hmi/src/page.svelte": "<div>new</div>\n"})
	e.ws.rebaseAdds = map[string]string{"units/lift/programs/extra.st": "x"}
	e.ok(e.approve(rv))
	e.one()
	r := e.want(rv, store.Applied)
	if e.ws.file(r.Merge, "units/lift/programs/extra.st") != "" || e.ws.file(r.Merge, "units/overview/hmi/src/page.svelte") != "<div>new</div>\n" ||
		e.ws.file(r.Merge, "units/lift/programs/main.st") != baseRepo["units/lift/programs/main.st"] {
		t.Errorf("merged %v", e.ws.commits[r.Merge].files)
	}
}

// Content decides: a round that isn't the plain undo of a change on main can't be
// approved with failed checks, nor merged with such an approval.
func TestOnlyAPlainUndoIsOverridden(t *testing.T) {
	twist := map[string]func(e *orderEnv, target, rv string){
		"another tree": func(e *orderEnv, _, rv string) {
			r := e.get(rv)
			files := clone(e.ws.commits[r.Latest().Commit].files)
			files["units/lift/programs/extra.st"] = "x"
			e.ws.mu.Lock()
			c := e.ws.put(r.Base, files, "round", nil)
			e.ws.mu.Unlock()
			_, err := e.st.Update(rv, func(x *store.Request) error {
				x.Latest().Commit, x.Latest().Tree = c, treeOf(files)
				return nil
			})
			e.ok(err)
		},
		"the target isn't that commit": func(e *orderEnv, target, _ string) {
			_, err := e.st.Update(target, func(x *store.Request) error { x.Merge = e.ws.commits[x.Merge].parent; return nil })
			e.ok(err)
		},
	}
	for what, f := range twist {
		e, s, target, rv := overrideEnv(t, ruleFailed(testFailed))
		f(e, target, rv)
		d := e.detail(s, rv)
		if d.Override == nil || d.Override.Hash != "" || !strings.Contains(d.Override.Blocked, "no longer a plain undo of "+target) {
			t.Errorf("%s, the card: %+v", what, d.Override)
		}
		b := approveBody(d)
		b.Override = last(e.get(rv)).GateHash()
		if _, err := s.Approve(e.ctx, front, rv, b); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "plain undo") {
			t.Errorf("%s, approved: %v", what, err)
		}

		e, _, target, rv = overrideEnv(t, ruleFailed(testFailed))
		f(e, target, rv)
		l := last(e.get(rv)) // approved past the service, which looks too
		_, err := e.st.Transition(rv, store.Approved, store.Approval("ana", time.Now(), l.N, l.Commit, l.Tree, l.GateHash()))
		e.ok(err)
		head, _ := e.ws.Head(e.ctx)
		e.one()
		r := e.want(rv, store.Review)
		if now, _ := e.ws.Head(e.ctx); now != head || r.Decision != nil || !hasFlag(r, store.FlagGateFailed) {
			t.Errorf("%s after the approval: main moved %v, %+v %+v", what, now != head, r.Decision, r.Flags)
		}
	}
}

// Nothing that failed is merged, staged or landed on an approval of another result.
func TestTheMergeLooksAtTheResultAgain(t *testing.T) {
	change := func(e *orderEnv, rv string) {
		_, err := e.st.Update(rv, func(x *store.Request) error {
			x.Latest().Gate[0].Diagnostics[0].Message = "something else"
			return nil
		})
		e.ok(err)
	}
	sentBack := func(e *orderEnv, what, rv, head string) {
		t.Helper()
		r := e.want(rv, store.Review)
		if now, _ := e.ws.Head(e.ctx); now != head || r.Decision != nil || r.Remote != nil {
			t.Errorf("%s: main moved %v, %+v %+v", what, now != head, r.Decision, r.Remote)
		}
	}
	e, s, _, rv := overrideEnv(t, ruleFailed(testFailed))
	_, err := s.Approve(e.ctx, front, rv, approveBody(e.detail(s, rv)))
	e.ok(err)
	change(e, rv)
	head, _ := e.ws.Head(e.ctx)
	e.one()
	sentBack(e, "merge", rv, head)

	for what, steps := range map[string]int{"stage": 0, "push": 1, "land": 2} {
		e, fr, ck, target := remoteOrder(t)
		e.says(ruleFailed(testFailed))
		rv := e.revert(target)
		e.one()
		l := last(e.want(rv, store.Review))
		_, err := e.st.Transition(rv, store.Approved, store.Approval("ana", ck.now(), l.N, l.Commit, l.Tree, l.GateHash()))
		e.ok(err)
		for range steps {
			e.one()
		}
		change(e, rv)
		fr.ci = []CIResult{{State: CIPass, Seen: true}}
		ck.add(11e9)
		head, _ := e.ws.Head(e.ctx)
		e.one()
		sentBack(e, what, rv, head)
		if _, there := fr.branches[rv]; there {
			t.Errorf("%s: its branch is still at the remote", what)
		}
	}
	// With the result that was approved it lands.
	e, fr, ck, target := remoteOrder(t)
	e.says(ruleFailed(testFailed))
	rv = e.revert(target)
	e.one()
	l := last(e.want(rv, store.Review))
	_, err = e.st.Transition(rv, store.Approved, store.Approval("ana", ck.now(), l.N, l.Commit, l.Tree, l.GateHash()))
	e.ok(err)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	for range 3 {
		ck.add(11e9)
		e.one()
	}
	e.want(rv, store.Applied)
}

// With another naut than the one Cuttle started with, the offer is gone and an open card's
// hash is refused; after the restart both are back. Other approvals are not touched.
func TestNoOverrideWhileNautHasMoved(t *testing.T) {
	e, s, _, rv := overrideEnv(t, ruleFailed(testFailed))
	open := approveBody(e.detail(s, rv))
	for _, moved := range []string{api.NautRepointed, api.NautChanged} {
		s.NautMoved, s.NautNow = nautSays(moved)
		if d := e.detail(s, rv); d.Override == nil || d.Override.Hash != "" || !strings.Contains(d.Override.Blocked, "Restart cuttle serve") {
			t.Errorf("%s: %+v", moved, d.Override)
		}
		if _, err := s.Approve(e.ctx, front, rv, open); code(err) != api.CodeWrongState {
			t.Errorf("%s: %v", moved, err)
		}
		e.want(rv, store.Review)
	}
	// The card may be behind the look that an approval makes: that one decides.
	for _, c := range []struct {
		moved  string
		looked bool
		why    string
	}{{api.NautChanged, true, "Restart cuttle serve"}, {"", false, "couldn't check whether the naut has moved"}} {
		s.NautMoved, _ = nautSays("")
		s.NautNow = func(context.Context) (string, bool) { return c.moved, c.looked }
		_, err := s.Approve(e.ctx, front, rv, open)
		if code(err) != api.CodeWrongState || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%+v: %v", c, err)
		}
		e.want(rv, store.Review)
	}
	s.NautMoved, s.NautNow = nautSays("")
	_, err := s.Approve(e.ctx, front, rv, approveBody(e.detail(s, rv)))
	e.ok(err)

	// An approval of a request whose checks passed goes through either way.
	e, s, _, rv = overrideEnv(t, nil)
	s.NautMoved, _ = nautSays(api.NautChanged)
	s.NautNow = func(context.Context) (string, bool) {
		t.Error("an approval of passed checks looked at naut")
		return "", false
	}
	_, err = s.Approve(e.ctx, front, rv, approveBody(e.detail(s, rv)))
	e.ok(err)
}

// nautSays is a naut watch that answers moved, to the card and to an approval.
func nautSays(moved string) (func() string, func(context.Context) (string, bool)) {
	return func() string { return moved }, func(context.Context) (string, bool) { return moved, true }
}
