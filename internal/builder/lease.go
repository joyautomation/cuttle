package builder

// The runner protocol's server side: the builder implements
// runnerapi.Server. Handlers do only compare-and-sets on the request, each
// checking the lease; export, context.tar, ingest, the gate and the moves
// to review or failed stay in the loop. Liveness is checked by the clock at
// every call, so heartbeats never wait for the loop, which can sit in a
// gate or an apply for minutes.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/nautdocs"
	"github.com/joyautomation/reef/internal/runnerapi"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/system"
	"github.com/joyautomation/reef/internal/treetar"
)

var _ runnerapi.Server = (*Builder)(nil)

// Times are the protocol's times (runnerapi's; serve shortens them in
// tests only).
type Times struct {
	Heartbeat time.Duration // the interval the runner is told
	TTL       time.Duration // a lease expires this long after its last heartbeat
	Slack     time.Duration // a round's deadline is its timeout plus this
	Sweep     time.Duration // the loop sweeps leases this often
	Supersede time.Duration // another process's take supersedes a lease silent this long
	Answer    time.Duration // a take claimed as its poll ends gets this much longer

	UploadIdle time.Duration // an upload that sends nothing for this long is given up
}

// DefaultTimes are runnerapi's.
func DefaultTimes() Times {
	return Times{Heartbeat: runnerapi.HeartbeatEvery, TTL: runnerapi.LeaseTTL, Slack: runnerapi.DeadlineSlack,
		Sweep: runnerapi.SweepEvery, Supersede: runnerapi.SupersedeAfter, Answer: runnerapi.AnswerSlack,
		UploadIdle: runnerapi.UploadIdle}
}

// Tokens is what the builder asks of the runner token registry: whether a
// token is still good. Check reloads the file if it changed, and says
// whether the file can be trusted at all (a broken file ends no lease as
// revoked: those lapse).
type Tokens interface {
	Check() error
	Live(id string) bool
	// Callers are the live tokens, each with the labels it has now.
	Callers() []runnerapi.Caller
}

// waiter is one take's long poll, waiting for the loop.
type waiter struct {
	c       runnerapi.Caller
	body    runnerapi.TakeBody
	since   time.Time
	done    chan *runnerapi.Lease // buffered: the loop never blocks on it
	claimed bool                  // the loop is starting a round for it
	gone    bool                  // the poll ended: a lease made for it is rolled back
	left    bool                  // gone because the runner hung up, not because Reef was slow
	retired bool                  // gone because its process took again
	again   chan struct{}         // closed when it is retired
	yielded map[string]bool       // requests the loop matched again for, as a personal poll had come
}

// runnerState is what GET /instance shows of a runner: from its token, and
// its takes and heartbeats.
type runnerState struct {
	name    string
	auth    runnerapi.Auth
	info    runnerapi.Runner
	seen    time.Time
	polled  time.Time
	blocked string
	budget  *runnerapi.Budget
	process string    // its last take's
	swapped time.Time // when a take last came from another process while this one was heard
	swapLog time.Time // when that was last logged
	leases  int       // the lease shape its last take said it reads
	// freed is when the loop saw its last lease had ended; zero once it
	// polls again. left: it gave a lease back since its last poll, so it is
	// stopping, or couldn't start the round. See hold.
	freed time.Time
	left  bool
}

// HoldSlack is what hold allows past one heartbeat: the heartbeat's round
// trip, and the take's.
const HoldSlack = 3 * time.Second

// leases is the builder's in-memory side of the protocol.
type leases struct {
	mu        sync.Mutex
	ready     bool
	waiters   []*waiter
	seen      map[string]time.Time        // lease id → its last take or heartbeat
	index     map[string]string           // lease id → request id, kept after the lease ends
	holder    map[string]string           // lease id → the token id that took it (this process's leases)
	unheard   map[string]bool             // lease id → no call was made on it yet
	cut       map[string]runnerapi.Reason // lease id → why it was lost
	uploading map[string]bool
	runners   map[string]*runnerState // token id →
	events    map[string]int          // "<request>/<round>" → events taken
	dropped   map[string]int          // "<request>/<round>" → events dropped
	holding   map[string]bool         // token id → it held a lease at the loop's last step
	holds     map[string]time.Time    // request id → when its one hold ends, or ended (hold)
	noCheck   map[string]bool         // runner and version → why its agents don't get reef check was logged
}

func (b *Builder) linit() {
	b.l.mu.Lock()
	defer b.l.mu.Unlock()
	if b.l.seen != nil {
		return
	}
	b.l.seen, b.l.index, b.l.cut = map[string]time.Time{}, map[string]string{}, map[string]runnerapi.Reason{}
	b.l.holder, b.l.unheard = map[string]string{}, map[string]bool{}
	b.l.uploading, b.l.runners = map[string]bool{}, map[string]*runnerState{}
	b.l.events, b.l.dropped = map[string]int{}, map[string]int{}
	b.l.holds = map[string]time.Time{}
}

func newLeaseID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return runnerapi.LeasePrefix + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}

func apiErr(code, format string, a ...any) *runnerapi.Error {
	return &runnerapi.Error{Code: code, Message: fmt.Sprintf(format, a...)}
}

func lost(r runnerapi.Reason) *runnerapi.Error {
	return &runnerapi.Error{Code: runnerapi.CodeLeaseLost, Message: "the lease has ended: " + string(r), Reason: r}
}

var errStarting = apiErr(runnerapi.CodeInternal, "reef is starting; try again")

// expiry is when l lapses without another heartbeat.
func (b *Builder) expiry(l *store.Lease) time.Time {
	b.l.mu.Lock()
	s := b.l.seen[l.ID]
	b.l.mu.Unlock()
	e := l.ExpiresAt
	if t := s.Add(b.Times.TTL); t.After(e) {
		e = t
	}
	return e
}

// lapse says whether l has ended by the clock, and why.
func (b *Builder) lapse(l *store.Lease, now time.Time) (runnerapi.Reason, bool) {
	if !l.Deadline.IsZero() && !now.Before(l.Deadline) {
		return runnerapi.ReasonDeadline, true
	}
	if !now.Before(b.expiry(l)) {
		return runnerapi.ReasonLapsed, true
	}
	return "", false
}

// endSaved reports whether round x has its end saved: an accepted upload,
// or a round that ended without a tree.
func endSaved(x *store.Round) bool { return x != nil && (x.EndedAt != nil || x.RunnerFailed != "") }

// nextKind is the NextRound that queues a request again for a round of
// kind k that never ran.
func nextKind(k store.RoundKind) store.RoundKind {
	if k == store.RoundFirst {
		return ""
	}
	return k
}

// endLease ends lease leaseID of request id for reason:
// one compare-and-set, whatever ended it (the sweep, a release, a
// supersede, a revocation, a call that found it lapsed). started is the
// release's word; nil when there is none. A round in working with no end
// saved is cut: counted if the agent may have run (its context was
// fetched, and it isn't a release before the agent started), else dropped
// uncounted. Otherwise the lease is only cleared: the loop finishes an
// upload that is in, and a gate-fix round after the gate queues.
func (b *Builder) endLease(id, leaseID string, reason runnerapi.Reason, started *bool) error {
	cut, _ := runnerapi.CutFor(reason)
	// The decision is made from a snapshot and checked again inside the
	// compare-and-set: a context fetch or a cut landing in between sends
	// it round again with the new facts.
	for try := 0; ; try++ {
		r, err := b.Store.Get(id)
		if err != nil {
			return err
		}
		if r.Lease == nil || r.Lease.ID != leaseID {
			return nil // already ended
		}
		d := cutOf(r, reason, started)
		applied := false
		if !d.cut {
			_, err = b.Store.Update(id, func(x *store.Request) error {
				if x.Lease == nil || x.Lease.ID != leaseID {
					return errNoChange
				}
				if cutOf(*x, reason, started) != d {
					return errStale
				}
				x.Lease = nil
				applied = true
				return nil
			})
		} else {
			now := b.Now().UTC()
			_, err = b.Store.Transition(id, d.to, store.From(store.Working, func(x *store.Request) error {
				if x.Lease == nil || x.Lease.ID != leaseID {
					return errNoChange
				}
				if cutOf(*x, reason, started) != d {
					return errStale
				}
				if d.to == store.Gating {
					applied, x.Lease = true, nil
					return setAside(x, store.DrawingCut)
				}
				xl := x.Latest()
				x.LastCut = &store.LastCut{Runner: x.Lease.Runner, Round: xl.N, Cut: store.Cut(cut), Counted: d.counted,
					Started: d.counted, At: now}
				if d.counted {
					xl.Cut = store.Cut(cut)
					x.Interrupted++
					x.NextRound = store.RoundRestart
					if d.to == store.Failed {
						x.FailedReason = fmt.Sprintf("a runner lost its lease %d times (last: %s on round %d)", x.Interrupted, x.Lease.Runner, xl.N)
					}
				} else {
					undoTake(x)
					x.UncountedCuts++
					if d.to == store.Failed {
						x.FailedReason = fmt.Sprintf("%s took round %d %d times and never started it", x.Lease.Runner, xl.N, x.UncountedCuts)
					}
				}
				applied = true
				return nil
			}))
		}
		if errors.Is(err, errStale) && try < 5 {
			continue
		}
		var wrong *store.WrongStateError
		if errors.Is(err, errNoChange) || errors.As(err, &wrong) {
			return nil // it ended or moved on meanwhile
		}
		if err != nil {
			return err
		}
		if applied {
			b.forgetEvents(id, r.Lease.Round)
			b.l.mu.Lock()
			if d.cut {
				b.l.cut[leaseID] = reason
			}
			delete(b.l.seen, leaseID)
			delete(b.l.unheard, leaseID)
			b.l.mu.Unlock()
			if d.to == store.Failed {
				b.endFiles(id)
			}
			b.Wake()
		}
		return nil
	}
}

