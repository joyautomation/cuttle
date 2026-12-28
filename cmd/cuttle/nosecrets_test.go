package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter"
	"github.com/joyautomation/cuttle/internal/adapter/claude"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/gate"
	"github.com/joyautomation/cuttle/internal/goahead"
	"github.com/joyautomation/cuttle/internal/runner"
	"github.com/joyautomation/cuttle/internal/runnertoken"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/serve"
	"github.com/joyautomation/cuttle/internal/twin"
)

// Nothing secret is readable where naut runs. naut can print any
// file its process can read (known Nautilus limitations) and Nautilus hasn't fixed
// that, so Cuttle's answer is a sandbox that can't read a secret.
//
// What is real here: the Specs. Each caller of the sandbox builds its own
// (the claude adapter's Run, the gate's exec, the twin's startUnit): they
// choose the binds, the env, the forwards and the token pipe. The test calls
// those functions, with the Runners the production code makes (newSandbox
// for serve's gate and twins, newRunner for the agent), and only swaps the
// command: a spy Runner hands the caller's own Spec, binds and all, to the
// real bwrap Runner with a probe script as argv. The probe tries to read
// every canary and the whole environment from inside.
//
// The canaries are files with a fake token-shaped value (never a real
// token), at the places production puts secrets: serve's state dir
// (the token files, attachments, the store, the bare repo's clone), the
// runner's state dir (lock, ledger.json, another round's tree, the round's
// own job.json), the runner token, setup-token and API-key files, and the
// owner's home (~/.ssh, ~/.claude, the Bitwarden session). Each is read on
// the host first, so unreadable inside is not "missing". Every read in the
// sandbox must fail with exactly ENOENT or EACCES; a bound file the caller
// means the sandbox to see is the positive control. A secret that turns out
// readable is a finding, not a test bug.

// spy runs each Spec a production caller builds, with the probe as argv.
type spy struct {
	real     sandbox.Runner
	canaries []canary // probed at their host path, and where a bind of a parent shows them
	control  string
	mu       sync.Mutex
	runs     []probeRun
}

type probeRun struct {
	profile sandbox.Profile
	env     map[string]string
	binds   []sandbox.Bind
	probed  []canary // path is where the sandbox sees it
	out     string
	code    int
}

func (s *spy) Start(ctx context.Context, spec sandbox.Spec) (sandbox.Handle, error) {
	var buf bytes.Buffer
	run := probeRun{profile: spec.Profile, env: spec.Env, binds: append(append([]sandbox.Bind{}, spec.ReadOnly...), spec.ReadWrite...)}
	// A secret under a bound directory shows at the bind's destination: probe
	// every canary there too, so a caller that binds a parent of a secret fails.
	probed := []canary{}
	for _, c := range s.canaries {
		if strings.HasPrefix(c.path, "env ") {
			continue
		}
		probed = append(probed, c)
		for _, b := range run.binds {
			if rel, err := filepath.Rel(b.Src, c.path); err == nil && !strings.HasPrefix(rel, "..") {
				probed = append(probed, canary{filepath.Join(b.Dst, rel), c.value})
			}
		}
	}
	run.probed = probed
	paths := []string{s.control}
	for _, c := range probed {
		paths = append(paths, c.path)
	}
	spec.Argv = []string{"/bin/sh", "-c", probeScript(paths)}
	spec.Stdin, spec.Stdout, spec.Stderr = nil, &buf, &buf
	h, err := s.real.Start(ctx, spec)
	if err != nil {
		return nil, err
	}
	return &spyHandle{h: h, s: s, run: run, buf: &buf}, nil
}

type spyHandle struct {
	h   sandbox.Handle
	s   *spy
	run probeRun
	buf *bytes.Buffer
}

func (h *spyHandle) Wait() (int, error) {
	code, err := h.h.Wait()
	h.run.code, h.run.out = code, h.buf.String()
	h.s.mu.Lock()
	h.s.runs = append(h.s.runs, h.run)
	h.s.mu.Unlock()
	return code, err
}
func (h *spyHandle) Stop(g time.Duration) error { return h.h.Stop(g) }

func (s *spy) wait(t *testing.T, n int) []probeRun {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		if len(s.runs) >= n {
			r := append([]probeRun{}, s.runs...)
			s.mu.Unlock()
			return r
		}
		s.mu.Unlock()
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the production code started %d sandboxes, want at least %d", len(s.runs), n)
	return nil
}

type canary struct{ path, value string }

