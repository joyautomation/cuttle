package front

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/session"
	"github.com/joyautomation/reef/internal/store"
)

const (
	frontO = "http://127.0.0.1:8080"
	unitO  = "http://127.0.0.1:18101"
	twinO  = "http://127.0.0.1:18150"
)

type fakeSvc struct {
	mu       sync.Mutex
	calls    []string
	caller   api.Caller
	created  api.CreateInput
	uploads  []string
	events   chan api.StreamEvent
	approved api.ApproveBody
	applied  api.ApplyNowBody
	again    api.ApplyAgainBody
	rolled   api.RolloutBody
	stopped  api.StopBody
	reverted api.RevertBody
	set      api.ValuesBody
}

func (s *fakeSvc) rec(c api.Caller, n string) {
	s.mu.Lock()
	s.calls = append(s.calls, n)
	s.caller = c
	s.mu.Unlock()
}
func (s *fakeSvc) Create(_ context.Context, c api.Caller, in api.CreateInput) (api.CreateResponse, error) {
	s.rec(c, "create")
	s.created = in
	for _, u := range in.Attachments {
		b, _ := io.ReadAll(u.Body)
		s.uploads = append(s.uploads, u.Name+":"+u.Mime+":"+string(b))
	}
	return api.CreateResponse{ID: "r1"}, nil
}
func (s *fakeSvc) List(_ context.Context, c api.Caller, _ api.ListQuery) (api.ListResponse, error) {
	s.rec(c, "list")
	return api.ListResponse{Requests: []api.Summary{}}, nil
}
func (s *fakeSvc) Get(_ context.Context, c api.Caller, id string) (api.Detail, error) {
	s.rec(c, "get")
	return api.Detail{}, store.ErrNotFound
}
func (s *fakeSvc) Lost(_ context.Context, c api.Caller, _ string) (api.LostResponse, error) {
	s.rec(c, "lost")
	return api.LostResponse{Units: map[string]api.LostUnit{"u": {Values: []api.LostValue{{Name: "LevelSP", Was: "71.5"}}}}}, nil
}
func (s *fakeSvc) Answer(_ context.Context, c api.Caller, _ string, _ api.AnswerBody) (api.Detail, error) {
	s.rec(c, "answer")
	return api.Detail{}, nil
}
func (s *fakeSvc) Comment(_ context.Context, c api.Caller, _ string, _ api.CommentBody) (api.Detail, error) {
	s.rec(c, "comment")
	return api.Detail{}, nil
}
func (s *fakeSvc) ValueList(_ context.Context, c api.Caller, _, unit string) (api.ValuesResponse, error) {
	s.rec(c, "value-list")
	return api.ValuesResponse{Unit: unit}, nil
}
func (s *fakeSvc) ValuesRound(_ context.Context, c api.Caller, _ string, _ api.ValuesRoundBody) (api.Detail, error) {
	s.rec(c, "values-round")
	return api.Detail{}, nil
}
func (s *fakeSvc) StartTwin(_ context.Context, c api.Caller, _ string) (api.TwinStarts, error) {
	s.rec(c, "start-twin")
	return api.TwinStarts{Starts: true}, nil
}
func (s *fakeSvc) SetValues(_ context.Context, c api.Caller, _ string, b api.ValuesBody) (api.ValuesResponse, error) {
	s.rec(c, "values")
	s.set = b
	return api.ValuesResponse{Unit: b.Unit}, nil
}
func (s *fakeSvc) Approve(_ context.Context, c api.Caller, _ string, b api.ApproveBody) (api.Detail, error) {
	s.rec(c, "approve")
	s.approved = b
	return api.Detail{}, nil
}
func (s *fakeSvc) ApplyNow(_ context.Context, c api.Caller, _ string, b api.ApplyNowBody) (api.Detail, error) {
	s.rec(c, "apply-now")
	s.applied = b
	return api.Detail{}, nil
}
func (s *fakeSvc) Rollout(_ context.Context, c api.Caller, _ string, b api.RolloutBody) (api.Detail, error) {
	s.rec(c, "rollout")
	s.rolled = b
	return api.Detail{}, nil
}
func (s *fakeSvc) ApplyAgain(_ context.Context, c api.Caller, _ string, b api.ApplyAgainBody) (api.Detail, error) {
	s.rec(c, "apply-again")
	s.again = b
	return api.Detail{}, nil
}
func (s *fakeSvc) Reject(_ context.Context, c api.Caller, _ string, _ api.RejectBody) (api.Detail, error) {
	s.rec(c, "reject")
	return api.Detail{}, nil
}
func (s *fakeSvc) ApprovePlan(_ context.Context, c api.Caller, _ string, _ api.PlanBody) (api.Detail, error) {
	s.rec(c, "plan")
	return api.Detail{}, nil
}
func (s *fakeSvc) FileStep(_ context.Context, c api.Caller, _ string, _ api.PlanStepBody) (api.CreateResponse, error) {
	s.rec(c, "plan-step")
	return api.CreateResponse{}, nil
}
func (s *fakeSvc) SteerPlan(_ context.Context, c api.Caller, _ string, _ api.PlanSteerBody) (api.Detail, error) {
	s.rec(c, "plan-steer")
	return api.Detail{}, nil
}
func (s *fakeSvc) Stop(_ context.Context, c api.Caller, _ string, b api.StopBody) (api.Detail, error) {
	s.rec(c, "stop")
	s.stopped = b
	return api.Detail{}, nil
}
func (s *fakeSvc) Revert(_ context.Context, c api.Caller, _ string, b api.RevertBody) (api.CreateResponse, error) {
	s.rec(c, "revert")
	s.reverted = b
	return api.CreateResponse{ID: "r2"}, nil
}
func (s *fakeSvc) Pickup(_ context.Context, c api.Caller, _ string, _ api.PickupBody) (api.Detail, error) {
	s.rec(c, "pickup")
	return api.Detail{}, nil
}
func (s *fakeSvc) Drop(_ context.Context, c api.Caller, _ string) (api.Detail, error) {
	s.rec(c, "drop")
	return api.Detail{}, nil
}
func (s *fakeSvc) Share(_ context.Context, c api.Caller, _ string) (api.Detail, error) {
	s.rec(c, "share")
	return api.Detail{}, nil
}
func (s *fakeSvc) Instance(context.Context, api.Caller) (api.InstanceStatus, error) {
	return api.InstanceStatus{}, nil
}
func (s *fakeSvc) Diagram(_ context.Context, c api.Caller, _, path string) (api.DiagramResponse, error) {
	s.rec(c, "diagram")
	return api.DiagramResponse{Path: path}, nil
}
func (s *fakeSvc) LogicDiagram(_ context.Context, c api.Caller, unit, task string) (api.LogicDiagramResponse, error) {
	s.rec(c, "logic")
	return api.LogicDiagramResponse{Unit: unit, Task: task}, nil
}
func (s *fakeSvc) Events(_ context.Context, c api.Caller, _ string) (api.EventsResponse, error) {
	s.rec(c, "events")
	return api.EventsResponse{}, nil
}
func (s *fakeSvc) Subscribe(ctx context.Context, c api.Caller, _ string) (<-chan api.StreamEvent, error) {
	s.rec(c, "subscribe")
	return s.events, nil
}
func (s *fakeSvc) Attachment(_ context.Context, rid, aid, token string) (store.Attachment, io.ReadCloser, error) {
	if token != "good" {
		return store.Attachment{}, nil, store.ErrNotFound
	}
	return store.Attachment{Name: "a\"b\r\n.png"}, io.NopCloser(strings.NewReader("<script>")), nil
}

