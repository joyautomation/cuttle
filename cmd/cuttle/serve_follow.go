package main

// cuttle serve --follow <url>: an instance that runs what the builder has signed for it.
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

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/follow"
	"github.com/joyautomation/cuttle/internal/front"
	"github.com/joyautomation/cuttle/internal/gitws"
	"github.com/joyautomation/cuttle/internal/instance"
	"github.com/joyautomation/cuttle/internal/links"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/remote"
	"github.com/joyautomation/cuttle/internal/serve"
	"github.com/joyautomation/cuttle/overlay"
)

type followFlags struct {
	url, tokenFile *string
	poll           *time.Duration
	report         reportFlags
}

func addFollowFlags(fs *flag.FlagSet) *followFlags {
	return &followFlags{
		url:       fs.String("follow", "", "run what another instance, the builder, has signed for this one (cuttle instance join): the git server that it pushes to, https://... or file:///..."),
		tokenFile: fs.String("follow-token-file", "", "the git server's token (ours, mode 0600), one that can only read"),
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
var withFollow = map[string]bool{"follow": true, "follow-token-file": true, "follow-poll": true, "state": true, "addr": true,
	"report": true, "report-token-file": true, "report-ca": true, "front-origin": true, "naut": true, "port-lo": true, "port-hi": true, "unit-sign-in": true, "link-broker": true}

type followOpts struct {
	state, addr, origin, naut, unitSignIn, linkBroker string
	lo, hi                                            int
}

func (f *followFlags) run(fs *flag.FlagSet, o followOpts) int {
	fail := func(code int, err error) int {
		fmt.Fprintln(os.Stderr, "cuttle serve:", err)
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
	reports, err := f.report.sender(fs, logf)
	if err != nil {
		return fail(2, err)
	}
	token := os.Getenv("CUTTLE_TOKEN")
	if err := front.CheckToken(token); err != nil {
		return fail(2, fmt.Errorf("%w (cuttle instance join prints one)", err))
	}
	at, err := checkFront(o.addr, o.origin, o.unitSignIn)
	if err != nil {
		return fail(2, err)
	}
	if _, err := os.Stat(o.state); err != nil {
		return fail(2, fmt.Errorf("--state: %w. cuttle instance join makes it", err))
	}
	state, lock, err := openState(o.state)
	if err != nil {
		return fail(1, err)
	}
	defer lock.Close()
	if err := front.ClearSpool(filepath.Join(state, "spool")); err != nil {
		logf("cuttle serve: uploads that were left: %v", err)
	}
	dir := follow.OpenDir(state)
	fo := &follow.Follower{Dir: dir, Poll: *f.poll, Logf: logf}
	if err := fo.Open(); err != nil {
		return fail(2, err)
	}
	name := fo.Name()
	if env := os.Getenv("CUTTLE_INSTANCE"); env != "" && env != name {
		return fail(2, fmt.Errorf("CUTTLE_INSTANCE is %s, and this instance joined as %s", env, name))
	}
	reader, err := remote.NewReader(*f.url, *f.tokenFile, dir.Repo(), filepath.Join(state, "remote"))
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
		return fail(1, fmt.Errorf("this instance's own repo: %w. Move it away, and run cuttle instance join again", err))
	}
	fo.Repo = repo
	naut, err := realPath(o.naut)
	if err != nil {
		return fail(1, fmt.Errorf("naut: %w", err))
	}
	pool, err := serve.NewPool(o.lo, o.hi)
	if err != nil {
		return fail(2, err)
	}
	keepPort(pool, o.addr, "--addr")
	linksAt, oldNaut, err := linkBroker(ctx, o.linkBroker, naut)
	if err != nil {
		return fail(2, err)
	}
	if oldNaut {
		logf("cuttle serve: "+oldNautForLinks, links.NautNeeded())
	}
	sup := serve.NewSupervisor(pool)
	watch := newNautWatch(o.naut, naut, log.Printf)
	nauts := &serve.NautHost{Naut: naut, Pick: watch.pick, StateDir: state, Export: fo.Export, Changes: repo.Changes, Gaps: repo.Gaps, Sup: sup, Ctx: ctx, Repeat: true, LinkBroker: linksAt, LinksOldNaut: oldNaut, LinksFit: linksFit(naut)}
	inst := &instance.Instance{Name: name, StateDir: state, Host: at.host, FrontOrigin: at.origin, Pool: pool, Sup: sup, Nauts: nauts,
		Rec:      &reconcile.Reconciler{Host: nauts, Instance: name, Changes: repo.Changes, Cuts: repo.LinkCuts},
		UnitTree: repo.UnitTree, Naut: watch}
	var signIn atomic.Pointer[front.Front]
	guardPorts(inst, at.signInAll, &signIn, logf)
	defer inst.Close()
	fo.Plant = followedPlant{inst, nauts}

	// The page comes before the units: it says why none starts.
	status := func(ctx context.Context) api.InstanceStatus {
		st, n := inst.Status(ctx), fo.News()
		if reports != nil {
			n.Reports, n.Requests = reports.News(), true
		}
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

	var all sync.WaitGroup
	defer all.Wait() // before inst.Close stops the units, so nothing starts one after it
	defer stop()
	all.Go(func() { <-ctx.Done(); srv.Close() })
	all.Go(func() {
		fo.Start(ctx)
		fo.Run(ctx)
	})
	if reports != nil {
		all.Go(func() { reports.Run(ctx) })
	}
	all.Go(func() {
		nautVer := ""
		if reports != nil { // a naut that doesn't say it is no reason not to report
			nautVer, _ = nautVersion(ctx, naut)
		}
		var last []byte
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				inst.Refresh()
				st := status(ctx)
				if reports != nil && ctx.Err() == nil {
					reports.Tell(reportOf(fo, st, nautVer))
				}
				if b, err := json.Marshal(st); err == nil && !bytes.Equal(b, last) {
					last = b
					svc.Publish(st)
				}
			}
		}
	})
	logf("cuttle serve: instance %s on %s, state %s, follows %s", name, at.origin, state, *f.url)
	if err := srv.Serve(ln); err != nil && ctx.Err() == nil {
		return fail(1, err)
	}
	return 0
}

// followedPlant is the units as the follower sees them.
type followedPlant struct {
	*instance.Instance
	nauts *serve.NautHost
}

func (p followedPlant) Running() map[string]string { return p.nauts.Running() }

func (p followedPlant) EndLeftovers(ctx context.Context) { p.nauts.EndLeftovers(ctx) }
