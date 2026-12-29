package builder

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

func (e *orderEnv) together(x string, ids ...string) (string, error) {
	res, err := e.service().Revert(e.ctx, front, x, api.RevertBody{Together: ids})
	return res.ID, err
}

// three is a plant with three changes to one file, x the oldest, and one to another unit between.
func three(e *orderEnv) (x, y, other, z string) {
	return e.onPlant(lift("1")), e.onPlant(lift("2")), e.onPlant(tank("a")), e.onPlant(lift("3"))
}

func (e *orderEnv) onMain(path string) string {
	head, err := e.ws.Head(e.ctx)
	e.ok(err)
	return e.ws.file(head, path)
}

const tankFile = "units/tank/programs/x.st"

// The whole way: the card has all that has to go, one click files one request, and one approval
// takes it out in one commit. What isn't in the way stays.
func TestSeveralChangesGoOutTogether(t *testing.T) {
	e := orderSetup(t)
	s := e.service()
	was := e.onMain(liftMain)
	x, y, other, z := three(e)
	u := e.detail(s, x).Undo
	if !u.Overlap || ids(u.Together) != z+" "+y+" "+x || u.Together[2].Title == "" {
		t.Fatalf("%+v", u)
	}
	if u := e.undo(y); ids(u.Together) != z+" "+y {
		t.Errorf("the second: %+v", u)
	}
	if u := e.undo(z); !u.Clean || len(u.Together) != 0 {
		t.Errorf("the last one goes alone: %+v", u)
	}
	n := e.count()
	rv, err := e.together(x, z, y, x)
	e.ok(err)
	r := e.get(rv)
	if e.count() != n+1 || r.RevertOf != store.Reverts(z, y, x) || !strings.HasPrefix(r.Title, "Revert 3 changes: ") || !strings.Contains(r.Text, "\n- "+y+": ") {
		t.Fatalf("filed: %d, %+v", e.count()-n, r)
	}
	for _, id := range []string{x, y, z} {
		if _, err := s.Revert(e.ctx, front, id, api.RevertBody{}); code(err) != api.CodeWrongState {
			t.Errorf("another revert of %s: %v", id, err)
		}
	}
	e.one()
	d := e.detail(s, rv)
	if d.State != store.Review || !slices.Equal(d.Reverts, []string{z, y, x}) || d.Undo.Of.ID != x || ids(d.Undo.With) != z+" "+y ||
		!d.Undo.Clean || ids(d.Undo.Later) != other || !d.Undo.Mixed || len(d.Undo.Together) != 0 {
		t.Fatalf("in review: %+v %+v", d.Reverts, d.Undo)
	}
	if got := d.Rounds[0].Final.Summary; got != "Revert of requests "+z+", "+y+", "+x+"." {
		t.Errorf("%q", got)
	}
	e.ok(e.approve(rv))
	e.one()
	r = e.want(rv, store.Applied)
	if e.onMain(liftMain) != was || e.onMain(tankFile) != "a" {
		t.Error("main isn't as it was without them")
	}
	if !strings.Contains(e.ws.file(r.Merge, ".cuttle/requests/"+rv+".md"), `"revert_of": "`+z+" "+y+" "+x+`"`) {
		t.Error("the record doesn't name them")
	}
	for _, id := range []string{x, y, z} {
		if u := e.undo(id); !u.Out || u.Gone == nil || u.Gone.ID != rv {
			t.Errorf("%s afterwards: %+v", id, u)
		}
	}
	// And back: a revert of the revert has them all again.
	back := e.revert(rv)
	e.one()
	e.ok(e.approve(back))
	e.one()
	if e.want(back, store.Applied); e.onMain(liftMain) == was {
		t.Error("the revert of the revert changed nothing")
	}
	if u := e.undo(z); u.Out || !u.Clean {
		t.Errorf("back again: %+v", u)
	}
}

