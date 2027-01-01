package builder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// The BYO remote: a change a person approved is staged, pushed to
// the remote as a branch, CI runs on it, and only a green CI lets Land move
// main to that exact commit. The remote's answer can stop an approval; it
// never makes one.

// CIState is the remote CI's verdict on one commit.
type CIState string

const (
	CIPending CIState = "pending"
	CIPass    CIState = "pass"
	CIFail    CIState = "fail"
)

// CIResult is what the remote's CI says about one commit. Seen is true once
// any required check exists for it (a missing CI is not a pass).
type CIResult struct {
	State  CIState
	Seen   bool
	Detail string
	URL    string
}

// RefusedError is a refusal that retrying doesn't change: a bad or
// unauthorised credential, a protected branch, a remote that holds commits
// Cuttle doesn't. The request goes back to review; a revert waits.
type RefusedError struct {
	Why      string
	Diverged bool
	Theirs   string // the commit that the remote's main is at, in full, when Diverged
	Here     bool   // Cuttle itself refuses to push it, whatever the server would say
}

func (e *RefusedError) Error() string {
	if e.Here {
		return e.Why
	}
	return "remote refused: " + e.Why
}

// AnnouncedError is a push of main that failed after the server took its go-ahead: the other
// instances can run the commit, and the server's main doesn't have it. Trying again helps
// once the server takes main, unless Refused says that no later try can get through.
type AnnouncedError struct {
	Why     string
	Refused *RefusedError
}

func (e *AnnouncedError) Error() string { return announcedText + e.Why }

func (e *AnnouncedError) Unwrap() error {
	if e.Refused == nil {
		return nil
	}
	return e.Refused
}

// Reached is what the git server has of a merge, as it answered just now.
type Reached struct {
	Main    bool // its main holds the merge
	GoAhead bool // a go-ahead landed that has an instance run it, or a version after it
}

// LookError is a look at the git server (Reached) that failed. Why is for the card, in a
// person's words; "" when the server gave no answer. Err has the whole of it, for the log.
type LookError struct {
	Why string
	Err error
}

func (e *LookError) Error() string { return e.Err.Error() }

func (e *LookError) Unwrap() error { return e.Err }

// unseen says on the card why a look failed.
func unseen(err error) string {
	why := "something failed on this machine, and Cuttle's log says what"
	var look *LookError
	if errors.As(err, &look) {
		if look.Why == "" {
			return "it gave no answer"
		}
		why = shortText(look.Why)
	}
	return "that couldn't be looked at: " + why
}

const announcedText = "remote: the git server took the go-ahead and not main, so the other instances can run this version already: "

// Remote is the customer's git remote and its CI. Every error text it
// returns has the credential scrubbed. Implemented by internal/remote.
type Remote interface {
	// CheckMain refuses (RefusedError, Diverged) unless the remote's main
	// is main's ancestor or equal to it. When Cuttle signs, it refuses too while the push
	// of main that comes later couldn't go through.
	CheckMain(ctx context.Context, head string) error
	// HeldHead is the newest commit on main (at or below head) the remote's
	// main holds: head itself, or the remote's main when head is ahead of
	// it. The same refusal as CheckMain when the remote's main is not an
	// ancestor of head. serve starts the plant on this and no later commit.
	HeldHead(ctx context.Context, head string) (string, error)
	// MainHolds says whether the remote's main is commit, or has it as an ancestor. A
	// remote without a main, or with one that Cuttle's repo lacks, is a no.
	MainHolds(ctx context.Context, commit string) (bool, error)
	// PushBranch pushes commit as cuttle/<id>, in place of what is there.
	PushBranch(ctx context.Context, id, commit string) error
	// KeepBranch is PushBranch without force: it never replaces a commit that isn't
	// below commit.
	KeepBranch(ctx context.Context, id, commit string) error
	// HasCI reports whether the git server has checks of its own to wait for. Without
	// them CI is never called, and nothing may say that a check passed.
	HasCI() bool
	// CI reads the required checks for commit.
	CI(ctx context.Context, commit string) (CIResult, error)
	// Signs reports whether each push of main takes a signed go-ahead for the instances
	// along. Main alone on the server isn't enough then.
	Signs() bool
	// Announced reports whether the server's go-ahead has every instance run commit, or a
	// version that comes after it. Always, when Cuttle doesn't sign.
	Announced(ctx context.Context, commit string) (bool, error)
	// Reached asks the server what it has of commit, whatever came of a push of it. An error:
	// that isn't known, and a LookError says why. Without a key it knows of no go-ahead.
	Reached(ctx context.Context, commit string) (Reached, error)
	// CanSign refuses a commit that couldn't get a go-ahead: it is asked before the commit
	// lands on main. Without a key it refuses only what a start with one left behind forbids.
	// Without ask the server isn't asked, and only what is known here counts: a revert that
	// goes ahead of a server that is down.
	CanSign(ctx context.Context, commit string, ask bool) error
	// PushMain pushes commit to the remote's main, fast-forward only, with its go-ahead
	// when Cuttle signs. nil: the server has all of it.
	PushMain(ctx context.Context, commit string) error
	// DeleteBranch removes cuttle/<id>.
	DeleteBranch(ctx context.Context, id string) error
}

// RemoteTimes are the CI wait's times; zero values take the defaults.
type RemoteTimes struct {
	Poll    time.Duration // between CI reads (10 s)
	Start   time.Duration // a required check must appear within this (3 min)
	Timeout time.Duration // CI must finish within this (30 min)
}

func (t RemoteTimes) withDefaults() RemoteTimes {
	if t.Poll == 0 {
		t.Poll = 10 * time.Second
	}
	if t.Start == 0 {
		t.Start = 3 * time.Minute
	}
	if t.Timeout == 0 {
		t.Timeout = 30 * time.Minute
	}
	return t
}

func remoteBranch(id string) string { return "cuttle/" + id }

func isRemoteFlag(k store.FlagKind) bool {
	return k == store.FlagCIFailed || k == store.FlagRemoteRefused || k == store.FlagRemoteDiverged || k == store.FlagRemoteStopped
}

func clearRemoteFlags(x *store.Request) {
	out := x.Flags[:0:0]
	for _, f := range x.Flags {
		if !isRemoteFlag(f.Kind) {
			out = append(out, f)
		}
	}
	x.Flags = out
}

