package builder

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/store"
)

// A merge that some unit didn't take can go onto the plant once more, at a person's word: one
// whose apply ended, or a revert that is ahead of the git server. It is the same commit of the
// same approval, so there is nothing new to check, and a unit that runs it keeps running.

const whyMoved = "the request has moved on from what the card showed"

// overtaken is why r may not go onto the plant (any more), "" for no reason: main and the git
// server have to be as they were when it was applied, or r would take something off the plant.
// The offer, the click and the loop right before the apply ask the same.
func (b *Builder) overtaken(ctx context.Context, r store.Request) (string, error) {
	if r.Ahead() {
		return "", nil // it holds main
	}
	if !pushed(r) && (r.Remote != nil || b.Remote != nil) {
		return "the git server isn't known to have it", nil
	}
	ms, err := b.WS.Merges(ctx, "")
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(ms, func(m Merge) bool { return m.ID == r.ID && m.Commit == r.Merge })
	if i < 0 {
		return "main doesn't hold it", nil
	}
	if i == 0 {
		return "", nil
	}
	all, err := b.Store.List()
	if err != nil {
		return "", err
	}
	by := byID(all)
	var runs map[string]string
	if b.Runs != nil {
		if runs, err = b.Runs(r.Merge); err != nil {
			return "", err
		}
	}
	for _, m := range ms[:i] {
		newer := m.ID + " is newer, and it has been on its way to the plant"
		if y := by[m.ID]; y == nil || !neverApplied(*y) {
			return newer, nil
		}
		// Its push was refused or stopped. But a start without a git server runs all of main.
		for _, c := range runs {
			if c == "" {
				continue
			}
			if has, err := b.after(ctx, c, m.Commit); err != nil {
				return "", err
			} else if has {
				return newer, nil
			}
		}
	}
	return "", nil
}

// neverApplied: r is merged and ended before its apply, as its push never went through.
func neverApplied(r store.Request) bool {
	return r.State == store.ApplyFailed && r.Remote != nil && !r.Remote.MainPushed && r.Apply != nil && len(r.Apply.Units) == 0
}

// openRevert is the revert of id that hasn't ended, "" for none.
func openRevert(all []store.Request, id string) string {
	for _, x := range all {
		if x.RevertOf.Names(id) && !x.State.Terminal() {
			return x.ID
		}
	}
	return ""
}

// unitsNow is what each unit runs of those that r wants or that run, and whether one of them
// lacks r. When nobody can say what runs, r's result says that one does.
func (b *Builder) unitsNow(ctx context.Context, r store.Request) (units []api.AgainUnit, lacks bool, err error) {
	units = []api.AgainUnit{}
	if b.Runs == nil {
		return units, true, nil
	}
	runs, err := b.Runs(r.Merge)
	if err != nil {
		return nil, false, err
	}
	for _, u := range slices.Sorted(maps.Keys(runs)) {
		x := api.AgainUnit{Unit: u, Commit: runs[u]}
		if x.Commit != "" {
			if x.Has, err = b.after(ctx, x.Commit, r.Merge); err != nil {
				return nil, false, err
			}
		}
		lacks = lacks || !x.Has
		units = append(units, x)
	}
	return units, lacks, nil
}

// ApplyRuns is what each unit runs, for a merge that some unit didn't take: also where it can't
// be tried again. nil: it got onto every unit, or nobody can say what runs.
func (b *Builder) ApplyRuns(ctx context.Context, r store.Request) ([]api.AgainUnit, error) {
	if r.Apply == nil || r.Apply.OK || r.Merge == "" || b.Runs == nil {
		return nil, nil
	}
	units, _, err := b.unitsNow(ctx, r)
	return units, err
}

// mayTryAgain is the offer for r, or a WrongStateError that says why there is none.
func (b *Builder) mayTryAgain(ctx context.Context, r store.Request) (*api.AgainOffer, error) {
	no := func(why string) error { return &store.WrongStateError{State: r.Shown(), Why: why} }
	if !r.CanApplyAgain() || r.Merge == "" {
		return nil, no("it isn't a change that some unit didn't take")
	}
	if b.Remote == nil && r.Ahead() {
		return nil, no("Cuttle runs without a git server")
	}
	why, err := b.overtaken(ctx, r)
	if err != nil {
		return nil, err
	}
	if why != "" {
		return nil, no(why)
	}
	all, err := b.Store.List()
	if err != nil {
		return nil, err
	}
	if x := openRevert(all, r.ID); x != "" {
		return nil, no(x + " is reverting it")
	}
	units, lacks, err := b.unitsNow(ctx, r)
	if err != nil {
		return nil, err
	}
	if !lacks {
		return nil, no("every unit runs it")
	}
	return &api.AgainOffer{Result: r.Results, Units: units,
		Ticked: slices.ContainsFunc(r.Apply.Units, func(u contract.UnitApply) bool { return len(u.PutBack)+len(u.SetInit) > 0 })}, nil
}

