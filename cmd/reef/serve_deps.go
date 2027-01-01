package main

// What `reef serve` builds from the other tracks: the system repo
// (gitws), the request store, the sandbox runner for twins, and, once the
// instance exists, the builder and its api.Service.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/contextb"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/diagram"
	"github.com/joyautomation/reef/internal/gate"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/instance"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/runnerapi"
	"github.com/joyautomation/reef/internal/sandbox"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/system"
	"github.com/joyautomation/reef/internal/twin"
	"github.com/joyautomation/reef/internal/unitread"
)

type deps struct {
	Repo   *gitws.Repo
	Store  *store.File
	Export serve.ExportFunc
	Head   func(ctx context.Context) (string, error)
	Runner sandbox.Runner
	Leader func(ctx context.Context) (string, error) // remote.Leader
}

// plantStart is the start apply: it ends the controllers that a killed serve left
// running, every one before the first unit starts, and only once the commit's
// system.yaml reads. A start that can't happen leaves them controlling.
type plantStart struct {
	inst   *instance.Instance
	nauts  *serve.NautHost
	leader func(ctx context.Context) (string, error) // builder.Builder.Leader
}

func (p plantStart) Apply(ctx context.Context, req contract.ApplyRequest) (contract.ApplyResult, error) {
	sys, err := p.nauts.System(req.Commit)
	if err != nil {
		return contract.ApplyResult{}, fmt.Errorf("reading system.yaml at %s: %w", req.Commit, err)
	}
	leader, err := p.leader(ctx)
	if err == nil {
		err = canServe(sys, leader, p.inst.Name)
	}
	if err != nil {
		return contract.ApplyResult{}, err
	}
	p.nauts.EndLeftovers(ctx)
	return p.inst.Apply(ctx, req)
}

// canServe says why the units of the instance name can't start under reef serve without --follow. The role in the
// file counts only as long as no go-ahead says who builds (leader). One that was replaced runs its units all the
// same, since nobody else may: it just approves and pushes nothing.
func canServe(sys *system.System, leader, name string) error {
	if leader == "" {
		return sys.CanServe(name)
	}
	return sys.Names(name)
}

// startPlant is the start apply: every assigned unit on the commit that builder.Start
// chooses, and one that can't run it on what it ran before. Told to stop meanwhile, it gives
// contract.ErrCutOff.
func startPlant(ctx context.Context, inst contract.Applier, s builder.Start) (builder.StartPlan, contract.ApplyResult, error) {
	p, err := s.Plan(ctx)
	if builder.Ending(ctx) {
		// Git may have gone first, and a plan that it didn't answer is wrong without an error: it
		// forgets the last good commit, or knows no way back.
		return p, contract.ApplyResult{}, contract.ErrCutOff
	}
	if err != nil {
		return p, contract.ApplyResult{}, err
	}
	if p.Below && s.Forget != nil {
		if err := s.Forget(); err != nil {
			s.Logf("reef serve: forgetting that every unit ran %s last: %v", s.Last, err)
		}
	}
	s.Follow(p)
	res, err := inst.Apply(ctx, p.Request())
	if err != nil && ctx.Err() != nil {
		err = contract.ErrCutOff
	}
	return p, res, err
}

// newDeps opens the system repo (a bare repo made by gitws.Init, owned by us
// with mode 0700) and the request store. The caller holds serve.LockState:
// opening the repo changes files. scratch is the repo's folder in state, "git" but where another one has that.
func newDeps(ctx context.Context, repo, state, scratch string, runner sandbox.Runner, logf func(string, ...any)) (*deps, error) {
	r, err := gitws.Open(ctx, repo, filepath.Join(state, scratch), logf)
	if err != nil {
		return nil, fmt.Errorf("system repo %s: %w", repo, err)
	}
	st, err := store.OpenState(state)
	if err != nil {
		if errors.Is(err, store.ErrLocked) {
			return nil, fmt.Errorf("another reef serve already uses %s", state)
		}
		return nil, err
	}
	return &deps{
		Repo: r, Store: st, Head: r.Head, Export: r.Export,
		Runner: runner,
		Leader: func(ctx context.Context) (string, error) { return remote.Leader(ctx, r) },
	}, nil
}

