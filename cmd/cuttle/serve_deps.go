package main

// What `cuttle serve` builds from the other tracks: the system repo
// (gitws), the request store, the sandbox runner for twins, and, once the
// instance exists, the builder and its api.Service.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/contextb"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/diagram"
	"github.com/joyautomation/cuttle/internal/gate"
	"github.com/joyautomation/cuttle/internal/gitws"
	"github.com/joyautomation/cuttle/internal/instance"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/serve"
	"github.com/joyautomation/cuttle/internal/store"
)

type deps struct {
	Repo   *gitws.Repo
	Store  *store.File
	Export serve.ExportFunc
	Head   func(ctx context.Context) (string, error)
	Runner sandbox.Runner
}

// applyAll is the apply that starts every assigned unit: no Prev, and no
// changed paths (nothing runs yet, so every assigned unit starts).
func applyAll(commit string) contract.ApplyRequest {
	return contract.ApplyRequest{Commit: commit}
}

// startProbe bounds the start's one question to the remote: a black-holed
// remote must not hold the plant back for the git timeout.
const startProbe = 15 * time.Second

// plantStart is the start apply: it ends the controllers that a killed serve left
// running, every one before the first unit starts, and only once the commit's
// system.yaml reads. A start that can't happen leaves them controlling.
type plantStart struct {
	inst  *instance.Instance
	nauts *serve.NautHost
}

func (p plantStart) Apply(ctx context.Context, req contract.ApplyRequest) (contract.ApplyResult, error) {
	if _, err := p.nauts.System(req.Commit); err != nil {
		return contract.ApplyResult{}, fmt.Errorf("reading system.yaml at %s: %w", req.Commit, err)
	}
	p.nauts.EndLeftovers(ctx)
	return p.inst.Apply(ctx, req)
}

// requestLister is the store as the start reads it.
type requestLister interface {
	List() ([]store.Request, error)
}

// fallbackStart is the commit to start on when the remote can't be asked,
// and why (for the log). Never a merge that isn't known pushed:
//   - a request merged here whose push of main never went through: the
//     commit before the oldest such merge (its Remote.Onto);
//   - else the newest merge recorded as pushed (by the store's order, and
//     only a commit the repo holds);
//   - else local head: no request ever went through the remote.
func fallbackStart(all []store.Request, head string, exists func(string) bool) (string, string) {
	var unpushed, pushed *store.Request
	through := false
	for i := range all {
		r := &all[i]
		if r.Remote == nil || r.Merge == "" {
			continue
		}
		through = true
		switch {
		case !r.Remote.MainPushed:
			if unpushed == nil || r.UpdatedAt.Before(unpushed.UpdatedAt) {
				unpushed = r
			}
		case exists(r.Merge):
			if pushed == nil || r.UpdatedAt.After(pushed.UpdatedAt) {
				pushed = r
			}
		}
	}
	if unpushed != nil {
		if on := unpushed.Remote.Onto; on != "" && exists(on) {
			return on, "the commit before " + unpushed.ID + ", the oldest merge whose push of main never went through"
		}
	}
	if pushed != nil {
		return pushed.Merge, "the newest merge recorded as pushed (" + pushed.ID + ")"
	}
	if through {
		return head, "LOCAL HEAD: requests went through the remote but no commit known to be pushed is in the repo"
	}
	return head, "local head: no request ever went through the remote"
}