// Between the look at the card and the filing, one of the others moved on: nothing is filed.
func TestSeveralAreLookedAtAgainWhenFiled(t *testing.T) {
	for why, moves := range map[string]func(e *orderEnv, y string) error{
		"which goes out with it, has moved on": func(e *orderEnv, y string) error {
			_, err := e.st.Transition(y, store.Applying, func(r *store.Request) error { r.Again = &store.Again{By: "ben"}; return nil })
			return err
		},
		"already, which goes out with it": func(e *orderEnv, y string) error {
			_, err := e.st.CreateNew(store.Request{Title: "Revert", Text: "Revert", By: "ana", State: store.Queued, RevertOf: store.Reverts(y)})
			return err
		},
	} {
		e := orderSetup(t)
		x := e.onPlant(lift("1"))
		plant := e.b.Applier
		e.b.Applier = &fakeApplier{fail: true} // so that a person can have it tried once more
		y := e.inReview(lift("2"))
		e.ok(e.approve(y))
		e.one()
		e.want(y, store.ApplyFailed)
		e.b.Applier = plant
		z := e.onPlant(lift("3"))
		was, err := e.st.List()
		e.ok(err)
		e.ok(moves(e, y))
		n := e.count()
		e.b.Store = listed{e.st, was} // the card was made from this
		if _, err := e.together(x, z, y, x); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), why) || !strings.Contains(err.Error(), y) {
			t.Errorf("%v, want %q", err, why)
		}
		if e.count() != n {
			t.Errorf("%s: something was filed", why)
		}
	}
}

// listed lists the requests as they were.
type listed struct {
	store.Store
	was []store.Request
}

func (s listed) List() ([]store.Request, error) { return slices.Clone(s.was), nil }

// A later change that only the first guess took along stays.
func TestTogetherLeavesOutWhatIsNotNeeded(t *testing.T) {
	e := orderSetup(t)
	x, y := e.onPlant(lift("1")), e.onPlant(lift("2"))
	e.onPlant(lift("3"))
	e.onPlant(lift("2")) // and back, so main has what y made
	if u := e.undo(x); !u.Overlap || ids(u.Together) != y+" "+x {
		t.Errorf("%+v", u)
	}
}

// One of several is out by another revert: that says nothing of the others.
func TestOneOfSeveralIsOutAlready(t *testing.T) {
	e := orderSetup(t)
	x, y := e.onPlant(lift("1")), e.onPlant(lift("2"))
	rv, err := e.together(x, y, x)
	e.ok(err)
	e.one()
	r, err := e.st.CreateNew(store.Request{Title: "Revert", Text: "Revert", By: "ana", State: store.Queued, RevertOf: store.Reverts(y), Where: store.Where{Unit: "lift"}})
	e.ok(err)
	e.one()
	e.ok(e.approve(r.ID))
	e.one()
	e.want(r.ID, store.Applied)
	late := e.onPlant(lift("4"))
	if u := e.undo(rv); u.Out || u.Gone != nil || !u.Overlap || ids(u.Way) != late {
		t.Errorf("%+v", u)
	}
}

// Only the list that the card shows is filed, in its order.
func TestAnotherListThanTheCardsIsRefused(t *testing.T) {
	e := orderSetup(t)
	x, y, other, z := three(e)
	n := e.count()
	for what, l := range map[string][]string{
		"one missing": {z, x}, "one extra": {z, other, y, x}, "another order": {x, y, z}, "itself": {x}, "one twice": {z, y, y, x}, "not a request": {"what"},
	} {
		if _, err := e.together(x, l...); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "isn't what the card showed") {
			t.Errorf("%s: %v", what, err)
		}
	}
	late := e.onPlant(lift("4"))
	if _, err := e.together(x, z, y, x); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "isn't what the card showed") {
		t.Errorf("from before another change: %v", err)
	}
	if e.count() != n+1 {
		t.Error("something was filed")
	}
	if _, err := e.service().Revert(e.ctx, agent, x, api.RevertBody{Together: []string{late, z, y, x}}); err == nil {
		t.Error("filed by an agent")
	}
	e.b.WS, e.b.undoLimit = slowUndo{e.b.WS}, 50*time.Millisecond
	if _, err := e.together(x, late, z, y, x); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "can't say right now") {
		t.Errorf("without an answer: %v", err)
	}
}

