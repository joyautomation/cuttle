package builder

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/store"
)

// The commands are typed into a shell: only whole ids and Cuttle's own words get there, and
// only where they put something right. That they do is tested on real git (internal/remote).
func TestGitFix(t *testing.T) {
	theirs, ours, merge := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	moved := func(change func(r *store.Request)) store.Request {
		r := store.Request{ID: "r-20261224-0001", State: store.Approved, Merge: merge,
			Remote: &store.RemoteGate{Phase: store.RemoteFailed, Trouble: store.TroubleDiverged, Theirs: theirs}}
		change(&r)
		return r
	}
	protected := func(change func(r *store.Request)) store.Request {
		r := store.Request{ID: "r-20261224-0001", State: store.Applying, Merge: merge,
			Remote: &store.RemoteGate{Phase: store.RemoteWaiting, Trouble: store.TroubleRefused}}
		change(&r)
		return r
	}
	same := func(*store.Request) {}
	fetch := "git fetch origin refs/heads/cuttle/r-20261224-0001"
	put := []string{"git fetch origin refs/heads/main", "git push origin " + theirs + ":refs/heads/by-hand-aaaaaaaaaaaa",
		"git push --force-with-lease=refs/heads/main:" + theirs + " origin " + ours + ":refs/heads/main"}
	for name, c := range map[string]struct {
		r    store.Request
		ours string
		want []string
	}{
		"moved":                         {moved(same), ours, put},
		"moved, and the branch is up":   {moved(func(r *store.Request) { r.Remote.Phase = store.RemoteWaiting }), ours, append([]string{fetch}, put...)},
		"moved, theirs is no id":        {moved(func(r *store.Request) { r.Remote.Theirs = theirs[:39] + ";" }), ours, nil},
		"moved, theirs has a line more": {moved(func(r *store.Request) { r.Remote.Theirs = theirs + "\nx" }), ours, nil},
		"moved, a short id":             {moved(func(r *store.Request) { r.Remote.Theirs = theirs[:12] }), ours, nil},
		"moved, ours isn't known":       {moved(same), "", nil},
		"protected":                     {protected(same), "", []string{fetch, "git push origin " + merge + ":refs/heads/main"}},
		"protected, no branch there":    {protected(func(r *store.Request) { r.Remote.Phase = store.RemoteStaged }), "", nil},
		"protected, not merged":         {protected(func(r *store.Request) { r.State = store.Approved }), "", nil},
		"protected, merge is no id":     {protected(func(r *store.Request) { r.Merge = "$(x)" }), "", nil},
		"no request id":                 {protected(func(r *store.Request) { r.ID = "x;y" }), "", nil},
		"pushed":                        {protected(func(r *store.Request) { r.Remote.MainPushed = true }), "", nil},
		"down":                          {protected(func(r *store.Request) { r.Remote.Trouble = store.TroubleDown }), ours, nil},
		"no remote":                     {store.Request{ID: "r-20261224-0001"}, ours, nil},
	} {
		if got := GitFix(c.r, c.ours); !slices.Equal(got, c.want) {
			t.Errorf("%s:\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(c.want, "\n"))
		}
	}
}

// Ours is the newest merge that was pushed, by main's order. A person's card has the
// commands, an agent's doesn't.
func TestTheCardHasTheCommands(t *testing.T) {
	e := aheadCase(t, "checkmain")
	theirs, first, second := strings.Repeat("a", 40), strings.Repeat("1", 40), strings.Repeat("2", 40)
	e.b.WS = mergesAre{e.ws, []Merge{{ID: "r-9", Commit: "9"}, {ID: e.x, Commit: second}, {ID: e.get(e.rv).RevertOf, Commit: first}}}
	for _, id := range []string{e.x, e.get(e.rv).RevertOf} {
		_, err := e.st.Update(id, func(x *store.Request) error { x.Remote = &store.RemoteGate{MainPushed: true}; return nil })
		e.ok(err)
	}
	_, err := e.st.Update(e.rv, func(x *store.Request) error {
		x.Remote.Trouble, x.Remote.Theirs = store.TroubleDiverged, theirs
		return nil
	})
	e.ok(err)
	s := e.service()
	d, err := s.Get(e.ctx, front, e.rv)
	e.ok(err)
	if n := len(d.GitFix); n == 0 || !strings.HasSuffix(d.GitFix[n-1], theirs+" origin "+second+":refs/heads/main") {
		t.Errorf("%q", d.GitFix)
	}
	if d, err = s.Get(e.ctx, agent, e.rv); err != nil || d.GitFix != nil {
		t.Errorf("an agent gets %q, %v", d.GitFix, err)
	}
	// Nothing for one that has ended, nor when Cuttle runs without the git server.
	r := e.get(e.rv)
	r.State = store.Applied
	if got, err := e.b.gitFix(e.ctx, r); got != nil || err != nil {
		t.Errorf("ended: %q, %v", got, err)
	}
	e.b.Remote = nil
	if got, err := e.b.gitFix(e.ctx, e.get(e.rv)); got != nil || err != nil {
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
	e.ok(e.b.markApplying(e.rv, "m"))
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
		"":                     {"not pushed yet", ""},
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