// startPlant is the start apply: every assigned unit on the commit the
// remote holds, or on that of a revert that a person sent onto the plant before the remote
// had it (builder.StartOn): the remote's would bring the bad change back. With a remote
// that can't be asked (down, token refused, a hand-edited main) the plant still starts, on fallbackStart's commit,
// and the log says which case it took and both commits. A store that can't
// be read is an error: the start doesn't guess.
func startPlant(ctx context.Context, inst interface {
	Apply(context.Context, contract.ApplyRequest) (contract.ApplyResult, error)
}, rem builder.Remote, head string, st requestLister, exists func(string) bool, merges func() ([]builder.Merge, error), logf func(string, ...any)) (contract.ApplyResult, error) {
	commit := head
	var ahead *store.Request
	var all []store.Request
	if rem != nil {
		var err error
		if all, err = st.List(); err != nil {
			return contract.ApplyResult{}, fmt.Errorf("the request store can't be read (%v): not guessing which commit to start on", err)
		}
		if ahead, err = builder.StartOn(all, merges); err != nil {
			return contract.ApplyResult{}, err
		}
	}
	if ahead != nil {
		commit = ahead.Merge
		logf("cuttle serve: starting on %s, the revert %s, which went onto the plant before the remote had it", commit, ahead.ID)
	} else if rem != nil {
		pctx, cancel := context.WithTimeout(ctx, startProbe)
		held, err := rem.HeldHead(pctx, head)
		cancel()
		switch {
		case err == nil:
			if held != head {
				logf("cuttle serve: local main %s is ahead of the remote's: starting on the remote's %s", head, held)
			}
			commit = held
		default:
			var why string
			commit, why = fallbackStart(all, head, exists)
			logf("cuttle serve: the remote can't be asked (%v): starting on %s, %s; local main is %s", err, commit, why, head)
		}
	}
	return inst.Apply(ctx, applyAll(commit))
}

// newDeps opens the system repo (a bare repo made by gitws.Init, owned by us
// with mode 0700) and the request store.
func newDeps(ctx context.Context, repo, state string, runner sandbox.Runner) (*deps, error) {
	r, err := gitws.Open(ctx, repo, filepath.Join(state, "git"))
	if err != nil {
		return nil, fmt.Errorf("system repo %s: %w", repo, err)
	}
	st, err := store.OpenState(state)
	if err != nil {
		if errors.Is(err, store.ErrLocked) {
			return nil, fmt.Errorf("another cuttle serve already uses %s", state)
		}
		return nil, err
	}
	return &deps{
		Repo: r, Store: st, Head: r.Head, Export: r.Export,
		Runner: runner,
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
	roots := []string{"agent", "twin", "gate", "export", "diagram"}
	for i, r := range roots {
		roots[i] = filepath.Join(state, r)
		if err := os.MkdirAll(roots[i], 0o700); err != nil {
			return nil, err
		}
	}
	r := &sandbox.Bwrap{Tools: tools, Roots: roots, Refuse: []string{state}, Scope: true,
		Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, "cuttle serve: "+f+"\n", a...) }}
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
	out, err := exec.CommandContext(ctx, naut, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("%s --version: %w", naut, err)
	}
	return runnerapi.ParseNautVersion(string(out))
}

// serviceOpts are the builder's settings from serve.
type serviceOpts struct {
	Naut        string         // the naut tool path, for the gate
	NautVersion string         // Cuttle's naut version, for takes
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
		Store: d.Store, WS: d.Repo, Twins: inst.Twins, Applier: inst, Runs: inst.Rec.Runs,
		State: state, Attachments: att,
		Gate:        g,
		NautVersion: o.NautVersion, Tokens: o.Tokens, Times: o.Times, Timeout: o.Timeout,
		Remote: o.Remote, RemoteTimes: o.RemoteTimes,
		ContextBuilder: &contextb.Builder{Live: func(ctx context.Context, unit string) (map[string]any, error) {
			return liveState(ctx, inst.Nauts.Port(unit))
		}},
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
	svc.Diagrams, svc.Logic, svc.Running = dm, dm, inst.Nauts.Running
	return svc, nil
}

// liveState reads GET /api/state of a unit's controller on a loopback port.
func liveState(ctx context.Context, port int) (map[string]any, error) {
	if port == 0 {
		return nil, errors.New("the unit is not running")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/state", port), nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("/api/state: %s", resp.Status)
	}
	var out map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}
