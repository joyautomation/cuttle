package main

// reef serve --repo <path> --state <dir>.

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
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/front"
	"github.com/joyautomation/reef/internal/gate"
	"github.com/joyautomation/reef/internal/instance"
	"github.com/joyautomation/reef/internal/links"
	"github.com/joyautomation/reef/internal/olddata"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/runnerapi"
	"github.com/joyautomation/reef/internal/runnertoken"
	"github.com/joyautomation/reef/internal/sandbox"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/twin"
	"github.com/joyautomation/reef/internal/unitread"
	"github.com/joyautomation/reef/overlay"
)

func init() { register("serve", "run the front, the unit listeners and the builder", runServe) }

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	repo := fs.String("repo", "", "the system repo: a bare repo made by gitws.Init")
	state := fs.String("state", "", "state directory")
	addr := fs.String("addr", "127.0.0.1:8080", "the front's listen address (loopback or the tailnet address)")
	frontOriginFlag := fs.String("front-origin", "", "the origin browsers use for the front (default http://<addr>); an https origin marks the cookie Secure")
	agentScript := fs.String("fake-agent", "", "development only: run a runner in-process with this script playing the agent (no model); needs REEF_DEV_UNSAFE=1")
	naut := fs.String("naut", "naut", "the naut binary; runners must run the same version")
	roundTimeout := fs.Duration("round-timeout", builder.DefaultTimeout, "a round's timeout; its lease's deadline is this plus 5 min")
	window := fs.Duration("rollout-window", builder.DefaultWindow, "with several instances: how long an instance has to be well with a change before the next one gets it (1m to 24h)")
	lo := fs.Int("port-lo", 18100, "first pool port")
	hi := fs.Int("port-hi", 18199, "last pool port")
	runnerAddrFlag := fs.String("runner-addr", "", "the runners' own listen address, a loopback IP and a port: it serves the runner API only, and the front then doesn't. Always there when --addr is not loopback (default 127.0.0.1 and the front's port)")
	runnerOriginFlag := fs.String("runner-origin", "", "the https://host[:port] runners on other machines use: a proxy there ends TLS and passes on to --runner-addr")
	linkBrokerFlag := addLinkBroker(fs)
	unitSignIn := fs.String("unit-sign-in", "changes", "what needs a Reef sign-in on a unit's port: changes (the program and the configuration) or all (reading too)")
	rf := addRemoteFlags(fs)
	ff := addFollowFlags(fs)
	// The agent runs on a runner now: its flags moved to reef
	// runner, and a stale script fails loudly.
	for _, f := range movedFlags {
		fs.Func(f, "moved to reef runner", func(string) error {
			return fmt.Errorf("--%s moved to reef runner", f)
		})
	}
	fs.Parse(args)
	// Parsing stops at a stray word, and every flag after it would be
	// dropped in silence: `--remote-no-ci false --remote-ci-check x`.
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "reef serve: unexpected argument %q (a flag that is true or false takes its value as --flag=false)\n", fs.Arg(0))
		return 2
	}
	if *ff.url != "" {
		return ff.run(fs, followOpts{state: *state, addr: *addr, origin: *frontOriginFlag, naut: *naut, unitSignIn: *unitSignIn, linkBroker: *linkBrokerFlag, lo: *lo, hi: *hi})
	}
	if err := ff.alone(fs); err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 2
	}
	if *roundTimeout < time.Minute || *roundTimeout > 4*time.Hour {
		fmt.Fprintln(os.Stderr, "reef serve: --round-timeout must be 1m to 4h")
		return 2
	}
	rollTimes, err := rolloutTimes(*window, os.Getenv("REEF_TEST_ROLLOUT_TIMES"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 2
	}
	if *repo == "" || *state == "" {
		fmt.Fprintln(os.Stderr, "reef serve: --repo and --state are required")
		return 2
	}
	name, token := os.Getenv("REEF_INSTANCE"), os.Getenv("REEF_TOKEN")
	if name == "" || token == "" {
		fmt.Fprintln(os.Stderr, "reef serve: REEF_INSTANCE and REEF_TOKEN must be set")
		return 2
	}
	if err := front.CheckToken(token); err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 2
	}
	at, err := checkFront(*addr, *frontOriginFlag, *unitSignIn)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 2
	}
	host, origin, signInAll := at.host, at.origin, at.signInAll
	// The runners' own listener: when asked for, and always when the front is not on loopback.
	runnerAddr, err := runnerListenAddr(*addr, *runnerAddrFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 2
	}
	runnerOrigin, err := checkRunnerOrigin(*runnerOriginFlag, runnerAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 2
	}
	// No agent runs in serve: runners take the rounds. --fake-agent
	// runs one in-process, a development setup with an explicit opt-in.
	fake := *agentScript != ""
	if fake {
		if os.Getenv("REEF_DEV_UNSAFE") != "1" {
			fmt.Fprintln(os.Stderr, "reef serve: --fake-agent is a development setup (no model): set REEF_DEV_UNSAFE=1")
			return 2
		}
		if startDevRunner == nil {
			fmt.Fprintln(os.Stderr, "reef serve: --fake-agent needs the dev runner, which this build doesn't have")
			return 2
		}
		fmt.Fprintln(os.Stderr, "reef serve: WARNING development setup: an in-process runner with --fake-agent plays the agent (no model); the real gate runs (it takes 1 to 2 minutes)")
	}
	times, err := leaseTimes(os.Getenv("REEF_TEST_LEASE_TIMES"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve: REEF_TEST_LEASE_TIMES:", err)
		return 2
	}
	if times != (builder.Times{}) {
		fmt.Fprintf(os.Stderr, "reef serve: WARNING TEST ONLY: lease times from REEF_TEST_LEASE_TIMES: %+v\n", times)
	}
	if rollTimes != (builder.RolloutTimes{Window: *window}) {
		fmt.Fprintf(os.Stderr, "reef serve: WARNING TEST ONLY: times from REEF_TEST_ROLLOUT_TIMES: %+v\n", rollTimes)
	}
	stateReal, stateLock, err := openState(*state)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 1
	}
	*state = stateReal
	defer stateLock.Close()
	if err := front.ClearSpool(filepath.Join(*state, "spool")); err != nil {
		fmt.Fprintln(os.Stderr, "reef serve: uploads that were left:", err)
	}
	// CI/CD mode: fail closed on any half-set flag.
	rem, remTimes, err := rf.build(fs, *repo, *state)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 2
	}
	keys, err := rf.keys(name, *repo, *state)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 2
	}
	if rem != nil && !rem.HasCI() {
		fmt.Fprintln(os.Stderr, "reef serve: --remote-no-ci: no check on the git server is waited for")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sb, err := newSandbox(ctx, *state, *naut)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 1
	}
	if w := sandbox.CopyWarning(); w != "" {
		fmt.Fprintln(os.Stderr, "reef serve: WARNING:", w)
	}
	nautVer, err := nautVersion(ctx, sb.Naut)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 1
	}
	linksAt, oldNaut, err := linkBroker(ctx, *linkBrokerFlag, sb.Naut)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 2
	}
	if oldNaut {
		fmt.Fprintf(os.Stderr, "reef serve: "+oldNautForLinks+"\n", links.NautNeeded())
	}
	tokens := runnertoken.OpenRegistry(*state)
	tokens.Logf = func(format string, a ...any) { fmt.Fprintf(os.Stderr, "reef serve: "+format+"\n", a...) }
	if err := tokens.Check(); err != nil && !errors.Is(err, os.ErrNotExist) {
		// Fails closed: every runner call gets 401 until it is fixed.
		fmt.Fprintln(os.Stderr, "reef serve: WARNING: runner tokens:", err)
	}
	svcTokens := runnertoken.OpenServiceRegistry(*state)
	svcTokens.Logf = tokens.Logf
	if err := svcTokens.Check(); err != nil && !errors.Is(err, os.ErrNotExist) {
		// Fails closed: every service call gets 401 until it is fixed.
		fmt.Fprintln(os.Stderr, "reef serve: WARNING: service tokens:", err)
	}
	patTokens := runnertoken.OpenPATRegistry(*state)
	patTokens.Logf = tokens.Logf
	if err := patTokens.Check(); err != nil && !errors.Is(err, os.ErrNotExist) {
		// Fails closed: every MCP call gets 401 until it is fixed.
		fmt.Fprintln(os.Stderr, "reef serve: WARNING: personal access tokens:", err)
	}
	deps, err := newDeps(ctx, *repo, *state, sb.Runner, tokens.Logf)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 1
	}
	defer deps.Store.Close()
	if warn, err := startSigning(ctx, rem, keys, builder.WhoAtStart(deps.Store, deps.Repo), deps.Repo, tokens.Logf); err != nil {
		fmt.Fprintln(os.Stderr, "reef serve: go-aheads:", err)
		return 1
	} else if warn != "" {
		fmt.Fprintln(os.Stderr, "reef serve: WARNING:", warn)
	}
	pool, err := serve.NewPool(*lo, *hi)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 2
	}
	// The units start before the front and the runners listen.
	keepPort(pool, *addr, "--addr")
	keepPort(pool, runnerAddr, "--runner-addr")
	sup := serve.NewSupervisor(pool)
	frontOrigin := origin
	watch := newNautWatch(*naut, sb.Naut, log.Printf)
	nauts := &serve.NautHost{Naut: sb.Naut, Pick: watch.pick, StateDir: *state, Export: deps.Export, Changes: deps.Repo.Changes, Gaps: deps.Repo.Gaps, Sup: sup, Ctx: ctx, LinkBroker: linksAt, LinksOldNaut: oldNaut, LinksFit: linksFit(sb.Naut)}
	inst := &instance.Instance{
		Name: name, StateDir: *state, Host: host, FrontOrigin: frontOrigin,
		Pool: pool, Sup: sup, Nauts: nauts,
		Rec:      &reconcile.Reconciler{Host: nauts, Instance: name, Changes: deps.Repo.Changes, Cuts: deps.Repo.LinkCuts},
		UnitTree: deps.Repo.UnitTree, Naut: watch,
		Twins: &twin.Manager{Runner: deps.Runner, Naut: sb.Naut, StateDir: *state, Pool: pool,
			Host: host, FrontOrigin: frontOrigin},
	}
	var signIn atomic.Pointer[front.Front]
	guardPorts(inst, signInAll, &signIn, tokens.Logf)
	defer inst.Close()

	browser, noBrowser := newGateBrowser(*state, sb.Naut)
	var forGate *gate.Browser
	if browser != nil {
		forGate = browser.forGate()
	}
	svc, err := newService(deps, inst, name, *state, serviceOpts{Browser: forGate, Naut: sb.Naut, NautVersion: nautVer, Tokens: tokens, Times: times, Timeout: *roundTimeout, Remote: rem, RemoteTimes: remTimes})
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 1
	}
	// Before the builder's loop, which asks it before a merge.
	book, instances := newBook(rem, deps.Repo, *state, tokens.Logf)
	var instanceAPI http.Handler
	if book != nil {
		svc.Changes, svc.Builder.TooOld, svc.UnitsOf = book.Changes, book.TooOld, book.UnitsOf
		followed(svc.Builder, rem, book, inst.Status)
		svc.Builder.RolloutTimes = rollTimes
		instances.Requests, instances.Front = svc, elsewhere(frontOrigin)
		instanceAPI = instances.Handler()
	}
	var dev devRunner
	if fake {
		// Its token lives in memory only, apart from runners.json.
		tok, err := runnertoken.New()
		if err == nil {
			_, err = tokens.AddMemory("dev-runner", tok, runnerapi.AuthAPIKey, time.Now())
		}
		script, aerr := filepath.Abs(*agentScript)
		devState := filepath.Join(*state, "dev-runner")
		if err == nil {
			err = aerr
		}
		if err == nil {
			err = os.MkdirAll(devState, 0o700)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "reef serve: the dev runner:", err)
			return 1
		}
		devAddr := *addr
		if runnerAddr != "" {
			devAddr = runnerAddr
		}
		dev = devRunner{BaseURL: "http://" + devAddr, Token: tok, NautPath: sb.Naut, NautVersion: nautVer, Script: script, State: devState}
	}
	head, err := deps.Head(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve: reading main:", err)
		return 1
	}
	// With a remote the plant doesn't start on a merge that the remote isn't known to have.
	// Only a revert that is on the plant is an exception (builder.Start).
	plan, res, err := startPlant(ctx, plantStart{inst, nauts}, builder.Start{Remote: rem, Head: head, List: deps.Store.List,
		Merges: func() ([]builder.Merge, error) { return deps.Repo.Merges(ctx, "") },
		Exists: func(c string) bool { return deps.Repo.HasCommit(ctx, c) },
		Holds:  func(c, old string) bool { return deps.Repo.Holds(ctx, c, old) },
		Wants: func(c, unit string) bool {
			sys, err := nauts.System(c)
			return err == nil && slices.Contains(sys.UnitsOn(name), unit)
		},
		Units: func(c string) ([]string, error) {
			sys, err := nauts.System(c)
			if err != nil {
				return nil, err
			}
			return sys.UnitsOn(name), nil
		},
		Wrote: nauts.Wrote,
		Last:  inst.Last(), Forget: inst.ForgetLast, PutBack: svc.Builder.UsePutBack,
		Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }})
	if errors.Is(err, contract.ErrCutOff) {
		return 0 // told to stop during the start: the next one does it
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve: starting the units:", err)
		return 1
	}
	svc.Builder.Started(plan, res)
	svc.Builder.LinksOff = whyLinksOff(linksAt, oldNaut)

	// The builder loop starts after the start apply, so a pending push that
	// goes through can't be applied and then overwritten by an older start.
	// It ends with ctx; wait for it before inst.Close so no
	// round is cut off mid-merge by the units stopping under it.
	var loop sync.WaitGroup
	defer loop.Wait()
	defer stop()
	if err := inst.Twins.SweepSaved(); err != nil {
		fmt.Fprintln(os.Stderr, "reef serve: WARNING: can't remove what a check of saved values left behind, copies of them:", err)
	}
	if g, ok := svc.Builder.Gate.(*gate.Gate); ok {
		if err := g.Sweep(); err != nil {
			fmt.Fprintln(os.Stderr, "reef serve: WARNING: can't remove what the gate left behind:", err)
		}
		if browser != nil {
			browser.lookWith(g)
		}
	}
	loop.Add(1)
	go func() {
		defer loop.Done()
		// Before the first round, so that each has it. Only the builder waits for it, also when
		// naut hangs: the units' upkeep, the front and the runners' listener don't. Until the
		// builder runs, a runner is told that Reef is starting, and tries again.
		if g, ok := svc.Builder.Gate.(*gate.Gate); ok {
			guide, why := g.Guide(ctx)
			if svc.Builder.Guide = guide; guide == "" && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "reef serve: WARNING: "+noGuide(why))
			}
		}
		if err := svc.Builder.Run(ctx); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "reef serve: builder:", err)
		}
	}()
	// Beside the start, not before it: the units run whatever naut says here.
	if g, ok := svc.Builder.Gate.(*gate.Gate); ok {
		loop.Add(1)
		go func() {
			defer loop.Done()
			if w := g.NautWarning(ctx); w != "" && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "reef serve: WARNING:", w)
			}
			checkGateBrowser(ctx, browser, noBrowser)
		}()
		loop.Add(1)
		go func() {
			defer loop.Done()
			day := time.NewTicker(24 * time.Hour)
			defer day.Stop()
			everyDay(ctx, day.C, func() []string { return daily(browser, sandbox.CopyWarning) },
				func(l string) { fmt.Fprintln(os.Stderr, "reef serve:", l) })
		}()
	}

	runnerAPI := (&front.Runner{Server: svc.Builder, Lookup: lookup(tokens), Logf: tokens.Logf}).Handler()
	onFront := front.RunnerLocal(runnerAPI)
	var instancesOnFront http.Handler
	if instanceAPI != nil {
		instancesOnFront = front.RunnerLocal(instanceAPI)
	}
	if runnerAddr != "" {
		onFront = front.RunnerElsewhere()
		if instanceAPI != nil {
			instancesOnFront = front.RunnerElsewhere()
		}
	}
	others := func(ctx context.Context) []api.ReportedInstance {
		if book == nil {
			return nil
		}
		return book.News(ctx)
	}
	f := &front.Front{
		Service: svc, Token: token, Name: name, User: "admin",
		Origins: inst.Origins, Instance: func(ctx context.Context) api.InstanceStatus {
			st := inst.Status(ctx)
			st.Stub = fake // the fake agent is a stand-in
			st.Instances = others(ctx)
			return svc.WithRunners(st)
		}, Assets: front.AssetHandler(overlay.Dist()),
		SpoolDir: filepath.Join(*state, "spool"), Secure: strings.HasPrefix(frontOrigin, "https://"),
		Runner: onFront, Instances: instancesOnFront, Logf: tokens.Logf,
		ServiceAPI: (&front.ServiceAPI{Intake: svc, Lookup: serviceLookup(svcTokens),
			SpoolDir: filepath.Join(*state, "spool")}).Handler(),
	}
	f.Agent = agentHandler(net.ParseIP(host), patTokens, svc, &unitread.Reader{Port: inst.Nauts.Port}, tokens.Logf)
	signIn.Store(f)
	// No WriteTimeout: /stream is long-lived. Reads are bounded, uploads included.
	srv := &http.Server{Addr: *addr, Handler: f.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 5 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 1
	}
	// The runners' own listener: the runner API and nothing else.
	var rsrv *http.Server
	var rln net.Listener
	var runnerFailed atomic.Bool // the runners' listener failed after it came up: serve ends, as for the front's
	if runnerAddr != "" {
		rln, err = net.Listen("tcp", runnerAddr)
		if err != nil {
			ln.Close()
			fmt.Fprintf(os.Stderr, "reef serve: the runners' address %s: %v (give another with --runner-addr)\n", runnerAddr, err)
			return 1
		}
		rsrv = &http.Server{Handler: front.RunnerOnly(runnerAPI, instanceAPI, runnerAddr, runnerOrigin), ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout: 5 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10}
		go func() { <-ctx.Done(); rsrv.Close() }()
		go func() {
			if err := rsrv.Serve(rln); err != nil && ctx.Err() == nil && !errors.Is(err, http.ErrServerClosed) {
				fmt.Fprintln(os.Stderr, "reef serve: the runners' listener:", err)
				runnerFailed.Store(true)
				stop()
			}
		}()
	}
	fmt.Fprintln(os.Stderr, "reef serve:", runnersLine(*addr, runnerAddr, runnerOrigin))
	var refresh sync.WaitGroup
	refresh.Add(1)
	go func() {
		defer refresh.Done()
		var lastStatus []byte
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				inst.Refresh()
				// Tell the stream when a unit's status moved.
				// The status holds only what changes with a unit (commit,
				// health, port, last apply), nothing that ticks.
				// A runner's seen_at ticks with every heartbeat, so it
				// is left out of the comparison; the rest of runners[]
				// (polling, blocked, lease, budget) goes out when it moves.
				st := svc.WithRunners(inst.Status(ctx))
				st.Instances = others(ctx)
				if b, err := json.Marshal(unticked(st)); err == nil && !bytes.Equal(b, lastStatus) {
					lastStatus = b
					svc.PublishInstance(st)
				}
			}
		}
	}()
	// Cancel first: Serve can fail with no signal, and the goroutine only
	// ends on ctx. Runs before inst.Close (deferred earlier), which then
	// stops every child.
	defer func() { stop(); refresh.Wait() }()
	go func() { <-ctx.Done(); srv.Close() }()
	if fake {
		loop.Add(1)
		go func() {
			defer loop.Done()
			if err := startDevRunner(ctx, dev); err != nil && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "reef serve: the dev runner:", err)
			}
		}()
	}
	fmt.Fprintf(os.Stderr, "reef serve: instance %s on %s, state %s\n", name, frontOrigin, filepath.Clean(*state))
	if err := srv.Serve(ln); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 1
	}
	if runnerFailed.Load() {
		return 1
	}
	return 0
}

