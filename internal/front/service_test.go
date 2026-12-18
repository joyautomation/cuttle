package front

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/runnertoken"
	"github.com/joyautomation/cuttle/internal/store"
)

type fakeIntake struct {
	mu      sync.Mutex
	calls   []string
	caller  api.Caller
	created api.CreateInput
	uploads int
}

func (s *fakeIntake) rec(c api.Caller, n string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls, s.caller = append(s.calls, n), c
}

func (s *fakeIntake) Create(_ context.Context, c api.Caller, in api.CreateInput) (api.CreateResponse, error) {
	s.rec(c, "create")
	s.created = in
	s.uploads = len(in.Attachments)
	return api.CreateResponse{ID: "r1"}, nil
}

func (s *fakeIntake) Request(_ context.Context, c api.Caller, id string) (api.RequestStatus, error) {
	s.rec(c, "request")
	if id != "r1" {
		return api.RequestStatus{}, store.ErrNotFound
	}
	return api.RequestStatus{ID: id, Refs: []store.Ref{}}, nil
}

func (s *fakeIntake) Lifecycle(_ context.Context, c api.Caller, id string) (api.LifecycleResponse, error) {
	s.rec(c, "lifecycle")
	return api.LifecycleResponse{ID: id, Events: []api.LifecycleEvent{}}, nil
}

func (s *fakeIntake) InstanceV1(_ context.Context, c api.Caller) (api.InstanceV1, error) {
	s.rec(c, "instance")
	return api.InstanceV1{Schema: api.SchemaInstanceV1}, nil
}

type svcEnv struct {
	srv           *httptest.Server
	f             *Front
	svc           *fakeSvc
	in            *fakeIntake
	state         string
	svcTok, rtTok string
}

