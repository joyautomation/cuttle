package gap

import (
	"fmt"
	"strings"
	"time"

	"github.com/joyautomation/reef/internal/manifest"
)

// Held filings are visible in the report: an open PLC finding
// that has a cuttle request behind it says so in its observed text and its `request` field. The
// requests come from the instance capture's requests[] (the service's own, newest first), so the
// report stays a pure function of its inputs; no extra capture kind is needed.
//
// Recurrence: cuttle gives a request no apply time, so "applied" is dated by the first capture
// that lists the request as applied. A finding that is still open in a capture taken after that
// one has recurred. A capture at or before it never counts: it may predate the change.

// CuttleRequest is one request of the service's own list (`requests[]` of cuttle.instance/v1).
type CuttleRequest struct {
	ID          string
	State       string
	Refs        []string // reef-gap ids only
	MergeCommit string
}

// terminalStates are cuttle's terminal request states. Any other value, including
// one added later, counts as open.
var terminalStates = map[string]bool{"applied": true, "rejected": true, "apply-failed": true, "failed": true}

// IsOpenRequest reports whether a request state is not terminal. An unknown state counts as open.
func IsOpenRequest(state string) bool { return !terminalStates[state] }

// DefaultMaxAttempts is the most requests for one gap that end without closing it; after that a person
// looks at it.
const DefaultMaxAttempts = 3

// annotateRequests adds the standing of cuttle requests to the open, agent-closed findings of
// the device's unit. It edits fs in place (the device's findings, the tail of the layer's output).
func annotateRequests(in *Input, d manifest.Device, fs []Finding) {
	cc := d.PLC.Cuttle
	cp, have := lookupCapture(in, CuttleInstanceKind, cc.Instance)
	_, _, fr, _, ok := captureGate(in, cp, have, plcFreshness(in, cp))
	if !ok || cp.TakenAt.IsZero() {
		return
	}
	// Held and Recurred change what reef does, so they need a fresh instance capture.
	fresh := fr == Fresh
	reqs := capturedRequests(in, cp)
	if len(reqs) == 0 {
		return
	}
	for i := range fs {
		f := &fs[i]
		if f.Layer != "plc" || f.Entity != cc.Unit || !f.Open || f.Closer != CloserAgent || f.Request != nil {
			continue
		}
		switch f.Status {
		case StatusDiffers, StatusFailed, StatusMissing:
		default:
			continue
		}
		var mine []CuttleRequest
		for _, r := range reqs {
			for _, ref := range r.Refs {
				if ref == f.ID {
					mine = append(mine, r)
					break
				}
			}
		}
		st := standing(mine)
		if st.kind == "" {
			continue
		}
		fr := &FindingRequest{ID: st.req.ID, State: st.req.State}
		note, held := "", ""
		evAt, haveEv := evidenceTime(*f)
		switch st.kind {
		case standOpen:
			note = fmt.Sprintf("cuttle request %s is %s; not filed again", safeTok(fr.ID), safeTok(fr.State))
		case standRejected:
			note = fmt.Sprintf("cuttle request %s rejected by a person; not refiled", safeTok(fr.ID))
			held = note
		case standApplied:
			first := firstApplied(in, cc.Instance, st.req.ID)
			// The finding's own evidence must be newer than the apply: a naut-check capture taken
			// before it says nothing about the applied change, whatever the instance capture is.
			fr.Recurred = fresh && haveEv && !first.IsZero() && evAt.After(first)
			switch {
			case fr.Recurred && st.attempts >= DefaultMaxAttempts:
				note = fmt.Sprintf("%d cuttle requests ended without closing it; needs a person", st.attempts)
				held = note
			case fr.Recurred:
				note = fmt.Sprintf("cuttle request %s was applied and the gap is open again in a later capture", safeTok(fr.ID))
			default:
				note = fmt.Sprintf("cuttle request %s was applied; waits for a later capture", safeTok(fr.ID))
			}
		case standFailed:
			if st.attempts >= DefaultMaxAttempts {
				note = fmt.Sprintf("%d cuttle requests failed; needs a person", st.attempts)
				held = note
			}
		}
		if note == "" {
			continue
		}
		if fresh {
			fr.Held = held
		}
		f.Request = fr
		f.Observed = strings.TrimSpace(f.Observed + "; " + note)
		f.Evidence = append(f.Evidence, Evidence{File: cp.Dir + "/" + CuttleInstanceFile, TakenAt: ts(cp.TakenAt)})
		if fr.Held != "" {
			f.Closer = CloserPerson
		}
	}
}

