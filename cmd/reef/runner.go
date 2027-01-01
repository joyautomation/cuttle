package main

// reef runner: the runner end, a process of its own. It takes
// rounds from a Reef over the runner protocol, runs its owner's agent in
// the sandbox and uploads the tree. Three modes: API-key (the model proxy
// holds the key), subscription (the owner's setup-token on
// a pipe to the CLI, the owner's own requests only) and the fake agent.

import (
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/joyautomation/reef/internal/adapter"
	"github.com/joyautomation/reef/internal/adapter/claude"
	"github.com/joyautomation/reef/internal/adapter/fake"
	"github.com/joyautomation/reef/internal/budget"
	"github.com/joyautomation/reef/internal/guest"
	"github.com/joyautomation/reef/internal/modelproxy"
	"github.com/joyautomation/reef/internal/olddata"
	"github.com/joyautomation/reef/internal/runner"
	"github.com/joyautomation/reef/internal/runnerapi"
	"github.com/joyautomation/reef/internal/sandbox"
)

func init() { register("runner", "take rounds from a Reef and run the agent", runRunner) }

// Exit codes a supervisor can tell apart.
const (
	exitVersion   = 3 // Reef runs another naut: install it, then restart
	exitStopTaken = 4 // the agent can't start here, or Reef refuses the token: fix it, then restart
	exitGuest     = 5 // a check of the guest failed, before a take: it may be started again
)

// thisHost is the machine that the guest's checks look at; a variable for tests.
var thisHost = guest.ThisHost

// runnerOpts is what a runner is built from: the command's flags, or serve's
// in-process development runner.
type runnerOpts struct {
	State           string // absolute; made 0700
	Naut            string
	NautVersion     string // set when the caller already asked naut (serve): not asked again
	Claude          string
	ClaudeVersion   string // the pinned CLI version (API-key mode)
	Model           string
	Models          map[string]string // --model-for: the model per kind of round
	KeyFile         string
	ClaudeTokenFile string // subscription mode: the owner's setup-token
	Script          string // the fake agent
	DailyBudgetUSD  float64
	RoundBudgetUSD  float64
	Log             *log.Logger
	// Refuse adds paths the sandbox may never bind (serve's state dir, for
	// its in-process runner); State is always refused.
	Refuse []string
}

