package store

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
