package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

// timed is a run that ends by itself, or some time after the first Stop, and whose Wait may take
// longer than the end of its processes.
type timed struct {
	ends, stop, wait time.Duration
	stopped          chan struct{}
	gone             bool // systemd says so, whatever Stop and Wait do
}

func (h *timed) Wait() (int, error) {
	select {
	case <-time.After(h.ends):
	case <-h.stopped:
		time.Sleep(h.stop)
	}
	time.Sleep(h.wait)
	return 7, errors.New("said by Wait")
}

func (h *timed) Stop(time.Duration) error {
	close(h.stopped)
	time.Sleep(h.stop)
	return nil
}

// goneRun has no process any more.
type goneRun struct{ Handle }

func (goneRun) Gone() bool { return true }

func TestWaitOrEndHasALimit(t *testing.T) {
	const grace, more, never = 10 * time.Second, 30 * time.Second, 5 * time.Hour
	for name, c := range map[string]struct {
		h    timed
		took time.Duration
		left bool
	}{
		"ends by itself":                  {timed{ends: time.Second}, time.Second, false},
		"ends when it is stopped":         {timed{ends: never, stop: 2 * time.Second}, time.Minute + 2*time.Second, false},
		"its word comes later":            {timed{ends: never, stop: time.Second, wait: 5 * time.Second}, time.Minute + 6*time.Second, false},
		"never ends":                      {timed{ends: never, stop: never}, time.Minute + 40*time.Second, true},
		"has ended, and its word is lost": {timed{ends: never, stop: time.Second, wait: never}, time.Minute + 40*time.Second, true},
		"has ended, and both hang":        {timed{ends: never, stop: never, gone: true}, time.Minute + 40*time.Second, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				from := time.Now()
				c.h.stopped = make(chan struct{})
				var h Handle = &c.h
				if c.h.gone {
					h = goneRun{&c.h}
				}
				code, err := WaitOrEnd(ctx, h, grace, more)
				if d := time.Since(from); d < c.took || d > c.took+time.Second {
					t.Errorf("it took %v, want %v", d, c.took)
				}
				if errors.Is(err, ErrLeft) != c.left || c.left && code != -1 || !c.left && (code != 7 || err == nil) {
					t.Errorf("%d %v", code, err)
				}
				time.Sleep(3 * never)
			})
		})
	}
}

// A check that is stopped ends in time, whatever still holds the output of its sandbox, and that is
// never a check that passed.
func TestTheChecksEndWhenTheyAreStopped(t *testing.T) {
	for what, check := range map[string]func(*Bwrap, context.Context) error{"Check": (*Bwrap).Check, "CoreCheck": (*Bwrap).CoreCheck} {
		t.Run(what, func(t *testing.T) {
			// The child is out of the group that is killed with bubblewrap.
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			bwrap, pidFile := filepath.Join(dir, "bwrap"), filepath.Join(dir, "child")
			script := "#!/bin/sh\nsetsid sh -c 'echo $$ > " + pidFile + ".new; mv " + pidFile + ".new " + pidFile + "; exec sleep 300' &\nexec sleep 300\n"
			if err := os.WriteFile(bwrap, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(dir, "root")
			if err := os.Mkdir(root, 0o755); err != nil {
				t.Fatal(err)
			}
			b := testBwrap(root)
			b.Bwrap, b.Scope, b.UnscopedForTests, b.stopLimit = bwrap, false, true, 200*time.Millisecond
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ended := make(chan error, 1)
			go func() { ended <- check(b, ctx) }()
			pid := waitPID(t, pidFile)
			t.Cleanup(func() { exitChild(pid) })
			from := time.Now()
			cancel()
			select {
			case err := <-ended:
				if d := time.Since(from); d >= DefaultGrace {
					t.Errorf("it took %v: a check needs no grace", d)
				}
				if !errors.Is(err, ErrLeft) {
					t.Errorf("%v", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("it doesn't end")
			}
		})
	}
}
