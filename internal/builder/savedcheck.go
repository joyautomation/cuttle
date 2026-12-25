package builder

// What approving a change would do to the units' saved values, for the card of a request in
// review. The answer lives here, in memory: it never gets into the request, so not to main or to
// the git server either. It decides nothing.
//
// The loop makes it after the request reached its review, so it holds up neither its twin nor its
// approval, and again whenever it no longer holds: after a restart of Cuttle, when a unit was
// started anew since, and when main has other files of the unit since. An approval puts the change
// on what main has, so there is an answer only while the unit runs what main has, and the change
// was made on that.

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/store"
)

// SavedChecker loads a change with a copy of what a unit has saved (twin.Manager.CheckSaved).
type SavedChecker interface {
	// Run names unit's present run, another one after each start, its commit and when it was
	// started; "" when it doesn't run.
	Run(unit string) (run, commit string, began time.Time)
	// Check takes 20 s at the most. dir is an export of the change. ok is false when the unit has
	// nothing saved that a change could lose.
	Check(ctx context.Context, id, unit, dir string) (c contract.SavedCheck, values []api.LostValue, ok bool)
	// Hidden is why unit's values aren't shown to who reads the card, "" when they are, as in
	// api.LostUnit.
	Hidden(ctx context.Context, unit string) string
}

// savedSettles is how long after a unit's start the copy of its saved file can still be the one
// from before it: naut saves within 2 s, and Cuttle copies that every 5 s.
const savedSettles = 10 * time.Second

// savedCheck is the answer for one commit of a request.
type savedCheck struct {
	commit, base string
	head         string // main's, before the check began
	failed       bool   // Cuttle couldn't tell which units it is about
	units        map[string]savedUnit
}

type savedUnit struct {
	run    string // it was made while this one ran
	say    bool
	check  contract.SavedCheck
	values []api.LostValue
}

// restarts says whether paths has files of unit that restart it.
func restarts(unit string, paths []string) bool {
	return slices.ContainsFunc(paths, func(p string) bool { return UnitOf(p) == unit && reconcile.TouchesRuntime([]string{p}) })
}

// savedOf is the kept answer for r, and whether it still holds with main at head. The caller
// doesn't hold b.mu.
func (b *Builder) savedOf(ctx context.Context, r store.Request, head string) (c savedCheck, kept, holds bool) {
	b.mu.Lock()
	c, kept = b.savedBy[r.ID]
	b.mu.Unlock()
	kept = kept && c.commit == lastCommit(r) && c.base == r.Base
	if !kept {
		return savedCheck{}, false, false
	}
	since, err := b.changedSince(ctx, c.head, head)
	if err != nil {
		return c, true, false
	}
	for u, x := range c.units {
		if run, _, _ := b.Saved.Run(u); run != x.run || restarts(u, since) {
			return c, true, false
		}
	}
	return c, true, true
}

// SavedChecks is what r's card says. An answer that no longer holds is not shown.
func (b *Builder) SavedChecks(ctx context.Context, r store.Request) []contract.SavedCheck {
	if b.Saved == nil || r.State != store.Review || lastCommit(r) == "" {
		return nil
	}
	head, err := b.WS.Head(ctx)
	if err != nil {
		return []contract.SavedCheck{{Why: contract.SavedTrouble}}
	}
	c, kept, holds := b.savedOf(ctx, r, head)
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
	head, err := b.WS.Head(ctx)
	if err != nil {
		return out
	}
	c, _, holds := b.savedOf(ctx, r, head)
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

// checkSavedDue makes one answer that is missing or no longer holds, unless a revert goes first or
// a unit was started just now. It says whether it did.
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
	b.savedDue = time.Time{}
	b.mu.Unlock()
	if b.firstRevert(b.live(all), b.waitsForRemote) != nil {
		return false
	}
	head := ""
	for _, r := range all {
		if !review[r.ID] || lastCommit(r) == "" {
			continue
		}
		if head == "" {
			var err error
			if head, err = b.WS.Head(ctx); err != nil {
				b.Logf("builder: the checks of saved values wait: main is unread: %v", err)
				return false
			}
		}
		if _, _, holds := b.savedOf(ctx, r, head); !holds && b.checkSaved(ctx, r, head) {
			return true
		}
	}
	return false
}