func setup(t *testing.T) (*httptest.Server, *fakeSvc, *Front) {
	svc := &fakeSvc{events: make(chan api.StreamEvent, 4)}
	f := &Front{Service: svc, Token: "tok-0123456789abcdef", User: "dana",
		Origins: func() authz.Origins {
			return authz.Origins{Front: frontO, Units: map[string]string{unitO: "lift"}, Twins: map[string]string{twinO: "r1"}}
		},
		Instance:  func(context.Context) api.InstanceStatus { return api.InstanceStatus{Instance: "dev-1"} },
		Heartbeat: 50 * time.Millisecond, SpoolDir: t.TempDir(),
	}
	s := httptest.NewServer(f.Handler())
	t.Cleanup(s.Close)
	return s, svc, f
}

func do(t *testing.T, s *httptest.Server, f *Front, method, path, origin string, body io.Reader, hdr map[string]string, session bool) *http.Response {
	req, _ := http.NewRequest(method, s.URL+path, body)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if session {
		req.AddCookie(&http.Cookie{Name: sessionCookie(), Value: f.newSession()})
	}
	req.Header.Set(ReqHeader, "1")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func sessionCookie() string { return session.Cookie("") }

func errCode(t *testing.T, r *http.Response) string {
	var b api.ErrorBody
	json.NewDecoder(r.Body).Decode(&b)
	return b.Error.Code
}

func TestLoginSetsSessionCookieOnlyForRightToken(t *testing.T) {
	s, _, f := setup(t)
	r := do(t, s, f, "POST", "/_reef/login", frontO, strings.NewReader(`{"token":"nope"}`), nil, false)
	if r.StatusCode != 401 || len(r.Cookies()) != 0 {
		t.Fatalf("status %d cookies %v", r.StatusCode, r.Cookies())
	}
	r = do(t, s, f, "POST", "/_reef/login", frontO, strings.NewReader(`{"token":"tok-0123456789abcdef"}`), nil, false)
	if r.StatusCode != 204 || len(r.Cookies()) != 1 || !r.Cookies()[0].HttpOnly || r.Cookies()[0].SameSite != http.SameSiteStrictMode || r.Cookies()[0].Name != session.Cookie("") {
		t.Fatalf("status %d cookies %v", r.StatusCode, r.Cookies())
	}
	// A unit page can't log in.
	r = do(t, s, f, "POST", "/_reef/login", unitO, strings.NewReader(`{"token":"tok-0123456789abcdef"}`), nil, false)
	if r.StatusCode != 403 {
		t.Fatalf("unit login: %d", r.StatusCode)
	}
}

func TestNoSessionIs401(t *testing.T) {
	s, svc, f := setup(t)
	r := do(t, s, f, "GET", "/_reef/api/requests", frontO, nil, nil, false)
	if r.StatusCode != 401 || len(svc.calls) != 0 {
		t.Fatalf("%d %v", r.StatusCode, svc.calls)
	}
}

func TestOriginRulesReachService(t *testing.T) {
	s, svc, f := setup(t)
	post := func(path, origin, body string) *http.Response {
		return do(t, s, f, "POST", path, origin, strings.NewReader(body), nil, true)
	}
	// Approve from a twin page, a unit page and no Origin: refused, never reaches the service.
	for _, o := range []string{twinO, unitO, "", "null", "http://evil.example"} {
		r := post("/_reef/api/requests/r1/approve", o, `{"round":1,"commit":"c","tree":"t"}`)
		if r.StatusCode != 403 {
			t.Errorf("approve from %q: %d", o, r.StatusCode)
		}
	}
	if len(svc.calls) != 0 {
		t.Fatalf("service reached: %v", svc.calls)
	}
	// From the front: allowed.
	if r := post("/_reef/api/requests/r1/approve", frontO, `{"round":1,"commit":"c","tree":"t"}`); r.StatusCode != 200 {
		t.Fatalf("front approve: %d", r.StatusCode)
	}
	if svc.approved.Round != 1 || svc.caller.User != "dana" || svc.caller.From != authz.Front {
		t.Fatalf("%+v", svc.caller)
	}
	// The stop route: the front only, with the phase the person saw.
	for _, o := range []string{twinO, unitO, ""} {
		if r := post("/_reef/api/requests/r1/stop", o, `{"phase":"ci"}`); r.StatusCode != 403 {
			t.Errorf("stop from %q: %d", o, r.StatusCode)
		}
	}
	for body, want := range map[string][]string{`{"together":["r-3","r-1"]}`: {"r-3", "r-1"}, `{}`: nil, ``: nil} {
		if r := post("/_reef/api/requests/r1/revert", frontO, body); r.StatusCode != 201 || !slices.Equal(svc.reverted.Together, want) {
			t.Errorf("revert with %q: %d %+v", body, r.StatusCode, svc.reverted)
		}
	}
	svc.reverted = api.RevertBody{Together: []string{"none"}}
	for _, body := range []string{`{"together":"r-3"}`, `{"also":["r-3"]}`, `{`, `{}{}`} {
		if r := post("/_reef/api/requests/r1/revert", frontO, body); r.StatusCode != 400 || svc.reverted.Together[0] != "none" {
			t.Errorf("revert with %q: %d %+v", body, r.StatusCode, svc.reverted)
		}
	}
	if r := post("/_reef/api/requests/r1/stop", frontO, `{"phase":"push"}`); r.StatusCode != 200 || svc.stopped.Phase != "push" {
		t.Fatalf("front stop: %d %+v", r.StatusCode, svc.stopped)
	}
	if r := post("/_reef/api/requests/r1/stop", frontO, `{"phase":"checks","round":2,"reason":"no"}`); r.StatusCode != 200 || svc.stopped != (api.StopBody{Phase: "checks", Round: 2, Reason: "no"}) {
		t.Fatalf("a withdrawal: %d %+v", r.StatusCode, svc.stopped)
	}
	// Putting a revert on the plant before its push: the front only, with all that it saw.
	saw := `{"round":2,"commit":"c","tree":"t","at":"2026-12-24T01:02:03.123456789Z","why":"down","along":["r-5"]}`
	for _, o := range []string{twinO, unitO, "", "null"} {
		if r := post("/_reef/api/requests/r1/apply-now", o, saw); r.StatusCode != 403 {
			t.Errorf("apply-now from %q: %d", o, r.StatusCode)
		}
	}
	if r := post("/_reef/api/requests/r1/apply-now", frontO, saw); r.StatusCode != 200 || svc.applied.Round != 2 || svc.applied.Commit != "c" ||
		svc.applied.Tree != "t" || svc.applied.At.Nanosecond() != 123456789 || svc.applied.Why != "down" || len(svc.applied.Along) != 1 {
		t.Fatalf("front apply-now: %d %+v", r.StatusCode, svc.applied)
	}
	// And once more: the front only, with the result that it saw.
	saw = `{"result":0}`
	for _, o := range []string{twinO, unitO, "", "null"} {
		if r := post("/_reef/api/requests/r1/apply-again", o, saw); r.StatusCode != 403 {
			t.Errorf("apply-again from %q: %d", o, r.StatusCode)
		}
	}
	if r := post("/_reef/api/requests/r1/apply-again", frontO, saw); r.StatusCode != 200 || svc.again.Result == nil || *svc.again.Result != 0 {
		t.Fatalf("front apply-again: %d %+v", r.StatusCode, svc.again)
	}
	// The way from one instance to the next: the front only too, with what it saw.
	step := `{"do":"again","seen":"1-7"}`
	for _, o := range []string{twinO, unitO, "", "null"} {
		if r := post("/_reef/api/requests/r1/rollout", o, step); r.StatusCode != 403 {
			t.Errorf("rollout from %q: %d", o, r.StatusCode)
		}
	}
	if r := post("/_reef/api/requests/r1/rollout", frontO, step); r.StatusCode != 200 || !reflect.DeepEqual(svc.rolled, api.RolloutBody{Do: "again", Seen: "1-7"}) {
		t.Fatalf("front rollout: %d %+v", r.StatusCode, svc.rolled)
	}
	// A page from before the results had numbers names none.
	if r := post("/_reef/api/requests/r1/apply-again", frontO, `{"applied_at":"2026-12-24T01:02:03.123456789Z"}`); r.StatusCode != 200 || svc.again.Result != nil {
		t.Fatalf("an old page's apply-again: %d %+v", r.StatusCode, svc.again)
	}
	// The share route: the front only.
	for _, o := range []string{twinO, unitO, ""} {
		if r := post("/_reef/api/requests/r1/share", o, ""); r.StatusCode != 403 {
			t.Errorf("share from %q: %d", o, r.StatusCode)
		}
	}
	if r := post("/_reef/api/requests/r1/share", frontO, ""); r.StatusCode != 200 || svc.calls[len(svc.calls)-1] != "share" {
		t.Fatalf("front share: %d %v", r.StatusCode, svc.calls)
	}
	for _, o := range []string{twinO, unitO, "", "null"} {
		if r := post("/_reef/api/requests/r1/values-round", o, `{"commit":"c","version":1}`); r.StatusCode != 403 {
			t.Errorf("values-round from %q: %d", o, r.StatusCode)
		}
	}
	if r := post("/_reef/api/requests/r1/values-round", frontO, `{"commit":"c","version":1}`); r.StatusCode != 200 || svc.calls[len(svc.calls)-1] != "values-round" {
		t.Fatalf("front values-round: %d %v", r.StatusCode, svc.calls)
	}
	for _, o := range []string{twinO, unitO, "", "null"} {
		if r := post("/_reef/api/requests/r1/start-twin", o, ""); r.StatusCode != 403 {
			t.Errorf("start-twin from %q: %d", o, r.StatusCode)
		}
	}
	if r := post("/_reef/api/requests/r1/start-twin", frontO, ""); r.StatusCode != 200 || svc.calls[len(svc.calls)-1] != "start-twin" {
		t.Fatalf("front start-twin: %d %v", r.StatusCode, svc.calls)
	}
	// A person's values for the change: the front only, as is the list of them.
	vals := `{"unit":"tank","commit":"c","version":3,"set":{"setpoint/SP/init":"62.5","setpoint/SP/max":null}}`
	for _, o := range []string{twinO, unitO, "", "null"} {
		if r := post("/_reef/api/requests/r1/values", o, vals); r.StatusCode != 403 {
			t.Errorf("values from %q: %d", o, r.StatusCode)
		}
		if r := do(t, s, f, "GET", "/_reef/api/requests/r1/value-list", o, nil, nil, true); o != "" && r.StatusCode != 403 {
			t.Errorf("value-list from %q: %d", o, r.StatusCode)
		}
	}
	if r := post("/_reef/api/requests/r1/values", frontO, vals); r.StatusCode != 200 || svc.set.Unit != "tank" || svc.set.Commit != "c" || svc.set.Version != 3 ||
		len(svc.set.Set) != 2 || *svc.set.Set["setpoint/SP/init"] != "62.5" || svc.set.Set["setpoint/SP/max"] != nil {
		t.Fatalf("front values: %d %+v", r.StatusCode, svc.set)
	}
	if r := post("/_reef/api/requests/r1/values", frontO, `{"set":{"setpoint/SP/init":62.5}}`); r.StatusCode != 400 {
		t.Errorf("a value that is no text: %d", r.StatusCode)
	}
	if r := do(t, s, f, "GET", "/_reef/api/requests/r1/value-list?unit=tank", frontO, nil, nil, true); r.StatusCode != 200 || svc.calls[len(svc.calls)-1] != "value-list" {
		t.Errorf("front value-list: %d %v", r.StatusCode, svc.calls)
	}
	// A twin gets no CORS grant on the API.
	r := do(t, s, f, "GET", "/_reef/api/requests", twinO, nil, nil, true)
	if r.StatusCode != 403 || r.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("twin list: %d acao=%q", r.StatusCode, r.Header.Get("Access-Control-Allow-Origin"))
	}
	// A unit page may list, with CORS and credentials.
	r = do(t, s, f, "GET", "/_reef/api/requests", unitO, nil, nil, true)
	if r.StatusCode != 200 || r.Header.Get("Access-Control-Allow-Origin") != unitO || r.Header.Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("unit list: %d %v", r.StatusCode, r.Header)
	}
}

