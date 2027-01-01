package builder

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// The commands are typed into a shell: only whole ids and Cuttle's own words get there, and
// only where they put something right. That they do is tested on real git (internal/remote).
func TestGitFix(t *testing.T) {
	theirs, ours, merge := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	moved := func(change func(r *store.Request)) store.Request {
		r := store.Request{ID: "r-20261224-0001", State: store.Approved, Merge: merge,
			Remote: &store.RemoteGate{Phase: store.RemoteFailed, Trouble: store.TroubleDiverged, Theirs: theirs, AtBranch: ours}}
		change(&r)
		return r
	}
	protected := func(change func(r *store.Request)) store.Request {
		r := store.Request{ID: "r-20261224-0001", State: store.Applying, Merge: merge,
			Remote: &store.RemoteGate{Phase: store.RemoteWaiting, Trouble: store.TroubleRefused, AtBranch: merge}}
		change(&r)
		return r
	}
	same := func(*store.Request) {}
	fetch := "git fetch origin refs/heads/cuttle/r-20261224-0001"
	put := fetch + " && git fetch origin refs/heads/main && git push origin " + theirs + ":refs/heads/by-hand-aaaaaaaaaaaa" +
		" && git push --force-with-lease=refs/heads/main:" + theirs + " origin " + ours + ":refs/heads/main"
	for name, c := range map[string]struct {
		r    store.Request
		ours string
		want string
	}{
		"moved":                         {moved(same), ours, put},
		"moved, merged":                 {moved(func(r *store.Request) { r.Remote.AtBranch = merge }), ours, put},
		"moved, out for CI":             {moved(func(r *store.Request) { r.Merge, r.Remote.Staged, r.Remote.AtBranch = "", merge, merge }), ours, put},
		"moved, nothing at the branch":  {moved(func(r *store.Request) { r.Remote.AtBranch, r.Remote.Phase = "", store.RemoteWaiting }), ours, ""},
		"moved, nothing, nor staged":    {moved(func(r *store.Request) { r.Remote.AtBranch, r.Merge = "", "" }), ours, ""},
		"moved, the branch lacks ours":  {moved(func(r *store.Request) { r.Remote.AtBranch = theirs }), ours, ""},
		"moved, theirs is no id":        {moved(func(r *store.Request) { r.Remote.Theirs = theirs[:39] + ";" }), ours, ""},
		"moved, theirs has a line more": {moved(func(r *store.Request) { r.Remote.Theirs = theirs + "\nx" }), ours, ""},
		"moved, a short id":             {moved(func(r *store.Request) { r.Remote.Theirs = theirs[:12] }), ours, ""},
		"moved, ours is no id":          {moved(func(r *store.Request) { r.Remote.AtBranch = merge }), "$(x)", ""},
		"moved, ours isn't known":       {moved(same), "", ""},
		"protected":                     {protected(same), "", fetch + " && git push origin " + merge + ":refs/heads/main"},
		"protected, no branch there":    {protected(func(r *store.Request) { r.Remote.AtBranch = "" }), "", ""},
		"protected, another is up":      {protected(func(r *store.Request) { r.Remote.AtBranch = ours }), "", ""},
		"protected, not merged":         {protected(func(r *store.Request) { r.State = store.Approved }), "", ""},
		"protected, merge is no id":     {protected(func(r *store.Request) { r.Merge, r.Remote.AtBranch = "$(x)", "$(x)" }), "", ""},
		"no request id":                 {protected(func(r *store.Request) { r.ID = "x;y" }), "", ""},
		"pushed":                        {protected(func(r *store.Request) { r.Remote.MainPushed = true }), "", ""},
		"down":                          {protected(func(r *store.Request) { r.Remote.Trouble = store.TroubleDown }), ours, ""},
		"no remote":                     {store.Request{ID: "r-20261224-0001"}, ours, ""},
	} {
		if got := GitFix(c.r, c.ours); got != c.want || strings.Contains(got, "\n") {
			t.Errorf("%s:\n%s\nwant\n%s", name, got, c.want)
		}
	}
}