// probeScript reads each path and every environ in the sandbox. One line each:
// RC|<exit>|<path>|<output or error message>.
func probeScript(paths []string) string {
	var b strings.Builder
	b.WriteString("probe() { o=$(cat -- \"$1\" 2>&1); rc=$?; printf 'RC|%s|%s|%s\\n' \"$rc\" \"$1\" \"$(printf %s \"$o\" | tr '\\n\\000' '  ')\"; }\n")
	for _, p := range paths {
		fmt.Fprintf(&b, "probe '%s'\n", strings.ReplaceAll(p, "'", `'\''`))
	}
	b.WriteString("for e in /proc/[0-9]*/environ /proc/self/environ; do probe \"$e\"; done\n")
	return b.String()
}

var denied = regexp.MustCompile(`No such file or directory|Permission denied|Not a directory`)

// checkRun fails the test for any canary value anywhere in the output, any
// canary path read other than by ENOENT or EACCES, and a positive control
// that is not readable. environ files may be read (the sandbox's own
// processes) but must be clean.
func checkRun(t *testing.T, name string, r probeRun, cs []canary, control string) {
	t.Helper()
	for _, c := range cs {
		if strings.Contains(r.out, c.value) {
			t.Errorf("%s: LEAK: the value of %s is in the sandbox's output:\n%s", name, c.path, r.out)
		}
	}
	if strings.Contains(r.out, "CANARY") {
		t.Errorf("%s: LEAK: a canary is in the sandbox's output:\n%s", name, r.out)
	}
	lines := map[string][2]string{} // path -> rc, message
	for _, l := range strings.Split(r.out, "\n") {
		f := strings.SplitN(l, "|", 4)
		if len(f) == 4 && f[0] == "RC" {
			lines[f[2]] = [2]string{f[1], f[3]}
		}
	}
	if len(lines) == 0 {
		t.Fatalf("%s: the probe printed nothing (it did not run): %q", name, r.out)
	}
	for _, c := range r.probed {
		l, ok := lines[c.path]
		switch {
		case !ok:
			t.Errorf("%s: the probe did not try %s", name, c.path)
		case l[0] == "0":
			t.Errorf("%s: READABLE: %s", name, c.path)
		case !denied.MatchString(l[1]):
			t.Errorf("%s: %s failed with an unexpected error: %q", name, c.path, l[1])
		}
	}
	for p, l := range lines {
		if strings.HasPrefix(p, "/proc/") && l[0] != "0" && !denied.MatchString(l[1]) && !strings.Contains(l[1], "Is a directory") {
			t.Errorf("%s: reading %s failed with an unexpected error: %q", name, p, l[1])
		}
	}
	if l, ok := lines[control]; !ok || l[0] != "0" || !strings.Contains(l[1], "meant to be seen") {
		t.Errorf("%s: positive control %s is not readable inside: %v %v (binds %v)", name, control, l, ok, r.binds)
	}
}

