package gate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

const passEv = `{"suite":"u_test.yaml","name":"a","line":1,"passed":true,"status":"passed"}` + "\n"
const failEv = `{"suite":"u_test.yaml","name":"b","line":5,"passed":false,"status":"failed"}` + "\n"

func steps(st []store.GateStep, name store.GateStepName, unit string) *store.GateStep {
	for i := range st {
		if st[i].Step == name && st[i].Unit == unit {
			return &st[i]
		}
	}
	return nil
}

func unitFiles(extra map[string]string) map[string]string {
	m := map[string]string{"check.json": clean}
	if _, has := extra["hmi.out"]; has { // it has a screen, and naut looked at it
		m["check.json"] = rendered(`"done"`, "")
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestNautTestPassFailAndFailOpenProbes(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		ok    bool
		id    string
	}{
		{"passes", map[string]string{"u_test.yaml": "x", "test.json": passEv}, true, ""},
		{"a failed case", map[string]string{"u_test.yaml": "x", "test.json": passEv + failEv, "test.exit": "1"}, false, "cuttle/test-failed"},
		{"a failed case with exit 0", map[string]string{"u_test.yaml": "x", "test.json": passEv + failEv}, false, "cuttle/test-failed"},
		{"skipped case", map[string]string{"u_test.yaml": "x", "test.json": passEv + `{"suite":"u_test.yaml","name":"s","status":"skipped"}` + "\n"}, false, "cuttle/test-failed"},
		{"passed true but status missing", map[string]string{"u_test.yaml": "x", "test.json": `{"suite":"u_test.yaml","name":"a","passed":true}` + "\n"}, false, "cuttle/test-failed"},
		{"status passed but passed missing", map[string]string{"u_test.yaml": "x", "test.json": `{"suite":"u_test.yaml","name":"a","status":"passed"}` + "\n"}, false, "cuttle/test-failed"},
		{"requirement lines after the cases", map[string]string{"u_test.yaml": "x", "test.json": passEv + `{"type":"requirement","requirement":"R1","status":"passed","tests":1,"ran":1,"failed":0}` + "\n"}, true, ""},
		{"a requirement line with failures", map[string]string{"u_test.yaml": "x", "test.json": passEv + `{"type":"requirement","requirement":"R1","status":"failed","tests":1,"ran":1,"failed":1}` + "\n"}, false, "cuttle/test-failed"},
		{"requirement lines only", map[string]string{"u_test.yaml": "x", "test.json": `{"type":"requirement","requirement":"R1","status":"passed","tests":1,"ran":1,"failed":0}` + "\n"}, false, "cuttle/nothing-tested"},
		{"all passed but exit 1", map[string]string{"u_test.yaml": "x", "test.json": passEv, "test.exit": "1"}, false, "cuttle/not-clean"},
		{"no output, suites exist", map[string]string{"u_test.yaml": "x"}, false, "cuttle/nothing-tested"},
		{"garbage output", map[string]string{"u_test.yaml": "x", "test.json": "panic: boom\n"}, false, "cuttle/no-json"},
		{"truncated line", map[string]string{"u_test.yaml": "x", "test.json": passEv + `{"suite":"u_te`}, false, "cuttle/no-json"},
		{"suite in a subdirectory", map[string]string{"sub/z_test.yaml": "x", "test.json": passEv}, true, ""},
		{"a hidden-directory suite is not a suite", map[string]string{".hid/z_test.yaml": "x"}, true, "cuttle/no-tests"},
		{"no suites at all", nil, true, "cuttle/no-tests"},
		{"timeout", map[string]string{"u_test.yaml": "x", "hang": ""}, false, "cuttle/timeout"},
	}
	for _, c := range cases {
		g, exp := setup(t, map[string]map[string]string{"u": unitFiles(c.files)})
		g.Timeout = 2e9
		if c.name == "timeout" {
			g.Timeout = 0
			g.Timeout = 1e9
		}
		st := runChanged(t, g, exp, []string{"units/u/x"}, "u")
		ts := steps(st, store.StepTest, "u")
		if ts == nil {
			t.Errorf("%s: no test step: %+v", c.name, st)
			continue
		}
		if ts.OK != c.ok {
			t.Errorf("%s: ok=%v %+v", c.name, ts.OK, ts)
		}
		if c.id != "" && !hasID([]store.GateStep{*ts}, c.id) {
			t.Errorf("%s: want %s: %+v", c.name, c.id, ts.Diagnostics)
		}
		if c.name == "no suites at all" && ts.Diagnostics[0].Severity != store.SevWarning {
			t.Errorf("no-tests must be a warning: %+v", ts)
		}
	}
}

func TestTestsRemovedOrRenamedFail(t *testing.T) {
	// Base had u_test.yaml; the change removed it (absent from the export),
	// other suites remain or not.
	for name, remain := range map[string]bool{"none left": false, "another remains": true} {
		files := unitFiles(nil)
		if remain {
			files["other_test.yaml"] = "x"
			files["test.json"] = `{"suite":"other_test.yaml","name":"a","passed":true,"status":"passed"}` + "\n"
		}
		g, exp := setup(t, map[string]map[string]string{"u": files})
		st := runChanged(t, g, exp, []string{"units/u/u_test.yaml"}, "u")
		ts := steps(st, store.StepTest, "u")
		if ts == nil || ts.OK || !hasID([]store.GateStep{*ts}, "cuttle/tests-removed") || allOK(st) {
			t.Errorf("%s: %+v", name, st)
		}
	}
	// A rename: old path missing, new path present.
	g, exp := setup(t, map[string]map[string]string{"u": unitFiles(map[string]string{"new_test.yaml": "x", "test.json": `{"suite":"new_test.yaml","name":"a","passed":true,"status":"passed"}` + "\n"})})
	st := runChanged(t, g, exp, []string{"units/u/old_test.yaml", "units/u/new_test.yaml"}, "u")
	if ts := steps(st, store.StepTest, "u"); ts == nil || ts.OK || !hasID(st, "cuttle/tests-removed") {
		t.Errorf("rename: %+v", st)
	}
	// Changing (not removing) a suite is fine, and a path under a dot dir is no suite.
	st = runChanged(t, g, exp, []string{"units/u/new_test.yaml", "units/u/.git/x_test.yaml"}, "u")
	if !allOK(st) {
		t.Errorf("a changed suite and a dot-dir path: %+v", st)
	}
}

// Delete a suite and put a directory of the same name in its place: Lstat
// succeeds, no suite is found, and the step must not pass.
func TestSuiteReplacedByADirectoryFails(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"u": unitFiles(map[string]string{"u_test.yaml/x": "y"})})
	st := runChanged(t, g, exp, []string{"units/u/u_test.yaml", "units/u/u_test.yaml/x"}, "u")
	if ts := steps(st, store.StepTest, "u"); ts == nil || ts.OK || !hasID(st, "cuttle/tests-removed") || allOK(st) {
		t.Fatalf("%+v", st)
	}
}