// checkSaved makes the answer for r. An approval, a comment or a revert that goes first cuts it
// short, and nothing is kept then. It is false when it is too early for one: the loop looks again
// at savedDue.
func (b *Builder) checkSaved(ctx context.Context, r store.Request, head string) bool {
	cctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	unwatch := b.watch(cctx, r, cancel)
	c, early := b.lookAtSaved(cctx, r, head)
	unwatch()
	if cctx.Err() != nil {
		return true
	}
	if !early.IsZero() {
		b.mu.Lock()
		if b.savedDue.IsZero() || early.Before(b.savedDue) {
			b.savedDue = early
		}
		b.mu.Unlock()
		return false
	}
	b.mu.Lock()
	b.savedBy[r.ID] = c
	b.mu.Unlock()
	if b.TwinChanged != nil {
		b.TwinChanged(r.ID)
	}
	return true
}

// lookAtSaved makes the answer for r with main at head. early is when to look again, if a unit was
// started too short a time ago: what is known to be saved can still be from before that start.
func (b *Builder) lookAtSaved(ctx context.Context, r store.Request, head string) (c savedCheck, early time.Time) {
	c = savedCheck{commit: lastCommit(r), base: r.Base, head: head, units: map[string]savedUnit{}}
	changed, err := b.changedSince(ctx, r.Base, c.commit)
	if err != nil {
		b.Logf("builder: %s: its saved values: what it changes is unread: %v", r.ID, err)
		c.failed = true
		return c, early
	}
	onMain, mainErr := b.changedSince(ctx, r.Base, head)
	dir := filepath.Join(b.State, "export", r.ID+".saved")
	var load []string // the units to ask about
	for _, p := range changed {
		u := UnitOf(p)
		if _, seen := c.units[u]; seen || !contract.ValidUnit(u) || !restarts(u, changed) {
			continue
		}
		run, commit, began := b.Saved.Run(u)
		x := savedUnit{run: run, check: contract.SavedCheck{Unit: u, At: b.now()}}
		// Loaded on another version of the unit than the one that saved the values, or than the one
		// that the approval puts the change on, the change can seem to lose nothing, or too much.
		var since []string
		err := mainErr
		if run != "" && err == nil {
			since, err = b.changedSince(ctx, commit, r.Base)
		}
		switch {
		case run == "": // not loaded, but it can have something saved
			load = append(load, u)
		case err != nil:
			if ctx.Err() == nil {
				b.Logf("builder: %s: its saved values: %v", r.ID, err)
			}
			x.say, x.check.Why = true, contract.SavedTrouble
		case restarts(u, since) || restarts(u, onMain):
			x.say, x.check.Why = true, contract.SavedMoved
		default:
			if t := began.Add(savedSettles); time.Now().Before(t) && t.After(early) {
				early = t
			}
			load = append(load, u)
		}
		c.units[u] = x
	}
	if !early.IsZero() || len(load) == 0 {
		return c, early
	}
	defer os.RemoveAll(dir)
	if err = os.RemoveAll(dir); err == nil {
		err = b.WS.Export(ctx, c.commit, dir)
	}
	if err != nil && ctx.Err() == nil {
		b.Logf("builder: %s: its saved values: %v", r.ID, err)
	}
	var wg sync.WaitGroup
	done := make([]savedUnit, len(load))
	for i, u := range load {
		done[i] = c.units[u]
		x := &done[i]
		if err != nil {
			x.say, x.check.Why = true, contract.SavedTrouble
			continue
		}
		wg.Go(func() {
			got, values, ok := b.Saved.Check(ctx, r.ID, u, dir)
			got.Unit, got.At = u, x.check.At
			x.say, x.check, x.values = ok, got, values
		})
	}
	wg.Wait()
	for i, u := range load {
		c.units[u] = done[i]
	}
	return c, early
}
