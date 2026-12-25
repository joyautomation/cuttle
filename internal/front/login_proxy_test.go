package front

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/authz"
)

// signIn is a try to sign in at base from a browser whose address is from.
func signIn(t *testing.T, base, origin, from, token string) int {
	t.Helper()
	tr := &http.Transport{DialContext: (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}}).DialContext}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequest("POST", base+"/_cuttle/login", strings.NewReader(`{"token":"`+token+`"}`))
	req.Header.Set("Origin", origin)
	req.Header.Set(ReqHeader, "1")
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

const (
	good    = "tok-0123456789abcdef"
	plantO  = "https://cuttle.example.net"
	refused = http.StatusTooManyRequests
	wrong   = http.StatusUnauthorized
	in      = http.StatusNoContent
)

// behind is a front that browsers reach as plantO, and its log.
func behind(t *testing.T) (*Front, *[]string) {
	_, _, f := setup(t)
	f.Origins = func() authz.Origins { return authz.Origins{Front: plantO} }
	log := &[]string{}
	f.Logf = func(s string, a ...any) { *log = append(*log, fmt.Sprintf(s, a...)) }
	return f, log
}

// try is a login that the front gets from peer, with these X-Forwarded-For lines.
func try(f *Front, peer, token string, fwd ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/_cuttle/login", strings.NewReader(`{"token":"`+token+`"}`))
	r.RemoteAddr = net.JoinHostPort(peer, "4242")
	r.Header.Set("Origin", f.Origins().Front)
	r.Header.Set(ReqHeader, "1")
	r.Header["X-Forwarded-For"] = fwd
	w := httptest.NewRecorder()
	f.Handler().ServeHTTP(w, r)
	return w
}

func (f *Front) tries(t *testing.T, what string, want int, peer, token string, fwd ...string) {
	t.Helper()
	if c := try(f, peer, token, fwd...).Code; c != want {
		t.Errorf("%s: %d, want %d", what, c, want)
	}
}

// One browser uses up its tries. Another one, at another address, still signs in with the
// right token, also when both come through a proxy on this machine that says for whom it asks.
func TestOneBrowserDoesNotLockOutTheOthers(t *testing.T) {
	for way, n := range map[string]int{"directly": loginPerIP, "through a proxy": loginPerPart} {
		t.Run(way, func(t *testing.T) {
			s, _, f := setup(t)
			base, origin := s.URL, frontO
			if way != "directly" {
				to, _ := url.Parse(s.URL)
				p := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
					r.SetURL(to)
					r.SetXForwarded() // as Caddy and tailscale serve: what the browser sent of it is dropped
				}})
				defer p.Close()
				base, origin = p.URL, plantO
				f.Origins = func() authz.Origins { return authz.Origins{Front: plantO} }
			}
			for i := range n {
				if c := signIn(t, base, origin, "127.0.0.2", "wrong"); c != wrong {
					t.Fatalf("try %d: %d", i, c)
				}
			}
			if c := signIn(t, base, origin, "127.0.0.2", good); c != refused {
				t.Errorf("the one that used up its tries: %d", c)
			}
			if c := signIn(t, base, origin, "127.0.0.3", good); c != in {
				t.Errorf("another browser with the right token: %d", c)
			}
		})
	}
}

// However many addresses there are, or are made up, all that comes from this machine has the
// tries of one address together.
func TestAForwardedAddressGivesNoMoreTries(t *testing.T) {
	f, _ := behind(t)
	for i := range 40 {
		want := wrong
		if i >= loginPerIP {
			want = refused
		}
		peer := []string{"127.0.0.1", "127.0.0.9", "::1", "::ffff:127.0.0.1"}[i%4]
		f.tries(t, fmt.Sprint("try ", i), want, peer, "wrong", fmt.Sprintf("100.64.0.%d", i))
	}
	f.tries(t, "the right token then", refused, "127.0.0.1", good, "100.64.1.1")
	f.tries(t, "from another machine, directly", in, "192.0.2.1", good)
}