func TestChangedSuiteWithNoCasesFails(t *testing.T) {
	// The suite file exists and was changed, but naut reports no case from it.
	g, exp := setup(t, map[string]map[string]string{"u": unitFiles(map[string]string{
		"a_test.yaml": "tests: []", "b_test.yaml": "x",
		"test.json": `{"suite":"b_test.yaml","name":"a","passed":true,"status":"passed"}` + "\n"})})
	st := runChanged(t, g, exp, []string{"units/u/a_test.yaml"}, "u")
	if ts := steps(st, store.StepTest, "u"); ts == nil || ts.OK || !hasID(st, "cuttle/suite-empty") {
		t.Fatalf("%+v", st)
	}
	// An untouched empty suite is not this change's doing.
	if st := runChanged(t, g, exp, []string{"units/u/x.st"}, "u"); !allOK(st) {
		t.Fatalf("%+v", st)
	}
}

func TestHMIBuildStep(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		ok    bool
	}{
		{"builds", map[string]string{"hmi/x": "", "hmi.out": "warning: a.css:1: odd\nbuilt hmi/: 4 pages, 0 errors\n"}, true},
		{"exit 1", map[string]string{"hmi/x": "", "hmi.out": "naut hmi build: hmi/ didn't build:\n  p.svelte:1:17: Unexpected token\n", "hmi.exit": "1"}, false},
		{"exit 0 but prints no build", map[string]string{"hmi/x": "", "hmi.out": ""}, false},
		{"exit 0 prints a different thing", map[string]string{"hmi/x": "", "hmi.out": "nothing to build\n"}, false},
		{"mimic only", map[string]string{"p.mimic.json": "{}", "hmi.out": "built hmi/: 1 pages\n"}, true},
		{"no screen: no step", map[string]string{}, true},
	}
	for _, c := range cases {
		g, exp := setup(t, map[string]map[string]string{"u": unitFiles(c.files)})
		st := runChanged(t, g, exp, []string{"units/u/x"}, "u")
		hs := steps(st, store.StepHMIBuild, "u")
		if c.name == "no screen: no step" {
			if hs != nil {
				t.Errorf("%s: %+v", c.name, hs)
			}
			continue
		}
		if hs == nil || hs.OK != c.ok {
			t.Errorf("%s: %+v", c.name, st)
		}
		if c.name == "builds" && (len(hs.Diagnostics) != 2 || hs.Diagnostics[0].Severity != store.SevWarning) {
			t.Errorf("warning line: %+v", hs.Diagnostics)
		}
	}
}

