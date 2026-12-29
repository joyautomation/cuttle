package builder

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/store"
)

var tankOnly = map[string]string{"units/tank/programs/x.st": "y"}

func (e *orderEnv) also(id string) []api.AlsoPut { return e.b.AlsoPuts(e.ctx, e.get(id)) }

func (e *orderEnv) wantAlso(what, id string, want []api.AlsoPut) {
	e.t.Helper()
	if got := e.also(id); !reflect.DeepEqual(got, want) {
		e.t.Errorf("%s: %+v, want %+v", what, got, want)
	}
}

func lifts(ids ...api.AlsoRequest) []api.AlsoPut {
	return []api.AlsoPut{{Unit: "lift", Requests: ids}}
}

// A change about tank is approved while lift didn't take an earlier one: the card says that the
// earlier one goes onto lift again, and stops saying so when lift has it.
func TestACardSaysWhatItPutsOnAUnitAgain(t *testing.T) {
	e, _, x := failed(t)
	y := e.inReview(tankOnly)
	e.wantAlso("another unit", y, lifts(api.AlsoRequest{ID: x}))

	z := e.inReview(map[string]string{"units/lift/programs/main.st": "better"})
	e.wantAlso("the same unit", z, lifts(api.AlsoRequest{ID: x}))

	e.h.well = true
	e.ok(e.tryAgain(x))
	e.one()
	e.want(x, store.Applied)
	e.wantAlso("after Try again", y, nil)
}

// Two changes to lift that it didn't take: both, newest first. One about tank only, which failed
// on lift because it lacked the first, has nothing for lift, and isn't named.
func TestACardNamesEveryChangeThatAUnitDidNotTake(t *testing.T) {
	e, _, x := failed(t)
	x2 := e.inReview(map[string]string{"units/lift/programs/main.st": "sick too"})
	e.ok(e.approve(x2))
	e.one()
	e.want(x2, store.ApplyFailed)
	x3 := e.inReview(tankOnly)
	e.ok(e.approve(x3))
	e.one()
	e.want(x3, store.ApplyFailed) // lift gets all of main with it, and is still sick
	y := e.inReview(map[string]string{"units/tank/programs/x.st": "z"})
	e.wantAlso("two", y, lifts(api.AlsoRequest{ID: x2}, api.AlsoRequest{ID: x}))
}

// A revert that is ahead of the git server and that a unit didn't take is one that it didn't take.
func TestARevertThatIsAheadDidNotTakeEither(t *testing.T) {
	at := time.Now()
	x := store.Request{State: store.Applying, Decision: &store.Decision{Kind: store.Approve, ApplyNow: &store.ApplyNow{AppliedAt: &at}},
		Apply: &contract.ApplyResult{Units: []contract.UnitApply{{Unit: "lift"}}}}
	if !x.Ahead() || !failedOn(x, "lift") || !didNotTake(x) || failedOn(x, "tank") {
		t.Errorf("ahead %v", x.Ahead())
	}
	x.State = store.Applied
	if didNotTake(x) {
		t.Error("it is applied")
	}
}

// After a start of Cuttle the answer is the same: it is read from the new reconciler.
func TestACardAfterAStart(t *testing.T) {
	e, _, x := failed(t)
	y := e.inReview(tankOnly)
	e.serve(false)
	e.h.well = false
	e.starts()()
	e.wantAlso("after a start", y, lifts(api.AlsoRequest{ID: x}))
}

