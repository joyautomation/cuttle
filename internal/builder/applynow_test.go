package builder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/store"
)

func (e *orderEnv) service() *Service {
	e.t.Helper()
	s, err := NewService(e.st, e.b, "dev-1", nil)
	e.ok(err)
	s.Logf = func(string, ...any) {}
	return s
}

// overTheWire is the click a browser makes: what the card got, sent back.
func overTheWire(t *testing.T, o *api.ApplyOffer) (b api.ApplyNowBody) {
	t.Helper()
	text, err := json.Marshal(o)
	if err == nil {
		err = json.Unmarshal(text, &b)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The card offers what the click takes, wherever the revert waits, and nothing after it.
func TestTheOfferIsWhatTheClickTakes(t *testing.T) {
	for where, why := range map[string]store.Trouble{"nothing tried": "", "checkmain": store.TroubleDown, "refused": store.TroubleRefused,
		"out for CI": store.TroubleDown, "red CI": store.TroubleCIRed, "merged": store.TroubleDown, "merged, refused": store.TroubleRefused} {
		e := aheadCase(t, where)
		s := e.service()
		d, err := s.Get(e.ctx, front, e.rv)
		e.ok(err)
		noNull(t, d)
		o := d.ApplyNow
		if o == nil || o.Blocked != "" || o.Why != why || !slices.Contains(d.Can, api.CanApplyNow) {
			t.Fatalf("%s: offer %+v, can %v", where, o, d.Can)
		}
		if d, err = s.ApplyNow(e.ctx, front, e.rv, overTheWire(t, o)); err != nil {
			t.Fatalf("%s: %v", where, err)
		}
		if a := d.Decision.ApplyNow; a == nil || a.By != "admin" || a.Why != why {
			t.Errorf("%s: %+v", where, a)
		}
		if d.ApplyNow != nil || slices.Contains(d.Can, api.CanApplyNow) || slices.Contains(d.Can, api.CanStopPush) {
			t.Errorf("%s: after the click it offers %+v, %v", where, d.ApplyNow, d.Can)
		}
		if _, err := s.ApplyNow(e.ctx, front, e.rv, overTheWire(t, o)); code(err) != api.CodeWrongState {
			t.Errorf("%s: a second click: %v", where, err)
		}
	}
}

// Nothing is offered on what can't go, and a revert that has to wait says for what.
func TestWhatIsNotOffered(t *testing.T) {
	e := aheadCase(t, "checkmain")
	s := e.service()
	offer := func(c api.Caller, id string) (*api.ApplyOffer, []string) {
		t.Helper()
		d, err := s.Get(e.ctx, c, id)
		e.ok(err)
		return d.ApplyNow, d.Can
	}
	if o, can := offer(front, e.x); o != nil || slices.Contains(can, api.CanApplyNow) {
		t.Errorf("an ordinary change: %+v %v", o, can)
	}
	if o, _ := offer(agent, e.rv); o != nil {
		t.Errorf("an agent: %+v", o)
	}
	e.b.Remote = nil
	if o, _ := offer(front, e.rv); o != nil {
		t.Errorf("without a git server: %+v", o)
	}
	e.wire(&cutter{}, true)
	_, err := e.st.Update(e.rv, func(x *store.Request) error { x.Latest().Tree = "other"; return nil })
	e.ok(err)
	if o, can := offer(front, e.rv); o == nil || !strings.Contains(o.Blocked, "plain undo") || o.Commit != "" || slices.Contains(can, api.CanApplyNow) {
		t.Errorf("not a plain undo: %+v %v", o, can)
	}
}

// What goes along is in the offer, and the change that is undone is one of it while the
// unit doesn't run that.
func TestTheOfferNamesWhatGoesAlong(t *testing.T) {
	e := aheadCase(t, "checkmain")
	undone := string(e.get(e.rv).RevertOf)
	e.behind(undone)
	d, err := e.service().Get(e.ctx, front, e.rv)
	e.ok(err)
	if o := d.ApplyNow; o == nil || !slices.Equal(o.Along, []string{undone}) {
		t.Errorf("offer %+v", o)
	}
}

// Only a person at the front page, behind two walls.
func TestOnlyAPersonAppliesNow(t *testing.T) {
	e := aheadCase(t, "checkmain")
	s := e.service()
	d, err := s.Get(e.ctx, front, e.rv)
	e.ok(err)
	b := overTheWire(t, d.ApplyNow)
	for name, c := range map[string]api.Caller{"agent": agent, "unit page": unitPage,
		"service": {From: authz.Service, Service: "reef"}, "twin": {User: "admin", From: authz.Twin}, "runner": {User: "admin", From: authz.Runner}} {
		for wall, w := range map[string]*[]authz.Kind{"none": nil, "its own": &onCard, "the second": &decides} {
			if w != nil {
				was := *w
				*w = []authz.Kind{authz.Front, c.From}
				defer func() { *w = was }()
				_, err = s.ApplyNow(e.ctx, c, e.rv, b)
				*w = was
			} else {
				_, err = s.ApplyNow(e.ctx, c, e.rv, b)
			}
			if code(err) != api.CodeForbidden && !(c.User == "" && code(err) == api.CodeUnauthenticated) {
				t.Errorf("%s, open wall: %s: %v", name, wall, err)
			}
		}
	}
	if _, err := s.ApplyNow(e.ctx, api.Caller{From: authz.Front}, e.rv, b); code(err) != api.CodeUnauthenticated {
		t.Errorf("nobody: %v", err)
	}
	if _, err := s.ApplyNow(e.ctx, front, "../x", b); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a malformed id: %v", err)
	}
	if e.get(e.rv).Decision.ApplyNow != nil {
		t.Fatal("somebody got through")
	}
}

// Every page hears of the click, of the plant and of the push, and what /instance says of
// it goes with them.
func TestTheNewsOfARevertAhead(t *testing.T) {
	e := aheadCase(t, "checkmain")
	s := e.service()
	ahead := func() *api.AheadRevert {
		if l := s.WithRunners(api.InstanceStatus{}).Ahead; len(l) > 0 {
			return &l[0]
		}
		return nil
	}
	was := e.get(e.rv)
	step := func(what string) {
		t.Helper()
		is := e.get(e.rv)
		if remoteStep(was) == remoteStep(is) {
			t.Errorf("%s: the card isn't told", what)
		}
		was = is
	}
	if a := ahead(); a != nil {
		t.Errorf("before the click: %+v", a)
	}
	e.ok(e.click(e.rv))
	step("the click")
	if a := ahead(); a == nil || a.Request != e.rv || a.By != "ana" || a.At.IsZero() || a.AppliedAt != nil || a.OK {
		t.Errorf("after the click: %+v", a)
	}
	e.b.unpushed = &api.UnpushedRevert{Request: e.rv}
	for range 3 {
		e.one()
		if e.get(e.rv).Ahead() {
			break
		}
	}
	step("on the plant")
	if a := ahead(); a == nil || a.AppliedAt == nil || !a.OK {
		t.Errorf("on the plant: %+v", a)
	}
	if v := s.WithRunners(api.InstanceStatus{}).UnpushedRevert; v != nil {
		t.Errorf("the same news twice: %+v", v)
	}
	e.b.noteWaiting([]store.Request{e.get(e.rv), e.get(e.x)})
	if d := e.get(e.x).Remote.Detail; d != "waits until the git server has the revert "+e.rv {
		t.Errorf("the one behind it says %q", d)
	}
	e.fr.down(nil)
	e.ck.add(time.Hour)
	for range 3 {
		e.one()
	}
	step("the push")
	if a := ahead(); a != nil {
		t.Errorf("pushed: %+v", a)
	}
}

// A revert whose apply failed says so in the news.
func TestTheNewsOfARevertThatDidNotRun(t *testing.T) {
	e := aheadCase(t, "checkmain")
	e.p.sick = true
	e.ok(e.click(e.rv))
	for range 3 {
		if e.one(); e.get(e.rv).Ahead() {
			break
		}
	}
	if a := e.service().WithRunners(api.InstanceStatus{}).Ahead; len(a) != 1 || a[0].AppliedAt == nil || a[0].OK {
		t.Errorf("%+v", a)
	}
}

// A revert on its way to the plant can't be stopped, so no card says so.
func TestNoCardSendsToAStopThatIsRefused(t *testing.T) {
	e := aheadCase(t, "merged")
	r, x := e.get(e.rv), e.get(e.x)
	x.Remote = nil
	say := func() string { return waitingTurn([]store.Request{r, x}, x, turnView{first: &r}).Text }
	if !strings.Contains(say(), "Stop the push") {
		t.Errorf("before the click: %s", say())
	}
	d := *r.Decision
	d.ApplyNow = &store.ApplyNow{By: "ana"}
	r.Decision = &d
	if strings.Contains(say(), "Stop the push") {
		t.Errorf("after it: %s", say())
	}
}

// While a step keeps failing here, the card says that and when it goes on.
func TestARevertThatRestsSaysSo(t *testing.T) {
	e := aheadCase(t, "checkmain")
	r := e.get(e.rv)
	due := e.b.now().Add(40 * time.Second)
	e.b.setDue(e.rv, due)
	e.b.rest[e.rv] = true
	if w := e.b.resting(r); w != nil {
		t.Errorf("before the click: %+v", w)
	}
	e.ok(e.click(e.rv))
	e.b.setDue(e.rv, due)
	e.b.rest[e.rv] = true
	d, err := e.service().Get(e.ctx, front, e.rv)
	e.ok(err)
	if d.Waiting == nil || d.Waiting.Why != api.WaitLocal || !strings.Contains(d.Waiting.Text, "again in 40s") {
		t.Errorf("waiting %+v", d.Waiting)
	}
	e.ck.add(time.Minute)
	if w := e.b.resting(e.get(e.rv)); w != nil {
		t.Errorf("when it is due: %+v", w)
	}
	delete(e.b.rest, e.rv)
	e.b.setDue(e.rv, e.b.now().Add(time.Hour))
	if w := e.b.resting(e.get(e.rv)); w != nil {
		t.Errorf("waiting for the remote only: %+v", w)
	}
}

// A click that Cuttle didn't follow is on the card with its reason, until the next one.
func TestADroppedClickIsSaid(t *testing.T) {
	e := aheadCase(t, "checkmain")
	s := e.service()
	undone := string(e.get(e.rv).RevertOf)
	offer := func() *api.ApplyOffer {
		t.Helper()
		d, err := s.Get(e.ctx, front, e.rv)
		e.ok(err)
		return d.ApplyNow
	}
	e.ok(e.click(e.rv))
	ran := e.p.runs
	e.behind(undone)
	e.one()
	o := offer()
	if o == nil || o.Dropped != undone+" would have gone along, and that wasn't in the warning" || !slices.Equal(o.Along, []string{undone}) {
		t.Fatalf("offer %+v", o)
	}
	was := e.get(e.rv)
	tree := was.Latest().Tree
	set := func(tree string) {
		_, err := e.st.Update(e.rv, func(x *store.Request) error { x.Latest().Tree = tree; return nil })
		e.ok(err)
	}
	set("other")
	if b := offer(); b.Blocked == "" || b.Dropped != o.Dropped {
		t.Errorf("blocked: %+v", b)
	}
	set(tree)
	_, err := s.ApplyNow(e.ctx, front, e.rv, overTheWire(t, o))
	e.ok(err)
	e.p.runs = ran
	if x := e.b.dropped[e.rv]; x.why != "" {
		t.Errorf("it still says %q", x.why)
	}
	// It was about that approval: a new one starts with nothing said.
	e.behind(undone)
	set(tree)
	e.b.dropped[e.rv] = droppedClick{e.get(e.rv).Decision.At, "why"}
	_, err = e.st.UpdateApplyNow(e.rv, func(x *store.Request) error {
		d := *x.Decision
		d.ApplyNow = nil
		x.Decision = &d
		return nil
	})
	e.ok(err)
	if o := offer(); o == nil || o.Dropped != "why" {
		t.Fatalf("offer %+v", o)
	}
	_, err = e.st.Transition(e.rv, store.Review, func(x *store.Request) error { x.Decision = nil; return nil })
	e.ok(err)
	e.ck.add(time.Second)
	e.ok(e.approve(e.rv))
	if o := offer(); o == nil || o.Dropped != "" {
		t.Errorf("on a new approval: %+v", o)
	}
}

// The units' result alone, with nothing new from the git server, is news for the card.
func TestTheUnitsResultIsNews(t *testing.T) {
	now := time.Now()
	r := store.Request{State: store.Applying, Remote: &store.RemoteGate{}, Decision: &store.Decision{ApplyNow: &store.ApplyNow{}}}
	was := remoteStep(r)
	r.Decision = &store.Decision{ApplyNow: &store.ApplyNow{AppliedAt: &now}}
	if remoteStep(r) == was {
		t.Error("the card isn't told")
	}
}

// twoWaiting is two approved reverts, of two changes, that wait for a remote that is down.
func twoWaiting(t *testing.T) (e *cutEnv, rv2 string) {
	o, fr, ck, target := remoteOrder(t)
	o.b.Remote = nil
	target2 := o.onPlant(over("y"))
	o.b.Remote = fr
	e = &cutEnv{orderEnv: o, fr: fr, ck: ck, p: &plant{swaps: map[string]int{}}}
	e.rv = e.revert(target)
	e.one()
	rv2 = e.revert(target2)
	e.one()
	head, _ := e.ws.Head(e.ctx)
	fr.remoteMain, e.p.runs = head, head
	e.wire(&cutter{}, true)
	fr.down(errDown)
	e.ok(e.approve(e.rv))
	ck.add(time.Second)
	e.ok(e.approve(rv2))
	for range 4 {
		e.b.Step(e.ctx)
		ck.add(11 * time.Second)
	}
	for _, id := range []string{e.rv, rv2} {
		if r := e.want(id, store.Approved); r.Remote == nil || r.Remote.Trouble != store.TroubleDown {
			t.Fatalf("%s doesn't wait for the remote: %+v", id, r.Remote)
		}
	}
	return e, rv2
}

// sent marks id as sent onto the plant, past every check of the click's.
func (e *cutEnv) sent(id string) {
	e.t.Helper()
	_, err := e.st.UpdateApplyNow(id, func(x *store.Request) error {
		d := *x.Decision
		d.ApplyNow = &store.ApplyNow{By: "ana", At: e.b.now(), Why: store.TroubleDown}
		x.Decision = &d
		return nil
	})
	e.ok(err)
}

// While one revert is on its way to the plant, or there and not pushed, no other can be
// sent: it would be held for as long as that takes, and followed long after the click.
func TestASecondClickIsRefused(t *testing.T) {
	e, rv2 := twoWaiting(t)
	s := e.service()
	o, err := s.Get(e.ctx, front, rv2)
	e.ok(err)
	if o.ApplyNow == nil || o.ApplyNow.Blocked != "" {
		t.Fatalf("offer %+v", o.ApplyNow)
	}
	e.ok(e.click(e.rv))
	for _, where := range []string{"on its way", "on the plant"} {
		d, err := s.Get(e.ctx, front, rv2)
		e.ok(err)
		if d.ApplyNow == nil || d.ApplyNow.Blocked != e.rv+" is on its way to the plant, and nothing else goes until the git server has it" || slices.Contains(d.Can, api.CanApplyNow) {
			t.Errorf("%s: offer %+v, can %v", where, d.ApplyNow, d.Can)
		}
		if _, err := s.ApplyNow(e.ctx, front, rv2, overTheWire(t, o.ApplyNow)); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), e.rv+" is on its way") {
			t.Errorf("%s: %v", where, err)
		}
		if e.get(rv2).GoesNow() {
			t.Fatalf("%s: taken", where)
		}
		for i := 0; i < 4 && !e.get(e.rv).Ahead(); i++ {
			e.b.Step(e.ctx)
		}
	}
	// The remote has the first: the second goes the ordinary way.
	e.fr.down(nil)
	e.fr.ci = []CIResult{{State: CIPass, Seen: true}}
	for i := 0; i < 14 && !e.get(rv2).State.Terminal(); i++ {
		e.ck.add(6 * time.Minute)
		e.b.Step(e.ctx)
	}
	if r := e.want(rv2, store.Applied); r.Decision.ApplyNow != nil || trailer(e.ws.commits[r.Merge], "Cuttle-Sent-Before-Push") != "" {
		t.Errorf("%+v", r.Decision)
	}
}