func multipartBody(parts map[string]string, files ...[3]string) (*bytes.Buffer, string) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for k, v := range parts {
		mw.WriteField(k, v)
	}
	for _, f := range files {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", `form-data; name="`+f[0]+`"; filename="`+f[1]+`"`)
		h.Set("Content-Type", f[2])
		w, _ := mw.CreatePart(h)
		w.Write([]byte("PAYLOAD"))
	}
	mw.Close()
	return &b, mw.FormDataContentType()
}

func TestCreateTakesUnitFromOriginNotBody(t *testing.T) {
	s, svc, f := setup(t)
	body, ct := multipartBody(map[string]string{
		"text":  "make it\x00 blue",
		"where": `{"unit":"other","instance":"x","page":"/hmi\u0007"}`,
	}, [3]string{"attachments", "notes.txt", "text/plain"})
	r := do(t, s, f, "POST", "/_reef/api/requests", unitO, body, map[string]string{"Content-Type": ct}, true)
	if r.StatusCode != 201 {
		t.Fatalf("%d %s", r.StatusCode, errCode(t, r))
	}
	if svc.caller.Unit != "lift" || svc.caller.From != authz.Unit {
		t.Fatalf("caller %+v", svc.caller)
	}
	if svc.created.Text != "make it blue" || svc.created.Where.Page != "/hmi" {
		t.Fatalf("%+v", svc.created)
	}
	if len(svc.uploads) != 1 || svc.uploads[0] != "notes.txt:text/plain:PAYLOAD" {
		t.Fatalf("%v", svc.uploads)
	}
}

