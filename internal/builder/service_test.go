package builder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/store"
)

var (
	front    = api.Caller{User: "admin", From: authz.Front}
	unitPage = api.Caller{User: "admin", From: authz.Unit, Unit: "lift"}
	pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...)
)

func svcSetup(t *testing.T, script string) (*env, *Service) {
	t.Helper()
	e := setup(t, script)
	s, err := NewService(e.st, e.b, "dev-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Logf = func(string, ...any) {}
	return e, s
}

// fileClock puts the service's clock and the store's, which stamps
// CreatedAt, on one that only the test moves: what counts requests by day
// or by age compares the two. It starts at noon, UTC, and is set up before
// anything is filed.
func fileClock(e *env, s *Service) *clock {
	c := &clock{at: time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)}
	s.Now, e.st.Now = c.now, c.now
	return c
}

func code(err error) string {
	if err == nil {
		return ""
	}
	return api.AsError(err).Code
}

func ptr(i int) *int { return &i }

// noNull fails if v's JSON has a null anywhere: the overlay gets [] and
// absent fields, never null.
func noNull(t *testing.T, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("null")) {
		t.Errorf("null in %s", b)
	}
}

func TestServiceCreate(t *testing.T) {
	e, s := svcSetup(t, editLift)
	in := api.CreateInput{
		Text: "  Add a trip\r\non high level\x07\n",
		Where: api.WhereInput{Instance: "evil", Unit: "other", Page: "/pumps", Element: "pump-2\nx", Query: "tab=2",
			X: ptr(412), Y: ptr(188), VW: 99999, VH: 10, SX: -5, SY: 120, DPR: 9},
		Attachments: []api.Upload{
			{Name: "../../sketch.png", Mime: "image/png", Kind: store.Upload, Body: bytes.NewReader(pngBytes)},
			{Name: "notes.txt", Mime: "text/plain; charset=utf-8", Kind: store.Upload, Body: strings.NewReader("hello")},
		},
	}
	res, err := s.Create(e.ctx, unitPage, in)
	if err != nil {
		t.Fatal(err)
	}
	r := e.want(res.ID, store.Queued)
	if r.Text != "Add a trip\non high level" || r.Title != "Add a trip" || r.By != "admin" {
		t.Errorf("text %q title %q by %q", r.Text, r.Title, r.By)
	}
	w := r.Where
	if w.Instance != "dev-1" || w.Unit != "lift" || w.Page != "/pumps" || w.Element != "pump-2 x" || w.Query != "?tab=2" {
		t.Errorf("where %+v", w)
	}
	if *w.X != 412 || *w.Y != 188 || w.VW != 4000 || w.VH != 200 || w.SX != 0 || w.SY != 120 || w.DPR != 4 {
		t.Errorf("view %+v", w)
	}
	if len(r.Attachments) != 2 {
		t.Fatalf("attachments %+v", r.Attachments)
	}
	a := r.Attachments[0]
	if a.ID != "a1" || a.Name != "_.._sketch.png" || a.Mime != "image/png" || a.Size != int64(len(pngBytes)) || a.Kind != store.Upload {
		t.Errorf("attachment %+v", a)
	}
	if r.Attachments[1].Mime != "text/plain" {
		t.Errorf("mime %q", r.Attachments[1].Mime)
	}
	prefix := "/_reef/files/" + res.ID + "/a1/"
	tok := strings.TrimPrefix(a.URL, prefix)
	if !strings.HasPrefix(a.URL, prefix) || len(tok) != 32 {
		t.Fatalf("url %q", a.URL)
	}

	// The cookieless path: the right token reads the file; anything else is not_found.
	got, body, err := s.Attachment(e.ctx, res.ID, "a1", tok)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(body)
	body.Close()
	if !bytes.Equal(data, pngBytes) || got.Name != a.Name {
		t.Errorf("served %d bytes as %q", len(data), got.Name)
	}
	other := strings.TrimPrefix(r.Attachments[1].URL, "/_reef/files/"+res.ID+"/a2/")
	for _, c := range []struct{ rid, aid, tok string }{
		{res.ID, "a1", strings.Repeat("0", 32)},
		{res.ID, "a1", other},  // another file's token
		{res.ID, "a2", tok},    // this token, another file
		{res.ID, "a3", tok},    // no such attachment
		{res.ID, "../a1", tok}, // a path
		{"r-20990101-0001", "a1", tok},
		{"../../etc", "a1", tok},
		{res.ID, "a1", tok + "0"},
	} {
		if _, _, err := s.Attachment(e.ctx, c.rid, c.aid, c.tok); code(err) != api.CodeNotFound {
			t.Errorf("%v: %v", c, err)
		}
	}
	// A symlink in place of the file is not followed.
	p := filepath.Join(e.b.Attachments, res.ID, "a1")
	os.Remove(p)
	os.Symlink("/etc/passwd", p)
	if _, _, err := s.Attachment(e.ctx, res.ID, "a1", tok); code(err) != api.CodeNotFound {
		t.Errorf("symlink served: %v", err)
	}
	// Nothing staged is left behind.
	if left, _ := filepath.Glob(filepath.Join(e.b.Attachments, ".stage-*")); len(left) != 0 {
		t.Errorf("staged dirs left: %v", left)
	}
}

