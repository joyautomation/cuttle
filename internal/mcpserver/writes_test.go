package mcpserver

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/runnertoken"
	"github.com/joyautomation/cuttle/internal/store"
)

func TestFileRequest(t *testing.T) {
	e := setup(t)
	cs := e.connect("laptop")
	s, bad := e.call(cs, "file_request", map[string]any{"text": "Trip on SECRET level", "unit": "lift", "only_my_runner": true})
	if want := `{"id":"r-20261215-0007","only_my_runner":true,"state":"queued","unit":"lift"}`; bad || s != want {
		t.Errorf("%s, want %s", s, want)
	}
	if want := (api.CreateInput{Text: "Trip on SECRET level", Unit: "lift", Personal: true}); !reflect.DeepEqual(e.f.created, []api.CreateInput{want}) {
		t.Errorf("filed %+v", e.f.created)
	}
	if c := e.f.callers[0]; c.User != "admin" || c.From != "agent" || c.Token != "laptop" {
		t.Errorf("the caller: %+v", c)
	}
	// Filed already: the first one's id and the state it is in now.
	e.f.already = store.Working
	s, bad = e.call(cs, "file_request", map[string]any{"text": "Trip on SECRET level", "unit": "lift"})
	if want := `{"already_filed":true,"id":"r-20261215-0007","only_my_runner":false,"state":"working","unit":"lift"}`; bad || s != want {
		t.Errorf("%s, want %s", s, want)
	}
	e.f.already = ""
	// About no unit: said back as such. What can't be sent is refused by name.
	if s, bad := e.call(cs, "file_request", map[string]any{"text": "x"}); bad || !strings.Contains(s, `"unit":""`) || !strings.Contains(s, `"only_my_runner":false`) {
		t.Errorf("no unit: %s", s)
	}
	for _, extra := range []string{"attachments", "refs", "where", "by", "via", "page"} {
		if s, bad := e.call(cs, "file_request", map[string]any{"text": "x", extra: "y"}); !bad {
			t.Errorf("with %s: %s", extra, s)
		}
	}
	if s, bad := e.call(cs, "file_request", map[string]any{"unit": "lift"}); !bad {
		t.Errorf("no text: %s", s)
	}
	if len(e.f.created) != 3 {
		t.Errorf("%d filed", len(e.f.created))
	}
	if l := e.log(); !strings.Contains(l, "admin via agent (laptop): file_request r-20261215-0007: ok") || strings.Contains(l, "SECRET") {
		t.Errorf("log: %s", l)
	}
}

// asking is a card whose round 2 asks three questions; the second shows an
// agent nothing, and the third holds a key.
func asking() api.Detail {
	d := aDetail()
	d.ID, d.State = "r-20261215-0001", store.Questions
	d.Rounds[1].Questions = []string{"Which level?", "​", "Is " + aKey + " yours?"}
	return d
}

