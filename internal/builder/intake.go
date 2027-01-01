package builder

import (
	"context"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/store"
)

// The service API (api.Intake). A service files requests
// through Create, and reads only the ones its own token filed, in narrow
// views with no agent text and no person's words. It has no decision
// method: a person always approves.

// ServiceBy is a service's request's By: "service:<name>". No person's
// name takes this form, and a subscription runner's owner never matches
// it, so only api-key runners work a service's requests.
func ServiceBy(name string) string { return "service:" + name }

// own reads a request for a service: one another caller filed is
// not_found, the same as a missing id, so a service learns nothing of it.
func (s *Service) own(c api.Caller, id string) (store.Request, error) {
	if err := only(c, authz.Service); err != nil {
		return store.Request{}, err
	}
	r, err := s.get(id)
	if err != nil {
		return store.Request{}, err
	}
	if r.Service == "" || r.Service != c.Service {
		return store.Request{}, store.ErrNotFound
	}
	return r, nil
}

// Request implements api.Intake.
func (s *Service) Request(ctx context.Context, c api.Caller, id string) (api.RequestStatus, error) {
	r, err := s.own(c, id)
	if err != nil {
		return api.RequestStatus{}, err
	}
	r.Normalize()
	return api.RequestStatus{ID: r.ID, State: r.ShownV1(), Refs: r.Refs, MergeCommit: r.Merge, Apply: applyView(r)}, nil
}

// cleanUnits are names that a change gave: a folder below units/, which can hold any letters.
func cleanUnits(from []string) []string {
	var out []string
	for _, n := range from {
		out = append(out, Name(n))
	}
	return out
}

// applyView drops the apply's error text: it may quote a unit's files.
func applyView(r store.Request) *api.ApplyView {
	a := r.Apply
	if a == nil {
		return nil
	}
	// ok says that every unit is well on the commit, which nobody here knows of one elsewhere, and
	// which isn't so while an instance still waits for it.
	v := &api.ApplyView{Commit: a.Commit, OK: a.OK && len(a.Elsewhere) == 0 && !r.Rollout.Open(), Units: []api.UnitApplyView{}, Elsewhere: a.Elsewhere, Unassigned: cleanUnits(a.Unassigned)}
	for _, u := range a.Units {
		v.Units = append(v.Units, api.UnitApplyView{Unit: u.Unit, Action: u.Action, OK: u.OK, Commit: u.Commit, RolledBack: u.RolledBack, Untouched: u.Untouched})
	}
	return v
}

// Lifecycle implements api.Intake: the request's life from its record, in
// order. Cuttle's own facts only: no agent text, no diagnostics, no
// comment, answer or rejection reason; the approver's name is the one
// person's word in it.
func (s *Service) Lifecycle(ctx context.Context, c api.Caller, id string) (api.LifecycleResponse, error) {
	r, err := s.own(c, id)
	if err != nil {
		return api.LifecycleResponse{}, err
	}
	ev := []api.LifecycleEvent{}
	created := r.CreatedAt.UTC()
	ev = append(ev, api.LifecycleEvent{Kind: api.LifeCreated, At: &created})
	for _, x := range r.Rounds {
		started := x.StartedAt.UTC()
		e := api.LifecycleEvent{Kind: api.LifeRound, Round: x.N, RoundKind: x.Kind}
		if !x.StartedAt.IsZero() {
			e.At = &started
		}
		ev = append(ev, e)
		for _, g := range x.Gate {
			ok := g.OK
			ev = append(ev, api.LifecycleEvent{Kind: api.LifeGate, Round: x.N, Unit: g.Unit, Step: g.Step, OK: &ok})
		}
	}
	if d := r.Decision; d != nil {
		when := d.At.UTC()
		switch d.Kind {
		case store.Approve:
			ev = append(ev, api.LifecycleEvent{Kind: api.LifeApproved, At: &when, Round: d.Round, By: d.By})
		case store.Reject:
			ev = append(ev, api.LifecycleEvent{Kind: api.LifeRejected, At: &when, Round: d.Round})
		}
	}
	if r.Merge != "" {
		ev = append(ev, api.LifecycleEvent{Kind: api.LifeMerged, Commit: r.Merge})
	}
	if r.Apply != nil && r.Shown() != store.RollingOut { // that isn't over
		ok := r.Apply.OK && len(r.Apply.Elsewhere) == 0 && !r.Rollout.Open() // as in applyView
		e := api.LifecycleEvent{Kind: api.LifeApplied, Commit: r.Apply.Commit, OK: &ok, Elsewhere: r.Apply.Elsewhere, Unassigned: cleanUnits(r.Apply.Unassigned)}
		if r.Apply.NoneHere && r.Apply.OK && len(r.Apply.Elsewhere) > 0 && !r.Rollout.Open() || r.Shown() == store.Unconfirmed { // a failed try stays one
			e.Kind, e.OK = api.LifeUnconfirmed, nil
		}
		ev = append(ev, e)
	}
	return api.LifecycleResponse{ID: r.ID, State: r.ShownV1(), Events: ev}, nil
}

// InstanceV1 implements api.Intake: cuttle.instance/v1 with the caller's
// own requests only, newest first.
func (s *Service) InstanceV1(ctx context.Context, c api.Caller) (api.InstanceV1, error) {
	if err := only(c, authz.Service); err != nil {
		return api.InstanceV1{}, err
	}
	out := api.InstanceV1{Schema: api.SchemaInstanceV1, Instance: s.InstanceName, Units: []api.UnitV1{}, Requests: []api.RequestV1{}}
	if s.Status != nil {
		st, err := s.Status(ctx)
		if err != nil {
			return api.InstanceV1{}, err
		}
		if st.Instance != "" {
			out.Instance = st.Instance
		}
		out.Units = api.UnitsV1(st.Units)
	}
	all, err := s.Store.List()
	if err != nil {
		return api.InstanceV1{}, err
	}
	for _, r := range all {
		if r.Service == "" || r.Service != c.Service {
			continue
		}
		r.Normalize()
		out.Requests = append(out.Requests, api.RequestV1{ID: r.ID, State: r.ShownV1(), Refs: r.Refs, MergeCommit: r.Merge})
	}
	return out, nil
}
