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
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\nsleep 20 &\nsleep 20\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	old := systemctlLimit
	systemctlLimit = 100 * time.Millisecond
	defer func() { systemctlLimit = old }()
	from := time.Now()
	if res := scopeResult("x"); res != "" {
		t.Errorf("a result from nowhere: %q", res)
	}
	if d := time.Since(from); d > 10*time.Second {
		t.Errorf("it took %v", d)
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
