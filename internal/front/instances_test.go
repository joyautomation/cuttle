package front

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/boxserve/vouch"
	"github.com/joyautomation/reef/internal/proxy"
	"github.com/joyautomation/reef/internal/report"
	"github.com/joyautomation/reef/internal/runnertoken"
	"github.com/joyautomation/reef/internal/store"
)

// fakeReports notes who reported.
type fakeReports struct {
	from   []string
	sender netip.Addr // of the last one
	body   string     // and what was in it
	err    error
}

func (f *fakeReports) Take(_ context.Context, from string, sender netip.Addr, body io.Reader) error {
	b, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	f.from, f.sender, f.body = append(f.from, from), sender, string(b)
	return f.err
}

type instEnv struct {
	*agentEnv
	h       *Instances
	reports *fakeReports
	tok     string // plc-2's, which reports only
	files   string // plc-4's, which may file requests too
	reqs    *fakeFiled
}

// fakeFiled notes what an instance filed and asked for.
type fakeFiled struct {
	mu      sync.Mutex
	callers []api.Caller
	in      api.CreateInput
	body    string // of the first file
	may     error
	err     error
	was     store.State
	during  func()
}

func (f *fakeFiled) MayFile(_ context.Context, c api.Caller) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.callers = append(f.callers, c)
	return f.may
}

func (f *fakeFiled) Create(_ context.Context, c api.Caller, in api.CreateInput) (api.CreateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.callers, f.in = append(f.callers, c), in
	if len(in.Attachments) > 0 {
		b, _ := io.ReadAll(in.Attachments[0].Body)
		f.body = string(b)
	}
	if f.during != nil {
		f.mu.Unlock()
		f.during()
		f.mu.Lock()
	}
	return api.CreateResponse{ID: "r-20261231-0001", Already: f.was}, f.err
}

func (f *fakeFiled) Filed(_ context.Context, c api.Caller) ([]api.FiledRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.callers = append(f.callers, c)
	return []api.FiledRequest{{ID: "r-20261231-0001", Title: "T", State: store.Queued}}, f.err
}

func instSetup(t *testing.T) *instEnv {
	t.Helper()
	e := &instEnv{agentEnv: agentSetup(t), reports: &fakeReports{}, reqs: &fakeFiled{}}
	e.tok, e.files = e.issue(t, "plc-2", false), e.issue(t, "plc-4", true)
	reg := runnertoken.OpenInstanceRegistry(e.state)
	e.h = &Instances{Reports: e.reports, Requests: e.reqs, SpoolDir: t.TempDir(), Front: "https://builder.example", Lookup: func(b string) (runnertoken.Token, error) {
		tk, err := reg.Lookup(b)
		if err != nil && !errors.Is(err, runnertoken.ErrUnknown) {
			err = ErrTokenFile
		}
		return tk, err
	}}
	e.f.Instances = RunnerLocal(e.h.Handler())
	e.srv = newServer(t, e.f)
	return e
}

func (e *instEnv) issue(t *testing.T, name string, requests bool) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "it")
	if _, err := runnertoken.AddInstance(e.state, name, requests, out, time.Now()); err != nil {
		t.Fatal(err)
	}
	return readTok(t, out)
}

var wildcard = regexp.MustCompile(`\{(\w+)\}`)

// pathsOf are calls for a pattern of any handler tree here: its method, or several when it names none.
func pathsOf(pattern string) (methods []string, path string) {
	m, p, ok := strings.Cut(pattern, " ")
	if !ok {
		m, p = "", pattern
	}
	p = wildcard.ReplaceAllStringFunc(p, func(w string) string {
		switch w {
		case "{lease}":
			return "l-" + strings.Repeat("a", 26)
		case "{n}":
			return "1"
		case "{op}":
			return "approve"
		}
		return "r1"
	})
	if strings.HasSuffix(p, "/") {
		p += "x"
	}
	if m != "" {
		return []string{m}, p
	}
	return []string{"GET", "POST", "PUT", "DELETE"}, p
}

