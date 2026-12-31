package builder

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/store"
)

// fakeSaved is a plant whose units run what runs says.
type fakeSaved struct {
	stays  bool             // the change loses nothing, and gives a saved value a new initial one
	inStep bool             // the unit has got that one since
	loads  func(dir string) // hears of each version that is loaded
	mu     sync.Mutex
	runs   map[string][2]string // unit: its run, its commit
	began  map[string]time.Time // when that was, long ago without one
	quiet  bool
	hidden string
	asked  []string
	// entered, when set, makes Check wait until its context ends.
	entered  chan string
	during   func() // happens while a check runs
	wants    func(commit string) ([]string, error)
	empty    map[string]bool                       // units that have nothing saved
	remade   func(unit, head, version string) bool // what is saved is an earlier unit's
	lists    []contract.LostList                   // the lists that are kept
	lostErr  error
	each     bool           // each list has a value of its own to be put back
	pickTick map[int]string // the same, with these ticks
	more     int            // values that a list leaves out
	fakePutBack
}

func (f *fakeSaved) LostAt(_ context.Context, unit string, pick func([]contract.LostList) (int, error)) (api.RevertedUnit, bool, error) {
	i, err := pick(f.lists)
	if err != nil || i < 0 {
		return api.RevertedUnit{}, false, errors.Join(err, f.lostErr)
	}
	v := api.RevertedValue{Kind: contract.LostType, What: "tag", Name: "SecretName", Was: fmt.Sprintf("71.%d", i), Tick: f.tick, Fit: "fit"}
	if f.each || f.pickTick != nil {
		v.Tick, v.Fit = cmp.Or(f.pickTick[i], fmt.Sprint(f.tick, i)), fmt.Sprint("fit", i)
	}
	return api.RevertedUnit{Values: []api.RevertedValue{v}, More: f.more}, true, f.lostErr
}

func (f *fakeSaved) Wants(commit string) ([]string, error) { return f.wants(commit) }

func (f *fakeSaved) Has(unit string) (string, bool) {
	if run, _, _ := f.Run(unit); run == "" {
		return contract.SavedDown, !f.quiet && !f.empty[unit]
	}
	return "", !f.quiet && !f.empty[unit]
}

func (f *fakeSaved) Earlier(_ context.Context, unit, head, version string) (bool, time.Time) {
	return f.remade != nil && f.remade(unit, head, version), downSince
}

// downSince is when what a unit that is down has saved was written.
var downSince = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

func (f *fakeSaved) Run(unit string) (string, string, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs[unit][0], f.runs[unit][1], f.began[unit]
}

func (f *fakeSaved) Hidden(context.Context, string) string { return f.hidden }

func (f *fakeSaved) Check(ctx context.Context, id, unit, dir string) (contract.SavedCheck, []api.LostValue, Stays, bool) {
	f.mu.Lock()
	f.asked = append(f.asked, id+" "+unit)
	entered, run := f.entered, f.runs[unit][0]
	f.mu.Unlock()
	if run == "" {
		return contract.SavedCheck{Why: contract.SavedDown}, nil, nil, !f.quiet
	}
	if f.during != nil {
		f.during()
	}
	if f.loads != nil {
		f.loads(dir)
	}
	if entered != nil {
		entered <- id
		<-ctx.Done()
	}
	if _, err := os.Stat(filepath.Join(dir, "units", unit)); err != nil {
		return contract.SavedCheck{Why: contract.SavedTrouble}, nil, nil, true
	}
	if f.stays {
		return contract.SavedCheck{}, nil, fakeStays{f}, !f.quiet
	}
	return contract.SavedCheck{Lines: []contract.UndoneLine{{Kind: contract.LostType, Names: []string{"SecretName"}}}},
		[]api.LostValue{{Kind: contract.LostType, Name: "SecretName", Was: "71.5"}}, nil, !f.quiet
}

type fakeStays struct{ f *fakeSaved }

func (s fakeStays) Now() ([]contract.UndoneLine, []api.LostValue) {
	if s.f.inStep {
		return nil, nil
	}
	return []contract.UndoneLine{{Kind: contract.StaysInit, Names: []string{"SecretName"}}},
		[]api.LostValue{{Kind: contract.StaysInit, What: "tag", Name: "SecretName", Was: "71.5", Started: "75", Tick: s.f.initTick}}
}

func (f *fakeSaved) starts(unit, run, commit string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[unit] = [2]string{run, commit}
}

func (f *fakeSaved) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.asked)
}

type savedEnv struct {
	*withdrawEnv
	f *fakeSaved
}

func savedSetup(t *testing.T) *savedEnv {
	e := &savedEnv{withdrawSetup(t), &fakeSaved{runs: map[string][2]string{}, empty: map[string]bool{},
		wants: func(string) ([]string, error) { return []string{"lift"}, nil }}}
	head, _ := e.ws.Head(e.ctx)
	e.f.starts("lift", "run-1", head)
	e.b.Saved = e.f
	return e
}

