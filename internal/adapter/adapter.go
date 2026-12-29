// Package adapter runs a coding agent on a request's tree.
//
// The interface, plus Job.Context:
// context.md and the request's attachments, which the agent sees read-only
// at /cuttle. An adapter runs its CLI in the agent sandbox itself
// (sandbox.Spec with the Agent profile) and opens its own model proxy
// session for the run.
package adapter

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrNotStarted is an error from Run before the agent started (a missing
// CLI, a sandbox that won't start, a job without a budget): nothing ran and
// nothing was spent. The runner releases such a round as not started and
// stops taking until its owner fixes it.
var ErrNotStarted = errors.New("the agent didn't start")

// NotStarted marks err as ErrNotStarted.
func NotStarted(err error) error { return fmt.Errorf("%w: %w", ErrNotStarted, err) }

// Adapter runs one agent round.
type Adapter interface {
	Name() string
	Run(ctx context.Context, job Job, events chan<- Event) (Result, error)
}

// Job is one round's work.
type Job struct {
	Dir     string // the agent's plain tree (no .git), the only writable path
	Context string // a host dir bound read-only at /cuttle: context.md, naut-guide.md and attachments/
	Brief   string
	Model   string
	// BudgetUSD is the round's budget, above 0: the builder sets it to the
	// least of the per-round ceiling (if any), what is left of the request's
	// cap and what is left of the day. An adapter refuses a Job without one.
	BudgetUSD float64
	Timeout   time.Duration // default 15m
}

// Defaults for a Job.
const (
	DefaultTimeout = 15 * time.Minute
)

// Event is one thing the agent did, streamed to the request panel. Kind is
// tool, text or cost. Text is the agent's, shown as plain text, with keys
// redacted before it leaves the builder.
type Event struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
	Text string    `json:"text"`
}

// Event kinds. A cost event's Text is the round's running total in
// integer micro-dollars (strconv.FormatInt; "1500000" is $1.50); the
// builder saves it as it comes, so a round a restart cuts off still counts
// toward the request's cap.
const (
	EventTool = "tool"
	EventText = "text"
	EventCost = "cost"
)

// Result is a finished round. A round that timed out or hit its budget
// still returns a Result (with the flag set) and a nil error: its tree is
// ingested and gated like any other, and the card is flagged.
type Result struct {
	CostUSD float64
	Turns   int
	// Final is the agent's raw final message text, untrusted. The builder
	// parses it into store.FinalMessage (the fixed shape) and
	// never puts it in a commit message.
	Final      string
	ExitCode   int
	TimedOut   bool // Job.Timeout passed: SIGTERM, then SIGKILL after 10 s
	OverBudget bool // Job.BudgetUSD was reached (by the CLI or the model proxy)
	// Notes are the model proxy's refusals and cut streams, for result.json.
	Notes []string
}
