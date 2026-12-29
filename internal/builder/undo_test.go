package builder

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

func ids(rs []api.UndoRef) string {
	var out []string
	for _, r := range rs {
		out = append(out, r.ID)
	}
	return strings.Join(out, " ")
}

func (e *orderEnv) undo(id string) *api.Undo { return e.b.Undo(e.ctx, e.get(id)) }

func tank(s string) map[string]string { return map[string]string{"units/tank/programs/x.st": s} }

// A change with nothing after it, then with later ones: which stay, which changed the same file,
// and that the mix hasn't run. The revert's own card says the same.
func TestTheCardSaysWhatARevertLeaves(t *testing.T) {
	e := orderSetup(t)
	x := e.onPlant(map[string]string{"units/lift/programs/new.st": "n"})
	u := e.undo(x)
	if u == nil || u.Of.ID != x || len(u.Later) != 0 || u.Mixed || u.Overlap || !u.Clean || u.Gone != nil {
		t.Fatalf("alone: %+v", u)
	}
	// By hand on main: no request to name, and still a mix.
	e.ws.commitOnMain(map[string]string{"units/tank/by-hand.st": "h"})
	if u = e.undo(x); len(u.Later) != 0 || !u.Mixed {
		t.Errorf("by hand: %+v", u)
	}
	var tanks []string
	l := e.onPlant(lift("new"))
	for _, s := range []string{"a", "b", "c"} {
		tanks = append(tanks, e.onPlant(tank(s)))
	}
	u = e.undo(x)
	if want := l + " " + tanks[2] + " " + tanks[1]; ids(u.Later) != want || u.LaterMore != 1 || !u.Mixed || u.Overlap || len(u.Same) != 0 {
		t.Errorf("four later, the one of the unit first (%s): %+v", want, u)
	}
	if u.Later[0].Title == "" || u.Of.Title == "" {
		t.Errorf("no titles: %+v", u)
	}
	rv := e.revert(x)
	e.one()
	e.want(rv, store.Review)
	if got := e.undo(rv); !reflect.DeepEqual(got, u) {
		t.Errorf("on the revert: %+v, want %+v", got, u)
	}
	// A commit that main hasn't got as this request's merge: nothing.
	_, err := e.st.Update(x, func(r *store.Request) error { r.Merge = e.ws.commits[r.Merge].parent; return nil })
	e.ok(err)
	if got := e.undo(x); got != nil {
		t.Errorf("not its merge: %+v", got)
	}
	// A request in any other state says nothing.
	if got := e.undo(e.inReview(tank("z"))); got != nil {
		t.Errorf("in review and no revert: %+v", got)
	}
}

// What was reverted since doesn't stay, and nor does that revert; a revert of the revert brings it back.
func TestWhatStays(t *testing.T) {
	m := func(ids ...string) (out []Merge) {
		for _, id := range ids {
			out = append(out, Merge{ID: id})
		}
		return out
	}
	by := map[string]*store.Request{}
	for id, of := range map[string]string{"x": "", "y": "", "z": "", "ry": "y", "rry": "ry", "rold": "old", "rx": "x", "rx2": "x", "rrx": "rx"} {
		by[id] = &store.Request{ID: id, RevertOf: store.RevertList(of)}
	}
	for _, c := range []struct {
		ms         []Merge // newest first, after x
		stay, gone string
	}{
		{m("z", "y"), "z y", ""},
		{m("z", "ry", "y"), "z", ""},
		{m("rry", "ry", "y"), "y", ""},
		{m("rold", "y"), "rold y", ""},
		{m("z", "rx", "y"), "z y", "rx"},
		{m("rx2", "z", "rx"), "z", "rx2"},
		{m("rrx", "rx", "y"), "y", ""},
		{m("unkept", "y"), "unkept y", ""},
		{nil, "", ""},
	} {
		ids, gone := stays(c.ms, []string{"x"}, by)
		if strings.Join(ids, " ") != c.stay || gone != c.gone {
			t.Errorf("%v: %v %q, want %q %q", c.ms, ids, gone, c.stay, c.gone)
		}
	}
}

