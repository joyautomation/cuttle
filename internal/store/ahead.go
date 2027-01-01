package store

import "github.com/joyautomation/cuttle/internal/contract"

// A revert can go onto the plant before the remote has it (Decision.ApplyNow). It stays
// applying until its push is through, and holds main that long. These say how far it is.

func (r Request) applyNow() bool {
	return r.Decision != nil && r.Decision.Kind == Approve && r.Decision.ApplyNow != nil && (r.Remote == nil || !r.Remote.MainPushed)
}

// GoesNow: a person sent it onto the plant before the remote has it, and it isn't there yet.
func (r Request) GoesNow() bool {
	return r.applyNow() && r.Decision.ApplyNow.AppliedAt == nil && (r.State == Approved || r.State == Applying)
}

// PushOwed: it is on main by such a click, and the remote doesn't have it. Whether the
// plant has it yet is Ahead's.
func (r Request) PushOwed() bool { return r.applyNow() && r.State == Applying }

// Ahead: the plant had it before the remote, which still lacks it.
func (r Request) Ahead() bool { return r.PushOwed() && r.Decision.ApplyNow.AppliedAt != nil }

// AgainBy is the word that sends it onto the plant once more, nil for none.
func (r Request) AgainBy() *Again {
	switch d := r.Decision; {
	case r.Again != nil:
		return r.Again
	case d != nil && d.ApplyNow != nil && d.ApplyNow.AppliedAt != nil:
		return d.ApplyNow.Again
	}
	return nil
}

// AppliesAgain: a person sent it onto the plant once more, and the new result isn't there
// yet. A push that gets through meanwhile changes nothing of that.
func (r Request) AppliesAgain() bool {
	return r.State == Applying && r.approved() && !r.GoesNow() && r.AgainBy() != nil
}

func (r Request) approved() bool { return r.Decision != nil && r.Decision.Kind == Approve }

// PlantNext: a person's word sends it onto the plant, for the first time or once more,
// whatever the remote does.
func (r Request) PlantNext() bool { return r.GoesNow() || r.AppliesAgain() }

// CanApplyAgain: some unit didn't take it, it has ended or is ahead, and nobody sent it there
// again. Whether main and the plant let it is the builder's to say.
func (r Request) CanApplyAgain() bool {
	return (r.State == ApplyFailed || r.Ahead()) && r.approved() && r.AgainBy() == nil && r.Apply != nil && !r.Apply.OK
}

// SetResult saves the end of an apply.
func (r *Request) SetResult(res contract.ApplyResult) {
	r.Apply = &res
	r.EndAgain()
}

// Shown is the state as a person or a program is told it: a request is "applied" only
// if nothing that it changes runs on another instance and some instance runs a unit of it, and never
// while it is on its way from one instance to the next,
// and "apply-failed" only if no other instance was told to run it, as far as that is known.
func (r Request) Shown() State {
	switch {
	case r.State == Applied && r.Rollout.Stopped():
		return Stopped
	case r.State == Applied && r.Rollout.Open():
		return RollingOut
	case r.State == ApplyFailed && r.Remote != nil && (r.Remote.Announced || r.Remote.NotKnown) && r.Apply != nil && r.Apply.Error == "" &&
		len(r.Apply.Units) == 0 && len(r.Apply.Elsewhere) > 0:
		return Unconfirmed
	case r.State == Applied && r.Apply != nil && len(r.Apply.Elsewhere) == 0 && r.Apply.NoneHere:
		return Merged
	case r.State != Applied || r.Apply == nil || len(r.Apply.Elsewhere) == 0:
		return r.State
	case r.Apply.NoneHere:
		return Unconfirmed
	}
	return AppliedHere
}

// ShownV1 is Shown for a service: cuttle.instance/v1 and the service API have no "merged",
// and a reader that waits for "applied" must not wait for ever. The result names the units.
// They have no word for a rollout either: one on its way is "applying", and one that stopped is
// "apply-failed", which can become "applying" again.
func (r Request) ShownV1() State {
	switch s := r.Shown(); s {
	case Merged:
		return Applied
	case RollingOut:
		return Applying
	case Stopped:
		return ApplyFailed
	default:
		return s
	}
}

// EndAgain ends a try that a person asked for: without SetResult, the last result stays.
func (r *Request) EndAgain() {
	r.Again = nil
	r.Results++
	if d := r.Decision; d != nil && d.ApplyNow != nil && d.ApplyNow.Again != nil {
		x, a := *d, *d.ApplyNow
		a.Again, x.ApplyNow = nil, &a
		r.Decision = &x
	}
}
