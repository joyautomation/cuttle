package fake

import (
	"context"
	"errors"
	"github.com/joyautomation/cuttle/internal/budget"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "agent.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// ledger, if set by a test, is the fake's daily ledger.
var ledger *budget.Ledger

func run(t *testing.T, body string, job adapter.Job) (adapter.Result, []adapter.Event, error) {
	t.Helper()
	if ledger == nil {
		l, err := budget.Open(filepath.Join(t.TempDir(), "l.json"), 1000, nil)
		if err != nil {
			t.Fatal(err)
		}
		ledger = l
		defer func() { ledger = nil }()
	}
	t.Setenv(sandbox.UnsafeEnv, "1")
	if job.Dir == "" {
		job.Dir = t.TempDir()
	}
	if job.BudgetUSD == 0 {
		job.BudgetUSD = 2 // the adapter has no default: the builder always sets one
	}
	f := &Fake{Ledger: ledger, Runner: &sandbox.Unsafe{Allow: []sandbox.Profile{sandbox.Agent}}, Script: script(t, body), Grace: 100 * time.Millisecond}
	ch := make(chan adapter.Event, 100)
	res, err := f.Run(context.Background(), job, ch)
	close(ch)
	var evs []adapter.Event
	for e := range ch {
		evs = append(evs, e)
	}
	return res, evs, err
}

func TestEditsTheTreeAndReports(t *testing.T) {
	tree, ctxDir := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(ctxDir, "context.md"), []byte("where: overview"), 0o600)
	res, evs, err := run(t, `
read brief
echo "@turn"
echo "@tool Edit units/a/x.st"
cat "$CUTTLE_CONTEXT/context.md"; echo
mkdir -p units/a && echo "brief=$brief" > units/a/x.st
echo "@cost 0.12"
echo "## Summary"
echo "Did it."
`, adapter.Job{Dir: tree, Context: ctxDir, Brief: "round 2\nmore"})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(tree, "units/a/x.st")); string(b) != "brief=round 2\n" {
		t.Errorf("tree: %q", b)
	}
	if res.CostUSD != 0.12 || res.Turns != 1 || res.ExitCode != 0 || res.TimedOut || res.OverBudget {
		t.Errorf("result %+v", res)
	}
	if res.Final != "where: overview\n## Summary\nDid it." {
		t.Errorf("final %q", res.Final)
	}
	kinds := ""
	for _, e := range evs {
		kinds += e.Kind + " "
	}
	if kinds != "tool text cost text text " {
		t.Errorf("events %q", kinds)
	}
}

func TestTimeout(t *testing.T) {
	start := time.Now()
	res, _, err := run(t, "trap '' TERM\nsleep 30 & wait\n", adapter.Job{Timeout: 200 * time.Millisecond})
	if err != nil || !res.TimedOut {
		t.Fatalf("%v %+v", err, res)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("too slow: the grace isn't injected")
	}
}

