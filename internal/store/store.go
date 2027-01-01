package store

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Store keeps the requests' working state. The file-backed implementation
// is in file.go. Every method is safe for concurrent use, and
// every change to one request is serialized under that request's lock.
type Store interface {
	// Create saves a new request in state Queued.
	Create(r Request) error
	// Get returns a copy of the request, or ErrNotFound.
	Get(id string) (Request, error)
	// List returns copies of every request, newest first.
	List() ([]Request, error)
	// Update runs fn on the current record under the request's lock and
	// saves the result atomically. If fn returns an error, nothing is saved.
	// fn may not change State: Update refuses the save (ErrStateChange)
	// if it does. State changes go through Transition.
	Update(id string, fn func(*Request) error) (Request, error)
	// UpdateApplyNow is Update, but fn may also change ApplyNow of an approval that is
	// there, of a revert that is approved or applying (WrongStateError for any other).
	// The rest of the decision stays as it is, as with Update.
	UpdateApplyNow(id string, fn func(*Request) error) (Request, error)
	// Transition is a compare-and-set on one request. Under the request's
	// lock it checks that the current state may move to `to` (Transition),
	// runs fn on the current record (fn may refuse by returning an error,
	// and nothing is saved), then sets State = to and saves atomically. A
	// check that a decision depends on, such as CheckApprove, runs inside
	// fn, so nothing can land between the check and the change.
	//
	// Several states can reach one state (queued is reached from
	// questions, review and approved), so a caller that acts on one state
	// says so with From: a comment is From(Review, ...), or it would
	// re-queue a request that was approved a moment before.
	Transition(id string, to State, fn func(*Request) error) (Request, error)
}

// From wraps fn so the transition happens only from state s, and is
// refused with *WrongStateError from any other.
func From(s State, fn func(*Request) error) func(*Request) error {
	return func(r *Request) error {
		if r.State != s {
			return &WrongStateError{State: r.Shown(), Why: "expected " + string(s)}
		}
		if fn == nil {
			return nil
		}
		return fn(r)
	}
}

// FromAny is From for a set of states: the transition happens only from
// one of ss.
func FromAny(ss []State, fn func(*Request) error) func(*Request) error {
	return func(r *Request) error {
		ok := false
		for _, s := range ss {
			ok = ok || r.State == s
		}
		if !ok {
			names := make([]string, len(ss))
			for i, s := range ss {
				names[i] = string(s)
			}
			return &WrongStateError{State: r.Shown(), Why: "expected one of " + strings.Join(names, ", ")}
		}
		if fn == nil {
			return nil
		}
		return fn(r)
	}
}

// Errors a Store returns. The API maps them to its error codes.
var (
	ErrNotFound    = errors.New("store: no such request")
	ErrStateChange = errors.New("store: Update may not change State; use Transition")
)

// WrongStateError is a refusal because of the request's state or because its
// latest round can't be decided on (API code wrong_state, 409).
type WrongStateError struct {
	State State
	Why   string
}

func (e *WrongStateError) Error() string {
	return fmt.Sprintf("store: request is %s: %s", e.State, e.Why)
}

// StaleError is a refusal because the reviewer saw an older round (API code
// stale_round, 409). Current is what the card should show now.
type StaleError struct {
	Round  int
	Commit string
	Tree   string
}

func (e *StaleError) Error() string {
	return fmt.Sprintf("store: round %d (commit %s) is current", e.Round, e.Commit)
}

// Latest returns the latest round, or nil before the first.
func (r *Request) Latest() *Round {
	if len(r.Rounds) == 0 {
		return nil
	}
	return &r.Rounds[len(r.Rounds)-1]
}

// NextN is the number of the next round. A round that asked and was answered can be dropped later, while
// its answers stay: its number isn't given again, as they would count for the round that got it.
func (r *Request) NextN() int {
	n := 0
	if l := r.Latest(); l != nil {
		n = l.N
	}
	for _, a := range r.Answers {
		n = max(n, a.Round)
	}
	return n + 1
}

// CheckApprove decides whether the reviewer's approval of round, commit and
// tree can be taken, in this order:
//
//  1. The request must be in review, else *WrongStateError.
//  2. Its latest round must have a commit, a tree and a gate result that
//     passes, and must not be flagged no-change, else *WrongStateError.
//     A failing gate is never approved (the person comments or rejects),
//     but for a revert whose failed checks they can take upon themselves
//     (Request.Override), and do: override is the hash of the result they saw.
//     So it is for a revert that leaves broken links (Request.CutLinks).
//  3. round, commit and tree must be exactly the latest round's, and override
//     its result's hash, "" for one that passes, else *StaleError with the
//     current ones.
//
// So wrong_state wins over stale_round. It is meant to run inside
// Store.Transition(id, Approved, ...), so that a double click or a comment
// landing mid-approve can't slip between the check and the change.
func (r *Request) CheckApprove(round int, commit, tree, override string) error {
	if r.State != Review {
		return &WrongStateError{State: r.Shown(), Why: "only a request in review can be approved"}
	}
	l := r.Latest()
	if l == nil || l.Commit == "" || l.Tree == "" || len(l.Gate) == 0 {
		return &WrongStateError{State: r.Shown(), Why: "the latest round has no commit, tree or gate result"}
	}
	for _, f := range r.Flags {
		if f.Kind == FlagNoChange {
			return &WrongStateError{State: r.Shown(), Why: "the request changes nothing"}
		}
	}
	want := ""
	if !gatePassed(l.Gate) {
		o, why := r.Override()
		if why != "" {
			return &WrongStateError{State: r.Shown(), Why: "the gate fails: " + why}
		}
		if o == nil || override == "" {
			return &WrongStateError{State: r.Shown(), Why: "the gate fails"}
		}
		want = o.Hash
	} else if len(r.CutLinks()) > 0 {
		if override == "" {
			return &WrongStateError{State: r.Shown(), Why: "this revert leaves links between units that don't work, and the approval doesn't say that this is accepted"}
		}
		want = l.GateHash()
	}
	if round != l.N || commit != l.Commit || tree != l.Tree || override != want {
		return &StaleError{Round: l.N, Commit: l.Commit, Tree: l.Tree}
	}
	return nil
}

// Approval records an approval after CheckApprove passes. Use it as the fn
// of Store.Transition(id, Approved, ...).
func Approval(by string, at time.Time, round int, commit, tree, override string) func(*Request) error {
	return func(r *Request) error {
		if err := r.CheckApprove(round, commit, tree, override); err != nil {
			return err
		}
		r.Decision = &Decision{Kind: Approve, By: by, At: at, Round: round, Commit: commit, Tree: tree}
		if r.Remote != nil { // a new approval is tried at once, whatever an earlier one ran into
			r.Remote.Trouble = ""
		}
		if override != "" { // CheckApprove found it to be this result's
			r.Decision.Overrode, _ = r.Override()
		}
		return nil
	}
}
