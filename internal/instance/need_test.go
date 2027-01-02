package instance

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/system"
)

// noStart is a plant of 16 units of which none starts.
type noStart struct{ reconcile.Host }

func (noStart) System(string) (*system.System, error) {
	s := &system.System{}
	for n := range 16 {
		s.Assign = append(s.Assign, system.Assign{Unit: fmt.Sprint("u", n), On: "a"})
	}
	return s, nil
}
func (noStart) Running() map[string]string                  { return nil }
func (noStart) Start(context.Context, string, string) error { return errors.New("no") }
func (noStart) Stop(string) error                           { return nil }

// After the units' start twins get ports, and leave two to each unit that didn't start too: it has none now,
// and wants them when it is mended.
func TestTwinsLeavePortsToUnitsThatFailedToStart(t *testing.T) {
	pool, err := serve.NewPool(24000, 24039)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.RememberTwins(filepath.Join(t.TempDir(), serve.TwinPortsFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.AcquireTwin("x"); err == nil {
		t.Error("a twin has a port before the units were started")
	}
	i := &Instance{Name: "a", StateDir: t.TempDir(), Nauts: &serve.NautHost{}, Pool: pool, Sup: serve.NewSupervisor(pool), Rec: &reconcile.Reconciler{Host: noStart{}, Instance: "a"}}
	if res, err := i.Apply(context.Background(), contract.ApplyRequest{Commit: "v1"}); err != nil || res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	n := 0
	for ; err == nil && n < 40; n++ {
		_, err = pool.AcquireTwin("x")
	}
	if n < 2 || !strings.Contains(fmt.Sprint(err), "the 32 that the units need") {
		t.Errorf("twins got %d ports, then %v", n-1, err)
	}
}
