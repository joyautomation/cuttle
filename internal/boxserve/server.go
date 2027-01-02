package boxserve

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/reef/internal/boxserve/vouch"
	"github.com/joyautomation/reef/internal/report"
	"github.com/joyautomation/reef/internal/runnertoken"
)

// limits are on time, and on how much goes on at once. Variable for tests.
type limits struct {
	read  time.Duration // a whole call, its body too
	write time.Duration // an answer that isn't git's
	git   time.Duration // one git, as long as a follower waits for a fetch
	refs  time.Duration // one list of refs
	queue time.Duration // how long a call waits for its turn
	pass  time.Duration // serve's answer to a report

	answer int64 // the most bytes that one git call gets

	conns, connsEach     int // connections, and those of one address
	gits, gitsEach       int // gits that run, and calls of one box
	reports, reportsEach int // reports that are passed on, and those of one address
}

var usual = limits{read: 30 * time.Second, write: 30 * time.Second, git: 10 * time.Minute, refs: time.Minute, queue: 10 * time.Second, pass: 8 * time.Second, answer: maxAnswer,
	conns: 256, connsEach: 32, gits: 4, gitsEach: 3, reports: 32, reportsEach: 4}

// Options are what a test sets, but for Logf.
type Options struct {
	Logf func(format string, a ...any)
	// Owner is who has the settings and the key. Root but in a test, which has one user: its own, who is then also the one
	// who writes the git copy and the tokens.
	Owner int

	gitEnv []string
	limits limits
}

// Server is box-serve.
type Server struct {
	s      Settings
	logf   func(format string, a ...any)
	cert   tls.Certificate
	secret vouch.Secret
	tokens *runnertoken.GitRegistry
	git    *gitCopy
	serve  *http.Client
	l      limits

	turn    chan struct{} // has room for each git that may run
	gits    counter       // by box
	reports counter       // by address
	conns   counter       // by address

	mu   sync.Mutex
	told map[string]time.Time
}

// New checks everything that s names, and has git hand out the copy once. It refuses whatever this user could change.
func New(ctx context.Context, s Settings, o Options) (*Server, error) {
	own := o.Owner != Root
	if os.Geteuid() == 0 && !own {
		return nil, errors.New("box-serve must not run as root: give it a user of its own")
	}
	if o.limits == (limits{}) {
		o.limits = usual
	}
	b := &Server{s: s, logf: o.Logf, l: o.limits, turn: make(chan struct{}, o.limits.gits), told: map[string]time.Time{}}
	cert, p, err := ReadKey(s.Key, o.Owner)
	if err != nil {
		return nil, err
	}
	if p.String() != s.Pin {
		return nil, fmt.Errorf("the key %s has the pin %s, and the settings have another one: every box would refuse it", s.Key, p)
	}
	b.cert = cert
	if b.secret, err = vouch.Read(s.Secret); err != nil {
		return nil, err
	}
	if b.git, err = openCopy(s.Repo, own); err != nil {
		return nil, err
	}
	b.git.more = o.gitEnv
	if err := b.git.try(ctx); err != nil {
		return nil, err
	}
	if fi, err := os.Stat(s.GitTokens); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("the git tokens: %s must be a folder that box-serve's user can enter: %w", s.GitTokens, cmp.Or(err, fs.ErrInvalid))
	}
	if err := onlyRead(s.GitTokens); err != nil && !own {
		return nil, err
	}
	b.tokens = runnertoken.OpenGitRegistry(s.GitTokens, own, o.Logf)
	b.serve = &http.Client{Timeout: o.limits.pass, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 16 << 10}}
	return b, nil
}

// Serve answers on ln until ctx ends. Then it cuts off what is under way: every caller asks again.
func (b *Server) Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{Handler: b, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: b.l.read, WriteTimeout: b.l.write, IdleTimeout: 30 * time.Second,
		MaxHeaderBytes: 16 << 10, DisableGeneralOptionsHandler: true, ErrorLog: log.New(faults{b.logf}, "", 0),
		BaseContext:  func(net.Listener) context.Context { return ctx },
		TLSConfig:    &tls.Config{Certificates: []tls.Certificate{b.cert}, MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"}},
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){}, // no HTTP/2, which has many calls on one connection
	}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	err := srv.ServeTLS(&door{Listener: ln, in: &b.conns, all: b.l.conns, each: b.l.connsEach}, "", "")
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// faults passes on what net/http says of a fault in Reef, without the value that it ended with. All else it says is of
// callers, and isn't logged: anybody can cause that, as often as they like.
type faults struct {
	logf func(format string, a ...any)
}

