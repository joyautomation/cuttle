package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/gate"
	"github.com/joyautomation/cuttle/internal/gitws"
	"github.com/joyautomation/cuttle/internal/instance"
	"github.com/joyautomation/cuttle/internal/runnertoken"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/serve"
	"github.com/joyautomation/cuttle/internal/twin"
)

func TestNewSandboxRoots(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("no bwrap")
	}
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	naut := filepath.Join(state, "..", "naut-test-"+filepath.Base(state))
	naut, _ = filepath.Abs(naut)
	if err := os.WriteFile(naut, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(naut)
	sb, err := newSandbox(context.Background(), state, naut)
	if err != nil {
		// Only a host that can't run bwrap skips; a config error (a wrong
		// root, a refused path) must fail the test.
		if strings.Contains(err.Error(), "root") || strings.Contains(err.Error(), "browser") || strings.Contains(err.Error(), "refused") || strings.Contains(err.Error(), "tool") {
			t.Fatal(err)
		}
		t.Skipf("this host can't run the sandbox: %v", err)
	}
	if b := sb.Runner.(*sandbox.Bwrap).Browser; b != "" {
		t.Errorf("the sandbox of the checks and the twins has a browser: %s", b)
	}
	if want, _ := filepath.EvalSymlinks(naut); sb.Naut != want {
		t.Fatalf("Naut = %q, want %q", sb.Naut, want)
	}
	mk := func(p ...string) string {
		d := filepath.Join(append([]string{state}, p...)...)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		return d
	}
	start := func(ro, rw string) error {
		spec := sandbox.Spec{Profile: sandbox.Gate, Argv: []string{"/bin/true"}}
		if ro != "" {
			spec.ReadOnly = []sandbox.Bind{{Src: ro, Dst: "/ro"}}
		}
		if rw != "" {
			spec.ReadWrite = []sandbox.Bind{{Src: rw, Dst: "/rw"}}
		}
		h, err := sb.Runner.Start(context.Background(), spec)
		if err != nil {
			return err
		}
		_, err = h.Wait()
		return err
	}
	for _, c := range [][2]string{
		{"", mk("agent", "r1", "1", "tree")},
		{mk("agent", "r1", "1", "cuttle"), ""},
		{mk("export", "r1", "1"), mk("gate", "u")},
		{"", mk("twin", "r1", "u")},
		// diagrams: a commit's unit, read only, and the run's scratch
		{mk("diagram", "diagram-1", "export", "units", "u"), mk("diagram", "diagram-1", "scratch")},
	} {
		if err := start(c[0], c[1]); err != nil {
			t.Errorf("bind %q %q: %v", c[0], c[1], err)
		}
	}
	for _, p := range []string{state, mk("attachments"), mk("requests"), mk("git"), mk("agent"),
		mk("attachments", "x"), mk("requests", "x"), mk("git", "x")} {
		err := start("", p)
		if err == nil || !strings.Contains(err.Error(), "sandbox") {
			t.Errorf("bind %s: err = %v, want a refusal", p, err)
		}
	}
}

func TestNewService(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	repo := filepath.Join(t.TempDir(), "sys.git")
	if err := gitws.Init(ctx, repo); err != nil {
		t.Skipf("gitws.Init: %v", err)
	}
	var said []string
	d, err := newDeps(ctx, repo, state, &sandbox.Bwrap{}, func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) })
	if err != nil {
		t.Skipf("newDeps: %v", err)
	}
	defer d.Store.Close()
	if len(said) != 1 || !strings.Contains(said[0], "syncing the disk of "+repo) {
		t.Errorf("opening the repo said %q", said)
	}
	inst := &instance.Instance{Nauts: &serve.NautHost{}, Twins: &twin.Manager{}, Naut: fixedNaut{}}
	tok := runnertoken.OpenRegistry(state)
	times := builder.Times{TTL: 3 * time.Second}
	// No agent runs in Cuttle: the gate and the context builder are
	// wired, and the rounds go to runners.
	browser := &gate.Browser{}
	svc, err := newService(d, inst, "i", state, serviceOpts{Browser: browser, Naut: "/n", NautVersion: "0.23.1", Tokens: tok, Times: times, Timeout: 7 * time.Minute})
	if err != nil || svc.Builder.Gate == nil || svc.Builder.ContextBuilder == nil || svc.Builder.NautVersion != "0.23.1" ||
		svc.Builder.Tokens != tok || svc.Builder.Times != times || svc.Builder.Timeout != 7*time.Minute {
		t.Fatalf("%+v %v", svc, err)
	}
	if svc.NautMoved == nil || svc.NautMoved() != api.NautChanged {
		t.Error("the offer isn't told when naut has moved")
	}
	if svc.NautNow == nil {
		t.Error("an approval doesn't look at naut again")
	} else if moved, ok := svc.NautNow(ctx); moved != api.NautRepointed || !ok {
		t.Errorf("an approval's look says %q %v", moved, ok)
	}
	if g := svc.Builder.Gate.(*gate.Gate); g.Browser != browser || g.Runner != d.Runner {
		t.Errorf("the gate's browser is %p and its runner %p, want %p and %p", g.Browser, g.Runner, browser, d.Runner)
	}
}

