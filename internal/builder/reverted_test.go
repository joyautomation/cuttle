package builder

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// reverted is what the card of id gets about lift: "" for nothing.
func (e *savedEnv) reverted(id string) string {
	e.t.Helper()
	res, err := e.s.Lost(e.ctx, front, id)
	e.ok(err)
	l, ok := res.Reverted["lift"]
	if !ok {
		return ""
	}
	s := l.Why
	if l.Some {
		s += "some"
	}
	if s == "" && len(l.Values) == 0 {
		return "an empty list"
	}
	for _, v := range l.Values {
		s += v.Was
	}
	return s
}

// result is what the apply of id says about lift.
func (e *savedEnv) result(id string, u contract.UnitApply) {
	e.t.Helper()
	u.Unit = "lift"
	_, err := e.st.Update(id, func(x *store.Request) error {
		x.Apply = &contract.ApplyResult{Units: []contract.UnitApply{{Unit: "tank", OK: true}, u}}
		return nil
	})
	e.ok(err)
}

// The list is that of the start that brought the change: not of one before it, of a restart on
// it, or of a later change.
func TestTheCardOfARevertHasTheListOfTheRightStart(t *testing.T) {
	e := savedSetup(t)
	base, _ := e.ws.Head(e.ctx)
	early := e.onPlant(lift("early"))
	x := e.onPlant(lift("x"))
	note := e.onPlant(map[string]string{"units/lift/NOTES.md": "x"})
	later := e.onPlant(lift("later"))
	at := func(id string) string { return e.get(id).Merge }
	r := e.revert(note)
	e.one() // its round
	e.one() // its checks
	e.want(r, store.Review)
	e.f.lists = []contract.LostList{{From: base, To: at(note)}}
	if s := e.reverted(r); s != "" {
		t.Errorf("a note lost %q", s)
	}
	_, err := e.s.Reject(e.ctx, front, r, api.RejectBody{})
	e.ok(err)
	for e.get(r).State != store.Rejected {
		e.one()
	}
	r = e.revert(later)
	e.one()
	e.one()
	e.want(r, store.Review)
	e.result(later, contract.UnitApply{}) // it failed, and came along with another
	for _, c := range []struct {
		what  string
		lists []contract.LostList
		want  string
	}{
		{"the start that brought it", []contract.LostList{{From: base, To: at(early)}, {From: at(early), To: at(x)}, {From: at(x), To: at(later)}}, "71.2"},
		{"with others", []contract.LostList{{From: at(early), To: at(later)}}, "71.0"},
		{"the first of two", []contract.LostList{{From: at(x), To: at(later)}, {From: at(x), To: at(later)}}, "71.0"},
		{"a restart on it", []contract.LostList{{From: at(later), To: at(later)}}, ""},
		{"only older ones", []contract.LostList{{From: base, To: at(early)}, {From: at(early), To: at(x)}}, ""},
		{"none", nil, ""},
		{"a commit that git doesn't have", []contract.LostList{{From: "no such commit", To: at(later)}}, api.RevertedTrouble},
		{"such a one before", []contract.LostList{{From: base, To: "no such commit"}, {From: "no such commit", To: at(x)}, {From: at(x), To: at(later)}}, "71.2"},
		{"such a one, and it came later or not at all", []contract.LostList{{From: base, To: "no such commit"}, {From: at(early), To: at(x)}}, ""},
		{"such a one after it", []contract.LostList{{From: at(later), To: at(later)}, {From: base, To: "no such commit"}}, ""},
		{"such a one, and then it was there", []contract.LostList{{From: at(early), To: at(x)}, {From: at(x), To: "no such commit"}, {From: at(later), To: at(later)}}, api.RevertedTrouble},
		{"its list can't be read", []contract.LostList{{From: at(x), To: at(later), Unread: true}}, api.RevertedTrouble},
		{"another one can't", []contract.LostList{{From: base, To: at(early), Unread: true}, {From: at(later), To: at(later), Unread: true}}, ""},
		{"nobody knows whose, and it came later", []contract.LostList{{Unread: true}, {From: at(x), To: at(later)}}, "71.1"},
		{"nobody knows whose, and it isn't there after", []contract.LostList{{Unread: true}, {From: base, To: at(x)}}, ""},
		{"nobody knows whose", []contract.LostList{{From: base, To: at(x)}, {Unread: true}}, api.RevertedTrouble},
		{"unread, without the one before", []contract.LostList{{To: at(later), Unread: true}}, api.RevertedTrouble},
	} {
		e.f.lists = c.lists
		if s := e.reverted(r); s != c.want {
			t.Errorf("%s: %q, want %q", c.what, s, c.want)
		}
	}
	if e.f.lists = []contract.LostList{{To: at(later)}}; e.reverted(r) != "" {
		t.Error("nobody knows what ran before, and the card has that list")
	}
	// Its own apply went well: what that says counts, and no other list.
	when := time.Date(2026, 12, 20, 14, 2, 0, 0, time.UTC)
	lost := func(kind string) *contract.Lost {
		return &contract.Lost{N: 7, At: when, Lines: []contract.UndoneLine{{Kind: kind}}}
	}
	along := contract.LostList{N: 6, At: when, From: at(x), To: at(later)}
	mine := contract.LostList{N: 7, At: when, To: at(later)} // an older Cuttle's, without From
	other := contract.LostList{N: 7, At: when.Add(time.Second), From: at(x), To: at(later)}
	for _, c := range []struct {
		what  string
		u     contract.UnitApply
		lists []contract.LostList
		want  string
	}{
		{"its own list", contract.UnitApply{OK: true, Lost: lost(contract.LostGone)}, []contract.LostList{along, other, mine}, "71.2"},
		{"its own list can't be read", contract.UnitApply{OK: true, Lost: lost(contract.LostGone)}, []contract.LostList{along, {N: 7, Unread: true}}, api.RevertedTrouble},
		{"it started on nothing", contract.UnitApply{OK: true, Lost: &contract.Lost{Lines: []contract.UndoneLine{{Kind: contract.LostAll}}}}, []contract.LostList{along}, "some"},
		{"it wasn't compared, and there is no list", contract.UnitApply{OK: true, Lost: lost(contract.LostNotCompared)}, nil, "some"},
		{"it lost some without a name, and the list is gone", contract.UnitApply{OK: true, Lost: lost(contract.LostSome)}, nil, "some"},
		{"it saves nothing, and the list is gone", contract.UnitApply{OK: true, Lost: lost(contract.LostNoStore)}, nil, ""},
		{"it ran it already", contract.UnitApply{OK: true, Action: contract.ActionNone}, []contract.LostList{along}, "71.0"},
		{"it lost nothing", contract.UnitApply{OK: true}, []contract.LostList{along, mine}, ""},
		{"its list is gone", contract.UnitApply{OK: true, Lost: lost(contract.LostGone)}, []contract.LostList{along, other}, api.RevertedGone},
		{"a substitute is no saved value", contract.UnitApply{OK: true, Lost: lost(contract.LostSubstitute)}, nil, ""},
		{"it failed", contract.UnitApply{}, []contract.LostList{mine, along}, "71.1"},
		{"it was put back", contract.UnitApply{OK: true, RolledBack: true}, []contract.LostList{along}, "71.0"},
	} {
		e.result(later, c.u)
		e.f.lists = c.lists
		if s := e.reverted(r); s != c.want {
			t.Errorf("%s: %q, want %q", c.what, s, c.want)
		}
	}
	e.result(later, contract.UnitApply{})
	e.f.lostErr = errors.New("git broke")
	if s := e.reverted(r); s != api.RevertedTrouble {
		t.Errorf("an error: %q", s)
	}
}

