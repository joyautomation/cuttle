package builder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/links"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/rollout"
	"github.com/joyautomation/reef/internal/runnerapi"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/system"
)

// Defaults.
const (
	DefaultMaxRounds     = 3                        // rounds per person input (the first, an answer, a comment). One for the drawing can come on top
	DefaultMaxRequestUSD = 10.0                     // per request, all rounds
	MaxInterruptions     = runnerapi.CountedCutsMax // counted cuts before the request fails
	ReefAgent            = "reef"
	DefaultTimeout       = 15 * time.Minute // a round's timeout (reef serve --round-timeout)
)

// Builder runs requests one at a time. It is the only writer
// of the system repo. No agent runs in it: it prepares each round,
// leases it to a runner (runnerapi.Server, lease.go), takes the runner's
// files back, and ingests, gates and twins them.
type Builder struct {
	inSlack     func()        // test hook: Take has entered its answer slack
	drawingLook time.Duration // drawingLook, but for a test
	// undoLimit is undoTime for a test
	undoLimit time.Duration
	// togetherOf is what goes out together, by main's head and what was asked for (Builder.findWayOut).
	togetherOf map[string]wayOut
	valuesMu   sync.Mutex    // a unit's values are read for one call at a time
	twinRuns   atomic.Uint64 // counts the starts of twins
	// twinWait and twinTell are those for a test.
	twinWait, twinTell time.Duration
	twinTurn           bool        // the last thing that the loop did was a start that a person asked for (startDue)
	stands             standsCache // what changes stand on (standsOn)
	Store              store.Store
	WS                 Workspace
	Gate               Gate
	Twins              contract.Twins
	Applier            contract.Applier
	// Instance is this instance's name, and System is system.yaml at a commit: an apply's
	// result names the units that run elsewhere. Nil System: none is named.
	Instance string
	System   func(commit string) (*system.System, error)
	// Leader is the instance that builds, by the newest signed go-ahead known here, "" for none: it goes before
	// the role in system.yaml (remote.Leader). Nil: none is known.
	Leader func(ctx context.Context) (string, error)
	// Fleet, when set, has a change go to one instance after the other. Nil: to all of them at once.
	Fleet Fleet
	// TooOld are the instances, of names and of those that follow this builder now, that aren't
	// known to read this version of system.yaml (report.Book). Nil: it is known of none.
	TooOld func(ctx context.Context, version int, names []string) ([]string, error)
	// Runs is what each unit runs, of those that commit wants or that run now: its commit,
	// or "" (reconcile.Reconciler.Runs). Nil: nobody knows.
	Runs func(commit string) (map[string]string, error)
	// Ran is the commit that a unit ran last, "" for unknown (reconcile.Reconciler.Ran).
	// Nil: nobody knows.
	Ran func(unit string) string
	// Wanted are the units that commit wants on this instance (reconcile.Reconciler.Wanted).
	Wanted         func(commit string) ([]string, error)
	ContextBuilder ContextBuilder
	// Guide is naut's own guidance for an agent, which each round gets as GuideFile. "": the
	// naut has none, and no brief speaks of it. Set before Run.
	Guide string
	Sink  EventSink
	// LinksOff is why no link between units gives a value as Reef runs, a sentence without its
	// full stop, "" when they do. Agents aren't told of links then, and the card of a change that
	// brings one says it. Set before Run.
	LinksOff string
	// Saved says before the approval what a change does to the units' saved values. Nil: nobody
	// does, and the card says nothing of it.
	Saved SavedChecker
	// TwinChanged is called when the links of a request's running twin change by
	// themselves, or what Saved says does, for an open card to read them again. Nil: nobody is told.
	TwinChanged func(id string)
	// plans files the next steps of the plans that run, and says whether it did anything (Service.runPlans).
	plans       func(all []store.Request) bool
	State       string // <state>: round dirs under agent/, exports under export/
	Attachments string // where request attachments are kept: <dir>/<request id>/<attachment id>

	// NautVersion is Reef's naut version: a take from a runner whose
	// naut differs is refused.
	NautVersion string
	// Version is this reef's own version. A round's brief names `reef check` only when the
	// runner has exactly this one; "" never.
	Version string
	// Remote, when set, is CI/CD mode: an approved change is
	// staged, pushed and CI'd before it lands. Nil: nothing changes.
	Remote      Remote
	RemoteTimes RemoteTimes
	// BeforeLanding is called right before a change is merged onto main. nil: nothing is to be done then.
	BeforeLanding func(ctx context.Context)
	// RolloutTimes are for a change that goes from one instance to the next (Fleet).
	RolloutTimes RolloutTimes

	// Tokens is the runner token registry, for revocation. Nil: no token
	// is ever revoked (tests).
	Tokens Tokens
	// Times are the protocol's times; zero values take runnerapi's.
	Times Times
	// FreeSpace reports the free bytes where a dir is; default statfs.
	FreeSpace func(dir string) (int64, error)
	// MinFree is the least free space an upload may start or go on with;
	// default runnerapi.FreeSpaceMin.
	MinFree int64

	MaxRequestUSD float64       // default DefaultMaxRequestUSD
	Timeout       time.Duration // a round's timeout; default DefaultTimeout
	MaxRounds     int           // default DefaultMaxRounds

	Now  func() time.Time
	Logf func(format string, a ...any)
	// Backoff is the wait after a step failed; default 5 s. A request whose
	// step fails MaxErrors times in a row ends (failed, or apply-failed).
	Backoff time.Duration

	wake chan struct{}
	once sync.Once

	mu        sync.Mutex
	ciDue     map[string]time.Time           // when a waiting request's next CI read is due
	pushTries map[string]int                 // failed pushes of main in a row, per request (backoff)
	landMu    sync.Mutex                     // Land, the push of main and a person's Stop: one at a time
	clickMu   sync.Mutex                     // Land, a person's ApplyNow, ApplyAgain, Rollout and Revert, and an approval with its stop (stopFor): one at a time; taken after landMu and putMu, never held in a call of the remote's
	asking    context.CancelFunc             // ends the call of the remote's that the loop is in, nil for none (ask)
	hurry     bool                           // an ApplyNow came since the step began
	dropped   map[string]droppedClick        // why a person's ApplyNow wasn't followed, by request, until the next one
	rest      map[string]bool                // requests on their way to the plant whose step kept failing: ciDue counts for them too
	errs      map[string]int                 // consecutive step errors per request
	skip      map[string]bool                // rejections whose record keeps failing: left for a restart
	twinOf    map[string][]contract.TwinLink // the running twin's links per request
	// twinEnd ends the context that a running twin was started with: its
	// sandbox lives no longer than that. twinDue are the twins whose start was
	// cut short for a revert, started once it has gone.
	twinEnd   map[string]context.CancelCauseFunc
	twinDue   map[string]dueTwin
	savedBy   map[string]savedCheck          // what Saved said, per request in review (savedcheck.go)
	putMu     sync.Mutex                     // a choice of values to put back and its approval are one (putback.go)
	putLogged bool                           // that one can't be removed
	savedDue  time.Time                      // when to look again at a request whose unit was started just now, or whose answer has a git error
	savedOn   map[string][]string            // the units that a commit wants, for its cards (savedWants)
	afterOf   map[[2]string]bool             // whether the first commit holds the second (after)
	pathsOf   map[[2]string][]string         // the paths that differ between two commits (pathsBetween)
	wouldBe   map[[3]string]string           // by request, commit and head: wouldGo
	hand      map[[2]string][]api.HandCommit // by a try and head: byHand
	twinNow   map[string]*twinRun            // the start that twinOf's links are of
	tellOne   map[string]*tellLock           // by request (tellAlone)
	twinFail  map[string]string              // requests whose start for a person, or with a value of theirs, failed, with its commit: their next value tries again
	twinKept  map[string]keptPlace           // places through the checks (keepPlace)
	twinBeing string                         // the request whose twin starts now by startDue or startWaiting, "" for none
	twinLook  bool                           // the line for a twin is to be looked at (startWaiting)
	twinsAt   time.Time                      // not before this, as there was too little memory. Zero: no such wait
	gating    string                         // the request whose gate runs now, "" for none
	stopped   map[string]string              // requests whose gate run was stopped, until it starts again: the revert it was for
	heldBack  map[string]time.Time           // requests that what an earlier gate run left keeps waiting, since when
	lookAgain time.Time                      // when to ask again whether it is gone, zero for never
	lastStop  string                         // the last refusal of a gate run, "" after a stop or a step for a revert (the loop's own)

	l           leases                 // the protocol's in-memory side (lease.go)
	maps        mapCache               // runner-labels.yaml at the last commit read (labels.go)
	nextLapse   time.Time              // the sweep's next due time (under mu)
	canStart    string                 // the last commit that wouldStrand let through
	unpushed    *api.UnpushedRevert    // what the start found, until a push carries it (start.go)
	startFailed map[string]startFailed // by unit, those that couldn't run the start's commit
	startApply  *startApply            // the start's result, while a request can take it for its own
	unsaved     *startApply            // the result of the last click on Try again, for when it can't be saved

	granted *grant // what the push of a go-ahead that is made now may do, nil outside of one (MayHave)
	// These are goRound's own.
	watched    rollout.Watch
	roundSaid  string    // its last error that was logged
	bringTries int       // failed pushes of a go-ahead in a row
	bringDue   time.Time // when the next one may be tried
	newerSince time.Time // since when an instance obeys a go-ahead that the git server can't be asked about (landedSince)

	holdEnd time.Time // when the last step's hold ends, zero if it held nothing (under mu)
}

// MaxErrors is how many times in a row a request's step may fail.
const MaxErrors = 3

// TwinLinks returns the links of the request's running twin.
func (b *Builder) TwinLinks(id string) []contract.TwinLink {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]contract.TwinLink{}, b.twinOf[id]...)
}

func (b *Builder) stopTwin(id string) {
	if b.Twins == nil {
		return
	}
	b.mu.Lock()
	_, linked := b.twinOf[id]
	due, isDue := b.twinDue[id]
	end := b.twinEnd[id]
	delete(b.twinOf, id)
	delete(b.twinEnd, id)
	delete(b.twinDue, id)
	delete(b.twinNow, id)
	delete(b.twinFail, id)
	b.mu.Unlock()
	if linked && (!isDue || due.again) { // twins live in this process: after a restart none runs
		if err := b.Twins.Stop(id); err != nil {
			b.Logf("builder: %s: twin stop: %v", id, err)
		}
	}
	if end != nil {
		end(nil)
	}
}

// keepsTwin says whether r can still want a twin of commit, now or when it comes back to its review.
func keepsTwin(r store.Request, commit string) bool {
	return !r.State.Terminal() && lastCommit(r) == commit
}

// dropMoved takes away what was put down for a twin of commit when the request, read as was, has moved on from it since.
// A rebase's commit isn't saved yet when its twin starts. It is asked after that is there: whoever moves the request on stops its twin after that, and so one of the two sees it.
func (b *Builder) dropMoved(was store.Request, commit string) {
	id := was.ID
	r, err := b.Store.Get(id)
	if err != nil {
		b.Logf("builder: %s: twin: %v", id, err)
		return
	}
	if !sameWork(r, was) && !keepsTwin(r, commit) {
		b.stopTwin(id)
		b.tellCard(id)
	}
}

// endFiles removes what rounds and twins left of a request that ended, or whose change is none anymore.
func (b *Builder) endFiles(id string) {
	b.mu.Lock()
	delete(b.twinKept, id)
	b.mu.Unlock()
	if err := errors.Join(os.RemoveAll(filepath.Join(b.State, "agent", id)), os.RemoveAll(b.twinExport(id))); err != nil {
		b.Logf("builder: %s: removing its files: %v", id, err)
	}
}

// twinRun is one start of a twin. What it holds is under b.mu, but for spec.
type twinRun struct {
	spec  contract.TwinSpec
	ended map[string]contract.TwinNote // the units of it whose naut has ended
	with  map[string]map[string]given  // by unit and ID, the values of a person that it was given
	ran   map[string]contract.TwinRan  // by unit, what it said of its setpoints last
	gone  *contract.TwinNote           // once it has ended as a whole (twinGone)
}

