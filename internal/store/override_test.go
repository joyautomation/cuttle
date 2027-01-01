package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// Every ID of naut's is in one of the two lists, and in one only. With a new naut, copy
// its cmd/naut/testdata/check-ids.golden here, and decide for each new ID.
func TestEveryNautIDIsDecided(t *testing.T) {
	pin, err := os.ReadFile("../../overlay/diagram/NAUTILUS_PIN")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pin), "\ncommit="+NautPin+"\n") {
		t.Errorf("Nautilus is pinned at another commit than %s, which the lists of its check IDs are for", NautPin)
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

// What a person can take upon themselves, once more and by hand: moving an ID from one
// list to the other is a decision about safety, and has to be made here too.
func TestTheRulesOfNautCheckAreThese(t *testing.T) {
	want := []string{
		"IO021", "REQ002", "REQ003", "REQ004", "REQ007",
		"alarms/contact", "cameras/error", "channels/undeclared", "checkout/error",
		"mimics/error", "plant/error", "scenes/error", "substitutes/error",
	}
	got := slices.Clone(nautRules)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the rules are\n%q, want\n%q", got, want)
	}
}

// All that can be overridden, by step, written out once more by hand. An ID more in the
// map lets a person approve what nobody could before: it has to be meant, in two places.
func TestWhatCanBeOverriddenIsThis(t *testing.T) {
	want := map[GateStepName][]string{
		StepCheck: {
			"IO021", "REQ002", "REQ003", "REQ004", "REQ007",
			"alarms/contact", "cameras/error", "channels/undeclared", "checkout/error",
			"mimics/error", "plant/error", "scenes/error", "substitutes/error",
		},
		StepTest:        {"cuttle/test-failed"},
		StepCuttleCheck: {"cuttle/remote-ambiguous", "cuttle/remote-unresolved", "cuttle/remote-unsupported"},
	}
	got := map[GateStepName][]string{}
	for step, ids := range overridable {
		got[step] = []string{}
		for id, can := range ids {
			if can {
				got[step] = append(got[step], id)
			}
		}
		slices.Sort(got[step])
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("what can be overridden is\n%q, want\n%q", got, want)
	}
}

// sameIDs says how naut's own list, in its source at src, differs from the copy here.
func sameIDs(src string) error {
	theirs, err := os.ReadFile(filepath.Join(src, "cmd", "naut", "testdata", "check-ids.golden"))
	if err != nil {
		return err
	}
	ours, err := os.ReadFile("testdata/naut-check-ids.golden")
	if err != nil {
		return err
	}
	if !bytes.Equal(ours, theirs) {
		return errors.New("testdata/naut-check-ids.golden isn't the pinned naut's cmd/naut/testdata/check-ids.golden: copy it, and decide for each new ID")
	}
	return nil
}

func TestTheCopyOfNautsIDsIsThePins(t *testing.T) {
	ours, err := os.ReadFile("testdata/naut-check-ids.golden")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what string
		list []byte
		same bool
	}{
		{"the same", ours, true},
		{"one more", append(slices.Clone(ours), "driver/new\n"...), false},
		{"none", nil, false},
	} {
		src := t.TempDir()
		if c.list != nil {
			dir := filepath.Join(src, "cmd", "naut", "testdata")
			os.MkdirAll(dir, 0o755)
			os.WriteFile(filepath.Join(dir, "check-ids.golden"), c.list, 0o644)
		}
		if err := sameIDs(src); (err == nil) != c.same {
			t.Errorf("%s: %v", c.what, err)
		}
	}
	src := os.Getenv("CUTTLE_TEST_NAUT_SRC")
	if src == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT_SRC is not set")
		}
		t.Skip("set CUTTLE_TEST_NAUT_SRC to the Nautilus source at the pinned commit")
	}
	if err := sameIDs(src); err != nil {
		t.Error(err)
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
	add(StepTest, false, "cuttle/tests-removed", "cuttle/no-tests", "cuttle/nothing-tested", "cuttle/suite-empty", "cuttle/no-json", "cuttle/not-clean",
		"cuttle/timeout", "cuttle/output-too-large")
	add(StepCuttleCheck, true, "cuttle/remote-unresolved", "cuttle/remote-ambiguous", "cuttle/remote-unsupported")
	add(StepCuttleCheck, false, "cuttle/import-manifest", "cuttle/system-schema", "cuttle/runner-labels", "cuttle/unit-missing",
		"cuttle/unit-manifest", "cuttle/sim-absolute-path", "cuttle/sim-driver", "cuttle/check-panic", "cuttle/truncated")
	add(StepHMIBuild, false, "naut/hmi-build", "cuttle/not-clean", "cuttle/test-failed", rule)
	add(StepScreens, false, "hmi/render-error", "cuttle/test-failed", rule)
	for _, x := range cases {
		if got := x.step.OnlyRules(); got != x.want {
			t.Errorf("%s: only rules: %v", x.what, got)
		}
		for naut, right := range map[string]bool{NautPin: true, "": false, NautPin[:12]: false, strings.Repeat("a", 40): false,
			"ed51cd7f62e449d0d7d7c600dfa332eca7b3ad85": false, "f036cbe3c49b917cb57e6a221758a4e9dcb4859e": false,
			"4138e8e9796b6553a2780e93790edea8f14b848c": false} { // pins before this one
			x.step.Naut = naut
			if got := x.step.CanOverride(); got != (x.want && right) {
				t.Errorf("%s, by naut %q: %v", x.what, naut, got)
			}
		}
	}
}

