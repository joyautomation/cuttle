package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// madeUp is a run whose Stop returns after stop, and that is gone, if it can say so
// itself, when gone says it.
type madeUp struct{ stop time.Duration }

func (m madeUp) Wait() (int, error) { return 0, nil }
func (m madeUp) Stop(time.Duration) error {
	time.Sleep(m.stop)
	return errors.New("said by Stop")
}

type madeUpScope struct {
	madeUp
	gone func() bool
}

func (m madeUpScope) Gone() bool { return m.gone() }

func TestEndHasALimit(t *testing.T) {
	const grace, more, never = 10 * time.Second, 30 * time.Second, time.Hour
	for name, c := range map[string]struct {
		stop, gone time.Duration // gone 0: the run can't say
		took       time.Duration
		left       bool
	}{
		"ends at once":                       {0, 0, 0, false},
		"ends at SIGKILL":                    {11 * time.Second, 0, 11 * time.Second, false},
		"its Stop hangs":                     {never, 0, 40 * time.Second, true},
		"its scope is slow":                  {time.Second, 5 * time.Second, 5 * time.Second, false},
		"its scope never ends":               {time.Second, never, 40 * time.Second, true},
		"its Stop hangs, and it is all gone": {never, time.Second, 40 * time.Second, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				from := time.Now()
				var h Handle = madeUp{c.stop}
				if c.gone > 0 {
					h = madeUpScope{madeUp{c.stop}, func() bool { return time.Since(from) >= c.gone }}
				}
				l, err := End(h, grace, more)
				if d := time.Since(from); d < c.took || d > c.took+100*time.Millisecond {
					t.Errorf("it took %v, want %v", d, c.took)
				}
				if (l != nil) != c.left {
					t.Errorf("left: %v", l)
				}
				if (err != nil) != (c.stop < never) {
					t.Errorf("Stop's error: %v", err)
				}
				if l != nil {
					if l.Gone() {
						t.Error("it is gone already")
					}
				}
				time.Sleep(never) // for a Stop that still hangs, too
				if l != nil && !l.Gone() {
					t.Error("it is never gone")
				}
			})
		})
	}
}

func TestRest(t *testing.T) {
	gone := false
	h := madeUpScope{gone: func() bool { return gone }}
	l := Rest(h)
	if l == nil || l.Gone() {
		t.Fatalf("a scope with a process in it: %v", l)
	}
	gone = true
	if !l.Gone() || Rest(h) != nil || Rest(madeUp{}) != nil {
		t.Error("something is left of a run that has ended")
	}
}

// stuck is a Runner whose runs return from Wait and Stop at ends, and are gone then.
type stuck struct {
	ends   time.Duration
	starts int
}

func (s *stuck) Start(_ context.Context, sp Spec) (Handle, error) {
	s.starts++
	sp.Stdout.Write([]byte("said"))
	return stuckRun{time.Now().Add(s.ends)}, nil
}

type stuckRun struct{ end time.Time }

func (r stuckRun) Wait() (int, error)       { time.Sleep(time.Until(r.end)); return 0, nil }
func (r stuckRun) Stop(time.Duration) error { r.Wait(); return nil }
func (r stuckRun) Gone() bool               { return !time.Now().Before(r.end) }

// The search for why the browser doesn't start has an end too, tells what is left,
// and starts nothing more after a stop or a run that was out of time.
func TestWhyNoBrowserHasALimit(t *testing.T) {
	const never, end = 5 * time.Hour, DefaultGrace + StopLimit
	for name, c := range map[string]struct {
		ends, cancel, took time.Duration // cancel 0: nobody stops it
		starts, left       int
		stopped            bool // the caller's error
		fails              bool
	}{
		"out of time":                    {never, 0, whyTime + end, 1, 1, false, true},
		"told to stop":                   {never, time.Second, time.Second + end, 1, 1, true, true},
		"told to stop when out of time":  {never, whyTime + time.Second, whyTime + end, 1, 1, true, true},
		"told to stop, and ends then":    {5 * time.Second, time.Second, 5 * time.Second, 1, 0, true, true},
		"told to stop during the second": {20 * time.Second, 21 * time.Second, 40 * time.Second, 2, 0, true, true},
		"told to stop before it":         {never, -1, 0, 0, 0, true, true},
		"both end by themselves":         {time.Second, 0, 2 * time.Second, 2, 0, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if c.cancel < 0 {
					cancel()
				} else if c.cancel > 0 {
					time.AfterFunc(c.cancel, cancel)
				}
				r := &stuck{ends: c.ends}
				var left []*Left
				from := time.Now()
				err := whyNoBrowser(ctx, r, func(l *Left) { left = append(left, l) })
				if d := time.Since(from); d < c.took || d > c.took+time.Second {
					t.Errorf("it took %v, want %v", d, c.took)
				}
				if r.starts != c.starts || len(left) != c.left {
					t.Errorf("%d runs, %d left", r.starts, len(left))
				}
				if (err != nil) != c.fails || errors.Is(err, context.Canceled) != c.stopped {
					t.Errorf("%v", err)
				}
				time.Sleep(2 * never)
			})
		})
	}
}

