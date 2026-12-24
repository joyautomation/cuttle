package builder

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/store"
)

func (e *cutEnv) service() *Service {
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
	undone := e.get(e.rv).RevertOf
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
	undone := e.get(e.rv).RevertOf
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
	if e.b.dropped[e.rv] != "" {
		t.Errorf("it still says %q", e.b.dropped[e.rv])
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

// Two reverts can both be sent before either is merged. The one on main comes first.
func TestTheNewsOfTwoReverts(t *testing.T) {
	e := aheadCase(t, "checkmain")
	// The older one is on main, so that the order isn't just the list's (newest first).
	_, err := e.st.Update(e.x, func(x *store.Request) error {
		x.RevertOf = e.rv
		x.CreatedAt = e.get(e.rv).CreatedAt.Add(-time.Minute)
		return nil
	})
	e.ok(err)
	_, err = e.st.Transition(e.x, store.Applying, nil)
	e.ok(err)
	for _, id := range []string{e.x, e.rv} {
		_, err := e.st.UpdateApplyNow(id, func(x *store.Request) error {
			d := *x.Decision
			d.ApplyNow = &store.ApplyNow{By: "ana"}
			x.Decision = &d
			return nil
		})
		e.ok(err)
	}
	var ids []string
	for _, a := range e.service().WithRunners(api.InstanceStatus{}).Ahead {
		ids = append(ids, a.Request)
	}
	if !slices.Equal(ids, []string{e.x, e.rv}) {
		t.Errorf("%v, want %s first", ids, e.x)
	}
}
