package front

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

func TestRunnerOnly(t *testing.T) {
	hit := ""
	runner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = r.URL.Path; w.WriteHeader(http.StatusNoContent) })
	h := RunnerOnly(runner, nil, "127.0.0.1:8080", "")
	do := func(path, host string, hdr map[string]string) int {
		hit = ""
		r := httptest.NewRequest(http.MethodPost, "http://"+host+path, nil)
		r.Host = host
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if st := do("/_cuttle/runner/v1/take", "127.0.0.1:8080", nil); st != 204 || hit != "/_cuttle/runner/v1/take" {
		t.Errorf("the runner API: %d %q", st, hit)
	}
	for _, p := range []string{"/", "/_cuttle/", "/_cuttle/login", "/_cuttle/api/requests", "/_cuttle/mcp", "/_cuttle/service/v1/x", "/_cuttle/runner/", "/_cuttle/runner/v2/take"} {
		if st := do(p, "127.0.0.1:8080", nil); st != 404 || hit != "" {
			t.Errorf("%s: %d, reached %q", p, st, hit)
		}
	}
	for _, host := range []string{"evil.example:8080", "127.0.0.1", "localhost", "localhost:8081", "localhost.evil.example:8080", "127.0.0.2:8080", "127.0.0.1:8081", "", ":443"} {
		if st := do("/_cuttle/runner/v1/take", host, nil); st != 421 || hit != "" {
			t.Errorf("Host %s: %d", host, st)
		}
	}
	// A runner on this machine may say localhost, and the listener's proxy says that it is one.
	for _, host := range []string{"localhost:8080", "LocalHost:8080"} {
		if st := do("/_cuttle/runner/v1/take", host, map[string]string{"X-Forwarded-For": "10.0.0.7"}); st != 204 || hit == "" {
			t.Errorf("Host %s: %d", host, st)
		}
	}
	if st := do("/_cuttle/runner/v1/take", "127.0.0.1:8080", map[string]string{"Origin": "http://127.0.0.1:8080"}); st != 403 || hit != "" {
		t.Errorf("Origin: %d", st)
	}
}

// call sends a take for host to h and says whether it reached the runner API.
func hostCall(t *testing.T, wrap func(http.Handler) http.Handler, host string, hdr map[string]string) (status int, reached bool, message string) {
	t.Helper()
	h := wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true; w.WriteHeader(http.StatusNoContent) }))
	r := httptest.NewRequest(http.MethodPost, "/_cuttle/runner/v1/take", nil)
	r.Host = host
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var e runnerapi.ErrorBody
	json.Unmarshal(w.Body.Bytes(), &e)
	return w.Code, reached, e.Error.Message
}

// The runners' listener behind a proxy: the one origin it was told, in any
// spelling of it, and its own address.
func TestRunnerOnlyOrigin(t *testing.T) {
	for _, c := range []struct {
		origin, host string
		ok           bool
	}{
		{"https://cuttle.example:8443", "cuttle.example:8443", true},
		{"https://cuttle.example:8443", "Cuttle.Example:8443", true},
		{"https://cuttle.example:8443", "127.0.0.1:8080", true},
		{"https://cuttle.example:8443", "cuttle.example", false},
		{"https://cuttle.example:8443", "cuttle.example:443", false},
		{"https://cuttle.example:8443", "cuttle.example:8443.evil.example", false},
		{"https://cuttle.example:8443", "evil.example:8443", false},
		{"https://cuttle.example:8443", "localhost:8080", true},
		{"https://cuttle.example:8443", "localhost:8443", false},
		{"https://cuttle.example:8443", "", false},
		{"https://cuttle.example", "cuttle.example", true},
		{"https://cuttle.example", "cuttle.example:443", true},
		{"https://cuttle.example", "cuttle.example:80", false},
		{"https://cuttle.example", "", false},
		{"https://10.0.0.5:8443", "10.0.0.5:8443", true},
		{"https://10.0.0.5:8443", "10.0.0.6:8443", false},
		{"https://[fd7a:115c:a1e0::1]:8443", "[fd7a:115c:a1e0:0::1]:8443", true},
		{"https://[fd7a:115c:a1e0::1]", "[fd7a:115c:a1e0::1]", true},
		{"http://cuttle.example:8443", "cuttle.example:8443", false},
	} {
		st, reached, why := hostCall(t, func(h http.Handler) http.Handler { return RunnerOnly(h, nil, "127.0.0.1:8080", c.origin) }, c.host, nil)
		if reached != c.ok || c.ok != (st == 204) || !c.ok && (st != 421 || !strings.Contains(why, "--runner-origin")) {
			t.Errorf("%s, Host %q: %d, reached %v, %q", c.origin, c.host, st, reached, why)
		}
	}
	st, reached, _ := hostCall(t, func(h http.Handler) http.Handler {
		return RunnerOnly(h, nil, "127.0.0.1:8080", "https://cuttle.example")
	},
		"cuttle.example", map[string]string{"Origin": "https://cuttle.example"})
	if st != 403 || reached {
		t.Errorf("a browser on the origin: %d, reached %v", st, reached)
	}
}

