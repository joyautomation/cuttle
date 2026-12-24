// Package contract holds the calls between the builder and the
// runtime: applying a merged commit and running a twin.
// It imports nothing else from cuttle.
package contract

import (
	"context"
	"errors"
	"time"
)

// ApplyRequest asks the runtime to converge this instance to Commit, after
// the builder merged a request to main.
type ApplyRequest struct {
	RequestID string
	Commit    string // main's new HEAD
	Prev      string // main's HEAD before the merge
	// Changed lists, for each unit, the paths changed between Prev and
	// Commit (relative to the unit's directory). system.yaml changes are
	// under the unit "". The runtime classifies these itself.
	Changed map[string][]string
	// Back is only for the apply of a start, when no unit runs: the commit that a unit
	// goes back to if it can't run Commit. Without one it stays down.
	Back map[string]string
}

// Action is what the runtime did to a unit.
type Action string

const (
	ActionNone     Action = "none"
	ActionActivate Action = "activate" // a warm swap of program sources
	ActionRestart  Action = "restart"
	ActionStart    Action = "start" // newly assigned
	ActionStop     Action = "stop"  // no longer assigned
)

// UnitApply is the outcome for one unit.
type UnitApply struct {
	Unit       string    `json:"unit"`
	Action     Action    `json:"action"`
	OK         bool      `json:"ok"`
	Error      string    `json:"error"`
	Commit     string    `json:"commit"`      // the commit the unit runs now
	RolledBack bool      `json:"rolled_back"` // the unit went back to its previous commit
	At         time.Time `json:"at"`
}

// ApplyResult is the outcome of an apply. OK is true only if every unit is
// healthy on Commit. If not, the request is apply-failed and main keeps the
// commit.
type ApplyResult struct {
	Commit string      `json:"commit"`
	OK     bool        `json:"ok"`
	Units  []UnitApply `json:"units"`
	// Error is why no unit was tried at all. Units is then what an earlier result said, if
	// there is one.
	Error string `json:"error,omitempty"`
	// AtStart: Cuttle ended in the middle of the apply, and this is what its next start did
	// with the same commit. Nothing was tried after that.
	AtStart bool `json:"at_start,omitempty"`
}

// ErrCutOff is what an Applier returns when Cuttle ended before the apply was through. What the
// units came to then says nothing of the commit, so nobody keeps it as a result: the next start
// goes on with it.
var ErrCutOff = errors.New("Cuttle ended before the apply was through")

// Applier is implemented by the reconciler. Apply returns after the
// health checks. Apply must be idempotent: after a restart the builder
// calls it again with the same ApplyRequest, and converging to Commit a
// second time must be harmless (units already on it get ActionNone). The error is for a failure to try at all; a unit that
// failed its health check is reported in ApplyResult.
type Applier interface {
	Apply(ctx context.Context, req ApplyRequest) (ApplyResult, error)
}

// TwinSpec asks for a request's twin. ExportDir is a read-only export of the
// ingested commit (never the agent's tree); Units are the units the
// request touches.
type TwinSpec struct {
	RequestID string
	Commit    string
	ExportDir string
	Units     []string
	// Ended, when not nil, is called once for each unit whose naut ends by itself
	// after the unit has started, with what the card says of it. Never for a twin
	// that Cuttle ends. It can be called before Start has returned.
	Ended func(unit string, note TwinNote)
}

// TwinLink is where the card links to one twin unit.
type TwinLink struct {
	Unit string `json:"unit"`
	URL  string `json:"url"` // empty when the twin did not start
	// Notes say what this twin does differently from the unit on the plant, or
	// why there is none.
	Notes []TwinNote `json:"notes,omitempty"`
}

// TwinNote is one thing the card says of a twin. Text is Cuttle's own words.
// Naut is what naut said, which quotes the change: untrusted text, shown apart
// and never inside a sentence of Cuttle's.
type TwinNote struct {
	Text string `json:"text"`
	Naut string `json:"naut,omitempty"`
}

// TwinRefused is Twins.Start's error for a unit whose twin must not run. Why
// and Naut are for the card, as TwinNote's Text and Naut.
type TwinRefused struct{ Unit, Why, Naut string }

func (e *TwinRefused) Error() string {
	if e.Naut == "" {
		return e.Unit + ": " + e.Why
	}
	return e.Unit + ": " + e.Why + " (naut says: " + e.Naut + ")"
}

// Twins is implemented by the twin runner. It runs each unit in
// the twin sandbox (sandbox.Twin). Start replaces any twin the request
// already has. The 30-minute idle stop is the implementation's.
type Twins interface {
	Start(ctx context.Context, spec TwinSpec) ([]TwinLink, error)
	Stop(requestID string) error
}
