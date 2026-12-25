package builder

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// A person can approve a revert although its checks failed (store.Request.Override). That
// rests on the revert being one: Cuttle's own undo of a change that ran, and no more.

// ontoMain is r's change on main as it is now, and what was done, for the card. A revert
// is made again and not rebased, so its content is the undo by construction.
func (b *Builder) ontoMain(ctx context.Context, r store.Request, head string) (Replayed, string, error) {
	if r.RevertOf == "" {
		rp, err := b.WS.Rebase(ctx, r.ID, r.Latest().Commit, head)
		return rp, "Rebased onto main.", err
	}
	target, err := b.Store.Get(r.RevertOf)
	if err != nil {
		return Replayed{}, "", err
	}
	rp, err := b.WS.Revert(ctx, r.ID, target.Merge, head)
	return rp, "Reverted again, on main as it is now.", err
}

// plainUndo says whether r's latest round is what undoing its target on r's base gives,
// and the target is on main. It is made once more to see, and nothing of that is kept.
func (b *Builder) plainUndo(ctx context.Context, r store.Request) (bool, error) {
	l := r.Latest()
	if r.RevertOf == "" || l == nil {
		return false, nil
	}
	target, err := b.Store.Get(r.RevertOf)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	m, on, err := b.WS.Merged(ctx, target.ID)
	if err != nil {
		return false, err
	}
	if !on || m != target.Merge {
		return false, nil
	}
	rp, err := b.WS.RevertTree(ctx, m, r.Base)
	return err == nil && rp.Conflict == "" && rp.Tree == l.Tree, err
}

// notPlain is why failed checks can't be overridden on r then.
func notPlain(r store.Request) string {
	return "this is no longer a plain undo of " + r.RevertOf + ", so it follows the normal rules"
}

// checkedAgain goes on a revert whose failed checks were approved and ran again.
var checkedAgain = store.Flag{Kind: store.FlagRebaseMoved, Severity: store.Red,
	Detail: "it was approved although checks failed, and then main moved, so the checks ran again. Look at what they say now, and decide on this round again."}

// notToMerge is the last look before r is merged, staged or landed: its checks passed, or
// its approval names exactly the result that failed, of a plain undo. Otherwise r goes
// back to review and back is true. A plain undo is also what may go onto the plant before
// its push; one that isn't waits for the remote like any other. The approval looked at the same: this is for a
// result, or rules, that changed since.
func (b *Builder) notToMerge(ctx context.Context, r store.Request) (back bool, err error) {
	why := ""
	if !r.GateHolds() {
		why = "its checks failed, and the approval isn't of that result"
	} else if r.Decision != nil && (r.Decision.Overrode != nil || r.GoesNow()) {
		plain, err := b.plainUndo(ctx, r)
		if err != nil {
			return false, err
		}
		if !plain && r.Decision.Overrode == nil {
			return true, b.dropApplyNow(r, notPlain(r))
		}
		if !plain {
			why = notPlain(r)
		}
	}
	if why == "" {
		return false, nil
	}
	if rg := r.Remote; rg != nil && (rg.Phase == store.RemoteStaged || rg.Phase == store.RemoteWaiting) {
		if r, err = b.dropStaged(ctx, r); err != nil {
			return false, err
		}
	}
	_, err = b.Store.Transition(r.ID, store.Review, store.From(store.Approved, func(x *store.Request) error {
		if err := stillApproved(*x, r); err != nil {
			return err
		}
		x.Decision = nil
		noTrouble(x)
		x.Flags = addFlag(x.Flags, store.Flag{Kind: store.FlagGateFailed, Severity: store.Red, Detail: "not merged: " + why})
		return nil
	}))
	return err == nil, err
}

// overrideView is what the card offers on r: approving it although checks failed, or why
// nobody can. nil when it isn't in review, is no revert, or its checks passed.
func (s *Service) overrideView(ctx context.Context, r store.Request) (*api.Override, error) {
	if r.State != store.Review || flagged(r.Flags, store.FlagNoChange) {
		return nil, nil
	}
	o, why := r.Override()
	if o == nil && why == "" {
		return nil, nil
	}
	if why == "" {
		plain, err := s.Builder.plainUndo(ctx, r)
		if err != nil {
			return nil, err
		}
		if !plain {
			why = notPlain(r)
		} else if s.nautMoved() {
			why = whyNautMoved
		}
	}
	if why != "" {
		return &api.Override{Blocked: why}, nil
	}
	return &api.Override{Hash: o.Hash, Failed: o.Failed}, nil
}

const whyNautMoved = "naut isn't as it was when Cuttle started. Restart cuttle serve, which restarts the units too, with a --naut that can be run"

const whyNautUnseen = "couldn't check whether the naut has moved. See that the disk it is on answers, then try again"

func (s *Service) nautMoved() bool { return s.NautMoved != nil && s.NautMoved() != "" }

// nautNow is nautMoved, looked up again where that can be done. false: it couldn't be.
func (s *Service) nautNow(ctx context.Context) (moved, looked bool) {
	if s.NautNow == nil {
		return s.nautMoved(), true
	}
	kind, ok := s.NautNow(ctx)
	return kind != "", ok
}

// overrodeText names what was overridden, for the log.
func overrodeText(o *store.Overrode) string {
	var parts []string
	for _, f := range o.Failed {
		parts = append(parts, failedText(f))
	}
	return strings.Join(parts, ", ")
}

// failedText is Cuttle's words, a unit's name and a count: it goes into a commit.
func failedText(f store.FailedStep) string {
	if f.Errors == 1 {
		return f.What() + " (1 error)"
	}
	return fmt.Sprintf("%s (%d errors)", f.What(), f.Errors)
}
