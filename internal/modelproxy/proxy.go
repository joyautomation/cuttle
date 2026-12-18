// Package modelproxy is the model proxy: the only way out of the
// agent sandbox. The agent's CLI talks plain HTTP to a forward inside the
// sandbox, which reaches a unix socket this package listens on. The proxy
// sends allowed requests on to a fixed upstream over verified TLS, with the
// real API key in place of the dummy the CLI holds, and meters what each
// response costs. The key never enters the sandbox.
package modelproxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/joyautomation/cuttle/internal/budget"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// DefaultUpstream is the only upstream in production.
const DefaultUpstream = "https://api.anthropic.com"

// MaxBody caps a request body. MaxResponse caps a non-streamed response,
// which the proxy reads whole before passing it on.
const (
	MaxBody     = 32 << 20
	MaxResponse = 64 << 20
)

// MaxInFlight caps a session's requests in flight (count_tokens too);
// more wait, before their bodies are read. MaxConns caps the session's
// connections.
const (
	MaxInFlight = 4
	MaxConns    = 16
	maxRefused  = 100 // Refused keeps this many lines, then counts
	maxLine     = 800 // the most bytes of a Refused line
)

// A session whose upstream calls keep failing (a non-2xx response, or an
// error event before message_start) stops sending: after MaxFailStreak in
// a row, or MaxFailures in all, every request is refused, so a 429 storm
// can't burn the key's rate limit. message_start ends a streak.
const (
	MaxFailStreak = 20
	MaxFailures   = 100
)

// DrainTimeout is how long the proxy keeps reading an upstream response
// for its usage after the agent has gone. Past it, or when the session
// closes, the request is charged its whole reservation.
const DrainTimeout = 30 * time.Second

// CloseGrace is how long Close lets requests in flight finish on their own
// before it cuts them off.
const CloseGrace = 5 * time.Second

// paths the proxy forwards; everything else is refused. count_tokens is
// free and not metered, but takes a slot and is refused once the budget
// is spent.
var paths = map[string]bool{
	"/v1/messages":              true,
	"/v1/messages/count_tokens": true,
}

// queries is every query string the proxy passes: the CLI sends beta=true.
var queries = map[string]bool{"": true, "beta=true": true}

// request headers passed upstream; the rest (auth, cookies, anything the
// agent made up) are dropped. Anthropic-Beta is passed only once checked.
var passHeaders = []string{"Content-Type", "Accept", "Anthropic-Version", "User-Agent"}

// response headers passed back.
var backHeaders = []string{"Content-Type", "Request-Id", "Retry-After", "Anthropic-Organization-Id"}

// Proxy holds the key and opens one Session per agent run.
type Proxy struct {
	key      string
	upstream *url.URL
	client   *http.Client
	Logf     func(format string, args ...any)

	drainTimeout, closeGrace time.Duration // DrainTimeout, CloseGrace; tests shorten them
}

// Secrets are the values a caller must redact from what it logs or sends:
// the API key.
func (p *Proxy) Secrets() []string { return []string{p.key} }