// Later changes to the same file are in the way: the card names all of them, newest first, the
// click files nothing, and once they are gone it does.
func TestAnOverlapIsSaidBeforeTheClick(t *testing.T) {
	e := orderSetup(t)
	s := e.service()
	x := e.onPlant(lift("1"))
	y := e.onPlant(lift("2"))
	other := e.onPlant(tank("a"))
	z := e.onPlant(lift("3"))
	u := e.detail(s, x).Undo
	if u == nil || !u.Overlap || ids(u.Way) != z+" "+y || len(u.Same) != 0 {
		t.Fatalf("%+v, want %s and %s", u, z, y)
	}
	n := e.count()
	if _, err := s.Revert(e.ctx, front, x, api.RevertBody{}); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "can't be taken out alone") {
		t.Errorf("the click: %v", err)
	}
	if e.count() != n {
		t.Error("it was filed all the same")
	}
	for _, id := range []string{z, y} {
		rv := e.revert(id)
		e.one()
		e.ok(e.approve(rv))
		e.one()
		e.want(rv, store.Applied)
	}
	if u = e.undo(x); u.Overlap || !u.Clean || ids(u.Later) != other {
		t.Errorf("both reverted: %+v", u)
	}
	res, err := s.Revert(e.ctx, front, x, api.RevertBody{})
	e.ok(err)
	e.one()
	e.ok(e.approve(res.ID))
	e.one()
	if u = e.undo(x); !u.Out || u.Gone == nil || u.Gone.ID != res.ID || u.GoneState != "applied" || u.Overlap || u.Clean || len(u.Later) != 0 {
		t.Errorf("taken out: %+v", u)
	}
}

func (e *orderEnv) count() int {
	all, err := e.st.List()
	e.ok(err)
	return len(all)
}

// Main moves between the filing and the approval, and the revert overlaps now: its card says so
// before the approval, and after it the revert fails with Cuttle's words and names what is in the way.
func TestARevertThatOverlapsLater(t *testing.T) {
	e := orderSetup(t)
	x := e.onPlant(lift("1"))
	rv := e.revert(x)
	e.one()
	e.want(rv, store.Review)
	y := e.onPlant(lift("2"))
	if u := e.undo(rv); u == nil || !u.Overlap || ids(u.Way) != y {
		t.Fatalf("in review: %+v", u)
	}
	e.ok(e.approve(rv))
	e.steps()
	r := e.want(rv, store.Failed)
	if want := overlaps + ": it overlaps with what changed later in units/lift/programs/main.st"; r.FailedReason != want {
		t.Errorf("reason %q", r.FailedReason)
	}
	if u := e.undo(rv); u == nil || !u.Overlap || ids(u.Way) != y {
		t.Errorf("failed: %+v", u)
	}
	_, err := e.st.Update(rv, func(r *store.Request) error { r.FailedReason = "something else"; return nil })
	e.ok(err)
	if u := e.undo(rv); u != nil {
		t.Errorf("failed for another reason: %+v", u)
	}
}

// slowUndo doesn't answer a dry run before its caller gives up.
type slowUndo struct{ Workspace }

func (slowUndo) RevertTree(ctx context.Context, _ []string, _ string) (Replayed, error) {
	<-ctx.Done()
	return Replayed{}, ctx.Err()
}

// A dry run without an answer doesn't hold up the card, which then says nothing of an overlap,
// and the click files the revert.
func TestADryRunWithoutAnAnswer(t *testing.T) {
	e := orderSetup(t)
	s := e.service()
	x := e.onPlant(lift("1"))
	y := e.onPlant(lift("2"))
	e.b.WS, e.b.undoLimit = slowUndo{e.b.WS}, 50*time.Millisecond
	at := time.Now()
	u := e.detail(s, x).Undo
	if d := time.Since(at); d > 5*time.Second {
		t.Errorf("the card took %v", d)
	}
	if u == nil || u.Clean || u.Overlap || len(u.Way) != 0 || len(u.Same) != 0 || !u.SameUnknown || !u.Mixed || ids(u.Later) != y {
		t.Errorf("%+v", u)
	}
	if _, err := s.Revert(e.ctx, front, x, api.RevertBody{}); err != nil {
		t.Errorf("the click: %v", err)
	}
	if time.Duration(undoTime) > 3*time.Second {
		t.Error("a card would wait too long")
	}
}

