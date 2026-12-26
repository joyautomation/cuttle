package builder

import (
	"context"
	"maps"
	"slices"

	"github.com/joyautomation/cuttle/internal/api"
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
	head, err := b.WS.Head(ctx)
	if err != nil {
		return nil, err
	}
	at := map[string]string{} // what each unit runs, or ran last
	for _, wants := range []string{head, commit} {
		runs, err := b.Runs(wants)
		if err != nil {
			return nil, err
		}
		for u, c := range runs {
			if c == "" && b.Ran != nil {
				c = b.Ran(u)
			}
			if c != "" {
				at[u] = c
			}
		}
	}
	if len(at) == 0 {
		return nil, nil
	}
	all, err := b.Store.List()
	if err != nil {
		return nil, err
	}
	by := byID(all)
	var out []api.AlsoPut
	for _, u := range slices.Sorted(maps.Keys(at)) {
		ms, err := b.WS.Merges(ctx, at[u])
		if err != nil {
			return nil, err
		}
		var reqs []api.AlsoRequest
		for _, m := range ms {
			if x := by[m.ID]; x != nil && didNotTake(*x) && x.Merge == m.Commit && failedOn(*x, u) && b.changesUnit(ctx, *x, u) && !revertedIn(ms, m.ID, by) && x.ID != r.RevertOf {
				reqs = append(reqs, api.AlsoRequest{ID: x.ID, Revert: x.RevertOf != ""})
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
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
	return slices.ContainsFunc(ms, func(m Merge) bool { y := by[m.ID]; return y != nil && y.RevertOf == id })
}

// changesUnit: x's own change gives unit another version. A later change that failed on a unit
// only because that one lacked an earlier change isn't one that it didn't take: it has nothing
// for the unit, and naming it would grow the list with every approval.
func (b *Builder) changesUnit(ctx context.Context, x store.Request, unit string) bool {
	paths, err := b.changedSince(ctx, x.Base, lastCommit(x))
	if err != nil {
		b.Logf("builder: %s: what it changed can't be read: %v", x.ID, err)
		return false
	}
	return restarts(unit, paths)
}

// didNotTake: x is merged and some unit didn't take it, and it has ended or is ahead of the git server.
func didNotTake(x store.Request) bool { return x.State == store.ApplyFailed || x.Ahead() }
