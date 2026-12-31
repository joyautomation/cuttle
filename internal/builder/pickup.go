package builder

import (
	"context"
	"fmt"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/store"
)

// Picking up a shared request.
// A person takes on someone else's queued request as their own work, in
// their own words. From then on it is theirs:
//
//   - only their personal runners work it, from those words (mayTake,
//     Brief); a pool runner skips it until they drop it;
//   - its questions go to them: only they answer, and only they comment;
//   - its result is held to their rights, and the gate and approval work
//     as for a request they filed. The requester can't approve it on
//     their behalf, but may always reject it, and may drop the pick
//     before any round.

// maxPickupText caps the picker's text as a request's text is capped.
const maxPickupText = maxRequestText

// Pickup implements api.Service: POST /requests/{id}/pickup.
func (s *Service) Pickup(ctx context.Context, c api.Caller, id string, b api.PickupBody) (api.Detail, error) {
	if err := only(c, authz.Front); err != nil {
		return api.Detail{}, err
	}
	if err := person(c); err != nil {
		return api.Detail{}, err
	}
	text := cleanText(b.Text, maxPickupText, true)
	if text == "" {
		return api.Detail{}, verr("say what you'll do, in your own words: the text is what your runner works from")
	}
	return s.update(ctx, c, id, func(r *store.Request) error {
		if err := mayRead(c, *r); err != nil {
			return err
		}
		if err := mayPickup(c, r); err != nil {
			return err
		}
		now := s.Now().UTC()
		r.PickedBy, r.PickedAt, r.PickupText = c.User, &now, text
		return nil
	})
}

// mayPickup says why c may not pick r up, or nil. It needs no look at the
// lease: a queued request has none (store.Transition clears it on the way
// out of working and gating).
func mayPickup(c api.Caller, r *store.Request) error {
	why := ""
	switch {
	case r.State != store.Queued:
		why = "only a queued request can be picked up"
	case len(r.Rounds) > 0:
		why = "work on it has started"
	case r.Service != "":
		why = fmt.Sprintf("it was filed by service %q, and only a pool runner works it", r.Service)
	case r.OfPlan != nil:
		why = "it is a step of a plan, and its words were approved with the list"
	case r.RevertOf != "":
		why = "a revert runs no agent"
	case r.By == c.User:
		why = "it is your own request"
	case r.Personal:
		why = fmt.Sprintf("%s keeps it for their own runner, and hasn't shared it", r.By)
	case r.PickedBy != "":
		why = fmt.Sprintf("%s picked it up", r.PickedBy)
	}
	if why != "" {
		return &store.WrongStateError{State: r.Shown(), Why: why}
	}
	return nil
}

// Drop implements api.Service: POST /requests/{id}/drop. The picker gives
// the request back to the shared queue before any round has run, or its
// requester takes it back: else a pickup no one works would hold the
// requester's request for good. Once a round has run, the
// tree and the rounds were built from the picker's words, and the
// requester's own runner could take them on: then it is finished or
// rejected (anyone may reject, the requester too).
func (s *Service) Drop(ctx context.Context, c api.Caller, id string) (api.Detail, error) {
	if err := only(c, authz.Front); err != nil {
		return api.Detail{}, err
	}
	if err := person(c); err != nil {
		return api.Detail{}, err
	}
	return s.update(ctx, c, id, func(r *store.Request) error {
		if err := mayDrop(c, r); err != nil {
			return err
		}
		r.PickedBy, r.PickedAt, r.PickupText = "", nil, ""
		return nil
	})
}

// mayDrop says why c may not drop the pick of r, or nil.
func mayDrop(c api.Caller, r *store.Request) error {
	if r.PickedBy == "" {
		return &store.WrongStateError{State: r.Shown(), Why: "no one picked it up"}
	}
	if c.User != r.PickedBy && c.User != r.By {
		return &api.Error{Code: api.CodeForbidden, Message: "only " + r.PickedBy + ", who picked it up, or " + r.By + ", who filed it, can drop it"}
	}
	// A round stays in Rounds even when nothing was built (the
	// picker's runner fetched the context and died):
	// the way out is a reject and a new request.
	if len(r.Rounds) > 0 {
		return &store.WrongStateError{State: r.Shown(), Why: "a round has run: reject it and file it again"}
	}
	// Rejected before any round, it has no round either. A queued request
	// has no lease (see mayPickup).
	if r.State != store.Queued {
		return &store.WrongStateError{State: r.Shown(), Why: "only a request no runner has worked yet can be dropped: finish it, or reject it"}
	}
	return nil
}

