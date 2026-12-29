package proxy

import (
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/session"
	"testing"
)

// anyUnit is the guard of a unit's listener, where reading is open.
var anyUnit = Guard{Kind: authz.Unit, ID: "u", Name: "u"}

func setup(t *testing.T, twin bool, h http.HandlerFunc) *httptest.Server {
	up := httptest.NewServer(h)
	t.Cleanup(up.Close)
	u, _ := url.Parse(up.URL)
	front := httptest.NewServer(New(Config{Guard: anyUnit, Target: u, FrontOrigin: "http://127.0.0.1:8080", Twin: twin}))
	t.Cleanup(front.Close)
	return front
}

func get(t *testing.T, url string, hdr map[string]string) (string, *http.Response) {
	req, _ := http.NewRequest("GET", url, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b), resp
}

func TestInjectsBeforeBody(t *testing.T) {
	s := setup(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, "<html><body><p>hi</p></BODY></html>")
	})
	body, resp := get(t, s.URL, nil)
	want := `<p>hi</p><script type="module" src="http://127.0.0.1:8080/_cuttle/overlay.js"></script></BODY>`
	if !strings.Contains(body, want) {
		t.Fatalf("body: %s", body)
	}
	if resp.ContentLength != int64(len(body)) {
		t.Fatalf("content-length %d != %d", resp.ContentLength, len(body))
	}
}

func TestTwinMode(t *testing.T) {
	s := setup(t, true, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<body></body>")
	})
	body, _ := get(t, s.URL, nil)
	if !strings.Contains(body, "overlay.js?mode=twin") {
		t.Fatal(body)
	}
}

func TestNonHTMLUntouched(t *testing.T) {
	s := setup(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"a":"</body>"}`)
	})
	body, _ := get(t, s.URL, nil)
	if body != `{"a":"</body>"}` {
		t.Fatal(body)
	}
}

func TestGzipHTMLIsInjected(t *testing.T) {
	s := setup(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		io.WriteString(zw, "<body>x</body>")
		zw.Close()
	})
	body, _ := get(t, s.URL, map[string]string{"Accept-Encoding": "identity"})
	if !strings.Contains(body, "overlay.js") {
		t.Fatal(body)
	}
}

func TestCookieStripped(t *testing.T) {
	var got string
	s := setup(t, false, func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Cookie")
	})
	get(t, s.URL, map[string]string{"Cookie": "a=1; " + session.CookieName + "=SECRET; b=2"})
	if got != "a=1; b=2" {
		t.Fatalf("upstream saw %q", got)
	}
	get(t, s.URL, map[string]string{"Cookie": session.CookieName + "=SECRET"})
	if got != "" {
		t.Fatalf("upstream saw %q", got)
	}
}

func TestDialsUnixSocket(t *testing.T) {
	sock := t.TempDir() + "/t.sock"
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	up := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "via-socket") })}
	go up.Serve(ln)
	defer up.Close()
	u, _ := url.Parse("http://twin.invalid")
	p := httptest.NewServer(New(Config{Guard: anyUnit, Target: u, FrontOrigin: "http://x", Socket: sock}))
	defer p.Close()
	body, _ := get(t, p.URL, nil)
	if body != "via-socket" {
		t.Fatal(body)
	}
}

func TestNoInjectionOnBodylessResponses(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"304": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(304)
		},
		"204": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(204)
		},
		"206": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Range", "bytes 0-5/100")
			w.WriteHeader(206)
			io.WriteString(w, "<body>")
		},
		"range": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Range", "bytes 0-5/100")
			io.WriteString(w, "<body></body>")
		},
	} {
		s := setup(t, false, h)
		body, resp := get(t, s.URL, nil)
		if strings.Contains(body, "overlay.js") {
			t.Errorf("%s: injected: %q", name, body)
		}
		if resp.Header.Get("Content-Length") != "" && resp.Header.Get("Content-Length") != strconv.Itoa(len(body)) && name != "304" {
			t.Errorf("%s: wrong content-length", name)
		}
	}
	s := setup(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<body></body>")
	})
	resp, err := http.Head(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.ContentLength != 13 {
		t.Fatalf("HEAD content-length %d, want the upstream's 13", resp.ContentLength)
	}
}

func TestNonASCIIBeforeBody(t *testing.T) {
	// "İ" lowercases to a different byte length; the tag must still land
	// right before </body>.
	s := setup(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<body>İİİ</body >")
	})
	body, _ := get(t, s.URL, nil)
	if !strings.HasPrefix(body, "<body>İİİ<script") || !strings.HasSuffix(body, "</body >") {
		t.Fatal(body)
	}
}

func TestInjectionIdempotent(t *testing.T) {
	s := setup(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<body><script src="/_cuttle/overlay.js"></script></body>`)
	})
	body, _ := get(t, s.URL, nil)
	if strings.Count(body, "overlay.js") != 1 {
		t.Fatal(body)
	}
}

func TestOversizedHTMLPassesThrough(t *testing.T) {
	big := strings.Repeat("a", MaxInject+10)
	s := setup(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<body>"+big+"</body>")
	})
	body, _ := get(t, s.URL, nil)
	if body != "<body>"+big+"</body>" {
		t.Fatalf("body changed: len %d", len(body))
	}
}

