// Package twin runs a request's twin: each touched unit's sim
// manifest, from the export of the ingested commit, in the twin sandbox,
// behind a proxied listener whose overlay is in twin mode.
package twin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/links"
	"github.com/joyautomation/reef/internal/proxy"
	"github.com/joyautomation/reef/internal/sandbox"
	"github.com/joyautomation/reef/internal/serve"
)

// DefaultIdle is how long a twin lives with no requests.
const DefaultIdle = 30 * time.Minute

// innerPort is naut's port inside the sandbox's own network namespace.
const innerPort = 18080

// sockName is the forward's socket in a twin's own folder.
const sockName = "t.sock"

// NautPath is where naut is inside the twin's sandbox: the gate's place.
const NautPath = "/reef-bin/naut"

// Manager implements contract.Twins.
type Manager struct {
	Runner      sandbox.Runner
	Naut        string // the naut binary on the host (absolute, or a name on PATH); bound read-only at NautPath
	StateDir    string // twins' scratch lives under it
	Pool        *serve.Pool
	Host        string // where listeners bind and links point, default 127.0.0.1
	FrontOrigin string
	Idle        time.Duration // default DefaultIdle
	Grace       time.Duration // default sandbox.DefaultGrace
	// Guard is who may do what on the twins' ports:
	// All, SignedIn, Origins and Logf. Each listener adds what it is itself.
	Guard proxy.Guard
	// Most is how many requests can have a twin at once, default DefaultMost.
	Most int
	// FreeMemory is what the machine has left. Nil, or an error: only Most counts.
	FreeMemory func() (int64, error)
	// Freed, when not nil, is called after each twin that has ended and given its place back. Set before the first Start.
	Freed func()

	stopLimit  time.Duration // for tests, default sandbox.StopLimit
	startLimit time.Duration // for tests, default defaultStart
	bannerWait time.Duration // for tests, default 5 s
	saveLimit  time.Duration // for tests, default defaultSave
	setLimit   time.Duration // for tests, default defaultSet

	mu    sync.Mutex
	twins map[string]*twin
}

var _ contract.Twins = (*Manager)(nil)

type twin struct {
	req      string
	commit   string
	run      uint64
	units    []*unit
	last     atomic.Int64   // unix nanos of the last request start or end through a listener
	inflight atomic.Int64   // requests being served (a held-open SSE counts as use)
	told     sync.WaitGroup // until each unit has ended, and that is told
	stop     chan struct{}
	stopped  sync.Once
}

type unit struct {
	name    string
	h       sandbox.Handle
	ln      net.Listener
	srv     *http.Server
	lease   *serve.Lease
	scr     string
	sockDir string
	exited  chan struct{}
	waitErr error         // from Wait; set before exited closes
	signIn  bool          // its manifest asks who somebody is: it takes values by a new start only
	setting chan struct{} // holds one Set at a time
}

// Start replaces any twin the request has and starts one per unit. It is
// not safe against a concurrent Stop or Start for the same request id; the
// builder runs one request at a time in phase 1. A request that has a twin keeps
// its place: only another one is held to Most and FreeMemory (Place).
func (m *Manager) Start(ctx context.Context, spec contract.TwinSpec) ([]contract.TwinLink, error) {
	if err := validName(spec.RequestID); err != nil {
		return nil, err
	}
	if err := m.Place(spec); err != nil {
		return nil, err
	}
	m.Stop(spec.RequestID)
	t := &twin{req: spec.RequestID, commit: spec.Commit, run: spec.Run, stop: make(chan struct{})}
	t.last.Store(time.Now().UnixNano())
	var links []contract.TwinLink
	for _, name := range spec.Units {
		if err := validName(name); err != nil {
			return nil, err
		}
	}
	// At once: each waits for its naut.
	units := make([]*unit, len(spec.Units))
	got := make([]contract.TwinLink, len(spec.Units))
	errs := make([]error, len(spec.Units))
	var wg sync.WaitGroup
	for i, name := range spec.Units {
		wg.Go(func() { units[i], got[i], errs[i] = m.startUnit(ctx, t, spec, name) })
	}
	wg.Wait()
	for i, u := range units {
		if errs[i] == nil {
			t.units = append(t.units, u)
			links = append(links, got[i])
		}
	}
	var failed []error
	for i, err := range errs {
		if err != nil {
			failed = append(failed, fmt.Errorf("twin %s/%s: %w", spec.RequestID, spec.Units[i], err))
		}
	}
	if len(failed) > 0 {
		m.teardown(t)
		return nil, errors.Join(failed...)
	}
	m.mu.Lock()
	if m.twins == nil {
		m.twins = map[string]*twin{}
	}
	m.twins[spec.RequestID] = t
	m.mu.Unlock()
	gone := spec.Gone
	if gone == nil {
		gone = func(contract.TwinNote) {}
	}
	go m.watchIdle(t, gone)
	go m.watchAll(ctx, t, gone)
	return links, nil
}

