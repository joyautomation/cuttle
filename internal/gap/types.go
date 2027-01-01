// Package gap computes the gap report: what in the design is not in place yet.
//
// It is a pure function of its inputs (design, captures, results, time). It must not
// import net, os, or os/exec, and must not read the clock or the environment. A test
// enforces this. Callers pass io/fs views of the folders and the time.
package gap

import "time"

// Schema is the JSON schema identifier of a report.
const Schema = "reef.gap/v1"

// Status values (GAP-REPORT.md section 5), in vocabulary order.
const (
	StatusOK          = "ok"
	StatusDiffers     = "differs"
	StatusMissing     = "missing"
	StatusFailed      = "failed"
	StatusUnobserved  = "unobserved"
	StatusUnreachable = "unreachable"
	StatusUnreadable  = "unreadable"
	StatusManual      = "manual"
	StatusBlocked     = "blocked"
	StatusUnexpected  = "unexpected"
	StatusUnverified  = "unverified"
)

// Statuses lists the vocabulary in a fixed order.
var Statuses = []string{
	StatusOK, StatusDiffers, StatusMissing, StatusFailed, StatusUnobserved, StatusUnreachable,
	StatusUnreadable, StatusManual, StatusBlocked, StatusUnexpected, StatusUnverified,
}

// Freshness values.
const (
	Fresh = "fresh"
	Stale = "stale"
	None  = "none"
)

// Freshnesses lists the freshness values in a fixed order.
var Freshnesses = []string{Fresh, Stale, None}

// Closer values: who normally closes a gap.
const (
	CloserTool   = "tool"
	CloserAgent  = "agent"
	CloserPerson = "person"
)

// DesignRef points at the design entry a finding was judged against.
type DesignRef struct {
	File string `json:"file"`
	Path string `json:"path"`
}

// Evidence points at a file under the captures or results root.
type Evidence struct {
	File    string `json:"file"`
	TakenAt string `json:"taken_at"`
	// By is who signed the test result (results.json `by`). Only a baseline finding carries it, and
	// only when the result has one; it is left out otherwise.
	By string `json:"by,omitempty"`
}

// Finding is one comparison result. Field order is the JSON key order.
type Finding struct {
	ID        string     `json:"id"`
	Layer     string     `json:"layer"`
	Entity    string     `json:"entity"`
	Check     string     `json:"check"`
	Key       string     `json:"key,omitempty"`
	Status    string     `json:"status"`
	Freshness string     `json:"freshness"`
	Open      bool       `json:"open"`
	Expected  string     `json:"expected,omitempty"`
	Observed  string     `json:"observed,omitempty"`
	Design    *DesignRef `json:"design,omitempty"`
	Evidence  []Evidence `json:"evidence"`
	Tests     []string   `json:"tests,omitempty"`
	Closer    string     `json:"closer"`
	// Request is the cuttle request that stands behind this open finding, from the instance
	// capture's requests[] (section 3a); absent when there is none.
	Request *FindingRequest `json:"request,omitempty"`
}

// FindingRequest is the newest cuttle request of the service for a finding's ID, as the
// instance capture lists it. Held is set when reef will not file again and a person has to look:
// the same words as the finding's observed text.
type FindingRequest struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	Recurred bool   `json:"recurred,omitempty"` // applied, and the finding is open in a later capture
	Held     string `json:"held,omitempty"`
}

// IsOpen reports whether a finding with this status and freshness is open:
// open unless ok and fresh, except unexpected and unverified, which never are.
func IsOpen(status, freshness string) bool {
	switch status {
	case StatusUnexpected, StatusUnverified:
		return false
	case StatusOK:
		return freshness != Fresh
	}
	return true
}

// Summary counts findings.
type Summary struct {
	Total     int            `json:"total"`
	Open      int            `json:"open"`
	Status    map[string]int `json:"status"`
	Freshness map[string]int `json:"freshness"`
}

// Report is the whole output. Field order is the JSON key order.
type Report struct {
	Schema   string    `json:"schema"`
	At       string    `json:"at"`
	Design   string    `json:"design"`
	Summary  Summary   `json:"summary"`
	Findings []Finding `json:"findings"`
}

// ExitCode is 0 when nothing is open, else 1. (2 is for load errors, decided by the caller.)
func (r *Report) ExitCode() int {
	if r.Summary.Open > 0 {
		return 1
	}
	return 0
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }
