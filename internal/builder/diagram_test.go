package builder

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

type spyDiagrams struct{ calls [][3]string }

func (d *spyDiagrams) Diagram(_ context.Context, base, commit, p string) api.DiagramResponse {
	d.calls = append(d.calls, [3]string{base, commit, p})
	return api.DiagramResponse{Path: p, Lang: "ld"}
}

const editLadder = `mkdir -p units/lift/programs units/lift/hmi units/lift/tests units/lift/lib/b && echo "rung" > units/lift/programs/seal.ld && echo "PROGRAM main END_PROGRAM" > units/lift/programs/main.st
echo "x" > units/lift/programs/extra.st && echo "x" > units/lift/hmi/x.ld && echo "x" > units/lift/tests/t.ld && echo "x" > units/lift/pressure.fbd && echo "x" > units/lift/lib/b/blk.sfc
echo "@cost 0.10"
echo "## Summary"; echo "Added a seal rung."; echo "## Units changed"; echo "- lift"
`

// The card marks the drawable files and does no naut work itself; the read
// answers only a path of the request's diff, for a person, with the base and
// the tip.
func TestDiagramEndpoint(t *testing.T) {
	e, s := svcSetup(t, editLadder)
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: "seal rung", Refs: nil})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	r := e.want(res.ID, store.Review)
	d, err := s.Get(e.ctx, front, res.ID)
	if err != nil {
		t.Fatal(err)
	}
	var marked []string
	for _, f := range d.Diff.Logic {
		if f.Diagram {
			marked = append(marked, f.Path)
		}
	}
	// Every drawable file of the diff is marked, wherever naut reads it from
	// (the unit root, lib/, programs/), whichever group the card puts it in.
	var all []string
	for _, g := range [][]api.FileDiff{d.Diff.Screens, d.Diff.Logic, d.Diff.Tests, d.Diff.Config, d.Diff.System} {
		for _, f := range g {
			if f.Diagram {
				all = append(all, f.Path)
			}
		}
	}
	sort.Strings(all)
	want := []string{"units/lift/lib/b/blk.sfc", "units/lift/pressure.fbd", "units/lift/programs/seal.ld"}
	if !reflect.DeepEqual(all, want) {
		t.Fatalf("marked %v, want %v", all, want)
	}
	marked = []string{"units/lift/programs/seal.ld"}
	spy := &spyDiagrams{}
	s.Diagrams = spy
	got, err := s.Diagram(e.ctx, front, res.ID, marked[0])
	if err != nil || got.Lang != "ld" {
		t.Fatalf("%+v %v", got, err)
	}
	// The answer names the round and tip it was made from (the card's own round and commit).
	if got.Round != d.Round || got.Commit != r.Latest().Commit || got.Commit == "" {
		t.Errorf("answer is for round %d commit %q, the card shows round %d commit %q", got.Round, got.Commit, d.Round, r.Latest().Commit)
	}
	if len(spy.calls) != 1 || spy.calls[0] != [3]string{r.Base, r.Latest().Commit, marked[0]} {
		t.Errorf("calls %v (base %s)", spy.calls, r.Base)
	}
	for _, root := range []string{"units/lift/pressure.fbd", "units/lift/lib/b/blk.sfc"} {
		if _, err := s.Diagram(e.ctx, front, res.ID, root); err != nil {
			t.Errorf("%s: %v", root, err)
		}
	}
	n := len(spy.calls)
	// A path of the diff that is not a diagram file (a changed .st, an .ld in
	// hmi/ or tests/) is not answered either, and neither is one not in the diff.
	for _, p := range []string{"units/lift/programs/main.st", "units/lift/programs/extra.st", "units/lift/hmi/x.ld", "units/lift/tests/t.ld",
		"units/lift/programs/other.ld", "system.yaml", "units/other/programs/x.ld", "units/lift/programs/../programs/seal.ld", ""} {
		if _, err := s.Diagram(e.ctx, front, res.ID, p); code(err) != api.CodeNotFound {
			t.Errorf("%q: %v", p, err)
		}
	}
	if _, err := s.Diagram(e.ctx, front, "r-20990101-0001", marked[0]); code(err) != api.CodeNotFound {
		t.Errorf("unknown request: %v", err)
	}
	if len(spy.calls) != n {
		t.Errorf("naut work for a refused path: %v", spy.calls)
	}
	// With no Diagrams on the server, both sides say why and the card
	// shows the text diff.
	s.Diagrams = nil
	got, err = s.Diagram(e.ctx, front, res.ID, marked[0])
	if err != nil || got.Base.Fallback == "" || got.Head.Fallback == "" {
		t.Errorf("%+v %v", got, err)
	}
	// While a rebase round waits there is no diff to read.
	if _, err := e.st.Transition(res.ID, store.Queued, store.From(store.Review, func(r *store.Request) error { r.NextRound = store.RoundRebase; return nil })); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Diagram(e.ctx, front, res.ID, marked[0]); code(err) != api.CodeNotFound || len(spy.calls) != n {
		t.Errorf("during a rebase: %v, calls %d", err, len(spy.calls))
	}
}

