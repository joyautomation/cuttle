package builder

import (
	"context"
	"fmt"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// A person can withdraw a request that is in its checks, or that is approved and not
// merged yet. It ends as rejected. The gate's watcher sees that and stops a run.

// withdrawPhase is how a stop names the withdrawal of r, "" when r can't be withdrawn.
// One whose staged commit is out for CI can't: "Stop waiting for CI" comes first.
func withdrawPhase(r store.Request) string {
	switch {
	case r.State == store.Gating:
		return api.StopChecks
	case r.State == store.Approved && r.Decision != nil && !holdsMain(r):
		return api.StopMerge
	}
	return ""
}

// withdrawRound is the round that a withdrawal of r must name: the one in its checks,
// or the one that a person approved.
func withdrawRound(r store.Request) int {
	if r.State == store.Approved && r.Decision != nil {
		return r.Decision.Round
	}
	return latestN(r)
}

// withdraw ends r as rejected, if it is still in the phase and at the round that the
// person saw. It takes the lock of the merge, so a request is merged or withdrawn,
// never both. The loop writes the record, as for any rejection.
func (b *Builder) withdraw(ctx context.Context, id, by string, s api.StopBody) (store.Request, error) {
	b.init()
	r, err := b.withdrawNow(ctx, id, by, s)
	if err != nil {
		return store.Request{}, err
	}
	b.Logf("builder: %s: %s withdrew it %s", id, oneLine(by), r.Decision.Withdrawn)
	b.mu.Lock()
	// What failed before says nothing of the record, which is all that is left to do.
	delete(b.errs, id)
	delete(b.skip, id)
	b.mu.Unlock()
	b.Wake()
	return r, nil
}

func (b *Builder) withdrawNow(ctx context.Context, id, by string, s api.StopBody) (store.Request, error) {
	b.landMu.Lock()
	defer b.landMu.Unlock()
	cur, err := b.Store.Get(id)
	if err != nil {
		return store.Request{}, err
	}
	// A crash between the merge and the store write leaves a request approved with its
	// commit on main: that one goes on to the plant.
	if _, merged, err := b.WS.Merged(ctx, id); err != nil {
		return store.Request{}, err
	} else if merged {
		return store.Request{}, &store.WrongStateError{State: cur.Shown(), Why: "it is merged already"}
	}
	return b.Store.Transition(id, store.Rejected, func(x *store.Request) error {
		if withdrawPhase(*x) != s.Phase || withdrawRound(*x) != s.Round {
			return &store.WrongStateError{State: x.Shown(), Why: "the request has moved on from what the card showed"}
		}
		d := &store.Decision{Kind: store.Reject, By: by, At: b.now().UTC(), Round: latestN(*x), Reason: s.Reason}
		if s.Phase == api.StopChecks {
			d.Withdrawn = fmt.Sprintf("while round %d was being checked", s.Round)
		} else {
			d.Withdrawn = fmt.Sprintf("before it was merged; approved by %s (round %d)", oneLine(x.Decision.By), s.Round)
		}
		x.Decision = d
		return nil
	})
}

// stillApproved refuses a write for the approval was when cur isn't that any more: a
// person withdrew it or sent it back meanwhile, or it was approved anew.
func stillApproved(cur, was store.Request) error {
	c, w := cur.Decision, was.Decision
	if cur.State == store.Approved && sameWork(cur, was) && c != nil && w != nil &&
		c.Kind == store.Approve && c.By == w.By && c.Round == w.Round && c.At.Equal(w.At) {
		return nil
	}
	return &store.WrongStateError{State: cur.Shown(), Why: "it isn't the approval that this step began with"}
}
