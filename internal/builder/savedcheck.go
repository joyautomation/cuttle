package builder

// What approving a change would do to the units' saved values, for the card of a request in
// review. The answer lives here, in memory: it never gets into the request, so not to main or to
// the git server either, but for the names in Stays, which an approval keeps. It decides nothing.
//
// The loop makes it after the request reached its review, so it holds up neither its twin nor its
// approval, and again whenever it no longer holds: after a restart of Cuttle, when a unit was
// started anew since, and when main has other files of the unit since. An approval puts the change
// on what main has, so there is an answer only while the unit runs what main has, and the change
// was made on that. Files that restart nothing (a note, a test) may differ. What is loaded then is
// what the approval would make: a new initial value goes into that version of the unit alone.
//
// An approval also reaches units that the change isn't about: one that doesn't run what main has
// gets that with it, and one that is down is started. Their lines need no load, so they aren't
// kept: each look at the card works them out (savedAlong).

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	// What comes after the last # in run is another one once what the unit has saved was set aside.
	Run(unit string) (run, commit string, began time.Time)
	// Check takes 20 s at the most, or twice that when it has to load what unit runs too. dir is an export of the change. ok is false when the unit has
	// nothing saved that a change could lose.
	// c and values are without what stays says.
	Check(ctx context.Context, id, unit, dir string) (c contract.SavedCheck, values []api.LostValue, stays Stays, ok bool)
	// Wants are the units that commit wants here.
	Wants(commit string) ([]string, error)
	// Has says whether unit has something saved, and why no change could be checked with it, ""
	// when one could. It is quick.
	Has(unit string) (why string, ok bool)
	// Earlier is for a unit that has something saved: whether it starts from its initial values all the
	// same on version, made of main at head, as it was deleted and made again, and when what it has
	// saved was written.
	Earlier(ctx context.Context, unit, head, version string) (remade bool, written time.Time)
	// Hidden is why unit's values aren't shown to who reads the card, "" when they are, as in
	// api.LostUnit.
	Hidden(ctx context.Context, unit string) string
	// LostAt is what unit lost at the start whose list pick chooses of those that are kept, oldest
	// first, and hasn't got back. found is false when pick chooses none (-1).
	LostAt(ctx context.Context, unit string, pick func([]contract.LostList) (int, error)) (l api.RevertedUnit, found bool, err error)
	PutBacker
}

// Stays are the saved values that a unit goes on with although the change gives them new initial
// ones, as one check found them.
type Stays interface {
	// Now is that with what the unit has saved now: people and the program go on writing. A value
	// that it can start with instead of the saved one has a Tick.
	Now() ([]contract.UndoneLine, []api.LostValue)
}

// savedSettles is how long after a unit's start the copy of its saved file can still be the one
// from before it: naut saves within 2 s, and Cuttle copies that every 5 s.
const savedSettles = 10 * time.Second

// savedAgain is how long an answer stays that a git error is in.
const savedAgain = time.Minute

// savedCheck is the answer for one commit of a request.
type savedCheck struct {
	commit, base string
	head         string    // main's, before the check began
	failed       bool      // Cuttle couldn't tell which units it is about
	again        time.Time // when to make it once more although it holds, zero for never
	units        map[string]savedUnit
}

type savedUnit struct {
	run    string // it was made while this one ran
	commit string // and that was on this commit
	say    bool
	check  contract.SavedCheck
	values []api.LostValue
	stays  Stays                      // nil: none
	fits   map[string]contract.PutFit // of a revert: whether it takes the old values, by their Fit; nil: unknown
	clash  bool                       // the change doesn't go onto main as it is
}

// ofFolder: the answer is about each file of the unit, also one that restarts nothing.
func (x savedUnit) ofFolder() bool { return x.stays != nil || x.clash }

// inFolder says whether one of paths is in unit's folder.
func inFolder(unit string, paths []string) bool {
	return slices.ContainsFunc(paths, func(p string) bool { return UnitOf(p) == unit })
}

// restarts says whether paths, brought to unit, give it another version: the reconciler's own
// rule. A root file can restart every unit, but then each goes on with its own files as they
// were, so nothing that it saved stops fitting: no line for that.
func restarts(unit string, paths []string) bool {
	own, _ := reconcile.Touches(ChangedByUnit(paths), unit)
	return own
}

