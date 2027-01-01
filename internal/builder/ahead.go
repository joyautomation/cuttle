package builder

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

// A revert can go onto the plant before the remote has it: undoing a bad change must not
// depend on a git server. A person says so (ApplyNow), and for that one revert the order
// turns round: merge, apply, save the units' result, then push. It stays applying until
// the push is through, so holdsMain keeps every other change off main and off the plant.
// Each step is saved before the next, and a restart goes on after the last one saved.

// ApplySeen is what the person saw when they sent r onto the plant: the approval, what
// kept it waiting, and what goes along (goesAlong).
type ApplySeen struct {
	Round  int
	Commit string
	Tree   string
	At     time.Time // the approval's
	Why    store.Trouble
	Along  []string
	Starts []string
	Named  []string
}

// of refuses x when it isn't what was seen, or can't go onto the plant now.
func (s ApplySeen) of(x store.Request) error {
	if err := waitsForPush(x); err != nil {
		return err
	}
	d := x.Decision
	if d.Round != s.Round || d.Commit != s.Commit || d.Tree != s.Tree || !d.At.Equal(s.At) || troubleOf(x) != s.Why {
		return &store.WrongStateError{State: x.Shown(), Why: whyMoved}
	}
	return nil
}

// waitsForPush refuses x unless it is an approved revert whose push isn't through and that
// nobody sent onto the plant yet.
func waitsForPush(x store.Request) error {
	no := func(why string) error { return &store.WrongStateError{State: x.Shown(), Why: why} }
	d := x.Decision
	switch {
	case x.RevertOf == "":
		return no("only a revert goes onto the plant before the git server has it")
	case x.State != store.Approved && !(x.State == store.Applying && holdsMain(x)) || d == nil || d.Kind != store.Approve:
		return no("it doesn't wait for the git server")
	case d.ApplyNow != nil:
		return no("it is on its way to the plant already")
	}
	return nil
}

func troubleOf(x store.Request) store.Trouble {
	if x.Remote == nil {
		return ""
	}
	return x.Remote.Trouble
}

// inTheWay is why r can't go onto the plant now because of another request, "" for no
// reason: one that a person sent there and that hasn't ended, or one that is merged and
// whose push is owed.
func inTheWay(all []store.Request, r store.Request) string {
	for _, x := range all {
		if x.ID != r.ID && !x.State.Terminal() && x.Decision != nil && x.Decision.ApplyNow != nil {
			return x.ID + " is on its way to the plant, and nothing else goes until the git server has it"
		}
	}
	if id := pushHolder(all, r); id != "" {
		return id + " is merged and still on its way"
	}
	if h := behindRollout(all, r); h != nil {
		return rolloutWait(r, *h).Text
	}
	return ""
}

// pushHolder is another request that is merged and whose push of main is owed: nothing
// lands on it. "": none.
func pushHolder(all []store.Request, r store.Request) string {
	for _, x := range all {
		if x.ID != r.ID && x.State == store.Applying && holdsMain(x) {
			return x.ID
		}
	}
	return ""
}

// landHolder is another request that keeps r from landing with no limit: pushHolder, or one whose
// rollout hasn't ended (behindRollout). "": none.
func landHolder(all []store.Request, r store.Request) string {
	if id := pushHolder(all, r); id != "" {
		return id
	}
	if h := behindRollout(all, r); h != nil {
		return h.ID
	}
	return ""
}

// mayGoNow refuses r when git, or another request, keeps it from the plant until its push
// is through. g is what goes with it otherwise.
func (b *Builder) mayGoNow(ctx context.Context, r store.Request) (g goes, err error) {
	all, err := b.Store.List()
	if err != nil {
		return goes{}, err
	}
	if why := inTheWay(all, r); why != "" {
		return goes{}, &store.WrongStateError{State: r.Shown(), Why: why}
	}
	plain, err := b.plainUndo(ctx, r)
	if err != nil {
		return goes{}, err
	}
	if !plain {
		return goes{}, &store.WrongStateError{State: r.Shown(), Why: notPlain(r)}
	}
	if why, err := b.staysHere(ctx, r); err != nil {
		return goes{}, err
	} else if why != "" {
		return goes{}, &store.WrongStateError{State: r.Shown(), Why: why}
	}
	g, busy, err := b.goesAlong(ctx, r)
	if err != nil {
		return goes{}, err
	}
	if busy != "" {
		return goes{}, &store.WrongStateError{State: r.Shown(), Why: busy + " is merged and still on its way"}
	}
	return g, nil
}