// A unit that doesn't compile has nothing to test or build. That is said, and is no pass.
func TestTestAndBuildAreSaidNotToRunWhenItDoesntCompile(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"u": {"check.json": dirty, "check.exit": "1", "u_test.yaml": "x", "hmi/x": ""}})
	st := runChanged(t, g, exp, []string{"units/u/x"}, "u")
	for _, n := range []store.GateStepName{store.StepTest, store.StepHMIBuild} {
		s := steps(st, n, "u")
		if s == nil || s.OK || s.Finished || s.OnlyRules() || len(s.Diagnostics) != 1 || s.Diagnostics[0].ID != skippedID || !strings.Contains(s.Diagnostics[0].Message, "NOT run") {
			t.Errorf("%s: %+v", n, s)
		}
	}
	g, exp = setup(t, map[string]map[string]string{"u": {"check.json": dirty, "check.exit": "1"}})
	if st := runChanged(t, g, exp, []string{"units/u/x"}, "u"); steps(st, store.StepHMIBuild, "u") != nil {
		t.Errorf("a step for a unit without a screen: %+v", st)
	}
}

func TestSystemStepFailsTheGate(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"u": unitFiles(nil)})
	os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\ninstances: [{name: a}]\nassign: [{unit: u, on: a},{unit: ghost, on: a}]\n"), 0o644)
	st := runChanged(t, g, exp, []string{"system.yaml"})
	cs := steps(st, store.StepCuttleCheck, "")
	if cs == nil || cs.OK || allOK(st) || !strings.Contains(cs.Diagnostics[0].Message, "ghost") {
		t.Fatalf("%+v", st)
	}
	// A unit added and assigned passes, with every touched unit passing.
	os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\ninstances: [{name: a}]\nassign: [{unit: u, on: a}]\n"), 0o644)
	if st := runChanged(t, g, exp, []string{"system.yaml", "units/u/main.st"}, "u"); !allOK(st) {
		t.Fatalf("%+v", st)
	}
	// An unassigned-but-present unit's removal is not passable by deleting only part of it.
	if st := runChanged(t, g, exp, []string{"units/u/main.st"}, "u"); !allOK(st) {
		t.Fatalf("%+v", st)
	}
}

