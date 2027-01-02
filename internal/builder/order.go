package builder

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/runnerapi"
	"github.com/joyautomation/reef/internal/store"
)

// A revert goes first: before every approval, and before any other request's gate
// run, also one that has started. pick and the watcher beside a gate run both ask
// revertFirst, so a run is only stopped for a revert that pick then waits for.

// revertFirst is the revert that is under way or next, nil when there is none: one
// on its way to the plant, then one half done, then the oldest that is queued. One
// that waits for the remote (its CI, its push of main) counts too: a gate run started
// meanwhile would hold up the read of the answer. An approved one goes past a request
// that waits for CI (goesPast), but one behind a merged request whose push of main is pending
// doesn't: that wait has no limit, and checks go on during it.
//
// A revert that waits for a remote in trouble is passed over until its next try is due:
// that wait has no limit either. When it is due it is first again. One that is on the plant
// already and only owes its push is passed over always: the bad change is undone. Not so
// while it is to go there once more.
func (b *Builder) revertFirst(all []store.Request) *store.Request {
	return b.firstRevert(all, func(r store.Request) bool { return b.waitsForRemote(r) && b.pushWaits(r) })
}

// firstRevert is revertFirst without the reverts that wait.
func (b *Builder) firstRevert(all []store.Request, waits func(store.Request) bool) *store.Request {
	pushing := false // a merged request holds main
	parked := false  // a revert that waits does
	for _, r := range all {
		if b.Remote != nil && holdsMain(r) {
			pushing = pushing || r.State == store.Applying
			parked = parked || r.State != store.Applying && waits(r)
		}
	}
	var first *store.Request
	best := 0
	for i, r := range all {
		if r.RevertOf == "" || waits(r) || r.Ahead() && !r.AppliesAgain() {
			continue
		}
		if r.State == store.Approved && behindRollout(all, r) != nil {
			continue // that wait has no limit, and other checks go on during it
		}
		rank := 0
		switch r.State {
		case store.Applying:
			rank = 1
		case store.Approved:
			switch {
			case pushing || parked && !r.GoesNow():
				continue
			case r.GoesNow():
				rank = 2
			case b.Remote != nil && holdsMain(r):
				rank = 3
			default:
				rank = 4
			}
		case store.Working, store.Gating:
			rank = 5
		case store.Queued:
			rank = 6
		default:
			continue
		}
		if first == nil || rank < best || rank == best && older(r, *first) {
			first, best = &all[i], rank
		}
	}
	return first
}

// older is the order in which requests of one kind take their turn. Approvals go by
// when they were given: a read of CI and a note on the card are changes too, and one
// that was put back for a revert keeps its turn.
func older(a, b store.Request) bool {
	if a.State == store.Approved && b.State == store.Approved && a.Decision != nil && b.Decision != nil &&
		!a.Decision.At.Equal(b.Decision.At) {
		return a.Decision.At.Before(b.Decision.At)
	}
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		return a.UpdatedAt.Before(b.UpdatedAt)
	}
	return a.ID < b.ID
}

// idle says that nothing of an earlier gate run is alive, as far as the gate knows.
func (b *Builder) idle() bool {
	g, ok := b.Gate.(interface{ Idle() bool })
	return !ok || g.Idle()
}

// live is all without the requests that wait for a restart.
func (b *Builder) live(all []store.Request) []store.Request {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := all[:0:0]
	for _, x := range all {
		if !b.skip[x.ID] {
			out = append(out, x)
		}
	}
	return out
}

// wouldGate says whether r's next step can run the gate. main is main's head, "" when
// it can't be read.
func wouldGate(r store.Request, main string) bool {
	l := r.Latest()
	switch r.State {
	case store.Gating:
		return true
	case store.Queued:
		return r.NextRound == store.RoundValues
	case store.Working:
		return endSaved(l) || valuesRound(r)
	case store.Approved:
		return l == nil || len(l.Gate) == 0 || main == "" || r.Base != main
	}
	return false
}