// says is the card's answer as "unit why: names", for the person at the front.
func (e *savedEnv) says(id string) string {
	e.t.Helper()
	d, err := e.s.Get(e.ctx, front, id)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, c := range d.Saved {
		s := c.Unit + " " + c.Why + ":"
		for _, l := range c.Lines {
			s += " " + strings.Join(l.Names, " ")
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

func (e *savedEnv) wants(id, what string) {
	e.t.Helper()
	if got := e.says(id); got != what {
		e.t.Fatalf("the card says %q, want %q", got, what)
	}
}

const secret = "lift : SecretName"

func TestTheCardSaysWhatApprovingLoses(t *testing.T) {
	e := savedSetup(t)
	x := e.checked(lift("x"))
	told := 0
	e.b.TwinChanged = func(string) { told++ }
	e.one() // the checks, and the twin
	e.want(x, store.Review)
	e.wants(x, " checking:")
	e.one()
	e.wants(x, secret)
	if told != 1 {
		t.Errorf("the open card was told %d times", told)
	}
	for range 3 {
		if _, err := e.b.Step(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.f.count(); n != 1 {
		t.Errorf("checked %d times", n)
	}
	if d, _ := os.ReadDir(filepath.Join(e.b.State, "export")); len(d) != 1 { // the gate's
		t.Errorf("exports left: %v", d)
	}
}

// What the unit had saved was set aside in the same run: the card says what is no longer so.
func TestAnApprovalOnACardFromBeforeASetAside(t *testing.T) {
	e := savedSetup(t)
	head, _ := e.ws.Head(e.ctx)
	e.f.starts("lift", "run-1#0", head)
	x := e.inReview(lift("x"))
	e.one()
	e.wants(x, secret)
	e.f.starts("lift", "run-1#1", head)
	var w *store.WrongStateError
	if err := e.approves(x); !errors.As(err, &w) || w.Why != whySetAside {
		t.Fatalf("approved: %v", err)
	}
	e.want(x, store.Review)
	e.wants(x, "lift checking:")
	n := e.f.count()
	e.one()
	if e.f.count() != n+1 {
		t.Error("the check wasn't made again")
	}
	e.wants(x, secret)
	e.f.starts("lift", "run-2#1", head) // a restart alone stops nobody
	e.ok(e.approves(x))
}

// An agent gets that a unit starts from its initial values, and no name.
func TestAnAgentHearsThatAUnitStartsFresh(t *testing.T) {
	e := savedSetup(t)
	x := e.inReview(lift("x"))
	e.one()
	for _, fresh := range []bool{false, true} {
		e.b.mu.Lock()
		u := e.b.savedBy[x].units["lift"]
		u.check.Fresh = fresh
		e.b.savedBy[x].units["lift"] = u
		e.b.mu.Unlock()
		d, err := e.s.Get(e.ctx, agent, x)
		b, _ := json.Marshal(d)
		if err != nil || slices.Equal(d.StartsFresh, []string{"lift"}) != fresh || d.Saved != nil || strings.Contains(string(b), "SecretName") {
			t.Errorf("fresh %v: an agent gets %v, %v %v", fresh, d.StartsFresh, d.Saved, err)
		}
		if d, err := e.s.Get(e.ctx, front, x); err != nil || d.StartsFresh != nil {
			t.Errorf("fresh %v: a person gets what is for an agent alone: %v %v", fresh, d.StartsFresh, err)
		}
	}
}

// The card of a unit that is down says from when what it has saved is, or that this is an earlier
// unit's: also of one that the change isn't about.
func TestTheCardOfAUnitThatIsDown(t *testing.T) {
	for _, remade := range []bool{false, true} {
		for _, of := range []string{"lift", "tank"} {
			e := savedSetup(t)
			head := e.onMain(map[string]string{"units/lift/nautilus.yaml": "name: lift\n"})
			e.f.starts("lift", "run-1", head)
			e.f.wants = func(string) ([]string, error) { return []string{"lift", "tank"}, nil }
			e.f.starts("tank", "run-1", head)
			x := e.inReview(lift("x"))
			r := e.get(x)
			e.f.starts(of, "", "")
			var asked [][3]string
			e.f.remade = func(unit, main, version string) bool {
				if unit != of { // the other one runs, and is looked up too
					return false
				}
				asked = append(asked, [3]string{unit, main, version})
				return remade
			}
			e.one()
			want := map[bool]string{false: contract.SavedDown, true: contract.SavedRemade}[remade]
			found := false
			for _, c := range e.b.SavedChecks(e.ctx, r) {
				if c.Unit == of {
					found = c.Why == want && c.Written.Equal(downSince)
				}
			}
			version := map[string]string{"lift": lastCommit(r), "tank": head}[of]
			if !found || len(asked) == 0 || asked[0] != [3]string{of, head, version} {
				t.Errorf("%s, made again %v: %+v, asked %v", of, remade, e.b.SavedChecks(e.ctx, r), asked)
			}
			d, err := e.s.Get(e.ctx, agent, x)
			if b, _ := json.Marshal(d); err != nil || slices.Contains(d.StartsFresh, of) != remade || strings.Contains(string(b), "2026-12-01") {
				t.Errorf("%s, made again %v: an agent gets %v %v", of, remade, d.StartsFresh, err)
			}
		}
	}
}

// A unit that runs can be an earlier one too: main was without it, and its instance skipped that. The
// card says so instead of what it says else, for each way in which an approval reaches the unit.
func TestTheCardOfAUnitThatRunsAndWasDeleted(t *testing.T) {
	for _, way := range []string{"checked", "moved", "along"} {
		for _, remade := range []bool{false, true} {
			e := savedSetup(t)
			before, _ := e.ws.Head(e.ctx)
			head := e.onMain(map[string]string{"units/lift/nautilus.yaml": "name: lift\n", "units/tank/nautilus.yaml": "name: other\n"})
			e.f.starts("lift", "run-1", head)
			e.f.starts("tank", "run-1", head)
			e.f.wants = func(string) ([]string, error) { return []string{"lift", "tank"}, nil }
			of, why := "lift", ""
			switch way {
			case "moved":
				e.f.starts("lift", "run-1", before)
				why = contract.SavedMoved
			case "along":
				e.f.starts("tank", "run-1", before)
				of, why = "tank", contract.SavedAlong
			}
			x := e.inReview(lift("x"))
			e.f.remade = func(unit, _, _ string) bool { return remade && unit == of }
			e.one()
			if remade {
				why = contract.SavedRemade
			}
			found := false
			for _, c := range e.b.SavedChecks(e.ctx, e.get(x)) {
				if c.Unit == of {
					found = c.Why == why && c.Runs == remade && c.Written.IsZero() && (len(c.Lines) == 0 || !remade)
				}
			}
			if d, err := e.s.Get(e.ctx, agent, x); !found || err != nil || slices.Contains(d.StartsFresh, of) != remade {
				t.Errorf("%s, made again %v: %+v, an agent gets %v %v", way, remade, e.b.SavedChecks(e.ctx, e.get(x)), d.StartsFresh, err)
			}
		}
	}
}

// Names and values are for a person at the front: not in the request, and for nobody else.
func TestNobodyElseGetsWhatApprovingLoses(t *testing.T) {
	e := savedSetup(t)
	x := e.inReview(lift("x"))
	e.one()
	e.wants(x, secret)
	res, err := e.s.Lost(e.ctx, front, x)
	if err != nil || len(res.Units["lift"].Values) != 1 || res.Units["lift"].Values[0].Was != "71.5" {
		t.Fatalf("%+v %v", res, err)
	}
	e.f.hidden = "sign-in"
	if res, err = e.s.Lost(e.ctx, front, x); err != nil || len(res.Units["lift"].Values) != 0 || res.Units["lift"].Why != "sign-in" {
		t.Fatalf("a unit that asks for a sign-in: %+v %v", res, err)
	}
	e.f.hidden = ""
	d, err := e.s.Get(e.ctx, agent, x)
	if b, _ := json.Marshal(d); err != nil || strings.Contains(string(b), "SecretName") || d.Saved != nil {
		t.Errorf("an agent gets %+v %v", d.Saved, err)
	}
	for _, c := range []api.Caller{agent, {From: authz.Service}, {From: authz.Runner}} {
		if res, err := e.s.Lost(e.ctx, c, x); err == nil || len(res.Units) != 0 {
			t.Errorf("%s got %+v", c.From, res)
		}
	}
	e.ok(e.approve(x))
	for e.get(x).State != store.Applied {
		e.one()
	}
	filepath.WalkDir(e.b.State, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "SecretName") || strings.Contains(string(b), "71.5") {
				t.Errorf("it is in %s", p)
			}
		}
		return nil
	})
	head, _ := e.ws.Head(e.ctx)
	for p, b := range e.ws.commits[head].files {
		if strings.Contains(b, "SecretName") {
			t.Errorf("main has it in %s", p)
		}
	}
	if _, err := e.b.Step(e.ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.says(x)) != 0 || len(e.b.savedBy) != 0 {
		t.Errorf("kept after the approval: %q, %d", e.says(x), len(e.b.savedBy))
	}
}

// The card says it with the values in review. The names stay with the request, and no value does.
func TestTheRequestKeepsWhichNewInitialValuesHaveNoEffect(t *testing.T) {
	e := savedSetup(t)
	e.f.stays = true
	x := e.inReview(lift("x"))
	e.one()
	d, err := e.s.Get(e.ctx, front, x)
	if err != nil || len(d.Saved) != 1 || len(d.Saved[0].Lines) != 0 || len(d.Saved[0].Stays) != 1 || d.Stays != nil {
		t.Fatalf("%+v %+v %v", d.Saved, d.Stays, err)
	}
	if res, err := e.s.Lost(e.ctx, front, x); err != nil || len(res.Units["lift"].Values) != 1 || res.Units["lift"].Values[0].Started != "75" {
		t.Fatalf("%+v %v", res, err)
	}
	if d, err := e.s.Get(e.ctx, agent, x); err != nil || d.Saved != nil || d.Stays != nil {
		t.Errorf("an agent gets %+v %+v %v", d.Saved, d.Stays, err)
	}
	e.approveOnTheCard(x)
	for e.get(x).State != store.Applied {
		e.one()
	}
	d, err = e.s.Get(e.ctx, front, x)
	if err != nil || d.Saved != nil || len(d.Stays) != 1 || d.Stays[0].Unit != "lift" || d.Stays[0].At.IsZero() || d.Stays[0].Lines[0].Names[0] != "SecretName" {
		t.Errorf("after the approval: %+v %+v %v", d.Saved, d.Stays, err)
	}
	filepath.WalkDir(e.b.State, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "71.5") {
				t.Errorf("the value is in %s", p)
			}
		}
		return nil
	})
	head, _ := e.ws.Head(e.ctx)
	for p, b := range e.ws.commits[head].files {
		if strings.Contains(b, "SecretName") {
			t.Errorf("main has the name in %s", p)
		}
	}
}