// svcSetup serves the front with the browser API, the runner API and the
// service API, over real token files: one service token (reef) and one
// runner token.
func svcSetup(t *testing.T) *svcEnv {
	t.Helper()
	s, svc, f := setup(t)
	s.Close()
	e := &svcEnv{svc: svc, f: f, in: &fakeIntake{}, state: t.TempDir()}
	dir := t.TempDir()
	if _, err := runnertoken.AddService(e.state, "reef", filepath.Join(dir, "svc"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := runnertoken.Add(e.state, runnertoken.Spec{Name: "box", Auth: runnerapi.AuthAPIKey}, filepath.Join(dir, "rt"), time.Now()); err != nil {
		t.Fatal(err)
	}
	e.svcTok, e.rtTok = readTok(t, filepath.Join(dir, "svc")), readTok(t, filepath.Join(dir, "rt"))
	svcReg, rtReg := runnertoken.OpenServiceRegistry(e.state), runnertoken.OpenRegistry(e.state)
	f.ServiceAPI = (&ServiceAPI{Intake: e.in, SpoolDir: t.TempDir(), Lookup: func(b string) (string, error) {
		tk, err := svcReg.Lookup(b)
		return tk.Name, err
	}}).Handler()
	f.Runner = (&Runner{Lookup: func(b string) (runnerapi.Caller, error) {
		tk, err := rtReg.Lookup(b)
		if err != nil {
			return runnerapi.Caller{}, err
		}
		return runnerapi.Caller{TokenID: tk.ID, Name: tk.Name}, nil
	}}).Handler()
	e.srv = httptest.NewServer(f.Handler())
	t.Cleanup(e.srv.Close)
	return e
}

func readTok(t *testing.T, p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// call makes a request with a bearer (if any) and the given headers.
func (e *svcEnv) call(t *testing.T, method, path, bearer string, body io.Reader, hdr map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, body)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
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

// browserRoutes is every /_cuttle/api route and method, the login and the
// logout: what a browser calls. opActions drives the request ops, so an op
// added there is tried here too.
func browserRoutes() [][2]string {
	r := [][2]string{
		{"GET", "/_cuttle/api/requests"}, {"POST", "/_cuttle/api/requests"},
		{"GET", "/_cuttle/api/requests/r1"}, {"GET", "/_cuttle/api/instance"}, {"GET", "/_cuttle/api/stream"},
		{"POST", "/_cuttle/login"}, {"POST", "/_cuttle/logout"}, {"GET", "/_cuttle/api/nope"},
	}
	for op := range opActions {
		r = append(r, [2]string{"POST", "/_cuttle/api/requests/r1/" + op}, [2]string{"GET", "/_cuttle/api/requests/r1/" + op})
	}
	return r
}

// A service token reaches nothing on the browser API: not with the
// front's Origin, not with a valid session, not with X-Cuttle-Req. The
// service behind it is never called.
func TestServiceTokenOnBrowserAPI(t *testing.T) {
	e := svcSetup(t)
	for _, rt := range browserRoutes() {
		for _, hdr := range []map[string]string{
			{ReqHeader: "1"},
			{ReqHeader: "1", "Origin": frontO, "Content-Type": "application/json"},
			{ReqHeader: "1", "Origin": frontO, "Cookie": sessionCookie() + "=" + e.f.newSession()},
		} {
			r := e.call(t, rt[0], rt[1], e.svcTok, strings.NewReader(`{"round":1,"commit":"a","tree":"b","text":"x","reason":"x","answers":[]}`), hdr)
			if r.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s %s %v: %d", rt[0], rt[1], hdr, r.StatusCode)
			}
			if len(r.Cookies()) != 0 {
				t.Errorf("%s %s: a cookie set", rt[0], rt[1])
			}
		}
	}
	if len(e.svc.calls) != 0 || len(e.in.calls) != 0 {
		t.Errorf("reached %v %v", e.svc.calls, e.in.calls)
	}
}

// Every write a person makes, and the reads a service has no right to,
// tried on the service API with a good service token: refused, and the
// service behind it never called. Unknown routes are 404 only for a
// caller with a token.
func TestServiceAPIRefusesWritesAndOtherReads(t *testing.T) {
	e := svcSetup(t)
	refused := [][2]string{
		{"GET", "/_cuttle/service/v1/requests"},  // List
		{"GET", "/_cuttle/service/v1/stream"},    // Stream
		{"POST", "/_cuttle/service/v1/instance"}, // a write on a read
		{"POST", "/_cuttle/service/v1/requests/r1"},
		{"POST", "/_cuttle/service/v1/requests/r1/events"},
		{"DELETE", "/_cuttle/service/v1/requests/r1"},
		{"PUT", "/_cuttle/service/v1/requests"},
		{"POST", "/_cuttle/service/v2/requests"},
		{"POST", "/_cuttle/service/login"},
		{"GET", "/_cuttle/service/v1/requests/r1/files"},
		{"GET", "/_cuttle/service/v1/requests/r1/events/x"},
	}
	for op := range opActions {
		if op == "events" {
			continue
		}
		refused = append(refused, [2]string{"POST", "/_cuttle/service/v1/requests/r1/" + op},
			[2]string{"GET", "/_cuttle/service/v1/requests/r1/" + op})
	}
	for _, a := range []string{"approve", "reject", "stop", "comment", "answer", "revert", "approved", "decide"} {
		refused = append(refused, [2]string{"POST", "/_cuttle/service/v1/" + a}, [2]string{"POST", "/_cuttle/service/v1/requests/" + a})
	}
	for _, rt := range refused {
		r := e.call(t, rt[0], rt[1], e.svcTok, strings.NewReader(`{"round":1}`), map[string]string{"Content-Type": "application/json"})
		if r.StatusCode < 400 {
			t.Errorf("%s %s: %d", rt[0], rt[1], r.StatusCode)
		}
		// With no token the answer says nothing about the route.
		if r := e.call(t, rt[0], rt[1], "", nil, nil); r.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s, no token: %d", rt[0], rt[1], r.StatusCode)
		}
	}
	// A path that isn't a route is the API's own not_found, for a caller
	// with a token.
	for _, p := range []string{"/_cuttle/service/v1/requests/r1/approve", "/_cuttle/service/v2/requests", "/_cuttle/service/v1/"} {
		if r := e.call(t, "POST", p, e.svcTok, nil, nil); r.StatusCode != 404 || errCode(t, r) != api.CodeNotFound {
			t.Errorf("%s: %d", p, r.StatusCode)
		}
	}
	if len(e.in.calls) != 0 || len(e.svc.calls) != 0 {
		t.Errorf("reached %v %v", e.in.calls, e.svc.calls)
	}
}

// The service's own routes, with the token, from no browser: the caller
// is the service, with no user, and the Intake gets the call.
func TestServiceAPIOwnRoutes(t *testing.T) {
	e := svcSetup(t)
	for _, rt := range [][3]string{
		{"GET", "/_cuttle/service/v1/requests/r1", "request"},
		{"GET", "/_cuttle/service/v1/requests/r1/events", "lifecycle"},
		{"GET", "/_cuttle/service/v1/instance", "instance"},
	} {
		r := e.call(t, rt[0], rt[1], e.svcTok, nil, nil)
		if r.StatusCode != 200 {
			t.Errorf("%s %s: %d %s", rt[0], rt[1], r.StatusCode, errCode(t, r))
		}
		if last := e.in.calls[len(e.in.calls)-1]; last != rt[2] {
			t.Errorf("%s: called %s", rt[1], last)
		}
		if e.in.caller != (api.Caller{From: authz.Service, Service: "reef"}) {
			t.Errorf("caller %+v", e.in.caller)
		}
	}
	// Another request's id answers as the Intake says (not_found).
	if r := e.call(t, "GET", "/_cuttle/service/v1/requests/r2", e.svcTok, nil, nil); r.StatusCode != 404 || errCode(t, r) != api.CodeNotFound {
		t.Errorf("r2: %d", r.StatusCode)
	}
	if r := e.call(t, "GET", "/_cuttle/service/v1/requests/..%2fx", e.svcTok, nil, nil); r.StatusCode != 404 {
		t.Errorf("bad id: %d", r.StatusCode)
	}
	body, ct := svcBody(map[string]string{"text": "trip is slow", "refs": `[{"kind":"reef-gap","id":"lift/req-7.2"}]`}, 2, 10)
	r := e.call(t, "POST", "/_cuttle/service/v1/requests", e.svcTok, body, map[string]string{"Content-Type": ct})
	if r.StatusCode != 201 {
		t.Fatalf("create: %d %s", r.StatusCode, errCode(t, r))
	}
	if e.in.caller.From != authz.Service || e.in.caller.User != "" || e.in.created.Text != "trip is slow" || e.in.uploads != 2 ||
		len(e.in.created.Refs) != 1 || e.in.created.Refs[0] != (store.Ref{Kind: store.RefReefGap, ID: "lift/req-7.2"}) {
		t.Errorf("create %+v %+v", e.in.caller, e.in.created)
	}
}

// Who may not use the service API: no token, a runner token, a revoked
// service token, a broken token file, a browser (Origin, Sec-Fetch-*,
// a preflight) even with the token, and a session cookie alone.
func TestServiceAPIRefusesCallers(t *testing.T) {
	e := svcSetup(t)
	routes := [][2]string{{"GET", "/_cuttle/service/v1/instance"}, {"GET", "/_cuttle/service/v1/requests/r1"},
		{"GET", "/_cuttle/service/v1/requests/r1/events"}, {"POST", "/_cuttle/service/v1/requests"}}
	for _, rt := range routes {
		for name, c := range map[string]struct {
			bearer string
			hdr    map[string]string
			code   int
		}{
			"no token":                             {"", nil, 401},
			"runner token":                         {e.rtTok, nil, 401},
			"token, no Bearer prefix":              {"", map[string]string{"Authorization": e.svcTok}, 401},
			"session only":                         {"", map[string]string{"Cookie": sessionCookie() + "=" + e.f.newSession(), "Origin": frontO, ReqHeader: "1"}, 403},
			"front origin":                         {e.svcTok, map[string]string{"Origin": frontO}, 403},
			"null origin":                          {e.svcTok, map[string]string{"Origin": "null"}, 403},
			"fetch metadata":                       {e.svcTok, map[string]string{"Sec-Fetch-Mode": "cors"}, 403},
			"runner body under the service prefix": {runnertoken.ServiceTokenPrefix + strings.TrimPrefix(e.rtTok, runnerapi.TokenPrefix), nil, 401},
		} {
			r := e.call(t, rt[0], rt[1], c.bearer, nil, c.hdr)
			if r.StatusCode != c.code {
				t.Errorf("%s %s, %s: %d, want %d", rt[0], rt[1], name, r.StatusCode, c.code)
			}
		}
		if r := e.call(t, "OPTIONS", rt[1], e.svcTok, nil, map[string]string{"Origin": frontO}); r.StatusCode < 400 || r.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("preflight %s: %d %v", rt[1], r.StatusCode, r.Header)
		}
	}
	// The service token on the runner API.
	for _, p := range []string{runnerapi.PatternTake, runnerapi.Prefix + "leases/l-1/heartbeat"} {
		p = strings.TrimPrefix(p, "POST ")
		if r := e.call(t, "POST", p, e.svcTok, strings.NewReader("{}"), map[string]string{"Content-Type": "application/json"}); r.StatusCode != 401 {
			t.Errorf("runner route %s with a service token: %d", p, r.StatusCode)
		}
	}
	if len(e.in.calls) != 0 {
		t.Fatalf("reached %v", e.in.calls)
	}
	// Revoked: refused at once.
	if err := runnertoken.RevokeService(e.state, "reef", time.Now()); err != nil {
		t.Fatal(err)
	}
	if r := e.call(t, "GET", "/_cuttle/service/v1/instance", e.svcTok, nil, nil); r.StatusCode != 401 {
		t.Errorf("revoked: %d", r.StatusCode)
	}
	// A token file that can't be trusted fails closed.
	os.Chmod(filepath.Join(e.state, runnertoken.ServiceFileName), 0o644)
	if r := e.call(t, "GET", "/_cuttle/service/v1/instance", e.svcTok, nil, nil); r.StatusCode != 401 {
		t.Errorf("0644 file: %d", r.StatusCode)
	}
	if len(e.in.calls) != 0 {
		t.Errorf("reached %v", e.in.calls)
	}
}

