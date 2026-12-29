package builder

// Old values that a person has a revert start with. They choose on the card, from what the change
// that it reverts lost (reverted.go). The choice stays on the plant's side, with the values: the
// request, its record and main never get either. It belongs to one approval, by its time, and it
// goes when the revert has a result, or that approval is gone.

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// PutBacker keeps and follows such choices (serve.NautHost).
type PutBacker interface {
	// Fits says which of unit's old values the revert exported to dir takes, by their Fit; nil when
	// that can't be found out. It loads the revert, and takes 20 s at the most.
	Fits(ctx context.Context, id, unit, dir string, pick func([]contract.LostList) (int, error)) map[string]contract.PutFit
	// KeepPutBack keeps the values with these ticks for the approval of id at approved, or
	// nothing: ErrPutChanged when one of them isn't as it was.
	// The values are in the lists that the picks choose.
	KeepPutBack(ctx context.Context, unit, id string, approved time.Time, picks []func([]contract.LostList) (int, error), ticks []string) error
	PutBacks() []PutBack
	// UsePutBack has the next start of unit on commit follow the choice.
	UsePutBack(unit, id, commit string, approved time.Time)
	// PutBackDone is what became of it: contract.Put* and the names. false: there is none.
	PutBackDone(unit, id string, approved time.Time) (map[string][]string, bool)
	PutBackLines(by map[string][]string) []contract.UndoneLine
	DropPutBack(unit, id string) error
}

// PutBack is one choice that is kept, for one unit.
type PutBack struct {
	Request  string
	Approved time.Time // zero when it can't be read
	Unit     string
	Names    []string
}

// ErrPutChanged: a value to be put back, or the one that the unit has instead, isn't what it was.
var ErrPutChanged = errors.New("a value to be put back has changed")

const (
	whyPutChanged = "a value that you ticked to be put back, or what is saved instead, has changed since. Nothing was approved. Look at the values again, then approve"
	whyPutUnknown = "Cuttle can't say right now whether this revert takes the old values that you ticked. Nothing was approved. The card says why. Approving without a tick works"
	whyNotKept    = "the old values to be put back could not be kept, so nothing was approved. Approving without a tick works"
)

// keepsChoice: r is approved, as its state says, and has no result yet, so what was chosen at its approval holds.
func keepsChoice(r store.Request) bool {
	return r.Decision != nil && (r.State == store.Approved || r.State == store.Applying && r.Apply == nil)
}

// holdsChoice: that approval is the one of approved.
func holdsChoice(r store.Request, approved time.Time) bool {
	return keepsChoice(r) && r.Decision.At.Equal(approved)
}

// neverStarted: the approval of approved ended before r's apply came to any unit.
func neverStarted(r store.Request, approved time.Time) bool {
	return r.State == store.ApplyFailed && r.Decision != nil && r.Decision.At.Equal(approved) && r.Apply != nil && len(r.Apply.Units) == 0
}

// offerPutBack takes the ticks from l that the revert isn't known to take. fits is what is known of
// it, if that holds.
func offerPutBack(l *api.RevertedUnit, fits map[string]contract.PutFit, holds bool) {
	for i := range l.Values {
		v := &l.Values[i]
		fit, known := fits[v.Fit]
		switch {
		case v.Tick == "":
		case !holds:
			v.Tick, l.PutWhy = "", api.PutChecking
		case !known:
			v.Tick, l.PutWhy = "", api.PutUnchecked
		case fit.Range != nil:
			v.Tick, v.Held, v.Range = "", v.Tick, fit.Range
		case !fit.Takes:
			v.Tick, v.Unfit = "", true
		}
	}
}

// choosePutBack keeps what b, an approval of id at at, chooses, before that is saved: an approval
// whose choice can't be kept isn't made. settle is called once it is known whether it was.
func (b *Builder) choosePutBack(ctx context.Context, id string, at time.Time, a api.ApproveBody) (settle func(approved bool), err error) {
	if len(a.PutBack) == 0 {
		return func(bool) {}, nil // whatever an earlier try left is another approval's
	}
	if !store.ValidID(id) {
		return nil, store.ErrNotFound
	}
	b.putMu.Lock()
	var units []string
	done := func(approved bool) {
		if !approved {
			for _, u := range units {
				b.dropPutBack(u, id)
			}
		}
		b.putMu.Unlock()
	}
	defer func() {
		if err != nil {
			done(false)
		}
	}()
	r, err := b.Store.Get(id)
	if err != nil {
		return nil, err
	}
	// What refuses the approval anyway comes first: it has the better reason.
	if err := r.CheckApprove(a.Round, a.Commit, a.Tree, a.Override); err != nil {
		return nil, err
	}
	refused := func(why string) error { return &store.WrongStateError{State: r.Shown(), Why: why} }
	if r.RevertOf == "" {
		return nil, refused("only a revert puts old values back")
	}
	ticks, missing := map[string][]string{}, whyPutChanged
	type place struct{ unit, what, name string }
	ticked := map[place]bool{}
	for u, l := range b.revertedLost(ctx, r) {
		if l.PutWhy != "" {
			missing = whyPutUnknown // no value of this unit has a tick now, changed or not
		}
		for _, v := range l.Values {
			if v.Held != "" && slices.Contains(a.PutBack, v.Held) {
				return nil, refused("the old value of " + cleanText(v.Name, 200, false) + " is outside the range that this revert gives it (" + v.Range.String() + "), so it can't be put back. Nothing was approved")
			}
			if v.Tick != "" && slices.Contains(a.PutBack, v.Tick) {
				if p := (place{u, v.What, v.Name}); ticked[p] {
					return nil, refused("two old values of " + cleanText(v.Name, 200, false) + " are ticked, and only one can be put back. Nothing was approved")
				} else {
					ticked[p] = true
				}
				ticks[u] = append(ticks[u], v.Tick)
			}
		}
	}
	found := slices.Concat(slices.Collect(maps.Values(ticks))...)
	for _, t := range a.PutBack {
		if !slices.Contains(found, t) {
			return nil, refused(missing)
		}
	}
	for _, u := range slices.Sorted(maps.Keys(ticks)) {
		var picks []func([]contract.LostList) (int, error)
		for _, l := range b.whichLists(ctx, r, u) {
			picks = append(picks, l.pick)
		}
		if len(picks) == 0 {
			return nil, refused(whyPutChanged)
		}
		units = append(units, u)
		if err := b.Saved.KeepPutBack(ctx, u, id, at, picks, ticks[u]); errors.Is(err, ErrPutChanged) {
			return nil, refused(whyPutChanged)
		} else if err != nil {
			b.Logf("builder: %s: keeping the old values of %s to be put back: %v", id, u, err)
			return nil, refused(whyNotKept)
		}
	}
	return done, nil
}