var errStale = errors.New("the request changed under the decision")

// leaseCut is endLease's decision for a request: whether the lease's round
// is cut, whether the cut counts, and the state it goes to.
type leaseCut struct {
	cut, counted bool
	to           store.State
}

// cutOf decides the lease cut table for r's lease ending for reason. A round in
// working with no end saved is cut: counted if the agent may have run (its
// context was fetched, and it isn't a release before the agent started),
// else dropped uncounted. Three counted or five uncounted cuts fail it. The round for the
// drawing isn't run again: the request goes on with the change from before it.
func cutOf(r store.Request, reason runnerapi.Reason, started *bool) leaseCut {
	l := r.Latest()
	if r.State != store.Working || l == nil || r.Lease == nil || l.N != r.Lease.Round || endSaved(l) {
		return leaseCut{}
	}
	d := leaseCut{cut: true, to: store.Queued}
	d.counted = r.Lease.ContextFetched != nil && !(reason == runnerapi.ReasonReleased && started != nil && !*started)
	if d.counted && r.Interrupted+1 >= MaxInterruptions || !d.counted && r.UncountedCuts+1 >= runnerapi.UncountedCutsMax {
		d.to = store.Failed
	}
	if openDrawing(&r) != nil {
		d.to = store.Gating
	}
	return d
}

// undoTake drops the round a take appended, as if it was never taken: the
// request's NextRound comes back, and so does its base (a rebase round
// moves it at the take).
func undoTake(x *store.Request) {
	xl := x.Latest()
	x.Rounds = x.Rounds[:len(x.Rounds)-1]
	x.NextRound = nextKind(xl.Kind)
	if x.Lease != nil {
		x.Base = x.Lease.PrevBase
	}
}

// dropTake undoes a take Reef couldn't finish (the poll ended before the
// round was ready, or Reef crashed before context.tar): the round
// appended at the take is dropped and neither cut count goes up. It is
// Reef's failure, not the runner's.
func (b *Builder) dropTake(id, leaseID string) error {
	if r, err := b.Store.Get(id); err == nil && openDrawing(&r) != nil {
		return b.endLease(id, leaseID, runnerapi.ReasonReleased, nil)
	}
	_, err := b.Store.Transition(id, store.Queued, store.From(store.Working, func(x *store.Request) error {
		if x.Lease == nil || x.Lease.ID != leaseID {
			return errNoChange
		}
		xl := x.Latest()
		if xl == nil || xl.N != x.Lease.Round || endSaved(xl) {
			return errNoChange
		}
		undoTake(x)
		return nil
	}))
	var wrong *store.WrongStateError
	if errors.Is(err, errNoChange) || errors.As(err, &wrong) {
		return nil
	}
	return err
}

// undoLostTake ends a lease whose take's answer the runner never got: it
// hung up, or took again, with no call made on the lease. The take is undone
// as in dropTake, since the link lost it and not the agent, but only
// runnerapi.UndoneTakesMax times since the last accepted upload. After that,
// or once any call was made on the lease, it is a release like any other.
// The old lease is over either way: its id is never held again.
func (b *Builder) undoLostTake(id, leaseID string) error {
	undone := false
	_, err := b.Store.Transition(id, store.Queued, store.From(store.Working, func(x *store.Request) error {
		undone = false
		if x.Lease == nil || x.Lease.ID != leaseID {
			return errNoChange
		}
		b.l.mu.Lock()
		unheard := b.l.unheard[leaseID]
		b.l.mu.Unlock()
		xl := x.Latest()
		if !unheard || openDrawing(x) != nil || x.Lease.ContextFetched != nil || x.UndoneTakes >= runnerapi.UndoneTakesMax ||
			xl == nil || xl.N != x.Lease.Round || endSaved(xl) {
			return errNoChange
		}
		undoTake(x)
		x.UndoneTakes++
		undone = true
		return nil
	}))
	var wrong *store.WrongStateError
	if err != nil && !errors.Is(err, errNoChange) && !errors.As(err, &wrong) {
		return err
	}
	if err != nil || !undone {
		return b.endLease(id, leaseID, runnerapi.ReasonReleased, nil) // nothing, if the lease is over
	}
	b.l.mu.Lock()
	b.l.cut[leaseID] = runnerapi.ReasonReleased
	delete(b.l.seen, leaseID)
	delete(b.l.unheard, leaseID)
	b.l.mu.Unlock()
	b.Wake()
	return nil
}

// find returns the request that holds lease, if one does now.
func (b *Builder) find(lease string) (store.Request, bool, error) {
	b.l.mu.Lock()
	id, ok := b.l.index[lease]
	b.l.mu.Unlock()
	if !ok {
		return store.Request{}, false, nil
	}
	r, err := b.Store.Get(id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Request{}, false, nil
		}
		return store.Request{}, false, err
	}
	return r, r.Lease != nil && r.Lease.ID == lease, nil
}

// held finds the request holding lease for caller c, live by the clock, or
// answers why not. A lease found lapsed is ended here.
func (b *Builder) held(c runnerapi.Caller, lease string) (store.Request, error) {
	if !b.isReady() {
		return store.Request{}, errStarting
	}
	r, ok, err := b.find(lease)
	if err != nil {
		return store.Request{}, err
	}
	if !ok {
		b.l.mu.Lock()
		why, cut := b.l.cut[lease]
		b.l.mu.Unlock()
		if !cut {
			why = runnerapi.ReasonLapsed
		}
		return store.Request{}, lost(why)
	}
	if r.Lease.Token != c.TokenID {
		return store.Request{}, lost(runnerapi.ReasonSuperseded)
	}
	b.l.mu.Lock()
	delete(b.l.unheard, lease) // the runner has it
	b.l.mu.Unlock()
	if why, gone := b.lapse(r.Lease, b.Now()); gone {
		if err := b.endLease(r.ID, lease, why, nil); err != nil {
			return store.Request{}, err
		}
		return store.Request{}, lost(why)
	}
	return r, nil
}

func (b *Builder) isReady() bool {
	b.linit()
	b.l.mu.Lock()
	defer b.l.mu.Unlock()
	return b.l.ready
}

func (b *Builder) noteRunner(c runnerapi.Caller, take *runnerapi.TakeBody, budget *runnerapi.Budget) {
	now := b.Now() // not UTC(), which drops the monotonic clock: hold counts from it
	b.l.mu.Lock()
	defer b.l.mu.Unlock()
	s := b.l.runners[c.TokenID]
	if s == nil {
		s = &runnerState{}
		b.l.runners[c.TokenID] = s
	}
	if take != nil {
		if s.process != "" && s.process != take.Process && now.Sub(s.seen) < runnerapi.TwoProgramsWithin {
			s.swapped = now
			if s.swapLog.IsZero() || now.Sub(s.swapLog) >= time.Minute {
				s.swapLog = now
				b.Logf("builder: two programs use runner %s's token, or it restarted; if it didn't, revoke the token (reef runner-token revoke)", c.Name)
			}
		}
		s.process = take.Process
	}
	s.name, s.auth, s.seen = c.Name, c.Auth, now
	if budget != nil {
		bb := *budget
		// Shown on the card as the runner's words: one line, no
		// controls, like the other runner strings.
		bb.Error = cleanText(bb.Error, runnerapi.BudgetErrorMax, false)
		s.budget = &bb
	}
	if take != nil {
		s.info, s.leases, s.polled = take.Runner, take.Leases, now
	}
}

func (b *Builder) block(c runnerapi.Caller, why string) {
	b.l.mu.Lock()
	if s := b.l.runners[c.TokenID]; s != nil {
		s.blocked = why
	}
	b.l.mu.Unlock()
}

