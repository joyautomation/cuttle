package front

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/runnerapi"
)

// fakeRunnerSrv records what reaches the runner API's server.
type fakeRunnerSrv struct {
	mu     sync.Mutex
	calls  []string
	caller runnerapi.Caller
	lease  *runnerapi.Lease
	err    error
	gzip   bool
	read   bool // the upload's body was read
	events []runnerapi.Event
}

func (s *fakeRunnerSrv) rec(n string, c runnerapi.Caller) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, n)
	s.caller = c
}

func (s *fakeRunnerSrv) Take(_ context.Context, c runnerapi.Caller, b runnerapi.TakeBody) (*runnerapi.Lease, error) {
	s.rec("take", c)
	return s.lease, s.err
}
func (s *fakeRunnerSrv) Heartbeat(_ context.Context, c runnerapi.Caller, l string, b runnerapi.HeartbeatBody) (runnerapi.HeartbeatAnswer, error) {
	s.rec("heartbeat "+l, c)
	return runnerapi.HeartbeatAnswer{Round: b.Round, Status: runnerapi.StatusWorking}, s.err
}
func (s *fakeRunnerSrv) Release(_ context.Context, c runnerapi.Caller, l string, b runnerapi.ReleaseBody) error {
	s.rec("release "+l, c)
	return s.err
}

type tarFile struct{ *bytes.Reader }

func (tarFile) Close() error { return nil }

func (s *fakeRunnerSrv) Context(_ context.Context, c runnerapi.Caller, l string, n int) (runnerapi.ContextFile, error) {
	s.rec("context "+l, c)
	if s.err != nil {
		return runnerapi.ContextFile{}, s.err
	}
	return runnerapi.ContextFile{ReadSeekCloser: tarFile{bytes.NewReader([]byte("TAR"))}, Size: 3}, nil
}
func (s *fakeRunnerSrv) Events(_ context.Context, c runnerapi.Caller, l string, n int, evs []runnerapi.Event) error {
	s.rec("events "+l, c)
	s.events = evs
	return s.err
}
func (s *fakeRunnerSrv) Upload(_ context.Context, c runnerapi.Caller, l string, n int, b runnerapi.UploadBody) (runnerapi.UploadAnswer, error) {
	s.rec("upload "+l, c)
	s.gzip = b.Gzip
	if s.err != nil {
		return runnerapi.UploadAnswer{}, s.err // refused before a byte is read
	}
	io.Copy(io.Discard, b.R)
	s.read = true
	return runnerapi.UploadAnswer{Status: runnerapi.UploadAccepted}, nil
}

const testBearer = "cuttle_rt_" + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

var testLease = "l-" + strings.Repeat("a", 26)

func runnerSetup(t *testing.T) (*httptest.Server, *fakeRunnerSrv, *Front) {
	t.Helper()
	srv := &fakeRunnerSrv{}
	rh := &Runner{Server: srv, Logf: func(string, ...any) {}, Lookup: func(b string) (runnerapi.Caller, error) {
		if b != testBearer {
			return runnerapi.Caller{}, errors.New("unknown")
		}
		return runnerapi.Caller{TokenID: "rt-1", Name: "box", Owner: "admin", Auth: runnerapi.AuthAPIKey}, nil
	}}
	f := &Front{Service: &fakeSvc{events: make(chan api.StreamEvent, 4)}, Token: "tok-0123456789abcdef", User: "dana",
		Origins:  func() authz.Origins { return authz.Origins{Front: frontO} },
		Instance: func(context.Context) api.InstanceStatus { return api.InstanceStatus{Instance: "dev-1"} },
		SpoolDir: t.TempDir(), Runner: rh.Handler()}
	s := httptest.NewServer(f.Handler())
	t.Cleanup(s.Close)
	return s, srv, f
}

func rcall(t *testing.T, s *httptest.Server, method, path string, body io.Reader, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, s.URL+path, body)
	req.Header.Set("Authorization", "Bearer "+testBearer)
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func rErrCode(t *testing.T, b []byte) string {
	var e runnerapi.ErrorBody
	json.Unmarshal(b, &e)
	return e.Error.Code
}

func takeBody() string {
	b, _ := json.Marshal(runnerapi.TakeBody{Process: strings.Repeat("ab", 16), Runner: runnerapi.Runner{Version: "1", Agent: "claude-code",
		AgentVersion: "2", Auth: runnerapi.AuthAPIKey, Model: "m", NautVersion: "0.23.1"}})
	return string(b)
}

