package gitws

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/store"
)

type goodGate struct{}

func (goodGate) Run(context.Context, builder.GateSpec) ([]store.GateStep, error) {
	return []store.GateStep{{Unit: "a", Step: store.StepTest, OK: true, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}}, nil
}

type noTwin struct{}

func (noTwin) Start(context.Context, contract.TwinSpec) ([]contract.TwinLink, error) {
	return []contract.TwinLink{}, nil
}
func (noTwin) Set(context.Context, contract.TwinSet) (contract.TwinRan, error) {
	return contract.TwinRan{}, contract.ErrNoTwin
}
func (noTwin) Place(contract.TwinSpec) error { return nil }
func (noTwin) Stop(string) error             { return nil }

type goodApplier struct{}

func (goodApplier) Apply(_ context.Context, r contract.ApplyRequest) (contract.ApplyResult, error) {
	return contract.ApplyResult{Commit: r.Commit, OK: true, Units: []contract.UnitApply{}}, nil
}

// An approved change of a tag file, over real git: main moves so that naut doesn't read that file any more, though
// the change itself stays the same, or so that a value that the change sets has another limit or unit. It goes back
// to review. With another change of main it merges.
func TestAnApprovalIsOfTheListedValues(t *testing.T) {
	const manifest, file = "units/a/nautilus.yaml", "units/a/tags/a.yaml"
	const tag = "- name: SP\n  role: setpoint\n  init: 1\n  # one\n  # two\n  # three\n  # four\n  max: 5\n  unit: m\n"
	const refused = "name: a\n# one\n# two\n# three\ntag-files: [tags/a.yaml, \"a:b.yaml\"]\n"
	for name, c := range map[string]struct {
		main  map[string]string
		state store.State
		card  string
	}{
		"another list":  {map[string]string{manifest: "name: a\ntag-files: [tags/b.yaml]\n"}, store.Review, `"tags/a.yaml"`},
		"another limit": {map[string]string{file: strings.Replace(tag, "max: 5", "max: 1.5", 1)}, store.Review, "SP"},
		"another unit":  {map[string]string{file: strings.Replace(tag, "unit: m", "unit: cm", 1)}, store.Review, "cm"},
		"the same list": {map[string]string{manifest: "name: a\ntag-files: [tags/a.yaml]\ntags: [{ name: B, role: state }]\n"}, store.Applied, ""},
		// A file name that git refuses isn't read now, and won't be the next time: no reason to look again.
		"a name that git refuses": {map[string]string{manifest: strings.Replace(refused, "name: a", "name: b", 1)}, store.Applied, ""},
	} {
		before := "name: a\ntag-files: [tags/a.yaml]\n"
		if name == "a name that git refuses" {
			before = refused
		}
		r, main := newRepo(t, map[string]string{"system.yaml": "version: 1\n", manifest: before, file: tag, "units/a/tags/b.yaml": "[]\n"})
		st, err := store.OpenState(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		b := &builder.Builder{Store: st, WS: r, Gate: goodGate{}, Twins: noTwin{}, Applier: goodApplier{}, State: t.TempDir(), Logf: t.Logf, Now: time.Now}
		dir := export(t, r, main)
		write(t, dir, file, strings.Replace(tag, "init: 1", "init: 2", 1))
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
		landed(t, r, id2, c.main)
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
		s := &builder.Service{Store: st, Builder: b, Logf: t.Logf}
		d, err := s.Get(ctx, api.Caller{User: "admin", From: authz.Front}, x.ID)
		if err != nil || !strings.Contains(fmt.Sprintf("%+v", d.StandsOn), c.card) {
			t.Errorf("%s: the card has %+v, %v", name, d.StandsOn, err)
		}
		if name == "a name that git refuses" && !strings.Contains(fmt.Sprintf("%+v", d.StandsOn), `"a:b.yaml" has a name that Reef takes for no file`) {
			t.Errorf("%s: %+v", name, d.StandsOn)
		}
		if c.state != store.Review {
			continue
		}
		if len(y.Flags) == 0 || !strings.Contains(y.Flags[len(y.Flags)-1].Detail, "what the change stands on") {
			t.Errorf("%s: %+v", name, y.Flags)
		}
	}
}
