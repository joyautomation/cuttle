package builder

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

// turns is a gate that gives its answers in turn, the last one again and again.
type turns struct {
	n     int
	steps [][]store.GateStep
}

func (g *turns) Run(context.Context, GateSpec) ([]store.GateStep, error) {
	g.n++
	return g.steps[min(g.n, len(g.steps))-1], nil
}

func screensStep(unit string, diags ...store.Diagnostic) store.GateStep {
	return store.GateStep{Unit: unit, Step: store.StepScreens, OK: true, ReqIDs: []string{}, Diagnostics: diags}
}

var (
	seesAll   = store.Diagnostic{Severity: store.SevInfo, ID: ScreensOpened, Message: "All screens were opened."}
	noMemory  = store.Diagnostic{Severity: store.SevWarning, ID: ScreensNotChecked, Message: "The unit's own screens were NOT checked: 900 MiB free."}
	noMemory2 = store.Diagnostic{Severity: store.SevWarning, ID: ScreensNotChecked, Message: "The unit's own screens were NOT checked: 800 MiB free."}
	oneNot    = store.Diagnostic{Severity: store.SevWarning, ID: ScreensNotChecked, Message: `These screens were NOT checked: "/[id]".`}
	twoNot    = store.Diagnostic{Severity: store.SevWarning, ID: ScreensNotChecked, Message: `These screens were NOT checked: "/[id]"; "/b/[id]".`}
	off       = store.Diagnostic{Severity: store.SevWarning, ID: RuleOff, Message: "The unit switches a rule off."}
	lostTag   = store.Diagnostic{Severity: store.SevWarning, ID: ScreenLostTag, Message: "With this revert, a screen uses a tag that the unit doesn't have: p."}
	second    = store.Diagnostic{Severity: store.SevWarning, ID: ProjectNotChecked, Message: `These projects in folders of the unit were NOT checked: "sub".`}
)

