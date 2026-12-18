package front

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/runnertoken"
)

// agentEnv is svcSetup's front with the MCP route too, over a real
// pats.json: it records what gets through the wall.
type agentEnv struct {
	*svcEnv
	patTok  string
	callers []api.Caller
	bodies  []string
	headers []http.Header
	// admitted counts the calls of Admit, which answers wait.
	admitted atomic.Int32
	wait     time.Duration
	// during runs inside Serve.
	during func(r *http.Request)
}

func agentSetup(t *testing.T) *agentEnv {
	t.Helper()
	e := &agentEnv{svcEnv: svcSetup(t)}
	e.srv.Close()
	out := filepath.Join(t.TempDir(), "pat")
	if _, err := runnertoken.AddPAT(e.state, "laptop", "", 30, out, time.Now()); err != nil {
		t.Fatal(err)
	}
	e.patTok = readTok(t, out)
	reg := runnertoken.OpenPATRegistry(e.state)
	e.f.Agent = (&Agent{Lookup: func(b string) (string, string, error) {
		tk, err := reg.Lookup(b)
		return tk.Name, tk.Owner, err
	}, Admit: func(api.Caller) time.Duration {
		e.admitted.Add(1)
		return e.wait
	}, Serve: func(w http.ResponseWriter, r *http.Request, c api.Caller) {
		if e.during != nil {
			e.during(r)
		}
		b, _ := io.ReadAll(r.Body)
		e.callers, e.bodies, e.headers = append(e.callers, c), append(e.bodies, string(b)), append(e.headers, r.Header.Clone())
		w.WriteHeader(http.StatusOK)
	}}).Handler()
	e.srv = newServer(t, e.f)
	return e
}

// Every kind of token, and a session, at every kind of route. "in" is what let the call through, past the check of
// who is calling: any status but 401.
func TestEveryTokenAtEveryRoute(t *testing.T) {
	e := agentSetup(t)
	routes := map[string]struct{ method, path, body string }{
		"mcp":     {"POST", AgentPath, `{}`},
		"runner":  {"POST", "/_cuttle/runner/v1/take", `not json`}, // 400 for a runner
		"service": {"GET", "/_cuttle/service/v1/instance", ""},
		"api":     {"GET", "/_cuttle/api/instance", ""},
		"login":   {"POST", "/_cuttle/login", `{}`},
	}
	who := map[string]struct {
		bearer string
		hdr    map[string]string
		in     string // the one route that takes it
	}{
		"personal":          {e.patTok, nil, "mcp"},
		"runner":            {e.rtTok, nil, "runner"},
		"service":           {e.svcTok, nil, "service"},
		"session":           {"", map[string]string{"Cookie": sessionCookie() + "=" + e.f.newSession(), ReqHeader: "1"}, "api"},
		"nobody":            {"", nil, ""},
		"CUTTLE_TOKEN":      {e.f.Token, nil, ""},
		"personal, changed": {e.patTok[:len(e.patTok)-1] + "!", nil, ""},
		// The right body behind another kind's prefix.
		"personal as runner": {"cuttle_rt_" + strings.TrimPrefix(e.patTok, runnertoken.PATPrefix), nil, ""},
		"runner as personal": {runnertoken.PATPrefix + strings.TrimPrefix(e.rtTok, "cuttle_rt_"), nil, ""},
		"no scheme":          {"", map[string]string{"Authorization": e.patTok}, ""},
		"basic":              {"", map[string]string{"Authorization": "Basic " + e.patTok}, ""},
		"personal + session": {e.patTok, map[string]string{"Cookie": sessionCookie() + "=" + e.f.newSession(), ReqHeader: "1"}, "mcp"},
	}
	for w, c := range who {
		for name, rt := range routes {
			r := e.call(t, rt.method, rt.path, c.bearer, strings.NewReader(rt.body), c.hdr)
			in := r.StatusCode != http.StatusUnauthorized
			if name == "login" || name == "api" {
				// These also refuse a page that isn't ours, with 403.
				in = r.StatusCode < 400
			}
			if in != (name == c.in) {
				t.Errorf("%s at %s: %d", w, name, r.StatusCode)
			}
		}
	}
	// The personal token reached the MCP server twice, as admin's agent, and
	// no credential went past the wall.
	want := api.Caller{User: "admin", From: authz.Agent, Token: "laptop"}
	if len(e.callers) != 2 || e.callers[0] != want || e.callers[1] != want {
		t.Errorf("callers %+v", e.callers)
	}
	for _, h := range e.headers {
		if h.Get("Authorization") != "" || h.Get("Cookie") != "" {
			t.Errorf("a credential passed on: %v", h)
		}
	}
}