func plant(t *testing.T, cs *[]canary, path, tag string) {
	t.Helper()
	v := "sk-ant-oat01-CANARY-" + tag + "-" + strings.Repeat("Z", 24)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(v+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || !strings.Contains(string(got), v) {
		t.Fatalf("canary %s is not readable on the host: %v", path, err)
	}
	*cs = append(*cs, canary{path, v})
}

func TestNoSecretReadableWhereNautRuns(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("bubblewrap can't run in CI")
		}
		t.Skip("no bwrap")
	}
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	bin := filepath.Join(tmp, "bin")
	os.MkdirAll(bin, 0o755)
	script := func(name, body string) string {
		p := filepath.Join(bin, name)
		os.WriteFile(p, []byte(body), 0o755)
		return p
	}
	naut := script("naut", fakeNaut)
	cli := script("claude", "#!/bin/sh\necho '"+claude.SubscriptionVersions[0]+" (Claude Code)'\n")
	cliKey := script("claude-key", "#!/bin/sh\necho '9.9.9 (Claude Code)'\n")

	// The owner's home and environment.
	var cs []canary
	home := filepath.Join(tmp, "home")
	for p, tag := range map[string]string{".ssh/id_ed25519": "ssh", ".config/bw-session": "bw", ".claude/.credentials.json": "claude", ".claude.json": "claudejson"} {
		plant(t, &cs, filepath.Join(home, p), tag)
	}
	t.Setenv("HOME", home)
	for _, k := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "CUTTLE_TOKEN", "BW_SESSION"} {
		v := "sk-ant-oat01-CANARY-env-" + k + "-" + strings.Repeat("Z", 24)
		t.Setenv(k, v)
		cs = append(cs, canary{"env " + k, v})
	}
	// Token files the owner points the flags at: outside every state dir.
	keep := filepath.Join(tmp, "keep")
	var setup [70]byte
	rand.Read(setup[:])
	setupTok := runner.SetupTokenPrefix + base64.RawURLEncoding.EncodeToString(setup[:])
	if err := os.MkdirAll(keep, 0o700); err != nil {
		t.Fatal(err)
	}
	tokFile := filepath.Join(keep, "claude-token")
	os.WriteFile(tokFile, []byte(setupTok+"\n"), 0o600)
	cs = append(cs, canary{tokFile, setupTok})
	signing, err := goahead.NewKey("a", "")
	if err != nil {
		t.Fatal(err)
	}
	signFile := filepath.Join(keep, "signing.key")
	if err := signing.Write(signFile); err != nil {
		t.Fatal(err)
	}
	signData, err := os.ReadFile(signFile)
	if err != nil {
		t.Fatal(err)
	}
	_, signSecret, _ := strings.Cut(string(signData), `"private": "`)
	cs = append(cs, canary{signFile, signSecret[:43]})
	keyFile := filepath.Join(keep, "anthropic-key")
	plant(t, &cs, keyFile, "apikey")
	rtFile := filepath.Join(keep, "runner-token")
	plant(t, &cs, rtFile, "runnertoken")
	// CI/CD mode's remote token (--remote-token-file):
	// a distinct canary for this path.
	plant(t, &cs, filepath.Join(keep, "remote-token"), "remotetoken")

	// serve's state dir, at its real names.
	S := filepath.Join(tmp, "serve-state")
	os.MkdirAll(S, 0o700)
	for _, p := range []string{runnertoken.FileName, runnertoken.ServiceFileName, runnertoken.PATFileName, "attachments/r-1/pid.svg", "spool/x", "retain/lift.json", "git/HEAD", "requests/r-20261214-0001.json", "dev-runner/ledger.json", "gate/other/secret", "twin/other/secret", "export/other-req/units/lift/secret", "agent/other/secret", "remote/askpass.sh", "remote/home/.gitconfig"} {
		plant(t, &cs, filepath.Join(S, p), "serve-"+strings.NewReplacer("/", "-", ".", "-").Replace(p))
	}
	// the runner's state dir: lock, ledger, another round's tree, this round's job.json.
	ctx := context.Background()
	savedCore := coreCheck
	coreCheck = func(context.Context, *sandbox.Bwrap) error { return nil }
	defer func() { coreCheck = savedCore }()

	// 1. serve's gate and twins: newSandbox, the gate's exec, the twin's startUnit.
	set, err := newSandbox(ctx, S, naut)
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("the sandbox can't run in CI: %v", err)
		}
		t.Skipf("the sandbox can't run here: %v", err)
	}
	t.Run("gate", func(t *testing.T) {
		exp := filepath.Join(S, "export", "req1")
		udir := filepath.Join(exp, "units", "lift")
		os.MkdirAll(udir, 0o755)
		os.WriteFile(filepath.Join(udir, "nautilus.yaml"), []byte("version: 1\n"), 0o644)
		os.WriteFile(filepath.Join(udir, "visible.txt"), []byte("meant to be seen"), 0o644)
		os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n"), 0o644)
		sp := &spy{real: set.Runner, canaries: cs, control: "/work/visible.txt"}
		g := &gate.Gate{Naut: set.Naut, Runner: sp, Scratch: filepath.Join(S, "gate"), Timeout: 30 * time.Second}
		g.Run(ctx, builder.GateSpec{RequestID: "req1", Dir: exp, Units: []string{"lift"}, Changed: []string{"units/lift/nautilus.yaml"}})
		runs := sp.wait(t, 1)
		for i, r := range runs {
			if r.profile != sandbox.Gate {
				t.Errorf("run %d profile %s", i, r.profile)
			}
			checkRun(t, fmt.Sprintf("gate run %d", i), r, cs, "/work/visible.txt")
		}
	})
	t.Run("twin", func(t *testing.T) {
		exp := filepath.Join(S, "export", "req2")
		os.MkdirAll(filepath.Join(exp, "units", "lift"), 0o755)
		os.WriteFile(filepath.Join(exp, "units", "lift", "nautilus.yaml"), []byte("meant to be seen"), 0o644)
		os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\n"), 0o644)
		pool, _ := serve.NewPool(19500, 19600)
		sp := &spy{real: set.Runner, canaries: cs, control: "/scratch/project/units/lift/nautilus.yaml"}
		m := &twin.Manager{Runner: sp, Naut: set.Naut, StateDir: S, Pool: pool, FrontOrigin: "http://127.0.0.1:8080"}
		defer m.StopAll()
		// The probe runs in naut's place and ends, so the twin is refused.
		var no *contract.TwinRefused
		if _, err := m.Start(ctx, contract.TwinSpec{RequestID: "req2", ExportDir: exp, Units: []string{"lift"}}); !errors.As(err, &no) {
			t.Fatalf("twin start: %v", err)
		}
		for i, r := range sp.wait(t, 1) {
			if r.profile != sandbox.Twin {
				t.Errorf("run %d profile %s", i, r.profile)
			}
			checkRun(t, fmt.Sprintf("twin run %d", i), r, cs, "/scratch/project/units/lift/nautilus.yaml")
		}
	})

	// 2. the runner's agent, in both modes: newRunner, the claude adapter's Run.
	for _, mode := range []string{"subscription", "api-key"} {
		t.Run("agent-"+mode, func(t *testing.T) {
			R := filepath.Join(tmp, "runner-state-"+mode)
			os.MkdirAll(R, 0o700)
			var rcs = append([]canary{}, cs...)
			for _, p := range []string{"rounds/other/in/tree/secret", "rounds/other/in/job.json", "rounds/this/in/job.json"} {
				plant(t, &rcs, filepath.Join(R, p), "runner-"+strings.NewReplacer("/", "-", ".", "-").Replace(p))
			}
			o := runnerOpts{State: R, Naut: naut, Model: "claude-opus-5-5", DailyBudgetUSD: 50, Log: log.New(io.Discard, "", 0)}
			if mode == "subscription" {
				o.Claude, o.ClaudeTokenFile = cli, tokFile
			} else {
				o.Claude, o.ClaudeVersion, o.KeyFile = cliKey, "9.9.9", keyFile
				// a real key file's shape
				os.WriteFile(keyFile, []byte("sk-ant-api03-"+strings.Repeat("A", 80)+"\n"), 0o600)
			}
			r, err := newRunner(ctx, o)
			if err != nil {
				if os.Getenv("CI") != "" {
					t.Fatalf("the runner can't start in CI: %v", err)
				}
				t.Skipf("runner can't start here: %v", err)
			}
			defer r.Lock.Close()
			// The runner's own files, at their real names, now that it made them
			// (the lock is held by flock, so its content is free; the ledger is
			// open in memory and rewritten on the next spend, not read again).
			for _, p := range []string{"lock", "ledger.json"} {
				plant(t, &rcs, filepath.Join(R, p), "runner-"+p)
			}
			cl, ok := r.Adapter.(*claude.Claude)
			if !ok {
				t.Fatalf("adapter %T", r.Adapter)
			}
			in := filepath.Join(runner.RoundsDir(R), "this", "in")
			os.MkdirAll(filepath.Join(in, "tree"), 0o755)
			os.MkdirAll(filepath.Join(in, "cuttle"), 0o755)
			os.WriteFile(filepath.Join(in, "tree", "visible.txt"), []byte("meant to be seen"), 0o644)
			os.WriteFile(filepath.Join(in, "cuttle", "context.md"), []byte("ctx"), 0o644)
			if mode == "api-key" { // the key itself is a secret value too
				rcs = append(rcs, canary{keyFile, "sk-ant-api03-" + strings.Repeat("A", 80)})
			}
			sp := &spy{real: cl.Runner, canaries: rcs, control: claude.TreeDir + "/visible.txt"}
			cl.Runner = sp
			events := make(chan adapter.Event, 64)
			go func() {
				for range events {
				}
			}()
			cl.Run(ctx, adapter.Job{Dir: filepath.Join(in, "tree"), Context: filepath.Join(in, "cuttle"), Brief: "x", Model: o.Model, BudgetUSD: 1, Timeout: 30 * time.Second}, events)
			close(events)
			runs := sp.wait(t, 1)
			for i, run := range runs {
				if run.profile != sandbox.Agent {
					t.Errorf("run %d profile %s", i, run.profile)
				}
				checkRun(t, fmt.Sprintf("agent %s run %d", mode, i), run, rcs, claude.TreeDir+"/visible.txt")
			}
		})
	}
}