// An agent isn't told, and an unreadable main gives no card without its other parts.
func TestOnlyAPersonIsToldWhatARevertLeaves(t *testing.T) {
	e := orderSetup(t)
	s := e.service()
	x := e.onPlant(lift("1"))
	d, err := s.Get(e.ctx, agent, x)
	e.ok(err)
	if d.Undo != nil {
		t.Errorf("%+v", d.Undo)
	}
	e.b.WS = noMerges{e.b.WS}
	if d := e.detail(s, x); d.Undo != nil || d.Merge == "" {
		t.Errorf("%+v", d.Undo)
	}
}

type noMerges struct{ Workspace }

func (noMerges) Merges(context.Context, string) ([]Merge, error) { return nil, errors.New("no") }

func TestOverlapText(t *testing.T) {
	if got := overlapText(nil); got != overlaps {
		t.Errorf("%q", got)
	}
	got := overlapText([]string{"a", "b\x1b", "c", "d"})
	if !strings.HasSuffix(got, "in a, b, c and more files") || slices.Contains([]byte(got), 0x1b) {
		t.Errorf("%q", got)
	}
}

const liftMain = "units/lift/programs/main.st"

// refused: the click on x says why, and files nothing.
func (e *orderEnv) refused(x, why string) {
	e.t.Helper()
	n := e.count()
	if _, err := e.service().Revert(e.ctx, front, x, api.RevertBody{}); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), why) {
		e.t.Errorf("the click: %v, want %q", err, why)
	}
	if e.count() != n {
		e.t.Error("it was filed all the same")
	}
}

// Main says whether the change is out, not the requests: taken out by hand it is out, and put
// back by hand after its revert it can be taken out again.
func TestAChangeTakenOutOrPutBackByHand(t *testing.T) {
	e := orderSetup(t)
	head, _ := e.ws.Head(e.ctx)
	was := e.ws.file(head, liftMain)
	x := e.onPlant(lift("1"))
	other := e.onPlant(tank("a"))
	e.ws.commitOnMain(map[string]string{liftMain: was})
	if u := e.undo(x); !u.Out || u.Gone != nil || u.GoneState != "" || u.Clean || len(u.Later) != 0 {
		t.Errorf("out by hand: %+v", u)
	}
	e.refused(x, "main no longer has this change")

	e.ws.commitOnMain(lift("1"))
	rv := e.revert(x)
	e.one()
	e.ok(e.approve(rv))
	e.one()
	e.want(rv, store.Applied)
	if u := e.undo(x); !u.Out || u.Gone == nil || u.Gone.ID != rv {
		t.Errorf("out by its revert: %+v", u)
	}
	e.refused(x, "request "+rv+" has taken it out already")
	e.ws.commitOnMain(lift("1"))
	if u := e.undo(x); u.Out || u.Gone != nil || !u.Clean || ids(u.Later) != other {
		t.Errorf("back by hand: %+v", u)
	}
	if _, err := e.service().Revert(e.ctx, front, x, api.RevertBody{}); err != nil {
		t.Errorf("the click: %v", err)
	}
}

// Out on main isn't off the plant: the card has the state of the revert that took it out.
// That revert is named too when the change overlaps by now, or the dry run doesn't answer.
func TestTheStateOfTheRevertThatTookItOut(t *testing.T) {
	e := orderSetup(t)
	x := e.onPlant(lift("1"))
	rv := e.revert(x)
	e.one()
	e.ok(e.approve(rv))
	e.one()
	for _, s := range []store.State{store.Applied, store.Applying, store.ApplyFailed} {
		e.b.Store = inState{e.st, rv, s}
		if u := e.undo(x); !u.Out || u.Gone == nil || u.Gone.ID != rv || u.GoneState != string(s) {
			t.Errorf("%s: %+v", s, u)
		}
	}
	e.b.Store = e.st
	e.onPlant(lift("2"))
	if u := e.undo(x); !u.Out || u.Gone == nil || u.Overlap {
		t.Errorf("another change to the file since: %+v", u)
	}
	e.b.WS, e.b.undoLimit = slowUndo{e.b.WS}, 50*time.Millisecond
	if u := e.undo(x); !u.Out || u.Gone == nil {
		t.Errorf("no answer: %+v", u)
	}
}