// savedWants are the units that commit wants, kept: finding out takes an export.
func (b *Builder) savedWants(commit string) ([]string, error) {
	b.mu.Lock()
	units, ok := b.savedOn[commit]
	b.mu.Unlock()
	if ok {
		return units, nil
	}
	units, err := b.Saved.Wants(commit)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.savedOn == nil || len(b.savedOn) >= 64 {
		b.savedOn = map[string][]string{}
	}
	b.savedOn[commit] = units
	return units, nil
}

// savedAlong are the lines of the units that r doesn't change and that its approval gives another
// version, or starts, with main at head: those that have something saved. An approval compares
// what a unit runs with the merge, not with what r was made on.
func (b *Builder) savedAlong(ctx context.Context, r store.Request, head string) ([]contract.SavedCheck, error) {
	changed, err := b.changedSince(ctx, r.Base, lastCommit(r))
	if err != nil {
		return nil, err
	}
	type diff struct {
		paths []string
		err   error
	}
	lacks := map[string]diff{} // by the commit that a unit runs
	seen := map[string]bool{}
	var out []contract.SavedCheck
	for _, commit := range []string{head, lastCommit(r)} { // r can bring a unit here
		units, err := b.savedWants(commit)
		if err != nil {
			return nil, err
		}
		for _, u := range units {
			if seen[u] || restarts(u, changed) {
				continue
			}
			seen[u] = true
			why := contract.SavedAlong
			if run, on, _ := b.Saved.Run(u); run != "" {
				d, ok := lacks[on]
				if !ok {
					d.paths, d.err = b.changedSince(ctx, on, head)
					lacks[on] = d
				}
				if d.err != nil {
					b.Logf("builder: %s: the saved values of %s: what main has and it doesn't run is unread: %v", r.ID, u, d.err)
					why = contract.SavedTrouble
				} else if !restarts(u, d.paths) {
					continue
				}
			}
			if known, ok := b.Saved.Has(u); ok {
				c := contract.SavedCheck{Unit: u, At: b.now(), Why: cmp.Or(known, why)}
				b.savedEarlier(ctx, &c, head, commit)
				out = append(out, c)
			}
		}
	}
	return out, nil
}

// savedEarlier says whether what the unit of c has saved is an earlier unit's to version, made of main at
// head, and has c say so then. A unit that runs can be one too: its instance skipped the deletion. That
// what is saved can't be read or copied stands before it.
func (b *Builder) savedEarlier(ctx context.Context, c *contract.SavedCheck, head, version string) bool {
	switch c.Why {
	case "", contract.SavedDown, contract.SavedAlong, contract.SavedMoved, contract.SavedTrouble:
	default:
		return false
	}
	remade, written := b.Saved.Earlier(ctx, c.Unit, head, version)
	if c.Why == contract.SavedDown {
		c.Written = written
	}
	if remade {
		c.Runs = c.Why != contract.SavedDown
		c.Why = contract.SavedRemade
	}
	return remade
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
		run, on, _ := b.Saved.Run(u)
		if run != x.run || restarts(u, since) || x.ofFolder() && inFolder(u, since) {
			return c, true, false
		}
		// A swap of its programs is no new run.
		if swapped, err := b.changedSince(ctx, x.commit, on); err != nil || restarts(u, swapped) {
			return c, true, false
		}
	}
	return c, true, true
}

// setAsideSince says whether what a unit has saved was set aside since r's card was worked out: that
// says then what is no longer so, and is made again.
func (b *Builder) setAsideSince(r store.Request) bool {
	b.mu.Lock()
	c, kept := b.savedBy[r.ID]
	b.mu.Unlock()
	if b.Saved == nil || !kept || c.commit != lastCommit(r) || c.base != r.Base {
		return false
	}
	for u, x := range c.units {
		run, _, _ := b.Saved.Run(u)
		if run != x.run && runOnly(run) == runOnly(x.run) {
			return true
		}
	}
	return false
}

// runOnly is run without what comes after its last #. The path before that can have one too.
func runOnly(run string) string {
	if i := strings.LastIndexByte(run, '#'); i >= 0 {
		return run[:i]
	}
	return run
}

