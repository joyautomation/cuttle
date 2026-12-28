// Package runner is `cuttle runner`, the runner end: it takes
// a round on a lease, fetches its context, runs the agent headless in the
// sandbox, and uploads the tree. It imports no builder, store or serve:
// everything it knows of Cuttle comes over HTTP.
package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter"
	"github.com/joyautomation/cuttle/internal/budget"
	"github.com/joyautomation/cuttle/internal/runnerapi"
)

// Times the runner keeps. Tests shorten them.
type Times struct {
	Heartbeat   time.Duration // default the lease's heartbeat_s
	BackoffLo   time.Duration // first retry after a network error; default runnerapi.RetryMin
	BackoffHi   time.Duration // the longest wait between retries; default runnerapi.RetryMax
	EventsEvery time.Duration // how often events are sent; default 1 s
	RefusedFor  time.Duration // how long a context fetch or upload that a proxy refuses is tried again; default refusedFor
	LeaseTTL    time.Duration // how long a lease outlasts its last good heartbeat; default runnerapi.LeaseTTL
	WaitS       int           // the take's long poll; default runnerapi.WaitDefault
}

func (t Times) withDefaults() Times {
	if t.BackoffLo == 0 {
		t.BackoffLo = runnerapi.RetryMin
	}
	if t.BackoffHi == 0 {
		t.BackoffHi = runnerapi.RetryMax
	}
	if t.EventsEvery == 0 {
		t.EventsEvery = time.Second
	}
	if t.RefusedFor == 0 {
		t.RefusedFor = refusedFor
	}
	if t.LeaseTTL == 0 {
		t.LeaseTTL = runnerapi.LeaseTTL
	}
	if t.WaitS == 0 {
		t.WaitS = runnerapi.WaitDefault
	}
	return t
}

// refusedFor outlasts a proxy that reloads or a sign-in page in front. Trying
// again costs nothing, and at the upload the round is paid for.
const refusedFor = 2 * time.Minute

// Runner is one runner process.
type Runner struct {
	Client  *Client
	Adapter adapter.Adapter
	// Ledger is the runner's daily budget. Required in API-key mode (the
	// fake agent charges it too); subscription mode has none.
	Ledger *budget.Ledger
	// RoundBudgetUSD is an optional ceiling on one round; 0 is none.
	RoundBudgetUSD float64
	// State is the runner's state dir (absolute, ours, 0700). Round dirs
	// live in RoundsDir(State), which the sandbox must have as its root.
	State string
	// Info is what the runner says about itself in each take; Budget is
	// filled in from the Ledger.
	Info  runnerapi.Runner
	Times Times
	Log   *log.Logger
	// Secrets are redacted by value from everything the runner logs or
	// sends (the token is added by Run).
	Secrets []string
	// Lock is the state dir's lock (LockState), when the caller took it
	// before touching the state dir; nil: Run takes it. Run closes it.
	Lock *os.File
	// Models is the model per kind of round: a round whose kind has an entry runs on that model, any other
	// on Info.Model. Checked by the caller before Run (CheckModels).
	Models map[string]string
	// Ready, when set, is asked before each take. On an error the runner
	// takes nothing and Run ends with an *ErrNotReady.
	Ready func(context.Context) error

	process string
	red     redactor
	// unstarted counts rounds in a row released as not started (a fault
	// of the round: its context, the budget); a started agent resets it.
	unstarted    int
	unstartedWhy string
	// clockTold is the clock difference last logged.
	clockTold time.Duration
}

// unstartedMax is how many rounds in a row a runner may release unstarted
// before it stops taking. Cuttle fails a request after
// runnerapi.UncountedCutsMax uncounted cuts, so with fewer, one
// misconfigured runner can't fail a request, let alone the queue.
const unstartedMax = 3

// ErrVersionMismatch: Cuttle runs another naut. The runner stops taking
// until its owner fixes it; it never releases or fails a round.
type ErrVersionMismatch struct{ Want, Have string }

