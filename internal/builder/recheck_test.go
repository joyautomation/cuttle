package builder

// One probe per review finding.

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/adapter/fake"
	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/store"
)

// applied makes a request, applies it, and returns its id; from then on
// any agent run fails the test.
func applied(t *testing.T, e *env) string {
	t.Helper()
	id := e.create("x", "lift")
	e.step()
	e.approve(id)
	e.step()
	e.want(id, store.Applied)
	e.setAdapter(&fake.Fake{Runner: failRunner{}, Script: "/nonexistent"})
	return id
}

// 1. A revert never runs an agent: whatever queued its next round, the
// round is the revert, by reef.
func TestRecheckRevertNeverRunsAnAgent(t *testing.T) {
	for _, kind := range []store.RoundKind{store.RoundComment, store.RoundRestart, store.RoundRebase, store.RoundAnswers} {
		t.Run(string(kind), func(t *testing.T) {
			e := setup(t, editLift)
			id := applied(t, e)
			rv, err := e.st.CreateNew(store.Request{Title: "Revert", Text: "Revert", By: "admin", State: store.Queued, RevertOf: store.Reverts(id), NextRound: kind})
			if err != nil {
				t.Fatal(err)
			}
			e.step()
			r := e.want(rv.ID, store.Review)
			for _, x := range r.Rounds {
				if x.Kind != store.RoundRevert || x.Agent != ReefAgent {
					t.Errorf("round %+v", x)
				}
			}
		})
	}
	// A queued revert is never offered to a runner: the loop runs it,
	// even with a runner waiting.
	e := setup(t, editLift)
	id := applied(t, e)
	rv, _ := e.st.CreateNew(store.Request{Title: "Revert", Text: "Revert", By: "admin", State: store.Queued, RevertOf: store.Reverts(id), NextRound: store.RoundGate})
	all, _ := e.st.List()
	if did, err := e.b.tryTake(e.ctx, all); did || err != nil {
		t.Errorf("tryTake on a revert: %v %v", did, err)
	}
	if p, _ := e.b.pick(all); p == nil || p.ID != rv.ID {
		t.Errorf("pick %+v", p)
	}
}

// 1. A revert whose rebase at approval fails the gate goes to review, never
// to a gate-fix round.
func TestRecheckRevertGateFailRunsNoFix(t *testing.T) {
	e := setup(t, editLift)
	id := applied(t, e)
	rv, _ := e.st.CreateNew(store.Request{Title: "Revert", Text: "Revert", By: "admin", State: store.Queued, RevertOf: store.Reverts(id)})
	e.step()
	e.want(rv.ID, store.Review)
	e.ws.commitOnMain(map[string]string{"units/lift/FAIL": "broken\n"})
	e.approve(rv.ID)
	e.step()
	r := e.want(rv.ID, store.Review)
	for _, x := range r.Rounds {
		if x.Agent != ReefAgent {
			t.Errorf("round %+v", x)
		}
	}
	if !hasFlag(r, store.FlagGateFailed) {
		t.Error("no gate-failed flag")
	}
}

// 1. A comment on a revert is refused: there is no agent to read it.
func TestRecheckCommentOnRevert(t *testing.T) {
	e, s := svcSetup(t, editLift)
	id := applied(t, e)
	rv, err := s.Revert(e.ctx, front, id, api.RevertBody{})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(rv.ID, store.Review)
	if _, err := s.Comment(e.ctx, front, rv.ID, api.CommentBody{Text: "also this"}); code(err) != api.CodeWrongState {
		t.Errorf("comment on a revert: %v", err)
	}
	e.want(rv.ID, store.Review)
}