// A revert that a unit didn't take is a revert in the answer. A request that reverts the
// change doesn't say that the change goes on, and nor does one whose revert is on main.
func TestACardAndReverts(t *testing.T) {
	e, _, x := failed(t)
	set := func(id string, f func(*store.Request)) {
		_, err := e.st.Update(id, func(r *store.Request) error { f(r); return nil })
		e.ok(err)
	}
	y := e.inReview(tankOnly)
	set(x, func(r *store.Request) { r.RevertOf = "r-old" })
	e.wantAlso("a failed revert", y, lifts(api.AlsoRequest{ID: x, Revert: true}))
	set(x, func(r *store.Request) { r.RevertOf = "" })

	set(y, func(r *store.Request) { r.RevertOf = store.Reverts(x) })
	e.wantAlso("y reverts it", y, nil)
	set(y, func(r *store.Request) { r.RevertOf = "" })

	// The unit lacks x and the revert of x, which is merged.
	n := e.inReview(map[string]string{"units/tank/programs/x.st": "n"})
	rv := e.inReview(map[string]string{"units/tank/programs/x.st": "m"})
	e.lands(rv)
	set(rv, func(r *store.Request) { r.RevertOf = store.Reverts(x) })
	e.wantAlso("its revert is on main", n, nil)
}

// A unit that is down is judged by what it ran last, and nobody knows that for a new one.
func TestACardAndAUnitThatIsDown(t *testing.T) {
	e, _, x := failed(t)
	y := e.inReview(tankOnly)
	delete(e.h.runs, "lift")
	e.wantAlso("down, ran good", y, lifts(api.AlsoRequest{ID: x}))
	e.b.Ran = func(string) string { return "" }
	e.wantAlso("down, unknown", y, nil)
	e.b.Runs = nil
	e.wantAlso("nothing can say", y, nil)
}

// A change whose push was refused never reached a unit: that is no change that it didn't take.
// With a git server that has the change, the sentence is there.
func TestACardWithAGitServer(t *testing.T) {
	e, _, x := failed(t)
	e.b.Remote = newFakeRemote()
	_, err := e.st.Update(x, func(r *store.Request) error { r.Remote = &store.RemoteGate{MainPushed: true}; return nil })
	e.ok(err)
	y := e.inReview(tankOnly)
	e.wantAlso("pushed", y, lifts(api.AlsoRequest{ID: x}))
	_, err = e.st.Update(x, func(r *store.Request) error {
		r.Remote = &store.RemoteGate{}
		r.Apply.Units = []contract.UnitApply{}
		return nil
	})
	e.ok(err)
	e.wantAlso("never pushed", y, nil)
}

// Not in review, nothing is said.
func TestACardOnlyAsksInReview(t *testing.T) {
	e, _, x := failed(t)
	e.wantAlso("failed", x, nil)
}

// Only a person reads it on the card, and only in review.
func TestOnlyAPersonReadsWhatItAlsoPuts(t *testing.T) {
	e, _, x := failed(t)
	y := e.inReview(tankOnly)
	s := e.service()
	got := func(c api.Caller, id string) []api.AlsoPut {
		t.Helper()
		d, err := s.Get(e.ctx, c, id)
		e.ok(err)
		return d.AlsoPuts
	}
	if p := got(front, y); !reflect.DeepEqual(p, lifts(api.AlsoRequest{ID: x})) {
		t.Errorf("a person: %+v", p)
	}
	if p := got(agent, y); p != nil {
		t.Errorf("an agent: %+v", p)
	}
	if p := got(front, x); p != nil {
		t.Errorf("not in review: %+v", p)
	}
}

// y takes x out by hand: the approval gives lift nothing but a new label, and the card says
// nothing. With two failed changes it names the one that y leaves in.
func TestACardAndAChangeThatTakesOneOutByHand(t *testing.T) {
	e, _, x := failed(t)
	x2 := e.inReview(map[string]string{"units/lift/programs/extra.st": "e"})
	e.ok(e.approve(x2))
	e.one()
	e.want(x2, store.ApplyFailed)
	y := e.inReview(map[string]string{"units/lift/programs/main.st": "good", "units/tank/programs/x.st": "y"})
	e.wantAlso("x out by hand", y, lifts(api.AlsoRequest{ID: x2}))
	_ = x
	// A lift that is down is started by the approval, whatever differs.
	delete(e.h.runs, "lift")
	e.wantAlso("down", y, lifts(api.AlsoRequest{ID: x2}, api.AlsoRequest{ID: x}))
}

