// Package fake is an adapter that runs a script instead of a model, so the
// builder, the gate and the sandbox can be exercised with no tokens spent.
//
// The script runs through a sandbox.Runner with the agent profile, in the
// tree (bound at /work), with the context dir at /cuttle. It gets the brief
// on stdin, and the environment CUTTLE_MODEL, CUTTLE_BUDGET_USD and
// CUTTLE_CONTEXT (the context dir: use it rather than /cuttle, so a script
// also runs under the unsafe runner, which maps only env values and argv).
// Lines it prints:
//
//	@cost <usd>   the round's cost so far (over the budget stops it)
//	@tool <text>  a tool event
//	@turn         one more turn
//	anything else a text event, and part of the final message
package fake

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter"
	"github.com/joyautomation/cuttle/internal/budget"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// Paths inside the sandbox.
const (
	TreeDir    = "/work"
	ContextDir = "/cuttle"
	ScriptPath = "/cuttle-fake/script"
)

// Fake runs Script as the agent.
type Fake struct {
	Runner sandbox.Runner
	Script string        // host path to an executable
	Grace  time.Duration // between SIGTERM and SIGKILL; default sandbox.DefaultGrace
	Now    func() time.Time
	// Ledger takes the script's cost like the model proxy does: the round
	// also stops when the day's budget is used up. Required.
	Ledger *budget.Ledger
}

var _ adapter.Adapter = (*Fake)(nil)

// Name implements adapter.Adapter.
func (f *Fake) Name() string { return "fake" }

// Run implements adapter.Adapter.
func (f *Fake) Run(ctx context.Context, job adapter.Job, events chan<- adapter.Event) (adapter.Result, error) {
	now := f.Now
	if now == nil {
		now = time.Now
	}
	grace := f.Grace
	if grace == 0 {
		grace = sandbox.DefaultGrace
	}
	timeout := job.Timeout
	if timeout == 0 {
		timeout = adapter.DefaultTimeout
	}
	budget := job.BudgetUSD
	if !(budget > 0) {
		return adapter.Result{}, adapter.NotStarted(errors.New("fake: the job has no budget"))
	}
	if f.Ledger == nil {
		return adapter.Result{}, adapter.NotStarted(errors.New("fake: no daily ledger: every round draws from the day's budget"))
	}

	stdout, w := io.Pipe()
	ro := []sandbox.Bind{{Src: f.Script, Dst: ScriptPath}}
	if job.Context != "" {
		ro = append(ro, sandbox.Bind{Src: job.Context, Dst: ContextDir})
	}
	h, err := f.Runner.Start(ctx, sandbox.Spec{
		Profile: sandbox.Agent,
		Argv:    []string{ScriptPath},
		Env: map[string]string{"CUTTLE_MODEL": job.Model, "CUTTLE_BUDGET_USD": strconv.FormatFloat(budget, 'f', 2, 64),
			"CUTTLE_CONTEXT": ContextDir, runnerapi.CheckEnv: ContextDir + "/" + runnerapi.CheckFile, "HOME": "/tmp"},
		ReadOnly:  ro,
		ReadWrite: []sandbox.Bind{{Src: job.Dir, Dst: TreeDir}},
		Dir:       TreeDir,
		Stdin:     strings.NewReader(job.Brief),
		Stdout:    w,
		Stderr:    io.Discard,
	})
	if err != nil {
		w.Close()
		return adapter.Result{}, adapter.NotStarted(fmt.Errorf("fake: start: %w", err))
	}

	var res adapter.Result
	var charged int64 // micro-dollars given to the ledger
	var dayOver bool  // the ledger has nothing left (read after the reader ends)
	var final strings.Builder
	overBudget := make(chan struct{}, 1)
	read := make(chan struct{})
	go func() {
		defer close(read)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			ev := adapter.Event{At: now()}
			switch {
			case strings.HasPrefix(line, "@cost "):
				c, err := strconv.ParseFloat(strings.TrimSpace(line[6:]), 64)
				if err != nil {
					continue
				}
				if m := int64(math.Ceil(c*1e6 - 1e-6)); m > charged {
					f.Ledger.Charge(0, m-charged)
					charged = m
				}
				dayOver = f.Ledger.Free() == 0
				res.CostUSD = c
				ev.Kind, ev.Text = adapter.EventCost, strconv.FormatInt(int64(math.Ceil(c*1e6-1e-6)), 10)
				if c >= budget || dayOver {
					select {
					case overBudget <- struct{}{}:
					default:
					}
				}
			case strings.HasPrefix(line, "@tool "):
				ev.Kind, ev.Text = adapter.EventTool, line[6:]
			case line == "@turn":
				res.Turns++
				continue
			default:
				ev.Kind, ev.Text = adapter.EventText, line
				final.WriteString(line)
				final.WriteByte('\n')
			}
			select {
			case events <- ev:
			case <-ctx.Done():
			}
		}
		io.Copy(io.Discard, stdout)
	}()

	exited := make(chan int, 1)
	var waitErr error
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		code, err := sandbox.WaitOrEnd(rctx, h, grace, sandbox.StopLimit)
		waitErr = err
		w.Close()
		exited <- code
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res.ExitCode = <-exited:
	case <-timer.C:
		res.TimedOut = true
		stop()
		res.ExitCode = <-exited
	case <-overBudget:
		res.OverBudget = true
		stop()
		res.ExitCode = <-exited
	case <-ctx.Done():
		stop()
		res.ExitCode = <-exited
		<-read
		return res, ctx.Err()
	}
	<-read
	if errors.Is(waitErr, sandbox.ErrLeft) {
		res.TimedOut, res.OverBudget = false, false // their tree counts, and this one may still be written to
		return res, fmt.Errorf("fake: %w", waitErr)
	}
	if res.CostUSD >= budget || dayOver {
		res.OverBudget = true // the script may exit before the stop above
	}
	res.Final = strings.TrimRight(final.String(), "\n")
	if res.ExitCode != 0 && !res.TimedOut && !res.OverBudget {
		return res, errors.New("fake: the script failed with exit code " + strconv.Itoa(res.ExitCode))
	}
	return res, nil
}
