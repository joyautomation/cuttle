package runner

// The six runner routes, as calls. Every call carries the bearer
// and nothing a browser sends (no Origin, no Sec-Fetch-*), so the server's
// structural checks pass. A failure on the network is a *NetError: the
// caller retries it. An answer the server gave is an *APIError, which
// is decided on its code, never on its status alone.

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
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

// foreign reports whether the answer isn't Cuttle's: something in between, a
// proxy most likely, refused the call.
func (e *APIError) foreign() bool { return strings.HasPrefix(e.Code, foreignCode) }

const foreignCode = "http_" // and the status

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
	// Idle is how long an upload or a context download may move no byte
	// before it is given up, to be tried again; default runnerapi.UploadIdle.
	Idle time.Duration

	clock clock
}

// clock turns Cuttle's times into this machine's. The two clocks may be far
// apart, and only the difference between a deadline and Cuttle's own now says
// how long a round has left. It moves deadlines and nothing else.
type clock struct {
	mu   sync.Mutex
	off  time.Duration // Cuttle's clock less this machine's, as last seen
	span time.Duration // the longest a round's deadline can be away
}

const (
	clockNear  = 5 * time.Second // a difference this small is none: Date has whole seconds, and an answer takes a while
	clockApart = time.Minute     // the owner is told of one larger than this
)

// local is Cuttle's deadline by this machine's clock. date is the answer's
// Date header and now is when the answer came. A Date that is missing, or that
// can't belong to the same clock as the deadline beside it, says nothing: the
// last good difference holds, and with none the deadline stays as it is.
func (k *clock) local(deadline time.Time, date string, now time.Time) time.Time {
	if deadline.IsZero() {
		return deadline
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if d, err := http.ParseTime(date); err == nil && k.span > 0 {
		if left := deadline.Sub(d); left > -time.Minute && left < k.span+time.Minute {
			k.off = d.Sub(now)
			if k.off.Abs() < clockNear {
				k.off = 0
			}
		}
	}
	if k.off == 0 {
		return deadline
	}
	// From now, so it holds when this machine's clock is put right meanwhile.
	return now.Add(deadline.Sub(now) - k.off)
}

// offset is how far Cuttle's clock is ahead of this machine's.
func (k *clock) offset() time.Duration {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.off
}

// watch bounds a transfer that has no time limit of its own: a link that went
// silent breaks nothing, so nothing else would end the call.
type watch struct {
	ctx    context.Context // the call's
	cancel context.CancelCauseFunc
	idle   time.Duration
	t      *time.Timer
}

func (c *Client) watch(ctx context.Context) *watch {
	w := &watch{idle: c.Idle}
	if w.idle == 0 {
		w.idle = runnerapi.UploadIdle
	}
	w.ctx, w.cancel = context.WithCancelCause(ctx)
	w.t = time.AfterFunc(w.idle, func() {
		w.cancel(&NetError{Err: fmt.Errorf("nothing moved for %v", w.idle)})
	})
	return w
}

// moved starts the wait again.
func (w *watch) moved() { w.t.Reset(w.idle) }

// pause ends the wait until moved: what follows doesn't wait for the link.
func (w *watch) pause() { w.t.Stop() }

func (w *watch) stop() {
	w.t.Stop()
	w.cancel(nil)
}

// err is what the call's err means: a network error when the watch ended it.
func (w *watch) err(err error) error {
	var silent *NetError
	var a *APIError
	if err != nil && !errors.As(err, &a) && errors.As(context.Cause(w.ctx), &silent) {
		return silent
	}
	return err
}

// reader is r, with every byte noted.
func (w *watch) reader(r io.Reader) io.Reader { return &watchedReader{r, w} }

type watchedReader struct {
	r io.Reader
	w *watch
}

func (r *watchedReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.w.moved()
	}
	return n, err
}

// waits is r, watched only while a read of it waits: what the caller does with
// the bytes, a write to a busy disk say, takes the time it takes.
func (w *watch) waits(r io.Reader) io.Reader { return &waitingReader{r, w} }

type waitingReader struct {
	r io.Reader
	w *watch
}

func (r *waitingReader) Read(p []byte) (int, error) {
	r.w.moved()
	defer r.w.pause()
	return r.r.Read(p)
}

