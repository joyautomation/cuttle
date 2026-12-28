package builder

// What the change that a revert is about made the units lose of their saved values, for the
// revert's card. It is worked out at each look and never kept: not in the request, and so not on
// main or the git server.

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// after is Workspace.After. A yes and a no can't change, so either is asked for once. An error is
// not kept.
func (b *Builder) after(ctx context.Context, commit, old string) (bool, error) {
	key := [2]string{commit, old}
	b.mu.Lock()
	yes, ok := b.afterOf[key]
	b.mu.Unlock()
	if ok {
		return yes, nil
	}
	yes, err := b.WS.After(ctx, commit, old)
	if err != nil {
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
	if _, _, err := b.undoes(ctx, r); err != nil {
		return nil
	}
	changed, err := b.changedSince(ctx, r.Base, lastCommit(r))
	if err != nil {
		if ctx.Err() == nil {
			b.Logf("builder: %s: what the change it reverts lost: %v", r.ID, err)
		}
		return map[string]api.RevertedUnit{"": {Values: []api.RevertedValue{}, Why: api.RevertedTrouble}}
	}
	var checked savedCheck
	holds := false
	if head, err := b.WS.Head(ctx); err == nil {
		checked, _, holds = b.savedOf(ctx, r, head)
	}
	out := map[string]api.RevertedUnit{}
	for _, u := range Units(changed) {
		if !contract.ValidUnit(u) || !restarts(u, changed) {
			continue
		}
		var ls []api.RevertedUnit
		for _, x := range b.whichLists(ctx, r, u) {
			l, found, err := b.Saved.LostAt(ctx, u, x.pick)
			switch {
			case err != nil:
				if ctx.Err() == nil {
					b.Logf("builder: %s: what the change it reverts made %s lose: %v", r.ID, u, err)
				}
				l = api.RevertedUnit{Why: api.RevertedTrouble}
			case !found && has(x.own, contract.LostType, contract.LostGone):
				l = api.RevertedUnit{Why: api.RevertedGone}
			case !found && has(x.own, contract.LostAll, contract.LostSome, contract.LostNotCompared):
				l = api.RevertedUnit{Some: true}
			}
			offerPutBack(&l, checked.units[u].fits, holds)
			ls = append(ls, l)
		}
		l := oneOfLost(ls)
		if len(l.Values) > 0 || l.Some || l.Why != "" {
			out[u] = l
		}
	}
	return out
}

// oneOfLost is what the changes that go out together lost, from what each lost, newest first. Of a
// name that several lost it has the newest old value that the revert takes.
func oneOfLost(ls []api.RevertedUnit) api.RevertedUnit {
	out := api.RevertedUnit{Values: []api.RevertedValue{}}
	if len(ls) == 0 {
		return out
	}
	out.At = ls[0].At
	at := map[[2]string]int{}
	settled := map[[2]string]bool{} // no older value takes its place
	for _, l := range ls {
		if len(l.Values) > 0 && len(out.Values) == 0 {
			out.At = l.At
		}
		out.More += l.More
		out.Some = out.Some || l.Some
		out.Why = cmp.Or(out.Why, l.Why)
		out.PutWhy = cmp.Or(out.PutWhy, l.PutWhy)
		for _, v := range l.Values {
			k := [2]string{v.What, v.Name}
			i, twice := at[k]
			switch {
			case !twice:
				at[k] = len(out.Values)
				out.Values = append(out.Values, v)
			case !settled[k] && v.Tick != "":
				out.Values[i] = v
			}
			// One that could be put back, and has neither a Tick nor a no, is still unknown.
			settled[k] = settled[k] || v.Tick != "" || v.Fit != "" && !v.Unfit
		}
	}
	if len(out.Values) > 0 && slices.Contains([]string{api.RevertedGone, api.RevertedTrouble}, out.Why) {
		out.Why, out.Some = "", true // of one of them; the values of another are here
	}
	return out
}

// lostList is where to find what one change lost.
type lostList struct {
	pick func([]contract.LostList) (int, error)
	own  *contract.Lost // what the change's own result says of it
}

// whichLists picks the lists of unit's starts that have what the changes that r reverts lost, the
// newest change first. A change whose own start lost nothing has none.
func (b *Builder) whichLists(ctx context.Context, r store.Request, unit string) (out []lostList) {
	targets, _, err := b.undoes(ctx, r)
	if err != nil {
		return nil
	}
	for _, target := range targets {
		own, well := ranWell(target, unit)
		if well && own == nil {
			continue
		}
		out = append(out, lostList{func(lists []contract.LostList) (int, error) {
			if well {
				return ownList(lists, *own)
			}
			return b.broughtBy(ctx, lists, target.Merge) // it failed, and came with another start
		}, own})
	}
	return out
}

// broughtBy is the list of the first start that brought the commit target, -1 for none. That
// start's version has it, and the one before hadn't. Without the one before, the list can be about
// any change. A list that can't be judged is an error only when the change can have come with it.
func (b *Builder) broughtBy(ctx context.Context, lists []contract.LostList, target string) (int, error) {
	var doubt error
	came := false // the change was there already
	for i, l := range lists {
		var to, from bool
		err := errUnreadList
		if l.To != "" {
			to, err = b.after(ctx, l.To, target)
		}
		if err == nil && !to {
			doubt = nil // nor did an earlier start bring it
			continue
		}
		if err == nil && l.From != "" {
			from, err = b.after(ctx, l.From, target)
			if err == nil && !from {
				if l.Unread {
					return -1, errUnreadList
				}
				return i, nil
			}
		} else if err == nil && l.Unread {
			err = errUnreadList
		}
		if ctx.Err() != nil {
			return -1, ctx.Err()
		}
		if err != nil && !came {
			doubt = err
		}
		came = came || err == nil
	}
	return -1, doubt
}

var errUnreadList = errors.New("the list of a start can't be read")

// ownList is the list that a result names, -1 for none.
func ownList(lists []contract.LostList, own contract.Lost) (int, error) {
	i := slices.IndexFunc(lists, func(l contract.LostList) bool {
		return l.N == own.N && (l.Unread || l.At.Equal(own.At))
	})
	if i >= 0 && lists[i].Unread {
		return -1, errUnreadList
	}
	return i, nil
}

// ranWell says whether r's own apply started unit on it and left it there, and what the unit lost
// then. A unit that ran it already was started before, and that start's loss is in no result.
func ranWell(r store.Request, unit string) (*contract.Lost, bool) {
	if r.Apply == nil {
		return nil, false
	}
	i := slices.IndexFunc(r.Apply.Units, func(u contract.UnitApply) bool { return u.Unit == unit })
	if i < 0 || !r.Apply.Units[i].OK || r.Apply.Units[i].RolledBack || r.Apply.Units[i].Action == contract.ActionNone {
		return nil, false
	}
	return r.Apply.Units[i].Lost, true
}

// has says whether l has a line of one of kinds.
func has(l *contract.Lost, kinds ...string) bool {
	return l != nil && slices.ContainsFunc(l.Lines, func(l contract.UndoneLine) bool { return slices.Contains(kinds, l.Kind) })
}
