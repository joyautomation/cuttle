package main

// The builder's half of reef serve: the request store, go-aheads, the gate, the runners' and agents' APIs. In this
// order at the start of a process: openBuilding, sign, join, take, start, run, role, listen, serveRunners. An instance that
// becomes the builder while its units run (serve_promote.go) has all that can fail before sign: openBuilding, join, listen.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/boxserve/vouch"
	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/front"
	"github.com/joyautomation/reef/internal/gate"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/instance"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/report"
	"github.com/joyautomation/reef/internal/runnertoken"
	"github.com/joyautomation/reef/internal/sandbox"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/twin"
	"github.com/joyautomation/reef/internal/unitread"
)

type buildOpts struct {
	Name, Repo, State string
	Scratch           string // of the repo, in State; "": git
	Origin            string // the front's
	Host              net.IP // where the front listens
	Sandbox           *sandboxSet
	NautVersion       string
	Remote            builder.Remote // nil: none
	RemoteTimes       builder.RemoteTimes
	Keys              signingKeys
	Times             builder.Times
	RoundTimeout      time.Duration
	Rollout           builder.RolloutTimes
	LinksOff          string // why no link gives a value here (whyLinksOff)
	RunnerAddr        string // the runners' own listener, "" for none
	RunnerOrigin      string
	MaxTwins          int          // requests with a twin at once, 0 for the default
	Box               vouch.Secret // what box-serve says with from where a report came, unset without one
	Fake              bool         // the fake agent plays the agent
}

type building struct {
	o         buildOpts
	deps      *deps
	tokens    *runnertoken.Registry
	svcTokens *runnertoken.Registry
	patTokens *runnertoken.Registry

	inst        *instance.Instance // from join on, as all below
	twins       *twin.Manager
	svc         *builder.Service
	browser     *gateBrowser
	noBrowser   error // why browser is nil
	book        *report.Book
	instanceAPI http.Handler // nil: no instances to hear from
	runnerAPI   http.Handler

	runners net.Listener // listen; nil: none

	promoted *api.Promoted // for the page; nil: it was started as the builder

	marks bool // own looked at the repo's marker at this start, so it is renewed before each change

	told []byte // the status that the pages got last
}

// openBuilding opens all that a builder has on disk. Nothing of it signs, asks the git server or touches a unit.
// The caller closes deps.Store.
func openBuilding(ctx context.Context, o buildOpts) (*building, error) {
	b := &building{o: o}
	b.tokens = runnertoken.OpenRegistry(o.State)
	b.tokens.Logf = func(format string, a ...any) { fmt.Fprintf(os.Stderr, "reef serve: "+format+"\n", a...) }
	if err := b.tokens.Check(); err != nil && !errors.Is(err, os.ErrNotExist) {
		// Fails closed: every runner call gets 401 until it is fixed.
		fmt.Fprintln(os.Stderr, "reef serve: WARNING: runner tokens:", err)
	}
	b.svcTokens = runnertoken.OpenServiceRegistry(o.State)
	b.svcTokens.Logf = b.tokens.Logf
	if err := b.svcTokens.Check(); err != nil && !errors.Is(err, os.ErrNotExist) {
		// Fails closed: every service call gets 401 until it is fixed.
		fmt.Fprintln(os.Stderr, "reef serve: WARNING: service tokens:", err)
	}
	b.patTokens = runnertoken.OpenPATRegistry(o.State)
	b.patTokens.Logf = b.tokens.Logf
	if err := b.patTokens.Check(); err != nil && !errors.Is(err, os.ErrNotExist) {
		// Fails closed: every MCP call gets 401 until it is fixed.
		fmt.Fprintln(os.Stderr, "reef serve: WARNING: personal access tokens:", err)
	}
	var err error
	if b.deps, err = newDeps(ctx, o.Repo, o.State, cmp.Or(o.Scratch, "git"), o.Sandbox.Runner, b.tokens.Logf); err != nil {
		return nil, err
	}
	if err := giveKeys(o.Remote, o.Keys, builder.WhoAtStart(b.deps.Store, b.deps.Repo), b.deps.Repo, o.State, b.tokens.Logf); err != nil {
		b.deps.Store.Close()
		return nil, fmt.Errorf("go-aheads: %w", err)
	}
	return b, nil
}

