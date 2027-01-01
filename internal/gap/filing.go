package gap

import (
	"fmt"
	"sort"
	"strings"
)

// Filing: which open gaps become cuttle service requests.
// PlanFilings is a pure function of the gap report and the service's own request list; the
// caller reads the list from cuttle and does the POSTs.

// CuttleRequest is one request of the service's own list (`requests[]` of cuttle.instance/v1).
type CuttleRequest struct {
	ID          string
	State       string
	Refs        []string // reef-gap ids only
	MergeCommit string
}

// terminalStates are cuttle's terminal request states. Any other value, including
// one added later, counts as open: reef then does not file a second request for the ref.
var terminalStates = map[string]bool{"applied": true, "rejected": true, "apply-failed": true, "failed": true}

// IsOpenRequest reports whether a request state is not terminal. An unknown state counts as open.
func IsOpenRequest(state string) bool { return !terminalStates[state] }

// FilingLimits bound one run. Zero values take the defaults.
type FilingLimits struct {
	// MaxOpen is cuttle's cap of open requests per service (MaxServiceOpen = 20).
	MaxOpen int
	// MaxNew is the most new gaps filed in one run (each request costs an agent round).
	MaxNew int
	// MaxAttempts is the most requests ever filed for one gap that ended failed or apply-failed;
	// after that a person looks at it.
	MaxAttempts int
}

// Defaults of FilingLimits.
const (
	DefaultMaxOpen     = 20
	DefaultMaxNew      = 5
	DefaultMaxAttempts = 3
)

func (l FilingLimits) norm() FilingLimits {
	if l.MaxOpen <= 0 {
		l.MaxOpen = DefaultMaxOpen
	}
	if l.MaxNew <= 0 {
		l.MaxNew = DefaultMaxNew
	}
	if l.MaxAttempts <= 0 {
		l.MaxAttempts = DefaultMaxAttempts
	}
	return l
}

// Filing is one request to create.
type Filing struct {
	GapID  string // the ref
	Text   string // expected against observed, short and factual (cuttle treats it as untrusted)
	Refile bool   // an earlier request for this gap failed
}

// Hold is an open gap that is not filed, and why.
type Hold struct {
	GapID  string
	Reason string
}

// FilingPlan is what to do this run. Filings are ordered: new gaps first, then at most one
// refile, each in finding order (the report's order, which is stable).
type FilingPlan struct {
	File  []Filing
	Holds []Hold
}

// fileable reports whether a finding is a gap cuttle can close: an open PLC finding whose closer
// is the agent, with fresh evidence that disagrees with the design. Unobserved, unreachable,
// stale or unreadable evidence is not a defect of the unit, so it is never a request.
func fileable(f Finding) (bool, string) {
	if f.Layer != "plc" || f.Closer != CloserAgent || !f.Open {
		return false, ""
	}
	if !ValidID(f.ID) {
		return false, "id does not obey the ref rule"
	}
	switch f.Status {
	case StatusDiffers, StatusFailed, StatusMissing:
	default:
		return false, "evidence is " + f.Status + ", not a difference"
	}
	if f.Freshness != Fresh {
		return false, "evidence is " + f.Freshness
	}
	return true, ""
}

