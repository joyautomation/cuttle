package builder

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
	if want := []contract.UndoneLine{{Kind: contract.PutInit, Names: []string{"SecretName"}}}; u.PutBack != nil || !reflect.DeepEqual(u.SetInit, want) {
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

// main has a file of the unit that the change lacks, one that restarts nothing. No round brings
// that into the change, only the approval does: so what that makes is what is checked.
func TestATickIsForWhatTheApprovalMakes(t *testing.T) {
	e, x := initSetup(t)
	var note, own string
	e.f.loads = func(dir string) {
		n, _ := os.ReadFile(filepath.Join(dir, "units/lift/NOTES.md"))
		o, _ := os.ReadFile(filepath.Join(dir, liftMain))
		note, own = string(n), string(o)
	}
	commit := lastCommit(e.get(x))
	for _, text := range []string{"one", "two"} { // and once more, with main at another one
		n := e.f.count()
		e.onMain(map[string]string{"units/lift/NOTES.md": text})
		e.wants(x, "lift checking:")
		var w *store.WrongStateError
		if err := e.approves(x, "i1"); !errors.As(err, &w) || w.Why != whyPutUnknown || len(e.f.kept) != 0 {
			t.Errorf("the tick for another version: %v", err)
		}
		e.one()
		if e.f.count() != n+1 || note != text || own != e.ws.file(commit, liftMain) || own == "" {
			t.Errorf("%d loads, with the note %q and the change's file %q", e.f.count()-n, note, own)
		}
	}
	if r := e.get(x); lastCommit(r) != commit || len(r.Rounds) != 1 {
		t.Errorf("the check changed the request: %+v", r.Rounds)
	}
	e.onMain(map[string]string{"units/overview/NOTES.md": "x", "README.md": "x"}) // no file of the unit
	n := e.f.count()
	res, err := e.s.Lost(e.ctx, front, x)
	if vs := res.Units["lift"].Values; err != nil || len(vs) != 1 || vs[0].Tick != "i1" || e.f.count() != n {
		t.Fatalf("%+v %v", res, err)
	}
	e.ok(e.approves(x, "i1"))
}

// It doesn't go onto main: there is nothing to tick, and the card says why.
func TestNoTickForAChangeThatDoesNotGoOntoMain(t *testing.T) {
	e := savedSetup(t)
	e.f.stays = true
	e.f.fakePutBack = fakePutBack{initTick: "i1", became: contract.PutDone}
	x := e.inReview(map[string]string{"units/lift/x.st": "x", "units/lift/NOTES.md": "mine"})
	e.one()
	e.onMain(map[string]string{"units/lift/NOTES.md": "theirs"})
	e.one()
	e.wants(x, "lift moved:")
	if res, err := e.s.Lost(e.ctx, front, x); err != nil || len(res.Units) != 0 {
		t.Errorf("%+v %v", res, err)
	}
	e.onMain(map[string]string{"units/lift/NOTES.md": "mine"})
	e.wants(x, "lift checking:")
	e.one()
	if res, err := e.s.Lost(e.ctx, front, x); err != nil || len(res.Units["lift"].Values) != 1 {
		t.Errorf("it goes on now: %+v %v", res, err)
	}
}

// A revert is made again at its approval, and not rebased.
func TestARevertIsCheckedAsTheApprovalMakesIt(t *testing.T) {
	e, r := putSetup(t)
	seen := map[string]bool{}
	e.f.loads = func(dir string) {
		filepath.WalkDir(filepath.Join(dir, "units/lift"), func(p string, d fs.DirEntry, err error) error {
			seen[filepath.Base(p)] = true
			return err
		})
	}
	_, on, _ := e.f.Run("lift")
	e.onMain(map[string]string{"units/lift/NOTES.md": "x"})
	e.f.starts("lift", "run-9", on)
	e.one()
	if rq := e.get(r); !seen["NOTES.md"] || len(rq.Rounds) != 1 {
		t.Errorf("loaded %v, %d rounds", seen, len(rq.Rounds))
	}
}
