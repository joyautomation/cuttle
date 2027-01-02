package builder

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/store"
)

// The line of the requests whose twin has no place, or no memory. It is looked at from its front when a place is free,
// when somebody joins it behind others, and for memory once in lookForMemory. They are entries of Builder.twinDue
// with a since.

// lookForMemory is the least time from a look that found too little memory to the next one.
const lookForMemory = time.Minute

// waitTurn is the Wait of a twin that joins the line behind others: contract's are for one that was refused.
const waitTurn = "turn"

const (
	whyTurn = "others wait for one too, and who waited longest goes first."
	whyKept = "the place of a request whose values go into its change is kept until its checks are over."
)

// TwinFreed is for the twins' runner: a place is free.
func (b *Builder) TwinFreed() {
	b.mu.Lock()
	b.twinLook = true
	b.mu.Unlock()
	b.Wake()
}

// line are the requests in the line, the longest wait first. b.mu is held.
func (b *Builder) line() (ids []string) {
	for id, d := range b.twinDue {
		if !d.since.IsZero() {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(x, y string) int {
		return cmp.Or(b.twinDue[x].since.Compare(b.twinDue[y].since), cmp.Compare(x, y))
	})
	return ids
}

// toldToWait puts due in the line when it can't start now, and says so. One that isn't in the line yet goes behind
// those that are, unless it takes the place of a twin of its own.
func (b *Builder) toldToWait(due dueTwin) bool {
	if due.since.IsZero() && !due.again {
		b.mu.Lock()
		others := len(b.line()) > 0
		b.mu.Unlock()
		if why := whyTurn; others || b.placeIsKept() {
			if !others {
				why = whyKept
			}
			b.mu.Lock()
			b.twinLook = true
			b.mu.Unlock()
			b.waitTwin(due, &contract.TwinRefused{Wait: waitTurn, Why: why})
			return true
		}
	}
	no := waitsFor(b.Twins.Place(due.spec))
	if no != nil {
		b.waitTwin(due, no)
	}
	return no != nil
}

// waitsFor is the refusal in err that time can end, nil for none.
func waitsFor(err error) *contract.TwinRefused {
	var no *contract.TwinRefused
	if errors.As(err, &no) && no.Wait != "" {
		return no
	}
	return nil
}

// waitTwin keeps due in the line for no, in the place that it has there. The log has one line for each reason.
func (b *Builder) waitTwin(due dueTwin, no *contract.TwinRefused) {
	id, now := due.spec.RequestID, time.Now()
	if due.waits != no.Wait {
		b.Logf("builder: %s: its twin waits: %s", id, no.Why)
	}
	if due.since.IsZero() {
		due.since = now
	}
	due.waits, due.again = no.Wait, false
	text := "No twin yet for this request: " + no.Why + " It starts by itself when there is a place for it."
	if no.Wait == contract.WaitMemory {
		text = "No twin yet for this request: " + no.Why + " It starts by itself when there is enough: Reef looks again once a minute."
	}
	b.mu.Lock()
	was, end := b.twinOf[id], b.twinEnd[id]
	b.twinDue[id] = due
	b.twinOf[id] = []contract.TwinLink{{Unit: unitNames(due.spec.Units), Notes: []contract.TwinNote{{Text: text}}}}
	delete(b.twinEnd, id)
	delete(b.twinNow, id)
	if no.Wait == contract.WaitMemory && !b.twinsAt.After(now) {
		b.twinsAt = now.Add(lookForMemory)
	}
	b.mu.Unlock()
	if end != nil {
		end(nil) // of one that had ended
	}
	if len(was) != 1 || len(was[0].Notes) != 1 || was[0].Notes[0].Text != text {
		b.tellCard(id)
	}
}

// keptPlace is what a request had before its checks: a place in the line since then, and for what, or a twin.
type keptPlace struct {
	since time.Time // zero: it had a twin
	waits string
}

// keepPlace is for a request whose checks begin, which ends what it had of a twin. One that only waited goes on waiting
// from when it did. One that had a twin gives its place up, but for twin: the checks of a round for values are a
// person's own short step.
func (b *Builder) keepPlace(id string, twin bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	due := b.twinDue[id]
	kept, was := b.twinKept[id]
	switch {
	case !due.since.IsZero():
		b.twinKept[id] = keptPlace{due.since, due.waits}
	case twin && b.twinNow[id] != nil:
		b.twinKept[id] = keptPlace{}
	case was && !twin && kept.since.IsZero():
		delete(b.twinKept, id)
	}
}

// placeIsKept: a request whose checks were cut comes back for the place of its twin.
func (b *Builder) placeIsKept() bool {
	b.mu.Lock()
	var ids []string
	for id, k := range b.twinKept {
		if k.since.IsZero() {
			ids = append(ids, id)
		}
	}
	b.mu.Unlock()
	kept := false
	for _, id := range ids {
		if r, err := b.Store.Get(id); err == nil && r.State == store.Gating {
			kept = true
			continue
		}
		b.mu.Lock()
		delete(b.twinKept, id)
		b.mu.Unlock()
	}
	return kept
}

// startWaiting starts the twin of the request that has waited longest and has a place now, and says whether it tried
// one. Only for a request in review at the commit that it waits for. One that needs more memory than there is
// doesn't hold up those behind it, which may need less.
func (b *Builder) startWaiting(ctx context.Context, live []store.Request) bool {
	if b.firstRevert(live, b.waitsForRemote) != nil || b.placeIsKept() {
		return false
	}
	b.mu.Lock()
	line, now := b.line(), time.Now()
	look := len(line) > 0 && !now.Before(b.twinsAt) && (b.twinLook || !b.twinsAt.IsZero())
	if look {
		b.twinLook, b.twinsAt = false, time.Time{}
	}
	b.mu.Unlock()
	if !look {
		return false
	}
	again := func() {
		b.mu.Lock()
		b.twinLook = true
		b.mu.Unlock()
	}
	var full *contract.TwinRefused // for one, for all: a place that gets free during the look is the first one's
	for _, id := range line {
		r, err := b.Store.Get(id)
		if err != nil {
			b.Logf("builder: %s: twin: %v", id, err)
			again()
			continue
		}
		b.mu.Lock()
		due, ok := b.twinDue[id]
		b.mu.Unlock()
		if !ok {
			continue
		}
		if r.State != store.Review || lastCommit(r) != due.spec.Commit {
			again() // it can come back to its review with the same commit
			continue
		}
		no := full
		if no == nil {
			no = waitsFor(b.Twins.Place(due.spec))
		}
		if no != nil {
			b.waitTwin(due, no)
			if no.Wait == contract.WaitPlace {
				full = no
			}
			continue
		}
		again() // there may be a place for the next one too
		b.mu.Lock()
		delete(b.twinDue, id)
		b.mu.Unlock()
		b.startTwinOf(ctx, r, due)
		return true
	}
	return false
}
