package gate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// aRule is an ID that a person can take upon themselves (store.OnlyRules).
const aRule = "plant/error"

// fails1 is a check's answer with one error for each ID.
func fails1(render string, ids ...string) string {
	var ds []string
	for _, id := range ids {
		ds = append(ds, fmt.Sprintf(`{"file":"nautilus.yaml","severity":"error","id":%q,"message":"m"}`, id))
	}
	return fmt.Sprintf(`{"schema":1,"complete":true,"render":%q,"files":1,"errors":%d,"diagnostics":[%s]}`, render, len(ids), strings.Join(ds, ","))
}

func gateAs(t *testing.T, revert bool, g *Gate, exp string, changed []string, units ...string) []store.GateStep {
	t.Helper()
	st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: units, Changed: changed, Revert: revert})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// A revert's tests and its screens build run after a check that failed by a rule, and
// the build after failed tests: the person who may take that upon themselves has to
// know whether the unit still builds. Nothing goes on after a failed build. For the agent
// the build runs after any tests, and what can't run is said.
func TestARevertGoesOnAfterAFailedRule(t *testing.T) {
	type m = map[string]string
	for _, c := range []struct {
		what   string
		files  m
		revert bool
		want   string // the steps, "!" after one that failed, "?" after one skipped
	}{
		{"a rule", m{"check.json": fails1("done", aRule), "check.exit": "1"}, true, "check! test hmi-build"},
		{"a rule, no revert", m{"check.json": fails1("done", aRule), "check.exit": "1"}, false, "check! test hmi-build"},
		{"it doesn't compile, no revert", m{"check.json": fails1("done", "st/compile"), "check.exit": "1"}, false, "check! test? hmi-build?"},
		{"a rule and it doesn't compile, no revert", m{"check.json": fails1("done", aRule, "st/compile"), "check.exit": "1"}, false, "check! test? hmi-build?"},
		{"the check crashed, no revert", m{"check.json": fails1("done", aRule), "check.exit": "2"}, false, "check! test? hmi-build?"},
		{"a crash without errors, no revert", m{"check.exit": "2"}, false, "check! test? hmi-build?"},
		{"it isn't complete, no revert", m{"check.json": `{"schema":1,"complete":false,"render":"done","files":1,"errors":0,"diagnostics":[]}`}, false, "check! test? hmi-build?"},
		{"it says it isn't ok, no revert", m{"check.json": `{"schema":1,"ok":false,"render":"done","files":1,"errors":0,"diagnostics":[]}`}, false, "check! test? hmi-build?"},
		{"only the screens fail, no revert", m{"check.json": fails1("no-hmi")}, false, "check! test hmi-build"},
		{"a rule and the screens, no revert", m{"check.json": fails1("no-hmi", aRule), "check.exit": "1"}, false, "check! test hmi-build"},
		{"everything, no revert", m{"check.json": fails1("done", aRule), "check.exit": "1", "test.json": failEv, "test.exit": "1", "hmi.exit": "1", "hmi.out": "p.svelte:1:1: no\n"}, false, "check! test! hmi-build!"},
		{"the tests crashed, no revert", m{"test.json": passEv + failEv, "test.exit": "2"}, false, "check test! hmi-build"},
		{"only the screens fail", m{"check.json": fails1("no-hmi")}, true, "check!"},
		{"it doesn't compile", m{"check.json": fails1("done", "st/compile"), "check.exit": "1"}, true, "check!"},
		{"a rule and it doesn't compile", m{"check.json": fails1("done", aRule, "st/compile"), "check.exit": "1"}, true, "check!"},
		{"an ID nobody knows", m{"check.json": fails1("done", "driver/new"), "check.exit": "1"}, true, "check!"},
		{"the check crashed", m{"check.json": fails1("done", aRule), "check.exit": "2"}, true, "check!"},
		{"failed tests", m{"test.json": passEv + failEv, "test.exit": "1"}, true, "check test! hmi-build"},
		{"failed tests, no revert", m{"test.json": passEv + failEv, "test.exit": "1"}, false, "check test! hmi-build"},
		{"the tests crashed", m{"test.json": passEv + failEv, "test.exit": "2"}, true, "check test! hmi-build?"},
		{"a rule and failed tests", m{"check.json": fails1("done", aRule), "check.exit": "1", "test.json": failEv, "test.exit": "1"}, true, "check! test! hmi-build"},
		{"a rule, and the build fails", m{"check.json": fails1("done", aRule), "check.exit": "1", "hmi.exit": "1", "hmi.out": "p.svelte:1:1: no\n"}, true, "check! test hmi-build!"},
	} {
		files := m{"check.json": rendered(`"done"`, ""), "u_test.yaml": "x", "test.json": passEv, "hmi/x": "", "hmi.out": "built hmi/: 1 pages\n"}
		for k, v := range c.files {
			files[k] = v
		}
		g, exp := setup(t, map[string]map[string]string{"u": files})
		st := gateAs(t, c.revert, g, exp, []string{"units/u/x"}, "u")
		var got []string
		for _, s := range st {
			if s.Unit != "u" {
				continue
			}
			w := string(s.Step)
			if hasID([]store.GateStep{s}, "cuttle/skipped") {
				w += "?"
			} else if !s.OK {
				w += "!"
			}
			got = append(got, w)
		}
		if strings.Join(got, " ") != c.want || allOK(st) {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
}

// What the check would say of the screens isn't lost behind an error that a person can
// take upon themselves: that finding still blocks.
func TestARevertsScreensAreJudgedBesideAFailedRule(t *testing.T) {
	for _, c := range []struct {
		what           string
		id             string
		revert         bool
		said, override bool
	}{
		{"a rule", aRule, true, true, false},
		{"a rule, no revert", aRule, false, true, false},
		{"it doesn't compile", "st/compile", true, false, false},
	} {
		// naut says that there is no screen, and the unit has a file of one.
		g, exp := setup(t, map[string]map[string]string{"u": {"check.json": fails1("no-hmi", c.id), "check.exit": "1", "hmi/x": "", "hmi.out": "built hmi/: 1 pages\n"}})
		s := steps(gateAs(t, c.revert, g, exp, []string{"units/u/x"}, "u"), store.StepCheck, "u")
		if s.OK || s.OnlyRules() != c.override || hasID([]store.GateStep{*s}, screensFailed) != c.said {
			t.Errorf("%s: %+v", c.what, s)
		}
	}
}

// Finished is what an override rests on: the run ended by itself, and everything that
// is wrong is listed.
func TestCheckFinished(t *testing.T) {
	many := func(n int) []string {
		ids := make([]string, n)
		for i := range ids {
			ids[i] = aRule
		}
		return ids
	}
	one := fails1("no-hmi", aRule)
	for _, c := range []struct {
		what, exit, json, file string
		want                   bool
	}{
		{"an error", "1", one, "", true},
		{"exit 0 with an error", "0", one, "", false},
		{"a crash", "2", one, "", false},
		{"more errors counted than listed", "1", strings.Replace(one, `"errors":1`, `"errors":2`, 1), "", false},
		{"more errors listed than counted", "1", strings.Replace(one, `"errors":1`, `"errors":0`, 1), "", false},
		{"two listed, one counted", "1", strings.Replace(fails1("no-hmi", aRule, aRule), `"errors":2`, `"errors":1`, 1), "", false},
		{"no word on whether it is complete", "1", strings.Replace(one, `"complete":true,`, "", 1), "", false},
		{"it says that it isn't complete", "1", strings.Replace(one, `"complete":true`, `"complete":false`, 1), "", false},
		{"complete is null", "1", strings.Replace(one, `"complete":true`, `"complete":null`, 1), "", false},
		{"it says that it is complete", "1", strings.Replace(one, `"complete":true`, `"ok":false,"complete":true`, 1), "", true},
		{"complete, with an error that blocks", "1", fails1("no-hmi", "st/compile"), "", true},
		{"as many as the list holds", "1", fails1("no-hmi", many(maxDiags)...), "", true},
		{"one more", "1", fails1("no-hmi", many(maxDiags+1)...), "", false},
		{"the gate's own finding is one more", "1", fails1("no-hmi", many(maxDiags)...), "plant.yaml", false},
		{"no JSON", "1", "oops", "", false},
		{"it passes", "0", clean, "", false},
	} {
		files := map[string]string{"check.json": c.json, "check.exit": c.exit}
		if c.file != "" {
			files[c.file] = "x"
		}
		g, exp := setup(t, map[string]map[string]string{"u": files})
		s := steps(gateAs(t, true, g, exp, []string{"units/u/x"}, "u"), store.StepCheck, "u")
		if s.Finished != c.want {
			t.Errorf("%s: finished %v, %d findings", c.what, s.Finished, len(s.Diagnostics))
		}
		if blocks := c.what == "complete, with an error that blocks"; blocks && s.OnlyRules() {
			t.Errorf("%s: a person could take it", c.what)
		}
	}
	g, exp := setup(t, map[string]map[string]string{"u": {"sleep": ""}})
	g.Timeout = 3e8
	if s := steps(gateAs(t, true, g, exp, []string{"units/u/x"}, "u"), store.StepCheck, "u"); s.Finished || !hasID([]store.GateStep{*s}, timeoutID) {
		t.Errorf("a run that was stopped: %+v", s)
	}
}

// That nobody looked at the screens is said however many errors there are: a person who
// takes the errors upon themselves has to know it.
func TestManyErrorsDontHideThatNoScreenWasLookedAt(t *testing.T) {
	for _, n := range []int{1, maxDiags - 1, maxDiags} {
		ids := make([]string, n)
		for i := range ids {
			ids[i] = aRule
		}
		body := strings.Replace(fails1("off", ids...), `"diagnostics":[`, `"diagnostics":[{"severity":"warning","id":"st/warning","message":"w"},`, 1)
		g, exp := setup(t, map[string]map[string]string{"u": {"check.json": body, "check.exit": "1"}})
		s := steps(gateAs(t, true, g, exp, []string{"units/u/x"}, "u"), store.StepCheck, "u")
		if !s.Finished || !s.OnlyRules() || len(s.Diagnostics) < n+2 {
			t.Fatalf("%d errors: finished %v, %d findings", n, s.Finished, len(s.Diagnostics))
		}
		if d := s.Diagnostics[n]; d.ID != ScreensNotChecked || d.Severity != store.SevWarning {
			t.Errorf("%d errors: behind them is %+v", n, d)
		}
		if cut := hasID([]store.GateStep{*s}, "cuttle/truncated"); cut != (n == maxDiags) {
			t.Errorf("%d errors: cut is %v", n, cut)
		}
	}
}

// An ID counts as naut gave it, and not as it is after what can't be shown is taken out.
func TestAnIDIsNotMadeIntoAnother(t *testing.T) {
	body := strings.Replace(fails1("no-hmi", aRule), `"plant/error"`, `"plant/\u0007error"`, 1)
	g, exp := setup(t, map[string]map[string]string{"u": {"check.json": body, "check.exit": "1"}})
	s := steps(gateAs(t, true, g, exp, []string{"units/u/x"}, "u"), store.StepCheck, "u")
	if !s.Finished || s.OnlyRules() || len(s.Diagnostics) != 1 || s.Diagnostics[0].ID != `"plant/\aerror"` {
		t.Errorf("%+v", s)
	}
}

func TestTheRequirementThatFailedIsNamed(t *testing.T) {
	const req = `{"type":"requirement","requirement":"R4.2","status":"failed","tests":1,"ran":1,"failed":1}` + "\n"
	g, exp := setup(t, map[string]map[string]string{"u": unitFiles(map[string]string{"u_test.yaml": "x", "test.json": failEv + req, "test.exit": "1"})})
	s := steps(gateAs(t, true, g, exp, []string{"units/u/x"}, "u"), store.StepTest, "u")
	if n := len(s.Diagnostics); n != 2 || s.Diagnostics[1].Message != "requirement R4.2: 1 failed" {
		t.Errorf("%+v", s.Diagnostics)
	}
}

func TestTestFinished(t *testing.T) {
	const req = `{"type":"requirement","requirement":"R1","status":"failed","tests":1,"ran":1,"failed":1}` + "\n"
	other := func(rest string) string { return `{"suite":"u_test.yaml","name":"s"` + rest + "}\n" }
	for _, c := range []struct {
		what, exit, json string
		want             bool
	}{
		{"a failed case", "1", passEv + failEv, true},
		{"a failed case and its requirement", "1", failEv + req, true},
		{"exit 0", "0", failEv, false},
		{"a crash after a failed case", "2", failEv, false},
		{"a skipped case too", "1", failEv + other(`,"passed":false,"status":"skipped"`), false},
		{"a case without a status too", "1", failEv + other(`,"passed":false`), false},
		{"one that failed and says it passed", "1", failEv + other(`,"passed":true,"status":"failed"`), false},
		{"one that failed and doesn't say whether it passed", "1", failEv + other(`,"status":"failed"`), false},
		{"only a requirement failed", "1", passEv + req, false},
		{"the output ends in the middle", "1", failEv + `{"suite":"u_te`, false},
		{"as many as the list holds", "1", strings.Repeat(failEv, maxFailed), true},
		{"one more", "1", strings.Repeat(failEv, maxFailed+1), false},
		{"all passed, exit 1", "1", passEv, false},
		{"it passes", "0", passEv, false},
	} {
		g, exp := setup(t, map[string]map[string]string{"u": unitFiles(map[string]string{"u_test.yaml": "x", "test.json": c.json, "test.exit": c.exit})})
		s := steps(gateAs(t, true, g, exp, []string{"units/u/x"}, "u"), store.StepTest, "u")
		if s.Finished != c.want {
			t.Errorf("%s: finished %v: %+v", c.what, s.Finished, s)
		}
	}
}

// A revert takes away the tests that the reverted change added, with their unit or
// without it. An agent could make a failing test pass that way; a revert's content is
// Cuttle's.
func TestARevertMayRemoveTests(t *testing.T) {
	for _, revert := range []bool{true, false} {
		// The unit stays, and has another suite or none.
		for _, files := range []map[string]string{nil, {"b_test.yaml": "x", "test.json": strings.Replace(passEv, "u_test", "b_test", 1)}} {
			g, exp := setup(t, map[string]map[string]string{"u": unitFiles(files)})
			st := gateAs(t, revert, g, exp, []string{"units/u/u_test.yaml"}, "u")
			if allOK(st) != revert || hasID(st, "cuttle/tests-removed") == revert {
				t.Errorf("revert %v, %d files: %+v", revert, len(files), st)
			}
		}
		// The unit goes.
		g, exp := setup(t, map[string]map[string]string{"b": unitFiles(nil)})
		st := gateAs(t, revert, g, exp, []string{"system.yaml", "units/a/main.st", "units/a/a_test.yaml"}, "a")
		if allOK(st) != revert || hasID(st, "cuttle/tests-removed") == revert {
			t.Errorf("revert %v, the unit goes: %+v", revert, st)
		}
	}
	// No more than that: a suite without a case, and a unit that is gone but still
	// assigned, fail as always.
	g, exp := setup(t, map[string]map[string]string{"u": unitFiles(map[string]string{"a_test.yaml": "", "u_test.yaml": "x", "test.json": passEv})})
	if st := gateAs(t, true, g, exp, []string{"units/u/a_test.yaml"}, "u"); allOK(st) || !hasID(st, "cuttle/suite-empty") {
		t.Errorf("a suite without a case: %+v", st)
	}
	g, exp = setup(t, nil)
	os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\ninstances: [{name: a}]\nassign: [{unit: gone, on: a}]\n"), 0o644)
	if st := gateAs(t, true, g, exp, []string{"units/gone/a_test.yaml"}, "gone"); allOK(st) || !hasID(st, "cuttle/unchecked") {
		t.Errorf("a unit that is still assigned: %+v", st)
	}
}

// The IDs of the system rules are the ones that the store's list names.
func TestSystemStepFinished(t *testing.T) {
	old := checkSystem
	defer func() { checkSystem = old }()
	for _, c := range []struct {
		ids                []string
		finished, override bool
	}{
		{[]string{system.IDRemote}, true, true},
		{[]string{system.IDRemoteMany}, true, true},
		{[]string{system.IDRemoteOther}, true, true},
		{[]string{system.IDImport}, true, false},
		{[]string{system.IDUnassigned}, true, false},
		{[]string{system.IDRemote, system.IDUnitMissing}, true, false},
		{nil, false, false},
	} {
		checkSystem = func(string, system.Change) (fs []system.Finding, err error) {
			for _, id := range c.ids {
				fs = append(fs, system.Finding{ID: id, Message: "m"})
			}
			return fs, nil
		}
		s, err := systemStep(t.TempDir(), system.Change{})
		if err != nil || s.Finished != c.finished || s.OnlyRules() != c.override {
			t.Errorf("%v: %+v, %v", c.ids, s, err)
		}
	}
	checkSystem = func(string, system.Change) ([]system.Finding, error) { panic("boom") }
	if s, _ := systemStep(t.TempDir(), system.Change{}); s.Finished || s.OK {
		t.Errorf("a panic: %+v", s)
	}
}

// A unit that the change adds and nobody is to run fails; one that was there before, and
// one that a revert brings back or leaves without its instance, pass.
func TestAnAddedUnitMustBeAssigned(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"a": unitFiles(nil), "b": unitFiles(nil)})
	os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\ninstances: [{name: x}]\nassign: [{unit: a, on: x}]\n"), 0o644)
	for _, c := range []struct {
		what   string
		added  []string
		revert bool
		ok     bool
	}{
		{"added", []string{"b"}, false, false},
		{"there before", nil, false, true},
		{"assigned", []string{"a"}, false, true},
		{"a revert", []string{"b"}, true, true},
	} {
		st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{"b"}, Changed: []string{"units/b/nautilus.yaml"}, Added: c.added, Revert: c.revert})
		if err != nil || allOK(st) != c.ok || hasID(st, system.IDUnassigned) == c.ok {
			t.Errorf("%s: %v %+v", c.what, err, st)
		}
	}
}

