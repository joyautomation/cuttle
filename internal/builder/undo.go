package builder

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// What a revert takes out, what stays, and whether it can be done at all, for the card of the
// change and for that of its revert. It is worked out on main as it is at each look and never kept.

const (
	undoTime  = 2 * time.Second // for one look: a card never waits longer for this
	undoNamed = 3               // the requests that a line names; the rest is a number
	undoPaths = 1000            // the most files that git is asked about in one call
	undoMost  = 8               // the most changes that are offered to go out together
	undoLook  = 2 * undoMost    // the most that are looked at to say that it would be more
)

// overlaps begins the reason of a revert that failed because later changes are in its way.
const overlaps = "the revert doesn't apply to main as it is now"

func overlapText(paths []string) string {
	if len(paths) == 0 {
		return overlaps
	}
	in := make([]string, 0, undoNamed)
	for _, p := range paths[:min(len(paths), undoNamed)] {
		in = append(in, cleanText(p, 200, false))
	}
	more := ""
	if len(paths) > undoNamed {
		more = " and more files"
	}
	return overlaps + ": it overlaps with what changed later in " + strings.Join(in, ", ") + more
}

// Undo is what the card of r says of reverting: r itself when that can be reverted, or the
// changes that r, a revert in review or one that failed for an overlap, takes out. nil when
// there is nothing to say, or it couldn't be read. What the time wasn't enough for is left out.
func (b *Builder) Undo(ctx context.Context, r store.Request) *api.Undo {
	targets := []store.Request{r}
	switch {
	case r.RevertOf != "" && (r.State == store.Review || r.State == store.Failed && strings.HasPrefix(r.FailedReason, overlaps)):
		ts, _, err := b.undoes(ctx, r)
		if err != nil {
			return nil
		}
		targets = ts
	case r.State != store.Applied && r.State != store.ApplyFailed:
		return nil
	}
	if targets[0].Merge == "" {
		return nil
	}
	all, err := b.Store.List()
	if err != nil {
		b.Logf("builder: %s: what a revert leaves is unread: %v", r.ID, err)
		return nil
	}
	short, end := context.WithTimeout(ctx, b.undoFor())
	defer end()
	by := byID(all)
	u, same, err := b.undo(short, targets, by)
	if err == nil && u != nil && targets[0].ID == r.ID && (u.Overlap || len(same) > 0) {
		var w wayOut
		w, err = b.together(short, r, same, by)
		u.Together, u.Back = undoRefs(w.ids, by, len(w.ids)), comesBack(w.ids, by)
		if w.first != "" {
			x := undoRef(w.first, by)
			u.First = &x
		}
	}
	if u != nil {
		u.Unsure = err != nil
	}
	if err != nil && ctx.Err() == nil {
		b.Logf("builder: %s: whether it can be taken out alone, and what stays, isn't fully known: %v", r.ID, err)
	}
	return u
}

func (b *Builder) undoFor() time.Duration {
	if b.undoLimit != 0 {
		return b.undoLimit
	}
	return undoTime
}

