package front

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

// ErrTokenFile is Lookup's error when it can't tell whether a token is good,
// because the file with the tokens can't be read or trusted.
var ErrTokenFile = errors.New("the token file can't be read")

// Runner serves the runner API, /_cuttle/runner/v1/. It
// is a handler tree of its own: its handlers hold a runnerapi.Server, with
// exactly the six runner methods, and no api.Service, so a runner token can
// reach no decision route. It reads no cookie, and refuses any call a
// browser could make (an Origin or a Sec-Fetch-* header).
type Runner struct {
	Server runnerapi.Server
	// Lookup checks a bearer: the caller it names, or an error for an
	// unknown or revoked token, or ErrTokenFile. Either way nothing is served.
	Lookup func(bearer string) (runnerapi.Caller, error)
	Logf   func(format string, args ...any)

	mu       sync.Mutex
	refused  int       // calls without a good token since the last line about them
	toldAt   time.Time // when that line was logged
	nowTests func() time.Time
}

// Handler returns the runner API's handler tree.
func (h *Runner) Handler() http.Handler {
	mux := muxOf(h.routes())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if browser(r) {
			runnerErr(w, &runnerapi.Error{Code: runnerapi.CodeForbidden, Message: "the runner API isn't for browsers"}, nil)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (h *Runner) routes() []route {
	return []route{
		{runnerapi.PatternTake, http.HandlerFunc(h.take)},
		{runnerapi.PatternHeartbeat, http.HandlerFunc(h.heartbeat)},
		{runnerapi.PatternRelease, http.HandlerFunc(h.release)},
		{runnerapi.PatternContext, http.HandlerFunc(h.context)},
		{runnerapi.PatternEvents, http.HandlerFunc(h.events)},
		{runnerapi.PatternUpload, http.HandlerFunc(h.upload)},
		{runnerapi.Prefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			runnerErr(w, &runnerapi.Error{Code: runnerapi.CodeValidation, Message: "no such runner route"}, nil)
		})},
	}
}

// browser reports a request a browser made: browsers always send Origin
// on these methods (and on a CORS preflight) or a Sec-Fetch-* header; the
// runner sends neither.
func browser(r *http.Request) bool {
	if r.Header.Get("Origin") != "" || r.Method == http.MethodOptions {
		return true
	}
	for k := range r.Header {
		if strings.HasPrefix(http.CanonicalHeaderKey(k), "Sec-Fetch-") {
			return true
		}
	}
	return false
}