// ApplyOffer is what the card shows a person before they send r onto the plant (ApplyNow),
// or why they can't yet. nil: r isn't a revert that waits for its push.
func (b *Builder) ApplyOffer(ctx context.Context, r store.Request) (*api.ApplyOffer, error) {
	if b.Remote == nil || waitsForPush(r) != nil {
		return nil, nil
	}
	b.mu.Lock()
	dropped := ""
	if x := b.dropped[r.ID]; x.approved.Equal(r.Decision.At) {
		dropped = x.why
	}
	b.mu.Unlock()
	g, err := b.mayGoNow(ctx, r)
	var no *store.WrongStateError
	if errors.As(err, &no) {
		return &api.ApplyOffer{Blocked: no.Why, Along: []string{}, Dropped: dropped}, nil
	}
	if err != nil {
		return nil, err
	}
	d := r.Decision
	return &api.ApplyOffer{Round: d.Round, Commit: d.Commit, Tree: d.Tree, At: d.At, Why: troubleOf(r),
		Along: append([]string{}, g.along...), Starts: g.starts, Named: g.named, Dropped: dropped}, nil
}

// ApplyNow is a person's word that the approved revert id goes onto the plant before the
// remote has it. The caller has checked who. It takes no lock that a call of the remote's
// is made under, and ends the one that the loop is in.
func (b *Builder) ApplyNow(ctx context.Context, id, by string, seen ApplySeen) (store.Request, error) {
	b.init()
	if b.Remote == nil {
		return store.Request{}, &store.WrongStateError{Why: "Cuttle runs without a git server"}
	}
	r, err := b.Store.Get(id)
	if err != nil {
		return store.Request{}, err
	}
	if err := seen.of(r); err != nil {
		return store.Request{}, err
	}
	g, err := b.mayGoNow(ctx, r)
	if err != nil {
		return store.Request{}, err
	}
	if !slices.Equal(g.along, seen.Along) || !slices.Equal(g.starts, seen.Starts) || !slices.Equal(g.named, seen.Named) {
		return store.Request{}, &store.WrongStateError{State: r.Shown(), Why: "what goes along isn't what the card showed"}
	}
	out, err := b.saveClick(r, by, seen, g)
	if err != nil {
		return store.Request{}, err
	}
	b.say(out, oneLine(by)+" puts this revert on the plant before the git server has it ("+whyNow(seen.Why)+")"+g.text())
	b.mu.Lock()
	b.hurry = true
	delete(b.dropped, id)
	if b.asking != nil {
		b.asking()
	}
	b.mu.Unlock()
	b.Wake()
	return out, nil
}

// saveClick saves a person's ApplyNow of r, if nothing came in its way since r was read:
// of two clicks at the same moment, or a click and a commit that lands, one is first.
func (b *Builder) saveClick(r store.Request, by string, seen ApplySeen, g goes) (store.Request, error) {
	b.clickMu.Lock()
	defer b.clickMu.Unlock()
	all, err := b.Store.List()
	if err != nil {
		return store.Request{}, err
	}
	if why := inTheWay(all, r); why != "" {
		return store.Request{}, &store.WrongStateError{State: r.Shown(), Why: why}
	}
	return b.Store.UpdateApplyNow(r.ID, func(x *store.Request) error {
		if err := seen.of(*x); err != nil {
			return err
		}
		if x.State != r.State {
			// What goes along was read before it was merged. Read again.
			return &store.WrongStateError{State: x.Shown(), Why: "it was merged just now"}
		}
		d := *x.Decision
		d.ApplyNow = &store.ApplyNow{By: by, At: b.now().UTC(), Why: seen.Why, Along: g.along}
		if len(g.starts) > 0 {
			d.ApplyNow.Along, d.ApplyNow.Starts, d.ApplyNow.Main = g.named, g.starts, g.main
		}
		x.Decision = &d
		return nil
	})
}

