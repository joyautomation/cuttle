package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/proxy"
	"github.com/joyautomation/cuttle/internal/serve"
	"github.com/joyautomation/cuttle/internal/twin"
)

// The rule on a unit's port against a real naut at the
// pinned commit (CUTTLE_TEST_NAUT): a built cuttle serve, its real session,
// and the headers a browser sends. A stand-in for naut hid that a button
// never worked in a browser: naut compares Origin with the Host it is given.

const signInUnit = `name: lift
server:
  addr: "localhost:8080"
  online-edits: true
tasks:
  - program: m.st
    scan: 100ms
tags:
  - { name: Sensor,   role: input,    type: REAL, init: 0.0 }
  - { name: Setpoint, role: setpoint, type: REAL, init: 50.0 }
  - { name: Actuator, role: output,   type: REAL }
driver:
  type: memory
`

const signInProgram = "PROGRAM PSt\nActuator := Setpoint - Sensor;\nEND_PROGRAM\n"

func realNaut(t *testing.T) string {
	t.Helper()
	p := os.Getenv("CUTTLE_TEST_NAUT")
	if p == "" {
		skipUnlessLocal(t, "CUTTLE_TEST_NAUT is not set")
	}
	return p
}

// page is calls to one port of a unit or a twin, with a cookie jar or none.
type page struct {
	t   *testing.T
	url string
	hc  *http.Client
}