func (e *ErrVersionMismatch) Error() string {
	return fmt.Sprintf("Cuttle runs naut %q and this runner has %q: install that version and restart", e.Want, e.Have)
}

// ErrStopTaking is a runner that a person has to look at. Either it can't start
// its agent: it released the round as not started and stops, so one
// misconfigured runner can't fail the queue. Or Cuttle refuses its token.
type ErrStopTaking struct{ Why string }

func (e *ErrStopTaking) Error() string { return "the runner stopped taking: " + e.Why }

// ErrNotReady is a machine that a runner may not work on as it is now (Ready).
// Nothing was taken, so it can be started again at any time.
type ErrNotReady struct{ Err error }

func (e *ErrNotReady) Error() string { return "the runner takes nothing: " + e.Err.Error() }
func (e *ErrNotReady) Unwrap() error { return e.Err }

// RoundsDir is where the round dirs live; the sandbox's root.
func RoundsDir(state string) string { return filepath.Join(state, "rounds") }

func (r *Runner) logf(format string, args ...any) {
	msg := r.red.redact(fmt.Sprintf(format, args...))
	if r.Log != nil {
		r.Log.Print(msg)
	} else {
		log.Print(msg)
	}
}

// subscription reports whether the runner is in subscription mode.
func (r *Runner) subscription() bool { return r.Info.Auth == runnerapi.AuthSubscription }

func (r *Runner) budgetStatus() *runnerapi.Budget {
	if r.Ledger == nil {
		return nil // subscription mode sends none
	}
	s := r.Ledger.Status()
	return &runnerapi.Budget{Day: s.Day, CapUSD: s.CapUSD, SpentUSD: s.SpentUSD, RemainingUSD: s.RemainingUSD,
		ResetsAt: s.ResetsAt, Exhausted: s.Exhausted, Error: runnerapi.CutText(s.Error, runnerapi.BudgetErrorMax)}
}

