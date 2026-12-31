package builder

import (
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

// dropAnswered gives a request in review whose round 2 asked, was answered and was then dropped, as the
// runner failed after it: its answers stay. The next comment's round changes a file and asks beside that.
func dropAnswered(t *testing.T) (*env, string) {
	t.Helper()
	e := setup(t, `if echo "$BRIEF" | grep -q "and the alarm"; then date +%N > units/lift/programs/c.st; printf -- 'About the alarm.\n\n- How loud?\n' > QUESTIONS.md
elif echo "$BRIEF" | grep -q "more please"; then printf -- 'About the file.\n\n- Which one?\n' > QUESTIONS.md
else `+strings.ReplaceAll(editLift, "\n", "; ")+` fi
`)
	id := e.create("x", "lift")
	e.step()
	e.comment(id, "more please")
	e.step()
	e.want(id, store.Questions)
	if _, err := e.st.Transition(id, store.Queued, store.From(store.Questions, func(r *store.Request) error {
		r.Answers = append(r.Answers, store.Answer{Round: 2, Q: r.Latest().Questions[0], A: "the first"})
		r.NextRound = store.RoundAnswers
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	l, err := e.run.take(e.ctx)
	if err != nil || l == nil {
		t.Fatal(err)
	}
	e.fetch(l)
	e.upload1(l, upBody(t, nil, runnerapi.Result{Error: "claude exited with status 1"}))
	e.steps()
	if r := e.want(id, store.Review); len(r.Rounds) != 1 || len(r.Answers) != 1 {
		t.Fatalf("%d rounds, answers %+v", len(r.Rounds), r.Answers)
	}
	return e, id
}

// The next round must not get the number of the one that was dropped, or the old answers would count as
// those to what it asks beside its change, and nobody would be shown those questions.
func TestTheNumberOfAnAnsweredRoundIsNotGivenAgain(t *testing.T) {
	e, id := dropAnswered(t)
	e.comment(id, "and the alarm")
	e.step()
	r := e.want(id, store.Review)
	x := r.Latest()
	if !slices.Equal(x.Questions, []string{"How loud?"}) || x.Commit == "" {
		t.Fatalf("the round: %+v", x)
	}
	if x.N != 3 {
		t.Errorf("it is round %d, and the answer is to round %d", x.N, r.Answers[0].Round)
	}
	if a := AskedBeside(r, x.N); a == nil || a.N != x.N {
		t.Errorf("nobody is shown what it asked: %+v", a)
	}

	// The brief of the round after it has the questions, and doesn't put the old answer with them.
	e.comment(id, "not loud")
	l, err := e.run.take(e.ctx)
	if err != nil || l == nil {
		t.Fatal(err)
	}
	brief := e.briefOf(id)
	answers, rest, _ := strings.Cut(brief[strings.Index(brief, "## Your questions and the answers"):], "## Review comments")
	if l.Round != 4 || strings.Contains(answers, "About the alarm") || !strings.Contains(rest, "What you asked in round 3 beside your change") || !strings.Contains(rest, "How loud?") {
		t.Errorf("round %d, the brief:\n%s", l.Round, brief)
	}
}

// Numbers that were left out stay left out: for the round after failed checks, and for Cuttle's own when
// main moved before the approval.
func TestRoundNumbersGoOnAfterAGap(t *testing.T) {
	e, id := dropAnswered(t)
	e.gate.says = func(s GateSpec) []store.GateStep {
		return []store.GateStep{{Unit: "lift", Step: store.StepCheck, OK: s.Round != 3, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}}
	}
	e.comment(id, "and the alarm")
	e.step() // the runner's, with the round after the failed checks on the same lease
	e.steps()
	e.want(id, store.Review)
	e.ws.commitOnMain(map[string]string{"units/overview/hmi/src/page.svelte": "<p/>\n"})
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.steps()
	var got []int
	r := e.want(id, store.Applied)
	for _, x := range r.Rounds {
		got = append(got, x.N)
	}
	if !slices.Equal(got, []int{1, 3, 4, 5}) || r.Rounds[2].Kind != store.RoundGate || r.Rounds[3].Kind != store.RoundRebase {
		t.Errorf("rounds %v: %+v", got, r.Rounds)
	}
}