func runRunner(args []string) int {
	fs := flag.NewFlagSet("runner", flag.ExitOnError)
	server := fs.String("server", "", "Reef's address for runners, as its log names it at start: https://host[:port], or http://127.0.0.1:8080 on the same machine (plain http goes nowhere else)")
	serverCA := fs.String("server-ca", "", "a file with the CA certificate (PEM) that --server's https certificate must come from, in place of the system's CAs (yours or root's, writable by no other)")
	tokenFile := fs.String("token-file", "", "the runner token file from `reef runner-token add` (ours, mode 0600)")
	home, _ := os.UserHomeDir()
	state := fs.String("state", filepath.Join(home, ".local", "state", "reef-runner"), "the runner's state dir: its lock, its ledger and the round dirs")
	naut := fs.String("naut", "naut", "the naut binary the agent runs; its version must be Reef's")
	claudeBin := fs.String("claude", "claude", "the claude CLI")
	claudeVersion := fs.String("claude-version", "", "the claude CLI version this runner is pinned to, e.g. 2.1.346 (checked at start; required in API-key mode, optional in subscription mode, where it must be on the supported list)")
	model := fs.String("model", "claude-opus-5-5", "the agent's model; in API-key mode it must be priced in modelproxy.Prices")
	keyFile := fs.String("anthropic-key-file", "", "a file holding the Anthropic API key (ours, mode 0600): API-key mode")
	claudeTokenFile := fs.String("claude-token-file", "", "a file holding your `claude setup-token` (ours, mode 0600, outside the state dir): subscription mode, your own requests only")
	dailyBudget := fs.Float64("daily-budget-usd", 50, "the most this runner's agent may spend in a UTC day, all rounds together (above 0; there is no unlimited)")
	roundBudget := fs.Float64("round-budget-usd", 0, "an optional ceiling on one round's spend; 0 is none")
	script := fs.String("fake-agent", "", "development: a script that plays the agent (no model)")
	guestKind := fs.String("guest", "", "the kind of virtual machine that was made for this runner: hyperv on Windows. (lima, on a Mac, isn't ready: the runner refuses to start with it.) The runner then checks, before it takes a request, that no folder of the host is mounted and that its account has no way to root, and with hyperv also the guest's firewall and what the host offers (docs/Remote-runner.md)")
	guestUntried := fs.Bool("guest-untried", false, "for Reef's own tests: start with a --guest that isn't ready. Don't use it for work: nobody has tried what it lets in")
	var closed []netip.AddrPort
	fs.Func("egress-probe", "ADDRESS:PORT (IPv4), repeatable, with --guest=hyperv: a further address, of the plant for example, that the guest's firewall must refuse", func(v string) error {
		a, err := netip.ParseAddrPort(v)
		if err != nil || !a.Addr().Is4() || a.Port() == 0 {
			return errors.New("want an IPv4 address and a port, such as 192.0.2.1:443")
		}
		closed = append(closed, a)
		return nil
	})
	maxDisk := fs.Int64("max-disk", 256, "with --guest: warn when the guest's disk may grow beyond this many GiB")
	models := map[string]string{}
	fs.Func("model-for", "KIND=MODEL, repeatable: the model for one kind of round (first, gate, answers, comment, rebase, restart); --model for the rest", func(v string) error {
		k, m, ok := strings.Cut(v, "=")
		if !ok || k == "" || m == "" {
			return errors.New("want KIND=MODEL")
		}
		if _, dup := models[k]; dup {
			return fmt.Errorf("%s given twice", k)
		}
		models[k] = m
		return nil
	})
	fs.Parse(args)
	fail := func(code int, format string, a ...any) int {
		fmt.Fprintf(os.Stderr, "reef runner: "+format+"\n", a...)
		return code
	}
	if fs.NArg() > 0 {
		return fail(2, "unexpected arguments: %v", fs.Args())
	}
	if *server == "" || *tokenFile == "" {
		return fail(2, "--server and --token-file are required")
	}
	u, err := runner.CheckRunnerServer(*server)
	if err != nil {
		return fail(2, "%v", err)
	}
	// Given at all, not given with a value: an empty one, from a variable
	// that isn't set, must not fall back to the system's CAs.
	var roots *x509.CertPool
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if given["server-ca"] {
		if u.Scheme != "https" {
			return fail(2, "--server-ca is for an https --server only")
		}
		if roots, err = runner.ReadCAFile(*serverCA); err != nil {
			return fail(2, "%v", err)
		}
	}
	if err := checkBudgetFlags(*dailyBudget, *roundBudget); err != nil {
		return fail(2, "%v", err)
	}
	if err := checkModes(*keyFile, *claudeTokenFile, *script); err != nil {
		return fail(2, "%v", err)
	}
	if given["max-disk"] && !given["guest"] {
		return fail(2, "--max-disk is for a runner with --guest only")
	}
	if *maxDisk < 1 || *maxDisk > 1<<20 {
		return fail(2, "--max-disk is a number of GiB, 1 or more")
	}
	if given["guest"] {
		k, err := guest.Lookup(*guestKind)
		if err != nil {
			return fail(2, "%v", err)
		}
		if *guestUntried && k.Untried == "" {
			return fail(2, "--guest-untried is for a kind of guest that isn't ready, and %s isn't one", k.Name)
		}
	} else if *guestUntried {
		return fail(2, "--guest-untried is for a runner with --guest only")
	}
	if len(closed) > 0 && *guestKind != "hyperv" {
		return fail(2, "--egress-probe is for a runner with --guest=hyperv only")
	}
	lg := log.New(os.Stderr, "", log.LstdFlags)
	if w := guest.WSLWarning(thisHost().Root); w != "" {
		lg.Printf("reef runner: WARNING: %s", w)
	}
	var g *guest.Guest
	if given["guest"] {
		h := thisHost()
		h.AllowUntried = *guestUntried
		if g, err = h.Declare(context.Background(), *guestKind); err != nil {
			return fail(exitGuest, "%v", err)
		}
		if *guestUntried {
			lg.Printf("reef runner: WARNING: --guest-untried: a runner in such a virtual machine isn't ready. This is for tests only")
		}
	} else if err := thisHost().Undeclared(context.Background()); err != nil {
		return fail(exitGuest, "%v", err)
	}
	if *claudeTokenFile != "" {
		// First, before the runner reads any secret.
		if err := runner.Guard(); err != nil {
			return fail(2, "%v", err)
		}
	}
	token, err := runner.ReadTokenFile(*tokenFile)
	if err != nil {
		return fail(2, "%v", err)
	}
	r, err := newRunner(context.Background(), runnerOpts{
		State: *state, Naut: *naut, Claude: *claudeBin, ClaudeVersion: *claudeVersion, Model: *model, Models: models,
		KeyFile: *keyFile, ClaudeTokenFile: *claudeTokenFile, Script: *script, DailyBudgetUSD: *dailyBudget, RoundBudgetUSD: *roundBudget, Log: lg,
	})
	if err != nil {
		return fail(1, "%v", err)
	}
	r.Client = runner.NewClient(u, token, roots)
	if w := sandbox.CopyWarning(); w != "" {
		lg.Printf("reef runner: WARNING: %s", w)
	}
	if g != nil {
		if w := g.DiskWarning(r.State, *maxDisk<<30); w != "" {
			lg.Printf("reef runner: WARNING: %s", w)
		}
		g.Log = func(f string, a ...any) { lg.Printf("reef runner: WARNING: "+f, a...) }
		g.Reach = guest.Reach{Reef: hostPort(u), Closed: closed}
		r.Info.Kernel = g.Kernel
		r.Ready = func(ctx context.Context) error { return g.Check(ctx, r.State) }
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	lg.Printf("reef runner: %s %s, naut %s, taking from %s", r.Info.Agent, r.Info.AgentVersion, r.Info.NautVersion, u)
	err = r.Run(ctx)
	var vm *runner.ErrVersionMismatch
	var st *runner.ErrStopTaking
	var nr *runner.ErrNotReady
	switch {
	case err == nil:
		return 0
	case errors.As(err, &vm):
		return fail(exitVersion, "%v", err)
	case errors.As(err, &st):
		return fail(exitStopTaken, "%v", err)
	case errors.As(err, &nr):
		return fail(exitGuest, "%v", err)
	case errors.Is(err, runner.ErrLocked):
		return fail(1, "%v (%s)", err, *state)
	default:
		return fail(1, "%v", err)
	}
}

// hostPort is the address behind a URL of http or https.
func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = u.Scheme
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// newRunner builds a runner, all but its Client: the state dir, the
// versions, the ledger, the sandbox and the adapter.
func newRunner(ctx context.Context, o runnerOpts) (_ *runner.Runner, err error) {
	if o.KeyFile == "" && o.Script == "" && o.ClaudeTokenFile == "" {
		return nil, errors.New("no agent: API-key mode needs --anthropic-key-file")
	}
	sub := o.ClaudeTokenFile != ""
	state, err := filepath.Abs(o.State)
	if err != nil {
		return nil, err
	}
	if err := olddata.Look(state, olddata.Runner); err != nil { // before its mode is touched
		return nil, err
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		return nil, fmt.Errorf("state dir: %w", err)
	}
	if err := os.Chmod(state, 0o700); err != nil {
		return nil, fmt.Errorf("state dir: %w", err)
	}
	// The sandbox binds only paths with no symlink in them.
	if state, err = filepath.EvalSymlinks(state); err != nil {
		return nil, err
	}
	if err := olddata.Take(state, olddata.Runner); err != nil {
		return nil, err
	}
	// The lock comes first: a second runner on this state dir must touch
	// nothing in it (the ledger's temp file, the copied script).
	lock, err := runner.LockState(state)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			lock.Close()
		}
	}()
	nautPath, err := realPath(o.Naut)
	if err != nil {
		return nil, fmt.Errorf("naut: %w", err)
	}
	nautVersion := o.NautVersion
	if nautVersion == "" {
		if nautVersion, err = nautVersionOf(ctx, nautPath); err != nil {
			return nil, err
		}
	}
	// Subscription mode has no ledger: the plan's own limits stand in for
	// the day's budget.
	var ledger *budget.Ledger
	if !sub {
		if ledger, err = budget.Open(filepath.Join(state, "ledger.json"), o.DailyBudgetUSD, nil); err != nil {
			return nil, fmt.Errorf("ledger: %w", err)
		}
	}
	info := runnerapi.Runner{Version: reefVersion(), Auth: runnerapi.AuthAPIKey, NautVersion: nautVersion}
	// This very program, for the `reef check` of the brief. As the sandbox's helper it is in
	// there anyway.
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	tools := map[string]string{"naut": nautPath, "reef": self}
	rounds := runner.RoundsDir(state)
	roots := []string{rounds}

	var a adapter.Adapter
	var proxy *modelproxy.Proxy
	var claudePath, script string
	if sub {
		if !runnerapi.ValidLabel(o.Model) {
			return nil, fmt.Errorf("--model %q isn't a plain name", o.Model)
		}
		if claudePath, err = realPath(o.Claude); err != nil {
			return nil, fmt.Errorf("claude: %w", err)
		}
		have, err := claudeVersionOf(ctx, claudePath)
		if err != nil {
			return nil, err
		}
		if o.ClaudeVersion != "" && have != o.ClaudeVersion {
			return nil, fmt.Errorf("the claude CLI at %s is %s, and this runner is pinned to %s", claudePath, have, o.ClaudeVersion)
		}
		if !slices.Contains(claude.SubscriptionVersions, have) {
			return nil, fmt.Errorf("the claude CLI at %s is %s, and subscription mode runs only on %v: its handling of the token's pipe is checked per version. Install that version with `curl -fsSL https://claude.ai/install.sh | bash -s %s`, then give its file to --claude (README step 6)", claudePath, have, claude.SubscriptionVersions, claude.SubscriptionVersions[len(claude.SubscriptionVersions)-1])
		}
		// Nowhere the sandbox can read it, then one read to check it.
		if err := runner.CheckClaudeTokenPath(o.ClaudeTokenFile, append([]string{state, claudePath, nautPath}, o.Refuse...)); err != nil {
			return nil, err
		}
		p, err := runner.TokenPipe(o.ClaudeTokenFile)
		if err != nil {
			return nil, err
		}
		p.Close()
		tools["claude"] = claudePath
		info.Agent, info.AgentVersion, info.Model, info.Auth = "claude", have, o.Model, runnerapi.AuthSubscription
	} else if o.KeyFile != "" {
		if _, ok := modelproxy.PriceOf(o.Model); !ok {
			return nil, fmt.Errorf("--model %q has no price in modelproxy.Prices", o.Model)
		}
		if !runnerapi.ValidLabel(o.Model) {
			return nil, fmt.Errorf("--model %q isn't a plain name", o.Model)
		}
		if o.ClaudeVersion == "" {
			return nil, errors.New("--claude-version is required: the runner pins its CLI (the model proxy's beta allowlist is captured from one version)")
		}
		if claudePath, err = realPath(o.Claude); err != nil {
			return nil, fmt.Errorf("claude: %w", err)
		}
		have, err := claudeVersionOf(ctx, claudePath)
		if err != nil {
			return nil, err
		}
		if have != o.ClaudeVersion {
			return nil, fmt.Errorf("the claude CLI at %s is %s, and this runner is pinned to %s", claudePath, have, o.ClaudeVersion)
		}
		if proxy, err = modelproxy.New(o.KeyFile); err != nil {
			return nil, err
		}
		tools["claude"] = claudePath
		info.Agent, info.AgentVersion, info.Model = "claude", have, o.Model
	} else {
		if script, err = copyScript(state, o.Script); err != nil {
			return nil, err
		}
		roots = append(roots, filepath.Dir(script))
		info.Agent, info.AgentVersion, info.Model = "fake", info.Version, "fake"
	}
	if !runnerapi.ValidVersion(info.AgentVersion) {
		return nil, fmt.Errorf("agent version %q isn't a plain version", info.AgentVersion)
	}
	// Every model in the table is checked as --model is, before the
	// runner takes anything: in API-key mode it must have a price.
	if err := runner.CheckModels(o.Models, func(m string) error {
		if proxy != nil {
			if _, ok := modelproxy.PriceOf(m); !ok {
				return fmt.Errorf("%q has no price in modelproxy.Prices", m)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	for _, d := range roots {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	bw := runnerSandbox(tools, roots, append([]string{state}, o.Refuse...))
	if bw.Browser != "" {
		return nil, errors.New("a runner's sandbox gets no browser: only the gate opens a unit's screens")
	}
	var sb sandbox.Runner = bw
	err = bw.Check(ctx)
	// The setup is wrong then, not the host: no reason to go on without a sandbox.
	if at := (*sandbox.ToolPlaceError)(nil); errors.As(err, &at) {
		return nil, fmt.Errorf("the %s program has to be moved to another folder, since no sandbox gets a file from where it is: %w", at.Tool, at.Err)
	}
	if sub {
		// Never unsandboxed, and never where a crash of the CLI could
		// leave a core: the start self-check crashes a dummy in the
		// agent profile and refuses on any core or crash file.
		if err != nil {
			return nil, fmt.Errorf("the sandbox can't run on this host: %w", err)
		}
		if err := coreCheck(ctx, bw); err != nil {
			return nil, fmt.Errorf("subscription mode refused: the core self-check failed: %w", err)
		}
	} else if err != nil {
		// Only the fake agent may run unsandboxed, and only on request.
		if script == "" || os.Getenv(sandbox.UnsafeEnv) != "1" {
			return nil, fmt.Errorf("the sandbox can't run on this host: %w", err)
		}
		fmt.Fprintf(os.Stderr, "reef runner: WARNING the sandbox can't run here (%v); the fake agent runs unsandboxed (%s=1)\n", err, sandbox.UnsafeEnv)
		sb = &sandbox.Unsafe{Allow: []sandbox.Profile{sandbox.Agent}}
	}
	if sub {
		cl := claude.New(sb, nil)
		path := o.ClaudeTokenFile
		cl.Token = func() (*os.File, error) { return runner.TokenPipe(path) }
		a = cl
	} else if proxy != nil {
		cl := claude.New(sb, proxy)
		cl.Ledger = ledger
		a = cl
	} else {
		a = &fake.Fake{Runner: sb, Script: script, Ledger: ledger}
	}
	var secrets []string
	if proxy != nil {
		secrets = proxy.Secrets()
	}
	return &runner.Runner{
		Adapter: a, Ledger: ledger, RoundBudgetUSD: o.RoundBudgetUSD, State: state,
		Info: info, Log: o.Log, Secrets: secrets, Lock: lock, Models: o.Models,
	}, nil
}

// checkModes: exactly one of the three modes.
func checkModes(keyFile, claudeTokenFile, script string) error {
	modes := 0
	for _, f := range []string{keyFile, claudeTokenFile, script} {
		if f != "" {
			modes++
		}
	}
	if modes != 1 {
		return errors.New("give one of --anthropic-key-file (API-key mode), --claude-token-file (subscription mode) or --fake-agent")
	}
	return nil
}

// runnerSandbox makes the agent's sandbox. The gate's browser is never in it, and
// newRunner refuses one that has it; a variable so a test can show that.
var runnerSandbox = func(tools map[string]string, roots, refuse []string) *sandbox.Bwrap {
	return &sandbox.Bwrap{Tools: tools, Roots: roots, Refuse: refuse, Scope: true}
}

// coreCheck is subscription mode's start self-check; a variable so a test
// can show that newRunner can't start without it.
var coreCheck = func(ctx context.Context, b *sandbox.Bwrap) error { return b.CoreCheck(ctx) }

// copyScript copies the fake agent under the state dir, so the sandbox
// binds a file that is ours and under one of its roots.
func copyScript(state, src string) (string, error) {
	src, err := filepath.Abs(src)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return "", fmt.Errorf("fake agent script: %w", err)
	}
	dir := filepath.Join(state, "fake")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, "agent")
	if err := os.WriteFile(dst+".new", b, 0o700); err != nil {
		return "", err
	}
	return dst, os.Rename(dst+".new", dst)
}

// versionOut runs bin --version on the host. Both binaries are the owner's
// own, chosen by flag.
func versionOut(ctx context.Context, bin string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + os.TempDir(), "DISABLE_AUTOUPDATER=1"}
	cmd.WaitDelay = time.Second // for whoever else holds its output
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s --version: %w", bin, err)
	}
	return string(out), nil
}

