package serve

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/reconcile"
)

// Each way to start a unit asks, with the version that it would run.
func TestEachStartAsks(t *testing.T) {
	for name, start := range map[string]func(h *NautHost, ctx context.Context) error{
		"a start":  func(h *NautHost, ctx context.Context) error { return h.Start(ctx, "u", "c1") },
		"an apply": func(h *NautHost, ctx context.Context) error { _, err := h.StartKeep(ctx, "u", "c1", false); return err },
		"a roll-back": func(h *NautHost, ctx context.Context) error {
			_, _, err := h.StartBack(ctx, "u", "c1", reconcile.Kept{})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, ctx := fakeHost(t)
			no := errors.New("it runs elsewhere")
			var asked []string
			h.MayStart = func(_ context.Context, u, c string) error { asked = append(asked, u+" "+c); return no }
			if err := start(h, ctx); !errors.Is(err, no) {
				t.Errorf("%v", err)
			}
			if len(h.Running()) != 0 || len(h.Sup.Statuses()) != 0 {
				t.Errorf("it runs: %v %+v", h.Running(), h.Sup.Statuses())
			}
			if no = nil; start(h, ctx) != nil || h.Running()["u"] != "c1" {
				t.Errorf("it may start, and runs %v", h.Running())
			}
			if !slices.Equal(asked, []string{"u c1", "u c1"}) {
				t.Errorf("asked %q", asked)
			}
		})
	}
}

// A unit that runs isn't stopped for a version on which it may not start again.
func TestARunningUnitIsNotStoppedForARefusedStart(t *testing.T) {
	h, ctx := fakeHost(t)
	r := &reconcile.Reconciler{Host: h, Instance: "dev-1", HealthWait: 20 * time.Second}
	if res, err := r.Apply(ctx, contract.ApplyRequest{Commit: "c1"}); err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	h.MayStart = func(context.Context, string, string) error { return errors.New("nobody can say where it runs") }
	res, err := r.Apply(ctx, contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"u": {"nautilus.yaml"}}})
	if err != nil || res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	if u := res.Units[0]; !u.Untouched || !u.RolledBack || u.Commit != "c1" || !strings.Contains(u.Error, "nobody can say where it runs") || h.Running()["u"] != "c1" {
		t.Errorf("%+v, runs %v", u, h.Running())
	}
}

func alone(t *testing.T, path string) bool {
	t.Helper()
	f, err := openShared(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err != nil && !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatal(err)
	}
	return err == nil
}

// The runs of two state folders hold one lock together, and nobody has it alone before the last one ended.
func TestRunsOfTwoStateFoldersShareALock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reef-s-u.lock")
	run := func() *Supervisor {
		t.Helper()
		l, _ := unitRun(t)
		l.Shared = path
		sup := NewSupervisor(nil)
		t.Cleanup(sup.StopAll)
		if err := sup.Start(t.Context(), Spec{Name: "u", Lock: &l, Grace: 3 * time.Second, Cmd: func(ctx context.Context, _ int) *exec.Cmd {
			c := exec.CommandContext(ctx, "sleep", "60")
			c.Env = []string{"PATH=/usr/bin:/bin"}
			return c
		}}); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(20 * time.Second); !sup.Statuses()[0].Running; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("it never started")
			}
		}
		return sup
	}
	one, two := run(), run()
	for i, s := range []*Supervisor{one, two} {
		if alone(t, path) {
			t.Fatalf("%d of two ended, and nobody has the lock", i)
		}
		s.Stop("u")
	}
	if !alone(t, path) {
		t.Error("both ended, and somebody has the lock")
	}
}

// Whatever is at the lock's place, the run starts, and at once.
func TestASharedLockThatCannotBeHad(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	os.WriteFile(victim, []byte("x"), 0o600)
	held := filepath.Join(dir, "held")
	f, err := openLock(held)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if ok, err := tryLock(f); !ok || err != nil {
		t.Fatal(ok, err)
	}
	link, pipe, folder := filepath.Join(dir, "link"), filepath.Join(dir, "pipe"), filepath.Join(dir, "folder")
	os.Symlink(victim, link)
	dangling := filepath.Join(dir, "dangling")
	os.Symlink(filepath.Join(dir, "made"), dangling)
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	os.Mkdir(folder, 0o700)
	for _, p := range []string{"", link, dangling, pipe, folder, held, filepath.Join(dir, "none", "x")} {
		began := time.Now()
		if _, has := shareLock(t.Context(), p); has {
			t.Errorf("%q: it has a lock", p)
		}
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("%q: it waited %s", p, took)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, "made")); err == nil {
		t.Error("a link was followed")
	}
	// Two that come at once both have it, and a serve of another user can open it.
	p := filepath.Join(dir, "new")
	var both sync.WaitGroup
	for range 8 {
		both.Go(func() {
			if f, has := shareLock(t.Context(), p); !has {
				t.Error("no lock")
			} else {
				f.Close()
			}
		})
	}
	both.Wait()
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("%v %v", fi, err)
	}
	if got := (&NautHost{StateDir: dir, SystemLocks: SharedLocks("abc")}).lock("u").Shared; got != "/run/lock/reef-abc-u.lock" {
		t.Errorf("%q", got)
	}
	if got := (&NautHost{StateDir: dir, SystemLocks: SharedLocks("")}).lock("u").Shared; got != "" {
		t.Errorf("without a system id: %q", got)
	}
}
