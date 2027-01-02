package builder

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/rollout"
	"github.com/joyautomation/reef/internal/store"
)

// on brings h to a, or to b too.
func (w *world) on(name string) string {
	w.t.Helper()
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	w.until(func() bool { return slices.Contains(w.get(h).Rollout.Has, name) })
	return h
}

func (w *world) who(commit string) (got string) {
	w.t.Helper()
	for i, f := range []func(context.Context, string, rollout.Landed) (func(string) bool, error){w.b.MayHave, WhoAtStart(w.st, w.ws)} {
		to, err := f(w.ctx, commit, w.landed)
		w.ok(err)
		is := ""
		for _, n := range []string{"a", "b", "c"} {
			if to(n) {
				is += n
			}
		}
		if i > 0 && got != is {
			w.t.Errorf("%q, and %q at the start", got, is)
		}
		got = is
	}
	return got
}

// notApprovedAnyMore is what red checks, a main that moved or a person do to an approval.
func (w *world) notApprovedAnyMore(id string) {
	w.t.Helper()
	_, err := w.st.Transition(id, store.Review, store.From(store.Approved, func(r *store.Request) error { r.Decision = nil; return nil }))
	w.ok(err)
}

// A person saw what the change does and approved its revert. The revert loses that approval: the change goes to nobody all
// the same, and its card says why, until a person decides.
func TestARevertThatLosesItsApproval(t *testing.T) {
	w := newWorld(t)
	h := w.on("a")
	rv := w.revertInReview(h)
	w.ok(w.approves(rv, ""))
	w.stopped(h, "", rollout.ByHand)
	if s := w.get(h).Rollout.Stop; s.By != "admin" || s.Revert != rv || s.Next != "b" || w.offer(h).RevertLost {
		t.Errorf("%+v, %+v", s, w.offer(h))
	}
	w.notApprovedAnyMore(rv)
	w.turns(20 * time.Minute)
	w.brought("a " + h)
	if o := w.offer(h); !o.RevertLost || !slices.Contains(o.Can, api.RolloutAgain) || o.NotAgain != "" {
		t.Errorf("%+v", o)
	}
	// It goes on, and the revert that is in review still stops it again when it is approved.
	w.press(h, api.RolloutAgain)
	w.until(func() bool { return slices.Contains(w.get(h).Rollout.Has, "b") })
	w.ok(w.approves(rv, ""))
	w.stopped(h, "", rollout.ByHand)
	if o := w.offer(h); slices.Contains(o.Can, api.RolloutAgain) {
		t.Errorf("while its revert is approved: %+v", o)
	}
	w.turns(20 * time.Minute)
	w.brought("a "+h, "b "+h, "a "+rv, "b "+rv, "c "+rv)
}

// A person stopped it and a revert is in review: that wasn't the revert's stop, so it is waited for as before.
func TestARevertInReviewOfAStoppedOne(t *testing.T) {
	w := newWorld(t)
	h := w.on("a")
	w.press(h, api.RolloutStop)
	rv := w.revertInReview(h)
	if o := w.offer(h); o.NotAgain != rv+" is reverting it" || o.RevertLost {
		t.Errorf("%+v", o)
	}
}

// Approved once more it takes the change out, as if nothing had been.
func TestARevertThatIsApprovedAgain(t *testing.T) {
	w := newWorld(t)
	h := w.on("b")
	rv := w.revertInReview(h)
	w.ok(w.approves(rv, ""))
	w.notApprovedAnyMore(rv)
	w.turn()
	w.ok(w.approves(rv, ""))
	w.turns(20 * time.Minute)
	if o := w.get(h).Rollout; o.End != store.RolloutReverted {
		t.Errorf("%+v", o)
	}
	w.allAt(rv)
}

// racing is a store in which somebody does something right after the next Update.
type racing struct {
	store.Store
	then *func()
}

func (s racing) Update(id string, fn func(*store.Request) error) (store.Request, error) {
	r, err := s.Store.Update(id, fn)
	if f := *s.then; f != nil {
		*s.then = nil
		f()
	}
	return r, err
}