// holdsMain is a request that must reach the remote before main moves
// again: its staged commit is out for CI, or it is merged and its push of
// main is still pending. No other approval is taken and no rejection is
// recorded meanwhile, so main can't move under the run, and no later commit
// can carry an unpushed one to the remote unseen.
func holdsMain(r store.Request) bool {
	if r.Remote == nil {
		return false
	}
	switch r.State {
	case store.Approved:
		return r.Remote.Phase == store.RemoteStaged || r.Remote.Phase == store.RemoteWaiting
	case store.Applying:
		return !r.Remote.MainPushed
	}
	return false
}

// remoteWait is the wait of r that Stop can end, as its phase: api.StopCI,
// api.StopPush, or "" for none.
func (b *Builder) remoteWait(r store.Request) string {
	switch {
	case b.Remote == nil || !stoppable(r):
		return ""
	case r.State == store.Approved:
		return api.StopCI
	}
	return api.StopPush
}

// stoppable: r holds main, and no person sent it onto the plant before the push. That one
// is on its way there, or runs there, and only the push ends its hold.
func stoppable(r store.Request) bool { return holdsMain(r) && !r.GoesNow() && !r.PushOwed() }

// holding reports whether any request holds main.
func holding(all []store.Request) bool {
	for _, r := range all {
		if holdsMain(r) {
			return true
		}
	}
	return false
}

// waitsForRemote is a revert that the remote's trouble keeps waiting. An ordinary
// request never does: it ends.
func (b *Builder) waitsForRemote(r store.Request) bool {
	return b.Remote != nil && !r.PlantNext() && r.RevertOf != "" && r.Remote != nil && r.Remote.Trouble != "" &&
		(r.State == store.Approved || r.State == store.Applying)
}

// noTrouble is for a request that ends, or goes back: it doesn't wait for the remote any more.
func noTrouble(x *store.Request) {
	if x.Remote != nil {
		x.Remote.Trouble = ""
	}
}

// remoteTurn narrows the approvals pick may take: the one holding main,
// and only when its next CI read is due. Without one, all but the reverts whose next
// try at the remote isn't due.
func (b *Builder) remoteTurn(approved []store.Request) []store.Request {
	for _, r := range approved {
		if !holdsMain(r) {
			continue
		}
		if b.pushWaits(r) {
			return nil
		}
		return []store.Request{r}
	}
	return slices.DeleteFunc(approved, func(r store.Request) bool { return b.waitsForRemote(r) && b.pushWaits(r) })
}

func (b *Builder) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// ciWait is how long until the soonest CI read, or try at the remote, is due, if any. The
// loop asks when it has nothing to do, so one that is past due is held up by something
// else: it looks again in a second, and doesn't spin.
func (b *Builder) ciWait() (time.Duration, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var best time.Time
	for _, d := range b.ciDue {
		if best.IsZero() || d.Before(best) {
			best = d
		}
	}
	if best.IsZero() {
		return 0, false
	}
	if d := best.Sub(b.now()); d > 0 {
		return d, true
	}
	return time.Second, true
}

// pushBackoff is the wait before the next try of a push of main that failed, or of any
// step of a revert that the remote didn't answer:
// Poll, doubling with each failure in a row, capped at 30 Polls (5 min by
// default), so a permanent failure doesn't hammer the remote.
func (b *Builder) pushBackoff(id string) time.Duration {
	poll := b.RemoteTimes.withDefaults().Poll
	b.mu.Lock()
	b.pushTries[id]++
	n := b.pushTries[id]
	b.mu.Unlock()
	d := poll
	for i := 1; i < n && d < 30*poll; i++ {
		d *= 2
	}
	return min(d, 30*poll)
}

func (b *Builder) clearPushTries(id string) {
	b.mu.Lock()
	delete(b.pushTries, id)
	b.mu.Unlock()
}

// pushWaits: a merged request whose retry of the push of main isn't due, or a revert
// whose next try at the remote isn't. One that a person sent onto the plant waits for
// neither, but for a rest after its step kept failing.
func (b *Builder) pushWaits(r store.Request) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	due, ok := b.ciDue[r.ID]
	if r.PlantNext() && !b.rest[r.ID] {
		return false
	}
	return ok && b.now().Before(due)
}

func (b *Builder) setDue(id string, d time.Time) {
	b.mu.Lock()
	b.ciDue[id] = d
	b.mu.Unlock()
}

func (b *Builder) clearDue(id string) {
	b.mu.Lock()
	delete(b.ciDue, id)
	b.mu.Unlock()
}

// dropStaged forgets a staged commit main has moved away from: its branch
// is deleted (best effort) and the approval starts over, so CI runs again
// on the new commit. A commit CI didn't see never lands.
func (b *Builder) dropStaged(ctx context.Context, r store.Request) (store.Request, error) {
	b.clearDue(r.ID)
	if b.Remote != nil {
		if err := b.Remote.DeleteBranch(ctx, r.ID); err != nil {
			b.Logf("builder: %s: deleting the remote branch: %v", r.ID, err)
		}
	}
	if err := b.WS.DropStage(ctx, r.ID); err != nil {
		b.Logf("builder: %s: dropping the staged ref: %v", r.ID, err)
	}
	return b.Store.Update(r.ID, func(x *store.Request) error {
		if err := stillApproved(*x, r); err != nil {
			return err
		}
		x.Remote = nil
		return nil
	})
}

// endRemote tidies a request that ended: its staged ref here and, unless it
// was applied (the push of main already deleted it), cuttle/<id> on the
// remote. Best effort: a failure is logged and nothing waits on it.
func (b *Builder) endRemote(ctx context.Context, r store.Request) {
	if b.Remote == nil {
		return
	}
	b.clearDue(r.ID)
	b.clearPushTries(r.ID)
	// A request whose Remote record was dropped (main moved) may still have
	// its staged ref: the ref goes whether or not there is a record. It goes first: a git
	// server that gives no answer can use up the time that ctx has.
	if err := b.WS.DropStage(ctx, r.ID); err != nil {
		b.Logf("builder: %s: dropping the staged ref: %v", r.ID, err)
	}
	if r.Remote != nil && r.State != store.Applied {
		if err := b.Remote.DeleteBranch(ctx, r.ID); err != nil {
			b.Logf("builder: %s: deleting the remote branch: %v", r.ID, err)
		}
	}
}

