package main

// reef serve --repo <path> --state <dir>.

import (
	"context"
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/front"
	"github.com/joyautomation/reef/internal/instance"
	"github.com/joyautomation/reef/internal/links"
	"github.com/joyautomation/reef/internal/olddata"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/runnerapi"
	"github.com/joyautomation/reef/internal/runnertoken"
	"github.com/joyautomation/reef/internal/sandbox"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/twin"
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
	maxTwins := fs.Int("max-twins", twin.DefaultMost, "how many requests can have a twin at once (1 to 100); each unit of one may take 1 GiB of memory")
	runnerAddrFlag := fs.String("runner-addr", "", "the runners' own listen address, a loopback IP and a port: it serves the runner API only, and the front then doesn't. Always there when --addr is not loopback (default 127.0.0.1 and the front's port)")
	runnerOriginFlag := fs.String("runner-origin", "", "the https://host[:port] runners on other machines use: a proxy there ends TLS and passes on to --runner-addr")
	linkBrokerFlag := addLinkBroker(fs)
	unitSignIn := fs.String("unit-sign-in", "changes", "what needs a Reef sign-in on a unit's port: changes (the program and the configuration) or all (reading too)")
	boxServe := fs.String("box-serve", "", "the settings file of the reef box-serve beside this builder, which passes on the reports of other machines: they then say from which address they came. Needs --signing-key and --runner-addr")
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
	if *maxTwins < 1 || *maxTwins > 100 {
		fmt.Fprintln(os.Stderr, "reef serve: --max-twins must be 1 to 100")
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
	box, err := besideBoxServe(*boxServe, runnerAddr, *rf.signingKey != "")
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
	if errors.As(err, new(otherKey)) {
		err = fmt.Errorf("%w (REEF_INSTANCE)", err)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 2
	}
	if rem != nil && !rem.HasCI() {
		fmt.Fprintln(os.Stderr, "reef serve: --remote-no-ci: no check on the git server is waited for")
	}
	if l := rf.unlikeSaved(*state); l != "" {
		fmt.Fprintln(os.Stderr, "reef serve:", l)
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
	b, err := openBuilding(ctx, buildOpts{Name: name, Repo: *repo, State: *state, Origin: origin, Host: net.ParseIP(host),
		MaxTwins: *maxTwins,
		Sandbox:  sb, NautVersion: nautVer, Remote: rem, RemoteTimes: remTimes, Keys: keys,
		Times: times, RoundTimeout: *roundTimeout, Rollout: rollTimes, LinksOff: whyLinksOff(linksAt, oldNaut),
		RunnerAddr: runnerAddr, RunnerOrigin: runnerOrigin, Box: box, Fake: fake})
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 1
	}
	defer b.deps.Store.Close()
	fo, err := early(ctx, *state, name, b.deps, b.tokens.Logf)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 1
	}
	if err := b.own(ctx); err != nil { // also where early found a follower's state: its marker is none of the repo
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 1
	}
	if err := b.sign(ctx); err != nil {
		if errors.As(err, new(*remote.AheadError)) {
			err = fmt.Errorf(notStarted+"%w. The repo here is from a copy, or somebody else has the key. Run reef builder catch-up (see \"Put a builder back from a copy\" in docs/Git-server.md)", err)
		}
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 1
	}
	pool, err := serve.NewPool(*lo, *hi)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 2
	}
	rememberTwinPorts(pool, *state)
	// The units start before the front and the runners listen.
	keepPort(pool, *addr, "--addr")
	keepPort(pool, runnerAddr, "--runner-addr")
	sup := serve.NewSupervisor(pool)
	frontOrigin := origin
	watch := newNautWatch(*naut, sb.Naut, log.Printf)
	nauts := &serve.NautHost{Naut: sb.Naut, Pick: watch.pick, StateDir: *state, Sup: sup, Ctx: ctx, LinkBroker: linksAt, LinksOldNaut: oldNaut, LinksFit: linksFit(sb.Naut)}
	inst := &instance.Instance{
		Name: name, StateDir: *state, Host: host, FrontOrigin: frontOrigin,
		Pool: pool, Sup: sup, Nauts: nauts,
		Rec:  &reconcile.Reconciler{Host: nauts, Instance: name},
		Naut: watch, Twins: b.twinsOf(pool, host),
	}
	newRoleVersions(ofBuilder(b.deps)).give(nauts, inst)
	if keys.key != nil {
		nauts.SystemLocks = serve.SharedLocks(keys.key.System)
	}
	var signIn atomic.Pointer[front.Front]
	guardPorts(inst, signInAll, &signIn, b.tokens.Logf)
	defer inst.Close()

	if err := b.join(inst, inst.Twins); err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 1
	}
	b.take()
	var dev devRunner
	if fake {
		// Its token lives in memory only, apart from runners.json.
		tok, err := runnertoken.New()
		if err == nil {
			_, err = b.tokens.AddMemory("dev-runner", tok, runnerapi.AuthAPIKey, time.Now())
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
	var plant contract.Applier = plantStart{inst, nauts, b.deps.Leader}
	if fo != nil {
		plant, b.svc.Builder.Applier = noted{plant, fo}, noted{inst, fo}
	}
	err = b.start(ctx, plant)
	if errors.Is(err, contract.ErrCutOff) {
		return 0 // told to stop during the start: the next one does it
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 1
	}

	// The builder's loop ends with ctx; wait for it before inst.Close so no
	// round is cut off mid-merge by the units stopping under it.
	var loop sync.WaitGroup
	defer loop.Wait()
	defer stop()
	b.run(ctx, &loop)

	r := b.role()
	f := &front.Front{
		Service: r.Service, Token: token, Name: name, User: "admin",
		Origins: inst.Origins, Instance: r.Instance, Assets: front.AssetHandler(overlay.Dist()),
		SpoolDir: filepath.Join(*state, "spool"), Secure: strings.HasPrefix(frontOrigin, "https://"),
		Runner: r.Runner, Instances: r.Instances, Logf: b.tokens.Logf, ServiceAPI: r.ServiceAPI, Agent: r.Agent,
	}
	signIn.Store(f)
	// No WriteTimeout: /stream is long-lived. Reads are bounded, uploads included.
	srv := &http.Server{Addr: *addr, Handler: f.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 5 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef serve:", err)
		return 1
	}
	var runnerFailed atomic.Bool // the runners' listener failed after it came up: serve ends, as for the front's
	if err := b.listen(); err != nil {
		ln.Close()
		fmt.Fprintln(os.Stderr, "reef serve:", err, "(give another with --runner-addr)")
		return 1
	}
	b.serveRunners(ctx, func() { runnerFailed.Store(true); stop() })
	fmt.Fprintln(os.Stderr, "reef serve:", runnersLine(*addr, runnerAddr, runnerOrigin))
	var refresh sync.WaitGroup
	refresh.Add(1)
	go func() {
		defer refresh.Done()
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				inst.Refresh()
				b.tell(ctx)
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
	if err := olddata.Look(state); err != nil { // before its mode is touched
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
	if err := olddata.Take(p); err != nil {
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

// rememberTwinPorts has the pool keep the twins' ports apart from the units'. Units start
// without that too.
func rememberTwinPorts(pool *serve.Pool, state string) {
	if err := pool.RememberTwins(filepath.Join(state, serve.TwinPortsFile)); err != nil {
		log.Printf("reef serve: NO TWIN STARTS: %v. Units start as ever, and one may get a port that a twin had: close the pages of old twins. Once nobody has such a page open, the file can be deleted, and serve started again", err)
	}
	if many := pool.TooManyTwinPorts(); many != "" {
		log.Printf("reef serve: %s", many)
	}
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
