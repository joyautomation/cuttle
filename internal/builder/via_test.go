package builder

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

// What an agent files, answers and comments on.

func agentOf(who, token string) api.Caller {
	return api.Caller{User: who, From: authz.Agent, Token: token}
}

// asks is a runner's script that asks two questions, then edits.
const asks = `if echo "$BRIEF" | grep -q "A: latch it"; then
` + editLift + `else
printf -- '- Latch the trip?\n- Which tag?\n' > QUESTIONS.md
echo "## Summary"; echo "Asked."
fi
`

func viaSetup(t *testing.T, script string) (*env, *Service) {
	e, s := svcSetup(t, script)
	s.Running = func() map[string]string { return map[string]string{"lift": "c1", "stopped": ""} }
	return e, s
}

func TestAgentFiles(t *testing.T) {
	e, s := viaSetup(t, editLift)
	x := 3
	res, err := s.Create(e.ctx, agent, api.CreateInput{Text: "Trip on high level\nplease", Unit: "lift", Personal: true,
		Where: api.WhereInput{Page: "/evil", Element: "evil", File: "evil", Query: "evil", X: &x}})
	if err != nil {
		t.Fatal(err)
	}
	r := e.get(res.ID)
	if r.By != "admin" || r.Via != "laptop" || r.AgentRounds != 1 || !r.Personal || r.Title != "Trip on high level" || r.Service != "" ||
		!reflect.DeepEqual(r.Where, store.Where{Instance: "dev-1", Unit: "lift", Page: "/"}) {
		t.Errorf("filed: %+v", r)
	}
	l, err := s.List(e.ctx, front, api.ListQuery{})
	if err != nil || l.Requests[0].Via != "laptop" || l.Requests[0].By != "admin" {
		t.Errorf("the list: %+v %v", l.Requests, err)
	}
	// About no single unit, as from the front page.
	if res, err = s.Create(e.ctx, agent, api.CreateInput{Text: "x"}); err != nil || e.get(res.ID).Where.Unit != "" {
		t.Errorf("no unit: %v", err)
	}
	// By hand: no mark.
	if res, err = s.Create(e.ctx, front, api.CreateInput{Text: "x"}); err != nil || e.get(res.ID).Via != "" || e.get(res.ID).AgentRounds != 0 {
		t.Errorf("by hand: %+v %v", e.get(res.ID), err)
	}

	filed := len(l.Requests) + 2
	for name, c := range map[string]struct {
		c  api.Caller
		in api.CreateInput
	}{
		"a unit that isn't there":   {agent, api.CreateInput{Text: "x", Unit: "booster"}},
		"a unit with no commit":     {agent, api.CreateInput{Text: "x", Unit: "stopped"}},
		"a unit's name in capitals": {agent, api.CreateInput{Text: "x", Unit: "Lift"}},
		"an attachment":             {agent, api.CreateInput{Text: "x", Attachments: []api.Upload{{Name: "a.txt", Mime: "text/plain", Kind: store.Upload, Body: strings.NewReader("x")}}}},
		"a ref":                     {agent, api.CreateInput{Text: "x", Refs: []store.Ref{{Kind: store.RefReefGap, ID: "g"}}}},
		"no text":                   {agent, api.CreateInput{Text: " \n"}},
		"a text that would be cut":  {agent, api.CreateInput{Text: strings.Repeat("é", maxRequestText+1)}},
		"the front names a unit":    {front, api.CreateInput{Text: "x", Unit: "lift"}},
		"a unit page names one":     {api.Caller{User: "admin", From: authz.Unit, Unit: "lift"}, api.CreateInput{Text: "x", Unit: "lift"}},
		"a service names one":       {reef, api.CreateInput{Text: "x", Unit: "lift", Refs: []store.Ref{{Kind: store.RefReefGap, ID: "g"}}}},
	} {
		if _, err := s.Create(e.ctx, c.c, c.in); code(err) != api.CodeValidation {
			t.Errorf("%s: %v", name, err)
		}
	}
	s.Running = nil
	if _, err := s.Create(e.ctx, agent, api.CreateInput{Text: "x", Unit: "lift"}); code(err) != api.CodeValidation {
		t.Errorf("with the running units unknown: %v", err)
	}
	if all, _ := e.st.List(); len(all) != filed {
		t.Errorf("%d filed, want %d", len(all), filed)
	}
	// The longest text is taken whole. A person's is still cut, as before.
	if res, err = s.Create(e.ctx, agent, api.CreateInput{Text: strings.Repeat("é", maxRequestText)}); err != nil || len([]rune(e.get(res.ID).Text)) != maxRequestText {
		t.Errorf("the longest text: %v", err)
	}
	if _, err := s.Create(e.ctx, front, api.CreateInput{Text: strings.Repeat("é", maxRequestText+1)}); err != nil {
		t.Errorf("a person's long text: %v", err)
	}
}

