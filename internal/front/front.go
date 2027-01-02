// Package front is the HTTP layer of the reef front (:8080): routing,
// sessions, CORS, multipart, attachments and SSE for /_reef/.
// Every /_reef/api route calls authz.Check first; the unit of a new
// request comes from the Grant, never from the browser.
package front

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/session"
)

// Front serves /_reef/. Zero values are not usable: set Service, Token,
// User, Origins and Instance.
type Front struct {
	Service api.Service
	// Token is REEF_TOKEN: what /_reef/login accepts.
	Token string
	// Name is the instance's: its session cookie is named after it.
	Name string
	// User names the one phase 1 user, for Caller.User.
	User string
	// Origins returns a fresh snapshot of the listeners' origins on every call.
	Origins func() authz.Origins
	// Instance answers GET /instance (the runtime owns it).
	Instance func(ctx context.Context) api.InstanceStatus
	// Here is "Go back" and its end on an instance that follows a builder. Nil on a builder: both are refused.
	Here Here
	// Assets serves /_reef/overlay.js and the rest of the overlay (nil: 404).
	Assets http.Handler
	// Heartbeat is the SSE comment interval, default 15s.
	Heartbeat time.Duration
	// SpoolDir holds uploads while a create is read (under the state dir,
	// 0700). Empty: os.TempDir.
	SpoolDir string
	// Secure marks the session cookie Secure even when the request did not
	// arrive over TLS (an https front in front of this listener).
	Secure bool
	// Runner serves the runner API under /_reef/runner/v1/ (Runner's
	// Handler). Nil: those routes are 404.
	Runner http.Handler
	// Instances serves the instance API under /_reef/instance/v1/ (Instances' Handler), as
	// Runner is served. Nil: those routes are 404.
	Instances http.Handler
	// ServiceAPI serves the service API under /_reef/service/v1/
	// (ServiceAPI's Handler). Nil: those routes are 404.
	ServiceAPI http.Handler
	// Agent serves the MCP server at AgentPath (Agent's Handler). Nil: the
	// route is 404, as it is on an address a personal access token may not
	// cross in the clear (serve's mcpAddr).
	Agent http.Handler
	// Logf gets a line when logins are refused for too many tries. Nil: none.
	Logf func(string, ...any)

	turned       atomic.Pointer[turned] // nil: the fields above
	firstOver    chan struct{}          // closed at the first Turn
	once         sync.Once
	mu           sync.Mutex
	sessions     map[string]time.Time   // random session id -> expiry
	fails        map[string][]time.Time // recent login attempts by source IP, for the limiter
	allFails     []time.Time            // the same, all sources
	loginRefused int                    // logins refused since loginTold, for tellLogin
	loginTold    time.Time
	streams      int           // open /stream subscriptions
	creates      chan struct{} // create semaphore
}

// Here is what a person can do at a following instance itself: follow.Follower.
type Here interface {
	GoBack(ctx context.Context, by, leaves string) error
	LetGo(ctx context.Context, by, left string) error
}

var idRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const (
	maxJSON      = 1 << 20
	maxLastEvent = 128
	maxSessions  = 64
	sessionTTL   = 7 * 24 * time.Hour
	loginPerIP   = 8        // attempts a minute from one source address
	loginPerPart = 4        // of these, for one address that a proxy on this machine gives
	proxied      = "proxy " // the bucket of all that comes through such a proxy, and how those addresses' begin
	loginGlobal  = 200      // attempts a minute from everyone: a ceiling, not the guard
	loginNamed   = 8        // addresses that the log names when the ceiling is reached
	maxStreams   = 32
	loginWindow  = time.Minute
	maxCreates   = 4
	// MinTokenLen is the shortest REEF_TOKEN the front accepts.
	MinTokenLen = 16
	// ReqHeader marks an API call made by Reef's own client code. A
	// cross-origin page can't add it without a CORS preflight.
	ReqHeader = "X-Reef-Req"
)

// CheckToken says whether token is long enough to be REEF_TOKEN.
func CheckToken(token string) error {
	if len(token) < MinTokenLen {
		return fmt.Errorf("REEF_TOKEN must be at least %d characters", MinTokenLen)
	}
	return nil
}

func (f *Front) init() {
	f.once.Do(func() {
		f.firstOver = make(chan struct{})
		f.sessions = map[string]time.Time{}
		f.fails = map[string][]time.Time{}
		f.creates = make(chan struct{}, maxCreates)
	})
}