// Ours is the newest merge that was pushed, by main's order. A person's card has the
// commands, an agent's doesn't.
func TestTheCardHasTheCommands(t *testing.T) {
	e := aheadCase(t, "checkmain")
	theirs, first, second := strings.Repeat("a", 40), strings.Repeat("1", 40), strings.Repeat("2", 40)
	e.b.WS = mergesAre{e.ws, []Merge{{ID: "r-9", Commit: "9"}, {ID: e.x, Commit: second}, {ID: string(e.get(e.rv).RevertOf), Commit: first}}}
	for _, id := range []string{e.x, string(e.get(e.rv).RevertOf)} {
		_, err := e.st.Update(id, func(x *store.Request) error { x.Remote = &store.RemoteGate{MainPushed: true}; return nil })
		e.ok(err)
	}
	_, err := e.st.Update(e.rv, func(x *store.Request) error {
		x.Remote.Trouble, x.Remote.Theirs, x.Remote.AtBranch = store.TroubleDiverged, theirs, second
		return nil
	})
	e.ok(err)
	s := e.service()
	d, err := s.Get(e.ctx, front, e.rv)
	e.ok(err)
	if !strings.HasSuffix(d.GitFix, theirs+" origin "+second+":refs/heads/main") {
		t.Errorf("%q", d.GitFix)
	}
	if d, err = s.Get(e.ctx, agent, e.rv); err != nil || d.GitFix != "" {
		t.Errorf("an agent gets %q, %v", d.GitFix, err)
	}
	// Nothing for one that has ended, nor when Cuttle runs without the git server.
	r := e.get(e.rv)
	r.State = store.Applied
	if got, err := e.b.gitFix(e.ctx, r); got != "" || err != nil {
		t.Errorf("ended: %q, %v", got, err)
	}
	e.b.Remote = nil
	if got, err := e.b.gitFix(e.ctx, e.get(e.rv)); got != "" || err != nil {
		t.Errorf("without a git server: %q, %v", got, err)
	}
}

type mergesAre struct {
	Workspace
	ms []Merge
}

func (m mergesAre) Merges(context.Context, string) ([]Merge, error) { return m.ms, nil }

// When the push of main is refused, that commit goes up as the revert's branch, with CI's
// answer to it on the card. A branch that doesn't get there changes nothing.
func TestARefusedPushGoesUpAsABranch(t *testing.T) {
	for _, first := range []bool{false, true} { // on the plant already
		for says, ci := range map[string]CIResult{
			"checks passed on it":        {State: CIPass, Seen: true, URL: "https://ci.example/2"},
			"checks failed on it: lift":  {State: CIFail, Seen: true, Detail: "lift"},
			"own checks still run":       {State: CIPending, Seen: true},
			"push pending: protected br": {State: CIPending},
		} {
			e := aheadCase(t, map[bool]string{true: "checkmain", false: "merged"}[first])
			if first {
				e.ok(e.click(e.rv))
			}
			e.fr.down(nil)
			e.fr.pushMain = &RefusedError{Why: "protected branch"}
			e.fr.ci = []CIResult{ci}
			delete(e.fr.branches, e.rv)
			e.ck.add(6 * time.Minute)
			e.one()
			r := e.want(e.rv, store.Applying)
			if e.fr.branches[e.rv] != r.Merge || r.Remote.Phase != store.RemoteWaiting || r.Remote.Staged != r.Merge || r.Remote.URL != ci.URL ||
				!strings.Contains(r.Remote.Detail, says) || strings.HasPrefix(r.Remote.Detail, "on the plant") != first || r.Remote.Trouble != store.TroubleRefused || r.Ahead() != first {
				t.Errorf("first %v, %s: %+v, branches %v", first, says, r.Remote, e.fr.branches)
			}
			if !ci.Seen && !strings.HasSuffix(r.Remote.Detail, "protected branch") {
				t.Errorf("first %v: it says that checks run, and none began: %s", first, r.Remote.Detail)
			}
			phase, detail := r.Remote.Phase, "protected branch"
			e.fr.pushErr = errDown
			e.ck.add(6 * time.Minute)
			e.one()
			if r = e.want(e.rv, store.Applying); r.Remote.Phase != phase || !strings.HasSuffix(r.Remote.Detail, detail) || e.b.errs[e.rv] != 0 {
				t.Errorf("first %v, no branch: %+v", first, r.Remote)
			}
			e.fr.pushMain, e.fr.pushErr = nil, nil
			e.ck.add(6 * time.Minute)
			e.one()
			if r = e.want(e.rv, store.Applied); e.fr.branches[e.rv] != "" || e.p.swaps[r.Merge] != 1 {
				t.Errorf("first %v: the branch stays, or applied %v", first, e.p.swaps)
			}
		}
	}
}

