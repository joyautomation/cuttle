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
}

func (w *hungWS) hang(ctx context.Context) error { w.calls++; <-ctx.Done(); return ctx.Err() }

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
		ws := &hungWS{memWS: e.ws}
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
			r := e.get(id)
			r.Decision = &store.Decision{ApplyNow: &store.ApplyNow{}}
			if !e.b.keepsGoing(r) {
				t.Error("it was ended")
			}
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
		})
	}
}

// busyGate has a run under way.
type busyGate struct{ Gate }

func (busyGate) Idle() bool { return false }