func (p page) do(method, path, body string, h map[string]string) (*http.Response, string) {
	p.t.Helper()
	req, err := http.NewRequest(method, p.url+path, strings.NewReader(body))
	if err != nil {
		p.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range h {
		req.Header.Set(k, v)
	}
	resp, err := p.hc.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func client1(jar http.CookieJar) *http.Client {
	return &http.Client{Jar: jar, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// setpoint and source are what the controller itself holds, asked past the
// rule under test.
func (p page) setpoint() float64 {
	p.t.Helper()
	_, b := p.do("GET", "/api/state", "", nil)
	var s struct{ Tags map[string]any }
	if err := json.Unmarshal([]byte(b), &s); err != nil {
		p.t.Fatalf("state: %s", b)
	}
	v, _ := s.Tags["Setpoint"].(float64)
	return v
}

func (p page) source() string {
	p.t.Helper()
	_, b := p.do("GET", "/api/program", "", nil)
	var s struct{ Source string }
	json.Unmarshal([]byte(b), &s)
	return s.Source
}

func (p page) button(what string, value int, origin string, want int, extra map[string]string) {
	p.t.Helper()
	h := map[string]string{}
	if origin != "" {
		h["Origin"] = origin
	}
	for k, v := range extra {
		h[k] = v
	}
	before := p.setpoint()
	resp, b := p.do("POST", "/api/tags", fmt.Sprintf(`{"name":"Setpoint","value":%d}`, value), h)
	if resp.StatusCode != want {
		p.t.Errorf("a button, %s: %d, want %d: %s", what, resp.StatusCode, want, b)
	}
	now := before
	if want == 204 {
		now = float64(value)
	}
	if got := p.setpoint(); got != now {
		p.t.Errorf("a button, %s: the controller's Setpoint is %v, want %v", what, got, now)
	}
}

func (p page) program(what, method, path, origin string, want int) {
	p.t.Helper()
	h := map[string]string{}
	if origin != "" {
		h["Origin"] = origin
	}
	before := p.source()
	next := strings.Replace(signInProgram, "END_PROGRAM", fmt.Sprintf("(* %s %d *)\nEND_PROGRAM", strings.ReplaceAll(what, "*", ""), time.Now().UnixNano()), 1)
	body, _ := json.Marshal(map[string]string{"source": next})
	resp, b := p.do(method, path, string(body), h)
	if resp.StatusCode != want {
		p.t.Errorf("the program, %s: %d, want %d: %s", what, resp.StatusCode, want, b)
	}
	if changed := p.source() != before; changed != (want == 200) {
		p.t.Errorf("the program, %s: changed=%v", what, changed)
	}
}

// endServe ends serve the way an operator does. Killed outright it would
// leave its units running: each is in a process group of its own.
func endServe(t *testing.T, srv *proc) {
	t.Helper()
	srv.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-srv.done:
	case <-time.After(60 * time.Second):
		t.Error("serve didn't stop")
	}
}

// noneLeft stops whatever still runs in dir when the test ends, however it
// ends, and says so: the units are real controllers.
func noneLeft(t *testing.T, dir string) {
	t.Cleanup(func() {
		cwds, _ := filepath.Glob("/proc/[0-9]*/cwd")
		for _, l := range cwds {
			if cwd, err := os.Readlink(l); err != nil || !strings.HasPrefix(cwd, dir+"/") {
				continue
			}
			pid, err := strconv.Atoi(filepath.Base(filepath.Dir(l)))
			if err == nil && pid != os.Getpid() {
				cmd, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
				t.Errorf("process %d was left running in %s: %s", pid, dir, strings.ReplaceAll(string(cmd), "\x00", " "))
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
}

func TestUnitSignInAgainstTheRealNaut(t *testing.T) {
	naut := realNaut(t)
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}, {unit: other, on: a}]\n")
	e.naut = naut
	seedRepo(t, e.repo, map[string]string{
		"system.yaml":               "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}, {unit: other, on: a}]\n",
		"AGENTS.md":                 "# agents\n",
		"units/lift/nautilus.yaml":  signInUnit,
		"units/lift/m.st":           signInProgram,
		"units/other/nautilus.yaml": signInUnit,
		"units/other/m.st":          signInProgram,
	})
	state, err := filepath.EvalSymlinks(e.state)
	if err != nil {
		t.Fatal(err)
	}
	noneLeft(t, state) // before serve starts, so it runs after serve has ended
	up := func(args ...string) (srv *proc, jar http.CookieJar, lift, other string) {
		srv = e.serve(nil, args...)
		t.Cleanup(func() { endServe(t, srv) })
		jar, _ = cookiejar.New(nil)
		c := &client{t: t, origin: e.origin, hc: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
		if st, b := c.do("POST", "/_cuttle/login", "application/json", strings.NewReader(`{"token":"`+e.frontToken+`"}`)); st != 204 {
			t.Fatalf("login: %d %s", st, b)
		}
		waitFor(t, "the units", 60*time.Second, func() bool {
			_, b := c.do("GET", "/_cuttle/api/instance", "", nil)
			var st api.InstanceStatus
			json.Unmarshal(b, &st)
			lift, other = "", ""
			for _, u := range st.Units {
				if u.Healthy && u.Unit == "lift" {
					lift = u.URL
				} else if u.Healthy && u.Unit == "other" {
					other = u.URL
				}
			}
			return lift != "" && other != ""
		})
		return srv, jar, lift, other
	}

	srv, jar, lift, other := up()
	out, in := page{t, lift, client1(nil)}, page{t, lift, client1(jar)}
	foreign := map[string]string{"another unit": other, "the front": e.origin, "another site": "https://evil.example", "null": "null"}

	// Signed out: the screen works, the program doesn't move.
	out.button("on the unit's page", 61, lift, 204, map[string]string{"Sec-Fetch-Site": "same-origin"})
	out.button("from a script", 62, "", 204, nil)
	out.button("a browser's call with no Origin", 63, "", 403, map[string]string{"Sec-Fetch-Site": "same-site"})
	out.program("signed out", "PUT", "/api/program", lift, 401)
	out.program("signed out, a script", "PUT", "/api/program", "", 401)
	for _, path := range []string{"/%61pi/program", "//api/program", "/x/../api/program", "/api/program/", "/api/tags/../program"} {
		out.program("signed out, "+path, "PUT", path, lift, 401)
	}
	// Signed in: the unit's own page only.
	in.button("signed in", 64, lift, 204, nil)
	in.program("signed in", "PUT", "/api/program", lift, 200)
	in.program("signed in, no Origin", "PUT", "/api/program", "", 403)
	for what, o := range foreign {
		out.button(what+", signed out", 70, o, 403, nil)
		in.button(what+", signed in", 71, o, 403, nil)
		in.program(what+", signed in", "PUT", "/api/program", o, 403)
	}
	in.button("the control after the refusals", 65, lift, 204, nil)

	// naut's own refusal of an edit, one that names a tag nothing declares, comes
	// through whole, and nothing changes.
	before := in.source()
	resp, b := in.do("PUT", "/api/program", `{"source":"PROGRAM PSt\nVAR_EXTERNAL Gain : REAL; END_VAR\nActuator := Gain;\nEND_PROGRAM\n"}`, map[string]string{"Origin": lift})
	var refusal struct{ Error string }
	if err := json.Unmarshal([]byte(b), &refusal); err != nil || resp.StatusCode != 422 ||
		!strings.Contains(refusal.Error, "Gain is not a tag of this controller") || resp.ContentLength != int64(len(b)) {
		t.Errorf("an edit that names no tag: %d, length %d of %d: %s", resp.StatusCode, resp.ContentLength, len(b), b)
	}
	if in.source() != before {
		t.Errorf("an edit that names no tag: the program changed")
	}

	resp, b = out.do("PUT", "/api/program", `{}`, map[string]string{"Origin": lift})
	if resp.StatusCode != 401 || !strings.Contains(b, "Sign in to Cuttle") || !strings.Contains(b, e.origin+"/_cuttle/login?unit=lift") {
		t.Errorf("the refusal: %d %s", resp.StatusCode, b)
	}
	log := srv.out.String()
	for _, want := range []string{`person="admin" unit="lift" method="PUT" path="/api/program" outcome="200"`,
		`person="-" unit="lift" method="PUT" path="/%61pi/program" outcome="refused 401 unauthenticated"`,
		`person="admin" unit="lift" method="PUT" path="/api/program" outcome="refused 403 wrong_origin"`} {
		if !strings.Contains(log, want) {
			t.Errorf("no line in serve's log: %s", want)
		}
	}
	if strings.Contains(log, "Actuator :=") || strings.Contains(log, `path="/api/tags"`) {
		t.Error("serve's log holds a body, or an open button")
	}

	// The same plant with a sign-in for everything.
	endServe(t, srv)
	_, jar, lift, _ = up("--unit-sign-in", "all")
	out, in = page{t, lift, client1(nil)}, page{t, lift, client1(jar)}
	if resp, _ := out.do("GET", "/api/state", "", nil); resp.StatusCode != 401 {
		t.Errorf("all: a read signed out: %d", resp.StatusCode)
	}
	resp, _ = out.do("GET", "/?a=1", "", map[string]string{"Accept": "text/html"})
	if resp.StatusCode != 303 || resp.Header.Get("Location") != e.origin+"/_cuttle/login?unit=lift&path="+url.QueryEscape("/?a=1") {
		t.Errorf("all: a page signed out: %d %v", resp.StatusCode, resp.Header)
	}
	if resp, _ := out.do("POST", "/api/tags", `{"name":"Setpoint","value":1}`, map[string]string{"Origin": lift}); resp.StatusCode != 401 {
		t.Errorf("all: a button signed out: %d", resp.StatusCode)
	}
	in.button("all, signed in", 66, lift, 204, nil)
	in.program("all, signed in", "PUT", "/api/program", lift, 200)
}

// A real twin, in its sandbox: its buttons work from its own page only, and
// its program can't be changed by anybody.
func TestTwinPortAgainstTheRealNaut(t *testing.T) {
	naut := realNaut(t)
	needRunnerHost(t)
	S, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	os.Chmod(S, 0o700)
	set, err := newSandbox(ctx, S, naut)
	if err != nil {
		skipUnlessLocal(t, "this host can't run the sandbox: %v", err)
	}
	exp := filepath.Join(t.TempDir(), "export")
	for _, u := range []string{"lift", "other"} {
		os.MkdirAll(filepath.Join(exp, "units", u), 0o755)
		os.WriteFile(filepath.Join(exp, "units", u, "nautilus.yaml"), []byte(signInUnit), 0o644)
		os.WriteFile(filepath.Join(exp, "units", u, "m.st"), []byte(signInProgram), 0o644)
	}
	os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\n"), 0o644)
	lo := freePort(t)
	pool, err := serve.NewPool(lo, lo+10)
	if err != nil {
		t.Fatal(err)
	}
	m := &twin.Manager{Runner: set.Runner, Naut: set.Naut, StateDir: S, Pool: pool, FrontOrigin: "http://127.0.0.1:8080"}
	m.Guard = proxy.Guard{SignedIn: func(*http.Request) (string, bool) { return "admin", true }, Origins: func() authz.Origins {
		return authz.Origins{Front: m.FrontOrigin, Units: map[string]string{"http://127.0.0.1:1": "lift"}, Twins: m.Origins()}
	}}
	defer m.StopAll()
	links, err := m.Start(ctx, contract.TwinSpec{RequestID: "r-1", ExportDir: exp, Units: []string{"lift", "other"}})
	if err != nil || len(links) != 2 {
		t.Fatalf("twin: %v %v", links, err)
	}
	own, sibling := strings.TrimSuffix(links[0].URL, "/"), strings.TrimSuffix(links[1].URL, "/")
	p := page{t, own, client1(nil)}
	waitFor(t, "the twin", 60*time.Second, func() bool {
		resp, _ := p.do("GET", "/api/meta", "", nil)
		return resp.StatusCode == 200
	})
	p.button("on the twin's page", 61, own, 204, nil)
	for what, o := range map[string]string{"the request's other twin": sibling, "a live unit": "http://127.0.0.1:1", "the front": m.FrontOrigin, "another site": "https://evil.example", "null": "null"} {
		p.button(what, 70, o, 403, nil)
	}
	p.program("a twin, signed in, its own page", "PUT", "/api/program", own, 403)
	p.button("the control after the refusals", 62, own, 204, nil)
}