// Nothing is offered that can't be done whole.
func TestWhenNothingIsOfferedTogether(t *testing.T) {
	e := orderSetup(t)
	x, y, _, z := three(e)
	has := func(what, want string) {
		t.Helper()
		if u := e.undo(x); !u.Overlap || ids(u.Together) != want {
			t.Errorf("%s: %q, want %q", what, ids(u.Together), want)
		}
	}
	all := z + " " + y + " " + x
	has("to begin with", all)
	rv := e.revert(z)
	has("one of them is being reverted", "")
	e.one()
	_, err := e.service().Reject(e.ctx, front, rv, api.RejectBody{})
	e.ok(err)
	has("no more", all)
	e.b.Store = inState{e.st, y, store.Applying}
	has("one is on its way to the plant", "")
	e.b.Store = e.st
	e.ws.commitOnMain(lift("by hand"))
	has("changed by hand since", "")
	e = orderSetup(t)
	x = e.onPlant(lift("0"))
	for i := range undoMost {
		if u := e.undo(x); i > 0 && len(u.Together) != i+1 {
			t.Errorf("%d in the way: %+v", i, u)
		}
		e.onPlant(lift(strings.Repeat("i", i+1)))
	}
	has("too many", "")
	if u := e.undo(x); u.First == nil || u.First.ID != e.newest() {
		t.Errorf("nine: %+v", u.First)
	}
	rv = e.revert(e.newest())
	if u := e.undo(x); u.First != nil {
		t.Errorf("that one is being reverted: %+v", u.First)
	}
	_, err = e.service().Reject(e.ctx, front, e.inReviewNow(rv), api.RejectBody{})
	e.ok(err)
	for i := range undoLook {
		e.onPlant(lift(strings.Repeat("j", i+1)))
	}
	if u := e.undo(x); u.First != nil || !u.Overlap || len(u.Together) != 0 {
		t.Errorf("more than were looked at: %+v", u)
	}
	e = orderSetup(t)
	x = e.onPlant(lift("0"))
	for range undoMost {
		e.onPlant(lift("1"))
		e.onPlant(lift("0"))
	}
	if u := e.undo(x); !u.Clean || u.First != nil || len(u.Together) != 0 {
		t.Errorf("many later changes, and nothing is in the way: %+v", u)
	}
}

func (e *orderEnv) newest() string {
	ms, err := e.ws.Merges(e.ctx, "")
	e.ok(err)
	return ms[0].ID
}

func (e *orderEnv) inReviewNow(id string) string {
	e.one()
	return e.want(id, store.Review).ID
}

func bothOf(ms ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range ms {
		maps.Copy(out, m)
	}
	return out
}

// A revert of an older change stays, unless it is in the way. Then the card says what comes back.
func TestTogetherWithARevertOfAnOlderChange(t *testing.T) {
	undone := func(e *orderEnv, id string) string {
		rv := e.revert(id)
		e.ok(e.approve(e.inReviewNow(rv)))
		e.one()
		return e.want(rv, store.Applied).ID
	}
	e := orderSetup(t)
	a := e.onPlant(lift("1"))
	x, _ := e.onPlant(lift("2")), e.onPlant(lift("1"))
	r := undone(e, a)
	u := e.undo(x)
	if !u.Overlap || ids(u.Together) != r+" "+x || ids(u.Back) != a || u.Back[0].Title == "" {
		t.Fatalf("in the way: %+v", u)
	}
	rv, err := e.together(x, r, x)
	e.ok(err)
	if u := e.undo(e.inReviewNow(rv)); ids(u.Back) != a {
		t.Errorf("in review: %+v", u)
	}

	// It changed another file of the same change, and nothing overlaps.
	e = orderSetup(t)
	a = e.onPlant(lift("5"))
	x = e.onPlant(bothOf(lift("5"), tank("1")))
	y := e.onPlant(bothOf(lift("6"), tank("2")))
	z := e.onPlant(bothOf(lift("5"), tank("1")))
	if u := e.undo(x); !u.Clean || ids(u.Together) != z+" "+y+" "+x || len(u.Back) != 0 {
		t.Fatalf("before: %+v", u)
	}
	undone(e, a)
	if u := e.undo(x); !u.Clean || ids(u.Same) != z+" "+y || len(u.Together) != 0 || len(u.Back) != 0 {
		t.Errorf("the others need the older change back: %+v", u)
	}

	// It changed the same file, and nothing overlaps: it can't need what came after its own change.
	e = orderSetup(t)
	a = e.onPlant(lift("1"))
	x, y = e.onPlant(lift("2")), e.onPlant(lift("1"))
	r = undone(e, a)
	z = e.onPlant(lift("2"))
	if u := e.undo(x); !u.Clean || ids(u.Later) != z+" "+r+" "+y || ids(u.Same) != z+" "+y {
		t.Errorf("the revert %s may need it: %+v", r, u)
	}
}