// shell is the HTML page for /_reef/ and /_reef/login: no inline script,
// so the overlay is the only code on it.
const shell = `<!doctype html><meta charset=utf-8><meta name=viewport content="width=device-width,initial-scale=1"><title>Reef</title><script type="module" src="/_reef/overlay.js"></script>
`

// Handler returns the handler for the front's listener.
func (f *Front) Handler() http.Handler {
	f.init()
	return muxOf(f.routes())
}

func (f *Front) routes() []route {
	return []route{
		{"/_reef/login", noBearer(f.login)},
		{"/_reef/logout", noBearer(f.logout)},
		{"GET /_reef/files/{rid}/{aid}/{token}", http.HandlerFunc(f.attachment)},
		{"/_reef/api/requests", noBearer(f.requests)},
		{"/_reef/api/requests/{id}", noBearer(f.request)},
		{"/_reef/api/requests/{id}/{op}", noBearer(f.requestOp)},
		{"/_reef/api/instance", noBearer(f.instance)},
		{"/_reef/api/instance/go-back", noBearer(f.hold(Here.GoBack))},
		{"/_reef/api/instance/let-go", noBearer(f.hold(Here.LetGo))},
		{"/_reef/api/logic/diagram", noBearer(f.logicDiagram)},
		{"/_reef/api/stream", noBearer(f.stream)},
		{"/_reef/api/", noBearer(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })},
		{"/_reef/runner/", f.byRole(func(r Role) http.Handler { return r.Runner })},
		{"/_reef/instance/", f.byRole(func(r Role) http.Handler { return r.Instances })},
		{"/_reef/service/", f.byRole(func(r Role) http.Handler { return r.ServiceAPI })},
		{AgentPath, f.byRole(func(r Role) http.Handler { return r.Agent })},
		{AgentPath + "/", http.HandlerFunc(http.NotFound)},
		{"GET " + TwinFramePath, TwinFrame(func() authz.Origins { return f.Origins() })},
		{"/_reef/", http.HandlerFunc(f.assets)},
	}
}

// noBearer refuses a call that carries Authorization, before any check
// that could make it a session or a caller: no token (a runner's, a
// service's or a personal one) ever reaches the API or the login.
func noBearer(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			writeErr(w, &api.Error{Code: api.CodeUnauthenticated, Message: "the API takes no Authorization header"})
			return
		}
		h(w, r)
	}
}

// newSession mints a random session id, valid for sessionTTL. The oldest
// sessions go first when there are too many.
func (f *Front) newSession() string {
	f.init()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	id := hex.EncodeToString(b)
	now := time.Now()
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, exp := range f.sessions {
		if now.After(exp) {
			delete(f.sessions, k)
		}
	}
	for len(f.sessions) >= maxSessions {
		var oldest string
		var oe time.Time
		for k, exp := range f.sessions {
			if oldest == "" || exp.Before(oe) {
				oldest, oe = k, exp
			}
		}
		delete(f.sessions, oldest)
	}
	f.sessions[id] = now.Add(sessionTTL)
	return id
}

// valid reports whether id is a live session, dropping it if it expired.
func (f *Front) valid(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	exp, ok := f.sessions[id]
	if ok && time.Now().After(exp) {
		delete(f.sessions, id)
		return false
	}
	return ok
}

// hasSession accepts any valid cookie of the session's name: a page on another
// port can shadow ours with a cookie of the same name on a longer path, and
// the browser sends both.
func (f *Front) hasSession(r *http.Request) bool {
	f.init()
	for _, c := range r.Cookies() {
		if c.Name == session.Cookie(f.Name) && c.Value != "" && f.valid(c.Value) {
			return true
		}
	}
	return false
}