// failed is a revert in review with one failed step, of a rule.
func failed(more ...GateStep) *Request {
	gate := append([]GateStep{{Unit: "lift", Step: StepCheck, Finished: true, Naut: NautPin, ReqIDs: []string{},
		Diagnostics: []Diagnostic{{Severity: SevError, ID: "plant/error", Message: "m"}, {Severity: SevWarning, ID: "st/warning"}}}}, more...)
	return &Request{ID: "r-2", RevertOf: "r-1", State: Review, Rounds: []Round{{N: 1, Commit: "c", Tree: "t", Gate: gate}}}
}

func TestOverrideSaysWhatFailedAndWhyNot(t *testing.T) {
	bad := func(step GateStepName, unit, id string, finished bool) GateStep {
		return GateStep{Unit: unit, Step: step, Finished: finished, Naut: NautPin, Diagnostics: []Diagnostic{{Severity: SevError, ID: id}}}
	}
	other := bad(StepTest, "lift", "cuttle/test-failed", true)
	other.Naut = ""
	for _, c := range []struct {
		what string
		more []GateStep
		why  string // a part of it, "" when it can be overridden
	}{
		{"a rule", nil, ""},
		{"with one that passed", []GateStep{{Step: StepTest, OK: true}}, ""},
		{"with tests and the system", []GateStep{bad(StepTest, "lift", "cuttle/test-failed", true), bad(StepCuttleCheck, "", "cuttle/remote-unresolved", true)}, ""},
		{"with a failed build", []GateStep{bad(StepHMIBuild, "lift", "naut/hmi-build", false)}, "the build of the screens of lift failed"},
		{"with a compile error", []GateStep{bad(StepCheck, "rig", "st/compile", true)}, "naut check of rig failed with an error that nobody can take upon themselves (st/compile)"},
		{"with a rule that the older version didn't know", []GateStep{{Unit: "rig", Step: StepCheck, Finished: true, Naut: NautPin, ReqIDs: []string{},
			Diagnostics: []Diagnostic{{Severity: SevError, ID: "retain/no-store", File: "units/rig/nautilus.yaml"}}}}, "(retain/no-store in units/rig/nautilus.yaml). File a change"},
		{"with tests that broke off", []GateStep{bad(StepTest, "lift", "cuttle/test-failed", false)}, "the tests of lift gave no whole result"},
		{"with another naut", []GateStep{other}, "Build naut from Nautilus " + NautPin[:12] + " in a clean clone"},
	} {
		r := failed(c.more...)
		o, why := r.Override()
		if (c.why == "") != (why == "") || !strings.Contains(why, c.why) || (o != nil) != (c.why == "") {
			t.Errorf("%s: %+v, %q", c.what, o, why)
		}
		if o != nil && (o.Hash != r.Latest().GateHash() || o.Failed[0] != (FailedStep{"lift", StepCheck, 1})) {
			t.Errorf("%s: %+v", c.what, o)
		}
		r.RevertOf = ""
		if o, why := r.Override(); o != nil || why != "" {
			t.Errorf("%s, no revert: %+v, %q", c.what, o, why)
		}
	}
	r := failed()
	r.Latest().Gate = []GateStep{{Step: StepCheck, OK: true}}
	if o, why := r.Override(); o != nil || why != "" {
		t.Errorf("checks that passed: %+v, %q", o, why)
	}
}