// twinGone forgets a run that ended though the builder didn't stop it. Its place is free, or will be at once. The card
// says why, but for a unit that said so itself.
func (b *Builder) twinGone(id string, run *twinRun, why contract.TwinNote) {
	b.mu.Lock()
	first := run.gone == nil
	if first {
		run.gone = &why
	}
	shown := first && b.twinNow[id] == run
	if shown {
		delete(b.twinNow, id) // twinEnd stays for the next start or stop: its end would cut short the twin's own
		run.apply(b.twinOf[id])
		if due, ok := b.twinDue[id]; ok && due.again {
			due.again, due.fresh = false, true
			b.twinDue[id] = due
		}
	}
	b.mu.Unlock()
	if shown {
		b.tellCard(id)
	}
}

// twinEnded takes a unit's link off the card and says why. An end of an earlier
// start is kept in that run, which nothing reads any more.
func (b *Builder) twinEnded(id string, run *twinRun, unit string, note contract.TwinNote) {
	b.mu.Lock()
	run.ended[unit] = note
	shown := b.twinNow[id] == run
	if shown {
		run.apply(b.twinOf[id])
	}
	b.mu.Unlock()
	if shown {
		b.tellCard(id)
	}
}

// apply takes the URL off the link of any unit that has ended, and says why
// instead. links are twinOf's: TwinLinks gives out copies of them.
func (run *twinRun) apply(links []contract.TwinLink) []contract.TwinLink {
	for i, l := range links {
		if note, ok := run.ended[l.Unit]; ok {
			links[i] = contract.TwinLink{Unit: l.Unit, Notes: []contract.TwinNote{note}}
		} else if run.gone != nil {
			links[i] = contract.TwinLink{Unit: l.Unit, Notes: []contract.TwinNote{*run.gone}}
		}
	}
	return links
}

// dueTwin is a twin still to start, for its spec's commit.
type dueTwin struct {
	spec contract.TwinSpec
	// again: one ran before it, and runs until this one starts.
	again bool
	fresh bool      // a person asked for it: spec has the commit alone (freshSpec)
	at    time.Time // not before this
	// since is when it joined the line of those that wait for a place, zero for one that isn't in it. waits is for what.
	since time.Time
	waits string
}

const noTwin = "No twin was started for any unit of this request"

// unitNames stands before Reef's words on the card. A unit's folder is the
// change's, so one that is no unit's name is not repeated there.
func unitNames(units []string) string {
	names := make([]string, len(units))
	for i, u := range units {
		names[i] = "a unit"
		if contract.ValidUnit(u) {
			names[i] = u
		}
	}
	return strings.Join(names, ", ")
}

// startTwin starts the twin of the request that is saved as was. Like a gate
// run, the start is cut short when the request has moved on, or a revert goes
// first: it can take naut minutes, and the loop does one thing at a time. One cut
// short for a revert is started after it (startDue).
func (b *Builder) startTwin(ctx context.Context, was store.Request, spec contract.TwinSpec) {
	due := dueTwin{spec: spec}
	b.mu.Lock()
	kept, ok := b.twinKept[was.ID]
	delete(b.twinKept, was.ID)
	behind := false
	if ok {
		due.since, due.waits, due.again = kept.since, kept.waits, kept.since.IsZero()
		line := b.line()
		behind = !due.again && len(line) > 0 && b.twinDue[line[0]].since.Before(kept.since)
		b.twinLook = b.twinLook || behind
	}
	b.mu.Unlock()
	if behind && b.Twins != nil && len(spec.Units) > 0 {
		b.waitTwin(due, &contract.TwinRefused{Wait: waitTurn, Why: whyTurn})
		return
	}
	b.startTwinOf(ctx, was, due)
}

func (b *Builder) startTwinOf(ctx context.Context, was store.Request, due dueTwin) {
	spec := due.spec
	if b.Twins == nil || len(spec.Units) == 0 {
		return
	}
	id := spec.RequestID
	stop, err := b.mayGate(was)
	if err != nil {
		b.Logf("builder: %s: twin: what goes first is unread: %v", id, err)
	}
	if stop != nil {
		b.putOffTwin(was, due, stop)
		return
	}
	if b.toldToWait(due) {
		return
	}
	with, err := b.givenOf(ctx, was, spec.Commit, spec.Units)
	if err != nil {
		b.Logf("builder: %s: its twin starts without the values that a person set: %v", id, err)
		with = map[string]map[string]given{}
	}
	spec.Values, spec.Run = twinValues(with), b.twinRuns.Add(1)
	late := due.again || due.fresh || !due.since.IsZero() // the card is there already, and nothing else tells it
	b.mu.Lock()
	old := b.twinEnd[id]
	delete(b.twinEnd, id)
	delete(b.twinNow, id)
	delete(b.twinFail, id)
	delete(b.twinKept, id) // it is over with this start: a request that had a twin goes to the end of the line
	if late {
		b.twinBeing, b.twinOf[id] = id, []contract.TwinLink{againNote(spec.Units)}
	}
	b.mu.Unlock()
	if late {
		b.tellCard(id)
		defer func() {
			b.mu.Lock()
			b.twinBeing = ""
			b.mu.Unlock()
			b.tellCard(id)
		}()
	}
	// Not cancelled when the start is over: the sandbox would end with it.
	tctx, cancel := context.WithCancelCause(ctx)
	unwatch := b.watch(tctx, was, cancel)
	run := &twinRun{spec: spec, ended: map[string]contract.TwinNote{}, with: with, ran: map[string]contract.TwinRan{}}
	spec.Ended = func(unit string, note contract.TwinNote) { b.twinEnded(id, run, unit, note) }
	spec.Gone = func(why contract.TwinNote) { b.twinGone(id, run, why) }
	links, err := b.Twins.Start(tctx, spec)
	unwatch()
	if old != nil {
		old(nil) // of the twin that this one took the place of
	}
	// The cause first: whatever Start returned then, the twin is not kept.
	if stop, ok := context.Cause(tctx).(*gateStopped); ok {
		if err == nil {
			if serr := b.Twins.Stop(id); serr != nil {
				b.Logf("builder: %s: twin stop: %v", id, serr)
			}
		}
		b.putOffTwin(was, due, stop)
		return
	}
	if err != nil {
		cancel(nil)
		if ctx.Err() != nil {
			return
		}
		if no := waitsFor(err); no != nil { // it had a place a moment ago
			b.waitTwin(due, no)
			return
		}
		b.Logf("builder: %s: twin: %v", id, err)
		links = []contract.TwinLink{failedLink(spec.Units, err)}
		if late || len(spec.Values) > 0 { // one of them may be why
			b.mu.Lock()
			b.twinFail[id] = spec.Commit
			b.mu.Unlock()
		}
	}
	b.mu.Lock()
	b.twinOf[id] = links
	if err == nil {
		for _, l := range links {
			run.ran[l.Unit] = l.Ran
		}
		b.twinOf[id], b.twinEnd[id] = run.apply(links), cancel
		if run.gone == nil {
			b.twinNow[id] = run
		}
	}
	b.mu.Unlock()
	b.dropMoved(was, spec.Commit)
	// Of what was set since the record was read. After a start that failed, only that is worth another one.
	if cur, gerr := b.Store.Get(id); err == nil || gerr == nil && cur.ValuesVersion != was.ValuesVersion {
		b.tellTwin(ctx, id)
	}
}

// tellCard has an open card read again what its twin says.
func (b *Builder) tellCard(id string) {
	if b.TwinChanged != nil {
		b.TwinChanged(id)
	}
}

// putOffTwin keeps a twin that was cut short for a revert, and says so on the
// card. A request that moved on wants none, but for a twin that a person's values or click
// started, or that had waited in the line: that one is looked at again, as the change can still be the same.
func (b *Builder) putOffTwin(was store.Request, due dueTwin, stop *gateStopped) {
	id := due.spec.RequestID
	b.Logf("builder: %s: its twin's start was stopped: %v", id, stop)
	if stop.revert == nil && !due.again && !due.fresh && due.since.IsZero() {
		return
	}
	b.mu.Lock()
	b.twinDue[id] = due
	if b.twinNow[id] == nil { // else the one before it runs on
		b.twinOf[id] = []contract.TwinLink{{Unit: unitNames(due.spec.Units),
			Notes: []contract.TwinNote{{Text: "No twin yet for this request: it starts once no revert goes first."}}}}
	}
	b.mu.Unlock()
	b.dropMoved(was, due.spec.Commit)
}

// startDue starts one twin that a revert held up, that a person asked for, or that values of theirs are for, once
// no revert goes first, for a request that still has the same commit. It says whether it did. asked: also one that a
// person asked for or set a value for, of which at most one goes between two pieces of the loop's other work.
func (b *Builder) startDue(ctx context.Context, live []store.Request, asked bool) bool {
	if b.firstRevert(live, b.waitsForRemote) != nil {
		return false
	}
	b.mu.Lock()
	ids := slices.Sorted(maps.Keys(b.twinDue))
	b.mu.Unlock()
	for _, id := range ids {
		r, err := b.Store.Get(id)
		if err != nil {
			b.Logf("builder: %s: twin: %v", id, err)
			continue
		}
		b.mu.Lock()
		due, ok := b.twinDue[id]
		b.mu.Unlock()
		if !ok || !due.since.IsZero() || time.Now().Before(due.at) { // since: startWaiting's
			continue
		}
		if lastCommit(r) != due.spec.Commit {
			continue // not at its review yet, or it moved on: stopTwin drops it
		}
		if due.again || due.fresh {
			if _, err := takesTwin(r); err != nil || !asked {
				continue
			}
			b.twinTurn = true
		} else if r.State != store.Review {
			continue
		}
		if len(due.spec.Units) == 0 {
			if due.spec, err = b.freshSpec(ctx, r); err == nil && len(due.spec.Units) == 0 {
				err = &contract.TwinRefused{Why: "the change is of no unit."}
			}
			if err != nil {
				if ctx.Err() != nil {
					return true
				}
				b.Logf("builder: %s: twin: %v", id, err)
				b.mu.Lock()
				delete(b.twinDue, id)
				b.twinOf[id] = []contract.TwinLink{failedLink(nil, err)}
				b.mu.Unlock()
				b.tellCard(id)
				return true
			}
		}
		b.mu.Lock()
		delete(b.twinDue, id)
		if !due.again {
			delete(b.twinOf, id)
		}
		b.mu.Unlock()
		b.startTwinOf(ctx, r, due)
		return true
	}
	return false
}

func (b *Builder) init() {
	b.once.Do(func() {
		b.wake = make(chan struct{}, 1)
		if b.Now == nil {
			b.Now = time.Now
		}
		if b.Logf == nil {
			b.Logf = log.Printf
		}
		if b.drawingLook == 0 {
			b.drawingLook = drawingLook
		}
		if b.MaxRounds == 0 {
			b.MaxRounds = DefaultMaxRounds
		}
		if b.MaxRequestUSD == 0 {
			b.MaxRequestUSD = DefaultMaxRequestUSD
		}
		if b.Timeout == 0 {
			b.Timeout = DefaultTimeout
		}
		d := DefaultTimes()
		for _, x := range []struct{ v, def *time.Duration }{{&b.Times.Heartbeat, &d.Heartbeat}, {&b.Times.TTL, &d.TTL},
			{&b.Times.Slack, &d.Slack}, {&b.Times.Sweep, &d.Sweep}, {&b.Times.Supersede, &d.Supersede}, {&b.Times.Answer, &d.Answer},
			{&b.Times.UploadIdle, &d.UploadIdle}} {
			if *x.v == 0 {
				*x.v = *x.def
			}
		}
		if b.FreeSpace == nil {
			b.FreeSpace = freeSpace
		}
		if b.MinFree == 0 {
			b.MinFree = runnerapi.FreeSpaceMin
		}
		if b.Backoff == 0 {
			b.Backoff = 5 * time.Second
		}
		b.errs = map[string]int{}
		b.ciDue = map[string]time.Time{}
		b.pushTries = map[string]int{}
		b.rest = map[string]bool{}
		b.dropped = map[string]droppedClick{}
		b.RemoteTimes = b.RemoteTimes.withDefaults()
		b.skip = map[string]bool{}
		b.twinOf = map[string][]contract.TwinLink{}
		b.twinEnd = map[string]context.CancelCauseFunc{}
		b.twinDue = map[string]dueTwin{}
		b.savedBy = map[string]savedCheck{}
		b.twinNow = map[string]*twinRun{}
		if b.twinWait == 0 {
			b.twinWait = twinWait
		}
		if b.twinTell == 0 {
			b.twinTell = twinTell
		}
		b.tellOne = map[string]*tellLock{}
		b.twinFail = map[string]string{}
		b.twinKept = map[string]keptPlace{}
		b.stopped = map[string]string{}
		b.heldBack = map[string]time.Time{}
	})
	b.linit()
}