// Somebody rejects the revert just as another one approves it: the approval comes to nothing, and so does the stop.
func TestAnApprovalThatComesToNothing(t *testing.T) {
	w := newWorld(t)
	h := w.on("a")
	rv := w.revertInReview(h)
	stopped := false
	then := func() {
		stopped = w.get(h).Rollout.Stopped()
		_, err := w.service().Reject(w.ctx, front, rv, api.RejectBody{Reason: "no"})
		w.ok(err)
	}
	w.b.Store = racing{w.b.Store, &then}
	if err := w.approves(rv, ""); err == nil || !stopped {
		t.Fatalf("%v, stopped %v", err, stopped)
	}
	if o := w.get(h).Rollout; o.Stopped() {
		t.Errorf("%+v", o.Stop)
	}

	// A stop that was there already stays as it was, and an approval of another round does nothing at all.
	rv = w.revertInReview(h)
	d := w.card(rv)
	body := api.ApproveBody{Round: d.Round + 1, Commit: d.Commit, Tree: d.Tree}
	if _, err := w.service().Approve(w.ctx, front, rv, body); err == nil || w.get(h).Rollout.Stopped() {
		t.Errorf("%v %+v", err, w.get(h).Rollout.Stop)
	}
	_, err := w.service().Rollout(w.ctx, front, h, api.RolloutBody{Do: api.RolloutStop, Seen: w.offer(h).Seen})
	w.ok(err)
	was := w.get(h).Rollout.Stop
	w.ok(w.approves(rv, ""))
	if got := w.get(h).Rollout.Stop; !reflect.DeepEqual(got, was) {
		t.Errorf("%+v", got)
	}
}

// A revert that breaks a link stops the change only with an approval that accepts the break.
func TestARevertThatBreaksALink(t *testing.T) {
	w := newWorld(t)
	h := w.on("a")
	w.says(cutGate("units/scada: it reads Level of well-1"))
	rv := w.revertInReview(h)
	if err := w.approves(rv, ""); err == nil || w.get(h).Rollout.Stopped() {
		t.Fatalf("%v, %+v", err, w.get(h).Rollout.Stop)
	}
	d := w.card(rv)
	_, err := w.service().Approve(w.ctx, front, rv, api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree, Override: d.Override.Hash})
	w.ok(err)
	w.stopped(h, "", rollout.ByHand)
	w.turns(20 * time.Minute)
	w.allAt(rv)
}

// Reef ends between the stop and the approval: the change stands still.
func TestAKillBetweenTheStopAndTheApproval(t *testing.T) {
	w := newWorld(t)
	h := w.on("a")
	rv := w.revertInReview(h)
	w.steps, w.die = 0, 2 // after the first write
	func() {
		defer func() {
			if x := recover(); x != (killed{}) {
				t.Fatalf("%v", x)
			}
		}()
		w.approves(rv, "") //nolint:errcheck // it dies
	}()
	w.die = 0
	w.want(rv, store.Review)
	w.again()
	w.turns(20 * time.Minute)
	w.brought("a " + h)
	if s := w.get(h).Rollout.Stop; s == nil || s.Revert != rv {
		t.Errorf("%+v", s)
	}
	if o := w.offer(h); !o.RevertLost || !slices.Contains(o.Can, api.RolloutAgain) {
		t.Errorf("%+v", o)
	}
	w.press(h, api.RolloutAgain)
	w.turns(20 * time.Minute)
	w.brought("a "+h, "b "+h, "c "+h)
}

// The first push of a change was refused, and nobody was told of it. The git server's main gets it all the same, by somebody's
// hand: nobody may have it for that, nor what lies above it. It goes out with the next change, one after the other.
func TestAChangeThatNobodyWasToldOf(t *testing.T) {
	w := newWorld(t)
	push := w.fr.onPush
	w.fr.onPush = func(context.Context, string) error { return &RefusedError{Why: "a rule"} }
	x := w.approved(map[string]string{every: "x"})
	w.turn()
	if o := w.want(x, store.ApplyFailed).Rollout; o.End != store.RolloutNever {
		t.Fatalf("%+v", o)
	}
	m := w.get(x).Merge
	if got := w.who(m); got != "" {
		t.Errorf("%q may have it", got)
	}
	above := w.env.onMain(map[string]string{wellST: "by hand"})
	if got := w.who(above); got != "" {
		t.Errorf("%q may have what is above it", got)
	}
	if got := w.who(w.landed.Commits["b"]); got != "abc" {
		t.Errorf("the version before it: %q", got)
	}
	w.fr.onPush = push
	next := w.approved(map[string]string{"units/booster/programs/main.st": "next"})
	w.turns(30 * time.Minute)
	w.brought("a "+next, "b "+next, "c "+next)
	if d := w.at["c "+next].Sub(w.at["b "+next]); d < 5*time.Minute {
		t.Errorf("c came %s after b", d)
	}
	w.allAt(next)
	if got := w.who(w.env.onMain(map[string]string{wellST: "by hand again"})); got != "abc" {
		t.Errorf("a commit by hand of no request, once x is out: %q", got)
	}
}

