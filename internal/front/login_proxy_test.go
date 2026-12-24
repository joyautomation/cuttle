package front

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
)

// signIn is a try to sign in at base from a browser whose address is from.
func signIn(t *testing.T, base, from, token string) int {
	t.Helper()
	tr := &http.Transport{DialContext: (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}}).DialContext}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequest("POST", base+"/_cuttle/login", strings.NewReader(`{"token":"`+token+`"}`))
	req.Header.Set("Origin", frontO)
	req.Header.Set(ReqHeader, "1")
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// One browser uses up its tries. Another one, at another address, still signs in with the
// right token, also when both come through a proxy on this machine that says for whom it asks.
func TestOneBrowserDoesNotLockOutTheOthers(t *testing.T) {
	for _, way := range []string{"directly", "through a proxy"} {
		t.Run(way, func(t *testing.T) {
			s, _, _ := setup(t)
			base := s.URL
			if way != "directly" {
				to, _ := url.Parse(s.URL)
				p := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
					r.SetURL(to)
					r.SetXForwarded() // as Caddy and tailscale serve: what the browser sent of it is dropped
				}})
				defer p.Close()
				base = p.URL
			}
			for i := range loginPerIP {
				if c := signIn(t, base, "127.0.0.2", "wrong"); c != http.StatusUnauthorized {
					t.Fatalf("try %d: %d", i, c)
				}
			}
			if c := signIn(t, base, "127.0.0.2", "tok-0123456789abcdef"); c != http.StatusTooManyRequests {
				t.Errorf("the one that used up its tries: %d", c)
			}
			if c := signIn(t, base, "127.0.0.3", "tok-0123456789abcdef"); c != http.StatusNoContent {
				t.Errorf("another browser with the right token: %d", c)
			}
		})
	}
}
