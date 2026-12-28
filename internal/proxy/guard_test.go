package proxy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/session"
)

// A port under guard: a front that knows one session, and a naut stand-in
// with the real mux rules (the mux naut uses), which says what reached it.
type port struct {
	t       *testing.T
	srv     *httptest.Server
	own     string
	mu      sync.Mutex
	reached []string // "METHOD route-pattern uri"
	last    http.Header
	lines   []string
	signed  bool // the session "good" is live
}

const (
	twinOrigin  = "http://127.0.0.1:9101"
	otherOrigin = "http://127.0.0.1:9102"
	frontOrigin = "http://127.0.0.1:8080"
)

func newPort(t *testing.T, all bool, kind authz.Kind, set ...func(*Guard)) *port {
	p := &port{t: t, signed: true}
	mux := http.NewServeMux()
	for _, pat := range []string{"PUT /api/program", "POST /api/tags", "POST /api/notes/{id}/revise", "DELETE /api/substitutes/{id}",
		"POST /alarm-ack/{token}", "POST /api/new", "GET /ws", "GET /"} {
		mux.HandleFunc(pat, func(w http.ResponseWriter, r *http.Request) {
			p.mu.Lock()
			p.reached = append(p.reached, r.Method+" "+pat+" "+r.RequestURI)
			p.last = r.Header.Clone()
			p.last.Set("Host", r.Host)
			p.mu.Unlock()
			if r.URL.Path == "/stream" {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: 1\n\n")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				return
			}
			if r.Header.Get("Upgrade") != "" {
				w.Header().Set("Upgrade", r.Header.Get("Upgrade"))
				w.Header().Set("Connection", "Upgrade")
				w.WriteHeader(http.StatusSwitchingProtocols)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, "naut")
		})
	}
	naut := httptest.NewServer(mux)
	t.Cleanup(naut.Close)
	nu, _ := url.Parse(naut.URL)
	var h http.Handler
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(p.srv.Close)
	p.own = p.srv.URL
	id := "lift"
	o := authz.Origins{Front: frontOrigin, Units: map[string]string{p.own: "lift", otherOrigin: "other"}, Twins: map[string]string{twinOrigin: "r-1"}}
	if kind == authz.Twin {
		id = "r-1"
		o = authz.Origins{Front: frontOrigin, Units: map[string]string{otherOrigin: "lift"}, Twins: map[string]string{p.own: "r-1", twinOrigin: "r-1"}}
	}
	c := Config{FrontOrigin: frontOrigin, Twin: kind == authz.Twin, Resolve: func() *url.URL { return nu }, Guard: Guard{
		Kind: kind, ID: id, Name: "lift", Own: p.own, All: all, Recheck: 20 * time.Millisecond,
		Origins: func() authz.Origins { return o },
		SignedIn: func(r *http.Request) (string, bool) {
			p.mu.Lock()
			defer p.mu.Unlock()
			for _, c := range r.Cookies() {
				if c.Name == session.CookieName && c.Value == "good" && p.signed {
					return "admin", true
				}
			}
			return "", false
		},
		Logf: func(f string, a ...any) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.lines = append(p.lines, fmt.Sprintf(f, a...))
		},
	}}
	for _, f := range set {
		f(&c.Guard)
	}
	if kind == authz.Twin { // a twin has one target, and its Host goes on as it came
		c.Resolve, c.Target = nil, nu
	}
	h = New(c)
	return p
}

type hdr map[string]string

var good = session.CookieName + "=good"

func (p *port) do(method, path string, h hdr) (*http.Response, string) {
	p.t.Helper()
	p.mu.Lock()
	p.reached = nil
	p.mu.Unlock()
	req, err := http.NewRequest(method, p.srv.URL+path, strings.NewReader("BODYTEXT"))
	if err != nil {
		p.t.Fatal(err)
	}
	for k, v := range h {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		p.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (p *port) got() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.reached...)
}

// want checks the status, and that a refused call never reached naut.
func (p *port) want(what, method, path string, h hdr, status int) {
	p.t.Helper()
	resp, body := p.do(method, path, h)
	if resp.StatusCode != status {
		p.t.Errorf("%s: %d, want %d: %s", what, resp.StatusCode, status, body)
	}
	if reached := len(p.got()) > 0; reached != (status < 300) {
		p.t.Errorf("%s: reached naut: %v", what, p.got())
	}
}