// get_request shows the questions that the card shows, with the round that asked them, also
// when a later round asked none.
func TestTheQuestionsAreTheCards(t *testing.T) {
	e := setup(t)
	cs := e.connect("laptop")
	round := func(n int, commit string, qs ...string) store.Round {
		return store.Round{N: n, Commit: commit, Questions: qs, QuestionsBackground: map[bool]string{true: "about " + commit}[len(qs) > 0]}
	}
	left := round(1, "", "How wide?")
	left.LeftOut, left.LeftOutMore = []string{"units/lift/trial.st"}, 3
	answered := []store.Answer{{Round: 1, Q: "How wide?", A: "8 m"}}
	for _, c := range []struct {
		what    string
		state   store.State
		rounds  []store.Round
		answers []store.Answer
		in      int // the round that asked; 0: no question is shown
		want    string
	}{
		{"beside the change", store.Review, []store.Round{round(1, "c1", "How wide?")}, nil, 1, "How wide?"},
		{"then a round that asked nothing", store.Review, []store.Round{round(1, "c1", "How wide?"), round(2, "c2"), round(3, "c3")}, nil, 1, "How wide?"},
		{"while that round runs", store.Working, []store.Round{round(1, "c1", "How wide?"), round(2, "")}, nil, 1, "How wide?"},
		{"once applied", store.Applied, []store.Round{round(1, "c1", "How wide?"), round(2, "c2")}, nil, 1, "How wide?"},
		{"a newer round asked", store.Review, []store.Round{round(1, "c1", "How wide?"), round(2, "c2", "Which pump?"), round(3, "c3")}, nil, 2, "Which pump?"},
		{"they wait for an answer", store.Questions, []store.Round{round(1, "c1", "How wide?"), round(2, "", "Which pump?")}, nil, 2, "Which pump?"},
		{"no change yet, and they wait", store.Questions, []store.Round{round(1, "", "How wide?")}, nil, 1, "How wide?"},
		{"a plan waits", store.Questions, []store.Round{round(1, "c1", "How wide?"), round(2, "")}, nil, 0, ""},
		{"beside an empty file", store.Questions, []store.Round{left}, nil, 1, "How wide?"},
		{"answered", store.Review, []store.Round{round(1, "", "How wide?"), round(2, "c2")}, answered, 0, ""},
		{"answered, and the next round waits", store.Queued, []store.Round{round(1, "c1", "How wide?")}, answered, 0, ""},
		{"there is no change", store.Rejected, []store.Round{round(1, "", "How wide?")}, nil, 0, ""},
		{"nobody asked", store.Review, []store.Round{round(1, "c1")}, nil, 0, ""},
		{"no round yet", store.Queued, nil, nil, 0, ""},
	} {
		e.f.detail = aDetail()
		e.f.detail.ID, e.f.detail.State, e.f.detail.Rounds, e.f.detail.Answers = "r-20261215-0001", c.state, c.rounds, c.answers
		var v requestView
		s := e.into(cs, "get_request", map[string]any{"id": e.f.detail.ID}, &v)
		if v.AskedIn != c.in || strings.Contains(s, "questions_asked_in_round") != (c.in > 0) || len(v.Questions) != min(c.in, 1) || (v.Background != nil) != (c.in > 0) {
			t.Errorf("%s: %s", c.what, s)
			continue
		}
		if c.in > 0 && (v.Questions[0].Number != 1 || !strings.Contains(v.Questions[0].Text.Text, c.want)) {
			t.Errorf("%s: %+v", c.what, v.Questions[0])
		}
		if want := c.what == "beside an empty file"; strings.Contains(s, "empty_files_left_out") != want || want && (len(v.LeftOut) != 1 || v.LeftOutMore != 3 || !strings.Contains(v.LeftOut[0].Text, "units/lift/trial.st")) {
			t.Errorf("%s: left out %+v", c.what, v.LeftOut)
		}
	}
}

// The agent answers by number, and the service gets the question's own text,
// which the agent never saw whole.
func TestAnswerQuestions(t *testing.T) {
	e := setup(t)
	cs := e.connect("laptop")
	e.f.detail = asking()
	id := e.f.detail.ID
	var v requestView
	s := e.into(cs, "get_request", map[string]any{"id": id}, &v)
	if len(v.Questions) != 3 || v.Questions[2].Number != 3 || v.Questions[1].Text != nil || strings.Contains(s, "AAAABBBB") {
		t.Fatalf("the questions: %s", s)
	}
	give := func(round int, as ...any) (string, bool) {
		var list []any
		for i := 0; i < len(as); i += 2 {
			list = append(list, map[string]any{"number": as[i], "answer": as[i+1]})
		}
		return e.call(cs, "answer_questions", map[string]any{"id": id, "round": round, "answers": list})
	}
	for name, c := range map[string]struct {
		round int
		as    []any
		want  string
	}{
		"the round before": {1, []any{1, "a", 2, "b", 3, "c"}, "round 2's, not round 1's"},
		"number 0":         {2, []any{0, "a"}, "questions 1 to 3"},
		"number 4":         {2, []any{1, "a", 4, "b"}, "questions 1 to 3"},
		"one twice":        {2, []any{1, "a", 1, "b"}, "questions 1 to 3"},
	} {
		if s, bad := give(c.round, c.as...); !bad || !strings.Contains(s, c.want) {
			t.Errorf("%s: %s", name, s)
		}
	}
	e.f.detail.State = store.Review
	if s, bad := give(2, 1, "a", 2, "b", 3, "c"); !bad || !strings.Contains(s, "asks nothing now") {
		t.Errorf("in review: %s", s)
	}
	if len(e.f.answered) != 0 {
		t.Fatalf("a refused answer reached the service: %+v", e.f.answered)
	}
	e.f.detail.State = store.Questions
	if s, bad := give(2, 3, "SECRET c", 1, "a", 2, "b"); bad || s != `{"id":"r-20261215-0001","round":2,"state":"queued"}` {
		t.Errorf("%s", s)
	}
	want := api.AnswerBody{Answers: []api.QA{{Q: "Is " + aKey + " yours?", A: "SECRET c"}, {Q: "Which level?", A: "a"}, {Q: "​", A: "b"}}}
	if !reflect.DeepEqual(e.f.answered, []api.AnswerBody{want}) {
		t.Errorf("answered %+v", e.f.answered)
	}
	if l := e.log(); !strings.Contains(l, "answer_questions "+id+": ok") || !strings.Contains(l, "answer_questions "+id+": refused: wrong_state") || strings.Contains(l, "SECRET") {
		t.Errorf("log: %s", l)
	}
}