func (f faults) Write(p []byte) (int, error) {
	if head, stack, ok := strings.Cut(string(p), "\n"); ok && strings.HasPrefix(head, "http: panic serving") {
		f.logf("a call ended in a fault of Reef's:\n%s", stack)
	}
	return len(p), nil
}

// ServeHTTP has every route there is. They are compared as they came: no path is cleaned, redirected or answered in
// another way than one that isn't there.
func (b *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if r.URL.RawPath != "" { // written in another way than it has to be
		path = ""
	}
	if box, call, ok := gitRoute(r.Method, path, r.URL.RawQuery); ok {
		b.serveGit(w, r, box, call)
		return
	}
	if r.Method == http.MethodPost && path == report.Path && r.URL.RawQuery == "" {
		b.passReport(w, r)
		return
	}
	// The routes below /box/, with which a new box sets itself up, get their place here.
	notFound(w)
}

func notFound(w http.ResponseWriter) { say(w, http.StatusNotFound, "not found") }

func say(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	io.WriteString(w, text+"\n")
}

// busy is the answer to one call too many.
func busy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	say(w, http.StatusServiceUnavailable, "busy")
}

const (
	listRefs = "info/refs"
	fetch    = "git-upload-pack"
	// gitUser is the user name that Reef's git gives with a token.
	gitUser = "x-access-token"
)

// gitRoute is a git call on /git/<box>, the address that the instance on that box has for --follow. What a push calls is
// no route.
func gitRoute(method, path, query string) (box, call string, ok bool) {
	rest, ok := strings.CutPrefix(path, "/git/")
	if !ok {
		return "", "", false
	}
	box, call, _ = strings.Cut(rest, "/")
	switch {
	case !runnertoken.ValidName(box):
		return "", "", false
	case call == listRefs:
		ok = method == http.MethodGet && query == "service="+fetch
	case call == fetch:
		ok = method == http.MethodPost && query == ""
	default:
		ok = false
	}
	return box, call, ok
}

func (b *Server) serveGit(w http.ResponseWriter, r *http.Request, box, call string) {
	// The token comes before all else: without a good one nothing is read, and nothing started.
	user, token, _ := r.BasicAuth()
	t, err := b.tokens.Lookup(token)
	switch {
	case err != nil && !errors.Is(err, runnertoken.ErrUnknown): // the file's fault, which the log has
		say(w, http.StatusServiceUnavailable, "git tokens can't be checked now")
		return
	case err != nil || t.Name != box || user != gitUser: // the same for each, and for a box that isn't there
		w.Header().Set("WWW-Authenticate", `Basic realm="reef"`)
		say(w, http.StatusUnauthorized, "a git token of this box is needed")
		return
	}
	leave, ok := b.gits.enter(box, b.l.gitsEach, 0)
	if !ok {
		busy(w)
		return
	}
	defer leave()
	var in []byte
	if call == fetch {
		if r.Header.Get("Content-Type") != "application/x-git-upload-pack-request" {
			say(w, http.StatusUnsupportedMediaType, "not what git sends")
			return
		}
		if in, err = asked(r); errors.Is(err, errTooLarge) {
			say(w, http.StatusRequestEntityTooLarge, "too large")
			return
		} else if err != nil {
			say(w, http.StatusBadRequest, "not what git sends")
			return
		}
	}
	wait := time.NewTimer(b.l.queue)
	defer wait.Stop()
	select {
	case b.turn <- struct{}{}:
		defer func() { <-b.turn }()
	case <-wait.C:
		busy(w)
		return
	case <-r.Context().Done():
		return
	}

	most := b.l.git
	if call == listRefs {
		most = b.l.refs
	}
	ctx, cancel := context.WithTimeout(r.Context(), most)
	defer cancel()
	// From here on git's time counts. That for reading would end the call's context meanwhile.
	rc := http.NewResponseController(w)
	until, _ := ctx.Deadline()
	if err := errors.Join(rc.SetReadDeadline(time.Time{}), rc.SetWriteDeadline(until.Add(time.Second))); err != nil {
		return // the connection is gone
	}
	out := &answer{w: w, kind: "application/x-git-upload-pack-result", left: b.l.answer}
	var said string
	if call == listRefs {
		out.kind, out.first = "application/x-git-upload-pack-advertisement", "001e# service=git-upload-pack\n0000"
		said, err = b.git.refs(ctx, out)
	} else {
		said, err = b.git.run(ctx, bytes.NewReader(in), out)
		said = "" // it can quote what the caller sent
	}
	began := out.end(ctx.Err() != nil)
	switch {
	case err == nil || r.Context().Err() != nil:
		return
	case ctx.Err() != nil:
		b.tell("git time", "git for %s was ended: it took longer than %v", box, most)
	default:
		b.tell("git", "git for %s failed: %v %s. Can box-serve's user read all of %s?", box, err, said, b.s.Repo)
	}
	if !began && ctx.Err() == nil {
		say(w, http.StatusInternalServerError, "git failed")
	}
}