// Ten open at once and twenty a day, for a person, over all their tokens,
// and across a restart. What they file by hand isn't counted, and neither is
// another person's agent or a service with the person's name.
func TestAgentFilingLimits(t *testing.T) {
	e, s := viaSetup(t, editLift)
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(12 * time.Hour) // the store stamps with the real clock
	s.Now = func() time.Time { return now }
	var n atomic.Int32
	file := func(c api.Caller) (string, error) {
		in := api.CreateInput{Text: fmt.Sprint("x", n.Add(1))} // each its own: the same one again files nothing
		if c.From == authz.Service {
			in.Refs = []store.Ref{{Kind: store.RefReefGap, ID: "g"}}
		}
		res, err := s.Create(e.ctx, c, in)
		return res.ID, err
	}
	for range 3 {
		if _, err := file(front); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	var ids []string
	var wg sync.WaitGroup
	for i := range 15 { // at once, from two tokens
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := file(agentOf("admin", []string{"laptop", "desk"}[i%2]))
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				ids = append(ids, id)
			} else if code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "10 open requests") {
				t.Errorf("%v", err)
			}
		}()
	}
	wg.Wait()
	if len(ids) != 10 {
		t.Fatalf("%d filed at once, want 10", len(ids))
	}
	s.filers = nil // a restart
	if _, err := file(agentOf("admin", "new")); code(err) != api.CodeWrongState {
		t.Errorf("a new token after a restart: %v", err)
	}
	for name, c := range map[string]api.Caller{"by hand": front, "another person's agent": agentOf("bob", "laptop"), "a service of that name": {From: authz.Service, Service: "admin"}} {
		if _, err := file(c); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// An ended one gives its place back, but not its count for the day.
	for i := range 10 {
		if _, err := e.st.Transition(ids[i], store.Rejected, nil); err != nil {
			t.Fatal(err)
		}
		id, err := file(agent)
		if err != nil {
			t.Fatalf("request %d of the day: %v", 11+i, err)
		}
		ids = append(ids, id)
	}
	if _, err := e.st.Transition(ids[10], store.Rejected, nil); err != nil {
		t.Fatal(err)
	}
	for _, restart := range []bool{false, true} {
		if restart {
			s.filers = nil
		}
		if _, err := file(agent); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "20 requests today") {
			t.Errorf("the 21st of the day, restart %v: %v", restart, err)
		}
	}
	now = now.Add(13 * time.Hour)
	if _, err := file(agent); err != nil {
		t.Errorf("the next day: %v", err)
	}
}

