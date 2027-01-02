package builder

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/system"
)

// A person can approve a revert although its checks failed (store.Request.Override). That
// rests on the revert being one: Reef's own undo of a change that ran, and no more.

// cantUndo is why what a revert is to take out can't be told, in words for its card. Trying
// again doesn't help.
type cantUndo struct{ why string }

func (e *cantUndo) Error() string { return e.why }

// undoes are the merged requests that r, a revert, takes out, newest first, and their commits. It is
// all that r names or an error, a cantUndo when it is about r: never a part of them.
func (b *Builder) undoes(ctx context.Context, r store.Request) (targets []store.Request, commits []string, err error) {
	ids, err := r.RevertOf.IDs()
	if err != nil {
		return nil, nil, &cantUndo{"which changes it is to take out can't be read, so nothing is taken out"}
	}
	for _, id := range ids {
		x, err := b.Store.Get(id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, nil, err
		}
		if err != nil || x.Merge == "" {
			if len(ids) == 1 {
				return nil, nil, &cantUndo{"the request to revert was never merged"}
			}
			return nil, nil, &cantUndo{"request " + id + ", one of those to revert, was never merged"}
		}
		targets, commits = append(targets, x), append(commits, x.Merge)
	}
	if len(ids) == 1 {
		return targets, commits, nil
	}
	ms, err := b.WS.Merges(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	for _, x := range targets {
		at := slices.Index(ms, Merge{ID: x.ID, Commit: x.Merge})
		if at < 0 {
			return nil, nil, &cantUndo{"main doesn't have the changes to revert in the order that the request names them in, so nothing is taken out"}
		}
		ms = ms[at+1:]
	}
	return targets, commits, nil
}

// ontoMain is r's change on main as it is now, and what was done, for the card. A revert
// is made again and not rebased, so its content is the undo by construction.
func (b *Builder) ontoMain(ctx context.Context, r store.Request, head string) (Replayed, string, error) {
	if r.RevertOf == "" {
		rp, err := b.WS.Rebase(ctx, r.ID, r.Latest().Commit, head)
		return rp, "Rebased onto main.", err
	}
	_, commits, err := b.undoes(ctx, r)
	if err != nil {
		return Replayed{}, "", err
	}
	rp, err := b.WS.Revert(ctx, r.ID, commits, head)
	return rp, "Reverted again, on main as it is now.", err
}

// plainUndo says whether r's latest round is what undoing all that it names on r's base gives,
// and all of that is on main. It is made once more to see, and nothing of that is kept.
func (b *Builder) plainUndo(ctx context.Context, r store.Request) (bool, error) {
	l := r.Latest()
	if r.RevertOf == "" || l == nil {
		return false, nil
	}
	targets, commits, err := b.undoes(ctx, r)
	var no *cantUndo
	if errors.As(err, &no) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, x := range targets {
		if m, on, err := b.WS.Merged(ctx, x.ID); err != nil {
			return false, err
		} else if !on || m != x.Merge {
			return false, nil
		}
	}
	rp, err := b.WS.RevertTree(ctx, commits, r.Base)
	return err == nil && rp.Conflict == "" && rp.Tree == l.Tree, err
}

// notPlain is why failed checks can't be overridden on r then.
func notPlain(r store.Request) string {
	return "this is no longer a plain undo of " + strings.Join(r.RevertOf.Words(), ", ") + ", so it follows the normal rules. Reject it and file the revert again, or file a change that mends what it breaks"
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
		// Override or not: a system.yaml that serve couldn't start on again never merges.
		if why, err = b.wouldStrand(ctx, r.Base, r.Latest().Commit); err != nil {
			return false, err
		}
		if why == "" {
			if why, err = b.cantMerge(ctx, r, r.Base, r.Latest().Commit); err != nil {
				return false, err
			}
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
		x.Decision, x.Stays = nil, nil
		noTrouble(x)
		x.Flags = addFlag(x.Flags, store.Flag{Kind: store.FlagGateFailed, Severity: store.Red, Detail: "not merged: " + why})
		return nil
	}))
	return err == nil, err
}