// NewClient returns a client with the runner's HTTP rules. Over https it
// trusts the CAs in roots, or the system's when roots is nil.
func NewClient(server *url.URL, token string, roots *x509.CertPool) *Client {
	return &Client{Server: server, Token: token, HTTP: newHTTPClient(roots)}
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
		// The link may be gone for every connection kept open: the next call
		// makes a new one, rather than wait out each of them in turn.
		c.HTTP.CloseIdleConnections()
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
		if resp.StatusCode >= 500 && resp.StatusCode != http.StatusInsufficientStorage ||
			resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests {
			// A proxy's or a crashed server's answer: retry like the network.
			return nil, &NetError{Err: fmt.Errorf("%s", resp.Status)}
		}
		return nil, &APIError{Status: resp.StatusCode, Code: foreignCode + strconv.Itoa(resp.StatusCode), Message: resp.Status}
	}
	e := eb.Error
	return nil, &APIError{Status: resp.StatusCode, Code: e.Code, Message: e.Message, Reason: string(e.Reason), Want: e.Want, Detail: e.Detail, RoundEnded: e.RoundEnded}
}

// answer is what a caller of postJSON may want beside the body.
type answer struct {
	status int
	date   string    // its Date header
	at     time.Time // when it came
}

func (c *Client) postJSON(ctx context.Context, path string, in, out any) (answer, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return answer{}, err
	}
	resp, err := c.do(ctx, http.MethodPost, path, bytes.NewReader(b), int64(len(b)), runnerapi.ContentJSON, nil)
	if err != nil {
		return answer{}, err
	}
	defer resp.Body.Close()
	a := answer{status: resp.StatusCode, date: resp.Header.Get("Date"), at: time.Now()}
	if out != nil && resp.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
			return a, &NetError{Err: fmt.Errorf("decode the answer: %w", err)}
		}
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return a, nil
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

// Take waits up to wait_s for a lease. It returns nil, nil on 204. The
// lease's deadline is by this machine's clock.
func (c *Client) Take(ctx context.Context, body runnerapi.TakeBody) (*runnerapi.Lease, error) {
	if err := check(body.Validate()); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, body.Wait()+runnerapi.AnswerSlack+10*time.Second)
	defer cancel()
	var l runnerapi.Lease
	a, err := c.postJSON(ctx, runnerapi.TakePath(), body, &l)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, &NetError{Err: errors.New("the take's answer didn't come in time")}
		}
		return nil, err
	}
	if a.status == http.StatusNoContent {
		return nil, nil
	}
	if !runnerapi.ValidLease(l.Lease) || l.Round < 1 {
		return nil, &NetError{Err: errors.New("the take's answer holds no lease")}
	}
	c.clock.mu.Lock()
	c.clock.span = 0
	if l.TimeoutS > 0 {
		c.clock.span = time.Duration(l.TimeoutS)*time.Second + runnerapi.DeadlineSlack
	}
	c.clock.mu.Unlock()
	l.Deadline = c.clock.local(l.Deadline, a.date, a.at)
	return &l, nil
}

// Heartbeat keeps the lease. The answer's deadline is by this machine's clock.
func (c *Client) Heartbeat(ctx context.Context, lease string, body runnerapi.HeartbeatBody) (*runnerapi.HeartbeatAnswer, error) {
	if err := check(body.Validate()); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var r runnerapi.HeartbeatAnswer
	a, err := c.postJSON(ctx, runnerapi.HeartbeatPath(lease), body, &r)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, &NetError{Err: err}
		}
		return nil, err
	}
	if !r.Status.Valid() {
		// A proxy's own 200, say: it kept no lease.
		return nil, &NetError{Err: errors.New("the heartbeat's answer holds no status")}
	}
	r.Deadline = c.clock.local(r.Deadline, a.date, a.at)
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

// Context downloads the round's context.tar into dst (created, 0600). One
// that goes silent is a network error.
func (c *Client) Context(ctx context.Context, lease string, n int, dst string) error {
	w := c.watch(ctx)
	defer w.stop()
	resp, err := c.do(w.ctx, http.MethodGet, runnerapi.ContextPath(lease, n), nil, 0, "", nil)
	if err != nil {
		return w.err(err)
	}
	defer resp.Body.Close()
	w.pause()
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, io.LimitReader(w.waits(resp.Body), ctxMaxBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if IsNet(w.err(err)) {
			return w.err(err)
		}
		return &NetError{Err: err}
	}
	return nil
}

// Upload sends the archive file at path exactly as it is: a retry sends
// the same bytes. gzipped marks it Content-Encoding: gzip. One that goes
// silent, or whose answer doesn't come, is a network error.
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
	w := c.watch(ctx)
	defer w.stop()
	resp, err := c.do(w.ctx, http.MethodPut, runnerapi.UploadPath(lease, n), w.reader(f), fi.Size(), runnerapi.ContentTar, hdr)
	if err != nil {
		return w.err(err)
	}
	defer resp.Body.Close()
	w.moved()
	var ok runnerapi.UploadAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&ok); err != nil || ok.Status != runnerapi.UploadAccepted {
		return &NetError{Err: fmt.Errorf("the upload's answer isn't accepted (%v)", err)}
	}
	return nil
}