// Who may do what with the default setting, each refusal beside a control.
func TestGuardDefault(t *testing.T) {
	p := newPort(t, false, authz.Unit)
	p.want("a read, signed out", "GET", "/api/state", nil, 200)
	p.want("a read from another site, as before", "GET", "/api/state", hdr{"Origin": "https://evil.example"}, 200)
	p.want("a button on the unit's page", "POST", "/api/tags", hdr{"Origin": p.own}, 200)
	p.want("a button from a script", "POST", "/api/tags", nil, 200)
	p.want("the program, signed in, from the unit's page", "PUT", "/api/program", hdr{"Origin": p.own, "Cookie": good}, 200)
	p.want("a route naut may add, signed in", "POST", "/api/new", hdr{"Origin": p.own, "Cookie": good}, 200)

	p.want("the program, signed out", "PUT", "/api/program", hdr{"Origin": p.own}, 401)
	p.want("the program, from a script", "PUT", "/api/program", nil, 401)
	p.want("the program, a stale session", "PUT", "/api/program", hdr{"Origin": p.own, "Cookie": session.CookieName + "=old"}, 401)
	p.want("a route naut may add, signed out", "POST", "/api/new", hdr{"Origin": p.own}, 401)
	p.want("an open path, another method", "PUT", "/api/tags", hdr{"Origin": p.own}, 401)
	p.want("OPTIONS", "OPTIONS", "/api/tags", hdr{"Origin": p.own}, 401)
	p.want("an unknown method", "SPLINE", "/ws", hdr{"Origin": p.own}, 401)
	for _, b := range []string{"Bearer cuttle_rt_x", "Bearer cuttle_st_x", "Bearer cuttle_pat_x", "Basic YTpi"} {
		p.want("the program, "+b, "PUT", "/api/program", hdr{"Origin": p.own, "Authorization": b}, 401)
		p.want("the program, a session and "+b, "PUT", "/api/program", hdr{"Origin": p.own, "Cookie": good, "Authorization": b}, 401)
	}
	for _, from := range []string{twinOrigin, otherOrigin, frontOrigin, "https://evil.example", "null", p.own + ".evil.example", "http://localhost:1"} {
		p.want("the program from "+from, "PUT", "/api/program", hdr{"Origin": from, "Cookie": good}, 403)
		p.want("a button from "+from, "POST", "/api/tags", hdr{"Origin": from, "Cookie": good}, 403)
		p.want("a button from "+from+", signed out", "POST", "/api/tags", hdr{"Origin": from}, 403)
	}
	p.want("the program, signed in, no Origin", "PUT", "/api/program", hdr{"Cookie": good}, 403)
	p.want("a button, no Origin, Sec-Fetch-Site", "POST", "/api/tags", hdr{"Sec-Fetch-Site": "same-site"}, 403)
}

func TestGuardTwin(t *testing.T) {
	for _, all := range []bool{false, true} {
		p := newPort(t, all, authz.Twin)
		p.want("a button on the twin's page", "POST", "/api/tags", hdr{"Origin": p.own, "Cookie": good}, 200)
		p.want("a read", "GET", "/api/state", hdr{"Cookie": good}, 200)
		p.want("the program", "PUT", "/api/program", hdr{"Origin": p.own, "Cookie": good}, 403)
		p.want("the program, signed out", "PUT", "/api/program", hdr{"Origin": p.own}, 403)
		for _, from := range []string{twinOrigin, otherOrigin, frontOrigin, "null"} {
			p.want("a button from "+from, "POST", "/api/tags", hdr{"Origin": from, "Cookie": good}, 403)
		}
		out := 200
		if all {
			out = 401
		}
		p.want("a button, signed out", "POST", "/api/tags", hdr{"Origin": p.own}, out)
		p.want("a read, signed out", "GET", "/api/state", nil, out)
	}
}