func TestComment(t *testing.T) {
	e := setup(t)
	cs := e.connect("laptop")
	e.f.detail = asking()
	id := e.f.detail.ID
	if s, bad := e.call(cs, "comment", map[string]any{"id": id, "text": "SECRET words"}); bad || s != `{"id":"r-20261215-0001","round":2,"state":"queued"}` {
		t.Errorf("%s", s)
	}
	if !reflect.DeepEqual(e.f.commented, []api.CommentBody{{Text: "SECRET words"}}) {
		t.Errorf("commented %+v", e.f.commented)
	}
	e.f.refuse = &api.Error{Code: api.CodeWrongState, Message: "a person must comment next"}
	if s, bad := e.call(cs, "comment", map[string]any{"id": id, "text": "SECRET words"}); !bad || !strings.Contains(s, "a person must comment next") {
		t.Errorf("a refusal: %s", s)
	}
	if l := e.log(); !strings.Contains(l, "comment "+id+": ok") || !strings.Contains(l, "comment "+id+": refused: wrong_state") || strings.Contains(l, "SECRET") {
		t.Errorf("log: %s", l)
	}
}

// What an answer or a comment returns holds nothing of the card: not a word
// of others', however the card looks.
func TestWritesAnswerNoWords(t *testing.T) {
	e := setup(t)
	cs := e.connect("laptop")
	e.f.detail = hostileDetail()
	e.f.detail.State, e.f.detail.Rounds[1].N = store.Questions, 2
	for tool, args := range map[string]map[string]any{
		"file_request": {"text": "x"},
		"answer_questions": {"id": e.f.detail.ID, "round": 2, "answers": []any{
			map[string]any{"number": 1, "answer": "a"}, map[string]any{"number": 2, "answer": "b"}}},
		"comment": {"id": e.f.detail.ID, "text": "x"},
	} {
		if s, bad := e.call(cs, tool, args); bad || strings.Contains(s, "EVIL") {
			t.Errorf("%s: %s", tool, s)
		}
	}
}

