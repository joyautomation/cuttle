package builder

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/store"
)

const wellST = "units/well/programs/main.st" // of b

func (w *world) card(id string) api.Detail {
	w.t.Helper()
	d, err := w.service().Get(w.ctx, front, id)
	w.ok(err)
	return d
}

func (w *world) plan(id string) *api.RolloutPlan {
	w.t.Helper()
	p := w.card(id).RolloutPlan
	if p == nil {
		w.t.Fatalf("no plan of %s", id)
	}
	return p
}

// approves is a person's click with what the card shows, and byHand as the commit that it named.
func (w *world) approves(id, byHand string) error {
	d := w.card(id)
	_, err := w.service().Approve(w.ctx, front, id, api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree, ByHand: byHand})
	return err
}

func (w *world) revertInReview(target string) string {
	w.t.Helper()
	id := w.revert(target)
	for range 5 {
		if w.get(id).State == store.Review {
			break
		}
		w.one()
	}
	w.want(id, store.Review)
	return id
}

// The card says before the approval who gets the change in which order, and where it would stop as things are.
func TestThePlanOfAChange(t *testing.T) {
	w := newWorld(t)
	w.off["a"] = func(s *rollout.Seen) { *s = rollout.Seen{} } // the builder reports to nobody
	id := w.inReview(map[string]string{every: "h"})
	a, b, c := api.RolloutPlanBox{Name: "a", Own: true, Runs: []string{"lift"}}, api.RolloutPlanBox{Name: "b", Runs: []string{"tank", "well"}}, api.RolloutPlanBox{Name: "c", Runs: []string{"booster"}}
	if got, want := w.plan(id), (&api.RolloutPlan{Boxes: []api.RolloutPlanBox{a, b, c}, WindowS: 300, BackS: 60}); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	for why, off := range map[rollout.Why]func(*rollout.Seen){
		rollout.Silent:  silent,
		rollout.NoToken: func(s *rollout.Seen) { *s = rollout.Seen{} },
		rollout.Twice:   func(s *rollout.Seen) { s.Twice = true },
	} {
		w.off["b"] = off
		if got := w.plan(id).Boxes; got[1].Trouble != string(why) || got[0].Trouble+got[2].Trouble != "" {
			t.Errorf("%s: %+v", why, got)
		}
	}
	// Nobody waits for b with a change that it has nothing to do for, so nothing is said of it.
	only := w.inReview(map[string]string{"units/booster/programs/main.st": "faster"})
	if got := w.plan(only).Boxes; got[1].Name != "b" || got[1].Trouble != "" || len(got[1].Runs) != 0 || len(got[2].Runs) != 1 {
		t.Errorf("%+v", got)
	}
	if d, err := w.service().Get(w.ctx, agent, id); err != nil || d.RolloutPlan != nil {
		t.Errorf("an agent: %+v %v", d.RolloutPlan, err)
	}
}

// Main has moved on under the change. What the approval would make of the two counts, and not the change's own version, which
// lacks what every instance runs by now.
func TestThePlanOfAChangeThatIsBehindMain(t *testing.T) {
	w := newWorld(t)
	id := w.inReview(map[string]string{"units/booster/programs/main.st": "faster"})
	m := w.env.onMain(map[string]string{wellST: "newer"})
	for n := range w.landed.Commits {
		w.landed.Commits[n] = m
	}
	w.runs["a"]["lift"] = m
	for range 2 { // the second time from what is kept
		if got := w.plan(id).Boxes; len(got[0].Runs)+len(got[1].Runs) != 0 || !slices.Equal(got[2].Runs, []string{"booster"}) {
			t.Errorf("%+v", got)
		}
	}
	w.env.onMain(map[string]string{"units/booster/programs/main.st": "slower"})
	if p := w.card(id).RolloutPlan; p != nil {
		t.Errorf("the two don't go together: %+v", p)
	}
}