// The push was refused and the server's main has the change, without a go-ahead: then nobody can say that no instance will be told
// of it. It stands still, and tried again it goes round.
func TestARefusedPushWhoseMainIsThere(t *testing.T) {
	w := newWorld(t)
	push := w.fr.onPush
	w.fr.onPush, w.fr.reached = func(context.Context, string) error { return &RefusedError{Why: "a rule"} }, Reached{Main: true}
	x := w.approved(map[string]string{every: "x"})
	w.turn()
	w.stopped(x, "a", rollout.OwnFailed)
	if d := w.get(x).Remote.Detail; strings.Contains(d, "next approval") || !strings.Contains(d, "tried again") {
		t.Errorf("%s", d)
	}
	if got := w.who(w.get(x).Merge); got != "" {
		t.Errorf("%q may have it", got)
	}
	w.fr.onPush, w.fr.reached = push, Reached{}
	w.press(x, api.RolloutAgain)
	w.turns(20 * time.Minute)
	w.brought("a "+x, "b "+x, "c "+x)
}

// b passed its window and goes back while c is waited for, or is silent by the end.
func TestWhatOneDoesAfterItsWindow(t *testing.T) {
	w := newWorld(t)
	h := w.on("b")
	w.turns(4 * time.Minute)
	w.brought("a "+h, "b "+h)
	w.turns(2 * time.Minute)
	w.brought("a "+h, "b "+h, "c "+h)
	w.refuses("b", func() string { return w.get(h).Merge })
	w.isStopped(h, "b", rollout.Refused)

	w = newWorld(t)
	h = w.on("c")
	at := w.ck.now().Add(-time.Hour)
	w.off["b"] = func(s *rollout.Seen) { s.Heard, s.At = false, at }
	w.until(func() bool { return !w.get(h).Rollout.Open() })
	if o := w.get(h).Rollout; o.End != store.RolloutDone || len(o.Unheard) != 1 || o.Unheard[0].Name != "b" || !o.Unheard[0].Since.Equal(at) {
		t.Errorf("%+v", o)
	}
}

// b obeys a go-ahead whose landing nobody here heard of. One look at the git server settles it.
func TestAGoAheadWhoseAnswerWasLost(t *testing.T) {
	newer := func(w *world) { w.off["b"] = func(s *rollout.Seen) { s.Number, s.Hash = 99, "h99" } }
	w := newWorld(t)
	h := w.on("b")
	newer(w)
	w.fr.onCheckMain = func() {
		w.landed.Number, w.landed.Hash = 99, "h99"
		delete(w.off, "b")
	}
	w.turns(20 * time.Minute)
	w.brought("a "+h, "b "+h, "c "+h)

	w = newWorld(t) // the same with a newer term
	h = w.on("b")
	w.off["b"] = func(s *rollout.Seen) { s.Term, s.Number, s.Hash = 2, 1, "t2" }
	w.fr.onCheckMain = func() {
		w.landed.Term, w.landed.Number, w.landed.Hash = 2, 1, "t2"
		delete(w.off, "b")
	}
	w.turns(20 * time.Minute)
	w.brought("a "+h, "b "+h, "c "+h)

	looks := 0
	w = newWorld(t) // the server knows of none
	h = w.on("b")
	newer(w)
	w.fr.onCheckMain = func() { looks++ }
	w.turn()
	w.stopped(h, "b", rollout.WentBack)
	if looks != 1 {
		t.Errorf("looked %d times", looks)
	}

	w = newWorld(t) // it can't be asked: that is no answer, for a while
	h = w.on("b")
	newer(w)
	w.fr.mainErr = errors.New("no route to host")
	start := w.ck.now()
	for !w.get(h).Rollout.Stopped() {
		if w.ck.now().Sub(start) > time.Hour {
			t.Fatal("never")
		}
		w.b.bringOn(w.ctx) //nolint:errcheck // it says that the server can't be asked
		w.ck.add(15 * time.Second)
	}
	w.stopped(h, "b", rollout.WentBack)
	if d := w.ck.now().Sub(start); d < 10*time.Minute || d > 11*time.Minute {
		t.Errorf("after %v", d)
	}
	w.brought("a "+h, "b "+h)
}