// One that was sent and has ended is in nobody's way, or the first would be the last.
func TestASecondClickAfterTheFirstHasEnded(t *testing.T) {
	r := store.Request{ID: "r-2", State: store.Approved}
	for state, blocks := range map[store.State]bool{store.Approved: true, store.Applying: true, store.Applied: false, store.ApplyFailed: false, store.Rejected: false} {
		x := store.Request{ID: "r-1", State: state, Remote: &store.RemoteGate{MainPushed: true},
			Decision: &store.Decision{Kind: store.Approve, ApplyNow: &store.ApplyNow{By: "ana"}}}
		if why := inTheWay([]store.Request{x, r}, r); (why != "") != blocks {
			t.Errorf("%s: %q", state, why)
		}
	}
}

// alsoMerged is main with id on it.
type alsoMerged struct {
	Workspace
	id string
}

func (w alsoMerged) Merges(ctx context.Context, without string) ([]Merge, error) {
	ms, err := w.Workspace.Merges(ctx, without)
	return append([]Merge{{ID: w.id}}, ms...), err
}

// A request whose push is through, and that isn't applied yet, holds no main. It still
// would put the plant back behind the revert, so nothing is offered.
func TestNoOfferBehindOneThatIsStillApplied(t *testing.T) {
	e, rv2 := twoWaiting(t)
	s := e.service()
	o, err := s.Get(e.ctx, front, rv2)
	e.ok(err)
	_, err = e.st.Transition(e.rv, store.Applying, func(x *store.Request) error {
		x.RevertOf, x.Merge, x.Remote = "", "m", &store.RemoteGate{Phase: store.RemoteStaged, MainPushed: true}
		return nil
	})
	e.ok(err)
	e.b.WS = alsoMerged{e.b.WS, e.rv}
	d, err := s.Get(e.ctx, front, rv2)
	e.ok(err)
	if d.ApplyNow == nil || d.ApplyNow.Blocked != e.rv+" is merged and still on its way" || slices.Contains(d.Can, api.CanApplyNow) {
		t.Errorf("offer %+v, can %v", d.ApplyNow, d.Can)
	}
	if _, err := s.ApplyNow(e.ctx, front, rv2, overTheWire(t, o.ApplyNow)); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), e.rv+" is merged") || e.get(rv2).GoesNow() {
		t.Errorf("the click: %v", err)
	}
}

