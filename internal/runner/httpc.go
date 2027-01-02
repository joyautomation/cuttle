package runner

// The runner's HTTP client: it follows no redirect and takes
// no proxy from the environment, so the token goes only to the --server
// origin: over https with its certificate checked, or over plain http to this
// machine. There is no client-wide timeout: a take waits up to wait_s + 5 s
// and an upload may take minutes; each call sets its own deadline, or gives
// up when nothing moves (watch).

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/joyautomation/reef/internal/pin"
)

// sendBuffer is how much of an upload the system may hold on to: what is in
// there counts as moved, so with megabytes of it the end of an upload over a
// slow link would look silent. It bounds the speed over a long way, to a few
// MB/s at 100 ms: enough for an upload.
const sendBuffer = 256 << 10

const (
	dialTimeout      = 10 * time.Second
	handshakeTimeout = 10 * time.Second
)

// errElsewhere is a plain http connection that would have left this machine.
var errElsewhere = errors.New("plain http is only for this machine, and the name in --server leads to another one: give 127.0.0.1 in its place")

// LocalDialer connects to this machine only, for plain http with a token in
// it. It looks at each address as it is connected to: localhost is only a
// name, and goes where the hosts file or a DNS server says.
func LocalDialer() *net.Dialer {
	return &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second,
		Control: func(_, addr string, _ syscall.RawConn) error {
			if a, err := netip.ParseAddrPort(addr); err != nil || !a.Addr().Unmap().IsLoopback() {
				return errElsewhere
			}
			return nil
		}}
}

// NewHTTPClient trusts the CAs in roots for https, or the system's when it is
// nil. Whatever URL a call has, plain http reaches loopback only and https
// gets its certificate checked: both are decided where the connection is made.
func NewHTTPClient(roots *x509.CertPool) *http.Client {
	return newHTTPClient(func(host string) *tls.Config {
		return &tls.Config{RootCAs: roots, ServerName: host, MinVersion: tls.VersionTLS13}
	}, LocalDialer())
}

// errNotPinned is a plain http call of a client with a pin.
var errNotPinned = errors.New("plain http has no key that a pin could be compared with: --server must be https")

// NewPinnedHTTPClient is NewHTTPClient for the one server that has the pinned key. Its certificate's CA, name and dates
// don't count, and the system's CAs are never asked. Nothing is sent before the key was seen to be the right one, and
// plain http goes nowhere, not even to this machine.
func NewPinnedHTTPClient(p pin.Pin) *http.Client {
	return newHTTPClient(p.TLS, &net.Dialer{Control: func(string, string, syscall.RawConn) error { return errNotPinned }})
}

// newHTTPClient connects with the TLS configuration that secured gives for a host, and with plain for plain http.
func newHTTPClient(secured func(host string) *tls.Config, plain *net.Dialer) *http.Client {
	secure := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy: nil, // never HTTP_PROXY and friends
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dial(ctx, plain, network, addr)
		},
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			c, err := dial(ctx, secure, network, addr)
			if err != nil {
				return nil, err
			}
			// No NextProtos, so HTTP/1.1: on HTTP/2 a heartbeat and an
			// upload that is stuck would share a connection.
			tc := tls.Client(c, secured(host))
			ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
			defer cancel()
			if err := tc.HandshakeContext(ctx); err != nil {
				c.Close()
				return nil, &tlsError{host: host, err: err}
			}
			return tc, nil
		},
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          4,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 0, // the take's long poll answers late by design
		DisableCompression:    true,
		// An upload sends Expect: 100-continue, so a refusal answered before
		// the body is read (lease_lost, no_space) arrives as an answer when
		// the runner talks to Reef itself. A proxy in between may ask for
		// the body anyway and the refusal then come as a reset: that is
		// retried, and the heartbeat says what became of the lease.
		ExpectContinueTimeout: 5 * time.Second,
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func dial(ctx context.Context, d *net.Dialer, network, addr string) (net.Conn, error) {
	c, err := d.DialContext(ctx, network, addr)
	if tc, ok := c.(*net.TCPConn); ok && err == nil {
		tc.SetWriteBuffer(sendBuffer) // best effort
	}
	return c, err
}

// tlsError is an https connection that didn't come about: nothing was sent
// over it. It says what to do about the usual reasons, and quotes nothing of
// the other side's certificate.
type tlsError struct {
	host string
	err  error
}

func (e *tlsError) Unwrap() error { return e.err }