// Any deleted or renamed-away suite file fails, whatever else the change
// touches (a rename, unit b already present, a pure removal). A removed unit
// with no suite still passes.
func TestDeletedSuiteAlwaysFails(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"b": unitFiles(nil)}) // b is present, no suite, assigned
	os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\ninstances: [{name: a}]\nassign: [{unit: b, on: a}]\n"), 0o644)
	for name, c := range map[string]struct {
		changed []string
		units   []string
	}{
		"rename, b added in the same change": {[]string{"system.yaml", "units/a/main.st", "units/a/a_test.yaml", "units/b/main.st"}, []string{"a", "b"}},
		"b already present and untouched":    {[]string{"system.yaml", "units/a/main.st", "units/a/a_test.yaml"}, []string{"a"}},
		"pure removal":                       {[]string{"units/a/main.st", "units/a/a_test.yaml"}, []string{"a"}},
		"suite in a subdirectory":            {[]string{"units/a/t/x_test.yaml"}, []string{"a"}},
		"dot-prefixed suite file":            {[]string{"units/a/.hidden_test.yaml"}, []string{"a"}},
		"dot file in a subdirectory":         {[]string{"units/a/t/.hidden_test.yaml"}, []string{"a"}},
	} {
		st := runChanged(t, g, exp, c.changed, c.units...)
		if allOK(st) || !hasID(st, "cuttle/tests-removed") {
			t.Errorf("%s: %+v", name, st)
		}
	}
	// A removed unit without any suite passes.
	st := runChanged(t, g, exp, []string{"system.yaml", "units/a/main.st"}, "a")
	if !allOK(st) {
		t.Fatalf("a unit removed without tests: %+v", st)
	}
	// A path under a dot directory is no suite.
	if st := runChanged(t, g, exp, []string{"units/a/.x/y_test.yaml"}, "a"); !allOK(st) {
		t.Fatalf("%+v", st)
	}
}

func TestHMIDetection(t *testing.T) {
	cases := map[string]map[string]string{
		"server.hmi elsewhere": {"nautilus.yaml": "server: {hmi: ui/build}\n", "hmi.out": "built x\n"},
		"plant.yaml":           {"plant.yaml": "x", "hmi.out": "built x\n"},
		"nested mimic":         {"screens/p.mimic.json": "{}", "hmi.out": "built x\n"},
		"deeply nested mimic":  {"a/b/c/p.mimic.json": "{}", "hmi.out": "built x\n"},
		"manifest unparsable":  {"nautilus.yaml": "a: [\n", "hmi.out": "built x\n"},
	}
	for name, files := range cases {
		g, exp := setup(t, map[string]map[string]string{"u": unitFiles(files)})
		st := runChanged(t, g, exp, []string{"units/u/x"}, "u")
		if steps(st, store.StepHMIBuild, "u") == nil {
			t.Errorf("%s: no hmi step", name)
		}
	}
	// A mimic where naut doesn't look for one is not a screen of the unit.
	for _, dir := range []string{".x", "node_modules/a", "build", "a/dist", "sub"} {
		g, exp := setup(t, map[string]map[string]string{"u": unitFiles(map[string]string{dir + "/p.mimic.json": "{}", "sub/nautilus.yaml": "name: sub\n"})})
		if st := runChanged(t, g, exp, []string{"units/u/x"}, "u"); !allOK(st) || steps(st, store.StepHMIBuild, "u") != nil {
			t.Errorf("a mimic in %s counts as a screen: %+v", dir, st)
		}
	}
	// No server.hmi, no hmi dir: no step.
	g, exp := setup(t, map[string]map[string]string{"u": unitFiles(map[string]string{"nautilus.yaml": "name: u\nserver: {addr: 'localhost:1'}\n"})})
	if st := runChanged(t, g, exp, []string{"units/u/x"}, "u"); steps(st, store.StepHMIBuild, "u") != nil {
		t.Errorf("a step for a unit without a screen")
	}
}

