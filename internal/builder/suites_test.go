package builder

import (
	"reflect"
	"slices"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// The files that naut test takes as suites: any depth, no folder that starts with a dot.
func TestIsSuite(t *testing.T) {
	for p, want := range map[string]bool{
		"units/lift/lift_test.yaml": true, "units/lift/a/b/x_test.yaml": true, "units/lift/tests/x_test.yaml": true,
		"units/lift/.x_test.yaml": true, "units/lift/_test.yaml": true,
		"units/lift/.a/x_test.yaml": false, "units/lift/a/.b/x_test.yaml": false,
		"units/lift/x_test.yml": false, "units/lift/x_Test.yaml": false, "units/lift/x_test.yaml.bak": false,
		"x_test.yaml": false, "units/x_test.yaml": false, "docs/lift/x_test.yaml": false,
	} {
		if IsSuite(p) != want {
			t.Errorf("%s: %v", p, !want)
		}
	}
}

// A suite that main has raises the flag when it is changed or gone; a new one doesn't.
// Any file in a tests folder does.
func TestTestsChangedFlag(t *testing.T) {
	d := func(p string, c api.Change) api.FileDiff { return api.FileDiff{Path: p, Change: c} }
	const suite = "units/lift/lift_test.yaml"
	for _, c := range []struct {
		what  string
		diffs []api.FileDiff
		want  []string
	}{
		{"changed", []api.FileDiff{d(suite, api.Modified)}, []string{suite}},
		{"removed", []api.FileDiff{d(suite, api.Deleted)}, []string{suite}},
		{"renamed", []api.FileDiff{d(suite, api.Deleted), d("units/lift/b_test.yaml", api.Added)}, []string{suite}},
		{"new", []api.FileDiff{d(suite, api.Added)}, nil},
		{"new in tests/", []api.FileDiff{d("units/lift/tests/t.st", api.Added)}, []string{"units/lift/tests/t.st"}},
		{"no test", []api.FileDiff{d("units/lift/main.st", api.Modified), d("tests/x", api.Modified)}, nil},
	} {
		f := TestsChanged(c.diffs)
		if (f == nil) != (c.want == nil) || f != nil && (f.Kind != store.FlagTestsChanged || !reflect.DeepEqual(f.Paths, c.want)) {
			t.Errorf("%s: %+v", c.what, f)
		}
		fl := rebaseFlags(store.Request{}, pathsOf(c.diffs), c.diffs, nil, nil, nil, "", store.Round{Kind: store.RoundRebase}, pathsOf(c.diffs))
		if flagged(fl, store.FlagTestsChanged) != (c.want != nil) {
			t.Errorf("%s, rebased: %+v", c.what, fl)
		}
	}
	for p, want := range map[string]string{suite: "tests", "units/lift/hmi/x_test.yaml": "tests", "units/lift/tests/t.st": "tests",
		"units/lift/nautilus.yaml": "config", "units/lift/programs/a.st": "logic", "x_test.yaml": "system"} {
		if got := DiffKind(p); got != want {
			t.Errorf("%s: %s", p, got)
		}
	}
}

func TestAddedUnits(t *testing.T) {
	got := AddedUnits([]api.FileDiff{
		{Path: "units/new/nautilus.yaml", Change: api.Added}, {Path: "units/new/main.st", Change: api.Added},
		{Path: "units/old/nautilus.yaml", Change: api.Modified}, {Path: "units/old/b.st", Change: api.Added},
		{Path: "units/old/sub/nautilus.yaml", Change: api.Added}, {Path: "nautilus.yaml", Change: api.Added},
		{Path: "units/gone/nautilus.yaml", Change: api.Deleted}})
	if !slices.Equal(got, []string{"new"}) {
		t.Errorf("%v", got)
	}
}

// The gate is told what the change adds, the card has the flag, and the result names the
// unit that no instance runs.
func TestAChangeOfAUnitThatNobodyRuns(t *testing.T) {
	base, s := svcSetup(t, `mkdir -p units/spare && echo "name: spare" > units/spare/nautilus.yaml && echo x > units/spare/s_test.yaml`)
	e := withOrderGate(base)
	sys := liftElsewhere(t, "a")
	e.b.Instance, e.b.System = "a", func(string) (*system.System, error) { return sys, nil }
	id := e.create("a spare unit", "lift")
	e.step()
	e.want(id, store.Review)
	runs := e.gate.runs
	if len(runs) == 0 || !slices.Equal(runs[len(runs)-1].Added, []string{"spare"}) {
		t.Errorf("the gate: %+v", runs)
	}
	if flagged(e.get(id).Flags, store.FlagTestsChanged) {
		t.Errorf("a new suite: %+v", e.get(id).Flags)
	}
	e.ok(e.approve(id))
	e.one()
	if r := e.want(id, store.Applied); !slices.Equal(r.Apply.Unassigned, []string{"spare"}) || len(r.Apply.Elsewhere) != 0 {
		t.Errorf("%+v", r.Apply)
	}
	// With no unit at all the card still gets a list.
	if _, err := e.st.Update(id, func(r *store.Request) error { r.Apply.Units = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if d, err := s.Get(e.ctx, front, id); err != nil || d.Apply.Units == nil {
		t.Errorf("%v %+v", err, d.Apply)
	}
}

// A request that loosens a suite which main has is flagged after its first round.
func TestAChangedSuiteIsFlagged(t *testing.T) {
	base, _ := svcSetup(t, `mkdir -p units/lift && echo "# $(date +%s%N)" > units/lift/lift_test.yaml`)
	e := withOrderGate(base)
	for i, want := range []bool{false, true} { // it adds the suite, then changes it
		id := e.create("the suite", "lift")
		e.step()
		if r := e.want(id, store.Review); flagged(r.Flags, store.FlagTestsChanged) != want {
			t.Fatalf("request %d: %+v", i+1, r.Flags)
		}
		e.ok(e.approve(id))
		e.one()
		e.want(id, store.Applied)
	}
}