func TestRunnerAuth(t *testing.T) {
	s, srv, _ := runnerSetup(t)
	take := runnerapi.TakePath()
	for name, hdr := range map[string]map[string]string{
		"no bearer":      {"Authorization": ""},
		"bad shape":      {"Authorization": "Bearer nope"},
		"unknown":        {"Authorization": "Bearer cuttle_rt_" + strings.Repeat("B", 43)},
		"basic":          {"Authorization": "Basic " + testBearer},
		"cookie, no tok": {"Authorization": "", "Cookie": "cuttle_session=x"},
	} {
		resp, b := rcall(t, s, "POST", take, strings.NewReader(takeBody()), hdr)
		if resp.StatusCode != 401 || rErrCode(t, b) != runnerapi.CodeUnauthenticated {
			t.Errorf("%s: %d %s", name, resp.StatusCode, b)
		}
	}
	// Anything a browser sends is refused, before the token is read.
	for name, hdr := range map[string]map[string]string{
		"origin":    {"Origin": frontO},
		"sec-fetch": {"Sec-Fetch-Site": "same-origin"},
		"sec-mode":  {"Sec-Fetch-Mode": "cors"},
	} {
		resp, b := rcall(t, s, "POST", take, strings.NewReader(takeBody()), hdr)
		if resp.StatusCode != 403 || rErrCode(t, b) != runnerapi.CodeForbidden {
			t.Errorf("%s: %d %s", name, resp.StatusCode, b)
		}
	}
	if resp, _ := rcall(t, s, "OPTIONS", take, nil, map[string]string{"Origin": frontO, "Access-Control-Request-Method": "POST"}); resp.StatusCode != 403 {
		t.Errorf("preflight: %d", resp.StatusCode)
	}
	if len(srv.calls) != 0 {
		t.Errorf("reached the server: %v", srv.calls)
	}
}