// The same words for the same unit, filed again by the same person's agents
// within ten minutes while the first is open, give the first's id: a client
// that gave up on a call repeats it.
func TestAgentFilesTheSameAgain(t *testing.T) {
	e, s := viaSetup(t, editLift)
	// Noon UTC: the clock moves by minutes below, and the count of requests
	// filed today starts again at 0 on a new UTC day.
	noon := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return noon }
	in := api.CreateInput{Text: "Trip on high level", Unit: "lift"}
	first, err := s.Create(e.ctx, agent, in)
	if err != nil || first.Already != "" {
		t.Fatalf("%+v %v", first, err)
	}
	was := e.get(first.ID)
	same := func(name string, c api.Caller, in api.CreateInput, want bool) string {
		t.Helper()
		res, err := s.Create(e.ctx, c, in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := res.ID == first.ID; got != want || got != (res.Already != "") {
			t.Errorf("%s: %+v, want the first (%s): %v", name, res, first.ID, want)
		}
		return res.ID
	}
	at := func(d time.Duration) { s.Now = func() time.Time { return was.CreatedAt.Add(d) } }
	at(refileTime - time.Second)
	same("again", agent, in, true)
	same("by another token", agentOf("admin", "desk"), in, true)
	same("with space around it", agent, api.CreateInput{Text: " Trip on high level\r\n", Unit: "lift"}, true)
	s.filers = nil
	same("after a restart", agent, in, true)
	at(-time.Minute)
	same("after the clock was set back", agent, in, true)
	if r := e.get(first.ID); !reflect.DeepEqual(r, was) {
		t.Errorf("the first changed: %+v", r)
	}
	if x := s.filers[filer{agentOf: "admin"}]; x.n != 1 || len(x.open) != 1 {
		t.Errorf("counted again: %+v", x)
	}

	at(0)
	same("other words", agent, api.CreateInput{Text: "Trip on low level", Unit: "lift"}, false)
	same("no unit", agent, api.CreateInput{Text: in.Text}, false)
	same("for one's own runner only", agent, api.CreateInput{Text: in.Text, Unit: "lift", Personal: true}, false)
	same("another person's agent", agentOf("bob", "laptop"), in, false)
	same("by hand", front, api.CreateInput{Text: in.Text}, false)
	// By hand, twice is two.
	if a, b := same("by hand", front, api.CreateInput{Text: in.Text}, false), same("by hand", front, api.CreateInput{Text: in.Text}, false); a == b {
		t.Errorf("a person's second was not filed: %s", a)
	}

	// The tenth open one again is not "too many": it is filed already.
	for i := range MaxAgentOpen - 4 {
		same("another", agent, api.CreateInput{Text: fmt.Sprint("another ", i)}, false)
	}
	if _, err := s.Create(e.ctx, agent, api.CreateInput{Text: "one too many"}); code(err) != api.CodeWrongState {
		t.Errorf("the limit: %v", err)
	}
	same("at the limit", agent, in, true)

	// Its state is said as it is now. Ended, it stands in for nothing.
	if _, err := e.st.Transition(first.ID, store.Working, nil); err != nil {
		t.Fatal(err)
	}
	if res, err := s.Create(e.ctx, agent, in); err != nil || res.ID != first.ID || res.Already != store.Working {
		t.Errorf("while worked: %+v %v", res, err)
	}
	if _, err := e.st.Transition(first.ID, store.Failed, nil); err != nil {
		t.Fatal(err)
	}
	same("after it ended", agent, in, false)
}

// Ten minutes on, the same words are a new request.
func TestAgentFilesAgainLater(t *testing.T) {
	e, s := viaSetup(t, editLift)
	in := api.CreateInput{Text: "Trip on high level", Unit: "lift"}
	first, err := s.Create(e.ctx, agent, in)
	if err != nil {
		t.Fatal(err)
	}
	s.Now = func() time.Time { return e.get(first.ID).CreatedAt.Add(refileTime) }
	if res, err := s.Create(e.ctx, agent, in); err != nil || res.ID == first.ID || res.Already != "" {
		t.Errorf("%+v %v", res, err)
	}
}