// inState lists the request id in the state.
type inState struct {
	store.Store
	id    string
	state store.State
}

func (s inState) List() ([]store.Request, error) {
	all, err := s.Store.List()
	for i := range all {
		if all[i].ID == s.id {
			all[i].State = s.state
		}
	}
	return all, err
}

// Later changes to the same file that don't overlap: the revert's card names them, since they
// may need what it takes out.
func TestWhoMayNeedWhatIsTakenOut(t *testing.T) {
	e := orderSetup(t)
	x := e.onPlant(lift("1"))
	y := e.onPlant(lift("2"))
	e.onPlant(tank("a"))
	z := e.onPlant(lift("1"))
	rv := e.revert(x)
	e.one()
	e.want(rv, store.Review)
	if u := e.undo(rv); !u.Clean || ids(u.Same) != z+" "+y || u.SameMore != 0 || u.SameUnknown {
		t.Errorf("%+v, want %s and %s", u, z, y)
	}
	e.b.WS = noTouching{e.b.WS}
	if u := e.undo(rv); !u.Clean || len(u.Same) != 0 || !u.SameUnknown {
		t.Errorf("unread: %+v", u)
	}
}

type noTouching struct{ Workspace }

func (noTouching) Touching(context.Context, string, []string) ([]Merge, error) {
	return nil, errors.New("no")
}

// Main was changed by hand only, and the dry run doesn't answer: the mix hasn't run all the same.
func TestAMixIsSaidWithoutADryRun(t *testing.T) {
	e := orderSetup(t)
	x := e.onPlant(lift("1"))
	rv := e.revert(x)
	e.one()
	e.want(rv, store.Review)
	e.b.WS, e.b.undoLimit = slowUndo{e.b.WS}, 50*time.Millisecond
	if u := e.undo(rv); u.Mixed || u.SameUnknown {
		t.Errorf("nothing since: %+v", u)
	}
	e.ws.commitOnMain(map[string]string{"units/tank/by-hand.st": "h"})
	// The time is over when the dry run is: what is asked after it gets no answer.
	e.b.WS = deadAfter{e.b.WS}
	if u := e.undo(rv); !u.Mixed || u.Clean || u.Overlap || u.SameUnknown {
		t.Errorf("by hand: %+v", u)
	}
}

// deadAfter fails, as git does, when the time was over before the question.
type deadAfter struct{ Workspace }

func (w deadAfter) Diff(ctx context.Context, from, to string) ([]api.FileDiff, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return w.Workspace.Diff(ctx, from, to)
}

// slowDiff doesn't say what differs before its caller gives up.
type slowDiff struct{ Workspace }

func (slowDiff) Diff(ctx context.Context, _, _ string) ([]api.FileDiff, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (w slowDiff) RevertTree(ctx context.Context, commits []string, onto string) (Replayed, error) {
	if err := ctx.Err(); err != nil {
		return Replayed{}, err
	}
	return w.Workspace.RevertTree(ctx, commits, onto)
}

// A long list of what was changed by hand leaves the dry run its time.
func TestADryRunHasTimeOfItsOwn(t *testing.T) {
	e := orderSetup(t)
	x := e.onPlant(lift("1"))
	e.ws.commitOnMain(lift("2"))
	e.b.WS, e.b.undoLimit = slowDiff{e.b.WS}, 100*time.Millisecond
	if u := e.undo(x); !u.Overlap || u.Clean {
		t.Errorf("%+v", u)
	}
}
