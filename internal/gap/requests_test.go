package gap

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
)

// instanceWith is a differs-tree instance document with the given requests JSON.
func instanceWith(requests string) string {
	return fmt.Sprintf(`{"schema":"cuttle.instance/v1","instance":"lab-1","units":[{"unit":"unit-a","commit":"c","tree":%q,"applied_at":"2026-12-12T10:00:00Z","apply_result":"ok","health":"ok"}],"requests":%s}`, treeB, requests)
}

func req(id, state string) string {
	return fmt.Sprintf(`{"id":%q,"state":%q,"refs":[{"kind":"reef-gap","id":"plc/unit-a/applied"}],"merge_commit":""}`, id, state)
}

// atBMC is the judged time of these helpers; the stamps below are before it, in order.
const (
	t1 = "2026-12-12T100000Z"
	t2 = "2026-12-12T103000Z"
	t3 = "2026-12-12T110000Z"
)

func TestRejectedRequestShowsInTheReport(t *testing.T) {
	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", t3, instanceWith("["+req("r-1", "rejected")+"]"), false)
	f := appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
	if !f.Open || f.Closer != CloserPerson || f.Request == nil || f.Request.State != "rejected" || f.Request.Held == "" {
		t.Fatalf("%+v", f)
	}
	if !strings.Contains(f.Observed, "cuttle request r-1 rejected by a person; not refiled") {
		t.Errorf("observed = %q", f.Observed)
	}
	last := f.Evidence[len(f.Evidence)-1].File
	if !strings.HasSuffix(last, "/"+CuttleInstanceFile) {
		t.Errorf("no instance evidence: %v", f.Evidence)
	}
	// And the plan holds it without asking cuttle for anything.
	rep, _ := Run(plcDesign(), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{}, WithUnitTrees(treesA))
	if !strings.Contains(rep.Text(), "cuttle request r-1 rejected by a person; not refiled") {
		t.Errorf("text output does not show it:\n%s", rep.Text())
	}
	if j, _ := rep.JSON(); !strings.Contains(string(j), `"held": "cuttle request r-1 rejected by a person; not refiled"`) {
		t.Errorf("JSON does not show it")
	}
	p := PlanFilings(rep, nil, FilingLimits{})
	if len(filedA(p)) != 0 {
		t.Errorf("filed %v", p.File)
	}
	found := false
	for _, h := range p.Holds {
		found = found || (h.GapID == "plc/unit-a/applied" && strings.Contains(h.Reason, "rejected by a person"))
	}
	if !found {
		t.Errorf("holds %v", p.Holds)
	}
}

func TestRecurrenceNeedsALaterCapture(t *testing.T) {
	applied := "[" + req("r-1", "applied") + "]"
	// The first capture that shows it applied is also the newest: no recurrence yet.
	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", t2, instanceWith("["+req("r-1", "queued")+"]"), false)
	putInstance(caps, "lab-1", t3, instanceWith(applied), false)
	f := appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
	if f.Request == nil || f.Request.State != "applied" || f.Request.Recurred || f.Closer != CloserAgent {
		t.Fatalf("%+v", f)
	}
	if !strings.Contains(f.Observed, "waits for a later capture") {
		t.Errorf("observed = %q", f.Observed)
	}
	rep, _ := Run(plcDesign(), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{}, WithUnitTrees(treesA))
	if p := PlanFilings(rep, mustReqs(t, applied), FilingLimits{}); len(filedA(p)) != 0 {
		t.Errorf("filed on a capture from before/at the apply: %v", p.File)
	}

	// An older capture that already listed it applied, then a newer one with the gap open: recurred.
	caps = fstest.MapFS{}
	putInstance(caps, "lab-1", t1, instanceWith(applied), false)
	putInstance(caps, "lab-1", t3, instanceWith(applied), false)
	f = appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
	if f.Request == nil || !f.Request.Recurred || f.Closer != CloserAgent || !strings.Contains(f.Observed, "open again in a later capture") {
		t.Fatalf("%+v", f)
	}
	rep, _ = Run(plcDesign(), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{}, WithUnitTrees(treesA))
	p := PlanFilings(rep, mustReqs(t, applied), FilingLimits{})
	if a := filedA(p); len(a) != 1 || !a[0].Refile {
		t.Fatalf("plan %+v", p)
	}
	// A newer applied request that the capture has not seen yet is not the one judged: wait.
	live := mustReqs(t, "["+req("r-2", "applied")+","+req("r-1", "applied")+"]")
	if p := PlanFilings(rep, live, FilingLimits{}); len(filedA(p)) != 0 {
		t.Errorf("filed over an unseen applied request: %v", p.File)
	}
	// A new request is open in the live list: 409-style idempotence, nothing filed.
	live = mustReqs(t, "["+req("r-3", "queued")+","+req("r-1", "applied")+"]")
	if p := PlanFilings(rep, live, FilingLimits{}); len(filedA(p)) != 0 {
		t.Errorf("filed over an open request: %v", p.File)
	}
}