// Run takes and works rounds until ctx ends (nil) or the runner must stop
// (*ErrVersionMismatch, *ErrStopTaking, *ErrNotReady, a refused token). It holds the
// state dir's lock for its life.
func (r *Runner) Run(ctx context.Context) error {
	if r.Client == nil || r.Adapter == nil || r.State == "" || (r.Ledger == nil) != r.subscription() {
		return errors.New("runner: Client, Adapter and State are required, and a Ledger exactly when not in subscription mode")
	}
	r.Times = r.Times.withDefaults()
	r.red.add(r.Client.Token)
	for _, s := range r.Secrets {
		r.red.add(s)
	}
	var b [16]byte
	rand.Read(b[:])
	r.process = hex.EncodeToString(b[:])
	if r.RoundBudgetUSD != 0 && !(r.RoundBudgetUSD*1e6 >= budget.MinRoundMicro) {
		return fmt.Errorf("runner: the round ceiling $%v is under the $0.50 floor: no round could start", r.RoundBudgetUSD)
	}
	lock := r.Lock
	if lock == nil {
		var err error
		if lock, err = LockState(r.State); err != nil {
			return err
		}
	}
	defer lock.Close()
	if err := os.MkdirAll(RoundsDir(r.State), 0o700); err != nil {
		return err
	}
	// Rounds a crash left behind are gone with their leases.
	if ents, err := os.ReadDir(RoundsDir(r.State)); err == nil {
		for _, e := range ents {
			os.RemoveAll(filepath.Join(RoundsDir(r.State), e.Name()))
		}
	}

	back := r.Times.BackoffLo
	for {
		if ctx.Err() != nil {
			return nil
		}
		if r.Ready != nil {
			if err := r.Ready(ctx); ctx.Err() != nil {
				return nil
			} else if err != nil {
				return &ErrNotReady{Err: err}
			}
		}
		info := r.Info
		info.Budget = r.budgetStatus()
		wait := r.Times.WaitS
		l, err := r.Client.Take(ctx, runnerapi.TakeBody{WaitS: &wait, Process: r.process, Runner: info, Leases: runnerapi.LeaseVersion})
		switch {
		case ctx.Err() != nil:
			return nil
		case err == nil && l == nil:
			back = r.Times.BackoffLo
			continue
		case err == nil:
			back = r.Times.BackoffLo
			r.tellClock()
			before := r.unstarted
			if err := r.work(ctx, l); err != nil {
				return err
			}
			if r.unstarted <= before {
				continue
			}
			// The round was released unstarted: never retake at once (the
			// same fault would cut the next round too), and stop after a few.
			if r.unstarted >= unstartedMax {
				return &ErrStopTaking{Why: fmt.Sprintf("%d rounds in a row were released unstarted; the last: %s", r.unstarted, r.unstartedWhy)}
			}
			pause := min(r.Times.BackoffLo<<(r.unstarted-1), r.Times.BackoffHi)
			r.logf("runner: the round was released unstarted (%s); waiting %v before taking again", r.unstartedWhy, pause)
			if !sleep(ctx, pause) {
				return nil
			}
			continue
		case IsCode(err, runnerapi.CodeVersionMismatch):
			var a *APIError
			errors.As(err, &a)
			return &ErrVersionMismatch{Want: a.Want, Have: r.Info.NautVersion}
		case IsCode(err, runnerapi.CodeTokenInUse):
			r.logf("runner: another runner holds this token's lease; waiting")
		case IsNet(err) || IsCode(err, runnerapi.CodeInternal):
			r.logf("runner: take: %v; retrying", err)
		case IsCode(err, runnerapi.CodeUnauthenticated):
			// Cuttle's own word: a proxy's 401 has another code.
			return &ErrStopTaking{Why: fmt.Sprintf("Cuttle doesn't take this runner's token, which was revoked or is another Cuttle's (%v)", err)}
		default:
			// forbidden, validation, a proxy's refusal: retrying can't help.
			return fmt.Errorf("runner: take: %w", err)
		}
		if !sleep(ctx, back) {
			return nil
		}
		back = min(back*2, r.Times.BackoffHi)
	}
}

// tellClock logs that this machine's clock and Cuttle's are far apart: once,
// and again when the difference changes. Rounds work all the same, but the
// day's budget turns over by this clock.
func (r *Runner) tellClock() {
	off := r.Client.clock.offset()
	if off.Abs() <= clockApart {
		r.clockTold = 0
		return
	}
	if (off - r.clockTold).Abs() <= clockApart {
		return
	}
	r.clockTold = off
	way := "behind"
	if off < 0 {
		way = "ahead of"
	}
	r.logf("runner: this machine's clock is %v %s Cuttle's: a round's deadline is kept by Cuttle's, but the day's budget goes by this one; set it right", off.Abs().Round(time.Minute), way)
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// roundBudget is the least of the runner's ceiling, the request's cap left
// and what is left of the day. It is an error under the $0.50
// floor, or when the ledger is broken.
//
// In subscription mode there is no day (no ledger): the least of the
// request's cap left and the runner's ceiling, passed to the CLI's own
// --max-budget-usd.
func (r *Runner) roundBudget(leftUSD float64) (float64, error) {
	b := leftUSD
	if r.Ledger != nil {
		free, err := r.Ledger.Start()
		if err != nil {
			return 0, errors.New(budget.Reason(err))
		}
		if f := float64(free) / 1e6; f < b {
			b = f
		}
	}
	if r.RoundBudgetUSD > 0 && r.RoundBudgetUSD < b {
		b = r.RoundBudgetUSD
	}
	if math.IsNaN(b) || b*1e6 < budget.MinRoundMicro {
		return 0, fmt.Errorf("the round's budget $%.2f is under the $0.50 floor", b)
	}
	return b, nil
}