// frontAt is where the front listens and how browsers reach it.
type frontAt struct {
	host, origin string
	signInAll    bool // --unit-sign-in all
}

// checkFront checks --addr, --front-origin and --unit-sign-in.
func checkFront(addr, origin, signIn string) (frontAt, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return frontAt{}, fmt.Errorf("--addr: %w", err)
	}
	if ip := net.ParseIP(host); ip == nil {
		return frontAt{}, errors.New("--addr must name an IP (loopback or the tailnet address)")
	} else if !localAddr(ip) {
		return frontAt{}, errors.New("--addr must be a loopback or a local interface address, not 0.0.0.0 or ::")
	}
	if origin == "" {
		origin = "http://" + addr
	}
	if u, err := url.Parse(origin); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return frontAt{}, errors.New("--front-origin must be scheme://host[:port]")
	}
	origin = strings.TrimSuffix(origin, "/")
	all, warn, err := unitSignInMode(signIn, host, origin)
	if err != nil {
		return frontAt{}, err
	}
	if warn != "" {
		fmt.Fprintln(os.Stderr, "reef serve: WARNING:", warn)
	}
	return frontAt{host, origin, all}, nil
}

// openState makes the state folder if there is none, and takes it for this process's life:
// before anything else touches it, since a second serve here would clear the first one's
// scratch and stop its units. The path it gives has no link in it: the sandbox accepts only that.
func openState(state string) (string, *os.File, error) {
	if err := olddata.Look(state, olddata.Serve); err != nil { // before its mode is touched
		return "", nil, err
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		return "", nil, fmt.Errorf("state directory: %w", err)
	}
	if err := os.Chmod(state, 0o700); err != nil {
		return "", nil, fmt.Errorf("state directory: %w", err)
	}
	p, err := filepath.Abs(state)
	if err == nil {
		p, err = filepath.EvalSymlinks(p)
	}
	if err != nil {
		return "", nil, fmt.Errorf("state directory: %w", err)
	}
	if err := olddata.Take(p, olddata.Serve); err != nil {
		return "", nil, err
	}
	lock, err := serve.LockState(p)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", p, err)
	}
	return p, lock, nil
}

