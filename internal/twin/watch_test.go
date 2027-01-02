package twin

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/sandbox"
)

// keptRunner keeps its runs, for a test to end one as a naut that dies ends.
type keptRunner struct {
	fakeRunner
	mu      sync.Mutex
	handles []sandbox.Handle
}

func (r *keptRunner) Start(ctx context.Context, s sandbox.Spec) (sandbox.Handle, error) {
	h, err := r.fakeRunner.Start(ctx, s)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handles = append(r.handles, h)
	return h, err
}

type ending struct {
	unit string
	note contract.TwinNote
}

const banner = `nautilus · "lift" — dashboard — sim-only: nothing real — Ctrl+C to stop` + "\n"

// watched starts a twin of lift whose ends come on the channel.
func watched(t *testing.T, ctx context.Context) (*Manager, *keptRunner, contract.TwinSpec, chan ending) {
	t.Helper()
	r := &keptRunner{fakeRunner: fakeRunner{output: "a start line\n" + banner}}
	m := manager(t, r, time.Hour)
	t.Cleanup(m.StopAll)
	ch := make(chan ending, 10)
	spec := contract.TwinSpec{RequestID: "r1", ExportDir: export(t), Units: []string{"lift"},
		Ended: func(u string, n contract.TwinNote) { ch <- ending{u, n} }}
	if _, err := m.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	return m, r, spec, ch
}

func quiet(t *testing.T, ch chan ending, what string) {
	t.Helper()
	select {
	case e := <-ch:
		t.Errorf("%s was told as an end: %+v", what, e)
	case <-time.After(300 * time.Millisecond):
	}
}

