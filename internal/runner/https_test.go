package runner

// Cuttle on another machine: which addresses a runner takes, whose
// certificates it trusts, and that its token goes nowhere else.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

// goodTake is a take that the client sends: one that isn't valid never leaves
// the runner.
var goodTake = runnerapi.TakeBody{Process: strings.Repeat("0a", 16), Leases: runnerapi.LeaseVersion,
	Runner: runnerapi.Runner{Version: "dev", Agent: "fake", AgentVersion: "1", Auth: runnerapi.AuthAPIKey, Model: "m", NautVersion: "1"}}

func TestCheckServers(t *testing.T) {
	const both, remote, none = "both", "runner only", "none"
	for s, want := range map[string]string{
		"http://127.0.0.1:8080": both, "http://127.0.0.1:8080/": both, "http://[::1]:8080": both,
		"http://localhost:8080": both, "http://127.0.0.1": both, "http://127.8.8.8:1": both,

		"https://cuttle.example": remote, "https://cuttle.example/": remote, "https://cuttle.example.ts.net:8443": remote,
		"https://10.0.0.5:8443": remote, "https://100.101.102.103:8443": remote, "https://[fd7a:115c:a1e0::1]:8443": remote,
		"https://127.0.0.1:8443": remote, "https://localhost:8443": remote,

		// plain http leaves this machine
		"http://10.0.0.5:8080": none, "http://192.168.1.5": none, "http://100.101.102.103:8080": none,
		"http://[fd7a:115c:a1e0::1]:8080": none, "http://cuttle.example:8080": none, "http://cuttle.example.ts.net": none,
		"http://0.0.0.0:8080": none, "http://[::]:8080": none, "http://localhost.example:8080": none,
		"http://127.0.0.1.example": none, "http://127.1:8080": none, "http://2130706433:8080": none,
		// more than an origin, or less
		"https://u:p@cuttle.example": none, "https://u@cuttle.example": none, "http://u:p@127.0.0.1": none,
		"https://cuttle.example/x": none, "http://127.0.0.1:8080/x": none, "https://cuttle.example//": none,
		"https://cuttle.example?x=1": none, "https://cuttle.example?": none, "http://127.0.0.1:8080?": none,
		"https://cuttle.example#x": none, "https://cuttle.example#": none, "http://127.0.0.1:8080#": none,
		"ftp://127.0.0.1": none, "unix:///run/cuttle": none, "cuttle.example:8443": none, "//cuttle.example": none,
		"https:cuttle.example": none, "127.0.0.1:8080": none, "": none, "/": none,
		"https://": none, "https://:8443": none, "http://:8080": none, "https://0.0.0.0:8443": none, "https://[::]:8443": none,
		"https://cuttle.example:": none, "https://cuttle.example:0": none, "https://cuttle.example:65536": none,
		"https://cuttle.example:0443": none, "https://cuttle.example:https": none,
		"https://*.example": none, "https://cuttle.example.": none, "https://[fe80::1%25eth0]:8443": none, "https://a b": none,
	} {
		for name, check := range map[string]func(string) (*url.URL, error){"CheckServer": CheckServer, "CheckRunnerServer": CheckRunnerServer} {
			ok := want == both || want == remote && name == "CheckRunnerServer"
			u, err := check(s)
			if (err == nil) != ok {
				t.Errorf("%s(%q): %v, want ok %v", name, s, err, ok)
			}
			if err != nil && strings.Contains(s, "u:p") && strings.Contains(err.Error(), "u:p") {
				t.Errorf("%s quotes a password: %v", name, err)
			}
			if err == nil && u.Path != "" {
				t.Errorf("%s(%q) has the path %q", name, s, u.Path)
			}
		}
	}
}

