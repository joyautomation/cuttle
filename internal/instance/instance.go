// Package instance wires one reef instance: the unit listeners, the
// reconciler, the twins, /instance and run.json.
package instance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/proxy"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/twin"
)

// NautWatch says how naut differs from the one that Reef started with: Moved from the last
// look, waiting for nothing; Now from one made for the call, and false when none came in time.
type NautWatch interface {
	Moved() string
	Now(context.Context) (string, bool)
}

// Instance is the runtime of one reef instance.
type Instance struct {
	Name        string
	StateDir    string
	Host        string // where listeners bind and links point, default 127.0.0.1
	FrontOrigin string
	Pool        *serve.Pool
	Sup         *serve.Supervisor
	Nauts       *serve.NautHost
	Rec         *reconcile.Reconciler
	// Twins is nil on an instance that follows. Once the instance serves, only SetTwins sets it.
	Twins *twin.Manager
	// Naut, when there is one, watches naut for api.InstanceStatus.NautMoved.
	Naut NautWatch
	// UnitTree gives the tree id of units/<unit> at a commit (gitws's
	// Repo.UnitTree), for /instance's tree. Nil: no trees.
	UnitTree func(ctx context.Context, commit, unit string) (string, error)
	// Guard is who may do what on the units' ports:
	// All, SignedIn and Logf. Each listener adds what it is itself.
	Guard proxy.Guard

	mu    sync.Mutex
	units map[string]*listener

	treeMu sync.Mutex
	trees  map[[2]string]string // (commit, unit) -> tree: a commit's tree never changes
}

type listener struct {
	unit  string
	lease *serve.Lease
	srv   *http.Server
	url   string
}

func (i *Instance) host() string {
	if i.Host == "" {
		return "127.0.0.1"
	}
	return i.Host
}

// Apply converges to the request and then to the listeners: it is the
// contract.Applier the builder calls after a merge.
func (i *Instance) Apply(ctx context.Context, req contract.ApplyRequest) (contract.ApplyResult, error) {
	res, err := i.Rec.Apply(ctx, req)
	if err == nil && res.OK && req.To == nil { // with To, no commit is what every unit runs
		if err := i.saveLast(req.Commit); err != nil {
			fmt.Fprintln(os.Stderr, "reef: noting the commit that every unit runs:", err)
		}
	}
	i.follow()
	return res, err
}

// Release stops a unit that goes to another instance.
func (i *Instance) Release(ctx context.Context, unit string) (reconcile.Released, error) {
	out, err := i.Rec.Release(ctx, unit)
	i.follow()
	return out, err
}

// follow brings the rest to the units that run now.
func (i *Instance) follow() {
	i.syncListeners()
	if i.Pool != nil {
		running := i.Nauts.Running()
		i.Pool.UnitsStarted(len(running) + len(failedDown(running, i.Rec.Units(), i.Rec.LastApply)))
	}
	i.writeRunJSON()
}

var _ contract.Applier = (*Instance)(nil)

func (i *Instance) lastPath() string { return filepath.Join(i.StateDir, "last-applied") }

