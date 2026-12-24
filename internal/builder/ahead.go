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
// kept it waiting, and the requests that go along (goesAlong).
type ApplySeen struct {
	Round  int
	Commit string
	Tree   string
	At     time.Time // the approval's
	Why    store.Trouble
	Along  []string
}

// of refuses x when it isn't what was seen, or can't go onto the plant now.
func (s ApplySeen) of(x store.Request) error {
	if err := waitsForPush(x); err != nil {
		return err
	}
	d := x.Decision
	if d.Round != s.Round || d.Commit != s.Commit || d.Tree != s.Tree || !d.At.Equal(s.At) || troubleOf(x) != s.Why {
		return &store.WrongStateError{State: x.State, Why: "the request has moved on from what the card showed"}
	}
	return nil
}

// waitsForPush refuses x unless it is an approved revert whose push isn't through and that
// nobody sent onto the plant yet.
func waitsForPush(x store.Request) error {
	no := func(why string) error { return &store.WrongStateError{State: x.State, Why: why} }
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

// mayGoNow refuses r when git, or another request, keeps it from the plant until its push
// is through. along is what goes with it otherwise.
func (b *Builder) mayGoNow(ctx context.Context, r store.Request) (along []string, err error) {
	plain, err := b.plainUndo(ctx, r)
	if err != nil {
		return nil, err
	}
	if !plain {
		return nil, &store.WrongStateError{State: r.State, Why: notPlain(r)}
	}
	along, busy, err := b.goesAlong(ctx, r)
	if err != nil {
		return nil, err
	}
	if busy != "" {
		return nil, &store.WrongStateError{State: r.State, Why: busy + " is merged and still on its way"}
	}
	return along, nil
}

// ApplyOffer is what the card shows a person before they send r onto the plant (ApplyNow),
// or why they can't yet. nil: r isn't a revert that waits for its push.
func (b *Builder) ApplyOffer(ctx context.Context, r store.Request) (*api.ApplyOffer, error) {
	if b.Remote == nil || waitsForPush(r) != nil {
		return nil, nil
	}
	b.mu.Lock()
	dropped := b.dropped[r.ID]
	b.mu.Unlock()
	along, err := b.mayGoNow(ctx, r)
	var no *store.WrongStateError
	if errors.As(err, &no) {
		return &api.ApplyOffer{Blocked: no.Why, Along: []string{}, Dropped: dropped}, nil
	}
	if err != nil {
		return nil, err
	}
	d := r.Decision
	return &api.ApplyOffer{Round: d.Round, Commit: d.Commit, Tree: d.Tree, At: d.At, Why: troubleOf(r), Along: append([]string{}, along...), Dropped: dropped}, nil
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
	along, err := b.mayGoNow(ctx, r)
	if err != nil {
		return store.Request{}, err
	}
	if !slices.Equal(along, seen.Along) {
		return store.Request{}, &store.WrongStateError{State: r.State, Why: "what goes along isn't what the card showed"}
	}
	b.clickMu.Lock()
	out, err := b.Store.UpdateApplyNow(id, func(x *store.Request) error {
		if err := seen.of(*x); err != nil {
			return err
		}
		if x.State != r.State {
			// What goes along was read before it was merged. Read again.
			return &store.WrongStateError{State: x.State, Why: "it was merged just now"}
		}
		d := *x.Decision
		d.ApplyNow = &store.ApplyNow{By: by, At: b.now().UTC(), Why: seen.Why, Along: along}
		x.Decision = &d
		return nil
	})
	b.clickMu.Unlock()
	if err != nil {
		return store.Request{}, err
	}
	b.say(out, oneLine(by)+" puts this revert on the plant before the git server has it ("+whyNow(seen.Why)+")"+alongText(along))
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

// ApplyAgain is a person's word that the revert id, which is ahead and which some unit
// didn't take, goes onto the plant once more. seen is when the result that they saw was
// saved. The caller has checked who. It is the same commit of the same approval, so there
// is nothing new to check, and a unit that runs it keeps running.
func (b *Builder) ApplyAgain(id, by string, seen time.Time) (store.Request, error) {
	b.init()
	if b.Remote == nil {
		return store.Request{}, &store.WrongStateError{Why: "Cuttle runs without a git server"}
	}
	out, err := b.Store.UpdateApplyNow(id, func(x *store.Request) error {
		switch {
		case !x.CanApplyAgain():
			return &store.WrongStateError{State: x.State, Why: "it isn't a revert that some unit didn't take and whose push isn't through"}
		case !x.Decision.ApplyNow.AppliedAt.Equal(seen):
			return &store.WrongStateError{State: x.State, Why: "the request has moved on from what the card showed"}
		}
		d, a := *x.Decision, *x.Decision.ApplyNow
		a.Again = &store.Again{By: by, At: b.now().UTC()}
		d.ApplyNow = &a
		x.Decision = &d
		return nil
	})
	if err != nil {
		return store.Request{}, err
	}
	b.say(out, oneLine(by)+" puts this revert on the plant once more")
	b.mu.Lock()
	b.hurry = true
	delete(b.rest, id)
	if b.asking != nil {
		b.asking()
	}
	b.mu.Unlock()
	b.Wake()
	return out, nil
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
	return "not pushed yet"
}

func alongText(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	return ". Along with it: " + strings.Join(ids, ", ")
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
// everything between its own commit and r. When it isn't known what a unit runs, it is all
// of them: the list may be too long, never too short.
// busy is one that is merged and hasn't ended: it would be applied later with its own,
// older commit, and put the plant back behind r.
func (b *Builder) goesAlong(ctx context.Context, r store.Request) (along []string, busy string, err error) {
	merges, err := b.WS.Merges(ctx, "")
	if err != nil {
		return nil, "", err
	}
	all, err := b.Store.List()
	if err != nil {
		return nil, "", err
	}
	open := map[string]bool{}
	for _, x := range all {
		open[x.ID] = !x.State.Terminal()
	}
	lacks, known := b.unitsLack(ctx, r)
	for _, m := range merges {
		switch {
		case m.ID == r.ID:
		case open[m.ID]:
			return nil, m.ID, nil
		case !known || lacks[m.ID]:
			along = append(along, m.ID)
		}
	}
	return along, "", nil
}

// unitsLack is every request on main that one of the units lacks which r or main wants or
// which run now. r alone doesn't do: it is merged onto main as it is by then, which can want
// a unit that main didn't know when r was made. known is false when a unit doesn't run, or
// it can't be read.
func (b *Builder) unitsLack(ctx context.Context, r store.Request) (lacks map[string]bool, known bool) {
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
	lacks, seen := map[string]bool{}, map[string]bool{}
	for _, wants := range []string{commit, head} {
		runs, err := b.Runs(wants)
		if err != nil {
			b.Logf("builder: %s: what the units run can't be read: %v", r.ID, err)
			return nil, false
		}
		for unit, c := range runs {
			if c == "" { // no line in the log: an open card asks again and again
				return nil, false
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
	return lacks, true
}

// stillAlone is the look right before the merge, under landMu: nothing goes along with r
// that the person wasn't told of. Otherwise their word is dropped, and r waits on.
func (b *Builder) stillAlone(ctx context.Context, r store.Request) (bool, error) {
	along, busy, err := b.goesAlong(ctx, r)
	if err != nil {
		return false, err
	}
	if busy != "" {
		return false, b.dropApplyNow(r, busy+" was merged meanwhile and is still on its way")
	}
	for _, id := range along {
		if !slices.Contains(r.Decision.ApplyNow.Along, id) {
			return false, b.dropApplyNow(r, id+" would have gone along, and that wasn't in the warning")
		}
	}
	return true, nil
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
		b.dropped[r.ID] = why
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
		return &store.WrongStateError{State: cur.State, Why: "it goes onto the plant now"}
	}
	return nil
}

// errPutOff is a call of the remote's that a person's ApplyNow or ApplyAgain ended. It says nothing of
// the remote, nor of the request that the call was for.
var errPutOff = errors.New("put off for a revert that goes onto the plant now")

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
// nothing to a unit that runs r. A shutdown is no result.
func (b *Builder) applyFirst(ctx context.Context, r store.Request) (store.Request, error) {
	res, err := b.converge(ctx, r)
	if err != nil {
		return r, err
	}
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	now := b.now().UTC()
	r, err = b.Store.UpdateApplyNow(r.ID, func(x *store.Request) error {
		if x.State != store.Applying || !x.PlantNext() {
			return &store.WrongStateError{State: x.State, Why: "it isn't on its way to the plant"}
		}
		d, a := *x.Decision, *x.Decision.ApplyNow
		a.AppliedAt, a.Again = &now, nil
		d.ApplyNow = &a
		x.Decision, x.Apply = &d, &res
		return nil
	})
	if err != nil {
		return r, err
	}
	b.mu.Lock()
	delete(b.rest, r.ID)
	delete(b.ciDue, r.ID)
	delete(b.pushTries, r.ID)
	b.mu.Unlock()
	text := "On the plant"
	if !res.OK {
		text = "It did not go onto the plant"
	}
	if r.PushOwed() {
		text += ". Its push to the git server comes next"
	}
	b.say(r, text)
	return r, nil
}

// neverPushed ends a revert that is on the plant when Cuttle runs without a remote now.
func (b *Builder) neverPushed(r store.Request) error {
	_, err := b.Store.Transition(r.ID, endState(r.Apply), store.From(store.Applying, func(x *store.Request) error {
		noTrouble(x)
		x.Remote.Detail = "applied here, never pushed: Cuttle runs without a git server"
		return nil
	}))
	return err
}

func endState(res *contract.ApplyResult) store.State {
	if res != nil && res.OK {
		return store.Applied
	}
	return store.ApplyFailed
}

// pushAhead brings the remote's main to r, which is on the plant already. It asks first:
// a push can have arrived although it seemed to fail, and a remote that is down answers
// that question late for revertAsks only. No error ends r: it is tried again.
func (b *Builder) pushAhead(ctx context.Context, r store.Request) error {
	qctx, cancel := context.WithTimeout(ctx, revertAsks)
	held, err := b.Remote.MainHolds(qctx, r.Merge)
	cancel()
	if err == nil && !held {
		// Only r is ahead, and it holds main: its merge is main's head.
		err = b.Remote.PushMain(ctx, r.Merge)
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
// plant doesn't run it. It rests, longer
// each time, and is tried again.
func (b *Builder) keepsGoing(cur store.Request) bool {
	if d := cur.Decision; d == nil || d.ApplyNow == nil || cur.State != store.Approved && cur.State != store.Applying {
		return false
	}
	if cur.State == store.Applying && !cur.PushOwed() && cur.Decision.ApplyNow.AppliedAt == nil {
		return false // pushed first: it ends as any other
	}
	if cur.State == store.Approved {
		if _, merged, err := b.WS.Merged(context.Background(), cur.ID); err == nil && !merged {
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

// aheadNews adds to st the reverts that go onto the plant first, until their push is through.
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
		a := r.Decision.ApplyNow
		x := api.AheadRevert{Request: r.ID, By: a.By, At: a.At, AppliedAt: a.AppliedAt, Again: a.Again,
			OK: a.AppliedAt != nil && r.Apply != nil && r.Apply.OK}
		if r.PushOwed() {
			st.Ahead = slices.Insert(st.Ahead, 0, x)
		} else {
			st.Ahead = append(st.Ahead, x)
		}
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
	return nil, errors.New("a revert is on the plant that the remote lacks, and main doesn't hold it")
}