func TestACardAndAChangeThatTakesAnOutOfThisInstance(t *testing.T) {
	e, _, _ := failed(t)
	y := e.inReview(map[string]string{"drop-lift": "1"})
	e.wantAlso("lift is taken off", y, nil)
	// Nobody can say what it wants: nothing is said.
	e.b.Wanted = nil
	e.wantAlso("whether it is wanted can't be read", y, nil)
}

// shyHost doesn't start the lift on a commit with a shared file.
type shyHost struct{ *frail }

func (h shyHost) Start(ctx context.Context, unit, c string) error {
	if _, bad := h.ws.commits[c].files["shared/limits.yaml"]; bad && unit == "lift" {
		h.got[unit] = append(h.got[unit], "started")
		return errors.New("it doesn't start")
	}
	return h.frail.Start(ctx, unit, c)
}

// x changes only a file that every unit reads: the unit that doesn't take it is named, and a
// later change about another unit that fails on it for that reason isn't.
func TestACardAndAChangeToAFileForEveryUnit(t *testing.T) {
	e := &crashEnv{orderEnv: orderSetup(t)}
	e.serve(false)
	e.starts()()
	e.onPlant(lift("good"))
	rec := &reconcile.Reconciler{Host: shyHost{e.h}, Instance: "dev-1", HealthWait: 1, Changes: e.changes}
	e.b.Runs, e.b.Ran, e.b.Wanted = rec.Runs, rec.Ran, rec.Wanted
	e.b.Applier = applyFunc(func(q contract.ApplyRequest) (contract.ApplyResult, error) { return rec.Apply(e.ctx, q) })
	x := e.inReview(map[string]string{"shared/limits.yaml": "max: 1"})
	e.ok(e.approve(x))
	e.one()
	e.want(x, store.ApplyFailed)
	y := e.inReview(tankOnly)
	e.wantAlso("root only", y, lifts(api.AlsoRequest{ID: x}))
	z := e.inReview(map[string]string{"units/tank/programs/x.st": "z"})
	e.ok(e.approve(z))
	e.one()
	e.want(z, store.ApplyFailed)
	e.wantAlso("then another", e.inReview(map[string]string{"units/tank/programs/x.st": "w"}), lifts(api.AlsoRequest{ID: x}))
}

// While Try again runs, the change still isn't taken.
func TestACardWhileATryRuns(t *testing.T) {
	e, _, x := failed(t)
	y := e.inReview(tankOnly)
	e.ok(e.tryAgain(x))
	e.wantAlso("during", y, lifts(api.AlsoRequest{ID: x}))
}

type countWS struct {
	Workspace
	n int
}

func (w *countWS) Head(ctx context.Context) (string, error) { w.n++; return w.Workspace.Head(ctx) }
func (w *countWS) Merges(ctx context.Context, c string) ([]Merge, error) {
	w.n++
	return w.Workspace.Merges(ctx, c)
}
func (w *countWS) Diff(ctx context.Context, a, b string) ([]api.FileDiff, error) {
	w.n++
	return w.Workspace.Diff(ctx, a, b)
}

// With nothing that failed, only the store is read. With something, a look is asked for once.
func TestACardReadsOnlyTheStoreWhenNothingFailed(t *testing.T) {
	e := &crashEnv{orderEnv: orderSetup(t)}
	e.serve(false)
	e.starts()()
	e.onPlant(lift("good"))
	y := e.inReview(tankOnly)
	runs, n := e.b.Runs, 0
	e.b.Runs = func(c string) (map[string]string, error) { n++; return runs(c) }
	ws := &countWS{Workspace: e.b.WS}
	e.b.WS = ws
	e.wantAlso("nothing failed", y, nil)
	if n != 0 || ws.n != 0 {
		t.Errorf("runs %d, git %d", n, ws.n)
	}
	// The paths of a change are read once, however often the card is.
	e2, _, _ := failed(t)
	y2 := e2.inReview(tankOnly)
	w2 := &countWS{Workspace: e2.b.WS}
	e2.b.WS = w2
	e2.also(y2)
	first := w2.n
	e2.also(y2)
	if first == 0 || w2.n-first >= first {
		t.Errorf("git: %d, then %d more", first, w2.n-first)
	}
}