// Ten calls that write a minute for a token, refused ones too; reading goes on.
func TestWritesAMinute(t *testing.T) {
	e := setup(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	e.s.now = func() time.Time { return now }
	cs, other := e.connect("laptop"), e.connect("desk")
	e.f.refuse = &api.Error{Code: api.CodeWrongState, Message: "no"}
	file := func(cs *mcp.ClientSession) (string, bool) {
		return e.call(cs, "file_request", map[string]any{"text": "x"})
	}
	for range 5 {
		file(cs)
	}
	e.f.refuse = nil
	for i := range 5 {
		if s, bad := file(cs); bad {
			t.Fatalf("write %d: %s", 6+i, s)
		}
	}
	for _, tool := range []string{"file_request", "comment", "answer_questions"} {
		args := map[string]map[string]any{"file_request": {"text": "x"}, "comment": {"id": "r-1", "text": "x"}, "answer_questions": {"id": "r-1", "round": 1, "answers": []any{}}}[tool]
		if s, bad := e.call(cs, tool, args); !bad || !strings.Contains(s, "over 10 calls that write a minute") {
			t.Errorf("%s, the 11th: %s", tool, s)
		}
	}
	if len(e.f.created) != 10 {
		t.Errorf("%d reached the service", len(e.f.created))
	}
	if s, bad := e.call(cs, "get_system", nil); bad {
		t.Errorf("a read: %s", s)
	}
	if s, bad := file(other); bad {
		t.Errorf("another token: %s", s)
	}
	now = now.Add(time.Minute)
	if s, bad := file(cs); bad {
		t.Errorf("a minute later: %s", s)
	}
}

// The log names the request or the unit a call was about, and nothing that
// couldn't be one: an id is the caller's text.
func TestLogNamesItsSubject(t *testing.T) {
	e := setup(t)
	cs := e.connect("laptop")
	e.f.detail = asking()
	id := e.f.detail.ID
	e.call(cs, "get_request", map[string]any{"id": id})
	e.call(cs, "read_program", map[string]any{"unit": "lift"})
	for i, evil := range []string{"x\nFAKE LINE", "FAKE", "fake words", strings.Repeat("f", 64)} {
		e.call(cs, "get_request", map[string]any{"id": evil})
		e.call(cs, "read_tags", map[string]any{"unit": evil, "tags": []string{"*"}})
		e.call(cs, "comment", map[string]any{"id": evil, "text": fmt.Sprint(i)})
	}
	l := e.log()
	for _, want := range []string{"get_request " + id + ": ok", "read_program lift: ok", "get_request: refused: not_found"} {
		if !strings.Contains(l, want) {
			t.Errorf("no %q in\n%s", want, l)
		}
	}
	if strings.Contains(strings.ToLower(l), "fake") || strings.Contains(l, "ffff") || strings.Count(l, "\n") != 13 {
		t.Errorf("log:\n%s", l)
	}
}

// A key can have a unit's name's shape: one given as a unit or an id is not
// in the log.
func TestLogHoldsNoKey(t *testing.T) {
	e := setup(t)
	cs := e.connect("laptop")
	key := "sk-ant-api03-" + strings.Repeat("a", 28)
	if !runnertoken.ValidName(key) {
		t.Fatal("it has no name's shape: the test shows nothing")
	}
	e.f.refuse = &api.Error{Code: api.CodeValidation, Message: "no such unit is running"}
	e.call(cs, "file_request", map[string]any{"text": "x", "unit": key})
	e.call(cs, "get_request", map[string]any{"id": key})
	e.call(cs, "read_tags", map[string]any{"unit": key, "tags": []string{"*"}})
	l := e.log()
	for _, want := range []string{"file_request: refused: validation", "get_request: refused: not_found", "read_tags: ok"} {
		if !strings.Contains(l, want) {
			t.Errorf("no %q in\n%s", want, l)
		}
	}
	if strings.Contains(l, "sk-ant") || strings.Contains(l, "aaaa") {
		t.Errorf("log:\n%s", l)
	}
}

// A question too big for one answer is cut, never left out: answering needs its
// number.
func TestGetRequestKeepsEveryQuestion(t *testing.T) {
	e := setup(t)
	cs := e.connect("laptop")
	e.f.detail = asking()
	id := e.f.detail.ID
	for name, qs := range map[string][]string{
		"one":   {strings.Repeat("<a>&", 4000)},
		"two":   {strings.Repeat("<a>&", 4000), "Short?"},
		"fifty": slices.Repeat([]string{strings.Repeat("<", 2000)}, 50),
	} {
		e.f.detail.Rounds[1].Questions = qs
		// A long request text takes its room first, and leaves the questions theirs.
		e.f.detail.Text = strings.Repeat("<", 20000)
		var v requestView
		s := e.into(cs, "get_request", map[string]any{"id": id}, &v)
		if len(v.Questions) != len(qs) || !v.Truncated || v.Questions[0].Text == nil || v.Questions[len(qs)-1].Text == nil || len(s) > maxResult {
			t.Errorf("%s: %d of %d questions, truncated %v, %d bytes", name, len(v.Questions), len(qs), v.Truncated, len(s))
		}
	}
	// Also when a later round asked nothing: the room is for the round that did.
	rs := e.f.detail.Rounds
	rs[1].Questions, rs[1].Commit = []string{strings.Repeat("why ", 300)}, "c2"
	e.f.detail.Rounds, e.f.detail.State = append(rs, store.Round{N: 3, Commit: "c3"}), store.Review
	var v requestView
	e.into(cs, "get_request", map[string]any{"id": id}, &v)
	if v.AskedIn != 2 || len(v.Questions) != 1 || v.Questions[0].Text == nil || !strings.Contains(v.Questions[0].Text.Text, strings.TrimSpace(rs[1].Questions[0])) {
		t.Errorf("the questions of the round before: %+v", v.Questions)
	}
}

// Two questions of the same words are told apart by their numbers, in whatever
// order the answers come. Words that differ by space at the ends are the same.
func TestAnswerTwoOfTheSameWords(t *testing.T) {
	for _, q := range [][2]string{{"Latch?", "Latch?"}, {"Latch?\u00a0", "Latch?"}} {
		e := setup(t)
		cs := e.connect("laptop")
		e.f.detail = asking()
		e.f.detail.Rounds[1].Questions = q[:]
		s, bad := e.call(cs, "answer_questions", map[string]any{"id": e.f.detail.ID, "round": 2, "answers": []any{
			map[string]any{"number": 2, "answer": "second"}, map[string]any{"number": 1, "answer": "first"}}})
		if want := []api.QA{{Q: q[0], A: "first"}, {Q: q[1], A: "second"}}; bad || len(e.f.answered) != 1 || !slices.Equal(e.f.answered[0].Answers, want) {
			t.Errorf("%q: %s: %+v", q, s, e.f.answered)
		}
	}
}