func nautVersionOf(ctx context.Context, bin string) (string, error) {
	out, err := versionOut(ctx, bin)
	if err != nil {
		return "", err
	}
	v, err := runnerapi.ParseNautVersion(out)
	if err != nil {
		return "", fmt.Errorf("naut --version: %w", err)
	}
	return v, nil
}

// claudeVersionOf reads "2.1.346 (Claude Code)".
func claudeVersionOf(ctx context.Context, bin string) (string, error) {
	out, err := versionOut(ctx, bin)
	if err != nil {
		return "", err
	}
	f := strings.Fields(out)
	if len(f) == 0 || !runnerapi.ValidVersion(f[0]) {
		return "", fmt.Errorf("claude --version printed %q", strings.TrimSpace(out))
	}
	return f[0], nil
}

// versionForTests is reefVersion's answer when a test's build sets it (go build -ldflags -X):
// a build in a worktree has no version of its own.
var versionForTests string

// reefVersion is this binary's version as the runner reports it: the
// module version, else the VCS revision, else "dev".
func reefVersion() string {
	if versionForTests != "" {
		return versionForTests
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	if v := bi.Main.Version; v != "" && v != "(devel)" && runnerapi.ValidVersion(v) {
		return v
	}
	rev, dirty := "", false
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if len(rev) >= 12 {
		v := "dev-" + rev[:12]
		if dirty {
			v += "-dirty"
		}
		return v
	}
	return "dev"
}

// checkBudgetFlags refuses a daily budget of 0 or less (0 is not
// unlimited) and a round ceiling that no round could start under: it is 0
// (none) or at least the $0.50 floor.
func checkBudgetFlags(daily, round float64) error {
	if !(daily > 0) || math.IsInf(daily, 0) {
		return fmt.Errorf("--daily-budget-usd must be above 0 (0 is refused, not unlimited), got %v", daily)
	}
	if round != 0 && (!(round*1e6 >= budget.MinRoundMicro) || math.IsInf(round, 0)) {
		return fmt.Errorf("--round-budget-usd must be 0 (no ceiling) or at least 0.50 (a round's floor), got %v", round)
	}
	return nil
}
