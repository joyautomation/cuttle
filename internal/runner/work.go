package runner

// One lease, from the take to "ended". A heartbeat runs beside
// the round the whole time: through the fetch, the agent, the upload and
// the gate's wait. The runner works on through network errors and
// stops its agent only on a 409 lease_lost or at the round's deadline.

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/treetar"
)

var (
	errLost     = errors.New("the lease is lost")
	errDeadline = errors.New("the round passed its deadline")
	errShutdown = errors.New("the runner is shutting down")
)

// lease is one lease's shared state.
type lease struct {
	r      *Runner
	id     string
	limits runnerapi.Limits // the packer's path rules

	mu       sync.Mutex
	round    int
	phase    runnerapi.Phase
	deadline time.Time
	status   runnerapi.Status
	next     int    // the round a next-round answer named
	lostWhy  string // the lease_lost reason, or the call that ended it
	started  bool   // the agent started in the current round
	saved    int    // the last round whose upload Cuttle has, by a heartbeat
	changed  chan struct{}

	ctx    context.Context // ends when the lease is lost or the runner stops
	cancel context.CancelCauseFunc
	poke   chan struct{} // a heartbeat now
}

func (l *lease) set(f func()) {
	l.mu.Lock()
	f()
	close(l.changed)
	l.changed = make(chan struct{})
	l.mu.Unlock()
}

func (l *lease) get() (round int, phase runnerapi.Phase, deadline time.Time, status runnerapi.Status, next int, ch chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.round, l.phase, l.deadline, l.status, l.next, l.changed
}

func (l *lease) lose(why string) {
	l.set(func() {
		if l.lostWhy == "" {
			l.lostWhy = why
		}
	})
	l.cancel(errLost)
}

func (l *lease) lost() bool { return errors.Is(context.Cause(l.ctx), errLost) }

// work runs one lease. It returns an error only when the runner must stop.
func (r *Runner) work(ctx context.Context, tk *runnerapi.Lease) error {
	lctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	l := &lease{r: r, id: tk.Lease, limits: withDefaults(tk.Limits), round: tk.Round, phase: runnerapi.PhaseFetching, deadline: tk.Deadline,
		status: runnerapi.StatusWorking, changed: make(chan struct{}), ctx: lctx, cancel: cancel, poke: make(chan struct{}, 1)}
	r.logf("runner: took %s round %d (%s), lease %s", tk.Request, tk.Round, tk.Kind, tk.Lease)
	every := r.Times.Heartbeat
	if every == 0 {
		every = time.Duration(tk.HeartbeatS) * time.Second
	}
	if every <= 0 {
		every = runnerapi.HeartbeatEvery
	}
	hbDone := make(chan struct{})
	go func() { defer close(hbDone); l.heartbeat(every) }()
	defer func() { cancel(nil); <-hbDone }()

	n := tk.Round
	for {
		dir := filepath.Join(RoundsDir(r.State), fmt.Sprintf("%s-%d", tk.Lease, n))
		err := l.runRound(n, dir)
		os.RemoveAll(dir)
		var stop *ErrStopTaking
		switch {
		case errors.As(err, &stop):
			return err
		case l.lost():
			l.mu.Lock()
			why := l.lostWhy
			l.mu.Unlock()
			r.logf("runner: lease %s round %d lost (%s); the round is discarded", l.id, n, why)
			return nil
		case ctx.Err() != nil:
			l.release(n, errShutdown.Error())
			return nil
		case errors.Is(err, errDeadline):
			l.mu.Lock()
			started := l.started
			l.mu.Unlock()
			if started {
				r.logf("runner: lease %s round %d passed its deadline; the agent was stopped", l.id, n)
			} else {
				// As in notStarted: a clock that is off, or a link too slow
				// for the context, would do the same to every round.
				r.unstarted++
				r.unstartedWhy = "the round's deadline passed before the agent started: a slow link, or a clock that is off"
				r.logf("runner: lease %s round %d: %s", l.id, n, r.unstartedWhy)
			}
			l.release(n, errDeadline.Error())
			return nil
		case err != nil:
			r.logf("runner: lease %s round %d: %v", l.id, n, err)
		}
		// Wait for the gate: next-round or ended.
		l.set(func() { l.phase = runnerapi.PhaseWaiting })
		l.pokeNow()
		next, ok := l.waitNext(n)
		if !ok {
			return nil
		}
		n = next
		r.logf("runner: lease %s: the checks sent it back; round %d", l.id, n)
	}
}