// viaRemote is the end of approved() with a remote: one step of stage,
// push, wait, land. Each call does one thing and saves it, so a restart
// resumes at the same point.
func (b *Builder) viaRemote(ctx context.Context, r store.Request, head string, spec MergeSpec) error {
	rg := r.Remote
	if rg == nil || rg.Phase == store.RemoteFailed {
		if err := b.checkMain(ctx, r, head); err != nil {
			return b.remoteStop(ctx, r, err)
		}
		b.clearPushTries(r.ID)
		staged, err := b.WS.Stage(ctx, spec)
		if err != nil {
			return err
		}
		if err := b.canSign(ctx, staged); err != nil {
			return b.remoteStop(ctx, r, err)
		}
		// Put back for a revert while the server had CI, and staged again without: it
		// waited for a check too.
		unsaid := !b.Remote.HasCI() && rg != nil && !rg.WithoutCI && strings.HasPrefix(rg.Detail, putBackNote)
		const known = "its wait for CI had been ended for a revert"
		out, err := b.Store.Update(r.ID, func(x *store.Request) error {
			if err := stillGoing(*x, r); err != nil {
				return err
			}
			clearRemoteFlags(x)
			x.Remote = &store.RemoteGate{Phase: store.RemoteStaged, Branch: remoteBranch(r.ID), Onto: head, Staged: staged, WithoutCI: !b.Remote.HasCI()}
			if unsaid {
				flagUnchecked(x, known)
			}
			return nil
		})
		if err == nil && unsaid {
			b.sayUnchecked(out, known)
		}
		return err
	}
	switch rg.Phase {
	case store.RemoteStaged:
		if err := b.ask(ctx, func(ctx context.Context) error { return b.Remote.PushBranch(ctx, r.ID, rg.Staged) }); err != nil {
			return b.remoteStop(ctx, r, err)
		}
		now := b.now().UTC()
		_, err := b.Store.Update(r.ID, func(x *store.Request) error {
			if err := stillGoing(*x, r); err != nil {
				return err
			}
			if x.Remote == nil || x.Remote.Staged != rg.Staged {
				return &store.WrongStateError{State: x.Shown(), Why: "its staged commit was dropped"}
			}
			x.Remote.Phase, x.Remote.PushedAt, x.Remote.AtBranch = store.RemoteWaiting, &now, rg.Staged
			x.Remote.Trouble, x.Remote.Detail = "", ""
			return nil
		})
		if err == nil {
			b.clearPushTries(r.ID)
			due := b.now()
			if b.Remote.HasCI() {
				due = due.Add(b.RemoteTimes.Poll)
			}
			b.setDue(r.ID, due)
		}
		return err
	case store.RemoteWaiting:
		return b.waitCI(ctx, r, spec)
	}
	return fmt.Errorf("builder: %s: remote phase %q", r.ID, rg.Phase)
}

// checkMain asks the remote whether its main is still where Cuttle's is. A revert waits
// for a remote that is down, so it asks briefly: git's own limit is 2 min, which nothing
// else in the loop would get past.
func (b *Builder) checkMain(ctx context.Context, r store.Request, head string) error {
	if r.RevertOf != "" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, revertAsks)
		defer cancel()
	}
	return b.ask(ctx, func(ctx context.Context) error { return b.Remote.CheckMain(ctx, head) })
}

const revertAsks = 15 * time.Second

func (b *Builder) canSign(ctx context.Context, commit string) error {
	return b.ask(ctx, func(ctx context.Context) error { return b.Remote.CanSign(ctx, commit, true) })
}

func (b *Builder) waitCI(ctx context.Context, r store.Request, spec MergeSpec) error {
	rg := r.Remote
	now := b.now().UTC()
	// Without CI there is nothing to wait for but the remote's main: res passes, and no
	// word about it reaches anybody.
	hasCI := b.Remote.HasCI()
	res := CIResult{State: CIPass}
	var err error
	if hasCI {
		err = b.ask(ctx, func(ctx context.Context) (err error) {
			res, err = b.Remote.CI(ctx, rg.Staged)
			return err
		})
	}
	if errors.Is(err, errPutOff) {
		return err
	}
	var ref *RefusedError
	if errors.As(err, &ref) || err != nil && r.RevertOf != "" {
		return b.remoteStop(ctx, r, err)
	}
	if err != nil {
		// A CI API that is down is not a verdict: keep waiting, until the
		// overall timeout says CI never answered.
		b.Logf("builder: %s: reading CI: %v", r.ID, err)
		res = CIResult{State: CIPending, Detail: "CI status unavailable: " + shortText(err.Error())}
	}
	if res.State == CIPass && err == nil {
		// The remote's main may have moved during the wait: ask once more
		// while local main is still untouched, so a push of main can't be
		// refused after Land. A refusal ends it; a git-side blip right at
		// green is not a verdict either: keep waiting, like a CI read
		// error, under the same overall timeout.
		cerr := b.checkMain(ctx, r, rg.Onto)
		if cerr == nil {
			cerr = b.canSign(ctx, rg.Staged) // staged by a Cuttle without a key, perhaps
		}
		if cerr != nil {
			if errors.Is(cerr, errPutOff) {
				return cerr
			}
			var ref *RefusedError
			if errors.As(cerr, &ref) || r.RevertOf != "" {
				return b.remoteStop(ctx, r, cerr)
			}
			b.Logf("builder: %s: checking the remote's main: %v", r.ID, cerr)
			err = cerr
			said := "the remote's main can't be read: " + shortText(cerr.Error())
			if hasCI {
				said = "CI passed; " + said
			}
			res = CIResult{State: CIPending, Seen: true, URL: res.URL, Detail: said}
		}
	}
	since := *rg.PushedAt
	if rg.Trouble != "" && !stillCI(rg.Trouble, res) {
		// The remote answers again, or CI has begun, or runs once more: what CI had no
		// chance to say doesn't count.
		since = now
		b.clearPushTries(r.ID)
	}
	elapsed := now.Sub(since)
	switch {
	case res.State == CIPass && err == nil:
		boxes, err := b.freezeFor(ctx, r, rg.Staged)
		if err != nil {
			return err
		}
		// Land and the move to applying are one step against a person's
		// stop (Stop takes the same lock): never main moved with the
		// request sent back to review.
		// The same goes for a person's ApplyNow (clickMu): a commit that lands here doesn't
		// say that it was applied before the push, so it lands before that click, or not at all.
		b.landMu.Lock()
		b.clickMu.Lock()
		unlock := func() { b.clickMu.Unlock(); b.landMu.Unlock() }
		cur, gerr := b.Store.Get(r.ID)
		if gerr != nil {
			unlock()
			return gerr
		}
		if stillGoing(cur, r) != nil || cur.Remote == nil || cur.Remote.Staged != rg.Staged {
			unlock()
			b.clearDue(r.ID)
			return nil // stopped meanwhile
		}
		all, gerr := b.Store.List()
		if gerr != nil {
			unlock()
			return gerr
		}
		if rv, _ := b.goesPast(b.live(all)); rv != nil {
			unlock()
			// A revert was approved meanwhile. The next step puts this one back (makeWay)
			// at once, without waiting for its next CI read; if that fails, the loop
			// doesn't spin.
			b.setDue(r.ID, b.now().Add(b.RemoteTimes.Poll))
			return nil
		}
		merged, err := b.WS.Land(ctx, spec, rg.Staged)
		if err == nil && merged != rg.Staged {
			err = fmt.Errorf("builder: %s: landed %s, not the staged %s", r.ID, merged, rg.Staged)
		}
		if err == nil {
			b.clearDue(r.ID)
			err = b.markApplying(r.ID, merged, boxes)
		}
		unlock()
		if err != nil {
			return err
		}
		return b.apply(ctx, r.ID)
	case res.State == CIFail:
		return b.ciFailed(ctx, r, store.TroubleCIRed, shortText(res.Detail), res.URL)
	case !res.Seen && err == nil && elapsed > b.RemoteTimes.Start:
		return b.ciFailed(ctx, r, store.TroubleCINone, fmt.Sprintf("no required check appeared within %s: is the workflow on this branch?", b.RemoteTimes.Start), "")
	case elapsed > b.RemoteTimes.Timeout && !hasCI:
		why := fmt.Sprintf("the git server's main couldn't be read for %s", b.RemoteTimes.Timeout)
		return b.backToReview(ctx, r, store.FlagRemoteStopped, why, why, "")
	case elapsed > b.RemoteTimes.Timeout:
		return b.ciFailed(ctx, r, store.TroubleCIRunning, fmt.Sprintf("CI didn't finish within %s", b.RemoteTimes.Timeout), res.URL)
	}
	_, uerr := b.Store.Update(r.ID, func(x *store.Request) error {
		if err := stillGoing(*x, r); err != nil {
			return err
		}
		if x.Remote == nil || x.Remote.Staged != rg.Staged {
			return &store.WrongStateError{State: x.Shown(), Why: "its staged commit was dropped"}
		}
		x.Remote.CheckedAt, x.Remote.PushedAt, x.Remote.Trouble = &now, &since, ""
		x.Remote.Detail, x.Remote.URL = shortText(res.Detail), safeURL(res.URL)
		if hasCI {
			// CI reads it after all. A later restart without CI says so again.
			x.Remote.WithoutCI = false
			dropFlag(x, store.FlagUnchecked)
		}
		return nil
	})
	b.setDue(r.ID, b.now().Add(b.RemoteTimes.Poll))
	return uerr
}