func TestServiceCreateRefuses(t *testing.T) {
	e, s := svcSetup(t, editLift)
	up := func(mime, body string, k store.AttachmentKind) api.Upload {
		return api.Upload{Name: "f", Mime: mime, Kind: k, Body: strings.NewReader(body)}
	}
	many := make([]api.Upload, MaxAttachments+1)
	for i := range many {
		many[i] = up("text/plain", "x", store.Upload)
	}
	for name, c := range map[string]struct {
		in   api.CreateInput
		want string
	}{
		"empty text":   {api.CreateInput{Text: " \x00\n "}, api.CodeValidation},
		"other origin": {api.CreateInput{Text: "x", Where: api.WhereInput{Page: "//evil.example/x"}}, api.CodeValidation},
		"scheme":       {api.CreateInput{Text: "x", Where: api.WhereInput{Page: "http://evil.example/"}}, api.CodeValidation},
		"relative":     {api.CreateInput{Text: "x", Where: api.WhereInput{Page: "pumps"}}, api.CodeValidation},
		"dot dot":      {api.CreateInput{Text: "x", Where: api.WhereInput{Page: "/a/%2e%2e/b"}}, api.CodeValidation},
		"backslash":    {api.CreateInput{Text: "x", Where: api.WhereInput{Page: "/\\evil.example"}}, api.CodeValidation},
		"too many":     {api.CreateInput{Text: "x", Attachments: many}, api.CodeTooLarge},
		"two crops": {api.CreateInput{Text: "x", Attachments: []api.Upload{
			{Mime: "image/png", Kind: store.Crop, Body: bytes.NewReader(pngBytes)},
			{Mime: "image/png", Kind: store.Crop, Body: bytes.NewReader(pngBytes)}}}, api.CodeTooLarge},
		"bad type": {api.CreateInput{Text: "x", Attachments: []api.Upload{up("text/html", "<script>", store.Upload)}}, api.CodeBadType},
		"fake png": {api.CreateInput{Text: "x", Attachments: []api.Upload{up("image/png", "<svg/>", store.Upload)}}, api.CodeBadType},
		"svg crop": {api.CreateInput{Text: "x", Attachments: []api.Upload{up("image/svg+xml", "<svg/>", store.Crop)}}, api.CodeBadType},
		"too large": {api.CreateInput{Text: "x", Attachments: []api.Upload{{Name: "big.txt", Mime: "text/plain", Kind: store.Upload,
			Body: io.LimitReader(zeros{}, MaxAttachmentSize+1)}}}, api.CodeTooLarge},
	} {
		if _, err := s.Create(e.ctx, front, c.in); code(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	if all, _ := e.st.List(); len(all) != 0 {
		t.Errorf("%d requests made", len(all))
	}
	if left, _ := filepath.Glob(filepath.Join(e.b.Attachments, "*")); len(left) != 0 {
		t.Errorf("files left: %v", left)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// A comment is filed under the round of the card it was written on, whose
// questions its numbers mean: a newer round may have come meanwhile.
func TestCommentKeepsItsCardsRound(t *testing.T) {
	e, s := svcSetup(t, editLift)
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: "add a trip", Where: api.WhereInput{Page: "/"}})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	for i, c := range []struct{ shown, want int }{{0, 1}, {1, 1}, {9, 3}, {-1, 4}} {
		d, err := s.Comment(e.ctx, front, res.ID, api.CommentBody{Text: "2: five metres", Round: c.shown})
		if err != nil || len(d.Comments) != i+1 || d.Comments[i].Round != c.want {
			t.Fatalf("on the card of round %d: %v, comments %+v, want round %d", c.shown, err, d.Comments, c.want)
		}
		e.step()
	}
}

// The review path through the service: create, a round, the card, a
// stale approve, a comment, the approve, and what may not follow.
func TestServiceReviewPath(t *testing.T) {
	e, s := svcSetup(t, editLift+`echo "@tool Edit sk-ant-api03-abcdefghijklmnop"
`)
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	stream, _ := s.Subscribe(ctx, front, "")
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: "add a trip", Where: api.WhereInput{Page: "/"}})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	d, err := s.Get(e.ctx, front, res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.State != store.Review || d.Round != 1 || d.Commit == "" || d.Tree == "" || d.CostUSD != 0.10 {
		t.Fatalf("detail %+v", d)
	}
	if len(d.Diff.Logic) != 1 || d.Diff.Logic[0].Path != "units/lift/programs/main.st" || len(d.Diff.Screens)+len(d.Diff.Tests)+len(d.Diff.Config)+len(d.Diff.System) != 0 {
		t.Errorf("diff %+v", d.Diff)
	}
	noNull(t, d)
	ev, err := s.Events(e.ctx, front, res.ID)
	if err != nil || ev.Round != 1 || len(ev.Events) == 0 {
		t.Fatalf("events %+v %v", ev, err)
	}
	for _, x := range ev.Events {
		if strings.Contains(x.Text, "abcdefghijklmnop") || x.ID != res.ID {
			t.Errorf("event %+v", x)
		}
	}

	// A stale approve is refused with the current round.
	_, err = s.Approve(e.ctx, front, res.ID, api.ApproveBody{Round: 1, Commit: d.Commit, Tree: "0000"})
	if ae := api.AsError(err); ae.Code != api.CodeStaleRound || ae.Current == nil || ae.Current.Commit != d.Commit {
		t.Fatalf("stale approve: %+v", ae)
	}
	// A comment starts round 2.
	if _, err := s.Comment(e.ctx, front, res.ID, api.CommentBody{Text: "  "}); code(err) != api.CodeValidation {
		t.Errorf("empty comment: %v", err)
	}
	d, err = s.Comment(e.ctx, front, res.ID, api.CommentBody{Text: "also log it"})
	if err != nil || d.State != store.Queued || d.NextRound != store.RoundComment || len(d.Comments) != 1 || d.Comments[0].Round != 1 {
		t.Fatalf("comment: %v %+v", err, d)
	}
	e.step()
	d, _ = s.Get(e.ctx, front, res.ID)
	if d.Round != 2 || d.State != store.Review {
		t.Fatalf("after comment: %s round %d", d.State, d.Round)
	}
	// The round-1 card can't be approved now.
	if _, err := s.Approve(e.ctx, front, res.ID, api.ApproveBody{Round: 1, Commit: d.Rounds[0].Commit, Tree: d.Rounds[0].Tree}); code(err) != api.CodeStaleRound {
		t.Errorf("old round approved: %v", err)
	}
	d, err = s.Approve(e.ctx, front, res.ID, api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree})
	if err != nil || d.State != store.Approved || d.Decision == nil || d.Decision.By != "admin" {
		t.Fatalf("approve: %v %+v", err, d.Decision)
	}
	// Nothing a person does lands on an approved request.
	if _, err := s.Comment(e.ctx, front, res.ID, api.CommentBody{Text: "wait"}); code(err) != api.CodeWrongState {
		t.Errorf("comment on approved: %v", err)
	}
	if _, err := s.Approve(e.ctx, front, res.ID, api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree}); code(err) != api.CodeWrongState {
		t.Errorf("double approve: %v", err)
	}
	if _, err := s.Reject(e.ctx, front, res.ID, api.RejectBody{Reason: "no"}); code(err) != api.CodeWrongState {
		t.Errorf("reject approved: %v", err)
	}
	if _, err := s.Revert(e.ctx, front, res.ID, api.RevertBody{}); code(err) != api.CodeWrongState {
		t.Errorf("revert before applied: %v", err)
	}
	e.step()
	d, _ = s.Get(e.ctx, front, res.ID)
	if d.State != store.Applied || d.Merge == "" {
		t.Fatalf("not applied: %s", d.State)
	}
	noNull(t, d)

	// Revert files one request, once.
	rv, err := s.Revert(e.ctx, front, res.ID, api.RevertBody{})
	if err != nil {
		t.Fatal(err)
	}
	r := e.want(rv.ID, store.Queued)
	if r.RevertOf != store.Reverts(res.ID) || r.Title != "Revert: add a trip" || r.Where.Instance != "dev-1" {
		t.Errorf("revert %+v", r)
	}
	if _, err := s.Revert(e.ctx, front, res.ID, api.RevertBody{}); code(err) != api.CodeWrongState {
		t.Errorf("second revert: %v", err)
	}
	// The revert's card shows its change.
	e.step()
	rd, err := s.Get(e.ctx, front, rv.ID)
	if err != nil || rd.State != store.Review || len(rd.Diff.Logic) != 1 || !strings.Contains(rd.Diff.Logic[0].Unified, "trip") {
		t.Fatalf("revert card: %v %s %+v", err, rd.State, rd.Diff)
	}

	// The stream saw each state change of the request, in order.
	var states []store.State
	for len(states) < 6 {
		select {
		case x := <-stream:
			if x.Name == api.EventState && x.State.ID == res.ID {
				states = append(states, x.State.State)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("stream gave %v", states)
		}
	}
	want := []store.State{store.Queued, store.Working, store.Gating, store.Review, store.Queued, store.Working}
	for i := range want {
		if states[i] != want[i] {
			t.Fatalf("stream gave %v, want %v…", states, want)
		}
	}
}

