package proxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/session"
)

// workerScript answers page loads and files as naut's own worker does.
// It is strict, and /strict says whether it still is.
const workerScript = workerStart + workerRest

const workerStart = "/* a unit's own worker */\n'use strict';"

const workerRest = `
const strict = (function () { return this === undefined; })();
self.addEventListener('install', (e) => e.waitUntil(self.skipWaiting()));
self.addEventListener('activate', (e) => e.waitUntil(self.clients.claim()));
self.addEventListener('fetch', (e) => {
	const req = e.request;
	if (req.method !== 'GET') return;
	if (req.mode === 'navigate') {
		e.respondWith(fetch(req).catch(() => new Response('offline')));
		return;
	}
	if (new URL(req.url).pathname === '/strict') {
		e.respondWith(new Response(String(strict)));
		return;
	}
	e.respondWith(fetch(req));
});
`

// workerNaut is a naut that serves a page with a worker, and the headers of
// the last call for the script that reached it.
func workerNaut(t *testing.T, encoding string) (*url.URL, *atomic.Pointer[http.Header]) {
	last := &atomic.Pointer[http.Header]{}
	naut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sw.js":
			h := r.Header.Clone()
			last.Store(&h)
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Header().Set("Etag", `"v1"`)
			w.Header().Set("Last-Modified", "Fri, 18 Dec 2026 00:00:00 GMT")
			if encoding != "" {
				w.Header().Set("Content-Encoding", encoding)
			}
			if r.Header.Get("If-None-Match") == `"v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(workerScript)))
			if r.Method != http.MethodHead {
				io.WriteString(w, workerScript)
			}
		case "/file.txt":
			io.WriteString(w, "a file")
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><title>unit</title><body><h1>plant</h1><script>navigator.serviceWorker.register('/sw.js')</script></body>`)
		}
	}))
	t.Cleanup(naut.Close)
	u, _ := url.Parse(naut.URL)
	return u, last
}

// workerPort is a unit's port in front of naut, where the cookie good is a
// session. all is asked on every call. twin is a twin's origin. Each note gets every call and the
// port's answer to it.
func workerPort(t *testing.T, all func() bool, naut *url.URL, front, twin string, note ...func(uri string, status int)) *httptest.Server {
	var ports atomic.Pointer[map[bool]http.Handler]
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w}
		(*ports.Load())[all()].ServeHTTP(sw, r)
		for _, n := range note {
			n(r.RequestURI, sw.status)
		}
	}))
	t.Cleanup(s.Close)
	m := map[bool]http.Handler{}
	for _, on := range []bool{false, true} {
		m[on] = New(Config{FrontOrigin: front, Resolve: func() *url.URL { return naut }, Guard: Guard{Kind: authz.Unit, ID: "lift", Name: "lift", Own: s.URL, All: on,
			Origins: func() authz.Origins {
				return authz.Origins{Front: front, Units: map[string]string{s.URL: "lift"}, Twins: map[string]string{twin: "r-1"}}
			},
			SignedIn: func(r *http.Request) (string, bool) {
				c, err := r.Cookie(session.CookieName)
				return "admin", err == nil && c.Value == "good"
			}}})
	}
	ports.Store(&m)
	return s
}

func yes() bool { return true }
func no() bool  { return false }

func TestWorkerLeavesPageLoadsToTheBrowser(t *testing.T) {
	load := map[string]string{"Cookie": good, "Service-Worker": "script", "Sec-Fetch-Dest": "serviceworker", "Sec-Fetch-Site": "same-origin",
		"If-None-Match": `"v1"`, "If-Modified-Since": "Fri, 18 Dec 2026 00:00:00 GMT", "If-Range": `"v1"`, "Range": "bytes=0-9"}
	naut, last := workerNaut(t, "")
	s := workerPort(t, yes, naut, frontOrigin, twinOrigin)
	body, resp := get(t, s.URL+"/sw.js", load)
	if resp.StatusCode != 200 || body != workerStart+";"+leaveNavigations+workerRest {
		t.Errorf("the worker's script: %d %q", resp.StatusCode, body)
	}
	if resp.ContentLength != int64(len(body)) || resp.Header.Get("Etag") != "" {
		t.Errorf("headers of the changed script: length %d of %d, Etag %q", resp.ContentLength, len(body), resp.Header.Get("Etag"))
	}
	if v := strings.Join(resp.Header.Values("Vary"), ","); !strings.Contains(v, "Service-Worker") {
		t.Errorf("Vary: %q", v)
	}
	if v := resp.Header.Get("Last-Modified"); v != "" {
		t.Errorf("Last-Modified of the changed script: %q", v)
	}
	for _, k := range []string{"If-None-Match", "If-Modified-Since", "If-Range", "Range"} {
		if v := last.Load().Get(k); v != "" {
			t.Errorf("naut got %s %q: it could answer with less than the script", k, v)
		}
	}

	// The file read as a file, and every other file, stay naut's.
	if body, resp := get(t, s.URL+"/sw.js", map[string]string{"Cookie": good}); body != workerScript || resp.Header.Get("Etag") != `"v1"` {
		t.Errorf("sw.js as a file: %q, Etag %q", body, resp.Header.Get("Etag"))
	}
	if _, resp := get(t, s.URL+"/sw.js", map[string]string{"Cookie": good, "If-None-Match": `"v1"`}); resp.StatusCode != 304 {
		t.Errorf("sw.js as a file, again: %d", resp.StatusCode)
	}

	// A page can say Service-Worker, but not what its fetch is for.
	if body, resp := get(t, s.URL+"/sw.js", map[string]string{"Cookie": good, "Service-Worker": "script", "Sec-Fetch-Dest": "empty"}); body != workerScript || resp.Header.Get("Etag") != `"v1"` {
		t.Errorf("a page's own fetch that says it loads a worker: %q", body)
	}

	// Reading needs no sign-in: the worker breaks nothing, and stays.
	open := workerPort(t, no, naut, frontOrigin, twinOrigin)
	if body, _ := get(t, open.URL+"/sw.js", map[string]string{"Service-Worker": "script", "Sec-Fetch-Dest": "serviceworker"}); body != workerScript {
		t.Errorf("without a sign-in for everything: %q", body)
	}
	if _, resp := get(t, open.URL+"/sw.js", map[string]string{"Service-Worker": "script", "Sec-Fetch-Dest": "serviceworker", "If-None-Match": `"v1"`}); resp.StatusCode != 304 {
		t.Errorf("without a sign-in for everything, again: %d", resp.StatusCode)
	}

	// Bytes it can't read are passed on, not broken.
	packed, _ := workerNaut(t, "br")
	br := workerPort(t, yes, packed, frontOrigin, twinOrigin)
	if body, resp := get(t, br.URL+"/sw.js", load); body != workerScript || resp.Header.Get("Content-Encoding") != "br" {
		t.Errorf("an encoded script: %q", body)
	}
}

