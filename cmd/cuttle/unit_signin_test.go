package main

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/front"
	"github.com/joyautomation/cuttle/internal/instance"
	"github.com/joyautomation/cuttle/internal/twin"
)

func TestUnitSignInMode(t *testing.T) {
	for _, c := range []struct {
		mode, host, front string
		all, warn, fail   bool
	}{
		{"changes", "127.0.0.1", "http://127.0.0.1:8080", false, false, false},
		{"all", "127.0.0.1", "http://127.0.0.1:8080", true, false, false},
		{"all", "100.64.0.1", "http://100.64.0.1:8080", true, false, false},
		// the session can't reach the units' ports
		{"changes", "127.0.0.1", "https://127.0.0.1", false, true, false},
		{"all", "127.0.0.1", "https://127.0.0.1", false, false, true},
		{"changes", "100.64.0.1", "http://plant.example:8080", false, true, false},
		{"all", "100.64.0.1", "http://plant.example:8080", false, false, true},
		{"all", "127.0.0.1", "http://localhost:8080", false, false, true},
		{"", "127.0.0.1", "http://127.0.0.1:8080", false, false, true},
		{"off", "127.0.0.1", "http://127.0.0.1:8080", false, false, true},
	} {
		all, warn, err := unitSignInMode(c.mode, c.host, c.front)
		if all != c.all || (warn != "") != c.warn || (err != nil) != c.fail {
			t.Errorf("%+v: %v %q %v", c, all, warn, err)
		}
		if c.fail && c.mode == "all" && !strings.Contains(err.Error(), "lock everyone out") {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

// Units and twins get the same setting and the same sessions: nobody's
// before the front exists, then the front's own.
func TestGuardPorts(t *testing.T) {
	for _, all := range []bool{false, true} {
		inst := &instance.Instance{FrontOrigin: "http://127.0.0.1:8080", Twins: &twin.Manager{}}
		var fp atomic.Pointer[front.Front]
		guardPorts(inst, all, &fp, t.Logf)
		if inst.Guard.All != all || inst.Twins.Guard.All != all || inst.Guard.Logf == nil || inst.Twins.Guard.Logf == nil ||
			inst.Twins.Guard.Origins == nil || inst.Twins.Guard.Origins().Front != inst.FrontOrigin {
			t.Fatalf("all=%v: %+v %+v", all, inst.Guard, inst.Twins.Guard)
		}
		f := &front.Front{Token: "front-token-for-the-test", User: "admin"}
		srv := httptest.NewServer(f.Handler())
		defer srv.Close()
		f.Origins = func() authz.Origins { return authz.Origins{Front: srv.URL} }
		jar, _ := cookiejar.New(nil)
		req, _ := http.NewRequest("POST", srv.URL+"/_cuttle/login", strings.NewReader(`{"token":"front-token-for-the-test"}`))
		req.Header.Set("Origin", srv.URL)
		req.Header.Set(front.ReqHeader, "1")
		resp, err := (&http.Client{Jar: jar}).Do(req)
		if err != nil || resp.StatusCode != 204 {
			t.Fatalf("login: %v %v", resp, err)
		}
		resp.Body.Close()
		u, _ := url.Parse(srv.URL)
		call := httptest.NewRequest("PUT", "/api/program", nil)
		for _, c := range jar.Cookies(u) {
			call.AddCookie(c)
		}
		for name, signedIn := range map[string]func(*http.Request) (string, bool){"unit": inst.Guard.SignedIn, "twin": inst.Twins.Guard.SignedIn} {
			fp.Store(nil)
			if who, ok := signedIn(call); ok || who != "" {
				t.Errorf("%s: signed in before the front exists: %q", name, who)
			}
			fp.Store(f)
			if who, ok := signedIn(call); !ok || who != "admin" {
				t.Errorf("%s: the front's session is not one here: %q %v", name, who, ok)
			}
			if _, ok := signedIn(httptest.NewRequest("PUT", "/", nil)); ok {
				t.Errorf("%s: signed in with no cookie", name)
			}
		}
	}
}