const (
	standOpen     = "open"
	standRejected = "rejected"
	standApplied  = "applied"
	standFailed   = "failed"
)

type standingOf struct {
	kind     string
	req      CuttleRequest // the request the standing is about (newest of its kind)
	attempts int           // requests that ended failed, apply-failed, or applied without closing it
}

// standing classifies a gap's requests, newest first, by precedence: an open
// request, then a rejected one, then an applied one, then failed ones.
func standing(mine []CuttleRequest) standingOf {
	var st standingOf
	var open, rej, app, fail *CuttleRequest
	for i := range mine {
		r := &mine[i]
		switch {
		case IsOpenRequest(r.State):
			if open == nil {
				open = r
			}
		case r.State == "rejected":
			if rej == nil {
				rej = r
			}
		case r.State == "applied":
			st.attempts++
			if app == nil {
				app = r
			}
		default:
			st.attempts++
			if fail == nil {
				fail = r
			}
		}
	}
	switch {
	case open != nil:
		st.kind, st.req = standOpen, *open
	case rej != nil:
		st.kind, st.req = standRejected, *rej
	case app != nil:
		st.kind, st.req = standApplied, *app
	case fail != nil:
		st.kind, st.req = standFailed, *fail
	}
	return st
}

// evidenceTime is the oldest taken_at among a finding's own evidence: the capture that judged it.
func evidenceTime(f Finding) (time.Time, bool) {
	var oldest time.Time
	for _, e := range f.Evidence {
		t, err := time.Parse(time.RFC3339, e.TakenAt)
		if err != nil {
			return time.Time{}, false
		}
		if oldest.IsZero() || t.Before(oldest) {
			oldest = t
		}
	}
	return oldest, !oldest.IsZero()
}

// capturedRequests reads requests[] of an instance capture.
func capturedRequests(in *Input, cp Capture) []CuttleRequest {
	raw, err := in.Captures.ReadFile(cp, CuttleInstanceFile)
	if err != nil {
		return nil
	}
	ci, err := parseCuttleInstance(raw)
	if err != nil {
		return nil
	}
	return requestsOf(ci)
}

func requestsOf(ci *cuttleInstance) []CuttleRequest {
	var out []CuttleRequest
	for _, r := range ci.Requests {
		cr := CuttleRequest{ID: r.ID, State: r.State, MergeCommit: r.MergeCommit}
		for _, ref := range r.Refs {
			if ref.Kind == "reef-gap" {
				cr.Refs = append(cr.Refs, ref.ID)
			}
		}
		out = append(out, cr)
	}
	return out
}

// firstApplied is the time of the oldest readable ok capture that lists the request as applied,
// or the zero time when none does.
func firstApplied(in *Input, instance, reqID string) time.Time {
	for _, cp := range in.Captures.History(CuttleInstanceKind, instance) {
		if _, _, _, _, ok := captureGate(in, cp, true, Fresh); !ok || cp.TakenAt.IsZero() {
			continue
		}
		for _, r := range capturedRequests(in, cp) {
			if r.ID == reqID && r.State == "applied" {
				return cp.TakenAt
			}
		}
	}
	return time.Time{}
}

// safeTok keeps a cuttle-supplied id or state to [a-z0-9-] before it goes into report text.
func safeTok(s string) string {
	if s == "" || len(s) > 64 {
		return "?"
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return "?"
		}
	}
	return s
}