// slowSeveral has no answer in time for a list.
type slowSeveral struct{ Workspace }

func (w slowSeveral) RevertTree(ctx context.Context, commits []string, onto string) (Replayed, error) {
	if len(commits) == 1 {
		return w.Workspace.RevertTree(ctx, commits, onto)
	}
	<-ctx.Done()
	return Replayed{}, ctx.Err()
}

func TestALookThatRanOutOfTimeIsNoOtherList(t *testing.T) {
	e := orderSetup(t)
	x, y, _, z := three(e)
	e.b.WS, e.b.undoLimit = slowSeveral{e.b.WS}, 50*time.Millisecond
	if _, err := e.together(x, z, y, x); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "can't say right now") {
		t.Errorf("%v", err)
	}
}

// A later change to the same file can need this one, though nothing overlaps: both can go.
func TestWhatMayNeedTheChangeCanGoWithIt(t *testing.T) {
	e := orderSetup(t)
	x := e.onPlant(lift("1"))
	y := e.onPlant(lift("2"))
	other := e.onPlant(tank("a"))
	z := e.onPlant(lift("1"))
	u := e.undo(x)
	if !u.Clean || ids(u.Same) != z+" "+y || ids(u.Together) != z+" "+y+" "+x {
		t.Fatalf("%+v", u)
	}
	rv, err := e.together(x, z, y, x)
	e.ok(err)
	e.one()
	if u := e.undo(rv); !u.Clean || ids(u.Later) != other || len(u.Same) != 0 {
		t.Errorf("%+v", u)
	}
}

// With nothing else on main since, the plant ran this before.
func TestAMixOfSeveral(t *testing.T) {
	e := orderSetup(t)
	x, y := e.onPlant(lift("1")), e.onPlant(lift("2"))
	rv, err := e.together(x, y, x)
	e.ok(err)
	e.one()
	if u := e.undo(rv); u.Mixed || !u.Clean || len(u.Later) != 0 {
		t.Errorf("%+v", u)
	}
	e.ws.commitOnMain(map[string]string{"units/tank/by-hand.st": "h"})
	if u := e.undo(rv); !u.Mixed || !u.Clean {
		t.Errorf("by hand: %+v", u)
	}
}

// Main moved after the approval: the whole list is undone again, or nothing.
func TestAnApprovedRevertOfSeveralIsMadeAgainWhole(t *testing.T) {
	e := orderSetup(t)
	was := e.onMain(liftMain)
	x, y, _, z := three(e)
	rv, err := e.together(x, z, y, x)
	e.ok(err)
	e.one()
	e.onPlant(tank("b"))
	e.ok(e.approve(rv))
	e.steps()
	if e.want(rv, store.Applied); e.onMain(liftMain) != was || e.onMain(tankFile) != "b" {
		t.Errorf("lift %q, tank %q", e.onMain(liftMain), e.onMain(tankFile))
	}

	e = orderSetup(t)
	x, y, _, z = three(e)
	rv, err = e.together(x, z, y, x)
	e.ok(err)
	e.one()
	late := e.onPlant(lift("4"))
	if u := e.undo(rv); !u.Overlap || ids(u.Way) != late || len(u.Together) != 0 || u.Out {
		t.Errorf("in review: %+v", u)
	}
	e.ok(e.approve(rv))
	e.steps()
	r := e.want(rv, store.Failed)
	if !strings.HasPrefix(r.FailedReason, overlaps) || !strings.Contains(e.onMain(liftMain), "4") {
		t.Errorf("%q, lift %q", r.FailedReason, e.onMain(liftMain))
	}
}

