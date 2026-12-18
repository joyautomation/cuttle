package main

import (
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
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/adapter/claude"
	"github.com/joyautomation/cuttle/internal/runner"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"golang.org/x/sys/unix"
)

// Subscription mode's start: one mode at a time, the token file
// nowhere the sandbox reads, the CLI on an allowed version, no ledger, the
// core self-check passed. A dummy token only.
func TestRunnerSubscriptionStart(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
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
	oldCLI := script("claude-old", "#!/bin/sh\necho '2.1.1 (Claude Code)'\n")
	b := make([]byte, 70)
	rand.Read(b)
	tok := runner.SetupTokenPrefix + base64.RawURLEncoding.EncodeToString(b)
	keep := filepath.Join(tmp, "keep")
	os.MkdirAll(keep, 0o700)
	tokFile := filepath.Join(keep, "claude-token")
	os.WriteFile(tokFile, []byte(tok+"\n"), 0o600)
	state := filepath.Join(tmp, "state")
	inState := filepath.Join(state, "claude-token")
	os.MkdirAll(state, 0o700)
	os.WriteFile(inState, []byte(tok), 0o600)
	notTok := filepath.Join(keep, "not")
	os.WriteFile(notTok, []byte("hello"), 0o600)

	opts := func(cliPath, tf string) runnerOpts {
		return runnerOpts{State: state, Naut: naut, Claude: cliPath, Model: "claude-opus-5-5",
			ClaudeTokenFile: tf, DailyBudgetUSD: 50, Log: log.New(io.Discard, "", 0)}
	}
	ctx := context.Background()
	for name, c := range map[string]struct {
		o    runnerOpts
		want string
	}{
		"under the state dir": {opts(cli, inState), "which the sandbox can read"},
		"not a token":         {opts(cli, notTok), "setup-token"},
		"an old CLI":          {opts(oldCLI, tokFile), "subscription mode runs only on [2.1.346]: its handling of the token's pipe is checked per version. Install that version with `curl -fsSL https://claude.ai/install.sh | bash -s 2.1.346`"},
	} {
		r, err := newRunner(ctx, c.o)
		if err == nil {
			r.Lock.Close()
			t.Errorf("%s: accepted", name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), tok[len(runner.SetupTokenPrefix):]) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Without a passing core self-check it doesn't start.
	saved := coreCheck
	coreCheck = func(context.Context, *sandbox.Bwrap) error { return errors.New("the check says no") }
	r, err := newRunner(ctx, opts(cli, tokFile))
	coreCheck = saved
	if err == nil || !strings.Contains(err.Error(), "the check says no") {
		if r != nil {
			r.Lock.Close()
		}
		t.Fatalf("a failed core check: %v", err)
	}
	r, err = newRunner(ctx, opts(cli, tokFile))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Lock.Close()
	if r.Ledger != nil || r.Info.Auth != runnerapi.AuthSubscription || r.Info.Agent != "claude" || len(r.Secrets) != 0 {
		t.Errorf("runner %+v", r.Info)
	}
	if _, err := os.Stat(filepath.Join(state, "ledger.json")); err == nil {
		t.Error("a ledger was made")
	}
	cl, ok := r.Adapter.(*claude.Claude)
	if !ok || cl.Token == nil || cl.Proxy != nil {
		t.Fatalf("adapter %T", r.Adapter)
	}
	p, err := cl.Token()
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(p)
	p.Close()
	if string(got) != tok {
		t.Error("the adapter's pipe doesn't hold the token")
	}
}

func TestCheckModes(t *testing.T) {
	for _, c := range [][3]string{{"", "", ""}, {"k", "t", ""}, {"k", "", "s"}, {"", "t", "s"}, {"k", "t", "s"}} {
		if checkModes(c[0], c[1], c[2]) == nil {
			t.Errorf("%q accepted", c)
		}
	}
	for _, c := range [][3]string{{"k", "", ""}, {"", "t", ""}, {"", "", "s"}} {
		if err := checkModes(c[0], c[1], c[2]); err != nil {
			t.Errorf("%q: %v", c, err)
		}
	}
}

// cuttle runner --claude-token-file makes itself non-dumpable before it
// reads any file: run in a child with a runner token file that doesn't
// exist, so it stops at the first read; it must already be non-dumpable.
// API-key mode stays dumpable (the control).
func TestRunRunnerGuardsFirst(t *testing.T) {
	if os.Getenv("CUTTLE_RUNNER_CHILD") != "" {
		args := []string{"--server", "http://127.0.0.1:1", "--token-file", "/nonexistent/rt"}
		if os.Getenv("CUTTLE_RUNNER_CHILD") == "sub" {
			args = append(args, "--claude-token-file", "/nonexistent/claude-token")
		} else {
			args = append(args, "--anthropic-key-file", "/nonexistent/key")
		}
		code := runRunner(args)
		d, _ := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0)
		fmt.Printf("== exit %d dumpable %d\n", code, d)
		return
	}
	self, _ := os.Executable()
	for mode, want := range map[string]string{"sub": "dumpable 0", "key": "dumpable 1"} {
		cmd := exec.Command(self, "-test.run=^TestRunRunnerGuardsFirst$")
		cmd.Env = append(os.Environ(), "CUTTLE_RUNNER_CHILD="+mode)
		out, _ := cmd.CombinedOutput()
		if !strings.Contains(string(out), "== exit 2 "+want+"\n") {
			t.Errorf("%s: want %q:\n%s", mode, want, out)
		}
	}
}
