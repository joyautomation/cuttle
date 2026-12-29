package builder

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// initSetup has a change in review that gives SecretName a new initial value, which can be ticked.
func initSetup(t *testing.T) (*savedEnv, string) {
	e := savedSetup(t)
	e.f.stays = true
	e.f.fakePutBack = fakePutBack{initTick: "i1", became: contract.PutDone}
	x := e.inReview(lift("x"))
	e.one()
	return e, x
}

func TestANewInitialValueGoesWithTheApproval(t *testing.T) {
	e, x := initSetup(t)
	res, err := e.s.Lost(e.ctx, front, x)
	if vs := res.Units["lift"].Values; err != nil || len(vs) != 1 || vs[0].Tick != "i1" {
		t.Fatalf("%+v %v", res, err)
	}
	d, err := e.s.Get(e.ctx, front, x)
	if b, _ := json.Marshal(d); err != nil || strings.Contains(string(b), "i1\"") {
		t.Errorf("the request itself has the tick: %s %v", b, err)
	}
	var w *store.WrongStateError
	if err := e.approves(x, "i0"); !errors.As(err, &w) || w.Why != whyPutChanged || len(e.f.kept) != 0 {
		t.Errorf("another tick: %v", err)
	}
	e.f.hidden = "sign-in"
	if err := e.approves(x, "i1"); !errors.As(err, &w) || len(e.f.kept) != 0 {
		t.Errorf("a tick for a value that isn't shown: %v", err)
	}
	e.f.hidden = ""
	r := e.get(x)
	l := r.Latest()
	if _, err := e.s.Approve(e.ctx, agent, x, api.ApproveBody{Round: l.N, Commit: l.Commit, Tree: l.Tree, PutBack: []string{"i1"}}); err == nil || len(e.f.kept) != 0 {
		t.Errorf("an agent: %v", err)
	}
	e.ok(e.approves(x, "i1"))
	res, err = e.s.Lost(e.ctx, front, x)
	if err != nil || res.Chosen != nil || !reflect.DeepEqual(res.ChosenInit, map[string][]string{"lift": {"SecretName"}}) {
		t.Errorf("on its way the card gets %+v %v", res, err)
	}
	for e.get(x).State != store.Applied {
		e.one()
	}
	r = e.get(x)
	if want := []string{"lift " + x + " " + r.Merge}; !reflect.DeepEqual(e.f.used, want) {
		t.Errorf("followed: %v, want %v", e.f.used, want)
	}
	u := r.Apply.Units[0]
	if want := []contract.UndoneLine{{Kind: contract.PutDone, Names: []string{"SecretName"}}}; u.PutBack != nil || !reflect.DeepEqual(u.SetInit, want) {
		t.Errorf("the result: old values %+v, new initial ones %+v", u.PutBack, u.SetInit)
	}
	e.b.Step(e.ctx)
	if len(e.f.kept) != 0 {
		t.Errorf("left: %v", e.f.kept)
	}
}

// The unit got the new one while the card was open: there is nothing to say, and nothing is kept.
func TestAValueThatIsInStepByNow(t *testing.T) {
	e, x := initSetup(t)
	e.f.inStep = true
	d, err := e.s.Get(e.ctx, front, x)
	if err != nil || len(d.Saved) != 1 || len(d.Saved[0].Stays) != 0 {
		t.Errorf("%+v %v", d.Saved, err)
	}
	if err := e.approves(x, "i1"); err == nil || len(e.f.kept) != 0 {
		t.Errorf("the tick from before: %v", err)
	}
	e.ok(e.approves(x))
	if r := e.get(x); r.Stays != nil {
		t.Errorf("the request keeps %+v", r.Stays)
	}
}

// A revert can offer both for one name.
func TestAnOldAndANewInitialValueOfOneName(t *testing.T) {
	e, r := putSetup(t)
	e.f.initTick = "i1"
	e.b.mu.Lock()
	c := e.b.savedBy[r]
	u := c.units["lift"]
	u.stays = fakeStays{e.f}
	c.units["lift"] = u
	e.b.mu.Unlock()
	var w *store.WrongStateError
	if err := e.approves(r, "t1", "i1"); !errors.As(err, &w) || !strings.Contains(w.Why, "two values of SecretName") || len(e.f.kept) != 0 {
		t.Errorf("both: %v", err)
	}
	e.ok(e.approves(r, "i1"))
	if k := e.f.kept["lift "+r]; len(k.Inits) != 1 || len(k.Names) != 0 {
		t.Errorf("%+v", k)
	}
}

func TestWhatTheResultSaysOfANewInitialValueInAFailedApply(t *testing.T) {
	e, x := initSetup(t)
	e.ok(e.approves(x, "i1"))
	r := e.get(x)
	res := contract.ApplyResult{Units: []contract.UnitApply{{Unit: "lift", RolledBack: true}}}
	e.b.tellPutBack(r, &res)
	if u := res.Units[0]; u.PutBack != nil || len(u.SetInit) != 1 || u.SetInit[0].Kind != contract.PutUndone {
		t.Errorf("%+v", u)
	}
	r.Apply = &res // tried once more
	again := contract.ApplyResult{Units: []contract.UnitApply{{Unit: "lift", OK: true}}}
	e.b.tellPutBack(r, &again)
	if !reflect.DeepEqual(again.Units[0].SetInit, res.Units[0].SetInit) {
		t.Errorf("the next try forgets it: %+v", again.Units[0])
	}
}