// midClick does something while a click asks what goes along: after its first look at the
// other requests, and before it is saved.
type midClick struct {
	Workspace
	do func()
}

func (w *midClick) Merges(ctx context.Context, without string) ([]Merge, error) {
	ms, err := w.Workspace.Merges(ctx, without)
	if do := w.do; do != nil && without == "" {
		w.do = nil
		do()
	}
	return ms, err
}

// Of two clicks at the same moment one is taken, and none that a commit came before.
func TestTwoClicksAtTheSameMoment(t *testing.T) {
	for what, c := range map[string]struct {
		do  func(e *cutEnv)
		why string
	}{
		"a click": {func(e *cutEnv) { e.ok(e.click(e.rv)) }, " is on its way to the plant"},
		"a commit": {func(e *cutEnv) {
			_, err := e.st.Transition(e.rv, store.Applying, func(x *store.Request) error {
				x.Merge, x.Remote = "m", &store.RemoteGate{Phase: store.RemoteStaged}
				return nil
			})
			e.ok(err)
		}, " is merged and still on its way"},
	} {
		e, rv2 := twoWaiting(t)
		seen := e.seen(rv2)
		e.b.WS = &midClick{e.b.WS, func() { c.do(e) }}
		_, err := e.b.ApplyNow(e.ctx, rv2, "ana", seen)
		var wrong *store.WrongStateError
		if !errors.As(err, &wrong) || !strings.Contains(err.Error(), e.rv+c.why) {
			t.Errorf("%s: %v", what, err)
		}
		if e.get(rv2).GoesNow() {
			t.Errorf("%s: both are taken", what)
		}
	}
}

