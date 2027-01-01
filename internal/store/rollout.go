package store

import (
	"slices"
	"time"

	"github.com/joyautomation/cuttle/internal/rollout"
)

// Rollout is how a merged change goes from one instance to the next. A request without one is in a system
// of one instance, or from before there were any: nothing here is about it.
//
// It is a part of its own beside State, which ends with the builder's own apply: from then on State says
// what the builder's units did, and Shown what may be said of the whole.
type Rollout struct {
	// Tries has the oldest first and is never empty. Only the last one counts.
	Tries []RolloutTry `json:"tries"`
	// Stop is why it stands still, nil: it doesn't. Only a person takes it away
	// (a new try, or that it goes on), or the end.
	Stop *RolloutStop `json:"stop,omitempty"`
	End  RolloutEnd   `json:"end,omitempty"`
	// Has are the instances that had the current try's commit when that was last looked up. It is for
	// showing only. Who may have the change next is decided by the go-ahead that landed.
	Has []string `json:"has,omitempty"`
	// Unheard are, at the end "done", the instances that have the change and that nobody heard then.
	Unheard []RolloutUnheard `json:"unheard,omitempty"`
	// Unwell are, at that end, those that a person had left out, and that were heard again and didn't run the change
	// or weren't well with it.
	Unwell []rollout.Ill `json:"unwell,omitempty"`
	// Held are, at that end, those that a person holds on what they ran before, so they don't run the change.
	Held []RolloutHeld `json:"held,omitempty"`
}

// RolloutHeld is who holds an instance, and since when by its clock. By "": it can't read whether anybody does.
type RolloutHeld struct {
	Name string    `json:"name"`
	By   string    `json:"by,omitempty"`
	At   time.Time `json:"at,omitzero"`
}

// RolloutUnheard is one instance that nobody heard, and since when, nil: that isn't known.
type RolloutUnheard struct {
	Name  string     `json:"name"`
	Since *time.Time `json:"since,omitempty"`
}

// RolloutTry is one time that the change is sent round.
type RolloutTry struct {
	// Commit is the request's Merge in the first try, and in a later one a commit after it with the same files.
	Commit string `json:"commit"`
	// Boxes are worked out as the try begins and stay as they are, but for Without.
	Boxes []rollout.Box `json:"boxes"`
	By    string        `json:"by,omitempty"` // who asked for it, "" for the first
	At    time.Time     `json:"at"`
}

// RolloutStop is a stop, with who made it when that was a person.
type RolloutStop struct {
	rollout.Stop
	By string    `json:"by,omitempty"`
	At time.Time `json:"at"`
	// Next is the instance whose turn it was when a person stopped it: its go-ahead can have been on its way.
	Next string `json:"next,omitempty"`
	// Revert is the request that takes the change out and that By approved with this stop.
	Revert string `json:"revert,omitempty"`
	// Said is what the git server or this Cuttle said, with rollout.NotSigned.
	Said string `json:"said,omitempty"`
	// Hold is what stopped it, with rollout.HeldThere.
	Hold *rollout.Hold `json:"hold,omitempty"`
}

// RolloutEnd is how a rollout ended, "" while it hasn't.
type RolloutEnd string

const (
	RolloutDone     RolloutEnd = "done"     // each instance has the change, and those that were waited for were well
	RolloutReverted RolloutEnd = "reverted" // a revert took the change out
	RolloutNever    RolloutEnd = "never"    // it is known that no instance was told of it
)

// Open reports whether the rollout is on its way or stopped. Main is held that long.
func (o *Rollout) Open() bool { return o != nil && o.End == "" }

// Stopped reports whether it stands still until a person does something.
func (o *Rollout) Stopped() bool { return o.Open() && o.Stop != nil }

// Try is the current one, the zero value for a damaged record that has none.
func (o *Rollout) Try() RolloutTry {
	if len(o.Tries) == 0 {
		return RolloutTry{}
	}
	return o.Tries[len(o.Tries)-1]
}

// Count is on how many of the instances the change was, for showing.
func (o *Rollout) Count() (has, of int) {
	for _, b := range o.Try().Boxes {
		of++
		if slices.Contains(o.Has, b.Name) {
			has++
		}
	}
	return has, of
}

// PushAgain has a request that ended before its push got through owe that push once more, as after its merge. It
// is a person's click, on a request whose rollout holds main: no later push takes it along.
func (r *Request) PushAgain() {
	r.Apply, r.Rollout.Stop = nil, nil
	r.Remote.Trouble, r.Remote.Detail = "", ""
}

func (r *Request) pushedAgain() bool {
	return r.Apply == nil && r.Rollout.Open() && !r.Rollout.Stopped() && r.Remote != nil && !r.Remote.MainPushed
}

// failed stops an open rollout whose request is saved as apply-failed. Every such save goes through it
// (Transition), so none can leave a
// change that the builder's own units didn't take on its way to the others. A stop that is there stays.
//
// A revert that was pushed goes on to those that have what it takes out, whatever the units here do. The
// builder stops it after them.
func (o *Rollout) failed(now time.Time, pushed bool) {
	if !o.Open() || o.Stop != nil {
		return
	}
	if b := o.Try().Boxes; pushed && len(b) > 1 && slices.ContainsFunc(b[1:], func(x rollout.Box) bool { return x.Back }) {
		return
	}
	o.Stop = &RolloutStop{Stop: rollout.Stop{Why: rollout.OwnFailed}, At: now}
	if b := o.Try().Boxes; len(b) > 0 {
		o.Stop.Box = b[0].Name // the builder's own is the first
	}
}