// A push of main that only got no answer needs nobody at the git server: no branch goes up.
func TestNoBranchGoesUpWhenItIsOnlyDown(t *testing.T) {
	for _, first := range []bool{false, true} { // on the plant already
		e := aheadCase(t, map[bool]string{true: "checkmain", false: "merged"}[first])
		if first {
			e.ok(e.click(e.rv))
		}
		e.fr.down(nil)
		e.fr.pushMain = errDown
		delete(e.fr.branches, e.rv)
		e.ck.add(6 * time.Minute)
		e.one()
		if r := e.want(e.rv, store.Applying); e.fr.branches[e.rv] != "" || r.Remote.Trouble != store.TroubleDown || strings.Contains(r.Remote.Detail, "own checks") {
			t.Errorf("first %v: %+v, branches %v", first, r.Remote, e.fr.branches)
		}
	}
}

// The record says that the branch is there only when it is, whether CI can be read or not.
func TestABranchIsThereOnlyWhenItWasPushed(t *testing.T) {
	for _, up := range []bool{false, true} {
		e := aheadCase(t, "checkmain")
		e.ok(e.click(e.rv))
		e.fr.down(nil)
		e.fr.pushMain = &RefusedError{Why: "protected branch"}
		if up {
			e.fr.ciErr = errDown
		} else {
			e.fr.pushErr = errDown
		}
		e.one()
		r := e.want(e.rv, store.Applying)
		if (r.Remote.Phase == store.RemoteWaiting) != up || (e.fr.branches[e.rv] == r.Merge) != up || r.Remote.Trouble != store.TroubleRefused {
			t.Errorf("up %v: %+v, branches %v", up, r.Remote, e.fr.branches)
		}
	}
}

// A link that isn't a plain https one never gets onto the card.
func TestAWaitingRevertKeepsNoOddLink(t *testing.T) {
	odd := []CIResult{{State: CIFail, Seen: true, URL: "javascript:alert(1)"}}
	e, fr, ck, rv := approvedRevert(t)
	e.one()
	e.one()
	fr.ci = odd
	ck.add(11 * time.Second)
	e.one()
	if r := e.want(rv, store.Approved); r.Remote.Trouble != store.TroubleCIRed || r.Remote.URL != "" {
		t.Errorf("%+v", r.Remote)
	}
	a := aheadCase(t, "merged")
	a.fr.down(nil)
	a.fr.pushMain, a.fr.ci = &RefusedError{Why: "protected branch"}, odd
	a.ck.add(6 * time.Minute)
	a.one()
	if r := a.want(a.rv, store.Applying); r.Remote.Trouble != store.TroubleRefused || r.Remote.URL != "" {
		t.Errorf("%+v", r.Remote)
	}
}

