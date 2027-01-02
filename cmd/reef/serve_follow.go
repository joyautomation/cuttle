package main

// reef serve --follow <url>: an instance that runs what the builder has signed for it.
// It is a path of its own. Nothing of a builder is made here: no request store, no runner,
// service or agent API, no sandbox, no gate, and nothing that can push.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/front"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/instance"
	"github.com/joyautomation/reef/internal/links"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/overlay"
)

type followFlags struct {
	url, tokenFile *string
	pin            *pinFlag
	poll           *time.Duration
	report         reportFlags
}

func addFollowFlags(fs *flag.FlagSet) *followFlags {
	return &followFlags{
		url:       fs.String("follow", "", "run what another instance, the builder, has signed for this one (reef instance join): the git server that it pushes to, https://... or file:///..."),
		tokenFile: fs.String("follow-token-file", "", "the git server's token (ours, mode 0600), one that can only read"),
		pin:       addPinFlag(fs, "follow-pin", "with an https --follow: the git server's key, sha256//<44 characters> as curl has it. It takes the place of the CA and the name in the certificate"),
		poll:      fs.Duration("follow-poll", 10*time.Second, "how often the git server is asked"),
		report:    addReportFlags(fs),
	}
}

// alone refuses the other flags without --follow.
func (f *followFlags) alone(fs *flag.FlagSet) (err error) {
	fs.Visit(func(x *flag.Flag) {
		if strings.HasPrefix(x.Name, "follow-") || isReportFlag(x.Name) {
			err = fmt.Errorf("--%s set without --follow", x.Name)
		}
	})
	return err
}

// withFollow are the flags that a following instance has. Any other one is for a builder.
var withFollow = map[string]bool{"follow": true, "follow-token-file": true, "follow-pin": true, "follow-poll": true, "state": true, "addr": true,
	"report": true, "report-token-file": true, "report-ca": true, "report-pin": true, "front-origin": true, "naut": true, "port-lo": true, "port-hi": true, "unit-sign-in": true, "link-broker": true}

type followOpts struct {
	state, addr, origin, naut, unitSignIn, linkBroker string
	lo, hi                                            int
}