// A double click on revert files one request.
func TestServiceRevertOnce(t *testing.T) {
	e, s := svcSetup(t, editLift)
	res, _ := s.Create(e.ctx, front, api.CreateInput{Text: "x"})
	e.step()
	d, _ := s.Get(e.ctx, front, res.ID)
	s.Approve(e.ctx, front, res.ID, api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree})
	e.step()
	e.want(res.ID, store.Applied)
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() { _, err := s.Revert(e.ctx, front, res.ID, api.RevertBody{}); errs <- err }()
	}
	ok := 0
	for i := 0; i < 8; i++ {
		if err := <-errs; err == nil {
			ok++
		} else if code(err) != api.CodeWrongState {
			t.Error(err)
		}
	}
	if ok != 1 {
		t.Errorf("%d reverts filed", ok)
	}
}

func TestServiceAnswer(t *testing.T) {
	e, s := svcSetup(t, `if echo "$BRIEF" | grep -q "A: latch it"; then
`+editLift+`else
printf -- '- Latch the trip?\n- Which tag?\n' > QUESTIONS.md
echo "## Summary"; echo "Asked."
fi
`)
	res, _ := s.Create(e.ctx, front, api.CreateInput{Text: "make it safer"})
	if _, err := s.Answer(e.ctx, front, res.ID, api.AnswerBody{Answers: []api.QA{{Q: "Latch the trip?", A: "latch it"}}}); code(err) != api.CodeWrongState {
		t.Errorf("answer before questions: %v", err)
	}
	q, _ := s.Get(e.ctx, front, res.ID)
	noNull(t, q) // queued
	ev, _ := s.Events(e.ctx, front, res.ID)
	noNull(t, ev) // no round yet
	e.step()
	e.want(res.ID, store.Questions)
	q, _ = s.Get(e.ctx, front, res.ID)
	noNull(t, q)
	ev, _ = s.Events(e.ctx, front, res.ID)
	noNull(t, ev)
	if _, err := s.Answer(e.ctx, front, res.ID, api.AnswerBody{Answers: []api.QA{{Q: "Delete everything?", A: "yes"}}}); code(err) != api.CodeValidation {
		t.Errorf("answer to an unasked question: %v", err)
	}
	if _, err := s.Answer(e.ctx, front, res.ID, api.AnswerBody{Answers: []api.QA{{Q: "Which tag?", A: " "}}}); code(err) != api.CodeValidation {
		t.Errorf("blank answers: %v", err)
	}
	d, err := s.Answer(e.ctx, front, res.ID, api.AnswerBody{Answers: []api.QA{{Q: " Latch the trip? ", A: "latch it"}}})
	if err != nil || d.State != store.Queued || d.NextRound != store.RoundAnswers || len(d.Answers) != 1 || d.Answers[0].Q != "Latch the trip?" || d.Answers[0].Round != 1 {
		t.Fatalf("answer: %v %+v", err, d.Answers)
	}
	e.step()
	e.want(res.ID, store.Review)
}

