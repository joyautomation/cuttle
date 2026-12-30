package gitws

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// heldRepo is a repo whose git is a script that starts a child, which holds what fds says of
// git's output open, and then does end.
func heldRepo(t *testing.T, fds, end string) (r *Repo, started func()) {
	t.Helper()
	was := waitDelay
	waitDelay = 200 * time.Millisecond
	dir := t.TempDir()
	git, pid := filepath.Join(dir, "git"), filepath.Join(dir, "pid")
	if err := os.WriteFile(git, []byte("#!/bin/sh\nsleep 300 "+fds+" &\necho $! > "+pid+".new; mv "+pid+".new "+pid+"\n"+end+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	child := func() int {
		b, _ := os.ReadFile(pid)
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return n
	}
	t.Cleanup(func() {
		waitDelay = was
		if n := child(); n > 1 {
			if args, _ := os.ReadFile("/proc/" + strconv.Itoa(n) + "/cmdline"); string(args) == "sleep\x00300\x00" {
				syscall.Kill(n, syscall.SIGKILL)
			}
		}
	})
	return &Repo{git: git, dir: dir, scratch: dir, noWork: true}, func() {
		for range 1000 {
			if child() > 0 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Error("git's child didn't start")
	}
}

// inTime runs a call that must not wait for git's child.
func inTime(t *testing.T, call func() error) error {
	t.Helper()
	ended := make(chan error, 1)
	go func() { ended <- call() }()
	select {
	case err := <-ended:
		return err
	case <-time.After(time.Minute):
		t.Fatal("it waits for git's child")
		return nil
	}
}

// What git printed before it was given up is no answer, whatever git's exit code says.
func TestGitWhoseChildHoldsTheOutput(t *testing.T) {
	for _, c := range []struct{ what, fds, end string }{
		{"exit 0", "", "echo half"},
		{"exit 1", "", "echo half; exit 1"},
		{"stderr alone", ">/dev/null", "echo half; exit 1"},
	} {
		t.Run(c.what, func(t *testing.T) {
			r, _ := heldRepo(t, c.fds, c.end)
			var out []byte
			err := inTime(t, func() (err error) { out, err = r.run(context.Background(), nil, nil, "x"); return err })
			if !errors.Is(err, exec.ErrWaitDelay) || exitCode(err) != -1 || out != nil {
				t.Errorf("%q %v", out, err)
			}
		})
	}
	t.Run("stopped", func(t *testing.T) {
		r, started := heldRepo(t, "", "exec sleep 20")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() { started(); cancel() }()
		if err := inTime(t, func() error { _, err := r.run(ctx, nil, nil, "x"); return err }); !errors.Is(err, context.Canceled) {
			t.Errorf("%v", err)
		}
	})
	t.Run("stopped, with a lock", func(t *testing.T) {
		r, started := heldRepo(t, ">/dev/null 2>&1", "")
		lock := filepath.Join(r.dir, "x.lock")
		script := "#!/bin/sh\ntrap 'rm " + lock + "; exit 1' TERM\necho 1 > " + lock + "\necho $$ > " + r.dir + "/pid\nwhile :; do sleep 0.02; done\n"
		if err := os.WriteFile(r.git, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		waitDelay = time.Minute
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() { started(); cancel() }()
		if err := inTime(t, func() error { _, err := r.run(ctx, nil, nil, "x"); return err }); err == nil {
			t.Error("no error")
		}
		if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the lock was left: %v", err)
		}
	})
	t.Run("stopped, and deaf to it", func(t *testing.T) {
		r, started := heldRepo(t, ">/dev/null 2>&1", "trap '' TERM; while :; do sleep 0.02; done")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() { started(); cancel() }()
		if err := inTime(t, func() error { _, err := r.run(ctx, nil, nil, "x"); return err }); err == nil {
			t.Error("no error")
		}
	})
	t.Run("whole", func(t *testing.T) {
		r, _ := heldRepo(t, ">/dev/null 2>&1", "echo all; exit 1")
		out, err := r.run(context.Background(), nil, nil, "x")
		if string(out) != "all\n" || exitCode(err) != 1 {
			t.Errorf("%q %v", out, err)
		}
	})
}

func TestBlobsOfAGitWhoseChildHoldsTheOutput(t *testing.T) {
	oid := strings.Repeat("a", 40)
	read := func(ctx context.Context, r *Repo) error {
		return r.catBlobs(ctx, []string{"f"}, map[string]entry{"f": {oid: oid}}, func(string, entry, []byte) error { return nil })
	}
	t.Run("all read", func(t *testing.T) {
		r, _ := heldRepo(t, "", "echo "+oid+" blob 2; echo hi")
		if err := inTime(t, func() error { return read(context.Background(), r) }); !errors.Is(err, exec.ErrWaitDelay) {
			t.Errorf("%v", err)
		}
	})
	t.Run("stopped halfway", func(t *testing.T) {
		r, started := heldRepo(t, "", "echo "+oid+" blob 200; echo half; exec sleep 20")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() { started(); cancel() }()
		if err := inTime(t, func() error { return read(ctx, r) }); err == nil || ctx.Err() == nil {
			t.Errorf("half a blob was taken, or git wasn't stopped: %v", err)
		}
	})
}