// use says that t is used until the returned func is called, and then starts its idle time anew.
func (t *twin) use() (done func()) {
	t.inflight.Add(1)
	t.last.Store(time.Now().UnixNano())
	return func() {
		t.last.Store(time.Now().UnixNano())
		t.inflight.Add(-1)
	}
}

// watchAll gives t's place back when each of its units has ended by itself: it is nothing anymore that a page could show.
func (m *Manager) watchAll(ctx context.Context, t *twin, gone func(contract.TwinNote)) {
	t.told.Wait()
	if ctx.Err() != nil || t.stopping() {
		return
	}
	gone(contract.TwinNote{})
	m.end(t)
}

func validName(s string) error {
	if s == "" || len(s) > 63 || s == "." || s == ".." {
		return fmt.Errorf("invalid name %q", s)
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return fmt.Errorf("invalid name %q", s)
		}
	}
	return nil
}

func (m *Manager) startUnit(ctx context.Context, t *twin, spec contract.TwinSpec, name string) (*unit, contract.TwinLink, error) {
	u := &unit{name: name, exited: make(chan struct{}), setting: make(chan struct{}, 1)}
	scr := filepath.Join(m.StateDir, "twin", spec.RequestID, name)
	u.scr = scr
	fail := func(err error) (*unit, contract.TwinLink, error) {
		m.closeUnit(u)
		return nil, contract.TwinLink{}, err
	}
	if err := os.RemoveAll(scr); err != nil {
		return fail(err)
	}
	if err := os.MkdirAll(scr, 0o700); err != nil {
		return fail(err)
	}
	// naut writes into its project dir (the HMI build, audit, retain), so
	// the twin runs from a private copy of the export, in its scratch dir.
	// Only this unit and system.yaml are copied, so a twin of one unit
	// can't read the others.
	proj := filepath.Join(scr, "project")
	if err := copyTree(filepath.Join(spec.ExportDir, "units", name), filepath.Join(proj, "units", name)); err != nil {
		return fail(fmt.Errorf("copying the unit: %w", err))
	}
	if err := copyTree(filepath.Join(spec.ExportDir, "system.yaml"), filepath.Join(proj, "system.yaml")); err != nil {
		return fail(fmt.Errorf("copying system.yaml: %w", err))
	}
	if _, err := os.Stat(filepath.Join(proj, "units", name, "nautilus.yaml")); err != nil {
		return fail(fmt.Errorf("unit has no nautilus.yaml in the export"))
	}
	// Before Prepare, which writes the manifest anew: these are the files that the values were read from.
	left, err := writeValues(filepath.Join(proj, "units", name), spec.Values[name])
	if err != nil {
		return fail(err)
	}
	u.signIn = asksWho(filepath.Join(proj, "units", name))
	// No broker: a twin reaches nobody.
	if err := links.Prepare(filepath.Join(proj, "units", name), name, ""); err != nil {
		return fail(err)
	}
	// The forward's socket lives in a host-only 0700 directory that is never
	// bound into the sandbox. The twin runs unapproved code: a socket inside
	// its scratch dir could be replaced by a symlink to any socket the reef
	// user can reach (the model proxy's, the ssh agent's), and the proxy
	// would dial it. (The short temp path also keeps it under the unix
	// socket path limit.)
	sd, err := os.MkdirTemp("", "reef-twin-")
	if err != nil {
		return fail(err)
	}
	u.sockDir = sd
	sock := filepath.Join(sd, sockName)
	naut, err := m.nautPath()
	if err != nil {
		return fail(err)
	}
	lease, err := m.Pool.AcquireTwin("twin:" + spec.RequestID + ":" + name)
	if err != nil {
		return fail(err)
	}
	u.lease = lease
	// Never without sim-only: the unapproved change would then choose whether
	// the barrier is on.
	out := newSaid()
	h, err := m.Runner.Start(ctx, sandbox.Spec{
		Profile:   sandbox.Twin,
		Argv:      simArgs(),
		Stdout:    out,
		Stderr:    out,
		ReadOnly:  []sandbox.Bind{{Src: naut, Dst: NautPath}},
		Env:       map[string]string{"NAUTILUS_ADDR": fmt.Sprintf("127.0.0.1:%d", innerPort)},
		ReadWrite: []sandbox.Bind{{Src: scr, Dst: "/scratch"}},
		Dir:       "/scratch/project/units/" + name,
		Forwards:  []sandbox.Forward{{Dir: sandbox.In, Port: innerPort, Socket: sock}},
	})
	if err != nil {
		return fail(err)
	}
	u.h = h
	go func() { _, u.waitErr = h.Wait(); close(u.exited) }()
	// Nobody reaches the twin before its naut has said what it runs as.
	f, no := m.started(ctx, sock, out, u.exited)
	if no != nil {
		no.Unit = name
		if h := out.helperSaid(); h != "" {
			log.Printf("reef: twin %s/%s: no start: %s", spec.RequestID, name, h)
		}
		return fail(no)
	}
	host := m.Host
	if host == "" {
		host = "127.0.0.1"
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(lease.Port)))
	if err != nil {
		return fail(err)
	}
	u.ln = ln
	target, _ := url.Parse("http://twin.invalid")
	own := serve.Origin(host, lease.Port)
	g := m.Guard
	g.Kind, g.ID, g.Name, g.Own = authz.Twin, spec.RequestID, name, own
	px := proxy.New(proxy.Config{Guard: g, Target: target, FrontOrigin: m.FrontOrigin, Twin: true, Socket: sock})
	u.srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer t.use()()
		px.ServeHTTP(w, r)
	}), ReadHeaderTimeout: 10 * time.Second}
	go u.srv.Serve(ln)
	t.told.Go(func() {
		<-u.exited
		if spec.Ended != nil {
			watchEnd(ctx, t, u, out, spec.Ended)
		}
	})
	ran := contract.TwinRan{Left: left}
	if ran.Values, err = m.holds(ctx, u); err != nil {
		log.Printf("reef: twin %s/%s: what its setpoints have isn't known: %v", spec.RequestID, name, err)
	}
	return u, contract.TwinLink{Unit: name, URL: own + "/", Notes: f.notes(), Ran: ran}, nil
}

