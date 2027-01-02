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
	"regexp"
	"strings"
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
		return nil, nil, errors.New(madeRe.ReplaceAllString(err.Error(), "look"))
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

// madeRe is the name that a small repo got for one call. An error that says the same each time has to read the same, as the log gets
// each text once.
var madeRe = regexp.MustCompile(`look-[0-9]+`)

// tryRe is the same for what a try has of its own: the port, which curl writes in two ways, and how long it took.
var tryRe = regexp.MustCompile(`(127\.0\.0\.1)(?::| port )[0-9]+| after [0-9]+ (?:ms|milliseconds)`)

const (
	pinTryTime = 30 * time.Second
	// pinAgain is the least time between a try that failed and the next one.
	pinAgain = 5 * time.Second
)

// pinTry is whether this machine's git was seen to keep to a pin, since Reef's start. Copies of a Remote share it.
type pinTry struct {
	turn  chan struct{} // has room for one: whoever put something in has the rest
	ok    bool
	err   error     // of the last try
	ended time.Time // it did
}

func newPinTry() *pinTry { return &pinTry{turn: make(chan struct{}, 1)} }

// passed is nil once a try has passed. Until then it has one made, or gives the error of one that has just failed. One that was cut
// off with ctx says nothing of git, and doesn't count. Who waits for another's try waits no longer than its own ctx. Without a pin
// (p is nil) there is nothing to try.
func (p *pinTry) passed(ctx context.Context, try func(context.Context) error) error {
	if p == nil {
		return nil
	}
	select {
	case p.turn <- struct{}{}:
		defer func() { <-p.turn }()
	case <-ctx.Done():
		return errors.New("--follow-pin: the git server isn't asked, as Reef is still trying whether this machine's git keeps to a pin")
	}
	if p.ok || p.err != nil && time.Since(p.ended) < pinAgain {
		return p.err
	}
	err := try(ctx)
	if err != nil && ctx.Err() != nil {
		return err
	}
	p.ok, p.err, p.ended = err == nil, err, time.Now()
	return err
}

// keepsPins tries whether this machine's git, with the TLS library that it was built with, refuses a server with another
// key than the pinned one, takes the right one, and takes no TLS before 1.3. Nothing that git says of itself tells that
// for certain, and one that passes over a pin would check nothing at all. It asks a server of Reef's own on this machine,
// with the same arguments as any other call, and counts what arrives.
func (r *Remote) keepsPins(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, pinTryTime)
	defer cancel()
	// Of a fault that isn't git's way with a pin, such as a repo that is broken or a disk that is full.
	untried := func(why string) error {
		return errors.New("--follow-pin: the git server isn't asked, as Reef couldn't try first whether this machine's git keeps to a pin: " + why)
	}
	cert, right, err := newPinned()
	if err != nil {
		return untried(err.Error())
	}
	wrong := right
	wrong[0] ^= 1
	const why = "--follow-pin: this machine's git can't be held to a pin, so the git server isn't asked: "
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
		conns, requests, refused, said, err := r.try(ctx, cert, c.pin, c.max)
		switch {
		case ctx.Err() != nil:
			return untried("it took too long, or was stopped")
		case err != nil:
			return untried(err.Error())
		case conns == 0: // then no request says nothing
			return untried(oneLine(said))
		case c.takes != (requests > 0):
			if c.takes {
				return errors.New(why + c.fault + ": " + oneLine(said))
			}
			return errors.New(why + c.fault)
		case !c.takes && !refused: // something else ended it before it could ask
			return untried("git didn't refuse a server that it has to refuse, but ended in another way: " + oneLine(said))
		}
	}
	return nil
}

// try has git ask a server on this machine, which has cert and TLS up to most, for its refs. said is git's error.
// refused is whether git ended by itself and says that it couldn't get to the server. The exit code alone doesn't tell: it is 128 also
// when git's https helper was killed.
func (r *Remote) try(ctx context.Context, cert tls.Certificate, p pin.Pin, most uint16) (conns, requests int32, refused bool, said string, err error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, 0, false, "", err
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
	t.cfg.TokenFile = ""                     // nothing here asks for it, and then there is none to give
	t.looked, t.pins = new(atomic.Bool), nil // this is the try
	if _, err := t.lsRemote(ctx, mainRef); err != nil {
		said = tryRe.ReplaceAllString(err.Error(), "$1")
		var ge *gitErr
		refused = errors.As(err, &ge) && ge.code > 0 && !ge.own && strings.Contains(said, "fatal: unable to access ")
	}
	return came.Load(), asked.Load(), refused, said, nil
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