// PlanFilings decides what to file. It never decides to approve, reject, comment or revert, and
// "filed" or "applied" never closes a gap: an open gap with an applied request waits for a
// later capture. Rules, per open gap:
//   - an open (non-terminal or unknown-state) request exists: nothing to file;
//   - a rejected request exists: a person said no, so it is held, never refiled;
//   - an applied request exists and the gap is still open: held until a later capture shows it
//     closed or a person looks; if the report found it open again in a capture taken after the
//     request applied (Finding.Request.Recurred), it is refiled like a failed one;
//   - failed or apply-failed requests: refiled, at most MaxAttempts in all and one refile per run;
//   - otherwise: filed as new, at most MaxNew a run and never past MaxOpen open requests.
func PlanFilings(rep *Report, reqs []CuttleRequest, lim FilingLimits) FilingPlan {
	lim = lim.norm()
	byRef := map[string][]CuttleRequest{}
	open := 0
	for _, r := range reqs {
		if !terminalStates[r.State] {
			open++
		}
		for _, ref := range r.Refs {
			byRef[ref] = append(byRef[ref], r)
		}
	}
	var plan FilingPlan
	var news, refiles []Filing
	for _, f := range rep.Findings {
		if f.Layer == "plc" && f.Open && f.Request != nil && f.Request.Held != "" {
			// The report itself says a person has to look.
			plan.Holds = append(plan.Holds, Hold{f.ID, f.Request.Held})
			continue
		}
		ok, why := fileable(f)
		if !ok {
			if why != "" && f.Layer == "plc" && f.Closer == CloserAgent && f.Open {
				plan.Holds = append(plan.Holds, Hold{f.ID, why})
			}
			continue
		}
		var isOpen, rejected, applied bool
		failed, nApplied := 0, 0
		newestApplied := ""
		for _, r := range byRef[f.ID] {
			switch {
			case !terminalStates[r.State]:
				isOpen = true
			case r.State == "rejected":
				rejected = true
			case r.State == "applied":
				applied = true
				nApplied++
				if newestApplied == "" {
					newestApplied = r.ID // the list is newest first
				}
			default:
				failed++
			}
		}
		switch {
		case isOpen:
			plan.Holds = append(plan.Holds, Hold{f.ID, "a request is open"})
		case rejected:
			plan.Holds = append(plan.Holds, Hold{f.ID, "a person rejected a request; not refiled"})
		case applied && recurred(f, newestApplied):
			// Applied, and the gap is open again in a capture taken after it: one new filing.
			if failed+nApplied >= lim.MaxAttempts {
				plan.Holds = append(plan.Holds, Hold{f.ID, fmt.Sprintf("%d requests ended without closing it; needs a person", failed+nApplied)})
			} else {
				refiles = append(refiles, Filing{GapID: f.ID, Text: RequestText(f), Refile: true})
			}
		case applied:
			plan.Holds = append(plan.Holds, Hold{f.ID, "a request was applied and the gap is still open: waits for a later capture"})
		case failed >= lim.MaxAttempts:
			plan.Holds = append(plan.Holds, Hold{f.ID, fmt.Sprintf("%d requests failed; needs a person", failed)})
		case failed > 0:
			refiles = append(refiles, Filing{GapID: f.ID, Text: RequestText(f), Refile: true})
		default:
			news = append(news, Filing{GapID: f.ID, Text: RequestText(f)})
		}
	}
	room := max(lim.MaxOpen-open, 0)
	take := func(in []Filing, max int, why string) {
		for _, fl := range in {
			if max > 0 && room > 0 {
				plan.File = append(plan.File, fl)
				max--
				room--
				continue
			}
			plan.Holds = append(plan.Holds, Hold{fl.GapID, why})
		}
	}
	take(news, lim.MaxNew, "over this run's limit or cuttle's open-request cap; next run")
	take(refiles, 1, "one refile a run; next run")
	sort.SliceStable(plan.Holds, func(i, j int) bool { return plan.Holds[i].GapID < plan.Holds[j].GapID })
	return plan
}

// recurred: the report found the gap open again after the newest applied request of the live
// list. A request that applied after the report's capture is not the one the report judged, so
// it waits for the next capture.
func recurred(f Finding, newestApplied string) bool {
	return f.Request != nil && f.Request.State == "applied" && f.Request.Recurred && f.Request.ID == newestApplied
}

const maxFieldLen = 400

// RequestText is the request text for a finding: what the design expects and what the evidence
// shows, short and factual. It holds no instructions; cuttle treats all request text as untrusted
// input to its agent, and so should any reader. Control characters are dropped.
func RequestText(f Finding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "reef gap %s (unit %s, check %s).\n", f.ID, f.Entity, f.Check)
	if f.Key != "" {
		fmt.Fprintf(&b, "Key: %s\n", clean(f.Key))
	}
	fmt.Fprintf(&b, "Expected: %s\n", clean(f.Expected))
	fmt.Fprintf(&b, "Observed: %s (status %s)\n", clean(f.Observed), f.Status)
	return b.String()
}

// clean keeps printable text on one line, at most maxFieldLen bytes.
func clean(s string) string {
	if len(s) > maxFieldLen {
		s = strings.ToValidUTF8(s[:maxFieldLen], "") + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}