// Wake tells the loop there may be work: a new request, an answer, a
// comment, a decision.
func (b *Builder) Wake() {
	b.init()
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// Run recovers what a restart cut off, then works until ctx ends. Between
// steps it sweeps the leases every Times.Sweep and at the earliest expiry.
func (b *Builder) Run(ctx context.Context) error {
	b.init()
	ctx, cancel := context.WithCancel(ctx)
	round := make(chan struct{})
	go func() { defer close(round); b.goRound(ctx) }() // a request that Recover gates doesn't keep it waiting
	defer func() { cancel(); <-round }()
	if err := b.Recover(ctx); err != nil {
		return err
	}
	for {
		did, err := b.Step(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			b.Logf("builder: %v", err)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(b.Backoff):
			}
			continue
		}
		if did {
			continue
		}
		wait := b.Times.Sweep
		b.mu.Lock()
		due := []time.Time{b.nextLapse, b.holdEnd, b.lookAgain, b.savedDue, b.nextTwin()}
		b.mu.Unlock()
		for _, next := range due {
			if d := time.Until(next); !next.IsZero() && d < wait {
				wait = max(d, 10*time.Millisecond)
			}
		}
		if d, ok := b.ciWait(); ok && d < wait {
			wait = max(d, 10*time.Millisecond)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-b.wake:
		case <-time.After(wait):
		}
	}
}

// Recover puts each request a restart left mid-way back on its path:
// working ingests its round's tree again if
// the round's end was saved, else runs the round again (either way failed
// after MaxInterruptions), gating gates the recorded commit again, applying
// applies again (Apply is idempotent). Approved needs nothing here: Step
// takes it, and checks main for the request's trailer before merging.
//
// It runs in two passes. First the leases: each
// saved lease gets a fresh TTL and its deadline moves on by the downtime,
// upload dirs a crash left are removed, and only then are runner calls
// served. Then each request is resumed, which can gate for minutes.
func (b *Builder) Recover(ctx context.Context) error {
	b.init()
	if err := b.recoverLeases(); err != nil {
		return err
	}
	all, err := b.Store.List()
	if err != nil {
		return err
	}
	for _, r := range all {
		var stop *gateStopped
		if err := b.resume(ctx, r, true); err != nil && !errors.As(err, &stop) { // a stop is logged, and the loop goes on with it
			b.Logf("builder: recover %s: %v", r.ID, err)
		}
	}
	return nil
}

// resume continues a request found mid-way: after a restart (recovering),
// or one the loop picked. Only one step runs at a time, so a request in
// working, gating or applying when a step starts is one of these.
//
// A leased round in working with no end saved is its runner's: left alone
// (the sweep ends its lease if it lapses). A round whose end is saved is
// finished: its tree ingested, or, if it ended without one, the request
// goes to review on its last gated commit or fails. Only a restart counts
// that as an interruption, so a crash in ingest can't loop. A round in
// working with no lease and no end (saved before leases, or a crash) is cut
// by the restart and runs again.
func (b *Builder) resume(ctx context.Context, r store.Request, recovering bool) error {
	var err error
	switch r.State {
	case store.Working:
		if valuesRound(r) {
			return b.valuesAgain(ctx, r, recovering)
		}
		l := r.Latest()
		if l != nil && l.RunnerFailed != "" {
			return b.runnerFailed(ctx, r)
		}
		if r.Lease != nil && !endSaved(l) {
			return nil // its runner's
		}
		tree, refused, finished := b.finishedTree(r)
		if openDrawing(&r) != nil && (!finished || recovering && r.Interrupted+1 >= MaxInterruptions) {
			return b.dropAndGate(ctx, r.ID, store.DrawingCut)
		}
		if recovering && (finished || r.Lease == nil) && r.Interrupted+1 >= MaxInterruptions {
			_, err = b.Store.Transition(r.ID, store.Failed, store.From(store.Working, func(x *store.Request) error {
				x.Interrupted++
				x.FailedReason = fmt.Sprintf("a restart cut a round off %d times", x.Interrupted)
				return nil
			}))
		} else if finished {
			if recovering {
				r, err = b.Store.Update(r.ID, func(x *store.Request) error {
					if x.State != store.Working {
						return &store.WrongStateError{State: x.Shown(), Why: "not working"}
					}
					x.Interrupted++
					return nil
				})
			}
			if err == nil {
				err = b.finish(ctx, r, tip(r), tree, refused)
			}
		} else if k := cutRun(r); k >= MaxInterruptions {
			// A saved end with no tree to ingest: Unpack refuses an empty
			// one, so this is a bug or a damaged state dir. Bounded either
			// way, never a loop. Interrupted can't bound
			// it: an accepted upload resets it.
			_, err = b.Store.Transition(r.ID, store.Failed, store.From(store.Working, func(x *store.Request) error {
				x.Interrupted++
				x.FailedReason = fmt.Sprintf("%d rounds in a row ended with no tree to ingest", k)
				return nil
			}))
		} else {
			_, err = b.Store.Transition(r.ID, store.Queued, store.From(store.Working, func(x *store.Request) error {
				x.Interrupted++
				x.NextRound = store.RoundRestart
				if xl := x.Latest(); xl != nil && xl.Agent != ReefAgent {
					xl.Cut = store.CutRestart
				}
				return nil
			}))
		}
	case store.Gating:
		err = b.gate(ctx, r.ID)
	case store.Applying:
		err = b.apply(ctx, r.ID)
	}
	return err
}

// Step does one piece of work: it sweeps the leases, then takes the first
// of pick()'s, then serves a waiting runner (tryTake). It reports whether
// there was work.
func (b *Builder) Step(ctx context.Context) (bool, error) {
	b.init()
	b.sweepPutBacks()
	b.noHurry() // before the store is read: one that comes later may be missed there
	all, err := b.Store.List()
	if err != nil {
		return false, err
	}
	if b.isReady() {
		next := b.sweep(all)
		b.mu.Lock()
		b.nextLapse = next
		b.mu.Unlock()
		if all, err = b.Store.List(); err != nil {
			return false, err
		}
	}
	if b.endReverted(all) {
		if all, err = b.Store.List(); err != nil {
			return false, err
		}
	}
	if b.plans != nil && b.plans(all) {
		if all, err = b.Store.List(); err != nil {
			return false, err
		}
	}
	if b.makeWay(ctx, b.live(all)) {
		if all, err = b.Store.List(); err != nil {
			return false, err
		}
	}
	if b.dropHeld(ctx, all) {
		if all, err = b.Store.List(); err != nil {
			return false, err
		}
	}
	b.noteWaiting(all)
	b.noteFreed(all)
	b.mu.Lock()
	b.holdEnd = time.Time{}
	b.mu.Unlock()
	live := b.live(all)
	r, heldBack := b.pick(live)
	b.noteOrder(all, heldBack)
	// These wait for a request on its way to the plant: a twin's start can take
	// minutes.
	if (r == nil || r.State != store.Approved && r.State != store.Applying) && (b.checkSavedDue(ctx, all) || b.startDue(ctx, live, !b.twinTurn)) {
		return true, ctx.Err()
	}
	had := b.twinTurn
	b.twinTurn = false
	if r == nil {
		if b.startWaiting(ctx, live) { // after all that the loop has to do: no gate waits for it
			return true, ctx.Err()
		}
		did, err := b.tryTake(ctx, live)
		if !did && err == nil && had { // nothing else to do
			did, err = b.startDue(ctx, live, true), ctx.Err()
		}
		return did, err
	}
	switch r.State {
	case store.Approved:
		err = b.approved(ctx, *r)
	case store.Rejected:
		err = b.recordRejection(ctx, *r)
	case store.Queued:
		err = b.round(ctx, *r)
	default:
		err = b.resume(ctx, *r, false)
	}
	if r.State != store.Queued || err == nil {
		if cur, gerr := b.Store.Get(r.ID); gerr == nil && cur.State.Terminal() {
			b.endFiles(r.ID)
			b.endRemote(ctx, cur)
		}
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	var stop *gateStopped
	if errors.As(err, &stop) {
		return true, b.afterStop(*r, stop)
	}
	if r.RevertOf != "" {
		b.lastStop = ""
	}
	if errors.Is(err, errPutOff) {
		// Its call of the remote's was ended for what a person puts on the plant now.
		b.Logf("builder: %s: put off for what a person puts on the plant now: %v", r.ID, err)
		return true, nil
	}
	if b.personEnded(*r, err) {
		b.Logf("builder: %s: a person ended it: %v", r.ID, err)
		err = nil
	}
	b.mu.Lock()
	if err == nil {
		delete(b.errs, r.ID)
		b.mu.Unlock()
		return true, nil
	}
	b.errs[r.ID]++
	n := b.errs[r.ID]
	b.mu.Unlock()
	if n >= MaxErrors {
		b.giveUp(*r, err)
		if cur, gerr := b.Store.Get(r.ID); gerr == nil && cur.State.Terminal() {
			b.endFiles(r.ID)
		}
	}
	return true, fmt.Errorf("%s: %w", r.ID, err)
}

// personEnded says that a step of r failed only because a person ended the request, or
// its wait, meanwhile, or sent it onto the plant. Every write of the loop is from the one state it acts on, so
// it is refused then and nothing of the step is kept.
func (b *Builder) personEnded(r store.Request, err error) bool {
	var wrong *store.WrongStateError
	if !errors.As(err, &wrong) {
		return false
	}
	cur, err := b.Store.Get(r.ID)
	return err == nil && (cur.GoesNow() && !r.GoesNow() || cur.State != r.State &&
		(cur.State == store.Rejected || r.State == store.Approved && cur.State == store.Review))
}

// giveUp ends a request whose step keeps failing, so it can't hold the
// builder forever. The error itself goes to the log, not the card.
func (b *Builder) giveUp(r store.Request, err error) {
	b.Logf("builder: %s: giving up after %d errors: %v", r.ID, MaxErrors, err)
	cur, gerr := b.Store.Get(r.ID)
	if gerr != nil {
		return
	}
	// One limit for all that it asks git and the git server: the units are stopped, and their
	// values saved, only after it.
	ctx, cancel := anyway()
	defer cancel()
	if b.keepsGoing(ctx, cur) {
		return
	}
	if (cur.State == store.Working || cur.State == store.Gating) && openDrawing(&cur) != nil {
		if gerr = b.dropDrawing(r.ID, store.DrawingReef); gerr != nil {
			b.Logf("builder: %s: giving up: %v", r.ID, gerr)
		}
		b.mu.Lock()
		delete(b.errs, r.ID)
		b.mu.Unlock()
		return
	}
	if cur.State == store.Gating && b.drawingKept(r.ID) {
		b.mu.Lock()
		delete(b.errs, r.ID)
		b.mu.Unlock()
		return
	}
	if cur.State == store.Working && valuesRound(cur) {
		// The change that it was is there, and a failed request would take the values with it.
		if gerr = b.valuesOut(ctx, r.ID, whyValuesFailed); gerr != nil {
			b.Logf("builder: %s: giving up: %v", r.ID, gerr)
		}
		b.mu.Lock()
		delete(b.errs, r.ID)
		b.mu.Unlock()
		return
	}
	reason := fmt.Sprintf("builder error: the step failed %d times", MaxErrors)
	switch cur.State {
	case store.Applying:
		to, res := store.ApplyFailed, b.unsavedOf(cur)
		if res != nil {
			to = endState(res)
		}
		_, gerr = b.Store.Transition(r.ID, to, store.From(store.Applying, func(x *store.Request) error {
			noTrouble(x)
			switch {
			case res != nil:
				x.SetResult(*res)
			case x.AppliesAgain():
				x.EndAgain() // the old result still says what each unit runs
			default:
				x.SetResult(contract.ApplyResult{Commit: x.Merge, OK: false, Units: []contract.UnitApply{}})
			}
			return nil
		}))
	case store.Rejected:
		if r.State != store.Rejected {
			break // a person ended it during that step: its record is the next one
		}
		// Already terminal; the record waits for a restart.
		b.mu.Lock()
		b.skip[r.ID] = true
		b.mu.Unlock()
	case store.Approved:
		// Its merge may be on main already (the step that keeps failing
		// is the move to applying): then it is apply-failed, with Merge
		// set, never failed with its commit on main.
		m, merged, merr := b.WS.Merged(ctx, r.ID)
		if merr != nil {
			// Once more: failing a request whose merge is on main would
			// hide that it changed main.
			b.Logf("builder: %s: giving up: merged: %v (trying again)", r.ID, merr)
			m, merged, merr = b.WS.Merged(ctx, r.ID)
		}
		if merr != nil {
			// Still unknown: failing it could hide a merge that is on
			// main. It waits for a restart, whose step asks main again
			// before anything else.
			b.Logf("builder: %s: giving up: merged: %v; waits for a restart", r.ID, merr)
			b.mu.Lock()
			b.skip[r.ID] = true
			b.mu.Unlock()
			break
		}
		if !merged {
			_, gerr = b.Store.Transition(r.ID, store.Failed, store.From(store.Approved, func(x *store.Request) error {
				noTrouble(x)
				x.FailedReason = reason
				return nil
			}))
			break
		}
		boxes, ferr := b.freezeFor(ctx, r, m)
		// No push of Reef's came this far. Somebody's hand may have brought it there.
		never := false
		if b.Remote != nil && (boxes != nil || ferr != nil) {
			short, cancel := context.WithTimeout(ctx, revertAsks)
			has, aerr := b.Remote.Reached(short, m)
			cancel()
			never = aerr == nil && !has.Main && !has.GoAhead
		}
		_, gerr = b.Store.Transition(r.ID, store.Applying, store.From(store.Approved, func(x *store.Request) error {
			x.Merge, x.Record = m, m
			if o := b.newRollout(m, boxes, x.Decision); o != nil {
				x.Rollout = o
			}
			if ferr != nil {
				// This is on main, so without a rollout the next push would take it to every instance at
				// once. It stops in this write, as Reef can end before the next one, and a new try works
				// out the instances.
				b.Logf("builder: %s: giving up: what it does to the instances isn't known: %v", r.ID, ferr)
				now := b.now().UTC()
				x.Rollout = &store.Rollout{Tries: []store.RolloutTry{{Commit: m, At: now}},
					Stop: &store.RolloutStop{Stop: rollout.Stop{Why: rollout.OwnFailed}, At: now}}
			}
			return nil
		}))
		if gerr == nil {
			_, gerr = b.Store.Transition(r.ID, store.ApplyFailed, store.From(store.Applying, func(x *store.Request) error {
				noTrouble(x)
				if x.Rollout.Open() && never {
					x.Rollout.End = store.RolloutNever // the next approval takes it along
				}
				x.SetResult(contract.ApplyResult{Commit: m, OK: false, Units: []contract.UnitApply{}})
				return nil
			}))
		}
	default:
		_, gerr = b.Store.Transition(r.ID, store.Failed, store.From(cur.State, func(x *store.Request) error {
			x.FailedReason = reason
			return nil
		}))
	}
	if gerr != nil {
		b.Logf("builder: %s: giving up: %v", r.ID, gerr)
	} else {
		b.saved(r.ID)
		if end, e := b.Store.Get(r.ID); e == nil && end.State.Terminal() {
			b.endRemote(ctx, end) // a ref that this leaves is in nobody's way
		}
	}
	b.mu.Lock()
	delete(b.errs, r.ID)
	b.mu.Unlock()
}

// anywayLimit is how long git calls may take that a stop of Reef doesn't cancel. Variable for tests.
var anywayLimit = time.Minute

// anyway is the context of such calls: their answer decides what is saved about a request, so
// that a stop must not look like an answer. Past the limit there is none, which every caller
// takes for "not known".
func anyway() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), anywayLimit)
}

