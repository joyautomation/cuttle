package builder

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/store"
)

// forgetful is a host whose lift doesn't take over a saved value of the version that it
// starts on, and whose tank fails to start this many times.
type forgetful struct {
	*frail
	fails int
}

func (h *forgetful) Start(ctx context.Context, unit, c string) error {
	if unit == "tank" && h.fails > 0 {
		h.fails--
		return errors.New("no port")
	}
	return h.frail.Start(ctx, unit, c)
}
func (h *forgetful) TryKeep(string) error { return nil }
func (h *forgetful) StartKeep(ctx context.Context, unit, c string, _ bool) (reconcile.Kept, error) {
	return reconcile.Kept{Copy: "1"}, h.Start(ctx, unit, c)
}
func (h *forgetful) StartBack(ctx context.Context, unit, c string, _ reconcile.Kept) (*contract.Undone, bool, error) {
	return nil, false, h.Start(ctx, unit, c)
}
func (h *forgetful) Well(string)                                           {}
func (h *forgetful) GiveBack(string, string, reconcile.Kept) (bool, error) { return false, nil }
func (h *forgetful) Lost(_ context.Context, unit, _ string, _ reconcile.Kept) (lost, stays *contract.Lost, err error) {
	if unit != "lift" {
		return nil, nil, nil
	}
	return &contract.Lost{N: 1}, nil, nil
}

// Cuttle ends in the middle of an apply, and at the next start one unit is down, so the start's
// result isn't the change's and it is applied again. The unit that already runs it was
// started by the start, and what that found it didn't take over belongs to the change.
func TestTheListOfTheStartStaysWithAChangeThatIsAppliedAgain(t *testing.T) {
	e, _, id := crashed(t, both)
	e.serve(false)
	e.h.well = true
	h := &forgetful{frail: e.h, fails: 2} // the start's try and its way back
	rec := &reconcile.Reconciler{Host: h, Instance: "dev-1", HealthWait: time.Millisecond, Changes: e.changes}
	e.b.Runs = rec.Runs
	e.b.Applier = applyFunc(func(q contract.ApplyRequest) (contract.ApplyResult, error) { return rec.Apply(e.ctx, q) })
	e.starts()()
	r := e.ends(id, store.Applied)
	if r.Apply.AtStart || h.fails != 0 || len(r.Apply.Units) != 2 || r.Apply.Units[0].Unit != "lift" {
		t.Fatalf("not the run that this test is about: %d, %+v", h.fails, r.Apply)
	}
	if l := r.Apply.Units[0].Lost; l == nil || l.N != 1 {
		t.Errorf("the change's result has no list: %+v", r.Apply.Units[0])
	}
}