// What kept a revert from main is over once it is merged.
func TestAMergedRevertStartsWithoutTrouble(t *testing.T) {
	e := aheadCase(t, "checkmain")
	if r := e.get(e.rv); r.Remote.Trouble == "" {
		t.Fatal("no trouble: this shows nothing")
	}
	e.ok(e.b.markApplying(e.rv, "m", nil))
	if r := e.want(e.rv, store.Applying); r.Remote.Trouble != "" {
		t.Errorf("%+v", r.Remote)
	}
}

// Every trouble has words of its own for the commit, and those of CI go on for as long as
// CI's answer is the same.
func TestTheWordsForTrouble(t *testing.T) {
	seen := map[string]store.Trouble{}
	answers := map[string]CIResult{"red": {State: CIFail, Seen: true}, "none": {State: CIPending}, "running": {State: CIPending, Seen: true}, "green": {State: CIPass, Seen: true}}
	for trouble, c := range map[store.Trouble]struct{ words, still string }{
		"":                     {"not known to be pushed", ""},
		store.TroubleDown:      {"remote down", ""},
		store.TroubleDiverged:  {"main changed by hand at the remote", ""},
		store.TroubleRefused:   {"remote refused", ""},
		store.TroubleCIRed:     {"CI failed", "red"},
		store.TroubleCINone:    {"CI never started", "none"},
		store.TroubleCIRunning: {"CI not finished", "running"},
	} {
		words := whyNow(trouble)
		if other, twice := seen[words]; twice || words != c.words {
			t.Errorf("%q: %q, as %q", trouble, words, other)
		}
		seen[words] = trouble
		for name, a := range answers {
			if stillCI(trouble, a) != (name == c.still) {
				t.Errorf("%q, CI is %s: still %v", trouble, name, stillCI(trouble, a))
			}
		}
	}
}

// A revert that finds main moved says at which commit, before its merge and after it.
func TestADivergedMainIsNamed(t *testing.T) {
	moved := &RefusedError{Why: "it holds abc", Diverged: true, Theirs: "abc"}
	for _, where := range []string{"checkmain", "merged"} {
		e := aheadCase(t, where)
		e.fr.down(nil)
		e.fr.mainErr, e.fr.pushMain = moved, &RefusedError{Why: "rejected"}
		e.ck.add(6 * time.Minute)
		e.one()
		if g := e.get(e.rv).Remote; g.Trouble != store.TroubleDiverged || g.Theirs != "abc" {
			t.Errorf("%s: %+v", where, g)
		}
		e.fr.down(errDown)
		e.ck.add(6 * time.Minute)
		e.one()
		if g := e.get(e.rv).Remote; g.Trouble != store.TroubleDown || g.Theirs != "" {
			t.Errorf("%s, then down: %+v", where, g)
		}
	}
}

// movedCase is a revert whose first look at the git server's main finds it changed by hand.
func movedCase(t *testing.T) (e *cutEnv, ours string) {
	e = aheadCase(t, "checkmain")
	_, err := e.st.Update(string(e.get(e.rv).RevertOf), func(x *store.Request) error { x.Remote = &store.RemoteGate{MainPushed: true}; return nil })
	e.ok(err)
	ours, err = e.b.ours(e.ctx)
	e.ok(err)
	if ours == "" {
		t.Fatal("no commit was pushed: this shows nothing")
	}
	e.fr.down(nil)
	e.fr.mainErr = &RefusedError{Why: "changed by hand", Diverged: true, Theirs: "abc"}
	e.ck.add(6 * time.Minute)
	return e, ours
}