// saveCost saves a round's running cost as the runner reports it (a cost
// event's text is the round's total so far, in integer micro-dollars), so
// a round cut off still counts toward the request's cap. It only ever raises the saved figure. Runner says.
func (b *Builder) saveCost(id string, n int, micro int64) {
	if micro <= 0 {
		return
	}
	v := float64(micro) / 1e6
	_, err := b.Store.Update(id, func(x *store.Request) error {
		l := x.Latest()
		if x.State != store.Working || l == nil || l.N != n || endSaved(l) || v <= l.CostUSD {
			return errNoChange
		}
		l.CostUSD = v
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) {
		b.Logf("builder: %s: saving the round's cost: %v", id, err)
	}
}

var errNoChange = errors.New("no change")

func spent(r store.Request) float64 {
	t := 0.0
	for _, x := range r.Rounds {
		t += x.CostUSD
	}
	return t
}

// round runs a queued request that no runner runs: a revert (its only
// round is Reef's), one that gets the values that a person set, or a request whose cap is spent (less than $0.50
// left, so no runner may take it): that fails, as a spent cap always has.
func (b *Builder) round(ctx context.Context, r store.Request) error {
	if r.NextRound == store.RoundValues && r.RevertOf == "" {
		return b.startValues(ctx, r)
	}
	if r.RevertOf == "" {
		_, err := b.Store.Transition(r.ID, store.Failed, store.From(store.Queued, func(x *store.Request) error {
			x.FailedReason = fmt.Sprintf("the request's budget of $%.2f is spent", b.MaxRequestUSD)
			return nil
		}))
		return err
	}
	// A revert's every round is the revert, whatever queued it (a
	// restart, a rebase conflict): it never runs an agent.
	// It is made on main as it is, so a re-run one is against main now.
	head, err := b.WS.Head(ctx)
	if err != nil {
		return err
	}
	r, err = b.Store.Transition(r.ID, store.Working, store.From(store.Queued, func(x *store.Request) error {
		x.Base = head
		x.Branch = "req/" + x.ID
		x.NextRound, x.Conflict, x.ConflictBase = "", "", ""
		x.Rounds = append(x.Rounds, store.Round{N: x.NextN(), Kind: store.RoundRevert, Agent: ReefAgent, StartedAt: b.Now().UTC()})
		return nil
	}))
	if err != nil {
		var wrong *store.WrongStateError
		if errors.As(err, &wrong) {
			return nil // it moved on meanwhile (withdrawn): nothing to do
		}
		return err
	}
	return b.revertRound(ctx, r, head)
}

// finishedTree reports whether r's latest round is a runner's round whose
// end is saved but was never ingested, where its tree is, and the paths
// refused before ingest. A missing or empty tree, or a missing
// refused.json, doesn't count: ingesting it would read as deleting
// everything, so the round runs again instead.
func (b *Builder) finishedTree(r store.Request) (string, []Refusal, bool) {
	l := r.Latest()
	if l == nil || l.EndedAt == nil || l.RunnerFailed != "" || l.Commit != "" || r.RevertOf != "" || l.Kind == store.RoundRevert || l.Agent == ReefAgent {
		return "", nil, false
	}
	rd := b.roundDir(r.ID, l.N)
	tree := filepath.Join(rd, "tree")
	ents, err := os.ReadDir(tree)
	if err != nil || len(ents) == 0 {
		return "", nil, false
	}
	refused, err := readRefused(rd)
	if err != nil {
		return "", nil, false
	}
	return tree, refused, true
}

// finish ingests the tree of r's latest round, whose end is saved, and
// moves the request on: to questions, or to gating. A shutdown on the way
// leaves it in working, for resume to finish again.
func (b *Builder) finish(ctx context.Context, r store.Request, parent, tree string, refused []Refusal) error {
	l := r.Latest()
	ing, err := b.WS.Ingest(ctx, r.ID, parent, tree, refused)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if openDrawing(&r) != nil {
			b.Logf("builder: %s: ingest of the round for the drawing: %v", r.ID, err)
			return b.dropAndGate(ctx, r.ID, store.DrawingReef)
		}
		_, terr := b.Store.Transition(r.ID, store.Failed, store.From(store.Working, func(x *store.Request) error {
			x.FailedReason = "ingest failed"
			if errors.Is(err, ErrSlowIngest) {
				x.FailedReason = ErrSlowIngest.Error()
			}
			return nil
		}))
		return errors.Join(err, terr)
	}
	questions, background := SplitQuestions(ing.Questions)
	plan, err := b.readPlan(ctx, r, ing, len(questions) > 0)
	if err != nil {
		return err
	}
	if len(plan.steps) > 0 {
		_, err := b.Store.Transition(r.ID, store.Questions, store.From(store.Working, func(x *store.Request) error {
			x.Latest().Plan, x.Latest().PlanNote = plan.steps, plan.note
			return nil
		}))
		return err
	}
	var leftOut []string
	if len(questions) > 0 && !l.TimedOut && !l.OverBudget {
		if leftOut, err = b.leaveOut(ctx, r.ID, parent, &ing); err != nil {
			return err
		}
	}
	if len(questions) > 0 && len(ing.Changed) == 0 && !l.TimedOut && !l.OverBudget {
		if openDrawing(&r) != nil { // the change that passed is there to be seen: they stand beside it
			if _, err := b.Store.Transition(r.ID, store.Gating, store.From(store.Working, func(x *store.Request) error {
				x.Latest().Questions, x.Latest().QuestionsBackground, x.Latest().QuestionsContained = questions, background, true
				addLeftOut(x.Latest(), leftOut, 0)
				return setAside(x, store.DrawingAsked)
			})); err != nil {
				return err
			}
			return b.gate(ctx, r.ID)
		}
		_, err := b.Store.Transition(r.ID, store.Questions, store.From(store.Working, func(x *store.Request) error {
			x.Latest().Questions, x.Latest().QuestionsBackground = questions, background
			x.Latest().QuestionsContained = len(questions) > 0
			addLeftOut(x.Latest(), leftOut, 0)
			return nil
		}))
		return err
	}
	return b.toGating(ctx, r.ID, ing, func(x *store.Round) {
		x.Questions, x.QuestionsBackground = questions, background
		x.QuestionsContained = len(questions) > 0
		x.PlanRefused = plan.refused
	}, l.OverBudget)
}

// runnerFailed handles a round that ended without a tree: if an
// earlier round has a gated commit, the request goes to review on it,
// flagged runner-failed; otherwise it fails with the round's reason.
func (b *Builder) runnerFailed(ctx context.Context, r store.Request) error {
	why := r.Latest().RunnerFailed
	if openDrawing(&r) != nil {
		b.Logf("builder: %s: the runner failed in the round for the drawing: %s", r.ID, why)
		return b.dropAndGate(ctx, r.ID, store.DrawingNoResult)
	}
	if builtTree(r) {
		return b.toReviewOn(ctx, r.ID, store.Flag{Kind: store.FlagRunnerFailed, Severity: store.Red, Detail: why})
	}
	_, err := b.Store.Transition(r.ID, store.Failed, store.From(store.Working, func(x *store.Request) error {
		x.FailedReason = why
		return nil
	}))
	return err
}

