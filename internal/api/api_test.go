package api

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

func TestVisible(t *testing.T) {
	names := []string{EventState, EventAgent, EventInstance, EventReset}
	want := map[authz.Kind]map[string]bool{
		authz.Front: {EventState: true, EventAgent: true, EventInstance: true, EventReset: true},
		authz.Unit:  {EventState: true, EventReset: true},
		authz.Twin:  {},
		// A service has no stream: it reads its requests' lifecycle.
		authz.Service: {},
		authz.Runner:  {},
		"":            {},
	}
	for from, ok := range want {
		for _, n := range names {
			if got := Visible(Caller{From: from, Unit: "lift", Service: "reef"}, StreamEvent{Name: n, Unit: "lift"}); got != ok[n] {
				t.Errorf("%q caller, %s: visible=%v", from, n, got)
			}
		}
	}
	// A unit page gets its own unit's requests only, as List lists them.
	if Visible(Caller{From: authz.Unit, Unit: "lift"}, StreamEvent{Name: EventState, Unit: "overview"}) ||
		Visible(Caller{From: authz.Unit}, StreamEvent{Name: EventState}) {
		t.Error("a unit page saw another unit's request")
	}
	// A reset reaches a unit page that names its unit, never one that doesn't.
	if !Visible(Caller{From: authz.Unit, Unit: "lift"}, StreamEvent{Name: EventReset}) ||
		Visible(Caller{From: authz.Unit}, StreamEvent{Name: EventReset}) {
		t.Error("reset visibility for a unit page")
	}
}

func TestAsError(t *testing.T) {
	stale := fmt.Errorf("approve: %w", &store.StaleError{Round: 2, Commit: "c", Tree: "t"})
	if e := AsError(stale); e.Code != CodeStaleRound || e.Current == nil || *e.Current != (RoundRef{2, "c", "t"}) || e.Status() != 409 {
		t.Errorf("stale: %+v", e)
	}
	if e := AsError(&store.WrongStateError{State: store.Working}); e.Code != CodeWrongState || e.Current != nil {
		t.Errorf("wrong state: %+v", e)
	}
	if e := AsError(fmt.Errorf("get: %w", store.ErrNotFound)); e.Code != CodeNotFound {
		t.Errorf("not found: %+v", e)
	}
	_, refusal := authz.Check(authz.Req{Action: authz.Approve, Method: "POST", Origin: "null"})
	if e := AsError(refusal); e.Code == CodeInternal {
		t.Errorf("refusal: %+v", e)
	}
	if e := AsError(errors.New("disk /secret/path full")); e.Code != CodeInternal || e.Message != "internal error" {
		t.Errorf("internal error leaks: %+v", e)
	}
}

// apply_result and health pass only as "ok"; every other value is one of
// the named ones.
func TestUnitsV1(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	in := []UnitStatus{
		{Unit: "a", Commit: "c", Tree: "t", Healthy: true, LastApply: &contract.UnitApply{OK: true, At: at}},
		{Unit: "b", Commit: "c", Tree: "t", Healthy: false, LastApply: &contract.UnitApply{OK: false, RolledBack: true, At: at}},
		{Unit: "c", Commit: "", Tree: "stale", LastApply: &contract.UnitApply{OK: false, At: at}},
		{Unit: "d", Commit: "c", Tree: "t", Healthy: true},
		{Unit: "e", Commit: "c", Tree: "t", Healthy: true, LastApply: &contract.UnitApply{RolledBack: true, Untouched: true, At: at}},
	}
	want := []UnitV1{
		{Unit: "a", Commit: "c", Tree: "t", AppliedAt: &at, ApplyResult: "ok", Health: "ok"},
		{Unit: "b", Commit: "c", Tree: "t", AppliedAt: &at, ApplyResult: "rolled-back", Health: "unhealthy"},
		{Unit: "c", Commit: "", Tree: "", AppliedAt: &at, ApplyResult: "failed", Health: "stopped"},
		{Unit: "d", Commit: "c", Tree: "t", ApplyResult: "none", Health: "ok"},
		{Unit: "e", Commit: "c", Tree: "t", AppliedAt: &at, ApplyResult: "failed", Health: "ok"},
	}
	got := UnitsV1(in)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	if UnitsV1(nil) == nil {
		t.Error("nil units: want []")
	}
}