func TestServiceReject(t *testing.T) {
	e, s := svcSetup(t, editLift)
	a, _ := s.Create(e.ctx, front, api.CreateInput{Text: "one"})
	d, err := s.Reject(e.ctx, front, a.ID, api.RejectBody{Reason: "changed my mind"})
	if err != nil || d.State != store.Rejected || d.Decision == nil || d.Decision.Kind != store.Reject || d.Decision.Reason != "changed my mind" || d.Decision.Round != 0 {
		t.Fatalf("reject queued: %v %+v", err, d.Decision)
	}
	b, _ := s.Create(e.ctx, front, api.CreateInput{Text: "two"})
	e.step() // records a's rejection or runs b; run until idle
	for e.step() {
	}
	e.want(b.ID, store.Review)
	if d, err = s.Reject(e.ctx, front, b.ID, api.RejectBody{}); err != nil || d.Decision.Round != 1 {
		t.Fatalf("reject review: %v", err)
	}
	noNull(t, d)
	if _, err := s.Reject(e.ctx, front, b.ID, api.RejectBody{}); code(err) != api.CodeWrongState {
		t.Errorf("reject twice: %v", err)
	}
	for e.step() {
	}
	if r := e.get(a.ID); r.Record == "" {
		t.Error("rejection not recorded")
	}
	if _, err := s.Get(e.ctx, front, "r-1"); code(err) != api.CodeNotFound {
		t.Errorf("bad id: %v", err)
	}
	if _, err := s.Comment(e.ctx, front, "../x", api.CommentBody{Text: "x"}); code(err) != api.CodeNotFound {
		t.Errorf("bad id: %v", err)
	}
}