// secure sets the headers every /_reef/ answer carries.
func secure(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

func prune(ts []time.Time, now time.Time) []time.Time {
	keep := ts[:0]
	for _, t := range ts {
		if now.Sub(t) < loginWindow {
			keep = append(keep, t)
		}
	}
	return keep
}

// loginFrom says whose tries a login counts as. A proxy on this machine has one address for
// everybody behind it, so there each address that it gives has a share of the tries (part).
// That address counts only from a loopback peer, and only when browsers reach the front by
// another name than loopback: they don't get in otherwise. Everything on this machine can
// still make it up, which is why the tries of all of them together stay limited as those of
// one address are.
func loginFrom(r *http.Request, front string) (peer, part string) {
	ip := clientIP(r)
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip, ""
	}
	a = a.Unmap().WithZone("")
	u, err := url.Parse(front)
	if !a.IsLoopback() || err != nil || loopbackHost(u.Host) {
		return a.String(), ""
	}
	// Each proxy puts what it saw at the end. What comes before that, the browser can have sent.
	all := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
	if a, err = forwardedAddr(strings.TrimSpace(all[strings.LastIndex(all, ",")+1:])); err != nil {
		return proxied, proxied + "no address"
	}
	return proxied, proxied + a.Unmap().WithZone("").String()
}

// forwardedAddr reads the address out of one entry of X-Forwarded-For. Some proxies put
// the port after it, or an IPv6 address in brackets. The port isn't part of whose tries
// these are.
func forwardedAddr(s string) (netip.Addr, error) {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr(), nil
	}
	if in, ok := strings.CutPrefix(s, "["); ok {
		if in, ok = strings.CutSuffix(in, "]"); ok {
			s = in
		}
	}
	return netip.ParseAddr(s)
}

// reserveLogin takes a login attempt slot, before the body is read, so
// a burst of connections can't be evaluated unmetered. Each source address
// has its own bucket (a flood from one address can't lock out another), and
// a much higher global ceiling stops a spread of addresses. part, if there is one, is a
// share of peer's bucket. It returns the
// seconds to wait if the attempt is refused.
func (f *Front) reserveLogin(peer, part string) (bool, int) {
	line := ""
	defer func() { // after the unlock: a slow log must hold up no sign-in
		if line != "" {
			f.Logf("%s", line)
		}
	}()
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	f.allFails = prune(f.allFails, now)
	keys, wait := []string{peer}, 0
	full := func(ts []time.Time, limit int) {
		if len(ts) >= limit {
			wait = max(wait, int((loginWindow-now.Sub(ts[0]))/time.Second)+1)
		}
	}
	f.fails[peer] = prune(f.fails[peer], now)
	full(f.fails[peer], loginPerIP)
	if part != "" {
		keys = append(keys, part)
		f.fails[part] = prune(f.fails[part], now)
		full(f.fails[part], loginPerPart)
	}
	full(f.allFails, loginGlobal)
	if wait > 0 {
		line = f.tellLogin(peer, now)
	} else {
		for _, k := range keys {
			f.fails[k] = append(f.fails[k], now)
		}
		f.allFails = append(f.allFails, now)
	}
	if len(f.fails) > 4096 {
		f.sweepLogins(now)
	}
	return wait == 0, wait
}

// sweepLogins drops what is older than a minute. f.mu is held.
func (f *Front) sweepLogins(now time.Time) {
	for k, v := range f.fails {
		if v = prune(v, now); len(v) == 0 {
			delete(f.fails, k)
		} else {
			f.fails[k] = v // prune moved them within the old one
		}
	}
}

// tellLogin gives the line for the log that says that logins are refused, and who used up
// the tries, at most once a minute. "": none now. f.mu is held.
func (f *Front) tellLogin(peer string, now time.Time) string {
	f.loginRefused++
	if f.Logf == nil || !f.loginTold.IsZero() && now.Sub(f.loginTold) < time.Minute {
		return ""
	}
	f.sweepLogins(now)
	var said string
	switch {
	case len(f.allFails) >= loginGlobal: // whoever is refused now may have had none of them
		said = "All tries of the last minute are used up, by: " + f.mostTries()
	case peer == proxied:
		var who []string
		for k, v := range f.fails {
			if k, ok := strings.CutPrefix(k, proxied); ok && k != "" {
				who = append(who, fmt.Sprintf("%s (%d)", k, len(v)))
			}
		}
		slices.Sort(who)
		said = "Failed tries in the last minute, by the addresses that the proxy on this machine gives: " + strings.Join(who, ", ")
	default:
		said = fmt.Sprintf("Failed tries in the last minute: %s (%d)", peer, len(f.fails[peer]))
	}
	line := fmt.Sprintf("reef sign-in: tries refused since the last line like this: %d. %s", f.loginRefused, said)
	f.loginRefused, f.loginTold = 0, now
	return line
}