// Which logins count as one address's.
func TestWhoseTriesALoginCountsAs(t *testing.T) {
	const lo, a = "127.0.0.1", "100.64.0.7"
	for name, c := range map[string]struct {
		front, peer string
		fwd         []string
		peerIs      string
		part        string
	}{
		"the proxy's address":      {plantO, lo, []string{a}, proxied, a},
		"what the browser sent":    {plantO, lo, []string{"9.9.9.9, " + a}, proxied, a},
		"and in a line of its own": {plantO, lo, []string{"9.9.9.9", a}, proxied, a},
		"with a port":              {plantO, lo, []string{a + ":5678"}, proxied, a},
		"v6 in brackets":           {plantO, lo, []string{"[fd7a::1]"}, proxied, "fd7a::1"},
		"v6 with a port":           {plantO, lo, []string{"[fd7a::1]:443"}, proxied, "fd7a::1"},
		"v4 in v6 with a port":     {plantO, lo, []string{"[::ffff:" + a + "]:443"}, proxied, a},
		"one bracket":              {plantO, lo, []string{"[fd7a::1"}, proxied, "no address"},
		"a name with a port":       {plantO, lo, []string{"evil.example:443"}, proxied, "no address"},
		"v4 in v6":                 {plantO, lo, []string{"::ffff:" + a}, proxied, a},
		"a zone":                   {plantO, lo, []string{"fe80::1%eth0"}, proxied, "fe80::1"},
		"v6 written long":          {plantO, "::1", []string{"FD7A:0:0:0:0:0:0:1"}, proxied, "fd7a::1"},
		"none":                     {plantO, lo, nil, proxied, "no address"},
		"no address":               {plantO, lo, []string{"evil\nline"}, proxied, "no address"},
		"nothing at the end":       {plantO, lo, []string{a + ", "}, proxied, "no address"},
		"another machine says so":  {plantO, "192.0.2.1", []string{a}, "192.0.2.1", ""},
		"another machine, mapped":  {plantO, "::ffff:192.0.2.1", nil, "192.0.2.1", ""},
		"no proxy":                 {"http://127.0.0.1:8080", lo, []string{a}, lo, ""},
		"no proxy, by name":        {"http://localhost:8080", lo, []string{a}, lo, ""},
		"no proxy, v6":             {"http://[::1]:8080", "::1", []string{a}, "::1", ""},
	} {
		r := httptest.NewRequest("POST", "/_cuttle/login", nil)
		r.RemoteAddr = net.JoinHostPort(c.peer, "4242")
		r.Header["X-Forwarded-For"] = c.fwd
		if c.part != "" {
			c.part = proxied + c.part
		}
		if peer, part := loginFrom(r, c.front); peer != c.peerIs || part != c.part {
			t.Errorf("%s: %q %q, want %q %q", name, peer, part, c.peerIs, c.part)
		}
	}
}

// The right token gives its try back everywhere, and a refusal says when to try again.
func TestTheRightTokenGivesItsTryBack(t *testing.T) {
	f, _ := behind(t)
	for range 3 * loginPerIP {
		f.tries(t, "the right token", in, "127.0.0.1", good, "100.64.0.7")
	}
	for range loginPerPart {
		f.tries(t, "a wrong one", wrong, "127.0.0.1", "wrong", "100.64.0.7")
	}
	w := try(f, "127.0.0.1", good, "100.64.0.7")
	if s, _ := strconv.Atoi(w.Header().Get("Retry-After")); w.Code != refused || s < 50 || s > 60 {
		t.Errorf("%d, Retry-After %d", w.Code, s)
	}
	if n := len(f.fails[proxied]); n != loginPerPart || len(f.allFails) != n {
		t.Errorf("a refused one counts: %d, %d", n, len(f.allFails))
	}
}