func (l *lease) pokeNow() {
	select {
	case l.poke <- struct{}{}:
	default:
	}
}

// waitNext waits for the heartbeat to say what follows round n: the next
// round's number, or false when the lease is over.
func (l *lease) waitNext(n int) (int, bool) {
	for {
		_, _, _, status, next, ch := l.get()
		switch {
		case l.ctx.Err() != nil:
			if !l.lost() {
				l.release(n, errShutdown.Error())
			}
			return 0, false
		case status == runnerapi.StatusEnded:
			l.r.logf("runner: lease %s ended", l.id)
			return 0, false
		case status == runnerapi.StatusNextRound && next > n:
			l.set(func() {
				l.round, l.status, l.phase, l.started = next, runnerapi.StatusWorking, runnerapi.PhaseFetching, false
			})
			return next, true
		}
		select {
		case <-ch:
		case <-l.ctx.Done():
		}
	}
}

// heartbeat keeps the lease until it ends. A network error is retried with
// backoff; lease_lost ends the lease; any other refusal of Cuttle's (a revoked
// token's 401) ends it too, and the take that follows says why. What something
// in between refuses is retried as well, but only while Cuttle can still hold
// the lease: LeaseTTL after the last good heartbeat it has lapsed.
func (l *lease) heartbeat(every time.Duration) {
	r := l.r
	good := time.Now() // when the last good heartbeat was sent; the take counts as one
	t := time.NewTimer(every)
	defer t.Stop()
	back := r.Times.BackoffLo
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-t.C:
		case <-l.poke:
		}
		round, phase, _, _, _, _ := l.get()
		sent := time.Now()
		var a *APIError
		ans, err := r.Client.Heartbeat(l.ctx, l.id, runnerapi.HeartbeatBody{Round: round, Phase: phase, Budget: r.budgetStatus()})
		switch {
		case l.ctx.Err() != nil:
			return
		case err == nil:
			back, good = r.Times.BackoffLo, sent
			l.answered(round, ans)
			if ans.Status == runnerapi.StatusEnded && phase != runnerapi.PhaseWaiting {
				// The round ended without a tree (a refused upload, or the
				// request left working): stop what runs.
				l.lose("the server ended the round")
				return
			}
			t.Reset(every)
		case IsCode(err, runnerapi.CodeLeaseLost):
			errors.As(err, &a)
			l.lose(a.Reason)
			return
		case errors.As(err, &a) && a.foreign():
			left := r.Times.LeaseTTL - time.Since(good)
			if left <= 0 {
				l.lose(fmt.Sprintf("something between this machine and Cuttle refused the heartbeats until the lease lapsed; the last: %s", a.Message))
				return
			}
			r.logf("runner: heartbeat: something between this machine and Cuttle refused it: %s; retrying", a.Message)
			t.Reset(min(back, left))
			back = min(back*2, r.Times.BackoffHi)
		case IsNet(err) || IsCode(err, runnerapi.CodeInternal) || IsCode(err, runnerapi.CodeStaleRound):
			r.logf("runner: heartbeat: %v; retrying", err)
			t.Reset(back)
			back = min(back*2, r.Times.BackoffHi)
		default:
			r.logf("runner: heartbeat refused: %v", err)
			l.lose(err.Error())
			return
		}
	}
}

// answered takes in the answer to a heartbeat for round.
func (l *lease) answered(round int, ans *runnerapi.HeartbeatAnswer) {
	l.set(func() {
		if !ans.Deadline.IsZero() {
			l.deadline = ans.Deadline
		}
		l.status = ans.Status
		switch ans.Status {
		case runnerapi.StatusNextRound:
			l.next = ans.Round
			l.saved = max(l.saved, round)
		case runnerapi.StatusGating:
			// Of the round asked about: the answer may come when the runner
			// is in the next one already.
			l.saved = max(l.saved, round)
		}
	})
}

// has reports whether a heartbeat said that Cuttle has round n's upload.
func (l *lease) has(n int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.saved >= n
}