// mostTries names the addresses with the most tries, and counts the others. f.mu is held.
func (f *Front) mostTries() string {
	type from struct {
		who string
		n   int
	}
	var all []from
	for k, v := range f.fails {
		if k == proxied { // all that the proxy gives together: its addresses are named
			continue
		}
		if a, ok := strings.CutPrefix(k, proxied); ok {
			k = a + " by the proxy on this machine"
		}
		all = append(all, from{k, len(v)})
	}
	slices.SortFunc(all, func(a, b from) int { return cmp.Or(b.n-a.n, strings.Compare(a.who, b.who)) })
	var who []string
	for _, x := range all[:min(len(all), loginNamed)] {
		who = append(who, fmt.Sprintf("%s (%d)", x.who, x.n))
	}
	if more := len(all) - len(who); more > 0 {
		who = append(who, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(who, ", ")
}

// releaseLogin gives back the slot of a login that succeeded.
func (f *Front) releaseLogin(peer, part string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range []string{peer, part} {
		if v := f.fails[k]; len(v) > 0 {
			f.fails[k] = v[:len(v)-1]
		}
	}
	if len(f.allFails) > 0 {
		f.allFails = f.allFails[:len(f.allFails)-1]
	}
}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// check runs authz.Check for an API call. Every API call except the stream
// (an EventSource can't set headers) must carry X-Reef-Req. The CORS
// headers go out only once the call is allowed, so a page that isn't
// entitled to the answer can't read even the refusal.
func (f *Front) check(w http.ResponseWriter, r *http.Request, a authz.Action) (api.Caller, bool) {
	secure(w)
	o := f.Origins()
	if a != authz.Stream && r.Header.Get(ReqHeader) != "1" {
		writeErr(w, &api.Error{Code: api.CodeForbidden, Message: "missing " + ReqHeader})
		return api.Caller{}, false
	}
	g, err := authz.Check(authz.Req{
		Action: a, Method: r.Method, Origin: r.Header.Get("Origin"),
		FetchSite: r.Header.Get("Sec-Fetch-Site"),
		Listener:  authz.Listener{Kind: authz.Front},
		Session:   f.hasSession(r), Origins: o,
	})
	if err != nil {
		writeErr(w, err)
		return api.Caller{}, false
	}
	if origin := r.Header.Get("Origin"); origin != "" && (origin == o.Front || o.Units[origin] != "") {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Add("Vary", "Origin")
	}
	return api.Caller{User: f.User, From: g.From, Unit: g.Unit}, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	secure(w)
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	e := api.AsError(err)
	writeJSON(w, e.Status(), api.ErrorBody{Error: *e})
}

func badRequest(w http.ResponseWriter, msg string) {
	writeErr(w, &api.Error{Code: api.CodeValidation, Message: msg})
}

func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, &api.Error{Code: api.CodeTooLarge, Message: "body too large"})
		} else {
			badRequest(w, "invalid JSON body")
		}
		return false
	}
	if dec.More() {
		badRequest(w, "invalid JSON body")
		return false
	}
	return true
}

// preflight answers OPTIONS for the origins that may use the API.
func (f *Front) preflight(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodOptions {
		return false
	}
	o := f.Origins()
	origin := r.Header.Get("Origin")
	if origin == o.Front || o.Units[origin] != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST")
		w.Header().Set("Access-Control-Allow-Headers", "X-Reef-Req, Content-Type, Last-Event-ID")
		w.Header().Set("Access-Control-Max-Age", "600")
		w.Header().Add("Vary", "Origin")
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}

