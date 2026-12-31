package builder

import (
	"slices"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

// A personal request: which runner gets a request back,
// and "only my runner".

var (
	poolA  = runnerapi.Caller{TokenID: "rt-a", Name: "a", Owner: "admin", Auth: runnerapi.AuthAPIKey, Scope: runnerapi.ScopePool}
	poolB  = runnerapi.Caller{TokenID: "rt-b", Name: "b", Owner: "admin", Auth: runnerapi.AuthAPIKey, Scope: runnerapi.ScopePool}
	deskOf = func(who string) runnerapi.Caller {
		return runnerapi.Caller{TokenID: "rt-" + who, Name: who + "-desk", Owner: who, Auth: runnerapi.AuthAPIKey, Scope: runnerapi.ScopePersonal}
	}
)

// TestMatch: by request in queue order, then the runner it came from, its
// owner's, the longest waiting.
func TestMatch(t *testing.T) {
	admin, bob := deskOf("admin"), deskOf("bob")
	lab := func(c runnerapi.Caller, ls ...string) runnerapi.Caller { c.Labels = ls; return c }
	ended := time.Now()
	after := func(token, failed string) store.Request {
		return store.Request{ID: "r-after", By: "admin", NextRound: store.RoundAnswers,
			Rounds: []store.Round{{N: 1, Kind: store.RoundFirst, EndedAt: &ended, UploadToken: token, RunnerFailed: failed}}}
	}
	two := after("rt-b", "")
	two.Rounds = append(two.Rounds, store.Round{N: 2, Kind: store.RoundAnswers, EndedAt: &ended, UploadToken: "rt-a"})
	cut := after("rt-b", "")
	cut.Rounds = append(cut.Rounds, store.Round{N: 2, Kind: store.RoundAnswers, Cut: store.CutReleased})
	commented := after("rt-admin", "")
	commented.Comments = []store.Comment{{By: "bob"}}
	fresh := store.Request{ID: "r-new", By: "admin"}
	bobs := store.Request{ID: "r-bob", By: "bob"}
	mine := store.Request{ID: "r-mine", By: "bob", Personal: true}
	m := mustMap(t, "version: 1\nneeds: {all: [x]}\n")
	type qs = []store.Request
	type ps = []runnerapi.Caller
	for name, c := range map[string]struct {
		q     qs
		polls ps // longest waiting first
		m     labelMap
		want  string // "<request> <token>", "" for no match
	}{
		"the longest waiting":                   {qs{fresh}, ps{poolA, poolB}, labelMap{}, "r-new rt-a"},
		"the runner it came from":               {qs{after("rt-b", "")}, ps{poolA, poolB}, labelMap{}, "r-after rt-b"},
		"... before its owner's":                {qs{after("rt-b", "")}, ps{admin, poolB}, labelMap{}, "r-after rt-b"},
		"... busy: its owner's":                 {qs{after("rt-b", "")}, ps{poolA, admin}, labelMap{}, "r-after rt-admin"},
		"... busy: any other":                   {qs{after("rt-b", "")}, ps{poolA}, labelMap{}, "r-after rt-a"},
		"... the latest round's, not round 1's": {qs{two}, ps{poolB, poolA}, labelMap{}, "r-after rt-a"},
		"... not one that failed it":            {qs{after("rt-b", "agent failed")}, ps{poolA, poolB}, labelMap{}, "r-after rt-a"},
		"... not once a round was cut":          {qs{cut}, ps{poolA, poolB}, labelMap{}, "r-after rt-a"},
		"... not one that may not take it":      {qs{commented}, ps{admin, poolA}, labelMap{}, "r-after rt-a"},
		"... nor one without the label":         {qs{after("rt-b", "")}, ps{lab(poolA, "x"), poolB}, m, "r-after rt-a"},
		"its owner's before a pool's":           {qs{fresh}, ps{poolA, admin}, labelMap{}, "r-new rt-admin"},
		"another's is no use":                   {qs{fresh}, ps{bob, poolA}, labelMap{}, "r-new rt-a"},
		"the queue's order beats a preference":  {qs{fresh, after("rt-b", "")}, ps{poolB}, labelMap{}, "r-new rt-b"},
		"... and the longest waiting's pick":    {qs{bobs, fresh}, ps{admin, poolA}, labelMap{}, "r-bob rt-a"},
		"one no one may take holds up no other": {qs{mine, fresh}, ps{poolA}, labelMap{}, "r-new rt-a"},
		"personal, its owner's is here":         {qs{mine, fresh}, ps{poolA, bob}, labelMap{}, "r-mine rt-bob"},
		"nothing anyone may take":               {qs{mine, fresh}, ps{deskOf("carol")}, labelMap{}, ""},
	} {
		var polls []poll
		for _, x := range c.polls {
			polls = append(polls, poll{&waiter{c: x}, x})
		}
		r, w := match(c.q, polls, c.m)
		got := ""
		if w != nil {
			got = r.ID + " " + w.c.TokenID
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// polls puts runners in the queue for a round, longest waiting first, runs
// one step of the loop, and says which of them got the lease.
func (e *env) polls(cs ...runnerapi.Caller) string {
	e.t.Helper()
	var ws []*waiter
	for _, c := range cs {
		ws = append(ws, &waiter{c: c, body: runnerapi.TakeBody{Process: e.run.process, Runner: e.run.info(), Leases: runnerapi.LeaseVersion},
			done: make(chan *runnerapi.Lease, 1)})
	}
	e.b.l.mu.Lock()
	e.b.l.waiters = slices.Clone(ws)
	e.b.l.mu.Unlock()
	if _, err := e.b.Step(e.ctx); err != nil {
		e.t.Fatal(err)
	}
	e.b.l.mu.Lock()
	e.b.l.waiters = nil
	e.b.l.mu.Unlock()
	got := ""
	for i, w := range ws {
		select {
		case l := <-w.done:
			got += cs[i].TokenID
			if err := e.b.Release(e.ctx, cs[i], l.Lease, runnerapi.ReleaseBody{Round: l.Round}); err != nil {
				e.t.Fatal(err)
			}
		default:
		}
	}
	return got
}

// The whole way: the runner that asked the question gets the answer, if
// it polls, whoever waited longer; labels are read from the token's record.
func TestTheAnswerGoesBackToItsRunner(t *testing.T) {
	e, s, tok := labelEnv(t, "printf -- '- Latch it?\\n' > QUESTIONS.md\necho '## Summary'; echo Asked.\n")
	tok.callers = []runnerapi.Caller{poolA, poolB}
	id := e.create("x", "lift")
	e.run.c = poolB
	e.step()
	if r := e.want(id, store.Questions); r.Latest().UploadToken != "rt-b" {
		t.Fatalf("round 1: %+v", r.Latest())
	}
	if _, err := s.Answer(e.ctx, asUser("admin"), id, api.AnswerBody{Answers: []api.QA{{Q: "Latch it?", A: "yes"}}}); err != nil {
		t.Fatal(err)
	}
	if r := e.get(id); len(r.Answers) != 1 || !r.Answers[0].Contained {
		t.Errorf("the answer doesn't say how its question is written: %+v", r.Answers)
	}
	if got := e.polls(poolA, poolB); got != "rt-b" {
		t.Errorf("the answer went to %q", got)
	}
	if got := e.polls(poolA); got != "rt-a" {
		t.Errorf("its runner isn't polling, and it went to %q", got)
	}
	tok.revoked["rt-b"] = true
	if got := e.polls(poolA, poolB); got != "rt-a" {
		t.Errorf("its runner is revoked, and it went to %q", got)
	}
}

// TestPersonal: "only my runner", from filing to sharing.
func TestPersonal(t *testing.T) {
	e, s, tok := labelEnv(t, `if echo "$BRIEF" | grep -q "A: latch it"; then
`+editLift+`else
printf -- '- Latch the trip?\n' > QUESTIONS.md
echo "## Summary"; echo "Asked."
fi
`)
	admin, bob := asUser("admin"), asUser("bob")
	desk := deskOf("bob")
	tok.callers = []runnerapi.Caller{poolA, desk, deskOf("admin")}
	file := func(c api.Caller, personal bool) string {
		t.Helper()
		res, err := s.Create(e.ctx, c, api.CreateInput{Text: "trip it", Personal: personal})
		if err != nil {
			t.Fatal(err)
		}
		return res.ID
	}

	// Only a person files one, and only they have a runner to keep it for.
	if _, err := s.Create(e.ctx, api.Caller{From: authz.Service, Service: "reef"}, api.CreateInput{Text: "x", Personal: true,
		Refs: []store.Ref{{Kind: "reef-gap", ID: "g-1"}}}); code(err) != api.CodeValidation {
		t.Errorf("a service's personal request: %v", err)
	}
	if _, err := s.Create(e.ctx, api.Caller{From: authz.Front}, api.CreateInput{Text: "x", Personal: true}); code(err) != api.CodeUnauthenticated {
		t.Errorf("no one's personal request: %v", err)
	}
	if all, _ := e.st.List(); len(all) != 0 {
		t.Fatalf("filed: %+v", all)
	}

	// A unit page's counts too. It isn't personal unless asked.
	unit := file(api.Caller{User: "bob", From: authz.Unit, Unit: "lift"}, true)
	if !e.get(unit).Personal {
		t.Error("filed from a unit page: not personal")
	}
	plain := file(bob, false)
	if e.get(plain).Personal {
		t.Error("personal by default")
	}
	for _, id := range []string{unit, plain} {
		if _, err := s.Reject(e.ctx, bob, id, api.RejectBody{}); err != nil {
			t.Fatal(err)
		}
	}
	for e.step() { // their records
	}

	id := file(bob, true)
	d, err := s.Get(e.ctx, admin, id)
	if err != nil || !d.Personal || d.Waiting == nil || d.Waiting.Text != "waiting for bob's runner" || d.Waiting.Owner != "bob" {
		t.Fatalf("the card: %+v waiting %+v %v", d.Request, d.Waiting, err)
	}
	if _, err := s.Pickup(e.ctx, admin, id, api.PickupBody{Text: "mine"}); code(err) != api.CodeWrongState || e.get(id).PickedBy != "" {
		t.Errorf("picked up: %v", err)
	}
	if got := e.polls(poolA, deskOf("admin")); got != "" {
		t.Fatalf("%s took bob's personal request", got)
	}
	if got := e.polls(poolA, desk); got != "rt-bob" {
		t.Fatalf("bob's runner polls, and %q got it", got)
	}

	// Its questions are bob's to answer, its comments bob's to make.
	e.run.c = desk
	e.step()
	e.want(id, store.Questions)
	qa := api.AnswerBody{Answers: []api.QA{{Q: "Latch the trip?", A: "latch it"}}}
	if _, err := s.Answer(e.ctx, admin, id, qa); code(err) != api.CodeForbidden {
		t.Errorf("admin answers bob's: %v", err)
	}
	if _, err := s.Answer(e.ctx, bob, id, qa); err != nil {
		t.Fatal(err)
	}
	if got := e.polls(poolA); got != "" {
		t.Errorf("answered, and %s took it", got)
	}
	e.step()
	e.want(id, store.Review)
	if _, err := s.Comment(e.ctx, admin, id, api.CommentBody{Text: "ADMIN"}); code(err) != api.CodeForbidden {
		t.Errorf("admin comments on bob's: %v", err)
	}
	if r := e.want(id, store.Review); len(r.Comments) != 0 || len(r.Answers) != 1 {
		t.Errorf("changed: %+v %+v", r.Comments, r.Answers)
	}

	// Only bob shares it, from the front, and once.
	for name, c := range map[string]struct {
		c    api.Caller
		id   string
		code string
	}{
		"admin":                       {admin, id, api.CodeForbidden},
		"no one":                      {api.Caller{From: authz.Front}, id, api.CodeUnauthenticated},
		"a unit page":                 {api.Caller{User: "bob", From: authz.Unit, Unit: "lift"}, id, api.CodeForbidden},
		"a service":                   {api.Caller{From: authz.Service, Service: "reef"}, id, api.CodeForbidden},
		"no request":                  {bob, "r-20990101-0001", api.CodeNotFound},
		"a bad id":                    {bob, "../x", api.CodeNotFound},
		"one that was never personal": {bob, plain, api.CodeWrongState},
		"one that has ended":          {bob, unit, api.CodeWrongState},
	} {
		if _, err := s.Share(e.ctx, c.c, c.id); code(err) != c.code {
			t.Errorf("share by %s: %v, want %s", name, err, c.code)
		}
	}
	if !e.get(id).Personal || !e.get(unit).Personal {
		t.Fatal("a refused share cleared it")
	}
	d, err = s.Share(e.ctx, bob, id)
	if err != nil || d.Personal || d.State != store.Review {
		t.Fatalf("share: %+v %v", d.Request, err)
	}
	if _, err := s.Share(e.ctx, bob, id); code(err) != api.CodeWrongState {
		t.Errorf("shared twice: %v", err)
	}

	// Now anyone comments, and a pool runner works it.
	if _, err := s.Comment(e.ctx, admin, id, api.CommentBody{Text: "also log it"}); err != nil {
		t.Fatal(err)
	}
	if got := e.polls(desk, poolA); got != "rt-a" { // bob's runner carries no words of admin's
		t.Errorf("shared and commented on, and %q got it", got)
	}
}

// Shared before any round, it is any request: a pool runner takes it, or
// someone picks it up.
func TestShareWhileQueued(t *testing.T) {
	e, s, tok := labelEnv(t, editLift)
	tok.callers = []runnerapi.Caller{poolA}
	res, err := s.Create(e.ctx, asUser("bob"), api.CreateInput{Text: "x", Personal: true})
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.Get(e.ctx, asUser("bob"), res.ID)
	if err != nil || d.Waiting == nil || d.Waiting.Text != "waiting for your runner: you have none" {
		t.Errorf("waiting %+v %v", d.Waiting, err)
	}
	tok.broken = true // who has a runner is unknown
	if d, err := s.Get(e.ctx, asUser("bob"), res.ID); err != nil || d.Waiting == nil || d.Waiting.Text != "waiting for your runner" {
		t.Errorf("a broken token file: waiting %+v %v", d.Waiting, err)
	}
	tok.broken = false
	if got := e.polls(poolA); got != "" {
		t.Fatalf("%s took it", got)
	}
	if _, err := s.Share(e.ctx, asUser("bob"), res.ID); err != nil {
		t.Fatal(err)
	}
	if got := e.polls(poolA); got != "rt-a" {
		t.Errorf("shared, and %q got it", got)
	}
	if _, err := s.Pickup(e.ctx, asUser("admin"), res.ID, api.PickupBody{Text: "mine"}); err != nil {
		t.Errorf("shared, and not picked up: %v", err)
	}
}

// A personal request that gains a need, or is read by a stale snapshot, is
// refused under the lock too.
func TestPersonalUnderTheLock(t *testing.T) {
	e, s, tok := labelEnv(t, editLift)
	tok.callers = []runnerapi.Caller{poolA, deskOf("bob")}
	res, err := s.Create(e.ctx, asUser("bob"), api.CreateInput{Text: "x", Personal: true})
	if err != nil {
		t.Fatal(err)
	}
	stale := e.get(res.ID)
	stale.Personal = false
	w := func(c runnerapi.Caller) *waiter {
		return &waiter{c: c, body: runnerapi.TakeBody{Process: e.run.process, Runner: e.run.info()}, done: make(chan *runnerapi.Lease, 1)}
	}
	if l, err := e.b.startRound(e.ctx, stale, w(poolA)); l != nil || err != nil {
		t.Errorf("a pool runner: %+v %v", l, err)
	}
	if l, err := e.b.startRound(e.ctx, stale, w(deskOf("bob"))); l == nil || err != nil {
		t.Errorf("bob's own: %+v %v", l, err)
	}
}
