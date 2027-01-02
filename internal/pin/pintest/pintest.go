// Package pintest has https servers on this machine for tests of a pin: with any key and certificate, and a count of what
// arrives.
package pintest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/pin"
)

// Key is a server's key.
type Key struct{ *ecdsa.PrivateKey }

func NewKey(t testing.TB) Key {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return Key{k}
}

// Cert is a certificate for 127.0.0.1 and this hour, changed by edit: signed by ca, or by k itself when ca is nil.
func (k Key) Cert(t testing.TB, ca *CA, edit func(*x509.Certificate)) tls.Certificate {
	t.Helper()
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if edit != nil {
		edit(tpl)
	}
	parent, signer := tpl, k
	if ca != nil {
		parent, signer = ca.Cert, ca.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, parent, k.Public(), signer.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k.PrivateKey}
}

// Pin is k's pin.
func (k Key) Pin(t testing.TB) pin.Pin {
	t.Helper()
	c, err := x509.ParseCertificate(k.Cert(t, nil, nil).Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return pin.Of(c)
}

// CA is one made for a test.
type CA struct {
	Cert *x509.Certificate
	key  Key
}

func NewCA(t testing.TB) *CA { t.Helper(); return NewKey(t).CA(t) }

// CA is one with the key k.
func (k Key) CA(t testing.TB) *CA {
	t.Helper()
	c, err := x509.ParseCertificate(k.Cert(t, nil, func(c *x509.Certificate) {
		c.IsCA, c.BasicConstraintsValid, c.KeyUsage, c.ExtKeyUsage, c.IPAddresses = true, true, x509.KeyUsageCertSign, nil, nil
	}).Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return &CA{Cert: c, key: k}
}

func (ca *CA) Pool() *x509.CertPool { p := x509.NewCertPool(); p.AddCert(ca.Cert); return p }

func (ca *CA) PEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Cert.Raw})
}

// Server counts what arrives.
type Server struct {
	*httptest.Server
	Conns, Requests, Tokens atomic.Int32 // Tokens: the requests with an Authorization header
	mu                      sync.Mutex
	cert                    tls.Certificate
}

// Serve is a server with cert, over plain http for none, and TLS up to most (0 for the newest). f answers, or 204 for nil.
func Serve(t testing.TB, cert *tls.Certificate, most uint16, f http.HandlerFunc) *Server {
	t.Helper()
	s := &Server{}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Requests.Add(1)
		if r.Header.Get("Authorization") != "" {
			s.Tokens.Add(1)
		}
		if f == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		f(w, r)
	}))
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	hook := func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			s.Conns.Add(1)
		}
	}
	s.Config.ConnState = hook
	if cert == nil {
		s.Start()
	} else {
		s.cert = *cert
		s.TLS = &tls.Config{MaxVersion: most, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return &tls.Config{MaxVersion: most, Certificates: []tls.Certificate{s.cert}}, nil
		}, Certificates: []tls.Certificate{*cert}}
		s.StartTLS()
	}
	t.Cleanup(s.Close)
	return s
}

// Change gives the server another certificate from the next connection on, and ends those that are there.
func (s *Server) Change(cert tls.Certificate) {
	s.mu.Lock()
	s.cert = cert
	s.mu.Unlock()
	s.CloseClientConnections()
}