func TestOverBudget(t *testing.T) {
	res, _, err := run(t, "echo '@cost 0.5'\necho '@cost 2.5'\nsleep 30\n", adapter.Job{BudgetUSD: 2})
	if err != nil || !res.OverBudget || res.CostUSD != 2.5 {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestScriptFailure(t *testing.T) {
	_, _, err := run(t, "echo oops\nexit 3\n", adapter.Job{})
	if err == nil || !strings.Contains(err.Error(), "exit code 3") {
		t.Fatalf("got %v", err)
	}
}

// A script that exits right after its last @cost still reports over budget.
func TestOverBudgetAtExit(t *testing.T) {
	res, _, err := run(t, "echo '@cost 2.5'\n", adapter.Job{BudgetUSD: 2})
	if err != nil || !res.OverBudget {
		t.Fatalf("%v %+v", err, res)
	}
}

// A job without a budget is refused: there is no default.
func TestNoBudgetRefused(t *testing.T) {
	t.Setenv(sandbox.UnsafeEnv, "1")
	f := &Fake{Runner: &sandbox.Unsafe{Allow: []sandbox.Profile{sandbox.Agent}}, Script: script(t, "true\n")}
	for _, b := range []float64{0, -1} {
		if _, err := f.Run(context.Background(), adapter.Job{Dir: t.TempDir(), BudgetUSD: b}, make(chan adapter.Event, 4)); err == nil {
			t.Errorf("budget %v accepted", b)
		}
	}
}

// The fake takes its cost from the day like the proxy does, and the round
// stops as over budget when the day is used up, though its own budget isn't.
func TestFakeHonoursTheLedger(t *testing.T) {
	l, err := budget.Open(filepath.Join(t.TempDir(), "l.json"), 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	ledger = l
	defer func() { ledger = nil }()
	res, _, err := run(t, "echo '@cost 1'\necho '@cost 2.1'\nsleep 30\n", adapter.Job{BudgetUSD: 100})
	if err != nil || !res.OverBudget {
		t.Fatalf("%v %+v", err, res)
	}
	if st := l.Status(); st.SpentUSD != 2.1 {
		t.Errorf("the ledger has %v, want 2.1 (charged once per rise, not per line)", st.SpentUSD)
	}
}

func TestNilLedgerRefused(t *testing.T) {
	t.Setenv(sandbox.UnsafeEnv, "1")
	f := &Fake{Runner: &sandbox.Unsafe{Allow: []sandbox.Profile{sandbox.Agent}}, Script: script(t, "true\n")}
	if _, err := f.Run(context.Background(), adapter.Job{Dir: t.TempDir(), BudgetUSD: 2}, make(chan adapter.Event, 4)); err == nil || !strings.Contains(err.Error(), "ledger") {
		t.Errorf("got %v", err)
	}
}

// endless is a Runner whose run says a line and never ends, whatever is done to it.
type endless struct{ says string }

func (e endless) Start(_ context.Context, sp sandbox.Spec) (sandbox.Handle, error) {
	go sp.Stdout.Write([]byte(e.says))
	return e, nil
}
func (endless) Wait() (int, error)       { time.Sleep(5 * time.Hour); return 0, nil }
func (endless) Stop(time.Duration) error { time.Sleep(5 * time.Hour); return nil }

// A round ends in time when its sandbox doesn't, and it is one that failed: nobody may take the
// tree, which the sandbox can still write to.
func TestASandboxThatNeverEnds(t *testing.T) {
	l, err := budget.Open(filepath.Join(t.TempDir(), "l.json"), 1000, nil)
	if err != nil {
		t.Fatal(err)
	}
	for what, c := range map[string]struct {
		says   string
		cancel time.Duration
		took   time.Duration
	}{
		"told to stop": {"x\n", time.Minute, time.Minute},
		"out of time":  {"x\n", 0, time.Hour},
		"over budget":  {"@cost 3\n", 0, 0},
	} {
		t.Run(what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if c.cancel > 0 {
					time.AfterFunc(c.cancel, cancel)
				}
				from := time.Now()
				f := &Fake{Ledger: l, Runner: endless{says: c.says}, Script: "/x"}
				res, err := f.Run(ctx, adapter.Job{Dir: "/x", BudgetUSD: 2, Timeout: time.Hour}, make(chan adapter.Event, 100))
				if d, want := time.Since(from), c.took+sandbox.DefaultGrace+sandbox.StopLimit; d < want || d > want+time.Second {
					t.Errorf("it took %v, want %v", d, want)
				}
				if c.cancel > 0 && !errors.Is(err, context.Canceled) || c.cancel == 0 && !errors.Is(err, sandbox.ErrLeft) || res.TimedOut || res.OverBudget {
					t.Errorf("%+v %v", res, err)
				}
				time.Sleep(20 * time.Hour)
			})
		})
	}
}