// An approval of what the check no longer holds for keeps nothing of it.
func TestAnOldAnswerIsNotKeptWithTheApproval(t *testing.T) {
	e := savedSetup(t)
	e.f.stays = true
	x := e.inReview(lift("x"))
	e.one()
	e.f.starts("lift", "run-2", e.get(x).Base)
	e.approveOnTheCard(x)
	if r := e.get(x); r.Stays != nil {
		t.Errorf("%+v", r.Stays)
	}
}

func (e *savedEnv) approveOnTheCard(id string) {
	e.t.Helper()
	d, err := e.s.Get(e.ctx, front, id)
	if err == nil {
		_, err = e.s.Approve(e.ctx, front, id, api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree})
	}
	if err != nil {
		e.t.Fatal(err)
	}
}

// An answer is from one run of the unit, on the version that the change was made on.
func TestAnOldAnswerDoesNotStay(t *testing.T) {
	e := savedSetup(t)
	x := e.inReview(lift("x"))
	e.one()
	e.wants(x, secret)
	base := e.get(x).Base
	e.ws.mu.Lock()
	another := e.ws.put(base, clone(e.ws.commits[base].files), "another", nil)
	e.ws.mu.Unlock()
	// Another commit of the change, or another version below it.
	for what, change := range map[string]func(*store.Request){
		"commit": func(r *store.Request) { r.Rounds = []store.Round{{N: 2, Commit: another}} },
		"base":   func(r *store.Request) { r.Base = another },
	} {
		r := e.get(x)
		change(&r)
		if got := e.b.SavedChecks(e.ctx, r); len(got) != 1 || got[0].Why != contract.SavedChecking {
			t.Errorf("another %s: %+v", what, got)
		}
	}
	// The same version was started anew: made again.
	e.f.starts("lift", "run-2", base)
	e.wants(x, "lift checking:")
	if res, _ := e.s.Lost(e.ctx, front, x); len(res.Units) != 0 {
		t.Errorf("the old values are still given: %+v", res)
	}
	e.one()
	e.wants(x, secret)
	// Another change was applied to it.
	files := clone(e.ws.commits[base].files)
	files["units/lift/nautilus.yaml"] = "name: other\n"
	e.ws.mu.Lock()
	other := e.ws.put(base, files, "other", nil)
	e.ws.mu.Unlock()
	e.ws.main = other
	e.f.starts("lift", "run-3", other)
	e.wants(x, "lift checking:")
	e.one()
	e.wants(x, "lift moved:")
	if n := e.f.count(); n != 2 {
		t.Errorf("checked %d times", n)
	}
	// A change elsewhere, or of the unit's notes, is no other version.
	files = clone(e.ws.commits[base].files)
	files["units/lift/README.md"], files["units/overview/nautilus.yaml"] = "x", "x"
	e.ws.mu.Lock()
	other = e.ws.put(base, files, "elsewhere", nil)
	e.ws.main = other
	e.ws.mu.Unlock()
	e.f.starts("lift", "run-4", other)
	e.one()
	e.wants(x, secret)
	// Nobody can compare the two.
	e.f.starts("lift", "run-5", "no such commit")
	e.one()
	e.wants(x, "lift trouble:")
	// After a restart of Cuttle there is none, and it is made again.
	e.f.starts("lift", "run-6", base)
	e.b.mu.Lock()
	e.b.savedBy = map[string]savedCheck{}
	e.b.mu.Unlock()
	e.wants(x, " checking:")
	e.one()
	e.wants(x, secret)
}