func TestCreateRefusals(t *testing.T) {
	s, _, f := setup(t)
	try := func(parts map[string]string, files ...[3]string) (int, string) {
		body, ct := multipartBody(parts, files...)
		r := do(t, s, f, "POST", "/_reef/api/requests", unitO, body, map[string]string{"Content-Type": ct}, true)
		return r.StatusCode, errCode(t, r)
	}
	if c, code := try(map[string]string{"text": " "}); c != 400 || code != "validation" {
		t.Errorf("empty text: %d %s", c, code)
	}
	if c, code := try(map[string]string{"text": "x"}, [3]string{"attachments", "a.exe", "application/octet-stream"}); c != 415 || code != "bad_type" {
		t.Errorf("exe: %d %s", c, code)
	}
	if c, code := try(map[string]string{"text": "x"}, [3]string{"attachments", "a.png", "image/png"}); c != 415 {
		t.Errorf("fake png: %d %s", c, code)
	}
	if c, _ := try(map[string]string{"text": "x", "bogus": "1"}); c != 400 {
		t.Errorf("unknown part: %d", c)
	}
	many := make([][3]string, 11)
	for i := range many {
		many[i] = [3]string{"attachments", "a.txt", "text/plain"}
	}
	if c, code := try(map[string]string{"text": "x"}, many...); c != 413 || code != "too_large" {
		t.Errorf("11 files: %d %s", c, code)
	}
	r := do(t, s, f, "POST", "/_reef/api/requests", unitO, strings.NewReader("{}"), map[string]string{"Content-Type": "application/json"}, true)
	if r.StatusCode != 400 {
		t.Errorf("json create: %d", r.StatusCode)
	}
}

// The personal part is exactly "true" or "false", once; absent is false.
func TestCreatePersonal(t *testing.T) {
	for v, want := range map[string]bool{"true": true, "false": false, "-": false} {
		s, svc, f := setup(t)
		parts := map[string]string{"text": "x", "personal": v}
		if v == "-" {
			delete(parts, "personal")
		}
		body, ct := multipartBody(parts)
		r := do(t, s, f, "POST", "/_reef/api/requests", unitO, body, map[string]string{"Content-Type": ct}, true)
		if r.StatusCode != 201 || svc.created.Personal != want {
			t.Errorf("personal %q: %d %+v", v, r.StatusCode, svc.created)
		}
	}
	s, svc, f := setup(t)
	send := func(vs ...string) string {
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		mw.WriteField("text", "x")
		for _, v := range vs {
			mw.WriteField("personal", v)
		}
		mw.Close()
		return errCode(t, do(t, s, f, "POST", "/_reef/api/requests", frontO, &b, map[string]string{"Content-Type": mw.FormDataContentType()}, true))
	}
	for _, vs := range [][]string{{""}, {"1"}, {"TRUE"}, {"true "}, {"true", "true"}, {"true", "false"}} {
		if c := send(vs...); c != api.CodeValidation {
			t.Errorf("personal %q: %q", vs, c)
		}
	}
	if c := send(strings.Repeat("x", 100)); c != api.CodeTooLarge {
		t.Errorf("a long value: %q", c)
	}
	if len(svc.calls) != 0 {
		t.Errorf("service reached: %v", svc.calls)
	}
}

func TestStrictJSONAndNotFound(t *testing.T) {
	s, _, f := setup(t)
	r := do(t, s, f, "POST", "/_reef/api/requests/r1/comment", frontO, strings.NewReader(`{"text":"a","extra":1}`), nil, true)
	if r.StatusCode != 400 {
		t.Fatalf("extra field: %d", r.StatusCode)
	}
	r = do(t, s, f, "GET", "/_reef/api/requests/r1", frontO, nil, nil, true)
	if r.StatusCode != 404 || errCode(t, r) != "not_found" {
		t.Fatalf("get: %d", r.StatusCode)
	}
	r = do(t, s, f, "GET", "/_reef/api/requests/..%2f..", frontO, nil, nil, true)
	if r.StatusCode != 404 {
		t.Fatalf("bad id: %d", r.StatusCode)
	}
}

func TestStreamSendsEventsAndHeartbeat(t *testing.T) {
	s, svc, f := setup(t)
	svc.events <- api.StreamEvent{Seq: "7", Name: api.EventState, State: &api.StateEvent{ID: "r1", State: "working", Round: 1}}
	req, _ := http.NewRequest("GET", s.URL+"/_reef/api/stream", nil)
	req.Header.Set("Origin", frontO)
	req.AddCookie(&http.Cookie{Name: session.Cookie(""), Value: f.newSession()})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal(resp.Header)
	}
	got := make(chan string, 1)
	go func() {
		var sb strings.Builder
		buf := make([]byte, 256)
		for !strings.Contains(sb.String(), ": hb") {
			n, err := resp.Body.Read(buf)
			sb.Write(buf[:n])
			if err != nil {
				break
			}
		}
		got <- sb.String()
	}()
	select {
	case out := <-got:
		if !strings.Contains(out, "id: 7\nevent: request.state\ndata: {") || !strings.Contains(out, ": hb") {
			t.Fatalf("%q", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no stream output")
	}
}

func TestAttachmentIsCookielessDownload(t *testing.T) {
	s, _, f := setup(t)
	r := do(t, s, f, "GET", "/_reef/files/r1/a1/good", "", nil, nil, false)
	if r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
	cd := r.Header.Get("Content-Disposition")
	if !strings.HasPrefix(cd, "attachment;") || strings.ContainsAny(cd, "\r\n") || r.Header.Get("X-Content-Type-Options") != "nosniff" ||
		r.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("%v", r.Header)
	}
	if r = do(t, s, f, "GET", "/_reef/files/r1/a1/bad", "", nil, nil, false); r.StatusCode != 404 {
		t.Fatal(r.StatusCode)
	}
}