// Every route of every handler tree, on the front, on the runners' listener, on an instance's
// own front and on a unit's port: an instance token gets nothing that nobody gets, but for the
// one route that is its own, and with the right to requests the two for those. A new route is in it as soon as it is in its tree's list.
func TestInstanceTokenAtEveryRoute(t *testing.T) {
	e := instSetup(t)
	all := append(e.f.routes(), (&Runner{}).routes()...)
	all = append(append(all, (&ServiceAPI{}).routes()...), e.h.routes()...)
	all = append(all, runnerOnlyRoutes(http.NotFoundHandler(), http.NotFoundHandler())...)
	if len(all) < 25 {
		t.Fatalf("only %d routes", len(all))
	}
	revoked := e.issue(t, "plc-5", true)
	if err := runnertoken.RevokeInstance(e.state, "plc-5", time.Now()); err != nil {
		t.Fatal(err)
	}
	leaked, reached := false, 0
	naut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
		for _, vs := range r.Header {
			leaked = leaked || strings.Contains(strings.Join(vs, " "), "reef_inst_")
		}
		leaked = leaked || strings.HasPrefix(r.URL.Path, "/_reef/instance")
	}))
	defer naut.Close()
	target, _ := url.Parse(naut.URL)
	// A unit's port that anybody may read and nobody may write to.
	unit := proxy.New(proxy.Config{Target: target, FrontOrigin: frontO, Guard: proxy.Guard{Kind: authz.Unit, ID: "lift", Name: "lift", Own: "http://127.0.0.1:8081"}})
	follower := &Front{Service: e.svc, Token: e.f.Token, Origins: e.f.Origins, Instance: e.f.Instance, SpoolDir: t.TempDir()}
	for where, l := range map[string]struct {
		h     http.Handler
		takes bool
	}{
		"front":    {e.f.Handler(), true},
		"runners":  {RunnerOnly(e.f.Runner, e.h.Handler(), "127.0.0.1:8081", ""), true},
		"follower": {follower.Handler(), false},
		"unit":     {unit, false},
	} {
		call := func(method, path, bearer string) int {
			r := httptest.NewRequest(method, "http://127.0.0.1:8081"+path, strings.NewReader("{}"))
			r.Header.Set(ReqHeader, "1")
			if bearer != "" {
				r.Header.Set("Authorization", "Bearer "+bearer)
			}
			w := httptest.NewRecorder()
			l.h.ServeHTTP(w, r)
			return w.Code
		}
		own, filed := 0, 0
		for _, rt := range all {
			methods, path := pathsOf(rt.pattern)
			for _, m := range methods {
				got, nobody := call(m, path, e.tok), call(m, path, "")
				if l.takes && path == FiledPath && (m == "POST" || m == "GET") {
					e.h.listed = nil
					// 400: past the check of who calls, "{}" is no request.
					want := map[string]int{"POST": 400, "GET": 200}[m]
					filed++
					if with, gone := call(m, path, e.files), call(m, path, revoked); with != want || got != 403 || nobody != 401 || gone != 401 {
						t.Errorf("%s: %s %s: %d with the right, %d without, %d revoked, %d for nobody", where, m, path, with, got, gone, nobody)
					}
					continue
				}
				if gone := call(m, path, revoked); gone < 400 && gone != nobody {
					t.Errorf("%s: %s %s: %d for a revoked one, %d for nobody", where, m, path, gone, nobody)
				}
				if with := call(m, path, e.files); with != got {
					t.Errorf("%s: %s %s: %d with the right to requests, %d without", where, m, path, with, got)
				}
				if l.takes && m == "POST" && path == report.Path {
					if own++; got != http.StatusNoContent || nobody != http.StatusUnauthorized {
						t.Errorf("%s: its own route: %d, without a token %d", where, got, nobody)
					}
				} else if got < 400 && got != nobody {
					t.Errorf("%s: %s %s: %d, and %d for nobody", where, m, path, got, nobody)
				}
			}
		}
		if l.takes != (own > 0) {
			t.Errorf("%s: its own route was tried %d times", where, own)
		}
		if l.takes != (filed > 0) {
			t.Errorf("%s: the routes for requests were tried %d times", where, filed)
		}
	}
	if len(e.svc.calls)+len(e.in.calls)+len(e.callers) != 0 {
		t.Errorf("reached %v %v %v", e.svc.calls, e.in.calls, e.callers)
	}
	was := reached
	r := httptest.NewRequest("GET", "http://127.0.0.1:8081/api/meta", nil)
	r.Header.Set("Authorization", "Bearer "+e.tok)
	if unit.ServeHTTP(httptest.NewRecorder(), r); reached != was+1 {
		t.Error("the unit's own path didn't reach its controller, so this test shows nothing of the port")
	}
	if leaked {
		t.Error("a unit's controller got the token, or a call for the instance API")
	}
}

