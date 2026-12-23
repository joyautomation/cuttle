package main

// A runner on another machine, end to end: a real cuttle serve with its
// runners' listener, a small https proxy in front of it as Caddy or tailscale
// serve would be, and real cuttle runner processes that reach it only there.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// makeCA makes a CA, and a certificate from it for 127.0.0.1.
func makeCA(t *testing.T, name string) (caPEM []byte, server tls.Certificate) {
	t.Helper()
	issue := func(tpl, parent *x509.Certificate, by *ecdsa.PrivateKey) ([]byte, *ecdsa.PrivateKey) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if by == nil {
			by = k
		}
		tpl.NotBefore, tpl.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
		der, err := x509.CreateCertificate(rand.Reader, tpl, parent, k.Public(), by)
		if err != nil {
			t.Fatal(err)
		}
		return der, k
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, caKey := issue(ca, ca, nil)
	leaf, key := issue(&x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "proxy"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, ca, caKey)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), tls.Certificate{Certificate: [][]byte{leaf}, PrivateKey: key}
}

func TestRunnerOverHTTPS(t *testing.T) {
	e := newE2E(t)
	caPEM, cert := makeCA(t, "plant")
	otherPEM, _ := makeCA(t, "other")
	ca, other := filepath.Join(e.tmp, "root.crt"), filepath.Join(e.tmp, "other.crt")
	for p, b := range map[string][]byte{ca: caPEM, other: otherPEM} {
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	none := filepath.Join(e.tmp, "no-certs")
	os.Mkdir(none, 0o700)

	// The proxy listens first: serve must know its address.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	outside, inside := "https://"+l.Addr().String(), "127.0.0.1:"+itoa(freePort(t))
	target, _ := url.Parse("http://" + inside)
	var calls atomic.Int32
	quiet := log.New(io.Discard, "", 0)
	proxy := &httputil.ReverseProxy{ErrorLog: quiet, Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Host = r.In.Host // as Caddy and tailscale serve do
		r.SetXForwarded()
	}}
	ps := &http.Server{ErrorLog: quiet, TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}}, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		proxy.ServeHTTP(w, r)
	})}
	go ps.ServeTLS(l, "", "")
	t.Cleanup(func() { ps.Close() })
	e.serve(nil, "--runner-addr", inside, "--runner-origin", outside)

	script := e.script("agent", agentEdits)
	run := func(name, systemCA string, args ...string) *proc {
		tok := filepath.Join(e.tmp, name+".token")
		if out, err := exec.Command(e.cuttle, "runner-token", "add", "--state", e.state, "--name", name, "--out", tok).CombinedOutput(); err != nil {
			t.Fatalf("runner-token add: %v\n%s", err, out)
		}
		return start(t, name, []string{"SSL_CERT_FILE=" + systemCA, "SSL_CERT_DIR=" + none}, e.cuttle, append([]string{"runner", "--server", outside, "--token-file", tok,
			"--fake-agent", script, "--naut", e.naut, "--state", filepath.Join(e.tmp, name+"-state")}, args...)...)
	}
	stop := func(p *proc) {
		p.cmd.Process.Kill()
		<-p.done
	}

	// Refused, and nothing sent: the proxy's CA is not one the machine
	// trusts, or --server-ca names another in place of the machine's.
	for _, p := range []*proc{run("untrusted", other), run("replaced", ca, "--server-ca", other)} {
		waitFor(t, p.name+" to be refused", 30*time.Second, func() bool { return strings.Contains(p.out.String(), "isn't trusted here") })
		stop(p)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("%d calls came through a connection that must be refused", n)
	}

	// One round by the machine's own CAs, one by --server-ca.
	c, id := e.fileRequest()
	p := run("system-ca", ca)
	acceptedBy(t, c, id, "system-ca")
	stop(p)
	c, id = e.fileText("make the lift slower")
	run("server-ca", other, "--server-ca", ca)
	acceptedBy(t, c, id, "server-ca")
	if calls.Load() == 0 {
		t.Error("the rounds didn't go through the proxy")
	}
}

// Only cuttle runner takes https, and --server-ca only with it.
func TestHTTPSIsForTheRunnerOnly(t *testing.T) {
	const remote = "https://cuttle.example"
	if err := runDevRunner(context.Background(), devRunner{Script: "x", State: "/x/dev-runner", BaseURL: remote}); err == nil || !strings.Contains(err.Error(), "only http on loopback") {
		t.Errorf("the development runner: %v", err)
	}
	var out strings.Builder
	if code := status([]string{"--server", remote, "--token-file", "none"}, io.Discard, &out, newStatusClient()); code != 2 || !strings.Contains(out.String(), "only http on loopback") {
		t.Errorf("cuttle status: %d %s", code, out.String())
	}
	text := filepath.Join(t.TempDir(), "text")
	if err := os.WriteFile(text, []byte("no certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		want string
		args []string
	}{
		{"token file", []string{"--server", remote}},
		{"for an https --server only", []string{"--server", "http://127.0.0.1:1", "--server-ca", text}},
		{"--server-ca", []string{"--server", remote, "--server-ca", ""}},
		{"no CA certificate", []string{"--server", remote, "--server-ca", text}},
	} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		old := os.Stderr
		os.Stderr = w
		code := runRunner(append(c.args, "--fake-agent", "x", "--token-file", filepath.Join(t.TempDir(), "none")))
		os.Stderr = old
		w.Close()
		b, _ := io.ReadAll(r)
		r.Close()
		if code != 2 || !strings.Contains(string(b), c.want) {
			t.Errorf("%v: %d %s, want %q", c.args, code, b, c.want)
		}
	}
}
