package gate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
)

// lasting is a Runner and its run, which nobody can end sooner: its Wait and its
// Stop return at ends, and its scope is empty at gone.
type lasting struct {
	from       time.Time
	ends, gone time.Duration
}

func (s lasting) Start(_ context.Context, sp sandbox.Spec) (sandbox.Handle, error) {
	sp.Stdout.Write([]byte("said"))
	return s, nil
}
func (s lasting) Wait() (int, error) {
	time.Sleep(time.Until(s.from.Add(s.ends)))
	return 0, nil
}
func (s lasting) Stop(time.Duration) error { s.Wait(); return nil }
func (s lasting) Gone() bool               { return time.Since(s.from) >= s.gone }
func (s lasting) String() string           { return "the-scope" }

// A run that doesn't end holds the gate up for a limited time, whether it was told
// to stop or ran out of its own. The gate knows that something is left until it isn't.
func TestARunThatDoesNotEnd(t *testing.T) {
	const grace = sandbox.DefaultGrace + sandbox.StopLimit
	for name, c := range map[string]struct {
		run     lasting
		cancel  time.Duration
		took    time.Duration
		left    bool
		stopped bool // the caller's error; else a verdict
		says    string
	}{
		"told to stop":                    {lasting{ends: 5 * time.Hour, gone: 5 * time.Hour}, time.Minute, time.Minute + grace, true, true, ""},
		"out of time":                     {lasting{ends: 5 * time.Hour, gone: 5 * time.Hour}, 0, DefaultTimeout + grace, true, false, timeoutID},
		"out of time, and ends when told": {lasting{ends: DefaultTimeout + time.Second, gone: DefaultTimeout + time.Second}, 0, DefaultTimeout + time.Second, false, false, timeoutID},
		"ends by itself, its scope later": {lasting{ends: time.Second, gone: 5 * time.Hour}, 0, time.Second, true, false, ""},
		"ends by itself":                  {lasting{ends: time.Second, gone: time.Second}, 0, time.Second, false, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				var log []string
				g := &Gate{Logf: func(f string, a ...any) {
					mu.Lock()
					defer mu.Unlock()
					log = append(log, fmt.Sprintf(f, a...))
				}}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if c.cancel > 0 {
					time.AfterFunc(c.cancel, cancel)
				}
				c.run.from = time.Now()
				o, step, err := g.finish(ctx, c.run, sandbox.Spec{}, "u", store.StepCheck, checkArgs)
				if d := time.Since(c.run.from); d < c.took || d > c.took+time.Second {
					t.Errorf("it took %v, want %v", d, c.took)
				}
				switch {
				case c.stopped:
					if !errors.Is(err, context.Canceled) || o != nil || step != nil {
						t.Errorf("%v %+v %v", o, step, err)
					}
				case c.says != "":
					if err != nil || o != nil || step == nil || step.OK || step.Diagnostics[0].ID != c.says {
						t.Errorf("%v %+v %v", o, step, err)
					}
				case err != nil || step != nil || o == nil || o.code != 0 || o.out != "said":
					t.Errorf("a run that ended well: %v %+v %v", o, step, err)
				}
				if g.Idle() == c.left {
					t.Errorf("idle: %v", g.Idle())
				}
				time.Sleep(6 * time.Hour)
				if !g.Idle() {
					t.Error("never idle again")
				}
				mu.Lock()
				defer mu.Unlock()
				if want := map[bool]int{true: 2}[c.left]; len(log) != want || want > 0 && !strings.Contains(log[0], "the-scope") {
					t.Errorf("the log: %q", log)
				}
			})
		})
	}
}

// A stop during the browser's check starts no second try, and takes one limit in all.
func TestAStopDuringTheBrowsersCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		starts := 0
		r := runnerFunc(func(ctx context.Context, sp sandbox.Spec) (sandbox.Handle, error) {
			starts++
			return lasting{from: time.Now(), ends: 5 * time.Hour, gone: 5 * time.Hour}.Start(ctx, sp)
		})
		g := &Gate{Scratch: t.TempDir(), Browser: &Browser{Runner: r, MayRender: func() error { return nil }}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		time.AfterFunc(time.Minute, cancel)
		from := time.Now()
		_, err := g.CheckBrowser(ctx)
		if d := time.Since(from) - time.Minute; !errors.Is(err, context.Canceled) || starts != 1 || d > sandbox.DefaultGrace+sandbox.StopLimit+time.Second {
			t.Errorf("%v after %d runs, %v after the stop", err, starts, d)
		}
		if g.Idle() {
			t.Error("idle, with a run left")
		}
		time.Sleep(6 * time.Hour)
	})
}

type runnerFunc func(context.Context, sandbox.Spec) (sandbox.Handle, error)

func (f runnerFunc) Start(ctx context.Context, sp sandbox.Spec) (sandbox.Handle, error) {
	return f(ctx, sp)
}