// No other credential opens the route, and none of a wrong shape.
func TestWhoMayReport(t *testing.T) {
	e := instSetup(t)
	other := e.issue(t, "plc-3", false)
	post := func(bearer string, hdr map[string]string) int {
		return e.call(t, "POST", report.Path, bearer, strings.NewReader("{}"), hdr).StatusCode
	}
	body := strings.TrimPrefix(e.tok, runnertoken.InstancePrefix)
	cookie := map[string]string{"Cookie": sessionCookie() + "=" + e.f.newSession(), ReqHeader: "1"}
	for name, c := range map[string]struct {
		bearer string
		hdr    map[string]string
		want   int
	}{
		"nobody": {"", nil, 401}, "session": {"", cookie, 401}, "REEF_TOKEN": {e.f.Token, nil, 401},
		"runner": {e.rtTok, nil, 401}, "service": {e.svcTok, nil, 401}, "personal": {e.patTok, nil, 401},
		"changed": {e.tok[:len(e.tok)-1] + "!", nil, 401}, "a runner's behind the prefix": {runnertoken.InstancePrefix + strings.TrimPrefix(e.rtTok, "reef_rt_"), nil, 401},
		"as a runner's": {"reef_rt_" + body, nil, 401}, "basic": {"", map[string]string{"Authorization": "Basic " + e.tok}, 401},
		"a page": {e.tok, map[string]string{"Origin": frontO}, 403}, "a page's fetch": {e.tok, map[string]string{"Sec-Fetch-Site": "same-origin"}, 403},
		"through a proxy": {e.tok, map[string]string{"X-Forwarded-For": "10.0.0.7"}, 421},
	} {
		if got := post(c.bearer, c.hdr); got != c.want {
			t.Errorf("%s: %d, not %d", name, got, c.want)
		}
	}
	if len(e.reports.from) != 0 {
		t.Fatalf("taken from %v", e.reports.from)
	}
	r := e.call(t, "POST", report.Path, e.tok, strings.NewReader("{}"), nil)
	if b, _ := io.ReadAll(r.Body); r.StatusCode != 204 || len(b) != 0 {
		t.Errorf("a good one: %d %q", r.StatusCode, b)
	}
	post(other, nil)
	if strings.Join(e.reports.from, " ") != "plc-2 plc-3" {
		t.Errorf("taken from %v", e.reports.from)
	}
	if got := e.call(t, "GET", report.Path, e.tok, nil, nil).StatusCode; got != 404 {
		t.Errorf("GET: %d", got)
	}

	e.reports.err = &report.Refusal{Status: 409, Why: "late"}
	r = e.call(t, "POST", report.Path, e.tok, strings.NewReader("{}"), nil)
	if b, _ := io.ReadAll(r.Body); r.StatusCode != 409 || !strings.Contains(string(b), "late") {
		t.Errorf("a refusal: %d %s", r.StatusCode, b)
	}
	e.reports.err = errors.New("/home/x is full")
	r = e.call(t, "POST", report.Path, e.tok, strings.NewReader("{}"), nil)
	if b, _ := io.ReadAll(r.Body); r.StatusCode != 500 || strings.Contains(string(b), "/home") {
		t.Errorf("trouble of its own: %d %s", r.StatusCode, b)
	}
	e.reports.err = nil

	if err := runnertoken.RevokeInstance(e.state, "plc-2", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := post(e.tok, nil); got != 401 {
		t.Errorf("revoked: %d", got)
	}
	next := e.issue(t, "plc-2", false)
	if a, b := post(next, nil), post(e.tok, nil); a != 204 || b != 401 {
		t.Errorf("replaced: the new one %d, the old one %d", a, b)
	}
	breakFile(t, filepath.Join(e.state, runnertoken.InstanceFileName))
	if got := post(next, nil); got != 500 {
		t.Errorf("the token file is broken: %d", got)
	}
}

// Every ServeMux is made from a list of routes, or TestInstanceTokenAtEveryRoute misses some.
func TestRoutesAreInTheLists(t *testing.T) {
	mux := regexp.MustCompile(`NewServeMux\(|\.HandleFunc\(|\.Handle\(|http\.DefaultServeMux`)
	n := 0
	err := filepath.WalkDir("../..", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && (d.Name() == "node_modules" || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") && p != "../.."):
			return filepath.SkipDir
		case d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go"):
			return nil
		}
		n++
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if m := mux.Find(b); m != nil && p != filepath.Join("..", "..", "internal", "front", "routes.go") {
			t.Errorf("%s has %s: put the route into a list (routes.go)", p, m)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 200 {
		t.Errorf("only %d files", n)
	}
}

// The sender's address is box-serve's word. Anybody else's is not known, and the report is taken all the same.
func TestReportFromAnAddress(t *testing.T) {
	file := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(file, []byte(strings.Repeat("s", 44)), 0o600); err != nil {
		t.Fatal(err)
	}
	box, err := vouch.Read(file)
	if err != nil {
		t.Fatal(err)
	}
	from := netip.MustParseAddr("192.0.2.11")
	post := func(box vouch.Secret, body string, edit func(r *http.Request)) (*fakeReports, int) {
		t.Helper()
		got := &fakeReports{}
		h := (&Instances{Reports: got, Box: box, Lookup: func(string) (runnertoken.Token, error) { return runnertoken.Token{Name: "b"}, nil }}).Handler()
		r := httptest.NewRequest("POST", report.Path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+runnertoken.InstancePrefix+"x")
		edit(r)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return got, w.Code
	}
	sign := func(r *http.Request) {
		if err := box.Sign(r, from, []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	for what, c := range map[string]struct {
		box  vouch.Secret
		body string
		edit func(r *http.Request)
		want netip.Addr
	}{
		"box-serve":              {box, "{}", sign, from},
		"nobody says":            {box, "{}", func(*http.Request) {}, netip.Addr{}},
		"a made-up address":      {box, "{}", func(r *http.Request) { r.Header.Set("Reef-Sender-Address", "192.0.2.11") }, netip.Addr{}},
		"a proxy's header":       {box, "{}", func(r *http.Request) { r.Header.Set("X-Forwarded-For", "192.0.2.11") }, netip.Addr{}},
		"another report":         {box, `{"v":1}`, sign, netip.Addr{}},
		"a serve without secret": {vouch.Secret{}, "{}", sign, netip.Addr{}},
	} {
		if got, code := post(c.box, c.body, c.edit); code != 204 || got.sender != c.want || got.body != c.body || len(got.from) != 1 {
			t.Errorf("%s: %d, %+v", what, code, got)
		}
	}
	// One that is too large comes to Take with the one byte too many, as without an address.
	if got, code := post(box, strings.Repeat("x", report.MaxBody+100), sign); code != 204 || len(got.body) != report.MaxBody+1 || got.sender.IsValid() {
		t.Errorf("too large: %d, %d bytes, %v", code, len(got.body), got.sender)
	}
}

// An error of ours is logged once a minute, and each report gets its answer.
func TestInstanceErrorsLoggedOnce(t *testing.T) {
	n := 0
	h := (&Instances{Reports: &fakeReports{err: errors.New("no go-ahead yet")}, Lookup: func(string) (runnertoken.Token, error) { return runnertoken.Token{Name: "b"}, nil },
		Logf: func(string, ...any) { n++ }}).Handler()
	for range 3 {
		r := httptest.NewRequest("POST", report.Path, strings.NewReader("{}"))
		r.Header.Set("Authorization", "Bearer "+runnertoken.InstancePrefix+"x")
		w := httptest.NewRecorder()
		if h.ServeHTTP(w, r); w.Code != 500 {
			t.Error(w.Code)
		}
	}
	if n != 1 {
		t.Errorf("%d lines", n)
	}
}

// file posts a request to the instance API.
func (e *instEnv) file(t *testing.T, bearer string, parts map[string]string, hdr map[string]string, files ...[3]string) (int, string) {
	t.Helper()
	body, ct := multipartBody(parts, files...)
	h := map[string]string{"Content-Type": ct}
	for k, v := range hdr {
		h[k] = v
	}
	r := e.call(t, "POST", FiledPath, bearer, body, h)
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b)
}

func TestAnInstanceFilesOverHTTP(t *testing.T) {
	e := instSetup(t)
	good := map[string]string{"text": "Trip", "unit": "well", "where": `{"instance":"x","unit":"y","page":"/pumps","element":"b"}`}
	code, body := e.file(t, e.files, good, nil, [3]string{"attachments", "a.txt", "text/plain"}, [3]string{"attachments", "b.csv", "text/csv"})
	var got api.FiledResponse
	if code != 201 || json.Unmarshal([]byte(body), &got) != nil || got != (api.FiledResponse{ID: "r-20261231-0001", Front: "https://builder.example"}) {
		t.Fatalf("%d %s", code, body)
	}
	plc4 := api.Caller{From: authz.Follower, Instance: "plc-4"}
	if in := e.reqs.in; len(e.reqs.callers) != 2 || e.reqs.callers[0] != plc4 || e.reqs.callers[1] != plc4 ||
		in.Text != "Trip" || in.Unit != "well" || in.Where.Page != "/pumps" || len(in.Attachments) != 2 || e.reqs.body != "PAYLOAD" || in.Personal || in.Refs != nil {
		t.Errorf("by %+v: %+v %q", e.reqs.callers, e.reqs.in, e.reqs.body)
	}
	if left, _ := os.ReadDir(e.h.SpoolDir); len(left) != 0 {
		t.Errorf("left in the spool: %v", left)
	}
	e.reqs.was = store.Working
	if code, body = e.file(t, e.files, good, nil); code != 200 || !strings.Contains(body, `"already":true`) || !strings.Contains(body, "r-20261231-0001") {
		t.Errorf("filed before: %d %s", code, body)
	}
	e.reqs.callers, e.reqs.was = nil, ""
	for name, c := range map[string]struct {
		bearer string
		parts  map[string]string
		hdr    map[string]string
		want   int
	}{
		"only my runner": {e.files, map[string]string{"text": "x", "personal": "false"}, nil, 400}, "refs": {e.files, map[string]string{"text": "x", "refs": "[]"}, nil, 400},
		"no text": {e.files, map[string]string{"unit": "well"}, nil, 400}, "a long unit": {e.files, map[string]string{"text": "x", "unit": strings.Repeat("a", maxUnit+1)}, nil, 413},
		"no right": {e.tok, good, nil, 403}, "nobody": {"", good, nil, 401}, "a runner": {e.rtTok, good, nil, 401}, "a service": {e.svcTok, good, nil, 401},
		"a person's agent": {e.patTok, good, nil, 401}, "a session": {"", good, map[string]string{"Cookie": sessionCookie() + "=" + e.f.newSession(), ReqHeader: "1"}, 401},
		"a page": {e.files, good, map[string]string{"Origin": frontO}, 403}, "a page's fetch": {e.files, good, map[string]string{"Sec-Fetch-Site": "none"}, 403},
	} {
		was := len(e.reqs.callers)
		if code, body := e.file(t, c.bearer, c.parts, c.hdr); code != c.want {
			t.Errorf("%s: %d %s, not %d", name, code, body, c.want)
		}
		if n := len(e.reqs.callers) - was; c.bearer != e.files && n != 0 || n > 1 {
			t.Errorf("%s: %d calls got through", name, n)
		}
	}
	// A page and a service can't send what is an instance's.
	if b, ct := multipartBody(map[string]string{"text": "x", "unit": "well"}); e.call(t, "POST", "/_reef/service/v1/requests", e.svcTok, b, map[string]string{"Content-Type": ct}).StatusCode != 400 {
		t.Error("a service names a unit")
	}

	// One that would be refused isn't read.
	e.reqs.may = &api.Error{Code: api.CodeTooManyOpen, Message: "x"}
	pr, pw := io.Pipe()
	defer pw.Close()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "http://127.0.0.1:8081"+FiledPath, pr) // nothing ever comes
	r.Header.Set("Authorization", "Bearer "+e.files)
	if e.h.Handler().ServeHTTP(w, r); w.Code != 409 || !strings.Contains(w.Body.String(), api.CodeTooManyOpen) {
		t.Errorf("at the limit: %d %s", w.Code, w.Body)
	}
	e.reqs.may, e.reqs.err = nil, errors.New("/home/x is full")
	if code, body := e.file(t, e.files, good, nil); code != 500 || strings.Contains(body, "/home") {
		t.Errorf("trouble of its own: %d %s", code, body)
	}
	e.reqs.err = nil
	e.h.Requests = nil
	if code, _ := e.file(t, e.files, good, nil); code != 403 {
		t.Errorf("nothing takes them: %d", code)
	}
}

// Two uploads of one instance at once and a list a second, and another instance has its own.
func TestAnInstanceWaitsItsTurn(t *testing.T) {
	e := instSetup(t)
	other := e.issue(t, "plc-3", true)
	in, out := make(chan bool, 3), make(chan bool)
	e.reqs.during = func() { in <- true; <-out }
	done := make(chan int, 2)
	one := map[string]string{"text": "x"}
	for range 2 {
		go func() {
			body, ct := multipartBody(one)
			r := httptest.NewRequest("POST", "http://127.0.0.1:8081"+FiledPath, body)
			r.Header.Set("Authorization", "Bearer "+e.files)
			r.Header.Set("Content-Type", ct)
			w := httptest.NewRecorder()
			e.h.Handler().ServeHTTP(w, r)
			done <- w.Code
		}()
		<-in
	}
	if code, body := e.file(t, e.files, one, nil); code != 503 || !strings.Contains(body, `"busy"`) {
		t.Errorf("the third: %d %s", code, body)
	}
	e.reqs.during = nil
	if code, _ := e.file(t, other, one, nil); code != 201 {
		t.Errorf("another instance's: %d", code)
	}
	close(out)
	if a, b := <-done, <-done; a != 201 || b != 201 {
		t.Errorf("the two: %d %d", a, b)
	}
	if code, _ := e.file(t, e.files, one, nil); code != 201 {
		t.Errorf("after them: %d", code)
	}

	at := time.Now()
	e.h.now = func() time.Time { return at }
	list := func(tok string) *http.Response { return e.call(t, "GET", FiledPath, tok, nil, nil) }
	r := list(e.files)
	var got api.FiledList
	if err := json.NewDecoder(r.Body).Decode(&got); r.StatusCode != 200 || err != nil || len(got.Requests) != 1 || got.Front != "https://builder.example" {
		t.Errorf("the list: %d %+v %v", r.StatusCode, got, err)
	}
	if r := list(e.files); r.StatusCode != 503 || r.Header.Get("Retry-After") == "" {
		t.Errorf("at once again: %d", r.StatusCode)
	}
	if r := list(other); r.StatusCode != 200 {
		t.Errorf("another instance's list: %d", r.StatusCode)
	}
	at = at.Add(listOften)
	if r := list(e.files); r.StatusCode != 200 {
		t.Errorf("a second later: %d", r.StatusCode)
	}
}

// The builder takes a browser's call only from its own origins: with a good session, from the
// page of an instance on a sibling host (the same site, so SameSite lets the cookie through) or
// on another port of the builder's own host, nothing is filed or decided.
func TestAnInstancesPageReachesNoBuilder(t *testing.T) {
	e := instSetup(t)
	const id = "/_reef/api/requests/r1"
	cookie := sessionCookie() + "=" + e.f.newSession()
	call := func(front, method, path, origin, site string) int {
		h := map[string]string{"Cookie": cookie, ReqHeader: "1", "Content-Type": "application/json"}
		if origin != "" {
			h["Origin"] = origin
		}
		if site != "" {
			h["Sec-Fetch-Site"] = site
		}
		req := httptest.NewRequest(method, front+path, strings.NewReader("{}"))
		for k, v := range h {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		e.f.Handler().ServeHTTP(w, req)
		return w.Code
	}
	was := e.f.Origins
	defer func() { e.f.Origins = was }()
	const builder = "http://builder.plant.example:8080"
	e.f.Origins = func() authz.Origins { return authz.Origins{Front: builder} }
	if code := call(builder, "GET", "/_reef/api/requests", "", "same-origin"); code != 200 {
		t.Fatalf("the builder's own page: %d", code)
	}
	n := len(e.svc.calls)
	for _, origin := range []string{"http://plc-2.plant.example:8080", "http://builder.plant.example:8081", "https://builder.plant.example:8080", "http://plant.example:8080", "null"} {
		for _, op := range []string{"/approve", "/answer", "/comment", "/reject", "/revert", "/stop", "/pickup", "/apply-now", "/plan", ""} {
			method, path := "POST", id+op
			if op == "" {
				path = "/_reef/api/requests"
			}
			if code := call(builder, method, path, origin, "same-site"); code != 403 {
				t.Errorf("%s from %s: %d", op, origin, code)
			}
		}
		if code := call(builder, "GET", id, origin, "same-site"); code != 403 {
			t.Errorf("a card read from %s: %d", origin, code)
		}
	}
	if code := call(builder, "GET", id, "", "same-site"); code != 403 {
		t.Errorf("a read with no Origin from the same site: %d", code)
	}
	if len(e.svc.calls) != n {
		t.Errorf("reached: %v", e.svc.calls[n:])
	}
}

// A token that is revoked, or loses its right, while the files come in files nothing.
func TestARevokeDuringTheUpload(t *testing.T) {
	e := instSetup(t)
	look := e.h.Lookup
	for name, c := range map[string]struct {
		then func(string) (runnertoken.Token, error)
		want int
	}{
		"still good": {look, 201},
		"revoked":    {func(string) (runnertoken.Token, error) { return runnertoken.Token{}, runnertoken.ErrUnknown }, 401},
		"no right": {func(b string) (runnertoken.Token, error) {
			tk, err := look(b)
			tk.Requests = false
			return tk, err
		}, 403},
		"another's": {func(b string) (runnertoken.Token, error) {
			tk, err := look(b)
			tk.Name = "plc-3"
			return tk, err
		}, 401},
	} {
		e.h.Lookup, e.reqs.callers = look, nil
		b, ct := multipartBody(map[string]string{"text": "x"})
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "http://127.0.0.1:8081"+FiledPath, io.MultiReader(io.LimitReader(b, 20), meanwhile(func() { e.h.Lookup = c.then }), b))
		r.Header.Set("Authorization", "Bearer "+e.files)
		r.Header.Set("Content-Type", ct)
		e.h.Handler().ServeHTTP(w, r)
		calls := 1 // MayFile, before the body
		if c.want == 201 {
			calls = 2
		}
		var one any // a second answer after the first doesn't parse
		if w.Code != c.want || len(e.reqs.callers) != calls || json.Unmarshal(w.Body.Bytes(), &one) != nil {
			t.Errorf("%s: %d %s, %d calls", name, w.Code, w.Body, len(e.reqs.callers))
		}
		if left, _ := os.ReadDir(e.h.SpoolDir); len(left) != 0 {
			t.Errorf("%s: left in the spool: %v", name, left)
		}
	}
}

// meanwhile runs when all before it was read, and has nothing to read itself.
type meanwhile func()

func (f meanwhile) Read([]byte) (int, error) { f(); return 0, io.EOF }

func TestClearSpool(t *testing.T) {
	dir := t.TempDir()
	at := func(n string) string { return filepath.Join(dir, n) }
	if err := ClearSpool(at("none")); err != nil {
		t.Errorf("no folder: %v", err)
	}
	for _, d := range []string{"spool/reef-upload-dir", "spool/sub", "other"} {
		if err := os.MkdirAll(at(d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	keep := []string{"reef-upload-3", "spool/notes", "spool/sub/reef-upload-4", "spool/reef-upload-dir/x", "other/reef-upload-5"}
	for _, f := range append([]string{"spool/reef-upload-1", "spool/reef-upload-2"}, keep...) {
		if err := os.WriteFile(at(f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range map[string]string{"spool/reef-upload-link": "other/reef-upload-5", "linked": "other"} {
		if err := os.Symlink(at(to), at(link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"spool", "linked"} {
		if err := ClearSpool(at(d)); err != nil {
			t.Errorf("%s: %v", d, err)
		}
	}
	for _, f := range append(keep, "spool/reef-upload-link") {
		if _, err := os.Lstat(at(f)); err != nil {
			t.Errorf("not an upload of ours: %v", err)
		}
	}
	for _, f := range []string{"spool/reef-upload-1", "spool/reef-upload-2"} {
		if _, err := os.Lstat(at(f)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stays: %v", f, err)
		}
	}
}