// 2. Every method checks the caller's origin kind: the front gets all, a
// unit page Create, List and Subscribe, a twin or nothing none.
func TestRecheckCallerKinds(t *testing.T) {
	e, s := svcSetup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	methods := map[string]func(api.Caller) error{
		"Create": func(c api.Caller) error { _, err := s.Create(ctx, c, api.CreateInput{Text: "y"}); return err },
		"List":   func(c api.Caller) error { _, err := s.List(ctx, c, api.ListQuery{}); return err },
		"Get":    func(c api.Caller) error { _, err := s.Get(ctx, c, id); return err },
		"Events": func(c api.Caller) error { _, err := s.Events(ctx, c, id); return err },
		"Answer": func(c api.Caller) error {
			_, err := s.Answer(ctx, c, id, api.AnswerBody{Answers: []api.QA{{Q: "q", A: "a"}}})
			return err
		},
		"Comment":     func(c api.Caller) error { _, err := s.Comment(ctx, c, id, api.CommentBody{Text: "c"}); return err },
		"ValueList":   func(c api.Caller) error { _, err := s.ValueList(ctx, c, id, ""); return err },
		"SetValues":   func(c api.Caller) error { _, err := s.SetValues(ctx, c, id, api.ValuesBody{}); return err },
		"ValuesRound": func(c api.Caller) error { _, err := s.ValuesRound(ctx, c, id, api.ValuesRoundBody{}); return err },
		"StartTwin":   func(c api.Caller) error { _, err := s.StartTwin(ctx, c, id); return err },
		"Approve": func(c api.Caller) error {
			_, err := s.Approve(ctx, c, id, api.ApproveBody{Round: 9, Commit: "x", Tree: "y"})
			return err
		},
		"Reject": func(c api.Caller) error { _, err := s.Reject(ctx, c, "r-20990101-0001", api.RejectBody{}); return err },
		"Stop": func(c api.Caller) error {
			_, err := s.Stop(ctx, c, "r-20990101-0001", api.StopBody{Phase: "ci"})
			return err
		},
		"Revert":    func(c api.Caller) error { _, err := s.Revert(ctx, c, id, api.RevertBody{}); return err },
		"Instance":  func(c api.Caller) error { _, err := s.Instance(ctx, c); return err },
		"Subscribe": func(c api.Caller) error { _, err := s.Subscribe(ctx, c, ""); return err },
	}
	unitOK := map[string]bool{"Create": true, "List": true, "Subscribe": true}
	callers := map[string]api.Caller{
		"front":        front,
		"unit":         unitPage,
		"unit-no-name": {User: "admin", From: authz.Unit},
		"twin":         {User: "admin", From: authz.Twin},
		"none":         {User: "admin"},
	}
	for name, m := range methods {
		for cn, c := range callers {
			err := m(c)
			allowed := cn == "front" || (cn == "unit" && unitOK[name])
			if forbidden := code(err) == api.CodeForbidden; forbidden == allowed {
				t.Errorf("%s from %s: %v", name, cn, err)
			}
		}
	}
}

// 3. A unit page's stream carries its own unit's request.state only.
func TestRecheckStreamIsUnitScoped(t *testing.T) {
	e, s := svcSetup(t, editLift)
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	u, _ := s.Subscribe(ctx, unitPage, "")
	other, _ := s.Create(e.ctx, api.Caller{User: "admin", From: authz.Unit, Unit: "overview"}, api.CreateInput{Text: "o"})
	mine, _ := s.Create(e.ctx, unitPage, api.CreateInput{Text: "m"})
	x, _ := recv(t, u)
	if x.Name != api.EventState || x.State.ID != mine.ID {
		t.Errorf("unit got %+v (other unit's is %s)", x, other.ID)
	}
	none(t, u)
	// The same on replay.
	r, _ := s.Subscribe(ctx, unitPage, s.hub.epoch+"-0")
	if y, _ := recv(t, r); y.State == nil || y.State.ID != mine.ID {
		t.Errorf("replay gave %+v", y)
	}
	none(t, r)
}

// 4. A Last-Event-ID that can't be resumed gets a reset, numbered as the
// latest event; one that can gets the events after it.
func TestRecheckReplayGap(t *testing.T) {
	e, s := svcSetup(t, editLift)
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	for i := 0; i < histMax+5; i++ {
		s.PublishInstance(api.InstanceStatus{})
	}
	latest := s.hub.epoch + "-" + strconv.Itoa(histMax+5)
	for _, last := range []string{s.hub.epoch + "-1", s.hub.epoch + "-3", "deadbeef-1", "x", s.hub.epoch + "-99999"} {
		ch, _ := s.Subscribe(ctx, front, last)
		x, _ := recv(t, ch)
		if x.Name != api.EventReset || x.Seq != latest || x.Data() == nil {
			t.Errorf("%s: %+v", last, x)
		}
		none(t, ch)
	}
	// Just inside the kept window: the events after it, no reset.
	ch, _ := s.Subscribe(ctx, front, s.hub.epoch+"-5")
	n := 0
	for len(ch) > 0 {
		if x := <-ch; x.Name == api.EventReset {
			t.Fatal("reset inside the window")
		}
		n++
	}
	if n != histMax {
		t.Errorf("replayed %d", n)
	}
	// Up to date: nothing.
	ch, _ = s.Subscribe(ctx, front, latest)
	none(t, ch)
}

// diffFails is the workspace with Diff broken.
type diffFails struct{ Workspace }

func (diffFails) Diff(context.Context, string, string) ([]api.FileDiff, error) {
	return nil, errors.New("diff broke")
}

