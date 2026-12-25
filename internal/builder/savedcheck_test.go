package builder

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// fakeSaved is a plant whose units run what runs says.
type fakeSaved struct {
	mu     sync.Mutex
	runs   map[string][2]string // unit: its run, its commit
	quiet  bool
	hidden string
	asked  []string
	// entered, when set, makes Check wait until its context ends.
	entered chan string
}

func (f *fakeSaved) Run(unit string) (string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs[unit][0], f.runs[unit][1]
}

func (f *fakeSaved) Hidden(context.Context, string) string { return f.hidden }

func (f *fakeSaved) Check(ctx context.Context, id, unit, dir string) (contract.SavedCheck, []api.LostValue, bool) {
	f.mu.Lock()
	f.asked = append(f.asked, id+" "+unit)
	entered := f.entered
	f.mu.Unlock()
	if entered != nil {
		entered <- id
		<-ctx.Done()
	}
	if _, err := os.Stat(filepath.Join(dir, "units", unit)); err != nil {
		return contract.SavedCheck{Why: contract.SavedTrouble}, nil, true
	}
	return contract.SavedCheck{Lines: []contract.UndoneLine{{Kind: contract.LostType, Names: []string{"SecretName"}}}},
		[]api.LostValue{{Kind: contract.LostType, Name: "SecretName", Was: "71.5"}}, !f.quiet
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
	e := &savedEnv{withdrawSetup(t), &fakeSaved{runs: map[string][2]string{}}}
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

// An answer is from one run of the unit, on the version that the change was made on.
func TestAnOldAnswerDoesNotStay(t *testing.T) {
	e := savedSetup(t)
	x := e.inReview(lift("x"))
	e.one()
	e.wants(x, secret)
	base := e.get(x).Base
	// Another commit of the change, or another version below it.
	for what, change := range map[string]func(*store.Request){
		"commit": func(r *store.Request) { r.Rounds = []store.Round{{N: 2, Commit: "other"}} },
		"base":   func(r *store.Request) { r.Base = "other" },
	} {
		r := e.get(x)
		change(&r)
		if got := e.b.SavedChecks(r); len(got) != 1 || got[0].Why != contract.SavedChecking {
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
	e.f.runs = map[string][2]string{} // it doesn't run
	e.one()
	e.wants(x, "")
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
