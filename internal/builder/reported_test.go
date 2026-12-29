package builder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// What the other instances say is on the card and in the list of a person at the front, and
// of nobody else. The request itself stays as it was.
func TestReportsOnTheCard(t *testing.T) {
	base, s := svcSetup(t, editLift)
	e := withOrderGate(base)
	sys := liftElsewhere(t, "a")
	e.b.Instance, e.b.System = "a", func(string) (*system.System, error) { return sys, nil }
	says := []api.ReportedChange{{Unit: "lift", On: "b", State: api.ChangeRuns, Heard: api.HeardNow}}
	reads := 0
	s.Changes = func(context.Context) func(string, []contract.Elsewhere) ([]api.ReportedChange, []string) {
		reads++
		return func(merge string, away []contract.Elsewhere) ([]api.ReportedChange, []string) {
			if merge == "" || !reflect.DeepEqual(away, []contract.Elsewhere{{Unit: "lift", On: "b"}}) {
				t.Errorf("asked for %q %+v", merge, away)
			}
			return says, []string{"b"}
		}
	}
	id := e.inReview(lift("new"))
	if d := e.detail(s, id); d.Reported != nil || reads != 0 {
		t.Errorf("before it is merged: %+v", d.Reported)
	}
	e.ok(e.approve(id))
	e.one()
	saved := func() string {
		j, err := json.Marshal(e.get(id))
		e.ok(err)
		return string(j)
	}
	was := saved()
	d := e.detail(s, id)
	if !reflect.DeepEqual(d.Reported, says) || !reflect.DeepEqual(d.ReportedOn, []string{"b"}) || d.State != store.Unconfirmed || !reflect.DeepEqual(d.Apply.Elsewhere, []contract.Elsewhere{{Unit: "lift", On: "b"}}) {
		t.Errorf("the card: %s %+v %v", d.State, d.Reported, d.ReportedOn)
	}
	row := func(c api.Caller) api.Summary {
		l, err := s.List(e.ctx, c, api.ListQuery{})
		if err != nil || len(l.Requests) != 1 {
			t.Fatalf("%+v %v", l, err)
		}
		return l.Requests[0]
	}
	if r := row(front); !reflect.DeepEqual(r.ReportedOn, []string{"b"}) || r.State != store.Unconfirmed {
		t.Errorf("the list: %+v", r)
	}
	reads = 0
	if d, err := s.Get(e.ctx, agent, id); err != nil || d.Reported != nil || d.ReportedOn != nil {
		t.Errorf("an agent's card: %+v %v", d.Reported, err)
	}
	unit := api.Caller{From: "unit", User: front.User, Unit: "lift"}
	if a, u := row(agent), row(unit); a.ReportedOn != nil || u.ReportedOn != nil || reads != 0 {
		t.Errorf("an agent's list %v, a unit's %v, read %d times", a.ReportedOn, u.ReportedOn, reads)
	}
	if now := saved(); now != was {
		t.Errorf("the request was\n%s\nand is\n%s", was, now)
	}
}

// A version after the change needn't have it once a revert of it is on main: what the instances
// say stays on the card, and nothing sums it up as "running". Nor when the revert is reverted.
func TestNoLabelOnceItIsReverted(t *testing.T) {
	base, s := svcSetup(t, editLift)
	e := withOrderGate(base)
	sys := liftElsewhere(t, "a")
	e.b.Instance, e.b.System = "a", func(string) (*system.System, error) { return sys, nil }
	s.Changes = func(context.Context) func(string, []contract.Elsewhere) ([]api.ReportedChange, []string) {
		return func(string, []contract.Elsewhere) ([]api.ReportedChange, []string) {
			return []api.ReportedChange{{Unit: "lift", On: "b", State: api.ChangeRuns, Heard: api.HeardNow}}, []string{"b"}
		}
	}
	check := func(when, id string, label bool) {
		t.Helper()
		if d := e.detail(s, id); (d.ReportedOn != nil) != label || len(d.Reported) != 1 || d.State != store.Unconfirmed {
			t.Errorf("%s, the card of %s: %s %+v on %v", when, id, d.State, d.Reported, d.ReportedOn)
		}
		l, err := s.List(e.ctx, front, api.ListQuery{})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range l.Requests {
			if r.ID == id && (r.ReportedOn != nil) != label {
				t.Errorf("%s, the row of %s: on %v", when, id, r.ReportedOn)
			}
		}
	}
	merged := func(id string) {
		t.Helper()
		e.ok(e.approve(id))
		e.one()
		e.want(id, store.Applied)
	}
	reverts := func(id string) string {
		t.Helper()
		rv, err := s.Revert(e.ctx, front, id, api.RevertBody{})
		e.ok(err)
		e.one()
		return e.want(rv.ID, store.Review).ID
	}
	id := e.inReview(lift("new"))
	merged(id)
	check("merged", id, true)
	rv := reverts(id)
	check("its revert is in review", id, true)
	merged(rv)
	check("reverted", id, false)
	check("reverted", rv, true)
	merged(reverts(rv))
	check("the revert is reverted", id, false)
	check("the revert is reverted", rv, false)
}

