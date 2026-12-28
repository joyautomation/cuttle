package builder

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

// An approved revert doesn't wait for the remote's CI on another request: that one is
// put back. It keeps its approval and its turn among the approvals, and starts again
// after the revert, when main has moved: rebased, checked, and with a CI run of its own.

// goesPast is the approved revert that is next and the request whose commit is out for
// CI in front of it, nil when there is no such pair. A merged request whose push of main
// is pending isn't one (its commit is on main), nor is another revert: revertFirst gives no
// approved one that is behind it.
func (b *Builder) goesPast(all []store.Request) (revert, front *store.Request) {
	first := b.revertFirst(all)
	if b.Remote == nil || first == nil || first.State != store.Approved || holdsMain(*first) {
		return nil, nil
	}
	for i, r := range all {
		if r.State == store.Approved && holdsMain(r) {
			return first, &all[i]
		}
	}
	return nil, nil
}

// putBackNote begins what the card of a request that was put back says of it: what
// happened. What it waits for now is the turn line's (waitingTurn).
const putBackNote = "its wait for CI was ended for the revert "

// putBackNoCI is putBackNote where the git server has no CI.
const putBackNoCI = "its wait for the git server was ended for the revert "

// dropTime is how long the revert waits for the remote to delete the other's branch.
const dropTime = 10 * time.Second

// makeWay puts back the request that an approved revert goes past, and says whether it
// did. The loop calls it before it picks a job, so no step of that request is under way,
// and its commit can't land meanwhile. A person can still end either request: the write
// is refused when it isn't the approval and the commit that were read here.
//
// The write comes first. From then on nothing takes the staged commit for one that may
// land, whatever is left of it at the remote or here: a next stage replaces both.
func (b *Builder) makeWay(ctx context.Context, all []store.Request) bool {
	rv, r := b.goesPast(all)
	if rv == nil {
		return false
	}
	// A crash between Land and the store write left its commit on main: it goes on.
	if _, merged, err := b.WS.Merged(ctx, r.ID); err != nil {
		b.Logf("builder: %s: not put back for the revert %s: %v", r.ID, rv.ID, err)
		return false
	} else if merged {
		b.clearDue(r.ID)
		return false
	}
	// What its check had said would go with the record that is replaced below.
	said, err := b.goesOnWithoutCI(*r)
	var moved *store.WrongStateError
	if errors.As(err, &moved) {
		return true // a person was first: the loop reads both again
	} else if err != nil {
		b.Logf("builder: %s: not put back for the revert %s: %v", r.ID, rv.ID, err)
		return false
	}
	r = &said
	note := putBackNote
	if !b.Remote.HasCI() {
		note = putBackNoCI
	}
	_, err = b.Store.Update(r.ID, func(x *store.Request) error {
		if err := stillApproved(*x, *r); err != nil {
			return err
		}
		if x.Remote == nil || x.Remote.Staged != r.Remote.Staged {
			return &store.WrongStateError{State: x.Shown(), Why: "its staged commit was dropped"}
		}
		x.Remote = &store.RemoteGate{Phase: store.RemoteFailed, Branch: remoteBranch(x.ID),
			Detail: note + rv.ID + ", which " + whoSent(*rv), WithoutCI: !b.Remote.HasCI()}
		return nil
	})
	var wrong *store.WrongStateError
	if errors.As(err, &wrong) {
		return true // a person was first: the loop reads both again
	}
	if err != nil {
		b.Logf("builder: %s: not put back for the revert %s: %v", r.ID, rv.ID, err)
		return false
	}
	b.clearDue(r.ID)
	waited, again := "CI", " CI starts again after it."
	if !b.Remote.HasCI() {
		waited, again = "the git server", ""
	}
	b.Logf("builder: %s: its wait for %s was ended: the revert %s, which %s, goes first", r.ID, waited, rv.ID, whoSent(*rv))
	if b.Sink != nil {
		b.Sink.Event(r.ID, latestN(*r), Event{At: b.now(), Kind: runnerapi.EventNote,
			Text: "The wait for " + waited + " was ended: the revert " + rv.ID + ", which " + whoSent(*rv) + ", goes first." + again})
	}
	dctx, cancel := context.WithTimeout(ctx, dropTime)
	defer cancel()
	if err := b.Remote.DeleteBranch(dctx, r.ID); err != nil {
		b.Logf("builder: %s: deleting the remote branch: %v", r.ID, err)
	}
	if err := b.WS.DropStage(ctx, r.ID); err != nil {
		b.Logf("builder: %s: dropping the staged ref: %v", r.ID, err)
	}
	return true
}

// wasPutBack says that r's card tells that it was put back for a revert.
func wasPutBack(r store.Request) bool {
	return r.Remote != nil && r.Remote.Phase == store.RemoteFailed && (strings.HasPrefix(r.Remote.Detail, putBackNote) || strings.HasPrefix(r.Remote.Detail, putBackNoCI))
}