// A script's directives stay its first statements. "|" is where the listener
// goes.
func TestPrologue(t *testing.T) {
	for _, js := range []string{
		"|",
		"|self.x = 1",
		"|// 'use strict';\nself.x = 1",
		"|/* 'use strict'; */ self.x = 1",
		"'use strict';| self.x = 1",
		"\uFEFF// a\n/* b\n * c **/ \"use strict\" ;|self.x = 1",
		"'a\\'b'; 'use strict';|\nself.x = 1",
		"'use strict'|\nself.x = 1",
		"'use strict'| // a\nself.x = 1",
		"'use strict'| /* a\n */ self.x = 1",
		"'a'\n'use strict'|\n{ self.x = 1 }",
		"'use strict'|\ninside()",
		// The string is part of an expression.
		"|'use strict' + self.x",
		"|'use strict'\n+ self.x",
		"|'use strict'\n.length",
		"|'a'\nin self",
		"|'a'\ninstanceof self",
		"'use strict';|'a'.length",
		// It can't tell.
		"|'use strict' self.x",
		"|'use strict",
		"|'use strict\\",
		"|'use strict'",
		"|/* a",
		"|// a",
	} {
		want := strings.Index(js, "|")
		if got := prologue([]byte(strings.Replace(js, "|", "", 1))); got != want {
			t.Errorf("%q: %d, want %d", js, got, want)
		}
	}
}

// In Chrome, with the worker live: a person from the front opens a unit's
// page, refreshes it and opens it again, and a page on another port of the
// same host still gets nothing. CUTTLE_TEST_BROWSER=1 fails instead of skipping.
func TestRefreshWithAWorkerInBrowser(t *testing.T) {
	need := func(format string, a ...any) {
		t.Helper()
		if os.Getenv("CUTTLE_TEST_BROWSER") == "1" {
			t.Fatalf(format, a...)
		}
		t.Skipf(format, a...)
	}
	root, _ := filepath.Abs("../../overlay")
	if _, err := os.Stat(filepath.Join(root, "node_modules", "@playwright")); err != nil {
		need("overlay/node_modules has no Playwright")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		need("no node")
	}

	// One port asks for a sign-in for everything; the other starts to when
	// /on is opened on the twin.
	naut, _ := workerNaut(t, "")
	var links atomic.Value // the two ports, known once they listen
	links.Store([]any{"", ""})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: session.CookieName, Value: "good", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<a id="unit" href="%s/">unit</a> <a id="later" href="%s/">later</a>`, links.Load().([]any)...)
	}))
	defer front.Close()
	var on atomic.Bool
	twin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/frame":
			fmt.Fprintf(w, `<iframe src="%s/"></iframe>`, links.Load().([]any)[0])
		case "/link":
			fmt.Fprintf(w, `<a href="%s/">unit</a>`, links.Load().([]any)[0])
		case "/on":
			on.Store(true)
		}
	}))
	defer twin.Close()

	var mu sync.Mutex
	answers := map[string]int{}
	unit := workerPort(t, yes, naut, front.URL, twin.URL, func(uri string, status int) {
		mu.Lock()
		defer mu.Unlock()
		answers[uri] = status
	}).URL
	later := workerPort(t, on.Load, naut, front.URL, twin.URL).URL
	links.Store([]any{unit, later})
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, filepath.Join(root, "e2e", "worker-refresh.mjs"), front.URL, unit, later, twin.URL)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("browser check failed: %v\n%s", err, out)
	}
	t.Logf("%s", out)
	// The browser keeps some refusals from its own page, so these are
	// what the port said.
	mu.Lock()
	defer mu.Unlock()
	for _, uri := range []string{"/?image", "/?script", "/?fetch", "/?cors"} {
		if answers[uri] != http.StatusForbidden {
			t.Errorf("another page's load of %s: %d, want 403 (0: it never came)", uri, answers[uri])
		}
	}
}