// The git server refuses b's go-ahead for good: that is a stop, with its words, and it goes on from there.
func TestAGoAheadThatIsRefused(t *testing.T) {
	w := newWorld(t)
	h := w.on("a")
	push := w.fr.onPush
	w.fr.onPush = func(context.Context, string) error { return &RefusedError{Why: "another builder took over"} }
	w.isStopped(h, "b", rollout.NotSigned)
	if s := w.get(h).Rollout.Stop; s.Said != "another builder took over" {
		t.Errorf("%+v", s)
	}
	w.fr.onPush = push
	w.press(h, api.RolloutAgain)
	w.until(func() bool { return slices.Contains(w.get(h).Rollout.Has, "b") })
	// The last go-ahead names everybody. It is c's all the same.
	w.fr.onPush = func(context.Context, string) error { return &RefusedError{Why: "another builder took over"} }
	w.isStopped(h, "c", rollout.NotSigned)
	w.fr.onPush = push
	w.press(h, api.RolloutAgain)
	w.turns(20 * time.Minute)
	w.brought("a "+h, "b "+h, "c "+h)
	if o := w.get(h).Rollout; len(o.Tries) != 1 || o.End != store.RolloutDone {
		t.Errorf("%+v", o)
	}
}

// b is on its way to the bad change and says that it runs the old one. The revert has work there, and b is waited for.
func TestOneOnItsWayToTheBadChangeGoesBack(t *testing.T) {
	w := newWorld(t)
	h := w.on("a")
	w.off["b"] = func(*rollout.Seen) {} // it stays at the old one
	w.until(func() bool { return slices.Contains(w.get(h).Rollout.Has, "b") })
	rv := w.revertInReview(h)
	want := api.RolloutPlanBox{Name: "b", Back: true, Runs: []string{"tank", "well"}}
	if got := w.plan(rv).Boxes; !reflect.DeepEqual(got[1], want) || got[2].Back || len(got[2].Runs) != 0 {
		t.Errorf("%+v", got)
	}
}

// The bad change brings b a unit, and b is on its way there: the revert takes that unit away again, so b is waited for.
func TestAUnitThatTheBadChangeBrings(t *testing.T) {
	w := newWorld(t)
	with := strings.Replace(threeBoxes, "{unit: tank, on: b}", "{unit: tank, on: b}, {unit: extra, on: b}", 1)
	w.ws.commitOnMain(map[string]string{"system.yaml": with, "units/extra/programs/main.st": "1"})
	bad := w.ws.main
	w.ws.commitOnMain(map[string]string{"system.yaml": threeBoxes})
	good := w.ws.main
	w.landed.Commits["b"] = bad // and it says that it runs what was before
	got, err := w.b.boxesOf(w.ctx, good, taken{bad: []string{bad}}, func() (rollout.Landed, error) { return w.landed, nil })
	w.ok(err)
	i := slices.IndexFunc(got, func(b rollout.Box) bool { return b.Name == "b" })
	if b := got[i]; !b.Back || !reflect.DeepEqual(b.Stops, []string{"extra"}) {
		t.Errorf("%+v", b)
	}
}

// A person stops the change while the go-ahead of the next one is on its way, so that push is refused here: the stop is theirs.
func TestAStopDuringAGoAhead(t *testing.T) {
	w := newWorld(t)
	h := w.on("a")
	w.fr.onPush = func(context.Context, string) error {
		w.press(h, api.RolloutStop)
		return &RefusedError{Why: "no instance may have it"}
	}
	w.until(func() bool { return w.get(h).Rollout.Stopped() })
	w.turns(time.Minute)
	w.stopped(h, "", rollout.ByHand)
	w.brought("a " + h)
}

// A version that an instance has and that isn't in the repo any more doesn't hold up every push.
func TestAVersionThatIsNotHere(t *testing.T) {
	w := newWorld(t)
	w.fr.onPush = func(context.Context, string) error { return &RefusedError{Why: "a rule"} }
	x := w.approved(map[string]string{every: "x"})
	w.turn()
	m := w.get(x).Merge
	for n := range w.landed.Commits {
		w.landed.Commits[n] = strings.Repeat("9", 40)
	}
	if got := w.who(m); got != "" {
		t.Errorf("%q may have it", got)
	}
}