// pick chooses the loop's next job, in this order: a merge to apply, a revert, an
// approval (the one that waits longest), a request mid-way (working or gating), a
// rejection to record, a queued request no runner runs and no revert (one that gets a person's values, or whose cap
// is spent). A round for values waits for the runner that is out, as an approval does.
//
// What a person decided comes before a round to gate: a request whose checks
// keep failing goes from gate to round to gate, and an approval would wait for
// all of them. So it waits for the gate run or the round that is under way. The
// round that waits meanwhile keeps its tree, also when its lease ends.
//
// While a revert is under way or next, no other job that gates is given, and none but
// a revert's while something of an earlier gate run is left (idle). heldBack is
// those that only the second keeps waiting.
//
// A queued request whose next round needs an agent is passed over: takes
// serve those (tryTake). A leased round in working with no end saved is
// its runner's: while one is out (the slot), approvals wait behind it, and a revert
// doesn't.
func (b *Builder) pick(all []store.Request) (job *store.Request, heldBack []string) {
	var applying, stranded, approved, rejected, reentry, fresh []store.Request
	held := false
	for _, r := range all {
		switch {
		case r.State == store.Working && r.Lease != nil && !endSaved(r.Latest()):
			held = true
		case r.State == store.Applying && b.pushWaits(r):
			// A merged request whose push of main waits to retry: it still
			// holds main (below), but isn't a job until it is due.
		case r.State == store.Applying:
			applying = append(applying, r)
		case r.State == store.Approved: // reverts too: they take turns at the remote
			approved = append(approved, r)
		case r.RevertOf != "" && !r.State.Terminal():
			// revertFirst's
		case r.State == store.Working || r.State == store.Gating:
			stranded = append(stranded, r)
		case r.State == store.Rejected && r.Record == "" && r.Decision != nil:
			rejected = append(rejected, r)
		case r.State == store.Queued && needsAgent(r) && b.capLeft(r) >= float64(runnerapi.MinLeaseMicro)/1e6:
			// a runner's: tryTake
		case r.State == store.Queued && len(r.Rounds) > 0:
			reentry = append(reentry, r)
		case r.State == store.Queued:
			fresh = append(fresh, r)
		}
	}
	if h := rolling(all); h != nil {
		// Only what takes its change out lands, and no record is committed.
		approved = slices.DeleteFunc(approved, func(r store.Request) bool { return r.ID != h.ID && !endsRollout(r, *h) })
		rejected = nil
	}
	if b.Remote != nil {
		approved = b.remoteTurn(approved)
		for _, r := range all {
			if r.State == store.Applying && holdsMain(r) {
				approved = nil // a merged request still to push: nothing lands on it
			}
		}
		if holding(all) {
			// A record commit moves main too: it waits for the holder.
			rejected = nil
		}
	}
	for _, r := range all {
		if (r.State == store.Approved && r.GoesNow() || r.AppliesAgain()) && b.pushWaits(r) {
			// Merged, and its step kept failing: it rests, and holds its place on main. A later
			// change that got onto the plant meanwhile would go off it again.
			approved, rejected = nil, nil
		}
	}
	first := b.revertFirst(all)
	var revert []store.Request
	if first != nil {
		switch first.State {
		case store.Applying: // in applying, when it is due
		case store.Approved:
			for _, r := range approved {
				if r.ID == first.ID || b.Remote != nil && holdsMain(r) { // itself, or the one it waits for
					revert = append(revert, r)
				}
			}
		default:
			revert = append(revert, *first)
		}
		approved = nil
	}
	lists := [][]store.Request{applying, revert, approved, stranded, rejected, reentry, fresh}
	if held {
		lists = [][]store.Request{applying, revert, stranded}
	}
	idle, main, asked := b.idle(), "", false
	for _, l := range lists {
		sort.Slice(l, func(i, j int) bool { return older(l[i], l[j]) })
		for i, r := range l {
			switch {
			case r.RevertOf != "":
			case first != nil:
				// An approval given here is the one that first waits for.
				if r.State != store.Approved && wouldGate(r, "") {
					continue
				}
			case !idle:
				if r.State == store.Approved && !asked {
					asked = true
					ctx, cancel := anyway()
					main, _ = b.WS.Head(ctx)
					cancel()
				}
				if wouldGate(r, main) {
					heldBack = append(heldBack, r.ID)
					continue
				}
			}
			return &l[i], heldBack
		}
	}
	return nil, heldBack
}

// gateStopped is the error of a gate run that was stopped, or that didn't start: no
// verdict, and nobody's fault. The request stays as it is, and is gated again from
// the beginning.
type gateStopped struct {
	revert  *store.Request // goes first; nil: see why
	why     string
	running bool // the gate had started
}

func (e *gateStopped) Error() string {
	if e.revert == nil {
		return e.why
	}
	return "the revert " + e.revert.ID + ", which " + whoSent(*e.revert) + ", goes first"
}

// whoSent is the person whose click made the revert the next job.
func whoSent(r store.Request) string {
	if d := r.Decision; d != nil && d.Kind == store.Approve {
		return oneLine(d.By) + " approved"
	}
	return oneLine(r.By) + " filed"
}

// sameWork says that cur is still at the state, the round and the commit of was. A
// runner can't change these while a request is gated or approved. It does change the
// lease and the time of the last change, which say nothing here.
func sameWork(cur, was store.Request) bool {
	return cur.State == was.State && len(cur.Rounds) == len(was.Rounds) && lastCommit(cur) == lastCommit(was)
}