// Take is the long poll: it queues the runner for the loop and
// waits, up to wait_s, for a lease.
func (b *Builder) Take(ctx context.Context, c runnerapi.Caller, body runnerapi.TakeBody) (*runnerapi.Lease, error) {
	b.init()
	if !b.isReady() {
		return nil, errStarting
	}
	if body.Runner.Auth != c.Auth {
		return nil, apiErr(runnerapi.CodeValidation, "runner.auth %q is not the token's %q", body.Runner.Auth, c.Auth)
	}
	if c.Auth == runnerapi.AuthSubscription && body.Runner.Budget != nil {
		return nil, apiErr(runnerapi.CodeValidation, "a runner in subscription mode sends no budget")
	}
	b.noteRunner(c, &body, body.Runner.Budget)
	if body.Runner.NautVersion != b.NautVersion {
		b.block(c, fmt.Sprintf("its naut is %s; Reef's is %s", body.Runner.NautVersion, b.NautVersion))
		return nil, &runnerapi.Error{Code: runnerapi.CodeVersionMismatch, Message: "the runner's naut isn't Reef's version", Want: b.NautVersion}
	}
	b.block(c, "")
	// This process's older polls end first, so none of them is given a
	// lease after this. Then one lease per token.
	b.l.mu.Lock()
	b.retire(c, body.Process)
	b.l.mu.Unlock()
	if err := b.oneLease(c, body.Process); err != nil {
		return nil, err
	}
	poll := body.Wait()
	timer := time.NewTimer(poll)
	defer timer.Stop()
	if body.Runner.Budget != nil && body.Runner.Budget.Exhausted {
		// It keeps polling so /instance can show its day; it gets no
		// lease.
		b.block(c, "its day's budget is used up; resets "+body.Runner.Budget.ResetsAt)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		return nil, nil
	}
	w := &waiter{c: c, body: body, since: b.Now(), done: make(chan *runnerapi.Lease, 1), again: make(chan struct{})}
	b.l.mu.Lock()
	b.retire(c, body.Process) // one that came in meanwhile
	b.l.waiters = append(b.l.waiters, w)
	if s := b.l.runners[c.TokenID]; s != nil {
		s.freed, s.left = time.Time{}, false
	}
	b.l.mu.Unlock()
	b.Wake()
	defer b.unwait(w)
	select {
	case l := <-w.done:
		return b.give(ctx, w, l)
	case <-w.again:
	case <-ctx.Done():
	case <-timer.C:
	}
	// The poll is over. A round the loop is starting for it gets the
	// answer slack, then is given up.
	b.l.mu.Lock()
	claimed := w.claimed && !w.retired
	if !claimed {
		w.gone = true
	}
	b.l.mu.Unlock()
	if claimed && ctx.Err() == nil {
		slack := time.NewTimer(b.Times.Answer)
		defer slack.Stop()
		if b.inSlack != nil {
			b.inSlack()
		}
		select {
		case l := <-w.done:
			return b.give(ctx, w, l)
		case <-w.again:
		case <-ctx.Done():
		case <-slack.C:
		}
	}
	b.l.mu.Lock()
	w.gone, w.left = true, ctx.Err() != nil
	b.l.mu.Unlock()
	select {
	case l := <-w.done:
		// It came as the poll ended: still a good answer if the client is
		// there.
		return b.give(ctx, w, l)
	default:
	}
	return nil, nil
}

// give answers w's poll with l, unless the runner is no longer there for it:
// it hung up, or took again. Then the take is undone.
func (b *Builder) give(ctx context.Context, w *waiter, l *runnerapi.Lease) (*runnerapi.Lease, error) {
	if l == nil {
		return nil, nil
	}
	b.l.mu.Lock()
	id, retired := b.l.index[l.Lease], w.retired
	b.l.mu.Unlock()
	if !retired && ctx.Err() == nil {
		return l, nil
	}
	return nil, b.undoLostTake(id, l.Lease)
}

// retire ends the polls that process of c's token has waiting: it takes
// again, so nobody reads their answers. None is given a lease from here on,
// and one the loop is making for one is undone (tryTake). b.l.mu is held.
func (b *Builder) retire(c runnerapi.Caller, process string) {
	for _, w := range b.l.waiters {
		if w.c.TokenID == c.TokenID && w.body.Process == process && !w.retired {
			w.gone, w.retired = true, true
			close(w.again)
		}
	}
}

func (b *Builder) unwait(w *waiter) {
	b.l.mu.Lock()
	defer b.l.mu.Unlock()
	for i, x := range b.l.waiters {
		if x == w {
			b.l.waiters = append(b.l.waiters[:i], b.l.waiters[i+1:]...)
			return
		}
	}
}

// oneLease applies the one-lease rule to a take from c's token while it holds a lease.
func (b *Builder) oneLease(c runnerapi.Caller, process string) error {
	all, err := b.Store.List()
	if err != nil {
		return err
	}
	now := b.Now()
	for _, r := range all {
		if r.Lease == nil || r.Lease.Token != c.TokenID {
			continue
		}
		l := r.Lease
		if why, gone := b.lapse(l, now); gone {
			if err := b.endLease(r.ID, l.ID, why, nil); err != nil {
				return err
			}
			continue
		}
		if l.Process == process {
			// The runner lost track of it, or never heard of it.
			if err := b.undoLostTake(r.ID, l.ID); err != nil {
				return err
			}
			continue
		}
		b.l.mu.Lock()
		s := b.l.seen[l.ID]
		b.l.mu.Unlock()
		if s.IsZero() {
			s = l.SeenAt
		}
		if now.Sub(s) < b.Times.Supersede {
			return apiErr(runnerapi.CodeTokenInUse, "another runner process holds this token's lease")
		}
		if err := b.endLease(r.ID, l.ID, runnerapi.ReasonSuperseded, nil); err != nil {
			return err
		}
	}
	return nil
}

// needsAgent reports whether r's next round is one a runner runs: every
// round but a revert and one for a person's values (a clean rebase is never queued).
func needsAgent(r store.Request) bool { return r.RevertOf == "" && r.NextRound != store.RoundValues }

// capLeft is what is left of r's request cap, in dollars.
func (b *Builder) capLeft(r store.Request) float64 { return b.MaxRequestUSD - spent(r) }

// spentCap refuses a person's word that would start a round when the cap has no room for one: queued, the request
// would fail, and take the change and the values that they set with it.
func (b *Builder) spentCap(r store.Request, what string) error {
	if b.capLeft(r) >= float64(runnerapi.MinLeaseMicro)/1e6 {
		return nil
	}
	return &api.Error{Code: api.CodeWrongState, Message: fmt.Sprintf(
		"this request's budget of $%.2f is spent, so no agent can work on your %s. It wasn't taken, and the request is as it was", b.MaxRequestUSD, what)}
}

// tryTake starts a round for a waiting runner, if the slot is free and a
// queued request needs one. It reports whether it did any work.
func (b *Builder) tryTake(ctx context.Context, all []store.Request) (bool, error) {
	b.linit()
	for _, r := range all {
		if r.State == store.Working || r.State == store.Gating {
			return false, nil // the slot is held
		}
	}
	var queued []store.Request
	for _, r := range all {
		if r.State == store.Queued && needsAgent(r) && b.capLeft(r) >= float64(runnerapi.MinLeaseMicro)/1e6 {
			queued = append(queued, r)
		}
	}
	if len(queued) == 0 {
		return false, nil
	}
	sortQueue(queued)
	b.l.mu.Lock()
	var polls []poll // longest waiting first
	for _, x := range b.l.waiters {
		if !x.gone && !x.claimed {
			polls = append(polls, poll{x, x.c})
		}
	}
	b.l.mu.Unlock()
	if len(polls) == 0 {
		return false, nil
	}
	// The map on main and each token's labels are read now, not at the
	// poll's start: a match made on old ones would be refused below, and
	// made again at once.
	labels, err := b.labelsAtHead(ctx)
	if err != nil {
		return false, err
	}
	free := polls[:0]
	for _, x := range polls {
		c, live := b.current(x.c)
		if !live {
			continue // revoked during the poll
		}
		free = append(free, poll{x.waiter, c})
	}
	r, w := match(queued, free, labels)
	if w == nil {
		return false, nil
	}
	if until := b.hold(r, w, labels); !until.IsZero() {
		// The slot waits with it: given to a request behind it, this one
		// would wait out a whole round. Run looks again at until.
		b.mu.Lock()
		b.holdEnd = until
		b.mu.Unlock()
		return false, nil
	}
	// The match was made on the polls of a moment ago. A personal runner's
	// that came since is in neither: not in polls, and no longer freed for
	// hold. It is looked for under the lock that registers a poll, in the
	// one step with the claim.
	var tokens []runnerapi.Caller // none when no personal poll goes before w's
	if b.Tokens != nil && w.c.EffectiveScope() == runnerapi.ScopePool && w.c.TokenID != lastRunner(r) {
		tokens = b.Tokens.Callers()
	}
	b.l.mu.Lock()
	ended := w.gone
	// Once for each pool poll and request: a personal runner that polls
	// and drops over and over must not keep the request from the pool.
	late := !ended && !w.yielded[r.ID] && b.personalPolls(tokens, r, labels)
	if late {
		if w.yielded == nil {
			w.yielded = map[string]bool{}
		}
		w.yielded[r.ID] = true
	}
	w.claimed = !ended && !late
	b.l.mu.Unlock()
	if ended || late {
		return true, nil // look again, without the ended poll or with the new one
	}
	lease, err := b.startRound(ctx, r, w)
	if err != nil || lease == nil {
		b.l.mu.Lock()
		w.claimed = false
		b.l.mu.Unlock()
		return true, err
	}
	b.l.mu.Lock()
	gone, lost := w.gone, w.left || w.retired
	if !gone {
		w.done <- lease
	}
	b.l.mu.Unlock()
	if gone && lost {
		return true, b.undoLostTake(r.ID, lease.Lease)
	}
	if gone {
		return true, b.dropTake(r.ID, lease.Lease)
	}
	return true, nil
}