func TestOverlayAssetCORSForTwinPages(t *testing.T) {
	s, _, f := setup(t)
	f.Assets = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "js") })
	s.Config.Handler = f.Handler()
	r := do(t, s, f, "GET", "/_reef/overlay.js", twinO, nil, nil, false)
	if r.StatusCode != 200 || r.Header.Get("Access-Control-Allow-Origin") != twinO {
		t.Fatalf("%d %v", r.StatusCode, r.Header)
	}
	r = do(t, s, f, "GET", "/_reef/overlay.js", "http://evil.example", nil, nil, false)
	if r.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("granted to a stranger")
	}
}

func TestInstanceFromRuntime(t *testing.T) {
	s, _, f := setup(t)
	r := do(t, s, f, "GET", "/_reef/api/instance", frontO, nil, nil, true)
	var st api.InstanceStatus
	json.NewDecoder(r.Body).Decode(&st)
	if r.StatusCode != 200 || st.Instance != "dev-1" {
		t.Fatalf("%d %+v", r.StatusCode, st)
	}
	if r = do(t, s, f, "GET", "/_reef/api/instance", unitO, nil, nil, true); r.StatusCode != 403 {
		t.Fatalf("unit instance: %d", r.StatusCode)
	}
}

func TestAPIGetNeedsReqHeaderAndAnswersCORP(t *testing.T) {
	s, svc, f := setup(t)
	r := do(t, s, f, "GET", "/_reef/api/requests", frontO, nil, map[string]string{ReqHeader: ""}, true)
	if r.StatusCode != 403 || len(svc.calls) != 0 {
		t.Fatalf("no header: %d %v", r.StatusCode, svc.calls)
	}
	r = do(t, s, f, "GET", "/_reef/api/requests", frontO, nil, nil, true)
	if r.StatusCode != 200 || r.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" || r.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("%d %v", r.StatusCode, r.Header)
	}
	// No CORS grant on a refusal.
	r = do(t, s, f, "GET", "/_reef/api/requests", unitO, nil, nil, false)
	if r.StatusCode != 401 || r.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("%d %v", r.StatusCode, r.Header)
	}
	// The attachment path carries both too.
	r = do(t, s, f, "GET", "/_reef/files/r1/a1/good", "", nil, nil, false)
	if r.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Fatalf("%v", r.Header)
	}
}

func TestPreflightAllowsReqHeader(t *testing.T) {
	s, _, f := setup(t)
	r := do(t, s, f, "OPTIONS", "/_reef/api/requests", unitO, nil, nil, false)
	if r.StatusCode != 204 || !strings.Contains(r.Header.Get("Access-Control-Allow-Headers"), "X-Reef-Req") {
		t.Fatalf("%d %v", r.StatusCode, r.Header)
	}
}

func TestShellServedOnRootAndLogin(t *testing.T) {
	s, _, f := setup(t)
	for _, p := range []string{"/_reef/", "/_reef/index.html", "/_reef/login"} {
		r := do(t, s, f, "GET", p, "", nil, nil, false)
		b, _ := io.ReadAll(r.Body)
		if r.StatusCode != 200 || !strings.Contains(string(b), `<script type="module" src="/_reef/overlay.js">`) ||
			r.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" || r.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: %d %v", p, r.StatusCode, r.Header)
		}
	}
}

func TestLoginLimiterLogoutAndSecureCookie(t *testing.T) {
	s, _, f := setup(t)
	for i := 0; i < loginPerIP; i++ {
		if r := do(t, s, f, "POST", "/_reef/login", frontO, strings.NewReader(`{"token":"x"}`), nil, false); r.StatusCode != 401 {
			t.Fatalf("fail %d: %d", i, r.StatusCode)
		}
	}
	r := do(t, s, f, "POST", "/_reef/login", frontO, strings.NewReader(`{"token":"tok-0123456789abcdef"}`), nil, false)
	if r.StatusCode != 429 || r.Header.Get("Retry-After") == "" {
		t.Fatalf("limiter: %d %v", r.StatusCode, r.Header)
	}
	// Logout kills the session.
	id := f.newSession()
	req, _ := http.NewRequest("POST", s.URL+"/_reef/logout", nil)
	req.Header.Set("Origin", frontO)
	req.Header.Set(ReqHeader, "1")
	req.AddCookie(&http.Cookie{Name: session.Cookie(""), Value: id})
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("logout %d", resp.StatusCode)
	}
	req, _ = http.NewRequest("GET", s.URL+"/_reef/api/requests", nil)
	req.Header.Set(ReqHeader, "1")
	req.AddCookie(&http.Cookie{Name: session.Cookie(""), Value: id})
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("after logout %d", resp.StatusCode)
	}
	if CheckToken("short") == nil || CheckToken(strings.Repeat("a", MinTokenLen)) != nil {
		t.Fatal("CheckToken")
	}
	if a, b := f.newSession(), f.newSession(); a == b {
		t.Fatal("session ids repeat")
	}
}

func TestStreamFiltersForUnitAndCapsLastEventID(t *testing.T) {
	s, svc, f := setup(t)
	svc.events <- api.StreamEvent{Seq: "1", Name: api.EventAgent, Agent: &api.AgentEvent{}}
	svc.events <- api.StreamEvent{Seq: "2", Name: api.EventState, Unit: "overview", State: &api.StateEvent{ID: "r0", State: "working", Round: 1}}
	svc.events <- api.StreamEvent{Seq: "3", Name: api.EventReset}
	svc.events <- api.StreamEvent{Seq: "4", Name: api.EventState, Unit: "lift", State: &api.StateEvent{ID: "r1", State: "working", Round: 1}}
	req, _ := http.NewRequest("GET", s.URL+"/_reef/api/stream", nil)
	req.Header.Set("Origin", unitO)
	req.Header.Set("Last-Event-ID", "e-0")
	req.AddCookie(&http.Cookie{Name: session.Cookie(""), Value: f.newSession()})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var sb strings.Builder
	buf := make([]byte, 512)
	for !strings.Contains(sb.String(), "id: 4") {
		n, err := resp.Body.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	// The unit page gets the reset and its own unit's state, not agent
	// text or another unit's request.
	got := sb.String()
	if strings.Contains(got, "request.event") || strings.Contains(got, "id: 1") || strings.Contains(got, "id: 2") ||
		!strings.Contains(got, "id: 3\nevent: reset\ndata: {}") || !strings.Contains(got, "id: 4") {
		t.Fatalf("%q", got)
	}
	req, _ = http.NewRequest("GET", s.URL+"/_reef/api/stream", nil)
	req.Header.Set("Origin", frontO)
	req.Header.Set("Last-Event-ID", strings.Repeat("x", 500))
	req.AddCookie(&http.Cookie{Name: session.Cookie(""), Value: f.newSession()})
	r2, _ := http.DefaultClient.Do(req)
	r2.Body.Close()
	if r2.StatusCode != 400 {
		t.Fatalf("long Last-Event-ID: %d", r2.StatusCode)
	}
}

func TestCleanDropsInvisibleAndSniffs(t *testing.T) {
	if got := clean("a b c‮d​e", true); got != "abcde" {
		t.Fatalf("%q", got)
	}
	if !sniffOK("image/svg+xml", []byte("<?xml version='1.0'?><svg/>")) || sniffOK("image/svg+xml", []byte("hello")) {
		t.Fatal("svg")
	}
	if !sniffOK("text/csv", []byte("a,b\n1,é")) || sniffOK("text/plain", []byte("a\x00b")) || sniffOK("text/plain", []byte{0xff, 0xfe, 'a'}) {
		t.Fatal("text")
	}
}

func TestLoginBurstIsMeteredAndPerIP(t *testing.T) {
	s, _, f := setup(t)
	// A burst of concurrent guesses: at most loginPerIP are evaluated.
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest("POST", s.URL+"/_reef/login", strings.NewReader(`{"token":"x"}`))
			req.Header.Set("Origin", frontO)
			req.Header.Set(ReqHeader, "1")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return
			}
			resp.Body.Close()
			mu.Lock()
			codes[resp.StatusCode]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if codes[401] != loginPerIP || codes[429] != 60-loginPerIP {
		t.Fatalf("%v", codes)
	}
	// Another source address is not locked out by that flood.
	f.mu.Lock()
	for i := 0; i < loginPerIP; i++ {
		f.fails["10.9.9.9"] = append(f.fails["10.9.9.9"], time.Now())
	}
	f.mu.Unlock()
	if ok, _ := f.reserveLogin("192.0.2.7", ""); !ok {
		t.Fatal("another IP was locked out")
	}
	if ok, _ := f.reserveLogin("10.9.9.9", ""); ok {
		t.Fatal("flooding IP not limited")
	}
	// A successful login gives its slot back.
	ip := "192.0.2.8"
	for i := 0; i < loginPerIP; i++ {
		f.reserveLogin(ip, "")
	}
	f.releaseLogin(ip, "")
	if ok, _ := f.reserveLogin(ip, ""); !ok {
		t.Fatal("release did not free a slot")
	}
}