// stillCI: CI's answer is the one that t, the revert's trouble, already says.
func stillCI(t store.Trouble, res CIResult) bool {
	switch t {
	case store.TroubleCIRed:
		return res.State == CIFail
	case store.TroubleCINone:
		return res.State == CIPending && !res.Seen
	case store.TroubleCIRunning:
		return res.State == CIPending && res.Seen
	}
	return false
}

const ciHeld = "the git server's CI didn't let this through, so this waits and asks again: "

// onItsWay: the staged commit is out, and not yet merged.
func onItsWay(g *store.RemoteGate) bool {
	return g.Phase == store.RemoteStaged || g.Phase == store.RemoteWaiting
}

// dropCIWords takes out of g what CI said or was waited for. It is for a record from
// when the git server had CI, once it has none.
func dropCIWords(g *store.RemoteGate) {
	switch {
	case strings.HasPrefix(string(g.Trouble), "ci-"):
		g.Trouble, g.Detail = "", ""
	case g.Trouble == "" && g.CheckedAt != nil:
		g.Detail = ""
	}
	g.URL = ""
}

// lastKnown is what was last heard of the check that g waited for.
func lastKnown(g *store.RemoteGate) string {
	switch {
	case g.Trouble == store.TroubleCIRed:
		return "the check had FAILED: " + strings.TrimPrefix(g.Detail, ciHeld)
	case g.Trouble == store.TroubleCINone:
		return "no required check had appeared"
	case g.Trouble == store.TroubleCIRunning:
		return "the check had not finished in time"
	case g.Detail != "" && (g.Trouble != "" || g.CheckedAt != nil):
		return g.Detail
	case g.CheckedAt != nil:
		return "the check had not finished"
	}
	return "no answer from the check had been read"
}

// flagUnchecked keeps on the request that it goes on without the git server's check: the
// activity is gone with the next restart, and the flags are not.
func flagUnchecked(x *store.Request, known string) {
	dropFlag(x, store.FlagUnchecked)
	x.Flags = addFlag(x.Flags, store.Flag{Kind: store.FlagUnchecked, Severity: store.Amber, Detail: uncheckedText(known)})
}

func dropFlag(x *store.Request, kind store.FlagKind) {
	x.Flags = slices.DeleteFunc(slices.Clone(x.Flags), func(f store.Flag) bool { return f.Kind == kind })
}

func uncheckedText(known string) string {
	return "goes on without the git server's check: serve now runs with --remote-no-ci. Last known: " + strings.TrimRight(known, ".")
}

func (b *Builder) sayUnchecked(r store.Request, known string) {
	t := uncheckedText(known)
	b.say(r, strings.ToUpper(t[:1])+t[1:])
}

// goesOnWithoutCI says once, on the request's activity and in a flag, that one which was staged while
// the git server had CI goes on without that check: serve was restarted with
// --remote-no-ci. A check that had failed is named, so that it isn't dropped in silence.
// The record and the flag are saved first, so it is never said twice.
func (b *Builder) goesOnWithoutCI(r store.Request) (store.Request, error) {
	g := r.Remote
	if b.Remote == nil || b.Remote.HasCI() || g == nil || g.WithoutCI || !onItsWay(g) || r.GoesNow() {
		return r, nil
	}
	known := lastKnown(g)
	out, err := b.Store.Update(r.ID, func(x *store.Request) error {
		if err := stillGoing(*x, r); err != nil {
			return err
		}
		if x.Remote == nil || x.Remote.Staged != g.Staged {
			return &store.WrongStateError{State: x.Shown(), Why: "its staged commit was dropped"}
		}
		dropCIWords(x.Remote)
		x.Remote.WithoutCI = true
		flagUnchecked(x, known)
		return nil
	})
	if err != nil {
		return r, err
	}
	b.sayUnchecked(out, known)
	return out, nil
}