// whyNow is Cuttle's words for what kept the revert waiting: they go into a commit.
func whyNow(t store.Trouble) string {
	switch t {
	case store.TroubleDown:
		return "remote down"
	case store.TroubleDiverged:
		return "main changed by hand at the remote"
	case store.TroubleRefused:
		return "remote refused"
	case store.TroubleCIRed:
		return "CI failed"
	case store.TroubleCINone:
		return "CI never started"
	case store.TroubleCIRunning:
		return "CI not finished"
	}
	return "not known to be pushed"
}

// goes is what reaches the plant with a revert.
type goes struct {
	along []string // the other requests that some unit doesn't run yet, newest first
	// starts are the units that don't run, and nobody knows what they ran last. They start
	// with the revert and with everything on main, so along is all of main then. named are
	// those of it that another unit lacks, and main is the head that it was read at.
	starts, named []string
	main          string
}

func (g goes) text() string {
	ids, text := g.along, ""
	if len(g.starts) > 0 {
		ids, text = g.named, ". Down, and started with everything on main: "+strings.Join(g.starts, ", ")
	}
	if len(ids) > 0 {
		text += ". Along with it: " + strings.Join(ids, ", ")
	}
	return text
}

// say puts one line on the log and on the request's activity.
func (b *Builder) say(r store.Request, text string) {
	b.Logf("builder: %s: %s", r.ID, text)
	if b.Sink != nil {
		b.Sink.Event(r.ID, latestN(r), Event{At: b.now(), Kind: runnerapi.EventNote, Text: text + "."})
	}
}

// goesAlong lists the requests on main, besides r, that some unit doesn't run yet, newest
// first, whatever their state and whatever the remote has: the reconciler brings a unit
// everything between its own commit and r. A unit that is down counts from the commit that
// it ran last. When that isn't known, or what a unit runs can't be read, it is all of them:
// the list may be too long, never too short.
// busy is one that is merged and hasn't ended: it would be applied later with its own,
// older commit, and put the plant back behind r.
func (b *Builder) goesAlong(ctx context.Context, r store.Request) (g goes, busy string, err error) {
	// Main is read first: what lands after it isn't in what the click was about (stillAlone).
	lacks, known := b.unitsLack(ctx, r, &g)
	merges, err := b.WS.Merges(ctx, "")
	if err != nil {
		return goes{}, "", err
	}
	all, err := b.Store.List()
	if err != nil {
		return goes{}, "", err
	}
	open := map[string]bool{}
	for _, x := range all {
		open[x.ID] = !x.State.Terminal()
	}
	for _, m := range merges {
		if m.ID == r.ID {
			continue
		}
		if open[m.ID] {
			return goes{}, m.ID, nil
		}
		if !known || len(g.starts) > 0 || lacks[m.ID] {
			g.along = append(g.along, m.ID)
		}
		if len(g.starts) > 0 && lacks[m.ID] {
			g.named = append(g.named, m.ID)
		}
	}
	return g, "", nil
}

// unitsLack is every request on main that one of the units lacks which r or main wants or
// which run now. r alone doesn't do: it is merged onto main as it is by then, which can want
// a unit that main didn't know when r was made. One that is down lacks what came after the
// commit that it ran last; when nobody knows that, it is in g.starts. known is false when
// something can't be read.
func (b *Builder) unitsLack(ctx context.Context, r store.Request, g *goes) (lacks map[string]bool, known bool) {
	if b.Runs == nil {
		return nil, false
	}
	commit := r.Merge
	if commit == "" {
		commit = r.Decision.Commit
	}
	head, err := b.WS.Head(ctx)
	if err != nil {
		b.Logf("builder: %s: main can't be read: %v", r.ID, err)
		return nil, false
	}
	var starts []string
	lacks, seen := map[string]bool{}, map[string]bool{}
	for _, wants := range []string{commit, head} {
		runs, err := b.Runs(wants)
		if err != nil {
			b.Logf("builder: %s: what the units run can't be read: %v", r.ID, err)
			return nil, false
		}
		for unit, c := range runs {
			if c == "" && b.Ran != nil {
				c = b.Ran(unit)
			}
			if c == "" { // no line in the log: an open card asks again and again
				if !slices.Contains(starts, unit) {
					starts = append(starts, unit)
				}
				continue
			}
			if seen[c] {
				continue
			}
			seen[c] = true
			ms, err := b.WS.Merges(ctx, c)
			if err != nil {
				b.Logf("builder: %s: what %s lacks can't be read: %v", r.ID, unit, err)
				return nil, false
			}
			for _, m := range ms {
				lacks[m.ID] = true
			}
		}
	}
	slices.Sort(starts)
	g.starts, g.main = starts, head
	return lacks, true
}