// sign looks at what the git server has, and can sign and push a go-ahead for the main that is there. An instance
// that becomes the builder does this only once its own go-ahead is the newest: before that, what the server has looks
// like another's takeover, and that is saved for good.
func (b *building) sign(ctx context.Context) error {
	list := func(ctx context.Context, alone bool) {
		err := follow.OpenGiven(b.o.Repo).Start(func() (follow.Before, error) {
			x, err := beforeList(ctx, b.deps.Repo)
			x.Alone = alone
			return x, err
		})
		if err != nil && ctx.Err() == nil {
			// Without the list a join asks once more than it must, and no unit here needs it.
			fmt.Fprintln(os.Stderr, "reef serve: WARNING: the list of the instances that got a join file can't be made, so each join asks whether another machine runs as that instance:", err)
		}
	}
	list(ctx, false) // with a go-ahead saved here; else once the git server says that it has none
	if r, ok := b.o.Remote.(*remote.Remote); ok {
		r.BeforeFirst(func(ctx context.Context) { list(ctx, true) })
	}
	warn, err := startSigning(ctx, b.o.Remote, b.o.Keys, b.deps.Repo, b.tokens.Logf)
	if err != nil {
		return fmt.Errorf("go-aheads: %w", err)
	}
	if warn != "" {
		fmt.Fprintln(os.Stderr, "reef serve: WARNING:", warn)
	}
	return nil
}

// beforeList is what the repo says of who may have joined before this builder kept a list of it. A go-ahead that was
// fetched from the git server can be newer than main here: who it, and the versions below it, name counts too.
func beforeList(ctx context.Context, repo *gitws.Repo) (x follow.Before, err error) {
	refs, err := repo.GoRefs(ctx)
	if err != nil {
		return x, err
	}
	last, err := remote.Saved(ctx, repo)
	x.Signed, x.Later = len(refs) > 0, err != nil || last.Term > 1
	head, err := repo.Head(ctx)
	if err != nil {
		return x, err
	}
	names := map[string]bool{}
	for _, c := range append([]string{head}, slices.Sorted(maps.Values(refs))...) {
		named, err := repo.EverNamed(ctx, c)
		if err != nil {
			return x, err
		}
		for _, n := range named {
			names[n] = true
		}
	}
	for _, oid := range refs {
		var rec goahead.Record
		data, _, err := repo.ReadGoAhead(ctx, oid)
		if err == nil {
			err = json.Unmarshal(data, &rec)
		}
		if err != nil {
			x.Later = true // nobody can say who signed it
			continue
		}
		for _, i := range rec.Instances {
			names[i.Name] = true
		}
	}
	x.Named = slices.Sorted(maps.Keys(names))
	return x, nil
}

// twinsOf are the twins of an instance that builds.
func (b *building) twinsOf(pool *serve.Pool, host string) *twin.Manager {
	return &twin.Manager{Runner: b.deps.Runner, Naut: b.o.Sandbox.Naut, StateDir: b.o.State, Pool: pool, Host: host, FrontOrigin: b.o.Origin,
		Most: b.o.MaxTwins, FreeMemory: freeMemory}
}

// join makes the builder over inst, with these twins. inst isn't changed by it (take).
func (b *building) join(inst *instance.Instance, twins *twin.Manager) error {
	if twins == nil {
		return errors.New("a builder needs twins")
	}
	b.inst, b.twins = inst, twins
	b.browser, b.noBrowser = newGateBrowser(b.o.State, b.o.Sandbox.Naut)
	var forGate *gate.Browser
	if b.browser != nil {
		forGate = b.browser.forGate()
	}
	var err error
	b.svc, err = newService(b.deps, inst, b.o.Name, b.o.State, serviceOpts{Twins: twins, Browser: forGate, Naut: b.o.Sandbox.Naut, NautVersion: b.o.NautVersion, Tokens: b.tokens, Times: b.o.Times, Timeout: b.o.RoundTimeout, Remote: b.o.Remote, RemoteTimes: b.o.RemoteTimes})
	if err != nil {
		return err
	}
	b.svc.Builder.BeforeLanding = b.beforeLanding
	// Before the builder's loop, which asks it before a merge.
	var instances *front.Instances
	b.book, instances = newBook(b.o.Remote, b.deps.Repo, b.o.State, b.tokens.Logf)
	if b.book != nil {
		b.svc.Changes, b.svc.Builder.TooOld, b.svc.UnitsOf = b.book.Changes, b.book.TooOld, b.book.UnitsOf
		followed(b.svc.Builder, b.o.Remote, b.book, inst.Status)
		b.svc.Builder.RolloutTimes = b.o.Rollout
		instances.Requests, instances.Front, instances.Box = b.svc, elsewhere(b.o.Origin), b.o.Box
		b.instanceAPI = instances.Handler()
	}
	b.runnerAPI = (&front.Runner{Server: b.svc.Builder, Lookup: lookup(b.tokens), Logf: b.tokens.Logf}).Handler()
	return nil
}

