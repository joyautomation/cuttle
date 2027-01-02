package front

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/boxserve/vouch"
	"github.com/joyautomation/reef/internal/report"
	"github.com/joyautomation/reef/internal/runnerapi"
	"github.com/joyautomation/reef/internal/runnertoken"
)

// Reports is the instance API's whole reach: report.Book has it.
type Reports interface {
	// Take takes the report in body, which came with the token of the instance from, and from the address sender, zero
	// when that isn't known.
	Take(ctx context.Context, from string, sender netip.Addr, body io.Reader) error
}

// Instances serves the instance API, /_reef/instance/v1/, for the instances that follow this
// builder. An instance says there what it runs. With a token that was given the right to it, it
// also files requests for the people at its pages and lists those that it filed. It holds a
// Reports and an api.FollowerIntake, and no api.Service, so an instance token reaches no card
// and no decision. It reads no cookie, and refuses any call a browser could make. Its answer to
// a good report is empty.
type Instances struct {
	Reports Reports
	// Requests takes the requests. Nil: none are taken.
	Requests api.FollowerIntake
	// Lookup checks a bearer: its token, named after the instance that it was made for, or an
	// error for an unknown or revoked one, or ErrTokenFile.
	Lookup func(bearer string) (runnertoken.Token, error)
	// Box is the secret that box-serve says with from where a report came. Unset: no sender's address is known.
	Box vouch.Secret
	// SpoolDir holds uploads while a create is read (0700).
	SpoolDir string
	// Front is this builder's front origin, when other machines can open it: where the cards are.
	Front string
	Logf  func(format string, args ...any)

	mu      sync.Mutex
	logged  time.Time            // when an error of ours was logged last
	creates map[string]int       // the uploads of each instance that are being read
	listed  map[string]time.Time // when each asked for its list last
	now     func() time.Time     // a test seam; nil: time.Now
}

const (
	maxInstanceCreates = 2           // of one instance at once: a stolen box can't take the places of the others
	listOften          = time.Second // the least time between two lists of one instance
)

// logs says whether to log an error of ours now: once a minute. Every report meets the same one.
func (h *Instances) logs() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.Logf == nil || !h.logged.IsZero() && time.Since(h.logged) < time.Minute {
		return false
	}
	h.logged = time.Now()
	return true
}

// Handler returns the instance API's handler tree.
func (h *Instances) Handler() http.Handler {
	mux := muxOf(h.routes())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if browser(r) {
			instanceErr(w, http.StatusForbidden, runnerapi.CodeForbidden, "the instance API isn't for browsers")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (h *Instances) routes() []route {
	return []route{
		{report.Pattern, http.HandlerFunc(h.report)},
		{"POST " + FiledPath, http.HandlerFunc(h.create)},
		{"GET " + FiledPath, http.HandlerFunc(h.list)},
		{report.Prefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			instanceErr(w, http.StatusNotFound, runnerapi.CodeValidation, "no such instance route")
		})},
	}
}

// FiledPath takes an instance's requests: POST files one, GET lists those that it filed.
const FiledPath = report.FiledPath

// token is the good token of a call. Without one the answer is written, and ok is false.
func (h *Instances) token(w http.ResponseWriter, r *http.Request) (t runnertoken.Token, ok bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(tok, runnertoken.InstancePrefix) || len(tok) > 256 || h.Lookup == nil {
		instanceErr(w, http.StatusUnauthorized, runnerapi.CodeUnauthenticated, "an instance token is needed")
		return t, false
	}
	t, err := h.Lookup(tok)
	switch {
	case errors.Is(err, ErrTokenFile): // not the token's fault, as far as anybody knows
		instanceErr(w, http.StatusInternalServerError, runnerapi.CodeInternal, "Reef can't check instance tokens now; its log says why")
		return t, false
	case err != nil || t.Name == "":
		instanceErr(w, http.StatusUnauthorized, runnerapi.CodeUnauthenticated, "unknown or revoked instance token")
		return t, false
	}
	return t, true
}