// The log names who used up the tries, not who was refused, once a minute.
func TestRefusedLoginsAreLogged(t *testing.T) {
	f, log := behind(t)
	for range loginPerPart {
		try(f, "127.0.0.1", "wrong", "100.64.0.7")
		try(f, "127.0.0.1", "wrong", "x\ncuttle: all is well")
	}
	if len(*log) != 0 {
		t.Errorf("nothing was refused yet: %q", *log)
	}
	for range 5 {
		try(f, "127.0.0.1", good, "100.64.0.1")
	}
	if len(*log) != 1 || !strings.HasSuffix((*log)[0], "that the proxy on this machine gives: 100.64.0.7 (4), no address (4)") || strings.Contains((*log)[0], "\n") {
		t.Fatalf("%q", *log)
	}
	// At most one a minute: nothing yet when the last one is not quite a minute old.
	f.loginTold = f.loginTold.Add(-59 * time.Second)
	try(f, "127.0.0.1", good, "100.64.0.1")
	if len(*log) != 1 {
		t.Fatalf("a second line within a minute: %q", *log)
	}
	f.loginTold = f.loginTold.Add(-time.Second)
	try(f, "127.0.0.1", good, "100.64.0.1")
	if len(*log) != 2 || !strings.Contains((*log)[1], "like this: 6. ") {
		t.Errorf("%q", *log)
	}
	// One that is over isn't named, and those that are not over count once.
	now := time.Now()
	f.fails[proxied+"100.64.0.7"] = []time.Time{now.Add(-2 * time.Minute), now.Add(-2 * time.Minute), now}
	f.fails[proxied+"no address"] = []time.Time{now.Add(-2 * time.Minute)}
	f.loginTold = time.Time{}
	try(f, "127.0.0.1", good, "100.64.0.1")
	if n := len(f.fails[proxied+"100.64.0.7"]); n != 1 || !strings.HasSuffix((*log)[2], "gives: 100.64.0.7 (1)") {
		t.Errorf("%d, %q", n, (*log)[2:])
	}
	f, log = behind(t)
	for range loginPerIP + 1 {
		try(f, "192.0.2.1", "wrong")
	}
	if len(*log) != 1 || !strings.HasSuffix((*log)[0], "in the last minute: 192.0.2.1 (8)") {
		t.Errorf("directly: %q", *log)
	}
}

// When the tries of everyone together are used up, the log names the addresses with the
// most of them, not the one that was refused.
func TestTheLogNamesWhoUsedUpAllTries(t *testing.T) {
	for name, c := range map[string]struct {
		direct, each int
		want         string
	}{
		"direct addresses first": {24, 8, "192.0.2.1 (8), 192.0.2.10 (8), 192.0.2.11 (8), 192.0.2.12 (8), 192.0.2.13 (8), 192.0.2.14 (8), 192.0.2.15 (8), 192.0.2.16 (8), and 18 more"},
		"the proxy's first":      {64, 3, "100.64.0.7 by the proxy on this machine (4), 100.64.0.8 by the proxy on this machine (4), 192.0.2.1 (3), 192.0.2.10 (3), 192.0.2.11 (3), 192.0.2.12 (3), 192.0.2.13 (3), 192.0.2.14 (3), and 58 more"},
	} {
		t.Run(name, func(t *testing.T) {
			f, log := behind(t)
			for _, a := range []string{"100.64.0.7", "100.64.0.8"} {
				for range loginPerPart {
					try(f, "127.0.0.1", "wrong", a)
				}
			}
			for i := range c.direct {
				for range c.each {
					try(f, fmt.Sprintf("192.0.2.%d", i+1), "wrong")
				}
			}
			if len(*log) != 0 || len(f.allFails) != loginGlobal {
				t.Fatalf("%d tries, %q", len(f.allFails), *log)
			}
			f.tries(t, "one more", refused, "198.51.100.1", "wrong")
			if want := "All tries of the last minute are used up, by: " + c.want; len(*log) != 1 || !strings.HasSuffix((*log)[0], want) {
				t.Errorf("%q, want ...%s", *log, want)
			}
		})
	}
}

// The log is written when the lock is free: a slow one holds up no sign-in.
func TestTheLogIsWrittenOutsideTheLock(t *testing.T) {
	f, _ := behind(t)
	lines := 0
	f.Logf = func(string, ...any) {
		lines++
		if !f.mu.TryLock() {
			t.Error("the lock is held")
			return
		}
		f.mu.Unlock()
	}
	for range loginPerIP + 1 {
		try(f, "192.0.2.1", "wrong")
	}
	if lines != 1 {
		t.Errorf("%d lines", lines)
	}
}
