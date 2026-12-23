package builder

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

const mapFile = system.LabelsFile

func mustMap(t *testing.T, s string) labelMap {
	t.Helper()
	n, err := system.ParseLabels([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return labelMap{needs: n}
}

// TestMayTakeLabels is the label rules as a table: scope × labels × whose request.
// Each group has a control that takes.
func TestMayTakeLabels(t *testing.T) {
	m := mustMap(t, "version: 1\nneeds: {all: [in-plant], first: [strong-model]}\n")
	pool := runnerapi.Caller{Name: "box", Owner: "admin", Auth: runnerapi.AuthAPIKey, Scope: runnerapi.ScopePool}
	with := func(c runnerapi.Caller, ls ...string) runnerapi.Caller { c.Labels = ls; return c }
	first := store.Request{ID: "r-1", By: "bob"}
	answers := store.Request{ID: "r-2", By: "bob", NextRound: store.RoundAnswers, Rounds: []store.Round{{N: 1, Kind: store.RoundFirst}}}
	picked := store.Request{ID: "r-3", By: "bob", PickedBy: "admin"}
	for _, c := range []struct {
		c  runnerapi.Caller
		r  store.Request
		m  labelMap
		ok bool
	}{
		{with(pool, "in-plant", "strong-model"), first, m, true},
		{with(pool, "strong-model", "in-plant", "extra"), first, m, true},
		{with(pool, "in-plant"), first, m, false},
		{with(pool, "strong-model"), first, m, false},
		{pool, first, m, false},
		{pool, first, labelMap{}, true},                            // no map: no needs
		{with(pool, "in-plant"), answers, m, true},                 // first's label isn't an answers round's
		{with(pool, "strong-model"), answers, m, false},            // all's is
		{with(pool, "in-plant"), first, labelMap{bad: "x"}, false}, // a broken map leases nothing
		{pool, answers, labelMap{bad: "x"}, false},
		{with(pool, "in-plant", "strong-model"), picked, m, false}, // the labels don't undo a pickup
	} {
		if err := mayTake(c.c, runnerapi.LeaseVersion, c.r, c.m); (err == nil) != c.ok {
			t.Errorf("labels %v on %s: %v, want ok=%v", c.c.Labels, c.r.ID, err, c.ok)
		}
	}
}

// TestLabelsBindPersonalRunners is the personal-runner case alone: a
// personal runner needs the labels too, for its owner's own request and
// one its owner picked up.
func TestLabelsBindPersonalRunners(t *testing.T) {
	m := mustMap(t, "version: 1\nneeds: {all: [approved-model]}\n")
	for _, auth := range []runnerapi.Auth{runnerapi.AuthSubscription, runnerapi.AuthAPIKey} {
		desk := runnerapi.Caller{Name: "desk", Owner: "admin", Auth: auth, Scope: runnerapi.ScopePersonal}
		for _, r := range []store.Request{{ID: "r-own", By: "admin"}, {ID: "r-picked", By: "bob", PickedBy: "admin"}} {
			if mayTake(desk, runnerapi.LeaseVersion, r, m) == nil {
				t.Errorf("%s: a personal runner without the label took %s", auth, r.ID)
			}
			labelled := desk
			labelled.Labels = []string{"approved-model"}
			if err := mayTake(labelled, runnerapi.LeaseVersion, r, m); err != nil {
				t.Errorf("%s: a labelled personal runner on %s: %v", auth, r.ID, err)
			}
		}
	}
}

// TestLabelsOnlyNarrow: over every scope, mode, request and label set, a
// match with labels is one the owner and scope rules allow without them.
func TestLabelsOnlyNarrow(t *testing.T) {
	maps := []labelMap{{}, {none: true}, {bad: "broken"}, mustMap(t, "version: 1\nneeds: {all: [a]}\n"), mustMap(t, "version: 1\nneeds: {first: [a, b]}\n")}
	reqs := []store.Request{{ID: "own", By: "admin"}, {ID: "bobs", By: "bob"}, {ID: "mine", By: "bob", PickedBy: "admin"},
		{ID: "carols", By: "bob", PickedBy: "carol"}, {ID: "svc", By: ServiceBy("reef"), Service: "reef"},
		{ID: "words", By: "admin", Comments: []store.Comment{{By: "bob"}}}, {ID: "answer", By: "admin", Answers: []store.Answer{{By: "bob"}}}}
	took, refused := 0, 0
	for _, auth := range []runnerapi.Auth{runnerapi.AuthAPIKey, runnerapi.AuthSubscription, "other"} {
		for _, scope := range []runnerapi.Scope{"", runnerapi.ScopePersonal, runnerapi.ScopePool, "team"} {
			for _, owner := range []string{"admin", "", "carol"} {
				for _, ls := range [][]string{nil, {"a"}, {"a", "b"}, {"admin", "personal", "pool", "all"}} {
					for _, r := range reqs {
						for _, m := range maps {
							c := runnerapi.Caller{Name: "x", Owner: owner, Auth: auth, Scope: scope, Labels: ls}
							if mayTake(c, 2, r, m) == nil {
								took++
								if err := mayWork(c, 2, r); err != nil {
									t.Errorf("%+v took %s with map %+v, which the owner rules refuse: %v", c, r.ID, m, err)
								}
							} else {
								refused++
							}
						}
					}
				}
			}
		}
	}
	if took == 0 || refused == 0 {
		t.Errorf("took %d, refused %d: the table proves nothing", took, refused)
	}
}

// A gate or restart round needs what the round it continues or repeats
// needed.
func TestNeedKind(t *testing.T) {
	rounds := func(ks ...store.RoundKind) (out []store.Round) {
		for i, k := range ks {
			out = append(out, store.Round{N: i + 1, Kind: k})
		}
		return out
	}
	F, A, G, C, B, R := store.RoundFirst, store.RoundAnswers, store.RoundGate, store.RoundComment, store.RoundRebase, store.RoundRestart
	for _, c := range []struct {
		next   store.RoundKind
		rounds []store.Round
		want   store.RoundKind
	}{
		{"", nil, F},
		{A, rounds(F), A},
		{C, rounds(F, G), C},
		{B, rounds(F), B},
		{R, rounds(F), F},
		{G, rounds(F), F},
		{R, rounds(F, R), F},
		{R, rounds(F, A, G, R), A},
		{G, rounds(F, C, G), C},
		{R, rounds(F, B), B},
		{R, nil, F},
		{G, rounds(G), F},
	} {
		if got := needKind(store.Request{NextRound: c.next, Rounds: c.rounds}); got != c.want {
			t.Errorf("next %q after %+v: %s, want %s", c.next, c.rounds, got, c.want)
		}
	}
}

// labelEnv is an env whose runner has a token in a registry.
func labelEnv(t *testing.T, script string) (*env, *Service, *fakeTokens) {
	e, s := svcSetup(t, script)
	tok := &fakeTokens{revoked: map[string]bool{}, callers: []runnerapi.Caller{e.run.c}}
	e.b.Tokens = tok
	return e, s, tok
}

func (e *env) setMap(s string) { e.ws.commitOnMain(map[string]string{mapFile: s}) }

// takes reports whether the runner gets a lease, which it then gives back
// unstarted.
func (e *env) takes() bool {
	e.t.Helper()
	l, err := e.run.take(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	if l == nil {
		return false
	}
	if err := e.b.Release(e.ctx, e.run.c, l.Lease, runnerapi.ReleaseBody{Round: l.Round}); err != nil {
		e.t.Fatal(err)
	}
	return true
}

// The whole way: the map on main and the token's labels decide the lease,
// and what the caller brought from its lookup doesn't.
func TestLabelsDecideTheLease(t *testing.T) {
	e, _, tok := labelEnv(t, editLift)
	e.create("x", "lift")
	if !e.takes() {
		t.Fatal("no map: not taken")
	}
	e.setMap("version: 1\nneeds: {all: [in-plant]}\n")
	if e.takes() {
		t.Error("taken without the label")
	}
	e.run.c.Labels = []string{"in-plant"} // the caller's word, not the record's
	if e.takes() {
		t.Error("taken on labels the token record doesn't have")
	}
	tok.callers[0].Labels = []string{"in-plant"}
	e.run.c.Labels = nil
	if !e.takes() {
		t.Error("labelled, and not taken")
	}
	tok.broken, e.run.c.Labels = true, []string{"in-plant"}
	if e.takes() {
		t.Error("taken on a label no readable token file vouches for")
	}
	tok.broken, e.run.c.Labels = false, nil
	for _, bad := range []string{"version: 2\n", "version: 1\nneeds: {logic: [in-plant]}\n", "{{{", "version: 1\nneeds: {all: [in-plant]}\n#" + strings.Repeat("x", system.MaxLabelsFile)} {
		e.setMap(bad)
		if e.takes() {
			t.Errorf("taken under a broken map %.40q", bad)
		}
	}
	e.ws.commitOnMain(map[string]string{mapFile: ""}) // deleted
	tok.callers[0].Labels = nil
	if !e.takes() {
		t.Error("the map deleted, and not taken")
	}
}

// A broken map stops the runners, not a revert: that is the way out.
func TestRevertRunsUnderABrokenMap(t *testing.T) {
	e, _, _ := labelEnv(t, editLift)
	id := e.create("x", "lift")
	e.step()
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(id, store.Applied)
	e.setMap("nope: 1\n")
	rv, err := e.st.CreateNew(store.Request{Title: "Revert", Text: "Revert", By: "admin", State: store.Queued, RevertOf: id})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(rv.ID, store.Review)
}

// The map is main's: one on the request's own branch changes nothing, and
// one that lands on main between the loop's look and the lock does.
func TestWhichMapCounts(t *testing.T) {
	// The round drops the map from its tree, so its branch needs nothing.
	e, _, tok := labelEnv(t, "rm -f "+mapFile+"\n"+editLift)
	e.setMap("version: 1\nneeds: {all: [in-plant]}\n")
	tok.callers[0].Labels = []string{"in-plant"}
	id := e.create("x", "lift")
	e.step()
	r := e.want(id, store.Review)
	if e.ws.file(r.Latest().Commit, mapFile) != "" {
		t.Fatal("the branch still has the map: the test proves nothing")
	}
	e.comment(id, "again")
	tok.callers[0].Labels = nil
	if e.takes() {
		t.Error("the request's own edit to the map counted before its approval")
	}
	tok.callers[0].Labels = []string{"in-plant"}
	if !e.takes() {
		t.Error("labelled, and not taken")
	}

	// A later round goes by main's map now, not the one at the request's
	// base: a need added since holds, and one dropped since doesn't.
	for _, added := range []bool{true, false} {
		e, _, tok := labelEnv(t, editLift)
		need := "version: 1\nneeds: {all: [in-plant]}\n"
		before, after := "", need
		if !added {
			before, after = need, ""
		}
		e.setMap(before)
		tok.callers[0].Labels = []string{"in-plant"}
		id := e.create("x", "lift")
		e.step()
		base := e.want(id, store.Review).Base
		e.setMap(after) // "" deletes it
		e.comment(id, "again")
		if head, _ := e.ws.Head(e.ctx); base == "" || base == head || e.get(id).Base != base {
			t.Fatalf("added %v: main didn't move past the request's base: the test proves nothing", added)
		}
		tok.callers[0].Labels = nil
		w := &waiter{c: e.run.c, body: runnerapi.TakeBody{Process: e.run.process, Runner: e.run.info()}, done: make(chan *runnerapi.Lease, 1)}
		l, err := e.b.startRound(e.ctx, e.get(id), w)
		if err != nil || (l == nil) != added {
			t.Errorf("a need added %v since the base, no label: lease %+v %v", added, l, err)
		}
	}

	// startRound reads the map at the head it starts from.
	e, _, tok = labelEnv(t, editLift)
	id = e.create("x", "lift")
	w := func() *waiter {
		return &waiter{c: e.run.c, body: runnerapi.TakeBody{Process: e.run.process, Runner: e.run.info()}, done: make(chan *runnerapi.Lease, 1)}
	}
	snap := e.get(id)
	e.setMap("version: 1\nneeds: {all: [in-plant]}\n")
	if l, err := e.b.startRound(e.ctx, snap, w()); l != nil || err != nil {
		t.Errorf("a map that landed after the match: %+v %v", l, err)
	}
	if r := e.want(id, store.Queued); r.Lease != nil || len(r.Rounds) != 0 {
		t.Errorf("after the refusal: %+v", r)
	}
	tok.callers[0].Labels = []string{"in-plant"}
	if l, err := e.b.startRound(e.ctx, snap, w()); l == nil || err != nil {
		t.Errorf("labelled: %+v %v", l, err)
	}
}

// A cut first round goes to a runner with first's label again, counted or
// not.
func TestCutRoundKeepsItsNeeds(t *testing.T) {
	for _, counted := range []bool{true, false} {
		e, _, tok := labelEnv(t, editLift)
		e.setMap("version: 1\nneeds: {first: [strong-model]}\n")
		tok.callers[0].Labels = []string{"strong-model"}
		id, l := e.lease()
		if counted {
			e.fetch(l)
		}
		if err := e.b.endLease(id, l.Lease, runnerapi.ReasonLapsed, nil); err != nil {
			t.Fatal(err)
		}
		if r := e.want(id, store.Queued); (r.NextRound == store.RoundRestart) != counted {
			t.Fatalf("counted %v: next round %q", counted, r.NextRound)
		}
		tok.callers[0].Labels = nil
		if e.takes() {
			t.Errorf("counted %v: the cut round went to a runner without the label", counted)
		}
		tok.callers[0].Labels = []string{"strong-model"}
		if !e.takes() {
			t.Errorf("counted %v: labelled, and not taken", counted)
		}
	}
}

// Labels taken away, a map changed or a token revoked during a long poll
// is no match at all: a match refused under the lock would be made again
// at once, for as long as the poll lasts.
func TestNoSpinDuringAPoll(t *testing.T) {
	for name, change := range map[string]func(*env, *fakeTokens){
		"unlabelled": func(e *env, tok *fakeTokens) { tok.callers[0].Labels = nil },
		"new need":   func(e *env, tok *fakeTokens) { e.setMap("version: 1\nneeds: {all: [other]}\n") },
		"broken map": func(e *env, tok *fakeTokens) { e.setMap("x") },
		"revoked":    func(e *env, tok *fakeTokens) { tok.revoked["rt-test"] = true },
		"revoked, with no map": func(e *env, tok *fakeTokens) {
			e.ws.commitOnMain(map[string]string{mapFile: ""})
			tok.revoked["rt-test"] = true
		},
		"nothing": func(*env, *fakeTokens) {},
	} {
		e, _, tok := labelEnv(t, editLift)
		e.setMap("version: 1\nneeds: {all: [in-plant]}\n")
		e.run.c.Labels = []string{"in-plant"}
		tok.callers[0].Labels = []string{"in-plant"}
		id := e.create("x", "lift")
		w := &waiter{c: e.run.c, body: runnerapi.TakeBody{Process: e.run.process, Runner: e.run.info()}, done: make(chan *runnerapi.Lease, 1)}
		e.b.l.mu.Lock()
		e.b.l.waiters = append(e.b.l.waiters, w)
		e.b.l.mu.Unlock()
		change(e, tok)
		did, err := e.b.Step(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if name == "nothing" {
			e.want(id, store.Working)
		} else if e.want(id, store.Queued); did {
			t.Errorf("%s: the step says it did work, so the loop runs again at once", name)
		}
	}
}

// The red flag on a map change says the old and the new needs, whatever
// the change is: above all a deletion, which drops every need.
func TestNeedsFlag(t *testing.T) {
	good, other := "version: 1\nneeds: {all: [in-plant], first: [strong-model]}\n", "version: 1\nneeds: {all: [vendor-ide]}\n"
	for name, c := range map[string]struct {
		main, script string
		old, new     string
	}{
		"added":         {"", "cat > " + mapFile + " <<'X'\n" + other + "X\n", "none (there was no file)", "all: vendor-ide"},
		"changed":       {good, "cat > " + mapFile + " <<'X'\n" + other + "X\n", "all: in-plant; first: strong-model", "all: vendor-ide"},
		"deleted":       {good, "rm " + mapFile + "\n", "all: in-plant; first: strong-model", "none (the file is deleted, so every need is dropped)"},
		"emptied":       {good, "echo 'version: 1' > " + mapFile + "\n", "all: in-plant; first: strong-model", "none"},
		"broken":        {good, "echo 'AGENT-CANARY: 1' > " + mapFile + "\n", "all: in-plant; first: strong-model", "unreadable (the file is broken)"},
		"not the agent": {good, "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, tok := labelEnv(t, c.script+editLift)
			if c.main != "" {
				e.setMap(c.main)
			}
			tok.callers[0].Labels = []string{"in-plant", "strong-model"}
			id := e.create("x", "lift")
			e.step()
			r := e.want(id, store.Review)
			var got []store.Flag
			for _, f := range r.Flags {
				if slices.Contains(f.Paths, mapFile) {
					got = append(got, f)
				}
			}
			if c.new == "" {
				if len(got) != 0 {
					t.Errorf("flagged with no change to the map: %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Kind != store.FlagProtected || got[0].Severity != store.Red {
				t.Fatalf("flags %+v", r.Flags)
			}
			if d := got[0].Detail; !strings.HasSuffix(d, "Old needs: "+c.old+". New needs: "+c.new) || strings.Contains(d, "CANARY") {
				t.Errorf("detail %q", d)
			}
		})
	}
}

// A clean rebase keeps the flag and its words; if main's needs changed
// meanwhile, the change isn't the one the reviewer saw.
func TestNeedsFlagAfterARebase(t *testing.T) {
	flag := func(r store.Request) string {
		for _, f := range r.Flags {
			if slices.Contains(f.Paths, mapFile) {
				return f.Detail
			}
		}
		return ""
	}
	e, _, _ := labelEnv(t, "printf 'version: 1\\nneeds: {all: [a]}\\n' > "+mapFile+"\n"+editLift)
	id := e.create("x", "lift")
	e.step()
	before := flag(e.want(id, store.Review))
	e.ws.commitOnMain(map[string]string{"units/overview/hmi/src/page.svelte": "<div>new</div>\n"})
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step()
	if r := e.want(id, store.Applied); before == "" || flag(r) != before {
		t.Errorf("after the rebase %q, before %q", flag(r), before)
	}

	x := store.Request{Flags: []store.Flag{{Kind: store.FlagProtected, Severity: store.Red, Detail: "Old needs: none. New needs: all: a", Paths: []string{mapFile}}}}
	round := store.Round{Kind: store.RoundRebase}
	same := x.Flags[0]
	if fl := rebaseFlags(x, []string{mapFile}, nil, nil, &same, nil, round, []string{mapFile}); flagged(fl, store.FlagRebaseMoved) {
		t.Errorf("the same needs read as moved: %+v", fl)
	}
	moved := same
	moved.Detail = "Old needs: all: b. New needs: all: a, b"
	if fl := rebaseFlags(x, []string{mapFile}, nil, nil, &moved, nil, round, []string{mapFile}); !flagged(fl, store.FlagRebaseMoved) {
		t.Errorf("other needs than the reviewer saw, not moved: %+v", fl)
	}
}

// A change to a manifest's protected keys in the same request keeps its
// own flag beside the map's, through a clean rebase too.
func TestNeedsFlagBesideAnotherProtected(t *testing.T) {
	e, _, _ := labelEnv(t, "printf 'version: 1\\nneeds: {all: [a]}\\n' > "+mapFile+"\n"+editLift)
	e.ws.keys = []KeyChange{{Path: "units/lift/nautilus.yaml", Why: "changed: tls"}}
	id := e.create("x", "lift")
	e.step()
	check := func(r store.Request) {
		t.Helper()
		var details []string
		for _, f := range r.Flags {
			if f.Kind == store.FlagProtected {
				details = append(details, f.Detail)
			}
		}
		if len(details) != 2 || !strings.Contains(details[0], "changed: tls") || !strings.Contains(details[1], "New needs: all: a") {
			t.Errorf("%s: protected flags %q", r.State, details)
		}
	}
	check(e.want(id, store.Review))
	e.ws.commitOnMain(map[string]string{"units/overview/hmi/src/page.svelte": "<div>new</div>\n"})
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step()
	check(e.want(id, store.Applied))
}

// TestWaiting: each why, shown and not shown, with the text.
func TestWaiting(t *testing.T) {
	key, sub := runnerapi.AuthAPIKey, runnerapi.AuthSubscription
	pool, personal := runnerapi.ScopePool, runnerapi.ScopePersonal
	box := runnerapi.Caller{TokenID: "rt-box", Name: "box", Owner: "admin", Auth: key, Scope: pool}
	desk := runnerapi.Caller{TokenID: "rt-desk", Name: "desk", Owner: "bob", Auth: sub, Scope: personal}
	box2 := runnerapi.Caller{TokenID: "rt-box2", Name: "box2", Owner: "admin", Auth: key, Scope: pool}
	bobsBox := runnerapi.Caller{TokenID: "rt-bb", Name: "bobs-box", Owner: "bob", Auth: key, Scope: pool}
	with := func(c runnerapi.Caller, ls ...string) runnerapi.Caller { c.Labels = ls; return c }
	on := func(blocked string, leases int, ids ...string) map[string]runnerState {
		out := map[string]runnerState{}
		for _, id := range ids {
			out[id] = runnerState{blocked: blocked, leases: leases, polled: time.Now()}
		}
		return out
	}
	q := store.Request{ID: "r-1", By: "admin", State: store.Queued}
	picked := store.Request{ID: "r-2", By: "admin", PickedBy: "bob", State: store.Queued}
	mine := store.Request{ID: "r-3", By: "bob", Personal: true, State: store.Queued}
	commented := store.Request{ID: "r-4", By: "admin", State: store.Queued, Comments: []store.Comment{{By: "admin"}, {By: "bob"}}}
	answered := store.Request{ID: "r-5", By: "admin", State: store.Queued, Answers: []store.Answer{{By: "admin"}, {By: "carol"}}}
	unnamed := store.Request{ID: "r-6", By: "admin", State: store.Queued, Answers: []store.Answer{{}}}
	m := mustMap(t, "version: 1\nneeds: {all: [a, b]}\n")
	with1 := mustMap(t, "version: 1\nneeds: {all: [a]}\n")
	e := setup(t, editLift)
	for _, c := range []struct {
		name    string
		m       labelMap
		tokens  []runnerapi.Caller
		runners map[string]runnerState
		r       store.Request
		viewer  string
		why     string
		text    string
		missing string
	}{
		{"a runner is connected", labelMap{}, []runnerapi.Caller{box}, on("", 2, "rt-box"), q, "admin", "", "", ""},
		{"one that has the labels", m, []runnerapi.Caller{box, with(box, "a", "b")}, on("", 2, "rt-box"), q, "admin", "", "", ""},
		{"a broken map", labelMap{bad: "version must be 1, got 2"}, []runnerapi.Caller{box}, on("", 2, "rt-box"), q, "admin",
			api.WaitLabelsFile, "runner-labels.yaml on main is broken: version must be 1, got 2", ""},
		{"one label missing", m, []runnerapi.Caller{with(box, "a")}, on("", 2, "rt-box"), q, "admin",
			api.WaitLabels, "no runner that may take it has the label b", "b"},
		{"both missing", m, []runnerapi.Caller{box}, on("", 2, "rt-box"), q, "admin",
			api.WaitLabels, "no runner that may take it has any of the labels a, b", "a,b"},
		{"each on another runner", m, []runnerapi.Caller{with(box, "a"), with(box, "b")}, nil, q, "admin",
			api.WaitLabels, "no runner that may take it has all of the labels a, b", ""},
		// The labelled runner is off, and one that is on lacks the label:
		// its person must see why it sits idle.
		{"a pool runner on without it, the labelled one off", with1, []runnerapi.Caller{with(box, "a"), box2}, on("", 2, "rt-box2"), q, "admin",
			api.WaitLabels, "waiting for a runner with the label a (box2 lacks a)", "a"},
		{"your own on without it, the labelled one off", with1, []runnerapi.Caller{with(box, "a"), deskOf("admin")}, on("", 2, "rt-admin"), q, "admin",
			api.WaitLabels, "waiting for a runner with the label a (admin-desk lacks a)", "a"},
		{"two on, each with one", m, []runnerapi.Caller{with(box, "a", "b"), with(box2, "a"), with(deskOf("admin"), "b")}, on("", 2, "rt-box2", "rt-admin"), q, "admin",
			api.WaitLabels, "waiting for a runner with the labels a, b (box2 lacks b; admin-desk lacks a)", ""},
		{"another's runner on without it", with1, []runnerapi.Caller{with(box, "a"), desk}, on("", 2, "rt-desk"), q, "admin", api.WaitRunner, "waiting for a runner", ""},
		{"the labelled one off, and no other on", with1, []runnerapi.Caller{with(box, "a"), box2}, nil, q, "admin", api.WaitRunner, "waiting for a runner", ""},
		{"one on without it, the labelled one on too", with1, []runnerapi.Caller{box2, with(box, "a")}, on("", 2, "rt-box", "rt-box2"), q, "admin", "", "", ""},
		{"personal, one desk on without it, the other off", with1, []runnerapi.Caller{with(desk, "a"), deskOf("bob")}, on("", 2, "rt-bob"), mine, "bob",
			api.WaitLabels, "waiting for a runner with the label a (bob-desk lacks a)", "a"},
		{"only on a runner that may not take it", with1, []runnerapi.Caller{box, with(desk, "a")}, on("", 2, "rt-box", "rt-desk"), q, "admin",
			api.WaitLabels, "no runner that may take it has the label a", "a"},
		{"picked up, to its picker", labelMap{}, []runnerapi.Caller{box, desk}, on("", 2, "rt-box"), picked, "bob",
			api.WaitYourRunner, "waiting for your runner", ""},
		{"picked up, to others", labelMap{}, []runnerapi.Caller{box, desk}, on("", 2, "rt-box"), picked, "admin",
			api.WaitYourRunner, "waiting for bob's runner", ""},
		{"picked up, the picker has no runner", labelMap{}, []runnerapi.Caller{box}, on("", 2, "rt-box"), picked, "bob",
			api.WaitYourRunner, "waiting for your runner: you have none", ""},
		{"picked up, the picker has no runner, to others", labelMap{}, []runnerapi.Caller{box, deskOf("admin")}, on("", 2, "rt-box"), picked, "admin",
			api.WaitYourRunner, "waiting for bob's runner: bob has none", ""},
		// Another's words keep its requester's own runner off for good,
		// connected or not: the card says whose.
		{"another's comment, to its requester", labelMap{}, []runnerapi.Caller{deskOf("admin")}, on("", 2, "rt-admin"), commented, "admin",
			api.WaitRunner, "waiting for a pool runner: bob commented on it, so your own runner can't work it", ""},
		{"another's comment, to who wrote it", labelMap{}, []runnerapi.Caller{box, deskOf("admin")}, nil, commented, "bob",
			api.WaitRunner, "waiting for a pool runner: you commented on it, so admin's own runner can't work it", ""},
		{"another's answer", labelMap{}, []runnerapi.Caller{deskOf("admin")}, on("", 2, "rt-admin"), answered, "admin",
			api.WaitRunner, "waiting for a pool runner: carol answered its questions, so your own runner can't work it", ""},
		{"an answer with no name on it", labelMap{}, []runnerapi.Caller{deskOf("admin")}, on("", 2, "rt-admin"), unnamed, "admin",
			api.WaitRunner, "waiting for a pool runner: someone answered its questions, so your own runner can't work it", ""},
		{"another's comment, and its requester has no runner", labelMap{}, []runnerapi.Caller{box, desk}, nil, commented, "admin",
			api.WaitRunner, "waiting for a runner", ""},
		{"another's comment, and a pool runner on", labelMap{}, []runnerapi.Caller{box, deskOf("admin")}, on("", 2, "rt-box"), commented, "admin", "", "", ""},
		{"picked up, and connected", labelMap{}, []runnerapi.Caller{desk}, on("", 2, "rt-desk"), picked, "bob", "", "", ""},
		{"picked up, its runner too old for it", labelMap{}, []runnerapi.Caller{desk}, on("", 0, "rt-desk"), picked, "bob",
			api.WaitBlocked, "waiting for a runner (desk: update it: it can't work a picked-up request)", ""},
		{"personal, to its requester", labelMap{}, []runnerapi.Caller{box, desk}, on("", 2, "rt-box"), mine, "bob",
			api.WaitYourRunner, "waiting for your runner", ""},
		{"personal, to others", labelMap{}, []runnerapi.Caller{box, desk}, on("", 2, "rt-box"), mine, "admin",
			api.WaitYourRunner, "waiting for bob's runner", ""},
		{"personal, and no runner", labelMap{}, []runnerapi.Caller{box}, on("", 2, "rt-box"), mine, "bob",
			api.WaitYourRunner, "waiting for your runner: you have none", ""},
		{"personal, and no runner, to others", labelMap{}, []runnerapi.Caller{box}, on("", 2, "rt-box"), mine, "admin",
			api.WaitYourRunner, "waiting for bob's runner: bob has none", ""},
		{"personal, and a pool runner is all its requester added", labelMap{}, []runnerapi.Caller{bobsBox}, on("", 2, "rt-bb"), mine, "bob",
			api.WaitYourRunner, "waiting for your runner: you have none", ""},
		{"personal, and only another's personal runner", labelMap{}, []runnerapi.Caller{deskOf("carol")}, on("", 2, "rt-carol"), mine, "bob",
			api.WaitYourRunner, "waiting for your runner: you have none", ""},
		{"personal, and connected", labelMap{}, []runnerapi.Caller{desk}, on("", 0, "rt-desk"), mine, "bob", "", "", ""},
		{"personal, its runner lacks a label", with1, []runnerapi.Caller{with(box, "a"), desk}, on("", 2, "rt-box", "rt-desk"), mine, "bob",
			api.WaitLabels, "no runner that may take it has the label a", "a"},
		{"blocked", labelMap{}, []runnerapi.Caller{box}, on("its day's budget is used up", 2, "rt-box"), q, "admin",
			api.WaitBlocked, "waiting for a runner (box: its day's budget is used up)", ""},
		{"none connected", labelMap{}, []runnerapi.Caller{box}, nil, q, "admin", api.WaitRunner, "waiting for a runner", ""},
		{"no tokens", m, nil, nil, q, "admin", api.WaitRunner, "waiting for a runner", ""},
		{"another's personal runner only", labelMap{}, []runnerapi.Caller{desk}, on("", 2, "rt-desk"), q, "admin", api.WaitRunner, "waiting for a runner", ""},
	} {
		w := e.b.waiting(waitView{ok: true, m: c.m, tokens: c.tokens, runners: c.runners}, c.r, c.viewer)
		if c.why == "" {
			if w != nil {
				t.Errorf("%s: waiting %+v, want none", c.name, w)
			}
			continue
		}
		owner := c.r.PickedBy
		if c.r.Personal {
			owner = c.r.By
		}
		if w == nil || w.Why != c.why || w.Text != c.text || strings.Join(w.Missing, ",") != c.missing || w.Owner != owner {
			t.Errorf("%s: %+v, want %s %q", c.name, w, c.why, c.text)
		}
	}
	// The labelled one is on but blocked: both reasons.
	v := waitView{ok: true, m: with1, tokens: []runnerapi.Caller{with(box, "a"), box2}, runners: on("", 2, "rt-box2")}
	v.runners["rt-box"] = runnerState{blocked: "its day is used up", polled: time.Now()}
	if w := e.b.waiting(v, q, "admin"); w == nil || w.Why != api.WaitBlocked || w.Text != "waiting for a runner (box: its day is used up; box2 lacks a)" || w.Missing != nil {
		t.Errorf("blocked, and one without the label: %+v", w)
	}
	// Heard from by heartbeat only since serve started: not "update it".
	v = waitView{ok: true, tokens: []runnerapi.Caller{desk}, runners: map[string]runnerState{"rt-desk": {}}}
	if w := e.b.waiting(v, picked, "bob"); w != nil {
		t.Errorf("no take yet: %+v", w)
	}
	// A token file that can't be read says nothing about who has a runner.
	if w := e.b.waiting(waitView{ok: true, broken: true}, mine, "bob"); w == nil || w.Text != "waiting for your runner" {
		t.Errorf("a broken token file: %+v", w)
	}
	// Not for a request that isn't queued, or that no runner runs.
	none := waitView{ok: true}
	for _, r := range []store.Request{{By: "admin", State: store.Working}, {By: "admin", State: store.Review}, {By: "admin", State: store.Queued, RevertOf: "r-0"}} {
		if w := e.b.waiting(none, r, "admin"); w != nil {
			t.Errorf("%s revert of %q: %+v", r.State, r.RevertOf, w)
		}
	}
}

// The card and the list say it, from the real registry seam, the map on
// main and the runner's last take; the minute runs out on a silent one.
func TestWaitingOnTheCard(t *testing.T) {
	e, s, tok := labelEnv(t, editLift)
	ck := e.clock()
	id := e.create("x", "lift")
	me := asUser("admin")
	why := func() string {
		t.Helper()
		d, err := s.Get(e.ctx, me, id)
		if err != nil {
			t.Fatal(err)
		}
		noNull(t, d)
		l, err := s.List(e.ctx, me, api.ListQuery{})
		if err != nil || len(l.Requests) != 1 {
			t.Fatalf("list: %+v %v", l, err)
		}
		got := ""
		if d.Waiting != nil {
			got = d.Waiting.Why
		}
		if l.Requests[0].Waiting != got {
			t.Errorf("the list says %q, the card %q", l.Requests[0].Waiting, got)
		}
		return got
	}
	if got := why(); got != api.WaitRunner {
		t.Errorf("no runner yet: %q", got)
	}
	if !e.takes() {
		t.Fatal("not taken")
	}
	if got := why(); got != "" {
		t.Errorf("a runner polled just now: %q", got)
	}
	ck.add(e.b.Times.TTL - time.Second)
	if got := why(); got != "" {
		t.Errorf("a runner polled within the minute: %q", got)
	}
	ck.add(time.Second)
	if got := why(); got != api.WaitRunner {
		t.Errorf("a runner silent for a minute: %q", got)
	}
	e.setMap("version: 1\nneeds: {all: [in-plant]}\n")
	if got := why(); got != api.WaitLabels {
		t.Errorf("a label missing: %q", got)
	}
	tok.callers[0].Labels = []string{"in-plant"}
	if !e.takes() || why() != "" {
		t.Errorf("labelled and polling: %q", why())
	}
	e.setMap("{{{")
	if got := why(); got != api.WaitLabelsFile {
		t.Errorf("a broken map: %q", got)
	}
	// A spent day keeps polling, and takes nothing.
	e.ws.commitOnMain(map[string]string{mapFile: ""})
	zero, info := 0, e.run.info()
	info.Budget = &runnerapi.Budget{Exhausted: true, ResetsAt: "2026-12-16T00:00:00Z"}
	if _, err := e.b.Take(e.ctx, e.run.c, runnerapi.TakeBody{WaitS: &zero, Process: e.run.process, Runner: info}); err != nil {
		t.Fatal(err)
	}
	if got := why(); got != api.WaitBlocked {
		t.Errorf("a spent day: %q", got)
	}
	// A unit page's list carries the code, never the text.
	if l, err := s.List(e.ctx, api.Caller{User: "admin", From: authz.Unit, Unit: "lift"}, api.ListQuery{}); err != nil || l.Requests[0].Waiting != api.WaitBlocked {
		t.Errorf("a unit page: %+v %v", l, err)
	}
}

// A git failure is an error, not a map: nothing is leased on a guess, and
// nothing is called broken.
func TestLabelsGitFailure(t *testing.T) {
	e, _, _ := labelEnv(t, editLift)
	if _, err := e.b.labelsOn(e.ctx, "nope"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing commit: %v", err)
	}
	if m, err := e.b.labelsAtHead(e.ctx); err != nil || m.bad != "" || !m.none {
		t.Errorf("after it: %+v %v", m, err)
	}
}

// An approval and a revert wait for one thing at a time, and the card says which.
func TestWaitingTurn(t *testing.T) {
	round := func(kind store.RoundKind, gated bool) []store.Round {
		r := store.Round{N: 1, Kind: kind}
		if gated {
			r.Gate = []store.GateStep{{OK: true}}
		}
		return []store.Round{r}
	}
	gating := store.Request{ID: "g", State: store.Gating}
	working := store.Request{ID: "w", State: store.Working, Lease: &store.Lease{}, Rounds: round(store.RoundFirst, false)}
	again := store.Request{ID: "a", State: store.Approved, Rounds: round(store.RoundRebase, false)}
	approved := store.Request{ID: "me", State: store.Approved, Rounds: round(store.RoundFirst, true)}
	revert := store.Request{ID: "me", State: store.Queued, RevertOf: "x"}
	remote := approved
	remote.Remote = &store.RemoteGate{}
	for _, c := range []struct {
		what   string
		r      store.Request
		others []store.Request
		why    string
		text   string
	}{
		{"an approval, checks", approved, []store.Request{working, gating}, api.WaitChecks, "the checks of g to end"},
		{"an approval, another's checks", approved, []store.Request{again}, api.WaitChecks, "the checks of a to end"},
		{"an approval, a round", approved, []store.Request{working}, api.WaitRound, "works on w"},
		{"an approval, nothing", approved, nil, "", ""},
		{"an approval, its own checks", again, []store.Request{gating}, api.WaitChecks, "main moved"},
		{"an approval, checked again already", store.Request{ID: "me", State: store.Approved, Rounds: round(store.RoundRebase, true)}, nil, "", ""},
		{"a revert", revert, []store.Request{gating}, api.WaitChecks, "the checks of g to end"},
		{"on its way through a remote", remote, []store.Request{gating}, "", ""},
		{"a request for an agent", store.Request{ID: "me", State: store.Queued}, []store.Request{gating}, "", ""},
		{"in review", store.Request{ID: "me", State: store.Review}, []store.Request{gating}, "", ""},
	} {
		w := waitingTurn(append(c.others, c.r), c.r)
		if w == nil {
			w = &api.Waiting{}
		}
		if w.Why != c.why || !strings.Contains(w.Text, c.text) {
			t.Errorf("%s: %+v", c.what, w)
		}
	}
}