// What is left of a run that ended by itself is told as well, and it keeps its answer.
func TestTryRenderTellsASlowScope(t *testing.T) {
	var left []*Left
	out, err := tryRender(t.Context(), slowScope{}, func(l *Left) { left = append(left, l) }, time.Minute, "x")
	if out != "said" || err != nil || len(left) != 1 {
		t.Errorf("%q %v, %d left", out, err, len(left))
	}
}

type slowScope struct{}

func (slowScope) Start(_ context.Context, sp Spec) (Handle, error) {
	sp.Stdout.Write([]byte("said"))
	return madeUpScope{gone: func() bool { return false }}, nil
}

// A run whose scope was never seen is told, once for all of them, and not when it was
// too short to be looked at.
func TestAnUnseenScopeIsLoggedOnce(t *testing.T) {
	unseenOnce = sync.Once{}
	defer func() { unseenOnce = sync.Once{} }()
	var log []string
	logf := func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }
	for i, c := range []struct {
		b    *Bwrap
		took time.Duration
		want int // lines so far
	}{{&Bwrap{Logf: logf}, scopeSoon / 2, 0}, {&Bwrap{}, 2 * scopeSoon, 0}, {&Bwrap{Logf: logf}, 2 * scopeSoon, 1}, {&Bwrap{Logf: logf}, 2 * scopeSoon, 1}} {
		synctest.Test(t, func(t *testing.T) {
			h := &bwrapHandle{unit: "cuttle-gate-none", watchStop: make(chan struct{})}
			time.AfterFunc(c.took, func() { close(h.watchStop) })
			// This test's own process: it is in no scope of that name.
			h.findScope("/proc/self", "/sys/fs/cgroup", func() { c.b.logUnseen(h) })
			if len(log) != c.want {
				t.Errorf("run %d, the log: %q", i, log)
			}
		})
	}
	if len(log) != 1 || !strings.Contains(log[0], "cuttle-gate-none.scope") {
		t.Errorf("the log: %q", log)
	}
}

// However long systemd takes to make the scope, a short run after it is seen, and one
// that was too short for that isn't told. The process is made up: two files.
func TestASlowSystemdRun(t *testing.T) {
	const slow = 10*scopeSoon + scopeSoon/2 // not a whole number of the long waits
	for _, c := range []struct {
		what         string
		ran          time.Duration // bubblewrap, after systemd-run
		scope        bool          // it can be seen
		seen, unseen bool
	}{
		{"a short run", 20 * time.Millisecond, true, true, false},
		{"too short to be looked at", 0, false, false, false},
		{"a short run without a scope", scopeSoon / 2, false, false, false},
		{"a long run without a scope", 2 * scopeSoon, false, false, true},
	} {
		t.Run(c.what, func(t *testing.T) {
			proc, root := t.TempDir(), t.TempDir()
			dir := filepath.Join(root, "x.scope")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			say := func(file, s string) {
				if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
					t.Error(err)
				}
			}
			say(filepath.Join(dir, "cgroup.events"), "populated 1\n")
			say(filepath.Join(proc, "comm"), "systemd-run\n")
			say(filepath.Join(proc, "cgroup"), "0::/user.slice\n")
			synctest.Test(t, func(t *testing.T) {
				h := &bwrapHandle{unit: "x", watchStop: make(chan struct{})}
				go func() {
					time.Sleep(slow)
					if c.ran > 0 {
						if c.scope {
							say(filepath.Join(proc, "cgroup"), "0::/x.scope\n")
						}
						say(filepath.Join(proc, "comm"), "bwrap\n")
						time.Sleep(c.ran)
					}
					os.RemoveAll(proc)
					close(h.watchStop)
				}()
				unseen := false
				h.findScope(proc, root, func() { unseen = true })
				if seen := h.scopeDir == dir; seen != c.seen || unseen != c.unseen {
					t.Errorf("seen %v, told as unseen %v", seen, unseen)
				}
				<-h.watchStop
			})
		})
	}
}