// ciFailed sends the request back to review: the person approved, the
// second gate said no. Main and the remote's main are untouched. A revert waits where it
// is, with its branch, and CI is read again: somebody can run it once more there.
func (b *Builder) ciFailed(ctx context.Context, r store.Request, trouble store.Trouble, detail, url string) error {
	if r.RevertOf != "" {
		now := b.now().UTC()
		return b.keepWaiting(r, trouble, ciHeld+detail, func(g *store.RemoteGate) {
			g.CheckedAt, g.URL = &now, safeURL(url)
		})
	}
	return b.backToReview(ctx, r, store.FlagCIFailed, "CI failed: "+detail, detail, url)
}

func (b *Builder) backToReview(ctx context.Context, r store.Request, kind store.FlagKind, flagText, detail, url string) error {
	b.clearDue(r.ID)
	if err := b.Remote.DeleteBranch(ctx, r.ID); err != nil {
		b.Logf("builder: %s: deleting the remote branch: %v", r.ID, err)
	}
	_, err := b.Store.Transition(r.ID, store.Review, store.From(store.Approved, func(x *store.Request) error {
		if err := stillGoing(*x, r); err != nil {
			return err
		}
		if err := sendBack(r.ID, kind, flagText, detail, url)(x); err != nil {
			return err
		}
		x.Remote.WithoutCI = !b.Remote.HasCI()
		return nil
	}))
	if err == nil {
		if derr := b.WS.DropStage(ctx, r.ID); derr != nil {
			b.Logf("builder: %s: dropping the staged ref: %v", r.ID, derr)
		}
	}
	return err
}

func sendBack(id string, kind store.FlagKind, flagText, detail, url string) func(*store.Request) error {
	return func(x *store.Request) error {
		x.Decision, x.Stays = nil, nil
		clearRemoteFlags(x)
		x.Flags = addFlag(x.Flags, store.Flag{Kind: kind, Severity: store.Red, Detail: flagText})
		x.Remote = &store.RemoteGate{Phase: store.RemoteFailed, Branch: remoteBranch(id), Detail: detail, URL: safeURL(url)}
		return nil
	}
}

// Stop is a person's stop of a request that holds main, or their withdrawal of one
// that doesn't (withdraw); the Service has checked who. For a stop, s.Phase is the
// wait the person saw: "ci" or "push". A request that has moved on (green and landed,
// pushed, applied) is wrong_state and nothing changes. A CI wait goes back to review, as a failed CI does: its
// decision is cleared, so it must be approved again. A merged request whose
// push of main is pending ends as endUnpushed says, with the last reason; main
// keeps the commit, as for a refused push. It runs under the same lock as
// Land and the push of main, so the stop and the move never interleave.
func (b *Builder) Stop(ctx context.Context, id, by string, s api.StopBody) (store.Request, error) {
	if s.Phase == api.StopChecks || s.Phase == api.StopMerge {
		return b.withdraw(ctx, id, by, s)
	}
	if b.Remote == nil {
		return store.Request{}, &store.WrongStateError{Why: "no remote wait to stop"}
	}
	b.init()
	b.landMu.Lock()
	cur, err := b.Store.Get(id)
	if err != nil {
		b.landMu.Unlock()
		return store.Request{}, err
	}
	moved := &store.WrongStateError{State: cur.Shown(), Why: "the request has moved on from the wait the stop meant"}
	if !stoppable(cur) || (s.Phase == api.StopCI) != (cur.State == store.Approved) {
		b.landMu.Unlock()
		return store.Request{}, moved
	}
	var out store.Request
	if cur.State == store.Approved {
		// A crash between Land and the store write leaves it approved with
		// its commit on main: that one is not a CI wait any more.
		if _, merged, merr := b.WS.Merged(ctx, id); merr != nil || merged {
			b.landMu.Unlock()
			if merr != nil {
				return store.Request{}, merr
			}
			return store.Request{}, moved
		}
		out, err = b.Store.Transition(id, store.Review, store.From(store.Approved, func(x *store.Request) error {
			if !stoppable(*x) {
				return moved
			}
			kind, said := store.FlagCIFailed, "stopped by "+oneLine(by)+" while CI ran"
			if !b.Remote.HasCI() {
				kind, said = store.FlagRemoteStopped, "stopped by "+oneLine(by)+" before it was merged"
			}
			if err := sendBack(id, kind, said, "stopped by "+oneLine(by), "")(x); err != nil {
				return err
			}
			x.Remote.WithoutCI = !b.Remote.HasCI()
			return nil
		}))
	} else {
		out, err = b.endUnpushed(ctx, cur, nil, func(x *store.Request) (string, error) {
			if !stoppable(*x) {
				return "", moved
			}
			how := "stopped by " + oneLine(by)
			why := strings.TrimPrefix(strings.TrimPrefix(x.Remote.Detail, "merged, push pending: "), announcedText)
			if why != "" {
				how += " (last error: " + shortText(why) + ")"
			}
			return how, nil
		})
		if errors.Is(err, errArrived) {
			b.clearDue(id) // the loop finds the same, and goes on with it
			b.Wake()
			err = moved
		} else if errors.Is(err, errPutOff) {
			err = &store.WrongStateError{State: cur.Shown(), Why: "a person puts something on the plant now, so the push wasn't stopped: try again"}
		}
	}
	b.landMu.Unlock()
	if err != nil {
		return store.Request{}, err
	}
	b.clearDue(id)
	b.clearPushTries(id)
	b.Wake()
	// Best effort, outside the lock: the remote's branch, the staged ref and
	// (for an ended request) the agent dir, as every other ending does.
	b.endRemote(ctx, out)
	if out.State.Terminal() {
		os.RemoveAll(filepath.Join(b.State, "agent", id))
	}
	return out, nil
}

const staysOnMain = ". The change stays on main and goes out with the next approval unless it is reverted"

// While the change is on its way from one instance to the next nothing else is approved onto main, so the next approval
// takes nothing along.
const staysOnMainAlone = ". The change stays on main, and nothing else lands until it is tried again or reverted"

// errArrived: the push that a person stops has gone through.
var errArrived = errors.New("the git server has it")