// release gives the lease back, best effort.
func (l *lease) release(n int, why string) {
	l.mu.Lock()
	started := l.started
	l.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := l.r.Client.Release(ctx, l.id, runnerapi.ReleaseBody{Round: n, Started: started, Reason: l.r.clean(why, runnerapi.ReleaseReasonMax)}); err != nil {
		l.r.logf("runner: release %s: %v", l.id, err)
	}
}

// roundCtx ends at the round's deadline (which a heartbeat may move on),
// or when the lease ends.
func (l *lease) roundCtx() (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(l.ctx)
	// One that has passed already counts at once: the goroutine may get its
	// first turn only after the agent has started.
	if _, _, dl, _, _, _ := l.get(); time.Until(dl) <= 0 {
		cancel(errDeadline)
	}
	go func() {
		for {
			_, _, dl, _, _, ch := l.get()
			wait := time.Until(dl)
			if wait <= 0 {
				cancel(errDeadline)
				return
			}
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-ch:
				t.Stop()
			case <-t.C:
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

// retry runs call until it succeeds or fails for good: a network error (or
// a code in again) is retried with backoff until ctx ends. The error then is
// what ended it (errDeadline, say), also when that cut a call short.
func (l *lease) retry(ctx context.Context, what string, call func() error, again ...string) error {
	back := l.r.Times.BackoffLo
	for {
		err := call()
		if err == nil {
			return nil
		}
		if IsCode(err, runnerapi.CodeLeaseLost) {
			var a *APIError
			errors.As(err, &a)
			l.lose(a.Reason)
			return errLost
		}
		retry := IsNet(err) || IsCode(err, runnerapi.CodeInternal)
		for _, c := range again {
			retry = retry || IsCode(err, c)
		}
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return context.Cause(ctx)
		}
		if !retry {
			return err
		}
		l.r.logf("runner: %s: %v; retrying", what, err)
		if !sleep(ctx, back) {
			if c := context.Cause(ctx); c != nil {
				return c
			}
			return ctx.Err()
		}
		back = min(back*2, l.r.Times.BackoffHi)
	}
}

// runRound fetches round n's context, runs the agent and uploads the tree.
// A nil error means the upload was accepted or the round ended at Cuttle's
// word; the caller then waits for the heartbeat.
func (l *lease) runRound(n int, dir string) error {
	r := l.r
	ctx, done := l.roundCtx()
	defer done()
	if err := os.Mkdir(dir, 0o700); err != nil {
		return l.notStarted(n, fmt.Errorf("round dir: %w", err), true)
	}

	// Fetch and unpack the context.
	tarPath := filepath.Join(dir, "context.tar")
	err, refused := l.retryRefused(ctx, "context", func() error { return r.Client.Context(ctx, l.id, n, tarPath) })
	if err != nil {
		return l.fetchFailed(ctx, n, err, refused)
	}
	in := filepath.Join(dir, "in")
	if err := os.Mkdir(in, 0o700); err != nil {
		return l.notStarted(n, err, true)
	}
	f, err := os.Open(tarPath)
	if err != nil {
		return l.notStarted(n, err, true)
	}
	err = unpackContext(f, in)
	f.Close()
	if err != nil {
		return l.notStarted(n, err, false)
	}
	job, brief, err := readJob(in, l.id, n)
	if err != nil {
		return l.notStarted(n, err, false)
	}
	for _, d := range []string{"tree", "cuttle"} {
		if err := os.MkdirAll(filepath.Join(in, d), 0o755); err != nil {
			return l.notStarted(n, err, true)
		}
	}
	if r.subscription() {
		// a subscription runner is a
		// personal runner, never a pool's, and works only its owner's own
		// requests, or one its owner picked up. Cuttle checks it; this is
		// a consistency check (the fields come from Cuttle), and an empty
		// owner or scope (an older Cuttle) is refused too.
		if err := checkPersonal(job.Lease); err != nil {
			return l.notStarted(n, err, false)
		}
		// A socket core_pattern set since the start. It is
		// the host's, not the round's: stop taking at once.
		if err := CheckCorePattern(); err != nil {
			return l.notStarted(n, err, true)
		}
	}
	budgetUSD, err := r.roundBudget(job.BudgetLeftUSD)
	if err != nil {
		return l.notStarted(n, err, false)
	}

	if ctx.Err() != nil {
		return context.Cause(ctx)
	}

	// Run the agent.
	model := r.modelFor(job.Kind)
	l.set(func() { l.phase, l.started = runnerapi.PhaseRunning, true })
	r.unstarted, r.unstartedWhy = 0, ""
	l.pokeNow()
	events := make(chan adapter.Event, 256)
	sent := make(chan struct{})
	go func() { defer close(sent); l.sendEvents(n, events) }()
	timeout := time.Duration(job.TimeoutS) * time.Second
	res, aerr := r.Adapter.Run(ctx, adapter.Job{
		Dir: filepath.Join(in, "tree"), Context: filepath.Join(in, "cuttle"), Brief: brief,
		Model: model, BudgetUSD: budgetUSD, Timeout: timeout,
	}, events)
	close(events)
	<-sent
	if errors.Is(aerr, adapter.ErrNotStarted) {
		l.set(func() { l.started = false })
		return l.notStarted(n, aerr, true)
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}

	// Pack and upload.
	l.set(func() { l.phase = runnerapi.PhaseUploading })
	l.pokeNow()
	archive := filepath.Join(dir, "upload.tar.gz")
	if err := r.pack(filepath.Join(in, "tree"), archive, l.limits, model, res, aerr); err != nil {
		// Not even the result alone could be written (the disk, the
		// runner's own config): give the round back (it counts: the agent
		// ran).
		why := "the runner couldn't write its result: " + err.Error()
		l.release(n, why)
		l.lose(why)
		return errLost
	}
	err, refused = l.upload(ctx, n, archive)
	var a *APIError
	switch {
	case err == nil:
		r.logf("runner: lease %s round %d uploaded", l.id, n)
		return nil
	case errors.As(err, &a) && (a.RoundEnded || a.Code == runnerapi.CodeAlreadyUploaded || a.Code == runnerapi.CodeStaleRound):
		r.logf("runner: lease %s round %d: the upload was refused for good: %v", l.id, n, err)
		return nil
	case refused != nil && (a == refused || errors.Is(err, errDeadline)):
		l.release(n, l.refusedWhy(archive, refused))
		return &ErrStopTaking{Why: l.refusedWhy(archive, refused)}
	case refused != nil && errors.Is(err, errLost) && l.pastDeadline():
		// Cuttle ended the lease before the runner's own timer did: there
		// is nothing to give back, and the refusals are no less a reason
		// to stop.
		return &ErrStopTaking{Why: l.refusedWhy(archive, refused)}
	default:
		return err
	}
}

// retryRefused is retry for a call whose refusal by something between here
// and Cuttle may pass: that is tried again too, for RefusedFor on end; only a
// 413 won't change for the same request. refused is that refusal, when it was
// the last answer.
func (l *lease) retryRefused(ctx context.Context, what string, call func() error, again ...string) (err error, refused *APIError) {
	var since time.Time // the first refusal of those on end
	err = l.retry(ctx, what, func() error {
		err := call()
		var a *APIError
		switch {
		case err != nil && ctx.Err() != nil:
			// Cut short, or answered as the round ended. A refusal that
			// isn't Cuttle's says nothing new then, and what ended the
			// round does. Cuttle's own answer stands.
			if errors.As(err, &a) {
				if a.foreign() {
					return context.Cause(ctx)
				}
				refused = nil // Cuttle answered: the way is open
			}
			return err
		case !errors.As(err, &a) || !a.foreign():
			refused = nil
			return err
		case refused == nil:
			since = time.Now()
		}
		refused = a
		if a.Status == http.StatusRequestEntityTooLarge || time.Since(since) >= l.r.Times.RefusedFor {
			return a
		}
		return &NetError{Err: a}
	}, again...)
	return err, refused
}

// upload sends round n's archive until Cuttle has it or refuses it, as
// retryRefused does. An upload can arrive and its answer not come back: once
// a heartbeat says that Cuttle has it, it is done.
func (l *lease) upload(ctx context.Context, n int, archive string) (error, *APIError) {
	return l.retryRefused(ctx, "upload", func() error {
		if l.has(n) {
			return nil
		}
		err := l.r.Client.Upload(ctx, l.id, n, archive, true)
		if err != nil && l.has(n) {
			return nil
		}
		return err
	}, runnerapi.CodeIncomplete, runnerapi.CodeNoSpace, runnerapi.CodeUploadInProgress)
}

// refusedWhy is why a runner stops when something between here and Cuttle
// keeps refusing a round's upload: its work is lost, and the next round's
// would be too, after the agent was paid for it.
func (l *lease) refusedWhy(archive string, a *APIError) string {
	if a.Status != http.StatusRequestEntityTooLarge {
		return fmt.Sprintf("something between this machine and Cuttle refused the upload (%s), not Cuttle itself", a.Message)
	}
	size := int64(0)
	if fi, err := os.Stat(archive); err == nil {
		size = fi.Size()
	}
	return fmt.Sprintf("a proxy between this machine and Cuttle refuses uploads of this size (%d bytes): raise its limit for request bodies", size)
}

// pastDeadline reports whether Cuttle ended the lease for the round's
// deadline.
func (l *lease) pastDeadline() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lostWhy == string(runnerapi.ReasonDeadline)
}

// fetchFailed handles a context fetch that failed for good. refused is as
// retryRefused gave it.
func (l *lease) fetchFailed(ctx context.Context, n int, err error, refused *APIError) error {
	if l.lost() || l.ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if IsCode(err, runnerapi.CodeStaleRound) {
		return err // the heartbeat says what is current
	}
	if ctx.Err() != nil {
		// The deadline. After refusals they are why, not a slow link.
		if refused == nil {
			return context.Cause(ctx)
		}
		err = refused
	}
	return l.notStarted(n, fmt.Errorf("context: %w", err), false)
}

// notStarted releases round n as not started. With stop, the runner can't
// run agents at all (its CLI, its sandbox, its disk, the host's
// core_pattern) and stops taking;
// otherwise the fault is this round's (its context, the day's budget).
func (l *lease) notStarted(n int, err error, stop bool) error {
	l.set(func() { l.started = false })
	why := l.r.red.redact(err.Error())
	// Mark the lease lost before releasing: once the server has the release,
	// a shutdown must not send a second one for this round.
	l.cancel(errLost)
	l.set(func() { l.lostWhy = "released: " + why })
	l.release(n, why)
	if stop {
		return &ErrStopTaking{Why: why}
	}
	l.r.unstarted++
	l.r.unstartedWhy = why
	return errLost
}

// readJob reads job.json and brief.md and checks they belong together and
// to this lease and round.
func readJob(in, leaseID string, n int) (*runnerapi.Job, string, error) {
	jf, err := os.Open(filepath.Join(in, "job.json"))
	if err != nil {
		return nil, "", fmt.Errorf("the context has no job.json: %w", err)
	}
	defer jf.Close()
	var job runnerapi.Job
	// Tolerant of unknown fields: a field a newer Cuttle adds must not
	// stop this runner. What the runner relies on is
	// checked below and in runRound.
	if err := runnerapi.DecodeTolerant(jf, 64<<10, &job); err != nil {
		return nil, "", fmt.Errorf("job.json: %w", err)
	}
	if job.Lease.Lease != leaseID || job.Round != n {
		return nil, "", fmt.Errorf("job.json is for %s round %d, not %s round %d", job.Lease.Lease, job.Round, leaseID, n)
	}
	if job.TimeoutS <= 0 {
		return nil, "", errors.New("job.json has no timeout")
	}
	b, err := os.ReadFile(filepath.Join(in, "brief.md"))
	if err != nil {
		return nil, "", fmt.Errorf("the context has no brief.md: %w", err)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != job.BriefSHA256 {
		return nil, "", errors.New("brief.md doesn't match job.json's brief_sha256")
	}
	return &job, string(b), nil
}

// sendEvents forwards the agent's events in batches until events closes.
// A network error keeps the batch for the next try; past the round's cap
// one note says how many were dropped.
func (l *lease) sendEvents(n int, events <-chan adapter.Event) {
	r := l.r
	var pending []runnerapi.Event
	count, dropped := 0, 0
	tick := time.NewTicker(r.Times.EventsEvery)
	defer tick.Stop()
	flush := func(final bool) {
		for len(pending) > 0 {
			batch := pending[:min(len(pending), runnerapi.EventsCallMax)]
			for size(batch) > runnerapi.EventsBodyMax && len(batch) > 1 {
				batch = batch[:len(batch)/2]
			}
			err := r.Client.Events(l.ctx, l.id, n, batch)
			switch {
			case err == nil:
				pending = pending[len(batch):]
			case IsCode(err, runnerapi.CodeLeaseLost):
				var a *APIError
				errors.As(err, &a)
				l.lose(a.Reason)
				pending = nil
				return
			case IsNet(err) || IsCode(err, runnerapi.CodeInternal):
				if final || l.ctx.Err() != nil {
					return // the upload matters more than the panel
				}
				return // try again on the next tick
			default:
				r.logf("runner: events refused: %v", err)
				pending = pending[len(batch):]
			}
		}
	}
	for {
		select {
		case e, ok := <-events:
			if !ok {
				if dropped > 0 {
					pending = append(pending, runnerapi.Event{At: time.Now().UTC(), Kind: runnerapi.EventNote,
						Text: strconv.Itoa(dropped) + " events dropped past the round's cap"})
				}
				flush(true)
				return
			}
			// One slot is kept for the dropped note; a cost event always
			// goes (it is the round's running total).
			if count >= runnerapi.EventsRoundMax-1 && e.Kind != adapter.EventCost {
				dropped++
				continue
			}
			if e.Kind == adapter.EventCost && count >= runnerapi.EventsRoundMax-1 {
				// Replace the last pending cost rather than grow past the cap.
				if i := len(pending) - 1; i >= 0 && pending[i].Kind == runnerapi.EventCost {
					pending[i].Text = e.Text
				}
				continue
			}
			ev := runnerapi.Event{At: e.At.UTC(), Kind: e.Kind, Text: r.clean(e.Text, runnerapi.EventTextMax)}
			if err := runnerapi.ValidateEvents([]runnerapi.Event{ev}); err != nil {
				// Only this event goes; a bad one never costs its batch.
				r.logf("runner: an agent event isn't sendable, dropped: %v", err)
				continue
			}
			count++
			pending = append(pending, ev)
			if len(pending) >= runnerapi.EventsCallMax {
				flush(false)
			}
		case <-tick.C:
			flush(false)
		}
	}
}

func size(evs []runnerapi.Event) int {
	b, _ := json.Marshal(evs)
	return len(b)
}

// withDefaults fills the lease's zero limits the packer uses (an older
// Cuttle, or a field it doesn't send) from the default limits. FileBytes,
// StreamBytes and Depth are Cuttle's to enforce: the packer sends such
// files and paths, and Cuttle refuses them one by one.
func withDefaults(l runnerapi.Limits) runnerapi.Limits {
	d := runnerapi.DefaultLimits()
	set := func(v *int, def int) {
		if *v <= 0 {
			*v = def
		}
	}
	set64 := func(v *int64, def int64) {
		if *v <= 0 {
			*v = def
		}
	}
	set(&l.Entries, d.Entries)
	set64(&l.TreeBytes, d.TreeBytes)
	set(&l.PathBytes, d.PathBytes)
	set(&l.ComponentBytes, d.ComponentBytes)
	set(&l.ResultBytes, d.ResultBytes)
	set(&l.Unsent, d.Unsent)
	return l
}

// pack writes the upload archive: result.json, then the tree. It is kept
// until Cuttle answers accepted, so a retry sends the same bytes. A result
// with error set goes alone, with no tree: Cuttle ends such a round without
// one, and a tree it would refuse must not hide the agent's reason.
// A tree the runner can't send (unreadable, over the caps, a path the
// result can't name) is such a result too, so the round ends once instead
// of being released and run again. Only a result that can't be written at
// all is an error.
func (r *Runner) pack(tree, path string, limits runnerapi.Limits, model string, res adapter.Result, aerr error) error {
	rs := runnerapi.Result{
		Agent: r.Info.Agent, AgentVersion: r.Info.AgentVersion, Model: model, Auth: r.Info.Auth,
		ExitCode: max(runnerapi.ExitCodeMin, min(runnerapi.ExitCodeMax, res.ExitCode)),
		Turns:    max(0, min(runnerapi.TurnsMax, res.Turns)),
		TimedOut: res.TimedOut, OverBudget: res.OverBudget,
		Final:  r.clean(res.Final, runnerapi.FinalMax),
		Unsent: []runnerapi.Unsent{}, Notes: []string{},
	}
	notes := res.Notes
	if c := res.CostUSD; math.IsNaN(c) || math.IsInf(c, 0) {
		notes = append([]string{fmt.Sprintf("the agent reported a cost that isn't a number (%v); sent as 0", c)}, notes...)
	} else {
		rs.CostUSD = max(0, min(runnerapi.CostUSDMax, c))
	}
	if aerr != nil && !res.TimedOut && !res.OverBudget {
		rs.Error = r.clean(aerr.Error(), runnerapi.ErrorMax)
	}
	var plan *treetar.Plan
	if rs.Error == "" {
		p, err := treetar.Scan(tree, limits)
		files, bytes := min(limits.Entries, runnerapi.EntriesMax), min(limits.TreeBytes, runnerapi.TreeBytesMax)
		switch {
		case err != nil:
			rs.Error = r.clean("the runner couldn't read the tree: "+err.Error(), runnerapi.ErrorMax)
		case p.Files > int64(files) || p.Bytes > bytes:
			rs.Error = fmt.Sprintf("the tree is over the upload caps: %d files and %d bytes (at most %d and %d)", p.Files, p.Bytes, files, bytes)
		default:
			plan = p
			if r.subscription() {
				// Never in API-key mode: an older Cuttle refuses the whole
				// upload for an unknown why.
				if err := p.LeaveOut([]byte(SetupTokenPrefix), treetar.WhyKeyShaped); err != nil {
					rs.Error = r.clean("the runner couldn't read the tree: "+err.Error(), runnerapi.ErrorMax)
					plan = nil
					break
				}
			}
			rs.Files, rs.Bytes = int(p.Files), p.Bytes
			for _, u := range p.Unsent {
				rs.Unsent = append(rs.Unsent, runnerapi.Unsent{Path: u.Path, Why: runnerapi.Why(u.Why)})
			}
			notes = append(p.Notes, notes...)
		}
	}
	for _, note := range notes {
		if len(rs.Notes) == runnerapi.NotesMax {
			break
		}
		rs.Notes = append(rs.Notes, r.clean(note, runnerapi.NoteMax))
	}
	var full []byte // result.json beside the tree
	if plan != nil {
		var err error
		full, err = json.Marshal(rs)
		switch {
		case err != nil:
			rs.Error = r.clean("the runner couldn't write result.json: "+err.Error(), runnerapi.ErrorMax)
		case len(rs.Unsent) > limits.Unsent || len(full) > limits.ResultBytes:
			rs.Error = fmt.Sprintf("the tree has %d paths the runner couldn't send (links, special files)", len(rs.Unsent))
		default:
			if verr := rs.Validate(); verr != nil {
				rs.Error = r.clean("the runner couldn't describe the tree: "+verr.Error(), runnerapi.ErrorMax)
			}
		}
		if rs.Error != "" {
			plan = nil
		}
	}
	if plan != nil {
		err := writeArchive(path, func(w io.Writer) error { return plan.Write(w, full) })
		if err == nil {
			return nil
		}
		os.Remove(path)
		rs.Error = r.clean("the runner couldn't pack the tree: "+err.Error(), runnerapi.ErrorMax)
	}
	// The result alone.
	rs.Files, rs.Bytes, rs.Unsent = 0, 0, []runnerapi.Unsent{}
	body, err := json.Marshal(rs)
	if err == nil && len(body) > limits.ResultBytes {
		rs.Notes, rs.Final = []string{}, runnerapi.CutText(rs.Final, 16<<10)
		body, err = json.Marshal(rs)
	}
	if err != nil {
		return err
	}
	if err := rs.Validate(); err != nil {
		return fmt.Errorf("result.json: %w", err)
	}
	return writeArchive(path, func(w io.Writer) error { return treetar.WriteResult(w, body) })
}

// writeArchive writes a new gzipped archive at path.
func writeArchive(path string, write func(io.Writer) error) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(f)
	err = write(zw)
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// clean makes text safe to send: secrets redacted, valid UTF-8, at most n
// bytes.
func (r *Runner) clean(s string, n int) string {
	return runnerapi.CutText(strings.ToValidUTF8(r.red.redact(s), "\uFFFD"), n)
}
