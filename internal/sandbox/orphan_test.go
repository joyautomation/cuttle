package sandbox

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

// orphans is a stand-in for bubblewrap whose child outlives it with the output open, as
// bubblewrap's own does when bubblewrap is killed while it sets the sandbox up. end is
// what it does once the child runs.
func orphans(t *testing.T, end string) (bwrap string, child func() string) {
	t.Helper()
	dir := t.TempDir()
	bwrap, pid := filepath.Join(dir, "bwrap"), filepath.Join(dir, "child")
	if err := os.WriteFile(bwrap, []byte("#!/bin/sh\nsleep 300 &\necho $! > "+pid+".new; mv "+pid+".new "+pid+"\n"+end+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bwrap, func() string { return waitPID(t, pid) }
}

// waitPID reads the number that a stand-in's child has written.
func waitPID(t *testing.T, file string) string {
	t.Helper()
	for range 1000 {
		if b, err := os.ReadFile(file); err == nil {
			return strings.TrimSpace(string(b))
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the child didn't start")
	return ""
}

// ended says whether a process has ended, waited for or not.
func ended(pid string) bool {
	b, err := os.ReadFile("/proc/" + pid + "/stat")
	return err != nil || strings.Contains(string(b), ") Z ")
}

// exitChild ends a child that a failed test left.
func exitChild(pid string) {
	args, _ := os.ReadFile("/proc/" + pid + "/cmdline")
	if n, err := strconv.Atoi(pid); err == nil && string(args) == "sleep\x00300\x00" {
		syscall.Kill(n, syscall.SIGKILL)
	}
}

// The run ends with bubblewrap also when bubblewrap's child is left behind.
func TestAKilledBubblewrapLeavesNoChild(t *testing.T) {
	for what, end := range map[string]string{"killed by someone": "kill -TERM $$", "killed by Stop": "exec sleep 300"} {
		t.Run(what, func(t *testing.T) {
			bwrap, child := orphans(t, end)
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			b := testBwrap(root)
			b.Bwrap, b.Scope, b.UnscopedForTests = bwrap, false, true
			var out strings.Builder // not a file: Wait waits for whoever has it open
			hh, err := b.Start(context.Background(), Spec{Profile: Agent, Argv: []string{"/bin/true"}, Stdout: &out, Stderr: &out})
			if err != nil {
				t.Fatal(err)
			}
			h, pid := hh.(*bwrapHandle), child()
			t.Cleanup(func() { exitChild(pid) })
			if what == "killed by Stop" {
				go h.Stop(0)
			}
			select {
			case <-h.done:
			case <-time.After(10 * time.Second):
				t.Fatal("the run doesn't end")
			}
			endsSoon(t, pid)
		})
	}
}

// endsSoon gives a process that was killed a moment to be seen as ended.
func endsSoon(t *testing.T, pid string) {
	t.Helper()
	for range 500 {
		if ended(pid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("the child is still there")
}

// A signal to Cuttle's process group, as Ctrl-C sends it, isn't the sandbox's.
func TestTheSandboxHasItsOwnGroup(t *testing.T) {
	bwrap, child := orphans(t, "exec sleep 300")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := testBwrap(root)
	b.Bwrap, b.Scope, b.UnscopedForTests = bwrap, false, true
	h, err := b.Start(context.Background(), Spec{Profile: Agent, Argv: []string{"/bin/true"}})
	if err != nil {
		t.Fatal(err)
	}
	pid := child()
	t.Cleanup(func() { h.Stop(0); exitChild(pid) })
	at := h.(*bwrapHandle).cmd.Process.Pid
	if g, err := syscall.Getpgid(at); err != nil || g != at {
		t.Errorf("bubblewrap %d is in the group %d (%v), ours is %d", at, g, err, syscall.Getpgrp())
	}
}

// The look at why no sandbox starts ends in time, with what it started.
func TestThePlainestSandboxEndsInTime(t *testing.T) {
	for what, end := range map[string]string{"its time is up": "exec sleep 300", "killed by someone": "kill -KILL $$"} {
		t.Run(what, func(t *testing.T) {
			bwrap, child := orphans(t, end)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			go func() { plainest(ctx, bwrap); close(done) }()
			pid := child()
			t.Cleanup(func() { exitChild(pid) })
			if what == "its time is up" {
				cancel()
			}
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("it doesn't end")
			}
			endsSoon(t, pid)
		})
	}
}

// A group that has ended by itself is no error of the one who wants to end it.
func TestKillGroupThatIsGone(t *testing.T) {
	cmd := exec.Command("/bin/true")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if err := killGroup(cmd.Process.Pid); !errors.Is(err, os.ErrProcessDone) {
		t.Error(err)
	}
}
