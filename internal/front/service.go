package front

import (
	"context"
	"net/http"
	"strings"
	"sync"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/runnertoken"
)

// ServicePrefix is the service API's path prefix.
const ServicePrefix = "/_cuttle/service/v1/"

// ServiceAPI serves the service API, /_cuttle/service/v1/: a program
// holding a service token (reef's collector) files requests and reads its
// own. It is a handler tree of its own, as the runner's is: it holds an
// api.Intake, which has no decision method, and no api.Service, so a
// service token can reach no approve, reject, comment, answer or revert.
// It reads no cookie, and refuses any call a browser could make (an Origin
// or a Sec-Fetch-* header). /_cuttle/api refuses its token (noBearer).
//
//	POST /requests                multipart: text, refs (JSON), attachments
//	GET  /requests/{id}           api.RequestStatus, of its own request
//	GET  /requests/{id}/events    api.LifecycleResponse, of its own request
//	GET  /instance                api.InstanceV1, with its own requests only
type ServiceAPI struct {
	Intake api.Intake
	// Lookup checks a bearer: the service's name, or an error for an
	// unknown or revoked token, or a token file that can't be trusted.
	Lookup func(bearer string) (string, error)
	// SpoolDir holds uploads while a create is read (0700).
	SpoolDir string

	once    sync.Once
	creates chan struct{}
}

// Handler returns the service API's handler tree.
func (h *ServiceAPI) Handler() http.Handler {
	h.once.Do(func() { h.creates = make(chan struct{}, maxCreates) })
	mux := muxOf(h.routes())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		if browser(r) {
			writeErr(w, &api.Error{Code: api.CodeWrongOrigin, Message: "the service API isn't for browsers"})
			return
		}
		name, ok := h.name(r)
		if !ok {
			writeErr(w, &api.Error{Code: api.CodeUnauthenticated, Message: "a service token is needed"})
			return
		}
		// Only a caller with a token learns which routes exist.
		if _, pattern := mux.Handler(r); pattern == "" {
			writeErr(w, &api.Error{Code: api.CodeNotFound, Message: "no such route"})
			return
		}
		mux.ServeHTTP(w, r.WithContext(withService(r.Context(), name)))
	})
}

func (h *ServiceAPI) routes() []route {
	return []route{
		{ServicePrefix + "requests", http.HandlerFunc(h.create)},
		{ServicePrefix + "requests/{id}", http.HandlerFunc(h.request)},
		{ServicePrefix + "requests/{id}/events", http.HandlerFunc(h.events)},
		{ServicePrefix + "instance", http.HandlerFunc(h.instance)},
	}
}

// name checks the bearer. Failures say nothing more.
func (h *ServiceAPI) name(r *http.Request) (string, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(tok, runnertoken.ServiceTokenPrefix) || len(tok) > 256 || h.Lookup == nil {
		return "", false
	}
	name, err := h.Lookup(tok)
	if err != nil || name == "" {
		return "", false
	}
	return name, true
}

// check runs authz.Check for the call, on the service listener.
func (h *ServiceAPI) check(w http.ResponseWriter, r *http.Request, a authz.Action) (api.Caller, bool) {
	g, err := authz.Check(authz.Req{Action: a, Method: r.Method, Origin: r.Header.Get("Origin"),
		FetchSite: r.Header.Get("Sec-Fetch-Site"), Listener: authz.Listener{Kind: authz.Service}, Bearer: authz.Service})
	if err != nil {
		writeErr(w, err)
		return api.Caller{}, false
	}
	name := serviceOf(r.Context())
	if name == "" {
		writeErr(w, &api.Error{Code: api.CodeUnauthenticated, Message: "a service token is needed"})
		return api.Caller{}, false
	}
	return api.Caller{From: g.From, Service: name}, true
}

func (h *ServiceAPI) create(w http.ResponseWriter, r *http.Request) {
	c, ok := h.check(w, r, authz.Create)
	if !ok {
		return
	}
	select {
	case h.creates <- struct{}{}:
		defer func() { <-h.creates }()
	default:
		w.Header().Set("Retry-After", "2")
		writeJSON(w, http.StatusServiceUnavailable, api.ErrorBody{Error: api.Error{Code: "busy", Message: "too many uploads in progress"}})
		return
	}
	in, cleanup, err := parseCreate(w, r, h.SpoolDir, fromService)
	defer cleanup()
	if err != nil {
		writeErr(w, err)
		return
	}
	res, err := h.Intake.Create(r.Context(), c, in)
	reply(w, http.StatusCreated, res, err)
}

func (h *ServiceAPI) request(w http.ResponseWriter, r *http.Request) {
	c, ok := h.check(w, r, authz.Get)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		writeErr(w, &api.Error{Code: api.CodeNotFound, Message: "no such request"})
		return
	}
	res, err := h.Intake.Request(r.Context(), c, id)
	reply(w, http.StatusOK, res, err)
}

func (h *ServiceAPI) events(w http.ResponseWriter, r *http.Request) {
	c, ok := h.check(w, r, authz.Events)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		writeErr(w, &api.Error{Code: api.CodeNotFound, Message: "no such request"})
		return
	}
	res, err := h.Intake.Lifecycle(r.Context(), c, id)
	reply(w, http.StatusOK, res, err)
}

func (h *ServiceAPI) instance(w http.ResponseWriter, r *http.Request) {
	c, ok := h.check(w, r, authz.Instance)
	if !ok {
		return
	}
	res, err := h.Intake.InstanceV1(r.Context(), c)
	reply(w, http.StatusOK, res, err)
}

type serviceKey struct{}

func withService(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, serviceKey{}, name)
}

func serviceOf(ctx context.Context) string {
	s, _ := ctx.Value(serviceKey{}).(string)
	return s
}
