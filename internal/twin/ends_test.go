package twin

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// heldRunner's first run isn't stopped before release is closed; stopping says
// that a stop has begun.
type heldRunner struct {
	fakeRunner
	stopping, release chan struct{}
	once              sync.Once
	n                 int
}

func (r *heldRunner) Start(ctx context.Context, s sandbox.Spec) (sandbox.Handle, error) {
	h, err := r.fakeRunner.Start(ctx, s)
	if r.n++; r.n > 1 || err != nil {
		return h, err
	}
	return heldHandle{h, r}, nil
}

type heldHandle struct {
	sandbox.Handle
	r *heldRunner
}

func (h heldHandle) Stop(g time.Duration) error {
	h.r.once.Do(func() { close(h.r.stopping) })
	<-h.r.release
	return h.Handle.Stop(g)
}

// idling is a manager with a twin whose idle teardown is under way and held.
func idling(t *testing.T) (*Manager, *heldRunner, contract.TwinSpec) {
	t.Helper()
	r := &heldRunner{stopping: make(chan struct{}), release: make(chan struct{})}
	m := manager(t, r, time.Second)
	spec := contract.TwinSpec{RequestID: "r1", ExportDir: export(t), Units: []string{"lift"}}
	if _, err := m.Start(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.stopping:
	case <-time.After(20 * time.Second):
		t.Fatal("never idle")
	}
	return m, r, spec
}

// An idle teardown that is under way doesn't take the folder of the request's
// next twin with it.
func TestANewTwinKeepsItsFolder(t *testing.T) {
	m, r, spec := idling(t)
	defer m.StopAll()
	if o := m.Origins(); len(o) != 0 {
		t.Errorf("the twin that is stopping is still known: %v", o)
	}
	time.AfterFunc(200*time.Millisecond, func() { close(r.release) })
	if _, err := m.Start(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // the old teardown, were it still going
	if _, err := os.Stat(filepath.Join(m.StateDir, "twin", "r1", "lift", "project", "units", "lift", "nautilus.yaml")); err != nil {
		t.Error(err)
	}
	if len(m.Origins()) != 1 {
		t.Error("the new twin is not known")
	}
}

// Stop and StopAll return when the teardown that is under way has ended.
func TestStopWaitsForATeardown(t *testing.T) {
	for name, stop := range map[string]func(*Manager){
		"Stop":    func(m *Manager) { m.Stop("r1") },
		"StopAll": func(m *Manager) { m.StopAll() },
	} {
		t.Run(name, func(t *testing.T) {
			m, r, _ := idling(t)
			done := make(chan struct{})
			go func() { stop(m); close(done) }()
			select {
			case <-done:
				t.Error("returned while the teardown was still going")
			case <-time.After(200 * time.Millisecond):
			}
			close(r.release)
			select {
			case <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("hangs")
			}
		})
	}
}
