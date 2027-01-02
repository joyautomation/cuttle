package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/reef/internal/authz"
)

// Guard is who may do what on a unit's own port. Its
// zero value refuses every call.
type Guard struct {
	// Kind is authz.Unit or authz.Twin, and ID the unit, or the twin's
	// request id.
	Kind authz.Kind
	ID   string
	// Name is the unit's name, for the log.
	Name string
	// Own is the listener's own origin, as browsers send it.
	Own string
	// All asks for a sign-in for everything, reading included.
	All bool
	// Origins is a fresh snapshot of every listener's origin.
	Origins func() authz.Origins
	// SignedIn says who the call's Reef session is (front.SignedIn). Nil:
	// nobody is ever signed in.
	SignedIn func(*http.Request) (user string, ok bool)
	// Logf gets one line for each write that needed a sign-in.
	Logf func(format string, a ...any)
	// Recheck is how often an open read is checked again with All
	// (default 5s): a live stream ends soon after its person signs out.
	Recheck time.Duration
	// refusalsFor is how long one count of refused writes lasts (default a
	// minute; tests shorten it).
	refusalsFor time.Duration
}

type ctxKey int

const (
	ctxOwnPage  ctxKey = iota // the call is a write from the listener's own page
	ctxSignedIn               // the call came with a Reef session
)

func (g Guard) signedIn(r *http.Request) (string, bool) {
	if g.SignedIn == nil {
		return "", false
	}
	return g.SignedIn(r)
}

// wrap decides each call before h, which forwards it: nothing in the
// request has been changed yet.
func (g Guard) wrap(front string, h http.Handler) http.Handler {
	front = strings.TrimRight(front, "/")
	lim := &refusals{every: g.refusalsFor}
	if lim.every <= 0 {
		lim.every = time.Minute
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// CONNECT, "OPTIONS *" and an opaque target ("http:api/program")
		// have no path the rule can judge, and naut would still get one.
		if r.URL.Opaque != "" || !strings.HasPrefix(r.URL.Path, "/") {
			http.Error(w, "bad request target", http.StatusBadRequest)
			return
		}
		user, session := g.signedIn(r)
		var origins authz.Origins
		if g.Origins != nil {
			origins = g.Origins()
		}
		action, name := classifyCall(r)
		write := action != authz.PortRead
		logged := write && authz.PortReq{Req: authz.Req{Action: action}, All: g.All}.NeedsSession()
		if !g.hostOK(r.Host) {
			if logged {
				g.logRefused(lim, user, r.Method, name, "refused 403 wrong_host")
			}
			msg := "Reef serves this unit by its address only, not by a name"
			if g.Own != "" {
				msg += ": open " + g.Own + "/"
			}
			answer(w, r, http.StatusForbidden, msg)
			return
		}
		req := authz.PortReq{
			Req: authz.Req{Action: action, Method: r.Method, Origin: r.Header.Get("Origin"),
				FetchSite: r.Header.Get("Sec-Fetch-Site"), Listener: authz.Listener{Kind: g.Kind, Unit: g.ID},
				Session: session, Origins: origins},
			Own:           g.Own,
			All:           g.All,
			Authorization: len(r.Header.Values("Authorization")) > 0,
			OpensPage: r.Header.Get("Sec-Fetch-Mode") == "navigate" && (r.Header.Get("Sec-Fetch-Dest") == "document" ||
				g.Kind == authz.Twin && r.Header.Get("Sec-Fetch-Dest") == "iframe"),
		}
		if len(r.Header.Values("Origin")) > 1 {
			req.Origin = "more than one"
		}
		if err := authz.CheckPort(req); err != nil {
			e, _ := authz.IsRefusal(err)
			if logged {
				g.logRefused(lim, user, r.Method, name, fmt.Sprintf("refused %d %s", e.Status(), e.Code))
			}
			g.refuse(w, r, front, action, e)
			return
		}
		ctx := r.Context()
		if write && req.Origin != "" {
			ctx = context.WithValue(ctx, ctxOwnPage, true)
		}
		if session {
			ctx = context.WithValue(ctx, ctxSignedIn, true)
		}
		if g.All && !write {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			go g.watch(ctx, cancel, r)
		}
		if !logged {
			h.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			out := "cut off"
			if sw.status != 0 {
				out = fmt.Sprint(sw.status)
			}
			g.log(user, r.Method, name, out)
		}()
		h.ServeHTTP(sw, r.WithContext(ctx))
	})
}