// A list that can't be read, or doesn't fit main, fails the request with words wherever it is, and
// nothing of it is taken out. Its card and the others stay readable.
func TestABadListFailsTheRevert(t *testing.T) {
	const unread, never, order = "can't be read", "was never merged", "in the order that"
	for what, c := range map[string]struct {
		list func(x, y, z string) string
		why  string
	}{
		"two spaces":           {func(x, y, z string) string { return z + "  " + y + " " + x }, unread},
		"one twice":            {func(x, y, z string) string { return z + " " + z }, unread},
		"no id":                {func(x, y, z string) string { return "what" }, unread},
		"a bad one at the end": {func(x, y, z string) string { return z + " " + y + " what" }, unread},
		"the oldest first":     {func(x, y, z string) string { return x + " " + y + " " + z }, order},
		"one that isn't kept":  {func(x, y, z string) string { return z + " r-20200101-0001" }, never},
	} {
		for _, at := range []store.State{store.Queued, store.Approved} {
			for _, moved := range []bool{false, true} {
				e := orderSetup(t)
				s := e.service()
				x, y, _, z := three(e)
				rv, err := e.together(x, z, y, x)
				e.ok(err)
				bad := func() {
					_, err := e.st.Update(rv, func(r *store.Request) error { r.RevertOf = store.RevertList(c.list(x, y, z)); return nil })
					e.ok(err)
				}
				if at == store.Queued {
					bad()
				} else {
					e.one()
					e.want(rv, store.Review)
					bad()
					if d := e.detail(s, rv); d.Undo != nil {
						t.Errorf("%s: the card says %+v", what, d.Undo)
					}
					if plain, err := e.b.plainUndo(e.ctx, e.get(rv)); plain || err != nil {
						t.Errorf("%s: a plain undo: %v %v", what, plain, err)
					}
					e.ok(e.approve(rv))
				}
				if moved {
					e.ws.commitOnMain(tank("b"))
				}
				before := e.onMain(liftMain)
				e.one()
				r := e.want(rv, store.Failed)
				if !strings.Contains(r.FailedReason, c.why) || e.onMain(liftMain) != before {
					t.Errorf("%s, %s, moved %v: %q, lift %q", what, at, moved, r.FailedReason, e.onMain(liftMain))
				}
				if _, err := s.List(e.ctx, front, api.ListQuery{}); err != nil {
					t.Errorf("%s: the list: %v", what, err)
				}
			}
		}
	}
}

// Failed checks are approved for the whole list, and not when one of it isn't on main any more.
func TestARevertOfSeveralAlthoughChecksFailed(t *testing.T) {
	base, s := svcSetup(t, editLift)
	e := withOrderGate(base)
	was := e.onMain(liftMain)
	x, y, _, z := three(e)
	e.says(ruleFailed(testFailed))
	res, err := s.Revert(e.ctx, front, x, api.RevertBody{Together: []string{z, y, x}})
	e.ok(err)
	rv := res.ID
	e.one()
	d := e.detail(s, rv)
	if d.Override == nil || d.Override.Hash == "" {
		t.Fatalf("the card: %+v", d.Override)
	}
	for _, l := range []store.RevertList{store.Reverts(x), store.Reverts(z, x), store.Reverts(z, y)} {
		r := e.get(rv)
		r.RevertOf = l
		if plain, err := e.b.plainUndo(e.ctx, r); plain || err != nil {
			t.Errorf("the undo of three passes for that of %q: %v", l, err)
		}
	}
	_, err = s.Approve(e.ctx, front, rv, approveBody(d))
	e.ok(err)
	e.one()
	if e.want(rv, store.Applied); e.onMain(liftMain) != was {
		t.Errorf("lift %q", e.onMain(liftMain))
	}
}

