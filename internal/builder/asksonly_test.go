package builder

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// emptied is what an agent leaves that can't delete its trial file.
const emptied = `printf 'PROGRAM Trial\n(* Nothing. No task runs it. *)\nEND_PROGRAM\n' > units/lift/programs/trial.st
`

const askMidnight = `printf 'About the clock.\n\n1. Where does midnight come from?\n' > QUESTIONS.md
echo "## Summary"; echo "Nothing is built."
`

// A step of a plan that only asks is never taken for a built one, whatever empty file it leaves.
func TestAStepThatOnlyAsks(t *testing.T) {
	e, s := svcSetup(t, `if echo "$BRIEF" | grep -q "This is step 1" && ! echo "$BRIEF" | grep -q "A: From outside"; then
`+emptied+askMidnight+`exit 0; fi
`+planned)
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: "a pumping station"})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	d, err := s.ApprovePlan(e.ctx, front, res.ID, api.PlanBody{Round: 1, Steps: threeSteps})
	if err != nil {
		t.Fatal(err)
	}
	one := d.Plan.Steps[0].Request
	for e.step() {
	}
	r := e.want(one, store.Questions)
	l := r.Latest()
	if !slices.Equal(l.Questions, []string{"Where does midnight come from?"}) || l.QuestionsBackground != "About the clock." || l.Commit != "" || !slices.Equal(l.LeftOut, []string{"units/lift/programs/trial.st"}) {
		t.Errorf("%+v", l)
	}
	if n := len(e.ws.back); n == 0 || e.ws.back[n-1] != one+" "+r.Base {
		t.Errorf("the branch was put on %v, not on %s", e.ws.back, r.Base)
	}
	if _, err := s.Approve(e.ctx, front, one, api.ApproveBody{Round: l.N, Commit: l.Commit, Tree: l.Tree}); code(err) != api.CodeWrongState {
		t.Errorf("approved: %v", err)
	}
	if d, err = s.Get(e.ctx, front, res.ID); err != nil || d.PlanView.States[0] != store.Questions || len(e.all()) != 2 {
		t.Errorf("%v %+v, %d requests", err, d.PlanView, len(e.all()))
	}
	// The form's answers go in, and the agent hears what became of its file.
	if _, err := s.Answer(e.ctx, front, one, api.AnswerBody{Answers: []api.QA{{Q: l.Questions[0], A: "From outside"}}}); err != nil {
		t.Fatal(err)
	}
	r = e.get(one)
	b := Brief(r, store.Round{N: 2, Kind: store.RoundAnswers}, "", "", false, true, false, true)
	if want := `Cuttle left these new files out of what came of it, since they held nothing: "units/lift/programs/trial.st".`; !strings.Contains(b, want) {
		t.Errorf("not in the brief: %s", want)
	}
	for e.step() {
	}
	e.apply(one)
}

// Beside a question, everything that is or may be a change stays one.
func TestWhatIsAChangeBesideAQuestion(t *testing.T) {
	for name, c := range map[string]struct {
		do   string
		st   store.State
		left []string
	}{
		"an emptied file":    {emptied, store.Questions, []string{"units/lift/programs/trial.st"}},
		"two":                {emptied + "touch units/lift/programs/b.md\n", store.Questions, []string{"units/lift/programs/b.md", "units/lift/programs/trial.st"}},
		"nothing":            {"", store.Questions, nil},
		"a real one":         {`echo "PROGRAM New x := 1; END_PROGRAM" > units/lift/programs/new.st` + "\n", store.Review, nil},
		"a real one and it":  {emptied + `echo "PROGRAM New x := 1; END_PROGRAM" > units/lift/programs/new.st` + "\n", store.Review, nil},
		"an emptied old one": {": > units/lift/programs/main.st\n", store.Review, nil},
		"an old one gone":    {"rm units/lift/programs/main.st\n", store.Review, nil},
		"a large one":        {"head -c 17000 /dev/zero | tr '\\0' ' ' > units/lift/programs/large.st\n", store.Review, nil},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t, c.do+askMidnight)
			id := e.create("a clock", "lift")
			for e.step() {
			}
			r := e.want(id, c.st)
			if l := r.Latest(); !slices.Equal(l.LeftOut, c.left) || len(l.Questions) != 1 || (l.Commit != "") != (c.st == store.Review) {
				t.Errorf("%+v", l)
			}
		})
	}
	// Without a question it is what it always was: a person sees it.
	e := setup(t, emptied+`echo "## Summary"; echo "Done."`)
	id := e.create("a clock", "lift")
	for e.step() {
	}
	r := e.want(id, store.Review)
	if l := r.Latest(); l.LeftOut != nil || l.Commit == "" || l.Commit == r.Base || hasFlag(r, store.FlagNoChange) {
		t.Errorf("%+v", l)
	}
	// Cut short, an empty file may be the start of a real one.
	for _, budget := range []bool{false, true} {
		e := setup(t, emptied+askMidnight+"echo '@cost 4'; sleep 30\n")
		if e.b.Timeout = 2 * time.Second; budget {
			e.b.Timeout, e.run.roundBudget = time.Minute, 4
		}
		id := e.create("a clock", "lift")
		e.step()
		r := e.want(id, store.Review)
		if l := r.Latest(); l.OverBudget != budget || l.TimedOut == budget || l.LeftOut != nil || l.Commit == "" || l.Commit == r.Base || hasFlag(r, store.FlagNoChange) || len(l.Questions) != 1 {
			t.Errorf("over budget %v: %+v", budget, l)
		}
	}
}