// undo is Undo for targets, newest first, without what could go out together. same is all of what
// its Same names some of. With an error it is what was known by then, or nil.
func (b *Builder) undo(ctx context.Context, targets []store.Request, by map[string]*store.Request) (u *api.Undo, same []string, err error) {
	head, err := b.WS.Head(ctx)
	if err != nil {
		return nil, nil, err
	}
	ms, err := b.WS.Merges(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	target := targets[len(targets)-1] // the oldest
	at := slices.Index(ms, Merge{ID: target.ID, Commit: target.Merge})
	if at < 0 {
		return nil, nil, nil // main hasn't got it
	}
	ms = ms[:at]
	var ids, commits []string
	for _, x := range targets {
		ids, commits = append(ids, x.ID), append(commits, x.Merge)
	}
	u = &api.Undo{Of: undoRef(target.ID, by), Later: []api.UndoRef{}}
	if n := len(ids) - 1; n > 0 {
		u.With, u.Back = undoRefs(ids[:n], by, n), comesBack(ids, by)
	}
	stay, gone := stays(ms, ids, by)
	if len(ids) > 1 {
		gone = "" // it can have taken out one of them, and not the others
	}
	out := &api.Undo{Of: u.Of, With: u.With, Later: u.Later, Out: true}
	if gone != "" {
		x := undoRef(gone, by)
		out.Gone, out.GoneState = &x, string(by[gone].Shown())
	}
	u.LaterMore = max(0, len(stay)-undoNamed)
	u.Later = undoRefs(stay, by, undoNamed)
	u.Mixed = len(stay) > 0
	var unread error
	if !u.Mixed { // main can have been changed by hand
		half, end := context.WithTimeout(ctx, b.undoFor()/2) // the dry run gets the rest
		to := head
		for _, x := range targets { // what isn't theirs is between them
			var ps []string
			ps, unread = b.pathsBetween(half, x.Merge, to)
			u.Mixed = u.Mixed || slices.ContainsFunc(ps, func(p string) bool { return !strings.HasPrefix(p, ".cuttle/") })
			if to = x.Base; unread != nil || u.Mixed {
				break
			}
		}
		end()
	}
	// Before the names, so that they never use up its time.
	rp, err := b.WS.RevertTree(ctx, commits, head)
	if gone != "" && (err != nil || rp.Conflict != "" || rp.Empty) {
		return out, nil, err // only a dry run that would change main says that the change is back
	}
	u.SameUnknown = len(stay) > 0 && rp.Conflict == ""
	if err != nil {
		return u, nil, errors.Join(unread, err)
	}
	var own []string
	for _, x := range targets {
		ps, perr := b.pathsBetween(ctx, x.Base, lastCommit(x))
		own, err = append(own, ps...), errors.Join(err, perr)
	}
	slices.Sort(own)
	own = slices.Compact(own)
	switch {
	case rp.Conflict != "":
		u.Overlap = true
	case !rp.Empty || err == nil && len(own) == 0: // a request without a change has nothing to be out
		u.Clean = true
	case err == nil:
		return out, nil, nil
	}
	if err = errors.Join(unread, err); err != nil {
		return u, nil, err
	}
	if len(stay) > undoNamed { // those of the same units are named first
		near, err := b.touching(ctx, target.Merge, unitDirs(own), stay)
		if err != nil {
			return u, nil, err
		}
		u.Later = undoRefs(slices.Concat(near, slices.DeleteFunc(slices.Clone(stay), func(id string) bool { return slices.Contains(near, id) })), by, undoNamed)
	}
	if u.Clean {
		if len(own) > undoPaths {
			return u, nil, nil
		}
		same, err = b.touching(ctx, target.Merge, own, stay)
		// A revert that stays took out something from before the target, and that can't need it.
		same = slices.DeleteFunc(same, func(id string) bool { return isRevert(by[id]) })
		u.Same, u.SameMore = undoRefs(same, by, undoNamed), max(0, len(same)-undoNamed)
		u.SameUnknown = err != nil
		return u, same, err
	}
	// All of them: git doesn't say which of them it is.
	way, err := b.touching(ctx, commits[rp.At], rp.Paths, stay)
	u.Way = undoRefs(way, by, len(way))
	return u, nil, err
}

func isRevert(r *store.Request) bool { return r != nil && r.RevertOf != "" }

// comesBack are the changes that are on main again once ids are out: those that a revert among ids
// had taken out.
func comesBack(ids []string, by map[string]*store.Request) (out []api.UndoRef) {
	for _, id := range ids {
		if x := by[id]; isRevert(x) {
			for _, old := range x.RevertOf.Words() {
				if !slices.Contains(ids, old) && !slices.ContainsFunc(out, func(r api.UndoRef) bool { return r.ID == old }) {
					out = append(out, undoRef(old, by))
				}
			}
		}
	}
	return out
}

// wayOut is how a change can be taken out that can't be, or shouldn't be, taken out alone.
type wayOut struct {
	ids   []string // together, newest first and the change itself last; nil: not so
	first string   // that would be too many: the newest of them, which can go alone
}

// together is how a person can take out x with others in one revert: with those in also, and with
// what is in their way. There is none when there is no such revert, or it would be of too many. It
// is everything that has to go, or nothing: never as far as the time was enough.
func (b *Builder) together(ctx context.Context, x store.Request, also []string, by map[string]*store.Request) (w wayOut, err error) {
	if len(also) >= undoMost {
		return w, nil
	}
	head, err := b.WS.Head(ctx)
	if err != nil {
		return w, err
	}
	key := strings.Join(append([]string{head, x.ID, x.Merge}, also...), " ")
	b.mu.Lock()
	w, ok := b.togetherOf[key] // an open card asks again and again
	b.mu.Unlock()
	if !ok {
		if w, err = b.findWayOut(ctx, x, also, head, by); err != nil {
			return wayOut{}, err
		}
		b.mu.Lock()
		if b.togetherOf == nil || len(b.togetherOf) >= 64 {
			b.togetherOf = map[string]wayOut{}
		}
		b.togetherOf[key] = w
		b.mu.Unlock()
	}
	can := func(id string) bool {
		if y := by[id]; y == nil || !canRevert(*y) {
			return false
		}
		for _, r := range by {
			if r.RevertOf.Names(id) && !r.State.Terminal() {
				return false
			}
		}
		return true
	}
	for _, id := range w.ids {
		if !can(id) {
			return wayOut{}, nil
		}
	}
	if w.first != "" && !can(w.first) {
		return wayOut{}, nil
	}
	return w, nil
}

// findWayOut is together on main as it is at head, whatever the requests' states are.
func (b *Builder) findWayOut(ctx context.Context, x store.Request, also []string, head string, by map[string]*store.Request) (w wayOut, err error) {
	ms, err := b.WS.Merges(ctx, "")
	if err != nil {
		return w, err
	}
	at := slices.Index(ms, Merge{ID: x.ID, Commit: x.Merge})
	if at < 0 {
		return w, nil
	}
	ms = ms[:at+1]
	stay, _ := stays(ms[:at], []string{x.ID}, by)
	try := func(in []string) (ids []string, rp Replayed, err error) {
		var commits []string
		for _, m := range ms {
			if slices.Contains(in, m.ID) {
				ids, commits = append(ids, m.ID), append(commits, m.Commit)
			}
		}
		rp, err = b.WS.RevertTree(ctx, commits, head)
		return ids, rp, err
	}
	in := append([]string{x.ID}, also...)
	fixed := len(in)
	most := undoMost
	if len(also) == 0 {
		most = undoLook // whether it is too many is known only once all of them are
	}
	var ids []string
	for {
		var rp Replayed
		if ids, rp, err = try(in); err != nil {
			return w, err
		}
		if rp.Conflict == "" {
			if rp.Empty {
				return w, nil
			}
			break
		}
		// The newest first: git doesn't say which of them it is. Those not needed go again below.
		since := ms[slices.IndexFunc(ms, func(m Merge) bool { return m.ID == ids[rp.At] })].Commit
		way, err := b.touching(ctx, since, rp.Paths, stay)
		if err != nil {
			return w, err
		}
		way = slices.DeleteFunc(way, func(id string) bool { return slices.Contains(in, id) })
		if len(way) == 0 || len(in) == most {
			return w, nil // changed by hand, or too many
		}
		in = append(in, way[0])
	}
	for i := fixed; i < len(in); {
		less, rp, err := try(slices.Delete(slices.Clone(in), i, i+1))
		if err != nil {
			return w, err
		}
		if rp.Conflict != "" || rp.Empty {
			i++
			continue
		}
		in, ids = slices.Delete(in, i, i+1), less
		i = fixed // one that was needed only for this one isn't any more
	}
	switch {
	case len(ids) < 2:
	case len(also) > 0 && slices.ContainsFunc(ids, func(id string) bool { return isRevert(by[id]) }):
		// x can go alone. Nobody has to have an older change back for that.
	case len(ids) <= undoMost:
		w.ids = ids
	case !isRevert(by[ids[0]]):
		w.first = ids[0] // the revert of all of them begins with it, and nothing overlaps there
	}
	return w, nil
}

// canRevert says whether a person can file a revert of r, as far as r goes.
func canRevert(r store.Request) bool {
	return (r.State == store.Applied || r.State == store.ApplyFailed) && r.Merge != ""
}

// touching are those of ids that changed one of paths since the commit, newest first. None when
// there are too many paths to ask about.
func (b *Builder) touching(ctx context.Context, since string, paths, ids []string) ([]string, error) {
	if len(paths) == 0 || len(paths) > undoPaths || len(ids) == 0 {
		return nil, nil
	}
	ms, err := b.WS.Touching(ctx, since, paths)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range ms {
		if slices.Contains(ids, m.ID) {
			out = append(out, m.ID)
		}
	}
	return out, nil
}

// stays are the requests among ms, the merges after the oldest of the targets, newest first, whose
// change main still has and that are no target: neither one that was reverted since nor that
// revert. gone is the last one that reverted a target, by the requests alone: somebody can have
// put the change back by hand.
func stays(ms []Merge, targets []string, by map[string]*store.Request) (ids []string, gone string) {
	undone, known := map[string]bool{}, map[string]bool{} // known: a target, or later
	for _, id := range targets {
		known[id] = true
	}
	for _, m := range ms {
		known[m.ID] = true
	}
	for _, m := range ms {
		if undone[m.ID] {
			continue
		}
		if x := by[m.ID]; x != nil && x.RevertOf != "" {
			older := false // it took out something from before the target too, and that stays out
			for _, id := range x.RevertOf.Words() {
				undone[id] = true
				if slices.Contains(targets, id) && gone == "" {
					gone = m.ID
				}
				older = older || !known[id]
			}
			if !older {
				continue
			}
		}
		if slices.Contains(targets, m.ID) {
			continue
		}
		ids = append(ids, m.ID)
	}
	return ids, gone
}

// unitDirs are the folders of the units that the paths are in.
func unitDirs(paths []string) (dirs []string) {
	for _, u := range Units(paths) {
		dirs = append(dirs, "units/"+u)
	}
	return dirs
}

func undoRef(id string, by map[string]*store.Request) api.UndoRef {
	ref := api.UndoRef{ID: id}
	if x := by[id]; x != nil {
		ref.Title = listTitle(*x)
	}
	return ref
}

func undoRefs(ids []string, by map[string]*store.Request, most int) []api.UndoRef {
	out := []api.UndoRef{}
	for _, id := range ids[:min(len(ids), most)] {
		out = append(out, undoRef(id, by))
	}
	return out
}