// mayGate asks whether the gate may run, or go on, for a request that was saved as
// was. nil: yes. It only reads.
func (b *Builder) mayGate(was store.Request) (*gateStopped, error) {
	all, err := b.Store.List()
	if err != nil {
		return nil, err
	}
	for _, r := range all {
		if r.ID == was.ID && !sameWork(r, was) {
			return &gateStopped{why: "the request has moved on"}, nil
		}
	}
	if was.RevertOf != "" {
		return nil, nil // nothing goes before a revert that has begun
	}
	// One try at a remote in trouble is no reason to stop a gate run, due or not: each
	// would, and a run that takes longer than the longest wait would never end.
	if first := b.firstRevert(b.live(all), b.waitsForRemote); first != nil {
		return &gateStopped{revert: first}, nil
	}
	return nil, nil
}

// watchEvery is how often a gate run's watcher asks when nobody wakes it.
const watchEvery = 5 * time.Second

// runWatched runs the gate for a request that was saved as was, and stops it when a
// revert goes first or the request has moved on. That it was stopped is said by the
// context's cause alone: whatever the gate returned then, a pass included, is no verdict.
//
// The watcher takes the loop's wake-ups meanwhile. None is lost: the loop reads the
// store again after every step that did something, and this one did.
func (b *Builder) runWatched(ctx context.Context, was store.Request, spec GateSpec) ([]store.GateStep, error) {
	gctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	unwatch := b.watch(gctx, was, cancel)
	steps, err := b.Gate.Run(gctx, spec)
	unwatch()
	if stop, ok := context.Cause(gctx).(*gateStopped); ok {
		return nil, stop
	}
	return steps, err
}

// watch cancels gctx with a gateStopped when a revert goes first or the request
// that was saved as was has moved on, until the returned func is called. When
// that returns, it cancels no more.
func (b *Builder) watch(gctx context.Context, was store.Request, cancel context.CancelCauseFunc) (unwatch func()) {
	done, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		t := time.NewTicker(watchEvery)
		defer t.Stop()
		for {
			if stop, err := b.mayGate(was); err != nil {
				b.Logf("builder: %s: what goes first is unread: %v", was.ID, err)
			} else if stop != nil {
				stop.running = true
				cancel(stop)
				return
			}
			select {
			case <-done:
				return
			case <-gctx.Done():
				return
			case <-b.wake:
			case <-t.C:
			}
		}
	}()
	return func() {
		close(done)
		<-watched
	}
}

// noteStop keeps, says and logs that a request's gate run was stopped.
func (b *Builder) noteStop(was store.Request, s *gateStopped) {
	if !s.running {
		b.Logf("builder: %s: its checks don't start yet: %v", was.ID, s)
		return
	}
	b.Logf("builder: %s: its checks were stopped: %v", was.ID, s)
	if s.revert == nil {
		return
	}
	b.mu.Lock()
	b.stopped[was.ID] = s.revert.ID
	b.mu.Unlock()
	if b.Sink != nil {
		b.Sink.Event(was.ID, latestN(was), Event{At: b.now(), Kind: runnerapi.EventNote,
			Text: "The checks were stopped: " + s.Error() + ". They start again from the beginning after it."})
	}
}

// afterStop is what a step that ended in a stop returns. A gate run that was stopped
// had been allowed to start, however often that happens. But the same request refused
// twice for the same thing before its gate started, with nothing done for a revert in
// between, means that pick gives what mayGate refuses: an error, so that Run waits and
// says so instead of spinning. It doesn't count toward giving the request up.
func (b *Builder) afterStop(r store.Request, s *gateStopped) error {
	if s.running {
		b.lastStop = ""
		return nil
	}
	key := fmt.Sprint(r.ID, r.State, len(r.Rounds), lastCommit(r), s.why)
	if s.revert != nil {
		key += fmt.Sprint(s.revert.ID, s.revert.State)
	}
	again := b.lastStop == key
	b.lastStop = key
	if again {
		return fmt.Errorf("%s: its checks were refused twice, with nothing done in between: %w", r.ID, s)
	}
	return nil
}

// leftSay is how long something of an earlier gate run holds others back before the
// card says so: a sandbox can take a moment to end after a run that went well.
const leftSay = 10 * time.Second

// noteOrder keeps what the cards say about the order: who is held back by what an
// earlier gate run left, and since when. It drops what no longer holds.
func (b *Builder) noteOrder(all []store.Request, heldBack []string) {
	now := b.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	since := map[string]time.Time{}
	for _, id := range heldBack {
		if since[id] = b.heldBack[id]; since[id].IsZero() {
			since[id] = now
		}
	}
	b.heldBack = since
	b.lookAgain = time.Time{}
	if len(heldBack) > 0 {
		b.lookAgain = time.Now().Add(time.Second)
	}
	for _, r := range all {
		if r.State != store.Gating && r.State != store.Approved {
			delete(b.stopped, r.ID)
		}
	}
}

