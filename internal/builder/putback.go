package builder

// Values that a person has a unit start with: old ones on a revert, from what the change that it
// reverts lost (reverted.go), and on any request new initial ones, which the saved values would win
// over (savedcheck.go). They choose on the card. The choice stays on the plant's side, with the values: the
// request, its record and main never get either. It belongs to one approval, by its time, and it
// goes when the request has a result, or that approval is gone.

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
	// The values are in the lists that the picks choose, and in stays, which can be nil.
	KeepPutBack(ctx context.Context, unit, id string, approved time.Time, picks []func([]contract.LostList) (int, error), stays Stays, ticks []string) error
	PutBacks() []PutBack
	// UsePutBack has the next start of unit on commit follow the choice.
	UsePutBack(unit, id, commit string, approved time.Time)
	// PutBackDone is what became of it: contract.Put* and the names, the new initial values apart.
	// false: there is none.
	PutBackDone(unit, id string, approved time.Time) (back, inits map[string][]string, ok bool)
	PutBackLines(by map[string][]string) []contract.UndoneLine
	DropPutBack(unit, id string) error
}

// PutBack is one choice that is kept, for one unit.
type PutBack struct {
	Request  string
	Approved time.Time // zero when it can't be read
	Unit     string
	Names    []string // of old values
	Inits    []string // of new initial values
}

// ErrPutChanged: a value to be put back, or the one that the unit has instead, isn't what it was.
var ErrPutChanged = errors.New("a value to be put back has changed")

const (
	whyPutChanged = "a value that you ticked, or what is saved instead, has changed since. Nothing was approved. Look at the values again, then approve"
	whyPutUnknown = "Cuttle can't say right now whether the unit can start with what you ticked. Nothing was approved. The card says why. Approving without a tick works"
	whySetAside   = "what a unit had saved was set aside since the card was worked out, as the version that it runs doesn't use it. Nothing was approved. Look at the card again, then approve"
	whyNotKept    = "the values that you ticked could not be kept, so nothing was approved. Approving without a tick works"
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
	ticks, missing := map[string][]string{}, whyPutChanged
	type place struct{ unit, what, name string }
	ticked := map[place]bool{}
	for u, l := range b.savedValues(ctx, r) {
		for _, v := range l.Values {
			if v.Tick != "" && slices.Contains(a.PutBack, v.Tick) {
				ticked[place{u, v.What, v.Name}] = true
				ticks[u] = append(ticks[u], v.Tick)
			}
		}
	}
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
					return nil, refused("two values of " + cleanText(v.Name, 200, false) + " are ticked, and the unit can start with only one. Nothing was approved")
				} else {
					ticked[p] = true
				}
				ticks[u] = append(ticks[u], v.Tick)
			}
		}
	}
	if head, err := b.WS.Head(ctx); err != nil {
		missing = whyPutUnknown
	} else if _, _, holds := b.savedOf(ctx, r, head); !holds {
		missing = whyPutUnknown // Cuttle looks again, and no new initial value has a tick until then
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
		units = append(units, u)
		if err := b.Saved.KeepPutBack(ctx, u, id, at, picks, b.staysIn(ctx, r, u), ticks[u]); errors.Is(err, ErrPutChanged) {
			return nil, refused(whyPutChanged)
		} else if err != nil {
			b.Logf("builder: %s: keeping the values that %s is to start with: %v", id, u, err)
			return nil, refused(whyNotKept)
		}
	}
	return done, nil
}

func (b *Builder) dropPutBack(unit, id string) error {
	err := b.Saved.DropPutBack(unit, id)
	if err != nil && !b.putLogged {
		b.Logf("builder: %s: removing the values that %s was to start with: %v", id, unit, err)
	}
	b.putLogged = err != nil
	return err
}

// notPutBack says in the activity of r that what was chosen for unit didn't go in.
func (b *Builder) notPutBack(r store.Request, unit string) {
	b.say(r, "The values that were ticked for "+unit+" are not in it: it wasn't started")
}

// sweepPutBacks removes every choice whose approval is gone, or whose request has its result. It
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
		if b.dropPutBack(p.Unit, p.Request) == nil && err == nil && len(p.Names)+len(p.Inits) > 0 && neverStarted(r, p.Approved) {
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

// chosen are the names of the old values that r's approval has put back, and of the new initial
// ones that it has the units start with, while it is on its way.
func (b *Builder) chosen(r store.Request) (old, inits map[string][]string) {
	if b.Saved == nil || !keepsChoice(r) {
		return nil, nil
	}
	add := func(m *map[string][]string, unit string, names []string) {
		if len(names) == 0 {
			return
		}
		if *m == nil {
			*m = map[string][]string{}
		}
		(*m)[unit] = names
	}
	for _, p := range b.Saved.PutBacks() {
		if p.Request == r.ID && holdsChoice(r, p.Approved) {
			add(&old, p.Unit, p.Names)
			add(&inits, p.Unit, p.Inits)
		}
	}
	return old, inits
}

// tellPutBack says in res, the result of r, what became of each value that was chosen.
func (b *Builder) tellPutBack(r store.Request, res *contract.ApplyResult) {
	if b.Saved == nil {
		return
	}
	res.Units = slices.Clone(res.Units) // the start's result has them too
	if r.Apply != nil {                 // once more: nothing is put back again, and what the first try said stays
		for i := range res.Units {
			u := &res.Units[i]
			if j := slices.IndexFunc(r.Apply.Units, func(x contract.UnitApply) bool { return x.Unit == u.Unit }); j >= 0 {
				u.PutBack, u.SetInit = r.Apply.Units[j].PutBack, r.Apply.Units[j].SetInit
			}
		}
		return
	}
	if !keepsChoice(r) {
		return
	}
	old, inits := b.chosen(r)
	units := maps.Clone(old)
	if units == nil {
		units = map[string][]string{}
	}
	maps.Copy(units, inits)
	for _, u := range slices.Sorted(maps.Keys(units)) {
		if !slices.ContainsFunc(res.Units, func(x contract.UnitApply) bool { return x.Unit == u }) {
			b.notPutBack(r, u)
		}
	}
	for i := range res.Units {
		u := &res.Units[i]
		back, set, ok := b.Saved.PutBackDone(u.Unit, r.ID, r.Decision.At)
		if !ok {
			continue
		}
		move := func(to string, which func(name string) bool) {
			for _, by := range []map[string][]string{back, set} {
				var stay []string
				for _, n := range by[contract.PutDone] {
					if which(n) {
						by[to] = append(by[to], n)
					} else {
						stay = append(stay, n)
					}
				}
				if by != nil {
					by[contract.PutDone] = stay
				}
			}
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
		if in := set[contract.PutDone]; len(in) > 0 { // nothing is put back there
			set[contract.PutInit] = in
			delete(set, contract.PutDone)
		}
		u.PutBack, u.SetInit = b.Saved.PutBackLines(back), b.Saved.PutBackLines(set)
	}
}