// An approval whose main moved is checked again. What the gate says of the screens
// then, and didn't say of the round that was approved, brings it back to review.
func TestUnseenNoticeGoesBackToReview(t *testing.T) {
	check := func(unit string, d ...store.Diagnostic) store.GateStep {
		return store.GateStep{Unit: unit, Step: store.StepCheck, OK: true, ReqIDs: []string{}, Diagnostics: d}
	}
	for _, c := range []struct {
		what      string
		seen, now []store.GateStep
		units     string // in the flag, "" when it merges
	}{
		{"all opened, then none", []store.GateStep{screensStep("lift", seesAll)}, []store.GateStep{screensStep("lift", noMemory)}, "lift"},
		{"all opened, then a rule is off", []store.GateStep{screensStep("lift", seesAll)}, []store.GateStep{screensStep("lift", off, seesAll)}, "lift"},
		{"one left out, then two", []store.GateStep{screensStep("lift", oneNot, seesAll)}, []store.GateStep{screensStep("lift", twoNot, seesAll)}, "lift"},
		{"one left out, then none opened", []store.GateStep{screensStep("lift", oneNot, seesAll)}, []store.GateStep{screensStep("lift", noMemory)}, "lift"},
		{"none opened, then a rule is off", []store.GateStep{screensStep("lift", noMemory)}, []store.GateStep{screensStep("lift", off, seesAll)}, "lift"},
		{"another unit's notice", []store.GateStep{screensStep("lift", seesAll), screensStep("overview", noMemory)}, []store.GateStep{screensStep("lift", noMemory), screensStep("overview", noMemory)}, "lift"},
		{"two units", []store.GateStep{screensStep("lift", seesAll), screensStep("overview", seesAll)}, []store.GateStep{screensStep("lift", noMemory), screensStep("overview", noMemory, off)}, "lift, overview"},
		{"no word before", []store.GateStep{check("lift")}, []store.GateStep{check("lift", noMemory)}, "lift"},
		{"a project below that wasn't there", []store.GateStep{check("lift")}, []store.GateStep{check("lift", second)}, "lift"},
		{"a screen without its tag", []store.GateStep{check("lift")}, []store.GateStep{check("lift", lostTag)}, "lift"},
		{"the same screen without its tag", []store.GateStep{check("lift", lostTag)}, []store.GateStep{check("lift", lostTag)}, ""},
		{"the same project below", []store.GateStep{check("lift", second)}, []store.GateStep{check("lift", second)}, ""},
		{"another reason on the check", []store.GateStep{check("lift", oneNot)}, []store.GateStep{check("lift", noMemory)}, "lift"},

		{"all opened both times", []store.GateStep{screensStep("lift", seesAll)}, []store.GateStep{screensStep("lift", seesAll)}, ""},
		{"the same notice", []store.GateStep{screensStep("lift", oneNot, seesAll)}, []store.GateStep{screensStep("lift", oneNot, seesAll)}, ""},
		{"the same on the check", []store.GateStep{check("lift", noMemory)}, []store.GateStep{check("lift", noMemory)}, ""},
		{"the same rule off", []store.GateStep{screensStep("lift", off, seesAll)}, []store.GateStep{screensStep("lift", off, seesAll)}, ""},
		{"none opened, for another reason", []store.GateStep{screensStep("lift", noMemory)}, []store.GateStep{screensStep("lift", noMemory2)}, ""},
		{"none opened, then all", []store.GateStep{screensStep("lift", noMemory)}, []store.GateStep{screensStep("lift", seesAll)}, ""},
		{"none opened, then some", []store.GateStep{screensStep("lift", noMemory)}, []store.GateStep{screensStep("lift", oneNot, seesAll)}, ""},
	} {
		t.Run(c.what, func(t *testing.T) {
			e := setup(t, editLift)
			g := &turns{steps: [][]store.GateStep{c.seen, c.now}}
			e.b.Gate = g
			id := e.create("x", "lift")
			e.step()
			e.want(id, store.Review)
			e.ws.commitOnMain(map[string]string{"units/lift/tests/main.test.st": "TEST 2\n"})
			if err := e.approve(id); err != nil {
				t.Fatal(err)
			}
			e.step()
			if c.units == "" {
				if r := e.want(id, store.Applied); g.n != 2 || hasFlag(r, store.FlagScreensUnseen) {
					t.Errorf("%d gate runs, flags %+v", g.n, r.Flags)
				}
				return
			}
			r := e.want(id, store.Review)
			i := slices.IndexFunc(r.Flags, func(f store.Flag) bool { return f.Kind == store.FlagScreensUnseen })
			if i < 0 || !strings.Contains(r.Flags[i].Detail, "what wasn't looked at, in "+c.units+" that they didn't say") || r.Flags[i].Severity != store.Red {
				t.Fatalf("flags %+v", r.Flags)
			}
			if r.Decision != nil || r.Merge != "" || r.Latest().N != 2 || hasFlag(r, store.FlagRebaseMoved) || e.twins.started[id] != 2 {
				t.Errorf("decision %+v, merge %q, round %d, flags %+v, twin started %d times", r.Decision, r.Merge, r.Latest().N, r.Flags, e.twins.started[id])
			}
			// Approved with the notice there, it merges, and nothing is checked again.
			if err := e.approve(id); err != nil {
				t.Fatal(err)
			}
			e.step()
			if e.want(id, store.Applied); g.n != 2 {
				t.Errorf("%d gate runs", g.n)
			}
		})
	}
}

// main moves again after the person has approved the round with the notice: the
// same notice is no news, and the flag of the round before doesn't count as a change.
func TestUnseenNoticeOnlyOnce(t *testing.T) {
	e := setup(t, editLift)
	g := &turns{steps: [][]store.GateStep{{screensStep("lift", oneNot, seesAll)}, {screensStep("lift", twoNot, seesAll)}}}
	e.b.Gate = g
	id := e.create("x", "lift")
	e.step()
	for i, want := range []store.State{store.Review, store.Applied} {
		e.ws.commitOnMain(map[string]string{"units/lift/tests/main.test.st": strings.Repeat("TEST\n", i+2)})
		if err := e.approve(id); err != nil {
			t.Fatal(err)
		}
		e.step()
		e.want(id, want)
	}
	if r := e.get(id); g.n != 3 || hasFlag(r, store.FlagScreensUnseen) || hasFlag(r, store.FlagRebaseMoved) {
		t.Errorf("%d gate runs, flags %+v", g.n, r.Flags)
	}
}

