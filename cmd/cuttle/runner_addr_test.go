package main

// The runners' own listener: when the front is not on loopback, or --runner-addr asks for it, serve
// opens a second listener on loopback with the runner API and nothing else, and a real runner works a
// round through it.

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/serve"
)

func TestRunnerListenAddr(t *testing.T) {
	for _, c := range []struct{ addr, flag, want, err string }{
		{"127.0.0.1:8080", "", "", ""},
		{"[::1]:8080", "", "", ""},
		{"127.0.0.1:8080", "127.0.0.1:8081", "127.0.0.1:8081", ""},
		{"127.0.0.1:8080", "[::1]:8080", "[::1]:8080", ""},
		{"127.0.0.1:8080", "127.0.0.1:8080", "", "the front's own"},
		{"127.0.0.1:8080", "127.0.0.1:08080", "", "the front's own"},
		{"127.0.0.1:8080", "10.0.0.5:8081", "", "loopback IP"},
		{"127.0.0.1:8080", "0.0.0.0:8081", "", "loopback IP"},
		{"100.64.1.2:8080", "", "127.0.0.1:8080", ""},
		{"100.64.1.2:8080", "127.0.0.1:9090", "127.0.0.1:9090", ""},
		{"100.64.1.2:8080", "[::1]:9090", "[::1]:9090", ""},
		{"100.64.1.2:8080", "127.0.0.1:08081", "127.0.0.1:8081", ""},
		{"100.64.1.2:08080", "", "127.0.0.1:8080", ""},
		{"100.64.1.2:8080", "[0:0:0:0:0:0:0:1]:9090", "[::1]:9090", ""},
		{"100.64.1.2:8080", "100.64.1.2:9090", "", "loopback IP"},
		{"100.64.1.2:8080", "0.0.0.0:9090", "", "loopback IP"},
		{"100.64.1.2:8080", "localhost:9090", "", "loopback IP"},
		{"100.64.1.2:8080", "127.0.0.1", "", "--runner-addr"},
		{"100.64.1.2:8080", "127.0.0.1:0", "", "port"},
	} {
		got, err := runnerListenAddr(c.addr, c.flag)
		if (err != nil) != (c.err != "") || (err != nil && !strings.Contains(err.Error(), c.err)) || got != c.want {
			t.Errorf("%q %q: %q, %v; want %q, %q", c.addr, c.flag, got, err, c.want, c.err)
		}
	}
}

// nonLoopback is an address of this machine that is not loopback, or "" (then the test skips).
func nonLoopback() string {
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if ip, ok := a.(*net.IPNet); ok && ip.IP.To4() != nil && !ip.IP.IsLoopback() && !ip.IP.IsLinkLocalUnicast() {
			return ip.IP.String()
		}
	}
	return ""
}

func TestCheckRunnerOrigin(t *testing.T) {
	const ra = "127.0.0.1:8081"
	for _, c := range []struct{ in, addr, want, err string }{
		{"", "", "", ""},
		{"", ra, "", ""},
		{"https://cuttle.example:8443", ra, "https://cuttle.example:8443", ""},
		{"https://cuttle.example/", ra, "https://cuttle.example", ""},
		{"https://10.0.0.5:8443", ra, "https://10.0.0.5:8443", ""},
		{"https://[fd7a:115c:a1e0::1]:8443", ra, "https://[fd7a:115c:a1e0::1]:8443", ""},
		{"https://cuttle.example:8443", "", "", "needs --runner-addr"},
		{"http://cuttle.example:8443", ra, "", "must be https"},
		{"cuttle.example:8443", ra, "", "must be https"},
		{"https://", ra, "", "must be https"},
		{"https://:8443", ra, "", "must be https"},
		{"https://cuttle.example:", ra, "", "must be https"},
		{"https://cuttle.example:0", ra, "", "must be https"},
		{"https://cuttle.example:65536", ra, "", "must be https"},
		{"https://cuttle.example:0443", ra, "", "must be https"},
		{"https://me@cuttle.example", ra, "", "must be https"},
		{"https://cuttle.example/x", ra, "", "must be https"},
		{"https://cuttle.example?", ra, "", "must be https"},
		{"https://cuttle.example?x=1", ra, "", "must be https"},
		{"https://cuttle.example#x", ra, "", "must be https"},
		{"https://*.example", ra, "", "must be https"},
		{"https://0.0.0.0:8443", ra, "", "must be https"},
	} {
		got, err := checkRunnerOrigin(c.in, c.addr)
		if (err != nil) != (c.err != "") || err != nil && !strings.Contains(err.Error(), c.err) || got != c.want {
			t.Errorf("%q with %q: %q, %v; want %q, %q", c.in, c.addr, got, err, c.want, c.err)
		}
	}
}