// stillAlone is the look right before the merge, under landMu: nothing goes along with r
// that the person wasn't told of. Otherwise their word is dropped, and r waits on.
func (b *Builder) stillAlone(ctx context.Context, r store.Request) (bool, error) {
	g, busy, err := b.goesAlong(ctx, r)
	if err != nil {
		return false, err
	}
	if busy != "" {
		return false, b.dropApplyNow(r, busyMeanwhile(busy))
	}
	told, ids := r.Decision.ApplyNow, g.along
	if len(g.starts) > 0 {
		ids = g.named
	}
	for _, u := range g.starts {
		if !slices.Contains(told.Starts, u) {
			return false, b.dropApplyNow(r, u+" doesn't run now. It would have started with everything on main, and that wasn't in the warning")
		}
	}
	if len(told.Starts) > 0 {
		// The warning said "everything on main", which was main as it was then.
		ms, err := b.WS.Merges(ctx, told.Main)
		if err != nil {
			return false, err
		}
		for _, m := range ms {
			ids = append(ids, m.ID)
		}
	}
	for _, id := range ids {
		if !slices.Contains(told.Along, id) {
			return false, b.dropApplyNow(r, id+" would have gone along, and that wasn't in the warning")
		}
	}
	if b.Remote == nil {
		return true, nil
	}
	var ref *RefusedError
	err = b.Remote.CanSign(ctx, r.Latest().Commit, false)
	if errors.As(err, &ref) {
		return false, b.dropApplyNow(r, ref.Why)
	}
	return err == nil, err
}

func busyMeanwhile(id string) string { return id + " was merged meanwhile and held it up" }

// dropHeld drops the ApplyNow of an approved revert that pick can't take, because another
// request is merged and owes its push, or is on its way from one instance to the next: that has no limit, and the click was about how
// things were then. It says whether it dropped one.
func (b *Builder) dropHeld(ctx context.Context, all []store.Request) (dropped bool) {
	if b.Remote == nil {
		return false
	}
	for _, r := range all {
		if r.State != store.Approved || !r.GoesNow() {
			continue
		}
		id := landHolder(all, r)
		if id == "" {
			continue
		}
		_, merged, err := b.WS.Merged(ctx, r.ID)
		if err != nil {
			b.Logf("builder: %s: %s holds it up, and whether it is on main can't be read: %v", r.ID, id, err)
			continue // no reason to take a person's word back; its card says that it waits
		}
		if merged {
			continue // on main already: only the note of it is missing
		}
		if err := b.dropApplyNow(r, busyMeanwhile(id)); err != nil {
			b.Logf("builder: %s: its way to the plant isn't ended: %v", r.ID, err)
			continue
		}
		dropped = true
	}
	return dropped
}

// droppedClick is an ApplyNow that wasn't followed, and the approval that it was on.
type droppedClick struct {
	approved time.Time
	why      string
}

// dropApplyNow takes the person's word back: r stays approved and waits for the remote.
func (b *Builder) dropApplyNow(r store.Request, why string) error {
	_, err := b.Store.UpdateApplyNow(r.ID, func(x *store.Request) error {
		if err := stillGoing(*x, r); err != nil {
			return err
		}
		d := *x.Decision
		d.ApplyNow = nil
		x.Decision = &d
		return nil
	})
	if err == nil {
		b.mu.Lock()
		b.dropped[r.ID] = droppedClick{r.Decision.At, why}
		b.mu.Unlock()
		b.say(r, "Not applied before the push: "+why)
	}
	return err
}