// hostOK reports whether a call's Host is one this port goes by: an IP
// address, localhost, or its own origin's. Any other name is refused: a page
// on a site whose name was pointed at this address (DNS rebinding) is of one
// origin with the port, and could read all of it. naut has this check, but
// sees only the Host the proxy writes. No Host at all (HTTP/1.0) is no
// browser; a Host that has only a port, or a port that is no number, is
// refused.
func (g Guard) hostOK(hostport string) bool {
	if hostport == "" {
		return true
	}
	host, ok := hostName(hostport)
	if !ok {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	own, err := url.Parse(g.Own)
	return err == nil && strings.EqualFold(host, own.Hostname())
}

// hostName is a Host header without its port and without an IPv6 address's
// brackets; false when there is no name or the port is none.
func hostName(h string) (string, bool) {
	if n, port, err := net.SplitHostPort(h); err == nil {
		_, err := strconv.ParseUint(port, 10, 16)
		return n, n != "" && (port == "" || err == nil)
	}
	if n, ok := strings.CutPrefix(h, "["); ok {
		if h, ok = strings.CutSuffix(n, "]"); !ok {
			return "", false
		}
	}
	return h, h != ""
}

// credential says whether the call's path or query may hold a credential:
// naut's alarm links (the token is in the path) and its sign-in with a
// provider (a one-time code is in the query). shown is the path for the log
// when the path itself holds it, else "".
//
// It walks the path as naut reads it, decoded, and looks at every step: no
// other spelling (an encoded letter, a double slash, a ".." after the token)
// shows the token.
func credential(r *http.Request) (yes bool, shown string) {
	var at []string
	for _, seg := range strings.Split(r.URL.Path, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			at = at[:max(0, len(at)-1)]
			continue
		}
		at = append(at, seg)
		switch {
		case len(at) == 1 && (seg == "auth" || seg == "alarm-inbound"):
			yes = true
		case len(at) == 2 && at[0] == "alarm-ack":
			return true, "/alarm-ack/…"
		case len(at) == 3 && at[0] == "alarm-inbound" && at[1] == "voice":
			return true, "/alarm-inbound/voice/…"
		}
	}
	return yes, ""
}

// classifyCall says what a call does, and its path as the log may show it.
func classifyCall(r *http.Request) (authz.Action, string) {
	p := r.URL.EscapedPath()
	name := p
	if _, shown := credential(r); shown != "" {
		name = shown
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return authz.PortRead, name
	}
	if _, ok := operatorWrite(r.Method, p); ok {
		return authz.PortOperate, name
	}
	return authz.PortChange, name
}

// watch ends an open read once its session is gone.
func (g Guard) watch(ctx context.Context, cancel context.CancelFunc, r *http.Request) {
	every := g.Recheck
	if every <= 0 {
		every = 5 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, ok := g.signedIn(r); !ok {
				cancel()
				return
			}
		}
	}
}

// refusals counts a port's refused writes by callers with no session: anyone
// can send those, and they must not fill the log.
type refusals struct {
	every time.Duration // how long one count lasts

	mu    sync.Mutex
	since time.Time
	n     int // since then
}

// maxRefusals is how many of them a port logs in a minute.
const maxRefusals = 10