// Every setup is told where its runners connect, and by which flag. CI's walk of the README takes the
// word WARNING in the log for a fault.
func TestRunnersLine(t *testing.T) {
	for _, c := range []struct {
		addr, origin string
		want         []string
	}{
		{"", "", []string{"--server http://127.0.0.1:8080,", "--runner-addr", "--runner-origin"}},
		{"127.0.0.1:8081", "", []string{"--server http://127.0.0.1:8081 (--runner-addr)", "not the front's", "--runner-origin"}},
		{"127.0.0.1:8081", "https://c.example", []string{"--server https://c.example (--runner-origin)", "http://127.0.0.1:8081 (--runner-addr)", "not the front's"}},
	} {
		got := runnersLine("127.0.0.1:8080", c.addr, c.origin)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%q lacks %q", got, w)
			}
		}
		if strings.Contains(got, "\n") || strings.Contains(got, "WARNING") {
			t.Errorf("%q", got)
		}
	}
}

// With --runner-addr beside a front on loopback, the runner API moves there: a real runner works a
// round through it, the proxy's name is let in, and the front tells a runner where to go.
func TestServeRunnerAddrOnLoopback(t *testing.T) {
	e := newE2E(t)
	ra := "127.0.0.1:" + itoa(freePort(t))
	srv := e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", e.script("agent", agentEdits),
		"--runner-addr", ra, "--runner-origin", "https://cuttle.example:8443")
	c, id := e.fileRequest()
	acceptedBy(t, c, id, "dev-runner")
	take := func(base, host string) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, base+runnerapi.TakePath(), nil)
		req.Host = host
		res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	for _, h := range []string{"", "cuttle.example:8443"} {
		if st, _ := take("http://"+ra, h); st != http.StatusUnauthorized {
			t.Errorf("the runners' address, Host %q: %d, want 401", h, st)
		}
	}
	if st, _ := take("http://"+ra, "evil.example:8443"); st != http.StatusMisdirectedRequest {
		t.Errorf("another name: %d, want 421", st)
	}
	if st, b := take(e.origin, ""); st != http.StatusNotFound || !strings.Contains(b, "--runner-addr") {
		t.Errorf("the front: %d %s, want 404 and the flag", st, b)
	}
	if out := srv.out.String(); !strings.Contains(out, "runners: --server https://cuttle.example:8443") {
		t.Errorf("serve's log doesn't say where runners connect")
	}
}

// Without it, a loopback front serves its own machine's runners as always, and no name a proxy passes on.
func TestServeRunnerOnTheFront(t *testing.T) {
	e := newE2E(t)
	srv := e.serve(nil)
	port := e.origin[strings.LastIndex(e.origin, ":")+1:]
	for h, want := range map[string]int{"": 401, "localhost:" + port: 401, "127.0.0.1:9": 401, "cuttle.example.ts.net": 421} {
		req, _ := http.NewRequest(http.MethodPost, e.origin+runnerapi.TakePath(), nil)
		req.Host = h
		res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("Host %q: %d, want %d", h, res.StatusCode, want)
		}
	}
	if out := srv.out.String(); !strings.Contains(out, "runners: --server "+e.origin+",") || strings.Contains(out, "own address") {
		t.Errorf("serve's log doesn't say where runners connect")
	}
}