// toGating records the ingested commit, entering gating, then gates it. also is for what goes into the same write.
func (b *Builder) toGating(ctx context.Context, id string, ing Ingested, round func(*store.Round), overBudget bool, also ...func(*store.Request)) error {
	_, err := b.Store.Transition(id, store.Gating, store.From(store.Working, func(x *store.Request) error {
		l := x.Latest()
		round(l)
		l.Commit, l.Tree = ing.Commit, ing.Tree
		if ing.Commit != "" {
			// A commit on the moved base resolves the conflict.
			x.Conflict, x.ConflictBase = "", ""
		}
		diffs, err := b.diffSince(ctx, x.Base, ing.Commit)
		if err != nil {
			return err
		}
		changed := pathsOf(diffs)
		keys, err := b.WS.ManifestKeys(ctx, x.Base, ing.Commit)
		if err != nil {
			return err
		}
		needs, err := b.needsFlag(ctx, x.Base, ing.Commit, changed)
		if err != nil {
			return err
		}
		clashes, err := b.WS.CaseCollisions(ctx, x.Base, ing.Commit)
		if err != nil {
			return err
		}
		topo, err := b.topology(ctx, *x, x.Base, ing.Commit, changed)
		if err != nil {
			return err
		}
		removed, err := b.removedFlags(ctx, id, x.Base, ing.Commit, diffs)
		if err != nil {
			return err
		}
		if l.Kind != store.RoundRevert { // Reef made that one
			if l.Moves, err = b.movesIn(ctx, x.Base, ing.Commit, changed); err != nil {
				return err
			}
		}
		before := x.Flags
		x.Flags = append(removed, withTopology(Flags(*x, changed, ing, *l, keys), topo)...)
		if l.Kind == store.RoundValues {
			x.Flags = append(x.Flags, stayFlags(before)...)
		}
		for _, f := range also {
			f(x)
		}
		if f := TestsChanged(diffs); f != nil {
			x.Flags = append(x.Flags, *f)
		}
		if needs != nil {
			x.Flags = append(x.Flags, *needs)
		}
		if f := Unshown(diffs); f != nil {
			x.Flags = append(x.Flags, *f)
		}
		if f := KeyShaped(diffs); f != nil {
			x.Flags = append(x.Flags, *f)
		}
		if f := Collided(clashes); f != nil {
			x.Flags = append(x.Flags, *f)
		}
		if f := b.linksOff(diffs); f != nil {
			x.Flags = append(x.Flags, *f)
		}
		if overBudget {
			x.Flags = append(x.Flags, store.Flag{Kind: store.FlagOverBudget, Severity: store.Red,
				Detail: "the round reached its budget; its tree was gated as it was", Source: store.SourceRunner})
		}
		return nil
	}))
	if err != nil {
		return err
	}
	return b.gate(ctx, id)
}

func (b *Builder) changedSince(ctx context.Context, from, to string) ([]string, error) {
	d, err := b.diffSince(ctx, from, to)
	return pathsOf(d), err
}

func (b *Builder) diffSince(ctx context.Context, from, to string) ([]api.FileDiff, error) {
	if from == to {
		return nil, nil
	}
	return b.WS.Diff(ctx, from, to)
}

func pathsOf(d []api.FileDiff) []string {
	var out []string
	for _, f := range d {
		out = append(out, f.Path)
	}
	return out
}

// gate runs the gate on an export of the latest round's commit, then
// decides: review, or a gate-fix round. The gate-fix round goes to the
// same runner on the same lease if it is live (gating → working,
// next-round), else it queues for any runner (gating → queued).
func (b *Builder) gate(ctx context.Context, id string) error {
	r, err := b.Store.Get(id)
	if err != nil {
		return err
	}
	if r.State != store.Gating {
		// A person withdrew it before the gate began: nothing is left to check.
		return &store.WrongStateError{State: r.Shown(), Why: "not in its checks"}
	}
	l := r.Latest()
	if l == nil || l.Commit == "" {
		return errors.New("builder: gate on a round with no commit: " + id)
	}
	if l.Drawing != nil && l.Drawing.State == store.DrawingDropped {
		// Here and not where the round was dropped: a crash in between comes back here.
		if err := b.WS.Back(ctx, id, l.Commit); err != nil {
			return err
		}
		// The next round gets its number: a crash at its start must not find these files.
		if err := os.RemoveAll(b.roundDir(id, l.N+1)); err != nil {
			return err
		}
	}
	p := openDrawing(&r)
	if p != nil {
		if why := drawingEnded(r, *p); why != "" {
			return b.dropAndGate(ctx, id, why)
		}
		if gone, err := b.deletedScreens(ctx, *p, *l); err != nil {
			return err
		} else if len(gone) > 0 {
			return b.dropDeleted(ctx, id, gone)
		}
	}
	g, err := b.runGate(ctx, r, r)
	if err != nil {
		return err
	}
	var also []string
	if p != nil {
		if why := drawingWorse(*p, g.steps, g.ok); why != "" {
			return b.dropAndGate(ctx, id, why)
		}
		if also, err = b.alsoChanged(ctx, *p, *l); err != nil {
			return err
		}
	}
	flagged := false
	for _, f := range r.Flags {
		flagged = flagged || f.Kind == store.FlagTimedOut || f.Kind == store.FlagOverBudget || f.Kind == store.FlagRunnerFailed || f.Kind == store.FlagValuesOut
	}
	// The checks passed on this tree before, and a later round gave none. What was said of its
	// drawing then stays: that round's end is no reason for it.
	again := len(l.Gate) > 0 && !slices.ContainsFunc(l.Gate, func(s store.GateStep) bool { return !s.OK })
	// After a round for the drawing was set aside the person gets this result, whatever it is.
	back := l.Drawing != nil && l.Drawing.State == store.DrawingDropped
	more := !g.ok && !flagged && !back && l.Kind != store.RoundRevert && l.Kind != store.RoundValues && r.RevertOf == "" && roundsSinceInput(r) < b.MaxRounds
	if more && b.capLeft(r) < float64(runnerapi.MinLeaseMicro)/1e6 {
		more = false
		r.Flags = append(r.Flags, store.Flag{Kind: store.FlagOverBudget, Severity: store.Red, Detail: "the request's budget is spent"})
	}
	if len(g.drawing.send) > 0 {
		// Read again: the look at the base took its time, and a runner may have left.
		cur, err := b.Store.Get(id)
		if err != nil {
			return err
		}
		if cur.Lease != nil {
			if _, gone := b.lapse(cur.Lease, b.Now()); !gone {
				if sent, err := b.gateFix(ctx, cur, g.steps, g.drawing); sent || err != nil {
					return err
				}
			}
		}
		// A person doesn't wait for a runner for this.
		send, left := g.drawing.send, g.drawing.left
		g.drawing = drawingFound{}
		g.drawing.leave(store.LeftNoRunner, send)
		g.drawing.left = append(g.drawing.left, left...)
	}
	if more {
		now := b.Now()
		if r.Lease != nil {
			if _, gone := b.lapse(r.Lease, now); !gone {
				_, err := b.gateFix(ctx, r, g.steps, drawingFound{})
				return err
			}
		}
		_, err = b.Store.Transition(id, store.Queued, store.From(store.Gating, func(x *store.Request) error {
			x.Latest().Gate = g.steps
			x.NextRound = store.RoundGate
			return nil
		}))
		return err
	}
	b.startTwin(ctx, r, g.twin)
	_, err = b.Store.Transition(id, store.Review, store.From(store.Gating, func(x *store.Request) error {
		x.Latest().Gate = g.steps
		x.Flags = withCuts(*x, r.Flags)
		takeDrawing(x, also)
		// The round before says it all when this one was for its drawing, and so does this one
		// when the round for its drawing was set aside.
		if l := x.Latest(); p == nil && !back && !(again && len(g.drawing.left) > 0) {
			l.Drawing = nil // an earlier run's
			if len(g.drawing.left) > 0 {
				l.Drawing = &store.Drawing{State: store.DrawingUnsent, Left: g.drawing.left}
			}
		}
		if !g.ok {
			x.Flags = addFlag(x.Flags, store.Flag{Kind: store.FlagGateFailed, Severity: store.Red, Detail: "the gate still fails"})
		}
		return nil
	}))
	return err
}

// builtTree reports that some round of r made a commit: there is a gated
// tree to send to review.
func builtTree(r store.Request) bool {
	for _, x := range r.Rounds {
		if x.Commit != "" {
			return true
		}
	}
	return false
}

// cutRun counts r's latest round and the cut rounds with no commit just
// before it: the rounds that would be in a row with no tree if the latest
// is cut too.
func cutRun(r store.Request) int {
	k := 1
	for i := len(r.Rounds) - 2; i >= 0 && r.Rounds[i].Cut != "" && r.Rounds[i].Commit == ""; i-- {
		k++
	}
	return k
}

// toReviewOn ends a request in working that has a built, gated tree and
// whose latest round ended without one: it goes to gating, dropping the
// trailing rounds that have no commit (their cost added to the round
// kept), with flag f, and the gate runs again on the tree it has, which
// then goes to review flagged (gate() sees the flag).
func (b *Builder) toReviewOn(ctx context.Context, id string, f store.Flag) error {
	_, err := b.Store.Transition(id, store.Gating, store.From(store.Working, func(x *store.Request) error {
		for n := len(x.Rounds); n > 1 && x.Rounds[n-1].Commit == "" && lastCommit(*x) != ""; n = len(x.Rounds) {
			x.Rounds[n-2].CostUSD += x.Rounds[n-1].CostUSD
			x.Rounds = x.Rounds[:n-1]
		}
		if x.ConflictBase != "" {
			// No round has committed since the conflict (toGating clears
			// ConflictBase), so the kept commit is built on the base
			// before the rebase, however many rounds without a commit
			// came between: the card's diff and the next approval are
			// against it, and the conflict is the next approval's to
			// find again, not a later round's to resolve.
			x.Base = x.ConflictBase
			x.Conflict, x.ConflictBase = "", ""
		}
		if l := x.Latest(); l == nil || l.Commit == "" {
			return errors.New("builder: no gated tree to send to review")
		}
		x.Flags = addFlag(x.Flags, f)
		return nil
	}))
	if err != nil {
		return err
	}
	return b.gate(ctx, id)
}

// gateFix starts a gate-fix round on the request's live lease: gating →
// working with the round appended, the lease moved to it with a new
// deadline, then its dir and context.tar. The runner hears next-round at
// its next heartbeat, once context.tar is there. With drawing the checks passed, and the
// round is for these warnings: it isn't queued when the lease is gone, and sent is false.
func (b *Builder) gateFix(ctx context.Context, r store.Request, steps []store.GateStep, drawing drawingFound) (sent bool, err error) {
	parent := r.Latest().Commit
	now := b.Now().UTC()
	lease := r.Lease.ID
	id := r.ID
	r, err = b.Store.Transition(id, store.Working, store.From(store.Gating, func(x *store.Request) error {
		if x.Lease == nil || x.Lease.ID != lease {
			return errNoChange
		}
		prev := x.Latest()
		prev.Gate = steps
		if len(drawing.send) > 0 {
			sendDrawing(prev, drawing, x.Flags)
		}
		n := x.NextN()
		x.Rounds = append(x.Rounds, store.Round{N: n, Kind: store.RoundGate, Agent: prev.Agent, Model: prev.Model,
			Runner: x.Lease.Runner, StartedAt: now, Lease: lease})
		x.Lease.Round, x.Lease.ContextFetched = n, nil
		x.Lease.PrevBase = x.Base // a gate-fix round doesn't move it
		x.Lease.Deadline = now.Add(b.Timeout + b.Times.Slack)
		return nil
	}))
	if errors.Is(err, errNoChange) && len(drawing.send) > 0 {
		return false, nil
	}
	if errors.Is(err, errNoChange) {
		// The lease went meanwhile: queue it for any runner.
		_, err = b.Store.Transition(id, store.Queued, store.From(store.Gating, func(x *store.Request) error {
			x.Latest().Gate = steps
			x.NextRound = store.RoundGate
			return nil
		}))
		return true, err
	}
	if err != nil {
		return false, err
	}
	l := b.leaseAnswer(r, r.Lease, store.RoundGate)
	if err := b.writeRound(ctx, r, parent, "", "", l); err != nil {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		return true, b.failRound(r.ID, err)
	}
	return true, nil
}