// Plain http goes to this machine only, looked at when it connects: localhost
// is only a name, and 192.0.2.7 stands for where a hosts file may send it.
func TestPlainHTTPStaysHere(t *testing.T) {
	tr := newHTTPClient(nil).Transport.(*http.Transport)
	dial := func(f func(context.Context, string, string) (net.Conn, error), addr string) error {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		c, err := f(ctx, "tcp", addr)
		if err == nil {
			c.Close()
		}
		return err
	}
	for addr, stays := range map[string]bool{"192.0.2.7:80": false, "10.0.0.1:80": false, "100.64.0.1:80": false, "0.0.0.0:1": false,
		"[2001:db8::7]:80": false, "[fd7a:115c:a1e0::5]:80": false, "127.0.0.1:1": true, "[::1]:1": true} {
		if err := dial(tr.DialContext, addr); err == nil || errors.Is(err, errElsewhere) == stays {
			t.Errorf("http to %s: %v", addr, err)
		}
	}
	if err := dial(tr.DialTLSContext, "192.0.2.7:443"); err == nil || errors.Is(err, errElsewhere) {
		t.Errorf("https: %v", err)
	}
	// Whatever address the client was made with.
	made, _ := url.Parse("https://cuttle.example")
	c := NewClient(made, testToken, nil)
	c.Server, _ = url.Parse("http://192.0.2.7")
	if _, err := c.Take(t.Context(), goodTake); !errors.Is(err, errElsewhere) || !IsNet(err) {
		t.Errorf("a call: %v", err)
	}
}

// testCA is a CA made for one test.
type testCA struct {
	t    *testing.T
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func newCA(t *testing.T, name string) *testCA {
	t.Helper()
	k := newKey(t)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-day), NotAfter: time.Now().Add(day),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, k.Public(), k)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return &testCA{t: t, cert: c, key: k}
}

func (ca *testCA) pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(ca.cert)
	return p
}

func (ca *testCA) pem() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw})
}

// issue makes a server's certificate for 127.0.0.1, changed by edit.
func (ca *testCA) issue(edit func(*x509.Certificate)) tls.Certificate {
	ca.t.Helper()
	k := newKey(ca.t)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "proxy"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if edit != nil {
		edit(tpl)
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.cert, k.Public(), ca.key)
	if err != nil {
		ca.t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}
}

// heard is a server that notes every Authorization header it gets, and every
// byte as it came over the wire.
type heard struct {
	*httptest.Server
	mu   sync.Mutex
	auth []string
	raw  bytes.Buffer
}

type heardListener struct {
	net.Listener
	h *heard
}
type heardConn struct {
	net.Conn
	h *heard
}

func (l heardListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return heardConn{c, l.h}, nil
}

func (c heardConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.h.mu.Lock()
	c.h.raw.Write(p[:n])
	c.h.mu.Unlock()
	return n, err
}

// token reports whether the token arrived, in a header or in the clear.
func (h *heard) token() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.auth) > 0 || bytes.Contains(h.raw.Bytes(), []byte(testToken))
}

func hear(t *testing.T, cfg *tls.Config, f http.HandlerFunc) *heard {
	t.Helper()
	h := &heard{}
	h.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get("Authorization"); a != "" {
			h.mu.Lock()
			h.auth = append(h.auth, a)
			h.mu.Unlock()
		}
		if f != nil {
			f(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	h.Listener = heardListener{h.Listener, h}
	h.Config.ErrorLog = log.New(io.Discard, "", 0)
	if cfg == nil {
		h.Start()
	} else {
		h.TLS = cfg
		h.StartTLS()
	}
	t.Cleanup(h.Close)
	return h
}

func (h *heard) client(roots *x509.CertPool) *Client {
	u, _ := url.Parse(h.URL)
	u.Scheme = "https"
	return NewClient(u, testToken, roots)
}

// A connection that isn't good enough gets no token, and the error says what
// to do. It is a network error: the runner tries again.
func TestTLSRefused(t *testing.T) {
	ca, other := newCA(t, "plant"), newCA(t, "other")
	one := func(c tls.Certificate) *tls.Config { return &tls.Config{Certificates: []tls.Certificate{c}} }
	old := one(ca.issue(nil))
	old.MaxVersion = tls.VersionTLS12
	now := time.Now()
	for name, c := range map[string]struct {
		cfg   *tls.Config
		roots *x509.CertPool
		want  string
	}{
		"another CA":     {one(other.issue(nil)), ca.pool(), "--server-ca"},
		"the system's":   {one(ca.issue(nil)), nil, "--server-ca"},
		"another name":   {one(ca.issue(func(c *x509.Certificate) { c.IPAddresses, c.DNSNames = nil, []string{"evil.example"} })), ca.pool(), "not for 127.0.0.1"},
		"expired":        {one(ca.issue(func(c *x509.Certificate) { c.NotAfter = now.Add(-time.Minute) })), ca.pool(), "expired or is not yet valid"},
		"not yet valid":  {one(ca.issue(func(c *x509.Certificate) { c.NotBefore = now.Add(time.Minute) })), ca.pool(), "check this machine's clock"},
		"no server's":    {one(ca.issue(func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth} })), ca.pool(), "isn't valid"},
		"TLS 1.2 only":   {old, ca.pool(), "TLS 1.3"},
		"no https there": {nil, ca.pool(), "doesn't speak https"},
	} {
		t.Run(name, func(t *testing.T) {
			h := hear(t, c.cfg, nil)
			_, err := h.client(c.roots).Take(t.Context(), goodTake)
			if !IsNet(err) || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "evil.example") {
				t.Errorf("%v, want %q", err, c.want)
			}
			if h.token() {
				t.Error("the server got the token")
			}
			// Control: a client that checks nothing gets it there.
			hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
			defer hc.CloseIdleConnections()
			req, _ := http.NewRequest(http.MethodGet, h.URL, nil)
			req.Header.Set("Authorization", "Bearer "+testToken)
			res, err := hc.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if !h.token() {
				t.Error("the server notes no token: the check above proves nothing")
			}
		})
	}
}