func TestShadowedCookieStillAuthenticates(t *testing.T) {
	s, _, f := setup(t)
	req, _ := http.NewRequest("GET", s.URL+"/_reef/api/requests", nil)
	req.Header.Set(ReqHeader, "1")
	req.AddCookie(&http.Cookie{Name: session.Cookie(""), Value: "x"})
	req.AddCookie(&http.Cookie{Name: session.Cookie(""), Value: f.newSession()})
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("%d", resp.StatusCode)
	}
}

func TestStreamCap(t *testing.T) {
	s, _, f := setup(t)
	f.init()
	f.mu.Lock()
	f.streams = maxStreams
	f.mu.Unlock()
	req, _ := http.NewRequest("GET", s.URL+"/_reef/api/stream", nil)
	req.Header.Set("Origin", frontO)
	req.AddCookie(&http.Cookie{Name: session.Cookie(""), Value: f.newSession()})
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 503 {
		t.Fatalf("%d", resp.StatusCode)
	}
}

func TestAssetHandlerCachesHashedNames(t *testing.T) {
	fsys := fstest.MapFS{
		"overlay.js":                {Data: []byte("a")},
		"chunks/monaco-Ab3dEf90.js": {Data: []byte("b")},
		".gitkeep":                  {Data: nil},
		"overlay-controller.js":     {Data: []byte("c")},
		"overlay-v2-final.js":       {Data: []byte("e")},
		"a/.hidden/x.js":            {Data: []byte("d")},
	}
	s, _, f := setup(t)
	f.Assets = AssetHandler(fsys)
	s.Config.Handler = f.Handler()
	get := func(p string) *http.Response { return do(t, s, f, "GET", p, twinO, nil, nil, false) }
	if r := get("/_reef/overlay.js"); r.StatusCode != 200 || r.Header.Get("Cache-Control") != "no-cache" || r.Header.Get("Access-Control-Allow-Credentials") != "" || r.Header.Get("Access-Control-Allow-Origin") != twinO {
		t.Fatalf("%d %v", r.StatusCode, r.Header)
	}
	if r := get("/_reef/chunks/monaco-Ab3dEf90.js"); r.StatusCode != 200 || !strings.Contains(r.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("%d %v", r.StatusCode, r.Header)
	}
	if r := get("/_reef/overlay-controller.js"); r.StatusCode != 200 || strings.Contains(r.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("not a hashed name: %d %v", r.StatusCode, r.Header)
	}
	if r := get("/_reef/overlay-v2-final.js"); r.StatusCode != 200 || strings.Contains(r.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("v2-final: %d %v", r.StatusCode, r.Header)
	}
	for _, p := range []string{"/_reef/a/.hidden/x.js", "/_reef/.gitkeep", "/_reef/chunks/", "/_reef/nope.js"} {
		if r := get(p); r.StatusCode != 404 {
			t.Errorf("%s: %d", p, r.StatusCode)
		}
	}
}

// GET /requests/{id}/diagram?path= is the front's alone, with a session, and
// the path reaches the service as given.
func TestDiagramRoute(t *testing.T) {
	s, _, f := setup(t)
	p := "/_reef/api/requests/r1/diagram?path=units/lift/programs/seal.ld"
	for _, o := range []string{twinO, unitO} {
		if r := do(t, s, f, "GET", p, o, nil, nil, true); r.StatusCode != 403 {
			t.Errorf("from %q: %d", o, r.StatusCode)
		}
	}
	if r := do(t, s, f, "GET", p, "", nil, nil, false); r.StatusCode != 401 {
		t.Errorf("no session: %d", r.StatusCode)
	}
	if r := do(t, s, f, "POST", p, frontO, nil, nil, true); r.StatusCode == 200 {
		t.Errorf("POST answered 200")
	}
	r := do(t, s, f, "GET", p, "", nil, nil, true)
	var got api.DiagramResponse
	if err := json.NewDecoder(r.Body).Decode(&got); err != nil || r.StatusCode != 200 || got.Path != "units/lift/programs/seal.ld" {
		t.Fatalf("%d %+v %v", r.StatusCode, got, err)
	}
}

// A browser keeps hashed files for a year: a copy loaded with no Origin has no
// grant in it, so every answer says that it depends on the Origin.
func TestAssetsAlwaysVaryOnOrigin(t *testing.T) {
	s, _, f := setup(t)
	f.Assets = AssetHandler(fstest.MapFS{"monaco-Ab3dEf90.js": {Data: []byte("a")}})
	s.Config.Handler = f.Handler()
	for origin, grant := range map[string]string{"": "", unitO: unitO, "http://evil.example": ""} {
		r := do(t, s, f, "GET", "/_reef/monaco-Ab3dEf90.js", origin, nil, nil, false)
		if v := r.Header.Values("Vary"); r.StatusCode != 200 || len(v) != 1 || v[0] != "Origin" || r.Header.Get("Access-Control-Allow-Origin") != grant {
			t.Errorf("origin %q: %d Vary %v ACAO %q", origin, r.StatusCode, v, r.Header.Get("Access-Control-Allow-Origin"))
		}
	}
}

