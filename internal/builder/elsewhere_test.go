package builder

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// liftElsewhere is a system.yaml whose builder is a, and lift on b.
func liftElsewhere(t *testing.T, builderOn string) *system.System {
	t.Helper()
	s, err := system.Parse([]byte("version: 1\ninstances: [{name: a}, {name: b}]\nassign: [{unit: lift, on: b}]\nroles: [{role: builder, on: " + builderOn + "}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Without system.yaml from before and after the change nothing is applied, so that no result
// says applied of a unit that another instance runs.
func TestNothingIsAppliedUntilSystemYamlIsRead(t *testing.T) {
	for _, which := range []string{"the change", "before the change"} {
		base, _ := svcSetup(t, editLift)
		e := withOrderGate(base)
		sys, broken, id := liftElsewhere(t, "a"), true, ""
		e.b.Instance = "a"
		e.b.System = func(commit string) (*system.System, error) {
			if r, err := e.st.Get(id); err == nil && broken && r.Merge != "" &&
				(which == "the change" && commit == r.Merge || which != "the change" && commit == r.Base) {
				return nil, errors.New("export: no space left")
			}
			return sys, nil
		}
		id = e.inReview(lift("new"))
		e.ok(e.approve(id))
		if _, err := e.b.Step(e.ctx); err == nil || !strings.Contains(err.Error(), "no space left") {
			t.Fatalf("%s: %v", which, err)
		}
		if r := e.want(id, store.Applying); r.Apply != nil || len(e.ap.calls) != 0 {
			t.Fatalf("%s: applied although it couldn't be named: %+v", which, r.Apply)
		}
		broken = false
		e.one()
		r := e.want(id, store.Applied)
		if r.Shown() != store.Unconfirmed || len(r.Apply.Elsewhere) != 1 {
			t.Errorf("%s: shown %s, %+v", which, r.Shown(), r.Apply)
		}
	}

	// A system.yaml from before that this Cuttle refuses doesn't hold the change back, which
	// may be what repairs it.
	base, _ := svcSetup(t, editLift)
	e := withOrderGate(base)
	sys, id := liftElsewhere(t, "a"), ""
	e.b.Instance = "a"
	e.b.System = func(commit string) (*system.System, error) {
		if r, err := e.st.Get(id); err == nil && r.Merge != "" && commit == r.Base {
			return nil, system.Refused{Err: errors.New("system.yaml: roles: none")}
		}
		return sys, nil
	}
	id = e.inReview(lift("new"))
	e.ok(e.approve(id))
	e.one()
	if r := e.want(id, store.Applied); r.Shown() != store.Unconfirmed {
		t.Errorf("refused: shown %s, %+v", r.Shown(), r.Apply)
	}
}

// A refusal of a second click names the state as the person was told it, never "applied"
// for a unit that another instance runs.
func TestARefusedSecondClickSaysTheShownState(t *testing.T) {
	base, s := svcSetup(t, editLift)
	e := withOrderGate(base)
	sys := liftElsewhere(t, "a")
	e.b.Instance, e.b.System = "a", func(string) (*system.System, error) { return sys, nil }
	id := e.inReview(lift("new"))
	e.ok(e.approve(id))
	e.one()
	e.want(id, store.Applied)
	const said = "request is unconfirmed"
	if err := e.approve(id); err == nil || !strings.Contains(err.Error(), said) {
		t.Errorf("approve: %v", err)
	}
	if _, err := s.Revert(e.ctx, front, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Revert(e.ctx, front, id); err == nil || !strings.Contains(err.Error(), said) {
		t.Errorf("revert: %v", err)
	}
}

// What merges is looked at once more, override or not: a system.yaml that can't be read, or
// that serve couldn't start on again, goes back to review.
func TestASystemThatServeCouldNotStartOnNeverMerges(t *testing.T) {
	for what, c := range map[string]struct {
		sys func() (*system.System, error)
		say string
	}{
		"the builder moved": {func() (*system.System, error) { return liftElsewhere(t, "b"), nil }, "can't move the builder"},
		"refused": {func() (*system.System, error) {
			return nil, system.Refused{Err: errors.New("system.yaml: roles: none")}
		}, "system.yaml: roles: none"},
		"not read": {func() (*system.System, error) { return nil, errors.New("export: no space left") }, "couldn't read"},
	} {
		base, _ := svcSetup(t, editLift)
		e := withOrderGate(base)
		id := e.inReview(lift("new"))
		e.b.Instance = "a"
		e.b.System = func(string) (*system.System, error) { return c.sys() }
		e.ok(e.approve(id))
		e.one()
		r := e.want(id, store.Review)
		if r.Merge != "" || r.Decision != nil || len(e.ap.calls) != 0 || !strings.Contains(fmt.Sprintf("%+v", r.Flags), c.say) {
			t.Errorf("%s: merge %q, flags %+v", what, r.Merge, r.Flags)
		}
	}
}

// The commit that merges is read until it passed, and not once for each poll of its CI.
func TestTheLookBeforeAMergeIsNotRepeated(t *testing.T) {
	base, _ := svcSetup(t, editLift)
	e := withOrderGate(base)
	sys, reads := liftElsewhere(t, "a"), 0
	e.b.Instance, e.b.System = "a", func(string) (*system.System, error) { reads++; return sys, nil }
	for range 3 {
		if why, err := e.b.wouldStrand(e.ctx, "abc"); why != "" || err != nil {
			t.Fatal(why, err)
		}
	}
	if reads != 1 {
		t.Errorf("read %d times", reads)
	}
}

// A revert that goes ahead of the push says nothing is on the plant that another instance
// runs: not in its activity, in why the push waits, or after a start.
func TestARevertAheadNamesTheUnitsElsewhere(t *testing.T) {
	e := aheadCase(t, "checkmain")
	sys := liftElsewhere(t, "a")
	e.b.Instance, e.b.System = "a", func(string) (*system.System, error) { return sys, nil }
	e.ok(e.click(e.rv))
	e.fr.down(errDown)
	e.one()
	const away = "lift on b not confirmed"
	r := e.want(e.rv, store.Applying)
	if !strings.HasPrefix(r.Remote.Detail, "sent to the plant; "+away+", push pending: ") {
		t.Errorf("detail %q", r.Remote.Detail)
	}
	said := func() string { return fmt.Sprintf("%+v", e.sink.events) }
	if got := said(); !strings.Contains(got, "Sent to the plant; "+away) || strings.Contains(got, "On the plant") {
		t.Errorf("activity: %s", got)
	}
	e.sink.events = nil
	v := &api.UnpushedRevert{Request: e.rv, Commit: r.Merge, Why: api.UnpushedDown, Along: []string{}, WentBack: []string{}}
	e.b.Started(StartPlan{Commit: r.Merge, Unpushed: v, why: "no answer"}, contract.ApplyResult{OK: true})
	if got := said(); !strings.Contains(got, "Sent to the plant; "+away) || len(v.Elsewhere) != 1 {
		t.Errorf("after a start: %s %+v", got, v.Elsewhere)
	}
}

// A try that failed stays one, also where the change reaches only units elsewhere.
func TestAFailedTryIsNotSaidToBeUnconfirmed(t *testing.T) {
	e, s := svcSetup(t, editLift)
	made, err := s.Create(e.ctx, reef, api.CreateInput{Text: "mine", Refs: refs(gap)})
	if err != nil {
		t.Fatal(err)
	}
	set := func(ok bool) {
		_, err := e.st.Update(made.ID, func(r *store.Request) error {
			r.SetResult(contract.ApplyResult{Commit: "c", OK: ok, NoneHere: true, Elsewhere: []contract.Elsewhere{{Unit: "lift", On: "b"}}})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for ok, want := range map[bool]string{false: api.LifeApplied, true: api.LifeUnconfirmed} {
		set(ok)
		lc, err := s.Lifecycle(e.ctx, reef, made.ID)
		if err != nil {
			t.Fatal(err)
		}
		last := lc.Events[len(lc.Events)-1]
		if last.Kind != want || !ok && (last.OK == nil || *last.OK) || ok && last.OK != nil {
			t.Errorf("ok=%v: %+v", ok, last)
		}
	}
}
