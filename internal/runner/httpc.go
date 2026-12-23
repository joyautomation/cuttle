package runner

// The runner's HTTP client: it follows no redirect and takes
// no proxy from the environment, so the token goes only to the --server
// origin. There is no client-wide timeout: a take waits up to wait_s + 5 s
// and an upload may take minutes; each call sets its own deadline, or gives
// up when nothing moves (watch).

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// sendBuffer is how much of an upload the system may hold on to: what is in
// there counts as moved, so with megabytes of it the end of an upload over a
// slow link would look silent. It bounds the speed over a long way, to a few
// MB/s at 100 ms: enough for an upload.
const sendBuffer = 256 << 10

func newHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy: nil, // never HTTP_PROXY and friends
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := dialer.DialContext(ctx, network, addr)
			if tc, ok := c.(*net.TCPConn); ok && err == nil {
				tc.SetWriteBuffer(sendBuffer) // best effort
			}
			return c, err
		},
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          4,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 0, // the take's long poll answers late by design
		DisableCompression:    true,
		// An upload sends Expect: 100-continue, so a refusal answered before
		// the body is read (lease_lost, no_space) arrives as an answer when
		// the runner talks to Cuttle itself. A proxy in between may ask for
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

// CheckServer checks --server: an origin (scheme://host[:port], no path,
// no user info, no query). In phase 1 an http server must be on loopback;
// TLS for remote runners comes in phase 2.
func CheckServer(s string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSuffix(s, "/"))
	if err != nil {
		return nil, fmt.Errorf("--server: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.Path != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("--server must be scheme://host[:port]")
	}
	if u.Scheme == "https" {
		return nil, errors.New("--server: https (a remote runner) comes in phase 2; use http on loopback")
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		if host != "localhost" {
			return nil, errors.New("--server: an http server must be on loopback (127.0.0.1 or ::1)")
		}
	}
	return u, nil
}