func (f *Front) login(w http.ResponseWriter, r *http.Request) {
	secure(w)
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		serveShell(w, r)
		return
	}
	if f.preflight(w, r) {
		return
	}
	o := f.Origins()
	if r.Header.Get(ReqHeader) != "1" {
		writeErr(w, &api.Error{Code: api.CodeForbidden, Message: "missing " + ReqHeader})
		return
	}
	if _, err := authz.Check(authz.Req{Action: authz.Login, Method: r.Method, Origin: r.Header.Get("Origin"),
		FetchSite: r.Header.Get("Sec-Fetch-Site"), Listener: authz.Listener{Kind: authz.Front}, Origins: o}); err != nil {
		writeErr(w, err)
		return
	}
	// Only the front's own page may log in.
	if r.Header.Get("Origin") != o.Front {
		writeErr(w, &api.Error{Code: api.CodeWrongOrigin, Message: "login is from the front only"})
		return
	}
	peer, part := loginFrom(r, o.Front)
	if ok, wait := f.reserveLogin(peer, part); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		writeJSON(w, http.StatusTooManyRequests, api.ErrorBody{Error: api.Error{Code: "rate_limited", Message: "too many failed logins"}})
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	if !decode(w, r, &body) {
		return // the slot stays spent
	}
	// Compare digests: constant time whatever the lengths.
	got, want := sha256.Sum256([]byte(body.Token)), sha256.Sum256([]byte(f.Token))
	if CheckToken(f.Token) != nil || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
		writeErr(w, &api.Error{Code: api.CodeUnauthenticated, Message: "wrong token"})
		return
	}
	f.releaseLogin(peer, part)
	http.SetCookie(w, &http.Cookie{Name: session.Cookie(f.Name), Value: f.newSession(), Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || f.Secure, MaxAge: int(sessionTTL / time.Second)})
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// logout ends the caller's session. Front origin only.
func (f *Front) logout(w http.ResponseWriter, r *http.Request) {
	secure(w)
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Origin") != f.Origins().Front || r.Header.Get(ReqHeader) != "1" {
		writeErr(w, &api.Error{Code: api.CodeWrongOrigin, Message: "logout is from the front only"})
		return
	}
	f.mu.Lock()
	for _, c := range r.Cookies() {
		if c.Name == session.Cookie(f.Name) {
			delete(f.sessions, c.Value)
		}
	}
	f.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: session.Cookie(f.Name), Value: "", Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || f.Secure, MaxAge: -1})
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// serveShell answers the HTML page that loads the overlay.
func serveShell(w http.ResponseWriter, r *http.Request) {
	secure(w)
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "frame-ancestors 'none'")
	if r.Method == http.MethodHead {
		return
	}
	io.WriteString(w, shell)
}

func (f *Front) requests(w http.ResponseWriter, r *http.Request) {
	if f.preflight(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		c, ok := f.check(w, r, authz.List)
		if !ok {
			return
		}
		q := api.ListQuery{Cursor: r.URL.Query().Get("cursor")}
		if l := r.URL.Query().Get("limit"); l != "" {
			if _, err := fmt.Sscanf(l, "%d", &q.Limit); err != nil || q.Limit < 0 || q.Limit > 200 {
				badRequest(w, "limit must be 0-200")
				return
			}
		}
		res, err := f.role().Service.List(r.Context(), c, q)
		reply(w, http.StatusOK, res, err)
	case http.MethodPost:
		c, ok := f.check(w, r, authz.Create)
		if !ok {
			return
		}
		select {
		case f.creates <- struct{}{}:
			defer func() { <-f.creates }()
		default:
			w.Header().Set("Retry-After", "2")
			writeJSON(w, http.StatusServiceUnavailable, api.ErrorBody{Error: api.Error{Code: "busy", Message: "too many uploads in progress"}})
			return
		}
		in, cleanup, err := parseCreate(w, r, f.SpoolDir, fromBrowser)
		defer cleanup()
		if err != nil {
			writeErr(w, err)
			return
		}
		res, err := f.role().Service.Create(r.Context(), c, in)
		reply(w, http.StatusCreated, res, err)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func reply(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, status, v)
}

func (f *Front) request(w http.ResponseWriter, r *http.Request) {
	if f.preflight(w, r) {
		return
	}
	c, ok := f.check(w, r, authz.Get)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		writeErr(w, &api.Error{Code: api.CodeNotFound, Message: "no such request"})
		return
	}
	res, err := f.role().Service.Get(r.Context(), c, id)
	reply(w, http.StatusOK, res, err)
}

var opActions = map[string]authz.Action{
	"answer": authz.Answer, "comment": authz.Comment, "values": authz.Values, "value-list": authz.ValueList, "values-round": authz.PutValues, "start-twin": authz.StartTwin, "approve": authz.Approve, "apply-now": authz.ApplyNow, "apply-again": authz.ApplyAgain, "rollout": authz.Rollout,
	"reject": authz.Reject, "plan": authz.Plan, "plan-step": authz.Plan, "plan-steer": authz.Plan, "stop": authz.Stop, "revert": authz.Revert, "events": authz.Events, "lost": authz.Lost, "diagram": authz.Diagram,
	"pickup": authz.Pickup, "drop": authz.Drop, "share": authz.Share,
}

