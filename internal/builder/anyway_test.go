package builder

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// hungWS is a git that gives no answer until it is stopped.
type hungWS struct {
	*memWS
	calls int
	until map[time.Time]bool // the limits that the calls had
}

func (w *hungWS) hang(ctx context.Context) error {
	w.calls++
	d, _ := ctx.Deadline()
	w.until[d] = true
	<-ctx.Done()
	return ctx.Err()
}

func (w *hungWS) Head(ctx context.Context) (string, error) { return "", w.hang(ctx) }
func (w *hungWS) Merged(ctx context.Context, _ string) (string, bool, error) {
	return "", false, w.hang(ctx)
}
func (w *hungWS) Diff(ctx context.Context, _, _ string) ([]api.FileDiff, error) {
	return nil, w.hang(ctx)
}
func (w *hungWS) DropStage(ctx context.Context, _ string) error { return w.hang(ctx) }

// The git calls that a stop doesn't cancel end all the same, and no answer is never taken for one.
func TestAGitThatHangsHoldsNothingUp(t *testing.T) {
	was := anywayLimit
	anywayLimit = 50 * time.Millisecond
	defer func() { anywayLimit = was }()
	approved := func(t *testing.T) (*env, string, *hungWS) {
		e := setup(t, editLift)
		id := e.create("trip the pump", "lift")
		e.step()
		if err := e.approve(id); err != nil {
			t.Fatal(err)
		}
		ws := &hungWS{memWS: e.ws, until: map[time.Time]bool{}}
		e.b.WS = ws
		return e, id, ws
	}
	for what, c := range map[string]struct {
		calls int
		do    func(t *testing.T, e *env, id string)
	}{
		"giving up": {2, func(t *testing.T, e *env, id string) {
			e.b.giveUp(e.get(id), errors.New("disk full"))
			e.want(id, store.Approved) // not failed: main may have it
		}},
		"on its way to the plant": {1, func(t *testing.T, e *env, id string) {
			e.b.Store = sentStore{e.b.Store}
			e.b.giveUp(e.get(id), errors.New("disk full"))
			e.want(id, store.Approved)
		}},
		"the next job": {1, func(t *testing.T, e *env, id string) {
			e.b.Gate = busyGate{e.gate}
			all, err := e.st.List()
			if err != nil {
				t.Fatal(err)
			}
			if r, _ := e.b.pick(all); r != nil {
				t.Errorf("%s goes on, and it may need the gate", r.ID)
			}
		}},
		"what another instance runs": {1, func(t *testing.T, e *env, id string) {
			e.b.System = func(string) (*system.System, error) { return nil, nil }
			last := []contract.Elsewhere{{Unit: "lift", On: "north"}}
			if _, err := e.st.Update(id, func(x *store.Request) error {
				x.Apply = &contract.ApplyResult{Elsewhere: last}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if got := e.b.awayOf(id); len(got) != 1 || got[0] != last[0] {
				t.Errorf("%+v", got)
			}
		}},
		"the staged ref of one that failed": {1, func(t *testing.T, e *env, _ string) {
			id := e.create("another", "lift")
			e.b.Remote = struct{ Remote }{}
			e.b.giveUp(e.get(id), errors.New("disk full"))
			e.want(id, store.Failed)
		}},
	} {
		t.Run(what, func(t *testing.T) {
			e, id, ws := approved(t)
			ended := make(chan struct{})
			go func() { defer close(ended); c.do(t, e, id) }()
			select {
			case <-ended:
			case <-time.After(time.Minute):
				t.Fatal("it waits for git")
			}
			if ws.calls != c.calls {
				t.Errorf("git was asked %d times, want %d", ws.calls, c.calls)
			}
			if len(ws.until) != 1 {
				t.Errorf("the calls have %d limits, want one for all", len(ws.until))
			}
		})
	}
}

// busyGate has a run under way.
type busyGate struct{ Gate }

func (busyGate) Idle() bool { return false }

// hungRemote is a git server that gives no answer to the deletion of a branch.
type hungRemote struct {
	Remote
	until time.Time
}

func (r *hungRemote) DeleteBranch(ctx context.Context, _ string) error {
	r.until, _ = ctx.Deadline()
	<-ctx.Done()
	return ctx.Err()
}

// limitWS notes the limit of each call, and whether its time was up already.
type limitWS struct {
	*memWS
	until []time.Time
	late  bool
}

func (w *limitWS) note(ctx context.Context) {
	d, _ := ctx.Deadline()
	w.until, w.late = append(w.until, d), w.late || ctx.Err() != nil
}
func (w *limitWS) Merged(ctx context.Context, id string) (string, bool, error) {
	w.note(ctx)
	return w.memWS.Merged(ctx, id)
}
func (w *limitWS) DropStage(ctx context.Context, id string) error {
	w.note(ctx)
	return w.memWS.DropStage(ctx, id)
}

// Giving up has one limit for all its calls, and a git server that gives no answer doesn't keep
// the staged ref here.
func TestGivingUpWithASilentGitServer(t *testing.T) {
	was := anywayLimit
	anywayLimit = time.Second
	defer func() { anywayLimit = was }()
	e := setup(t, editLift)
	id := e.create("trip the pump", "lift")
	e.step()
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.Update(id, func(x *store.Request) error { x.Remote = &store.RemoteGate{}; return nil }); err != nil {
		t.Fatal(err)
	}
	ws, fr := &limitWS{memWS: e.ws}, &hungRemote{}
	e.b.WS, e.b.Remote = ws, fr
	e.b.giveUp(e.get(id), errors.New("disk full"))
	e.want(id, store.Failed)
	if ws.late || len(e.ws.drops) != 1 {
		t.Errorf("the staged ref: dropped %q, its time was up: %v", e.ws.drops, ws.late)
	}
	if len(ws.until) != 2 || ws.until[0] != ws.until[1] || fr.until != ws.until[0] || fr.until.IsZero() {
		t.Errorf("limits %v and %v, want one for all", ws.until, fr.until)
	}
}

// sentStore has a person send every request onto the plant.
type sentStore struct{ store.Store }

func (s sentStore) Get(id string) (store.Request, error) {
	r, err := s.Store.Get(id)
	r.Decision = &store.Decision{ApplyNow: &store.ApplyNow{}}
	return r, err
}
