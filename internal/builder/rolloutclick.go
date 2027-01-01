package builder

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/store"
)

// What a person does about a change that goes from one instance to the next: stop it, have it go on without
// waiting for one that nobody hears, or have it tried again. Each click is one write to the request, and
// goRound acts on what is saved. None signs or pushes anything itself.

// rolloutSeen names what a card showed of a rollout: the try and its stop.
func rolloutSeen(o *store.Rollout) string {
	at := int64(0)
	if o.Stop != nil {
		at = o.Stop.At.UnixNano()
	}
	return fmt.Sprintf("%d-%d", len(o.Tries), at)
}

// refusedBy: an instance or a unit had the change and it didn't go well there, so the same version isn't offered to it
// again. A stop for any other reason ends by going on where it stood.
func refusedBy(s rollout.Stop, own string) bool {
	switch s.Why {
	case rollout.ByHand, rollout.NoToken, rollout.Silent, rollout.NotSigned, rollout.HeldThere, rollout.Unread:
		return false
	}
	return s.Box != own
}

// RolloutOffer is what a person can do about r's rollout now, nil for nothing.
func (b *Builder) RolloutOffer(ctx context.Context, r store.Request) (*api.RolloutOffer, error) {
	o := r.Rollout
	if !o.Open() || !b.leads() {
		return nil, nil
	}
	all, err := b.Store.List()
	if err != nil {
		return nil, err
	}
	offer := &api.RolloutOffer{Seen: rolloutSeen(o)}
	for _, do := range []string{api.RolloutStop, api.RolloutWithout, api.RolloutAgain} {
		why, err := b.mayRollout(ctx, all, r, do)
		if err != nil {
			return nil, err
		}
		if why == "" {
			offer.Can = append(offer.Can, do)
			if do == api.RolloutAgain {
				offer.NewTry = b.newTry(r)
				offer.Holds, _ = b.holdsAgain(ctx, all, r)
			}
		} else if do == api.RolloutAgain && o.Stopped() {
			offer.NotAgain = why
		}
	}
	if o.Stopped() && o.Stop.Revert != "" {
		offer.RevertLost = !goingOut(all, r)
	}
	return offer, nil
}

// mayRollout says why a person can't do that about r's rollout, "" when they can.
func (b *Builder) mayRollout(ctx context.Context, all []store.Request, r store.Request, do string) (string, error) {
	o := r.Rollout
	switch {
	case !o.Open():
		return "it isn't on its way to the instances any more", nil
	case !b.leads():
		return "Cuttle runs without a git server or a signing key", nil
	case goingOut(all, r):
		return "a revert is taking it out", nil
	}
	switch do {
	case api.RolloutStop:
		if o.Stopped() {
			return "it has stopped", nil
		}
		if !canStop(r) {
			return "it isn't on its way to the other instances yet", nil
		}
		return "", nil
	case api.RolloutWithout:
		if !o.Stopped() || !slices.ContainsFunc(o.Try().Boxes, o.Stop.CanGoOnWithout) {
			return "only an instance that nobody hears can be left out, and none that loses a unit", nil
		}
		return "", nil
	case api.RolloutAgain:
		switch {
		case !o.Stopped():
			return "it hasn't stopped", nil
		case r.State == store.Applying:
			return "it is on its way to the units here", nil
		case r.State == store.ApplyFailed && o.Stop.Why != rollout.ByHand && !neverApplied(r):
			return "the units here come first: try it again on them", nil
		// One whose approval stopped this, and that has none now, holds nothing up: approved again it stops this again.
		case openRevert(all, r.ID) != "" && (o.Stop.Revert == "" || b.newTry(r)):
			return openRevert(all, r.ID) + " is reverting it", nil
		}
		if _, why := b.holdsAgain(ctx, all, r); why != "" || !b.newTry(r) {
			return why, nil
		}
		return b.above(ctx, r)
	}
	return "nothing can do that", nil
}

// canStop: r is on its way to the other instances, or at the units here with main pushed. Before that a stop would have
// the push refused, which ends the request. Stop has a phase for it.
func canStop(r store.Request) bool {
	return canBring(r) || r.State == store.Applying && pushed(r)
}