// AgainOffer is what the card shows a person before they have r put on the plant once more
// (ApplyAgain). nil: they can't.
func (b *Builder) AgainOffer(ctx context.Context, r store.Request) (*api.AgainOffer, error) {
	if !r.CanApplyAgain() {
		return nil, nil
	}
	o, err := b.mayTryAgain(ctx, r)
	var no *store.WrongStateError
	if errors.As(err, &no) {
		return nil, nil
	}
	return o, err
}

// ApplyAgain is a person's word that id, which some unit didn't take, goes onto the plant once
// more. seen is the number of the result that they saw, nil when their page names none. The
// caller has checked who.
func (b *Builder) ApplyAgain(ctx context.Context, id, by string, seen *int) (store.Request, error) {
	b.init()
	r, err := b.Store.Get(id)
	if err != nil {
		return store.Request{}, err
	}
	if _, err := b.mayTryAgain(ctx, r); err != nil {
		return store.Request{}, err
	}
	out, err := b.saveAgain(r, by, seen)
	if err != nil {
		return store.Request{}, err
	}
	b.say(out, oneLine(by)+" puts this "+kindOf(out)+" on the plant once more")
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

// saveAgain saves the click, if r is as it was read. A revert of it is filed under the same
// lock, so of the two one is first.
func (b *Builder) saveAgain(r store.Request, by string, seen *int) (store.Request, error) {
	b.clickMu.Lock()
	defer b.clickMu.Unlock()
	all, err := b.Store.List()
	if err != nil {
		return store.Request{}, err
	}
	if x := openRevert(all, r.ID); x != "" {
		return store.Request{}, &store.WrongStateError{State: r.Shown(), Why: x + " is reverting it"}
	}
	click := func(x *store.Request) error {
		if seen == nil || *seen != x.Results || x.Results != r.Results || x.State != r.State || !x.CanApplyAgain() {
			return &store.WrongStateError{State: x.Shown(), Why: whyMoved}
		}
		x.Again = &store.Again{By: by, At: b.now().UTC()}
		// Its way to the other instances stopped at the units here, so it goes on with them. One without a list of
		// instances names none in its stop, and takes a new try: nobody would know who comes first.
		if o := x.Rollout; o.Stopped() && o.Stop.Box == b.Instance && o.Stop.Why != rollout.ByHand {
			o.Stop = nil
		}
		return nil
	}
	if r.State == store.ApplyFailed {
		return b.Store.Transition(r.ID, store.Applying, click)
	}
	return b.Store.Update(r.ID, click)
}

func kindOf(r store.Request) string {
	if r.RevertOf != "" {
		return "revert"
	}
	return "change"
}

// notFollowed ends a click that can't be followed any more: r is as before it.
func (b *Builder) notFollowed(r store.Request, why string) error {
	r, err := b.Store.Transition(r.ID, store.ApplyFailed, store.From(store.Applying, func(x *store.Request) error {
		x.EndAgain()
		return nil
	}))
	if err == nil {
		b.say(r, "Not put on the plant once more: "+why) // after the end, which drops the lines before it
	}
	return err
}

// tryOnce is converge for a click: its result is kept until it is saved, so a save that fails
// doesn't have the units stopped once more.
func (b *Builder) tryOnce(ctx context.Context, r store.Request) (contract.ApplyResult, error) {
	if res := b.unsavedOf(r); res != nil {
		return *res, nil
	}
	res, err := b.converge(ctx, r)
	if err != nil || ctx.Err() != nil {
		return res, err
	}
	keepLines(&res, r.Apply)
	b.mu.Lock()
	b.unsaved = &startApply{id: r.ID, again: againAt(r), res: res}
	b.mu.Unlock()
	return res, nil
}

func (b *Builder) unsavedOf(r store.Request) *contract.ApplyResult {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r.AppliesAgain() && b.unsaved.of(r) {
		res := b.unsaved.res
		return &res
	}
	return nil
}

// saved forgets the results that were kept for id: it has one now.
func (b *Builder) saved(id string) {
	b.mu.Lock()
	for _, kept := range []**startApply{&b.unsaved, &b.startApply} {
		if *kept != nil && (*kept).id == id {
			*kept = nil
		}
	}
	b.mu.Unlock()
}

// keepLines has a unit that ran the merge before this try, and that the try left alone, keep
// its line: what it lost is only said there.
func keepLines(res *contract.ApplyResult, old *contract.ApplyResult) {
	if old == nil {
		return
	}
	res.Units = slices.Clone(res.Units)
	for i, u := range res.Units {
		j := slices.IndexFunc(old.Units, func(x contract.UnitApply) bool { return x.Unit == u.Unit })
		if j < 0 || !u.OK || u.Commit != res.Commit || u.Action != contract.ActionNone && !res.AtStart {
			continue
		}
		if o := old.Units[j]; o.OK && o.Commit == u.Commit {
			res.Units[i] = o
		}
	}
}