// watchEnd tells when u's naut ends by itself. An end that Reef brought about is
// none: a teardown closes t.stop first, and ctx's end kills the sandbox.
func watchEnd(ctx context.Context, t *twin, u *unit, out *said, ended func(string, contract.TwinNote)) {
	if ctx.Err() != nil || t.stopping() {
		return
	}
	words := out.ending()
	// words apart from the rest: the log's cut must not take their end.
	log.Printf("reef: twin %s/%s: naut ended: %s", t.req, u.name, words)
	log.Printf("reef: twin %s/%s: wait: %v; its last lines: %s; helper: %s", t.req, u.name, u.waitErr, out.last(), out.helperSaid())
	ended(u.name, contract.TwinNote{Text: endText(u.waitErr), Naut: words})
}

// endText is the card's line for a unit that ended by itself, with Reef's
// reason when its own limit ended it.
func endText(err error) string {
	how := "naut ended after this twin had started"
	switch {
	case errors.Is(err, sandbox.ErrOOM):
		// Its own limit, or the machine had none left: the error is one.
		how = "This twin was ended after it had started, because memory ran out: it passed its limit, or the machine had too little left"
	case errors.Is(err, sandbox.ErrDiskCap):
		how = "Reef ended this twin after it had started, because its files passed their size limit, or the disk under them ran too low on free space"
	}
	return how + ", so the twin no longer answers. Reef does not start it again."
}

func (m *Manager) closeUnit(u *unit) {
	if u.srv != nil {
		u.srv.Close()
	} else if u.ln != nil {
		u.ln.Close()
	}
	if u.h != nil {
		left, err := sandbox.End(u.h, cmp.Or(m.Grace, sandbox.DefaultGrace), cmp.Or(m.stopLimit, sandbox.StopLimit))
		if err != nil {
			log.Printf("reef: twin %s: stop: %v", u.name, err)
		}
		if left != nil {
			m.leave(u, left)
		}
	}
	u.lease.Release() // the port is the listener's, and that is closed
	if u.scr != "" {
		os.RemoveAll(u.scr)
	}
	if u.sockDir != "" {
		os.RemoveAll(u.sockDir)
	}
}