// newTry: trying r again takes a version of its own. One whose push never got through is pushed as it is.
func (b *Builder) newTry(r store.Request) bool {
	t := r.Rollout.Try()
	return !neverApplied(r) && (len(t.Boxes) == 0 || refusedBy(r.Rollout.Stop.Stop, b.Instance))
}

// above says why nothing with r's files alone can go out, "" when it can: main has other files by now. Cuttle's own
// records don't count, as no instance gets them.
func (b *Builder) above(ctx context.Context, r store.Request) (string, error) {
	head, err := b.WS.Head(ctx)
	if err != nil {
		return "", err
	}
	paths, err := b.changedSince(ctx, r.Rollout.Try().Commit, head)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(paths, func(p string) bool { return !strings.HasPrefix(p, ".cuttle/") }) {
		return "somebody put a commit of their own on main after it, and that would go out with it. Revert this change instead: it can be filed again then, and goes out with that commit", nil
	}
	return "", nil
}

// Rollout is a person's click on the card of a change that is on its way. The caller has checked who.
func (b *Builder) Rollout(ctx context.Context, id, by string, body api.RolloutBody) (store.Request, error) {
	b.init()
	r, err := b.Store.Get(id)
	if err != nil {
		return store.Request{}, err
	}
	no := func(why string) error { return &store.WrongStateError{State: r.Shown(), Why: why} }
	look := func() error {
		all, err := b.Store.List()
		if err != nil {
			return err
		}
		if why, err := b.mayRollout(ctx, all, r, body.Do); err != nil {
			return err
		} else if why != "" {
			return no(why)
		}
		if body.Seen != rolloutSeen(r.Rollout) {
			return no(whyMoved)
		}
		return nil
	}
	if err := look(); err != nil {
		return store.Request{}, err
	}
	fresh := body.Do == api.RolloutAgain && b.newTry(r)
	push := body.Do == api.RolloutAgain && neverApplied(r)
	head := ""
	var boxes []rollout.Box
	if fresh { // before clickMu, as it waits for landMu
		if head, err = b.WS.Head(ctx); err != nil {
			return store.Request{}, err
		}
		if boxes, err = b.freezeAgain(ctx, r, head); err != nil {
			return store.Request{}, err
		}
		if len(boxes) == 0 {
			return store.Request{}, no("no other instance follows this one any more")
		}
	}

	if push && len(r.Rollout.Try().Boxes) == 0 { // it was given up, and nobody could work them out then
		if boxes, err = b.freezeFor(ctx, r, r.Merge); err != nil {
			return store.Request{}, err
		}
		if len(boxes) == 0 {
			return store.Request{}, no("no other instance follows this one any more")
		}
	}

	b.clickMu.Lock() // a revert is filed under it, so of the two one is first
	defer b.clickMu.Unlock()
	if r, err = b.Store.Get(id); err != nil {
		return store.Request{}, err
	}
	if err := look(); err != nil {
		return store.Request{}, err
	}
	now, commit, known := b.now().UTC(), "", b.knownHolds(body.Holds)
	if fresh {
		trailers := [][2]string{{"Cuttle-Request", r.ID}, {"Cuttle-Tried-Again-By", oneLine(by)}}
		// It is refused if main has moved since head. Nothing goes out by it: a Cuttle that ends right here leaves
		// one more record on main, and the stop as it is.
		commit, err = b.WS.Record(ctx, MergeSpec{ID: r.ID, Onto: head, Record: Record(r),
			Message: fmt.Sprintf("Tried again: %s (request %s)", oneLine(r.Title), r.ID), Trailers: trailers})
		if err != nil {
			return store.Request{}, err
		}
	}
	write := b.Store.Update
	if push {
		write = func(id string, fn func(*store.Request) error) (store.Request, error) {
			return b.Store.Transition(id, store.Applying, fn)
		}
	}
	out, err := write(id, func(x *store.Request) error {
		// The state isn't compared: the units here can be through just now, and that is no reason to let it go on
		// when a person says stop. When they didn't take it, that left a stop, which the card didn't show.
		if !x.Rollout.Open() || rolloutSeen(x.Rollout) != body.Seen {
			return &store.WrongStateError{State: x.Shown(), Why: whyMoved}
		}
		o := x.Rollout
		switch body.Do {
		case api.RolloutStop:
			o.Stop = &store.RolloutStop{Stop: rollout.Stop{Why: rollout.ByHand}, By: by, At: now, Next: whoseTurn(o)}
			return nil
		case api.RolloutWithout:
			t := &o.Tries[len(o.Tries)-1]
			for i := range t.Boxes {
				t.Boxes[i].Without = t.Boxes[i].Without || o.Stop.CanGoOnWithout(t.Boxes[i])
			}
		case api.RolloutAgain:
			if push {
				if t := &o.Tries[len(o.Tries)-1]; len(t.Boxes) == 0 {
					t.Boxes = boxes
				}
				x.PushAgain()
			}
			if fresh {
				o.Tries, o.Has = append(o.Tries, store.RolloutTry{Commit: commit, Boxes: boxes, By: by, At: now}), nil
			}
		}
		if body.Do == api.RolloutAgain {
			withKnown(o.Tries[len(o.Tries)-1].Boxes, known)
		}
		o.Stop = nil
		return nil
	})
	if err != nil {
		return store.Request{}, err
	}
	if push {
		b.clearDue(id)
		b.clearPushTries(id)
	}
	b.say(out, oneLine(by)+" "+map[string]string{
		api.RolloutStop:    "stopped it on its way to the instances",
		api.RolloutWithout: "has it go on without waiting for " + stopBox(r),
		api.RolloutAgain:   "has it tried again",
	}[body.Do])
	b.Wake()
	return out, nil
}