// StartsFresh are the units of which r's card says that they start from their initial values. Their
// names are all that an agent gets of the saved check.
func (b *Builder) StartsFresh(ctx context.Context, r store.Request) (units []string) {
	for _, c := range b.SavedChecks(ctx, r) {
		if c.Fresh || c.Why == contract.SavedRemade {
			units = append(units, c.Unit)
		}
	}
	return units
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
	out, err := b.savedAlong(ctx, r, head)
	if err != nil {
		if ctx.Err() == nil {
			b.Logf("builder: %s: which units its approval restarts is unread: %v", r.ID, err)
		}
		return []contract.SavedCheck{{Why: contract.SavedTrouble}}
	}
	c, kept, holds := b.savedOf(ctx, r, head)
	switch {
	case !kept:
		out = append(out, contract.SavedCheck{Why: contract.SavedChecking})
	case c.failed:
		out = append(out, contract.SavedCheck{Why: contract.SavedTrouble})
	}
	for _, u := range sortedKeys(c.units) {
		switch x := c.units[u]; {
		case !holds:
			out = append(out, contract.SavedCheck{Unit: u, Why: contract.SavedChecking})
		case x.say:
			out = append(out, x.now().check)
		}
	}
	slices.SortFunc(out, func(x, y contract.SavedCheck) int { return cmp.Compare(x.Unit, y.Unit) })
	return out
}

// now is x with what the unit has saved now in what stays.
func (x savedUnit) now() savedUnit {
	if x.stays != nil {
		var vs []api.LostValue
		x.check.Stays, vs = x.stays.Now()
		x.values = slices.Concat(x.values, vs)
	}
	return x
}

// staysIn is what the check of r in review has of unit, nil when it doesn't hold.
func (b *Builder) staysIn(ctx context.Context, r store.Request, unit string) Stays {
	if head, err := b.WS.Head(ctx); err == nil {
		if c, _, holds := b.savedOf(ctx, r, head); holds {
			return c.units[unit].stays
		}
	}
	return nil
}