// stillGoing is stillApproved for a step on the way through the remote: it also refuses
// when a person sent the revert onto the plant meanwhile, which goes another way.
func stillGoing(cur, was store.Request) error {
	if err := stillApproved(cur, was); err != nil {
		return err
	}
	if cur.GoesNow() != was.GoesNow() {
		return &store.WrongStateError{State: cur.Shown(), Why: "it goes onto the plant now"}
	}
	return nil
}

// errPutOff is a call of the remote's that a person's ApplyNow or ApplyAgain ended. It says nothing of
// the remote, nor of the request that the call was for.
var errPutOff = errors.New("put off for what a person puts on the plant now")

// ask makes one call of the remote's that a person's ApplyNow ends (errPutOff).
func (b *Builder) ask(outer context.Context, call func(context.Context) error) error {
	ctx, cancel := context.WithCancel(outer)
	defer cancel()
	b.mu.Lock()
	b.asking = cancel
	if b.hurry {
		cancel()
	}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.asking = nil
		b.mu.Unlock()
	}()
	err := call(ctx)
	if err != nil && ctx.Err() != nil && outer.Err() == nil {
		return fmt.Errorf("%w: %w", errPutOff, err)
	}
	return err
}

// noHurry forgets the ApplyNow or ApplyAgain that came before now.
func (b *Builder) noHurry() {
	b.mu.Lock()
	b.hurry = false
	b.mu.Unlock()
}

// applyFirst puts r on the plant before the push, or once more, and saves the units' result
// and that it has one in a single write. A crash before that write applies again, which does
// nothing to a unit that runs r. A shutdown is no result. A change that never went ahead
// of the git server ends with that write as well.
func (b *Builder) applyFirst(ctx context.Context, r store.Request) (store.Request, error) {
	apply := b.converge
	if r.AppliesAgain() {
		apply = b.tryOnce
	}
	res, err := apply(ctx, r)
	if err != nil {
		return r, err
	}
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	if a := r.Decision.ApplyNow; a == nil || a.AppliedAt == nil && !r.GoesNow() {
		r, err := b.Store.Transition(r.ID, endState(&res), store.From(store.Applying, func(x *store.Request) error {
			x.SetResult(res)
			return nil
		}))
		if err == nil {
			b.saved(r.ID)
		}
		return r, err
	}
	now := b.now().UTC()
	r, err = b.Store.UpdateApplyNow(r.ID, func(x *store.Request) error {
		if x.State != store.Applying || !x.PlantNext() {
			return &store.WrongStateError{State: x.Shown(), Why: "it isn't on its way to the plant"}
		}
		d, a := *x.Decision, *x.Decision.ApplyNow
		if a.AppliedAt == nil || x.PushOwed() {
			a.AppliedAt = &now // after its push it stays when it was there before that
		}
		d.ApplyNow = &a
		x.Decision = &d
		x.SetResult(res)
		return nil
	})
	if err != nil {
		return r, err
	}
	b.saved(r.ID)
	b.mu.Lock()
	delete(b.rest, r.ID)
	delete(b.ciDue, r.ID)
	delete(b.pushTries, r.ID)
	b.mu.Unlock()
	text := "On the plant"
	if len(res.Elsewhere) > 0 {
		text = "Sent to the plant; " + contract.AwayText(res.Elsewhere)
	}
	if !res.OK {
		text = "It did not go onto the plant"
		if len(res.Elsewhere) > 0 {
			text += "; " + contract.AwayText(res.Elsewhere)
		}
	}
	if r.PushOwed() {
		text += ". Its push to the git server comes next"
	}
	b.say(r, text)
	return r, nil
}

// unasked is all that can be said of a push when Cuttle runs without a remote now: a try from
// before can have arrived.
const unasked = "not known to be on the git server: Cuttle runs without one now"

// neverPushed ends a revert that is on the plant when Cuttle runs without a remote now.
func (b *Builder) neverPushed(r store.Request) error {
	_, err := b.Store.Transition(r.ID, endState(r.Apply), store.From(store.Applying, func(x *store.Request) error {
		noTrouble(x)
		x.Remote.Detail = "applied here, " + unasked
		if x.Apply != nil && len(x.Apply.Elsewhere) > 0 {
			x.Remote.Detail = unasked
		}
		if !allRunIt(x.Apply) {
			x.Remote.Detail = "not on every unit, and " + unasked
		}
		return nil
	}))
	return err
}