// A key-shaped string from an agent is refused wherever it puts words, the
// error doesn't repeat it, and nothing is kept. By hand it is taken, as before.
func TestAgentsKeysAreRefused(t *testing.T) {
	e, s := viaSetup(t, editLift)
	key := fakeKeys["anthropic"]
	texts := map[string]string{
		"split by a joiner":  key[:12] + "\u200d" + key[12:],
		"split by a filler":  key[:12] + "\u3164" + key[12:],
		"a key's END":        "c2VjcmV0c2VjcmV0\n" + pemE,
		"a lower-case END":   "c2VjcmV0c2VjcmV0\n" + strings.ToLower(pemE),
		"over two lines":     "use " + key[:15] + "\n" + key[15:],
		"in its second line": "Trip on high level\nuse " + key,
	}
	for name, k := range fakeKeys {
		texts[name] = "use " + k + " here"
	}
	refused := func(name string, err error) {
		t.Helper()
		if code(err) != api.CodeValidation || !strings.Contains(err.Error(), "shaped like a key") {
			t.Errorf("%s: %v", name, err)
		} else if strings.Contains(err.Error(), "sk-ant") || strings.Contains(err.Error(), "cuttle_") || strings.Contains(err.Error(), "c2Vj") || strings.Contains(err.Error(), "BEGIN") {
			t.Errorf("%s: the error repeats it: %v", name, err)
		}
	}
	mk := func(to store.State) string {
		id, err := e.st.NewID()
		if err != nil {
			t.Fatal(err)
		}
		r := store.Request{ID: id, Title: "t", Text: "t", By: "admin", State: store.Queued}
		if err := e.st.Create(r); err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.Transition(id, store.Working, func(r *store.Request) error {
			r.Rounds = append(r.Rounds, store.Round{N: 1, Questions: []string{"Which?"}})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if to == store.Review {
			if _, err := e.st.Transition(id, store.Gating, nil); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := e.st.Transition(id, to, nil); err != nil {
			t.Fatal(err)
		}
		return id
	}
	asked, inReview := mk(store.Questions), mk(store.Review)
	answer := func(c api.Caller, a string) error {
		_, err := s.Answer(e.ctx, c, asked, api.AnswerBody{Answers: []api.QA{{Q: "Which?", A: a}}})
		return err
	}
	comment := func(c api.Caller, a string) error {
		_, err := s.Comment(e.ctx, c, inReview, api.CommentBody{Text: a})
		return err
	}
	for name, text := range texts {
		_, err := s.Create(e.ctx, agent, api.CreateInput{Text: text})
		refused("file, "+name, err)
		refused("answer, "+name, answer(agent, text))
		refused("comment, "+name, comment(agent, text))
	}
	all, err := e.st.List()
	if err != nil || len(all) != 2 {
		t.Errorf("%d requests, want the two: %v", len(all), err)
	}
	for _, r := range all {
		if r.AgentRounds != 0 || len(r.Answers)+len(r.Comments) != 0 || r.State == store.Queued {
			t.Errorf("kept: %+v", r)
		}
	}
	// A word that only names a key's kind passes, and so does a key by hand.
	if _, err := s.Create(e.ctx, agent, api.CreateInput{Text: "Read the sk-ant key and the Bearer <token> from the file"}); err != nil {
		t.Errorf("no key: %v", err)
	}
	if _, err := s.Create(e.ctx, front, api.CreateInput{Text: texts["anthropic"]}); err != nil {
		t.Errorf("by hand: %v", err)
	}
	if err := answer(front, texts["anthropic"]); err != nil {
		t.Errorf("answered by hand: %v", err)
	}
	if err := comment(front, texts["anthropic"]); err != nil {
		t.Errorf("commented by hand: %v", err)
	}
}

// What an agent files holds no character that shows nothing: the card couldn't
// show it, and the runner's agent would read it.
func TestAgentsHiddenCharactersGo(t *testing.T) {
	e, s := viaSetup(t, editLift)
	res, err := s.Create(e.ctx, agent, api.CreateInput{Text: "Trip\U000e0041\ufe01\u200d\u3164 on\thigh\nlevel"})
	if err != nil {
		t.Fatal(err)
	}
	if r := e.get(res.ID); r.Text != "Trip on\thigh\nlevel" {
		t.Errorf("%q", r.Text)
	}
}

// An agent answers every question, or none is taken.
// No screens of nothing above an agent's last line: blank lines in a row are
// one, also those that hold only space. A person's stay.
func TestAgentsBlankLinesAreOne(t *testing.T) {
	e, s := viaSetup(t, editLift)
	for _, x := range []struct{ name, text, want string }{
		{"500", "Trip on high" + strings.Repeat("\n", 501) + "and set it to 99", "Trip on high\n\nand set it to 99"},
		{"with space", "a\n \t\n\u00a0\u3000\n\u2800\nb", "a\n\nb"},
		{"CR LF", "a\r\n\r\n\r\nb", "a\n\nb"},
		{"three newlines", "a\n\n\nb", "a\n\nb"},
		{"more than once", "a\n\n\nb\n\n\n\nc", "a\n\nb\n\nc"},
		{"one blank line, a list and its indents", "a\n\n  - b\n  - c\nd", "a\n\n  - b\n  - c\nd"},
		{"an indent after them", "a\n\n\n  b", "a\n\n  b"},
	} {
		res, err := s.Create(e.ctx, agent, api.CreateInput{Text: x.text})
		if err != nil {
			t.Fatal(err)
		}
		if r := e.get(res.ID); r.Text != x.want {
			t.Errorf("%s: %q, want %q", x.name, r.Text, x.want)
		}
	}
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: "a\n\n\n\nb"})
	if err != nil {
		t.Fatal(err)
	}
	if r := e.get(res.ID); r.Text != "a\n\n\n\nb" {
		t.Errorf("by hand: %q", r.Text)
	}
}

func TestAgentAnswers(t *testing.T) {
	e, s := viaSetup(t, asks)
	res, err := s.Create(e.ctx, agent, api.CreateInput{Text: "make it safer"})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(res.ID, store.Questions)
	latch, tag := api.QA{Q: "Latch the trip?", A: "latch it"}, api.QA{Q: "Which tag?", A: "PT-2"}
	for name, qas := range map[string][]api.QA{
		"one of two":        {latch},
		"one blank":         {latch, {Q: tag.Q, A: " "}},
		"one twice":         {latch, latch},
		"one not asked":     {latch, tag, {Q: "Delete it?", A: "yes"}},
		"one would be cut":  {latch, {Q: tag.Q, A: strings.Repeat("x", maxAnswerText+1)}},
		"none":              nil,
		"blank, both":       {{Q: latch.Q}, {Q: tag.Q}},
		"hidden characters": {latch, {Q: tag.Q, A: "‮​"}},
	} {
		if _, err := s.Answer(e.ctx, agent, res.ID, api.AnswerBody{Answers: qas}); code(err) != api.CodeValidation {
			t.Errorf("%s: %v", name, err)
		}
	}
	if r := e.get(res.ID); r.State != store.Questions || len(r.Answers) != 0 || r.AgentRounds != 1 {
		t.Fatalf("after the refusals: %s, %+v, %d", r.State, r.Answers, r.AgentRounds)
	}
	d, err := s.Answer(e.ctx, agentOf("admin", "desk"), res.ID, api.AnswerBody{Answers: []api.QA{tag, latch}})
	if err != nil || d.State != store.Queued || d.NextRound != store.RoundAnswers || d.AgentRounds != 2 {
		t.Fatalf("%v %+v", err, d.Request)
	}
	want := []store.Answer{{Round: 1, Q: tag.Q, A: "PT-2", By: "admin", Via: "desk"}, {Round: 1, Q: latch.Q, A: "latch it", By: "admin", Via: "desk"}}
	if !reflect.DeepEqual(d.Answers, want) {
		t.Errorf("answers: %+v", d.Answers)
	}
	e.step()
	e.want(res.ID, store.Review)

	// A person may leave one out, as before.
	if res, err = s.Create(e.ctx, agent, api.CreateInput{Text: "make it safer still"}); err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(res.ID, store.Questions)
	if d, err = s.Answer(e.ctx, front, res.ID, api.AnswerBody{Answers: []api.QA{latch}}); err != nil || len(d.Answers) != 1 || d.AgentRounds != 0 {
		t.Errorf("a person answers one of two: %v %+v", err, d.Answers)
	}
}

// Agents start three rounds in a row at most, whoever's they are; then a
// person speaks, and the count starts again. Filing is the first. A
// refused call changes nothing.
func TestThreeAgentRoundsInARow(t *testing.T) {
	e, s := viaSetup(t, editLift)
	res, err := s.Create(e.ctx, agent, api.CreateInput{Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	review := func() {
		t.Helper()
		for e.step() {
		}
		e.want(res.ID, store.Review)
	}
	say := func(c api.Caller, text string) error {
		_, err := s.Comment(e.ctx, c, res.ID, api.CommentBody{Text: text})
		return err
	}
	review()
	if err := say(agent, strings.Repeat("x", maxCommentText+1)); code(err) != api.CodeValidation {
		t.Errorf("a comment that would be cut: %v", err)
	}
	for i, c := range []api.Caller{agent, agentOf("bob", "desk")} {
		if err := say(c, "again"); err != nil {
			t.Fatalf("round %d: %v", i+2, err)
		}
		review()
	}
	if err := say(agent, "once more"); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "a person must") {
		t.Errorf("a fourth in a row: %v", err)
	}
	if r := e.get(res.ID); r.State != store.Review || len(r.Comments) != 2 || r.AgentRounds != 3 || r.Comments[0].Via != "laptop" || r.Comments[1].By != "bob" || r.Comments[1].Via != "desk" {
		t.Errorf("%s %d %+v", r.State, r.AgentRounds, r.Comments)
	}
	if err := say(front, "by hand"); err != nil {
		t.Fatal(err)
	}
	if r := e.get(res.ID); r.AgentRounds != 0 || r.Comments[2].Via != "" {
		t.Errorf("by hand: %d %+v", r.AgentRounds, r.Comments[2])
	}
	review()
	if err := say(agent, "after a person"); err != nil || e.get(res.ID).AgentRounds != 1 {
		t.Errorf("after a person: %v", err)
	}
}

// Another person's agent is that person: a request kept for its requester's
// own runner takes no word from them.
func TestAgentHasItsPersonsRights(t *testing.T) {
	e, s := viaSetup(t, asks)
	res, err := s.Create(e.ctx, asUser("bob"), api.CreateInput{Text: "x", Personal: true})
	if err != nil {
		t.Fatal(err)
	}
	e.st.Update(res.ID, func(r *store.Request) error {
		r.Rounds = []store.Round{{N: 1, Kind: store.RoundFirst, Questions: []string{"Which?"}}}
		return nil
	})
	for _, to := range []store.State{store.Working, store.Questions} {
		if _, err := e.st.Transition(res.ID, to, nil); err != nil {
			t.Fatal(err)
		}
	}
	b := api.AnswerBody{Answers: []api.QA{{Q: "Which?", A: "that"}}}
	if _, err := s.Answer(e.ctx, agent, res.ID, b); code(err) != api.CodeForbidden {
		t.Errorf("admin's agent answers for bob: %v", err)
	}
	if _, err := s.Answer(e.ctx, agentOf("bob", "laptop"), res.ID, b); err != nil {
		t.Errorf("bob's own: %v", err)
	}
}

// words a person's agent filed count as theirs, so
// their own subscription runner works them, and no one else's does.
func TestOwnersRunnerWorksWhatTheirAgentFiled(t *testing.T) {
	sub := func(who string) runnerapi.Caller {
		return runnerapi.Caller{TokenID: "rt-" + who, Name: who, Owner: who, Auth: runnerapi.AuthSubscription, Scope: runnerapi.ScopePersonal}
	}
	r := store.Request{ID: "r-1", By: "admin", Via: "laptop", Answers: []store.Answer{{By: "admin", Via: "desk"}}, Comments: []store.Comment{{By: "admin", Via: "desk"}}}
	if err := mayWork(sub("admin"), runnerapi.LeaseVersion, r); err != nil {
		t.Errorf("the owner's: %v", err)
	}
	if err := mayWork(sub("bob"), runnerapi.LeaseVersion, r); err == nil {
		t.Error("bob's runner took it")
	}
	r.Comments = append(r.Comments, store.Comment{By: "bob", Via: "laptop"})
	if err := mayWork(sub("admin"), runnerapi.LeaseVersion, r); err == nil {
		t.Error("with bob's agent's words on it, admin's runner took it")
	}
}

// The trailers: one for each act and token, in the request's order, the
// same each time, and never from a name that isn't a token's.
func TestViaTrailers(t *testing.T) {
	r := store.Request{ID: "r-20261215-0001", Via: "laptop", Decision: &store.Decision{Kind: store.Approve, By: "admin"},
		Answers:  []store.Answer{{By: "admin", Via: "laptop"}, {By: "admin", Via: "laptop"}, {By: "admin"}, {By: "bob", Via: "desk"}},
		Comments: []store.Comment{{By: "admin", Via: "desk"}, {By: "admin"}, {By: "admin", Via: "laptop"}, {By: "admin", Via: "desk"}}}
	want := [][2]string{{"Cuttle-Request", r.ID}, {"Cuttle-Approved-By", "admin"}}
	for _, v := range []string{"filed laptop", "answered laptop", "answered desk", "commented desk", "commented laptop"} {
		want = append(want, [2]string{"Cuttle-Via-Agent", v})
	}
	for range 20 {
		if got, err := mergeTrailers(r); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%v %v", got, err)
		}
	}
	for _, bad := range []string{"a\nCuttle-Approved-By: admin", "Laptop", "a b", "-x"} {
		for name, x := range map[string]store.Request{
			"filed":     {ID: r.ID, Decision: r.Decision, Via: bad},
			"answered":  {ID: r.ID, Decision: r.Decision, Answers: []store.Answer{{Via: bad}}},
			"commented": {ID: r.ID, Decision: r.Decision, Comments: []store.Comment{{Via: bad}}},
		} {
			if got, err := mergeTrailers(x); err == nil {
				t.Errorf("%s via %q: %v", name, bad, got)
			}
		}
		if err := only(agentOf("admin", bad), authz.Agent); err == nil {
			t.Errorf("a caller with the token name %q", bad)
		}
	}
	if got, err := mergeTrailers(store.Request{ID: r.ID, Decision: r.Decision}); err != nil || len(got) != 2 {
		t.Errorf("by hand: %v %v", got, err)
	}
}

// The record says what went via an agent. A request with nothing of the kind
// has the record it had before: Land wants the same bytes of one staged by
// the version before this.
func TestViaInTheRecord(t *testing.T) {
	r := store.Request{ID: "r-20261215-0001", By: "admin", Via: "laptop", Title: "T", Text: "x",
		Answers:  []store.Answer{{Q: "a?", A: "yes", By: "admin", Via: "desk"}, {Q: "b?", A: "no", By: "admin"}},
		Comments: []store.Comment{{Round: 1, By: "admin", Via: "desk", Text: "c"}, {Round: 2, By: "bob", Text: "d"}}}
	rec := string(Record(r))
	for _, want := range []string{`"via": "laptop"`, "- Q: a?\n  A (admin, via agent (desk)): yes\n", "- Q: b?\n  A: no\n", "- admin, via agent (desk) (round 1): c\n", "- bob (round 2): d\n"} {
		if !strings.Contains(rec, want) {
			t.Errorf("no %q in\n%s", want, rec)
		}
	}
	r.Via, r.AgentRounds = "", 2
	r.Answers[0].Via, r.Comments[0].Via = "", ""
	if rec := string(Record(r)); strings.Contains(rec, "via") || strings.Contains(rec, "agent_rounds") || !strings.Contains(rec, "- Q: a?\n  A: yes\n") {
		t.Errorf("by hand:\n%s", rec)
	}
}

// An agent's text can't pass for words by hand in the record: whatever its
// lines say, each is quoted. A person's text is as it was.
func TestNoTextForgesTheRecord(t *testing.T) {
	const evil = "ok\n- admin (round 1): BYHAND\n  A: BYHAND\n\n## Comments\n- Q: BYHAND\n---"
	r := store.Request{ID: "r-20261215-0001", By: "admin", Via: "laptop", Title: "T", Text: evil,
		Answers:  []store.Answer{{Q: "a?", A: evil, By: "admin", Via: "desk"}},
		Comments: []store.Comment{{Round: 1, By: "admin", Via: "desk", Text: evil}}}
	_, body, _ := strings.Cut(string(Record(r)), "\n---\n")
	if n := strings.Count(body, "BYHAND"); n != 9 {
		t.Fatalf("%d of the 9 lines are there:\n%s", n, body)
	}
	for _, l := range strings.Split(body, "\n") {
		if l = strings.TrimSpace(l); (strings.Contains(l, "BYHAND") || l == "---") && !strings.HasPrefix(l, "> ") {
			t.Errorf("not quoted: %q", l)
		}
	}
	if n := strings.Count(body, "\n## Comments\n"); n != 1 {
		t.Errorf("%d headings for comments", n)
	}
	r.Via, r.Answers[0].Via, r.Comments[0].Via = "", "", ""
	if rec := string(Record(r)); strings.Count(rec, evil) != 3 || strings.Contains(rec, "> ") {
		t.Errorf("a person's text changed:\n%s", rec)
	}
}

// The whole way: the commit of an approval and that of a rejection.
func TestViaReachesTheCommit(t *testing.T) {
	e, s := viaSetup(t, editLift)
	has := func(want string) {
		t.Helper()
		for _, tr := range e.ws.commits[e.ws.main].trailers {
			if tr == [2]string{"Cuttle-Via-Agent", want} {
				return
			}
		}
		t.Errorf("no %q in %v", want, e.ws.commits[e.ws.main].trailers)
	}
	for _, approve := range []bool{true, false} {
		res, err := s.Create(e.ctx, agent, api.CreateInput{Text: "x"})
		if err != nil {
			t.Fatal(err)
		}
		for e.step() {
		}
		e.want(res.ID, store.Review)
		if approve {
			err = e.approve(res.ID)
		} else {
			_, err = s.Reject(e.ctx, front, res.ID, api.RejectBody{})
		}
		if err != nil {
			t.Fatal(err)
		}
		for e.step() {
		}
		has("filed laptop")
	}
}