// take gives the instance what only a builder has: the twins, and the sandboxed look at fields.
func (b *building) take() {
	if b.inst.Twins != b.twins { // else its maker has given them
		b.inst.SetTwins(b.twins)
	}
	if g, ok := b.svc.Builder.Gate.(*gate.Gate); ok {
		b.inst.Nauts.SetCheckFields(g.CheckFields)
	}
}

// start brings the units to what main says through plant: a plantStart at the start of a process, which ends the
// controllers that a killed serve left running. Told to stop meanwhile, it gives contract.ErrCutOff.
func (b *building) start(ctx context.Context, plant contract.Applier) error {
	d, nauts, name := b.deps, b.inst.Nauts, b.o.Name
	head, err := d.Head(ctx)
	if err != nil {
		return fmt.Errorf("reading main: %w", err)
	}
	floor, err := follow.OpenRepoMark(b.o.Repo, b.o.State).Floor()
	if err != nil {
		return fmt.Errorf("the version below which no unit here may start can't be read, so none was started: %w. Run reef builder catch-up (see \"Put a builder back from a copy\" in docs/Git-server.md)", err)
	}
	// With a remote the plant doesn't start on a merge that the remote isn't known to have.
	// Only a revert that is on the plant is an exception (builder.Start).
	plan, res, err := startPlant(ctx, plant, builder.Start{Remote: b.o.Remote, Head: head, Floor: floor, List: d.Store.List,
		Merges: func() ([]builder.Merge, error) { return d.Repo.Merges(ctx, "") },
		Exists: func(c string) bool { return d.Repo.HasCommit(ctx, c) },
		Holds:  func(c, old string) bool { return d.Repo.Holds(ctx, c, old) },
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
		Last:  b.inst.Last(), Forget: b.inst.ForgetLast, PutBack: b.svc.Builder.UsePutBack,
		Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }})
	if errors.Is(err, contract.ErrCutOff) {
		return err
	}
	if err != nil {
		return fmt.Errorf("starting the units: %w", err)
	}
	b.began(plan, res)
	return nil
}

// began tells the builder how its units started. Before run.
func (b *building) began(p builder.StartPlan, res contract.ApplyResult) {
	b.svc.Builder.Started(p, res)
	b.svc.Builder.LinksOff = b.o.LinksOff
}

// run starts the builder's loop and what goes beside it, each in loop, all until ctx ends. After start, so a
// pending push that goes through can't be applied and then overwritten by an older start.
func (b *building) run(ctx context.Context, loop *sync.WaitGroup) {
	if err := b.twins.SweepSaved(); err != nil {
		fmt.Fprintln(os.Stderr, "reef serve: WARNING: can't remove what a check of saved values left behind, copies of them:", err)
	}
	if g, ok := b.svc.Builder.Gate.(*gate.Gate); ok {
		if err := g.Sweep(); err != nil {
			fmt.Fprintln(os.Stderr, "reef serve: WARNING: can't remove what the gate left behind:", err)
		}
		if b.browser != nil {
			b.browser.lookWith(g)
		}
	}
	loop.Go(func() {
		// Before the first round, so that each has it. Only the builder waits for it, also when
		// naut hangs: the units' upkeep, the front and the runners' listener don't. Until the
		// builder runs, a runner is told that Reef is starting, and tries again.
		if g, ok := b.svc.Builder.Gate.(*gate.Gate); ok {
			guide, why := g.Guide(ctx)
			if b.svc.Builder.Guide = guide; guide == "" && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "reef serve: WARNING: "+noGuide(why))
			}
		}
		if err := b.svc.Builder.Run(ctx); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "reef serve: builder:", err)
		}
	})
	// Beside the start, not before it: the units run whatever naut says here.
	if g, ok := b.svc.Builder.Gate.(*gate.Gate); ok {
		loop.Go(func() {
			if w := g.NautWarning(ctx); w != "" && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "reef serve: WARNING:", w)
			}
			checkGateBrowser(ctx, b.browser, b.noBrowser)
		})
		loop.Go(func() {
			day := time.NewTicker(24 * time.Hour)
			defer day.Stop()
			everyDay(ctx, day.C, func() []string { return daily(b.browser, sandbox.CopyWarning) },
				func(l string) { fmt.Fprintln(os.Stderr, "reef serve:", l) })
		})
	}
}