// A click that got past all of that, and that another request then holds up, is dropped
// with the reason. Nothing says meanwhile that it is on its way.
func TestAClickThatIsHeldUpIsDropped(t *testing.T) {
	for _, first := range []string{"a revert ahead", "an ordinary request"} {
		e, rv2 := twoWaiting(t)
		s, holder := e.service(), e.rv
		if first == "a revert ahead" {
			e.ok(e.click(e.rv))
			for i := 0; i < 4 && !e.get(e.rv).Ahead(); i++ {
				e.b.Step(e.ctx)
			}
		} else {
			_, err := e.st.Transition(e.rv, store.Applying, func(x *store.Request) error {
				x.RevertOf, x.Merge, x.Remote = "", "m", &store.RemoteGate{Phase: store.RemoteStaged}
				return nil
			})
			e.ok(err)
			e.b.setDue(e.rv, e.b.now().Add(time.Hour))
		}
		e.sent(rv2)
		for _, a := range s.WithRunners(api.InstanceStatus{}).Ahead {
			if a.Request == rv2 {
				t.Errorf("%s: the list says that %s is on its way", first, rv2)
			}
		}
		e.b.Step(e.ctx)
		d, err := s.Get(e.ctx, front, rv2)
		e.ok(err)
		if r := e.want(rv2, store.Approved); r.GoesNow() || r.Decision == nil || r.Merge != "" {
			t.Fatalf("%s: %+v", first, r.Decision)
		}
		if d.ApplyNow == nil || d.ApplyNow.Dropped != holder+" was merged meanwhile and held it up" || d.ApplyNow.Blocked == "" {
			t.Errorf("%s: offer %+v", first, d.ApplyNow)
		}
	}
	// Without a git server nothing is owed, and one that is on main already isn't held up.
	e, rv2 := twoWaiting(t)
	_, err := e.st.Transition(e.rv, store.Applying, func(x *store.Request) error { x.Remote = &store.RemoteGate{}; return nil })
	e.ok(err)
	e.sent(rv2)
	all, err := e.st.List()
	e.ok(err)
	ws, fr := e.b.WS, e.b.Remote
	e.b.WS = isMerged{ws}
	if e.b.dropHeld(e.ctx, all) || !e.get(rv2).GoesNow() {
		t.Error("dropped, and main has it")
	}
	e.b.WS, e.b.Remote = ws, nil
	if e.b.dropHeld(e.ctx, all) || !e.get(rv2).GoesNow() {
		t.Error("dropped without a git server")
	}
	e.b.Remote = fr
	if !e.b.dropHeld(e.ctx, all) || e.get(rv2).GoesNow() {
		t.Error("not dropped")
	}
}