// sandboxSet is what serve builds for the sandbox: the runner and the host
// paths it binds as tools.
type sandboxSet struct {
	Runner sandbox.Runner
	Naut   string // naut, resolved: the bound tool path
}

// realPath finds an executable and resolves it to an absolute path with no
// symlink, the only form the Bwrap runner binds.
func realPath(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	if p, err = filepath.Abs(p); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// newSandbox makes the bwrap Runner for the gate and the twins, and checks
// at once that this host can run it. state is absolute and has no
// symlink. No agent runs here: runners run it.
func newSandbox(ctx context.Context, state, naut string) (*sandboxSet, error) {
	nautPath, err := realPath(naut)
	if err != nil {
		return nil, fmt.Errorf("naut: %w", err)
	}
	tools := map[string]string{"naut": nautPath}
	// The per-run dirs the gate and the twins make under state. Never
	// state itself: it holds the store and every attachment.
	roots := []string{"agent", "twin", "gate", "export", "diagram", twin.SavedDir}
	for i, r := range roots {
		roots[i] = filepath.Join(state, r)
		if err := os.MkdirAll(roots[i], 0o700); err != nil {
			return nil, err
		}
	}
	r := &sandbox.Bwrap{Tools: tools, Roots: roots, Refuse: []string{state}, Scope: true,
		Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, "reef serve: "+f+"\n", a...) }}
	if err := r.Check(ctx); err != nil {
		return nil, fmt.Errorf("the sandbox can't run on this host: %w", err)
	}
	return &sandboxSet{Runner: r, Naut: nautPath}, nil
}

// nautVersion reads naut's version as runners do: the second field of
// `naut --version` (runnerapi.ParseNautVersion). A take from a runner
// whose naut differs is refused.
func nautVersion(ctx context.Context, naut string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, naut, "--version")
	cmd.WaitDelay = time.Second // for whoever else holds its output
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s --version: %w", naut, err)
	}
	return runnerapi.ParseNautVersion(string(out))
}

// serviceOpts are the builder's settings from serve.
type serviceOpts struct {
	Twins       *twin.Manager  // never nil
	Naut        string         // the naut tool path, for the gate
	NautVersion string         // Reef's naut version, for takes
	Tokens      builder.Tokens // the runner token registry, for revocation
	Times       builder.Times  // the protocol's times; zero: runnerapi's
	Timeout     time.Duration  // a round's timeout (--round-timeout)
	Browser     *gate.Browser  // for the gate alone; nil: none
	Remote      builder.Remote // CI/CD mode; nil: off
	RemoteTimes builder.RemoteTimes
}

// newService makes the builder and the api.Service over the instance. The
// gate runs naut check in the gate sandbox, and the context builder reads
// the round's export and the live unit's tags. The builder's loop always
// runs: runners take its rounds.
func newService(d *deps, inst *instance.Instance, name, state string, o serviceOpts) (*builder.Service, error) {
	att, err := filepath.Abs(filepath.Join(state, "attachments"))
	if err != nil {
		return nil, err
	}
	scratch, err := filepath.Abs(filepath.Join(state, "gate"))
	if err != nil {
		return nil, err
	}
	g := &gate.Gate{Naut: o.Naut, Runner: d.Runner, Scratch: scratch, Browser: o.Browser}
	b := &builder.Builder{
		Leader: d.Leader,
		Store:  d.Store, WS: d.Repo, Twins: o.Twins, Applier: inst, Runs: inst.Rec.Runs, Ran: inst.Rec.Ran, Wanted: inst.Rec.Wanted,
		Instance: name, System: inst.Nauts.System,
		State: state, Attachments: att,
		Gate:        g,
		NautVersion: o.NautVersion, Version: reefVersion(), Tokens: o.Tokens, Times: o.Times, Timeout: o.Timeout,
		Remote: o.Remote, RemoteTimes: o.RemoteTimes,
		ContextBuilder: &contextb.Builder{Instance: name, Live: liveValues(inst.Nauts.Port)},
	}
	status := func(ctx context.Context) (api.InstanceStatus, error) { return inst.Status(ctx), nil }
	svc, err := builder.NewService(d.Store, b, name, status)
	if err != nil {
		return nil, err
	}
	g.Logf = svc.Logf
	dm := &diagram.Modeler{Naut: o.Naut, Version: o.NautVersion, Runner: d.Runner, WS: d.Repo,
		Scratch: filepath.Join(state, "diagram"), KeyShaped: builder.KeyShapedString,
		Logf: func(f string, a ...any) { svc.Logf(f, a...) }}
	svc.LostValues = lostValues(inst.Nauts)
	b.Saved = savedChecks{inst}
	svc.Diagrams, svc.Logic, svc.Running = dm, dm, inst.Nauts.Running
	// The offer on the card stands on the one that the instance's status says; an approval looks again.
	if inst.Naut != nil {
		svc.NautMoved, svc.NautNow = inst.Naut.Moved, inst.Naut.Now
	}
	return svc, nil
}