// poll is a runner waiting for a round, and its token as it is now.
type poll struct {
	*waiter
	now runnerapi.Caller
}

// match picks the next round and its runner.
// It goes by request, in the queue's order, and takes the first one some
// waiting runner may take; one none may take holds up no other. Of the
// runners that may take it, it prefers the one whose upload was accepted
// on the request's latest round, then a personal runner (mayTake allows
// only its owner's), then the one waiting longest. It prefers only among
// runners polling now; hold allows for the one about to.
func match(queued []store.Request, polls []poll, m labelMap) (store.Request, *waiter) {
	for _, q := range queued {
		last := lastRunner(q)
		var best *waiter
		rank := 3
		for _, p := range polls {
			n := 2
			switch {
			case last != "" && p.now.TokenID == last:
				n = 0
			case p.now.EffectiveScope() == runnerapi.ScopePersonal:
				n = 1
			}
			if n < rank && mayTake(p.now, p.body.Leases, q, m) == nil {
				best, rank = p.waiter, n
			}
		}
		if best != nil {
			return q, best
		}
	}
	return store.Request{}, nil
}

// noteFreed notes which runners came off a lease since the loop's last
// step, whatever ended it: the gate, a question, a person. The runner
// learns it at its next heartbeat, and only then polls.
func (b *Builder) noteFreed(all []store.Request) {
	now := b.Now()
	b.l.mu.Lock()
	defer b.l.mu.Unlock()
	was := b.l.holding
	b.l.holding = map[string]bool{}
	for _, r := range all {
		if r.Lease != nil {
			b.l.holding[r.Lease.Token] = true
		}
		if r.State.Terminal() {
			delete(b.l.holds, r.ID)
		}
	}
	for _, w := range b.l.waiters {
		delete(was, w.c.TokenID) // it polls already
	}
	for id := range was {
		if s := b.l.runners[id]; s != nil && !b.l.holding[id] {
			s.freed = now
		}
	}
}

// hold says until when r waits, instead of going to w, for a personal
// runner of its owner's that just came off a round; zero
// when it doesn't. That runner is free, but polls only after its next
// heartbeat. Without this a pool runner, polling already, takes every
// second request of a person who files several, and spends API money.
//
// It is a preference only, so match's rules stand: a pool runner that did
// r's last round isn't held up. It is bounded: a heartbeat and HoldSlack
// from when the runner came off its round, or from when it was last heard
// if that is earlier, so a silent one holds up nothing. Each request gets
// one hold, whose end is never moved on. It is kept in memory: after a
// restart nothing is held.
func (b *Builder) hold(r store.Request, w *waiter, m labelMap) time.Time {
	if b.Tokens == nil || w.c.EffectiveScope() != runnerapi.ScopePool || w.c.TokenID == lastRunner(r) {
		return time.Time{}
	}
	tokens := b.Tokens.Callers() // the live ones; none if the file is broken
	now := b.Now()
	b.l.mu.Lock()
	defer b.l.mu.Unlock()
	var due time.Time // when the last of them should have polled
	for _, c := range tokens {
		s := b.l.runners[c.TokenID]
		if s == nil || s.freed.IsZero() || s.left || s.blocked != "" || s.budget != nil && s.budget.Exhausted {
			continue
		}
		if c.EffectiveScope() != runnerapi.ScopePersonal || mayTake(c, s.leases, r, m) != nil {
			continue
		}
		from := s.freed
		if s.seen.Before(from) {
			from = s.seen
		}
		if d := from.Add(b.Times.Heartbeat + HoldSlack); d.After(due) {
			due = d
		}
	}
	until, held := b.l.holds[r.ID]
	if !held || due.Before(until) {
		until = due
	}
	if !now.Before(until) {
		return time.Time{}
	}
	if !held {
		b.l.holds[r.ID] = until
	}
	return until
}

// personalPolls reports whether a personal runner that may take r waits for
// a round now; tokens are the live ones. b.l.mu is held.
func (b *Builder) personalPolls(tokens []runnerapi.Caller, r store.Request, m labelMap) bool {
	for _, w := range b.l.waiters {
		if w.gone || w.claimed {
			continue
		}
		for _, c := range tokens {
			if c.TokenID == w.c.TokenID && c.EffectiveScope() == runnerapi.ScopePersonal && mayTake(c, w.body.Leases, r, m) == nil {
				return true
			}
		}
	}
	return false
}

// lastRunner is the id of the token whose upload was accepted on r's
// latest round; "" when that round was cut, or ended without a tree.
func lastRunner(r store.Request) string {
	l := r.Latest()
	if l == nil || l.RunnerFailed != "" {
		return ""
	}
	return l.UploadToken
}

// mayTake says whether c's token may hold a lease on r for a take whose runner reads lease shape
// leases. It is the one place a match is decided: the loop's snapshot and
// startRound's check under the request's lock both call it, each with the
// token's labels and the map on main as they are then.
//
//   - First who may work it at all, by owner and scope: mayWork.
//   - Then the labels its round needs.
//     They come last, so they only ever narrow: no label and no map gives
//     a runner a request mayWork refuses. A broken map refuses every one.
func mayTake(c runnerapi.Caller, leases int, r store.Request, m labelMap) error {
	if err := mayWork(c, leases, r); err != nil {
		return err
	}
	if m.bad != "" {
		return fmt.Errorf("%s on main is broken: %s", system.LabelsFile, m.bad)
	}
	// Labels bind personal runners as they do pool ones.
	if no := lacks(c.Labels, m.need(r)); len(no) > 0 {
		return fmt.Errorf("%s needs a runner labelled %s, which %s isn't", r.ID, strings.Join(no, ", "), c.Name)
	}
	return nil
}

// mayWork is mayTake without the labels: whose requests c's token may work.
//
//   - A pool token (API-key only) takes anyone's request, except one a
//     person picked up, which waits for the picker's personal runners,
//     and a personal one, which waits for its requester's.
//   - A personal token takes its owner's own requests, and a shared one
//     its owner picked up, never a service's. And it takes only a request
//     whose every person-written word it would carry is its owner's:
//     every answer and every comment. A picked-up request is worked from
//     the picker's own words (Brief), its text and attachments left out.
//   - A token whose scope isn't allowed with its mode (pool with a
//     subscription) takes nothing.
func mayWork(c runnerapi.Caller, leases int, r store.Request) error {
	if !c.Auth.Valid() {
		return fmt.Errorf("unknown login mode %q", c.Auth)
	}
	switch c.EffectiveScope() {
	case runnerapi.ScopePool:
		if r.PickedBy != "" {
			return fmt.Errorf("%s was picked up by %q: only their personal runners work it", r.ID, r.PickedBy)
		}
		if r.Personal {
			return fmt.Errorf("%s is personal: only %q's own runners work it until they share it", r.ID, r.By)
		}
		return nil
	case runnerapi.ScopePersonal:
		return mayTakePersonal(c, leases, r)
	}
	return fmt.Errorf("the token %s takes nothing: a pool runner uses an API key, and %q isn't a scope for %s", c.Name, c.Scope, c.Auth)
}

func mayTakePersonal(c runnerapi.Caller, leases int, r store.Request) error {
	owner := c.Owner
	// A service's request is no person's own, whatever an owner is named:
	// keyed on the record's Service, not on the shape of By. Pickup
	// refuses one too; this holds whatever the record says.
	if r.Service != "" {
		return fmt.Errorf("a personal runner works only its owner's own requests: %s was filed by service %q", r.ID, r.Service)
	}
	// Nor is an instance's, before a person here picks it up: a stolen box can't spend anyone's
	// subscription.
	if r.FromInstance != "" && r.PickedBy == "" {
		return fmt.Errorf("a personal runner works only its owner's own requests: %s was filed on the instance %q", r.ID, r.FromInstance)
	}
	if owner == "" {
		return fmt.Errorf("a personal runner works only its owner's own requests: the token %s has no owner", c.Name)
	}
	switch {
	case r.PickedBy != "":
		if r.PickedBy != owner {
			return fmt.Errorf("a personal runner works only its owner's own requests: %s was picked up by %q, the token is %q's", r.ID, r.PickedBy, owner)
		}
		// A subscription runner checks by == owner itself, unless it
		// reads picked_by: an older one would refuse the lease, and five
		// such refusals fail the request.
		if c.Auth == runnerapi.AuthSubscription && leases < runnerapi.LeaseVersion {
			return fmt.Errorf("%s is picked up, and this runner reads no picked_by: update it", r.ID)
		}
	case r.By != owner:
		return fmt.Errorf("a personal runner works only its owner's own requests: %s is %q's, the token is %q's", r.ID, r.By, owner)
	}
	// no other person's words reach a personal round. All or nothing:
	// a request that carries any goes to a pool runner instead.
	for _, a := range r.Answers {
		if a.By != owner {
			return fmt.Errorf("%s carries an answer by %q, not the token's owner %q", r.ID, a.By, owner)
		}
	}
	for _, x := range r.Comments {
		if x.By != owner {
			return fmt.Errorf("%s carries a comment by %q, not the token's owner %q", r.ID, x.By, owner)
		}
	}
	return nil
}