// The card says that naut ended, with what it said as it did: not the start's
// lines, and of a crash the line that names it.
func TestANautThatEndsIsTold(t *testing.T) {
	for name, c := range map[string]struct{ says, want string }{
		"nothing": {"", ""},
		"words":   {"one\ntwo\nthree\nlost the bus\n", "two / three / lost the bus"},
		"half":    {"killed", "killed"},
		// Reef's sandbox helper, not naut.
		"killed":          {"reef-sandbox-init: the command was killed by signal 9, core dumped: no\n", ""},
		"killed mid-line": {"one\nhalfreef-sandbox-init: the command was killed by signal 9, core dumped: no\n", "one / half"},
		"panic":           {"panic: index out of range\n\ngoroutine 1 [running]:\nmain.main()\n\t/x.go:1\n", "panic: index out of range"},
		"fatal":           {"fatal error: concurrent map writes\ngoroutine 7:\na\nb\nc\n", "fatal error: concurrent map writes"},
	} {
		t.Run(name, func(t *testing.T) {
			_, r, _, ch := watched(t, context.Background())
			quiet(t, ch, "a running twin")
			io.WriteString(r.specs[0].Stdout, c.says)
			r.handles[0].Stop(0)
			select {
			case e := <-ch:
				want := note("naut ended after this twin had started, so the twin no longer answers. Reef does not start it again.", c.want)
				if e.unit != "lift" || e.note != want {
					t.Errorf("%+v", e)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("not told")
			}
			// No restart.
			if len(r.specs) != 1 {
				t.Errorf("%d starts", len(r.specs))
			}
		})
	}
}

// The twin's place is free once each of its units has ended, and the units' own words are told first.
func TestATwinWhoseUnitsAllEndedGivesItsPlaceBack(t *testing.T) {
	r := &keptRunner{}
	m := manager(t, r, time.Hour)
	t.Cleanup(m.StopAll)
	m.Most = 1
	exp := export(t)
	if err := os.CopyFS(filepath.Join(exp, "units", "two"), os.DirFS(filepath.Join(exp, "units", "lift"))); err != nil {
		t.Fatal(err)
	}
	ch, freed := make(chan string, 10), make(chan bool, 10)
	m.Freed = func() { freed <- true }
	spec := contract.TwinSpec{RequestID: "r1", Commit: "c1", ExportDir: exp, Units: []string{"lift", "two"},
		Ended: func(u string, _ contract.TwinNote) { ch <- u }, Gone: func(n contract.TwinNote) { ch <- "gone" + n.Text }}
	if _, err := m.Start(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	next := func() string {
		t.Helper()
		select {
		case s := <-ch:
			return s
		case <-time.After(20 * time.Second):
			t.Fatal("not told")
			return ""
		}
	}
	m.mu.Lock()
	units := m.twins["r1"].units
	m.mu.Unlock()
	units[0].h.Stop(0)
	first := next()
	if _, err := m.Set(context.Background(), contract.TwinSet{RequestID: "r1", Commit: "c1", Unit: first}); !errors.Is(err, contract.ErrUnitEnded) {
		t.Errorf("a unit that ended: %v", err)
	}
	select {
	case s := <-ch:
		t.Fatalf("one of two: %q", s)
	case <-time.After(200 * time.Millisecond):
	}
	if m.Place(contract.TwinSpec{RequestID: "r2", Units: []string{"lift"}}) == nil {
		t.Error("its place was given away with a unit that runs")
	}
	units[1].h.Stop(0)
	if a, b := next(), next(); a == first || b != "gone" {
		t.Errorf("%q, %q", a, b)
	}
	select {
	case <-freed:
	case <-time.After(20 * time.Second):
		t.Fatal("the place isn't free")
	}
	if err := m.Place(contract.TwinSpec{RequestID: "r2", Units: []string{"lift"}}); err != nil {
		t.Error(err)
	}
}

// Whoever stops a twin isn't told that it is gone.
func TestAStoppedTwinIsNotToldAsGone(t *testing.T) {
	m := manager(t, &fakeRunner{}, time.Hour)
	ch := make(chan ending, 10)
	spec := contract.TwinSpec{RequestID: "r1", ExportDir: export(t), Units: []string{"lift"}, Gone: func(n contract.TwinNote) { ch <- ending{"", n} }}
	for range 2 { // the second start ends the first twin
		if _, err := m.Start(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
	}
	m.Stop("r1")
	quiet(t, ch, "a stop")
}

// A value that a person sets is use of the twin, as a page that is open is.
func TestASetIsUse(t *testing.T) {
	n := &setNaut{start: "50"}
	m, set := started1(t, n, "")
	m.mu.Lock()
	tw := m.twins["req-1"]
	m.mu.Unlock()
	tw.last.Store(0)
	if _, err := m.Set(context.Background(), set); err != nil {
		t.Fatal(err)
	}
	if time.Since(time.Unix(0, tw.last.Load())) > time.Minute || tw.inflight.Load() != 0 {
		t.Errorf("last used %v, %d in flight", time.Unix(0, tw.last.Load()), tw.inflight.Load())
	}
}

// Before its teardown, which can take a while, an idle twin is told as gone, with why.
func TestAnIdleTwinIsToldAsGone(t *testing.T) {
	r := &heldRunner{stopping: make(chan struct{}), release: make(chan struct{})}
	m := manager(t, r, 20*time.Millisecond)
	ch := make(chan contract.TwinNote, 1)
	if _, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r1", ExportDir: export(t), Units: []string{"lift"}, Gone: func(n contract.TwinNote) { ch <- n }}); err != nil {
		t.Fatal(err)
	}
	<-r.stopping
	select {
	case n := <-ch:
		if n.Text != "Reef stopped this twin after 0 minutes without use." {
			t.Errorf("%+v", n)
		}
	default:
		t.Error("not told before it is stopped")
	}
	close(r.release)
	m.StopAll()
}

// A crash line of the start is not what ended it later.
func TestACrashLineOfTheStartIsNotTheEnd(t *testing.T) {
	r := &keptRunner{fakeRunner: fakeRunner{output: "panic: recovered at start\n" + banner}}
	m := manager(t, r, time.Hour)
	t.Cleanup(m.StopAll)
	ch := make(chan ending, 1)
	if _, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r1", ExportDir: export(t), Units: []string{"lift"},
		Ended: func(u string, n contract.TwinNote) { ch <- ending{u, n} }}); err != nil {
		t.Fatal(err)
	}
	io.WriteString(r.specs[0].Stdout, "lost the bus\n")
	r.handles[0].Stop(0)
	select {
	case e := <-ch:
		if e.note.Naut != "lost the bus" {
			t.Errorf("%q", e.note.Naut)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("not told")
	}
}

// When Reef's own limit ended it, the card says which, in Reef's words.
func TestALimitThatEndsATwinIsNamed(t *testing.T) {
	for limit, c := range map[string]struct {
		err  error
		says string
	}{
		"memory": {sandbox.ErrOOM, "This twin was ended after it had started, because memory ran out: it passed its limit, or the machine had too little left"},
		"disk":   {sandbox.ErrDiskCap, "Reef ended this twin after it had started, because its files passed their size limit, or the disk under them ran too low on free space"},
	} {
		t.Run(limit, func(t *testing.T) {
			r := &keptRunner{fakeRunner: fakeRunner{output: banner, waitErr: c.err}}
			m := manager(t, r, time.Hour)
			t.Cleanup(m.StopAll)
			ch := make(chan ending, 1)
			if _, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r1", ExportDir: export(t), Units: []string{"lift"},
				Ended: func(u string, n contract.TwinNote) { ch <- ending{u, n} }}); err != nil {
				t.Fatal(err)
			}
			r.handles[0].Stop(0)
			select {
			case e := <-ch:
				want := note(c.says+", so the twin no longer answers. Reef does not start it again.", "")
				if e.note != want {
					t.Errorf("%+v", e.note)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("not told")
			}
		})
	}
}

// What Reef ends is not a naut that ended.
func TestATwinThatReefEndsIsNotTold(t *testing.T) {
	for name, do := range map[string]func(*Manager, contract.TwinSpec){
		"stopped":  func(m *Manager, _ contract.TwinSpec) { m.Stop("r1") },
		"stop all": func(m *Manager, _ contract.TwinSpec) { m.StopAll() },
		"replaced": func(m *Manager, s contract.TwinSpec) {
			s.Ended = nil
			if _, err := m.Start(context.Background(), s); err != nil {
				t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, _, spec, ch := watched(t, context.Background())
			do(m, spec)
			quiet(t, ch, name)
		})
	}
	// Reef stopping: the start's context ends, and the sandbox with it, before any Stop.
	t.Run("context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		_, r, _, ch := watched(t, ctx)
		cancel()
		r.handles[0].Stop(0)
		quiet(t, ch, "the end of the context")
	})
	t.Run("idle", func(t *testing.T) {
		r := &keptRunner{}
		m := manager(t, r, 100*time.Millisecond)
		defer m.StopAll()
		ch := make(chan ending, 10)
		if _, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r1", ExportDir: export(t), Units: []string{"lift"},
			Ended: func(u string, n contract.TwinNote) { ch <- ending{u, n} }}); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(20 * time.Second); len(m.Origins()) != 0; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("never idle")
			}
		}
		quiet(t, ch, "an idle stop")
	})
}
