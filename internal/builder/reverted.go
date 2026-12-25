package builder

// What the change that a revert is about made the units lose of their saved values, for the
// revert's card. It is worked out at each look and never kept: not in the request, and so not on
// main or the git server.

import (
	"context"
	"errors"
	"slices"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// after says whether commit holds old. Unlike Workspace.Holds it tells a no from a git that
// doesn't answer. Neither can change, so it is asked once.
func (b *Builder) after(ctx context.Context, commit, old string) (bool, error) {
	key := [2]string{commit, old}
	b.mu.Lock()
	yes, ok := b.afterOf[key]
	b.mu.Unlock()
	if ok {
		return yes, nil
	}
	yes = b.WS.Holds(ctx, commit, old)
	if !yes && !(b.WS.HasCommit(ctx, commit) && b.WS.HasCommit(ctx, old)) {
		return false, errors.New("a commit is unread: " + commit + " or " + old)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.afterOf == nil || len(b.afterOf) >= 1024 {
		b.afterOf = map[[2]string]bool{}
	}
	b.afterOf[key] = yes
	return yes, nil
}

// revertedLost is that for r in review, by unit: nil when r is no revert, or nothing is lost.
func (b *Builder) revertedLost(ctx context.Context, r store.Request) map[string]api.RevertedUnit {
	if b.Saved == nil || r.RevertOf == "" || lastCommit(r) == "" {
		return nil
	}
	target, err := b.Store.Get(r.RevertOf)
	if err != nil || target.Merge == "" {
		return nil
	}
	changed, err := b.changedSince(ctx, r.Base, lastCommit(r))
	if err != nil {
		if ctx.Err() == nil {
			b.Logf("builder: %s: what the change it reverts lost: %v", r.ID, err)
		}
		return map[string]api.RevertedUnit{"": {Values: []api.RevertedValue{}, Why: api.RevertedTrouble}}
	}
	out := map[string]api.RevertedUnit{}
	for _, u := range Units(changed) {
		if !contract.ValidUnit(u) || !restarts(u, changed) {
			continue
		}
		own, well := ranWell(target, u)
		if well && own == nil {
			continue // its own start lost nothing, or it needed none
		}
		l, found, err := b.Saved.LostAt(ctx, u, func(l contract.LostList) (bool, error) {
			if well {
				return l.N == own.N && l.At.Equal(own.At), nil
			}
			// It failed, and came along with a later one. That start's version has it, and the one
			// before hadn't. Without the one before, the list can be about any change.
			if l.From == "" {
				return false, nil
			}
			if yes, err := b.after(ctx, l.To, target.Merge); !yes || err != nil {
				return false, err
			}
			had, err := b.after(ctx, l.From, target.Merge)
			return !had && err == nil, err
		})
		switch {
		case err != nil:
			if ctx.Err() == nil {
				b.Logf("builder: %s: what the change it reverts made %s lose: %v", r.ID, u, err)
			}
			l = api.RevertedUnit{Why: api.RevertedTrouble}
		case !found && names(own):
			l = api.RevertedUnit{Why: api.RevertedGone}
		}
		if l.Values == nil {
			l.Values = []api.RevertedValue{}
		}
		if len(l.Values) > 0 || l.Some || l.Why != "" {
			out[u] = l
		}
	}
	return out
}

// ranWell says whether r's own apply left unit on it, and what the unit lost then.
func ranWell(r store.Request, unit string) (*contract.Lost, bool) {
	if r.Apply == nil {
		return nil, false
	}
	i := slices.IndexFunc(r.Apply.Units, func(u contract.UnitApply) bool { return u.Unit == unit })
	if i < 0 || !r.Apply.Units[i].OK || r.Apply.Units[i].RolledBack {
		return nil, false
	}
	return r.Apply.Units[i].Lost, true
}

// names says whether l has saved values, and not only a substitute or a doubt.
func names(l *contract.Lost) bool {
	return l != nil && slices.ContainsFunc(l.Lines, func(l contract.UndoneLine) bool {
		return l.Kind == contract.LostType || l.Kind == contract.LostGone
	})
}