// It can go onto the plant before its push, like a revert of one.
func TestARevertOfSeveralAheadOfItsPush(t *testing.T) {
	e, fr, _, x := remoteOrder(t)
	was := e.ws.commits[e.ws.commits[e.get(x).Merge].parent].files[liftMain]
	e.b.Remote = nil
	y, z := e.onPlant(lift("second")), e.onPlant(lift("third"))
	e.b.Remote = fr
	r, err := e.st.CreateNew(store.Request{Title: "Revert", Text: "Revert", By: "ana", State: store.Queued, RevertOf: store.Reverts(z, y, x), Where: store.Where{Unit: "lift"}})
	e.ok(err)
	e.one()
	e.ok(e.approve(e.want(r.ID, store.Review).ID))
	fr.down(errDown)
	e.one()
	e.ok(e.click(r.ID))
	e.one()
	got := e.get(r.ID)
	if got.Decision.ApplyNow == nil || got.Decision.ApplyNow.AppliedAt == nil || !got.Ahead() || e.onMain(liftMain) != was {
		t.Fatalf("%s %+v, lift %q", got.State, got.Decision.ApplyNow, e.onMain(liftMain))
	}
	all, err := e.st.List()
	e.ok(err)
	if on, err := StartOn(all, func() ([]Merge, error) { return e.ws.Merges(e.ctx, "") }); err != nil || on == nil || on.ID != r.ID {
		t.Errorf("a start takes %+v %v", on, err)
	}
}

// A death between the merge and its note: the next start goes on from main.
func TestARevertOfSeveralIsMergedOnce(t *testing.T) {
	e := orderSetup(t)
	x, y, _, z := three(e)
	rv, err := e.together(x, z, y, x)
	e.ok(err)
	e.one()
	e.ok(e.approve(rv))
	approved := e.get(rv)
	e.one()
	head := e.want(rv, store.Applied).Merge
	e.b.Store = asWas{e.st, approved}
	if err := e.b.approved(e.ctx, approved); err != nil && !errors.As(err, new(*store.WrongStateError)) {
		t.Fatal(err)
	}
	if now, _ := e.ws.Head(e.ctx); now != head {
		t.Error("merged twice")
	}
}

// asWas still has r as it was.
type asWas struct {
	store.Store
	r store.Request
}

func (s asWas) Get(id string) (store.Request, error) {
	if id == s.r.ID {
		return s.r, nil
	}
	return s.Store.Get(id)
}

func TestWhatStaysAfterARevertOfSeveral(t *testing.T) {
	by := map[string]*store.Request{}
	for id, of := range map[string]string{"x": "", "y": "", "z": "", "ryx": "y x", "rzy": "z y", "ryo": "y old", "rxo": "x old", "rr": "ryx"} {
		by[id] = &store.Request{ID: id, RevertOf: store.RevertList(of)}
	}
	for _, c := range []struct {
		ms, targets, stay, gone string
	}{
		{"ryx z y", "x", "z", "ryx"},
		{"rzy z y", "x", "", ""},
		{"ryo z y", "x", "ryo z", ""}, // what it did to the old one stays
		{"rxo z", "x", "rxo z", "rxo"},
		{"rr ryx z y", "x", "z y", ""},
		{"z y", "y x", "z", ""},
		{"z y", "z y x", "", ""},
	} {
		var ms []Merge
		for _, id := range strings.Fields(c.ms) {
			ms = append(ms, Merge{ID: id})
		}
		stay, gone := stays(ms, strings.Fields(c.targets), by)
		if strings.Join(stay, " ") != c.stay || gone != c.gone {
			t.Errorf("%q after %q: %v %q, want %q %q", c.ms, c.targets, stay, gone, c.stay, c.gone)
		}
	}
}