// A restart after the rebased round's gate was saved, and before the decision: the
// gate doesn't run again, and its notice counts all the same.
func TestUnseenNoticeAfterARestart(t *testing.T) {
	for what, now := range map[string]store.Diagnostic{"news": noMemory, "none": seesAll} {
		e := setup(t, editLift)
		e.b.Gate = &turns{steps: [][]store.GateStep{{screensStep("lift", seesAll)}}}
		id := e.create("x", "lift")
		e.step()
		e.ws.commitOnMain(map[string]string{"units/lift/tests/main.test.st": "TEST 2\n"})
		e.approve(id)
		e.b.Gate = e.gate
		if r := e.halfRebased(id); r.Latest().Kind != store.RoundRebase || r.Decision.Round != 1 {
			t.Fatalf("%+v", r)
		}
		if _, err := e.st.Update(id, func(x *store.Request) error {
			x.Latest().Gate = []store.GateStep{screensStep("lift", now)}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.b.Step(e.ctx); err != nil {
			t.Fatal(err)
		}
		want := map[string]store.State{"news": store.Review, "none": store.Applied}[what]
		if r := e.want(id, want); len(e.gate.runs) != 0 || hasFlag(r, store.FlagScreensUnseen) != (what == "news") {
			t.Errorf("%s: %d gate runs, flags %+v", what, len(e.gate.runs), r.Flags)
		}
	}
}

// What a person decided comes before a round to gate, and a merge to apply before both.
func TestPickOrder(t *testing.T) {
	e := setup(t, editLift)
	e.b.init()
	at := e.b.Now()
	ended := at
	r := func(id string, s store.State, age int) store.Request {
		x := store.Request{ID: id, State: s}
		x.UpdatedAt = at.Add(-time.Duration(age) * time.Minute)
		return x
	}
	applying, approved, gating := r("applying", store.Applying, 1), r("approved", store.Approved, 2), r("gating", store.Gating, 9)
	revert, rejected := r("revert", store.Queued, 3), r("rejected", store.Rejected, 9)
	revert.RevertOf = "x"
	older := r("older", store.Approved, 8)
	rejected.Decision = &store.Decision{Kind: store.Reject}
	done := r("done", store.Working, 9)
	done.Lease, done.Rounds = &store.Lease{}, []store.Round{{N: 1, EndedAt: &ended}}
	out := r("out", store.Working, 9)
	out.Lease, out.Rounds = &store.Lease{}, []store.Round{{N: 1}}
	for _, c := range []struct {
		all  []store.Request
		want string
	}{
		{[]store.Request{gating, approved, revert, applying, rejected}, "applying"},
		{[]store.Request{gating, approved, revert, rejected}, "revert"},
		{[]store.Request{gating, older, revert, rejected}, "revert"}, // though the approval waits longer
		{[]store.Request{gating, approved, rejected}, "approved"},
		{[]store.Request{done, approved}, "approved"},
		{[]store.Request{done, revert}, "revert"},
		{[]store.Request{gating, rejected}, "gating"},
		{[]store.Request{done, rejected}, "done"},
		{[]store.Request{out, approved, rejected}, ""},               // a runner has the slot
		{[]store.Request{out, approved, revert, rejected}, "revert"}, // which a revert doesn't wait for
		{[]store.Request{out, approved, applying}, "applying"},
	} {
		got := ""
		if p, _ := e.b.pick(c.all); p != nil {
			got = p.ID
		}
		if got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}

// A request whose checks keep failing goes from round to round. An approval waits
// for the round that is under way, not for the gate run after it; that one runs
// next, on the tree that waited.
func TestApprovalGoesBeforeTheNextGateRun(t *testing.T) {
	e := setup(t, editLift)
	a := e.create("a", "lift")
	e.step()
	e.want(a, store.Review)
	id, l := e.lease()
	e.fetch(l)
	fails := map[string]string{"units/lift/FAIL": "x"}
	for k, v := range liftFiles {
		fails[k] = v
	}
	if _, err := e.upload1(l, upBody(t, fails, runnerapi.Result{})); err != nil {
		t.Fatal(err)
	}
	e.steps()
	if r := e.want(id, store.Working); r.Lease == nil || r.Lease.Round != 2 {
		t.Fatalf("no second round: %+v", r)
	}
	e.approve(a)
	e.steps()
	e.want(a, store.Approved) // the runner has the slot
	l.Round = 2
	e.fetch(l)
	if _, err := e.upload1(l, upBody(t, liftFiles, runnerapi.Result{})); err != nil {
		t.Fatal(err)
	}
	runs := len(e.gate.runs)
	if _, err := e.b.Step(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.want(a, store.Applied)
	if e.want(id, store.Working); len(e.gate.runs) != runs {
		t.Errorf("the gate ran first: %d runs, %d before", len(e.gate.runs), runs)
	}
	e.steps()
	if e.want(id, store.Review); len(e.gate.runs) != runs+1 {
		t.Errorf("%d gate runs, %d before", len(e.gate.runs), runs)
	}
}