// A runner token never reaches the API or the login: Authorization there
// is refused before anything else.
func TestBearerRefusedOnTheAPI(t *testing.T) {
	s, _, _ := runnerSetup(t)
	for _, p := range []string{"/_cuttle/api/instance", "/_cuttle/api/requests", "/_cuttle/api/requests/r-1", "/_cuttle/api/requests/r-1/approve", "/_cuttle/login", "/_cuttle/api/nope"} {
		resp, _ := rcall(t, s, "POST", p, strings.NewReader("{}"), map[string]string{"Origin": frontO, ReqHeader: "1"})
		if resp.StatusCode != 401 {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
}

func TestRunnerRoutes(t *testing.T) {
	s, srv, _ := runnerSetup(t)
	resp, _ := rcall(t, s, "POST", runnerapi.TakePath(), strings.NewReader(takeBody()), nil)
	if resp.StatusCode != 204 || srv.caller.Name != "box" {
		t.Errorf("take, no work: %d %+v", resp.StatusCode, srv.caller)
	}
	srv.lease = &runnerapi.Lease{Lease: testLease, Request: "r-1", Round: 1}
	resp, b := rcall(t, s, "POST", runnerapi.TakePath(), strings.NewReader(takeBody()), nil)
	var l runnerapi.Lease
	if resp.StatusCode != 200 || json.Unmarshal(b, &l) != nil || l.Lease != testLease {
		t.Errorf("take: %d %s", resp.StatusCode, b)
	}
	for name, body := range map[string]string{"unknown field": `{"wait_s":1,"x":1}`, "too large": `{"process":"` + strings.Repeat("a", 20000) + `"}`, "invalid": `{"wait_s":1,"process":"x"}`} {
		if resp, b := rcall(t, s, "POST", runnerapi.TakePath(), strings.NewReader(body), nil); resp.StatusCode != 400 || rErrCode(t, b) != runnerapi.CodeValidation {
			t.Errorf("take, %s: %d %s", name, resp.StatusCode, b)
		}
	}
	if resp, b := rcall(t, s, "POST", runnerapi.HeartbeatPath(testLease), strings.NewReader(`{"round":1,"phase":"running"}`), nil); resp.StatusCode != 200 || !bytes.Contains(b, []byte(`"working"`)) {
		t.Errorf("heartbeat: %d %s", resp.StatusCode, b)
	}
	if resp, b := rcall(t, s, "POST", runnerapi.HeartbeatPath("l-bad"), strings.NewReader(`{"round":1,"phase":"running"}`), nil); resp.StatusCode != 400 {
		t.Errorf("bad lease id: %d %s", resp.StatusCode, b)
	}
	if resp, b := rcall(t, s, "POST", runnerapi.ReleasePath(testLease), strings.NewReader(`{"round":1,"started":false,"reason":"no CLI"}`), nil); resp.StatusCode != 204 {
		t.Errorf("release: %d %s", resp.StatusCode, b)
	}
	resp, b = rcall(t, s, "GET", runnerapi.ContextPath(testLease, 1), nil, nil)
	if resp.StatusCode != 200 || string(b) != "TAR" || resp.Header.Get("Content-Type") != "application/x-tar" {
		t.Errorf("context: %d %q", resp.StatusCode, b)
	}
	if resp, b := rcall(t, s, "GET", strings.Replace(runnerapi.ContextPath(testLease, 1), "/1/", "/01/", 1), nil, nil); resp.StatusCode != 400 {
		t.Errorf("round 01: %d %s", resp.StatusCode, b)
	}
	evs := `[{"at":"2026-12-13T10:00:00Z","kind":"text","text":"hi"}]`
	if resp, b := rcall(t, s, "POST", runnerapi.EventsPath(testLease, 1), strings.NewReader(evs), nil); resp.StatusCode != 204 || len(srv.events) != 1 {
		t.Errorf("events: %d %s", resp.StatusCode, b)
	}
	if resp, b := rcall(t, s, "POST", runnerapi.EventsPath(testLease, 1), strings.NewReader(`[{"at":"2026-12-13T10:00:00Z","kind":"bogus","text":"hi"}]`), nil); resp.StatusCode != 400 {
		t.Errorf("a bad event: %d %s", resp.StatusCode, b)
	}
	tarHdr := map[string]string{"Content-Type": "application/x-tar"}
	if resp, b := rcall(t, s, "PUT", runnerapi.UploadPath(testLease, 1), strings.NewReader("x"), tarHdr); resp.StatusCode != 200 || !bytes.Contains(b, []byte("accepted")) || srv.gzip {
		t.Errorf("upload: %d %s", resp.StatusCode, b)
	}
	if resp, _ := rcall(t, s, "PUT", runnerapi.UploadPath(testLease, 1), strings.NewReader("x"), map[string]string{"Content-Type": "application/x-tar", "Content-Encoding": "gzip"}); resp.StatusCode != 200 || !srv.gzip {
		t.Errorf("gzip upload: %d", resp.StatusCode)
	}
	for name, hdr := range map[string]map[string]string{"type": {"Content-Type": "application/json"}, "encoding": {"Content-Type": "application/x-tar", "Content-Encoding": "br"}} {
		if resp, _ := rcall(t, s, "PUT", runnerapi.UploadPath(testLease, 1), strings.NewReader("x"), hdr); resp.StatusCode != 400 {
			t.Errorf("upload %s: %d", name, resp.StatusCode)
		}
	}
	// Errors: the code's status and extras; an internal error says nothing.
	srv.err = &runnerapi.Error{Code: runnerapi.CodeBadUpload, Message: "m", Detail: "d", RoundEnded: true}
	resp, b = rcall(t, s, "PUT", runnerapi.UploadPath(testLease, 1), strings.NewReader("x"), tarHdr)
	var eb runnerapi.ErrorBody
	if json.Unmarshal(b, &eb); resp.StatusCode != 400 || !eb.Error.RoundEnded || eb.Error.Detail != "d" {
		t.Errorf("bad upload: %d %s", resp.StatusCode, b)
	}
	srv.err = errors.New("disk on fire at /var/lib/cuttle")
	if resp, b := rcall(t, s, "POST", runnerapi.HeartbeatPath(testLease), strings.NewReader(`{"round":1,"phase":"running"}`), nil); resp.StatusCode != 500 || bytes.Contains(b, []byte("fire")) {
		t.Errorf("internal: %d %s", resp.StatusCode, b)
	}
}

// readFlag is an upload body that notes whether it was read.
type readFlag struct {
	mu   sync.Mutex
	read bool
	r    io.Reader
}

func (f *readFlag) Read(p []byte) (int, error) {
	f.mu.Lock()
	f.read = true
	f.mu.Unlock()
	return f.r.Read(p)
}

// With Expect: 100-continue, an upload refused before a byte is read
// sends no body.
func TestUploadRefusedBeforeTheBody(t *testing.T) {
	s, srv, _ := runnerSetup(t)
	srv.err = &runnerapi.Error{Code: runnerapi.CodeLeaseLost, Message: "gone", Reason: runnerapi.ReasonLapsed}
	body := &readFlag{r: bytes.NewReader(make([]byte, 1<<20))}
	req, _ := http.NewRequest("PUT", s.URL+runnerapi.UploadPath(testLease, 1), body)
	req.ContentLength = 1 << 20
	req.Header.Set("Authorization", "Bearer "+testBearer)
	req.Header.Set("Content-Type", "application/x-tar")
	req.Header.Set("Expect", "100-continue")
	c := &http.Client{Transport: &http.Transport{ExpectContinueTimeout: 10 * time.Second}}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	body.mu.Lock()
	defer body.mu.Unlock()
	if resp.StatusCode != 409 || body.read {
		t.Errorf("%d, body read %v", resp.StatusCode, body.read)
	}
}

func TestNoRunnerNoRoutes(t *testing.T) {
	s, _, _ := setup(t)
	resp, _ := rcall(t, s, "POST", runnerapi.TakePath(), strings.NewReader(takeBody()), nil)
	if resp.StatusCode != 404 {
		t.Errorf("%d", resp.StatusCode)
	}
}

// Every runner route, called as a browser would (a session cookie and the
// front's Origin), is 403 and never reaches the server; every JSON body
// over its cap or with an unknown field is 400.
func TestEveryRunnerRoute(t *testing.T) {
	s, srv, f := runnerSetup(t)
	routes := []struct{ method, path, body string }{
		{"POST", runnerapi.TakePath(), takeBody()},
		{"POST", runnerapi.HeartbeatPath(testLease), `{"round":1,"phase":"running"}`},
		{"POST", runnerapi.ReleasePath(testLease), `{"round":1,"started":false,"reason":"x"}`},
		{"GET", runnerapi.ContextPath(testLease, 1), ""},
		{"POST", runnerapi.EventsPath(testLease, 1), `[]`},
		{"PUT", runnerapi.UploadPath(testLease, 1), "x"},
	}
	for _, r := range routes {
		resp, b := rcall(t, s, r.method, r.path, strings.NewReader(r.body), map[string]string{"Origin": frontO,
			"Cookie": sessionCookie() + "=" + f.newSession(), "Content-Type": "application/x-tar"})
		if resp.StatusCode != 403 || rErrCode(t, b) != runnerapi.CodeForbidden {
			t.Errorf("%s %s from a browser: %d %s", r.method, r.path, resp.StatusCode, b)
		}
	}
	if len(srv.calls) != 0 {
		t.Fatalf("reached the server: %v", srv.calls)
	}
	for _, r := range routes[:3] {
		big := strings.Replace(r.body, "{", `{"pad":"`+strings.Repeat("x", runnerapi.BodyMax)+`",`, 1)
		unknown := strings.Replace(r.body, "{", `{"x":1,`, 1)
		for name, body := range map[string]string{"over 16 KiB": big, "unknown field": unknown} {
			if resp, b := rcall(t, s, r.method, r.path, strings.NewReader(body), nil); resp.StatusCode != 400 || rErrCode(t, b) != runnerapi.CodeValidation {
				t.Errorf("%s %s: %d %s", r.path, name, resp.StatusCode, b)
			}
		}
	}
	big := `[` + strings.Repeat(`{"at":"2026-12-13T10:00:00Z","kind":"text","text":"`+strings.Repeat("x", 1000)+`"},`, 300) + `{}]`
	if resp, _ := rcall(t, s, "POST", runnerapi.EventsPath(testLease, 1), strings.NewReader(big), nil); resp.StatusCode != 400 {
		t.Errorf("events over 256 KiB: %d", resp.StatusCode)
	}
	if len(srv.calls) != 0 {
		t.Errorf("a refused body reached the server: %v", srv.calls)
	}
}

// A token file that can't be read says nothing about the caller's token: the
// answer is one that a runner tries again after, and never that the token is bad.
func TestRunnerTokenFileThatCantBeRead(t *testing.T) {
	var lines []string
	srv := &fakeRunnerSrv{}
	h := (&Runner{Server: srv, Logf: func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) },
		Lookup: func(string) (runnerapi.Caller, error) {
			return runnerapi.Caller{}, fmt.Errorf("%w: /secret/place", ErrTokenFile)
		}}).Handler()
	call := func(auth string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, runnerapi.TakePath(), strings.NewReader(takeBody()))
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := call("Bearer " + testBearer)
	if w.Code != 500 || rErrCode(t, w.Body.Bytes()) != runnerapi.CodeInternal || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if len(lines) != 0 {
		t.Errorf("logged as a bad token: %q", lines)
	}
	if w := call("Bearer nope"); w.Code != 401 {
		t.Errorf("no token at all: %d", w.Code)
	}
	if len(srv.calls) != 0 {
		t.Errorf("it got through: %v", srv.calls)
	}
}