// lostValues is what the card asks for the values behind the names in an apply's result.
func lostValues(h *serve.NautHost) func(context.Context, contract.UnitApply) api.LostUnit {
	return func(ctx context.Context, u contract.UnitApply) api.LostUnit {
		l := cmp.Or(u.Lost, u.Stays) // of one start
		vs, why := h.LostValues(ctx, u.Unit, u.Commit, *l)
		return api.LostUnit{Values: cardValues(vs), Why: why}
	}
}

// mostCardValues is how many values of a unit a card gets.
const mostCardValues = 200

// cardText is a value as the card gets it.
func cardText(b []byte) string {
	const most = 4000
	if r := []rune(string(b)); len(r) > most {
		return string(r[:most]) + "…"
	}
	return string(b)
}

// cardValues are vs as the card gets them.
func cardValues(vs []serve.LostValue) []api.LostValue {
	out := []api.LostValue{}
	for _, v := range vs[:min(len(vs), mostCardValues)] {
		x := api.LostValue{Kind: v.Kind, What: v.What, Name: v.Name, Was: cardText(v.Was), Started: cardText(v.Started)}
		if v.Tick != "" && !strings.HasSuffix(x.Was, "…") && !strings.HasSuffix(x.Started, "…") { // nobody chooses by the beginning of a value
			x.Tick = v.Tick
		}
		out = append(out, x)
	}
	return out
}

// savedChecks is the builder's SavedChecker over an instance.
type savedChecks struct{ inst *instance.Instance }

func (s savedChecks) Run(unit string) (string, string, time.Time) {
	_, commit, began := s.inst.Nauts.RunOf(unit)
	return s.inst.Nauts.SavedState(unit), commit, began
}

func (s savedChecks) Hidden(ctx context.Context, unit string) string {
	return s.inst.Nauts.ShowsValues(ctx, unit)
}

// revertedValue is v as the card of a revert gets it.
func revertedValue(v serve.WasLost) api.RevertedValue {
	x := api.RevertedValue{Kind: v.Kind, What: v.What, Name: v.Name, Was: cardText(v.Was), Now: cardText(v.Now), NowWhy: v.NowWhy}
	x.Cut = strings.HasSuffix(x.Was, "…") || strings.HasSuffix(x.Now, "…") // no JSON ends so
	if !x.Cut {                                                            // nobody chooses by the beginning of a value
		x.Tick, x.Fit = v.Tick, v.Fit
	}
	return x
}

func (s savedChecks) LostAt(ctx context.Context, unit string, pick func([]contract.LostList) (int, error)) (api.RevertedUnit, bool, error) {
	l, found, err := s.inst.Nauts.LostAt(ctx, unit, pick)
	out := api.RevertedUnit{At: l.At, Some: l.Some, Why: l.Why, More: max(0, len(l.Values)-mostCardValues), Values: []api.RevertedValue{}}
	for _, v := range l.Values[:len(l.Values)-out.More] {
		out.Values = append(out.Values, revertedValue(v))
	}
	return out, found, err
}

func (s savedChecks) Fits(ctx context.Context, id, unit, dir string, pick func([]contract.LostList) (int, error)) map[string]contract.PutFit {
	vs, err := s.inst.Nauts.LostToPut(ctx, unit, pick)
	if err != nil || len(vs) == 0 {
		return nil
	}
	return s.inst.Twins.CheckPutBack(ctx, s.inst.Nauts, id, unit, dir, vs)
}