// endUnpushed ends r, which is merged here and whose push of main didn't get through. how says
// what ended it. The server is asked first what it has: a push can have arrived whose answer
// was lost, or that Cuttle didn't live to read. refused is the error of the push that ends it;
// nil: a person stops it, and then one that has all arrived doesn't end (errArrived).
//
// It is saved as apply-failed with no unit, as nothing here had it; when the server has its
// go-ahead, or can have it, the units that other instances can run it on are named too, and it
// is shown as unconfirmed (Shown).
func (b *Builder) endUnpushed(ctx context.Context, r store.Request, refused error, how func(x *store.Request) (string, error)) (store.Request, error) {
	stop := refused == nil
	var has Reached
	asked := b.ask(ctx, func(ctx context.Context) (err error) {
		ctx, cancel := context.WithTimeout(ctx, revertAsks)
		defer cancel()
		has, err = b.Remote.Reached(ctx, r.Merge)
		return err
	})
	switch {
	case ctx.Err() != nil:
		return store.Request{}, ctx.Err()
	case errors.Is(asked, errPutOff):
		return store.Request{}, asked
	case asked != nil:
		b.Logf("builder: %s: asking the git server what it has of it: %v", r.ID, asked)
	case stop && has.Main && (has.GoAhead || !b.Remote.Signs()):
		return store.Request{}, errArrived
	}
	var landed *AnnouncedError // by the push that ends it, as an earlier one's is saved
	told := r.Remote.Announced || errors.As(refused, &landed) || has.GoAhead
	byHand := ""
	if ref := (*RefusedError)(nil); errors.As(refused, &ref) && ref.Diverged {
		byHand = " Before that, somebody who may change the git server's main has to put it back to a commit that Cuttle made."
	}
	name := func(*contract.ApplyResult) {}
	if told || asked != nil && b.Remote.Signs() {
		var err error
		if name, err = b.elsewhere(ctx, r); err != nil {
			return store.Request{}, err // it still waits, so this can be tried again
		}
	}
	return b.Store.Transition(r.ID, store.ApplyFailed, store.From(store.Applying, func(x *store.Request) error {
		x.Remote.Announced, x.Remote.NotKnown = told, asked != nil
		if o := x.Rollout; o.Open() && len(o.Tries) == 1 && !told && asked == nil && !has.Main {
			o.End = store.RolloutNever
		}
		said, err := how(x)
		if err != nil {
			return err
		}
		said = strings.TrimRight(said, ".")
		if !stop && (told || asked != nil) {
			said = "refused: " + said
		}
		res := contract.ApplyResult{Commit: x.Merge, OK: false, Units: []contract.UnitApply{}}
		name(&res)
		here, next, stays := "", "", staysOnMain
		with, takes, everywhere := "with the next approval", "The next approval takes it there", "Once a push gets through again, the next approval takes the change everywhere"
		alone := x.Rollout.Open()
		if alone {
			with, takes, stays = "when it is tried again", "Trying it again takes it there", staysOnMainAlone
			everywhere = "Tried again, it goes out once a push gets through"
		}
		if !res.NoneHere {
			here = " The units here don't have it."
			next = " They get it " + with + "." + byHand
		} else if byHand != "" {
			if next = " The next approval goes on from it."; alone {
				next = " Trying it again goes on from it."
			}
			next += byHand
		}
		itsMain := "its main doesn't have the change"
		if has.Main {
			itsMain = "its main has the change"
		} else if asked != nil {
			itsMain = "whether its main has the change isn't known, as " + unseen(asked)
		}
		after := "" // the last words of a card have no full stop
		if byHand != "" {
			after = "." + strings.TrimSuffix(byHand, ".")
		}
		switch {
		case told && len(res.Elsewhere) == 0:
			said = "merged here. The git server has its go-ahead, which reaches no unit of another instance, and " + itsMain + ". The push was " + said
			if has.Main {
				said += ". The units get it " + with + " unless it is reverted" + after
			} else {
				said += stays
			}
		case told && has.Main:
			said = "Other instances can run this change already (" + contract.AwayText(res.Elsewhere) + "): the git server took its go-ahead, and " + itsMain + "." + here +
				next + " A revert takes it back from the other instances. The push was " + said
		case told:
			said = "Other instances can run this change already (" + contract.AwayText(res.Elsewhere) + "): the git server took its go-ahead, and " + itsMain + "." + here +
				" " + takes + ", once the git server lets main in; a revert takes it back from the other instances. The push was " + said
		case asked != nil && len(res.Elsewhere) > 0:
			what := "the git server has this change"
			if has.Main {
				what = "the git server has the go-ahead of this change, which its main has"
			}
			said = "It isn't known whether " + what + ", as " + unseen(asked) + ". If it does, other instances can run it (" + contract.AwayText(res.Elsewhere) + ")." + here +
				" " + everywhere + ", and a revert takes it back everywhere. The push was " + said
		case asked != nil:
			said = "merged here. It isn't known whether the git server has it, as " + unseen(asked) + ". The push was " + said + stays
		case has.Main && b.Remote.Signs():
			said = "merged here. The git server's main has it, without a go-ahead for the other instances: " + said + ". The units get it " + with + " unless it is reverted" + after
		case has.Main:
			said = "merged here. The git server's main has it: " + said + ". The units get it " + with + " unless it is reverted" + after
		case stop:
			said = "merged here, not pushed: " + said + stays
		default:
			said = "merged here, not pushed: " + said
		}
		x.Remote.Trouble, x.Remote.Detail = "", said
		x.SetResult(res)
		return nil
	}))
}

// markCarried tells the requests that ended with their commit on local main only (apply-failed,
// or a revert applied before its push, in a time without a remote) that a later push has carried it to the remote.
func (b *Builder) markCarried(ctx context.Context, by string) {
	all, err := b.Store.List()
	if err != nil {
		return
	}
	for _, x := range all {
		if x.ID == by || x.State != store.ApplyFailed && x.State != store.Applied || x.Remote == nil || x.Remote.MainPushed || x.Merge == "" {
			continue
		}
		if _, merged, err := b.WS.Merged(ctx, x.ID); err != nil || !merged {
			continue
		}
		_, err := b.Store.Update(x.ID, func(y *store.Request) error {
			if y.State != x.State || y.Remote == nil || y.Remote.MainPushed {
				return errNoChange
			}
			y.Remote.MainPushed = true
			y.Remote.Detail = "pushed to the remote with " + by + " (its push carried this commit)"
			switch {
			case y.Shown() == store.Unconfirmed && y.Apply.NoneHere:
			case y.Shown() == store.Unconfirmed:
				y.Remote.Detail += "; the units here get it with " + by + "'s apply"
			case y.State == store.ApplyFailed:
				y.Remote.Detail += "; it goes live with " + by + "'s apply"
			}
			return nil
		})
		if err != nil && !errors.Is(err, errNoChange) {
			b.Logf("builder: %s: noting the push that carried it: %v", x.ID, err)
		}
	}
}

