package store

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// nautIDsAt is the Nautilus commit that testdata/naut-check-ids.golden was copied from.
const nautIDsAt = "ed51cd7f62e449d0d7d7c600dfa332eca7b3ad85"

// Every ID of naut's is in one of the two lists, and in one only. With a new naut, copy
// its cmd/naut/testdata/check-ids.golden here, and decide for each new ID.
func TestEveryNautIDIsDecided(t *testing.T) {
	pin, err := os.ReadFile("../../overlay/diagram/NAUTILUS_PIN")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pin), "\ncommit="+nautIDsAt+"\n") {
		t.Errorf("Nautilus is pinned at another commit than %s, where the copy of its check IDs is from", nautIDsAt)
	}
	golden, err := os.ReadFile("testdata/naut-check-ids.golden")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Fields(string(golden))
	slices.Sort(want)
	want = slices.Compact(want) // naut's own list has one twice
	got := slices.Concat(nautRules, nautBuild)
	slices.Sort(got)
	if len(want) < 150 || !slices.Equal(got, want) {
		for _, id := range want {
			if !slices.Contains(got, id) {
				t.Errorf("%s is in neither list", id)
			}
		}
		t.Errorf("the lists have %d IDs, naut has %d", len(got), len(want))
	}
}

func TestCanOverride(t *testing.T) {
	e := func(ids ...string) (ds []Diagnostic) {
		for _, id := range ids {
			ds = append(ds, Diagnostic{Severity: SevError, ID: id, Message: "m"})
		}
		return ds
	}
	const rule = "plant/error"
	type c struct {
		what string
		step GateStep
		want bool
	}
	cases := []c{
		{"a rule", GateStep{Step: StepCheck, Finished: true, Diagnostics: e(rule)}, true},
		{"two rules", GateStep{Step: StepCheck, Finished: true, Diagnostics: e(rule, "channels/undeclared")}, true},
		{"it passed", GateStep{Step: StepCheck, OK: true, Finished: true, Diagnostics: e(rule)}, false},
		{"it didn't finish", GateStep{Step: StepCheck, Diagnostics: e(rule)}, false},
		{"no finding", GateStep{Step: StepCheck, Finished: true}, false},
		{"one blocked among many", GateStep{Step: StepCheck, Finished: true, Diagnostics: e(rule, "st/compile", rule)}, false},
		{"an unknown one", GateStep{Step: StepCheck, Finished: true, Diagnostics: e(rule, "driver/new")}, false},
		{"one without an ID", GateStep{Step: StepCheck, Finished: true, Diagnostics: e("")}, false},
		{"a warning of any kind beside it", GateStep{Step: StepCheck, Finished: true,
			Diagnostics: append(e(rule), Diagnostic{Severity: SevWarning, ID: "st/warning"}, Diagnostic{Severity: SevInfo, ID: "x"})}, true},
		{"warnings alone", GateStep{Step: StepCheck, Finished: true, Diagnostics: []Diagnostic{{Severity: SevWarning, ID: rule}}}, false},
		{"a severity nobody knows", GateStep{Step: StepCheck, Finished: true, Diagnostics: append(e(rule), Diagnostic{Severity: "fatal", ID: "x"})}, false},
		{"a rule of another step", GateStep{Step: StepTest, Finished: true, Diagnostics: e(rule)}, false},
		{"a step nobody knows", GateStep{Step: "new", Finished: true, Diagnostics: e(rule)}, false},
	}
	add := func(step GateStepName, want bool, ids ...string) {
		for _, id := range ids {
			cases = append(cases, c{string(step) + " " + id, GateStep{Step: step, Finished: true, Diagnostics: e(id)}, want})
		}
	}
	add(StepCheck, true, nautRules...)
	add(StepCheck, false, nautBuild...)
	// The four after which naut check stops, and those before which it never got to the manifest.
	add(StepCheck, false, "tags/invalid", "project/global-instance-gap", "alarms/invalid", "scenes/invalid",
		"driver/binding-case", "tags/read-undeclared", "tags/output-untyped",
		"st/compile", "st/library-error", "st/external-write", "st/library-write", "logix/pragma", "manifest/load", "IO001")
	add(StepCheck, false, "cuttle/no-json", "cuttle/nothing-checked", "cuttle/not-clean", "cuttle/timeout", "cuttle/output-too-large",
		"cuttle/screens", "cuttle/unchecked", "cuttle/bad-unit-name", "cuttle/unit-not-a-directory")
	add(StepTest, true, "cuttle/test-failed")
	add(StepTest, false, "cuttle/tests-removed", "cuttle/nothing-tested", "cuttle/suite-empty", "cuttle/no-json", "cuttle/not-clean",
		"cuttle/timeout", "cuttle/output-too-large")
	add(StepCuttleCheck, true, "cuttle/remote-unresolved", "cuttle/remote-ambiguous", "cuttle/remote-unsupported")
	add(StepCuttleCheck, false, "cuttle/import-manifest", "cuttle/system-schema", "cuttle/runner-labels", "cuttle/unit-missing",
		"cuttle/unit-manifest", "cuttle/sim-absolute-path", "cuttle/sim-driver", "cuttle/check-panic", "cuttle/truncated")
	add(StepHMIBuild, false, "naut/hmi-build", "cuttle/not-clean", "cuttle/test-failed", rule)
	add(StepScreens, false, "hmi/render-error", "cuttle/test-failed", rule)
	for _, x := range cases {
		if got := x.step.CanOverride(); got != x.want {
			t.Errorf("%s: %v", x.what, got)
		}
	}
}