// A unit that the change adds must have a test case, and the finding says how. One that was
// there before, and one that a revert brings back, only gets the warning.
func TestAnAddedUnitMustHaveATest(t *testing.T) {
	none, hidden := unitFiles(nil), unitFiles(map[string]string{".hid/u_test.yaml": "x"})
	empty := unitFiles(map[string]string{"u_test.yaml": "tests: []", "test.exit": "1", "stderr": "u_test.yaml: no tests declared"})
	for _, c := range []struct {
		what   string
		files  map[string]string
		added  []string
		revert bool
		id     string
		sev    store.DiagSeverity
		told   bool
	}{
		{"added", none, []string{"a", "u"}, false, "cuttle/no-tests", store.SevError, true},
		{"added, a suite where naut doesn't look", hidden, []string{"u"}, false, "cuttle/no-tests", store.SevError, true},
		{"added, a suite without a case", empty, []string{"u"}, false, "cuttle/nothing-tested", store.SevError, true},
		{"added, with a case", unitFiles(map[string]string{"u_test.yaml": "x", "test.json": passEv}), []string{"u"}, false, "", "", false},
		{"there before", none, nil, false, "cuttle/no-tests", store.SevWarning, false},
		{"another one is added", none, []string{"a"}, false, "cuttle/no-tests", store.SevWarning, false},
		{"there before, a suite without a case", empty, nil, false, "cuttle/nothing-tested", store.SevError, false},
		{"a revert", none, []string{"u"}, true, "cuttle/no-tests", store.SevWarning, false},
		{"a revert, a suite without a case", empty, []string{"u"}, true, "cuttle/nothing-tested", store.SevError, false},
	} {
		g, exp := setup(t, map[string]map[string]string{"u": c.files})
		st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{"u"}, Changed: []string{"units/u/nautilus.yaml"}, Added: c.added, Revert: c.revert})
		if err != nil {
			t.Fatal(err)
		}
		ts := steps(st, store.StepTest, "u")
		if ts == nil || ts.OK != (c.sev != store.SevError) || ts.CanOverride() || (c.id == "") != (len(ts.Diagnostics) == 0) {
			t.Errorf("%s: %+v", c.what, st)
			continue
		}
		if c.id == "" {
			continue
		}
		if d := ts.Diagnostics[0]; d.ID != c.id || d.Severity != c.sev || strings.Contains(d.Message, "add a file <something>_test.yaml") != c.told {
			t.Errorf("%s: %+v", c.what, d)
		}
	}
}