// roundsSinceInput counts the rounds since the last person input: the
// latest round that isn't a gate-fix round, and the gate-fix rounds after it.
// addFlag adds f unless a flag of its kind is there already.
// rebaseFlags are a rebase round's flags: those computed from the rebased
// change, the ones that came from the run (refused, skipped, timed out,
// over budget), and rebase-moved if the change is not what the reviewer
// saw: a path they didn't see, or a flag that changed.
func rebaseFlags(x store.Request, changed []string, diffs []api.FileDiff, keys []KeyChange, needs *store.Flag, clashes []CaseCollision, topology string, removed []store.Flag, round store.Round, seen []string) []store.Flag {
	fresh := append(slices.Clone(removed), withTopology(Flags(x, changed, Ingested{}, round, keys), topology)...)
	if f := TestsChanged(diffs); f != nil {
		fresh = append(fresh, *f)
	}
	if needs != nil {
		fresh = append(fresh, *needs)
	}
	if f := Unshown(diffs); f != nil {
		fresh = append(fresh, *f)
	}
	if f := KeyShaped(diffs); f != nil {
		fresh = append(fresh, *f)
	}
	if f := Collided(clashes); f != nil {
		fresh = append(fresh, *f)
	}
	sig := func(fl []store.Flag) string {
		var parts []string
		for _, f := range fl {
			switch f.Kind {
			case store.FlagRefusedChange, store.FlagSkipped, store.FlagTimedOut, store.FlagOverBudget,
				store.FlagGateFailed, store.FlagRebaseMoved, store.FlagScreensUnseen, store.FlagNoChange, store.FlagLinksCut, store.FlagLinksBroken, store.FlagLinksOff,
				store.FlagValuesOut, store.FlagCIFailed, store.FlagRemoteRefused, store.FlagRemoteDiverged, store.FlagRemoteStopped, store.FlagUnchecked:
				continue
			}
			ps := append([]string{}, f.Paths...)
			sort.Strings(ps)
			part := string(f.Kind) + ":" + strings.Join(ps, ",")
			if len(ps) == 1 && ps[0] == system.LabelsFile {
				part += ":" + f.Detail // other old or new needs than the reviewer saw
			}
			if f.Kind == store.FlagSystem {
				part += ":" + f.Detail // which units stop
			}
			if f.Kind == store.FlagUnitRemoved {
				part += ":" + f.Detail // where it stops, and who reads it
			}
			if f.Kind == store.FlagKeepsValues {
				part += ":" + f.Detail // which tags
			}
			if f.Kind == store.FlagCaseCollision {
				part += ":" + f.Detail // what it deletes, and how many names aren't in Paths
			}
			parts = append(parts, part)
		}
		sort.Strings(parts)
		return strings.Join(parts, ";")
	}
	moved := sig(x.Flags) != sig(fresh)
	// A moved verdict nobody has looked at yet stays: if main moved again
	// before the send-back, the newer rebase compares against a round no
	// one approved. It clears only when the decision names the round being
	// rebased (the one before this new round).
	// So do its reasons.
	var unmet store.Flag
	own := moved
	if prev := len(x.Rounds) - 2; prev >= 0 && (x.Decision == nil || x.Decision.Round != x.Rounds[prev].N) {
		if i := slices.IndexFunc(x.Flags, func(f store.Flag) bool { return f.Kind == store.FlagRebaseMoved }); i >= 0 {
			moved, unmet = true, x.Flags[i]
		}
	}
	saw := map[string]bool{}
	for _, p := range seen {
		saw[p] = true
	}
	var unseen []string
	for _, p := range changed {
		if !saw[p] {
			unseen = append(unseen, p)
			moved, own = true, true
		}
	}
	for _, f := range x.Flags {
		switch f.Kind {
		case store.FlagRefusedChange, store.FlagSkipped, store.FlagTimedOut, store.FlagOverBudget, store.FlagUnchecked:
			fresh = append(fresh, f)
		}
	}
	if moved {
		detail := "rebasing onto main changed what was reviewed"
		if len(unseen) > 0 {
			detail += ": paths the review didn't show"
		} else {
			detail += ": its flags changed"
		}
		detail += ". Approve this round to merge it."
		switch {
		case unmet.Detail == "":
		case !own || strings.Contains(unmet.Detail, detail):
			detail = unmet.Detail
		default:
			detail = alsoWhy(detail, unmet.Detail)
		}
		for _, p := range unmet.Paths {
			if !slices.Contains(unseen, p) && slices.Contains(changed, p) {
				unseen = append(unseen, p)
			}
		}
		fresh = append(fresh, store.Flag{Kind: store.FlagRebaseMoved, Severity: store.Red, Detail: detail, Paths: unseen})
	}
	return fresh
}

func flagged(fl []store.Flag, k store.FlagKind) bool {
	for _, f := range fl {
		if f.Kind == k {
			return true
		}
	}
	return false
}

func addFlag(fl []store.Flag, f store.Flag) []store.Flag {
	for _, x := range fl {
		if x.Kind == f.Kind {
			return fl
		}
	}
	return append(fl, f)
}

func roundsSinceInput(r store.Request) int {
	n := 0
	for i := len(r.Rounds) - 1; i >= 0; i-- {
		n++
		// A restart carries on the round it cut off: not person input.
		if k := r.Rounds[i].Kind; k != store.RoundGate && k != store.RoundRestart {
			break
		}
	}
	return n
}

// tip is the commit a new round builds on: the last ingested commit since
// the base last changed (an agent rebase round starts again from main), or
// the base. Rounds with no commit (questions, cut off) are skipped.
func tip(r store.Request) string {
	for i := len(r.Rounds) - 1; i >= 0; i-- {
		x := r.Rounds[i]
		if x.Commit != "" {
			return x.Commit
		}
		if x.Kind == store.RoundRebase {
			break // started from main as it was then: the base
		}
	}
	return r.Base
}

func lastCommit(r store.Request) string {
	for i := len(r.Rounds) - 1; i >= 0; i-- {
		if r.Rounds[i].Commit != "" {
			return r.Rounds[i].Commit
		}
	}
	return ""
}

func joinDiffs(d []api.FileDiff) string {
	var b strings.Builder
	for _, f := range d {
		fmt.Fprintf(&b, "--- %s (%s)\n%s\n", f.Path, f.Change, f.Unified)
	}
	return b.String()
}