// take reports whether the next one is logged. If some are not, lost gets
// their number when the time is up.
func (l *refusals) take(lost func(n int)) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	// A count that went over the cap ends with its timer and not here, so
	// none is missed.
	if l.n <= maxRefusals && time.Since(l.since) >= l.every {
		l.since, l.n = time.Now(), 0
	}
	l.n++
	if l.n == maxRefusals+1 {
		time.AfterFunc(l.every-time.Since(l.since), func() {
			l.mu.Lock()
			n := l.n - maxRefusals
			l.n, l.since = 0, time.Time{}
			l.mu.Unlock()
			lost(n)
		})
	}
	return l.n <= maxRefusals
}

// logRefused is log for a refused write. A signed-in person's is always
// logged.
func (g Guard) logRefused(lim *refusals, user, method, path, outcome string) {
	if user == "" && !lim.take(func(n int) {
		g.logf(`person="-" unit=%q outcome="%d more refused, not logged"`, g.unitName(), n)
	}) {
		return
	}
	g.log(user, method, path, outcome)
}

func cut(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func (g Guard) log(user, method, path, outcome string) {
	if user == "" {
		user = "-"
	}
	g.logf("person=%q unit=%q method=%q path=%q outcome=%q", user, g.unitName(), cut(method, 20), cut(path, 200), outcome)
}

// unitName is the unit as the log names it.
func (g Guard) unitName() string {
	if g.Kind == authz.Twin {
		return g.Name + " (twin of " + g.ID + ")"
	}
	return g.Name
}

func (g Guard) logf(format string, a ...any) {
	if g.Logf != nil {
		g.Logf("unit write: %s "+format, append([]any{time.Now().UTC().Format(time.RFC3339)}, a...)...)
	}
}

// refuse answers a refused call: what to do about it, and where.
func (g Guard) refuse(w http.ResponseWriter, r *http.Request, front string, a authz.Action, e *authz.Error) {
	w.Header().Set("Cache-Control", "no-store")
	login := front + "/_reef/login"
	if g.Kind == authz.Unit {
		login += "?unit=" + url.QueryEscape(g.ID)
	}
	if e.Code == authz.CodeUnauthenticated && a == authz.PortRead && opensPage(r) {
		if secret, _ := credential(r); g.Kind == authz.Unit && !secret {
			login += "&path=" + url.QueryEscape(r.URL.RequestURI())
		}
		http.Redirect(w, r, login, http.StatusSeeOther)
		return
	}
	var msg string
	switch {
	case e.Code == authz.CodeUnauthenticated && a == authz.PortChange:
		msg = "Sign in to Reef to change this unit's program or configuration: " + login
	case e.Code == authz.CodeUnauthenticated:
		msg = "Sign in to Reef to use this unit: " + login
	case g.Kind == authz.Twin && a == authz.PortChange:
		msg = "This is a twin: it runs the change under review, so its program and configuration can't be changed here. Comment on the request instead."
	default:
		msg = "Reef takes this only from the unit's own page"
		if g.Own != "" {
			msg += ": open " + g.Own + "/"
		}
	}
	answer(w, r, e.Status(), msg)
}

// answer refuses a call with msg.
func answer(w http.ResponseWriter, r *http.Request, status int, msg string) {
	w.Header().Set("Cache-Control", "no-store")
	if strings.HasPrefix(r.URL.Path, "/api/") {
		// naut's pages and its kit show the "error" of a JSON answer.
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(status)
		if r.Method != http.MethodHead {
			json.NewEncoder(w).Encode(map[string]string{"error": msg})
		}
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		io.WriteString(w, msg+"\n")
	}
}

// opensPage reports a browser opening a page: Sec-Fetch-Mode, or, from one
// that sends no Sec-Fetch headers (plain http by IP is no secure context), a
// GET that accepts HTML. It only picks a redirect over a 401.
func opensPage(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if m := r.Header.Get("Sec-Fetch-Mode"); m != "" {
		return m == "navigate"
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// statusWriter remembers the status for the log.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 && code >= 200 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }
