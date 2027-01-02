package gap

import (
	"sort"

	"github.com/joyautomation/reef/internal/manifest"
)

type baselineCheck struct{}

func (baselineCheck) Layer() string       { return "baseline" }
func (baselineCheck) CaptureKind() string { return "" }

func (baselineCheck) Run(in *Input) []Finding {
	var out []Finding
	max := in.MaxAge.results()
	planned := map[string]bool{}

	if len(in.Design.Tests) == 0 {
		// An empty plan is never done.
		out = append(out, mk("baseline", "plan", "tests", "", StatusUnobserved, None, "", "",
			&DesignRef{File: "tests.yaml", Path: "tests"}, nil, nil, CloserPerson))
	}
	for _, t := range in.Design.Tests {
		planned[EscapeSegment(t.ID)] = true
		closer := CloserTool
		if t.Mode == "manual" {
			closer = CloserPerson
		}
		ref := &DesignRef{File: "tests.yaml", Path: "tests." + t.ID}
		r, have := in.Results.Lookup(t.ID)
		if !have {
			status := StatusUnobserved
			if t.Mode == "manual" {
				status = StatusManual
			}
			out = append(out, mk("baseline", t.ID, "result", "", status, None, "pass", "no result", ref, nil, []string{t.ID}, closer))
			continue
		}
		ev := []Evidence{{File: r.File, TakenAt: ts(r.When), By: r.By}}
		fr := freshness(in.At, r.When, max)
		var status, observed string
		counts, why := true, ""
		if in.Design.Site.Format() == manifest.FormatReef {
			counts, why = r.isOf(t)
		}
		switch {
		case r.Bad != "":
			status, observed = StatusUnreadable, r.Bad
		case in.Results.Poisoned(r):
			status, observed = StatusUnreadable, "an unreadable run is newer than this result"
		case !counts:
			// It is of no test that the design has: as if there was none.
			status, observed, fr = StatusUnobserved, why, None
			if t.Mode == "manual" {
				status = StatusManual
			}
		default:
			switch r.Status {
			case "PASS":
				status, observed = StatusOK, "pass"
				if t.Mode == "manual" && r.By == "" {
					status, observed = StatusManual, "pass, unsigned"
				}
			case "FAIL":
				status, observed = StatusFailed, "fail"
			case "BLOCKED":
				status, observed = StatusBlocked, "blocked"
			case "SKIPPED":
				status, observed, fr = StatusUnobserved, "skipped", None
			default:
				status, observed = StatusUnreadable, "unknown status "+r.Status
			}
		}
		out = append(out, mk("baseline", t.ID, "result", "", status, fr, "pass", observed, ref, ev, []string{t.ID}, closer))
	}

	var extra []string
	for key := range in.Results.Newest {
		if !planned[key] {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	for _, key := range extra {
		r := in.Results.Newest[key]
		out = append(out, mk("baseline", r.ID, "result", "", StatusUnexpected, freshness(in.At, r.When, max),
			"", r.Status, nil, []Evidence{{File: r.File, TakenAt: ts(r.When), By: r.By}}, nil, CloserPerson))
	}
	// Names that escape alike (A and a) are one finding with each as evidence, so that no ID comes twice.
	at := map[string]int{}
	for _, run := range in.Results.Unreadable {
		key, ev := EscapeSegment(run.Name), Evidence{File: run.File, TakenAt: ""}
		if i, ok := at[key]; ok {
			out[i].Evidence = append(out[i].Evidence, ev)
			continue
		}
		at[key] = len(out)
		out = append(out, mk("baseline", "results", "run", run.Name, StatusUnreadable, None, "", run.Why, nil, []Evidence{ev}, nil, CloserPerson))
	}
	return out
}

func mk(layer, entity, check, key, status, fresh, exp, obs string, d *DesignRef, ev []Evidence, tests []string, closer string) Finding {
	if ev == nil {
		ev = []Evidence{}
	}
	return Finding{ID: BuildID(layer, entity, check, key), Layer: layer, Entity: entity, Check: check, Key: key, Status: status,
		Freshness: fresh, Open: IsOpen(status, fresh), Expected: exp, Observed: obs, Design: d, Evidence: ev, Tests: tests, Closer: closer}
}