func (f *followFlags) run(fs *flag.FlagSet, o followOpts) int {
	fail := func(code int, err error) int {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return code
	}
	var stray []string
	fs.Visit(func(x *flag.Flag) {
		if !withFollow[x.Name] {
			stray = append(stray, "--"+x.Name)
		}
	})
	if len(stray) > 0 {
		return fail(2, fmt.Errorf("%s: for a builder, not with --follow", strings.Join(stray, ", ")))
	}
	if o.state == "" {
		return fail(2, errors.New("--state is required"))
	}
	if *f.poll < 200*time.Millisecond || *f.poll > time.Minute {
		return fail(2, errors.New("--follow-poll must be 200ms to 1m"))
	}
	logf := func(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) }
	if err := f.pin.check(*f.url, "--follow"); err != nil {
		return fail(2, err)
	}
	reports, err := f.report.sender(fs, logf)
	if err != nil {
		return fail(2, err)
	}
	token := os.Getenv("REEF_TOKEN")
	if err := front.CheckToken(token); err != nil {
		return fail(2, fmt.Errorf("%w (reef instance join prints one)", err))
	}
	at, err := checkFront(o.addr, o.origin, o.unitSignIn)
	if err != nil {
		return fail(2, err)
	}
	if _, err := os.Stat(o.state); err != nil {
		return fail(2, fmt.Errorf("--state: %w. reef instance join makes it", err))
	}
	state, lock, err := openState(o.state)
	if err != nil {
		return fail(1, err)
	}
	defer lock.Close()
	if err := front.ClearSpool(filepath.Join(state, "spool")); err != nil {
		logf("reef serve: uploads that were left: %v", err)
	}
	dir := follow.OpenDir(state)
	if err := dir.DropAsks(); err != nil { // before anything looks for one
		return fail(1, fmt.Errorf("what an earlier reef builder promote left can't be removed: %w", err))
	}
	fo := &follow.Follower{Dir: dir, Poll: *f.poll, Logf: logf}
	if err := fo.Open(); err != nil {
		return fail(2, err)
	}
	name := fo.Name()
	if env := os.Getenv("REEF_INSTANCE"); env != "" && env != name {
		return fail(2, fmt.Errorf("REEF_INSTANCE is %s, and this instance joined as %s", env, name))
	}
	reader, err := f.reader(dir.Repo(), filepath.Join(state, "remote"))
	if err != nil {
		return fail(2, err)
	}
	fo.Server = reader
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if !reader.LimitsHold(ctx) {
		logf(noLimits)
	}
	repo, err := gitws.OpenFollowing(ctx, dir.Repo(), filepath.Join(state, "git"), logf)
	if err != nil {
		return fail(1, fmt.Errorf("this instance's own repo: %w. Move it away, and run reef instance join again", err))
	}
	fo.Repo, fo.Own = repo, repo
	naut, err := realPath(o.naut)
	if err != nil {
		return fail(1, fmt.Errorf("naut: %w", err))
	}
	pool, err := serve.NewPool(o.lo, o.hi)
	if err != nil {
		return fail(2, err)
	}
	rememberTwinPorts(pool, state)
	keepPort(pool, o.addr, "--addr")
	// Nobody listens there until this instance is made the builder, and then no unit may have it.
	runnerAddr, err := runnerListenAddr(o.addr, "")
	if err != nil {
		return fail(2, err)
	}
	keepPort(pool, runnerAddr, "the runners' address")
	linksAt, oldNaut, err := linkBroker(ctx, o.linkBroker, naut)
	if err != nil {
		return fail(2, err)
	}
	if oldNaut {
		logf("reef serve: "+oldNautForLinks, links.NautNeeded())
	}
	sup := serve.NewSupervisor(pool)
	watch := newNautWatch(o.naut, naut, log.Printf)
	nauts := &serve.NautHost{Naut: naut, Pick: watch.pick, StateDir: state, Sup: sup, Ctx: ctx, Repeat: true, LinkBroker: linksAt, LinksOldNaut: oldNaut, LinksFit: linksFit(naut)}
	inst := &instance.Instance{Name: name, StateDir: state, Host: at.host, FrontOrigin: at.origin, Pool: pool, Sup: sup, Nauts: nauts,
		Rec: &reconcile.Reconciler{Host: nauts, Instance: name}, Naut: watch}
	roles := newRoleVersions(versions{fo.Export, repo, fo.Obeyed}).give(nauts, inst)
	nauts.SystemLocks = serve.SharedLocks(fo.System())
	var signIn atomic.Pointer[front.Front]
	guardPorts(inst, at.signInAll, &signIn, logf)
	defer inst.Close()
	fo.Plant = followedPlant{inst, nauts}

	// What becomes the builder, when a person says so.
	lead := &leading{builderParts: builderParts{name: name, state: state, naut: o.naut, origin: at.origin, host: net.ParseIP(at.host), addr: o.addr, runnerAddr: runnerAddr,
		linksOff: whyLinksOff(linksAt, oldNaut), dir: dir}, fo: fo, repo: repo, inst: inst, nauts: nauts, roles: roles, logf: logf}

	// The page comes before the units: it says why none starts.
	status := func(ctx context.Context) api.InstanceStatus {
		st, n := inst.Status(ctx), fo.News()
		if reports != nil {
			n.Reports, n.Requests = reports.News(), true
		}
		n.CantBuild = lead.cantBuild()
		st.Follows, st.Runners = &n, []api.RunnerStatus{}
		return st
	}
	svc := &follow.Service{Status: status}
	if reports != nil {
		svc.Filer = filerOf(reports)
	}
	fr := &front.Front{Service: svc, Token: token, Name: name, User: "admin", Here: fo, Origins: inst.Origins, Instance: status,
		Assets: front.AssetHandler(overlay.Dist()), SpoolDir: filepath.Join(state, "spool"),
		Secure: strings.HasPrefix(at.origin, "https://"), Logf: logf}
	ln, err := net.Listen("tcp", o.addr)
	if err != nil {
		return fail(1, err)
	}
	signIn.Store(fr)
	srv := &http.Server{Handler: fr.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 5 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10}

	following, left := context.WithCancel(ctx)
	var all sync.WaitGroup
	lead.front, lead.left, lead.loop = fr, left, &all
	defer func() {
		if b := lead.now.Load(); b != nil {
			b.deps.Store.Close()
		}
	}()
	defer all.Wait() // before inst.Close stops the units, so nothing starts one after it
	defer stop()
	all.Go(func() { <-ctx.Done(); srv.Close() })
	all.Go(func() {
		if lead.start(ctx) {
			lead.watch(ctx)
			return
		}
		fo.Start(ctx)
		all.Go(func() { lead.watch(ctx) })
		fo.Run(ctx)
	})
	if reports != nil {
		all.Go(func() { reports.Run(following) })
	}
	all.Go(func() {
		nautVer := ""
		if reports != nil { // a naut that doesn't say it is no reason not to report
			nautVer, _ = nautVersion(ctx, naut)
		}
		letGo := claimsOf(nauts, state, logf)
		var last []byte
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				inst.Refresh()
				if b := lead.now.Load(); b != nil {
					b.tell(ctx)
					continue
				}
				st := status(ctx)
				if reports != nil && ctx.Err() == nil {
					p := reportOf(fo, st, nautVer)
					p.Leaves = letGo.of(fo.Leaving(), p.Obeys.Hash)
					reports.Tell(p)
				}
				if b, err := json.Marshal(st); err == nil && !bytes.Equal(b, last) {
					last = b
					svc.Publish(st)
				}
			}
		}
	})
	logf("reef serve: instance %s on %s, state %s, follows %s", name, at.origin, state, *f.url)
	if err := srv.Serve(ln); err != nil && ctx.Err() == nil {
		return fail(1, err)
	}
	return 0
}

// reader is the git server that is followed. With --follow-pin it is the one with that key, or none.
func (f *followFlags) reader(repo, scratch string) (*remote.Reader, error) {
	if f.pin.given() {
		return remote.NewPinnedReader(*f.url, f.pin.pin, *f.tokenFile, repo, scratch)
	}
	return remote.NewReader(*f.url, *f.tokenFile, repo, scratch)
}

// followedPlant is the units as the follower sees them.
type followedPlant struct {
	*instance.Instance
	nauts *serve.NautHost
}

func (p followedPlant) Running() map[string]string { return p.nauts.Running() }

func (p followedPlant) EndLeftovers(ctx context.Context) { p.nauts.EndLeftovers(ctx) }