// 5. An action that succeeded answers the card without its diff when the
// diff can't be read, not an error.
func TestRecheckActionDoneDiffBroken(t *testing.T) {
	e, s := svcSetup(t, editLift)
	res, _ := s.Create(e.ctx, front, api.CreateInput{Text: "x"})
	e.step()
	e.want(res.ID, store.Review)
	e.b.WS = diffFails{e.ws}
	d, err := s.Comment(e.ctx, front, res.ID, api.CommentBody{Text: "more"})
	if err != nil || d.State != store.Queued || len(d.Comments) != 1 {
		t.Fatalf("comment: %v %+v", err, d)
	}
	noNull(t, d)
	// Get still refuses a card without its diff.
	if _, err := s.Get(e.ctx, front, res.ID); err == nil {
		t.Error("Get answered without the diff")
	}
}

// 6. A decision needs a signed-in user.
func TestRecheckEmptyUser(t *testing.T) {
	e, s := svcSetup(t, editLift)
	id := applied(t, e)
	res, _ := s.Create(e.ctx, front, api.CreateInput{Text: "x"})
	nobody := api.Caller{From: authz.Front, User: " "}
	if _, err := s.Comment(e.ctx, nobody, res.ID, api.CommentBody{Text: "c"}); code(err) != api.CodeUnauthenticated {
		t.Errorf("comment: %v", err)
	}
	if _, err := s.Approve(e.ctx, nobody, res.ID, api.ApproveBody{}); code(err) != api.CodeUnauthenticated {
		t.Errorf("approve: %v", err)
	}
	if _, err := s.Reject(e.ctx, nobody, res.ID, api.RejectBody{}); code(err) != api.CodeUnauthenticated {
		t.Errorf("reject: %v", err)
	}
	if _, err := s.Revert(e.ctx, nobody, id, api.RevertBody{}); code(err) != api.CodeUnauthenticated {
		t.Errorf("revert: %v", err)
	}
	e.want(res.ID, store.Queued)
}

// 7. The record file's attachments have no url key at all.
func TestRecheckRecordNoURLKey(t *testing.T) {
	r := store.Request{ID: "r-20261210-0001", Title: "t", Text: "t", Attachments: []store.Attachment{
		{ID: "a1", Name: "n.png", Mime: "image/png", Size: 3, Kind: store.Upload, URL: "/_reef/files/x/a1/secret"}}}
	rec := string(Record(r))
	if strings.Contains(rec, `"url"`) || strings.Contains(rec, "secret") || !strings.Contains(rec, `"name": "n.png"`) {
		t.Errorf("record: %s", rec)
	}
}

// 8. Reject acts from queued, questions or review only, as one guarded
// transition.
func TestRecheckRejectStates(t *testing.T) {
	e, s := svcSetup(t, editLift)
	// at makes a request and walks it through the state table to st.
	at := func(st store.State) string {
		t.Helper()
		r, err := e.st.CreateNew(store.Request{Title: "t", Text: "t", By: "a", State: store.Queued})
		if err != nil {
			t.Fatal(err)
		}
		path := map[store.State][]store.State{
			store.Queued:    {},
			store.Working:   {store.Working},
			store.Questions: {store.Working, store.Questions},
			store.Gating:    {store.Working, store.Gating},
			store.Review:    {store.Working, store.Gating, store.Review},
			store.Approved:  {store.Working, store.Gating, store.Review, store.Approved},
			store.Applying:  {store.Working, store.Gating, store.Review, store.Approved, store.Applying},
		}[st]
		for _, to := range path {
			var fn func(*store.Request) error
			if to == store.Approved {
				fn = func(x *store.Request) error {
					x.Decision = &store.Decision{Kind: store.Approve, By: "a", At: time.Now()}
					return nil
				}
			}
			if _, err := e.st.Transition(r.ID, to, fn); err != nil {
				t.Fatalf("to %s: %v", to, err)
			}
		}
		return r.ID
	}
	for _, st := range []store.State{store.Queued, store.Questions, store.Review} {
		if _, err := s.Reject(e.ctx, front, at(st), api.RejectBody{Reason: "no"}); err != nil {
			t.Errorf("reject from %s: %v", st, err)
		}
	}
	for _, st := range []store.State{store.Working, store.Gating, store.Approved, store.Applying} {
		if _, err := s.Reject(e.ctx, front, at(st), api.RejectBody{}); code(err) != api.CodeWrongState {
			t.Errorf("reject from %s: %v", st, err)
		}
	}
	if err := store.FromAny([]store.State{store.Queued}, nil)(&store.Request{State: store.Review}); err == nil {
		t.Error("FromAny took another state")
	}
}