// refusedLease is a lease mayTake refused under the request's lock.
type refusedLease struct{ err error }

func (e *refusedLease) Error() string { return e.err.Error() }

// sortQueue orders queued requests as pick() does: re-entries first, then
// new ones, oldest first.
func sortQueue(q []store.Request) {
	sort.SliceStable(q, func(i, j int) bool {
		ri, rj := len(q[i].Rounds) > 0, len(q[j].Rounds) > 0
		if ri != rj {
			return ri
		}
		if !q[i].UpdatedAt.Equal(q[j].UpdatedAt) {
			return q[i].UpdatedAt.Before(q[j].UpdatedAt)
		}
		return q[i].ID < q[j].ID
	})
}

func (b *Builder) leaseAnswer(r store.Request, l *store.Lease, kind store.RoundKind) *runnerapi.Lease {
	a := &runnerapi.Lease{Lease: l.ID, Request: r.ID, Round: l.Round, Kind: string(kind),
		TimeoutS: int(b.Timeout / time.Second), ExpiresAt: l.ExpiresAt, Deadline: l.Deadline,
		HeartbeatS: max(1, int(b.Times.Heartbeat/time.Second)), BudgetLeftUSD: max(0, b.capLeft(r)),
		NautVersion: b.NautVersion, Limits: runnerapi.DefaultLimits()}
	if openDrawing(&r) != nil {
		a.BudgetLeftUSD = max(0, b.drawingBudget(r))
	}
	if l.Auth == string(runnerapi.AuthSubscription) {
		// Only here: a runner from before these fields reads job.json
		// strictly, and none of those holds a subscription token.
		a.By, a.Owner = r.By, l.Owner
		if l.Leases >= runnerapi.LeaseVersion {
			// Only to a runner that reads them.
			a.Scope, a.PickedBy = runnerapi.Scope(l.Scope), r.PickedBy
		}
	}
	return a
}

// startRound is what round() did before the adapter ran: the
// request's cap, queued → working with the round appended and the lease
// saved in one compare-and-set, the base; then the round's dir and its
// context.tar. A nil lease with no error: the request moved on, or failed.
func (b *Builder) startRound(ctx context.Context, r store.Request, w *waiter) (*runnerapi.Lease, error) {
	kind := r.NextRound
	if kind == "" {
		kind = store.RoundFirst
	}
	head, err := b.WS.Head(ctx)
	if err != nil {
		return nil, err
	}
	// Read again at the head the round starts from: this is the read that
	// decides.
	labels, err := b.labelsOn(ctx, head)
	if err != nil {
		return nil, err
	}
	now := b.Now().UTC()
	leaseID := newLeaseID()
	id := r.ID
	var conflict, oldBase, oldCommit string
	b.l.mu.Lock()
	b.l.unheard[leaseID] = true // before the lease is saved: a take can find it at once
	b.l.mu.Unlock()
	r, err = b.Store.Transition(id, store.Working, store.From(store.Queued, func(x *store.Request) error {
		if !needsAgent(*x) {
			return &store.WrongStateError{State: x.Shown(), Why: "its next round is Reef's"}
		}
		// Checked again under the request's lock: a lease that breaks the owner rules
		// is never made, nor one for a token revoked during the poll, or
		// that lacks a label the round needs by now.
		c, live := b.current(w.c)
		if !live {
			return &refusedLease{fmt.Errorf("the token %s was revoked during the poll", w.c.Name)}
		}
		if err := mayTake(c, w.body.Leases, *x, labels); err != nil {
			return &refusedLease{err}
		}
		conflict, oldBase, oldCommit = x.Conflict, x.Base, lastCommit(*x)
		if x.ConflictBase != "" {
			oldBase = x.ConflictBase
		}
		prevBase := x.Base
		if x.Base == "" || kind == store.RoundRebase {
			x.Base = head
		}
		x.Branch = "req/" + x.ID
		x.NextRound = ""
		n := x.NextN()
		x.Rounds = append(x.Rounds, store.Round{N: n, Kind: kind, Agent: w.body.Runner.Agent, Model: w.body.Runner.Model,
			Runner: w.c.Name, StartedAt: now, Lease: leaseID})
		x.Lease = &store.Lease{ID: leaseID, Token: w.c.TokenID, Runner: w.c.Name, Owner: w.c.Owner, Auth: string(w.c.Auth),
			Scope: string(w.c.EffectiveScope()), Leases: w.body.Leases, Reef: w.body.Runner.Version, Process: w.body.Process, Round: n,
			TakenAt: now, SeenAt: now, ExpiresAt: now.Add(b.Times.TTL), Deadline: now.Add(b.Timeout + b.Times.Slack),
			PrevBase: prevBase}
		return nil
	}))
	if err != nil {
		b.l.mu.Lock()
		delete(b.l.unheard, leaseID)
		b.l.mu.Unlock()
		var wrong *store.WrongStateError
		if errors.As(err, &wrong) {
			return nil, nil // withdrawn meanwhile
		}
		var refused *refusedLease
		if errors.As(err, &refused) {
			b.Logf("builder: %s: lease refused: %v", id, refused.err)
			return nil, nil
		}
		return nil, err
	}
	b.l.mu.Lock()
	b.l.index[leaseID] = r.ID
	b.l.holder[leaseID] = w.c.TokenID
	b.l.seen[leaseID] = now
	b.l.mu.Unlock()
	prevDiff := ""
	if conflict != "" && oldCommit != "" {
		if d, err := b.WS.Diff(ctx, oldBase, oldCommit); err == nil {
			prevDiff = joinDiffs(d)
		}
	}
	l := b.leaseAnswer(r, r.Lease, kind)
	if err := b.writeRound(ctx, r, tip(r), conflict, prevDiff, l); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, b.failRound(r.ID, err)
	}
	return l, nil
}

// failRound ends a request whose round dir couldn't be written: "export
// failed", as the builder's export did.
func (b *Builder) failRound(id string, err error) error {
	if r, gerr := b.Store.Get(id); gerr == nil && openDrawing(&r) != nil {
		b.Logf("builder: %s: writing the files of the round for the drawing: %v", id, err)
		return b.dropDrawing(id, store.DrawingReef)
	}
	_, terr := b.Store.Transition(id, store.Failed, store.From(store.Working, func(x *store.Request) error {
		x.FailedReason = "export failed"
		return nil
	}))
	b.Logf("builder: %s: writing the round's files: %v", id, err)
	return errors.Join(err, terr)
}

func (b *Builder) roundDir(id string, n int) string {
	return filepath.Join(b.State, "agent", id, strconv.Itoa(n))
}

// writeRound writes the round's dir, <state>/agent/<id>/<n>/: the
// export, reef/ (context.md, naut's guide and pages, and the attachments), brief.md, job.json,
// and context.tar built from them, written to a temp file, fsynced and
// renamed, so that it existing means it is complete. Only the latest
// round's dir is kept.
func (b *Builder) writeRound(ctx context.Context, r store.Request, parent, conflict, prevDiff string, l *runnerapi.Lease) error {
	work := filepath.Join(b.State, "agent", r.ID)
	if err := os.RemoveAll(work); err != nil {
		return err
	}
	dir := b.roundDir(r.ID, l.Round)
	export := filepath.Join(dir, "export")
	cdir := filepath.Join(dir, "reef")
	for _, d := range []string{export, filepath.Join(cdir, "attachments")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	if err := b.WS.Export(ctx, parent, export); err != nil {
		return err
	}
	if err := b.copyAttachments(r, filepath.Join(cdir, "attachments")); err != nil {
		return err
	}
	if b.ContextBuilder != nil {
		if err := b.ContextBuilder.Build(ctx, forRound(r), export, cdir); err != nil {
			return err
		}
	}
	if b.Guide != "" {
		if err := os.WriteFile(filepath.Join(cdir, path.Base(GuideFile)), []byte(b.Guide), 0o600); err != nil {
			return err
		}
	}
	for p, page := range map[string]string{FunctionsFile: nautdocs.Functions, AlarmsFile: nautdocs.Alarms} {
		if err := os.WriteFile(filepath.Join(cdir, path.Base(p)), []byte(page), 0o600); err != nil {
			return err
		}
	}
	check := b.giveCheck(ctx, r, parent, export, filepath.Join(cdir, runnerapi.CheckFile))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	plan, err := b.offersPlan(ctx, r, conflict)
	if err != nil {
		return err
	}
	values, err := b.keptValues(ctx, r)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		b.Logf("builder: %s: the brief is without the values that a person set: %v", r.ID, err)
	}
	brief := Brief(r, *r.Latest(), conflict, prevDiff, b.Guide != "", check, plan, b.LinksOff == "", values...)
	sum := sha256.Sum256([]byte(brief))
	job := runnerapi.Job{Lease: *l, BriefSHA256: hex.EncodeToString(sum[:])}
	jb, err := json.MarshalIndent(job, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "brief.md"), []byte(brief), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), jb, 0o600); err != nil {
		return err
	}
	return writeContextTar(dir)
}

