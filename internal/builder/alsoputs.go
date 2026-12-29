package builder

import (
	"context"
	"maps"
	"slices"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/store"
)

// AlsoPuts are the units that approving r, in review, also puts a change on that they didn't
// take: it brings every unit to all of main, and a unit that runs an older version lacks what
// came after it, a change that it failed among them. It is read from what the units run now
// (Runs, else what a unit that is down ran last), so it is as live as the card is. What can't
// be read isn't said, and is no error on the card: a unit that never ran anything has nothing
// that it lacked.
func (b *Builder) AlsoPuts(ctx context.Context, r store.Request) []api.AlsoPut {
	commit := lastCommit(r)
	if r.State != store.Review || commit == "" || b.Runs == nil {
		return nil
	}
	out, err := b.alsoPuts(ctx, r, commit)
	if err != nil {
		if ctx.Err() == nil {
			b.Logf("builder: %s: what its approval puts on a unit again is unread: %v", r.ID, err)
		}
		return nil
	}
	return out
}

func (b *Builder) alsoPuts(ctx context.Context, r store.Request, commit string) ([]api.AlsoPut, error) {
	all, err := b.Store.List() // nothing else is read, when no change is one that a unit didn't take
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(all, func(x store.Request) bool { return x.Merge != "" && didNotTake(x) }) {
		return nil, nil
	}
	by := byID(all)
	head, err := b.WS.Head(ctx)
	if err != nil {
		return nil, err
	}
	at := map[string]string{} // what each unit runs, or ran last
	down := map[string]bool{} // units that don't run: an apply starts them
	for _, wants := range []string{head, commit} {
		runs, err := b.Runs(wants)
		if err != nil {
			return nil, err
		}
		for u, c := range runs {
			if c == "" {
				down[u] = true
				if b.Ran != nil {
					c = b.Ran(u)
				}
			}
			if c != "" {
				at[u] = c
			}
		}
	}
	// What the approval gives a unit is known only if r is made on main as it is now: then its
	// commit is what the apply compares with.
	holds, err := b.after(ctx, commit, head)
	if err != nil {
		return nil, err
	}
	var wanted []string
	if holds {
		if b.Wanted == nil {
			return nil, nil // whether r takes a unit off the instance can't be said
		}
		if wanted, err = b.Wanted(commit); err != nil {
			return nil, err
		}
	}
	logs := map[string][]Merge{} // by the commit that a unit runs
	var out []api.AlsoPut
	for _, u := range slices.Sorted(maps.Keys(at)) {
		if holds && !slices.Contains(wanted, u) {
			continue // the approval stops it
		}
		ms, ok := logs[at[u]]
		if !ok {
			if ms, err = b.WS.Merges(ctx, at[u]); err != nil {
				return nil, err
			}
			logs[at[u]] = ms
		}
		var differ map[string]bool // what the apply would change on the unit
		if holds && !down[u] {
			ps, err := b.pathsBetween(ctx, at[u], commit)
			if err != nil {
				return nil, err
			}
			differ = map[string]bool{}
			for _, p := range ps {
				differ[p] = true
			}
		}
		var reqs []api.AlsoRequest
		for _, m := range ms {
			x := by[m.ID]
			if x == nil || !didNotTake(*x) || x.Merge != m.Commit || !failedOn(*x, u) || r.RevertOf.Names(x.ID) || revertedIn(ms, m.ID, by) {
				continue
			}
			if ok, err := b.changesUnit(ctx, *x, u, differ); err != nil {
				return nil, err
			} else if ok {
				reqs = append(reqs, api.AlsoRequest{ID: x.ID, Revert: x.RevertOf != ""})
			}
		}
		if len(reqs) > 0 {
			out = append(out, api.AlsoPut{Unit: u, Requests: reqs})
		}
	}
	return out, nil
}

// failedOn: x ended with a line for unit that says it didn't take x.
func failedOn(x store.Request, unit string) bool {
	if x.Apply == nil || x.Apply.OK || x.Decision == nil || x.Decision.Kind != store.Approve {
		return false
	}
	for _, l := range x.Apply.Units {
		if l.Unit == unit {
			return !l.OK
		}
	}
	return false
}

// revertedIn: a request among ms, which the unit lacks, reverts id.
func revertedIn(ms []Merge, id string, by map[string]*store.Request) bool {
	return slices.ContainsFunc(ms, func(m Merge) bool { y := by[m.ID]; return y != nil && y.RevertOf.Names(id) })
}

// changesUnit: x's own change gives unit another version: files of its own or ones that every
// unit reads (reconcile.Touches). With differ, the files that the approval would change on the
// unit, only those count: it can take x out by hand. A later change that failed on a unit only
// because that lacked an earlier one has nothing for it, and isn't named, or the list would
// grow with every approval.
func (b *Builder) changesUnit(ctx context.Context, x store.Request, unit string, differ map[string]bool) (bool, error) {
	paths, err := b.pathsBetween(ctx, x.Base, lastCommit(x))
	if err != nil {
		return false, err
	}
	if differ != nil {
		paths = slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return !differ[p] })
	}
	own, root := reconcile.Touches(ChangedByUnit(paths), unit)
	return own || root, nil
}

// pathsBetween are the files that differ between two commits. That can't change, so it is kept.
func (b *Builder) pathsBetween(ctx context.Context, from, to string) ([]string, error) {
	key := [2]string{from, to}
	b.mu.Lock()
	ps, ok := b.pathsOf[key]
	b.mu.Unlock()
	if ok {
		return ps, nil
	}
	ps, err := b.changedSince(ctx, from, to)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pathsOf == nil || len(b.pathsOf) >= 512 {
		b.pathsOf = map[[2]string][]string{}
	}
	b.pathsOf[key] = ps
	return ps, nil
}

// didNotTake: x is merged and some unit didn't take it, and it has ended or is ahead of the git
// server, or a person has it tried again and the result isn't there yet.
func didNotTake(x store.Request) bool {
	return x.State == store.ApplyFailed || x.Ahead() || x.AppliesAgain() && x.Apply != nil && !x.Apply.OK
}
