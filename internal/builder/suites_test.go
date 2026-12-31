package builder

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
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
		fl := rebaseFlags(store.Request{}, pathsOf(c.diffs), c.diffs, nil, nil, nil, "", nil, store.Round{Kind: store.RoundRebase}, pathsOf(c.diffs))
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

// onlyPump applies as the real one does: a unit that no instance runs is none of its units.
func onlyPump(q contract.ApplyRequest) (contract.ApplyResult, error) {
	return contract.ApplyResult{Commit: q.Commit, OK: true, Units: []contract.UnitApply{{Unit: "pump", Action: contract.ActionNone, OK: true, Commit: q.Commit}}}, nil
}

// The gate is told what the change adds, the card has the flag, and the result names the
// unit that no instance runs.
func TestAChangeOfAUnitThatNobodyRuns(t *testing.T) {
	base, s := svcSetup(t, `mkdir -p units/spare && echo "name: spare" > units/spare/nautilus.yaml && echo x > units/spare/s_test.yaml`)
	e := withOrderGate(base)
	sys := liftElsewhere(t, "a")
	e.b.Instance, e.b.System = "a", func(string) (*system.System, error) { return sys, nil }
	e.b.Applier = applyFunc(onlyPump)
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
	if r := e.get(id); r.Shown() != store.Merged || !r.Apply.NoneHere {
		t.Errorf("shown %s: %+v", r.Shown(), r.Apply)
	}
	if d, err := s.Get(e.ctx, front, id); err != nil || d.State != store.Merged {
		t.Errorf("the card: %v %s", err, d.State)
	}
	if l, err := s.List(e.ctx, front, api.ListQuery{Limit: 10}); err != nil || len(l.Requests) != 1 || l.Requests[0].State != store.Merged {
		t.Errorf("the list: %v %+v", err, l.Requests)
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

// A unit that the change takes off its instance is named as long as the repo has it, whatever
// else of it changed; one that goes with its files is not.
func TestAUnitTakenOffItsInstance(t *testing.T) {
	const mf, extra = "units/spare/nautilus.yaml", "units/spare/extra.st"
	parse := func(assign string) *system.System {
		s, err := system.Parse([]byte("version: 1\ninstances: [{name: a}]\nassign: [" + assign + "]\n"))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	with, without := parse("{unit: lift, on: a}, {unit: spare, on: a}"), parse("{unit: lift, on: a}")
	for what, c := range map[string]struct {
		gone []string
		want []string
	}{
		"only system.yaml changed":   {nil, []string{"spare"}},
		"and one file of it is gone": {[]string{extra}, []string{"spare"}},
		"and all of it is gone":      {[]string{extra, mf}, nil},
	} {
		base, _ := svcSetup(t, editLift)
		e := withOrderGate(base)
		e.b.Instance, e.b.System = "a", func(string) (*system.System, error) { return with, nil }
		add := e.inReview(map[string]string{mf: "name: spare", extra: "x", "system.yaml": "with"})
		e.ok(e.approve(add))
		e.one()
		before := e.want(add, store.Applied).Merge

		head, _ := e.ws.Head(e.ctx)
		files := clone(e.ws.commits[head].files)
		files["system.yaml"] = "without"
		for _, p := range c.gone {
			delete(files, p)
		}
		e.ws.mu.Lock()
		after := e.ws.put(head, files, "after", nil)
		e.ws.mu.Unlock()
		e.b.System = func(commit string) (*system.System, error) {
			if commit == after {
				return without, nil
			}
			return with, nil
		}
		name, err := e.b.elsewhere(e.ctx, store.Request{Base: before, Merge: after})
		if err != nil {
			t.Fatal(err)
		}
		var res contract.ApplyResult
		if name(&res); !slices.Equal(res.Unassigned, c.want) {
			t.Errorf("%s: %v, want %v", what, res.Unassigned, c.want)
		}
	}
}

// Which units the change reaches comes from it and from system.yaml, not from what was done to
// them: after a Cuttle that ended in the middle, the unit is there already.
func TestNoneHereIsNotReadFromTheActions(t *testing.T) {
	const far = "units/far/nautilus.yaml"
	parse := func(assign string) *system.System {
		s, err := system.Parse([]byte("version: 1\ninstances: [{name: a}, {name: b}]\nassign: [" + assign + "]\nroles: [{role: builder, on: a}]\n"))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	with, without := "{unit: lift, on: a}, {unit: far, on: b}", "{unit: far, on: b}"
	for what, c := range map[string]struct {
		prev, next string // "": a system.yaml that this Cuttle refuses
		files      map[string]string
		none       bool
		idle       []string
		shown      store.State
	}{
		"only a spare unit":        {with, with, map[string]string{"units/spare/x.st": "x"}, true, []string{"spare"}, store.Merged},
		"and one that runs here":   {with, with, map[string]string{"units/spare/x.st": "x", "units/lift/y.st": "y"}, false, []string{"spare"}, store.Applied},
		"and one elsewhere":        {with, with, map[string]string{"units/spare/x.st": "x", far: "name: far"}, true, []string{"spare"}, store.Unconfirmed},
		"only one elsewhere":       {with, with, map[string]string{far: "name: far"}, true, nil, store.Unconfirmed},
		"it is stopped here by it": {with, without, map[string]string{"system.yaml": "s"}, false, []string{"lift"}, store.Applied},
		"no unit's file":           {with, with, map[string]string{"notes.md": "x"}, false, nil, store.Applied},
		"nobody knows what ran":    {"", with, map[string]string{"units/spare/x.st": "x", "system.yaml": "s"}, false, []string{"spare"}, store.Applied},
	} {
		base, _ := svcSetup(t, editLift)
		e := withOrderGate(base)
		head, _ := e.ws.Head(e.ctx)
		files := clone(e.ws.commits[head].files)
		files["units/lift/nautilus.yaml"] = "name: lift"
		e.ws.mu.Lock()
		before := e.ws.put(head, files, "before", nil)
		files = clone(files)
		for p, s := range c.files {
			files[p] = s
		}
		after := e.ws.put(before, files, "after", nil)
		e.ws.mu.Unlock()
		e.b.Instance = "a"
		e.b.System = func(commit string) (*system.System, error) {
			if commit == after {
				return parse(c.next), nil
			}
			if c.prev == "" {
				return nil, system.Refused{Err: errors.New("system.yaml: roles: none")}
			}
			return parse(c.prev), nil
		}
		name, err := e.b.elsewhere(e.ctx, store.Request{Base: before, Merge: after})
		if err != nil {
			t.Fatal(what, err)
		}
		// Every unit has it already, as after such an end.
		res := contract.ApplyResult{Commit: after, OK: true, AtStart: true, Units: []contract.UnitApply{{Unit: "lift", Action: contract.ActionNone, OK: true, Commit: after}}}
		name(&res)
		shown := store.Request{State: store.Applied, Apply: &res}.Shown()
		if res.NoneHere != c.none || !slices.Equal(res.Unassigned, c.idle) || shown != c.shown {
			t.Errorf("%s: none here %v, unassigned %v, shown %s", what, res.NoneHere, res.Unassigned, shown)
		}
	}
}

// An apply brings every unit here to the merge, also one that was behind or down: then something
// on the plant did change, whatever the change itself touches.
func TestAnApplyThatMovedAUnitHereIsNotOnlyMerged(t *testing.T) {
	for what, c := range map[string]struct {
		action contract.Action
		at     bool // Cuttle's next start did it
		sys    string
		shown  store.State
	}{
		"nothing done":                {contract.ActionNone, false, "a", store.Merged},
		"one was behind":              {contract.ActionRestart, false, "a", store.Applied},
		"one got its sources":         {contract.ActionActivate, false, "a", store.Applied},
		"one was down":                {contract.ActionStart, false, "a", store.Applied},
		"one was to stop":             {contract.ActionStop, false, "a", store.Applied},
		"one was started by a start":  {contract.ActionStart, true, "a", store.Applied},
		"behind, and one far changed": {contract.ActionRestart, false, "b", store.Unconfirmed},
	} {
		base, s := svcSetup(t, `mkdir -p units/spare units/far && echo "name: spare" > units/spare/nautilus.yaml && echo "name: far" > units/far/nautilus.yaml`)
		e := withOrderGate(base)
		assign := "{unit: pump, on: a}"
		if c.sys == "b" {
			assign += ", {unit: far, on: b}"
		}
		sys, err := system.Parse([]byte("version: 1\ninstances: [{name: a}, {name: b}]\nassign: [" + assign + "]\nroles: [{role: builder, on: a}]\n"))
		if err != nil {
			t.Fatal(err)
		}
		e.b.Instance, e.b.System = "a", func(string) (*system.System, error) { return sys, nil }
		e.b.Applier = applyFunc(func(q contract.ApplyRequest) (contract.ApplyResult, error) {
			return contract.ApplyResult{Commit: q.Commit, OK: true, AtStart: c.at, Units: []contract.UnitApply{
				{Unit: "other", Action: contract.ActionNone, OK: true, Commit: q.Commit}, {Unit: "pump", Action: c.action, OK: true, Commit: q.Commit}}}, nil
		})
		id := e.create("a spare unit", "lift")
		e.step()
		e.want(id, store.Review)
		e.ok(e.approve(id))
		e.one()
		r := e.want(id, store.Applied)
		if !slices.Contains(r.Apply.Unassigned, "spare") || r.Shown() != c.shown {
			t.Errorf("%s: shown %s, want %s: %+v", what, r.Shown(), c.shown, r.Apply)
		}
		if d, err := s.Get(e.ctx, front, id); err != nil || d.State != c.shown {
			t.Errorf("%s: the card: %v %s, want %s", what, err, d.State, c.shown)
		}
	}
}

// A service is told that Cuttle has finished with such a change, as before, and which units
// nothing runs.
func TestAServiceGetsTheUnitsThatNobodyRuns(t *testing.T) {
	e, s := svcSetup(t, editLift)
	made, err := s.Create(e.ctx, reef, api.CreateInput{Text: "mine", Refs: refs(gap)})
	if err != nil {
		t.Fatal(err)
	}
	r := e.get(made.ID)
	r.State, r.Merge = store.Applied, "c"
	r.SetResult(contract.ApplyResult{Commit: "c", OK: true, NoneHere: true, Unassigned: []string{"spare", "sp\nare\u202e"}})
	e.put(r)
	want := []string{"spare", Name("sp\nare\u202e")} // a folder's name can hold any letters
	st, err := s.Request(e.ctx, reef, made.ID)
	if err != nil || st.State != store.Applied || !st.Apply.OK || !slices.Equal(st.Apply.Unassigned, want) {
		t.Errorf("%v %+v %+v", err, st, st.Apply)
	}
	lc, err := s.Lifecycle(e.ctx, reef, made.ID)
	if err != nil {
		t.Fatal(err)
	}
	if last := lc.Events[len(lc.Events)-1]; lc.State != store.Applied || last.Kind != api.LifeApplied || last.OK == nil || !*last.OK || !slices.Equal(last.Unassigned, want) {
		t.Errorf("%s %+v", lc.State, last)
	}
	if v, err := s.InstanceV1(e.ctx, reef); err != nil || len(v.Requests) != 1 || v.Requests[0].State != store.Applied {
		t.Errorf("%v %+v", err, v.Requests)
	}
}

// A step whose units nothing runs is no end of the plan: the next one follows, and the plan
// says merged of it.
func TestAPlanGoesOnAfterAStepThatNobodyRuns(t *testing.T) {
	e, s, id, one := runEnv(t)
	sys, err := system.Parse([]byte("version: 1\ninstances: [{name: a}]\nassign: [{unit: other, on: a}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	e.b.Instance, e.b.System = "a", func(string) (*system.System, error) { return sys, nil }
	e.b.Applier = applyFunc(onlyPump)
	for e.step() {
	}
	e.apply(one)
	d, err := s.Get(e.ctx, front, id)
	if err != nil || d.PlanView.States[0] != store.Merged || d.Plan.Now != store.PlanRuns || d.Plan.Steps[1].Request == "" {
		t.Errorf("%v %+v %+v", err, d.Plan, d.PlanView)
	}
}