// can is Detail.Can: what the card offers c. It asks the checks the calls
// themselves make, so a button can't disagree with them, but for one case:
// a crash between Land and the store write leaves a request approved with
// its commit already on main. Stop asks git for that and answers "moved
// on"; can doesn't, as it runs for every card read, so stop-ci or stop-merge is offered
// until the builder has caught up. The click then changes nothing.
func (s *Service) can(c api.Caller, r store.Request) []string {
	if only(c, authz.Front) != nil || person(c) != nil {
		return nil
	}
	var out []string
	if mayPickup(c, &r) == nil {
		out = append(out, api.CanPickup)
	}
	if mayDrop(c, &r) == nil {
		out = append(out, api.CanDrop)
	}
	switch s.Builder.remoteWait(r) {
	case api.StopCI:
		out = append(out, api.CanStopCI)
	case api.StopPush:
		out = append(out, api.CanStopPush)
	}
	switch withdrawPhase(r) {
	case api.StopChecks:
		out = append(out, api.CanStopChecks)
	case api.StopMerge:
		out = append(out, api.CanStopMerge)
	}
	return out
}

// update runs one person action that changes no state, as act does one
// that does.
func (s *Service) update(ctx context.Context, c api.Caller, id string, fn func(*store.Request) error) (api.Detail, error) {
	if !store.ValidID(id) {
		return api.Detail{}, store.ErrNotFound
	}
	r, err := s.Store.Update(id, fn)
	if err != nil {
		return api.Detail{}, err
	}
	s.Builder.Wake()
	d, err := s.detail(ctx, c, r)
	if err != nil {
		s.Logf("service: %s: updated, its diff unread: %v", id, err)
		return s.bare(c, r), nil
	}
	return d, nil
}

// Share implements api.Service: POST /requests/{id}/share. The requester of
// a personal request opens it to every runner that may take it, and to
// everyone's comments. It is for good: once
// others' words are on it, their own runner may not work it. A round
// their runner holds goes on; the next one may go to a pool runner.
func (s *Service) Share(ctx context.Context, c api.Caller, id string) (api.Detail, error) {
	if err := only(c, authz.Front); err != nil {
		return api.Detail{}, err
	}
	if err := person(c); err != nil {
		return api.Detail{}, err
	}
	return s.update(ctx, c, id, func(r *store.Request) error {
		switch {
		case !r.Personal:
			return &store.WrongStateError{State: r.Shown(), Why: "it is shared already"}
		case c.User != r.By:
			return &api.Error{Code: api.CodeForbidden, Message: "only " + r.By + ", who filed it, can share it"}
		case r.State.Terminal():
			return &store.WrongStateError{State: r.Shown(), Why: "it has ended"}
		}
		r.Personal = false
		return nil
	})
}

// ownerOnly refuses an action on a picked-up request by anyone but its
// picker, and on a personal one by anyone but its requester: its questions
// go to them, and only their runner works it, which carries no one else's
// words. does and do are the action after "only they" and "before
// anyone else can".
func ownerOnly(c api.Caller, r *store.Request, does, do string) error {
	switch {
	case r.PickedBy != "" && c.User != r.PickedBy:
		return &api.Error{Code: api.CodeForbidden, Message: fmt.Sprintf("%s picked this request up: only they %s", r.PickedBy, does)}
	case r.Personal && c.User != r.By:
		return &api.Error{Code: api.CodeForbidden, Message: fmt.Sprintf("%s keeps this request for their own runner: they must share it before anyone else can %s", r.By, do)}
	}
	return nil
}

// notForPicker refuses the requester's approval of a request someone
// else picked up: it is the picker's now.
func notForPicker(c api.Caller, r *store.Request) error {
	if r.PickedBy != "" && c.User == r.By && c.User != r.PickedBy {
		return &api.Error{Code: api.CodeForbidden, Message: fmt.Sprintf("%s picked this request up: it is theirs to decide with a reviewer, not its requester's", r.PickedBy)}
	}
	return nil
}