// others are what the other instances reported.
func (b *building) others(ctx context.Context) []api.ReportedInstance {
	if b.book == nil {
		return nil
	}
	return b.book.News(ctx)
}

// role is what the front serves for a builder.
func (b *building) role() front.Role {
	onFront := front.RunnerLocal(b.runnerAPI)
	var instancesOnFront http.Handler
	if b.instanceAPI != nil {
		instancesOnFront = front.RunnerLocal(b.instanceAPI)
	}
	if b.o.RunnerAddr != "" {
		onFront = front.RunnerElsewhere()
		if b.instanceAPI != nil {
			instancesOnFront = front.RunnerElsewhere()
		}
	}
	return front.Role{
		Service: b.svc,
		Instance: func(ctx context.Context) api.InstanceStatus {
			st := b.status(ctx)
			st.Stub = b.o.Fake // the fake agent is a stand-in
			return st
		},
		Runner: onFront, Instances: instancesOnFront,
		ServiceAPI: (&front.ServiceAPI{Intake: b.svc, Lookup: serviceLookup(b.svcTokens),
			SpoolDir: filepath.Join(b.o.State, "spool")}).Handler(),
		Agent: agentHandler(b.o.Host, b.patTokens, b.svc, &unitread.Reader{Port: b.inst.Nauts.Port}, b.tokens.Logf),
	}
}

// listen takes the address of the runners' own listener, when there is one. Nobody is answered yet.
func (b *building) listen() (err error) {
	if b.o.RunnerAddr == "" {
		return nil
	}
	if b.runners, err = net.Listen("tcp", b.o.RunnerAddr); err != nil {
		return fmt.Errorf("the runners' address %s: %w", b.o.RunnerAddr, err)
	}
	return nil
}

// serveRunners answers there: the runner API and nothing else. It ends with ctx; failed is called when it fails
// before that.
func (b *building) serveRunners(ctx context.Context, failed func()) {
	if b.runners == nil {
		return
	}
	srv := &http.Server{Handler: front.RunnerOnly(b.runnerAPI, b.instanceAPI, b.o.RunnerAddr, b.o.RunnerOrigin), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 5 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10}
	go func() { <-ctx.Done(); srv.Close() }()
	go func() {
		if err := srv.Serve(b.runners); err != nil && ctx.Err() == nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "reef serve: the runners' listener:", err)
			failed()
		}
	}()
}

// close gives up what openBuilding and listen took, of a builder that doesn't run.
func (b *building) close() {
	if b.runners != nil {
		b.runners.Close()
	}
	b.deps.Store.Close()
}

// tell tells the stream when a unit's status moved. One at a time.
// The status holds only what changes with a unit (commit,
// health, port, last apply), nothing that ticks.
// A runner's seen_at ticks with every heartbeat, so it
// is left out of the comparison; the rest of runners[]
// (polling, blocked, lease, budget) goes out when it moves.
func (b *building) tell(ctx context.Context) {
	st := b.status(ctx)
	if now, err := json.Marshal(unticked(st)); err == nil && !bytes.Equal(now, b.told) {
		b.told = now
		b.svc.PublishInstance(st)
	}
}

// status is what the page says of this builder.
func (b *building) status(ctx context.Context) api.InstanceStatus {
	st := b.inst.Status(ctx)
	st.Instances, st.Promoted = b.others(ctx), b.promoted
	if r, ok := b.o.Remote.(*remote.Remote); ok {
		st.TakenOver = r.TakenOver()
	}
	return b.svc.WithRunners(st)
}