// Who gets the revert can't be known. The commits by hand are named all the same, or nobody could approve it.
func TestCommitsByHandWithoutTheRestOfThePlan(t *testing.T) {
	w := newWorld(t)
	rv := w.revertInReview(w.stoppedAtB())
	one := w.env.onMain(map[string]string{wellST: "by hand"})
	w.unread = func() bool { return true }
	if p := w.plan(rv); len(p.ByHand) != 1 || p.ByHand[0].Commit != one || p.Ends == "" || p.Boxes == nil || len(p.Boxes) != 0 {
		t.Errorf("%+v", p)
	}
	w.ok(w.approves(rv, one))
}

func TestNoPlan(t *testing.T) {
	w := newWorld(t)
	id := w.inReview(map[string]string{every: "h"})
	fleet := w.b.Fleet
	w.b.Fleet = nil
	if p := w.card(id).RolloutPlan; p != nil {
		t.Errorf("nobody follows: %+v", p)
	}
	w.b.Fleet = fleet
	w.unread = func() bool { return true }
	if p := w.card(id).RolloutPlan; p != nil {
		t.Errorf("the go-ahead can't be read: %+v", p)
	}
	w.unread = nil
	w.ok(w.approve(id))
	w.turn()
	if p := w.card(id).RolloutPlan; p != nil {
		t.Errorf("after the approval: %+v", p)
	}
}

// The card doesn't wait for a push.
func TestThePlanDuringAPush(t *testing.T) {
	w := newWorld(t)
	id := w.inReview(map[string]string{every: "h"})
	w.b.landMu.Lock()
	defer w.b.landMu.Unlock()
	w.plan(id)
}

// stoppedAtB has h on a, and b refused it.
func (w *world) stoppedAtB() string {
	w.t.Helper()
	h := w.approved(map[string]string{every: "h"})
	w.refuses("b", func() string { return w.get(h).Merge })
	w.isStopped(h, "b", rollout.Refused)
	return h
}

// Those that have the change go back first. What somebody put on main by hand goes out with the revert, and the card
// names it. Cuttle's own records are no such thing.
func TestThePlanOfARevert(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	w.until(func() bool { return slices.Contains(w.get(h).Rollout.Has, "b") })
	w.press(h, api.RolloutStop)
	rv := w.revertInReview(h)
	p := w.plan(rv)
	want := []api.RolloutPlanBox{{Name: "a", Own: true, Back: true, Runs: []string{"lift"}}, {Name: "b", Back: true, Runs: []string{"tank", "well"}}, {Name: "c"}}
	if p.Ends != h || len(p.ByHand) != 0 || !reflect.DeepEqual(p.Boxes, want) {
		t.Errorf("%+v", p)
	}
	_, err := w.ws.Record(w.ctx, MergeSpec{ID: h, Onto: w.main(), Record: []byte("more"), Message: "a record"})
	w.ok(err)
	if p = w.plan(rv); len(p.ByHand) != 0 {
		t.Errorf("a record: %+v", p.ByHand)
	}
	one := w.env.onMain(map[string]string{wellST: "by hand"})
	p = w.plan(rv)
	if len(p.ByHand) != 1 || p.ByHand[0].Commit != one || p.ByHand[0].Author != "Ana" || !slices.Equal(p.ByHandUnits, []string{"well"}) || p.ByHandShared {
		t.Errorf("%+v", p)
	}
	two := w.env.onMain(map[string]string{"shared/more.yaml": "x"})
	if p = w.plan(rv); len(p.ByHand) != 2 || p.ByHand[0].Commit != two || !p.ByHandShared {
		t.Errorf("%+v", p)
	}
	for range 10 {
		w.env.onMain(map[string]string{wellST: "by hand " + w.main()})
	}
	if p = w.plan(rv); len(p.ByHand) != 10 || p.ByHandMore != 2 {
		t.Errorf("%d and %d more", len(p.ByHand), p.ByHandMore)
	}
	// A revert of nothing that is on its way says none of it.
	if other := w.plan(w.inReview(map[string]string{"units/booster/programs/main.st": "faster"})); other.Ends != "" || len(other.ByHand) != 0 {
		t.Errorf("%+v", other)
	}
}