// fixedNaut answers apart to the offer and to an approval, so that a swap shows.
type fixedNaut struct{}

func (fixedNaut) Moved() string                      { return api.NautChanged }
func (fixedNaut) Now(context.Context) (string, bool) { return api.NautRepointed, true }

// The agent's flags moved to cuttle runner: serve refuses them loudly.
func TestMovedFlags(t *testing.T) {
	if os.Getenv("CUTTLE_MOVED_FLAG") != "" {
		os.Exit(runServe([]string{"--" + os.Getenv("CUTTLE_MOVED_FLAG"), "x"}))
	}
	for _, f := range movedFlags {
		cmd := exec.Command(os.Args[0], "-test.run=^TestMovedFlags$")
		cmd.Env = append(os.Environ(), "CUTTLE_MOVED_FLAG="+f)
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 2 || !strings.Contains(string(out), "moved to cuttle runner") {
			t.Errorf("--%s: %v %s", f, err, out)
		}
	}
}

func TestLeaseTimes(t *testing.T) {
	got, err := leaseTimes("heartbeat=1s, ttl=3s,sweep=200ms,supersede=2s,slack=5s,answer=1s")
	want := builder.Times{Heartbeat: time.Second, TTL: 3 * time.Second, Sweep: 200 * time.Millisecond, Supersede: 2 * time.Second,
		Slack: 5 * time.Second, Answer: time.Second}
	if err != nil || got != want {
		t.Errorf("%+v %v", got, err)
	}
	if got, err := leaseTimes(""); err != nil || got != (builder.Times{}) {
		t.Errorf("empty: %+v %v", got, err)
	}
	for _, bad := range []string{"ttl", "ttl=0s", "ttl=-1s", "ttl=2h", "tll=3s", "ttl=3"} {
		if _, err := leaseTimes(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A word that no flag takes ends the parsing, and would drop every flag after it.
func TestServeRefusesAStrayWord(t *testing.T) {
	if os.Getenv("CUTTLE_STRAY_WORD") != "" {
		os.Exit(runServe([]string{"--remote", "file:///x", "--remote-no-ci", "false", "--remote-ci-check", "g"}))
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestServeRefusesAStrayWord$")
	cmd.Env = append(os.Environ(), "CUTTLE_STRAY_WORD=1")
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 2 || !strings.Contains(string(out), `unexpected argument "false"`) {
		t.Errorf("%v %s", err, out)
	}
}

// Both kinds of serve remove the uploads that a killed one left, but not those of one that runs.
func TestServeClearsTheSpool(t *testing.T) {
	if a := os.Getenv("CUTTLE_CLEAR_SPOOL"); a != "" {
		os.Exit(runServe(strings.Split(a, " ")))
	}
	for kind, args := range map[string]string{"builder": "--repo /no/repo", "follower": "--follow file:///no/repo"} {
		state := t.TempDir()
		left := filepath.Join(state, "spool", "cuttle-upload-1")
		if err := os.Mkdir(filepath.Dir(left), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(left, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// Neither comes as far as an address to listen on.
		serve := func() string {
			cmd := exec.Command(os.Args[0], "-test.run=^TestServeClearsTheSpool$")
			cmd.Env = append(os.Environ(), "CUTTLE_TOKEN="+strings.Repeat("t0k3n-", 8), "CUTTLE_INSTANCE=plc-1", "CUTTLE_CLEAR_SPOOL=--state "+state+" --naut /no/naut "+args)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Errorf("%s: it served: %s", kind, out)
			}
			return string(out)
		}
		_, lock, err := openState(state)
		if err != nil {
			t.Fatal(err)
		}
		out := serve()
		if _, err := os.Stat(left); err != nil {
			t.Errorf("%s beside a running one: %v %s", kind, err, out)
		}
		lock.Close()
		out = serve()
		if _, err := os.Stat(left); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v %s", kind, err, out)
		}
	}
}

func TestRolloutTimes(t *testing.T) {
	for _, w := range []time.Duration{time.Minute, builder.DefaultWindow, 24 * time.Hour} {
		if got, err := rolloutTimes(w, ""); err != nil || got != (builder.RolloutTimes{Window: w}) {
			t.Errorf("%s: %+v, %v", w, got, err)
		}
	}
	for _, w := range []time.Duration{0, -time.Minute, time.Minute - 1, 24*time.Hour + 1} {
		if _, err := rolloutTimes(w, ""); err == nil {
			t.Errorf("%s is taken", w)
		}
	}
	want := builder.RolloutTimes{Window: 2 * time.Second, Least: time.Second, Grace: 20 * time.Second, Look: 500 * time.Millisecond}
	if got, err := rolloutTimes(time.Minute, "window=2s,least=1s,grace=20s,look=500ms"); err != nil || got != want {
		t.Errorf("%+v, %v", got, err)
	}
	for _, bad := range []string{"window", "window=0s", "window=2h", "other=1s", "window=1s,"} {
		if _, err := rolloutTimes(time.Minute, bad); err == nil {
			t.Errorf("%q is taken", bad)
		}
	}
}