// Two people approve the same revert at once. The one that fails doesn't take away the stop of the other.
func TestTwoApprovalsAtOnce(t *testing.T) {
	w := newWorld(t)
	h := w.on("a")
	rv := w.revertInReview(h)
	second := make(chan error, 1)
	then := func() { // the first has saved its stop
		d, s := w.card(rv), w.service() // made here: making one sets the store's OnChange, which the first reads
		go func() {
			_, err := s.Approve(w.ctx, front, rv, api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree})
			second <- err
		}()
		select {
		case err := <-second:
			second <- err
		case <-time.After(300 * time.Millisecond): // it waits for the first
		}
	}
	w.b.Store = racing{w.b.Store, &then}
	first := w.approves(rv, "")
	if err := <-second; (first == nil) == (err == nil) {
		t.Fatalf("one of the two is right: %v, %v", first, err)
	}
	if r := w.get(rv); r.State != store.Approved {
		t.Fatalf("the revert is %s", r.State)
	}
	if o := w.get(h).Rollout; !o.Stopped() || o.Stop.Revert != rv {
		t.Errorf("the change isn't stopped: %+v", o)
	}
}

// "Try again" on the change, pressed between the stop and the approval's write, doesn't clear the stop.
func TestTryAgainDuringAnApproval(t *testing.T) {
	w := newWorld(t)
	h := w.on("a")
	rv := w.revertInReview(h)
	click := make(chan error, 1)
	then := func() {
		seen, s := w.offer(h).Seen, w.service() // made here: making one sets the store's OnChange, which the approval reads
		go func() {
			_, err := s.Rollout(w.ctx, front, h, api.RolloutBody{Do: api.RolloutAgain, Seen: seen})
			click <- err
		}()
		select {
		case err := <-click:
			click <- err
		case <-time.After(300 * time.Millisecond): // it waits for the approval
		}
	}
	w.b.Store = racing{w.b.Store, &then}
	w.ok(w.approves(rv, ""))
	if err := <-click; err == nil {
		t.Error("the click went through")
	}
	if o := w.get(h).Rollout; !o.Stopped() || o.Stop.Revert != rv {
		t.Errorf("the change isn't stopped: %+v", o)
	}
}

// What an approval that came to nothing takes back is its own stop, and not one that somebody made meanwhile.
func TestAnApprovalTakesBackItsOwnStopOnly(t *testing.T) {
	w := newWorld(t)
	h := w.on("a")
	rv := w.get(w.revertInReview(h))
	undo, err := w.b.stopFor(rv, "ann")
	w.ok(err)
	_, err = w.st.Update(h, func(r *store.Request) error {
		r.Rollout.Stop = &store.RolloutStop{Stop: rollout.Stop{Why: rollout.ByHand}, By: "ben", At: r.Rollout.Stop.At.Add(time.Second), Revert: rv.ID}
		return nil
	})
	w.ok(err)
	undo()
	if o := w.get(h).Rollout; !o.Stopped() || o.Stop.By != "ben" {
		t.Errorf("%+v", o.Stop)
	}
}

// One that was left out is back by the end and doesn't run the change: the end says so.
func TestTheEndNamesOneThatWasLeftOutAndIsntWell(t *testing.T) {
	w := newWorld(t)
	h := w.on("b")
	w.off["b"] = func(s *rollout.Seen) { s.Heard = false }
	w.isStopped(h, "b", rollout.Silent)
	w.press(h, api.RolloutWithout)
	w.off["b"] = func(s *rollout.Seen) { s.OK = false }
	w.until(func() bool { return !w.get(h).Rollout.Open() })
	if o := w.get(h).Rollout; o.End != store.RolloutDone || len(o.Unheard) != 0 || !slices.Equal(o.Unwell, []rollout.Ill{{Name: "b", What: rollout.InTrouble}}) {
		t.Errorf("%+v", o)
	}
}

// The card says whether trying again goes on where it stood or begins at the first instance.
func TestTheOfferSaysWhereATryBegins(t *testing.T) {
	for name, c := range map[string]struct {
		off  func(h string, w *world) func(s *rollout.Seen)
		why  rollout.Why
		anew bool
	}{
		"not heard": {func(string, *world) func(s *rollout.Seen) { return func(s *rollout.Seen) { s.Heard = false } }, rollout.Silent, false},
		"refused": {func(h string, w *world) func(s *rollout.Seen) {
			return func(s *rollout.Seen) {
				for u, x := range s.Units {
					x.Refused = w.get(h).Merge
					s.Units[u] = x
				}
			}
		}, rollout.Refused, true},
	} {
		w := newWorld(t)
		h := w.on("b")
		if w.offer(h).NewTry {
			t.Errorf("%s: before the stop", name)
		}
		w.off["b"] = c.off(h, w)
		w.isStopped(h, "b", c.why)
		if o := w.offer(h); o.NewTry != c.anew || !slices.Contains(o.Can, api.RolloutAgain) {
			t.Errorf("%s: %+v", name, o)
		}
	}
}