// The diagram viewer's page and files: loadable from the opaque origin of a
// sandboxed frame, sandboxed and cut off from the network when opened on
// their own, framed only by our pages. Nothing else under /_reef/ gets
// these headers.
func TestDiagramAssetHeaders(t *testing.T) {
	fsys := fstest.MapFS{
		"overlay.js":           {Data: []byte("a")},
		"diagram/host.html":    {Data: []byte("<!doctype html>")},
		"diagram/fbd-flow.js":  {Data: []byte("b")},
		"diagram/.hidden/x.js": {Data: []byte("c")},
		"diagramother/x.js":    {Data: []byte("d")},
	}
	s, _, f := setup(t)
	f.Assets = AssetHandler(fsys)
	s.Config.Handler = f.Handler()
	get := func(p string) *http.Response { return do(t, s, f, "GET", p, "", nil, nil, false) }
	for _, p := range []string{"/_reef/diagram/host.html", "/_reef/diagram/fbd-flow.js"} {
		r := get(p)
		if r.StatusCode != 200 || r.Header.Get("Cross-Origin-Resource-Policy") != "cross-origin" || r.Header.Get("Access-Control-Allow-Origin") != "*" ||
			r.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s: %d %v", p, r.StatusCode, r.Header)
		}
		csp := r.Header.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "script-src 'self'", "connect-src 'none'", "sandbox allow-scripts", "base-uri 'none'", "form-action 'none'",
			"frame-ancestors", frontO, unitO, twinO} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: CSP %q lacks %q", p, csp, want)
			}
		}
		if strings.Contains(csp, "allow-same-origin") || strings.Contains(csp, "*") || strings.Contains(csp, "unsafe-eval") || strings.Contains(csp, "script-src 'self' 'unsafe") {
			t.Errorf("%s: CSP too open: %q", p, csp)
		}
	}
	for _, p := range []string{"/_reef/overlay.js", "/_reef/diagramother/x.js"} {
		r := get(p)
		if r.StatusCode != 200 || r.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" || r.Header.Get("Content-Security-Policy") != "" {
			t.Errorf("%s: %d %v", p, r.StatusCode, r.Header)
		}
	}
	if r := get("/_reef/diagram/.hidden/x.js"); r.StatusCode != 404 {
		t.Errorf("hidden: %d", r.StatusCode)
	}
	if r := do(t, s, f, "POST", "/_reef/diagram/host.html", frontO, nil, nil, true); r.StatusCode != 404 {
		t.Errorf("POST: %d", r.StatusCode)
	}
}

// rawGet sends the path exactly as written (no cleaning, no redirects
// followed): browsers normalise %2e but never %2f.
func rawGet(t *testing.T, s *httptest.Server, raw string) *http.Response {
	t.Helper()
	req, err := http.NewRequest("GET", s.URL+raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(ReqHeader, "1")
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// The diagram page is reachable only by its clean path, where its headers
// are chosen: any other spelling of it (a "." or ".." segment behind an
// encoded slash) is a 404, never the viewer without its CSP, sandbox and
// frame-ancestors on Reef's own origin.
func TestEncodedPathsNeverReachTheViewerWithoutItsHeaders(t *testing.T) {
	fsys := fstest.MapFS{
		"overlay.js":          {Data: []byte("a")},
		"diagram/host.html":   {Data: []byte("<!doctype html>")},
		"diagram/host.js":     {Data: []byte("b")},
		"diagram/fbd-flow.js": {Data: []byte("c")},
	}
	s, _, f := setup(t)
	f.Assets = AssetHandler(fsys)
	s.Config.Handler = f.Handler()
	for _, p := range []string{
		"/_reef/.%2fdiagram/host.html", "/_reef/x%2f..%2fdiagram/host.html", "/_reef/x%2F..%2Fdiagram%2Fhost.html",
		"/_reef/%2e/diagram/host.html", "/_reef//diagram/host.html", "/_reef/./diagram/host.html", "/_reef/x/../diagram/host.html",
		"/_reef/diagram/%2e%2e/overlay.js", "/_reef/diagram/..%2foverlay.js", "/_reef/diagram%2f..%2foverlay.js",
		"/_reef/diagram/./host.html", "/_reef/diagram//host.html",
		"/_reef/diagram/host.js/.", "/_reef/diagram/host.js/..%2fhost.html",
	} {
		r := rawGet(t, s, p)
		if r.StatusCode == 200 {
			t.Errorf("%s: 200, CSP %q, CORP %q", p, r.Header.Get("Content-Security-Policy"), r.Header.Get("Cross-Origin-Resource-Policy"))
		}
	}
	// An encoded slash that decodes to the clean path is that path: the same
	// name decides the file and the headers.
	for _, p := range []string{"/_reef/diagram%2fhost.html", "/_reef%2fdiagram/host.html"} {
		if r := rawGet(t, s, p); r.StatusCode == 200 && r.Header.Get("Content-Security-Policy") == "" {
			t.Errorf("%s: 200 without the CSP", p)
		}
	}
	// The clean path still works, with its headers.
	if r := rawGet(t, s, "/_reef/diagram/host.html"); r.StatusCode != 200 || r.Header.Get("Content-Security-Policy") == "" {
		t.Errorf("clean path: %d %v", r.StatusCode, r.Header)
	}
	// And overlay.js keeps its own headers, however it is spelled.
	if r := rawGet(t, s, "/_reef/overlay.js"); r.StatusCode != 200 || r.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Errorf("overlay.js: %d %v", r.StatusCode, r.Header)
	}
}

// No spelling of a protected route's path gets past its checks: without a
// session none of them answers 200 or 204.
func TestEncodedPathsNeverSkipTheChecks(t *testing.T) {
	s, _, f := setup(t)
	f.Assets = AssetHandler(fstest.MapFS{"overlay.js": {Data: []byte("a")}})
	s.Config.Handler = f.Handler()
	routes := []string{"api/requests", "api/instance", "api/requests/r1", "api/requests/r1/events", "api/requests/r1/diagram?path=x"}
	for _, route := range routes {
		for _, p := range []string{
			"/_reef/" + route, "/_reef/./" + route, "/_reef//" + route, "/_reef%2f" + route, "/_reef/x%2f..%2f" + route,
			"/_reef/%2e/" + route, "/_reef/api%2f" + strings.TrimPrefix(route, "api/"), "/_reef/.%2f" + route,
			"/_reef/api/requests%2f../instance", "/_reef/api/requests/%2e%2e/instance", "/_reef/api/requests/r1%2fevents",
		} {
			r := rawGet(t, s, p)
			if r.StatusCode == 200 || r.StatusCode == 204 {
				t.Errorf("%s: %d without a session", p, r.StatusCode)
			}
		}
	}
}

// GET /logic/diagram?unit=&task= ("Show logic"): the front names the unit; a
// unit's page is its own unit, and a unit= naming another is refused, not
// ignored. No session, a twin page and any method but GET get nothing; no
// session is 401 before anything else is said.
func TestLogicDiagramRoute(t *testing.T) {
	s, svc, f := setup(t)
	p := "/_reef/api/logic/diagram"
	get := func(q, origin string, session bool) *http.Response {
		return do(t, s, f, "GET", p+q, origin, nil, nil, session)
	}
	if r := get("?unit=lift", frontO, false); r.StatusCode != 401 {
		t.Errorf("no session, front: %d", r.StatusCode)
	}
	if r := get("", unitO, false); r.StatusCode != 401 {
		t.Errorf("no session, unit page: %d", r.StatusCode)
	}
	if r := get("?unit=lift", twinO, true); r.StatusCode != 403 {
		t.Errorf("twin: %d", r.StatusCode)
	}
	if r := do(t, s, f, "POST", p+"?unit=lift", frontO, nil, nil, true); r.StatusCode == 200 {
		t.Errorf("POST answered 200")
	}
	if r := get("?unit=lift", "", true); r.StatusCode != 200 { // no Origin at all: the front's own page
		t.Errorf("front: %d", r.StatusCode)
	}
	if r := get("", frontO, true); r.StatusCode != 400 {
		t.Errorf("front with no unit: %d", r.StatusCode)
	}
	if r := get("?unit=lift&task="+strings.Repeat("x", 200), frontO, true); r.StatusCode != 400 {
		t.Errorf("long task: %d", r.StatusCode)
	}
	if r := get("?unit=booster", unitO, true); r.StatusCode != 403 {
		t.Errorf("unit page naming another unit: %d", r.StatusCode)
	}
	r := get("?task=level", unitO, true)
	var got api.LogicDiagramResponse
	if err := json.NewDecoder(r.Body).Decode(&got); err != nil || r.StatusCode != 200 || got.Unit != "lift" || got.Task != "level" {
		t.Fatalf("unit page: %d %+v %v", r.StatusCode, got, err)
	}
	if r := get("?unit=lift&task=level", unitO, true); r.StatusCode != 200 {
		t.Errorf("unit page naming its own unit: %d", r.StatusCode)
	}
	_ = svc
	// a unit page's preflight is answered for this route as for the others
	req, _ := http.NewRequest("OPTIONS", s.URL+p, nil)
	req.Header.Set("Origin", unitO)
	req.Header.Set("Access-Control-Request-Method", "GET")
	req.Header.Set("Access-Control-Request-Headers", "X-Reef-Req")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != unitO {
		t.Errorf("preflight: %d %v", resp.StatusCode, resp.Header)
	}
}

// A unit's old values are the plant's: for a person signed in at the front, and in no cache.
func TestTheLostValuesAreForASignedInPersonOnly(t *testing.T) {
	s, svc, f := setup(t)
	const path = "/_reef/api/requests/r1/lost"
	if r := do(t, s, f, "GET", path, frontO, nil, nil, false); r.StatusCode != 401 || len(svc.calls) != 0 {
		t.Fatalf("no session: %d %v", r.StatusCode, svc.calls)
	}
	if r := do(t, s, f, "GET", path, twinO, nil, nil, true); r.StatusCode != 403 || len(svc.calls) != 0 {
		t.Fatalf("a twin's page: %d %v", r.StatusCode, svc.calls)
	}
	r := do(t, s, f, "GET", path, frontO, nil, nil, true)
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode != 200 || !strings.Contains(string(b), "71.5") || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %q %s", r.StatusCode, r.Header.Get("Cache-Control"), b)
	}
}