func (f *Front) requestOp(w http.ResponseWriter, r *http.Request) {
	if f.preflight(w, r) {
		return
	}
	id, op := r.PathValue("id"), r.PathValue("op")
	action, known := opActions[op]
	if !known {
		// A stranger learns nothing about which routes exist.
		secure(w)
		if !f.hasSession(r) {
			writeErr(w, &api.Error{Code: api.CodeUnauthenticated, Message: "no session"})
			return
		}
		writeErr(w, &api.Error{Code: api.CodeNotFound, Message: "no such route"})
		return
	}
	c, ok := f.check(w, r, action)
	if !ok {
		return
	}
	if !idRe.MatchString(id) {
		writeErr(w, &api.Error{Code: api.CodeNotFound, Message: "no such route"})
		return
	}
	ctx := r.Context()
	switch op {
	case "answer":
		var b api.AnswerBody
		if decode(w, r, &b) {
			res, err := f.role().Service.Answer(ctx, c, id, b)
			reply(w, http.StatusOK, res, err)
		}
	case "comment":
		var b api.CommentBody
		if decode(w, r, &b) {
			res, err := f.role().Service.Comment(ctx, c, id, b)
			reply(w, http.StatusOK, res, err)
		}
	case "values":
		var b api.ValuesBody
		if decode(w, r, &b) {
			res, err := f.role().Service.SetValues(ctx, c, id, b)
			reply(w, http.StatusOK, res, err)
		}
	case "values-round":
		var b api.ValuesRoundBody
		if decode(w, r, &b) {
			res, err := f.role().Service.ValuesRound(ctx, c, id, b)
			reply(w, http.StatusOK, res, err)
		}
	case "start-twin":
		res, err := f.role().Service.StartTwin(ctx, c, id)
		reply(w, http.StatusOK, res, err)
	case "value-list":
		res, err := f.role().Service.ValueList(ctx, c, id, r.URL.Query().Get("unit"))
		reply(w, http.StatusOK, res, err)
	case "approve":
		var b api.ApproveBody
		if decode(w, r, &b) {
			res, err := f.role().Service.Approve(ctx, c, id, b)
			reply(w, http.StatusOK, res, err)
		}
	case "apply-now":
		var b api.ApplyNowBody
		if decode(w, r, &b) {
			res, err := f.role().Service.ApplyNow(ctx, c, id, b)
			reply(w, http.StatusOK, res, err)
		}
	case "apply-again":
		var b api.ApplyAgainBody
		if decode(w, r, &b) {
			res, err := f.role().Service.ApplyAgain(ctx, c, id, b)
			reply(w, http.StatusOK, res, err)
		}
	case "rollout":
		var b api.RolloutBody
		if decode(w, r, &b) {
			res, err := f.role().Service.Rollout(ctx, c, id, b)
			reply(w, http.StatusOK, res, err)
		}
	case "reject":
		var b api.RejectBody
		if decode(w, r, &b) {
			res, err := f.role().Service.Reject(ctx, c, id, b)
			reply(w, http.StatusOK, res, err)
		}
	case "plan":
		var b api.PlanBody
		if decode(w, r, &b) {
			res, err := f.role().Service.ApprovePlan(ctx, c, id, b)
			reply(w, http.StatusOK, res, err)
		}
	case "plan-step":
		var b api.PlanStepBody
		if decode(w, r, &b) {
			res, err := f.role().Service.FileStep(ctx, c, id, b)
			reply(w, http.StatusCreated, res, err)
		}
	case "plan-steer":
		var b api.PlanSteerBody
		if decode(w, r, &b) {
			res, err := f.role().Service.SteerPlan(ctx, c, id, b)
			reply(w, http.StatusOK, res, err)
		}
	case "stop":
		var b api.StopBody
		if decode(w, r, &b) {
			res, err := f.role().Service.Stop(ctx, c, id, b)
			reply(w, http.StatusOK, res, err)
		}
	case "revert":
		var b api.RevertBody
		body := bufio.NewReader(r.Body)
		r.Body = struct {
			io.Reader
			io.Closer
		}{body, r.Body}
		if _, err := body.Peek(1); err != io.EOF && !decode(w, r, &b) { // it can have no body
			return
		}
		res, err := f.role().Service.Revert(ctx, c, id, b)
		reply(w, http.StatusCreated, res, err)
	case "pickup":
		var b api.PickupBody
		if decode(w, r, &b) {
			res, err := f.role().Service.Pickup(ctx, c, id, b)
			reply(w, http.StatusOK, res, err)
		}
	case "drop":
		res, err := f.role().Service.Drop(ctx, c, id)
		reply(w, http.StatusOK, res, err)
	case "share":
		res, err := f.role().Service.Share(ctx, c, id)
		reply(w, http.StatusOK, res, err)
	case "events":
		res, err := f.role().Service.Events(ctx, c, id)
		reply(w, http.StatusOK, res, err)
	case "lost":
		res, err := f.role().Service.Lost(ctx, c, id)
		reply(w, http.StatusOK, res, err)
	case "diagram":
		res, err := f.role().Service.Diagram(ctx, c, id, r.URL.Query().Get("path"))
		reply(w, http.StatusOK, res, err)
	}
}