// leave gives up on the end of a twin's unit, so that it holds up nobody: it has no
// network but its own, and its listener is closed. Its folder moves out of the way of
// the request's next twin, since what is left may still write there.
func (m *Manager) leave(u *unit, left *sandbox.Left) {
	log.Printf("reef: twin %s: something of %s is still alive after it was stopped. Reef goes on without its end", u.name, left)
	aside, err := os.MkdirTemp(filepath.Dir(u.scr), u.name+".left-") // no unit's name has a dot
	if err == nil {
		err = os.Rename(u.scr, filepath.Join(aside, "scratch"))
	}
	if err != nil {
		log.Printf("reef: twin %s: moving its folder away: %v", u.name, err)
	}
	go func() {
		for !left.Gone() {
			time.Sleep(time.Second)
		}
		log.Printf("reef: twin %s: %s has ended", u.name, left)
		if aside != "" {
			wipe(aside)
		}
	}()
}

func (m *Manager) teardown(t *twin) {
	t.stopped.Do(func() {
		close(t.stop)
		var wg sync.WaitGroup // at once: together they take no longer than one
		for _, u := range t.units {
			wg.Go(func() { m.closeUnit(u) })
		}
		wg.Wait()
	})
}

// Stop stops the request's twin, if it has one. It returns in time, also when
// something of the twin doesn't end.
func (m *Manager) Stop(requestID string) error {
	m.mu.Lock()
	t := m.twins[requestID]
	m.mu.Unlock()
	if t != nil {
		m.end(t)
	}
	return nil
}

// end tears t down and then forgets it. Until then it stays in m.twins, so that a
// Stop or a Start that comes meanwhile waits for the teardown under way (teardown
// does its work once) instead of having its folder removed by it.
func (m *Manager) end(t *twin) {
	m.teardown(t)
	m.mu.Lock()
	mine := m.twins[t.req] == t
	if mine {
		delete(m.twins, t.req)
	}
	m.mu.Unlock()
	if mine && m.Freed != nil {
		m.Freed()
	}
}

// stopping says whether Reef is ending t, or has ended it.
func (t *twin) stopping() bool {
	select {
	case <-t.stop:
		return true
	default:
		return false
	}
}

// Origins lists the origin of every running twin listener, with its
// request id, for authz.Check.
func (m *Manager) Origins() map[string]string {
	host := m.Host
	if host == "" {
		host = "127.0.0.1"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]string{}
	for req, t := range m.twins {
		if t.stopping() {
			continue // its ports are given back one by one, and may be another's
		}
		for _, u := range t.units {
			if u.lease != nil {
				out[serve.Origin(host, u.lease.Port)] = req
			}
		}
	}
	return out
}

// StopAll stops every twin (reef stopping).
func (m *Manager) StopAll() {
	m.mu.Lock()
	all := slices.Collect(maps.Values(m.twins))
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, t := range all {
		wg.Go(func() { m.end(t) })
	}
	wg.Wait()
}

func (m *Manager) watchIdle(t *twin, gone func(contract.TwinNote)) {
	idle := m.Idle
	if idle <= 0 {
		idle = DefaultIdle
	}
	tick := idle / 4
	if tick > time.Minute {
		tick = time.Minute
	}
	if tick < time.Millisecond {
		tick = time.Millisecond
	}
	tk := time.NewTicker(tick)
	defer tk.Stop()
	for {
		select {
		case <-t.stop:
			return
		case <-tk.C:
			if t.inflight.Load() == 0 && time.Since(time.Unix(0, t.last.Load())) >= idle {
				log.Printf("reef: twin %s idle for %s, stopping", t.req, idle)
				// Before it stops: whoever asks for it from here on gets a new one.
				gone(contract.TwinNote{Text: fmt.Sprintf("Reef stopped this twin after %d minutes without use.", int(idle.Minutes()))})
				m.end(t)
				return
			}
		}
	}
}

// copyTree copies regular files and directories from src to dst. Anything
// else (symlinks, devices) is an error: an export has none.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(out, 0o755)
		case d.Type().IsRegular():
			in, err := os.Open(p)
			if err != nil {
				return err
			}
			defer in.Close()
			if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, in); err != nil {
				f.Close()
				return err
			}
			return f.Close()
		default:
			return errors.New("not a regular file: " + rel)
		}
	})
}