// localAddr reports whether ip is a loopback or an address of a local
// interface. The unspecified addresses (0.0.0.0, ::) are not.
func localAddr(ip net.IP) bool {
	if ip == nil || ip.IsUnspecified() {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

// runnersLine says at start where runners connect, and which flags change that: a runner that used an
// address the runner API is not on finds the way here.
func runnersLine(addr, runnerAddr, runnerOrigin string) string {
	switch {
	case runnerAddr == "":
		return "runners: --server http://" + addr + ", on this machine only; for runners on other machines give --runner-addr and --runner-origin"
	case runnerOrigin == "":
		return "runners: --server http://" + runnerAddr + " (--runner-addr), on this machine only, and not the front's address; for runners on other machines give --runner-origin"
	}
	return "runners: --server " + runnerOrigin + " (--runner-origin), or on this machine http://" + runnerAddr + " (--runner-addr); not the front's address"
}

// dnsName is a host name as a URL has it, in plain letters.
var dnsName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)

// checkRunnerOrigin checks --runner-origin: https://host[:port] and nothing more, and only with a
// runners' listener for the proxy to pass on to. It returns it without a closing slash.
func checkRunnerOrigin(s, runnerAddr string) (string, error) {
	if s == "" {
		return "", nil
	}
	bad := errors.New("--runner-origin must be https://host[:port]")
	s = strings.TrimSuffix(s, "/")
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || s != "https://"+u.Host {
		return "", bad
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil && !dnsName.MatchString(u.Hostname()) || ip != nil && ip.IsUnspecified() {
		return "", bad
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != p {
			return "", bad
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return "", bad
	}
	if runnerAddr == "" {
		return "", errors.New("--runner-origin needs --runner-addr, the address its proxy passes on to: the front's runner API is only for this machine")
	}
	return s, nil
}

// runnerListenAddr is the address of the runners' own listener: flag; without it none when the front is
// on loopback (runners use it), else 127.0.0.1 and the front's port. It must be a loopback IP and not the front's.
func runnerListenAddr(addr, flagVal string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	ip := net.ParseIP(host)
	if flagVal == "" {
		if ip != nil && ip.IsLoopback() {
			return "", nil
		}
		n, err := strconv.Atoi(port)
		if err != nil {
			return "", err
		}
		return net.JoinHostPort("127.0.0.1", strconv.Itoa(n)), nil // the port in its plain form: Host is compared as text
	}
	h, p, err := net.SplitHostPort(flagVal)
	if err != nil {
		return "", fmt.Errorf("--runner-addr: %w", err)
	}
	rip := net.ParseIP(h)
	if rip == nil || !rip.IsLoopback() {
		return "", errors.New("--runner-addr must be a loopback IP and a port (127.0.0.1:8081)")
	}
	portN, err := strconv.Atoi(p)
	if err != nil || portN < 1 || portN > 65535 {
		return "", errors.New("--runner-addr: the port must be 1 to 65535")
	}
	if n, err := strconv.Atoi(port); err == nil && n == portN && rip.Equal(ip) {
		return "", errors.New("--runner-addr must not be the front's own address (--addr)")
	}
	// The plain form (127.0.0.1:08081 is port 8081, and a client's Host says 8081): Host is compared as text.
	return net.JoinHostPort(rip.String(), strconv.Itoa(portN)), nil
}

// keepPort keeps addr's port out of the units' pool, whatever host addr names.
// An addr that has none (no --runner-addr) keeps nothing.
func keepPort(pool *serve.Pool, addr, flagName string) {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return
	}
	if port, err := net.LookupPort("tcp", p); err == nil {
		pool.Keep(port, flagName)
	}
}