// With the right CA the call goes through, on HTTP/1.1 though the server
// offers 2, and with the small send buffer.
func TestTLSAccepted(t *testing.T) {
	ca := newCA(t, "plant")
	var proto int
	h := &heard{}
	h.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto = r.ProtoMajor
		h.auth = append(h.auth, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusNoContent)
	}))
	h.EnableHTTP2 = true
	h.TLS = &tls.Config{Certificates: []tls.Certificate{ca.issue(nil)}}
	h.StartTLS()
	defer h.Close()
	c := h.client(ca.pool())
	if l, err := c.Take(t.Context(), goodTake); l != nil || err != nil {
		t.Fatal(l, err)
	}
	if proto != 1 || len(h.auth) != 1 || h.auth[0] != "Bearer "+testToken {
		t.Errorf("HTTP/%d, %d headers", proto, len(h.auth))
	}
	tr := c.HTTP.Transport.(*http.Transport)
	conn, err := tr.DialTLSContext(t.Context(), "tcp", h.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	rc, err := conn.(*tls.Conn).NetConn().(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	rc.Control(func(fd uintptr) {
		// Linux doubles what it is asked for.
		if n, err := syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF); err != nil || n > 2*sendBuffer {
			t.Errorf("the send buffer is %d (%v)", n, err)
		}
	})
}

// No redirect is followed over https either, and no proxy is ever asked.
func TestHTTPSGoesNowhereElse(t *testing.T) {
	ca := newCA(t, "plant")
	cfg := &tls.Config{Certificates: []tls.Certificate{ca.issue(nil)}}
	other := hear(t, cfg, nil)
	h := hear(t, cfg, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	})
	c := h.client(ca.pool())
	if _, err := c.Take(t.Context(), goodTake); err == nil || IsNet(err) {
		t.Errorf("a redirect: %v", err)
	}
	if other.token() || !h.token() {
		t.Error("the redirect was followed, or the first server got nothing")
	}
	// Go asks no proxy for a loopback address, so a call here can't show it.
	if c.HTTP.Transport.(*http.Transport).Proxy != nil {
		t.Error("the client takes a proxy")
	}
}

// Something that takes the connection and says nothing is given up.
func TestSilentHandshakeGivenUp(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close() // never accepts: the system takes the connection
	u, _ := url.Parse("https://" + l.Addr().String())
	start := time.Now()
	_, err = NewClient(u, testToken, nil).Take(t.Context(), goodTake)
	if took := time.Since(start); !IsNet(err) || took > handshakeTimeout+5*time.Second {
		t.Errorf("%v after %v", err, took)
	}
}