func TestHMIBuildsAfterFailedTest(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"u": unitFiles(map[string]string{"u_test.yaml": "x", "test.json": failEv, "test.exit": "1", "hmi/x": "", "hmi.out": "built x\n"})})
	st := runChanged(t, g, exp, []string{"units/u/x"}, "u")
	hs := steps(st, store.StepHMIBuild, "u")
	if hs == nil || !hs.OK || allOK(st) {
		t.Fatalf("%+v", st)
	}
}

// A system.yaml change checks every assigned unit that exists, not only the
// touched ones.
func TestSystemYamlChangeChecksEveryAssignedUnit(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"a": unitFiles(nil), "b": {"check.json": dirty, "check.exit": "1"}})
	st := runChanged(t, g, exp, []string{"system.yaml"})
	if steps(st, store.StepCheck, "a") == nil || steps(st, store.StepCheck, "b") == nil || allOK(st) {
		t.Fatalf("%+v", st)
	}
	// Without system.yaml in the change, untouched units are left alone.
	st = runChanged(t, g, exp, []string{"units/a/x.st"}, "a")
	if steps(st, store.StepCheck, "b") != nil || !allOK(st) {
		t.Fatalf("%+v", st)
	}
}

func TestCheckPanicIsAFailingFinding(t *testing.T) {
	old := checkSystem
	checkSystem = func(string, system.Change) ([]system.Finding, error) { panic("boom") }
	defer func() { checkSystem = old }()
	g, exp := setup(t, map[string]map[string]string{"u": unitFiles(nil)})
	st := runChanged(t, g, exp, []string{"units/u/x"}, "u")
	cs := steps(st, store.StepCuttleCheck, "")
	if cs == nil || cs.OK || !hasID(st, "cuttle/check-panic") {
		t.Fatalf("%+v", st)
	}
}

// A panic while the gate reads agent files outside cuttle check (the
// assignment read in Run) is a failing verdict too.
func TestPanicInRunIsAFailingVerdict(t *testing.T) {
	old := assignedUnits
	assignedUnits = func(string) (map[string]bool, error) { panic("boom") }
	defer func() { assignedUnits = old }()
	g, exp := setup(t, map[string]map[string]string{"u": unitFiles(nil)})
	st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{"u"}, Changed: []string{"units/u/x"}})
	if err != nil || allOK(st) || !hasID(st, "cuttle/check-panic") {
		t.Fatalf("%v %+v", err, st)
	}
}

// A warning from cuttle check shows as a warning and does not fail the step.
func TestCheckWarningDoesNotFail(t *testing.T) {
	old := checkSystem
	checkSystem = func(string, system.Change) ([]system.Finding, error) {
		return []system.Finding{{Warning: true, Unit: "u", File: "units/u/nautilus.yaml", ID: system.IDUnownedInput, Message: "x"}}, nil
	}
	defer func() { checkSystem = old }()
	g, exp := setup(t, map[string]map[string]string{"u": unitFiles(nil)})
	st := runChanged(t, g, exp, []string{"units/u/x"}, "u")
	cs := steps(st, store.StepCuttleCheck, "")
	if cs == nil || !cs.OK || len(cs.Diagnostics) != 1 || cs.Diagnostics[0].Severity != store.SevWarning {
		t.Fatalf("%+v", cs)
	}
}

// cuttle check stops at a system.yaml that it can't read, and says what it didn't look at.
func TestABadSystemFileSaysWhatWasNotChecked(t *testing.T) {
	for _, revert := range []bool{false, true} {
		g, exp := setup(t, map[string]map[string]string{"u": unitFiles(nil)})
		os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: [1]\n"), 0o644)
		s := steps(gateAs(t, revert, g, exp, []string{"units/u/x"}, "u"), store.StepCuttleCheck, "")
		if s == nil || s.OK || hasID([]store.GateStep{*s}, skippedID) == revert {
			t.Errorf("revert %v: %+v", revert, s)
		}
	}
}