// Of a name that two changes lost, both old values are there, the older change's first, and what the
// revert doesn't take last.
func TestTheOldValuesOfSeveral(t *testing.T) {
	v := func(name, was, tick string, unfit bool) api.RevertedValue {
		x := api.RevertedValue{What: "tag", Name: name, Was: was, Tick: tick, Unfit: unfit, Before: "the change that lost " + was}
		if tick != "" || unfit {
			x.Fit = was
		}
		return x
	}
	most := 6.0
	outside := v("SP", "7", "", false)
	outside.Fit, outside.Range = "7", &contract.Range{Max: &most}
	unknown := v("SP", "7", "", false)
	unknown.Fit = "7"
	l := func(vs ...api.RevertedValue) api.RevertedUnit { return api.RevertedUnit{Values: vs} }
	for what, c := range map[string]struct {
		ls   []api.RevertedUnit // newest first
		want string
	}{
		"both fit":                     {[]api.RevertedUnit{l(v("SP", "7", "t7", false)), l(v("SP", "5", "t5", false))}, "5 t5, 7 t7"},
		"the older doesn't fit":        {[]api.RevertedUnit{l(v("SP", "7", "t7", false)), l(v("SP", "5", "", true))}, "7 t7, 5 "},
		"the same value":               {[]api.RevertedUnit{l(v("SP", "5", "t5", false)), l(v("SP", "5", "t5", false))}, "5 t5"},
		"three":                        {[]api.RevertedUnit{l(v("SP", "7", "t7", false)), l(v("PV", "1", "t1", false), v("SP", "6", "", true)), l(v("SP", "5", "t5", false))}, "5 t5, 7 t7, 6 , 1 t1"},
		"the newer doesn't fit":        {[]api.RevertedUnit{l(v("SP", "7", "", true)), l(v("SP", "5", "t5", false))}, "5 t5, 7 "},
		"the older is outside a range": {[]api.RevertedUnit{l(v("SP", "5", "t5", false)), l(outside)}, "5 t5, 7 "},
		"neither does":                 {[]api.RevertedUnit{l(v("SP", "7", "", true)), l(v("SP", "5", "", true))}, "5 , 7 "},
		"nobody knows of the newer":    {[]api.RevertedUnit{l(unknown), l(v("SP", "5", "t5", false))}, "5 t5, 7 "},
		"the newer can't be put back":  {[]api.RevertedUnit{l(v("SP", "7", "", false)), l(v("SP", "5", "t5", false))}, "5 t5, 7 "},
		"another name":                 {[]api.RevertedUnit{l(v("SP", "7", "t7", false)), l(v("PV", "5", "t5", false))}, "7 t7, 5 t5"},
		"only the older lost anything": {[]api.RevertedUnit{l(), l(v("SP", "5", "t5", false))}, "5 t5"},
	} {
		var got []string
		for _, x := range oneOfLost(c.ls).Values {
			got = append(got, x.Was+" "+x.Tick)
			if several := len(slices.DeleteFunc(slices.Clone(oneOfLost(c.ls).Values), func(y api.RevertedValue) bool { return y.Name != x.Name })) > 1; (x.Before != "") != several {
				t.Errorf("%s: %s is from before %q", what, x.Was, x.Before)
			}
		}
		if strings.Join(got, ", ") != c.want {
			t.Errorf("%s: %q, want %q", what, got, c.want)
		}
	}
	gone := oneOfLost([]api.RevertedUnit{{Why: api.RevertedGone}, l(v("SP", "5", "t5", false))})
	if gone.Why != "" || !gone.Some || len(gone.Values) != 1 {
		t.Errorf("the list of one is gone: %+v", gone)
	}
	if gone = oneOfLost([]api.RevertedUnit{{Why: api.RevertedGone}, l()}); gone.Why != api.RevertedGone {
		t.Errorf("and the other lost nothing: %+v", gone)
	}
	one := api.RevertedUnit{At: time.Now(), Values: []api.RevertedValue{unknown}, More: 2, Some: true, PutWhy: api.PutChecking}
	one.Values[0].Before = ""
	if got := oneOfLost([]api.RevertedUnit{one}); !reflect.DeepEqual(got, one) {
		t.Errorf("one alone: %+v", got)
	}
}

