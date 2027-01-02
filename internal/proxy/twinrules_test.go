package proxy

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/authz"
)

const wantPolicy = "frame-src 'self'; object-src 'none'; frame-ancestors 'self' " + frontOrigin

// ruled reports whether an answer has the rules of a twin's port, once.
func ruled(resp *http.Response) string {
	n := 0
	for _, v := range resp.Header.Values("Content-Security-Policy") {
		if v == wantPolicy {
			n++
		}
		if v == "frame-ancestors 'self'" {
			return "the front couldn't frame it"
		}
	}
	if n != 1 {
		return fmt.Sprintf("its policy is there %d times: %q", n, resp.Header.Values("Content-Security-Policy"))
	}
	if v := resp.Header.Values("Cache-Control"); len(v) != 1 || v[0] != "no-store" || resp.Header.Get("Expires") != "" {
		return fmt.Sprintf("a browser may keep it: %q, Expires %q", v, resp.Header.Get("Expires"))
	}
	return ""
}

// Every answer of a twin's port: Reef's own refusals and naut's, whatever naut says of itself.
func TestEveryAnswerOfATwinHasItsRules(t *testing.T) {
	for _, all := range []bool{false, true} {
		for _, h := range []hdr{{}, {"Cookie": good}} {
			p := newPort(t, all, authz.Twin)
			for _, c := range []struct {
				method, path string
				more         hdr
			}{
				{"GET", "/", nil}, {"HEAD", "/", nil}, {"GET", "/", hdr{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document", "Accept": "text/html"}},
				{"GET", "/_reef/runner/x", nil}, {"PUT", "/api/program", hdr{"Origin": p.own}}, {"POST", "/other", nil},
				{"POST", "/api/tags", hdr{"Origin": p.own}}, {"POST", "/api/tags", hdr{"Origin": twinOrigin}}, {"OPTIONS", "/", nil},
				{"GET", FreshPath, nil}, {"GET", FreshPath, hdr{"Origin": frontOrigin}}, {"GET", "/sw.js", hdr{"Service-Worker": "script"}},
				{"GET", "/", hdr{"Host": "evil.test"}},
			} {
				hh := hdr{}
				for _, m := range []hdr{h, c.more} {
					for k, v := range m {
						hh[k] = v
					}
				}
				resp, _ := p.do(c.method, c.path, hh)
				if bad := ruled(resp); bad != "" {
					t.Errorf("all=%v %v %s %s (%d): %s", all, hh, c.method, c.path, resp.StatusCode, bad)
				}
			}
		}
	}
	// A stream's headers go out before its end.
	p := newPort(t, false, authz.Twin)
	resp, err := http.Get(p.own + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if bad := ruled(resp); bad != "" {
		t.Errorf("a stream: %s", bad)
	}
}

func TestATwinsOwnHeadersDontLoosenItsRules(t *testing.T) {
	naut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "frame-src *")
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
		h.Set("Expires", "Fri, 01 Jan 2038 00:00:00 GMT")
		switch r.URL.Path {
		case "/moved":
			http.Redirect(w, r, "http://127.0.0.1:1/", http.StatusFound)
		case "/same":
			w.WriteHeader(http.StatusNotModified)
		case "/hints":
			w.WriteHeader(http.StatusEarlyHints)
			io.WriteString(w, "x")
		case "/hints-empty":
			w.WriteHeader(http.StatusEarlyHints)
		case "/big":
			h.Set("Content-Type", "text/html")
			io.WriteString(w, strings.Repeat("x", MaxInject+10))
		case "/broken":
			panic(http.ErrAbortHandler)
		}
	}))
	defer naut.Close()
	nu, _ := url.Parse(naut.URL)
	s := httptest.NewServer(New(Config{FrontOrigin: frontOrigin + "/", Twin: true, Target: nu, Guard: Guard{Kind: authz.Twin, ID: "r-1", Own: twinOrigin}}))
	defer s.Close()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for path, want := range map[string]int{"/": 200, "/moved": 302, "/same": 304, "/hints": 200, "/hints-empty": 200, "/big": 200, "/broken": 502} {
		resp, err := c.Get(s.URL + path)
		if err != nil {
			t.Fatal(path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
		if bad := ruled(resp); bad != "" {
			t.Errorf("%s: %s", path, bad)
		}
	}
	naut.Close()
	resp, err := c.Get(s.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if bad := ruled(resp); resp.StatusCode != 502 || bad != "" {
		t.Errorf("no naut: %d %s", resp.StatusCode, bad)
	}
	// A call that only a program makes: no path, no Host.
	conn, err := net.Dial("tcp", s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	io.WriteString(conn, "OPTIONS * HTTP/1.1\r\nHost: x\r\n\r\n")
	raw, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("OPTIONS *:", raw.StatusCode) // net/http answers it itself: no page
}

func TestFreshEmptiesTheBrowserForTheFrontOnly(t *testing.T) {
	p := newPort(t, true, authz.Twin) // no sign-in asked: it runs before the page that asks
	resp, _ := p.do("GET", FreshPath, hdr{"Origin": frontOrigin})
	h := resp.Header
	if resp.StatusCode != 204 || h.Get("Clear-Site-Data") != `"cache", "storage"` || h.Get("Access-Control-Allow-Origin") != frontOrigin || h.Get("Access-Control-Allow-Credentials") != "true" {
		t.Errorf("the front: %d %v", resp.StatusCode, h)
	}
	for _, c := range []hdr{{}, {"Origin": "null"}, {"Origin": otherOrigin}, {"Origin": "http://evil.test"}, {"Origin": p.own}} {
		if resp, _ := p.do("GET", FreshPath, c); resp.Header.Get("Clear-Site-Data") != "" || resp.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%v: %v", c, resp.Header)
		}
	}
	if got := p.got(); len(got) != 0 {
		t.Errorf("naut got %v", got)
	}
	u := newPort(t, false, authz.Unit)
	if resp, _ := u.do("GET", FreshPath, hdr{"Origin": frontOrigin}); resp.Header.Get("Clear-Site-Data") != "" {
		t.Error("a running unit's port empties the browser")
	}
}

func TestATwinGetsNoWorkerOfItsOwn(t *testing.T) {
	p := newPort(t, false, authz.Twin)
	for _, path := range []string{"/sw.js", "/any/other?x=1"} {
		resp, body := p.do("GET", path, hdr{"Service-Worker": "script"})
		if resp.StatusCode != 200 || body != endedWorker || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/javascript") {
			t.Errorf("%s: %d %q", path, resp.StatusCode, body)
		}
	}
	if got := p.got(); len(got) != 0 {
		t.Errorf("naut got %v", got)
	}
	u := newPort(t, false, authz.Unit)
	if _, body := u.do("GET", "/sw.js", hdr{"Service-Worker": "script"}); body != "naut" {
		t.Errorf("a running unit's worker: %q", body)
	}
}

// With a sign-in for everything, a twin's page opens in a frame and a unit's doesn't.
func TestOnlyATwinsPageOpensInAFrame(t *testing.T) {
	for kind, want := range map[authz.Kind]int{authz.Twin: 200, authz.Unit: 403} {
		p := newPort(t, true, kind)
		for _, site := range []string{"same-site", "cross-site"} {
			load := hdr{"Cookie": good, "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe", "Sec-Fetch-Site": site}
			if resp, _ := p.do("GET", "/", load); resp.StatusCode != want {
				t.Errorf("%s, %s: %d, want %d", kind, site, resp.StatusCode, want)
			}
			load["Sec-Fetch-Mode"] = "no-cors"
			if resp, _ := p.do("GET", "/", load); resp.StatusCode != 403 {
				t.Errorf("%s, %s, no page load: %d", kind, site, resp.StatusCode)
			}
		}
	}
}