type isMerged struct{ Workspace }

// mergedUnread is a git that can't say what is on main, while on.
type mergedUnread struct {
	Workspace
	on bool
}

func (w *mergedUnread) Merged(ctx context.Context, id string) (string, bool, error) {
	if w.on {
		return "", false, errDisk
	}
	return w.Workspace.Merged(ctx, id)
}

// noDrop refuses every write of a click.
type noDrop struct {
	store.Store
	on bool
}

func (s *noDrop) UpdateApplyNow(id string, fn func(*store.Request) error) (store.Request, error) {
	if s.on {
		return store.Request{}, errDisk
	}
	return s.Store.UpdateApplyNow(id, fn)
}

// A click that is held up and can't be dropped, because something here fails, stays. The
// log says what failed, and the card that the revert waits, and for which request. Once it
// can be, it is dropped.
func TestAHeldClickThatCannotBeDropped(t *testing.T) {
	for _, fault := range []string{"git", "the store"} {
		e, rv2 := twoWaiting(t)
		s := e.service()
		card := func() api.Detail {
			t.Helper()
			d, err := s.Get(e.ctx, front, rv2)
			e.ok(err)
			return d
		}
		e.ok(e.click(e.rv))
		for i := 0; i < 4 && !e.get(e.rv).Ahead(); i++ {
			e.b.Step(e.ctx)
		}
		if d := card(); d.Waiting != nil && d.Waiting.Why == api.WaitHeld {
			t.Errorf("%s: nobody sent it, and it is held up: %+v", fault, d.Waiting)
		}
		e.sent(rv2)
		git, st := &mergedUnread{e.b.WS, fault == "git"}, &noDrop{e.b.Store, fault != "git"}
		e.b.WS, e.b.Store = git, st
		var log []string
		e.b.Logf = func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }
		for range 3 {
			e.ck.add(6 * time.Minute)
			e.b.Step(e.ctx)
		}
		if r := e.want(rv2, store.Approved); !r.GoesNow() || r.Merge != "" {
			t.Fatalf("%s: %+v, merged %q", fault, r.Decision.ApplyNow, r.Merge)
		}
		if d := card(); d.Waiting == nil || d.Waiting.Why != api.WaitHeld || !strings.Contains(d.Waiting.Text, e.rv) {
			t.Errorf("%s: the card: %+v", fault, d.Waiting)
		}
		if !slices.ContainsFunc(log, func(l string) bool { return strings.Contains(l, rv2) && strings.Contains(l, errDisk.Error()) }) {
			t.Errorf("%s: the log: %q", fault, log)
		}
		git.on, st.on = false, false
		e.b.Step(e.ctx)
		if d := card(); e.get(rv2).GoesNow() || d.ApplyNow == nil || d.ApplyNow.Dropped != e.rv+" was merged meanwhile and held it up" || d.Waiting != nil && d.Waiting.Why == api.WaitHeld {
			t.Errorf("%s, and it is over: %+v, %+v", fault, d.ApplyNow, d.Waiting)
		}
	}
}