// New reads the API key from keyFile, which must be a regular file of
// ours that no group or other user can read (mode 0600 or stricter).
func New(keyFile string) (*Proxy, error) {
	f, err := os.Open(keyFile)
	if err != nil {
		return nil, fmt.Errorf("modelproxy: key file: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	st, _ := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 || st == nil || int(st.Uid) != os.Getuid() {
		return nil, fmt.Errorf("modelproxy: key file %s must be a regular file of ours with mode 0600", keyFile)
	}
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(string(b))
	if key == "" || strings.ContainsAny(key, " \t\r\n") {
		return nil, errors.New("modelproxy: the key file holds no single key")
	}
	return newProxy(key, DefaultUpstream, nil)
}

// NewForTest is New with a stub upstream and the CA that signs it, for
// other packages' tests (the adapter's). It refuses to run outside a test
// binary: production always uses New, whose upstream is fixed.
func NewForTest(key, upstream string, roots *x509.CertPool) (*Proxy, error) {
	if !testing.Testing() {
		return nil, errors.New("modelproxy: NewForTest outside a test")
	}
	return newProxy(key, upstream, &tls.Config{RootCAs: roots})
}

// newProxy is New with the upstream and its TLS settings open, for tests.
func newProxy(key, upstream string, tlsConfig *tls.Config) (*Proxy, error) {
	u, err := url.Parse(upstream)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" {
		return nil, fmt.Errorf("modelproxy: upstream %q must be https://host", upstream)
	}
	if tlsConfig == nil {
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	tr := &http.Transport{
		Proxy:                 nil, // never an environment proxy
		TLSClientConfig:       tlsConfig,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 10 * time.Minute,
		IdleConnTimeout:       90 * time.Second,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
	}
	return &Proxy{key: key, upstream: u, drainTimeout: DrainTimeout, closeGrace: CloseGrace, client: &http.Client{Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (p *Proxy) logf(format string, args ...any) {
	if p.Logf != nil {
		p.Logf(format, args...)
	} else {
		log.Printf(format, args...)
	}
}

// Options configures one Session.
type Options struct {
	// BudgetUSD is what the run may spend. A request is sent only if its
	// reservation (see Session) fits in what is left.
	BudgetUSD float64
	// OnSpend, if set, is called with the session's running total in
	// micro-dollars each time it rises (never with a reservation that
	// might come back down). The builder saves it as it goes, so a run cut
	// off by a restart still counts toward the request's cap.
	OnSpend func(totalMicroUSD int64)
	// Ledger is the instance's daily ledger, shared by every session. Each
	// reservation is also held in it, atomically, so rounds running at
	// once can't each spend the whole of what is left of the day. Nil only
	// in tests that don't meter a day.
	Ledger *budget.Ledger
}

// Session is one agent run's socket and meter.
//
// The meter counts in micro-dollars, rounding each charge up. Before a
// /v1/messages request goes upstream it reserves what the request could
// cost: the input estimate (inputEstimate, priced as a cache write) and
// max_tokens of output, at the model's prices. Only streamed requests
// are sent: a stream's message_start reports the input before anything
// else, where a non-streamed reply reports nothing until it ends. The reservations in flight count against the budget, so the
// requests in flight can't overshoot it together; a request that doesn't
// fit waits for one in flight to settle, and is refused once none is left
// to. The response's usage is charged as it arrives (message_start's
// input, message_delta's output). A response that ends with its final
// usage settles at that; one that ends without it (cut off, timed out,
// closed) is charged the most it could have cost: its input, and
// max_tokens of output; one that never started, its whole reservation.
// When the agent goes away mid-response, the proxy
// keeps reading it from upstream, for at most DrainTimeout, to learn the
// real usage. A non-2xx response, an error event before message_start, or
// a failure before the request was written carries no usage and costs
// nothing: its reservation is released. A failure after it was written is
// charged the reservation.
type Session struct {
	// Socket is the unix socket to forward to (sandbox.Forward, Out). It
	// lives in a fresh 0700 directory of its own.
	Socket string

	p      *Proxy
	opt    Options
	budget int64 // micro-dollars
	dir    string
	srv    *http.Server
	ln     *limitListener
	slots  chan struct{}
	ctx    context.Context // cancelled by Close: cuts every upstream request
	cancel context.CancelFunc
	once   sync.Once

	mu          sync.Mutex
	spent       int64 // micro-dollars charged
	held        int64 // micro-dollars reserved and not yet charged
	settled     chan struct{}
	over        bool
	inflight    int
	refused     []string
	refusedMore int
	failStreak  int // upstream failures since the last message_start
	failures    int
	failed      bool   // the failure cap was reached
	capLine     string // and why: kept apart from refused, never dropped
}

// Open starts a Session.
func (p *Proxy) Open(opt Options) (*Session, error) {
	dir, err := os.MkdirTemp("", "cuttle-mp-")
	if err != nil {
		return nil, err
	}
	sock := filepath.Join(dir, "m.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Session{Socket: sock, p: p, opt: opt, budget: microUSD(opt.BudgetUSD), dir: dir,
		ln: newLimitListener(ln, MaxConns), slots: make(chan struct{}, MaxInFlight),
		ctx: ctx, cancel: cancel, settled: make(chan struct{})}
	s.srv = &http.Server{Handler: s, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	go s.srv.Serve(s.ln)
	return s, nil
}

// Close stops the session's listener and closes its connections, lets the
// requests in flight finish for up to CloseGrace, then cuts off the rest
// (each charged its whole reservation) and waits for them. After Close,
// Spent is the run's final cost. Close may be called more than once.
func (s *Session) Close() error {
	var err error
	s.once.Do(func() {
		err = s.srv.Close()
		s.waitIdle(s.p.closeGrace)
		s.cancel()
		s.waitIdle(10 * time.Second)
		os.RemoveAll(s.dir)
	})
	return err
}

func (s *Session) waitIdle(d time.Duration) {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		n := s.inflight
		s.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Refused lists what the session refused, one line each: the failure
// cap first if it was reached, then the first maxRefused, then a count
// of the rest.
func (s *Session) Refused() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	if s.capLine != "" {
		out = append(out, s.capLine)
	}
	out = append(out, s.refused...)
	if s.refusedMore > 0 {
		out = append(out, fmt.Sprintf("and %d more", s.refusedMore))
	}
	return out
}

func (s *Session) refuse(w http.ResponseWriter, r *http.Request, status int, typ, msg string) {
	// %q: the path is the agent's, and must not forge a log line. Each
	// part is clipped: the line names what was refused.
	line := fmt.Sprintf("%q %q: %s", clip(r.Method, 32), clip(r.URL.Path, clipLen), msg)
	// %q can quote a byte as four: the whole line is cut too.
	line = clip(line, maxLine-len("…"))
	s.note(line)
	apiError(w, status, typ, msg)
}

// note keeps a line in Refused and logs it.
func (s *Session) note(line string) {
	s.mu.Lock()
	if len(s.refused) < maxRefused {
		s.refused = append(s.refused, line)
	} else {
		s.refusedMore++
	}
	s.mu.Unlock()
	s.p.logf("cuttle: model proxy: refused %s", line)
}

// upstreamFailed counts a failed upstream call, and notes once that the
// cap was reached.
func (s *Session) upstreamFailed() {
	s.mu.Lock()
	s.failStreak++
	s.failures++
	trip := !s.failed && (s.failStreak >= MaxFailStreak || s.failures >= MaxFailures)
	if trip {
		s.failed = true
		s.capLine = fmt.Sprintf("the rest of this round, because the upstream failed %d times in a row (%d in all)", s.failStreak, s.failures)
	}
	line := s.capLine
	s.mu.Unlock()
	if trip {
		s.p.logf("cuttle: model proxy: refused %s", line)
	}
}

// upstreamStarted ends a streak of failures.
func (s *Session) upstreamStarted() {
	s.mu.Lock()
	s.failStreak = 0
	s.mu.Unlock()
}

// Failed reports that the failure cap was reached.
func (s *Session) Failed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed
}

// Spent is the metered cost so far, in dollars.
func (s *Session) Spent() float64 { return float64(s.SpentMicro()) / 1e6 }

// SpentMicro is the metered cost so far, in micro-dollars.
func (s *Session) SpentMicro() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.spent
}

// OverBudget reports that the budget was reached, or that a request was
// refused because it couldn't fit in what was left.
func (s *Session) OverBudget() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.over
}

var errBudget = errors.New("budget")

// MinOutputTokens is the clamp's floor: a turn that can't afford this
// much output is refused rather than sent.
const MinOutputTokens = 4096

// reserve holds what a request could cost: inMicro for its input and its
// max_tokens of output. When what is left of the budget (less the
// reservations in flight) can't cover max_tokens, max_tokens is clamped
// to what it can, down to MinOutputTokens; below that the request waits
// for one in flight to settle, and gets errBudget when none is left to.
// It returns the reservation in micro-dollars and the max_tokens to send.
func (s *Session) reserve(ctx context.Context, price Price, inMicro, maxTokens int64) (int64, int64, error) {
	perToken := price.Output / 1e6 // dollars per output token
	lg := s.opt.Ledger
	for {
		var lch <-chan struct{}
		var day int64 = math.MaxInt64
		if lg != nil {
			// Taken before the numbers are read, so a change between the
			// two wakes the wait below.
			lch = lg.Changed()
			if err := lg.Err(); err != nil {
				s.mu.Lock()
				s.over = true
				s.mu.Unlock()
				return 0, 0, fmt.Errorf("%w: %v", errBudget, err)
			}
			day = lg.Free()
		}
		s.mu.Lock()
		room := min(s.budget-s.spent-s.held, day)
		left := room - inMicro
		n := maxTokens
		if afford := int64(math.Floor(float64(left) / 1e6 / perToken)); afford < n {
			n = afford
		}
		if n >= min(maxTokens, MinOutputTokens) {
			res := inMicro + microUSD(price.Cost(Usage{OutputTokens: n}))
			if res > room { // rounding: one token less
				n--
				res = inMicro + microUSD(price.Cost(Usage{OutputTokens: n}))
			}
			if n >= min(maxTokens, MinOutputTokens) {
				// The ledger decides atomically: another session may have
				// taken the room since it was read. Then read it again.
				if lg == nil || lg.Hold(res) == nil {
					s.held += res
					s.mu.Unlock()
					return res, n, nil
				}
				s.mu.Unlock()
				continue
			}
		}
		if s.held == 0 && (lg == nil || lg.InFlight() == 0) {
			s.over = true
			s.mu.Unlock()
			return 0, 0, errBudget
		}
		ch := s.settled
		s.mu.Unlock()
		select {
		case <-ch:
		case <-lch:
		case <-ctx.Done():
			return 0, 0, ctx.Err()
		case <-s.ctx.Done():
			return 0, 0, s.ctx.Err()
		}
	}
}

// charge is one request's share of the meter.
type charge struct {
	s       *Session
	held    int64 // what this request still holds of the session's held
	charged int64
}

// to raises the request's charge to total micro-dollars, taking it out of
// what the request holds.
func (c *charge) to(total int64) {
	s := c.s
	s.mu.Lock()
	if total <= c.charged {
		s.mu.Unlock()
		return
	}
	d := total - c.charged
	c.charged = total
	r := min(d, c.held)
	c.held -= r
	s.held -= r
	s.spent += d
	if s.opt.Ledger != nil {
		s.opt.Ledger.Charge(r, d)
	}
	if s.spent >= s.budget {
		s.over = true
	}
	spent := s.spent
	s.wake()
	s.mu.Unlock()
	if s.opt.OnSpend != nil {
		s.opt.OnSpend(spent)
	}
}

// release gives back what the request still holds.
func (c *charge) release() {
	s := c.s
	s.mu.Lock()
	s.held -= c.held
	if s.opt.Ledger != nil {
		s.opt.Ledger.Release(c.held)
	}
	c.held = 0
	s.wake()
	s.mu.Unlock()
}

// wake tells reserve's waiters that something settled. s.mu is held.
func (s *Session) wake() {
	close(s.settled)
	s.settled = make(chan struct{})
}

// microUSD converts dollars to micro-dollars, rounding up.
func microUSD(usd float64) int64 {
	return int64(math.Ceil(usd*1e6 - 1e-6))
}

// apiError writes an error in the Messages API's shape, so the CLI shows
// it and stops.
func apiError(w http.ResponseWriter, status int, typ, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": "cuttle model proxy: " + msg}})
}

// ServeHTTP implements http.Handler.
func (s *Session) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.inflight++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.inflight--
		s.mu.Unlock()
	}()
	if r.Method != http.MethodPost || !paths[r.URL.Path] {
		s.refuse(w, r, http.StatusNotFound, "not_found_error", "only POST /v1/messages and /v1/messages/count_tokens are allowed")
		return
	}
	if !queries[r.URL.RawQuery] {
		s.refuse(w, r, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("the query %q isn't allowed", clip(r.URL.RawQuery, clipLen)))
		return
	}
	// The slot before the body: requests past MaxInFlight hold no body in
	// memory while they wait.
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-r.Context().Done():
		return
	case <-s.ctx.Done():
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
	if mbe := (*http.MaxBytesError)(nil); errors.As(err, &mbe) {
		s.refuse(w, r, http.StatusRequestEntityTooLarge, "request_too_large", "the request body is too large")
		return
	} else if err != nil {
		return // the agent went away mid-body
	}
	req, err := parseBody(raw)
	if err != nil {
		s.refuse(w, r, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	betas, err := checkBetas(r.Header.Values("Anthropic-Beta"))
	if err != nil {
		s.refuse(w, r, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	price, ok := PriceOf(req.model)
	if !ok {
		s.refuse(w, r, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("model %q has no price in cuttle, so it isn't allowed", clip(req.model, clipLen)))
		return
	}
	metered := r.URL.Path == "/v1/messages"
	if metered && req.maxTokens == 0 {
		s.refuse(w, r, http.StatusBadRequest, "invalid_request_error", "max_tokens is required")
		return
	}
	if metered && !req.stream {
		// The CLI sends one only as its fallback for a broken stream,
		// which claude.Env turns off.
		s.refuse(w, r, http.StatusBadRequest, "invalid_request_error", "only streamed requests (stream: true) are allowed")
		return
	}
	if s.OverBudget() {
		s.refuse(w, r, http.StatusBadRequest, "invalid_request_error", "this round's budget is spent")
		return
	}
	if s.Failed() {
		s.refuse(w, r, http.StatusBadRequest, "invalid_request_error", "the upstream failed too often this round")
		return
	}
	body, err := req.encode()
	if err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "the body can't be encoded")
		return
	}
	var c *charge
	if metered {
		res, n, err := s.reserve(r.Context(), price, req.inputCost(price, inputEstimate(body)), req.maxTokens)
		switch {
		case errors.Is(err, errBudget):
			s.refuse(w, r, http.StatusBadRequest, "invalid_request_error",
				fmt.Sprintf("this round's budget can't cover another turn (%d output tokens at least)", min(req.maxTokens, MinOutputTokens)))
			return
		case err != nil:
			return
		}
		c = &charge{s: s, held: res}
		defer c.release()
		if n < req.maxTokens {
			// Clamped to what the budget covers. A thinking budget must
			// stay under max_tokens.
			if bt := req.thinkingBudget(); bt >= n {
				s.refuse(w, r, http.StatusBadRequest, "invalid_request_error",
					fmt.Sprintf("thinking.budget_tokens %d doesn't fit under the %d output tokens this round's budget leaves", bt, n))
				return
			}
			// Fewer digits: the body only shrinks.
			req.setMaxTokens(n)
			if body, err = req.encode(); err != nil {
				apiError(w, http.StatusBadRequest, "invalid_request_error", "the body can't be encoded")
				return
			}
		}
	}

	// The upstream request outlives the agent's connection: when the agent
	// goes, the response is drained for its usage, for at most
	// DrainTimeout. Close cuts it off at once.
	uctx, ucancel := context.WithCancel(s.ctx)
	defer ucancel()
	handlerDone := make(chan struct{})
	defer close(handlerDone)
	go func() {
		select {
		case <-r.Context().Done():
			t := time.NewTimer(s.p.drainTimeout)
			defer t.Stop()
			select {
			case <-t.C:
				ucancel()
			case <-handlerDone:
			}
		case <-handlerDone:
		}
	}()

	up := *s.p.upstream
	up.Path = r.URL.Path
	up.RawQuery = r.URL.RawQuery
	out, err := http.NewRequestWithContext(uctx, http.MethodPost, up.String(), bytes.NewReader(body))
	if err != nil {
		apiError(w, http.StatusBadGateway, "api_error", "bad request")
		return
	}
	for _, h := range passHeaders {
		if v := r.Header.Values(h); len(v) > 0 {
			out.Header[h] = append([]string(nil), v...)
		}
	}
	if betas != "" {
		out.Header.Set("Anthropic-Beta", betas)
	}
	out.Header.Set("X-Api-Key", s.p.key)
	// Once the request is written, upstream may run it: a failure after
	// that is charged; a dial or TLS failure before it is free.
	var wrote atomic.Bool
	out = out.WithContext(httptrace.WithClientTrace(uctx, &httptrace.ClientTrace{
		WroteRequest: func(i httptrace.WroteRequestInfo) {
			if i.Err == nil {
				wrote.Store(true)
			}
		},
	}))
	m := &meter{price: price, maxTokens: req.maxTokens, c: c}
	resp, err := s.p.client.Do(out)
	if err != nil {
		if c != nil && (wrote.Load() || uctx.Err() != nil) {
			m.chargeWorst()
		}
		if uctx.Err() == nil {
			s.upstreamFailed()
		}
		if r.Context().Err() == nil {
			s.p.logf("cuttle: model proxy: upstream: %v", err)
		}
		apiError(w, http.StatusBadGateway, "api_error", "the upstream is not reachable")
		return
	}
	defer resp.Body.Close()
	for _, h := range backHeaders {
		if v := resp.Header.Values(h); len(v) > 0 {
			w.Header()[h] = v
		}
	}
	for k, v := range resp.Header {
		if strings.HasPrefix(k, "Anthropic-Ratelimit-") {
			w.Header()[k] = v
		}
	}
	w.WriteHeader(resp.StatusCode)
	cw := &clientWriter{w: w}
	if !metered || resp.StatusCode/100 != 2 {
		// count_tokens, or an error: no usage, nothing to charge.
		if resp.StatusCode/100 != 2 {
			s.upstreamFailed()
		}
		io.Copy(cw, io.LimitReader(resp.Body, MaxResponse))
		return
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		m.stream(cw, resp.Body)
	} else {
		m.whole(cw, resp.Body)
	}
	if m.started {
		s.upstreamStarted()
	}
	switch {
	case m.final:
	case m.errored && !m.started:
		// An error event (overloaded) before anything was generated:
		// free, like a non-2xx response.
		s.upstreamFailed()
	default:
		m.chargeWorst()
	}
	if m.started && !m.stopped && !m.errored {
		// The upstream cut the reply off. Passed on as it is, it would
		// end cleanly, and the CLI would take what came as a whole turn.
		// Break the agent's connection instead,
		// so the CLI sees a broken stream and the round fails.
		s.note("to pass on a reply the upstream cut off before message_stop: the agent's stream was broken")
		panic(http.ErrAbortHandler)
	}
}

// clientWriter writes to the agent until a write fails, then drops the
// rest, so the proxy keeps reading the upstream for its usage.
type clientWriter struct {
	w    io.Writer
	gone bool
}

func (c *clientWriter) Write(p []byte) (int, error) {
	if !c.gone {
		if _, err := c.w.Write(p); err != nil {
			c.gone = true
		}
	}
	return len(p), nil
}

func (c *clientWriter) flush() {
	if fl, ok := c.w.(http.Flusher); ok && !c.gone {
		fl.Flush()
	}
}

// limitListener caps the connections open at once; Accept waits for one
// to close.
type limitListener struct {
	net.Listener
	sem    chan struct{}
	closed chan struct{}
	once   sync.Once
}

func newLimitListener(l net.Listener, n int) *limitListener {
	return &limitListener{Listener: l, sem: make(chan struct{}, n), closed: make(chan struct{})}
}

func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case l.sem <- struct{}{}:
	case <-l.closed:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitConn{Conn: c, release: sync.OnceFunc(func() { <-l.sem })}, nil
}

func (l *limitListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return l.Listener.Close()
}

type limitConn struct {
	net.Conn
	release func()
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.release()
	return err
}

// meter reads usage out of a response as it passes and charges the
// request as it arrives: message_start's input when the stream starts,
// the output at message_delta (final). A whole response's usage is final.
type meter struct {
	price     Price
	maxTokens int64
	model     string
	usage     Usage
	started   bool // message_start's usage seen
	final     bool
	stopped   bool // message_stop seen: the reply is whole
	errored   bool // an error event
	c         *charge
}

func (m *meter) priceNow() Price {
	p := m.price
	// A response from a dearer model than asked for is priced as that.
	if q, ok := PriceOf(m.model); ok && q.Output > p.Output {
		p = q
	}
	return p
}

func (m *meter) charge() {
	m.c.to(microUSD(m.priceNow().Cost(m.usage)))
}

// chargeWorst charges a request that ended without its final usage the
// most it could have cost: the input it reported and max_tokens of
// output, or, if it reported none, its whole reservation (the input
// estimate at the cache-write price, and max_tokens of output).
func (m *meter) chargeWorst() {
	if !m.started {
		m.c.to(m.c.charged + m.c.held)
		return
	}
	u := m.usage
	u.OutputTokens = max(u.OutputTokens, m.maxTokens)
	m.c.to(microUSD(m.priceNow().Cost(u)))
}

func (m *meter) whole(w io.Writer, body io.Reader) {
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(body, MaxResponse)); err != nil {
		w.Write(buf.Bytes())
		return
	}
	w.Write(buf.Bytes())
	var msg struct {
		Model string `json:"model"`
		Usage *Usage `json:"usage"`
	}
	if json.Unmarshal(buf.Bytes(), &msg) == nil && msg.Usage != nil {
		m.model = msg.Model
		m.usage.merge(*msg.Usage)
		m.started, m.final, m.stopped = true, true, true // a JSON reply is whole
		m.charge()
	}
}

