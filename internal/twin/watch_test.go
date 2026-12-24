package twin

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/sandbox"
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
		// Cuttle's sandbox helper, not naut.
		"killed":          {"cuttle-sandbox-init: the command was killed by signal 9, core dumped: no\n", ""},
		"killed mid-line": {"one\nhalfcuttle-sandbox-init: the command was killed by signal 9, core dumped: no\n", "one / half"},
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
				want := note("naut ended after this twin had started, so the twin no longer answers. Cuttle does not start it again.", c.want)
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

// When Cuttle's own limit ended it, the card says which, in Cuttle's words.
func TestALimitThatEndsATwinIsNamed(t *testing.T) {
	for limit, c := range map[string]struct {
		err  error
		says string
	}{
		"memory": {sandbox.ErrOOM, "This twin was ended after it had started, because memory ran out: it passed its limit, or the machine had too little left"},
		"disk":   {sandbox.ErrDiskCap, "Cuttle ended this twin after it had started, because its files passed their size limit, or the disk under them ran too low on free space"},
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
				want := note(c.says+", so the twin no longer answers. Cuttle does not start it again.", "")
				if e.note != want {
					t.Errorf("%+v", e.note)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("not told")
			}
		})
	}
}

// What Cuttle ends is not a naut that ended.
func TestATwinThatCuttleEndsIsNotTold(t *testing.T) {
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
	// Cuttle stopping: the start's context ends, and the sandbox with it, before any Stop.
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