// logicDiagram is GET /logic/diagram?unit=&task=: "Show logic". From a unit's
// page the unit is that page's own, and a unit= that names another is refused,
// not ignored; from the front it is the one given.
func (f *Front) logicDiagram(w http.ResponseWriter, r *http.Request) {
	if f.preflight(w, r) {
		return
	}
	c, ok := f.check(w, r, authz.Logic)
	if !ok {
		return
	}
	q := r.URL.Query()
	unit, task := q.Get("unit"), q.Get("task")
	if c.Unit != "" {
		if unit != "" && unit != c.Unit {
			writeErr(w, &api.Error{Code: api.CodeForbidden, Message: "not allowed from this page"})
			return
		}
		unit = c.Unit
	}
	if len(unit) > 128 || len(task) > 128 {
		badRequest(w, "unit or task too long")
		return
	}
	if unit == "" {
		badRequest(w, "unit is required")
		return
	}
	res, err := f.role().Service.LogicDiagram(r.Context(), c, unit, task)
	reply(w, http.StatusOK, res, err)
}

func (f *Front) instance(w http.ResponseWriter, r *http.Request) {
	if f.preflight(w, r) {
		return
	}
	if _, ok := f.check(w, r, authz.Instance); !ok {
		return
	}
	writeJSON(w, http.StatusOK, f.role().Instance(r.Context()))
}

// hold is POST /instance/go-back and /let-go. It answers with the instance as it is then: the units move after that.
func (f *Front) hold(do func(h Here, ctx context.Context, by, commit string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if f.preflight(w, r) {
			return
		}
		c, ok := f.check(w, r, authz.Hold)
		if !ok {
			return
		}
		var b api.HoldBody
		if !decode(w, r, &b) {
			return
		}
		now := f.role()
		if now.Here == nil {
			writeErr(w, &api.Error{Code: api.CodeWrongState, Message: "this is a builder: take a change back with a revert"})
			return
		}
		if err := do(now.Here, r.Context(), c.User, b.Commit); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, now.Instance(r.Context()))
	}
}