// Nothing is held up once the other request has ended, whatever was noted meanwhile, or
// without a git server.
func TestAClickIsNotHeldUpByWhatHasEnded(t *testing.T) {
	e, rv2 := twoWaiting(t)
	e.sent(rv2)
	r, err := e.st.Update(rv2, func(x *store.Request) error {
		x.Remote = &store.RemoteGate{Phase: store.RemoteFailed, Detail: "waits until the git server has the revert " + e.rv}
		return nil
	})
	e.ok(err)
	if w := e.b.heldUp(r); w != nil {
		t.Errorf("nothing is merged: %+v", w)
	}
	_, err = e.st.Transition(e.rv, store.Applying, func(x *store.Request) error { x.Remote = &store.RemoteGate{}; return nil })
	e.ok(err)
	if w := e.b.heldUp(r); w == nil {
		t.Error("one is merged")
	}
	e.b.Remote = nil
	if w := e.b.heldUp(r); w != nil {
		t.Errorf("without a git server: %+v", w)
	}
}

func (isMerged) Merged(context.Context, string) (string, bool, error) { return "m", true, nil }

// A unit that is down lacks what came after the commit that it ran last. When nobody knows
// that, it is named itself, and the record doesn't list all of main.
func TestAUnitThatIsDown(t *testing.T) {
	down := func(last string) (e *cutEnv, before, x string) {
		o, fr, ck, target := remoteOrder(t)
		o.b.Remote = nil
		o.onPlant(over("yy"))
		before, _ = o.ws.Head(o.ctx)
		x = o.onPlant(over("yyy"))
		o.b.Remote = fr
		e = &cutEnv{orderEnv: o, fr: fr, ck: ck, p: &plant{swaps: map[string]int{}}}
		e.rv = e.revert(target)
		e.one()
		head, _ := e.ws.Head(e.ctx)
		fr.remoteMain, e.p.runs = head, head
		e.wire(&cutter{}, true)
		fr.down(errDown)
		e.ok(e.approve(e.rv))
		e.b.Runs = func(string) (map[string]string, error) {
			return map[string]string{"lift": e.p.runs, "tank": "", "pump": ""}, nil
		}
		e.b.Ran = func(unit string) string {
			return map[string]string{"head": head, "before": before}[last]
		}
		return e, before, x
	}
	offer := func(e *cutEnv) *api.ApplyOffer {
		t.Helper()
		d, err := e.service().Get(e.ctx, front, e.rv)
		e.ok(err)
		if d.ApplyNow == nil || d.ApplyNow.Blocked != "" {
			t.Fatalf("offer %+v", d.ApplyNow)
		}
		return d.ApplyNow
	}
	e, _, _ := down("head")
	if o := offer(e); len(o.Along) != 0 || len(o.Starts) != 0 || len(o.Named) != 0 {
		t.Errorf("it ran all of main: %+v", o)
	}
	e, _, x := down("before")
	if o := offer(e); !slices.Equal(o.Along, []string{x}) || len(o.Starts) != 0 || len(o.Named) != 0 {
		t.Errorf("it lacks %s: %+v", x, o)
	}

	for what, c := range map[string]struct {
		change func(e *cutEnv, before string) // before the merge
		goes   bool
	}{
		"nothing": {func(*cutEnv, string) {}, true},
		"another unit goes down": {func(e *cutEnv, _ string) {
			e.b.Runs = func(string) (map[string]string, error) {
				return map[string]string{"lift": e.p.runs, "tank": "", "pump": "", "well": ""}, nil
			}
		}, false},
		"a unit is put back": {func(e *cutEnv, before string) { e.p.runs = before }, false},
		"main has more": {func(e *cutEnv, before string) {
			_, err := e.st.UpdateApplyNow(e.rv, func(x *store.Request) error {
				d, a := *x.Decision, *x.Decision.ApplyNow
				a.Main = before
				d.ApplyNow, x.Decision = &a, &d
				return nil
			})
			e.ok(err)
		}, false},
	} {
		e, before, x := down("")
		s, o := e.service(), offer(e)
		if len(o.Along) < 3 || !slices.Equal(o.Starts, []string{"pump", "tank"}) || len(o.Named) != 0 {
			t.Fatalf("offer %+v", o)
		}
		for part, change := range map[string]func(b *api.ApplyNowBody){
			"along": func(b *api.ApplyNowBody) { b.Along = b.Along[1:] }, "starts": func(b *api.ApplyNowBody) { b.Starts = nil },
			"named": func(b *api.ApplyNowBody) { b.Named = []string{x} }} {
			b := overTheWire(t, o)
			change(&b)
			if _, err := s.ApplyNow(e.ctx, front, e.rv, b); code(err) != api.CodeWrongState {
				t.Errorf("another %s: %v", part, err)
			}
		}
		e.b.Sink = e.sink // NewService took it
		_, err := s.ApplyNow(e.ctx, front, e.rv, overTheWire(t, o))
		e.ok(err)
		main, _ := e.ws.Head(e.ctx)
		if a := e.get(e.rv).Decision.ApplyNow; len(a.Along) != 0 || !slices.Equal(a.Starts, o.Starts) || a.Main != main {
			t.Errorf("the decision: %+v", a)
		}
		if ev := e.sink.events; len(ev) == 0 || !strings.Contains(ev[len(ev)-1].Text, "started with everything on main: pump, tank") {
			t.Errorf("the activity: %+v", ev)
		}
		c.change(e, before)
		e.b.Step(e.ctx)
		if r := e.get(e.rv); r.Ahead() != c.goes || r.GoesNow() {
			t.Errorf("%s: %s, %+v", what, r.State, r.Decision.ApplyNow)
		}
	}

	// What a unit that runs lacks is named beside the one that is down.
	e, before, x := down("")
	e.p.runs = before
	if o := offer(e); !slices.Equal(o.Named, []string{x}) || len(o.Along) < 3 {
		t.Errorf("offer %+v", o)
	}
	e.ok(e.click(e.rv))
	if a := e.get(e.rv).Decision.ApplyNow; !slices.Equal(a.Along, []string{x}) {
		t.Errorf("the decision: %+v", a)
	}
	e.b.Step(e.ctx)
	if !e.get(e.rv).Ahead() {
		t.Error("it didn't go")
	}
}

// What is said of the push goes by the units' result.
func TestAPushThatIsOwedDoesNotSayOnThePlant(t *testing.T) {
	for _, sick := range []bool{false, true} {
		e := aheadCase(t, "checkmain")
		e.p.sick = sick
		e.ok(e.click(e.rv))
		for i := 0; i < 4 && (!e.get(e.rv).Ahead() || e.get(e.rv).Remote.Detail == ""); i++ {
			e.b.Step(e.ctx)
		}
		want, never := "on the plant, push pending: ", "applied here, not known to be on the git server: "
		if sick {
			want, never = "not on every unit, push pending: ", "not on every unit, and not known to be on the git server: "
		}
		if d := e.get(e.rv).Remote.Detail; !strings.HasPrefix(d, want) {
			t.Errorf("sick %v: %q", sick, d)
		}
		e.restart(false)
		for i := 0; i < 4 && !e.get(e.rv).State.Terminal(); i++ {
			e.b.Step(e.ctx)
		}
		if d := e.get(e.rv).Remote.Detail; !strings.HasPrefix(d, never) {
			t.Errorf("sick %v, without a git server: %q", sick, d)
		}
	}
}
