package main

// The runners' own listener: when the front is not on loopback, serve opens a second listener on
// loopback with the runner API and nothing else, and a real runner works a round through it.

import (
	"context"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

func TestRunnerListenAddr(t *testing.T) {
	for _, c := range []struct{ addr, flag, want, err string }{
		{"127.0.0.1:8080", "", "", ""},
		{"[::1]:8080", "", "", ""},
		{"127.0.0.1:8080", "127.0.0.1:9", "", "not loopback"},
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
	// DNS rebinding and browsers
	for _, h := range []string{"evil.example:" + port, "localhost:" + port, ra + ".evil.example", "127.0.0.1", ip + ":" + port} {
		if st := get(http.MethodPost, take, h, nil); st != http.StatusMisdirectedRequest {
			t.Errorf("Host %q: %d, want 421", h, st)
		}
	}
	if st := get(http.MethodPost, take, "", map[string]string{"Origin": "http://" + ra}); st != http.StatusForbidden {
		t.Errorf("with an Origin: %d, want 403", st)
	}
	// the front itself is on the other address, as always
	if st, _ := c.do(http.MethodGet, "/_cuttle/api/instance", "", nil); st != http.StatusOK {
		t.Errorf("the front: %d", st)
	}
}

// A taken runners' port is a plain error that names --runner-addr; --runner-addr with a loopback front is refused.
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
		lo := freePort(t)
		out, _ := runServeOnce(t, e, "--addr", ip+":"+itoa(freePort(t)), "--runner-addr", taken, "--port-lo", itoa(lo), "--port-hi", itoa(lo+5))
		if !strings.Contains(out, "--runner-addr") || !strings.Contains(out, taken) {
			t.Errorf("a taken port: %q", out)
		}
	}
	out, code := runServeOnce(t, e, "--addr", "127.0.0.1:"+itoa(freePort(t)), "--runner-addr", "127.0.0.1:"+itoa(freePort(t)))
	if code == 0 || !strings.Contains(out, "--runner-addr") {
		t.Errorf("loopback front with --runner-addr: %d %q", code, out)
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