// Recover's first pass: before any runner call
// is served, upload dirs a crash left are removed, every saved lease gets a
// fresh TTL and its deadline moves on by the downtime, and a lease whose
// round dir or context.tar is missing (the crash came before the take
// answered) is dropped as Reef's own failure. Then runner calls are
// served.
func (b *Builder) recoverLeases() error {
	b.init()
	all, err := b.Store.List()
	if err != nil {
		return err
	}
	stale, _ := filepath.Glob(filepath.Join(b.State, "agent", "*", "*", "upload-*"))
	for _, p := range stale {
		os.RemoveAll(p)
	}
	tmps, _ := filepath.Glob(filepath.Join(b.State, "agent", "*", "*", ".tmp-*"))
	for _, p := range tmps {
		os.RemoveAll(p)
	}
	now := b.Now().UTC()
	for _, r := range all {
		for _, x := range r.Rounds {
			if x.Lease != "" {
				b.l.mu.Lock()
				b.l.index[x.Lease] = r.ID
				b.l.mu.Unlock()
			}
		}
		if r.State.Terminal() {
			b.endFiles(r.ID)
		}
		if r.Lease == nil {
			continue
		}
		l := *r.Lease
		b.l.mu.Lock()
		b.l.index[l.ID] = r.ID
		b.l.holder[l.ID] = l.Token
		b.l.mu.Unlock()
		latest := r.Latest()
		if r.State == store.Working && latest != nil && latest.N == l.Round && !endSaved(latest) {
			if _, err := os.Stat(filepath.Join(b.roundDir(r.ID, l.Round), "context.tar")); err != nil {
				if err := b.dropTake(r.ID, l.ID); err != nil {
					b.Logf("builder: recover %s: %v", r.ID, err)
				}
				continue
			}
		}
		down := now.Sub(l.SeenAt)
		_, err := b.Store.Update(r.ID, func(x *store.Request) error {
			if x.Lease == nil || x.Lease.ID != l.ID {
				return errNoChange
			}
			x.Lease.ExpiresAt = now.Add(b.Times.TTL)
			if !x.Lease.Deadline.IsZero() && down > 0 {
				x.Lease.Deadline = x.Lease.Deadline.Add(down)
			}
			x.Lease.SeenAt = now
			return nil
		})
		if err != nil && !errors.Is(err, errNoChange) {
			b.Logf("builder: recover %s: %v", r.ID, err)
		}
	}
	b.l.mu.Lock()
	b.l.ready = true
	b.l.mu.Unlock()
	return nil
}

// sweep ends every lease that lapsed, passed its deadline, or whose token
// was revoked. It returns when the next lease would lapse.
func (b *Builder) sweep(all []store.Request) time.Time {
	now := b.Now()
	tokensOK := b.Tokens != nil && b.Tokens.Check() == nil
	var next time.Time
	for _, r := range all {
		if r.Lease == nil {
			continue
		}
		l := r.Lease
		why, gone := b.lapse(l, now)
		if !gone && tokensOK && !b.Tokens.Live(l.Token) {
			why, gone = runnerapi.ReasonRevoked, true
		}
		if gone {
			if err := b.endLease(r.ID, l.ID, why, nil); err != nil {
				b.Logf("builder: %s: ending lease: %v", r.ID, err)
			}
			continue
		}
		for _, t := range []time.Time{b.expiry(l), l.Deadline} {
			if !t.IsZero() && (next.IsZero() || t.Before(next)) {
				next = t
			}
		}
	}
	return next
}

// Heartbeat keeps a lease and says what is next.
func (b *Builder) Heartbeat(ctx context.Context, c runnerapi.Caller, lease string, body runnerapi.HeartbeatBody) (runnerapi.HeartbeatAnswer, error) {
	b.init()
	if c.Auth == runnerapi.AuthSubscription {
		// Subscription mode has no day's budget: one sent is
		// ignored, not refused, since a refused heartbeat ends the lease.
		body.Budget = nil
	}
	r, ok, err := b.find(lease)
	if err == nil && !ok && b.isReady() {
		b.l.mu.Lock()
		_, cut := b.l.cut[lease]
		holder := b.l.holder[lease]
		b.l.mu.Unlock()
		if holder == c.TokenID && !cut {
			// It ended with the request moving on (questions, review,
			// failed): the lease is over, take again. Only its own
			// token learns that; any other caller, and a
			// lease from before a restart, gets held()'s 410.
			b.noteRunner(c, nil, body.Budget)
			return runnerapi.HeartbeatAnswer{Round: body.Round, Status: runnerapi.StatusEnded}, nil
		}
	}
	r, err = b.held(c, lease)
	if err != nil {
		return runnerapi.HeartbeatAnswer{}, err
	}
	b.noteRunner(c, nil, body.Budget)
	now := b.Now().UTC()
	b.l.mu.Lock()
	b.l.seen[lease] = now
	b.l.mu.Unlock()
	l := r.Lease
	if now.Sub(l.SeenAt) >= runnerapi.SeenEvery {
		b.Store.Update(r.ID, func(x *store.Request) error {
			if x.Lease == nil || x.Lease.ID != lease {
				return errNoChange
			}
			x.Lease.SeenAt, x.Lease.ExpiresAt = now, now.Add(b.Times.TTL)
			return nil
		})
	}
	a := runnerapi.HeartbeatAnswer{ExpiresAt: now.Add(b.Times.TTL), Deadline: l.Deadline, Round: l.Round}
	if a.Deadline.IsZero() {
		// The round's end is saved, so its deadline stopped: the
		// lease's expiry is its only bound now, never a zero time.
		a.Deadline = a.ExpiresAt
	}
	latest := r.Latest()
	switch {
	case body.Round == l.Round && r.State == store.Working && !endSaved(latest):
		a.Status = runnerapi.StatusWorking
	case body.Round == l.Round && r.State == store.Working && latest.RunnerFailed != "":
		a.Status = runnerapi.StatusEnded
	case body.Round == l.Round:
		a.Status = runnerapi.StatusGating
	case body.Round == l.Round-1:
		// A gate-fix round on this lease: next-round once its
		// context.tar is complete, gating until then.
		a.Status = runnerapi.StatusGating
		if _, err := os.Stat(filepath.Join(b.roundDir(r.ID, l.Round), "context.tar")); err == nil {
			a.Status = runnerapi.StatusNextRound
		}
	default:
		return runnerapi.HeartbeatAnswer{}, apiErr(runnerapi.CodeStaleRound, "round %d isn't the lease's round %d", body.Round, l.Round)
	}
	return a, nil
}

// Release gives a lease back: a lapse at once, cut released.
func (b *Builder) Release(ctx context.Context, c runnerapi.Caller, lease string, body runnerapi.ReleaseBody) error {
	b.init()
	b.l.mu.Lock()
	if s := b.l.runners[c.TokenID]; s != nil {
		s.left = true // also when the lease is already over
	}
	b.l.mu.Unlock()
	r, err := b.held(c, lease)
	if err != nil {
		var e *runnerapi.Error
		if errors.As(err, &e) && e.Code == runnerapi.CodeLeaseLost {
			return nil // already over
		}
		return err
	}
	started := body.Started && body.Round == r.Lease.Round
	b.Logf("builder: %s: %s released round %d (started %v): %s", r.ID, c.Name, body.Round, started, cleanText(body.Reason, runnerapi.ReleaseReasonMax, false))
	return b.endLease(r.ID, lease, runnerapi.ReasonReleased, &started)
}

// Context serves round n's stored context.tar, as is. The first
// fetch is when the agent may start: a cut after it counts.
func (b *Builder) Context(ctx context.Context, c runnerapi.Caller, lease string, n int) (runnerapi.ContextFile, error) {
	b.init()
	r, err := b.held(c, lease)
	if err != nil {
		return runnerapi.ContextFile{}, err
	}
	if n != r.Lease.Round || endSaved(r.Latest()) {
		return runnerapi.ContextFile{}, apiErr(runnerapi.CodeStaleRound, "round %d isn't the lease's current round", n)
	}
	f, err := os.Open(filepath.Join(b.roundDir(r.ID, n), "context.tar"))
	if err != nil {
		return runnerapi.ContextFile{}, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return runnerapi.ContextFile{}, err
	}
	if r.Lease.ContextFetched == nil {
		now := b.Now().UTC()
		_, err := b.Store.Update(r.ID, func(x *store.Request) error {
			if x.Lease == nil || x.Lease.ID != lease || x.Lease.Round != n {
				return errNoChange
			}
			if x.Lease.ContextFetched == nil {
				x.Lease.ContextFetched = &now
			}
			return nil
		})
		if errors.Is(err, errNoChange) {
			err = lost(runnerapi.ReasonLapsed) // it ended since held looked
		}
		if err != nil {
			f.Close()
			return runnerapi.ContextFile{}, err
		}
	}
	return runnerapi.ContextFile{ReadSeekCloser: f, Size: fi.Size()}, nil
}