// stream is GET /stream: SSE, with a heartbeat comment. Subscribe has
// already filtered what the caller may see.
func (f *Front) stream(w http.ResponseWriter, r *http.Request) {
	if f.preflight(w, r) {
		return
	}
	c, ok := f.check(w, r, authz.Stream)
	if !ok {
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, errors.New("no flusher"))
		return
	}
	f.mu.Lock()
	if f.streams >= maxStreams {
		f.mu.Unlock()
		w.Header().Set("Retry-After", "5")
		writeJSON(w, http.StatusServiceUnavailable, api.ErrorBody{Error: api.Error{Code: "busy", Message: "too many streams"}})
		return
	}
	f.streams++
	f.mu.Unlock()
	defer func() { f.mu.Lock(); f.streams--; f.mu.Unlock() }()
	last := r.Header.Get("Last-Event-ID")
	if len(last) > maxLastEvent {
		badRequest(w, "Last-Event-ID too long")
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	now := f.role()
	ch, err := now.Service.Subscribe(ctx, c, last)
	if err != nil {
		writeErr(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	io.WriteString(w, ": ok\n\n")
	fl.Flush()
	hb := f.Heartbeat
	if hb <= 0 {
		hb = 15 * time.Second
	}
	tk := time.NewTicker(hb)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-now.over:
			return
		case <-tk.C:
			io.WriteString(w, ": hb\n\n")
			fl.Flush()
		case e, open := <-ch:
			if !open {
				return
			}
			// Whatever Subscribe lets through, a unit page sees only what
			// api.Visible allows it.
			if !api.Visible(c, e) {
				continue
			}
			data, err := json.Marshal(e.Data())
			if err != nil {
				continue
			}
			if e.Seq != "" {
				fmt.Fprintf(w, "id: %s\n", sseLine(e.Seq))
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", sseLine(e.Name), data)
			fl.Flush()
		}
	}
}

// sseLine keeps a field value on one line.
func sseLine(s string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}

// attachment serves a file on the cookieless path. It reads no session: the
// token in the path is the right to read it. The response is a download.
func (f *Front) attachment(w http.ResponseWriter, r *http.Request) {
	secure(w)
	rid, aid, tok := r.PathValue("rid"), r.PathValue("aid"), r.PathValue("token")
	if !idRe.MatchString(rid) || !idRe.MatchString(aid) || len(tok) > 256 {
		http.NotFound(w, r)
		return
	}
	a, body, err := f.role().Service.Attachment(r.Context(), rid, aid, tok)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer body.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", "attachment; filename="+quoteFilename(a.Name))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Cache-Control", "private, no-store")
	io.Copy(w, body)
}

func quoteFilename(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r < 0x20 || r == 0x7f || r > 0x7e || r == '"' || r == '\\':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// assets serves the HTML shell at /_reef/ and the overlay files under it.
// Browsers load a module script in CORS mode, so unit and twin pages need a
// grant to read it (it holds no secret).
func (f *Front) assets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}
	if r.URL.Path == "/_reef/" || r.URL.Path == "/_reef/index.html" {
		serveShell(w, r)
		return
	}
	if f.Assets == nil || path.Clean(r.URL.Path) != r.URL.Path {
		// The headers below are chosen by this path and the file by
		// AssetHandler's: they must be the same name, so an unclean path
		// (an encoded slash that a browser and the mux leave alone) is refused.
		http.NotFound(w, r)
		return
	}
	o := f.Origins()
	if origin := r.Header.Get("Origin"); origin != "" && (origin == o.Front || o.Units[origin] != "" || o.Twins[origin] != "") {
		w.Header().Set("Access-Control-Allow-Origin", origin)
	}
	// On every answer: the hashed files are cached for a year, and a copy the
	// front itself loaded (no Origin, so no grant) must not be used for a unit page.
	w.Header().Add("Vary", "Origin")
	secure(w)
	if strings.HasPrefix(r.URL.Path, "/_reef/diagram/") {
		diagramHeaders(w, o)
	}
	f.Assets.ServeHTTP(w, r)
}

// diagramHeaders are the headers of the diagram viewer's page and files
// (/_reef/diagram/, Nautilus's webview-ui built from a pinned commit). The
// card frames the page with sandbox="allow-scripts" and no allow-same-origin,
// so the page's origin is opaque, and the CSP says the same (a page opened
// on its own is sandboxed too). Its files are public build output, so they
// may be loaded from an opaque origin: CORP cross-origin and CORS *, where
// every other asset is same-origin. The page may make no request of any
// kind (no connect, frame, form, worker or object), run no script that isn't
// its own two files, and be framed only by the front and the unit and twin
// pages that show the card.
func diagramHeaders(w http.ResponseWriter, o authz.Origins) {
	h := w.Header()
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	h.Set("Access-Control-Allow-Origin", "*")
	anc := []string{}
	if o.Front != "" {
		anc = append(anc, o.Front)
	}
	for _, m := range []map[string]string{o.Units, o.Twins} {
		for origin := range m {
			anc = append(anc, origin)
		}
	}
	sort.Strings(anc)
	if len(anc) == 0 {
		anc = []string{"'none'"}
	}
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; "+
		"img-src data:; font-src data:; connect-src 'none'; frame-src 'none'; worker-src 'none'; object-src 'none'; "+
		"form-action 'none'; base-uri 'none'; sandbox allow-scripts; frame-ancestors "+strings.Join(anc, " "))
	h.Set("Referrer-Policy", "no-referrer")
}