// stream passes an SSE body through, flushing each event, and reads usage
// from message_start (message.usage) and message_delta (usage,
// cumulative and final).
func (m *meter) stream(w *clientWriter, body io.Reader) {
	rd := bufio.NewReaderSize(body, 64<<10)
	for {
		line, err := rd.ReadSlice('\n')
		w.Write(line)
		if err == bufio.ErrBufferFull {
			// A line longer than the buffer (a large content delta, never
			// usage): pass the rest of it through unparsed.
			for err == bufio.ErrBufferFull {
				line, err = rd.ReadSlice('\n')
				w.Write(line)
			}
		} else if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			m.event(bytes.TrimSpace(data))
		}
		if err != nil {
			w.flush()
			return
		}
		if len(bytes.TrimSpace(line)) == 0 { // the end of an event
			w.flush()
		}
	}
}

func (m *meter) event(data []byte) {
	var ev struct {
		Type    string `json:"type"`
		Message *struct {
			Model string `json:"model"`
			Usage Usage  `json:"usage"`
		} `json:"message"`
		Usage *Usage `json:"usage"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return
	}
	switch ev.Type {
	case "error":
		m.errored = true
	case "message_start":
		if ev.Message != nil {
			m.model = ev.Message.Model
			m.usage.merge(ev.Message.Usage)
			m.started = true
			m.charge()
		}
	case "message_stop":
		m.stopped = true
	case "message_delta":
		if ev.Usage != nil {
			m.usage.merge(*ev.Usage)
			m.final = m.started
			m.charge()
		}
	}
}