// dropWaiting takes away what noteWaiting said of a holder that has reached the remote: its rollout goes on
// holding main, and the turn line says that (waitingTurn).
func (b *Builder) dropWaiting(all []store.Request) {
	stale := func(r store.Request) bool {
		return r.State == store.Approved && r.Remote != nil && r.Remote.Phase == store.RemoteFailed && r.Remote.Trouble == "" &&
			strings.HasPrefix(r.Remote.Detail, waitsNote)
	}
	for _, r := range all {
		if !stale(r) {
			continue
		}
		_, err := b.Store.Update(r.ID, func(x *store.Request) error {
			if !stale(*x) {
				return errNoChange
			}
			x.Remote.Detail = ""
			return nil
		})
		if err != nil && !errors.Is(err, errNoChange) {
			b.Logf("builder: %s: dropping what it waited for: %v", r.ID, err)
		}
	}
}

// waitsNote begins what noteWaiting says.
const waitsNote = "waits "

// noteWaiting says on each approval that waits behind the holder of main
// what it waits for. Behind a revert, one that was put back keeps saying so: its turn
// line names the revert. Behind any other holder it doesn't: no turn line says that.
func (b *Builder) noteWaiting(all []store.Request) {
	if b.Remote == nil {
		return
	}
	holder, byRevert, ahead := "", false, false
	for _, r := range all {
		if holdsMain(r) {
			holder, byRevert, ahead = r.ID, r.RevertOf != "", r.GoesNow() || r.PushOwed()
			break
		}
	}
	if holder == "" {
		if rolling(all) != nil {
			b.dropWaiting(all)
		}
		return
	}
	msg := waitsNote + "for " + holder + " to reach the remote"
	if ahead {
		msg = waitsNote + "until the git server has the revert " + holder
	}
	for _, r := range all {
		if r.State != store.Approved || r.ID == holder || b.waitsForRemote(r) || byRevert && wasPutBack(r) || (r.Remote != nil && (r.Remote.Phase != store.RemoteFailed || r.Remote.Detail == msg)) {
			continue
		}
		_, err := b.Store.Update(r.ID, func(x *store.Request) error {
			if x.State != store.Approved || byRevert && wasPutBack(*x) || (x.Remote != nil && x.Remote.Phase != store.RemoteFailed) {
				return errNoChange
			}
			if x.Remote == nil {
				x.Remote = &store.RemoteGate{Phase: store.RemoteFailed, Branch: remoteBranch(x.ID)}
			}
			x.Remote.Detail = msg
			return nil
		})
		if err != nil && !errors.Is(err, errNoChange) {
			b.Logf("builder: %s: noting what it waits for: %v", r.ID, err)
		}
	}
}

// remoteStop handles an error from the remote step: a refusal goes back to
// review with a flag; anything else is a step error (retried). A revert waits instead,
// whatever the remote said. A call that a
// person's ApplyNow ended says nothing of the remote, and leaves no word on r.
func (b *Builder) remoteStop(ctx context.Context, r store.Request, err error) error {
	if errors.Is(err, errPutOff) {
		return err
	}
	var ref *RefusedError
	refused := errors.As(err, &ref)
	if r.RevertOf != "" && ctx.Err() == nil {
		return b.waitForRemote(ctx, r, err)
	}
	if !refused {
		return err
	}
	kind := store.FlagRemoteRefused
	if ref.Diverged {
		kind = store.FlagRemoteDiverged
	}
	why := shortText(ref.Why)
	said := "the remote refused: " + why
	if ref.Here {
		said = why
	}
	return b.backToReview(ctx, r, kind, said, why, "")
}

// waitForRemote keeps the revert r approved where it is on its way, and sets its next
// try. That isn't an error of the step, however often it happens: the bad change is on
// the plant meanwhile, and only the remote, or a person, can end the wait.
func (b *Builder) waitForRemote(ctx context.Context, r store.Request, err error) error {
	theirs := ""
	who := "the git server or its CI"
	if !b.Remote.HasCI() {
		who = "the git server"
	}
	trouble, detail := store.TroubleDown, who+" gives no answer, so this waits and asks again: "+shortText(err.Error())
	var ref *RefusedError
	switch {
	case errors.As(err, &ref) && ref.Diverged:
		theirs = ref.Theirs
		trouble, detail = store.TroubleDiverged, "somebody else changed main at the git server, so this waits and asks again: "+shortText(ref.Why)
	case ref != nil:
		trouble, detail = store.TroubleRefused, "the git server refuses it, so this waits and asks again: "+shortText(ref.Why)
		if ref.Here {
			detail = "it can't go to the git server, so this waits and tries again: " + shortText(ref.Why)
		}
	}
	if err := b.keepWaiting(r, trouble, detail, func(g *store.RemoteGate) { g.Theirs = theirs }); err != nil || theirs == "" {
		return err
	}
	return b.keepOurs(ctx, r.ID)
}

// keepWaiting saves why the approved revert r waits, and when it is tried again. also: what
// else is new in its record.
func (b *Builder) keepWaiting(r store.Request, trouble store.Trouble, detail string, also func(*store.RemoteGate)) error {
	b.Logf("builder: %s: the revert waits (%s): %s", r.ID, trouble, detail)
	_, uerr := b.Store.Update(r.ID, func(x *store.Request) error {
		if err := stillGoing(*x, r); err != nil {
			return err
		}
		if (x.Remote == nil) != (r.Remote == nil) || x.Remote != nil && x.Remote.Staged != r.Remote.Staged {
			return &store.WrongStateError{State: x.Shown(), Why: "its staged commit was dropped"}
		}
		if x.Remote == nil {
			x.Remote = &store.RemoteGate{Phase: store.RemoteFailed, Branch: remoteBranch(x.ID), WithoutCI: !b.Remote.HasCI()}
		}
		x.Remote.Trouble, x.Remote.Detail = trouble, detail
		also(x.Remote)
		return nil
	})
	if uerr == nil {
		b.setDue(r.ID, b.now().Add(b.pushBackoff(r.ID)))
	}
	return uerr
}