type fakeHere struct{ got []string }

func (h *fakeHere) GoBack(_ context.Context, by, leaves string) error {
	h.got = append(h.got, "go-back "+by+" "+leaves)
	return nil
}
func (h *fakeHere) LetGo(_ context.Context, by, left string) error {
	h.got = append(h.got, "let-go "+by+" "+left)
	return &api.Error{Code: api.CodeWrongState, Message: "not held"}
}

// "Go back" and "Let go" are for a person on the front of a following instance, and nobody else.
func TestHoldIsForAPersonOnTheFront(t *testing.T) {
	s, _, f := setup(t)
	here := &fakeHere{}
	body := func() io.Reader { return strings.NewReader(`{"commit":"c1"}`) }
	for _, op := range []string{"go-back", "let-go"} {
		path := "/_reef/api/instance/" + op
		f.Here = nil
		if r := do(t, s, f, "POST", path, frontO, body(), nil, true); r.StatusCode != 409 {
			t.Errorf("%s on a builder: %d", op, r.StatusCode)
		}
		f.Here = here
		for name, c := range map[string]struct {
			method, origin string
			hdr            map[string]string
			session        bool
			want           int
		}{
			"a unit's page":  {"POST", unitO, nil, true, 403},
			"a twin":         {"POST", twinO, nil, true, 403},
			"another site":   {"POST", "https://evil.example", nil, true, 403},
			"no origin":      {"POST", "", nil, true, 403},
			"a GET":          {"GET", frontO, nil, true, 403},
			"no session":     {"POST", frontO, nil, false, 401},
			"a token":        {"POST", frontO, map[string]string{"Authorization": "Bearer x"}, true, 401},
			"no req header":  {"POST", frontO, map[string]string{ReqHeader: "0"}, true, 403},
			"an unknown key": {"POST", frontO, nil, true, 400},
		} {
			b := body()
			if name == "an unknown key" {
				b = strings.NewReader(`{"commit":"c1","by":"eve"}`)
			}
			if r := do(t, s, f, c.method, path, c.origin, b, c.hdr, c.session); r.StatusCode != c.want {
				t.Errorf("%s, %s: %d, want %d", op, name, r.StatusCode, c.want)
			}
		}
	}
	if len(here.got) != 0 {
		t.Fatalf("done: %v", here.got)
	}
	if r := do(t, s, f, "POST", "/_reef/api/instance/go-back", frontO, body(), nil, true); r.StatusCode != 200 {
		t.Errorf("go back: %d", r.StatusCode)
	}
	if r := do(t, s, f, "POST", "/_reef/api/instance/let-go", frontO, body(), nil, true); r.StatusCode != 409 {
		t.Errorf("let go: %d", r.StatusCode)
	}
	if got := strings.Join(here.got, ", "); got != "go-back dana c1, let-go dana c1" {
		t.Errorf("done: %s", got)
	}
	// The page can't be put in a frame, where a click could be stolen.
	if r := do(t, s, f, "GET", "/_reef/", "", nil, nil, true); !strings.Contains(r.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("the page's policy: %q", r.Header.Get("Content-Security-Policy"))
	}
}
