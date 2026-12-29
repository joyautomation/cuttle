package front

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/cuttle/internal/report"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/runnertoken"
)

// Reports is the instance API's whole reach: report.Book has it.
type Reports interface {
	// Take takes the report in body, which came with the token of the instance from.
	Take(ctx context.Context, from string, body io.Reader) error
}

// Instances serves the instance API, /_cuttle/instance/v1/: the one route on which an
// instance that follows this builder says what it runs. It holds a Reports and nothing else,
// so an instance token reaches no request and no decision. It reads no cookie, and refuses
// any call a browser could make. Its answer to a good report is empty.
type Instances struct {
	Reports Reports
	// Lookup checks a bearer: the name of the instance that it was made for, or an error for
	// an unknown or revoked token, or ErrTokenFile.
	Lookup func(bearer string) (string, error)
	Logf   func(format string, args ...any)

	mu     sync.Mutex
	logged time.Time // when an error of ours was logged last
}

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
		{report.Prefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			instanceErr(w, http.StatusNotFound, runnerapi.CodeValidation, "no such instance route")
		})},
	}
}

func (h *Instances) report(w http.ResponseWriter, r *http.Request) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(tok, runnertoken.InstancePrefix) || len(tok) > 256 || h.Lookup == nil {
		instanceErr(w, http.StatusUnauthorized, runnerapi.CodeUnauthenticated, "an instance token is needed")
		return
	}
	from, err := h.Lookup(tok)
	switch {
	case errors.Is(err, ErrTokenFile): // not the token's fault, as far as anybody knows
		instanceErr(w, http.StatusInternalServerError, runnerapi.CodeInternal, "Cuttle can't check instance tokens now; its log says why")
		return
	case err != nil || from == "":
		instanceErr(w, http.StatusUnauthorized, runnerapi.CodeUnauthenticated, "unknown or revoked instance token")
		return
	}
	err = h.Reports.Take(r.Context(), from, http.MaxBytesReader(w, r.Body, report.MaxBody+1))
	var no *report.Refusal
	switch {
	case errors.As(err, &no):
		instanceErr(w, no.Status, runnerapi.CodeValidation, no.Why)
	case err != nil:
		if h.logs() {
			h.Logf("cuttle instance api: %v", err)
		}
		instanceErr(w, http.StatusInternalServerError, runnerapi.CodeInternal, "internal error")
	default:
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	}
}