// An approval of failed checks is of one result, and says so.
func TestApproveAlthoughChecksFailed(t *testing.T) {
	at := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	seen := failed().Latest().GateHash()
	for _, c := range []struct {
		what   string
		change func(*Request)
		hash   string
		stale  bool
		ok     bool
	}{
		{"as it was seen", func(*Request) {}, seen, false, true},
		{"without a word", func(*Request) {}, "", false, false},
		{"with another hash", func(*Request) {}, strings.Repeat("0", 64), true, false},
		{"another round", func(r *Request) { r.Latest().N = 2 }, seen, true, false},
		{"another commit", func(r *Request) { r.Latest().Commit = "c2" }, seen, true, false},
		{"one more warning", func(r *Request) {
			s := &r.Latest().Gate[0]
			s.Diagnostics = append(s.Diagnostics, Diagnostic{Severity: SevWarning, ID: "x"})
		}, seen, true, false},
		{"other words", func(r *Request) { r.Latest().Gate[0].Diagnostics[0].Message = "n" }, seen, true, false},
		{"it passes now", func(r *Request) { r.Latest().Gate = []GateStep{{Step: StepCheck, OK: true}} }, seen, true, false},
		{"it can't be overridden now", func(r *Request) { r.Latest().Gate[0].Naut = "" }, seen, false, false},
		{"no revert", func(r *Request) { r.RevertOf = "" }, seen, false, false},
		{"it changes nothing", func(r *Request) { r.Flags = []Flag{{Kind: FlagNoChange}} }, seen, false, false},
	} {
		r := failed()
		c.change(r)
		l := r.Latest()
		err := Approval("ana", at, l.N, l.Commit, l.Tree, c.hash)(r)
		var stale *StaleError
		if (err == nil) != c.ok || errors.As(err, &stale) != c.stale || (r.Decision != nil) != c.ok || r.GateHolds() != (c.ok || c.what == "it passes now") {
			t.Errorf("%s: %v, %+v, holds %v", c.what, err, r.Decision, r.GateHolds())
		}
		if c.ok && (r.Decision.Overrode == nil || r.Decision.Overrode.Hash != seen || len(r.Decision.Overrode.Failed) != 1) {
			t.Errorf("%s: %+v", c.what, r.Decision.Overrode)
		}
	}

	// It holds for that result only, also through the store's JSON.
	r := failed()
	if err := Approval("ana", at, 1, "c", "t", seen)(r); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	var back Request
	if err := json.Unmarshal(b, &back); err != nil || !back.GateHolds() {
		t.Errorf("read again: %v, %+v", err, back.Decision)
	}
	r.Latest().Gate[0].Diagnostics[0].Message = "n"
	if r.GateHolds() {
		t.Error("another result holds")
	}
	// The lists are asked again: a result that nobody could approve now doesn't hold,
	// although the approval names it.
	r = failed()
	r.Latest().Gate[0].Naut = ""
	r.Decision = &Decision{Kind: Approve, Overrode: &Overrode{Hash: r.Latest().GateHash()}}
	if r.GateHolds() {
		t.Error("a result that can't be overridden any more holds")
	}
	r.Latest().Gate = nil
	if r.GateHolds() {
		t.Error("no result holds")
	}

	// An approval of checks that passed is written as it always was.
	r = failed()
	r.Latest().Gate = []GateStep{{Step: StepCheck, OK: true, ReqIDs: []string{}, Diagnostics: []Diagnostic{}}}
	if err := Approval("ana", at, 1, "c", "t", "")(r); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(struct {
		D *Decision
		G []GateStep
	}{r.Decision, r.Latest().Gate})
	if string(b) != `{"D":{"kind":"approve","by":"ana","at":"2026-12-23T14:00:00Z","round":1,"commit":"c","tree":"t"},"G":[{"unit":"","step":"check","ok":true,"req_ids":[],"diagnostics":[]}]}` {
		t.Errorf("%s", b)
	}
}

// A step that wasn't run is one that didn't pass: nothing lands with it, and nobody can take
// it upon themselves, whatever else passed.
func TestAStepThatWasNotRunNeverHolds(t *testing.T) {
	for _, step := range []GateStepName{StepCheck, StepTest, StepHMIBuild, StepScreens, StepCuttleCheck} {
		for _, finished := range []bool{false, true} {
			s := GateStep{Unit: "lift", Step: step, Naut: NautPin, Finished: finished, Diagnostics: []Diagnostic{{Severity: SevInfo, ID: "cuttle/skipped", Message: "NOT run"}}}
			for _, revertOf := range []string{"", "r-20261209-0001"} {
				r := &Request{State: Review, Rounds: []Round{{N: 1, Commit: "c", Tree: "t", Gate: []GateStep{{Unit: "lift", Step: StepCheck, OK: true}, s}}}}
				if revertOf != "" {
					r.RevertOf = Reverts(revertOf)
				}
				o, _ := r.Override()
				if r.GateHolds() || o != nil || s.CanOverride() || s.OnlyRules() {
					t.Errorf("%s, finished %v, revert of %q: holds %v, override %+v", step, finished, revertOf, r.GateHolds(), o)
				}
			}
		}
	}
}
