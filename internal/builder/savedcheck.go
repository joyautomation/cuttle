package builder

// What approving a change would do to the units' saved values, for the card of a request in
// review. The answer lives here, in memory: it never gets into the request, so not to main or to
// the git server either. It decides nothing.
//
// The loop makes it after the request reached its review, so it holds up neither the twin nor the
// approval, and again whenever it no longer holds: after a restart of Cuttle, and when a unit was
// started anew since.

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/store"
)

// SavedChecker loads a change with a copy of what a unit has saved (twin.Manager.CheckSaved).
type SavedChecker interface {
	// Run names unit's present run, another one after each start, and its commit; "" when it
	// doesn't run.
	Run(unit string) (run, commit string)
	// Check takes 20 s at the most. dir is an export of the change. ok is false when the unit has
	// nothing saved that a change could lose.
	Check(ctx context.Context, id, unit, dir string) (c contract.SavedCheck, values []api.LostValue, ok bool)
	// Hidden is why unit's values aren't shown to who reads the card, "" when they are, as in
	// api.LostUnit.
	Hidden(ctx context.Context, unit string) string
}

// savedCheck is the answer for one commit of a request.
type savedCheck struct {
	commit, base string
	failed       bool // Cuttle couldn't tell which units it is about
	units        map[string]savedUnit
}

type savedUnit struct {
	run    string // it was made while this one ran
	say    bool
	check  contract.SavedCheck
	values []api.LostValue
}

// savedOf is the kept answer for r, and whether it still holds. The caller doesn't hold b.mu.
func (b *Builder) savedOf(r store.Request) (c savedCheck, kept, holds bool) {
	b.mu.Lock()
	c, kept = b.savedBy[r.ID]
	b.mu.Unlock()
	kept = kept && c.commit == lastCommit(r) && c.base == r.Base
	if !kept {
		return savedCheck{}, false, false
	}
	for u, x := range c.units {
		if run, _ := b.Saved.Run(u); run != x.run {
			return c, true, false
		}
	}
	return c, true, true
}

// SavedChecks is what r's card says. An answer that no longer holds is not shown.
func (b *Builder) SavedChecks(r store.Request) []contract.SavedCheck {
	if b.Saved == nil || r.State != store.Review || lastCommit(r) == "" {
		return nil
	}
	c, kept, holds := b.savedOf(r)
	switch {
	case !kept:
		return []contract.SavedCheck{{Why: contract.SavedChecking}}
	case c.failed:
		return []contract.SavedCheck{{Why: contract.SavedTrouble}}
	}
	var out []contract.SavedCheck
	for _, u := range sortedKeys(c.units) {
		switch x := c.units[u]; {
		case !holds:
			out = append(out, contract.SavedCheck{Unit: u, Why: contract.SavedChecking})
		case x.say:
			out = append(out, x.check)
		}
	}
	return out
}

func sortedKeys(m map[string]savedUnit) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// savedValues are the values behind the names in SavedChecks.
func (b *Builder) savedValues(ctx context.Context, r store.Request) map[string]api.LostUnit {
	out := map[string]api.LostUnit{}
	if b.Saved == nil || r.State != store.Review {
		return out
	}
	c, _, holds := b.savedOf(r)
	if !holds {
		return out
	}
	for u, x := range c.units {
		if !x.say || len(x.check.Lines) == 0 {
			continue
		}
		l := api.LostUnit{Values: []api.LostValue{}, Why: b.Saved.Hidden(ctx, u)}
		if l.Why == "" {
			l.Values = append(l.Values, x.values...)
		}
		out[u] = l
	}
	return out
}

// checkSavedDue makes one answer that is missing or no longer holds, unless a revert goes first.
// It says whether it did.
func (b *Builder) checkSavedDue(ctx context.Context, all []store.Request) bool {
	if b.Saved == nil {
		return false
	}
	review := map[string]bool{}
	for _, r := range all {
		review[r.ID] = r.State == store.Review
	}
	b.mu.Lock()
	for id := range b.savedBy {
		if !review[id] {
			delete(b.savedBy, id)
		}
	}
	b.mu.Unlock()
	if b.firstRevert(b.live(all), b.waitsForRemote) != nil {
		return false
	}
	for _, r := range all {
		if !review[r.ID] || lastCommit(r) == "" {
			continue
		}
		if _, _, holds := b.savedOf(r); !holds {
			b.checkSaved(ctx, r)
			return true
		}
	}
	return false
}

// checkSaved makes the answer for r. An approval, a comment or a revert that goes first cuts it
// short, and nothing is kept then.
func (b *Builder) checkSaved(ctx context.Context, r store.Request) {
	cctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	unwatch := b.watch(cctx, r, cancel)
	c := b.lookAtSaved(cctx, r)
	unwatch()
	if cctx.Err() != nil {
		return
	}
	b.mu.Lock()
	b.savedBy[r.ID] = c
	b.mu.Unlock()
	if b.TwinChanged != nil {
		b.TwinChanged(r.ID)
	}
}

func (b *Builder) lookAtSaved(ctx context.Context, r store.Request) savedCheck {
	c := savedCheck{commit: lastCommit(r), base: r.Base, units: map[string]savedUnit{}}
	changed, err := b.changedSince(ctx, r.Base, c.commit)
	if err != nil {
		b.Logf("builder: %s: its saved values: what it changes is unread: %v", r.ID, err)
		c.failed = true
		return c
	}
	byUnit := map[string][]string{}
	for _, p := range changed {
		if u := UnitOf(p); contract.ValidUnit(u) {
			byUnit[u] = append(byUnit[u], p)
		}
	}
	dir := filepath.Join(b.State, "export", r.ID+".saved")
	defer os.RemoveAll(dir)
	exported := false
	var wg sync.WaitGroup
	var mu sync.Mutex
	for u, paths := range byUnit {
		if !reconcile.TouchesRuntime(paths) {
			continue // it goes on running
		}
		run, commit := b.Saved.Run(u)
		x := savedUnit{run: run, check: contract.SavedCheck{Unit: u, At: b.now()}}
		if run != "" {
			// Approving puts the change on what main has by then. On another version of the unit than
			// the one that saved the values, what that one added would seem lost.
			since, err := b.changedSince(ctx, commit, r.Base)
			moved := slices.ContainsFunc(since, func(p string) bool { return UnitOf(p) == u && reconcile.TouchesRuntime([]string{p}) })
			if err == nil && !moved && !exported {
				if err = os.RemoveAll(dir); err == nil {
					err = b.WS.Export(ctx, c.commit, dir)
				}
				exported = err == nil
			}
			switch {
			case err != nil:
				if ctx.Err() == nil {
					b.Logf("builder: %s: its saved values: %v", r.ID, err)
				}
				x.say, x.check.Why = true, contract.SavedTrouble
			case moved:
				x.say, x.check.Why = true, contract.SavedMoved
			default:
				wg.Go(func() {
					got, values, ok := b.Saved.Check(ctx, r.ID, u, dir)
					got.Unit, got.At = u, x.check.At
					x.say, x.check, x.values = ok, got, values
					mu.Lock()
					defer mu.Unlock()
					c.units[u] = x
				})
				continue
			}
		}
		mu.Lock()
		c.units[u] = x
		mu.Unlock()
	}
	wg.Wait()
	return c
}