func endState(res *contract.ApplyResult) store.State {
	if allRunIt(res) {
		return store.Applied
	}
	return store.ApplyFailed
}

func allRunIt(res *contract.ApplyResult) bool { return res != nil && res.OK }

// pushAhead brings the remote's main to r, which is on the plant already. It asks first:
// a push can have arrived although it seemed to fail, and a remote that is down answers
// that question late for revertAsks only. No error ends r: it is tried again.
func (b *Builder) pushAhead(ctx context.Context, r store.Request) error {
	qctx, cancel := context.WithTimeout(ctx, revertAsks)
	held, err := b.Remote.MainHolds(qctx, r.Merge)
	cancel()
	// With a key, main alone isn't all of it: somebody may have let it in by hand.
	if err == nil && (!held || b.Remote.Signs()) {
		// Only r is ahead, and it holds main: its merge is main's head.
		err = b.Remote.PushMain(ctx, r.Merge)
	} else if err == nil {
		// Without the key that Cuttle had, it can be that main alone isn't enough.
		err = b.Remote.CanSign(ctx, r.Merge, true)
	}
	return err
}

// pushTrouble is why the push of the merged revert r was refused. The remote's text
// doesn't tell a main that was moved from one that is protected: asking for it does.
func (b *Builder) pushTrouble(ctx context.Context, r store.Request, ref *RefusedError) (trouble store.Trouble, why, theirs string) {
	var moved *RefusedError
	if errors.As(b.checkMain(ctx, r, r.Merge), &moved) && moved.Diverged {
		return store.TroubleDiverged, moved.Why, moved.Theirs
	}
	return store.TroubleRefused, ref.Why, ""
}

// offerBranch pushes the merged revert r, whose push of main was refused, as cuttle/<id>.
// A protected main can want CI's yes to this very commit, and somebody who may let it in
// finds it there (GitFix). up: it is there. checks is what CI says of it, for the card. A
// failure is no news: the push of main was refused already.
func (b *Builder) offerBranch(ctx context.Context, r store.Request) (up bool, checks, url string) {
	if err := b.ask(ctx, func(ctx context.Context) error { return b.Remote.PushBranch(ctx, r.ID, r.Merge) }); err != nil {
		b.Logf("builder: %s: pushing its branch: %v", r.ID, err)
		return false, "", ""
	}
	if !b.Remote.HasCI() {
		return true, ". This git server has no checks of its own", ""
	}
	var res CIResult
	if err := b.ask(ctx, func(ctx context.Context) (err error) { res, err = b.Remote.CI(ctx, r.Merge); return err }); err != nil {
		b.Logf("builder: %s: reading CI: %v", r.ID, err)
		return true, "", ""
	}
	switch {
	case res.State == CIPass:
		checks = ". The git server's own checks passed on it"
	case res.State == CIFail:
		checks = ". The git server's own checks failed on it: " + shortText(res.Detail)
	case res.Seen:
		checks = ". The git server's own checks still run"
	}
	return true, checks, safeURL(res.URL)
}

// keepsGoing is giveUp for a request that a person sent onto the plant, that is on main,
// or may be, and whose push is owed or whose result is saved: ending it would say that the
// plant doesn't run it. It rests, longer each time, and is tried again.
func (b *Builder) keepsGoing(ctx context.Context, cur store.Request) bool {
	if d := cur.Decision; d == nil || d.ApplyNow == nil || cur.State != store.Approved && cur.State != store.Applying {
		return false
	}
	if cur.State == store.Applying && !cur.PushOwed() && cur.Decision.ApplyNow.AppliedAt == nil {
		return false // pushed first: it ends as any other
	}
	if cur.AppliesAgain() && !cur.PushOwed() {
		return false // it had ended: the old result still says what the units run
	}
	if cur.State == store.Approved {
		if _, merged, err := b.WS.Merged(ctx, cur.ID); err == nil && !merged {
			return false
		}
	}
	d := b.pushBackoff(cur.ID)
	b.setDue(cur.ID, b.now().Add(d))
	b.mu.Lock()
	b.rest[cur.ID] = true
	delete(b.errs, cur.ID)
	b.mu.Unlock()
	b.Logf("builder: %s: it stays on its way to the plant and is tried again in %s", cur.ID, d)
	return true
}