func (s savedChecks) KeepPutBack(ctx context.Context, unit, id string, approved time.Time, picks []func([]contract.LostList) (int, error), stays builder.Stays, ticks []string) error {
	of, _ := stays.(unitStays)
	err := s.inst.Nauts.KeepPutBack(ctx, unit, id, approved, picks, of.found, ticks)
	if errors.Is(err, serve.ErrPutChanged) {
		return builder.ErrPutChanged
	}
	return err
}

func (s savedChecks) PutBacks() (out []builder.PutBack) {
	for _, p := range s.inst.Nauts.PutBacks() {
		out = append(out, builder.PutBack(p))
	}
	return out
}

func (s savedChecks) UsePutBack(unit, id, commit string, approved time.Time) {
	s.inst.Nauts.UsePutBack(unit, id, commit, approved)
}

func (s savedChecks) PutBackDone(unit, id string, approved time.Time) (back, inits map[string][]string, ok bool) {
	return s.inst.Nauts.PutBackDone(unit, id, approved)
}

func (s savedChecks) PutBackLines(by map[string][]string) []contract.UndoneLine {
	return serve.PutBackLines(by)
}

func (s savedChecks) DropPutBack(unit, id string) error { return s.inst.Nauts.DropPutBack(unit, id) }

func (s savedChecks) Wants(commit string) ([]string, error) {
	sys, err := s.inst.Nauts.System(commit)
	if err != nil {
		return nil, err
	}
	return sys.UnitsOn(s.inst.Rec.Instance), nil
}

func (s savedChecks) Earlier(ctx context.Context, unit, head, version string) (bool, time.Time) {
	return s.inst.Nauts.SavedByEarlier(ctx, unit, head, version)
}

func (s savedChecks) Has(unit string) (string, bool) { return s.inst.Nauts.HasSaved(unit) }

func (s savedChecks) Check(ctx context.Context, id, unit, dir string) (contract.SavedCheck, []api.LostValue, builder.Stays, bool) {
	a := s.inst.Twins.CheckSaved(ctx, s.inst.Nauts, id, unit, dir)
	var stays builder.Stays
	if len(a.StayValues) > 0 {
		stays = unitStays{s.inst.Nauts, unit, serve.Stays{Folder: a.Folder, Values: a.StayValues}}
	}
	return contract.SavedCheck{Unit: unit, Why: a.Why, Lines: a.Lines, Fresh: a.Fresh}, cardValues(a.Values), stays, !a.Quiet
}

// unitStays is a builder.Stays over what a load of unit found.
type unitStays struct {
	nauts *serve.NautHost
	unit  string
	found serve.Stays
}

func (s unitStays) Now() ([]contract.UndoneLine, []api.LostValue) {
	now := s.nauts.StaysNow(s.unit, s.found)
	return now.Lines(), cardValues(now.Values)
}

// liveValues is the context builder's read of a running unit's tags.
func liveValues(port func(unit string) int) func(context.Context, string) (contextb.Live, error) {
	r := &unitread.Reader{Port: port}
	return func(ctx context.Context, unit string) (contextb.Live, error) {
		st, err := r.Whole(ctx, unit)
		if err != nil {
			// The agent gets the reader's sentence without its code, and none
			// that only a caller of the unit tools can act on.
			if e := (*api.Error)(nil); errors.As(err, &e) && e.Code != api.CodeTooLarge {
				return contextb.Live{}, errors.New(e.Message)
			}
			return contextb.Live{}, errors.New("the unit's answer couldn't be read")
		}
		// The values are worth having without it: quality is then unknown.
		meta, err := r.Meta(ctx, unit)
		return contextb.Live{State: st, QualityKnown: err == nil && meta.Quality}, nil
	}
}

// noGuide is what serve says when naut gave no guide for the agents, and why.
func noGuide(why string) string {
	return "naut gave no guide for the agents (" + why + "), so they work without it. Everything else runs as always. What to do: check that `naut agents` works on this machine, and restart reef serve."
}
