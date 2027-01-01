package main

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/olddata"
	"github.com/joyautomation/reef/internal/runner"
)

func TestCheckBudgetFlags(t *testing.T) {
	for _, tc := range []struct {
		daily, round float64
		ok           bool
	}{
		{50, 0, true}, {50, 0.5, true}, {50, 2, true},
		{0, 0, false}, {-1, 0, false}, {math.NaN(), 0, false}, {math.Inf(1), 0, false},
		// A ceiling under the floor would release every round unstarted.
		{50, 0.25, false}, {50, 0.4999, false}, {50, -1, false}, {50, math.NaN(), false}, {50, math.Inf(1), false},
	} {
		if err := checkBudgetFlags(tc.daily, tc.round); (err == nil) != tc.ok {
			t.Errorf("daily %v round %v: %v", tc.daily, tc.round, err)
		}
	}
}

// A second runner on a state dir in use is refused before it touches
// anything in it: the ledger, its temp files, the copied script.
func TestNewRunnerLocksFirst(t *testing.T) {
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := olddata.Take(state, olddata.Runner); err != nil {
		t.Fatal(err)
	}
	lock, err := runner.LockState(state)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	// The live runner's ledger write in progress, and its script.
	temp := filepath.Join(state, ".ledger-123")
	os.WriteFile(temp, []byte("{"), 0o600)
	os.MkdirAll(filepath.Join(state, "fake"), 0o700)
	agent := filepath.Join(state, "fake", "agent")
	os.WriteFile(agent, []byte("#!/bin/sh\necho live\n"), 0o700)

	dir := t.TempDir()
	naut := filepath.Join(dir, "naut")
	os.WriteFile(naut, []byte("#!/bin/sh\necho nautilus 0.0.0-test\n"), 0o755)
	script := filepath.Join(dir, "agent")
	os.WriteFile(script, []byte("#!/bin/sh\necho second\n"), 0o755)
	_, err = newRunner(context.Background(), runnerOpts{State: state, Naut: naut, Script: script, DailyBudgetUSD: 50})
	if !errors.Is(err, runner.ErrLocked) {
		t.Fatalf("got %v, want ErrLocked", err)
	}
	if _, err := os.Stat(temp); err != nil {
		t.Errorf("the live runner's ledger temp file is gone: %v", err)
	}
	if b, _ := os.ReadFile(agent); string(b) != "#!/bin/sh\necho live\n" {
		t.Errorf("the live runner's script was overwritten: %q", b)
	}
	if _, err := os.Stat(filepath.Join(state, "ledger.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a ledger was written: %v", err)
	}
}

// --model-for is checked at start, as --model is: a kind that isn't a round's, a name that isn't
// plain, and in API-key mode a model with no price stop the runner before
// it takes anything.
func TestNewRunnerChecksModelTable(t *testing.T) {
	dir := t.TempDir()
	naut := filepath.Join(dir, "naut")
	os.WriteFile(naut, []byte("#!/bin/sh\necho nautilus 0.0.0-test\n"), 0o755)
	script := filepath.Join(dir, "agent")
	os.WriteFile(script, []byte("#!/bin/sh\necho hi\n"), 0o755)
	claudeBin := filepath.Join(dir, "claude")
	os.WriteFile(claudeBin, []byte("#!/bin/sh\necho '2.1.346 (Claude Code)'\n"), 0o755)
	key := filepath.Join(dir, "key")
	os.WriteFile(key, []byte("sk-ant-test\n"), 0o600)
	state := func() string {
		s, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	fakeOpts := func(m map[string]string) runnerOpts {
		return runnerOpts{State: state(), Naut: naut, Script: script, DailyBudgetUSD: 50, Models: m}
	}
	keyOpts := func(m map[string]string) runnerOpts {
		return runnerOpts{State: state(), Naut: naut, Claude: claudeBin, ClaudeVersion: "2.1.346", Model: "claude-opus-5-5",
			KeyFile: key, DailyBudgetUSD: 50, Models: m}
	}
	for what, o := range map[string]runnerOpts{
		"fake, unknown kind": fakeOpts(map[string]string{"screens": "claude-opus-5-5"}),
		"fake, not plain":    fakeOpts(map[string]string{"first": "claude opus"}),
		"api-key, unpriced":  keyOpts(map[string]string{"gate": "claude-unpriced-9"}),
		"api-key, unknown":   keyOpts(map[string]string{"revert": "claude-opus-5-5"}),
		"api-key, not plain": keyOpts(map[string]string{"first": "a b"}),
	} {
		if r, err := newRunner(context.Background(), o); err == nil || !strings.Contains(err.Error(), "--model-for") {
			if r != nil && r.Lock != nil {
				r.Lock.Close()
			}
			t.Errorf("%s: %v", what, err)
		}
	}
	// A priced table passes its check: whatever fails after it on this
	// host (the sandbox), it isn't the table.
	r, err := newRunner(context.Background(), keyOpts(map[string]string{"gate": "claude-opus-5"}))
	if err != nil && strings.Contains(err.Error(), "--model-for") {
		t.Errorf("a priced table refused: %v", err)
	}
	if r != nil && r.Lock != nil {
		r.Lock.Close()
	}
	// The runner keeps the table it was given.
	r, err = newRunner(context.Background(), fakeOpts(map[string]string{"first": "claude-sonnet-x"}))
	if err != nil {
		t.Fatalf("fake runner with a table: %v", err)
	}
	r.Lock.Close()
	if r.Models["first"] != "claude-sonnet-x" {
		t.Errorf("the runner's table: %v", r.Models)
	}
}