// Gone goes by the scope's cgroup, whatever systemd and the output's end say.
func TestGoneReadsTheScope(t *testing.T) {
	dir := t.TempDir()
	events := filepath.Join(dir, "cgroup.events")
	ended := make(chan struct{})
	close(ended)
	for _, c := range []struct {
		body string
		gone bool
	}{{"populated 1\nfrozen 0\n", false}, {"populated 0\nfrozen 0\n", true}, {"frozen 0\npopulated 0\n", true}, {"", false}, {"populated 01\n", false}} {
		if err := os.WriteFile(events, []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, done := range []chan struct{}{ended, make(chan struct{})} {
			if g := (&bwrapHandle{scopeDir: dir, done: done}).Gone(); g != c.gone {
				t.Errorf("%q: gone %v", c.body, g)
			}
		}
	}
	os.Remove(events)
	if !(&bwrapHandle{scopeDir: dir, done: make(chan struct{})}).Gone() {
		t.Error("a scope that was removed isn't gone")
	}
	if err := os.Mkdir(events, 0o700); err != nil { // it can't be read: nobody knows
		t.Fatal(err)
	}
	if (&bwrapHandle{scopeDir: dir, done: ended}).Gone() {
		t.Error("a scope that can't be read is gone")
	}
	// Without a scope the end of the run counts.
	if !(&bwrapHandle{done: ended}).Gone() || (&bwrapHandle{done: make(chan struct{})}).Gone() {
		t.Error("a run without a scope isn't gone when it has ended, and only then")
	}
}

func TestScopeOf(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "cgroup")
	in := filepath.Join(root, "user.slice", "x.scope")
	if err := os.MkdirAll(in, 0o700); err != nil {
		t.Fatal(err)
	}
	say := func(s string) string {
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return scopeOf(file, root, "x")
	}
	const line = "0::/user.slice/x.scope\n"
	if got := say(line); got != "" {
		t.Errorf("a folder that is no cgroup: %q", got)
	}
	if err := os.WriteFile(filepath.Join(in, "cgroup.events"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := say("1:name=systemd:/other\n" + line); got != in {
		t.Errorf("%q, want %q", got, in)
	}
	for _, s := range []string{"", "0::/user.slice\n", "0::/user.slice/xx.scope\n", "0::/user.slice/x.scope/below\n"} { // before systemd-run has moved, or another's
		if got := say(s); got != "" {
			t.Errorf("%q: %q", s, got)
		}
	}
	if got := scopeOf(filepath.Join(root, "none"), root, "x"); got != "" {
		t.Errorf("no such process: %q", got)
	}
}

// A systemctl that doesn't answer, and leaves a child that holds its output, can't
// hold up a run's end.
func TestSystemctlHasALimit(t *testing.T) {
	const hangs = "sleep 20 &\nsleep 20\n"
	old := systemctlLimit
	defer func() { systemctlLimit = old }()
	path := os.Getenv("PATH")
	for _, c := range []struct {
		what, script string
		limit        time.Duration
		call         func() string
		want         string
	}{
		{"show", hangs, 100 * time.Millisecond, func() string { return scopeResult("x") }, ""},
		// It must answer the first question before it hangs, so its limit is longer.
		{"reset-failed", "case \"$*\" in *show*) echo ActiveState=failed; echo Result=oom-kill; exit;; esac\n" + hangs, 2 * time.Second,
			func() string { return scopeResult("x") }, "oom-kill"},
		{"kill", hangs, 100 * time.Millisecond, func() string {
			cmd := exec.Command("sleep", "20") // the one process that kill may signal
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			(&bwrapHandle{cmd: cmd, unit: "x"}).kill()
			return cmd.Wait().Error()
		}, "signal: killed"},
	} {
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\n"+c.script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+":"+path)
		systemctlLimit = c.limit
		from := time.Now()
		if got := c.call(); got != c.want {
			t.Errorf("%s: %q", c.what, got)
		}
		if d := time.Since(from); d > 10*time.Second {
			t.Errorf("%s took %v", c.what, d)
		}
	}
}

// A real sandbox's scope is found while it runs, and is empty after the stop.
func TestBwrapGone(t *testing.T) {
	b := newTB(t)
	if !b.Scope && os.Getenv("GITHUB_ACTIONS") != "" {
		t.Fatal("no systemd user manager on GitHub's runner: nothing else shows that a scope is found")
	}
	h, err := b.Start(context.Background(), Spec{Profile: Gate, Argv: []string{"/bin/sleep", "300"}})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop(time.Second)
	bh := h.(*bwrapHandle)
	where := func() string {
		bh.mu.Lock()
		defer bh.mu.Unlock()
		return bh.scopeDir
	}
	if b.Scope {
		waitFor(t, func() bool { return where() != "" })
		if filepath.Base(where()) != bh.String() || noneIn(where()) {
			t.Fatalf("the scope of a sandbox that runs: %q, want a full %s", where(), bh)
		}
	}
	l := Rest(h)
	if l == nil {
		t.Fatal("a sandbox that runs counts as gone")
	}
	if left, err := End(h, time.Second, StopLimit); left != nil || err != nil {
		t.Fatalf("after the stop: %v %v", left, err)
	}
	if !l.Gone() {
		t.Error("it isn't gone")
	}
	if b.Scope {
		waitFor(t, func() bool { _, err := os.Stat(where()); return os.IsNotExist(err) }) // systemd removes it
	}
}