func TestOnlyAPersonGetsWhatTheRevertedChangeLost(t *testing.T) {
	e := savedSetup(t)
	base, _ := e.ws.Head(e.ctx)
	x := e.onPlant(lift("x"))
	e.result(x, contract.UnitApply{})
	e.f.lists = []contract.LostList{{From: base, To: e.get(x).Merge}}
	other := e.inReview(lift("other"))
	if s := e.reverted(other); s != "" {
		t.Errorf("no revert, and its card has %q", s)
	}
	r := e.revert(x)
	e.one()
	e.one()
	e.want(r, store.Review)
	if s := e.reverted(r); s != "71.0" {
		t.Fatalf("got %q", s)
	}
	for _, c := range []api.Caller{agent, {From: authz.Service}, {From: authz.Runner}} {
		if res, err := e.s.Lost(e.ctx, c, r); err == nil || res.Reverted != nil {
			t.Errorf("%s got %+v", c.From, res)
		}
	}
	d, err := e.s.Get(e.ctx, agent, r)
	if b, _ := json.Marshal(d); err != nil || strings.Contains(string(b), "SecretName") {
		t.Errorf("an agent gets it: %v", err)
	}
	e.ok(e.approve(r))
	for e.get(r).State != store.Applied {
		e.one()
	}
	if s := e.reverted(r); s != "" {
		t.Errorf("after the approval: %q", s)
	}
	filepath.WalkDir(e.b.State, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "SecretName") || strings.Contains(string(b), "71.0") {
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
}

// Git's trouble is that of one look: the next asks again.
func TestAGitThatDoesNotAnswerIsAskedAgain(t *testing.T) {
	e := savedSetup(t)
	base, _ := e.ws.Head(e.ctx)
	x := e.onPlant(lift("x"))
	r := e.revert(x)
	e.one()
	e.one()
	e.want(r, store.Review)
	e.result(x, contract.UnitApply{})
	e.f.lists = []contract.LostList{{From: base, To: e.get(x).Merge}}
	g := &countGit{Workspace: e.b.WS}
	e.b.WS = g
	for _, fail := range []bool{true, false} {
		g.err = nil
		want := "71.0"
		if fail {
			g.err, want = errors.New("git broke"), api.RevertedTrouble
		}
		if s := e.reverted(r); s != want {
			t.Errorf("git broken %v: %q, want %q", fail, s, want)
		}
	}
	g.asked = 0
	if s := e.reverted(r); s != "71.0" || g.asked != 0 {
		t.Errorf("%q, and git was asked %d times for what it said before", s, g.asked)
	}
}

type countGit struct {
	Workspace
	err   error
	asked int
}

func (g *countGit) After(ctx context.Context, c, old string) (bool, error) {
	if g.asked++; g.err != nil {
		return false, g.err
	}
	return g.Workspace.After(ctx, c, old)
}

// A revert that lift took and tank didn't is applied again. Lift runs it then, so the second try
// says nothing about lift's start: its line is the first one's. An older Cuttle saved the second,
// and the first was gone.
func TestTheListOfARevertThatWasAppliedAgain(t *testing.T) {
	for _, older := range []bool{false, true} {
		listOfARevertThatWasAppliedAgain(t, older)
	}
}

func listOfARevertThatWasAppliedAgain(t *testing.T, older bool) {
	o, fr, ck, target := remoteOrder(t)
	e := &cutEnv{orderEnv: o, fr: fr, ck: ck, p: &plant{swaps: map[string]int{}}}
	e.wire(&cutter{}, true)
	before, _ := e.ws.Head(e.ctx)
	h := &newTank{&units{runs: map[string]string{"lift": before}, ws: e.ws, got: map[string][]string{}}, true}
	e.real(h)
	fr.remoteMain, fr.ci = before, []CIResult{{State: CIPass, Seen: true}}
	steps := func(id string) {
		for i := 0; i < 12 && !e.get(id).State.Terminal(); i++ {
			e.b.Step(e.ctx)
			ck.add(11 * time.Second)
		}
	}
	rv := e.revert(target)
	e.one()
	x := e.inReview(map[string]string{"units/tank/programs/x.st": "x"})
	e.ok(e.approve(x))
	steps(x)
	e.want(x, store.ApplyFailed)
	e.ok(e.approve(rv))
	fr.down(errDown)
	e.ok(e.click(rv))
	e.one()
	ran := h.runs["lift"]
	if r := e.want(rv, store.Applying); r.Apply == nil || r.Apply.OK || ran != r.Merge || !r.CanApplyAgain() {
		t.Fatalf("%+v, runs %v", r.Apply, h.runs)
	}
	h.sick = false
	seen := e.get(rv).Results
	_, err := e.b.ApplyAgain(e.ctx, rv, "ben", &seen)
	e.ok(err)
	e.one()
	fr.down(nil)
	ck.add(6 * time.Minute)
	steps(rv)
	r := e.want(rv, store.Applied)
	if i := slices.IndexFunc(r.Apply.Units, func(u contract.UnitApply) bool { return u.Unit == "lift" }); i < 0 || r.Apply.Units[i].Action == contract.ActionNone {
		t.Fatalf("lift's line: %+v", r.Apply)
	} else if !older {
		return // that line has the list (TestKeptLines)
	} else {
		_, err := e.st.Update(rv, func(x *store.Request) error { x.Apply.Units[i].Action = contract.ActionNone; return nil })
		e.ok(err)
	}
	e.b.Saved = &fakeSaved{lists: []contract.LostList{{From: before, To: ran}}, wants: func(string) ([]string, error) { return nil, nil }}
	back := e.revert(rv)
	for i := 0; i < 4 && e.get(back).State != store.Review; i++ {
		e.b.Step(e.ctx)
	}
	if l := e.b.revertedLost(e.ctx, e.want(back, store.Review))["lift"]; len(l.Values) != 1 {
		t.Errorf("the card gets %+v", l)
	}
}