// The list of each change's own start is looked at, the newest change first.
func TestTheListsOfSeveral(t *testing.T) {
	e := savedSetup(t)
	base, _ := e.ws.Head(e.ctx)
	x, y := e.onPlant(lift("x")), e.onPlant(lift("y"))
	at := func(id string) string { return e.get(id).Merge }
	e.result(x, contract.UnitApply{})
	e.result(y, contract.UnitApply{})
	lists := []contract.LostList{{From: base, To: at(x)}, {From: at(x), To: at(y)}}
	r := store.Request{RevertOf: store.Reverts(y, x)}
	var got []int
	for _, l := range e.b.whichLists(e.ctx, r, "lift") {
		i, err := l.pick(lists)
		e.ok(err)
		got = append(got, i)
	}
	if !slices.Equal(got, []int{1, 0}) {
		t.Errorf("%v", got)
	}
	e.result(y, contract.UnitApply{OK: true}) // it ran, and lost nothing
	if ls := e.b.whichLists(e.ctx, r, "lift"); len(ls) != 1 {
		t.Errorf("%d", len(ls))
	}
}

// Two changes that one start brought to the unit lost what they lost once.
func TestAListOfTwoChangesCountsOnce(t *testing.T) {
	e := savedSetup(t)
	e.f.fakePutBack = fakePutBack{tick: "t1", fits: map[string]contract.PutFit{"fit": {Takes: true}}, became: contract.PutDone}
	head, _ := e.ws.Head(e.ctx)
	x, y := e.onPlant(lift("y1")), e.onPlant(lift("y2"))
	e.result(x, contract.UnitApply{})
	e.result(y, contract.UnitApply{})
	e.f.lists, e.f.more = []contract.LostList{{N: 4, From: head, To: e.get(y).Merge}}, 3
	r := e.get(e.revertOf(y, x))
	if l := e.b.revertedLost(e.ctx, r)["lift"]; l.More != 3 || len(l.Values) != 1 || l.Values[0].Before != "" {
		t.Errorf("%+v", l)
	}
}

// revertOf is a revert in review of the ids.
func (e *savedEnv) revertOf(ids ...string) string {
	r, err := e.st.CreateNew(store.Request{Title: "Revert", Text: "Revert", By: "ana", State: store.Queued, RevertOf: store.Reverts(ids...), Where: store.Where{Unit: "lift"}})
	e.ok(err)
	for range 4 { // its round, its checks and its saved values
		e.b.Step(e.ctx)
	}
	e.want(r.ID, store.Review)
	return r.ID
}

// Of a name that two changes lost, one value can be put back.
func TestOneTickForAName(t *testing.T) {
	e := savedSetup(t)
	e.f.fakePutBack = fakePutBack{tick: "t1", fits: map[string]contract.PutFit{"fit": {Takes: true}}, became: contract.PutDone}
	base, _ := e.ws.Head(e.ctx)
	x, y := e.onPlant(lift("y1")), e.onPlant(lift("y2"))
	e.result(x, contract.UnitApply{})
	e.result(y, contract.UnitApply{})
	at := func(id string) string { return e.get(id).Merge }
	e.f.each, e.f.fits = true, map[string]contract.PutFit{"fit0": {Takes: true}, "fit1": {Takes: true}}
	e.f.lists = []contract.LostList{{N: 1, From: base, To: at(x)}, {N: 2, From: at(x), To: at(y)}}
	e.f.starts("lift", "run-9", at(y))
	id := e.revertOf(y, x)
	vs := e.b.revertedLost(e.ctx, e.get(id))["lift"].Values
	if len(vs) != 2 || vs[0].Was != "71.0" || vs[1].Was != "71.1" || vs[0].Tick != "t10" || vs[0].Before == "" {
		t.Fatalf("%+v", vs)
	}
	if err := e.approves(id, vs[0].Tick, vs[1].Tick); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "only one can be put back") || len(e.f.kept) != 0 {
		t.Errorf("both: %v, kept %v", err, e.f.kept)
	}
	e.f.tick = vs[1].Tick
	e.f.each = false
	e.f.pickTick = map[int]string{0: vs[0].Tick, 1: vs[1].Tick}
	e.ok(e.approves(id, vs[1].Tick))
}