func (e *tlsError) Error() string {
	var (
		invalid x509.CertificateInvalidError
		name    x509.HostnameError
		unknown x509.UnknownAuthorityError
		cert    *tls.CertificateVerificationError
		record  tls.RecordHeaderError
	)
	switch {
	case errors.Is(e.err, pin.ErrOther):
		// A runner has no such flag. The words are for reef serve, which says --report for --server in all of them.
		return "https: what answers at " + e.host + " has another key than --server-pin names, so nothing was sent: is it the right machine, and did it get a new key?"
	case errors.As(e.err, &invalid) && invalid.Reason == x509.Expired:
		s := "https: a certificate of " + e.host + " has expired or is not yet valid"
		if c := invalid.Cert; c != nil {
			s += fmt.Sprintf(" (it holds from %s to %s, and this machine's clock says %s)", stamp(c.NotBefore), stamp(c.NotAfter), stamp(time.Now()))
		}
		return s + ": check this machine's clock, then the proxy's certificate"
	case errors.As(e.err, &name):
		return "https: the certificate is not for " + e.host + ": --server must have the name or address that the certificate has"
	case errors.As(e.err, &unknown):
		return "https: the certificate of " + e.host + " is from a CA that isn't trusted here: give a CA of your own with --server-ca"
	case errors.As(e.err, &cert):
		return "https: the certificate of " + e.host + " isn't valid"
	case errors.As(e.err, &record):
		return "https: what answers at " + e.host + " doesn't speak https on this port"
	case strings.Contains(e.err.Error(), "protocol version"):
		return "https: " + e.host + " doesn't speak TLS 1.3, the oldest version a runner takes"
	}
	return "https: " + e.err.Error()
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

// CheckServer checks --server where only plain http to this machine will do
// (reef status, serve's own runner): an origin, http://host[:port], on
// loopback.
func CheckServer(s string) (*url.URL, error) {
	u, err := origin(s)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" {
		return nil, errors.New("--server: only http on loopback (127.0.0.1 or ::1) here")
	}
	return u, nil
}

// CheckRunnerServer checks reef runner's --server: an https origin on any
// host, or a plain http one on loopback.
func CheckRunnerServer(s string) (*url.URL, error) { return origin(s) }

// dnsName is a host name as a URL has it, in plain letters.
var dnsName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)

// origin is s as scheme://host[:port] and nothing more. No error quotes s,
// which could hold a password.
func origin(s string) (*url.URL, error) {
	bad := errors.New("--server must be https://host[:port], or http://127.0.0.1[:port]")
	s = strings.TrimSuffix(s, "/")
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.User != nil || !strings.EqualFold(s, u.Scheme+"://"+u.Host) {
		return nil, bad
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if ip == nil && !dnsName.MatchString(host) || ip != nil && ip.IsUnspecified() {
		return nil, bad
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != p {
			return nil, bad
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return nil, bad
	}
	if u.Scheme == "http" && host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, errors.New("--server: plain http is only for this machine (127.0.0.1 or ::1), a tailnet address included: use https")
	}
	return u, nil
}

const caMaxBytes = 1 << 20

// ReadCAFile reads --server-ca: the CAs that are trusted for --server, in
// place of the system's. It must be a regular file of ours or root's, not a
// symlink, that no other user can write, and hold PEM certificates only, a
// CA's among them. A certificate that is no CA's is left out: Go would trust
// it as it is.
func ReadCAFile(path string) (*x509.CertPool, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("--server-ca: %s is a symlink: give the file itself", path)
		}
		return nil, fmt.Errorf("--server-ca: %s: %w", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return nil, fmt.Errorf("--server-ca: %w", err)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return nil, fmt.Errorf("--server-ca: %s is not a regular file", path)
	}
	if !caFileOwner(int(st.Uid)) || st.Mode&0o022 != 0 {
		return nil, fmt.Errorf("--server-ca: %s must be yours or root's, and no other user may write to it: run chmod 644 on it", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, caMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("--server-ca: %w", err)
	}
	if len(b) > caMaxBytes {
		return nil, fmt.Errorf("--server-ca: %s is over 1 MiB", path)
	}
	pool, n := x509.NewCertPool(), 0
	for {
		var bl *pem.Block
		if bl, b = pem.Decode(b); bl == nil {
			break
		}
		if bl.Type != "CERTIFICATE" {
			return nil, fmt.Errorf("--server-ca: %s holds something else than certificates: give the CA's certificate only, never its key", path)
		}
		c, err := x509.ParseCertificate(bl.Bytes)
		if err != nil {
			return nil, fmt.Errorf("--server-ca: %s holds a certificate that can't be read", path)
		}
		if c.BasicConstraintsValid && c.IsCA {
			pool.AddCert(c)
			n++
		}
	}
	if n == 0 {
		return nil, fmt.Errorf("--server-ca: %s holds no CA certificate (PEM)", path)
	}
	return pool, nil
}

// caFileOwner says whether a file of uid's can be trusted here.
func caFileOwner(uid int) bool { return uid == 0 || uid == getuid() }

// getuid is a variable so that a test can be another user than a file's.
var getuid = os.Getuid
