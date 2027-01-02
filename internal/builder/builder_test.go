package builder

import (
	"context"
	"errors"
	"fmt"
	"github.com/joyautomation/reef/internal/budget"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/adapter"
	"github.com/joyautomation/reef/internal/adapter/fake"
	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/sandbox"
	"github.com/joyautomation/reef/internal/store"
)

type env struct {
	t     *testing.T
	b     *Builder
	st    *store.File
	ws    *memWS
	gate  *fakeGate
	twins *fakeTwins
	ap    *fakeApplier
	sink  *sink
	ctx   context.Context
	run   *testRunner
	led   *budget.Ledger
}

var baseRepo = map[string]string{
	"system.yaml":                        "version: 1\n",
	"AGENTS.md":                          "rules\n",
	"units/lift/programs/main.st":        "PROGRAM main END_PROGRAM\n",
	"units/lift/tests/main.test.st":      "TEST\n",
	"units/overview/hmi/src/page.svelte": "<div/>\n",
}

// setup builds a builder whose agent is a shell script. The script gets the
// brief on stdin (saved as $BRIEF in the tree's parent), and runs in the tree.
func setup(t *testing.T, script string) *env {
	t.Helper()
	if os.Getenv(sandbox.UnsafeEnv) != "1" { // shards set it for all of their subtests
		t.Setenv(sandbox.UnsafeEnv, "1")
	}
	state := t.TempDir()
	st, err := store.OpenState(state)
	if err != nil {
		t.Fatal(err)
	}
	st.Logf = nil
	t.Cleanup(func() { st.Close() })
	sp := filepath.Join(t.TempDir(), "agent.sh")
	body := "#!/bin/sh\nBRIEF=$(cat)\n" + script
	if err := os.WriteFile(sp, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, st: st, ws: newMemWS(clone(baseRepo)), gate: &fakeGate{},
		twins: &fakeTwins{started: map[string]int{}, stopped: map[string]int{}}, ap: &fakeApplier{}, sink: &sink{},
		ctx: context.Background()}
	led, err := budget.Open(filepath.Join(t.TempDir(), "ledger.json"), 1000, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.b = &Builder{
		Store: st, WS: e.ws, Gate: e.gate, Twins: e.twins, Applier: e.ap, Sink: e.sink, ContextBuilder: ctxWriter{},
		State:       state,
		Attachments: filepath.Join(state, "attachments"),
		NautVersion: testNaut,
		Timeout:     5 * time.Second,
		Logf:        func(string, ...any) {},
	}
	e.led = led
	e.run = newTestRunner(t, e.b, &fake.Fake{Runner: &sandbox.Unsafe{Allow: []sandbox.Profile{sandbox.Agent}}, Script: sp, Grace: 50 * time.Millisecond, Ledger: led}, led)
	if err := e.b.recoverLeases(); err != nil {
		t.Fatal(err)
	}
	return e
}

// setAdapter swaps the test runner's agent.
func (e *env) setAdapter(a adapter.Adapter) { e.run.adapter = a }

func (e *env) create(text, unit string) string {
	e.t.Helper()
	r, err := e.st.CreateNew(store.Request{Title: text, Text: text, By: "admin", State: store.Queued,
		Where: store.Where{Instance: "dev-1", Unit: unit, Page: "/"}})
	if err != nil {
		e.t.Fatal(err)
	}
	return r.ID
}

// step does what one Step did before leases: one piece of work, and, when it
// starts a round, the round to its end (review, questions, failed or
// queued again), gate-fix rounds included, with the test runner playing
// the runner.
func (e *env) step() bool {
	e.t.Helper()
	did, err := e.run.once(e.ctx)
	if err != nil {
		e.t.Fatalf("step: %v", err)
	}
	for did && e.busy() {
		d, err := e.run.once(e.ctx)
		if err != nil {
			e.t.Fatalf("step: %v", err)
		}
		if !d {
			break
		}
	}
	return did
}

// busy reports whether a request holds the slot (working or gating).
func (e *env) busy() bool {
	all, _ := e.st.List()
	for _, r := range all {
		if r.State == store.Working || r.State == store.Gating {
			return true
		}
	}
	return false
}

func (e *env) get(id string) store.Request {
	e.t.Helper()
	r, err := e.st.Get(id)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *env) want(id string, s store.State) store.Request {
	e.t.Helper()
	r := e.get(id)
	if r.State != s {
		e.t.Fatalf("%s is %s (%s), want %s", id, r.State, r.FailedReason, s)
	}
	return r
}

func (e *env) approve(id string) error {
	r := e.get(id)
	l := r.Latest()
	_, err := e.st.Transition(id, store.Approved, store.Approval("admin", time.Now(), l.N, l.Commit, l.Tree, ""))
	return err
}

func (e *env) comment(id, text string) {
	e.t.Helper()
	_, err := e.st.Transition(id, store.Queued, store.From(store.Review, func(r *store.Request) error {
		r.Comments = append(r.Comments, store.Comment{Round: r.Latest().N, By: "admin", Text: text})
		r.NextRound = store.RoundComment
		return nil
	}))
	if err != nil {
		e.t.Fatal(err)
	}
}

func hasFlag(r store.Request, k store.FlagKind) bool {
	for _, f := range r.Flags {
		if f.Kind == k {
			return true
		}
	}
	return false
}

const editLift = `mkdir -p units/lift/programs && echo "PROGRAM main (* trip *) END_PROGRAM" > units/lift/programs/main.st
echo "@cost 0.10"
echo "## Summary"; echo "Added a trip."; echo "## Units changed"; echo "- lift"
`

func TestHappyPath(t *testing.T) {
	e := setup(t, `grep -q "context for" "$REEF_CONTEXT/context.md" || exit 7
`+editLift)
	id := e.create("trip the pump", "lift")
	if !e.step() {
		t.Fatal("no work")
	}
	r := e.want(id, store.Review)
	l := r.Latest()
	if l.N != 1 || l.Kind != store.RoundFirst || l.Agent != "fake" || l.Model != "test-model" || l.CostUSD != 0.10 {
		t.Errorf("round %+v", l)
	}
	if l.Commit == "" || l.Tree == "" || len(l.Gate) != 1 || !l.Gate[0].OK || l.Final.Summary != "Added a trip." || l.Final.UnitsChanged[0] != "lift" {
		t.Errorf("round %+v final %+v", l, l.Final)
	}
	if r.Base == "" || r.Branch != "req/"+id || e.twins.started[id] != 1 {
		t.Errorf("base %q branch %q twins %v", r.Base, r.Branch, e.twins.started)
	}
	if len(e.gate.runs) != 1 || e.gate.runs[0].Units[0] != "lift" {
		t.Errorf("gate runs %+v", e.gate.runs)
	}
	if len(e.sink.events) == 0 {
		t.Error("no events")
	}
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step()
	r = e.want(id, store.Applied)
	if r.Merge == "" || r.Record != r.Merge || r.Apply == nil || !r.Apply.OK {
		t.Errorf("merge %q apply %+v", r.Merge, r.Apply)
	}
	c := e.ws.commits[r.Merge]
	if trailer(c, "Reef-Request") != id || trailer(c, "Reef-Approved-By") != "admin" || strings.Contains(c.message, "Added a trip") {
		t.Errorf("commit %q %v", c.message, c.trailers)
	}
	if rec := c.files[".reef/requests/"+id+".md"]; !strings.Contains(rec, "trip the pump") || !strings.HasPrefix(rec, "---\n{") {
		t.Errorf("record %q", rec)
	}
	if !strings.Contains(c.files["units/lift/programs/main.st"], "trip") {
		t.Error("change not on main")
	}
	if len(e.ap.calls) != 1 || len(e.ap.calls[0].Changed) != 1 || e.ap.calls[0].Changed["lift"][0] != "programs/main.st" || e.twins.stopped[id] != 1 {
		t.Errorf("apply %+v twins %v", e.ap.calls, e.twins.stopped)
	}
	if e.step() {
		t.Error("work left after applied")
	}
}

func TestQuestionsThenAnswer(t *testing.T) {
	e := setup(t, `if echo "$BRIEF" | grep -q "A: latch it"; then
`+editLift+`else
printf -- '- Latch the trip?\n- Which tag?\n' > QUESTIONS.md
echo "## Summary"; echo "Asked."
fi
`)
	id := e.create("make it safer", "lift")
	e.step()
	r := e.want(id, store.Questions)
	if q := r.Latest().Questions; len(q) != 2 || q[0] != "Latch the trip?" || r.Latest().Commit != "" {
		t.Fatalf("questions %q commit %q", q, r.Latest().Commit)
	}
	if _, err := e.st.Transition(id, store.Queued, store.From(store.Questions, func(r *store.Request) error {
		r.Answers = append(r.Answers, store.Answer{Round: 1, Q: "Latch the trip?", A: "latch it"})
		r.NextRound = store.RoundAnswers
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	e.step()
	r = e.want(id, store.Review)
	if l := r.Latest(); l.N != 2 || l.Kind != store.RoundAnswers {
		t.Errorf("round %+v", l)
	}
	// QUESTIONS.md never reaches a commit.
	if _, ok := e.ws.commits[r.Latest().Commit].files["QUESTIONS.md"]; ok {
		t.Error("QUESTIONS.md committed")
	}
}

// A round kept by a Reef from before can ask the same words twice: each box
// keeps its own answer, and fewer or more than all of them are refused.
func TestTheSameWordsAskedTwice(t *testing.T) {
	e := setup(t, `printf -- '- Latch the trip?\n' > QUESTIONS.md
echo "## Summary"; echo "Asked."
`)
	id := e.create("make it safer", "lift")
	e.step()
	_, err := e.st.Update(id, func(r *store.Request) error {
		r.Latest().Questions = []string{"Latch?\n  x\u00a0", "Latch?\n  x"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewService(e.st, e.b, "dev-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Logf = func(string, ...any) {}
	answer := func(pairs ...string) (api.Detail, error) {
		var b api.AnswerBody
		for i := 0; i < len(pairs); i += 2 {
			b.Answers = append(b.Answers, api.QA{Q: pairs[i], A: pairs[i+1]})
		}
		return s.Answer(e.ctx, front, id, b)
	}
	one, two := "Latch?\n  x\u00a0", "Latch?\n  x"
	for name, as := range map[string][]string{
		"one of the two": {two, "no"},
		"one blank":      {one, " ", two, "no"},
		"a correction":   {one, "yes", one, "no, a correction", two, "no"},
	} {
		if _, err := answer(as...); code(err) != api.CodeValidation {
			t.Errorf("%s: %v", name, err)
		}
	}
	d, err := answer(one, "yes", two, "no")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Answers) != 2 || d.Answers[0].A != "yes" || d.Answers[1].A != "no" || d.Answers[0].Q != one || d.Answers[1].Q != two {
		t.Errorf("%+v", d.Answers)
	}
}

// The gate fails every round: 3 rounds since the person's input, then review
// with the failure shown. A comment resets the count.
func TestGateLimit(t *testing.T) {
	e := setup(t, `echo "round" >> FAIL
`)
	id := e.create("x", "lift")
	e.step()
	r := e.want(id, store.Review)
	if len(r.Rounds) != 3 || r.Rounds[1].Kind != store.RoundGate || r.Rounds[2].Kind != store.RoundGate || !hasFlag(r, store.FlagGateFailed) {
		t.Fatalf("%d rounds, flags %+v", len(r.Rounds), r.Flags)
	}
	if len(r.Rounds[0].Gate) == 0 || r.Rounds[0].Gate[0].OK {
		t.Error("round 1's failing gate isn't kept")
	}
	e.comment(id, "try again")
	e.step()
	r = e.want(id, store.Review)
	if len(r.Rounds) != 6 || r.Rounds[3].Kind != store.RoundComment {
		t.Fatalf("%d rounds after a comment", len(r.Rounds))
	}
}

func TestGateFixRound(t *testing.T) {
	e := setup(t, `if echo "$BRIEF" | grep -q "FAIL present"; then rm -f FAIL; `+strings.ReplaceAll(editLift, "\n", "; ")+` else touch FAIL; fi
`)
	id := e.create("x", "lift")
	e.step()
	r := e.want(id, store.Review)
	if len(r.Rounds) != 2 || !r.Latest().Gate[0].OK || hasFlag(r, store.FlagGateFailed) {
		t.Fatalf("rounds %d gate %+v flags %+v", len(r.Rounds), r.Latest().Gate, r.Flags)
	}
}

func TestCommentRound(t *testing.T) {
	e := setup(t, `if echo "$BRIEF" | grep -q "use 85"; then echo 85 > units/lift/programs/limit.txt; else `+strings.ReplaceAll(editLift, "\n", "; ")+` fi
`)
	id := e.create("x", "lift")
	e.step()
	e.want(id, store.Review)
	e.comment(id, "use 85")
	e.want(id, store.Queued)
	e.step()
	r := e.want(id, store.Review)
	l := r.Latest()
	if l.Kind != store.RoundComment || e.ws.file(l.Commit, "units/lift/programs/limit.txt") != "85\n" {
		t.Fatalf("round %+v", l)
	}
	// The comment round builds on round 1's commit.
	if !strings.Contains(e.ws.file(l.Commit, "units/lift/programs/main.st"), "trip") {
		t.Error("round 2 lost round 1's change")
	}
}

func TestOneAtATimeAndReentriesFirst(t *testing.T) {
	e := setup(t, editLift)
	a := e.create("a", "lift")
	e.st.Update(a, func(r *store.Request) error { return nil })
	b := e.create("b", "lift")
	e.step()
	e.want(a, store.Review)
	e.want(b, store.Queued)
	c := e.create("c", "lift")
	e.comment(a, "more")
	// a re-entered after b and c were queued, but goes first.
	e.step()
	if r := e.get(a); len(r.Rounds) != 2 {
		t.Fatalf("re-entry didn't go first: a has %d rounds", len(r.Rounds))
	}
	e.want(b, store.Queued)
	e.want(c, store.Queued)
	e.step()
	e.want(b, store.Review)
	e.want(c, store.Queued)
}

func TestNoChange(t *testing.T) {
	e := setup(t, `echo "## Summary"; echo "Can't: needs a new driver."
`)
	id := e.create("add a profibus driver", "lift")
	e.step()
	r := e.want(id, store.Review)
	if !hasFlag(r, store.FlagNoChange) {
		t.Fatalf("flags %+v", r.Flags)
	}
	var wrong *store.WrongStateError
	if err := e.approve(id); !errors.As(err, &wrong) {
		t.Fatalf("approving a no-change round: %v", err)
	}
}

func TestTimeoutIsGatedAndFlagged(t *testing.T) {
	e := setup(t, `touch FAIL; echo partial > units/lift/programs/new.st; sleep 30
`)
	e.b.Timeout = 300 * time.Millisecond
	id := e.create("x", "lift")
	e.step()
	r := e.want(id, store.Review)
	if !r.Latest().TimedOut || !hasFlag(r, store.FlagTimedOut) || len(r.Rounds) != 1 || r.Latest().Commit == "" || len(r.Latest().Gate) == 0 {
		t.Fatalf("rounds %d %+v flags %+v", len(r.Rounds), r.Latest(), r.Flags)
	}
}

func TestOverBudgetAndRequestCap(t *testing.T) {
	e := setup(t, `echo x >> units/lift/programs/main.st; touch FAIL; echo "@cost 4"; sleep 30
`)
	e.run.roundBudget, e.b.MaxRequestUSD = 4, 6
	id := e.create("x", "lift")
	e.step()
	r := e.want(id, store.Review)
	if !hasFlag(r, store.FlagOverBudget) || len(r.Rounds) != 1 {
		t.Fatalf("rounds %d flags %+v", len(r.Rounds), r.Flags)
	}
	e.comment(id, "again")
	e.step() // $4 spent, $2 left: the round's budget is 2, and the script's @cost 4 stops it
	r = e.want(id, store.Review)
	e.comment(id, "again")
	e.step()
	r = e.want(id, store.Failed)
	if !strings.Contains(r.FailedReason, "budget") {
		t.Errorf("reason %q", r.FailedReason)
	}
}

func TestAgentFailure(t *testing.T) {
	e := setup(t, "exit 3\n")
	id := e.create("x", "lift")
	e.step()
	r := e.want(id, store.Failed)
	if r.Latest().ExitCode != 3 {
		t.Errorf("round %+v", r.Latest())
	}
}

func TestRebaseClean(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	e.want(id, store.Review)
	e.ws.commitOnMain(map[string]string{"units/overview/hmi/src/page.svelte": "<div>new</div>\n"})
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step()
	r := e.want(id, store.Applied)
	l := r.Latest()
	if len(r.Rounds) != 2 || l.Kind != store.RoundRebase || l.Agent != ReefAgent || l.Commit == "" || len(l.Gate) == 0 {
		t.Fatalf("rounds %+v", r.Rounds)
	}
	if e.ws.file(r.Merge, "units/overview/hmi/src/page.svelte") != "<div>new</div>\n" || !strings.Contains(e.ws.file(r.Merge, "units/lift/programs/main.st"), "trip") {
		t.Error("merge lost a change")
	}
	for _, g := range e.gate.runs { // an agent's round and a rebase of an ordinary request
		if g.Revert {
			t.Errorf("the gate took round %d for a revert", g.Round)
		}
	}
}

// A rebase that changes what the reviewer saw goes back to review; the
// rebased round, approved, merges.
func TestRebaseMovedGoesBackToReview(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	e.want(id, store.Review)
	e.ws.commitOnMain(map[string]string{"units/lift/tests/main.test.st": "TEST 2\n"})
	e.ws.rebaseAdds = map[string]string{"units/overview/hmi/src/page.svelte": "<div>moved</div>\n"}
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step()
	r := e.want(id, store.Review)
	l := r.Latest()
	if l.Kind != store.RoundRebase || len(l.Gate) == 0 || r.Decision != nil || l.N != 2 {
		t.Fatalf("round %+v decision %+v", l, r.Decision)
	}
	var moved *store.Flag
	for i := range r.Flags {
		if r.Flags[i].Kind == store.FlagRebaseMoved {
			moved = &r.Flags[i]
		}
	}
	if moved == nil || strings.Join(moved.Paths, ",") != "units/overview/hmi/src/page.svelte" || !hasFlag(r, store.FlagUnnamedUnit) {
		t.Fatalf("flags %+v", r.Flags)
	}
	// The round-1 card is stale now; the rebased round merges.
	if _, err := e.st.Transition(id, store.Approved, store.Approval("admin", time.Now(), 1, r.Rounds[0].Commit, r.Rounds[0].Tree, "")); err == nil {
		t.Fatal("approved the round before the rebase")
	}
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step()
	r = e.want(id, store.Applied)
	if e.ws.file(r.Merge, "units/overview/hmi/src/page.svelte") != "<div>moved</div>\n" {
		t.Error("merged another tree")
	}
}

// A moved verdict survives main moving again before the send-back: the
// second rebase compares against a round nobody approved. Only a store of an older
// Reef has such a round.
func TestRebaseMovedSurvivesASecondRebase(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	e.want(id, store.Review)
	e.ws.commitOnMain(map[string]string{"units/lift/tests/main.test.st": "TEST 2\n"})
	e.ws.rebaseAdds = map[string]string{"units/overview/hmi/src/page.svelte": "<div>moved</div>\n"}
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	r := e.halfRebased(id)
	if !hasFlag(r, store.FlagRebaseMoved) || r.Latest().Kind != store.RoundRebase {
		t.Fatalf("no moved verdict: %+v", r.Flags)
	}
	e.ws.commitOnMain(map[string]string{"units/lift/tests/other.test.st": "TEST 3\n"})
	for i := 0; i < 3 && e.get(id).State == store.Approved; i++ {
		e.b.Step(e.ctx)
	}
	r = e.want(id, store.Review)
	if l := r.Latest(); l.N != 3 || l.Kind != store.RoundRebase || !hasFlag(r, store.FlagRebaseMoved) {
		t.Fatalf("round %+v flags %+v", l, r.Flags)
	}
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(id, store.Applied)
}

// halfRebased leaves an approved request as an older Reef did when a restart or a
// fault came between the rebase and its gate run: its round is saved, with no result.
func (e *env) halfRebased(id string) store.Request {
	e.t.Helper()
	r := e.want(id, store.Approved)
	head, _ := e.ws.Head(e.ctx)
	rp, _ := e.ws.Rebase(e.ctx, id, r.Latest().Commit, head)
	diffs, _ := e.ws.Diff(e.ctx, head, rp.Commit)
	seen, _ := e.b.changedSince(e.ctx, r.Base, r.Latest().Commit)
	r, err := e.st.Update(id, func(x *store.Request) error {
		x.Base = head
		round := store.Round{N: len(x.Rounds) + 1, Kind: store.RoundRebase, Agent: ReefAgent, Commit: rp.Commit, Tree: rp.Tree,
			Final: &store.FinalMessage{UnitsChanged: Units(pathsOf(diffs))}}
		x.Rounds = append(x.Rounds, round)
		x.Flags = rebaseFlags(*x, pathsOf(diffs), diffs, nil, nil, nil, "", nil, round, seen)
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func TestRebaseFlags(t *testing.T) {
	x := store.Request{Where: store.Where{Unit: "lift"}, Flags: []store.Flag{
		{Kind: store.FlagRefusedChange, Paths: []string{"a"}},
		{Kind: store.FlagTestsChanged, Paths: []string{"units/lift/tests/t.st"}},
	}}
	round := store.Round{Kind: store.RoundRebase}
	seen := []string{"units/lift/tests/t.st"}
	// The same change: no rebase-moved, and the refusal carries over.
	same := []api.FileDiff{{Path: "units/lift/tests/t.st"}}
	fl := rebaseFlags(x, seen, same, nil, nil, nil, "", nil, round, seen)
	if flagged(fl, store.FlagRebaseMoved) || !flagged(fl, store.FlagRefusedChange) || !flagged(fl, store.FlagTestsChanged) {
		t.Errorf("same: %+v", fl)
	}
	// A manifest key now changed: the flags differ.
	fl = rebaseFlags(x, seen, same, []KeyChange{{Path: "units/lift/nautilus.yaml", Why: "changed: tls"}}, nil, nil, "", nil, round, seen)
	if !flagged(fl, store.FlagRebaseMoved) {
		t.Errorf("keys: %+v", fl)
	}
	// A diff cut on the rebased change.
	fl = rebaseFlags(x, seen, []api.FileDiff{{Path: "units/lift/tests/t.st", Unified: "x" + DiffCut}}, nil, nil, nil, "", nil, round, seen)
	if !flagged(fl, store.FlagRebaseMoved) || !flagged(fl, store.FlagUnshown) {
		t.Errorf("cut: %+v", fl)
	}
}

func TestUnshownAndProtected(t *testing.T) {
	if Unshown([]api.FileDiff{{Path: "a.png", Binary: true}, {Path: "b.st", Unified: "+x\n"}}) != nil {
		t.Error("flagged a png and a plain diff")
	}
	f := Unshown([]api.FileDiff{{Path: "a.st", Binary: true}, {Path: "b.st", Unified: "+x" + DiffCut}, {Path: "C.PNG", Binary: true}})
	if f == nil || strings.Join(f.Paths, ",") != "a.st,b.st" || f.Severity != store.Red {
		t.Errorf("unshown %+v", f)
	}
	for p, want := range map[string]bool{
		"CLAUDE.md": true, "units/x/claude.md": true, "units/x/CLAUDE.local.md": true, "a/Claude.Local.MD": true,
		".npmrc": true, "units/x/hmi/.npmrc": true, ".env": true, "units/x/.env.local": true, "units/x/.ENVRC": true,
		"units/x/.Claude/settings.json": true, "AGENTS.md": true, "units/x/agents.md": true, ".GitAttributes": true,
		"units/x/main.st": false, "units/x/environment.st": false, "units/x/claude-notes.md": false,
	} {
		if Protected(p) != want {
			t.Errorf("Protected(%q) = %v", p, !want)
		}
	}
}

func TestRebaseConflictGoesBackToTheAgent(t *testing.T) {
	e := setup(t, `if echo "$BRIEF" | grep -q "CONFLICT"; then echo "PROGRAM main (* both *) END_PROGRAM" > units/lift/programs/main.st; else `+strings.ReplaceAll(editLift, "\n", "; ")+` fi
`)
	id := e.create("x", "lift")
	e.step()
	e.ws.commitOnMain(map[string]string{"units/lift/programs/main.st": "PROGRAM main (* other *) END_PROGRAM\n"})
	e.approve(id)
	e.step()
	r := e.want(id, store.Queued)
	if r.NextRound != store.RoundRebase || !strings.Contains(r.Conflict, "main.st") || r.Decision != nil {
		t.Fatalf("next %q conflict %q decision %+v", r.NextRound, r.Conflict, r.Decision)
	}
	e.step()
	r = e.want(id, store.Review)
	l := r.Latest()
	head, _ := e.ws.Head(e.ctx)
	if l.Kind != store.RoundRebase || l.Agent != "fake" || r.Base != head || r.Conflict != "" {
		t.Fatalf("round %+v base %q", l, r.Base)
	}
	if e.approve(id) != nil {
		t.Fatal("approve")
	}
	e.step()
	r = e.want(id, store.Applied)
	if !strings.Contains(e.ws.file(r.Merge, "units/lift/programs/main.st"), "both") {
		t.Error("the resolution isn't on main")
	}
}

func TestRegateFailsAfterRebase(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	e.ws.commitOnMain(map[string]string{"units/lift/FAIL": "broken by another change\n"})
	e.approve(id)
	e.step()
	r := e.want(id, store.Review)
	l := r.Latest()
	if l.Kind != store.RoundRebase || l.Gate[0].OK || r.Decision != nil || !hasFlag(r, store.FlagGateFailed) {
		t.Fatalf("round %+v decision %+v", l, r.Decision)
	}
	if len(e.b.TwinLinks(id)) == 0 {
		t.Error("no twin for the rebase round the card now shows")
	}
	// The card now points at the failing rebase round: neither it nor the
	// old round can be approved.
	var wrong *store.WrongStateError
	for _, x := range r.Rounds {
		if _, err := e.st.Transition(id, store.Approved, store.Approval("admin", time.Now(), x.N, x.Commit, x.Tree, "")); !errors.As(err, &wrong) {
			t.Errorf("approving round %d: %v", x.N, err)
		}
	}
	if e.ws.merges != 0 {
		t.Error("merged")
	}
}

func TestApplyFailed(t *testing.T) {
	e := setup(t, editLift)
	e.ap.fail = true
	id := e.create("x", "lift")
	e.step()
	e.approve(id)
	e.step()
	r := e.want(id, store.ApplyFailed)
	if r.Apply == nil || r.Apply.OK || r.Merge == "" {
		t.Fatalf("apply %+v", r.Apply)
	}
}

func TestRevertRunsNoAgent(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	e.approve(id)
	e.step()
	target := e.want(id, store.Applied)
	// From here on, an agent run fails the test.
	e.setAdapter(&fake.Fake{Runner: failRunner{}, Script: "/nonexistent"})
	rv, err := e.st.CreateNew(store.Request{Title: "Revert " + id, Text: "Revert " + id, By: "admin", State: store.Queued, RevertOf: store.Reverts(id)})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	r := e.want(rv.ID, store.Review)
	l := r.Latest()
	if l.Kind != store.RoundRevert || l.Agent != ReefAgent || len(l.Gate) == 0 {
		t.Fatalf("round %+v", l)
	}
	e.ws.commitOnMain(map[string]string{"units/overview/hmi/src/page.svelte": "<div>new</div>\n"})
	e.approve(rv.ID)
	e.step()
	r = e.want(rv.ID, store.Applied)
	// The gate is told, for the rebase of the revert too, and not for what it reverts.
	var told []string
	for _, g := range e.gate.runs {
		told = append(told, fmt.Sprintf("%s %d %v", g.RequestID, g.Round, g.Revert))
	}
	if want := []string{id + " 1 false", rv.ID + " 1 true", rv.ID + " 2 true"}; !slices.Equal(told, want) {
		t.Errorf("the gate was told %q, want %q", told, want)
	}
	if got := e.ws.file(r.Merge, "units/lift/programs/main.st"); got != baseRepo["units/lift/programs/main.st"] {
		t.Errorf("main.st after revert: %q", got)
	}
	if e.ws.file(r.Merge, ".reef/requests/"+target.ID+".md") == "" {
		t.Error("the reverted request's record was removed")
	}
}

type failRunner struct{}

func (failRunner) Start(context.Context, sandbox.Spec) (sandbox.Handle, error) {
	return nil, errors.New("no agent may run")
}

func TestRejectionIsRecorded(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	if _, err := e.st.Transition(id, store.Rejected, store.From(store.Review, func(r *store.Request) error {
		r.Decision = &store.Decision{Kind: store.Reject, By: "admin", Round: 1, Reason: "no"}
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	e.step()
	r := e.want(id, store.Rejected)
	head, _ := e.ws.Head(e.ctx)
	if r.Record != head || e.ws.file(head, ".reef/requests/"+id+".md") == "" || e.ws.file(head, "units/lift/programs/main.st") != baseRepo["units/lift/programs/main.st"] {
		t.Fatal("rejection not recorded alone")
	}
	if e.step() {
		t.Error("recorded twice")
	}
}

func TestRecover(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	// A restart cut a round off: the request is in working.
	for i := 1; i <= MaxInterruptions; i++ {
		if _, err := e.st.Transition(id, store.Working, store.From(store.Queued, func(r *store.Request) error {
			r.Rounds = append(r.Rounds, store.Round{N: len(r.Rounds) + 1, Kind: store.RoundFirst})
			return nil
		})); err != nil {
			t.Fatal(err)
		}
		e.b.Recover(e.ctx)
		r := e.get(id)
		if i < MaxInterruptions {
			if r.State != store.Queued || r.NextRound != store.RoundRestart || r.Interrupted != i {
				t.Fatalf("after %d: %s %q %d", i, r.State, r.NextRound, r.Interrupted)
			}
		} else if r.State != store.Failed {
			t.Fatalf("after %d interruptions: %s", i, r.State)
		}
	}
}

// A restart between the merge and the state write: the next step finds the
// request's trailer on main and doesn't merge again.
func TestMergeIsIdempotent(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	e.approve(id)
	r := e.get(id)
	head, _ := e.ws.Head(e.ctx)
	l := r.Latest()
	if _, err := e.ws.Merge(e.ctx, MergeSpec{ID: id, Onto: head, Commit: l.Commit, Tree: l.Tree, Record: Record(r), Message: "m",
		Trailers: [][2]string{{"Reef-Request", id}, {"Reef-Approved-By", "admin"}}}); err != nil {
		t.Fatal(err)
	}
	e.step()
	r = e.want(id, store.Applied)
	if e.ws.merges != 1 {
		t.Errorf("%d merges", e.ws.merges)
	}
	// Applying again after a restart is safe.
	e.st.Transition(id, store.Applying, nil) // refused: applied is terminal
	if len(e.ap.calls) != 1 {
		t.Errorf("%d applies", len(e.ap.calls))
	}
}

// noSavedEnd can't save an end.
type noSavedEnd struct {
	store.Store
	on bool
}

func (s *noSavedEnd) Transition(id string, to store.State, fn func(*store.Request) error) (store.Request, error) {
	if s.on && to == store.ApplyFailed {
		return store.Request{}, errors.New("cut off")
	}
	return s.Store.Transition(id, to, fn)
}

// A card that came back with a copy of the state folder is approved once more. main has its change, and has gone on since: then
// its own version is an old one, and isn't applied. What only records a request on main isn't newer.
func TestAnApprovalOfWhatMainHasLongHad(t *testing.T) {
	for name, c := range map[string]struct {
		since map[string]string
		cut   bool
		want  store.State
	}{
		"nothing since":               {nil, false, store.Applied},
		"a record since":              {map[string]string{".reef/requests/r-20260101-0009.md": "x"}, false, store.Applied},
		"a change since":              {map[string]string{"system.yaml": "version: 1 # newer\n"}, false, store.ApplyFailed},
		"a change since, and cut off": {map[string]string{"system.yaml": "version: 1 # newer\n"}, true, store.ApplyFailed},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t, editLift)
			id := e.create("x", "lift")
			e.step()
			e.approve(id)
			r := e.get(id)
			head, _ := e.ws.Head(e.ctx)
			l := r.Latest()
			m, err := e.ws.Merge(e.ctx, MergeSpec{ID: id, Onto: head, Commit: l.Commit, Tree: l.Tree, Record: Record(r), Message: "m",
				Trailers: [][2]string{{"Reef-Request", id}, {"Reef-Approved-By", "admin"}}})
			if err != nil {
				t.Fatal(err)
			}
			if c.since != nil {
				e.ws.commitOnMain(c.since)
				if c.cut { // by a request, whose card the copy doesn't have
					e.ws.commits[e.ws.main].trailers = [][2]string{{"Reef-Request", "r-20260101-0009"}, {"Reef-Approved-By", "admin"}}
				}
			}
			if c.cut {
				was := e.b.Store
				e.b.Store = &noSavedEnd{was, true}
				if _, err := was.Update(id, func(x *store.Request) error { x.RevertOf = store.Reverts("r-20260101-0001"); return nil }); err != nil {
					t.Fatal(err)
				}
				if r, err = was.UpdateApplyNow(id, func(x *store.Request) error { x.Decision.ApplyNow = &store.ApplyNow{By: "admin"}; return nil }); err != nil {
					t.Fatal(err)
				}
				e.b.endsMerged(r, m) //nolint:errcheck // the cut
				e.b.Store = was
				e.want(id, store.Applying)
				all, _ := was.List()
				if on, err := StartOn(all, func() ([]Merge, error) { return e.ws.Merges(e.ctx, "") }); on != nil || err != nil {
					t.Errorf("cut off there, a start takes it for the version of all units: %v %v", on, err)
				}
				if err := e.b.Recover(e.ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				e.step()
			}
			r = e.want(id, c.want)
			if old := c.want == store.ApplyFailed; len(e.ap.calls) != map[bool]int{true: 0, false: 1}[old] || r.Merge != m || r.Again != nil ||
				old && !strings.Contains(r.Apply.Error, "main has had this change already") {
				t.Errorf("%d applies, %+v", len(e.ap.calls), r.Apply)
			}
		})
	}
}

func TestRecoverGatingAndApplying(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	e.want(id, store.Review)
	runs := len(e.gate.runs)
	// Fake a restart mid-gate: put the request back in gating by hand.
	e.st.Transition(id, store.Queued, store.From(store.Review, func(r *store.Request) error { r.NextRound = store.RoundComment; return nil }))
	e.st.Transition(id, store.Working, store.From(store.Queued, func(r *store.Request) error {
		r.Rounds = append(r.Rounds, store.Round{N: 2, Kind: store.RoundComment, Commit: r.Latest().Commit, Tree: r.Latest().Tree})
		return nil
	}))
	e.st.Transition(id, store.Gating, nil)
	e.b.Recover(e.ctx)
	r := e.want(id, store.Review)
	if len(e.gate.runs) != runs+1 || len(r.Latest().Gate) == 0 {
		t.Fatalf("gate not rerun")
	}
}

func TestEventsDrained(t *testing.T) {
	var lines strings.Builder
	for i := 0; i < 600; i++ { // more than the event channel holds
		lines.WriteString("echo line\n")
	}
	e := setup(t, lines.String()+editLift)
	id := e.create("x", "lift")
	e.step()
	e.want(id, store.Review)
	if n := len(e.sink.events); n < 600 {
		t.Errorf("%d events", n)
	}
	_ = adapter.EventText
}

func TestAttachmentsReachTheAgent(t *testing.T) {
	e := setup(t, `test "$(cat "$REEF_CONTEXT/attachments/a1-drawing.pdf")" = "PDF" || exit 9
`+editLift)
	r, err := e.st.CreateNew(store.Request{Title: "x", Text: "x", By: "admin", State: store.Queued,
		Attachments: []store.Attachment{{ID: "a1", Name: "drawing.pdf", Mime: "application/pdf", Kind: store.Upload}}})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.b.Attachments, r.ID)
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "a1"), []byte("PDF"), 0o600)
	e.step()
	got := e.want(r.ID, store.Review)
	if !strings.Contains(Brief(got, got.Rounds[0], "", "", false, false, false, true), "/reef/attachments/") {
		t.Error("brief doesn't name the attachments")
	}
}

// Questions with a change: the change is gated, the questions are kept.
func TestQuestionsWithAChangeAreGated(t *testing.T) {
	e := setup(t, `printf -- '- Is 80 psi right?\n' > QUESTIONS.md
`+editLift)
	id := e.create("x", "lift")
	e.step()
	r := e.want(id, store.Review)
	if q := r.Latest().Questions; len(q) != 1 || q[0] != "Is 80 psi right?" {
		t.Fatalf("questions %q", q)
	}
}

// A questions-only round has no commit: the round after it must build on
// the last ingested commit, not on the base.
func TestParentSkipsRoundsWithNoCommit(t *testing.T) {
	e := setup(t, `if echo "$BRIEF" | grep -q "A: fine"; then echo done > units/lift/programs/b.st
elif echo "$BRIEF" | grep -q "more please"; then printf -- '- Which one?\n' > QUESTIONS.md
else `+strings.ReplaceAll(editLift, "\n", "; ")+` fi
`)
	id := e.create("x", "lift")
	e.step()
	e.comment(id, "more please")
	e.step()
	e.want(id, store.Questions)
	e.st.Transition(id, store.Queued, store.From(store.Questions, func(r *store.Request) error {
		r.Answers = append(r.Answers, store.Answer{Round: 2, Q: "Which one?", A: "fine"})
		r.NextRound = store.RoundAnswers
		return nil
	}))
	e.step()
	r := e.want(id, store.Review)
	c := r.Latest().Commit
	if !strings.Contains(e.ws.file(c, "units/lift/programs/main.st"), "trip") || e.ws.file(c, "units/lift/programs/b.st") != "done\n" {
		t.Fatal("round 3 lost round 1's change")
	}
}

// The same after a restart cut a round off.
func TestParentAfterRestart(t *testing.T) {
	e := setup(t, `if echo "$BRIEF" | grep -q "a second file, please"; then echo y > units/lift/programs/c.st; else `+strings.ReplaceAll(editLift, "\n", "; ")+` fi
`)
	id := e.create("x", "lift")
	e.step()
	e.comment(id, "a second file, please")
	e.st.Transition(id, store.Working, store.From(store.Queued, func(r *store.Request) error {
		r.Rounds = append(r.Rounds, store.Round{N: 2, Kind: store.RoundComment})
		return nil
	}))
	e.b.Recover(e.ctx)
	e.step()
	r := e.want(id, store.Review)
	if !strings.Contains(e.ws.file(r.Latest().Commit, "units/lift/programs/main.st"), "trip") {
		t.Fatal("the restarted round lost round 1's change")
	}
}

// A comment round that changes nothing more leaves an approvable change.
func TestNoChangeIsAgainstTheBase(t *testing.T) {
	e := setup(t, `if echo "$BRIEF" | grep -q "looks fine"; then echo "## Summary"; echo "Nothing to do."; else `+strings.ReplaceAll(editLift, "\n", "; ")+` fi
`)
	id := e.create("x", "lift")
	e.step()
	e.comment(id, "looks fine?")
	e.step()
	r := e.want(id, store.Review)
	if hasFlag(r, store.FlagNoChange) {
		t.Fatal("flagged no-change though the request changes main")
	}
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
}

// A crash after a clean rebase round was saved, before its gate: the next
// step gates it before merging.
func TestUngatedRebaseIsNeverMerged(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	e.approve(id)
	e.ws.commitOnMain(map[string]string{"units/lift/FAIL": "x\n"})
	head, _ := e.ws.Head(e.ctx)
	r := e.get(id)
	rp, _ := e.ws.Rebase(e.ctx, id, r.Latest().Commit, head)
	e.st.Update(id, func(x *store.Request) error {
		x.Base = head
		x.Rounds = append(x.Rounds, store.Round{N: 2, Kind: store.RoundRebase, Agent: ReefAgent, Commit: rp.Commit, Tree: rp.Tree})
		return nil
	})
	e.step()
	r = e.want(id, store.Review)
	if e.ws.merges != 0 || len(r.Latest().Gate) == 0 {
		t.Fatalf("merges %d gate %+v", e.ws.merges, r.Latest().Gate)
	}
}

type flakyWS struct {
	*memWS
	failMerge bool
}

func (w *flakyWS) Merge(ctx context.Context, m MergeSpec) (string, error) {
	if w.failMerge {
		return "", errors.New("disk full")
	}
	return w.memWS.Merge(ctx, m)
}

// A seam that keeps failing ends the request after a few tries with backoff,
// and doesn't starve the queue. Through Run.
func TestFailingSeamThroughRun(t *testing.T) {
	e := setup(t, editLift)
	ws := &flakyWS{memWS: e.ws, failMerge: true}
	e.b.WS = ws
	e.b.Backoff = 10 * time.Millisecond
	a := e.create("a", "lift")
	e.step()
	e.approve(a)
	b := e.create("b", "lift")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go e.b.Run(ctx)
	go e.run.serve(ctx)
	for ctx.Err() == nil {
		ra, rb := e.get(a), e.get(b)
		if ra.State == store.Failed && rb.State == store.Review {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if ra := e.get(a); ra.State != store.Failed || !strings.Contains(ra.FailedReason, "builder error") {
		t.Fatalf("a is %s %q", ra.State, ra.FailedReason)
	}
	e.want(b, store.Review)
}

// A request left in gating by an error is picked up again without a restart.
func TestStrandedGatingIsRetried(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	e.comment(id, "again")
	e.st.Transition(id, store.Working, store.From(store.Queued, func(r *store.Request) error {
		r.Rounds = append(r.Rounds, store.Round{N: 2, Kind: store.RoundComment, Commit: r.Latest().Commit, Tree: r.Latest().Tree})
		return nil
	}))
	e.st.Transition(id, store.Gating, nil)
	if !e.step() {
		t.Fatal("stranded request not picked")
	}
	e.want(id, store.Review)
}

func TestGateFixRoundRespectsTheCap(t *testing.T) {
	e := setup(t, `touch FAIL; echo x >> units/lift/programs/main.st; echo "@cost 3"
`)
	e.run.roundBudget, e.b.MaxRequestUSD = 5, 5
	id := e.create("x", "lift")
	e.step()
	r := e.want(id, store.Review)
	// Round 1 spent 3 (under its budget of 5), round 2 got the 2 left and
	// went over it; no third round.
	if len(r.Rounds) != 2 || spent(r) > 6 {
		t.Fatalf("%d rounds, $%.2f", len(r.Rounds), spent(r))
	}
}

func TestTwinFollowsTheRound(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	if got := e.b.TwinLinks(id); len(got) != 1 || got[0].URL != "http://twin" {
		t.Fatalf("links %+v", got)
	}
	e.comment(id, "again")
	e.step()
	if e.twins.stopped[id] == 0 {
		t.Error("the old twin ran on while its export was replaced")
	}
	if e.twins.started[id] != 2 {
		t.Errorf("started %d", e.twins.started[id])
	}
}

// overrun is an adapter that spends past its budget without saying so, as a
// real CLI can, and leaves a failing tree.
type overrun struct{ runs int }

func (o *overrun) Name() string { return "overrun" }
func (o *overrun) Run(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
	o.runs++
	os.WriteFile(filepath.Join(job.Dir, "FAIL"), []byte(fmt.Sprint(o.runs)), 0o600)
	return adapter.Result{CostUSD: 4}, nil
}

func TestGateFixStopsAtTheRequestCap(t *testing.T) {
	e := setup(t, "")
	o := &overrun{}
	e.setAdapter(o)
	e.b.MaxRequestUSD = 5
	id := e.create("x", "lift")
	e.step()
	r := e.want(id, store.Review)
	if o.runs != 2 || !hasFlag(r, store.FlagOverBudget) {
		t.Fatalf("%d runs, flags %+v", o.runs, r.Flags)
	}
}

// errGate fails to run n times, then runs the fake gate.
type errGate struct {
	inner *fakeGate
	n     int
}

func (g *errGate) Run(ctx context.Context, s GateSpec) ([]store.GateStep, error) {
	if g.n > 0 {
		g.n--
		return nil, errors.New("the gate sandbox didn't start")
	}
	return g.inner.Run(ctx, s)
}

// A gate that can't run is a step error, retried: never a failing gate
// that costs the agent another round.
func TestGateSeamErrorRetries(t *testing.T) {
	e := setup(t, editLift)
	e.b.Gate = &errGate{inner: e.gate, n: 2}
	id := e.create("trip the pump", "lift")
	e.upload()
	for i := 0; i < 2; i++ {
		if _, err := e.b.Step(e.ctx); err == nil {
			t.Fatalf("step %d: no error", i)
		}
		e.want(id, store.Gating)
	}
	e.step()
	r := e.want(id, store.Review)
	if len(r.Rounds) != 1 || len(r.Latest().Gate) != 1 || !r.Latest().Gate[0].OK || hasFlag(r, store.FlagGateFailed) {
		t.Errorf("rounds %d gate %+v flags %+v", len(r.Rounds), r.Latest().Gate, r.Flags)
	}
}

// failApplying fails the move to applying n times.
type failApplying struct {
	store.Store
	n int
}

func (f *failApplying) Transition(id string, to store.State, fn func(*store.Request) error) (store.Request, error) {
	if to == store.Applying && f.n > 0 {
		f.n--
		return store.Request{}, errors.New("disk full")
	}
	return f.Store.Transition(id, to, fn)
}

// An approved request that gives up with its merge on main is
// apply-failed with Merge set, not failed.
func TestGiveUpApprovedAlreadyMerged(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("trip the pump", "lift")
	e.step()
	e.want(id, store.Review)
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.b.Store = &failApplying{Store: e.st, n: MaxErrors}
	for i := 0; i < MaxErrors; i++ {
		if _, err := e.b.Step(e.ctx); err == nil {
			t.Fatalf("step %d: no error", i)
		}
	}
	r := e.want(id, store.ApplyFailed)
	m, ok, _ := e.ws.Merged(e.ctx, id)
	if !ok || r.Merge != m || e.ws.merges != 1 || r.Apply == nil || r.Apply.OK {
		t.Errorf("merge %q (main %q, %v), merges %d, apply %+v", r.Merge, m, ok, e.ws.merges, r.Apply)
	}
}

// What is done before a change lands is done while main hasn't got it yet, with a git server and without one.
func TestBeforeAChangeLands(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "no git server", true: "a git server"}[remote], func(t *testing.T) {
			e, fr, _ := remoteEnv(t)
			if fr.noCI = true; !remote {
				e.b.Remote = nil
			}
			var at []string
			e.b.BeforeLanding = func(ctx context.Context) { h, _ := e.ws.Head(ctx); at = append(at, h) }
			was, _ := e.ws.Head(e.ctx)
			id := e.create("x", "lift")
			e.step()
			e.approve(id)
			for range 10 {
				if h, _ := e.ws.Head(e.ctx); h != was {
					break
				}
				e.b.Step(e.ctx) //nolint:errcheck // the remote may be asked again
			}
			if h, _ := e.ws.Head(e.ctx); h == was || !slices.Equal(at, []string{was}) {
				t.Errorf("main was %s, is %s, and it was called at %v", was, h, at)
			}
		})
	}
}
