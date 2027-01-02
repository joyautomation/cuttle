package builder

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/store"
)

var (
	reef  = api.Caller{From: authz.Service, Service: "reef"}
	other = api.Caller{From: authz.Service, Service: "other"}
	gap   = store.Ref{Kind: store.RefReefGap, ID: "lift/req-7.2/trip-latency"}
)

func refs(rs ...store.Ref) []store.Ref { return rs }

// A service files a request with refs and no page, as "service:<name>".
// Refs come from a service only, and a service's request needs one.
func TestIntakeCreate(t *testing.T) {
	e, s := svcSetup(t, editLift)
	res, err := s.Create(e.ctx, reef, api.CreateInput{Text: "trip latency: expected < 2 s, observed 4.1 s",
		Where: api.WhereInput{Page: "/pumps", Unit: "lift", Element: "x"}, Refs: refs(gap),
		Attachments: []api.Upload{{Name: "capture.txt", Mime: "text/plain", Kind: store.Upload, Body: strings.NewReader("t=4.1")}}})
	if err != nil {
		t.Fatal(err)
	}
	r := e.want(res.ID, store.Queued)
	if r.By != "service:reef" || r.Service != "reef" || !reflect.DeepEqual(r.Refs, refs(gap)) {
		t.Errorf("by %q service %q refs %v", r.By, r.Service, r.Refs)
	}
	if r.Where != (store.Where{Instance: "dev-1", Page: "/"}) {
		t.Errorf("where %+v: a service names no page", r.Where)
	}
	if len(r.Attachments) != 1 {
		t.Errorf("attachments %v", r.Attachments)
	}

	for name, c := range map[string]struct {
		caller api.Caller
		refs   []store.Ref
	}{
		"service, no refs":    {reef, nil},
		"front with refs":     {front, refs(gap)},
		"unit page, refs":     {unitPage, refs(gap)},
		"bad kind":            {reef, refs(store.Ref{Kind: "jira", ID: "a"})},
		"dot dot":             {reef, refs(store.Ref{Kind: store.RefReefGap, ID: "a/../b"})},
		"newline":             {reef, refs(store.Ref{Kind: store.RefReefGap, ID: "a\nReef-Approved-By: x"})},
		"empty id":            {reef, refs(store.Ref{Kind: store.RefReefGap})},
		"duplicate":           {reef, refs(gap, gap)},
		"201 characters":      {reef, refs(store.Ref{Kind: store.RefReefGap, ID: strings.Repeat("a", 201)})},
		"upper case":          {reef, refs(store.Ref{Kind: store.RefReefGap, ID: "Gap-1"})},
		"eleven refs":         {reef, eleven()},
		"service with a user": {api.Caller{From: authz.Service, Service: "reef", User: "admin"}, refs(gap)},
		"service, no name":    {api.Caller{From: authz.Service}, refs(gap)},
	} {
		_, err := s.Create(e.ctx, c.caller, api.CreateInput{Text: "x", Refs: c.refs})
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	all, _ := e.st.List()
	if len(all) != 1 {
		t.Errorf("%d requests, want 1", len(all))
	}
}

func eleven() []store.Ref {
	var rs []store.Ref
	for i := 0; i < 11; i++ {
		rs = append(rs, store.Ref{Kind: store.RefReefGap, ID: strings.Repeat("g", i+1)})
	}
	return rs
}

// A service reaches no api.Service method but Create: every decision, the
// card, the list, the events of the card and the stream are refused. The
// list of methods comes from the interface, so a new one must be added
// here.
func TestIntakeServiceReachesNoDecision(t *testing.T) {
	e, s := svcSetup(t, editLift)
	res, err := s.Create(e.ctx, reef, api.CreateInput{Text: "x", Refs: refs(gap)})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	d := e.want(res.ID, store.Review)
	l := d.Latest()
	ab := api.ApproveBody{Round: l.N, Commit: l.Commit, Tree: l.Tree}
	calls := map[string]func(api.Caller) error{
		"Get":    func(c api.Caller) error { _, err := s.Get(e.ctx, c, res.ID); return err },
		"List":   func(c api.Caller) error { _, err := s.List(e.ctx, c, api.ListQuery{}); return err },
		"Answer": func(c api.Caller) error { _, err := s.Answer(e.ctx, c, res.ID, api.AnswerBody{}); return err },
		"Comment": func(c api.Caller) error {
			_, err := s.Comment(e.ctx, c, res.ID, api.CommentBody{Text: "go"})
			return err
		},
		"Approve": func(c api.Caller) error { _, err := s.Approve(e.ctx, c, res.ID, ab); return err },
		"ApplyNow": func(c api.Caller) error {
			_, err := s.ApplyNow(e.ctx, c, res.ID, api.ApplyNowBody{Round: ab.Round, Commit: ab.Commit, Tree: ab.Tree})
			return err
		},
		"Rollout": func(c api.Caller) error {
			_, err := s.Rollout(e.ctx, c, res.ID, api.RolloutBody{Do: api.RolloutStop})
			return err
		},
		"ApplyAgain": func(c api.Caller) error {
			_, err := s.ApplyAgain(e.ctx, c, res.ID, api.ApplyAgainBody{})
			return err
		},
		"Reject": func(c api.Caller) error { _, err := s.Reject(e.ctx, c, res.ID, api.RejectBody{}); return err },
		"Stop":   func(c api.Caller) error { _, err := s.Stop(e.ctx, c, res.ID, api.StopBody{Phase: "ci"}); return err },
		"Revert": func(c api.Caller) error { _, err := s.Revert(e.ctx, c, res.ID, api.RevertBody{}); return err },
		"ApprovePlan": func(c api.Caller) error {
			_, err := s.ApprovePlan(e.ctx, c, res.ID, api.PlanBody{Round: ab.Round, Steps: []string{"a"}})
			return err
		},
		"FileStep": func(c api.Caller) error {
			_, err := s.FileStep(e.ctx, c, res.ID, api.PlanStepBody{Step: 1})
			return err
		},
		"SteerPlan": func(c api.Caller) error {
			_, err := s.SteerPlan(e.ctx, c, res.ID, api.PlanSteerBody{Do: api.PlanStop})
			return err
		},
		"Pickup": func(c api.Caller) error {
			_, err := s.Pickup(e.ctx, c, res.ID, api.PickupBody{Text: "mine"})
			return err
		},
		"ValueList":   func(c api.Caller) error { _, err := s.ValueList(e.ctx, c, res.ID, "lift"); return err },
		"ValuesRound": func(c api.Caller) error { _, err := s.ValuesRound(e.ctx, c, res.ID, api.ValuesRoundBody{}); return err },
		"StartTwin":   func(c api.Caller) error { _, err := s.StartTwin(e.ctx, c, res.ID); return err },
		"SetValues": func(c api.Caller) error {
			_, err := s.SetValues(e.ctx, c, res.ID, api.ValuesBody{})
			return err
		},
		"Drop":         func(c api.Caller) error { _, err := s.Drop(e.ctx, c, res.ID); return err },
		"Share":        func(c api.Caller) error { _, err := s.Share(e.ctx, c, res.ID); return err },
		"Instance":     func(c api.Caller) error { _, err := s.Instance(e.ctx, c); return err },
		"Diagram":      func(c api.Caller) error { _, err := s.Diagram(e.ctx, c, res.ID, "units/a/programs/x.ld"); return err },
		"LogicDiagram": func(c api.Caller) error { _, err := s.LogicDiagram(e.ctx, c, "lift", "main"); return err },
		"Events":       func(c api.Caller) error { _, err := s.Events(e.ctx, c, res.ID); return err },
		"Lost":         func(c api.Caller) error { _, err := s.Lost(e.ctx, c, res.ID); return err },
		"Subscribe":    func(c api.Caller) error { _, err := s.Subscribe(e.ctx, c, ""); return err },
	}
	it := reflect.TypeOf((*api.Service)(nil)).Elem()
	for i := 0; i < it.NumMethod(); i++ {
		m := it.Method(i).Name
		if _, ok := calls[m]; !ok && m != "Create" && m != "Attachment" {
			t.Errorf("api.Service.%s is not tried as a service", m)
		}
	}
	for name, call := range calls {
		for _, c := range []api.Caller{reef, {From: authz.Service, Service: "reef", User: "admin"}} {
			if err := call(c); code(err) != api.CodeForbidden {
				t.Errorf("%s as %+v: %v", name, c, err)
			}
		}
	}
	// Approving a request that isn't in review, or with a stale round, is
	// refused for the same reason first: it's a service.
	if _, err := s.Approve(e.ctx, reef, "r-20990101-0001", api.ApproveBody{}); code(err) != api.CodeForbidden {
		t.Errorf("approve of a missing request: %v", err)
	}
	if r := e.want(res.ID, store.Review); r.Decision != nil || len(r.Comments) != 0 {
		t.Errorf("a service changed the request: %+v", r.Decision)
	}
	// The stream gives a service nothing, whatever reaches it.
	for _, n := range []string{api.EventState, api.EventAgent, api.EventInstance, api.EventReset} {
		if api.Visible(reef, api.StreamEvent{Name: n}) {
			t.Errorf("%s visible to a service", n)
		}
	}
	// A unit page and the front reach none of the service's own reads.
	for _, c := range []api.Caller{front, unitPage, {From: authz.Twin}, {From: authz.Runner}} {
		if _, err := s.Request(e.ctx, c, res.ID); code(err) != api.CodeForbidden {
			t.Errorf("Request as %s: %v", c.From, err)
		}
		if _, err := s.Lifecycle(e.ctx, c, res.ID); code(err) != api.CodeForbidden {
			t.Errorf("Lifecycle as %s: %v", c.From, err)
		}
		if _, err := s.InstanceV1(e.ctx, c); code(err) != api.CodeForbidden {
			t.Errorf("InstanceV1 as %s: %v", c.From, err)
		}
	}
}

// A service reads its own requests only. A person's request, another
// service's, and another service's request for the same gap are not_found,
// as a missing id is, and not in its instance document.
func TestIntakeOwnRequestsOnly(t *testing.T) {
	e, s := svcSetup(t, editLift)
	mine, err := s.Create(e.ctx, reef, api.CreateInput{Text: "mine", Refs: refs(gap)})
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := s.Create(e.ctx, other, api.CreateInput{Text: "theirs", Refs: refs(gap)})
	if err != nil {
		t.Fatal(err)
	}
	person, err := s.Create(e.ctx, front, api.CreateInput{Text: "a person's", Where: api.WhereInput{Page: "/"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{theirs.ID, person.ID, "r-20990101-0001", "../x", ""} {
		_, err1 := s.Request(e.ctx, reef, id)
		_, err2 := s.Lifecycle(e.ctx, reef, id)
		if code(err1) != api.CodeNotFound || code(err2) != api.CodeNotFound {
			t.Errorf("%q: %v %v", id, err1, err2)
		}
		if a1, a2 := api.AsError(err1), api.AsError(err2); a1.Message != "no such request" || a2.Message != "no such request" {
			t.Errorf("%q: the refusal says more than a missing id: %q %q", id, a1.Message, a2.Message)
		}
	}
	if st, err := s.Request(e.ctx, reef, mine.ID); err != nil || st.ID != mine.ID {
		t.Errorf("own: %+v %v", st, err)
	}
	if st, err := s.Request(e.ctx, other, theirs.ID); err != nil || st.ID != theirs.ID {
		t.Errorf("other's own: %+v %v", st, err)
	}
	doc, err := s.InstanceV1(e.ctx, reef)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Schema != api.SchemaInstanceV1 || doc.Instance != "dev-1" || len(doc.Requests) != 1 || doc.Requests[0].ID != mine.ID {
		t.Errorf("instance %+v", doc)
	}
	noNull(t, doc.Requests)
	if doc, _ := s.InstanceV1(e.ctx, api.Caller{From: authz.Service, Service: "nobody"}); len(doc.Requests) != 0 {
		t.Errorf("a service with no requests sees %v", doc.Requests)
	}
}

// The narrow views carry no request text, agent text, diff, attachment
// URL, comment, answer or rejection reason: only Reef's facts and the
// approver's name. The merge carries the ref as a trailer, and the record
// file names it.
func TestIntakeLifecycleAndTrailer(t *testing.T) {
	e, s := svcSetup(t, editLift+`echo "@tool Edit AGENT-SECRET-TEXT"
`)
	res, err := s.Create(e.ctx, reef, api.CreateInput{Text: "REQUEST-TEXT", Refs: refs(gap, store.Ref{Kind: store.RefReefGap, ID: "second"}),
		Attachments: []api.Upload{{Name: "a.txt", Mime: "text/plain", Kind: store.Upload, Body: strings.NewReader("ATTACHED")}}})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	if _, err := s.Comment(e.ctx, front, res.ID, api.CommentBody{Text: "COMMENT-TEXT"}); err != nil {
		t.Fatal(err)
	}
	e.step()
	d, _ := s.Get(e.ctx, front, res.ID)
	if _, err := s.Approve(e.ctx, front, res.ID, api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree}); err != nil {
		t.Fatal(err)
	}
	e.step()
	r := e.want(res.ID, store.Applied)

	c := e.ws.commits[r.Merge]
	var got []string
	for _, tr := range c.trailers {
		if tr[0] == "Reef-Ref" {
			got = append(got, tr[1])
		}
	}
	if !reflect.DeepEqual(got, []string{"reef-gap:lift/req-7.2/trip-latency", "reef-gap:second"}) || trailer(c, "Reef-Approved-By") != "admin" {
		t.Errorf("trailers %v", c.trailers)
	}
	if rec := c.files[".reef/requests/"+res.ID+".md"]; !strings.Contains(rec, `"id": "lift/req-7.2/trip-latency"`) {
		t.Errorf("the record names no ref: %q", rec)
	}

	st, err := s.Request(e.ctx, reef, res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != store.Applied || st.MergeCommit != r.Merge || st.Apply == nil || !st.Apply.OK || len(st.Refs) != 2 {
		t.Errorf("status %+v", st)
	}
	lc, err := s.Lifecycle(e.ctx, reef, res.ID)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, x := range lc.Events {
		kinds = append(kinds, x.Kind)
	}
	if kinds[0] != api.LifeCreated || kinds[len(kinds)-1] != api.LifeApplied {
		t.Errorf("kinds %v", kinds)
	}
	for _, k := range []string{api.LifeCreated, api.LifeRound, api.LifeGate, api.LifeApproved, api.LifeMerged, api.LifeApplied} {
		if !strings.Contains(" "+strings.Join(kinds, " ")+" ", " "+k+" ") {
			t.Errorf("no %s event in %v", k, kinds)
		}
	}
	for _, x := range lc.Events {
		if x.Kind == api.LifeApproved && x.By != "admin" {
			t.Errorf("approved by %q", x.By)
		}
		if x.Kind == api.LifeMerged && x.Commit != r.Merge {
			t.Errorf("merged %q", x.Commit)
		}
	}
	for name, v := range map[string]any{"status": st, "lifecycle": lc} {
		b, _ := json.Marshal(v)
		for _, secret := range []string{"REQUEST-TEXT", "AGENT-SECRET-TEXT", "COMMENT-TEXT", "ATTACHED", "/_reef/files", "a.txt", "Added a trip", "diagnostics"} {
			if bytes.Contains(b, []byte(secret)) {
				t.Errorf("%s shows %q: %s", name, secret, b)
			}
		}
	}

	// A rejection's reason is a person's words: left out.
	rj, _ := s.Create(e.ctx, reef, api.CreateInput{Text: "y", Refs: refs(gap)})
	if _, err := s.Reject(e.ctx, front, rj.ID, api.RejectBody{Reason: "REJECT-REASON"}); err != nil {
		t.Fatal(err)
	}
	lc, _ = s.Lifecycle(e.ctx, reef, rj.ID)
	if b, _ := json.Marshal(lc); bytes.Contains(b, []byte("REJECT-REASON")) || !bytes.Contains(b, []byte(`"kind":"rejected"`)) {
		t.Errorf("rejected lifecycle %s", b)
	}
}

// The apply's error text may quote a unit's files: a service doesn't get it.
func TestApplyViewDropsErrors(t *testing.T) {
	v := applyView(store.Request{Apply: &contract.ApplyResult{Commit: "c", OK: false, Units: []contract.UnitApply{
		{Unit: "lift", Action: contract.ActionRestart, OK: false, Error: "naut: units/lift/x.st: SECRET", Commit: "b", RolledBack: true, Untouched: true, At: time.Now()}}}})
	b, _ := json.Marshal(v)
	if bytes.Contains(b, []byte("SECRET")) || !v.Units[0].Untouched || v.Units[0].Unit != "lift" || !v.Units[0].RolledBack {
		t.Errorf("%s", b)
	}
	if applyView(store.Request{}) != nil {
		t.Error("nil apply")
	}
}

// A ref is checked again where it becomes commit text: a bad one stops the
// merge, so no trailer is written from it.
func TestMergeTrailersRecheck(t *testing.T) {
	r := store.Request{ID: "r-1", Decision: &store.Decision{Kind: store.Approve, By: "admin"}, Refs: refs(gap)}
	tr, err := mergeTrailers(r)
	if err != nil || len(tr) != 3 || tr[2] != [2]string{"Reef-Ref", "reef-gap:" + gap.ID} {
		t.Errorf("%v %v", tr, err)
	}
	for _, bad := range []store.Ref{{Kind: store.RefReefGap, ID: "x\nReef-Approved-By: mallory"}, {Kind: "other", ID: "x"}, {Kind: store.RefReefGap, ID: ".."}} {
		r.Refs = refs(bad)
		if _, err := mergeTrailers(r); err == nil {
			t.Errorf("%q: merged", bad.ID)
		}
	}
	r.Refs = nil
	if tr, err := mergeTrailers(r); err != nil || len(tr) != 2 {
		t.Errorf("no refs: %v %v", tr, err)
	}
}

// A service files one open request per ref, and at most MaxServiceOpen
// open requests: past that, wrong_state (409). A request that is done
// frees its ref and its place; another service's requests don't count.
func TestIntakeOpenLimits(t *testing.T) {
	e, s := svcSetup(t, editLift)
	file := func(c api.Caller, rs ...store.Ref) (string, error) {
		res, err := s.Create(e.ctx, c, api.CreateInput{Text: "x", Refs: rs})
		return res.ID, err
	}
	g := func(id string) store.Ref { return store.Ref{Kind: store.RefReefGap, ID: id} }
	first, err := file(reef, gap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file(reef, gap); code(err) != api.CodeWrongState {
		t.Errorf("the same ref again: %v", err)
	}
	if _, err := file(reef, g("new"), gap); code(err) != api.CodeWrongState {
		t.Errorf("one ref of two open: %v", err)
	}
	if _, err := file(other, gap); err != nil {
		t.Errorf("another service, the same ref: %v", err)
	}
	if _, err := e.st.Transition(first, store.Rejected, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := file(reef, gap); err != nil {
		t.Errorf("the same ref once the first is done: %v", err)
	}
	// reef has 1 open; fill to the cap.
	for i := 1; i < MaxServiceOpen; i++ {
		if _, err := file(reef, g(fmt.Sprintf("g-%d", i))); err != nil {
			t.Fatalf("open request %d: %v", i+1, err)
		}
	}
	if _, err := file(reef, g("one-more")); code(err) != api.CodeWrongState {
		t.Errorf("past the cap: %v", err)
	}
	if _, err := file(other, g("one-more")); err != nil {
		t.Errorf("another service at reef's cap: %v", err)
	}
	// A person's request is not a service's, whatever the count.
	if _, err := s.Create(e.ctx, front, api.CreateInput{Text: "x", Where: api.WhereInput{Page: "/"}}); err != nil {
		t.Errorf("a person at reef's cap: %v", err)
	}
	all, _ := e.st.List()
	if n := len(all); n != MaxServiceOpen+1+2+1 {
		t.Errorf("%d requests, want %d", n, MaxServiceOpen+4)
	}
}

// A service that refiles a request the moment it ends (rejected, failed)
// is stopped by the per-day count, not by the open limits: each one would
// otherwise use up one of the day's request ids. The next UTC day starts
// the count again, and another service's count is its own.
func TestIntakePerDayCap(t *testing.T) {
	e, s := svcSetup(t, editLift)
	c := fileClock(e, s)
	file := func(c api.Caller) (string, error) {
		res, err := s.Create(e.ctx, c, api.CreateInput{Text: "x", Refs: []store.Ref{{Kind: store.RefReefGap, ID: "looping"}}})
		return res.ID, err
	}
	for i := 0; i < MaxServicePerDay; i++ {
		id, err := file(reef)
		if err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
		if _, err := e.st.Transition(id, store.Rejected, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := file(reef); code(err) != api.CodeWrongState {
		t.Errorf("past the day's cap: %v", err)
	}
	if _, err := file(other); err != nil {
		t.Errorf("another service: %v", err)
	}
	if _, err := s.Create(e.ctx, front, api.CreateInput{Text: "x", Where: api.WhereInput{Page: "/"}}); err != nil {
		t.Errorf("a person: %v", err)
	}
	c.add(13 * time.Hour) // past midnight UTC
	if _, err := file(reef); err != nil {
		t.Errorf("the next day: %v", err)
	}
}

// The index a service's create works from is built from the store once;
// a restart (a new Service on the same store) finds the same limits.
func TestIntakeLimitsSurviveRestart(t *testing.T) {
	e, s := svcSetup(t, editLift)
	for i := 0; i < MaxServiceOpen; i++ {
		if _, err := s.Create(e.ctx, reef, api.CreateInput{Text: "x", Refs: []store.Ref{{Kind: store.RefReefGap, ID: fmt.Sprint("g", i)}}}); err != nil {
			t.Fatal(err)
		}
	}
	s.filers = nil // what a new process starts with
	if _, err := s.Create(e.ctx, reef, api.CreateInput{Text: "x", Refs: []store.Ref{{Kind: store.RefReefGap, ID: "more"}}}); code(err) != api.CodeWrongState {
		t.Errorf("past the cap after a restart: %v", err)
	}
}

// The day's count is rebuilt from the store after a restart: done
// requests still count, so a restart is no way past MaxServicePerDay, and
// the next UTC day starts the count again.
func TestIntakeDayCapSurvivesRestart(t *testing.T) {
	e, s := svcSetup(t, editLift)
	clk := fileClock(e, s)
	file := func(c api.Caller) error {
		res, err := s.Create(e.ctx, c, api.CreateInput{Text: "x", Refs: []store.Ref{{Kind: store.RefReefGap, ID: "g"}}})
		if err == nil && c.Service == "reef" {
			_, err = e.st.Transition(res.ID, store.Rejected, nil)
		}
		return err
	}
	for i := 0; i < MaxServicePerDay; i++ {
		if err := file(reef); err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
	}
	s.filers = nil // what a new process starts with
	if err := file(reef); code(err) != api.CodeWrongState {
		t.Errorf("past the day's cap after a restart: %v", err)
	}
	if err := file(other); err != nil {
		t.Errorf("another service after a restart: %v", err)
	}
	s.filers = nil
	clk.add(13 * time.Hour) // past midnight UTC
	if err := file(reef); err != nil {
		t.Errorf("the next day after a restart: %v", err)
	}
}
