package gitws

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

type goodGate struct{}

func (goodGate) Run(context.Context, builder.GateSpec) ([]store.GateStep, error) {
	return []store.GateStep{{Unit: "a", Step: store.StepTest, OK: true, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}}, nil
}

type noTwin struct{}

func (noTwin) Start(context.Context, contract.TwinSpec) ([]contract.TwinLink, error) {
	return []contract.TwinLink{}, nil
}
func (noTwin) Stop(string) error { return nil }

type goodApplier struct{}

func (goodApplier) Apply(_ context.Context, r contract.ApplyRequest) (contract.ApplyResult, error) {
	return contract.ApplyResult{Commit: r.Commit, OK: true, Units: []contract.UnitApply{}}, nil
}

// An approved change of a tag file, over real git: main moves so that naut doesn't read that file any more, though
// the change itself stays the same. It goes back to review. With another change of main it merges.
func TestAnApprovalIsOfTheListedValues(t *testing.T) {
	const manifest, file = "units/a/nautilus.yaml", "units/a/tags/a.yaml"
	for name, c := range map[string]struct {
		main  string
		state store.State
	}{
		"another list":  {"name: a\ntag-files: [tags/b.yaml]\n", store.Review},
		"the same list": {"name: a\ntag-files: [tags/a.yaml]\ntags: [{ name: B, role: state }]\n", store.Applied},
	} {
		r, main := newRepo(t, map[string]string{"system.yaml": "version: 1\n", manifest: "name: a\ntag-files: [tags/a.yaml]\n", file: "- { name: SP, role: setpoint, init: 1 }\n", "units/a/tags/b.yaml": "[]\n"})
		st, err := store.OpenState(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		b := &builder.Builder{Store: st, WS: r, Gate: goodGate{}, Twins: noTwin{}, Applier: goodApplier{}, State: t.TempDir(), Logf: t.Logf, Now: time.Now}
		dir := export(t, r, main)
		write(t, dir, file, "- { name: SP, role: setpoint, init: 2 }\n")
		x := store.Request{Title: "x", Text: "x", By: "admin", State: store.Queued, Where: store.Where{Instance: "dev-1", Unit: "a", Page: "/"}}
		x.Normalize()
		if x, err = st.CreateNew(x); err != nil {
			t.Fatal(err)
		}
		in, err := r.Ingest(ctx, x.ID, main, dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		to := func(s, from store.State, f func(*store.Request)) {
			t.Helper()
			if _, err := st.Transition(x.ID, s, store.From(from, func(x *store.Request) error { f(x); return nil })); err != nil {
				t.Fatal(err)
			}
		}
		now := time.Now().UTC()
		to(store.Working, store.Queued, func(x *store.Request) {
			x.Base = main
			x.Rounds = []store.Round{{N: 1, Kind: store.RoundFirst, StartedAt: now, EndedAt: &now, Commit: in.Commit, Tree: in.Tree,
				Final: &store.FinalMessage{Summary: "s", Assumptions: []string{}, Overrides: []string{}, UnitsChanged: []string{"a"}}}}
		})
		to(store.Gating, store.Working, func(*store.Request) {})
		to(store.Review, store.Gating, func(x *store.Request) {
			x.Latest().Gate, _ = goodGate{}.Run(ctx, builder.GateSpec{})
		})
		landed(t, r, id2, map[string]string{manifest: c.main})
		if _, err := st.Transition(x.ID, store.Approved, store.Approval("admin", now, 1, in.Commit, in.Tree, "")); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 5; i++ {
			if y, _ := st.Get(x.ID); y.State == c.state {
				break
			}
			b.Step(ctx) //nolint:errcheck // the state says it
		}
		y, _ := st.Get(x.ID)
		if y.State != c.state {
			t.Errorf("%s: %s, %+v", name, y.State, y.Flags)
			continue
		}
		if c.state != store.Review {
			continue
		}
		s := &builder.Service{Store: st, Builder: b, Logf: t.Logf}
		d, err := s.Get(ctx, api.Caller{User: "admin", From: authz.Front}, x.ID)
		if err != nil || len(d.StandsOn) != 1 || len(d.StandsOn[0].Values) != 0 || !strings.Contains(strings.Join(d.StandsOn[0].Unread, " "), `"tags/a.yaml"`) {
			t.Errorf("%s: the card has %+v, %v", name, d.StandsOn, err)
		}
		if len(y.Flags) == 0 || !strings.Contains(y.Flags[len(y.Flags)-1].Detail, "what the change stands on") {
			t.Errorf("%s: %+v", name, y.Flags)
		}
	}
}