// heldUp says on the card of a revert that a person sent onto the plant that another
// request holds main, for as long as dropHeld can't take that word back. It asks how things
// are now: the note in Remote.Detail can be about a request that has ended. nil: nothing
// holds it.
func (b *Builder) heldUp(r store.Request) *api.Waiting {
	if b.Remote == nil || r.State != store.Approved || !r.GoesNow() {
		return nil
	}
	all, err := b.Store.List()
	if err != nil {
		b.Logf("builder: %s: what holds it up is unread: %v", r.ID, err)
		return nil
	}
	id := pushHolder(all, r)
	if h := behindRollout(all, r); id == "" && h != nil {
		return &api.Waiting{Why: api.WaitHeld, Text: rolloutWait(r, *h).Text}
	}
	if id == "" {
		return nil
	}
	return &api.Waiting{Why: api.WaitHeld, Text: "it waits until the git server has " + id + ", which is merged"}
}

// resting says on the card of a revert that goes onto the plant first that a step of it
// kept failing here, and when it is tried again. nil: it doesn't rest.
func (b *Builder) resting(r store.Request) *api.Waiting {
	if !r.PlantNext() {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	due, ok := b.ciDue[r.ID]
	left := due.Sub(b.now())
	if !b.rest[r.ID] || !ok || left <= 0 {
		return nil
	}
	return &api.Waiting{Why: api.WaitLocal, Text: fmt.Sprintf(
		"a step failed on Cuttle's own machine (a full disk, for example), so this is tried again in %s. The log of cuttle serve says what it was",
		max(left.Round(time.Second), time.Second))}
}

// aheadNews adds to st the reverts that go onto the plant first, until their push is
// through. One that another request holds up isn't on its way (dropHeld).
func (b *Builder) aheadNews(st *api.InstanceStatus) {
	all, err := b.Store.List()
	if err != nil {
		b.Logf("builder: what the git server lacks is unread: %v", err)
		return
	}
	for _, r := range all {
		if !r.GoesNow() && !r.PushOwed() {
			continue
		}
		if r.State == store.Approved && landHolder(all, r) != "" {
			continue
		}
		a := r.Decision.ApplyNow
		x := api.AheadRevert{Request: r.ID, By: a.By, At: a.At, AppliedAt: a.AppliedAt, Again: r.AgainBy(),
			OK: a.AppliedAt != nil && allRunIt(r.Apply)}
		if r.Apply != nil {
			x.Elsewhere = r.Apply.Elsewhere
		}
		st.Ahead = append(st.Ahead, x)
		if st.UnpushedRevert != nil && st.UnpushedRevert.Request == r.ID {
			st.UnpushedRevert = nil // the same news twice
		}
	}
}

// StartOn is the revert whose commit the plant starts on, whatever the remote holds: the
// newest one on main that a person sent onto the plant and that isn't pushed. nil: none.
// merges is main's history (Workspace.Merges); it is only asked for when there is one.
func StartOn(all []store.Request, merges func() ([]Merge, error)) (*store.Request, error) {
	owed := map[string]*store.Request{}
	for i, r := range all {
		if r.PushOwed() {
			owed[r.ID] = &all[i]
		}
	}
	if len(owed) == 0 {
		return nil, nil
	}
	ms, err := merges()
	if err != nil {
		return nil, fmt.Errorf("a revert is on the plant that the remote lacks, and main can't be read: %w", err)
	}
	for _, m := range ms {
		if r := owed[m.ID]; r != nil {
			return r, nil
		}
	}
	var names []string
	for id, r := range owed {
		names = append(names, id+", commit "+r.Merge)
	}
	slices.Sort(names)
	return nil, fmt.Errorf("a revert is on the plant that the remote lacks, and main doesn't hold it (%s): put main on that commit again, or on one after it", strings.Join(names, "; "))
}