func TestReadCAFile(t *testing.T) {
	dir := t.TempDir()
	ca, other := newCA(t, "plant"), newCA(t, "other")
	leaf := other.issue(nil)
	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Certificate[0]})
	der, _ := x509.MarshalPKCS8PrivateKey(ca.key)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	put := func(name string, b []byte, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil { // past the umask
			t.Fatal(err)
		}
		return p
	}
	good := put("good", ca.pem(), 0o644)
	link := filepath.Join(dir, "link")
	os.Symlink(good, link)
	fifo := filepath.Join(dir, "fifo")
	syscall.Mkfifo(fifo, 0o600)
	for p, want := range map[string]string{
		good:                            "",
		put("private", ca.pem(), 0o600): "",
		put("two", append(ca.pem(), other.pem()...), 0o444): "",
		"":                             "no such file",
		filepath.Join(dir, "missing"):  "no such file",
		link:                           "symlink",
		dir:                            "regular file",
		fifo:                           "regular file",
		put("group", ca.pem(), 0o664):  "chmod 644",
		put("others", ca.pem(), 0o646): "chmod 644",
		put("empty", nil, 0o644):       "no CA certificate",
		put("text", []byte("not a certificate\n"), 0o644): "no CA certificate",
		put("der", ca.cert.Raw, 0o644):                    "no CA certificate",
		put("leaf", leafPEM, 0o644):                       "no CA certificate",
		put("key", append(ca.pem(), keyPEM...), 0o644):    "never its key",
		put("broken", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("x")}), 0o644): "can't be read",
		put("big", append(ca.pem(), bytes.Repeat([]byte("#\n"), caMaxBytes/2)...), 0o644):             "over 1 MiB",
	} {
		pool, err := ReadCAFile(p)
		if want == "" && (err != nil || pool == nil) || want != "" && (err == nil || pool != nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", filepath.Base(p), err, want)
		}
	}
	for uid, ok := range map[int]bool{0: true, os.Getuid(): true, os.Getuid() + 1: false} {
		if caFileOwner(uid) != ok {
			t.Errorf("a file of uid %d: want %v", uid, ok)
		}
	}
	// Another user's file, through ReadCAFile itself.
	theirs := put("theirs", ca.pem(), 0o644)
	if os.Getuid() == 0 {
		if err := os.Chown(theirs, 12345, -1); err != nil {
			t.Fatal(err)
		}
	} else {
		getuid = func() int { return os.Getuid() + 1 }
	}
	pool, err := ReadCAFile(theirs)
	// Root's is taken whoever we are: it gets as far as what is in the file.
	var st syscall.Stat_t
	if syscall.Stat("/etc/passwd", &st) == nil && st.Uid == 0 {
		if _, err := ReadCAFile("/etc/passwd"); err == nil || !strings.Contains(err.Error(), "no CA certificate") {
			t.Errorf("root's file: %v", err)
		}
	} else {
		t.Log("no file of root's here to read")
	}
	getuid = os.Getuid
	if err == nil || pool != nil || !strings.Contains(err.Error(), "must be yours or root's") {
		t.Errorf("another user's file: %v", err)
	}

	// A server's own certificate beside a CA is not trusted for itself.
	pool, err = ReadCAFile(put("both", append(ca.pem(), leafPEM...), 0o644))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		cert tls.Certificate
		ok   bool
	}{{ca.issue(nil), true}, {leaf, false}} {
		h := hear(t, &tls.Config{Certificates: []tls.Certificate{c.cert}}, nil)
		if _, err := h.client(pool).Take(t.Context(), goodTake); (err == nil) != c.ok || h.token() != c.ok {
			t.Errorf("ok %v: %v", c.ok, err)
		}
	}
}

// A whole round over https.
func TestRoundOverHTTPS(t *testing.T) {
	ca := newCA(t, "plant")
	h := newHarness(t, writes(map[string]string{"units/lift/main.st": "changed"}))
	oneLease(t, h.srv, map[string]string{"units/lift/main.st": "as it was"})
	ended := false
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		st := runnerapi.StatusWorking
		if b.Phase == runnerapi.PhaseWaiting {
			st, ended = runnerapi.StatusEnded, true
		}
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: st, Deadline: time.Now().Add(time.Hour)}
	}
	hs := hear(t, &tls.Config{Certificates: []tls.Certificate{ca.issue(nil)}}, h.srv.ServeHTTP)
	h.runner.Client = hs.client(ca.pool())
	if err := h.run(t, func() bool { return ended && len(h.srv.takes) >= 2 }); err != nil {
		t.Fatal(err)
	}
	h.check(t)
	if len(h.srv.uploads) != 1 {
		t.Fatalf("uploads: %d", len(h.srv.uploads))
	}
	if _, files := readUpload(t, h.srv.uploads[0]); files["units/lift/main.st"] != "changed" {
		t.Errorf("files: %v", files)
	}
}
