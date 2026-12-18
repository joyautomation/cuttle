package runner

// The six runner routes, as calls. Every call carries the bearer
// and nothing a browser sends (no Origin, no Sec-Fetch-*), so the server's
// structural checks pass. A failure on the network is a *NetError: the
// caller retries it. An answer the server gave is an *APIError, which
// is decided on its code, never on its status alone.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

// APIError is an error answer from the server.
type APIError struct {
	Status     int
	Code       string
	Message    string
	Reason     string // lease_lost
	Want       string // version_mismatch
	Detail     string // bad_upload, too_large
	RoundEnded bool
}

func (e *APIError) Error() string {
	s := fmt.Sprintf("server: %d %s", e.Status, e.Code)
	if e.Message != "" {
		s += ": " + e.Message
	}
	if e.Reason != "" {
		s += " (" + e.Reason + ")"
	}
	if e.Detail != "" {
		s += ": " + e.Detail
	}
	return s
}

// NetError is a call that didn't get an answer (or not a whole one).
type NetError struct{ Err error }

func (e *NetError) Error() string { return "network: " + e.Err.Error() }
func (e *NetError) Unwrap() error { return e.Err }

// IsCode reports whether err is an API answer with this code.
func IsCode(err error, code string) bool {
	var a *APIError
	return errors.As(err, &a) && a.Code == code
}

// IsNet reports whether err is a network failure, to retry.
func IsNet(err error) bool {
	var n *NetError
	return errors.As(err, &n)
}

// Client calls one server with one token.
type Client struct {
	Server *url.URL
	Token  string
	HTTP   *http.Client
	// Header is added to every call (tests only: a browser header).
	Header http.Header
}

// NewClient returns a client with the runner's HTTP rules.
func NewClient(server *url.URL, token string) *Client {
	return &Client{Server: server, Token: token, HTTP: newHTTPClient()}
}

func (c *Client) url(path string) string {
	u := *c.Server
	u.Path = path
	return u.String()
}

// do makes one call. body may be nil. It returns the response with its
// body open for a 2xx; any other status is read into an *APIError.
func (c *Client) do(ctx context.Context, method, path string, body io.Reader, size int64, ctype string, hdr http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.url(path), body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "application/json")
	maps.Copy(req.Header, c.Header)
	maps.Copy(req.Header, hdr)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &NetError{Err: err}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, &NetError{Err: err}
	}
	var eb runnerapi.ErrorBody
	if json.Unmarshal(b, &eb) != nil || eb.Error.Code == "" {
		if resp.StatusCode >= 500 && resp.StatusCode != http.StatusInsufficientStorage {
			// A proxy's or a crashed server's answer: retry like the network.
			return nil, &NetError{Err: fmt.Errorf("%s", resp.Status)}
		}
		return nil, &APIError{Status: resp.StatusCode, Code: "http_" + strconv.Itoa(resp.StatusCode), Message: resp.Status}
	}
	e := eb.Error
	return nil, &APIError{Status: resp.StatusCode, Code: e.Code, Message: e.Message, Reason: string(e.Reason), Want: e.Want, Detail: e.Detail, RoundEnded: e.RoundEnded}
}

func (c *Client) postJSON(ctx context.Context, path string, in, out any) (int, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return 0, err
	}
	resp, err := c.do(ctx, http.MethodPost, path, bytes.NewReader(b), int64(len(b)), runnerapi.ContentJSON, nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
			return resp.StatusCode, &NetError{Err: fmt.Errorf("decode the answer: %w", err)}
		}
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, nil
}

// BodyError is a body the runner itself got wrong, refused before it is
// sent: runnerapi's validators run on both ends. Retrying can't help.
type BodyError struct{ Err error }

func (e *BodyError) Error() string { return "the runner's own body is invalid: " + e.Err.Error() }
func (e *BodyError) Unwrap() error { return e.Err }

func check(err error) error {
	if err != nil {
		return &BodyError{Err: err}
	}
	return nil
}

// Take waits up to wait_s for a lease. It returns nil, nil on 204.
func (c *Client) Take(ctx context.Context, body runnerapi.TakeBody) (*runnerapi.Lease, error) {
	if err := check(body.Validate()); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, body.Wait()+runnerapi.AnswerSlack+10*time.Second)
	defer cancel()
	var l runnerapi.Lease
	st, err := c.postJSON(ctx, runnerapi.TakePath(), body, &l)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, &NetError{Err: errors.New("the take's answer didn't come in time")}
		}
		return nil, err
	}
	if st == http.StatusNoContent {
		return nil, nil
	}
	if !runnerapi.ValidLease(l.Lease) || l.Round < 1 {
		return nil, &NetError{Err: errors.New("the take's answer holds no lease")}
	}
	return &l, nil
}

// Heartbeat keeps the lease.
func (c *Client) Heartbeat(ctx context.Context, lease string, body runnerapi.HeartbeatBody) (*runnerapi.HeartbeatAnswer, error) {
	if err := check(body.Validate()); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var r runnerapi.HeartbeatAnswer
	if _, err := c.postJSON(ctx, runnerapi.HeartbeatPath(lease), body, &r); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, &NetError{Err: err}
		}
		return nil, err
	}
	return &r, nil
}

// Release gives the lease back.
func (c *Client) Release(ctx context.Context, lease string, body runnerapi.ReleaseBody) error {
	if err := check(body.Validate()); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := c.postJSON(ctx, runnerapi.ReleasePath(lease), body, nil)
	return err
}

// Events sends a batch of the agent's events.
func (c *Client) Events(ctx context.Context, lease string, n int, evs []runnerapi.Event) error {
	if err := check(runnerapi.ValidateEvents(evs)); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_, err := c.postJSON(ctx, runnerapi.EventsPath(lease, n), evs, nil)
	if errors.Is(err, context.DeadlineExceeded) {
		return &NetError{Err: err}
	}
	return err
}

// Context downloads the round's context.tar into dst (created, 0600).
func (c *Client) Context(ctx context.Context, lease string, n int, dst string) error {
	resp, err := c.do(ctx, http.MethodGet, runnerapi.ContextPath(lease, n), nil, 0, "", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, io.LimitReader(resp.Body, ctxMaxBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return &NetError{Err: err}
	}
	return nil
}

// Upload sends the archive file at path exactly as it is: a retry sends
// the same bytes. gzipped marks it Content-Encoding: gzip.
func (c *Client) Upload(ctx context.Context, lease string, n int, path string, gzipped bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	hdr := http.Header{"Expect": {"100-continue"}}
	if gzipped {
		hdr.Set("Content-Encoding", runnerapi.EncodingGzip)
	}
	resp, err := c.do(ctx, http.MethodPut, runnerapi.UploadPath(lease, n), f, fi.Size(), runnerapi.ContentTar, hdr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var ok runnerapi.UploadAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&ok); err != nil || ok.Status != runnerapi.UploadAccepted {
		return &NetError{Err: fmt.Errorf("the upload's answer isn't accepted (%v)", err)}
	}
	return nil
}