// staysOf are the lines of r's card about new initial values that its units won't use, for the
// request to keep: nil when the card has none, or none that hold.
func (b *Builder) staysOf(ctx context.Context, r store.Request) (out []contract.UnitStays) {
	if b.Saved == nil || r.State != store.Review || lastCommit(r) == "" {
		return nil
	}
	head, err := b.WS.Head(ctx)
	if err != nil {
		return nil
	}
	c, _, holds := b.savedOf(ctx, r, head)
	if !holds {
		return nil
	}
	for _, u := range sortedKeys(c.units) {
		if x := c.units[u].now(); x.say && len(x.check.Stays) > 0 {
			out = append(out, contract.UnitStays{Unit: u, At: x.check.At, Lines: x.check.Stays})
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
		if x = x.now(); !x.say || len(x.check.Lines) == 0 && len(x.check.Stays) == 0 {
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

// savedLook has the loop look again at t. The caller holds b.mu.
func (b *Builder) savedLook(t time.Time) {
	if b.savedDue.IsZero() || t.Before(b.savedDue) {
		b.savedDue = t
	}
}

// checkSavedDue makes one answer that is missing, no longer holds or is due again, unless a revert
// goes first or a unit was started just now. It says whether it did.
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
		c, _, holds := b.savedOf(ctx, r, head)
		if holds && (c.again.IsZero() || time.Now().Before(c.again)) {
			if !c.again.IsZero() {
				b.mu.Lock()
				b.savedLook(c.again)
				b.mu.Unlock()
			}
			continue
		}
		if b.checkSaved(ctx, r, head) {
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
		b.savedLook(early)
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

// wouldMake is the tree that an approval of r makes of main at head, and moves nothing. clash: none,
// as the two don't go together.
func (b *Builder) wouldMake(ctx context.Context, r store.Request, head string) (tree string, clash bool, err error) {
	var rp Replayed
	if r.RevertOf == "" {
		rp, err = b.WS.RebaseTree(ctx, lastCommit(r), head)
	} else {
		var commits []string
		_, commits, err = b.undoes(ctx, r)
		var no *cantUndo
		if errors.As(err, &no) {
			return "", true, nil
		}
		if err == nil {
			rp, err = b.WS.RevertTree(ctx, commits, head)
		}
	}
	return rp.Tree, err == nil && rp.Conflict != "", err
}

// lookAtSaved makes the answer for r with main at head. early is when to look again, if a unit was
// started too short a time ago: what is known to be saved can still be from before that start.
func (b *Builder) lookAtSaved(ctx context.Context, r store.Request, head string) (c savedCheck, early time.Time) {
	c = savedCheck{commit: lastCommit(r), base: r.Base, head: head, units: map[string]savedUnit{}}
	diffs, err := b.diffSince(ctx, r.Base, c.commit)
	changed, gone := pathsOf(diffs), RemovedUnits(diffs)
	if err != nil {
		b.Logf("builder: %s: its saved values: what it changes is unread: %v", r.ID, err)
		c.failed, c.again = true, time.Now().Add(savedAgain)
		return c, early
	}
	onMain, mainErr := b.changedSince(ctx, r.Base, head)
	dir := filepath.Join(b.State, "export", r.ID+".saved")
	var load, moved []string // the units to ask about, and those that are only looked up in the history
	for _, p := range changed {
		u := UnitOf(p)
		if _, seen := c.units[u]; seen || !contract.ValidUnit(u) || !restarts(u, changed) || slices.Contains(gone, u) {
			// A unit that goes loads nothing, and what it has saved stays: its flag says that. One that only
			// lost its manifest is refused by the checks.
			continue
		}
		run, commit, began := b.Saved.Run(u)
		x := savedUnit{run: run, commit: commit, check: contract.SavedCheck{Unit: u, At: b.now()}}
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
			c.again = time.Now().Add(savedAgain)
			x.say, x.check.Why = true, contract.SavedTrouble
		case restarts(u, since) || restarts(u, onMain):
			x.say, x.check.Why = true, contract.SavedMoved
			moved = append(moved, u)
		default:
			if t := began.Add(savedSettles); time.Now().Before(t) && t.After(early) {
				early = t
			}
			load = append(load, u)
		}
		c.units[u] = x
	}
	if !early.IsZero() || len(load)+len(moved) == 0 {
		return c, early
	}
	version := c.commit
	if slices.ContainsFunc(slices.Concat(load, moved), func(u string) bool { return inFolder(u, onMain) }) {
		var clash bool
		if version, clash, err = b.wouldMake(ctx, r, head); clash {
			version = c.commit // for the units that main has nothing new of
			clashes := func(u string) bool {
				if !inFolder(u, onMain) {
					return false
				}
				x := c.units[u]
				x.say, x.clash, x.check.Why = true, true, contract.SavedMoved
				c.units[u] = x
				return true
			}
			load, moved = slices.DeleteFunc(load, clashes), slices.DeleteFunc(moved, clashes)
		}
	}
	defer os.RemoveAll(dir)
	if err == nil {
		err = os.RemoveAll(dir)
	}
	if err == nil {
		err = b.WS.Export(ctx, version, dir)
	}
	if err != nil && ctx.Err() == nil {
		b.Logf("builder: %s: its saved values: %v", r.ID, err)
	}
	if err != nil {
		c.again = time.Now().Add(savedAgain)
	}
	has := func(u string) bool { // it has something saved, and the change doesn't delete it
		_, err := os.Lstat(filepath.Join(dir, "units", u, "nautilus.yaml"))
		_, saved := b.Saved.Has(u)
		return err == nil && saved
	}
	for _, u := range moved {
		if x := c.units[u]; err == nil && has(u) {
			b.savedEarlier(ctx, &x.check, head, version)
			c.units[u] = x
		}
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
			if has(u) {
				x.check.Why, _ = b.Saved.Has(u)
				if b.savedEarlier(ctx, &x.check, head, version) {
					x.say = true
					return // nothing of it is loaded
				}
			}
			got, values, stays, ok := b.Saved.Check(ctx, r.ID, u, dir)
			got.Unit, got.At = u, x.check.At
			if got.Why == contract.SavedDown {
				got.Written = x.check.Written
			}
			x.say, x.check, x.values, x.stays = ok, got, values, stays
			if r.RevertOf != "" && got.Why == "" && ctx.Err() == nil {
				for _, l := range b.whichLists(ctx, r, u) { // one load each: two can have the same name
					if fits := b.Saved.Fits(ctx, r.ID, u, dir, l.pick); x.fits == nil {
						x.fits = fits
					} else {
						maps.Copy(x.fits, fits)
					}
				}
			}
		})
	}
	wg.Wait()
	for i, u := range load {
		c.units[u] = done[i]
	}
	return c, early
}