// turnView is what waitingTurn knows beside the requests.
type turnView struct {
	first   *store.Request // revertFirst
	gating  string         // the request whose gate runs now
	stopped string         // the revert that this request's gate run was stopped for
	left    bool           // what an earlier gate run left holds this request back
	noCI    bool           // the git server has no CI to speak of
}

func (b *Builder) turnView(all []store.Request, id string) turnView {
	v := turnView{first: b.revertFirst(b.live(all)), noCI: b.Remote != nil && !b.Remote.HasCI()}
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	since, held := b.heldBack[id]
	v.gating, v.stopped, v.left = b.gating, b.stopped[id], held && now.Sub(since) >= leftSay
	return v
}

// waitingTurn says what an approval, a revert (which no runner takes) or a request in
// its checks waits for: Reef does one thing at a time (pick). nil: nothing, or it
// isn't one of these.
func waitingTurn(all []store.Request, r store.Request, v turnView) *api.Waiting {
	if r.State == store.Approved && !holdsMain(r) {
		// While h still owes its push, and while its revert is under way, the lines below say so.
		if h := behindRollout(all, r); h != nil && !holdsMain(*h) && (v.first == nil || !endsRollout(*v.first, *h)) {
			return rolloutWait(r, *h)
		}
	}
	switch {
	case r.State == store.Approved && r.Remote != nil && (r.Remote.Phase != store.RemoteFailed || r.Remote.Trouble != ""):
		return nil // the card says where it is on its way through the remote
	case r.State == store.Approved || r.State == store.Gating:
	case r.State == store.Queued && !needsAgent(r):
	default:
		return nil
	}
	const long = "Opening screens in a browser is part of them, which can take some minutes"
	say := func(why, text string) *api.Waiting { return &api.Waiting{Why: why, Text: text} }
	if v.gating == r.ID {
		if r.State == store.Approved {
			return say(api.WaitChecks, "main moved, so the checks run once more before this is merged. "+long)
		}
		return nil // the card says that its checks run
	}
	var round, front string
	gatingRevert := false
	for _, x := range all {
		switch {
		case x.State == store.Approved && holdsMain(x) && r.State == store.Approved && v.first != nil && v.first.ID == r.ID && x.ID != r.ID:
			front = x.ID // makeWay's next
		case x.ID != r.ID && holdsMain(x) && x.RevertOf == "" && r.State == store.Approved:
			return nil // the card says which one it waits for (noteWaiting)
		case x.ID == v.gating:
			gatingRevert = x.RevertOf != ""
		case x.State == store.Working && x.Lease != nil && !endSaved(x.Latest()):
			round = x.ID
		}
	}
	if f := v.first; f != nil && f.ID != r.ID && !(r.RevertOf != "" && gatingRevert) {
		push := ""
		if f.State == store.Applying && stoppable(*f) {
			push = ". Its push of main hasn't gone through yet: \"Stop the push\" on its card ends the wait"
		}
		switch {
		case v.stopped != "":
			after := "it"
			if f.ID != v.stopped { // that one is over, and another came before the checks started again
				after = "the revert " + f.ID
			}
			return say(api.WaitRevert, "its checks were stopped for the revert "+v.stopped+", and start again from the beginning after "+after+push)
		case r.State == store.Gating:
			return say(api.WaitRevert, "its checks wait for the revert "+f.ID+", which goes first"+push)
		}
		again := ""
		if wasPutBack(r) {
			again = "; its CI starts again after it"
			if v.noCI {
				again = "; it is checked and pushed again after it"
			}
		}
		return say(api.WaitRevert, "waiting for the revert "+f.ID+", which goes first"+again+push)
	}
	switch {
	case front != "":
		waited := "for CI of"
		if v.noCI {
			waited = "at the git server of"
		}
		return say(api.WaitRevert, "ending the wait "+waited+" "+front+"; this goes first")
	case v.left:
		return say(api.WaitChecks, "something of an earlier check hasn't ended yet, so no other checks start. The log of reef serve says which. If it doesn't end, restart reef serve")
	case v.gating != "" && r.RevertOf != "" && gatingRevert:
		return say(api.WaitChecks, "waiting for the checks of the revert "+v.gating+" to end")
	case v.gating != "" && r.RevertOf != "":
		return say(api.WaitChecks, "stopping the checks of "+v.gating+"; this goes first")
	case v.gating != "":
		return say(api.WaitChecks, "waiting for the checks of "+v.gating+" to end. "+long)
	case v.stopped != "":
		return say(api.WaitChecks, "its checks were stopped for the revert "+v.stopped+", and start again from the beginning")
	case round != "" && r.RevertOf == "" && (r.State == store.Approved || r.State == store.Queued):
		return say(api.WaitRound, "waiting for the runner that works on "+round+" to end its round")
	}
	return nil
}