// Events takes the agent's events for round n: capped per round,
// text cut, a skewed time replaced, and cost saved as the round's running
// total (only ever raised). The sink (Service.Event) redacts keys and
// cleans the text of every event and note before the panel sees it.
func (b *Builder) Events(ctx context.Context, c runnerapi.Caller, lease string, n int, evs []runnerapi.Event) error {
	b.init()
	r, err := b.held(c, lease)
	if err != nil {
		return err
	}
	if n != r.Lease.Round || endSaved(r.Latest()) {
		return apiErr(runnerapi.CodeStaleRound, "round %d isn't the lease's current round", n)
	}
	key := r.ID + "/" + strconv.Itoa(n)
	now := b.Now().UTC()
	for _, e := range evs {
		b.l.mu.Lock()
		take := b.l.events[key] < runnerapi.EventsRoundMax
		if take {
			b.l.events[key]++
		} else {
			b.l.dropped[key]++
		}
		b.l.mu.Unlock()
		if !take {
			continue
		}
		at := e.At
		if d := at.Sub(now); d > runnerapi.EventSkew || d < -runnerapi.EventSkew {
			at = now
		}
		text := runnerapi.CutText(e.Text, runnerapi.EventTextMax)
		if e.Kind == runnerapi.EventCost {
			micro, ok := runnerapi.ParseCost(text)
			if !ok {
				continue
			}
			b.saveCost(r.ID, n, micro)
			text = strconv.FormatInt(micro, 10)
		}
		if b.Sink != nil {
			b.Sink.Event(r.ID, n, Event{At: at, Kind: e.Kind, Text: text})
		}
	}
	return nil
}

// Event is one of the agent's events, for the panel.
type Event struct {
	At   time.Time
	Kind string // runnerapi.Event*
	Text string // a cost event's text is integer micro-dollars
}

// freeSpace is the free bytes on the file system holding dir.
func freeSpace(dir string) (int64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return 0, err
	}
	return int64(s.Bavail) * int64(s.Bsize), nil
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// idleReader reads an upload's body until end, and gives up on one that
// sends nothing for idle: a link that went silent is no cut connection, and
// nothing else would tell.
type idleReader struct {
	r    io.Reader
	set  func(time.Time) error
	now  func() time.Time
	idle time.Duration
	end  time.Time // zero: none
}

func (i *idleReader) Read(p []byte) (int, error) {
	d := i.now().Add(i.idle)
	if !i.end.IsZero() && i.end.Before(d) {
		d = i.end
	}
	i.set(d)
	n, err := i.r.Read(p)
	if err == io.EOF {
		// The body is in. The server reads on for the next request, and a
		// read that ends early there would cancel this one.
		i.set(i.end)
	}
	return n, err
}

// untilIdle is body's reader with both bounds, where the connection can
// take one.
func (b *Builder) untilIdle(body runnerapi.UploadBody, end time.Time) io.Reader {
	if body.SetDeadline == nil {
		return body.R
	}
	return &idleReader{r: body.R, set: body.SetDeadline, now: b.Now, idle: b.Times.UploadIdle, end: end}
}

// Upload takes round n's tree and result.
func (b *Builder) Upload(ctx context.Context, c runnerapi.Caller, lease string, n int, body runnerapi.UploadBody) (runnerapi.UploadAnswer, error) {
	b.init()
	if !b.isReady() {
		return runnerapi.UploadAnswer{}, errStarting
	}
	// A retry of an upload whose end is saved, from the token that sent
	// it: checked before the lease, so a runner whose answer was lost
	// learns the outcome after its lease ended. Only it reads the body.
	if a, err, done := b.retried(c, lease, n, body); done {
		return a, err
	}
	r, err := b.held(c, lease)
	if err != nil {
		return runnerapi.UploadAnswer{}, err
	}
	if n != r.Lease.Round || n != r.Latest().N {
		return runnerapi.UploadAnswer{}, apiErr(runnerapi.CodeStaleRound, "round %d isn't the lease's current round", n)
	}
	if r.State != store.Working || endSaved(r.Latest()) {
		return runnerapi.UploadAnswer{}, apiErr(runnerapi.CodeAlreadyUploaded, "round %d's end is saved", n)
	}
	b.l.mu.Lock()
	if b.l.uploading[lease] {
		b.l.mu.Unlock()
		return runnerapi.UploadAnswer{}, apiErr(runnerapi.CodeUploadInProgress, "an upload for this lease is running")
	}
	b.l.uploading[lease] = true
	b.l.mu.Unlock()
	defer func() {
		b.l.mu.Lock()
		delete(b.l.uploading, lease)
		b.l.mu.Unlock()
	}()
	start := b.Now()
	rd := b.roundDir(r.ID, n)
	free := func() (int64, error) { return b.FreeSpace(rd) }
	if f, err := free(); err != nil {
		return runnerapi.UploadAnswer{}, err
	} else if f < b.MinFree {
		b.moveDeadline(r.ID, lease, b.Now().Sub(start))
		return runnerapi.UploadAnswer{}, apiErr(runnerapi.CodeNoSpace, "Reef's disk is nearly full")
	}
	body.R = b.untilIdle(body, r.Lease.Deadline)
	dir := filepath.Join(rd, "upload-"+randHex(8))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return runnerapi.UploadAnswer{}, err
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(dir)
		}
	}()
	u, err := treetar.Unpack(body.R, dir, treetar.Options{Limits: runnerapi.DefaultLimits(), Gzip: body.Gzip, Free: free, MinFree: b.MinFree})
	if err != nil {
		var te *treetar.Error
		if !errors.As(err, &te) {
			return runnerapi.UploadAnswer{}, err
		}
		switch te.Code {
		case runnerapi.CodeNoSpace:
			b.moveDeadline(r.ID, lease, b.Now().Sub(start))
			return runnerapi.UploadAnswer{}, apiErr(te.Code, "%s", te.Detail)
		case runnerapi.CodeIncomplete:
			return runnerapi.UploadAnswer{}, apiErr(te.Code, "%s", te.Detail)
		}
		// bad_upload, too_large: the round ends without a tree.
		return runnerapi.UploadAnswer{}, b.endWithout(c, r.ID, lease, n, "", nil, te.Code,
			fmt.Sprintf("round %d's upload was refused: %s", n, te.Detail))
	}
	res := u.Result
	if res.Auth != c.Auth {
		return runnerapi.UploadAnswer{}, b.endWithout(c, r.ID, lease, n, u.SHA256, nil, runnerapi.CodeValidation,
			fmt.Sprintf("round %d's upload was refused: result.json's auth %q isn't the token's", n, res.Auth))
	}
	if res.Error != "" {
		return runnerapi.UploadAnswer{}, b.endWithout(c, r.ID, lease, n, u.SHA256, &res, runnerapi.CodeBadUpload,
			"the agent failed to run (runner says: "+cleanText(redact(res.Error), runnerapi.ErrorMax, false)+")")
	}
	refused := make([]Refusal, 0, len(u.Refused)+len(res.Unsent))
	for _, x := range u.Refused {
		refused = append(refused, Refusal{Path: x.Path, Why: "the upload refused it: " + x.Why})
	}
	for _, x := range res.Unsent {
		refused = append(refused, Refusal{Path: x.Path, Why: "the runner didn't send it (runner says: " + string(x.Why) + ")"})
	}
	rb, err := json.Marshal(refused)
	if err != nil {
		return runnerapi.UploadAnswer{}, err
	}
	if err := writeSynced(filepath.Join(rd, ".tmp-refused.json"), rb); err != nil {
		return runnerapi.UploadAnswer{}, err
	}
	defer os.Remove(filepath.Join(rd, ".tmp-refused.json"))
	now := b.Now().UTC()
	final := ParseFinal(redact(res.Final))
	_, err = b.Store.Update(r.ID, func(x *store.Request) error {
		if err := b.stillHeld(x, c, lease, n); err != nil {
			return err
		}
		tree := filepath.Join(rd, "tree")
		if err := os.RemoveAll(tree); err != nil {
			return err
		}
		if err := os.Rename(dir, tree); err != nil {
			return err
		}
		keep = true
		if err := os.Rename(filepath.Join(rd, ".tmp-refused.json"), filepath.Join(rd, "refused.json")); err != nil {
			return err
		}
		if err := syncDir(rd); err != nil {
			return err
		}
		l := x.Latest()
		l.EndedAt = &now
		l.Agent, l.Model = res.Agent, res.Model
		l.CostUSD = max(l.CostUSD, res.Cost())
		l.Turns, l.ExitCode = res.Turns, res.ExitCode
		l.OverBudget = res.OverBudget
		l.Minutes = float64(int(now.Sub(l.StartedAt).Minutes()*10+0.5)) / 10
		l.Final = final
		l.UploadSHA256, l.UploadToken = u.SHA256, c.TokenID
		switch {
		case x.Lease.ContextFetched != nil && now.After(x.Lease.ContextFetched.Add(b.Timeout+runnerapi.TimedOutSlack)):
			l.TimedOut, l.TimedOutBy = true, "reef"
		case res.TimedOut:
			l.TimedOut, l.TimedOutBy = true, "runner"
		}
		x.Lease.Deadline = time.Time{} // the gate's time doesn't count
		x.Interrupted, x.UncountedCuts, x.UndoneTakes, x.LastCut = 0, 0, 0, nil
		// Conflict and ConflictBase stay until a round commits (toGating):
		// a round that only asks questions hasn't resolved anything, and
		// the kept commit is still built on ConflictBase.
		return nil
	})
	if err != nil {
		var e *runnerapi.Error
		if errors.As(err, &e) {
			return runnerapi.UploadAnswer{}, err
		}
		return runnerapi.UploadAnswer{}, err
	}
	b.roundNotes(r.ID, n, res.Notes)
	b.Wake()
	return runnerapi.UploadAnswer{Status: runnerapi.UploadAccepted}, nil
}