// The runner API on a loopback front: any loopback name and port (a runner
// here, a forwarded port), and no name a proxy passes on.
func TestRunnerLocal(t *testing.T) {
	for host, ok := range map[string]bool{"127.0.0.1:8080": true, "127.0.0.1:9000": true, "127.0.0.1": true, "127.1.2.3:8080": true,
		"[::1]:8080": true, "[::1]": true, "localhost:8080": true, "LocalHost": true,
		"cuttle.example": false, "cuttle.example.ts.net:443": false, "10.0.0.5:8080": false, "100.64.1.2:8080": false,
		"localhost.evil.example:8080": false, "127.0.0.1.evil.example": false, "0.0.0.0:8080": false, "": false, ":8080": false} {
		st, reached, why := hostCall(t, RunnerLocal, host, nil)
		if reached != ok || ok != (st == 204) || !ok && (st != 421 || !strings.Contains(why, "--runner-addr") || !strings.Contains(why, "--runner-origin")) {
			t.Errorf("Host %q: %d, reached %v, %q", host, st, reached, why)
		}
	}
	// A loopback name a proxy passed on is not from this machine.
	for _, k := range []string{"X-Forwarded-For", "X-Forwarded-Host", "Forwarded", "Via"} {
		for _, v := range []string{"10.0.0.7", ""} {
			st, reached, why := hostCall(t, RunnerLocal, "localhost:8080", map[string]string{k: v})
			if reached || st != 421 || !strings.Contains(why, "--runner-addr") {
				t.Errorf("%s %q: %d, reached %v, %q", k, v, st, reached, why)
			}
		}
	}
	st, _, why := hostCall(t, func(http.Handler) http.Handler { return RunnerElsewhere() }, "127.0.0.1:8080", nil)
	if st != 404 || !strings.Contains(why, "--runner-addr") {
		t.Errorf("the closed front: %d %q", st, why)
	}
}

// Calls without a good token are told at most once a minute, with how many,
// and never the token or the caller's own text.
func TestRefusedTokensTold(t *testing.T) {
	var lines []string
	now := time.Now()
	h := &Runner{Server: &fakeRunnerSrv{}, Logf: func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) },
		Lookup:   func(string) (runnerapi.Caller, error) { return runnerapi.Caller{}, fmt.Errorf("unknown") },
		nowTests: func() time.Time { return now }}
	hh := h.Handler()
	call := func(auth string, fwd ...string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, runnerapi.TakePath(), strings.NewReader(takeBody()))
		r.Header.Set("Authorization", auth)
		r.Header["X-Forwarded-For"] = fwd
		w := httptest.NewRecorder()
		if hh.ServeHTTP(w, r); w.Code != 401 {
			t.Fatalf("%d", w.Code)
		}
	}
	call("Bearer "+testBearer, "evil text\nline two")
	if len(lines) != 1 || !strings.Contains(lines[0], ": 1 calls") || strings.Contains(lines[0], "evil") || strings.Contains(lines[0], "proxy says") {
		t.Fatalf("first: %q", lines)
	}
	for i := 0; i < 5; i++ {
		call("Bearer nope", "")
	}
	now = now.Add(59 * time.Second)
	call("", "")
	if len(lines) != 1 {
		t.Fatalf("inside the minute: %q", lines)
	}
	now = now.Add(time.Second)
	call("Bearer "+testBearer, "203.0.113.9, 10.0.0.7")
	if len(lines) != 2 || !strings.Contains(lines[1], ": 7 calls") || !strings.Contains(lines[1], "10.0.0.7") || strings.Contains(lines[1], "203.0.113.9") {
		t.Fatalf("after it: %q", lines)
	}
	// A proxy that adds a line of its own leaves the caller's in front.
	now = now.Add(time.Minute)
	call("Bearer "+testBearer, "203.0.113.9", "10.0.0.8")
	if len(lines) != 3 || !strings.Contains(lines[2], "10.0.0.8") || strings.Contains(lines[2], "203.0.113.9") {
		t.Fatalf("two lines: %q", lines)
	}
	if all := strings.Join(lines, ""); strings.Contains(all, "cuttle_rt_") || strings.Contains(all, "nope") {
		t.Errorf("a token in the log: %q", all)
	}
}