// A personal token reaches nothing on the browser API: no decision, with a
// good session and the front's own Origin beside it or not.
func TestPersonalTokenOnBrowserAPI(t *testing.T) {
	e := agentSetup(t)
	for _, rt := range browserRoutes() {
		for _, hdr := range []map[string]string{
			{ReqHeader: "1"},
			{ReqHeader: "1", "Origin": frontO, "Content-Type": "application/json", "Cookie": sessionCookie() + "=" + e.f.newSession()},
		} {
			r := e.call(t, rt[0], rt[1], e.patTok, strings.NewReader(`{"round":1,"commit":"a","tree":"b"}`), hdr)
			if r.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s %s: %d", rt[0], rt[1], r.StatusCode)
			}
		}
	}
	if len(e.svc.calls) != 0 || len(e.callers) != 0 {
		t.Errorf("reached %v %v", e.svc.calls, e.callers)
	}
}

// What the wall refuses with a good token, before the MCP server sees it,
// and the control beside each.
func TestAgentWall(t *testing.T) {
	e := agentSetup(t)
	pad := func(n int) string { return `{"a":"` + strings.Repeat("x", n-8) + `"}` }
	for name, c := range map[string]struct {
		method, path, body string
		hdr                map[string]string
		want               int
	}{
		"control":         {"POST", AgentPath, `{}`, nil, 200},
		"front's Origin":  {"POST", AgentPath, `{}`, map[string]string{"Origin": frontO}, 403},
		"null Origin":     {"POST", AgentPath, `{}`, map[string]string{"Origin": "null"}, 403},
		"Sec-Fetch-Site":  {"POST", AgentPath, `{}`, map[string]string{"Sec-Fetch-Site": "none"}, 403},
		"Node's fetch":    {"POST", AgentPath, `{}`, map[string]string{"Sec-Fetch-Mode": "cors"}, 200},
		"preflight":       {"OPTIONS", AgentPath, ``, nil, 403},
		"GET":             {"GET", AgentPath, ``, nil, 405},
		"DELETE":          {"DELETE", AgentPath, ``, nil, 405},
		"batch":           {"POST", AgentPath, " \n[{}]", nil, 400},
		"64 KiB":          {"POST", AgentPath, pad(64 << 10), nil, 200},
		"64 KiB and 1":    {"POST", AgentPath, pad(64<<10 + 1), nil, 413},
		"under the route": {"POST", AgentPath + "/x", `{}`, nil, 404},
		"a trailing /":    {"POST", AgentPath + "/", `{}`, nil, 404},
	} {
		before := len(e.callers)
		r := e.call(t, c.method, c.path, e.patTok, strings.NewReader(c.body), c.hdr)
		if r.StatusCode != c.want {
			t.Errorf("%s: %d, want %d", name, r.StatusCode, c.want)
		}
		if got := len(e.callers) - before; (got == 1) != (c.want == 200) {
			t.Errorf("%s: %d calls passed on", name, got)
		} else if got == 1 && e.bodies[before] != c.body {
			t.Errorf("%s: the body changed on the way", name)
		}
		// With no token it is 401 whatever else is wrong, but for a browser.
		if c.want != 403 && c.want != 404 {
			r := e.call(t, c.method, c.path, "", strings.NewReader(c.body), c.hdr)
			if r.StatusCode != 401 || r.Header.Get("WWW-Authenticate") != "Bearer" {
				t.Errorf("%s, no token: %d", name, r.StatusCode)
			}
		}
	}
}