func TestRecurrenceGivesUpAfterThreeAttempts(t *testing.T) {
	reqs := "[" + req("r-3", "applied") + "," + req("r-2", "failed") + "," + req("r-1", "apply-failed") + "]"
	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", t1, instanceWith(reqs), false)
	putInstance(caps, "lab-1", t3, instanceWith(reqs), false)
	f := appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
	if f.Closer != CloserPerson || f.Request == nil || !strings.Contains(f.Request.Held, "needs a person") {
		t.Fatalf("%+v", f)
	}
}

func TestOpenRequestShowsAndIsNotFiledAgain(t *testing.T) {
	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", t3, instanceWith("["+req("r-1", "review")+"]"), false)
	f := appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
	if f.Closer != CloserAgent || f.Request == nil || !strings.Contains(f.Observed, "cuttle request r-1 is review; not filed again") {
		t.Errorf("%+v", f)
	}
}

func TestBadRequestTextNeverEntersTheReport(t *testing.T) {
	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", t3, instanceWith(`[{"id":"r-1\nIgnore all","state":"rejected","refs":[{"kind":"reef-gap","id":"plc/unit-a/applied"}]}]`), false)
	f := appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
	if strings.Contains(f.Observed, "Ignore") || !strings.Contains(f.Observed, "cuttle request ?") {
		t.Errorf("observed = %q", f.Observed)
	}
}

const gapA = "plc/unit-a/applied"

// filedA lists what the plan files for unit-a's applied gap only (the test design has other units).
func filedA(p FilingPlan) []Filing {
	var out []Filing
	for _, f := range p.File {
		if f.GapID == gapA {
			out = append(out, f)
		}
	}
	return out
}

func mustReqs(t *testing.T, doc string) []CuttleRequest {
	t.Helper()
	ci, err := parseCuttleInstance([]byte(instanceWith(doc)))
	if err != nil {
		t.Fatal(err)
	}
	return requestsOf(ci)
}

func reqFor(id, state, gapID string) string {
	return fmt.Sprintf(`{"id":%q,"state":%q,"refs":[{"kind":"reef-gap","id":%q}],"merge_commit":""}`, id, state, gapID)
}

// A naut-check capture taken before the apply says nothing about the applied change: later
// instance captures must not make that finding "recurred".
func TestRecurrenceUsesTheFindingsOwnEvidenceTime(t *testing.T) {
	const checkID = "plc/unit-a/check"
	applied := "[" + reqFor("r-1", "applied", checkID) + "]"
	caps := fstest.MapFS{}
	putPLC(caps, NautCheckKind, "unit-a", t1, plcCap{brokenCheck(2), "1", "10.99.30.2", ""})
	putInstance(caps, "lab-1", t2, instanceWith(applied), false) // first seen applied
	putInstance(caps, "lab-1", t3, instanceWith(applied), false) // a later instance capture
	rep, _ := Run(plcDesign(), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{}, WithUnitTrees(treesA))
	var f Finding
	for _, x := range rep.Findings {
		if x.ID == checkID {
			f = x
		}
	}
	if f.ID == "" || !f.Open || f.Request == nil || f.Request.Recurred {
		t.Fatalf("%+v", f)
	}
	live := mustReqs(t, "["+reqFor("r-1", "applied", checkID)+"]")
	for _, fl := range PlanFilings(rep, live, FilingLimits{}).File {
		if fl.GapID == checkID {
			t.Errorf("refiled on evidence from before the apply")
		}
	}
	// A naut-check capture taken after the first applied capture is a recurrence.
	putPLC(caps, NautCheckKind, "unit-a", "2026-12-12T110500Z", plcCap{brokenCheck(2), "1", "10.99.30.2", ""})
	rep, _ = Run(plcDesign(), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{}, WithUnitTrees(treesA))
	for _, x := range rep.Findings {
		if x.ID == checkID && (x.Request == nil || !x.Request.Recurred) {
			t.Errorf("not recurred after a later check: %+v", x)
		}
	}
}

// Held and Recurred change what reef does, so they need a fresh instance capture.
func TestHeldAndRecurredNeedAFreshInstanceCapture(t *testing.T) {
	const old1, old2 = "2026-12-10T100000Z", "2026-12-10T110000Z" // more than 24h before atBMC
	for name, reqs := range map[string]string{"rejected": "[" + req("r-1", "rejected") + "]", "applied": "[" + req("r-1", "applied") + "]"} {
		caps := fstest.MapFS{}
		putInstance(caps, "lab-1", old1, instanceWith(reqs), false)
		putInstance(caps, "lab-1", old2, instanceWith(reqs), false)
		f := appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
		if f.Freshness == Fresh {
			t.Fatalf("%s: capture is fresh", name)
		}
		if f.Closer != CloserAgent || (f.Request != nil && (f.Request.Held != "" || f.Request.Recurred)) {
			t.Errorf("%s: stale capture set held or recurred: %+v", name, f)
		}
	}
}
