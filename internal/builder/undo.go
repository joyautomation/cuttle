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
// change that r, a revert in review or one that failed for an overlap, takes out. nil when
// there is nothing to say, or it couldn't be read. What the time wasn't enough for is left out.
func (b *Builder) Undo(ctx context.Context, r store.Request) *api.Undo {
	target := r
	switch {
	case r.RevertOf != "" && (r.State == store.Review || r.State == store.Failed && strings.HasPrefix(r.FailedReason, overlaps)):
		t, err := b.Store.Get(r.RevertOf)
		if err != nil {
			return nil
		}
		target = t
	case r.State != store.Applied && r.State != store.ApplyFailed:
		return nil
	}
	if target.Merge == "" {
		return nil
	}
	all, err := b.Store.List()
	if err != nil {
		b.Logf("builder: %s: what a revert leaves is unread: %v", r.ID, err)
		return nil
	}
	short, end := context.WithTimeout(ctx, b.undoFor())
	defer end()
	u, err := b.undo(short, target, byID(all))
	if err != nil && ctx.Err() == nil {
		b.Logf("builder: %s: whether it can be taken out alone, and what stays, isn't fully known: %v", target.ID, err)
	}
	return u
}

func (b *Builder) undoFor() time.Duration {
	if b.undoLimit != 0 {
		return b.undoLimit
	}
	return undoTime
}

// undo is Undo for target. With an error it is what was known by then, or nil.
func (b *Builder) undo(ctx context.Context, target store.Request, by map[string]*store.Request) (*api.Undo, error) {
	head, err := b.WS.Head(ctx)
	if err != nil {
		return nil, err
	}
	ms, err := b.WS.Merges(ctx, "")
	if err != nil {
		return nil, err
	}
	at := slices.Index(ms, Merge{ID: target.ID, Commit: target.Merge})
	if at < 0 {
		return nil, nil // main hasn't got it
	}
	ms = ms[:at]
	u := &api.Undo{Of: undoRef(target.ID, by), Later: []api.UndoRef{}}
	stay, gone := stays(ms, target.ID, by)
	out := &api.Undo{Of: u.Of, Later: u.Later, Out: true}
	if gone != "" {
		x := undoRef(gone, by)
		out.Gone, out.GoneState = &x, string(by[gone].Shown())
	}
	u.LaterMore = max(0, len(stay)-undoNamed)
	u.Later = undoRefs(stay, by, undoNamed)
	u.Mixed = len(stay) > 0
	var unread error
	if !u.Mixed { // main can have been changed by hand
		var ps []string
		half, end := context.WithTimeout(ctx, b.undoFor()/2) // the dry run gets the rest
		ps, unread = b.pathsBetween(half, target.Merge, head)
		end()
		u.Mixed = slices.ContainsFunc(ps, func(p string) bool { return !strings.HasPrefix(p, ".cuttle/") })
	}
	// Before the names, so that they never use up its time.
	rp, err := b.WS.RevertTree(ctx, target.Merge, head)
	if gone != "" && (err != nil || rp.Conflict != "" || rp.Empty) {
		return out, err // only a dry run that would change main says that the change is back
	}
	u.SameUnknown = len(stay) > 0 && rp.Conflict == ""
	if err != nil {
		return u, errors.Join(unread, err)
	}
	own, err := b.pathsBetween(ctx, target.Base, lastCommit(target))
	switch {
	case rp.Conflict != "":
		u.Overlap = true
	case !rp.Empty || err == nil && len(own) == 0: // a request without a change has nothing to be out
		u.Clean = true
	case err == nil:
		return out, nil
	}
	if err = errors.Join(unread, err); err != nil {
		return u, err
	}
	if len(stay) > undoNamed { // those of the same units are named first
		near, err := b.touching(ctx, target.Merge, unitDirs(own), stay)
		if err != nil {
			return u, err
		}
		u.Later = undoRefs(slices.Concat(near, slices.DeleteFunc(slices.Clone(stay), func(id string) bool { return slices.Contains(near, id) })), by, undoNamed)
	}
	if u.Clean {
		if len(own) > undoPaths {
			return u, nil
		}
		same, err := b.touching(ctx, target.Merge, own, stay)
		u.Same, u.SameMore = undoRefs(same, by, undoNamed), max(0, len(same)-undoNamed)
		u.SameUnknown = err != nil
		return u, err
	}
	// All of them: git doesn't say which of them it is.
	way, err := b.touching(ctx, target.Merge, rp.Paths, stay)
	u.Way = undoRefs(way, by, len(way))
	return u, err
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

// stays are the requests among ms, the merges after id's, newest first, whose change main still
// has: neither one that was reverted since nor that revert. gone is the last one that reverted
// id, by the requests alone: somebody can have put the change back by hand.
func stays(ms []Merge, id string, by map[string]*store.Request) (ids []string, gone string) {
	undone, later := map[string]bool{}, map[string]bool{}
	for _, m := range ms {
		later[m.ID] = true
	}
	for _, m := range ms {
		if undone[m.ID] {
			continue
		}
		if x := by[m.ID]; x != nil && x.RevertOf != "" {
			undone[x.RevertOf] = true
			if x.RevertOf == id {
				if gone == "" {
					gone = m.ID
				}
				continue
			}
			if later[x.RevertOf] {
				continue
			}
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
