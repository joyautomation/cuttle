package builder

import (
	"errors"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// A rollout holds main from its first push until it ends, also while it stands still: whatever landed
// above it would have to go to instances that don't have the change below. holdsMain can't say so, as
// it ends when main is pushed. The state of the request doesn't matter: a rollout whose change the
// builder's own units didn't take is on one that is apply-failed.

// rolling is the request whose rollout hasn't ended, nil for none.
func rolling(all []store.Request) *store.Request {
	for i := range all {
		if all[i].Rollout.Open() {
			return &all[i]
		}
	}
	return nil
}

// endsRollout: r takes out the change that h brings to the instances, alone or with others. Such a
// revert is what ends a rollout, so it never waits for one. One that takes out others too has to pass as
// well: a change has one open revert at a time, so while that one waited nobody could file another.
func endsRollout(r, h store.Request) bool { return r.RevertOf.Names(h.ID) }

// behindRollout is the request whose rollout keeps r off main, nil for none.
func behindRollout(all []store.Request, r store.Request) *store.Request {
	if h := rolling(all); h != nil && h.ID != r.ID && !endsRollout(r, *h) {
		return h
	}
	return nil
}

// endReverted ends the rollouts whose change a revert took out, and says whether it did. It goes by what
// is saved of the revert, so a kill between the two leaves nothing open. A revert that ended without its push
// ends the rollout too: it is on main, the next approval takes it to every instance, and nothing could
// be approved otherwise.
func (b *Builder) endReverted(all []store.Request) (did bool) {
	for _, h := range all {
		if !h.Rollout.Open() {
			continue
		}
		for _, r := range all {
			if !endsRollout(r, h) || r.Merge == "" || !r.State.Terminal() {
				continue
			}
			_, err := b.Store.Update(h.ID, func(x *store.Request) error {
				if !x.Rollout.Open() {
					return errNoChange
				}
				x.Rollout.End = store.RolloutReverted
				return nil
			})
			if err != nil && !errors.Is(err, errNoChange) {
				b.Logf("builder: %s: its rollout isn't saved as ended by the revert %s: %v", h.ID, r.ID, err)
			}
			did = did || err == nil
			break
		}
	}
	return did
}

// whereRollout says where h's change is on its way.
func whereRollout(h store.Request) string {
	switch o := h.Rollout; {
	case o.Stopped() && o.Stop.Box != "":
		return "which stopped at " + oneLine(o.Stop.Box)
	case o.Stopped():
		return "which stopped on its way to the instances"
	}
	return "which is on its way from one instance to the next"
}

// rolloutWait is what the card of the approval r says while h's rollout keeps it waiting. A revert can be
// in a hurry, so its card says how it gets past.
func rolloutWait(r, h store.Request) *api.Waiting {
	w := &api.Waiting{Why: api.WaitRollout, Request: h.ID, Text: "waiting for " + h.ID + ", " + whereRollout(h)}
	switch {
	case r.RevertOf != "":
		w.Text = "revert " + h.ID + " first, then this one: it waits for " + h.ID + ", " + whereRollout(h)
	case h.Rollout.Stopped():
		w.Text += ": try that again or revert it"
	}
	return w
}