// A body that doesn't arrive: it is counted before it is read, and the
// connection is let go after bodyWait, for a refusal too.
func TestAgentSlowBody(t *testing.T) {
	old := bodyWait
	bodyWait = 100 * time.Millisecond
	t.Cleanup(func() { bodyWait = old })
	e := agentSetup(t)
	for _, c := range []struct {
		name, tok      string
		wait           time.Duration
		want, admitted int
	}{
		{"a good token", e.patTok, 0, 400, 1},
		{"over the limit", e.patTok, 90 * time.Second, 429, 1},
		{"no such token", e.patTok + "x", 0, 401, 0},
	} {
		e.wait = c.wait
		before := e.admitted.Load()
		conn, err := net.Dial("tcp", e.srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: a\r\nAuthorization: Bearer %s\r\nContent-Length: 100\r\n\r\n{", AgentPath, c.tok)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Errorf("%s: no answer: %v", c.name, err)
			continue
		}
		if resp.StatusCode != c.want || int(e.admitted.Load()-before) != c.admitted {
			t.Errorf("%s: %d, counted %d times", c.name, resp.StatusCode, e.admitted.Load()-before)
		}
		if ra := resp.Header.Get("Retry-After"); (ra == "91") != (c.want == 429) {
			t.Errorf("%s: Retry-After %q", c.name, ra)
		}
	}
	if len(e.callers) != 0 {
		t.Errorf("passed on: %v", e.callers)
	}
}

// The body's deadline ends with the body: a call that runs longer goes on.
func TestAgentCallOutlivesBodyWait(t *testing.T) {
	old := bodyWait
	bodyWait = 100 * time.Millisecond
	t.Cleanup(func() { bodyWait = old })
	e := agentSetup(t)
	var ended error
	e.during = func(r *http.Request) {
		select {
		case <-r.Context().Done():
			ended = r.Context().Err()
		case <-time.After(5 * bodyWait):
		}
	}
	if r := e.call(t, "POST", AgentPath, e.patTok, strings.NewReader(`{}`), nil); r.StatusCode != 200 || ended != nil {
		t.Errorf("%d, the call ended: %v", r.StatusCode, ended)
	}
}

// Revoked, and a pats.json that can't be trusted: refused at the next call.
func TestAgentTokenRevokedOrBroken(t *testing.T) {
	e := agentSetup(t)
	try := func() int { return e.call(t, "POST", AgentPath, e.patTok, strings.NewReader(`{}`), nil).StatusCode }
	if st := try(); st != 200 {
		t.Fatalf("live: %d", st)
	}
	if err := runnertoken.RevokePAT(e.state, "laptop", time.Now()); err != nil {
		t.Fatal(err)
	}
	if st := try(); st != 401 {
		t.Errorf("revoked: %d", st)
	}
	out := filepath.Join(t.TempDir(), "pat2")
	if _, err := runnertoken.AddPAT(e.state, "laptop", "", 30, out, time.Now()); err != nil {
		t.Fatal(err)
	}
	e.patTok = readTok(t, out)
	if st := try(); st != 200 {
		t.Errorf("a new one: %d", st)
	}
	breakFile(t, filepath.Join(e.state, runnertoken.PATFileName))
	if st := try(); st != 401 {
		t.Errorf("a file others can read: %d", st)
	}
}

// With no MCP server (an address a token may not cross) the route is 404,
// to anyone.
func TestNoAgent(t *testing.T) {
	e := agentSetup(t)
	e.f.Agent = nil
	e.srv = newServer(t, e.f)
	for _, p := range []string{AgentPath, AgentPath + "/", AgentPath + "/x"} {
		for _, m := range []string{"GET", "POST"} {
			if r := e.call(t, m, p, e.patTok, strings.NewReader(`{}`), nil); r.StatusCode != 404 {
				t.Errorf("%s %s: %d", m, p, r.StatusCode)
			}
		}
	}
}

func newServer(t *testing.T, f *Front) *httptest.Server {
	s := httptest.NewServer(f.Handler())
	t.Cleanup(s.Close)
	return s
}

// breakFile makes a token file readable by others.
func breakFile(t *testing.T, p string) {
	t.Helper()
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
}