// whoseTurn is the first instance that o's change has something to do for and that isn't known to have it, "" for none.
func whoseTurn(o *store.Rollout) string {
	for _, x := range o.Try().Boxes {
		if len(x.Runs)+len(x.Stops) > 0 && !slices.Contains(o.Has, x.Name) {
			return x.Name
		}
	}
	return ""
}

func stopBox(r store.Request) string {
	if s := r.Rollout.Stop; s != nil {
		return oneLine(s.Box)
	}
	return ""
}

// freezeAgain is freeze for a new try of r. What an instance had to do for the try before it has to do still, though it
// can run those files by now: one that runs them and is ill would be waited for by nobody otherwise. Those that go back
// come first again, also when the change that the revert took out has ended.
func (b *Builder) freezeAgain(ctx context.Context, r store.Request, commit string) ([]rollout.Box, error) {
	boxes, err := b.freeze(ctx, commit, taken{})
	if err != nil {
		return nil, err
	}
	sys, err := b.System(commit)
	if err != nil {
		return nil, err
	}
	for i := range boxes {
		x := &boxes[i]
		j := slices.IndexFunc(r.Rollout.Try().Boxes, func(p rollout.Box) bool { return p.Name == x.Name })
		if j < 0 {
			continue
		}
		p, wanted := r.Rollout.Try().Boxes[j], sys.UnitsOn(x.Name)
		if x.Name != b.Instance { // the units here aren't applied again, so they stay at the version before
			for _, u := range p.Runs {
				if slices.Contains(wanted, u) && !slices.Contains(x.Runs, u) {
					x.Runs = append(x.Runs, u)
				}
			}
			for _, u := range p.Stops {
				if !slices.Contains(wanted, u) && !slices.Contains(x.Stops, u) {
					x.Stops = append(x.Stops, u)
				}
			}
			slices.Sort(x.Runs)
			slices.Sort(x.Stops)
		}
		x.Ran = p.Ran // by now it can run the change itself
		x.Back = p.Back && len(x.Runs)+len(x.Stops) > 0
	}
	rank := func(x rollout.Box) int {
		switch {
		case x.Name == b.Instance:
			return 0
		case x.Back:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(boxes, func(p, q rollout.Box) int { return rank(p) - rank(q) })
	return boxes, nil
}