func TestServeRunnerListener(t *testing.T) {
	ip := nonLoopback()
	if ip == "" {
		t.Skip("no address but loopback on this machine")
	}
	e := newE2E(t)
	e.host = ip
	script := e.script("agent", agentEdits)
	e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", script)
	port := e.origin[strings.LastIndex(e.origin, ":")+1:]
	ra := "127.0.0.1:" + port
	// a real runner (the in-process dev runner) takes a round through it
	c, id := e.fileRequest()
	acceptedBy(t, c, id, "dev-runner")

	get := func(method, path, host string, hdr map[string]string) int {
		req, _ := http.NewRequest(method, "http://"+ra+path, nil)
		if host != "" {
			req.Host = host
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		res, err := (&http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	// everything but the runner API is 404: no front, login, API, stream, files, MCP, service API, units
	for _, p := range []string{"/", "/_cuttle/", "/_cuttle/login", "/_cuttle/logout", "/_cuttle/api/requests", "/_cuttle/api/instance",
		"/_cuttle/api/stream", "/_cuttle/files/a/b/c", "/_cuttle/mcp", "/_cuttle/mcp/", "/_cuttle/service/v1/requests", "/_cuttle/runner/x", "/api/state", "/index.html"} {
		for _, m := range []string{http.MethodGet, http.MethodPost} {
			if st := get(m, p, "", nil); st != http.StatusNotFound {
				t.Errorf("%s %s on the runners' listener: %d, want 404", m, p, st)
			}
		}
	}
	// a session cookie and the front token open nothing there
	if st := get(http.MethodGet, "/_cuttle/api/requests", "", map[string]string{"Cookie": "cuttle_session=x", "Authorization": "Bearer " + e.frontToken}); st != http.StatusNotFound {
		t.Errorf("with a cookie and a token: %d", st)
	}
	// the runner API is there, and wants its token
	take := runnerapi.Prefix + "take"
	if st := get(http.MethodPost, take, "", nil); st != http.StatusUnauthorized {
		t.Errorf("take without a token: %d, want 401", st)
	}
	// a runner on this machine may say localhost, with the listener's port
	if st := get(http.MethodPost, take, "localhost:"+port, nil); st != http.StatusUnauthorized {
		t.Errorf("take as localhost without a token: %d, want 401", st)
	}
	// DNS rebinding and browsers
	for _, h := range []string{"evil.example:" + port, "localhost", "localhost:1", ra + ".evil.example", "127.0.0.1", ip + ":" + port} {
		if st := get(http.MethodPost, take, h, nil); st != http.StatusMisdirectedRequest {
			t.Errorf("Host %q: %d, want 421", h, st)
		}
	}
	if st := get(http.MethodPost, take, "", map[string]string{"Origin": "http://" + ra}); st != http.StatusForbidden {
		t.Errorf("with an Origin: %d, want 403", st)
	}
	// the runner API is not on the front's address, by any name
	for _, h := range []string{"", "127.0.0.1:" + port} {
		req, _ := http.NewRequest(http.MethodPost, e.origin+take, nil)
		req.Host = h
		res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("the runner API on the front, Host %q: %d, want 404", h, res.StatusCode)
		}
	}
	// the front itself is on the other address, as always
	if st, _ := c.do(http.MethodGet, "/_cuttle/api/instance", "", nil); st != http.StatusOK {
		t.Errorf("the front: %d", st)
	}
}

// A taken runners' port is a plain error that names --runner-addr; the front's own address is refused, and --runner-origin without a runners' listener.
func TestServeRunnerAddrTaken(t *testing.T) {
	e := newE2E(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	taken := l.Addr().String()
	if ip := nonLoopback(); ip != "" {
		e.host = ip
		lo := unitPorts()
		out, _ := runServeOnce(t, e, "--addr", ip+":"+itoa(freePort(t)), "--runner-addr", taken, "--port-lo", itoa(lo), "--port-hi", itoa(lo+5))
		if !strings.Contains(out, "--runner-addr") || !strings.Contains(out, taken) {
			t.Errorf("a taken port: %q", out)
		}
	}
	addr := "127.0.0.1:" + itoa(freePort(t))
	if out, code := runServeOnce(t, e, "--addr", addr, "--runner-addr", addr); code != 2 || !strings.Contains(out, "the front's own address") {
		t.Errorf("--runner-addr on the front's address: %d %q", code, out)
	}
	if out, code := runServeOnce(t, e, "--addr", addr, "--runner-origin", "https://cuttle.example"); code != 2 || !strings.Contains(out, "needs --runner-addr") {
		t.Errorf("--runner-origin alone: %d %q", code, out)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// runServeOnce runs cuttle serve with args until it exits (it must, with an error) and returns its output and code.
func runServeOnce(t *testing.T, e *e2e, args ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.cuttle, append([]string{"serve", "--repo", e.repo, "--state", e.state, "--naut", e.naut}, args...)...)
	cmd.Env = append(cmd.Environ(), "CUTTLE_INSTANCE=a", "CUTTLE_TOKEN="+e.frontToken)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatalf("serve did not exit: %s", out)
	}
	return string(out), code
}

// The port is kept whatever host names it; no address keeps nothing.
func TestKeepPortTakesAnyHost(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:20001", "100.64.1.2:20001", "[::1]:20001", "0.0.0.0:20001", ""} {
		pool, err := serve.NewPool(20001, 20001)
		if err != nil {
			t.Fatal(err)
		}
		keepPort(pool, addr, "--addr")
		_, err = pool.Acquire("x")
		if kept := err != nil && strings.Contains(err.Error(), "kept free"); kept != (addr != "") {
			t.Errorf("%q: %v", addr, err)
		}
	}
}

// The front's and the runners' ports inside the units' range: the units start
// first and don't take them, so serve comes up. With a range of just these two,
// no unit gets a port, and the line says why.
func TestServeKeepsItsOwnPortsFromTheUnits(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
	var lo int
	for lo == 0 {
		n := unitPorts()
		a, aerr := net.Listen("tcp", "127.0.0.1:"+itoa(n))
		b, berr := net.Listen("tcp", "127.0.0.1:"+itoa(n+1))
		if aerr == nil && berr == nil {
			lo = n
		}
		for _, l := range []net.Listener{a, b} {
			if l != nil {
				l.Close()
			}
		}
	}
	srv := start(t, "serve", []string{"CUTTLE_INSTANCE=a", "CUTTLE_TOKEN=" + e.frontToken}, e.cuttle, "serve",
		"--repo", e.repo, "--state", e.state, "--naut", e.naut, "--addr", "127.0.0.1:"+itoa(lo),
		"--runner-addr", "127.0.0.1:"+itoa(lo+1), "--port-lo", itoa(lo), "--port-hi", itoa(lo+1))
	waitFor(t, "serve to say where runners go", 90*time.Second, func() bool {
		select {
		case <-srv.done:
			t.Fatalf("serve exited: %v\n%s", srv.cmd.ProcessState, srv.out)
		default:
		}
		return strings.Contains(srv.out.String(), "cuttle serve: runners: ")
	})
	want := fmt.Sprintf("kept free are %d for --addr, %d for --runner-addr", lo, lo+1)
	if out := srv.out.String(); !strings.Contains(out, want) {
		t.Errorf("no %q in:\n%s", want, out)
	}
}