func (h *Instances) report(w http.ResponseWriter, r *http.Request) {
	t, ok := h.token(w, r)
	if !ok {
		return
	}
	var body io.Reader = http.MaxBytesReader(w, r.Body, report.MaxBody+1)
	var sender netip.Addr
	if h.Box.Set() && vouch.Claims(r) {
		// Who says so is known only with the whole report. One that is too large is Take's to refuse.
		b, err := io.ReadAll(body)
		if err != nil && !errors.As(err, new(*http.MaxBytesError)) {
			instanceErr(w, http.StatusBadRequest, runnerapi.CodeValidation, "the report was cut off")
			return
		}
		sender, body = h.Box.Sender(r, b), bytes.NewReader(b)
	}
	err := h.Reports.Take(r.Context(), t.Name, sender, body)
	var no *report.Refusal
	switch {
	case errors.As(err, &no):
		instanceErr(w, no.Status, runnerapi.CodeValidation, no.Why)
	case err != nil:
		h.fail(w, err)
	default:
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	}
}

// fail answers with err as the API says it. The text of one that is our own trouble goes to the log.
func (h *Instances) fail(w http.ResponseWriter, err error) {
	if api.AsError(err).Code == api.CodeInternal && h.logs() {
		h.Logf("reef instance api: %v", err)
	}
	writeErr(w, err)
}

// caller is who files or lists: the instance of a good token that has the right to it.
func (h *Instances) caller(w http.ResponseWriter, r *http.Request, a authz.Action) (c api.Caller, ok bool) {
	t, ok := h.token(w, r)
	if !ok {
		return c, false
	}
	if !t.Requests || h.Requests == nil {
		writeErr(w, &api.Error{Code: api.CodeForbidden, Message: "this token reports, and has no right to requests: reef instance-token add --requests makes one that has it"})
		return c, false
	}
	g, err := authz.Check(authz.Req{Action: a, Method: r.Method, Origin: r.Header.Get("Origin"),
		FetchSite: r.Header.Get("Sec-Fetch-Site"), Listener: authz.Listener{Kind: authz.Follower}, Bearer: authz.Follower})
	if err != nil {
		writeErr(w, err)
		return c, false
	}
	return api.Caller{From: g.From, Instance: t.Name}, true
}

// busy is the answer to one call too many.
func busy(w http.ResponseWriter, why string) {
	w.Header().Set("Retry-After", "2")
	writeErr(w, &api.Error{Code: api.CodeBusy, Message: why})
}

// begin takes one of the instance's places for an upload, end gives it back.
func (h *Instances) begin(instance string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.creates[instance] >= maxInstanceCreates {
		return false
	}
	if h.creates == nil {
		h.creates = map[string]int{}
	}
	h.creates[instance]++
	return true
}

func (h *Instances) end(instance string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.creates[instance]--
}

func (h *Instances) create(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r, authz.Create)
	if !ok {
		return
	}
	if !h.begin(c.Instance) {
		busy(w, "too many uploads of this instance in progress")
		return
	}
	defer h.end(c.Instance)
	// Before the body is read: one that will be refused costs no disk.
	if err := h.Requests.MayFile(r.Context(), c); err != nil {
		h.fail(w, err)
		return
	}
	in, cleanup, err := parseCreate(w, r, h.SpoolDir, fromInstance)
	defer cleanup()
	if err != nil {
		h.fail(w, err)
		return
	}
	// The files can take minutes: the token may have been revoked since.
	if again, ok := h.caller(w, r, authz.Create); !ok {
		return
	} else if again != c {
		instanceErr(w, http.StatusUnauthorized, runnerapi.CodeUnauthenticated, "unknown or revoked instance token")
		return
	}
	res, err := h.Requests.Create(r.Context(), c, in)
	if err != nil {
		h.fail(w, err)
		return
	}
	status := http.StatusCreated
	if res.Already != "" {
		status = http.StatusOK
	}
	writeJSON(w, status, api.FiledResponse{ID: res.ID, Already: res.Already != "", Front: h.Front})
}

func (h *Instances) list(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r, authz.List)
	if !ok {
		return
	}
	now := time.Now()
	if h.now != nil {
		now = h.now()
	}
	h.mu.Lock()
	was, had := h.listed[c.Instance]
	soon := had && now.Sub(was) < listOften
	if !soon {
		if h.listed == nil {
			h.listed = map[string]time.Time{}
		}
		h.listed[c.Instance] = now
	}
	h.mu.Unlock()
	if soon {
		busy(w, "one list a second is enough")
		return
	}
	rs, err := h.Requests.Filed(r.Context(), c)
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, api.FiledList{Requests: rs, Front: h.Front})
}
