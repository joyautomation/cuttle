package builder

import (
	"context"
	"slices"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/store"
)

// A person can go back at an instance, and then its units stay on what they ran before the version that they left
// (internal/follow/back.go). What that means to a change: whether it ends the hold goes by the files that it gives the
// instance against those of the version that was left, as the instance itself decides it, and never by what the units run.

// endsHold reports whether commit gives the instance other files than left, which a person there went back from. What
// can't be compared counts as a difference: then a person has to know of it.
func (b *Builder) endsHold(ctx context.Context, instance, left, commit string) bool {
	was, err := b.System(left)
	if err != nil {
		return true
	}
	next, err := b.System(commit)
	if err != nil {
		return true
	}
	had, has := was.UnitsOn(instance), next.UnitsOn(instance)
	return slices.ContainsFunc(had, func(u string) bool { return !slices.Contains(has, u) }) ||
		slices.ContainsFunc(has, func(u string) bool { return !slices.Contains(had, u) || b.alters(ctx, left, commit, u) })
}

// runsThat reports whether what an instance runs is just what commit gives it, so that none of its units restarts. One
// that is down doesn't count.
func (b *Builder) runsThat(ctx context.Context, instance, commit string, units map[string]rollout.Unit) bool {
	sys, err := b.System(commit)
	if err != nil {
		return false
	}
	wanted, some := sys.UnitsOn(instance), false
	for u, x := range units {
		if x.Commit == "" {
			continue
		}
		if !slices.Contains(wanted, u) || b.alters(ctx, x.Commit, commit, u) {
			return false
		}
		some = true
	}
	return some
}

// blocked is why commit, which has something to do at x, may not go there as things are, "" for nothing.
func (b *Builder) blocked(ctx context.Context, commit string, x rollout.Box, s rollout.Seen) rollout.Why {
	switch {
	case s.HoldUnread && s.Heard:
		return rollout.Unread
	case s.Held == nil:
		return ""
	case !b.endsHold(ctx, x.Name, s.Held.Left, commit):
		return rollout.HeldThere // it was tried again, or a person went back from it
	case s.Held.Is(x.Knows), b.runsThat(ctx, x.Name, commit, s.Units):
		return ""
	}
	return rollout.HeldThere
}

// lookAt is what is known of an instance, with what keeps commit from it.
func (b *Builder) lookAt(ctx context.Context, commit string, x rollout.Box) rollout.Seen {
	if x.Name == b.Instance {
		return rollout.Seen{}
	}
	s := b.Fleet.Seen(x.Name)
	if len(x.Runs)+len(x.Stops) > 0 {
		s.Blocked = b.blocked(ctx, commit, x, s)
	}
	return s
}

// planHold is what the card says of a hold at x before the approval of commit, nil for none.
func (b *Builder) planHold(ctx context.Context, all []store.Request, commit string, x rollout.Box, s rollout.Seen) *api.PlanHold {
	if s.Held == nil {
		return nil
	}
	h := &api.PlanHold{Hold: *s.Held, Title: leftTitle(all, x.Name, s.Held.Left), Does: api.HoldEnds}
	switch {
	case !b.endsHold(ctx, x.Name, h.Left, commit):
		h.Does = api.HoldStays
	case b.runsThat(ctx, x.Name, commit, s.Units):
		h.Does = api.HoldEndsItself
	}
	return h
}

// leftTitle is the title of the change that the instance was given with the version left, "" when that isn't known.
func leftTitle(all []store.Request, instance, left string) string {
	for _, r := range all {
		if r.Rollout == nil {
			continue
		}
		for _, t := range r.Rollout.Tries {
			if t.Commit == left && slices.ContainsFunc(t.Boxes, func(x rollout.Box) bool { return x.Name == instance && len(x.Runs)+len(x.Stops) > 0 }) {
				return r.Title
			}
		}
	}
	return ""
}

// knownHolds are those of the holds that a card showed that are there still. Any other one stops the change at its instance.
func (b *Builder) knownHolds(saw []rollout.KnownHold) (out []rollout.KnownHold) {
	if b.Fleet == nil {
		return nil
	}
	for _, h := range saw {
		if b.Fleet.Seen(h.Name).Held.Is(&h.Hold) && !slices.ContainsFunc(out, func(o rollout.KnownHold) bool { return o.Name == h.Name }) {
			out = append(out, h)
		}
	}
	return out
}

// withKnown notes in boxes which holds a person had read of.
func withKnown(boxes []rollout.Box, known []rollout.KnownHold) {
	for i := range boxes {
		for _, h := range known {
			if h.Name == boxes[i].Name {
				hold := h.Hold
				boxes[i].Knows = &hold
			}
		}
	}
}

// heldAtEnd are the instances that a person holds on something else than the change that has just gone to all.
func heldAtEnd(boxes []rollout.Box, seen map[string]rollout.Seen, unheard []string) (out []store.RolloutHeld) {
	for _, x := range boxes {
		switch s := seen[x.Name]; {
		case slices.Contains(unheard, x.Name):
		case s.Held != nil:
			out = append(out, store.RolloutHeld{Name: x.Name, By: s.Held.By, At: s.Held.At.UTC()})
		case s.HoldUnread && s.Heard:
			out = append(out, store.RolloutHeld{Name: x.Name})
		}
	}
	return out
}

// holdsAgain are the holds that r, tried again, would end with other files than those units run: a click that has
// read of them takes them along. why says that it would only stop there again, "" when not.
func (b *Builder) holdsAgain(ctx context.Context, all []store.Request, r store.Request) (out []api.PlanHoldAt, why string) {
	t := r.Rollout.Try()
	for _, x := range t.Boxes {
		if x.Name == b.Instance || len(x.Runs)+len(x.Stops) == 0 {
			continue
		}
		s, at := b.Fleet.Seen(x.Name), r.Rollout.Stop != nil && r.Rollout.Stop.Box == x.Name
		if s.HoldUnread && s.Heard {
			if at {
				why = x.Name + " still can't read whether somebody holds its units: let go there first"
			}
			continue
		}
		h := b.planHold(ctx, all, t.Commit, x, s)
		switch {
		case h == nil || h.Does == api.HoldEndsItself:
		case h.Does == api.HoldEnds:
			out = append(out, api.PlanHoldAt{Name: x.Name, PlanHold: *h})
		case at:
			why = oneLine(h.By) + " holds the units of " + x.Name + " since " + h.At.UTC().Format(time.DateTime) + " UTC, and this change doesn't end that: let go there first, or revert this"
		}
	}
	return out, why
}
