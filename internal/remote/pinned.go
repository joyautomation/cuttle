package remote

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/joyautomation/reef/internal/pin"
)

// A git server that is known by its key (Config.Pin). Git is told the pin and, as the pin takes the place of the CA and of
// the name, to look at neither. The two are set together and nowhere else, so that none is ever there without the other.

// pinArgs is empty without a pin.
func (r *Remote) pinArgs() []string {
	if r.cfg.Pin == nil {
		return nil
	}
	return []string{"-c", "http.pinnedPubkey=" + r.cfg.Pin.String(), "-c", "http.sslVerify=false", "-c", "http.sslVersion=tlsv1.3", "-c", "http.proxy="}
}

// apart gives, for a call with a pin, git's arguments for a repo of Reef's own making, with the refs of the real one. A
// setting of a repo that names an address (http.<url>.pinnedPubkey, remote.<url>.proxy, url.<base>.insteadOf) beats one
// of the command line that names none, so the config of the real repo isn't read at all. Git's writes of refs go through
// to the real repo, and where its objects are is in the environment as for every call. done removes what was made.
// Without a pin there is nothing to do, and no argument.
func (r *Remote) apart(ctx context.Context) (at []string, done func(), err error) {
	if r.cfg.Pin == nil {
		return nil, func() {}, nil
	}
	dir, err := r.scratchRepo(ctx)
	if err != nil {
		return nil, nil, err
	}
	done = func() { os.RemoveAll(dir) } // it follows no link
	if err := os.RemoveAll(filepath.Join(dir, "refs")); err != nil {
		done()
		return nil, nil, err
	}
	for _, name := range []string{"refs", "packed-refs"} {
		real, err := filepath.Abs(filepath.Join(r.cfg.GitDir, name))
		if err == nil {
			if _, serr := os.Stat(real); name == "packed-refs" && errors.Is(serr, os.ErrNotExist) {
				continue
			}
			err = os.Symlink(real, filepath.Join(dir, name))
		}
		if err != nil {
			done()
			return nil, nil, err
		}
	}
	return []string{"--git-dir=" + dir}, done, nil
}

const pinTryTime = 30 * time.Second

// keepsPins tries whether this machine's git, with the TLS library that it was built with, refuses a server with another
// key than the pinned one, takes the right one, and takes no TLS before 1.3. Nothing that git says of itself tells that
// for certain, and one that passes over a pin would check nothing at all. It asks a server of Reef's own on this machine,
// with the same arguments as any other call, and counts what arrives.
func (r *Remote) keepsPins(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, pinTryTime)
	defer cancel()
	cert, right, err := newPinned()
	if err != nil {
		return err
	}
	wrong := right
	wrong[0] ^= 1
	const why = "--follow-pin: this machine's git can't be held to a pin, so Reef doesn't start: "
	for _, c := range []struct {
		pin   pin.Pin
		max   uint16
		takes bool
		fault string
	}{
		{right, tls.VersionTLS13, true, "it doesn't reach a server that has the pinned key, over TLS 1.3"},
		{wrong, tls.VersionTLS13, false, "it talks to a server with another key"},
		{right, tls.VersionTLS12, false, "it takes TLS 1.2 when told to take 1.3 only"},
	} {
		conns, requests, said, err := r.try(ctx, cert, c.pin, c.max)
		switch {
		case ctx.Err() != nil:
			return errors.New(why + "the try of it took too long, or was stopped")
		case err != nil:
			return errors.New(why + err.Error())
		case conns == 0: // then no request says nothing
			return errors.New(why + "the try didn't reach Reef's own server on this machine: " + oneLine(said))
		case c.takes != (requests > 0):
			if c.takes {
				return errors.New(why + c.fault + ": " + oneLine(said))
			}
			return errors.New(why + c.fault)
		}
	}
	return nil
}

// try has git ask a server on this machine, which has cert and TLS up to most, for its refs. said is git's error.
func (r *Remote) try(ctx context.Context, cert tls.Certificate, p pin.Pin, most uint16) (conns, requests int32, said string, err error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, 0, "", err
	}
	var came, asked atomic.Int32
	srv := &http.Server{ErrorLog: log.New(io.Discard, "", 0), ReadHeaderTimeout: pinTryTime,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, MaxVersion: most},
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateNew {
				came.Add(1)
			}
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			asked.Add(1)
			w.WriteHeader(http.StatusNotFound)
		})}
	ended := make(chan struct{})
	go func() { srv.ServeTLS(ln, "", ""); close(ended) }()
	defer func() { srv.Close(); <-ended }()

	t := *r
	t.url = &url.URL{Scheme: "https", Host: ln.Addr().String(), Path: "/try.git"}
	t.host, t.cfg.URL, t.cfg.Pin = t.url.Host, t.url.String(), &p
	t.cfg.TokenFile = "" // nothing here asks for it, and then there is none to give
	t.looked = new(atomic.Bool)
	if _, err := t.lsRemote(ctx, mainRef); err != nil {
		said = err.Error()
	}
	return came.Load(), asked.Load(), said, nil
}

// newPinned makes a key, a certificate that only a pin can vouch for, and the pin.
func newPinned() (tls.Certificate, pin.Pin, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, pin.Pin{}, err
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, k.Public(), k)
	if err != nil {
		return tls.Certificate{}, pin.Pin{}, err
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, pin.Pin{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, pin.Of(c), nil
}