func TestGuardAll(t *testing.T) {
	p := newPort(t, true, authz.Unit)
	p.want("a read", "GET", "/api/state", hdr{"Cookie": good}, 200)
	p.want("a read by the page", "GET", "/api/state", hdr{"Cookie": good, "Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "cors"}, 200)
	p.want("a link from the front", "GET", "/", hdr{"Cookie": good, "Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, 200)
	p.want("a button", "POST", "/api/tags", hdr{"Cookie": good, "Origin": p.own}, 200)

	p.want("a read, signed out", "GET", "/api/state", nil, 401)
	p.want("a read with a bearer", "GET", "/api/state", hdr{"Authorization": "Bearer cuttle_pat_x"}, 401)
	p.want("HEAD, signed out", "HEAD", "/api/state", nil, 401)
	p.want("a button, signed out", "POST", "/api/tags", hdr{"Origin": p.own}, 401)
	p.want("a button, no Origin", "POST", "/api/tags", hdr{"Cookie": good}, 403)
	p.want("a twin's page reading", "GET", "/api/state", hdr{"Cookie": good, "Origin": twinOrigin}, 403)
	p.want("another page's image", "GET", "/x.png", hdr{"Cookie": good, "Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "no-cors"}, 403)
	p.want("another page's frame", "GET", "/", hdr{"Cookie": good, "Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"}, 403)
	// What a service worker's own fetch of a page load looks like. It is the
	// same for a tab and for another page's frame, so neither passes.
	p.want("a page load through a worker", "GET", "/", hdr{"Cookie": good, "Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "empty"}, 403)
	p.want("the same, from the front by its Referer", "GET", "/", hdr{"Cookie": good, "Referer": frontOrigin + "/", "Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "empty"}, 403)
	p.want("the same, from another site", "GET", "/", hdr{"Cookie": good, "Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "empty"}, 403)
	p.want("the same, signed out", "GET", "/", hdr{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "empty"}, 303)
	p.want("another page loading the worker's script", "GET", "/sw.js", hdr{"Cookie": good, "Service-Worker": "script", "Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "script"}, 403)
	p.want("the worker's script, signed out", "GET", "/sw.js", hdr{"Service-Worker": "script", "Sec-Fetch-Site": "same-origin"}, 401)
}

// With all, opening a page signed out goes to the sign-in, which knows the
// way back.
func TestGuardSendsAPersonToTheSignIn(t *testing.T) {
	p := newPort(t, true, authz.Unit)
	for _, h := range []hdr{{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, {"Accept": "text/html,*/*"}} {
		resp, _ := p.do("GET", "/pumps?a=1&b=//evil", h)
		u, err := url.Parse(resp.Header.Get("Location"))
		if resp.StatusCode != 303 || err != nil || u.Scheme+"://"+u.Host+u.Path != frontOrigin+"/_cuttle/login" ||
			u.Query().Get("unit") != "lift" || u.Query().Get("path") != "/pumps?a=1&b=//evil" || resp.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%v: %d %v", h, resp.StatusCode, resp.Header)
		}
		if len(p.got()) > 0 {
			t.Errorf("%v reached naut", h)
		}
	}
	tw := newPort(t, true, authz.Twin)
	if resp, _ := tw.do("GET", "/", hdr{"Accept": "text/html"}); resp.Header.Get("Location") != frontOrigin+"/_cuttle/login" {
		t.Errorf("a twin: %v", resp.Header)
	}
}

// A live stream ends when its person signs out, and not before.
func TestGuardAllEndsAStreamAtSignOut(t *testing.T) {
	p := newPort(t, true, authz.Unit)
	req, _ := http.NewRequest("GET", p.srv.URL+"/stream", nil)
	req.Header.Set("Cookie", good)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	done := make(chan struct{})
	go func() { io.Copy(io.Discard, resp.Body); close(done) }()
	select {
	case <-done:
		t.Fatal("the stream ended while signed in")
	case <-time.After(200 * time.Millisecond):
	}
	p.mu.Lock()
	p.signed = false
	p.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream outlived the session")
	}
}

// Whatever the spelling, a signed-out call never reaches a route that isn't
// the operator's. The stand-in is the mux naut uses, so a spelling it would
// decode into /api/program shows up here.
func TestGuardPathSpellings(t *testing.T) {
	p := newPort(t, false, authz.Unit)
	for _, path := range []string{"/api/program", "/%61pi/program", "/api/%70rogram", "/api%2Fprogram", "//api/program", "/api//program", "/./api/program",
		"/x/../api/program", "/api/tags/../program", "/api/tags/%2e%2e/program", "/api/program/", "/API/program", "/api/program;x", "/api/program%00",
		"/api/tags%2f..%2fprogram", `/api\program`, "/api/notes/../program", "/api/notes/%2e%2e/revise", "/api/notes/%2e/revise"} {
		for _, m := range []string{"PUT", "POST", "DELETE"} {
			resp, _ := p.do(m, path, hdr{"Origin": p.own})
			if resp.StatusCode != 401 || len(p.got()) > 0 {
				t.Errorf("%s %s signed out: %d, reached %v", m, path, resp.StatusCode, p.got())
			}
		}
	}
	// Spellings of an operator's route that aren't its own, and the ids a client encodes.
	for _, path := range []string{"/%61pi/tags", "/api/tags/", "/api/Tags", "//api/tags", "/api/notes//revise", "/api/notes/a%2fb/revise", "/api/notes/a%5cb/revise", "/api/notes/a%0ab/revise", "/api/notes/a/b/revise"} {
		p.want("POST "+path, "POST", path, hdr{"Origin": p.own}, 401)
	}
	for _, path := range []string{"/api/tags", "/api/notes/n1/revise", "/api/notes/a%20b%3A1/revise", "/api/tags?x=/api/program"} {
		p.want("POST "+path, "POST", path, hdr{"Origin": p.own}, 200)
		if g := p.got(); len(g) == 1 && !strings.HasSuffix(g[0], " "+path) {
			t.Errorf("naut saw another path: sent %s, got %s", path, g[0])
		}
	}
}

// raw sends one request as written and returns the status.
func (p *port) raw(head string) int {
	p.t.Helper()
	p.mu.Lock()
	p.reached = nil
	p.mu.Unlock()
	c, err := net.Dial("tcp", strings.TrimPrefix(p.srv.URL, "http://"))
	if err != nil {
		p.t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, head+"\r\nConnection: close\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		p.t.Fatalf("%q: %v", head, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestGuardRequestTargets(t *testing.T) {
	p := newPort(t, false, authz.Unit)
	for head, want := range map[string]int{
		"PUT http://10.9.8.7/api/program HTTP/1.1\r\nHost: 127.0.0.1": 401,
		"POST http://10.9.8.7/api/tags HTTP/1.1\r\nHost: 127.0.0.1":   200, // judged on its path, and sent to this unit's naut
		"GET http:api/program HTTP/1.1\r\nHost: 127.0.0.1":            400,
		"PUT http:api/program HTTP/1.1\r\nHost: 127.0.0.1":            400,
		"CONNECT x:80 HTTP/1.1\r\nHost: 127.0.0.1:80":                 400,
		"GET / HTTP/1.1\r\nHost: 127.0.0.1":                           200,
		// Two Origins are no origin.
		"POST /api/tags HTTP/1.1\r\nHost: 127.0.0.1\r\nOrigin: " + p.own + "\r\nOrigin: " + twinOrigin: 403,
		"POST /api/tags HTTP/1.1\r\nHost: 127.0.0.1\r\nOrigin: " + twinOrigin + "\r\nOrigin: " + p.own: 403,
		"POST /api/tags HTTP/1.1\r\nHost: 127.0.0.1\r\nOrigin: " + p.own:                               200,
	} {
		if got := p.raw(head); got != want || len(p.got()) > 0 != (want == 200) {
			t.Errorf("%q: %d, want %d, reached %v", head, got, want, p.got())
		}
	}
	// net/http answers this one itself, with no handler.
	if p.raw("OPTIONS * HTTP/1.1\r\nHost: 127.0.0.1"); len(p.got()) > 0 {
		t.Errorf("OPTIONS * reached %v", p.got())
	}
}

// A port goes by an address, localhost or its own origin's host. Any other
// name may be a site's that was pointed at this address (DNS rebinding).
func TestGuardHost(t *testing.T) {
	for _, kind := range []authz.Kind{authz.Unit, authz.Twin} {
		p := newPort(t, false, kind)
		for host, ok := range map[string]bool{
			strings.TrimPrefix(p.own, "http://"): true, "127.0.0.1": true, "10.1.2.3:18100": true, "[::1]:18100": true, "[fd7a::1]": true,
			"localhost": true, "localhost:18100": true, "LOCALHOST:1": true,
			"evil.example": false, "evil.example:18100": false, "localhost.evil.example": false, "127.0.0.1.evil.example": false,
			"127.0.0.1.nip.io:18100": false, "a.localhost": false, "2130706433": false, "plant": false, "evil.example.": false,
		} {
			want, n := 200, 1
			if !ok {
				want, n = 403, 0
			}
			for _, head := range []string{"GET /api/program HTTP/1.1", "GET / HTTP/1.1", "POST /api/tags HTTP/1.1"} {
				if got := p.raw(head + "\r\nHost: " + host); got != want || len(p.got()) != n {
					t.Errorf("%s: %s at Host %q: %d, want %d, %d reached naut", kind, head, host, got, want, len(p.got()))
				}
			}
			// The target's own host counts, as Go reads it.
			if got := p.raw("GET http://" + host + "/api/program HTTP/1.1\r\nHost: 127.0.0.1"); got != want || len(p.got()) != n {
				t.Errorf("%s: an absolute target at %q: %d, want %d", kind, host, got, want)
			}
		}
	}
	// What no browser sends: only a call with no Host at all passes.
	for host, ok := range map[string]bool{"": true, "127.0.0.1:": true, "::1": true,
		":18100": false, "[]": false, "[]:18100": false, "[::1": false, "::1]": false, "[127.0.0.1": false,
		"localhost:18100.evil.example": false, "[::1]:80evil.example": false, "127.0.0.1:http": false, "127.0.0.1:-1": false, "127.0.0.1:123456": false} {
		if got := (Guard{Own: "http://127.0.0.1:18100"}).hostOK(host); got != ok {
			t.Errorf("Host %q: %v, want %v", host, got, ok)
		}
	}
	for _, host := range []string{":18100", "[]", "[]:18100"} {
		if (Guard{}).hostOK(host) {
			t.Errorf("Host %q passes where the port has no address of its own", host)
		}
	}
	// A unit served under a name of its own answers to it.
	g := Guard{Own: "http://Plant.example:18100"}
	if !g.hostOK("plant.example:18100") || g.hostOK("other.example:18100") {
		t.Error("the own origin's host")
	}
}

// Anyone can send refused writes: they don't fill the log, and a person's
// are always in it.
func TestRefusedWritesDoNotFillTheLog(t *testing.T) {
	p := newPort(t, false, authz.Unit)
	count := func(what string) (n int) {
		time.Sleep(20 * time.Millisecond)
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, l := range p.lines {
			if strings.Contains(l, what) {
				n++
			}
		}
		return n
	}
	for range maxRefusals + 15 {
		p.do("PUT", "/api/program", hdr{"Origin": p.own})
		p.do("OPTIONS", "/api/program", hdr{"Origin": twinOrigin})
	}
	if n := count(`person="-"`); n != maxRefusals {
		t.Errorf("%d lines for callers with no session, want %d", n, maxRefusals)
	}
	for range 3 {
		p.do("PUT", "/api/program", hdr{"Origin": twinOrigin, "Cookie": good})
	}
	if n := count(`person="admin"`); n != 3 {
		t.Errorf("%d lines for a person's refused writes, want 3", n)
	}

}

// How many were left out is logged when their minute ends, also when no
// other refusal follows.
func TestTheCountOfUnloggedRefusals(t *testing.T) {
	p := newPort(t, false, authz.Unit, func(g *Guard) { g.refusalsFor = 300 * time.Millisecond })
	count := func(what string) int {
		p.mu.Lock()
		defer p.mu.Unlock()
		return strings.Count(strings.Join(p.lines, "\n"), what)
	}
	refuse := func(n int) {
		for range n {
			p.do("PUT", "/api/program", hdr{"Origin": p.own})
		}
	}
	refuse(maxRefusals + 4)
	if n := count("not logged"); n != 0 {
		t.Errorf("the count came before the time was up")
	}
	time.Sleep(400 * time.Millisecond)
	if n := count(`person="-" unit="lift" outcome="4 more refused, not logged"`); n != 1 {
		t.Errorf("%d lines with the count, want 1: %q", n, p.lines)
	}
	// Then the next ones are logged again, and no count follows when none is left out.
	refuse(maxRefusals)
	time.Sleep(400 * time.Millisecond)
	if n, c := count("refused 401"), count("not logged"); n != 2*maxRefusals || c != 1 {
		t.Errorf("%d refusals and %d counts, want %d and 1", n, c, 2*maxRefusals)
	}
}

// A button pressed at a wrong Host is not logged, like any button, and takes
// no place of a refusal that is.
func TestWrongHostButtonsAreNotLogged(t *testing.T) {
	for _, all := range []bool{false, true} {
		p := newPort(t, all, authz.Unit)
		for range maxRefusals {
			p.raw("POST /api/tags HTTP/1.1\r\nHost: evil.example")
		}
		p.raw("PUT /api/program HTTP/1.1\r\nHost: evil.example")
		time.Sleep(20 * time.Millisecond)
		p.mu.Lock()
		s := strings.Join(p.lines, "\n")
		p.mu.Unlock()
		// With all a button needs a sign-in: it is logged as any other write.
		if buttons, change := strings.Count(s, "/api/tags"), strings.Contains(s, `path="/api/program" outcome="refused 403 wrong_host"`); buttons != map[bool]int{false: 0, true: maxRefusals}[all] || change == all {
			t.Errorf("all %v: %d buttons logged, the change logged: %v", all, buttons, change)
		}
	}
}

func TestAlarmTokenStaysPut(t *testing.T) {
	all := newPort(t, true, authz.Unit)
	for _, path := range []string{"/alarm-ack/SECRET", "/%61larm-ack/SECRET", "//alarm-ack/SECRET", "/x/../alarm-ack/SECRET",
		"/alarm-ack/SECRET/", "/alarm-ack/SECRET/..", "/alarm-ack/SECRET/%2e%2e", "//alarm-ack/SECRET/../..",
		"/alarm-inbound/voice/SECRET/..", "/alarm-inbound/voice/SECRET", "/alarm-inbound/voic%65/SECRET", "/alarm-inbound/voice/SECRET/y"} {
		resp, _ := all.do("GET", path+"?x=SECRET", hdr{"Accept": "text/html"})
		if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || loc != frontOrigin+"/_cuttle/login?unit=lift" {
			t.Errorf("%s: %d to %q", path, resp.StatusCode, loc)
		}
		p := newPort(t, true, authz.Unit)
		p.do("POST", path, hdr{"Origin": p.own})
		time.Sleep(10 * time.Millisecond)
		p.mu.Lock()
		if s := strings.Join(p.lines, "\n"); strings.Contains(s, "SECRET") || !strings.Contains(s, "…") {
			t.Errorf("%s: logged %q", path, s)
		}
		p.mu.Unlock()
	}
	// A code in the query of naut's own sign-in doesn't go to the front either.
	for _, path := range []string{"/auth/oidc/callback?code=SECRET&state=SECRET", "/auth/oidc/elevated?t=SECRET", "/%61uth/oidc/callback?code=SECRET",
		"//auth/oidc/elevated/..?t=SECRET", "/alarm-inbound/sms?token=SECRET"} {
		resp, _ := all.do("GET", path, hdr{"Accept": "text/html"})
		if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || loc != frontOrigin+"/_cuttle/login?unit=lift" {
			t.Errorf("%s: %d to %q", path, resp.StatusCode, loc)
		}
	}
	// The control: any other page is gone back to, with its query.
	for path, want := range map[string]string{"/alarms?x=1": "%2Falarms%3Fx%3D1", "/authors?x=1": "%2Fauthors%3Fx%3D1"} {
		resp, _ := all.do("GET", path, hdr{"Accept": "text/html"})
		if loc := resp.Header.Get("Location"); !strings.HasSuffix(loc, "&path="+want) {
			t.Errorf("another page: %q", loc)
		}
	}
}

// No upgraded connection, and no header that makes a read a write.
func TestGuardUpgradeAndOverride(t *testing.T) {
	p := newPort(t, false, authz.Unit)
	resp, _ := p.do("GET", "/ws", hdr{"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Key": "x", "Origin": twinOrigin})
	if resp.StatusCode != 200 || p.last.Get("Upgrade") != "" {
		t.Errorf("an upgrade went through: %d %v", resp.StatusCode, p.last)
	}
	p.do("GET", "/api/state", hdr{"X-HTTP-Method-Override": "PUT", "X-HTTP-Method": "PUT", "X-Method-Override": "PUT", "X-Other": "kept"})
	if p.last.Get("X-Http-Method-Override")+p.last.Get("X-Http-Method")+p.last.Get("X-Method-Override") != "" || p.last.Get("X-Other") != "kept" {
		t.Errorf("naut saw %v", p.last)
	}
}

// naut sees its own origin for a write the guard let through, and any other
// Origin as it came.
func TestOriginForNaut(t *testing.T) {
	p := newPort(t, false, authz.Unit)
	p.do("POST", "/api/tags", hdr{"Origin": p.own})
	if o := p.last.Get("Origin"); o != "http://"+p.last.Get("Host") || o == p.own {
		t.Errorf("a button: Origin %q for Host %q", o, p.last.Get("Host"))
	}
	p.do("POST", "/api/tags", nil)
	if o := p.last.Get("Origin"); o != "" {
		t.Errorf("a script's write got an Origin: %q", o)
	}
	for _, from := range []string{twinOrigin, "https://evil.example", "null"} {
		p.do("GET", "/api/state", hdr{"Origin": from})
		if o := p.last.Get("Origin"); o != from {
			t.Errorf("a read from %s went on as %q", from, o)
		}
	}
	tw := newPort(t, false, authz.Twin)
	tw.do("POST", "/api/tags", hdr{"Origin": tw.own})
	if o := tw.last.Get("Origin"); o != "http://"+tw.last.Get("Host") {
		t.Errorf("a twin's button: Origin %q for Host %q", o, tw.last.Get("Host"))
	}
}

func TestSessionNeverReachesNaut(t *testing.T) {
	p := newPort(t, false, authz.Unit)
	for _, c := range []string{good, "a=1; " + good, session.CookieName + " =good; a=1", session.CookieName + "\t=good", session.CookieName,
		// The browser sends another instance's on the same machine along: ports don't part cookies.
		session.Cookie("plc-2") + "=theirs", "a=1; " + session.Cookie("plc-2") + " =theirs"} {
		p.do("PUT", "/api/program", hdr{"Origin": p.own, "Cookie": c + "; " + good})
		if len(p.got()) == 0 {
			t.Errorf("%q: the control didn't reach naut", c)
		}
		if got := p.last.Get("Cookie"); strings.Contains(got, session.CookieName) {
			t.Errorf("%q: naut saw %q", c, got)
		}
	}
}

// A page with a session can't be framed by another; without one, a portal's
// frame works as before.
func TestFramedOnlyByItselfWhenSignedIn(t *testing.T) {
	p := newPort(t, false, authz.Unit)
	if resp, _ := p.do("GET", "/", hdr{"Cookie": good}); resp.Header.Get("Content-Security-Policy") != "frame-ancestors 'self'" {
		t.Errorf("signed in: %v", resp.Header)
	}
	for _, h := range []hdr{nil, {"Cookie": good}} {
		if resp, _ := p.do("GET", "/", h); resp.Header.Get("Vary") != "Cookie" {
			t.Errorf("a cache may mix the two: %v", resp.Header)
		}
	}
	if resp, _ := p.do("GET", "/", nil); resp.Header.Get("Content-Security-Policy") != "" {
		t.Errorf("signed out: %v", resp.Header)
	}
}

func TestRefusalSaysWhereToSignIn(t *testing.T) {
	p := newPort(t, false, authz.Unit)
	login := frontOrigin + "/_cuttle/login?unit=lift"
	resp, body := p.do("PUT", "/api/program", hdr{"Origin": p.own})
	var j struct{ Error string }
	if err := json.Unmarshal([]byte(body), &j); err != nil || !strings.Contains(j.Error, "Sign in to Cuttle") || !strings.HasSuffix(j.Error, login) ||
		resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("under /api/: %q %v", body, resp.Header)
	}
	resp, body = p.do("POST", "/other", hdr{"Origin": p.own})
	if !strings.HasPrefix(body, "Sign in to Cuttle") || !strings.HasSuffix(strings.TrimSpace(body), login) || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
		t.Errorf("elsewhere: %q %v", body, resp.Header)
	}
	if _, body = p.do("POST", "/api/tags", hdr{"Origin": twinOrigin}); !strings.Contains(body, "open "+p.own+"/") {
		t.Errorf("from another page: %q", body)
	}
	tw := newPort(t, false, authz.Twin)
	if _, body = tw.do("PUT", "/api/program", hdr{"Origin": tw.own, "Cookie": good}); !strings.Contains(body, "This is a twin") {
		t.Errorf("a twin: %q", body)
	}
}

// One line for each write that needed a sign-in, with no body, query or
// link token, and none for a read or an open button.
func TestWriteLog(t *testing.T) {
	p := newPort(t, false, authz.Unit)
	line := func() string {
		time.Sleep(10 * time.Millisecond) // the line comes after the answer
		p.mu.Lock()
		defer p.mu.Unlock()
		s := strings.Join(p.lines, "\n")
		p.lines = nil
		return s
	}
	p.do("GET", "/api/state", nil)
	p.do("POST", "/api/tags", hdr{"Origin": p.own})
	p.do("POST", "/api/tags", hdr{"Origin": twinOrigin})
	if l := line(); l != "" {
		t.Errorf("logged: %s", l)
	}
	p.do("PUT", "/api/program?task=SECRETQ", hdr{"Origin": p.own, "Cookie": good})
	l := line()
	var ts, rest string
	if _, err := fmt.Sscanf(l, "unit write: %s", &ts); err != nil {
		t.Fatalf("%q: %v", l, err)
	}
	if _, err := time.Parse(time.RFC3339, ts); err != nil {
		t.Error(err)
	}
	_, rest, _ = strings.Cut(l, ts+" ")
	if rest != `person="admin" unit="lift" method="PUT" path="/api/program" outcome="200"` {
		t.Errorf("a change: %q", rest)
	}
	for _, c := range []struct {
		h    hdr
		want string
	}{
		{hdr{"Origin": p.own}, `person="-" unit="lift" method="PUT" path="/api/program" outcome="refused 401 unauthenticated"`},
		{hdr{"Origin": twinOrigin, "Cookie": good}, `person="admin" unit="lift" method="PUT" path="/api/program" outcome="refused 403 wrong_origin"`},
	} {
		p.do("PUT", "/api/program", c.h)
		if l := line(); !strings.HasSuffix(l, c.want) || strings.Contains(l, "\n") {
			t.Errorf("%q, want %q", l, c.want)
		}
	}
	p.do("PUT", "/x"+strings.Repeat("y", 5000)+"%0aunit", hdr{"Origin": p.own})
	if l := line(); len(l) > 400 || strings.Contains(l, "\n") || strings.Contains(l, "BODYTEXT") {
		t.Errorf("a long path: %d bytes", len(l))
	}
	all := newPort(t, true, authz.Unit)
	all.do("POST", "/alarm-ack/SECRETTOKEN", hdr{"Origin": all.own, "Cookie": good})
	all.do("POST", "/api/tags", hdr{"Origin": all.own})
	time.Sleep(10 * time.Millisecond)
	if s := strings.Join(all.lines, "\n"); strings.Contains(s, "SECRET") || !strings.Contains(s, `path="/alarm-ack/…"`) || !strings.Contains(s, `path="/api/tags" outcome="refused 401`) {
		t.Errorf("with all: %s", s)
	}
}

// A guard with nobody to ask takes everyone as signed out.
func TestGuardWithNoSessions(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("a change reached naut")
		}
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	var h http.Handler
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	defer s.Close()
	h = New(Config{Target: u, FrontOrigin: frontOrigin, Guard: Guard{Kind: authz.Unit, ID: "lift", Own: s.URL,
		Origins: func() authz.Origins { return authz.Origins{Units: map[string]string{s.URL: "lift"}} }}})
	for m, want := range map[string]int{"GET": 200, "PUT": 401} {
		req, _ := http.NewRequest(m, s.URL+"/api/program", nil)
		req.Header.Set("Origin", s.URL)
		req.Header.Set("Cookie", good)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", m, resp.StatusCode, want)
		}
	}
}

// A guard nobody filled in refuses everything.
func TestZeroGuardRefuses(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("reached") }))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	s := httptest.NewServer(New(Config{Target: u, FrontOrigin: frontOrigin}))
	defer s.Close()
	for _, m := range []string{"GET", "POST", "PUT"} {
		req, _ := http.NewRequest(m, s.URL+"/api/tags", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Errorf("%s: %d", m, resp.StatusCode)
		}
	}
}
