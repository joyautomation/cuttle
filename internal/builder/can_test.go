package builder

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/store"
)

// can is what the card offers c on id.
func canOf(t *testing.T, s *Service, c api.Caller, id string) []string {
	t.Helper()
	d, err := s.Get(context.Background(), c, id)
	if err != nil {
		t.Fatal(err)
	}
	return d.Can
}

// TestCanPickupAndDrop: the card offers a pickup to everyone but the
// requester, and the way back to the picker and the requester alone.
func TestCanPickupAndDrop(t *testing.T) {
	e, s := svcSetup(t, editLift)
	admin, bob, carol := asUser("admin"), asUser("bob"), asUser("carol")
	mk := func(edit func(*store.Request)) string {
		r := store.Request{Title: "x", Text: "x", By: "bob", State: store.Queued, Where: store.Where{Instance: "dev-1", Unit: "lift", Page: "/"}}
		if edit != nil {
			edit(&r)
		}
		r, err := e.st.CreateNew(r)
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	want := func(what string, c api.Caller, id string, w ...string) {
		t.Helper()
		if got := canOf(t, s, c, id); !slices.Equal(got, w) {
			t.Errorf("%s, to %s: can %v, want %v", what, c.User, got, w)
		}
	}
	id := mk(nil)
	want("shared", admin, id, api.CanPickup)
	want("shared", bob, id)
	want("personal", admin, mk(func(r *store.Request) { r.Personal = true }))
	want("a service's", admin, mk(func(r *store.Request) { r.By, r.Service = ServiceBy("reef"), "reef" }))
	want("a revert", admin, mk(func(r *store.Request) { r.RevertOf = store.Reverts(id) }))
	// Nobody's hand: an agent reads the card and may do none of it.
	want("an agent's read", api.Caller{User: "admin", From: authz.Agent, Token: "laptop"}, id)

	d, err := s.Pickup(e.ctx, admin, id, api.PickupBody{Text: "mine"})
	if err != nil || !slices.Equal(d.Can, []string{api.CanDrop}) {
		t.Fatalf("the pickup's answer: can %v, %v", d.Can, err)
	}
	want("picked up", admin, id, api.CanDrop)
	want("picked up", bob, id, api.CanDrop)
	want("picked up", carol, id)
	l, err := s.List(e.ctx, carol, api.ListQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range l.Requests {
		if w := map[bool]string{true: "admin"}[x.ID == id]; x.PickedBy != w {
			t.Errorf("list: %s picked by %q, want %q", x.ID, x.PickedBy, w)
		}
	}
	if d, err = s.Drop(e.ctx, bob, id); err != nil || len(d.Can) != 0 {
		t.Errorf("bob's drop: can %v, %v", d.Can, err)
	}
	want("dropped", admin, id, api.CanPickup)
}

// TestCanStop: a wait on the remote is offered to stop, by the phase the
// stop must name, for as long as it holds main.
func TestCanStop(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	s := stopSvc(t, e)
	check := func(what, id, can, wait string) {
		t.Helper()
		var w []string
		if can != "" {
			w = []string{can}
		}
		if got := canOf(t, s, front, id); !slices.Equal(got, w) {
			t.Errorf("%s: can %v, want %v", what, got, w)
		}
		l, err := s.List(e.ctx, unitPage, api.ListQuery{})
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(l.Requests, func(x api.Summary) bool { return x.ID == id })
		if i < 0 || l.Requests[i].RemoteWait != wait {
			t.Errorf("%s: the list says %+v, want remote_wait %q", what, l.Requests, wait)
		}
	}
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	fr.pushMain = errors.New("dial tcp: i/o timeout")
	a := toWaiting(t, e)
	check("CI runs", a, api.CanStopCI, api.StopCI)
	b := e.create("second", "lift")
	e.step()
	e.want(b, store.Review)
	check("in review", b, "", "")
	if err := e.approve(b); err != nil {
		t.Fatal(err)
	}
	e.step()
	check("approved behind the holder", b, api.CanStopMerge, "")
	for i := 0; i < 5 && e.get(a).State != store.Applying; i++ {
		ck.add(11 * time.Second)
		e.step()
	}
	e.want(a, store.Applying)
	check("the push of main is pending", a, api.CanStopPush, api.StopPush)
	d, err := s.Stop(e.ctx, front, a, api.StopBody{Phase: api.StopPush})
	if err != nil || len(d.Can) != 0 {
		t.Errorf("the stop's answer: can %v, %v", d.Can, err)
	}
	check("stopped", a, "", "")

	// With remote mode off there is nothing Stop could end.
	e.b.Remote = nil
	r := store.Request{State: store.Approved, Remote: &store.RemoteGate{Phase: store.RemoteWaiting}}
	if w := e.b.remoteWait(r); w != "" {
		t.Errorf("remote mode off: wait %q", w)
	}
}

// TestStreamTellsOfAPickup: who picked a request up, and that it holds
// main, change no state; the list and an open card must hear of it anyway.
func TestStreamTellsOfAPickup(t *testing.T) {
	e, s := svcSetup(t, editLift)
	r, err := e.st.CreateNew(store.Request{Title: "x", Text: "x", By: "bob", State: store.Queued})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	f, _ := s.Subscribe(ctx, front, "")
	said := func(what string) {
		t.Helper()
		if x, _ := recv(t, f); x.Name != api.EventState || x.State.ID != r.ID || x.State.State != store.Queued {
			t.Fatalf("%s: %+v", what, x)
		}
	}
	if _, err := s.Pickup(e.ctx, asUser("admin"), r.ID, api.PickupBody{Text: "mine"}); err != nil {
		t.Fatal(err)
	}
	said("a pickup")
	if _, err := s.Drop(e.ctx, asUser("admin"), r.ID); err != nil {
		t.Fatal(err)
	}
	said("a drop")
	if _, err := e.st.Update(r.ID, func(x *store.Request) error { x.Text = "y"; return nil }); err != nil {
		t.Fatal(err)
	}
	none(t, f) // nothing the list or the card's buttons show

	// Each step through the remote, in a state that stays the same. A poll
	// of CI is none.
	h := newHub()
	at := func(st store.State, g *store.RemoteGate) store.Request {
		return store.Request{ID: "r-1", State: st, Remote: g}
	}
	now := time.Now()
	for i, c := range []struct {
		old, new store.Request
		events   int
	}{
		{at(store.Approved, nil), at(store.Approved, &store.RemoteGate{Phase: store.RemoteStaged}), 1},
		{at(store.Approved, &store.RemoteGate{Phase: store.RemoteStaged}), at(store.Approved, &store.RemoteGate{Phase: store.RemoteWaiting}), 2},
		{at(store.Approved, &store.RemoteGate{Phase: store.RemoteWaiting}), at(store.Approved, &store.RemoteGate{Phase: store.RemoteWaiting, CheckedAt: &now}), 2},
		{at(store.Applying, &store.RemoteGate{Phase: store.RemoteWaiting}), at(store.Applying, &store.RemoteGate{Phase: store.RemoteWaiting, MainPushed: true}), 3},
	} {
		h.changed(store.Change{Old: &c.old, New: c.new})
		if len(h.hist) != c.events {
			t.Errorf("change %d: %d events, want %d", i, len(h.hist), c.events)
		}
	}
}