// Main may have been replaced, so that no clone has ours: it goes up as the revert's branch.
// That is no upload of the revert: it doesn't hold main, CI isn't asked, and nothing is there
// to stop. Once main is right again, the revert's own commit takes the branch.
func TestOursGoesUpWhenMainIsChangedByHand(t *testing.T) {
	e, ours := movedCase(t)
	e.fr.onKeep = func() {
		if g := e.get(e.rv).Remote; g == nil || g.Trouble != store.TroubleDiverged || g.AtBranch != "" {
			t.Errorf("nothing is saved before the push, so a withdrawal would leave the branch: %+v", g)
		}
	}
	asked := e.fr.count("ci")
	e.one()
	r := e.want(e.rv, store.Approved)
	if g := r.Remote; g.AtBranch != ours || e.fr.branches[e.rv] != ours || g.Phase != store.RemoteFailed || g.Staged != "" || g.PushedAt != nil || strings.Contains(g.Detail, "branch") {
		t.Errorf("%+v, branches %v", g, e.fr.branches)
	}
	if holdsMain(r) || e.b.remoteWait(r) != "" || e.fr.count("ci") != asked {
		t.Errorf("it is taken for the revert's upload: holds %v, stop %q", holdsMain(r), e.b.remoteWait(r))
	}
	e.fr.mainErr = nil // put right, with the command or without
	for range 3 {
		e.ck.add(6 * time.Minute)
		e.one()
	}
	if r = e.want(e.rv, store.Applied); e.fr.branches[e.rv] != "" || e.p.swaps[r.Merge] != 1 {
		t.Errorf("branches %v, applied %v", e.fr.branches, e.p.swaps)
	}
	for _, c := range e.fr.ciAsked {
		if c == ours {
			t.Error("CI's word on ours was asked for the revert")
		}
	}
}

// What happens to the branch at the server is seen at the next try: a deleted one is put
// back, and somebody's commit there stays, with no commands on the card.
func TestTheBranchWithOursIsLookedAtAgain(t *testing.T) {
	theirs := strings.Repeat("a", 40)
	for name, at := range map[string]string{"deleted": "", "somebody's commit": "hand"} {
		e, ours := movedCase(t)
		e.fr.mainErr = &RefusedError{Why: "changed by hand", Diverged: true, Theirs: theirs}
		card := func() (*store.RemoteGate, string) {
			r := e.want(e.rv, store.Approved)
			cmd, err := e.b.gitFix(e.ctx, r)
			e.ok(err)
			return r.Remote, cmd
		}
		e.one()
		if _, cmd := card(); cmd == "" {
			t.Fatalf("%s: no commands to begin with", name)
		}
		delete(e.fr.branches, e.rv)
		if at != "" {
			e.fr.branches[e.rv] = at
		}
		e.ck.add(6 * time.Minute)
		e.one()
		g, cmd := card()
		switch {
		case at == "" && (e.fr.branches[e.rv] != ours || g.AtBranch != ours || cmd == ""):
			t.Errorf("%s: %+v, branches %v, commands %q", name, g, e.fr.branches, cmd)
		case at != "" && (e.fr.branches[e.rv] != at || g.AtBranch != "" || cmd != "" || !strings.Contains(g.Detail, noBranch(e.rv))):
			t.Errorf("%s: %+v, branches %v, commands %q", name, g, e.fr.branches, cmd)
		}
	}
}