// keepsRole is why this instance couldn't build any more after the change from base whose system.yaml is sys, "" when
// it can. Without a go-ahead the role in the file says who builds. With one the signature does: then a change may leave
// the role as it is, which can be another's after a promote, or put it on the one that builds.
func (b *Builder) keepsRole(ctx context.Context, base string, sys *system.System) (string, error) {
	leader := ""
	if b.Leader != nil {
		var err error
		if leader, err = b.Leader(ctx); err != nil {
			return "", err
		}
	}
	can := sys.CanServe(b.Instance)
	if leader == "" {
		if can != nil {
			return cantMove(can), nil
		}
		return "", nil
	}
	if leader != b.Instance {
		return leader + " is the builder now, by its signed go-ahead, so nothing is approved here", nil
	}
	if err := sys.Names(b.Instance); err != nil {
		return cantMove(err), nil
	}
	if can == nil {
		return "", nil
	}
	old, err := b.System(base)
	if err != nil {
		return "", fmt.Errorf("reading system.yaml of %s: %w", base, err)
	}
	if old.Builder() != sys.Builder() {
		return fmt.Sprintf("it gives the builder's role in system.yaml to %s, and %s builds. Nothing was changed: a person does that with promote, on %s itself (reef builder promote)", sys.Builder(), leader, sys.Builder()), nil
	}
	return "", nil
}

// wouldStrand is why commit, a change from base, must not reach main: its system.yaml can't be read, or is one
// that this instance couldn't start on again. "" for no reason.
func (b *Builder) wouldStrand(ctx context.Context, base, commit string) (string, error) {
	if b.System == nil {
		return "", nil
	}
	// A commit that passed stays one that passes, and with a git server this is asked at
	// every poll of its CI: an export each time, and one that failed would drop the approval.
	b.mu.Lock()
	passed := b.canStart == commit
	b.mu.Unlock()
	if passed {
		return "", nil
	}
	sys, err := b.System(commit)
	if err == nil {
		why, err := b.keepsRole(ctx, base, sys)
		if err == nil && why == "" {
			b.mu.Lock()
			b.canStart = commit
			b.mu.Unlock()
		}
		return why, err
	}
	if Ending(ctx) {
		return "", contract.ErrCutOff // the approval stays for the next start
	}
	b.Logf("builder: reading system.yaml of %s: %v", commit, err)
	var refused system.Refused
	if errors.As(err, &refused) {
		return "Reef could not start again after it: " + shortText(refused.Error()), nil
	}
	return "Reef couldn't read its system.yaml, so it can't say that it could start again after it. Approve it once more", nil
}

// cantMove is the refusal of a change that moves the builder or renames its instance.
func cantMove(err error) string {
	return "Reef can't move the builder or rename its instance yet, and nothing was changed. After this change it could not start again: " + err.Error()
}

// overrideView is what the card offers on r: approving it although checks failed, or why
// nobody can. nil when it isn't in review, is no revert, or its checks passed.
func (s *Service) overrideView(ctx context.Context, r store.Request) (*api.Override, error) {
	if r.State != store.Review || flagged(r.Flags, store.FlagNoChange) {
		return nil, nil
	}
	o, why := r.Override()
	cut := r.CutLinks()
	if o == nil && why == "" && len(cut) == 0 {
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
	out := &api.Override{Hash: r.Latest().GateHash(), CutLinks: cut}
	if o != nil {
		out.Failed = o.Failed
	}
	return out, nil
}

const whyNautMoved = "naut isn't as it was when Reef started. Restart reef serve, which restarts the units too, with a --naut that can be run. Then it can be approved here"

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

// failedText is Reef's words, a unit's name and a count: it goes into a commit.
func failedText(f store.FailedStep) string {
	if f.Errors == 1 {
		return f.What() + " (1 error)"
	}
	return fmt.Sprintf("%s (%d errors)", f.What(), f.Errors)
}