// The record file on main never carries an attachment's token.
func TestRecordHasNoToken(t *testing.T) {
	e, s := svcSetup(t, editLift)
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: "x", Attachments: []api.Upload{
		{Name: "n.txt", Mime: "text/plain", Kind: store.Upload, Body: strings.NewReader("hi")}}})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	r := e.get(res.ID)
	tok := r.Attachments[0].URL[strings.LastIndex(r.Attachments[0].URL, "/")+1:]
	if !strings.Contains(e.ws.file(lastCommit(r), "units/lift/programs/main.st"), "trip") {
		t.Fatal("no change")
	}
	if rec := string(Record(r)); strings.Contains(rec, tok) || !strings.Contains(rec, "n.txt") {
		t.Errorf("record: %s", rec)
	}
}

func TestServiceList(t *testing.T) {
	e, s := svcSetup(t, editLift)
	empty, err := s.List(e.ctx, front, api.ListQuery{})
	if err != nil || empty.Requests == nil || empty.NextCursor != "" {
		t.Fatalf("empty list %+v %v", empty, err)
	}
	noNull(t, empty)
	var ids []string
	for i := 0; i < 5; i++ {
		res, err := s.Create(e.ctx, unitPage, api.CreateInput{Text: "r"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.ID)
	}
	var got []string
	cursor := ""
	for pages := 0; ; pages++ {
		l, err := s.List(e.ctx, unitPage, api.ListQuery{Cursor: cursor, Limit: 2})
		if err != nil || pages > 3 {
			t.Fatalf("page %d: %v", pages, err)
		}
		for _, x := range l.Requests {
			got = append(got, x.ID)
			if x.Unit != "lift" || x.State != store.Queued {
				t.Errorf("summary %+v", x)
			}
		}
		if l.NextCursor == "" {
			break
		}
		cursor = l.NextCursor
	}
	if len(got) != 5 || got[0] != ids[4] || got[4] != ids[0] {
		t.Errorf("pages gave %v for %v", got, ids)
	}
	// A unit page lists only its own unit's requests; the front lists all.
	other, _ := s.Create(e.ctx, api.Caller{User: "admin", From: authz.Unit, Unit: "overview"}, api.CreateInput{Text: "o"})
	fromFront, _ := s.Create(e.ctx, front, api.CreateInput{Text: "f"})
	l, _ := s.List(e.ctx, unitPage, api.ListQuery{Limit: 100})
	for _, x := range l.Requests {
		if x.ID == other.ID || x.ID == fromFront.ID {
			t.Errorf("unit page listed %s", x.ID)
		}
	}
	if len(l.Requests) != 5 {
		t.Errorf("unit page listed %d", len(l.Requests))
	}
	if l, _ := s.List(e.ctx, front, api.ListQuery{Limit: 100}); len(l.Requests) != 7 {
		t.Errorf("front listed %d", len(l.Requests))
	}
	if l, err := s.List(e.ctx, api.Caller{From: authz.Twin}, api.ListQuery{}); code(err) != api.CodeForbidden || len(l.Requests) != 0 {
		t.Errorf("twin listed %d", len(l.Requests))
	}
	if _, err := s.List(e.ctx, front, api.ListQuery{Cursor: "x"}); code(err) != api.CodeValidation {
		t.Errorf("bad cursor: %v", err)
	}
	if _, err := s.List(e.ctx, front, api.ListQuery{Limit: -1}); code(err) != api.CodeValidation {
		t.Errorf("bad limit: %v", err)
	}
}

func TestNewServiceRefuses(t *testing.T) {
	e := setup(t, editLift)
	e.b.Attachments = ""
	if _, err := NewService(e.st, e.b, "dev-1", nil); err == nil {
		t.Error("no attachments dir taken")
	}
}

func TestServiceInstance(t *testing.T) {
	e, s := svcSetup(t, editLift)
	st, err := s.Instance(e.ctx, front)
	if err != nil || st.Instance != "dev-1" {
		t.Fatal(st, err)
	}
	noNull(t, st)
	// Which alarms are shelved and what is substituted is for people at the front only.
	last := &contract.UnitApply{Unit: "lift", RolledBack: true, Undone: &contract.Undone{Back: true, Lines: []contract.UndoneLine{{Kind: contract.UndoneShelved, Names: []string{"A1"}}}}, Lost: &contract.Lost{N: 1}}
	s.Status = func(context.Context) (api.InstanceStatus, error) {
		return api.InstanceStatus{Units: []api.UnitStatus{{Unit: "lift", LastApply: last}}}, nil
	}
	for _, c := range []struct {
		c    api.Caller
		want bool
	}{{agent, false}, {front, true}} {
		st, err := s.Instance(e.ctx, c.c)
		if err != nil || st.Units[0].LastApply == nil || !st.Units[0].LastApply.RolledBack || (st.Units[0].LastApply.Undone != nil) != c.want || (st.Units[0].LastApply.Lost != nil) != c.want {
			t.Errorf("%s: %+v %v", c.c.From, st.Units, err)
		}
	}
	s.Status = func(context.Context) (api.InstanceStatus, error) { return api.InstanceStatus{}, errors.New("down") }
	if _, err := s.Instance(e.ctx, front); code(err) != api.CodeInternal {
		t.Errorf("err %v", err)
	}
}

// The values behind the names in a result: for people at the front, and nobody else.
func TestServiceLost(t *testing.T) {
	e, s := svcSetup(t, editLift)
	id := e.create("change it", "lift")
	if _, err := e.st.Update(id, func(x *store.Request) error {
		x.Apply = &contract.ApplyResult{OK: true, Units: []contract.UnitApply{{Unit: "lift", Commit: "c", Lost: &contract.Lost{N: 3}}, {Unit: "tank"}, {Unit: "pump", Stays: &contract.Lost{N: 2}}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	asked := 0
	s.LostValues = func(context.Context, contract.UnitApply) api.LostUnit {
		asked++
		return api.LostUnit{Values: []api.LostValue{{Name: "LevelSP", Was: "71.5"}}}
	}
	for _, c := range []api.Caller{agent, {From: authz.Service}, {From: authz.Runner}} {
		if res, err := s.Lost(e.ctx, c, id); err == nil || len(res.Units) != 0 {
			t.Errorf("%s got %+v", c.From, res)
		}
	}
	if asked != 0 {
		t.Error("the values were read for somebody who may not have them")
	}
	res, err := s.Lost(e.ctx, front, id)
	if err != nil || asked != 2 || len(res.Units) != 2 || res.Units["lift"].Values[0].Was != "71.5" {
		t.Fatalf("%+v %v", res, err)
	}
	s.LostValues = nil
	if res, err := s.Lost(e.ctx, front, id); err != nil || res.Units == nil || len(res.Units) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

func recv(t *testing.T, ch <-chan api.StreamEvent) (api.StreamEvent, bool) {
	t.Helper()
	select {
	case x, ok := <-ch:
		return x, ok
	case <-time.After(time.Second):
		t.Fatal("no event")
	}
	return api.StreamEvent{}, false
}

func none(t *testing.T, ch <-chan api.StreamEvent) {
	t.Helper()
	select {
	case x, ok := <-ch:
		if ok {
			t.Fatalf("unexpected %+v", x)
		}
	case <-time.After(20 * time.Millisecond):
	}
}

func TestStream(t *testing.T) {
	e, s := svcSetup(t, editLift)
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	f, _ := s.Subscribe(ctx, front, "")
	u, _ := s.Subscribe(ctx, unitPage, "")
	s.Event("r-20261210-0001", 1, Event{Kind: "text", Text: "thinking"})
	s.PublishInstance(api.InstanceStatus{Instance: "dev-1"})
	res, _ := s.Create(e.ctx, unitPage, api.CreateInput{Text: "x"})

	// The front gets everything; a unit page only request.state.
	a, _ := recv(t, f)
	b, _ := recv(t, f)
	c, _ := recv(t, f)
	if a.Name != api.EventAgent || b.Name != api.EventInstance || b.Instance.Units == nil || c.Name != api.EventState || c.State.ID != res.ID {
		t.Fatalf("front got %v %v %v", a.Name, b.Name, c.Name)
	}
	x, _ := recv(t, u)
	if x.Name != api.EventState || x.Seq != c.Seq {
		t.Fatalf("unit got %+v", x)
	}
	none(t, u)

	// Last-Event-ID resumes after it, filtered the same way.
	r1, _ := s.Subscribe(ctx, front, a.Seq)
	if y, _ := recv(t, r1); y.Seq != b.Seq {
		t.Errorf("replay from %s gave %s", a.Seq, y.Seq)
	}
	r2, _ := s.Subscribe(ctx, unitPage, a.Seq)
	if y, _ := recv(t, r2); y.Seq != c.Seq {
		t.Errorf("unit replay gave %s", y.Seq)
	}
	// An id from another process, or nonsense, gets a reset; the latest
	// id gets nothing.
	for _, last := range []string{"deadbeef-1", "x"} {
		r, _ := s.Subscribe(ctx, front, last)
		if y, _ := recv(t, r); y.Name != api.EventReset || y.Seq != c.Seq {
			t.Errorf("%s gave %+v", last, y)
		}
		none(t, r)
	}
	latest, _ := s.Subscribe(ctx, front, c.Seq)
	none(t, latest)

	// A subscriber that falls behind is cut off rather than waited for.
	slow, _ := s.Subscribe(ctx, front, "")
	for i := 0; i < subBuffer+10; i++ {
		s.PublishInstance(api.InstanceStatus{})
	}
	n := 0
	for range slow {
		n++
	}
	if n != subBuffer {
		t.Errorf("slow subscriber got %d", n)
	}

	// Ending the context closes the channel.
	ctx2, cancel2 := context.WithCancel(e.ctx)
	done, _ := s.Subscribe(ctx2, front, "")
	cancel2()
	if _, ok := <-done; ok {
		t.Error("open after cancel")
	}
}

func TestEventRing(t *testing.T) {
	_, s := svcSetup(t, editLift)
	id := "r-20261210-0001"
	for i := 0; i < ringMax+5; i++ {
		s.Event(id, 1, Event{Kind: "text", Text: "a"})
	}
	if got := s.hub.events(id, 1); len(got) != ringMax {
		t.Errorf("kept %d", len(got))
	}
	s.Event(id, 2, Event{Kind: "text", Text: "b"})
	s.Event(id, 1, Event{Kind: "text", Text: "late"})
	if got := s.hub.events(id, 2); len(got) != 1 || got[0].Text != "b" {
		t.Errorf("round 2: %+v", got)
	}
	if got := s.hub.events(id, 1); len(got) != 0 {
		t.Errorf("round 1 kept: %d", len(got))
	}
}

func TestCleanWhere(t *testing.T) {
	w, err := cleanWhere(api.WhereInput{Page: "", X: ptr(5), DPR: 0.1, Query: "?"})
	if err != nil || w.Page != "/" || w.X != nil || w.Y != nil || w.DPR != minDPR || w.Query != "" || w.VW != 0 {
		t.Errorf("%+v %v", w, err)
	}
	w, err = cleanWhere(api.WhereInput{Page: "/a/b%20c", X: ptr(-3), Y: ptr(1 << 30)})
	if err != nil || *w.X != 0 || *w.Y != maxPoint {
		t.Errorf("%+v %v", w, err)
	}
	// A query is kept if it is plain query characters, else dropped; never refused.
	for q, want := range map[string]string{"a=1;b=2": "?a=1;b=2", "?x=" + strings.Repeat("a", 495) + "%2": "?x=" + strings.Repeat("a", 495) + "%2",
		"?a=1#frag": "", "?a=<b>": "", "?": ""} {
		w, err := cleanWhere(api.WhereInput{Page: "/", Query: q})
		if err != nil || w.Query != want {
			t.Errorf("query %q: %q %v", q, w.Query, err)
		}
	}
	for _, p := range []string{"/a?b", "/a#b", "/%2f%2fevil", "javascript:alert(1)", "/a b", "/./x"} {
		if _, err := cleanWhere(api.WhereInput{Page: p}); err == nil {
			t.Errorf("page %q taken", p)
		}
	}
}

func TestCleanText(t *testing.T) {
	if got := cleanText("a‮b\x1bc\r\nd\te", 100, true); got != "abc\nd\te" {
		t.Errorf("multi %q", got)
	}
	if got := cleanText("a\nb\tc", 100, false); got != "a b c" {
		t.Errorf("single %q", got)
	}
	if got := cleanText("héllo wörld", 4, false); got != "héll" {
		t.Errorf("cap %q", got)
	}
	if got := redact(`key: "sk-ant-api03-AAAAAAAAAAAA" x-api-key: abcdefghijklmnopq`); strings.Contains(got, "AAAA") || strings.Contains(got, "abcdefghijk") {
		t.Errorf("redact %q", got)
	}
	for _, pre := range []string{"reef_rt_", "reef_svc_", "reef_pat_", "reef_inst_"} {
		if got := redact("the token is " + pre + "FAKEFAKEFAKE0123, kept"); got != "the token is "+pre+"[redacted], kept" {
			t.Errorf("redact %s: %q", pre, got)
		}
	}
	if got := redact("a reef_pat_ token"); got != "a reef_pat_ token" {
		t.Errorf("the bare prefix: %q", got)
	}

}

// A store from a copy doesn't know the newest requests, and main has their changes: a new request that got the id of one
// would count as merged, and its change would never land.
func TestANewRequestGetsNoIDThatMainHas(t *testing.T) {
	e, s := svcSetup(t, "")
	free, err := e.st.NewID()
	if err != nil {
		t.Fatal(err)
	}
	e.ws.mu.Lock()
	e.ws.commits["lost"] = &memCommit{parent: e.ws.main, files: e.ws.commits[e.ws.main].files, trailers: [][2]string{{"Reef-Request", free}, {"Reef-Approved-By", "admin"}}}
	e.ws.main = "lost"
	e.ws.mu.Unlock()
	s.createMu.Lock()
	id, err := s.newID()
	s.createMu.Unlock()
	if err != nil || id <= free {
		t.Errorf("%s after %s: %v", id, free, err)
	}
}