// pushMain makes the remote's main hold the merge before anything is
// applied: the plant never runs a commit the remote lacks, but for a revert that a person
// sent there first (applyFirst), whose push is owed until it is through. A request with
// no remote record was merged before remote mode and is left alone.
func (b *Builder) pushMain(ctx context.Context, r store.Request) (stopped bool, err error) {
	if r.Remote == nil || r.Remote.MainPushed {
		return false, nil
	}
	if b.Remote == nil {
		return false, fmt.Errorf("builder: %s: merged through a remote, and remote mode is off", r.ID)
	}
	b.landMu.Lock()
	defer b.landMu.Unlock()
	if cur, gerr := b.Store.Get(r.ID); gerr != nil || cur.State != store.Applying {
		return true, gerr // stopped meanwhile
	}
	ahead := r.Ahead()
	over, err := b.firstPush(ctx, r)
	defer over()
	if err != nil {
		// As any other failure below: it is tried again.
	} else if ahead {
		err = b.ask(ctx, func(ctx context.Context) error { return b.pushAhead(ctx, r) })
	} else {
		err = b.ask(ctx, func(ctx context.Context) error { return b.Remote.PushMain(ctx, r.Merge) })
	}
	if err != nil {
		if ctx.Err() != nil && ahead {
			return true, ctx.Err()
		}
		if errors.Is(err, errPutOff) {
			return true, err
		}
		var ref *RefusedError
		if errors.As(err, &ref) && r.RevertOf == "" {
			_, terr := b.endUnpushed(ctx, r, err, func(x *store.Request) (string, error) {
				return shortText(ref.Why), nil
			})
			return true, terr
		}
		// Not a refusal: a network blip, a 5xx. The commit is on local
		// main and was CI'd, so the request keeps waiting to push it: no
		// count toward MaxErrors, nothing applied, the card says why. A revert waits after
		// a refusal too: a person can put that right, or send it onto the plant.
		b.Logf("builder: %s: pushing main: %v", r.ID, err)
		var told *AnnouncedError
		announced := errors.As(err, &told)
		trouble, reason, theirs := store.TroubleDown, err.Error(), ""
		if ref != nil {
			trouble, reason, theirs = b.pushTrouble(ctx, r, ref)
		}
		where := "merged"
		if ahead {
			where = "on the plant"
			if r.Apply != nil && len(r.Apply.Elsewhere) > 0 {
				where = "sent to the plant; " + contract.AwayText(r.Apply.Elsewhere)
			}
			if !allRunIt(r.Apply) {
				where = "not on every unit"
			}
			if r.Remote.Trouble != trouble {
				b.say(r, "Its push to the git server didn't go through ("+whyNow(trouble)+")")
			}
		}
		reason = where + ", push pending: " + shortText(reason)
		up, checks, url := false, "", ""
		// When Cuttle itself holds main back, nobody is to let it in by hand: no branch.
		if ref != nil && !ref.Here {
			if up, checks, url = b.offerBranch(ctx, r); !up && r.Remote.AtBranch == "" {
				checks = noBranch(r.ID)
			}
		}
		_, uerr := b.Store.Update(r.ID, func(x *store.Request) error {
			if x.Remote == nil {
				return errNoChange
			}
			x.Remote.Detail = reason + checks
			x.Remote.Announced = x.Remote.Announced || announced // a later failure takes nothing back
			if ref != nil && ref.Here {
				x.Remote.AtBranch = "" // one from before: GitFix gives no command
			}
			if x.RevertOf != "" {
				x.Remote.Trouble, x.Remote.Theirs = trouble, theirs
			}
			if up {
				now := b.now().UTC()
				x.Remote.Phase, x.Remote.Staged, x.Remote.PushedAt, x.Remote.URL = store.RemoteWaiting, r.Merge, &now, url
				x.Remote.AtBranch = r.Merge
			}
			return nil
		})
		b.setDue(r.ID, b.now().Add(b.pushBackoff(r.ID)))
		return true, uerr
	}
	b.clearDue(r.ID)
	b.clearPushTries(r.ID)
	b.carried(ctx, r.Merge)
	b.markCarried(ctx, r.ID) // before this request's own update: it stays the newest pushed
	write, late := b.Store.Update, false
	if r.RevertOf != "" {
		write = b.Store.UpdateApplyNow
	}
	_, err = write(r.ID, func(x *store.Request) error {
		if x.Remote == nil {
			return errNoChange
		}
		if late = x.GoesNow(); late {
			// The click came during this push: nothing went onto the plant before it.
			d := *x.Decision
			d.ApplyNow = nil
			x.Decision = &d
		}
		x.Remote.MainPushed, x.Remote.Announced = true, false
		x.Remote.Trouble, x.Remote.Detail = "", ""
		return nil
	})
	if err != nil {
		return false, err
	}
	if late {
		b.say(r, "The git server took it first after all: it goes onto the plant as any other")
	}
	if ahead {
		b.say(r, "The git server has it now")
	}
	if derr := b.Remote.DeleteBranch(ctx, r.ID); derr != nil {
		b.Logf("builder: %s: deleting the remote branch: %v", r.ID, derr)
	}
	return false, nil
}

// shortText cleans text from a remote or git for the card: one line, no
// control characters, at most 300 bytes.
func shortText(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return CutText(strings.Join(strings.Fields(s), " "))
}

// CutText cuts s to 300 bytes, at a word, with "…" for the rest.
func CutText(s string) string {
	const most = 300 - len("…")
	if len(s) <= 300 {
		return s
	}
	cut := strings.ToValidUTF8(s[:most], "")
	if s[most] != ' ' {
		if i := strings.LastIndexByte(cut, ' '); i > most/2 { // else one very long word
			cut = cut[:i]
		}
	}
	return strings.TrimRight(cut, " ") + "…"
}

// safeURL keeps a remote's link only if it is a plain https URL (or a
// loopback http one): the card links to it, so nothing else may pass.
func safeURL(u string) string {
	if len(u) > 500 || strings.ContainsAny(u, " \t\r\n\"'<>\\") {
		return ""
	}
	if strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://127.0.0.1:") || strings.HasPrefix(u, "http://localhost:") {
		return u
	}
	return ""
}