func (b *Builder) dropPutBack(unit, id string) error {
	err := b.Saved.DropPutBack(unit, id)
	if err != nil && !b.putLogged {
		b.Logf("builder: %s: removing the old values of %s that were to be put back: %v", id, unit, err)
	}
	b.putLogged = err != nil
	return err
}

// notPutBack says in the activity of r that what was chosen for unit isn't put back.
func (b *Builder) notPutBack(r store.Request, unit string) {
	b.say(r, "The old values that were to be put back into "+unit+" are not: it wasn't started")
}

// sweepPutBacks removes every choice whose approval is gone, or whose revert has its result. It
// looks at what is kept and not at how a request ended, so no way out of an approval can miss it.
func (b *Builder) sweepPutBacks() {
	if b.Saved == nil || len(b.Saved.PutBacks()) == 0 {
		return
	}
	b.putMu.Lock() // not between a choice and its approval
	defer b.putMu.Unlock()
	for _, p := range b.Saved.PutBacks() {
		r, err := b.Store.Get(p.Request)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err == nil && holdsChoice(r, p.Approved) {
			continue
		}
		if b.dropPutBack(p.Unit, p.Request) == nil && err == nil && len(p.Names) > 0 && neverStarted(r, p.Approved) {
			b.notPutBack(r, p.Unit) // a try of it later doesn't either
		}
	}
}

// UsePutBack has the next start of each unit on commit follow what was chosen at the approval of
// request at approved.
func (b *Builder) UsePutBack(request, commit string, approved time.Time) {
	if b.Saved == nil {
		return
	}
	for _, p := range b.Saved.PutBacks() {
		if p.Request == request && p.Approved.Equal(approved) {
			b.Saved.UsePutBack(p.Unit, request, commit, approved)
		}
	}
}

// chosen are the names of the old values that r's approval has put back, while it is on its way.
func (b *Builder) chosen(r store.Request) map[string][]string {
	if b.Saved == nil || !keepsChoice(r) {
		return nil
	}
	var out map[string][]string
	for _, p := range b.Saved.PutBacks() {
		if p.Request == r.ID && holdsChoice(r, p.Approved) && len(p.Names) > 0 {
			if out == nil {
				out = map[string][]string{}
			}
			out[p.Unit] = p.Names
		}
	}
	return out
}

// tellPutBack says in res, the result of r, what became of each value that was to be put back.
func (b *Builder) tellPutBack(r store.Request, res *contract.ApplyResult) {
	if b.Saved == nil {
		return
	}
	res.Units = slices.Clone(res.Units) // the start's result has them too
	if r.Apply != nil {                 // once more: nothing is put back again, and what the first try said stays
		for i := range res.Units {
			u := &res.Units[i]
			if j := slices.IndexFunc(r.Apply.Units, func(x contract.UnitApply) bool { return x.Unit == u.Unit }); j >= 0 {
				u.PutBack = r.Apply.Units[j].PutBack
			}
		}
		return
	}
	if !keepsChoice(r) {
		return
	}
	for u := range b.chosen(r) {
		if !slices.ContainsFunc(res.Units, func(x contract.UnitApply) bool { return x.Unit == u }) {
			b.notPutBack(r, u)
		}
	}
	for i := range res.Units {
		u := &res.Units[i]
		by, ok := b.Saved.PutBackDone(u.Unit, r.ID, r.Decision.At)
		if !ok {
			continue
		}
		move := func(to string, which func(name string) bool) {
			var stay []string
			for _, n := range by[contract.PutDone] {
				if which(n) {
					by[to] = append(by[to], n)
				} else {
					stay = append(stay, n)
				}
			}
			by[contract.PutDone] = stay
		}
		if u.RolledBack {
			to := contract.PutUndone
			if u.Undone != nil && !u.Undone.Back {
				to = contract.PutLeft
			}
			move(to, func(string) bool { return true })
		}
		if u.Lost != nil {
			move(contract.PutRefused, func(name string) bool {
				return slices.ContainsFunc(u.Lost.Lines, func(l contract.UndoneLine) bool {
					return (l.Kind == contract.LostType || l.Kind == contract.LostGone) &&
						slices.ContainsFunc(l.Names, func(n string) bool {
							return n == name || strings.HasPrefix(n, name+".") || strings.HasPrefix(n, name+"[")
						})
				})
			})
		}
		u.PutBack = b.Saved.PutBackLines(by)
	}
}