// stillHeld is the upload's check that decides, run again under the
// request's lock: the token isn't revoked, the request
// is in working, the lease and its runner match, the lease is live, n is
// the latest round, and no end is saved.
func (b *Builder) stillHeld(x *store.Request, c runnerapi.Caller, lease string, n int) error {
	if b.Tokens != nil && b.Tokens.Check() == nil && !b.Tokens.Live(c.TokenID) {
		return lost(runnerapi.ReasonRevoked)
	}
	if x.State != store.Working || x.Lease == nil || x.Lease.ID != lease || x.Lease.Token != c.TokenID {
		return lost(runnerapi.ReasonLapsed)
	}
	if why, gone := b.lapse(x.Lease, b.Now()); gone {
		return lost(why)
	}
	l := x.Latest()
	if l == nil || l.N != n || x.Lease.Round != n || endSaved(l) {
		return lost(runnerapi.ReasonLapsed)
	}
	return nil
}

// endWithout ends round n without a tree: the
// loop then sends the request to review on its last gated commit, flagged
// runner-failed, or fails it. The answer says the round ended. res is the
// runner's result when it said the agent failed: its figures are kept.
func (b *Builder) endWithout(c runnerapi.Caller, id, lease string, n int, sum string, res *runnerapi.Result, code, why string) error {
	now := b.Now().UTC()
	_, err := b.Store.Update(id, func(x *store.Request) error {
		if err := b.stillHeld(x, c, lease, n); err != nil {
			return err
		}
		l := x.Latest()
		l.EndedAt = &now
		l.RunnerFailed = why
		l.UploadSHA256, l.UploadToken = sum, c.TokenID
		l.Minutes = float64(int(now.Sub(l.StartedAt).Minutes()*10+0.5)) / 10
		if res != nil {
			l.Agent, l.Model = res.Agent, res.Model
			l.CostUSD = max(l.CostUSD, res.Cost())
			l.Turns, l.ExitCode = res.Turns, res.ExitCode
		}
		x.Lease.Deadline = time.Time{}
		return nil
	})
	if err != nil {
		return err
	}
	b.forgetEvents(id, n)
	b.Wake()
	return &runnerapi.Error{Code: code, Message: why, Detail: why, RoundEnded: true}
}

// retried answers a retry of an upload whose end is saved: from the
// token that sent it, the body is read and hashed (capped, written
// nowhere) and answered accepted if it matches; done is false when the
// rule doesn't apply.
// RetryReadMax bounds how long a retried upload's body is read for.
const RetryReadMax = 5 * time.Minute

func (b *Builder) retried(c runnerapi.Caller, lease string, n int, body runnerapi.UploadBody) (runnerapi.UploadAnswer, error, bool) {
	b.l.mu.Lock()
	id, ok := b.l.index[lease]
	b.l.mu.Unlock()
	if !ok {
		return runnerapi.UploadAnswer{}, nil, false
	}
	r, err := b.Store.Get(id)
	if err != nil {
		return runnerapi.UploadAnswer{}, nil, false
	}
	var x *store.Round
	for i := range r.Rounds {
		if r.Rounds[i].Lease == lease && r.Rounds[i].N == n {
			x = &r.Rounds[i]
		}
	}
	if x == nil || !endSaved(x) || x.UploadToken == "" {
		return runnerapi.UploadAnswer{}, nil, false
	}
	if x.UploadToken != c.TokenID {
		return runnerapi.UploadAnswer{}, lost(runnerapi.ReasonSuperseded), true
	}
	if x.UploadSHA256 == "" {
		// No body was kept to compare against: no read.
		return runnerapi.UploadAnswer{}, apiErr(runnerapi.CodeAlreadyUploaded, "round %d's end is saved", n), true
	}
	// One retry stream per lease, under a bound of its own: the lease's
	// deadline is gone with the saved end.
	key := "retry/" + lease
	b.l.mu.Lock()
	if b.l.uploading[key] {
		b.l.mu.Unlock()
		return runnerapi.UploadAnswer{}, apiErr(runnerapi.CodeUploadInProgress, "an upload for this lease is running"), true
	}
	b.l.uploading[key] = true
	b.l.mu.Unlock()
	defer func() {
		b.l.mu.Lock()
		delete(b.l.uploading, key)
		b.l.mu.Unlock()
	}()
	body.R = b.untilIdle(body, b.Now().Add(RetryReadMax))
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(body.R, runnerapi.StreamMax+1)); err != nil {
		return runnerapi.UploadAnswer{}, apiErr(runnerapi.CodeIncomplete, "the body was cut off"), true
	}
	if x.UploadSHA256 != "" && hex.EncodeToString(h.Sum(nil)) == x.UploadSHA256 {
		if x.RunnerFailed != "" {
			return runnerapi.UploadAnswer{}, &runnerapi.Error{Code: runnerapi.CodeBadUpload, Message: x.RunnerFailed,
				Detail: x.RunnerFailed, RoundEnded: true}, true
		}
		return runnerapi.UploadAnswer{Status: runnerapi.UploadAccepted}, nil, true
	}
	return runnerapi.UploadAnswer{}, apiErr(runnerapi.CodeAlreadyUploaded, "round %d's end is saved", n), true
}

// moveDeadline moves a lease's deadline on by d: time lost to Reef's own
// fault (no space) never counts against the round.
func (b *Builder) moveDeadline(id, lease string, d time.Duration) {
	b.Store.Update(id, func(x *store.Request) error {
		if x.Lease == nil || x.Lease.ID != lease || x.Lease.Deadline.IsZero() {
			return errNoChange
		}
		x.Lease.Deadline = x.Lease.Deadline.Add(d)
		return nil
	})
}

// roundNotes publishes a round's notes (the runner's cut streams and the
// proxy's refusals), and how many events were dropped, to the panel.
func (b *Builder) roundNotes(id string, n int, notes []string) {
	d := b.forgetEvents(id, n)
	if b.Sink == nil {
		return
	}
	now := b.Now().UTC()
	for _, s := range notes {
		b.Sink.Event(id, n, Event{At: now, Kind: runnerapi.EventNote, Text: s})
	}
	if d > 0 {
		b.Sink.Event(id, n, Event{At: now, Kind: runnerapi.EventNote, Text: fmt.Sprintf("%d events dropped (over %d this round)", d, runnerapi.EventsRoundMax)})
	}
}

// forgetEvents ends round n's event counts, whatever way the round ended
// and returns how many events it dropped.
func (b *Builder) forgetEvents(id string, n int) int {
	key := id + "/" + strconv.Itoa(n)
	b.l.mu.Lock()
	defer b.l.mu.Unlock()
	d := b.l.dropped[key]
	delete(b.l.dropped, key)
	delete(b.l.events, key)
	return d
}

// readRefused reads a round's refused.json. A missing file reads as no
// upload: the round runs again rather than reading as deletions.
func readRefused(rd string) ([]Refusal, error) {
	b, err := os.ReadFile(filepath.Join(rd, "refused.json"))
	if err != nil {
		return nil, err
	}
	var out []Refusal
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// twoProgramsShown is how long /instance shows that two programs used one
// token.
const twoProgramsShown = 10 * time.Minute

// Runners is GET /instance's runners[]: from the runners' takes and
// heartbeats, and the leases held now. Everything but name, auth and
// blocked is runner says.
func (b *Builder) Runners() []api.RunnerStatus {
	b.linit()
	all, _ := b.Store.List()
	held := map[string]*api.RunnerLease{}
	for _, r := range all {
		if r.Lease != nil {
			held[r.Lease.Token] = &api.RunnerLease{Request: r.ID, Round: r.Lease.Round}
		}
	}
	now := b.Now()
	b.l.mu.Lock()
	defer b.l.mu.Unlock()
	out := []api.RunnerStatus{}
	for id, s := range b.l.runners {
		x := api.RunnerStatus{Name: s.name, Auth: string(s.auth), Agent: s.info.Agent, Model: s.info.Model,
			Version: s.info.Version, Kernel: s.info.Kernel, SeenAt: s.seen.UTC(), Polling: now.Sub(s.polled) < b.Times.TTL,
			Blocked: s.blocked, Lease: held[id],
			TwoPrograms: !s.swapped.IsZero() && now.Sub(s.swapped) < twoProgramsShown}
		if s.budget != nil {
			bb := *s.budget
			x.Budget = &bb
		}
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func writeSynced(p string, data []byte) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