// system.yaml goes to a newer version only once every other instance can read it, for the
// person who approves and for an approval that is there already.
func TestANewerSystemWaitsForOldInstances(t *testing.T) {
	const units = "{unit: lift, on: b}"
	for name, c := range map[string]struct {
		was, is int
		signs   bool
		old     func(context.Context, int, []string) ([]string, error)
		no      string // what the refusal has
	}{
		"nobody can say":         {1, 2, true, nil, "Cuttle on b and c can read that"},
		"one is too old":         {1, 2, true, func(context.Context, int, []string) ([]string, error) { return []string{"c"}, nil }, "Cuttle on c can read that"},
		"all can read it":        {1, 2, true, func(context.Context, int, []string) ([]string, error) { return nil, nil }, ""},
		"no newer version":       {1, 1, true, nil, ""},
		"it has it already":      {2, 2, true, nil, ""},
		"back to an older one":   {2, 1, true, nil, ""},
		"no instance can follow": {1, 2, false, nil, ""},
	} {
		e, s, id := topologyEnv(t, units, units+", {unit: fan, on: b}", c.signs, map[string]map[string]bool{"lift": {"b": true}, "fan": {"b": true}})
		sys, from := e.b.System, e.ws.main
		e.b.System = func(commit string) (*system.System, error) {
			x, err := sys(commit)
			if err != nil {
				return nil, err
			}
			y := *x
			if y.Version = c.is; commit == from {
				y.Version = c.was
			}
			return &y, nil
		}
		e.b.TooOld = c.old
		if c.old != nil {
			e.b.TooOld = func(ctx context.Context, version int, names []string) ([]string, error) {
				if version != c.is || !reflect.DeepEqual(names, []string{"b", "c"}) {
					t.Errorf("%s: asked for %d %v", name, version, names)
				}
				return c.old(ctx, version, names)
			}
		}
		d, err := s.Get(e.ctx, front, id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Approve(e.ctx, front, id, approveBody(d))
		if c.no == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if code(err) != api.CodeWrongState || !strings.Contains(err.Error(), c.no) {
			t.Errorf("%s: approve: %v", name, err)
		}
		if err := e.approve(id); err != nil { // as one from before the rule
			t.Fatal(err)
		}
		e.step()
		if r := e.want(id, store.Review); r.Merge != "" || !strings.Contains(fmt.Sprintf("%+v", r.Flags), c.no) {
			t.Errorf("%s: merge %q, flags %+v", name, r.Merge, r.Flags)
		}
	}
	// When it can't be found out, nothing is approved.
	e, s, id := topologyEnv(t, units, units+", {unit: fan, on: b}", true, map[string]map[string]bool{"lift": {"b": true}, "fan": {"b": true}})
	d, err := s.Get(e.ctx, front, id)
	if err != nil {
		t.Fatal(err)
	}
	sys, from := e.b.System, e.ws.main
	e.b.System = func(commit string) (*system.System, error) {
		x, err := sys(commit)
		y := *x
		if commit != from {
			y.Version = 2
		}
		return &y, err
	}
	e.b.TooOld = func(context.Context, int, []string) ([]string, error) { return nil, errors.New("git: no") }
	if _, err := s.Approve(e.ctx, front, id, approveBody(d)); err == nil {
		t.Error("approved although nobody could say who is too old")
	}
}
