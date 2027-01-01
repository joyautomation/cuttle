// Package store holds a request's working state and its lifecycle.
//
// This package imports nothing else from cuttle, so every track can use its
// types. The State strings are wire format: the API, the SSE stream and the
// committed .cuttle/requests/<id>.md all carry them verbatim.
package store

import "fmt"

// State is where a request is in its lifecycle.
type State string

const (
	Queued      State = "queued"       // waiting for the builder; one request runs at a time. A re-entry (it has rounds) goes ahead of new ones
	Working     State = "working"      // the agent is running, or its tree is being ingested
	Questions   State = "questions"    // the agent left QUESTIONS.md; waiting for the person
	Gating      State = "gating"       // the gate is running on the ingested commit
	Review      State = "review"       // waiting for approve, comment or reject
	Approved    State = "approved"     // rebasing onto main and re-gating if main moved
	Applying    State = "applying"     // merged; the reconciler is applying it
	Applied     State = "applied"      // terminal: applied and healthy
	Rejected    State = "rejected"     // terminal
	ApplyFailed State = "apply-failed" // terminal: main keeps the commit; the unit was rolled back. Only a person's Try again leaves it
	Failed      State = "failed"       // terminal: a builder error left nothing to review
	Planned     State = "planned"      // terminal: it became a list of steps that a person approved (Request.Plan). It changes nothing itself
)

// States lists every state, in lifecycle order.
// Values that Shown gives for a request that is stored as Applied, or as ApplyFailed. No
// request is stored with them.
const (
	AppliedHere State = "applied-here" // applied here; some unit elsewhere isn't confirmed
	Unconfirmed State = "unconfirmed"  // merged; no unit here has it, and units elsewhere can run it
	Merged      State = "merged"       // merged, and Cuttle has finished with it; no instance runs a unit that it changes
	// Of a request whose rollout (Request.Rollout) hasn't ended.
	RollingOut State = "rolling-out" // on some instances, and on its way to the next
	Stopped    State = "stopped"     // on some instances, and it goes no further until a person does something
)

var States = []State{Queued, Working, Questions, Gating, Review, Approved, Applying, Applied, Rejected, ApplyFailed, Failed, Planned}

// transitions is the whole state machine. Anything not listed is refused.
var transitions = map[State][]State{
	Queued: {
		Working,  // the builder picks it up
		Rejected, // withdrawn before it ran
		Failed,   // export failed
	},
	// A round that timed out or hit its budget still goes through ingest
	// and the gate, flagged, so review always has a commit, a tree and a
	// gate result.
	Working: {
		Queued,    // the round was cut off (its lease lost, or a restart): it runs again (failed after 3 counted cuts)
		Questions, // QUESTIONS.md and no change that matters
		Gating,    // ingested and committed on req/<id>
		Failed,    // the adapter or ingest failed with nothing to review
	},
	// Questions and review don't hold the builder: an answer or a comment
	// queues the request again.
	Questions: {
		Queued,   // the person answered
		Rejected, // the person gave up instead
		Planned,  // the round brought a list of steps, and the person approved it
	},
	Gating: {
		Working,  // the gate failed and round < 3, and the round's lease is live: the same runner goes on
		Queued,   // the gate failed and round < 3, and the lease is gone: the gate-fix round waits for any runner
		Review,   // the gate passed, or failed on the last round
		Failed,   // the gate itself could not run
		Rejected, // withdrawn while it was checked
	},
	Review: {
		Queued,   // a comment: the next round on the same branch
		Approved, // with the round, commit and tree the reviewer saw
		Rejected,
	},
	Approved: {
		Applying, // rebased if needed, re-gated, merged
		Queued,   // the rebase conflicted: the conflict is the next brief (review held no slot)
		Review,   // the re-gate after the rebase failed
		Rejected, // withdrawn before it was merged
		Failed,
	},
	Applying: {
		Applied,
		ApplyFailed,
	},
	ApplyFailed: {
		Applying, // a person has it put on the plant once more (Request.Again)
	},
}

// Valid reports whether s is a known state.
func (s State) Valid() bool {
	for _, k := range States {
		if s == k {
			return true
		}
	}
	return false
}

// Terminal reports whether s is an end: Cuttle does nothing more by itself. Only a person's
// word leaves one, and only apply-failed.
func (s State) Terminal() bool {
	return s == ApplyFailed || s.Valid() && len(transitions[s]) == 0
}

// CanTransition reports whether from → to is allowed.
func CanTransition(from, to State) bool {
	for _, t := range transitions[from] {
		if t == to {
			return true
		}
	}
	return false
}

// Transition returns an error if from → to is not allowed.
func Transition(from, to State) error {
	if !from.Valid() {
		return fmt.Errorf("store: unknown state %q", from)
	}
	if !to.Valid() {
		return fmt.Errorf("store: unknown state %q", to)
	}
	if !CanTransition(from, to) {
		return fmt.Errorf("store: %s → %s is not allowed", from, to)
	}
	return nil
}