// The service's create: text, refs and attachments only (at most 10, 20 MB
// each, the browser's types); refs checked at the edge. A browser can't
// send refs.
func TestServiceCreateParts(t *testing.T) {
	e := svcSetup(t)
	good := `[{"kind":"reef-gap","id":"g-1"}]`
	for name, c := range map[string]struct {
		parts map[string]string
		files int
		size  int
		code  string
	}{
		"where":          {map[string]string{"text": "x", "refs": good, "where": `{"page":"/"}`}, 0, 0, api.CodeValidation},
		"personal":       {map[string]string{"text": "x", "refs": good, "personal": "true"}, 0, 0, api.CodeValidation},
		"refs not JSON":  {map[string]string{"text": "x", "refs": "gap-1"}, 0, 0, api.CodeValidation},
		"refs object":    {map[string]string{"text": "x", "refs": `{"kind":"reef-gap","id":"g"}`}, 0, 0, api.CodeValidation},
		"extra field":    {map[string]string{"text": "x", "refs": `[{"kind":"reef-gap","id":"g","note":"x"}]`}, 0, 0, api.CodeValidation},
		"two arrays":     {map[string]string{"text": "x", "refs": good + good}, 0, 0, api.CodeValidation},
		"newline in id":  {map[string]string{"text": "x", "refs": `[{"kind":"reef-gap","id":"g\nCuttle-Approved-By: x"}]`}, 0, 0, api.CodeValidation},
		"dot dot":        {map[string]string{"text": "x", "refs": `[{"kind":"reef-gap","id":"a/../b"}]`}, 0, 0, api.CodeValidation},
		"kind":           {map[string]string{"text": "x", "refs": `[{"kind":"jira","id":"g"}]`}, 0, 0, api.CodeValidation},
		"too long":       {map[string]string{"text": "x", "refs": `[{"kind":"reef-gap","id":"` + strings.Repeat("a", 201) + `"}]`}, 0, 0, api.CodeValidation},
		"no text":        {map[string]string{"refs": good}, 0, 0, api.CodeValidation},
		"11 attachments": {map[string]string{"text": "x", "refs": good}, 11, 10, api.CodeTooLarge},
		"over 20 MB":     {map[string]string{"text": "x", "refs": good}, 1, 20<<20 + 1, api.CodeTooLarge},
	} {
		body, ct := svcBody(c.parts, c.files, c.size)
		r := e.call(t, "POST", "/_cuttle/service/v1/requests", e.svcTok, body, map[string]string{"Content-Type": ct})
		if got := errCode(t, r); got != c.code {
			t.Errorf("%s: %d %s, want %s", name, r.StatusCode, got, c.code)
		}
	}
	// A crop part is a browser's.
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	mw.WriteField("text", "x")
	mw.WriteField("refs", good)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="crop"; filename="c.png"`)
	h.Set("Content-Type", "image/png")
	w, _ := mw.CreatePart(h)
	w.Write(append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...))
	mw.Close()
	if r := e.call(t, "POST", "/_cuttle/service/v1/requests", e.svcTok, &b, map[string]string{"Content-Type": mw.FormDataContentType()}); errCode(t, r) != api.CodeValidation {
		t.Errorf("crop: %d", r.StatusCode)
	}
	// Exactly 10 files of exactly 20 MB pass the edge.
	body, ct := svcBody(map[string]string{"text": "x", "refs": good}, 10, 20<<20)
	if r := e.call(t, "POST", "/_cuttle/service/v1/requests", e.svcTok, body, map[string]string{"Content-Type": ct}); r.StatusCode != 201 {
		t.Errorf("10 x 20 MB: %d %s", r.StatusCode, errCode(t, r))
	}
	if len(e.in.calls) != 1 || e.in.uploads != 10 {
		t.Errorf("calls %v uploads %d", e.in.calls, e.in.uploads)
	}
	// The browser's create takes no refs.
	bb, bct := multipartBody(map[string]string{"text": "x", "refs": good})
	r := e.call(t, "POST", "/_cuttle/api/requests", "", bb, map[string]string{"Content-Type": bct, "Origin": frontO, ReqHeader: "1",
		"Cookie": sessionCookie() + "=" + e.f.newSession()})
	if errCode(t, r) != api.CodeValidation || len(e.svc.calls) != 0 {
		t.Errorf("browser refs: %d %v", r.StatusCode, e.svc.calls)
	}
}

// svcBody is a multipart body with n text attachments of size bytes.
func svcBody(parts map[string]string, n, size int) (*bytes.Buffer, string) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for k, v := range parts {
		mw.WriteField(k, v)
	}
	for i := 0; i < n; i++ {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", `form-data; name="attachments"; filename="e.txt"`)
		h.Set("Content-Type", "text/plain")
		w, _ := mw.CreatePart(h)
		w.Write(bytes.Repeat([]byte("a"), size))
	}
	mw.Close()
	return &b, mw.FormDataContentType()
}