// passReport passes a report on to serve, and serve's status back. Whose the token is, and whether the report is taken, is
// serve's to say.
func (b *Server) passReport(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Values("Authorization")
	if len(token) != 1 || !strings.HasPrefix(token[0], "Bearer "+runnertoken.InstancePrefix) || len(token[0]) > 256 {
		say(w, http.StatusUnauthorized, "an instance token is needed")
		return
	}
	from := addrOf(r.RemoteAddr)
	leave, ok := b.reports.enter(senderOf(r.RemoteAddr).String(), b.l.reportsEach, b.l.reports)
	if !ok {
		busy(w)
		return
	}
	defer leave()
	in, err := upTo(r.Body, report.MaxBody)
	if errors.Is(err, errTooLarge) {
		say(w, http.StatusRequestEntityTooLarge, "too large")
		return
	} else if err != nil {
		say(w, http.StatusBadRequest, "the report was cut off")
		return
	}
	// A call of its own, with nothing of the caller's but the token and the report. Its Host is the address itself.
	on, err := http.NewRequestWithContext(r.Context(), http.MethodPost, "http://"+b.s.RunnerAddr+report.Path, bytes.NewReader(in))
	if err != nil {
		say(w, http.StatusBadGateway, "the builder doesn't answer")
		return
	}
	on.Header.Set("Authorization", token[0])
	on.Header.Set("Content-Type", "application/json")
	on.Header.Set("User-Agent", "reef-box-serve")
	if from.IsValid() {
		if err := b.secret.Sign(on, from, in); err != nil {
			b.tell("sign", "a report goes on without its sender's address: %v", err)
		}
	}
	resp, err := b.serve.Do(on)
	if err != nil {
		if r.Context().Err() == nil {
			var u *url.Error // it names the path
			if errors.As(err, &u) {
				err = u.Err
			}
			b.tell("serve", "reef serve doesn't answer on %s, so no report reaches it: %v", b.s.RunnerAddr, err)
		}
		say(w, http.StatusBadGateway, "the builder doesn't answer")
		return
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) //nolint:errcheck // so that the connection is used again
	switch {
	case resp.StatusCode == http.StatusNoContent:
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	case resp.StatusCode >= 400:
		say(w, resp.StatusCode, "the builder's answer")
	default: // serve has no such answer
		say(w, http.StatusBadGateway, "something else than the builder answers")
	}
}

// tell logs a line, at most once a minute for each kind.
func (b *Server) tell(kind, format string, a ...any) {
	b.mu.Lock()
	was, ok := b.told[kind]
	quiet := ok && time.Since(was) < time.Minute
	if !quiet {
		b.told[kind] = time.Now()
	}
	b.mu.Unlock()
	if !quiet {
		b.logf(format, a...)
	}
}

// addrOf is the address that a connection came from, zero if it has none.
func addrOf(remote string) netip.Addr {
	a, _ := netip.ParseAddrPort(remote)
	return a.Addr().Unmap().WithZone("")
}

// senderOf is who counts as one sender: an address, or the network of an IPv6 one, of which a machine can have any.
func senderOf(remote string) netip.Addr {
	a := addrOf(remote)
	if a.Is6() {
		if p, err := a.Prefix(64); err == nil {
			return p.Addr()
		}
	}
	return a
}

// counter counts what goes on at once, in all and for each name.
type counter struct {
	mu  sync.Mutex
	n   int
	per map[string]int
}

// enter counts one more, until leave is called, unless there are each of that name or all in all already. 0 for all: any
// number.
func (c *counter) enter(name string, each, all int) (leave func(), ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.per[name] >= each || all > 0 && c.n >= all {
		return nil, false
	}
	if c.per == nil {
		c.per = map[string]int{}
	}
	c.n++
	c.per[name]++
	return sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.n--
		if c.per[name]--; c.per[name] == 0 {
			delete(c.per, name)
		}
	}), true
}