// A revert that takes out an older change too changes c, which never got the newest: after those that have that one.
func TestThePlanOfARevertOfTwo(t *testing.T) {
	w := newWorld(t)
	old := w.approved(map[string]string{every: "old one"})
	w.turn()
	w.until(func() bool { return w.get(old).Rollout.End == store.RolloutDone })
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	w.until(func() bool { return slices.Contains(w.get(h).Rollout.Has, "a") })
	w.press(h, api.RolloutStop)
	r, err := w.st.CreateNew(store.Request{Title: "Revert", Text: "Revert", By: "ana", State: store.Queued, RevertOf: store.Reverts(h, old), Where: store.Where{Unit: "lift"}})
	w.ok(err)
	w.b.Wake()
	for range 5 {
		if w.get(r.ID).State != store.Review {
			w.one()
		}
	}
	p := w.plan(r.ID)
	want := []api.RolloutPlanBox{{Name: "a", Own: true, Back: true, Runs: []string{"lift"}}, {Name: "b", Runs: []string{"tank", "well"}}, {Name: "c", Runs: []string{"booster"}}}
	if p.Ends != h || !reflect.DeepEqual(p.Boxes, want) {
		t.Errorf("%+v", p)
	}
}

// The approval of such a revert is for what the card named. Another commit before the click, and it is refused.
func TestACommitByHandBeforeTheApproval(t *testing.T) {
	w := newWorld(t)
	rv := w.revertInReview(w.stoppedAtB())
	one := w.env.onMain(map[string]string{wellST: "by hand"})
	for _, saw := range []string{"", w.get(rv).Base} {
		if err := w.approves(rv, saw); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "on main meanwhile") {
			t.Errorf("saw %q: %v", saw, err)
		}
	}
	w.want(rv, store.Review)
	w.ok(w.approves(rv, one))
	if d := w.get(rv).Decision; d.ByHand != one {
		t.Errorf("%+v", d)
	}
	delete(w.off, "b")
	w.turns(20 * 60e9)
	w.allAt(rv)
	if got := w.ws.file(w.main(), wellST); got != "by hand" {
		t.Errorf("main has %q", got)
	}
}

// Another commit after the click: it is asked again, also when Cuttle starts in between, and when the revert goes on
// without touching that commit's files. The approval of what the card shows then gets through.
func TestACommitByHandAfterTheApproval(t *testing.T) {
	for _, start := range []bool{false, true} {
		w := newWorld(t)
		rv := w.revertInReview(w.stoppedAtB())
		w.ok(w.approves(rv, ""))
		one := w.env.onMain(map[string]string{wellST: "by hand"})
		if start {
			w.again()
		}
		w.turn()
		r := w.want(rv, store.Review)
		if r.Decision != nil || !slices.ContainsFunc(r.Flags, func(f store.Flag) bool { return strings.Contains(f.Detail, "another commit of their own") }) {
			t.Errorf("%+v %+v", r.Decision, r.Flags)
		}
		if p := w.plan(rv); len(p.ByHand) != 1 || p.ByHand[0].Commit != one {
			t.Errorf("%+v", p)
		}
		delete(w.off, "b")
		w.ok(w.approves(rv, one))
		w.turns(20 * 60e9)
		w.allAt(rv)
	}
}

// A record of Cuttle's own is no reason to ask again.
func TestARecordAfterTheApproval(t *testing.T) {
	w := newWorld(t)
	h := w.stoppedAtB()
	rv := w.revertInReview(h)
	w.ok(w.approves(rv, ""))
	_, err := w.ws.Record(w.ctx, MergeSpec{ID: h, Onto: w.main(), Record: []byte("more"), Message: "a record"})
	w.ok(err)
	delete(w.off, "b")
	w.turns(20 * 60e9)
	w.allAt(rv)
}
