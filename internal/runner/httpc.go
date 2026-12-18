package runner

// The runner's HTTP client: it follows no redirect and takes
// no proxy from the environment, so the token goes only to the --server
// origin. There is no client-wide timeout: a take waits up to wait_s + 5 s
// and an upload may take minutes; each call sets its own deadline.

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func newHTTPClient() *http.Client {
	tr := &http.Transport{
		Proxy: nil, // never HTTP_PROXY and friends
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          4,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 0, // the take's long poll answers late by design
		DisableCompression:    true,
		// An upload sends Expect: 100-continue, so a refusal answered before
		// the body is read (lease_lost, no_space) arrives as an answer, not
		// as a connection reset mid-write.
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