func TestCredentialsStripped(t *testing.T) {
	var auth, x, other string
	s := setup(t, false, func(w http.ResponseWriter, r *http.Request) {
		auth, x, other = r.Header.Get("Authorization"), r.Header.Get("X-Cuttle-Token"), r.Header.Get("X-Other")
	})
	get(t, s.URL, map[string]string{"Authorization": "Bearer k", "x-cuttle-token": "t", "X-Other": "keep"})
	if auth != "" || x != "" || other != "keep" {
		t.Fatalf("auth=%q x=%q other=%q", auth, x, other)
	}
}

func TestUnknownEncodingNotInjected(t *testing.T) {
	s := setup(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Encoding", "br")
		io.WriteString(w, "<body></body>")
	})
	body, _ := get(t, s.URL, nil)
	if strings.Contains(body, "overlay.js") {
		t.Fatal(body)
	}
}

func TestSSEIsNotBuffered(t *testing.T) {
	release := make(chan struct{})
	s := setup(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: one\n\n")
		w.(http.Flusher).Flush()
		<-release
	})
	defer close(release)
	resp, err := http.Get(s.URL + "/api/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, 64)
		n, _ := resp.Body.Read(buf)
		got <- string(buf[:n])
	}()
	select {
	case s := <-got:
		if !strings.Contains(s, "data: one") {
			t.Fatal(s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first event not delivered while the stream is open")
	}
}

func TestSocketPathReplacedBySymlinkIsRefused(t *testing.T) {
	d := t.TempDir()
	real := d + "/real.sock"
	ln, err := net.Listen("unix", real)
	if err != nil {
		t.Fatal(err)
	}
	up := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "secret") })}
	go up.Serve(ln)
	defer up.Close()
	link := d + "/link.sock"
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("http://twin.invalid")
	p := httptest.NewServer(New(Config{Guard: anyUnit, Target: u, FrontOrigin: "http://x", Socket: link}))
	defer p.Close()
	body, resp := get(t, p.URL, nil)
	if resp.StatusCode != 502 || strings.Contains(body, "secret") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestResolveFollowsTheUnitAcrossRestarts(t *testing.T) {
	mk := func(body string) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
		t.Cleanup(s.Close)
		return s
	}
	a, b := mk("A"), mk("B")
	var cur atomic.Pointer[url.URL]
	p := httptest.NewServer(New(Config{Guard: anyUnit, FrontOrigin: "http://x", Resolve: func() *url.URL { return cur.Load() }}))
	defer p.Close()
	if body, resp := get(t, p.URL, nil); resp.StatusCode != 503 {
		t.Fatalf("not running: %d %s", resp.StatusCode, body)
	}
	ua, _ := url.Parse(a.URL)
	cur.Store(ua)
	if body, _ := get(t, p.URL, nil); body != "A" {
		t.Fatal(body)
	}
	ub, _ := url.Parse(b.URL)
	cur.Store(ub)
	if body, _ := get(t, p.URL, nil); body != "B" {
		t.Fatal(body)
	}
	a.Close()
	cur.Store(ua)
	if _, resp := get(t, p.URL, nil); resp.StatusCode != 502 {
		t.Fatalf("dead unit: %d", resp.StatusCode)
	}
}

// The runner and service APIs and the MCP server are the front's only: unit
// and twin listeners answer 404 and never pass a call to one on to the unit.
// A path that only starts alike is the
// unit's own.
func TestRunnerRoutesNotProxied(t *testing.T) {
	for _, twin := range []bool{false, true} {
		reached := false
		p := setup(t, twin, func(w http.ResponseWriter, r *http.Request) { reached = true })
		for _, path := range []string{"/_cuttle/runner/v1/take", "/_cuttle/runner", "/x/../_cuttle/runner/v1/leases/l-a/heartbeat", "//_cuttle/runner/v1/take",
			"/_cuttle/service/v1/instance", "/_cuttle/service", "/x/../_cuttle/service/v1/requests", "//_cuttle/service/v1/requests/r-20261214-0001",
			// an encoded slash is not cleaned by a browser or the mux
			"/_cuttle%2frunner/v1/take", "/x%2f..%2f_cuttle/runner/v1/take", "/_cuttle/%2e/runner/v1/take", "/_cuttle/runner%2fv1/take",
			"/_cuttle/mcp", "/_cuttle/mcp/", "/_cuttle/mcp/x", "/x/../_cuttle/mcp", "//_cuttle/mcp", "/_cuttle%2fmcp", "/_cuttle/%2e/mcp", "/_cuttle/./mcp",
			"/%2e%2e/_cuttle/service/v1/instance", "/_cuttle%2fservice%2fv1%2finstance", "/_cuttle/./service/v1/requests", "/_cuttle/service/./v1/instance",
			"/_cuttle/instance", "/_cuttle/instance/v1/report", "//_cuttle/instance/v1/report", "/x/../_cuttle/instance/v1/report", "/_cuttle%2finstance/v1/report", "/_cuttle/%2e/instance/v1/report"} {
			_, resp := get(t, p.URL+path, map[string]string{"Authorization": "Bearer cuttle_rt_secret"})
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("twin=%v %s: %d", twin, path, resp.StatusCode)
			}
		}
		if reached {
			t.Errorf("twin=%v: a runner, instance, service or MCP path reached the unit", twin)
		}
		if get(t, p.URL+"/_cuttle/mcpx", nil); !reached {
			t.Errorf("twin=%v: the unit's own path didn't reach it", twin)
		}
	}
}
