package gap

import (
	"reflect"
	"strings"
	"testing"
)

func plcFinding(id, status, fr string) Finding {
	return Finding{ID: id, Layer: "plc", Entity: "plc1", Check: "applied", Status: status, Freshness: fr,
		Open: IsOpen(status, fr), Expected: "unit applied", Observed: "tree differs", Closer: CloserAgent}
}

func ids(fs []Filing) []string {
	var o []string
	for _, f := range fs {
		o = append(o, f.GapID)
	}
	return o
}

func TestPlanFilings(t *testing.T) {
	rep := &Report{Findings: []Finding{
		plcFinding("plc/a/applied", StatusDiffers, Fresh),
		plcFinding("plc/b/applied", StatusDiffers, Fresh),
		plcFinding("plc/c/applied", StatusDiffers, Fresh),
		plcFinding("plc/d/applied", StatusDiffers, Fresh),
		plcFinding("plc/e/applied", StatusDiffers, Fresh),
		plcFinding("plc/f/applied", StatusUnobserved, None), // no evidence: not a defect
		plcFinding("plc/g/applied", StatusDiffers, Stale),   // stale: not acted on
		plcFinding("plc/h/applied", StatusOK, Fresh),        // closed
		{ID: "bmc/n/x", Layer: "bmc", Status: StatusDiffers, Freshness: Fresh, Open: true, Closer: CloserTool},
		{ID: "plc/p/x", Layer: "plc", Status: StatusManual, Freshness: Fresh, Open: true, Closer: CloserPerson},
	}}
	reqs := []CuttleRequest{
		{ID: "r1", State: "review", Refs: []string{"plc/a/applied"}},       // open: hold
		{ID: "r2", State: "rejected", Refs: []string{"plc/b/applied"}},     // a person said no
		{ID: "r3", State: "applied", Refs: []string{"plc/c/applied"}},      // applied, still open: wait
		{ID: "r4", State: "failed", Refs: []string{"plc/d/applied"}},       // refile
		{ID: "r5", State: "apply-failed", Refs: []string{"plc/e/applied"}}, // refile (second this run: held)
		{ID: "r6", State: "applied", Refs: []string{"plc/zzz"}},            // not an open gap
	}
	p := PlanFilings(rep, reqs, FilingLimits{})
	if got := ids(p.File); !reflect.DeepEqual(got, []string{"plc/d/applied"}) {
		t.Fatalf("filed %v", got)
	}
	if !p.File[0].Refile {
		t.Error("not marked as a refile")
	}
	held := map[string]string{}
	for _, h := range p.Holds {
		held[h.GapID] = h.Reason
	}
	for id, want := range map[string]string{
		"plc/a/applied": "open", "plc/b/applied": "rejected", "plc/c/applied": "later capture",
		"plc/e/applied": "one refile a run", "plc/f/applied": "unobserved", "plc/g/applied": "stale",
	} {
		if !strings.Contains(held[id], want) {
			t.Errorf("hold %s = %q, want %q", id, held[id], want)
		}
	}
	for _, id := range []string{"plc/h/applied", "bmc/n/x", "plc/p/x"} {
		if _, ok := held[id]; ok {
			t.Errorf("%s is not ours to hold or file", id)
		}
	}
}

func TestPlanFilingsNewAndLimits(t *testing.T) {
	var fs []Finding
	for _, n := range []string{"a", "b", "c", "d"} {
		fs = append(fs, plcFinding("plc/"+n+"/applied", StatusFailed, Fresh))
	}
	rep := &Report{Findings: fs}
	if got := ids(PlanFilings(rep, nil, FilingLimits{MaxNew: 2}).File); !reflect.DeepEqual(got, []string{"plc/a/applied", "plc/b/applied"}) {
		t.Errorf("MaxNew 2: %v", got)
	}
	// Cuttle's cap: 19 open requests leave room for one.
	var reqs []CuttleRequest
	for i := 0; i < 19; i++ {
		reqs = append(reqs, CuttleRequest{ID: "r", State: "queued", Refs: []string{"other/" + string(rune('a'+i))}})
	}
	if got := ids(PlanFilings(rep, reqs, FilingLimits{}).File); len(got) != 1 {
		t.Errorf("with 19 open: %v", got)
	}
	reqs = append(reqs, CuttleRequest{ID: "r", State: "working"})
	if got := PlanFilings(rep, reqs, FilingLimits{}).File; len(got) != 0 {
		t.Errorf("at the cap: %v", got)
	}
	// A state cuttle adds later counts as open: nothing is filed over it.
	p := PlanFilings(&Report{Findings: fs[:1]}, []CuttleRequest{{ID: "r", State: "paused", Refs: []string{"plc/a/applied"}}}, FilingLimits{})
	if len(p.File) != 0 {
		t.Errorf("unknown state: %v", p.File)
	}
}

func TestPlanFilingsAttemptsAndIdempotent(t *testing.T) {
	f := plcFinding("plc/a/applied", StatusDiffers, Fresh)
	rep := &Report{Findings: []Finding{f}}
	three := []CuttleRequest{{State: "failed", Refs: []string{f.ID}}, {State: "apply-failed", Refs: []string{f.ID}}, {State: "failed", Refs: []string{f.ID}}}
	p := PlanFilings(rep, three, FilingLimits{})
	if len(p.File) != 0 || !strings.Contains(p.Holds[0].Reason, "needs a person") {
		t.Errorf("after 3 failures: %+v", p)
	}
	// Run again with the request this plan would have made listed as open: nothing more.
	first := PlanFilings(rep, nil, FilingLimits{})
	if len(first.File) != 1 {
		t.Fatal("first run files")
	}
	second := PlanFilings(rep, []CuttleRequest{{ID: "r-1", State: "queued", Refs: []string{f.ID}}}, FilingLimits{})
	if len(second.File) != 0 {
		t.Errorf("second run refiled: %+v", second)
	}
}

func TestRequestTextIsShortAndPlain(t *testing.T) {
	f := plcFinding("plc/a/applied", StatusDiffers, Fresh)
	f.Observed = "line one\nline two\x00" + strings.Repeat("é", 2000)
	txt := RequestText(f)
	if len(txt) > 1200 || strings.ContainsAny(strings.TrimSuffix(txt, "\n"), "\x00") || strings.Count(txt, "\n") != 3 {
		t.Errorf("text = %q", txt)
	}
	if !strings.Contains(txt, "plc/a/applied") || !strings.Contains(txt, "Expected: unit applied") {
		t.Errorf("text = %q", txt)
	}
}