// A revert that is out for CI doesn't push again, so a branch deleted then stays gone. The
// way out is on the card: stop waiting for CI, and approve it again. Its first look at main
// then puts the branch up.
func TestABranchDeletedWhileOutForCIComesBackAfterAStop(t *testing.T) {
	theirs := strings.Repeat("a", 40)
	e := aheadCase(t, "out for CI")
	_, err := e.st.Update(string(e.get(e.rv).RevertOf), func(x *store.Request) error { x.Remote = &store.RemoteGate{MainPushed: true}; return nil })
	e.ok(err)
	e.fr.down(nil)
	e.fr.mainErr = &RefusedError{Why: "changed by hand", Diverged: true, Theirs: theirs}
	card := func() (store.Request, string) {
		r := e.get(e.rv)
		cmd, err := e.b.gitFix(e.ctx, r)
		e.ok(err)
		return r, cmd
	}
	e.ck.add(6 * time.Minute)
	e.one()
	delete(e.fr.branches, e.rv)
	e.ck.add(6 * time.Minute)
	e.one()
	if r, cmd := card(); r.Remote.Phase != store.RemoteWaiting || e.fr.branches[e.rv] != "" || cmd == "" {
		t.Fatalf("not the case: %+v, branches %v, commands %q", r.Remote, e.fr.branches, cmd)
	}
	if s := e.b.remoteWait(e.get(e.rv)); s != api.StopCI {
		t.Fatalf("the card offers no stop: %q", s)
	}
	_, err = e.b.Stop(e.ctx, e.rv, "ben", api.StopBody{Phase: api.StopCI})
	e.ok(err)
	e.want(e.rv, store.Review)
	e.ok(e.approve(e.rv))
	e.ck.add(6 * time.Minute)
	e.one()
	r, cmd := card()
	ours, err := e.b.ours(e.ctx)
	e.ok(err)
	if r.State != store.Approved || ours == "" || e.fr.branches[e.rv] != ours || r.Remote.AtBranch != ours || cmd == "" {
		t.Errorf("%s %+v, branches %v, commands %q", r.State, r.Remote, e.fr.branches, cmd)
	}
}

// The branch goes away with a revert that is withdrawn.
func TestTheBranchWithOursGoesAwayAfterAWithdrawal(t *testing.T) {
	e, ours := movedCase(t)
	e.one()
	if e.fr.branches[e.rv] != ours {
		t.Fatalf("%v", e.fr.branches)
	}
	if !e.fr.keepLimited {
		t.Error("a server that hangs holds up the loop")
	}
	_, err := e.b.Stop(e.ctx, e.rv, "ben", api.StopBody{Phase: api.StopMerge, Round: withdrawRound(e.get(e.rv))})
	e.ok(err)
	for range 3 {
		e.b.Step(e.ctx)
	}
	if e.want(e.rv, store.Rejected); e.fr.branches[e.rv] != "" {
		t.Errorf("%v", e.fr.branches)
	}
}

// Without the branch the card says why there are no commands, and the next try puts it up.
func TestOursIsNotTaken(t *testing.T) {
	for name, hinder := range map[string]func(*cutEnv){
		"somebody's commit is there": func(e *cutEnv) { e.fr.branches[e.rv] = "hand" },
		"refused":                    func(e *cutEnv) { e.fr.pushErr = &RefusedError{Why: "no new branches"} },
		"down":                       func(e *cutEnv) { e.fr.pushErr = errDown },
	} {
		e, ours := movedCase(t)
		hinder(e)
		_, err := e.st.Update(e.rv, func(x *store.Request) error { x.Remote.AtBranch = "older"; return nil })
		e.ok(err)
		was := e.fr.branches[e.rv]
		e.one()
		g := e.want(e.rv, store.Approved).Remote
		if g.AtBranch != "" || e.fr.branches[e.rv] != was || !strings.Contains(g.Detail, "changed by hand. The branch cuttle/"+e.rv) || g.Trouble != store.TroubleDiverged || e.b.errs[e.rv] != 0 {
			t.Errorf("%s: %+v, branches %v", name, g, e.fr.branches)
		}
		e.fr.pushErr = nil
		delete(e.fr.branches, e.rv)
		e.ck.add(6 * time.Minute)
		e.one()
		if g = e.get(e.rv).Remote; g.AtBranch != ours || strings.Contains(g.Detail, "The branch") {
			t.Errorf("%s, then taken: %+v", name, g)
		}
	}
}