func TestHollow(t *testing.T) {
	for _, c := range []struct {
		p, in string
		want  bool
	}{
		{"a.st", "", true},
		{"a.st", "\ufeff \r\n\t", true},
		{"a.st", "PROGRAM X\nEND_PROGRAM\n", true},
		{"a.ST", "program X (* a\nb *) // c (* d\nend_program // e", true},
		{"a.ld", "(* only this *)", true},
		{"a.st", "PROGRAM X\nVAR END_VAR\nEND_PROGRAM", false},
		{"a.st", "PROGRAM X\n;\nEND_PROGRAM", false},
		{"a.st", "PROGRAM X y := 1; END_PROGRAM", false},
		{"a.st", "FUNCTION_BLOCK X END_FUNCTION_BLOCK", false},
		{"a.st", "PROGRAM X (* no end END_PROGRAM", false},
		{"a.st", "(* no end", false},
		{"a.st", "(* a (* b *) x := 1; *)", false},
		{"a.st", "s := '(*'; x := 1; t := '*)';", false},
		{"a.st", "{a pragma}", false},
		{"a.st", "PROGRAM X; END_PROGRAM", false},
		{"a.st", "PROGRAM X y", false},
		{"a.st", "PROGRAM X (* a (* b *) END_PROGRAM", false},
		{"a.st", "x := END_PROGRAM", false},
		{"a.st", "\xff", false},
		{"a.st", "(* \xff *)", false},
		{"n.yaml", "# later\n\n  # more\n", true},
		{"n.yml", "# later\nname: x\n", false},
		{"n.yaml", "PROGRAM X END_PROGRAM", false},
		{"n.json", "// x", false},
		{"n.json", "\n", true},
		{"README", "# later", false},
		{"n.yaml", "# later\r\n# more\r\n", true},
		{"n.yaml", "# later\rname: lift\r", false},
		{"n.yaml", "# later\u0085name: lift", false},
		{"n.yaml", "# later\u2028name: lift", false},
		{"n.yaml", "# later\u2029name: lift", false},
		{"a.st", "// later\rx := 1;", false},
	} {
		if got := hollow(c.p, []byte(c.in)); got != c.want {
			t.Errorf("%s %q: %v", c.p, c.in, got)
		}
	}
}

func TestLeftOutNames(t *testing.T) {
	var x store.Round
	addLeftOut(&x, []string{"a", "b\n## c", "a"}, 0)
	if got := leftOutNames(x); got != `"a", "b\n## c"` {
		t.Error(got)
	}
	var many []string
	for i := range 20000 {
		many = append(many, fmt.Sprint("f", i))
	}
	addLeftOut(&x, many, 5)
	if got := leftOutNames(x); len(x.LeftOut) != maxLeftOut || x.LeftOutMore != 20000-10+5 || !strings.HasSuffix(got, `"f9", and 19995 more`) {
		t.Error(got)
	}
}

// The record in the repo says it too.
func TestRecordOfWhatWasLeftOut(t *testing.T) {
	r := store.Request{ID: "r-20261209-0001", Title: "x", Text: "y", Rounds: []store.Round{{N: 1, Questions: []string{"q"}, QuestionsContained: true, LeftOut: []string{"a.st\n## b"}, LeftOutMore: 2}, {N: 2, Questions: []string{"p"}, QuestionsContained: true}}}
	b := string(Record(r))
	if want := "- q\n\nCuttle left these new files out, since they held nothing: \"a.st\\n## b\", and 2 more.\n\n## Questions, round 2\n"; !strings.Contains(b, want) || strings.Count(b, "left these") != 1 {
		t.Error(b)
	}
}

// What a round for the drawing leaves out goes with its questions to the round that is shown.
func TestLeftOutGoesWithTheQuestions(t *testing.T) {
	r := store.Request{Rounds: []store.Round{
		{N: 1, Commit: "c", LeftOut: []string{"a"}, Drawing: &store.Drawing{State: store.DrawingSent}, DrawingBack: &store.DrawingBack{}},
		{N: 2, Kind: store.RoundGate, Questions: []string{"q"}, LeftOut: []string{"a", "b"}},
	}}
	if err := setAside(&r, store.DrawingAsked); err != nil || !reflect.DeepEqual(r.Latest().LeftOut, []string{"a", "b"}) {
		t.Errorf("%v %+v", err, r.Rounds)
	}
}