func (h *Runner) logf(format string, args ...any) {
	if h.Logf != nil {
		h.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// tellRefused logs calls without a good token: at most one line a minute,
// with how many there were. The token is never in it. Behind a proxy the
// peer is the proxy, so the address is the one the proxy says, if that is
// one: the last of the last line, since a proxy adds after what the caller
// sent, in the same line or in one of its own.
func (h *Runner) tellRefused(r *http.Request) {
	now := time.Now()
	if h.nowTests != nil {
		now = h.nowTests()
	}
	h.mu.Lock()
	h.refused++
	n := h.refused
	tell := h.toldAt.IsZero() || now.Sub(h.toldAt) >= time.Minute
	if tell {
		h.refused, h.toldAt = 0, now
	}
	h.mu.Unlock()
	if !tell {
		return
	}
	from := "from " + clientIP(r)
	fwd := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
	if ip := net.ParseIP(strings.TrimSpace(fwd[strings.LastIndex(fwd, ",")+1:])); ip != nil {
		from += " (the proxy says for " + ip.String() + ")"
	}
	h.logf("cuttle runner api: %d calls without a good runner token since the last line like this, the latest %s", n, from)
}

// caller checks the bearer. A bad one gets a 401 that says nothing more.
func (h *Runner) caller(w http.ResponseWriter, r *http.Request) (runnerapi.Caller, bool) {
	a := r.Header.Get("Authorization")
	tok, ok := strings.CutPrefix(a, "Bearer ")
	if !ok || !runnerapi.ValidToken(tok) || h.Lookup == nil {
		h.tellRefused(r)
		runnerErr(w, &runnerapi.Error{Code: runnerapi.CodeUnauthenticated, Message: "a runner token is needed"}, nil)
		return runnerapi.Caller{}, false
	}
	c, err := h.Lookup(tok)
	if errors.Is(err, ErrTokenFile) {
		// Not the token's fault, as far as anybody knows: a runner tries again after this.
		runnerErr(w, &runnerapi.Error{Code: runnerapi.CodeInternal, Message: "Cuttle can't check runner tokens now; its log says why"}, nil)
		return runnerapi.Caller{}, false
	}
	if err != nil {
		h.tellRefused(r)
		runnerErr(w, &runnerapi.Error{Code: runnerapi.CodeUnauthenticated, Message: "unknown or revoked runner token"}, nil)
		return runnerapi.Caller{}, false
	}
	return c, true
}

// lease reads {lease} and, for round routes, {n}.
func lease(w http.ResponseWriter, r *http.Request, round bool) (string, int, bool) {
	l := r.PathValue("lease")
	if !runnerapi.ValidLease(l) {
		runnerErr(w, &runnerapi.Error{Code: runnerapi.CodeValidation, Message: "bad lease id"}, nil)
		return "", 0, false
	}
	if !round {
		return l, 0, true
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 || n > 1_000_000 || strconv.Itoa(n) != r.PathValue("n") {
		runnerErr(w, &runnerapi.Error{Code: runnerapi.CodeValidation, Message: "bad round number"}, nil)
		return "", 0, false
	}
	return l, n, true
}

// body decodes a strict JSON body and validates it.
func body[T interface{ Validate() error }](w http.ResponseWriter, r *http.Request, max int64, v *T) bool {
	if err := runnerapi.DecodeStrict(r.Body, max, v); err != nil {
		msg := "the body isn't valid JSON for this call: " + err.Error()
		if errors.Is(err, runnerapi.ErrBodyTooLarge) {
			msg = "the body is too large"
		}
		runnerErr(w, &runnerapi.Error{Code: runnerapi.CodeValidation, Message: msg}, nil)
		return false
	}
	if err := (*v).Validate(); err != nil {
		runnerErr(w, err, nil)
		return false
	}
	return true
}

func (h *Runner) take(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var b runnerapi.TakeBody
	if !body(w, r, runnerapi.BodyMax, &b) {
		return
	}
	l, err := h.Server.Take(r.Context(), c, b)
	if err != nil {
		runnerErr(w, err, h.logf)
		return
	}
	if l == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeRunnerJSON(w, l)
}

func (h *Runner) heartbeat(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	l, _, ok := lease(w, r, false)
	if !ok {
		return
	}
	var b runnerapi.HeartbeatBody
	if !body(w, r, runnerapi.BodyMax, &b) {
		return
	}
	a, err := h.Server.Heartbeat(r.Context(), c, l, b)
	if err != nil {
		runnerErr(w, err, h.logf)
		return
	}
	writeRunnerJSON(w, a)
}

func (h *Runner) release(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	l, _, ok := lease(w, r, false)
	if !ok {
		return
	}
	var b runnerapi.ReleaseBody
	if !body(w, r, runnerapi.BodyMax, &b) {
		return
	}
	if err := h.Server.Release(r.Context(), c, l, b); err != nil {
		runnerErr(w, err, h.logf)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Runner) context(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	l, n, ok := lease(w, r, true)
	if !ok {
		return
	}
	f, err := h.Server.Context(r.Context(), c, l, n)
	if err != nil {
		runnerErr(w, err, h.logf)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Content-Length", strconv.FormatInt(f.Size, 10))
	w.Header().Set("Cache-Control", "no-store")
	io.CopyN(w, f, f.Size)
}

// events is a JSON array of events.
type events []runnerapi.Event

func (e events) Validate() error { return runnerapi.ValidateEvents(e) }

func (h *Runner) events(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	l, n, ok := lease(w, r, true)
	if !ok {
		return
	}
	var evs events
	if !body(w, r, runnerapi.EventsBodyMax, &evs) {
		return
	}
	if err := h.Server.Events(r.Context(), c, l, n, evs); err != nil {
		runnerErr(w, err, h.logf)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Runner) upload(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	l, n, ok := lease(w, r, true)
	if !ok {
		return
	}
	if ct := r.Header.Get("Content-Type"); ct != "application/x-tar" {
		runnerErr(w, &runnerapi.Error{Code: runnerapi.CodeValidation, Message: "an upload is application/x-tar"}, nil)
		return
	}
	gz := false
	switch r.Header.Get("Content-Encoding") {
	case "":
	case "gzip":
		gz = true
	default:
		runnerErr(w, &runnerapi.Error{Code: runnerapi.CodeValidation, Message: "an upload's Content-Encoding is gzip or none"}, nil)
		return
	}
	rc := http.NewResponseController(w)
	// The body is read only once the server's checks pass: Go sends the
	// runner's Expect: 100-continue at the first read.
	a, err := h.Server.Upload(r.Context(), c, l, n, runnerapi.UploadBody{R: r.Body, Gzip: gz,
		SetDeadline: func(t time.Time) error { return rc.SetReadDeadline(t) }})
	if err != nil {
		runnerErr(w, err, h.logf)
		return
	}
	writeRunnerJSON(w, a)
}

func writeRunnerJSON(w http.ResponseWriter, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		runnerErr(w, err, nil)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

// runnerErr writes err in the runner API's shape. An error that isn't a
// runnerapi.Error is internal: logged, and answered without its text.
func runnerErr(w http.ResponseWriter, err error, logf func(string, ...any)) {
	var e *runnerapi.Error
	if !errors.As(err, &e) {
		if logf != nil {
			logf("cuttle runner api: %v", err)
		}
		e = &runnerapi.Error{Code: runnerapi.CodeInternal, Message: "internal error"}
	}
	b, _ := json.Marshal(runnerapi.ErrorBody{Error: *e})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(e.Status())
	w.Write(b)
}
