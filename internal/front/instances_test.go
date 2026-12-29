package front

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/proxy"
	"github.com/joyautomation/cuttle/internal/report"
	"github.com/joyautomation/cuttle/internal/runnertoken"
)

// fakeReports notes who reported.
type fakeReports struct {
	from []string
	err  error
}

func (f *fakeReports) Take(_ context.Context, from string, body io.Reader) error {
	if _, err := io.ReadAll(body); err != nil {
		return err
	}
	f.from = append(f.from, from)
	return f.err
}

type instEnv struct {
	*agentEnv
	h       *Instances
	reports *fakeReports
	tok     string // plc-2's
}

func instSetup(t *testing.T) *instEnv {
	t.Helper()
	e := &instEnv{agentEnv: agentSetup(t), reports: &fakeReports{}}
	e.tok = e.issue(t, "plc-2")
	reg := runnertoken.OpenInstanceRegistry(e.state)
	e.h = &Instances{Reports: e.reports, Lookup: func(b string) (string, error) {
		tk, err := reg.Lookup(b)
		if err != nil && !errors.Is(err, runnertoken.ErrUnknown) {
			err = ErrTokenFile
		}
		return tk.Name, err
	}}
	e.f.Instances = RunnerLocal(e.h.Handler())
	e.srv = newServer(t, e.f)
	return e
}

func (e *instEnv) issue(t *testing.T, name string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "it")
	if _, err := runnertoken.AddInstance(e.state, name, out, time.Now()); err != nil {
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
// own front and on a unit's port: the instance token gets nothing that nobody gets, but for the
// one route that is its own. A new route is in it as soon as it is in its tree's list.
func TestInstanceTokenAtEveryRoute(t *testing.T) {
	e := instSetup(t)
	all := append(e.f.routes(), (&Runner{}).routes()...)
	all = append(append(all, (&ServiceAPI{}).routes()...), e.h.routes()...)
	all = append(all, runnerOnlyRoutes(http.NotFoundHandler(), http.NotFoundHandler())...)
	if len(all) < 25 {
		t.Fatalf("only %d routes", len(all))
	}
	leaked, reached := false, 0
	naut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
		for _, vs := range r.Header {
			leaked = leaked || strings.Contains(strings.Join(vs, " "), "cuttle_inst_")
		}
		leaked = leaked || strings.HasPrefix(r.URL.Path, "/_cuttle/instance")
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
		own := 0
		for _, rt := range all {
			methods, path := pathsOf(rt.pattern)
			for _, m := range methods {
				got, nobody := call(m, path, e.tok), call(m, path, "")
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
	other := e.issue(t, "plc-3")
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
		"nobody": {"", nil, 401}, "session": {"", cookie, 401}, "CUTTLE_TOKEN": {e.f.Token, nil, 401},
		"runner": {e.rtTok, nil, 401}, "service": {e.svcTok, nil, 401}, "personal": {e.patTok, nil, 401},
		"changed": {e.tok[:len(e.tok)-1] + "!", nil, 401}, "a runner's behind the prefix": {runnertoken.InstancePrefix + strings.TrimPrefix(e.rtTok, "cuttle_rt_"), nil, 401},
		"as a runner's": {"cuttle_rt_" + body, nil, 401}, "basic": {"", map[string]string{"Authorization": "Basic " + e.tok}, 401},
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
	next := e.issue(t, "plc-2")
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

// An error of ours is logged once a minute, and each report gets its answer.
func TestInstanceErrorsLoggedOnce(t *testing.T) {
	n := 0
	h := (&Instances{Reports: &fakeReports{err: errors.New("no go-ahead yet")}, Lookup: func(string) (string, error) { return "b", nil },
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
