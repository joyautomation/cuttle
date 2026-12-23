package twin

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// stuckRunner's runs don't end before release is closed, whoever stops them.
type stuckRunner struct {
	fakeRunner
	release chan struct{}
}

type stuckHandle struct {
	sandbox.Handle
	release chan struct{}
}

func (r *stuckRunner) Start(ctx context.Context, s sandbox.Spec) (sandbox.Handle, error) {
	h, err := r.fakeRunner.Start(ctx, s)
	return stuckHandle{h, r.release}, err
}

func (h stuckHandle) Stop(g time.Duration) error { <-h.release; return h.Handle.Stop(g) }

// A twin that doesn't end holds up nobody, neither for each of its units nor when
// the request gets its next twin.
func TestATwinThatDoesNotEnd(t *testing.T) {
	r := &stuckRunner{release: make(chan struct{})}
	m := manager(t, r, time.Hour)
	const limit = 500 * time.Millisecond
	m.Grace, m.stopLimit = time.Millisecond, limit
	exp := export(t)
	units := []string{"lift", "u1", "u2", "u3", "u4", "u5"}
	for _, u := range units[1:] {
		os.MkdirAll(filepath.Join(exp, "units", u), 0o755)
		os.WriteFile(filepath.Join(exp, "units", u, "nautilus.yaml"), []byte("name: "+u+"\n"), 0o644)
	}
	spec := contract.TwinSpec{RequestID: "r1", ExportDir: exp, Units: units}
	within := func(what string, most time.Duration, do func()) {
		t.Helper()
		done := make(chan struct{})
		from := time.Now()
		go func() { do(); close(done) }()
		select {
		case <-done:
			if d := time.Since(from); d > most {
				t.Errorf("%s took %v", what, d)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s hangs", what)
		}
	}
	start := func() {
		t.Helper()
		if _, err := m.Start(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
	}
	start()
	dir := filepath.Join(m.StateDir, "twin", "r1")
	within("the stop of six units", 3*limit, func() { m.Stop("r1") }) // one after the other: 6
	for _, u := range units {
		if _, err := os.Stat(filepath.Join(dir, u)); !os.IsNotExist(err) {
			t.Errorf("the folder of %s is in the way: %v", u, err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.left-*", "scratch")); len(left) != len(units) {
		t.Errorf("moved away: %q", left)
	}
	if len(m.Origins()) != 0 {
		t.Error("its listeners are still known")
	}
	start()
	within("the end of all", 3*limit, m.StopAll)
	close(r.release)
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		left, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(left) == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("left in %s: %v", dir, left)
		}
	}
}

// scopedRunner's runs end at once when they are stopped, but their scope isn't empty
// before release is closed.
type scopedRunner struct{ stuckRunner }

type scopedHandle struct {
	sandbox.Handle
	release chan struct{}
}

func (r *scopedRunner) Start(ctx context.Context, s sandbox.Spec) (sandbox.Handle, error) {
	h, err := r.fakeRunner.Start(ctx, s)
	return scopedHandle{h, r.release}, err
}

func (h scopedHandle) Gone() bool {
	select {
	case <-h.release:
		return true
	default:
		return false
	}
}

// A twin whose bubblewrap has ended and whose scope hasn't is left too: its folder
// stays, out of the way, until the scope is empty.
func TestATwinWhoseScopeDoesNotEnd(t *testing.T) {
	r := &scopedRunner{stuckRunner{release: make(chan struct{})}}
	m := manager(t, r, time.Hour)
	m.Grace, m.stopLimit = time.Millisecond, 200*time.Millisecond
	if _, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r1", ExportDir: export(t), Units: []string{"lift"}}); err != nil {
		t.Fatal(err)
	}
	m.Stop("r1")
	left := func() int {
		l, _ := filepath.Glob(filepath.Join(m.StateDir, "twin", "r1", "lift.left-*", "scratch"))
		return len(l)
	}
	time.Sleep(1500 * time.Millisecond) // longer than it takes to ask again
	if left() != 1 {
		t.Errorf("%d folders kept", left())
	}
	close(r.release)
	for end := time.Now().Add(20 * time.Second); left() != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("its folder is never removed")
		}
	}
}