// naut reads program and library files from a unit's root and lib/ (its
// stproject.LibDir); programs/ is Cuttle's own convention. hmi/,
// tests/ and the rest it ignores.
func TestDiagramFile(t *testing.T) {
	for p, want := range map[string]bool{
		"units/a/programs/x.ld": true, "units/a/programs/x.FBD": true, "units/a/programs/x.sfc": true,
		"units/a/x.ld": true, "units/booster-1/pressure.fbd": true, "units/a/lib/x.sfc": true, "units/a/lib/deep/er/x.ld": true,
		"units/a/programs/x.st": false, "units/a/hmi/x.ld": false, "units/a/tests/x.ld": false, "units/a/tags/x.ld": false,
		"units/a/node_modules/x.ld": false, "units/a/hmi/src/x.ld": false, "x.ld": false, "units/x.ld": false, "units/a/b.st": false,
		"units/a/programs/../x.ld": false, "system/units/a/x.ld": false,
	} {
		if DiagramFile(p) != want {
			t.Errorf("%s: %v", p, !want)
		}
	}
}

type spyLogic struct {
	calls [][3]string
	err   error
}

func (l *spyLogic) Logic(_ context.Context, commit, unit, task string) (api.LogicDiagramResponse, error) {
	l.calls = append(l.calls, [3]string{commit, unit, task})
	return api.LogicDiagramResponse{Unit: "wrong", Task: "wrong", Commit: "wrong", Lang: "ld"}, l.err
}

// Show logic: the commit is the one the unit runs, read once and the same for
// the model and the answer; the unit is the page's own; an unknown unit, a
// unit that does not run and a task that does not exist are all not_found.
func TestLogicDiagram(t *testing.T) {
	_, s := svcSetup(t, editLadder)
	spy := &spyLogic{}
	reads := 0
	s.Logic = spy
	s.Running = func() map[string]string {
		reads++
		if reads == 1 {
			return map[string]string{"lift": "c1"}
		}
		return map[string]string{"lift": "c2"} // an apply moved the unit after the first read
	}
	ctx := context.Background()
	unitPage := api.Caller{From: "unit", Unit: "lift"}
	r, err := s.LogicDiagram(ctx, front, "lift", "")
	if err != nil || r.Commit != "c1" || r.Unit != "lift" || r.Task != "main" || reads != 1 {
		t.Fatalf("%+v %v reads %d", r, err, reads)
	}
	if !reflect.DeepEqual(spy.calls, [][3]string{{"c1", "lift", "main"}}) {
		t.Errorf("calls %v", spy.calls)
	}
	if r, err = s.LogicDiagram(ctx, unitPage, "lift", "level"); err != nil || r.Task != "level" {
		t.Errorf("unit page, own unit: %+v %v", r, err)
	}
	for name, c := range map[string]struct {
		c    api.Caller
		unit string
		code string
	}{
		"another unit from a unit page": {unitPage, "booster", api.CodeForbidden},
		"a unit that does not run":      {front, "booster", api.CodeNotFound},
		"a twin":                        {api.Caller{From: "twin"}, "lift", api.CodeForbidden},
		"a service":                     {api.Caller{From: "service", Service: "reef"}, "lift", api.CodeForbidden},
	} {
		_, err := s.LogicDiagram(ctx, c.c, c.unit, "main")
		var ae *api.Error
		if !errors.As(err, &ae) || ae.Code != c.code {
			t.Errorf("%s: %v, want %s", name, err, c.code)
		}
	}
	spy.err = &api.Error{Code: api.CodeNotFound, Message: "no such unit or task"}
	if _, err := s.LogicDiagram(ctx, front, "lift", "nope"); err == nil {
		t.Error("an unknown task must be not_found")
	}
	s.Logic = nil
	if r, err := s.LogicDiagram(ctx, front, "lift", "main"); err != nil || r.Diagram.Fallback == "" {
		t.Errorf("no modeler: %+v %v", r, err)
	}
}