// A revert whose own commit is up, one of a system that never pushed, and a person's click
// during the push.
func TestOursIsNotNeeded(t *testing.T) {
	moved := &RefusedError{Why: "changed by hand", Diverged: true, Theirs: "abc"}
	e := aheadCase(t, "out for CI")
	_, err := e.st.Update(string(e.get(e.rv).RevertOf), func(x *store.Request) error { x.Remote = &store.RemoteGate{MainPushed: true}; return nil })
	e.ok(err)
	e.fr.down(nil)
	e.fr.mainErr = moved
	e.ck.add(6 * time.Minute)
	e.one()
	if g := e.want(e.rv, store.Approved).Remote; g.Trouble != store.TroubleDiverged || g.AtBranch != g.Staged || g.Staged == "" || e.fr.count("keepbranch") != 0 {
		t.Errorf("out for CI: %+v, %v", g, e.fr.log)
	}
	e, _ = movedCase(t)
	e.b.WS = mergesAre{e.ws, nil}
	older := func(x *store.Request) error { x.Remote.AtBranch = "older"; return nil }
	_, err = e.st.Update(e.rv, older)
	e.ok(err)
	e.one()
	if g := e.want(e.rv, store.Approved).Remote; g.AtBranch != "older" || e.fr.count("keepbranch") != 0 || g.Trouble != store.TroubleDiverged {
		t.Errorf("never pushed: %+v", g)
	}
	e, _ = movedCase(t)
	e.fr.onKeep = func() { e.ok(e.click(e.rv)) }
	e.b.Step(e.ctx)
	if r := e.get(e.rv); r.Remote.AtBranch != "" || strings.Contains(r.Remote.Detail, "The branch") {
		t.Errorf("clicked meanwhile: %+v", r.Remote)
	}
	// A click on another revert ends the push too, which says nothing of the server.
	e, _ = movedCase(t)
	_, err = e.st.Update(e.rv, older)
	e.ok(err)
	e.fr.onKeep = func() {
		e.b.mu.Lock()
		defer e.b.mu.Unlock()
		e.b.asking()
	}
	e.b.Step(e.ctx)
	if g := e.want(e.rv, store.Approved).Remote; g.AtBranch != "older" || strings.Contains(g.Detail, "The branch") {
		t.Errorf("put off: %+v", g)
	}
}

// A merged revert that finds main changed by hand, and whose branch doesn't get there either.
func TestNoCommandsWithoutTheBranch(t *testing.T) {
	e := aheadCase(t, "checkmain")
	e.ok(e.click(e.rv))
	e.fr.down(nil)
	e.fr.mainErr = &RefusedError{Why: "changed by hand", Diverged: true, Theirs: "abc"}
	e.fr.pushMain, e.fr.pushErr = &RefusedError{Why: "rejected"}, errDown
	e.one()
	if g := e.want(e.rv, store.Applying).Remote; g.AtBranch != "" || g.Trouble != store.TroubleDiverged || !strings.HasSuffix(g.Detail, noBranch(e.rv)) {
		t.Errorf("%+v", g)
	}
	e.fr.pushErr = nil
	e.ck.add(6 * time.Minute)
	e.one()
	if r := e.want(e.rv, store.Applying); r.Remote.AtBranch != r.Merge || strings.Contains(r.Remote.Detail, "The branch") {
		t.Errorf("%+v", r.Remote)
	}
}

func TestCutText(t *testing.T) {
	word := strings.Repeat("abcdefghi ", 40)
	for in, want := range map[string]string{
		"short": "short", strings.Repeat("a", 300): strings.Repeat("a", 300),
		word:                                 strings.TrimRight(word[:290], " ") + "…",
		"abcdefg " + word:                    "abcdefg " + strings.TrimRight(word[:290], " ") + "…",
		strings.Repeat("a", 296) + " bcdefg": strings.Repeat("a", 296) + "…",
		strings.Repeat("a", 297) + " bcdefg": strings.Repeat("a", 297) + "…",
		"ab " + strings.Repeat("a", 400):     "ab " + strings.Repeat("a", 294) + "…",
		strings.Repeat("a", 400):             strings.Repeat("a", 297) + "…",
		strings.Repeat("é", 200):             strings.Repeat("é", 148) + "…",
	} {
		if got := CutText(in); got != want || len(got) > 300 || CutText(got) != got {
			t.Errorf("%q\nwant %q", got, want)
		}
	}
}