func (b *Builder) copyAttachments(r store.Request, dst string) error {
	for _, a := range forRound(r).Attachments {
		if !store.ValidID(r.ID) || strings.ContainsAny(a.ID, "/\\.") || a.ID == "" {
			return fmt.Errorf("bad attachment id %q", a.ID)
		}
		src, err := os.Open(filepath.Join(b.Attachments, r.ID, a.ID))
		if err != nil {
			return err
		}
		out, err := os.OpenFile(filepath.Join(dst, AttachmentName(a)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400)
		if err != nil {
			src.Close()
			return err
		}
		_, err = io.Copy(out, src)
		src.Close()
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// revertRound makes a revert request's only round: no agent runs.
// Its gate still runs.
func (b *Builder) revertRound(ctx context.Context, r store.Request, head string) error {
	_, commits, err := b.undoes(ctx, r)
	if err != nil {
		why := "the revert couldn't be made"
		var no *cantUndo
		if errors.As(err, &no) {
			why, err = no.why, nil
		}
		_, terr := b.Store.Transition(r.ID, store.Failed, store.From(store.Working, func(x *store.Request) error {
			x.FailedReason = why
			return nil
		}))
		return errors.Join(err, terr)
	}
	rp, err := b.WS.Revert(ctx, r.ID, commits, head)
	if err != nil || rp.Conflict != "" {
		_, terr := b.Store.Transition(r.ID, store.Failed, store.From(store.Working, func(x *store.Request) error {
			x.FailedReason = "the revert couldn't be made"
			if rp.Conflict != "" {
				x.FailedReason = overlapText(rp.Paths)
			}
			return nil
		}))
		return errors.Join(err, terr)
	}
	changed, err := b.changedSince(ctx, head, rp.Commit)
	if err != nil {
		return err
	}
	end := b.Now().UTC()
	return b.toGating(ctx, r.ID, Ingested{Commit: rp.Commit, Tree: rp.Tree, Changed: changed}, func(x *store.Round) {
		x.EndedAt = &end
		x.Final = &store.FinalMessage{Summary: revertOfText(r.RevertOf), Assumptions: []string{}, Overrides: []string{}, UnitsChanged: Units(changed)}
	}, false)
}

func revertOfText(l store.RevertList) string {
	ids := l.Words()
	if len(ids) == 1 {
		return "Revert of request " + ids[0] + "."
	}
	return "Revert of requests " + strings.Join(ids, ", ") + "."
}

// approved merges an approved request: rebased and re-gated first if main
// moved, then onto main with the record file, then applied. Nothing
// is merged whose round has no gate result, even after a restart.
func (b *Builder) approved(ctx context.Context, r store.Request) error {
	if !holdsMain(r) {
		// It was its turn, so a next try that it waited for is due. One that fails again sets
		// another; without this the time would stay if it goes back to review instead.
		b.clearDue(r.ID)
	}
	if m, ok, err := b.WS.Merged(ctx, r.ID); err != nil {
		return err
	} else if ok {
		// A restart came between the merge and the state write. Or this card is from a copy of the state folder, and its
		// change was merged long ago: then main has gone on, and its own version can have a unit here that has moved since.
		if newer, err := b.wentOn(ctx, m); err != nil {
			return err
		} else if newer {
			return b.endsMerged(r, m)
		}
		return b.toApplying(ctx, r, m)
	}
	if ids, err := r.RevertOf.IDs(); r.RevertOf != "" && (err != nil || len(ids) > 1) {
		// Also when main hasn't moved: no approval stands for changes that nobody can name.
		_, _, err := b.undoes(ctx, r)
		var no *cantUndo
		if errors.As(err, &no) {
			_, err = b.Store.Transition(r.ID, store.Failed, store.From(store.Approved, func(x *store.Request) error {
				if err := stillApproved(*x, r); err != nil {
					return err
				}
				noTrouble(x)
				x.FailedReason = no.why
				return nil
			}))
		}
		if err != nil || no != nil {
			return err
		}
	}
	head, err := b.WS.Head(ctx)
	if err != nil {
		return err
	}
	if r, err = b.goesOnWithoutCI(r); err != nil {
		return err
	}
	if rg := r.Remote; rg != nil && onItsWay(rg) && rg.Onto != head && !r.GoesNow() {
		// Main moved under a staged commit: it never lands. The approval
		// starts again, rebased, re-gated and CI'd.
		if r, err = b.dropStaged(ctx, r); err != nil {
			return err
		}
	}
	if back, err := b.byHandSince(ctx, r, head); err != nil || back {
		return err
	}
	// A clean rebase changes r here only. It is saved together with what its gate
	// says, so a gate run that is stopped, or cut off by a restart, leaves the request
	// as it was approved. A next rebase from a round nobody approved could lose what
	// main had already when that round was made, and what a revert took out since.
	was := r
	rebase := func(*store.Request) {}
	if head != r.Base {
		rp, did, err := b.ontoMain(ctx, r, head)
		if err != nil {
			return err
		}
		if rp.Conflict != "" {
			_, err := b.Store.Transition(r.ID, store.Queued, store.From(store.Approved, func(x *store.Request) error {
				if err := stillApproved(*x, r); err != nil {
					return err
				}
				x.NextRound, x.Conflict, x.Decision = store.RoundRebase, rp.Conflict, nil
				x.ConflictBase = x.Base
				noTrouble(x)
				return nil
			}))
			return err
		}
		// A clean rebase is a round of its own, by reef, with its own
		// commit, tree and gate. It is gated below before any merge. Its
		// flags are computed again on the rebased change,
		// and if the change is not the one the reviewer saw, it goes back
		// to review.
		diffs, err := b.diffSince(ctx, head, rp.Commit)
		if err != nil {
			return err
		}
		changed := pathsOf(diffs)
		keys, err := b.WS.ManifestKeys(ctx, head, rp.Commit)
		if err != nil {
			return err
		}
		needs, err := b.needsFlag(ctx, head, rp.Commit, changed)
		if err != nil {
			return err
		}
		clashes, err := b.WS.CaseCollisions(ctx, head, rp.Commit)
		if err != nil {
			return err
		}
		topo, err := b.topology(ctx, r, head, rp.Commit, changed)
		if err != nil {
			return err
		}
		removed, err := b.removedFlags(ctx, r.ID, head, rp.Commit, diffs)
		if err != nil {
			return err
		}
		seen, err := b.changedSince(ctx, r.Base, r.Latest().Commit)
		if err != nil {
			return err
		}
		moves := ""
		if x := workedRound(r); x != nil && x.Kind != store.RoundRevert {
			if moves, err = b.movesIn(ctx, head, rp.Commit, changed); err != nil {
				return err
			}
		}
		// The card listed values that also depend on files which the change doesn't touch.
		stands, err := b.standsMoved(ctx, r.Base, r.Latest().Commit, head, rp.Commit, diffs)
		if err != nil {
			return err
		}
		now := b.Now().UTC()
		rebase = func(x *store.Request) {
			x.Base = head
			round := store.Round{N: x.NextN(), Kind: store.RoundRebase, Agent: ReefAgent,
				StartedAt: now, EndedAt: &now, Commit: rp.Commit, Tree: rp.Tree, Moves: moves,
				Final: &store.FinalMessage{Summary: did, Assumptions: []string{}, Overrides: []string{}, UnitsChanged: Units(changed)}}
			x.Rounds = append(x.Rounds, round)
			x.Flags = rebaseFlags(*x, changed, diffs, keys, needs, clashes, topo, removed, round, seen)
			if f := b.linksOff(diffs); f != nil {
				x.Flags = append(x.Flags, *f)
			}
			if stands != "" {
				x.Flags = standsFlag(x.Flags, stands)
			}
		}
		r.Rounds, r.Flags = slices.Clone(r.Rounds), slices.Clone(r.Flags)
		rebase(&r)
	}
	var twin *contract.TwinSpec
	if l := r.Latest(); len(l.Gate) == 0 {
		g, err := b.runGate(ctx, r, was)
		if err != nil {
			return err
		}
		gated := func(x *store.Request) error {
			if err := stillApproved(*x, was); err != nil {
				return err
			}
			rebase(x)
			x.Latest().Gate = g.steps
			x.Flags = withCuts(*x, x.Flags)
			return nil
		}
		twin = &g.twin
		if !g.ok {
			b.startTwin(ctx, was, g.twin)
			_, err := b.Store.Transition(r.ID, store.Review, store.From(store.Approved, func(x *store.Request) error {
				if err := gated(x); err != nil {
					return err
				}
				x.Decision, x.Stays = nil, nil
				noTrouble(x)
				x.Flags = addFlag(x.Flags, store.Flag{Kind: store.FlagGateFailed, Severity: store.Red, Detail: "the gate fails after rebasing onto main"})
				return nil
			}))
			return err
		}
		r, err = b.Store.Update(r.ID, gated)
		if err != nil {
			return err
		}
	}
	if l := r.Latest(); l.Kind == store.RoundRebase && r.Decision.Round != l.N {
		// The reviewer approved another change than the one that would
		// merge, or wasn't told what the gate says of its screens now: they
		// look again, and approving this round merges it. Both are read from
		// what is saved, so a restart after the gate changes nothing.
		units := unseenNotices(gateSeen(r), l.Gate)
		// An approval of failed checks was of that one result, whatever this one says.
		overrode := r.Decision.Overrode != nil
		cuts := r.NewCuts(gateSeen(r))
		if len(units) > 0 || overrode || len(cuts) > 0 || flagged(r.Flags, store.FlagRebaseMoved) {
			if twin != nil {
				b.startTwin(ctx, r, *twin)
			}
			_, err := b.Store.Transition(r.ID, store.Review, store.From(store.Approved, func(x *store.Request) error {
				if err := stillApproved(*x, r); err != nil {
					return err
				}
				x.Decision, x.Stays = nil, nil
				noTrouble(x)
				if len(units) > 0 {
					x.Flags = addFlag(x.Flags, screensUnseen(units))
				}
				if overrode {
					x.Flags = addFlag(x.Flags, checkedAgain)
				}
				return nil
			}))
			return err
		}
	}
	if back, err := b.notToMerge(ctx, r); err != nil || back {
		return err
	}
	l := r.Latest()
	trailers, err := mergeTrailers(r)
	if err != nil {
		return err
	}
	spec := MergeSpec{
		ID: r.ID, Onto: head, Commit: l.Commit, Tree: l.Tree, Record: Record(r),
		Message:  fmt.Sprintf("%s (request %s)", oneLine(r.Title), r.ID),
		Trailers: trailers,
	}
	if b.Remote != nil && !r.GoesNow() {
		return b.viaRemote(ctx, r, head, spec)
	}
	if b.Remote == nil && r.Remote != nil && r.RevertOf != "" {
		// Reef was started without the remote that this revert waited for: it goes on
		// as if there had been none.
		if r, err = b.dropStaged(ctx, r); err != nil {
			return err
		}
	}
	if !r.GoesNow() && r.Remote != nil && (r.Remote.Phase == store.RemoteStaged || r.Remote.Phase == store.RemoteWaiting) {
		return fmt.Errorf("builder: %s: on its way through the git server, and remote mode is off", r.ID)
	}
	if merged, err := b.merge(ctx, r, spec); err != nil || !merged {
		return err
	}
	return b.apply(ctx, r.ID)
}

func (b *Builder) beforeLanding(ctx context.Context) {
	if b.BeforeLanding != nil {
		b.BeforeLanding(ctx)
	}
}

// merge puts the approved r on main and moves it to applying. The two are one step
// against a person's withdrawal, which takes the same lock: main never holds a change
// whose request was withdrawn. r is read again under it.
//
// r's twin ends before the lock: that can take 40 s, and a click on any other request
// would wait for it. A merge that is then refused or fails doesn't need it back: r was
// withdrawn, or is tried again, and only new checks, which start a twin of their own,
// lead from here to a review.
//
// It says no when r was to go onto the plant before its push, and can't (stillAlone).
func (b *Builder) merge(ctx context.Context, r store.Request, spec MergeSpec) (bool, error) {
	boxes, err := b.freezeFor(ctx, r, spec.Commit) // the merge has its files
	if err != nil {
		return false, err
	}
	b.stopTwin(r.ID)
	b.landMu.Lock()
	defer b.landMu.Unlock()
	cur, err := b.Store.Get(r.ID)
	if err != nil {
		return false, err
	}
	if err := stillGoing(cur, r); err != nil {
		return false, err
	}
	if cur.GoesNow() {
		if ok, err := b.stillAlone(ctx, cur); err != nil || !ok {
			return false, err
		}
	}
	b.beforeLanding(ctx)
	m, err := b.WS.Merge(ctx, spec)
	if err != nil {
		return false, err
	}
	return true, b.markApplying(r.ID, m, boxes)
}

// mergeTrailers are the merge's trailers: the request, its approver, and
// one Reef-Overrode per failed check that the approver took upon themselves, and
// one Reef-Sent-Before-Push when a person sent it onto the plant first, and
// one Reef-Ref per ref, Reef-Plan on a step of a plan, and one Reef-Cuts-Link per link that doesn't fit
// afterwards. The refs were checked at create; they are
// checked again here, where they become commit text, and a bad one stops
// the merge rather than write a trailer from it. Last come the trailers of
// what agents did (withVia).
func mergeTrailers(r store.Request) ([][2]string, error) {
	if err := store.ValidRefs(r.Refs); err != nil {
		return nil, fmt.Errorf("builder: %s: refs: %w", r.ID, err)
	}
	if r.Decision == nil || r.Decision.Kind != store.Approve {
		return nil, fmt.Errorf("builder: %s: no approval to name in the merge", r.ID)
	}
	t := [][2]string{{"Reef-Request", r.ID}, {"Reef-Approved-By", oneLine(r.Decision.By)}}
	if o := r.Decision.Overrode; o != nil {
		for _, f := range o.Failed {
			t = append(t, [2]string{"Reef-Overrode", failedText(f)})
		}
	}
	if n := r.Decision.ApplyNow; n != nil {
		t = append(t, [2]string{"Reef-Sent-Before-Push", oneLine(n.By) + " (at the click: " + whyNow(n.Why) + ")"})
	}
	for _, ref := range r.Refs {
		t = append(t, [2]string{"Reef-Ref", ref.String()})
	}
	if p := r.OfPlan; p != nil {
		if !store.ValidID(p.Wish) || p.Step < 1 {
			return nil, fmt.Errorf("builder: %s: not a step of a plan: %q", r.ID, p.Wish)
		}
		t = append(t, [2]string{"Reef-Plan", fmt.Sprintf("%s step %d", p.Wish, p.Step)})
	}
	for _, l := range r.LinkPairs(true) {
		if !system.UnitName(l.Reader) || !system.UnitName(l.Owner) {
			return nil, fmt.Errorf("builder: %s: a link between %q and %q", r.ID, l.Reader, l.Owner)
		}
		t = append(t, [2]string{CutsLink, l.Reader + " " + l.Owner})
	}
	return withVia(t, r)
}

// CutsLink is the trailer of a merge after which a link doesn't fit: "<reader> <owner>". Each instance reads
// it before it applies the merge (gitws.Repo.LinkCuts).
const CutsLink = "Reef-Cuts-Link"

type gateRun struct {
	steps []store.GateStep
	ok    bool
	twin  contract.TwinSpec // to start the twin on this export
	// drawing says which warnings about a drawing go back to the agent, and why others don't.
	drawing drawingFound
}

// runGate gates the latest round's commit on a fresh export, with no state
// change. The request's twin is stopped first: it runs from the export
// this replaces. was is r as it is saved. The error is a gateStopped when a revert
// goes first, or the request has moved on.
func (b *Builder) runGate(ctx context.Context, r, was store.Request) (_ gateRun, err error) {
	stop, err := b.mayGate(was)
	if err != nil {
		return gateRun{}, err
	}
	if stop == nil && r.RevertOf == "" && !b.idle() {
		stop = &gateStopped{why: "something of an earlier gate run is still alive"}
	}
	if stop != nil {
		b.noteStop(was, stop)
		return gateRun{}, stop
	}
	b.mu.Lock()
	b.gating = r.ID
	delete(b.stopped, r.ID)
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.gating = ""
		b.mu.Unlock()
		if errors.As(err, &stop) {
			b.noteStop(was, stop)
		}
	}()
	l := r.Latest()
	diffs, err := b.diffSince(ctx, r.Base, l.Commit)
	if err != nil {
		return gateRun{}, err
	}
	changed := pathsOf(diffs)
	units := Units(changed)
	b.keepPlace(r.ID, r.State == store.Gating && (l.Kind == store.RoundValues || flagged(r.Flags, store.FlagValuesOut)))
	b.stopTwin(r.ID)
	dir := filepath.Join(b.State, "export", r.ID, strconv.Itoa(l.N))
	if err := os.RemoveAll(filepath.Join(b.State, "export", r.ID)); err != nil {
		return gateRun{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return gateRun{}, err
	}
	if err := b.WS.Export(ctx, l.Commit, dir); err != nil {
		return gateRun{}, err
	}
	unkept, err := b.unkeptBefore(ctx, r.Base, dir, filepath.Join(b.State, "export", r.ID, "base"))
	if err != nil {
		return gateRun{}, err
	}
	before := filepath.Join(b.State, "export", r.ID, "links")
	defer os.RemoveAll(before)
	linked, err := b.linksBefore(ctx, r.Base, dir, before, changed)
	if err != nil {
		return gateRun{}, err
	}
	if linked == nil {
		before = ""
	}
	g := gateRun{twin: contract.TwinSpec{RequestID: r.ID, Commit: l.Commit, ExportDir: dir, Units: units}}
	g.steps, err = b.runWatched(ctx, was, GateSpec{RequestID: r.ID, Round: l.N, Dir: dir, Units: units, Changed: changed, Added: AddedUnits(diffs), Removed: RemovedUnits(diffs), Unkept: unkept, Links: linked, Base: before,
		Revert: r.RevertOf != ""}) // only /revert sets that, and a rebase of the request keeps it
	if err != nil {
		// The gate couldn't run: a fault, not a verdict. It is a step
		// error (backoff, retry, give up after MaxErrors), never a failing
		// gate that would send the agent another round.
		return gateRun{}, fmt.Errorf("gate: %w", err)
	}
	if l.PlanRefused != "" {
		g.steps = append(g.steps, planRefused(l.PlanRefused))
	}
	g.ok = len(g.steps) > 0
	for _, s := range g.steps {
		g.ok = g.ok && s.OK
	}
	if g.ok {
		if g.drawing, err = b.sortDrawing(ctx, r, was, g.steps, changed); err != nil {
			return gateRun{}, err
		}
	}
	return g, nil
}

// unkeptBefore is system.Unkept of base, which it exports to tmp for that. When nothing is
// unkept in after, the change's own export, base isn't looked at. A panic on a file that
// the agent shaped is the gate's to report, which reads the same files: here it means that
// what was before isn't known.
func (b *Builder) unkeptBefore(ctx context.Context, base, after, tmp string) (was map[string]system.Marks, err error) {
	defer func() {
		if x := recover(); x != nil {
			log.Printf("reef: looking for values that nothing keeps: %v", x)
			was, err = nil, nil
		}
	}()
	now, err := system.Unkept(after)
	if err != nil {
		return nil, err
	}
	if len(now) == 0 {
		return now, nil
	}
	defer os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, err
	}
	if err := b.WS.Export(ctx, base, tmp); err != nil {
		return nil, err
	}
	return system.Unkept(tmp)
}

// linksBefore is system.LinksOf of base, which it exports to tmp and leaves there. Nil when no unit
// has links, neither in after, the change's own export, nor in base, and after a panic, as above.
func (b *Builder) linksBefore(ctx context.Context, base, after, tmp string, changed []string) (was *system.LinksBefore, err error) {
	defer func() {
		if x := recover(); x != nil {
			log.Printf("reef: looking for tag links: %v", x)
			was, err = nil, nil
		}
	}()
	some, err := filepath.Glob(filepath.Join(after, "units", "*", links.Name))
	if err != nil {
		return nil, err
	}
	if len(some) == 0 && !slices.ContainsFunc(changed, func(p string) bool { return path.Base(p) == links.Name }) {
		return nil, nil
	}
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, err
	}
	if err := b.WS.Export(ctx, base, tmp); err != nil {
		return nil, err
	}
	return system.LinksOf(tmp)
}

// wentOn reports whether main has more than the merge m and records of requests.
func (b *Builder) wentOn(ctx context.Context, m string) (bool, error) {
	head, err := b.WS.Head(ctx)
	if err != nil {
		return false, err
	}
	since, err := b.changedSince(ctx, m, head)
	return slices.ContainsFunc(since, func(p string) bool { return !strings.HasPrefix(p, ".reef/requests/") }), err
}

// endsMerged ends r, which main has as m with newer versions after it, without an apply. Never as failed: main has its change.
func (b *Builder) endsMerged(r store.Request, m string) error {
	res := contract.ApplyResult{Commit: m, Units: []contract.UnitApply{}, Error: "main has had this change already, with newer ones after it, so it wasn't applied again: the units go by main"}
	b.Logf("builder: %s: %s", r.ID, res.Error)
	b.stopTwin(r.ID)
	_, err := b.Store.Transition(r.ID, store.Applying, store.From(store.Approved, func(x *store.Request) error {
		x.Merge, x.Record = m, m
		x.SetResult(res)
		if x.Decision != nil { // a start would take one that was sent onto the plant for the version of all units (StartOn)
			d := *x.Decision
			d.ApplyNow = nil
			x.Decision = &d
		}
		x.Again = &store.Again{} // cut off before the next write, the start after that asks whether it was overtaken
		noTrouble(x)
		return nil
	}))
	if err == nil {
		_, err = b.Store.Transition(r.ID, store.ApplyFailed, store.From(store.Applying, func(x *store.Request) error { x.EndAgain(); return nil }))
	}
	return err
}

func (b *Builder) toApplying(ctx context.Context, r store.Request, merge string) error {
	boxes, err := b.freezeFor(ctx, r, merge)
	if err != nil {
		return err
	}
	if err := b.markApplying(r.ID, merge, boxes); err != nil {
		return err
	}
	return b.apply(ctx, r.ID)
}

// markApplying saves the change's rollout in the write that says where it is merged: nothing is pushed or signed
// for it before that. Earlier it would hold main for a change that may still be withdrawn.
func (b *Builder) markApplying(id, merge string, boxes []rollout.Box) error {
	b.stopTwin(id)
	_, err := b.Store.Transition(id, store.Applying, store.From(store.Approved, func(x *store.Request) error {
		x.Merge, x.Record = merge, merge
		if o := b.newRollout(merge, boxes, x.Decision); o != nil {
			x.Rollout = o
		}
		noTrouble(x) // what kept it from main is over
		if x.GoesNow() {
			// Its push is owed, whichever way it came here and whatever the record says of an
			// earlier try: without one nothing would hold main, and nobody would push it.
			x.Remote = &store.RemoteGate{Phase: store.RemoteStaged, Branch: remoteBranch(id), Onto: x.Base, Staged: merge}
			return nil
		}
		if b.Remote == nil && x.Remote != nil && x.Remote.Phase == store.RemoteFailed {
			// Reef runs without the remote now, and this one wasn't on its way there. What is
			// left says why it waited, or how an earlier try ended, and would make apply ask for
			// a push of main that nobody can do.
			x.Remote = nil
		}
		return nil
	}))
	return err
}

// apply brings the merge to the remote and to the plant, in that order, or the other way
// round for a revert that a person sent onto the plant first. Calling it again after a
// restart is safe: Apply is idempotent, and one whose result is saved isn't made again.
func (b *Builder) apply(ctx context.Context, id string) error {
	r, err := b.Store.Get(id)
	if err != nil {
		return err
	}
	if r.AppliesAgain() && b.unsavedOf(r) == nil && !b.startHas(r) {
		// This loop is the only one that merges, so nothing comes between this look and the apply.
		why, err := b.overtaken(ctx, r)
		if err != nil {
			return err
		}
		if why != "" {
			return b.notFollowed(r, why)
		}
	}
	if r.PlantNext() {
		if r, err = b.applyFirst(ctx, r); err != nil || r.State.Terminal() {
			return err
		}
	}
	if b.Remote == nil && r.Ahead() {
		return b.neverPushed(r)
	}
	if stopped, err := b.pushMain(ctx, r); stopped || err != nil {
		return err
	}
	if n := r.Decision; n != nil && n.ApplyNow != nil && n.ApplyNow.AppliedAt != nil {
		// A person can have sent it there again during the push that went through. Nobody can
		// any more, so it ends by the result that is saved now.
		if r, err = b.Store.Get(id); err != nil {
			return err
		}
		if r.AppliesAgain() {
			if r, err = b.applyFirst(ctx, r); err != nil {
				return err
			}
		}
		_, err = b.Store.Transition(id, endState(r.Apply), store.From(store.Applying, nil))
		return err
	}
	res, err := b.converge(ctx, r)
	if err != nil {
		return err
	}
	_, err = b.Store.Transition(id, endState(&res), store.From(store.Applying, func(x *store.Request) error {
		x.SetResult(res)
		return nil
	}))
	return err
}

// converge asks the runtime to bring the plant to the merge. What names the units that run
// elsewhere is read first: without it nothing is applied, as the result would say applied of
// a unit that nothing here ran.
func (b *Builder) converge(ctx context.Context, r store.Request) (contract.ApplyResult, error) {
	name, err := b.elsewhere(ctx, r)
	if err != nil {
		if Ending(ctx) {
			return contract.ApplyResult{}, contract.ErrCutOff
		}
		return contract.ApplyResult{}, err
	}
	res, err := b.bring(ctx, r)
	if err == nil {
		b.nameLast(&res, r.Apply)
		b.tellPutBack(r, &res)
		name(&res)
	}
	return res, err
}

// elsewhere reads system.yaml as it was before and after r's merge, and gives what notes in
// a result the units of the change that another instance runs, and those that none runs.
func (b *Builder) elsewhere(ctx context.Context, r store.Request) (func(*contract.ApplyResult), error) {
	if b.System == nil {
		return func(*contract.ApplyResult) {}, nil
	}
	next, err := b.System(r.Merge)
	if err != nil {
		return nil, fmt.Errorf("reading system.yaml of the change: %w", err)
	}
	prev, err := b.System(r.Base)
	var refused system.Refused
	if errors.As(err, &refused) {
		prev = nil // one that this Reef refuses: the change may be what repairs it
	} else if err != nil {
		return nil, fmt.Errorf("reading system.yaml from before the change: %w", err)
	}
	d, err := b.WS.Diff(ctx, r.Base, r.Merge)
	if err != nil {
		return nil, fmt.Errorf("comparing the change: %w", err)
	}
	paths := make([]string, len(d))
	for i, f := range d {
		paths[i] = f.Path
	}
	away, local := system.Elsewhere(prev, next, b.Instance, touches(paths))
	idle, err := system.Unassigned(prev, next, Units(paths), func(unit string) (bool, error) {
		_, err := b.WS.File(ctx, r.Merge, "units/"+unit+"/nautilus.yaml", maxKeyFile)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if errors.Is(err, ErrNotFile) { // too large, say: it is there
			err = nil
		}
		return err == nil, err
	})
	if err != nil {
		return nil, fmt.Errorf("looking for the units that the change leaves without an instance: %w", err)
	}
	// Without the system.yaml from before, a unit that it now gives to this instance isn't seen.
	none := !local && (len(away) > 0 || len(idle) > 0 && prev != nil)
	return func(res *contract.ApplyResult) {
		// An apply brings every unit here to the merge, also one that was behind or down. With none
		// elsewhere, none here reads as "merged": nothing on the plant changed.
		acted := slices.ContainsFunc(res.Units, func(u contract.UnitApply) bool { return u.Action != contract.ActionNone })
		res.Elsewhere, res.NoneHere, res.Unassigned = away, none && (len(away) > 0 || !acted), idle
	}, nil
}

// touches says of a unit whether a change of these paths alters what it runs.
func touches(paths []string) func(unit string) bool {
	all := ChangedByUnit(paths)
	return func(unit string) bool {
		own, root := reconcile.Touches(all, unit)
		return own || root
	}
}

// nameLast has the line of a unit that is down and that this apply didn't bring up name the version
// that it ran last, for the starts to come (Start.back). It is never the one that just failed. old is
// the result before a click, nil for none: it can know what this Reef doesn't.
func (b *Builder) nameLast(res, old *contract.ApplyResult) {
	res.Units = slices.Clone(res.Units) // the start's result has them too
	for i := range res.Units {
		u := &res.Units[i]
		if u.OK || u.Commit != "" {
			continue
		}
		var last []string
		if b.Ran != nil {
			last = append(last, b.Ran(u.Unit))
		}
		if old != nil {
			for _, x := range old.Units {
				if x.Unit == u.Unit {
					last = append(last, x.Commit)
				}
			}
		}
		for _, c := range last {
			if u.Commit == "" && c != res.Commit {
				u.Commit = c
			}
		}
	}
}

func (b *Builder) bring(ctx context.Context, r store.Request) (contract.ApplyResult, error) {
	if res, first := b.byStart(r); res != nil {
		if first {
			b.say(r, "Reef ended in the middle of its apply. This result is from the start after that")
		}
		return *res, nil
	}
	d, err := b.WS.Diff(ctx, r.Base, r.Merge)
	if err != nil {
		return contract.ApplyResult{}, err
	}
	paths := make([]string, len(d))
	for i, f := range d {
		paths[i] = f.Path
	}
	if keepsChoice(r) {
		b.UsePutBack(r.ID, r.Merge, r.Decision.At)
	}
	res, aerr := b.Applier.Apply(ctx, contract.ApplyRequest{RequestID: r.ID, Commit: r.Merge, Prev: r.Base, Changed: ChangedByUnit(paths)})
	if errors.Is(aerr, contract.ErrCutOff) || aerr != nil && Ending(ctx) {
		return contract.ApplyResult{}, contract.ErrCutOff // it stays applying, and the next start goes on with it
	}
	if aerr != nil {
		b.Logf("builder: %s: apply: %v", r.ID, aerr)
		res = contract.ApplyResult{Commit: r.Merge, OK: false, Units: []contract.UnitApply{}, Error: shortText(aerr.Error())}
		if r.Apply != nil { // once more: no unit was touched, so each is as the last result says
			res.Units = append(res.Units, r.Apply.Units...)
		}
	}
	return res, nil
}

// recordRejection commits the rejected request's record file on main.
func (b *Builder) recordRejection(ctx context.Context, r store.Request) error {
	head, err := b.WS.Head(ctx)
	if err != nil {
		return err
	}
	trailers, err := withVia([][2]string{{"Reef-Request", r.ID}, {"Reef-Rejected-By", oneLine(r.Decision.By)}}, r)
	if err != nil {
		return err
	}
	what := "Rejected"
	if r.Decision.Withdrawn != "" {
		what = "Withdrawn" // no trailer names who had approved it: Merged takes that for a merge
	}
	c, err := b.WS.Record(ctx, MergeSpec{ID: r.ID, Onto: head, Record: Record(r),
		Message: fmt.Sprintf("%s: %s (request %s)", what, oneLine(r.Title), r.ID), Trailers: trailers})
	if err != nil {
		return err
	}
	b.stopTwin(r.ID)
	_, err = b.Store.Update(r.ID, func(x *store.Request) error {
		x.Record = c
		return nil
	})
	return err
}