// What the change marks to be kept and nothing keeps fails; what was so before, and what a
// revert brings back, only warns.
func TestAValueThatNothingKeeps(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"a": unitFiles(map[string]string{"nautilus.yaml": "name: a\ntags: [{ name: Mode, role: state, init: 1, retain: true }]\n"})})
	for _, c := range []struct {
		what   string
		was    map[string]system.Marks
		revert bool
		ok     bool
	}{
		{"brought", map[string]system.Marks{}, false, false},
		{"there before", map[string]system.Marks{"a": {Names: []string{"Mode"}}}, false, true},
		{"nobody knows what was before", nil, false, true},
		{"a revert", map[string]system.Marks{}, true, true},
	} {
		st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{"a"}, Changed: []string{"units/a/nautilus.yaml"}, Unkept: c.was, Revert: c.revert})
		if err != nil || allOK(st) != c.ok || !hasID(st, system.IDRetain) {
			t.Errorf("%s: %v %+v", c.what, err, st)
		}
	}
}

// A setpoint that nothing keeps warns when the change brings it, and is a quiet line when it was so before.
func TestASetpointThatNothingKeeps(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"a": unitFiles(map[string]string{"nautilus.yaml": "name: a\ntags: [{ name: SP, role: setpoint, init: 1 }]\n"})})
	for _, c := range []struct {
		what   string
		was    map[string]system.Marks
		revert bool
		sev    store.DiagSeverity
	}{
		{"brought", map[string]system.Marks{}, false, store.SevWarning},
		{"there before", map[string]system.Marks{"a": {Setpoints: []string{"SP"}}}, false, store.SevInfo},
		{"a revert", map[string]system.Marks{}, true, store.SevInfo},
	} {
		st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{"a"}, Changed: []string{"units/a/nautilus.yaml"}, Unkept: c.was, Revert: c.revert})
		var got []store.DiagSeverity
		for _, s := range st {
			for _, d := range s.Diagnostics {
				if d.ID == system.IDSetpoints {
					got = append(got, d.Severity)
				}
			}
		}
		if err != nil || !allOK(st) || len(got) != 1 || got[0] != c.sev {
			t.Errorf("%s: %v %v %+v", c.what, err, got, st)
		}
	}
}

// A look at a tree that isn't the change's: all that warns of a drawing, and no tests.
func TestALookRunsNoTests(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"u": {"check.json": rendered(`"done"`, ""), "u_test.yaml": "x", "test.json": failEv, "test.exit": "1", "hmi/x": "", "hmi.out": "built hmi/: 1 pages\n"}})
	st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{"u"}, Look: true})
	if err != nil {
		t.Fatal(err)
	}
	if steps(st, store.StepTest, "u") != nil || steps(st, store.StepCheck, "u") == nil || steps(st, store.StepHMIBuild, "u") == nil || steps(st, store.StepCuttleCheck, "") == nil {
		t.Errorf("%+v", st)
	}
}