// saveLast notes the commit of an apply that was OK on every unit, for the next start.
func (i *Instance) saveLast(commit string) error {
	tmp := i.lastPath() + ".tmp"
	if err := os.WriteFile(tmp, []byte(commit+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, i.lastPath())
}

// Last is what saveLast noted, "" when there is none or it can't be read. The caller
// checks that it is a commit it knows.
func (i *Instance) Last() string {
	b, err := os.ReadFile(i.lastPath())
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(os.Stderr, "reef: the commit that every unit ran last can't be read:", err)
		}
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ForgetLast removes what saveLast noted.
func (i *Instance) ForgetLast() error {
	if err := os.Remove(i.lastPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// syncListeners opens a stable listener for every running unit and closes
// the ones of units that no longer run.
func (i *Instance) syncListeners() {
	running := i.Nauts.Running()
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.units == nil {
		i.units = map[string]*listener{}
	}
	for unit := range running {
		if _, ok := i.units[unit]; ok {
			continue
		}
		l, err := i.openListener(unit)
		if err != nil {
			fmt.Fprintf(os.Stderr, "reef: listener for %s: %v\n", unit, err)
			continue
		}
		i.units[unit] = l
	}
	for unit, l := range i.units {
		if _, ok := running[unit]; !ok {
			l.srv.Close()
			l.lease.Release()
			delete(i.units, unit)
		}
	}
}

func (i *Instance) openListener(unit string) (*listener, error) {
	lease, err := i.Pool.Acquire("listener:" + unit)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(i.host(), strconv.Itoa(lease.Port)))
	if err != nil {
		lease.Release()
		return nil, err
	}
	own := serve.Origin(i.host(), lease.Port)
	g := i.Guard
	g.Kind, g.ID, g.Name, g.Own, g.Origins = authz.Unit, unit, unit, own, i.Origins
	px := proxy.New(proxy.Config{
		FrontOrigin: i.FrontOrigin,
		Guard:       g,
		Resolve: func() *url.URL {
			p := i.Nauts.Port(unit)
			if p == 0 {
				return nil
			}
			return &url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", p)}
		},
	})
	l := &listener{unit: unit, lease: lease, url: own,
		srv: &http.Server{Handler: px, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}}
	go l.srv.Serve(ln)
	return l, nil
}

// GuardTwins gives m the guard of the units' ports: who may do what on a twin is decided as on a unit.
func (i *Instance) GuardTwins(m *twin.Manager) {
	m.Guard = i.Guard
	m.Guard.Origins = i.Origins
}

// SetTwins gives twins to an instance that serves already and has none. m hasn't started one yet. Not
// after Close, which would leave them running.
func (i *Instance) SetTwins(m *twin.Manager) {
	i.GuardTwins(m)
	i.mu.Lock()
	defer i.mu.Unlock()
	i.Twins = m
}

// Origins is a fresh snapshot of the listeners' origins for authz.Check.
func (i *Instance) Origins() authz.Origins {
	o := authz.Origins{Front: i.FrontOrigin, Units: map[string]string{}, Twins: map[string]string{}}
	i.mu.Lock()
	for u, l := range i.units {
		o.Units[l.url] = u
	}
	twins := i.Twins
	i.mu.Unlock()
	if twins != nil {
		for origin, req := range twins.Origins() {
			o.Twins[origin] = req
		}
	}
	return o
}

// Status answers GET /instance.
func (i *Instance) Status(ctx context.Context) api.InstanceStatus {
	running := i.Nauts.Running()
	i.mu.Lock()
	ls := make(map[string]string, len(i.units))
	ports := map[string]int{}
	for u, l := range i.units {
		ls[u] = l.url
		ports[u] = l.lease.Port
	}
	i.mu.Unlock()
	out := api.InstanceStatus{Instance: i.Name, Units: []api.UnitStatus{}}
	if i.Naut != nil {
		out.NautMoved = i.Naut.Moved()
	}
	names := make([]string, 0, len(running))
	for u := range running {
		names = append(names, u)
	}
	names = append(names, failedDown(running, i.Rec.Units(), i.Rec.LastApply)...)
	sort.Strings(names)
	for _, u := range names {
		commit, healthy := running[u], false
		var faults []contract.LinkFault
		if commit != "" {
			hctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			healthy = i.Nauts.Health(hctx, u) == nil
			faults = i.Nauts.LinkFaults(hctx, u)
			cancel()
		}
		st := api.UnitStatus{Unit: u, Commit: commit, Tree: i.tree(ctx, commit, u), Healthy: healthy, Port: ports[u], URL: ls[u], NotCopied: i.Nauts.NotCopied(u), Links: faults, Reads: i.Nauts.Linked(u), Kept: i.Nauts.Kept(u)}
		if ua, ok := i.Rec.LastApply(u); ok {
			ua := ua
			st.LastApply = &ua
		}
		out.Units = append(out.Units, st)
	}
	return out
}

// failedDown lists the units that aren't running because their last apply
// failed (one that couldn't start, or a failed restart that didn't come
// back), so a reader sees them down, not gone. A unit stopped on purpose
// (no longer assigned) or never started has an ok outcome: not listed.
func failedDown(running map[string]string, units []string, last func(string) (contract.UnitApply, bool)) []string {
	var out []string
	for _, u := range units {
		if _, ok := running[u]; ok {
			continue
		}
		if ua, ok := last(u); ok && !ua.OK {
			out = append(out, u)
		}
	}
	return out
}

// tree is units/<unit>'s tree id at commit, cached: "" for no commit, or
// when it can't be read (logged).
func (i *Instance) tree(ctx context.Context, commit, unit string) string {
	if commit == "" || i.UnitTree == nil {
		return ""
	}
	k := [2]string{commit, unit}
	i.treeMu.Lock()
	t, ok := i.trees[k]
	i.treeMu.Unlock()
	if ok {
		return t
	}
	t, err := i.UnitTree(ctx, commit, unit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "reef: tree of %s at %s: %v\n", unit, commit, err)
		return ""
	}
	i.treeMu.Lock()
	if i.trees == nil || len(i.trees) > 4096 {
		i.trees = map[[2]string]string{}
	}
	i.trees[k] = t
	i.treeMu.Unlock()
	return t
}

// runJSON is the record of every child's port.
type runJSON struct {
	Instance string        `json:"instance"`
	Front    string        `json:"front"`
	Units    []runJSONUnit `json:"units"`
	Children []childJSON   `json:"children"`
}

type runJSONUnit struct {
	Unit     string `json:"unit"`
	Commit   string `json:"commit"`
	Listener string `json:"listener"`
	NautPort int    `json:"naut_port"`
}

type childJSON struct {
	Name     string `json:"name"`
	Running  bool   `json:"running"`
	Port     int    `json:"port"`
	Restarts int    `json:"restarts"`
	LastExit string `json:"last_exit,omitempty"`
}

func (i *Instance) writeRunJSON() {
	r := runJSON{Instance: i.Name, Front: i.FrontOrigin}
	running := i.Nauts.Running()
	i.mu.Lock()
	for u, c := range running {
		r.Units = append(r.Units, runJSONUnit{Unit: u, Commit: c, Listener: func() string {
			if l := i.units[u]; l != nil {
				return l.url
			}
			return ""
		}(), NautPort: i.Nauts.Port(u)})
	}
	i.mu.Unlock()
	sort.Slice(r.Units, func(a, b int) bool { return r.Units[a].Unit < r.Units[b].Unit })
	for _, s := range i.Sup.Statuses() {
		r.Children = append(r.Children, childJSON{s.Name, s.Running, s.Port, s.Restarts, s.LastExit})
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return
	}
	tmp := filepath.Join(i.StateDir, ".run.json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, filepath.Join(i.StateDir, "run.json"))
	}
}

// Refresh rewrites run.json; the serve loop calls it on a timer, since a
// child that restarts changes its port without an Apply.
func (i *Instance) Refresh() {
	i.Nauts.SaveRetain() // the stopgap for Nautilus keeping state in the project dir: a kill -9 loses at most one interval
	i.Nauts.TrimLogs()
	i.writeRunJSON()
}

// Close stops the listeners, the twins and the children.
func (i *Instance) Close() {
	i.mu.Lock()
	twins := i.Twins
	i.mu.Unlock()
	if twins != nil {
		twins.StopAll() // without the lock: what it stops may be asking Origins
	}
	i.mu.Lock()
	for _, l := range i.units {
		l.srv.Close()
		l.lease.Release()
	}
	i.units = nil
	i.mu.Unlock()
	i.Nauts.StopAll() // saves each unit's retain file, then stops it
	i.Sup.StopAll()
}