func TestUnitsWithNothingToLoseHaveNoLine(t *testing.T) {
	e := savedSetup(t)
	e.f.quiet = true
	x := e.inReview(lift("x"))
	e.one()
	e.wants(x, "")
	e.f.quiet = false
	e.f.runs = map[string][2]string{} // it doesn't run, and has something saved
	e.one()
	e.wants(x, "lift down:")
	head, _ := e.ws.Head(e.ctx)
	e.f.starts("lift", "run-2", head)
	y := e.checked(map[string]string{"units/lift/notes.md": "x", "units/lift/tests/a_test.yaml": "x"})
	for range 5 { // y's checks and the two answers, in any order
		if _, err := e.b.Step(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	e.wants(x, secret)
	e.want(y, store.Review)
	e.wants(y, "")
	for _, a := range e.f.asked {
		if strings.HasPrefix(a, y) {
			t.Error("a change that doesn't restart the unit was checked")
		}
	}
}

// An approval while it runs is not held up, and nothing of it is kept.
func TestAnApprovalCutsTheCheckShort(t *testing.T) {
	e := savedSetup(t)
	x := e.inReview(lift("x"))
	e.f.entered = make(chan string, 9)
	ch := make(chan error, 1)
	go func() { _, err := e.b.Step(e.ctx); ch <- err }()
	select {
	case <-e.f.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no check")
	}
	e.ok(e.approve(x))
	e.b.Wake()
	select {
	case err := <-ch:
		e.ok(err)
	case <-time.After(watchEvery / 2):
		t.Fatal("the check wasn't stopped")
	}
	if len(e.b.savedBy) != 0 {
		t.Error("an answer was kept")
	}
	e.f.entered = nil
	for e.get(x).State != store.Applied {
		e.one()
	}
}

// A revert goes first, and what is on its way to the plant too.
func TestARevertGoesBeforeTheCheck(t *testing.T) {
	e := savedSetup(t)
	done := e.onPlant(lift("done"))
	x := e.inReview(lift("x"))
	rev := e.revert(done)
	n := e.f.count()
	for e.get(rev).State != store.Review {
		e.one()
		if e.get(rev).State != store.Review && e.f.count() != n {
			t.Fatal("a check ran before the revert's own")
		}
	}
	for strings.Contains(e.says(x), "checking") || strings.Contains(e.says(rev), "checking") {
		e.one()
	}
}

// onMain puts a commit with these files on main, on top of what it has. An empty one is removed.
func (e *savedEnv) onMain(change map[string]string) string {
	e.ws.mu.Lock()
	defer e.ws.mu.Unlock()
	files := clone(e.ws.commits[e.ws.main].files)
	for k, v := range change {
		if files[k] = v; v == "" {
			delete(files, k)
		}
	}
	e.ws.main = e.ws.put(e.ws.main, files, "on main", nil)
	return e.ws.main
}

// An approval puts the change on what main has. While the unit runs something else than that, no
// answer is true of it: "they fit" would be the worst one.
func TestNoAnswerWhileMainHasSomethingElse(t *testing.T) {
	e := savedSetup(t)
	x := e.inReview(lift("x"))
	e.one()
	e.wants(x, secret)
	// Files that don't restart the unit, and another unit's, change nothing.
	e.onMain(map[string]string{"units/lift/README.md": "x", "units/overview/nautilus.yaml": "x", "units/lift/tests/a_test.yaml": "x"})
	e.wants(x, secret)
	n := e.f.count()
	if did, err := e.b.Step(e.ctx); did || err != nil || e.f.count() != n {
		t.Fatalf("looked again: %v %v", did, err)
	}
	// A change that was put back: main keeps it, and the unit runs what it ran.
	other := e.onMain(map[string]string{"units/lift/nautilus.yaml": "name: other\n"})
	e.wants(x, "lift checking:") // at once
	if res, _ := e.s.Lost(e.ctx, front, x); len(res.Units) != 0 {
		t.Errorf("the old values are still given: %+v", res)
	}
	e.one()
	e.wants(x, "lift moved:")
	// A change made on it is on what main has, but not on what the unit runs.
	y := e.inReview(map[string]string{"units/lift/other.st": "y"})
	e.one()
	e.wants(y, "lift moved:")
	// The unit runs it after all: y can be checked, and x is on an older version.
	e.f.starts("lift", "run-2", other)
	e.one()
	e.one()
	e.wants(y, secret)
	e.wants(x, "lift moved:")
	if e.f.count() != n+1 {
		t.Errorf("loaded %d times", e.f.count()-n)
	}
	// Or it is taken back on main: then x can be.
	head, _ := e.ws.Head(e.ctx)
	e.onMain(map[string]string{"units/lift/nautilus.yaml": e.ws.commits[e.get(x).Base].files["units/lift/nautilus.yaml"]})
	e.f.starts("lift", "run-3", e.get(x).Base)
	e.one()
	e.one()
	e.wants(x, secret)
	e.wants(y, "lift moved:")
	// It is down: that is the reason, whatever main has.
	e.f.mu.Lock()
	e.f.runs = map[string][2]string{}
	e.f.mu.Unlock()
	e.one()
	e.one()
	e.wants(x, "lift down:")
	e.wants(y, "lift down:")
	// Nobody can tell what main has.
	e.b.WS = noHead{e.ws}
	e.wants(x, " trouble:")
	if did, err := e.b.Step(e.ctx); did || err != nil {
		t.Errorf("%v %v (main was at %s)", did, err, head)
	}
}

// main moves while the check runs: its answer is of what was there before.
func TestMainMovesDuringTheCheck(t *testing.T) {
	e := savedSetup(t)
	x := e.inReview(lift("x"))
	e.f.during = func() { e.onMain(map[string]string{"units/lift/nautilus.yaml": "name: other\n"}) }
	e.one()
	e.f.during = nil
	if e.f.count() != 1 {
		t.Fatal("no check")
	}
	e.wants(x, "lift checking:")
	e.one()
	e.wants(x, "lift moved:")
}

// Right after a start, what is known to be saved can be from before it.
func TestNoAnswerRightAfterAStart(t *testing.T) {
	e := savedSetup(t)
	x := e.inReview(lift("x"))
	began := time.Now().Add(-savedSettles + 1500*time.Millisecond)
	e.f.began = map[string]time.Time{"lift": began}
	if did, err := e.b.Step(e.ctx); did || err != nil || e.f.count() != 0 {
		t.Fatalf("%v %v, %d checks", did, err, e.f.count())
	}
	e.wants(x, " checking:")
	if !e.b.savedDue.Equal(began.Add(savedSettles)) {
		t.Errorf("looks again at %s", e.b.savedDue)
	}
	time.Sleep(time.Until(e.b.savedDue))
	e.one()
	e.wants(x, secret)
	if _, err := e.b.Step(e.ctx); err != nil || !e.b.savedDue.IsZero() {
		t.Errorf("%v, and it looks again at %s", err, e.b.savedDue)
	}
}

// noDiffTo can't say what a commit has.
type noDiffTo struct {
	*memWS
	to string
}

func (w noDiffTo) Diff(ctx context.Context, from, to string) ([]api.FileDiff, error) {
	if to == w.to {
		return nil, errors.New("git broke")
	}
	return w.memWS.Diff(ctx, from, to)
}

// What main has can't be read: that isn't "all fits".
func TestNoAnswerWhenMainIsUnread(t *testing.T) {
	e := savedSetup(t)
	x := e.inReview(lift("x"))
	head := e.onMain(map[string]string{"units/lift/nautilus.yaml": "name: other\n"})
	e.b.WS = noDiffTo{e.ws, head}
	e.one()
	e.wants(x, "lift trouble:")
	if e.f.count() != 0 {
		t.Error("it was loaded")
	}
}

// savedPlant is a plant of lift and tank under the real reconciler, whose units have something
// saved. A tank with a file "bad" is unwell, until it is cured.
type savedPlant struct {
	*units
	*fakeSaved
	cured bool
}

func (p *savedPlant) Run(unit string) (run, commit string, began time.Time) {
	if c := p.units.runs[unit]; c != "" {
		return fmt.Sprintf("run-%d", len(p.got[unit])), c, began
	}
	return "", "", began
}

func (p *savedPlant) Has(unit string) (string, bool) {
	if p.units.runs[unit] == "" {
		return contract.SavedDown, true
	}
	return "", true
}

func (p *savedPlant) Health(_ context.Context, unit string) error {
	if _, bad := p.ws.commits[p.units.runs[unit]].files["units/"+unit+"/bad.yaml"]; bad && !p.cured {
		return errors.New("unwell")
	}
	return nil
}

func savedPlantSetup(t *testing.T) (*savedEnv, *savedPlant) {
	e := savedSetup(t)
	head, _ := e.ws.Head(e.ctx)
	p := &savedPlant{fakeSaved: e.f, units: &units{ws: e.ws, got: map[string][]string{}, runs: map[string]string{"lift": head, "tank": head}}}
	e.f.wants = func(string) ([]string, error) { return []string{"lift", "tank"}, nil }
	(&cutEnv{orderEnv: e.orderEnv}).real(p)
	e.b.Applier.(*reconcile.Reconciler).HealthWait = time.Millisecond
	e.b.Saved = p
	return e, p
}

// ends approves id and steps until it has ended.
func (e *savedEnv) ends(id string, s store.State) {
	e.t.Helper()
	e.ok(e.approve(id))
	for !e.get(id).State.Terminal() {
		e.one()
	}
	e.want(id, s)
}

// A change of tank failed and was put back: main keeps it. An approval of a change that isn't
// about tank puts it on tank after all, and the card says so before.
func TestTheCardSaysWhichOtherUnitsAnApprovalRestarts(t *testing.T) {
	e, p := savedPlantSetup(t)
	w := e.inReview(lift("w")) // made before the change that fails
	e.one()
	note := e.inReview(map[string]string{"units/tank/NOTES.md": "x"})
	e.one()
	e.wants(w, secret)
	e.wants(note, "")
	e.ends(e.inReview(map[string]string{"units/tank/bad.yaml": "x"}), store.ApplyFailed)
	for _, id := range []string{w, note} { // at once, without a new round
		if s := e.says(id); !strings.Contains(s, "tank along:") {
			t.Fatalf("right after it the card of %s says %q", id, s)
		}
	}
	for did := true; did; {
		var err error
		did, err = e.b.Step(e.ctx)
		e.ok(err)
	}
	e.wants(w, secret+"; tank along:")
	e.wants(note, "tank along:")
	n := e.f.count()
	if did, err := e.b.Step(e.ctx); did || err != nil || e.f.count() != n {
		t.Errorf("looked again: %v %v", did, err)
	}
	// A unit with nothing saved has no line; there is none for a unit that main doesn't want here.
	p.fakeSaved.wants = func(string) ([]string, error) { return []string{"lift"}, nil }
	e.b.savedOn = nil
	e.wants(w, secret)
	p.fakeSaved.wants = func(string) ([]string, error) { return []string{"lift", "tank"}, nil }
	e.b.savedOn = nil

	p.cured = true
	was := len(p.got["tank"])
	e.ends(w, store.Applied)
	if got := p.got["tank"][was:]; !slices.Equal(got, []string{"stopped", "started"}) {
		t.Fatalf("tank: %v, so this test shows nothing", got)
	}
	e.wants(note, "") // tank runs what main has
}

// Which units have a line although the change isn't about them, and which don't.
func TestOtherUnitsOnTheCard(t *testing.T) {
	e := savedSetup(t)
	e.f.wants = func(string) ([]string, error) { return []string{"lift", "overview"}, nil }
	base, _ := e.ws.Head(e.ctx)
	e.f.starts("overview", "o-1", base)
	x := e.inReview(lift("x"))
	e.one()
	e.wants(x, secret)
	// main has something else for it, but nothing that restarts it, or for every unit alike: each
	// goes on with its own files as they were.
	e.onMain(map[string]string{"units/overview/README.md": "x", "units/overview/tests/a_test.yaml": "x", "shared/limits.yaml": "x"})
	e.wants(x, secret)
	head := e.onMain(map[string]string{"units/overview/nautilus.yaml": "name: other\n"})
	e.wants(x, "lift : SecretName; overview along:")
	e.f.empty["overview"] = true
	e.wants(x, secret)
	e.f.empty["overview"] = false
	// It takes it over after all, and then it is down.
	e.f.starts("overview", "o-2", head)
	e.wants(x, secret)
	e.f.starts("overview", "", "")
	e.wants(x, "lift : SecretName; overview down:")
	e.f.empty["overview"] = true
	e.wants(x, secret)
	e.f.empty["overview"] = false
	// Nobody can compare the two: a line, for a restart is what the reconciler does then.
	e.f.starts("overview", "o-3", "no such commit")
	e.wants(x, "lift : SecretName; overview trouble:")
	// Only the change wants it here.
	e.f.starts("overview", "", "")
	own := lastCommit(e.get(x))
	e.f.wants = func(c string) ([]string, error) {
		if c == own {
			return []string{"lift", "overview"}, nil
		}
		return []string{"lift"}, nil
	}
	e.b.savedOn = nil
	e.wants(x, "lift : SecretName; overview down:")
	// Only main wants it here: another change brought it since this one was made.
	e.f.wants = func(c string) ([]string, error) {
		if c == own {
			return []string{"lift"}, nil
		}
		return []string{"lift", "overview"}, nil
	}
	e.b.savedOn = nil
	e.wants(x, "lift : SecretName; overview down:")
	// Nobody knows which units there are.
	e.f.wants = func(string) ([]string, error) { return nil, errors.New("no system.yaml") }
	e.b.savedOn = nil
	e.wants(x, " trouble:")
}

// A swap of a unit's programs is no new run, and still another version.
func TestAnAnswerDoesNotOutliveASwap(t *testing.T) {
	e := savedSetup(t)
	base, _ := e.ws.Head(e.ctx)
	head := e.onMain(map[string]string{"units/lift/more.st": "x"})
	x := e.inReview(map[string]string{"units/lift/other.st": "x"})
	e.one()
	e.wants(x, "lift moved:")
	e.f.starts("lift", "run-1", head)
	e.wants(x, "lift checking:")
	e.one()
	e.wants(x, secret)
	e.f.starts("lift", "run-1", base)
	e.wants(x, "lift checking:")
}

type noExport struct{ *memWS }

func (noExport) Export(context.Context, string, string) error { return errors.New("git broke") }

// A git error is no answer for good: Cuttle tries again, and not all the time.
func TestAGitErrorIsTriedAgain(t *testing.T) {
	for _, what := range []string{"the change", "main", "the export"} {
		t.Run(what, func(t *testing.T) {
			e := savedSetup(t)
			x := e.inReview(lift("x"))
			head := e.onMain(map[string]string{"units/lift/README.md": "x"})
			to, says := head, "lift trouble:"
			if what == "the change" {
				to, says = lastCommit(e.get(x)), " trouble:"
			}
			e.b.WS = noDiffTo{e.ws, to}
			if what == "the export" {
				e.b.WS = noExport{e.ws}
			}
			e.one()
			if got := e.b.SavedChecks(e.ctx, e.get(x)); len(got) != 1 || got[0].Why != contract.SavedTrouble {
				t.Fatalf("%+v", got)
			}
			e.b.WS = e.ws
			if did, err := e.b.Step(e.ctx); did || err != nil {
				t.Fatalf("tried again at once: %v %v", did, err)
			}
			e.wants(x, says)
			if d := time.Until(e.b.savedDue); d < savedAgain/2 || d > savedAgain {
				t.Errorf("looks again in %s", d)
			}
			e.b.mu.Lock()
			c := e.b.savedBy[x]
			c.again = time.Now()
			e.b.savedBy[x] = c
			e.b.mu.Unlock()
			e.one()
			e.wants(x, secret)
			if _, err := e.b.Step(e.ctx); err != nil || !e.b.savedDue.IsZero() {
				t.Errorf("%v, and it looks again at %s", err, e.b.savedDue)
			}
		})
	}
}

// A revert is on the plant and its push still owed: the loop checks nothing then, and the card
// of another change of the unit doesn't go on saying what was true before.
func TestAnAnswerWhileARevertIsAheadOfItsPush(t *testing.T) {
	e := aheadCase(t, "checkmain")
	f := &fakeSaved{runs: map[string][2]string{}, wants: func(string) ([]string, error) { return []string{"lift"}, nil }}
	x := e.checked(map[string]string{"units/lift/other.st": "x"})
	r, err := e.st.Transition(x, store.Review, nil)
	e.ok(err)
	f.starts("lift", "run-1", e.p.runs)
	e.b.Saved = f
	e.b.mu.Lock()
	head, _ := e.ws.Head(e.ctx)
	e.b.savedBy[x] = savedCheck{commit: lastCommit(r), base: r.Base, head: head, units: map[string]savedUnit{
		"lift": {run: "run-1", commit: e.p.runs, say: true, check: contract.SavedCheck{Unit: "lift"}}}}
	e.b.mu.Unlock()
	if got := e.b.SavedChecks(e.ctx, r); len(got) != 1 || got[0].Why != "" || got[0].Lines != nil {
		t.Fatalf("before it: %+v", got)
	}
	e.ok(e.click(e.rv))
	e.one()
	if rv := e.want(e.rv, store.Applying); !rv.Ahead() || e.p.runs != rv.Merge {
		t.Fatalf("not ahead: %+v", rv)
	}
	for _, run := range []string{"run-1", "run-2"} { // swapped, or started anew
		f.starts("lift", run, e.p.runs)
		if got := e.b.SavedChecks(e.ctx, r); len(got) != 1 || got[0].Why != contract.SavedChecking {
			t.Errorf("%s: %+v", run, got)
		}
	}
}

// What an apply says of saved values names them, so nobody but a person at the front gets it: not from
// the card and not from the status. That a unit may run with a deleted one's stays,
// and that a put-back was not finished, without a name.
func TestNobodyElseGetsWhatAnApplySaysOfSavedValues(t *testing.T) {
	e := savedSetup(t)
	x := e.inReview(lift("x"))
	e.one()
	e.ok(e.approve(x))
	for e.get(x).State != store.Applied {
		e.one()
	}
	named := []contract.UndoneLine{{Kind: contract.LostGone, Names: []string{"SecretName"}, More: 2}}
	at := time.Date(2026, 12, 1, 2, 3, 4, 0, time.UTC)
	full := contract.UnitApply{Unit: "lift", OK: true, Commit: "c", Undone: &contract.Undone{At: at, Lines: named},
		Lost: &contract.Lost{N: 3, At: at, Lines: append(slices.Clone(named), contract.UndoneLine{Kind: contract.LostUntold, Names: []string{"SecretName"}, More: 2},
			contract.UndoneLine{Kind: contract.LostNotBack, Names: []string{"SecretName"}, More: 2})}, NotBack: true, Stays: &contract.Lost{At: at, Lines: named},
		PutBack: named, SetInit: named}
	plain := full
	plain.Unit, plain.NotBack, plain.Lost = "pump", false, &contract.Lost{At: at, Lines: named}
	if _, err := e.st.Update(x, func(r *store.Request) error {
		r.Apply = &contract.ApplyResult{OK: true, Units: []contract.UnitApply{full, plain}}
		r.Stays = []contract.UnitStays{{Unit: "lift", At: at, Lines: named}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.s.Status = func(context.Context) (api.InstanceStatus, error) {
		return api.InstanceStatus{Units: []api.UnitStatus{{Unit: "lift", LastApply: &full}, {Unit: "pump", LastApply: &plain}}}, nil
	}
	check := func(what string, got any, us ...contract.UnitApply) {
		t.Helper()
		b, _ := json.Marshal(got)
		if strings.Contains(string(b), "SecretName") || strings.Contains(string(b), "2026-12-01") {
			t.Errorf("%s: %s", what, b)
		}
		want := &contract.Lost{Lines: []contract.UndoneLine{{Kind: contract.LostUntold}, {Kind: contract.LostNotBack}}}
		if len(us) != 2 || !reflect.DeepEqual(us[0].Lost, want) || us[1].Lost != nil || !us[0].NotBack || us[1].NotBack || us[0].Commit != "c" || !us[0].OK {
			t.Errorf("%s: %+v", what, us)
		}
	}
	d, err := e.s.Get(e.ctx, agent, x)
	if err != nil || d.Apply == nil {
		t.Fatal(err)
	}
	check("the card", d, d.Apply.Units...)
	bare := e.s.bare(agent, e.get(x))
	check("the card without its diff", bare, bare.Apply.Units...)
	st, err := e.s.Instance(e.ctx, agent)
	if err != nil || len(st.Units) != 2 {
		t.Fatalf("%+v %v", st, err)
	}
	check("the status", st, *st.Units[0].LastApply, *st.Units[1].LastApply)

	if d, err = e.s.Get(e.ctx, front, x); err != nil || !reflect.DeepEqual(d.Apply.Units[0], full) || len(d.Stays) != 1 {
		t.Errorf("the front gets %+v %v", d.Apply, err)
	}
	if st, err = e.s.Instance(e.ctx, front); err != nil || !reflect.DeepEqual(*st.Units[0].LastApply, full) {
		t.Errorf("the front's status: %+v %v", st, err)
	}
	for _, c := range []api.Caller{{From: authz.Service, Service: "reef"}, {From: authz.Unit, Unit: "lift"}} {
		if d, err := e.s.Get(e.ctx, c, x); err == nil {
			t.Errorf("%s gets the card: %+v", c.From, d)
		}
	}
}

// The path of a run can have a # as well: only what comes after the last one is the count.
func TestARunWithAHashInItsPath(t *testing.T) {
	for _, x := range []struct {
		was, now string
		aside    bool
	}{{"/a#b/run1#0", "/a#b/run1#1", true}, {"/a#b/run1#0", "/a#b/run2#0", false}, {"/a/run1#0", "/a/run1#0", false}} {
		e := savedSetup(t)
		head, _ := e.ws.Head(e.ctx)
		e.f.starts("lift", x.was, head)
		id := e.inReview(lift("x"))
		e.one()
		e.f.starts("lift", x.now, head)
		if got := e.b.setAsideSince(e.get(id)); got != x.aside {
			t.Errorf("%s, then %s: %v", x.was, x.now, got)
		}
	}
}
