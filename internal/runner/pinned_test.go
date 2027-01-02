package runner

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/pin"
	"github.com/joyautomation/reef/internal/pin/pintest"
)

// call sends a request with a token, as a report is one.
func call(t *testing.T, hc *http.Client, url string) (int, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/x", strings.NewReader("a report"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	res, err := hc.Do(req)
	if err != nil {
		if strings.Contains(err.Error(), testToken) {
			t.Error("the error has the token")
		}
		return 0, err
	}
	res.Body.Close()
	return res.StatusCode, nil
}

// Only the key counts: it is enough, whatever the certificate says, and no certificate makes up for another one.
func TestPinnedClient(t *testing.T) {
	// A proxy of the environment would get the call.
	proxy := pintest.Serve(t, nil, 0, nil)
	for _, v := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(v, proxy.URL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	ca, key, other := pintest.NewCA(t), pintest.NewKey(t), pintest.NewKey(t)
	for name, c := range map[string]struct {
		cert tls.Certificate
		most uint16
		pin  pin.Pin
		ok   bool
	}{
		"self-signed":               {key.Cert(t, nil, nil), 0, key.Pin(t), true},
		"another name":              {key.Cert(t, nil, func(c *x509.Certificate) { c.IPAddresses, c.DNSNames = nil, []string{"x.example"} }), 0, key.Pin(t), true},
		"expired":                   {key.Cert(t, ca, func(c *x509.Certificate) { c.NotAfter = time.Now().Add(-time.Minute) }), 0, key.Pin(t), true},
		"another key":               {other.Cert(t, nil, nil), 0, key.Pin(t), false},
		"another key, of a good CA": {other.Cert(t, ca, nil), 0, key.Pin(t), false},
		"the CA's key":              {other.Cert(t, ca, nil), 0, pin.Of(ca.Cert), false},
		"TLS 1.2":                   {key.Cert(t, nil, nil), tls.VersionTLS12, key.Pin(t), false},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "the CA's key" { // also when the server sends it along
				c.cert.Certificate = append(c.cert.Certificate, ca.Cert.Raw)
			}
			s := pintest.Serve(t, &c.cert, c.most, nil)
			hc := NewPinnedHTTPClient(c.pin)
			defer hc.CloseIdleConnections()
			for range 2 {
				code, err := call(t, hc, s.URL)
				if c.ok != (err == nil && code == http.StatusNoContent) {
					t.Errorf("%d %v", code, err)
				}
				hc.CloseIdleConnections() // the next one has a handshake too
			}
			if n := s.Requests.Load(); c.ok != (n == 2) || !c.ok && n != 0 {
				t.Errorf("%d requests arrived", n)
			}
			if s.Conns.Load() == 0 {
				t.Error("it was never asked: that proves nothing")
			}
		})
	}
	// Go asks no proxy for this machine, whatever the environment says, so the count alone proves nothing.
	if proxy.Conns.Load() != 0 || NewPinnedHTTPClient(key.Pin(t)).Transport.(*http.Transport).Proxy != nil {
		t.Error("a proxy can be asked")
	}

	// Control: the good certificate is one that this CA's client takes.
	good := other.Cert(t, ca, nil)
	s := pintest.Serve(t, &good, 0, nil)
	if code, err := call(t, NewHTTPClient(ca.Pool()), s.URL); err != nil || code != http.StatusNoContent {
		t.Errorf("the good certificate: %d %v", code, err)
	}
	_, err := call(t, NewPinnedHTTPClient(key.Pin(t)), s.URL)
	if !errors.Is(err, pin.ErrOther) || !strings.Contains(err.Error(), "--server-pin") {
		t.Errorf("what it says: %v", err)
	}
}

// A redirect is an answer like any other, and plain http has no key.
func TestPinnedClientGoesNowhereElse(t *testing.T) {
	key := pintest.NewKey(t)
	cert := key.Cert(t, nil, nil)
	plain := pintest.Serve(t, nil, 0, nil)
	elsewhere := pintest.Serve(t, &cert, 0, nil)
	hc := NewPinnedHTTPClient(key.Pin(t))
	for _, to := range []string{plain.URL, elsewhere.URL} {
		s := pintest.Serve(t, &cert, 0, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, to, http.StatusTemporaryRedirect) })
		if code, err := call(t, hc, s.URL); err != nil || code != http.StatusTemporaryRedirect {
			t.Errorf("%d %v", code, err)
		}
	}
	u, _ := url.Parse(plain.URL)
	for _, host := range []string{u.Host, "localhost:" + u.Port()} {
		if _, err := call(t, hc, "http://"+host); !errors.Is(err, errNotPinned) {
			t.Errorf("plain http: %v", err)
		}
	}
	if plain.Conns.Load() != 0 || elsewhere.Conns.Load() != 0 {
		t.Error("another server was asked")
	}
}

func TestTheKeyChangesWhileAPinnedClientRuns(t *testing.T) {
	key := pintest.NewKey(t)
	cert := key.Cert(t, nil, nil)
	s := pintest.Serve(t, &cert, 0, nil)
	hc := NewPinnedHTTPClient(key.Pin(t))
	try := func(want bool, requests int32) {
		t.Helper()
		if _, err := call(t, hc, s.URL); (err == nil) != want || s.Requests.Load() != requests {
			t.Errorf("%v, and %d requests in all, not %d", err, s.Requests.Load(), requests)
		}
	}
	try(true, 1)
	s.Change(pintest.NewKey(t).Cert(t, nil, nil))
	try(false, 1)
	s.Change(key.Cert(t, pintest.NewCA(t), nil)) // another certificate for the first key
	try(true, 2)
}
