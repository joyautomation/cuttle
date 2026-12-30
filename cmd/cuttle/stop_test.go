package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stopLimit is how long a cuttle may take to end after a signal, before a test calls it stuck.
const stopLimit = 2 * time.Minute

// stop sends sig to p, or with group to its whole process group, and waits for p's end. A p that
// doesn't end fails the test, which then says what each goroutine of p waits for.
func (p *proc) stop(t *testing.T, sig syscall.Signal, group bool) {
	t.Helper()
	p.stopIn(t, sig, group, stopLimit)
}

func (p *proc) stopIn(t interface{ Fatal(...any) }, sig syscall.Signal, group bool, limit time.Duration) {
	if stuck := p.end(sig, group, limit); stuck != "" {
		t.Fatal(stuck) // its output comes in start's Cleanup
	}
}

// clean kills p and its group, for a Cleanup: it returns, and with it the test's own message,
// also when a process outside the group holds p's output open. Then it says so.
func (p *proc) clean(limit time.Duration) string {
	syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	select {
	case <-p.done:
		return ""
	case <-time.After(limit):
		return p.name + " was killed, and another process still holds its output open"
	}
}

// end is stop with a limit of its own. It returns "" when p has ended in time.
func (p *proc) end(sig syscall.Signal, group bool, limit time.Duration) string {
	select {
	case <-p.done: // waited for: its number may be another's
		return ""
	default:
	}
	to := p.cmd.Process.Pid
	if group {
		to = -to
	}
	syscall.Kill(to, sig)
	select {
	case <-p.done:
		return ""
	case <-time.After(limit):
	}
	left := processes()
	p.cmd.Process.Signal(syscall.SIGQUIT) // Go prints its goroutines, and ends
	select {
	case <-p.done:
	case <-time.After(10 * time.Second): // another process has its output open
	}
	return fmt.Sprintf("%s (process %d) didn't end within %v of the signal %q. Its goroutines are at the end of its output. The processes then:\n%s",
		p.name, p.cmd.Process.Pid, limit, sig, left)
}

// processes lists every process here: the tests have a PID namespace of their own.
func processes() string {
	var out strings.Builder
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, d := range dirs {
		stat, err := os.ReadFile(d + "/stat")
		if err != nil {
			continue
		}
		s := string(stat)
		var state string
		var parent, group int
		fmt.Sscan(s[strings.LastIndex(s, ")")+1:], &state, &parent, &group)
		args, _ := os.ReadFile(d + "/cmdline")
		wchan, _ := os.ReadFile(d + "/wchan")
		fmt.Fprintf(&out, "%s: parent %d, group %d, %s in %s: %.200s\n", filepath.Base(d), parent, group, state, wchan,
			strings.ReplaceAll(string(args), "\x00", " "))
	}
	return out.String()
}

// deaf makes this test binary a program that doesn't end when it is told to.
const deaf = "CUTTLE_TEST_DEAF"

func TestAStuckProcessTellsWhereItIs(t *testing.T) {
	if os.Getenv(deaf) != "" {
		signal.Ignore(syscall.SIGTERM)
		fmt.Println("deaf now")
		stuckHere()
	}
	p := start(t, "deaf", []string{deaf + "=1"}, os.Args[0], "-test.run", "^TestAStuckProcessTellsWhereItIs$", "-test.timeout", "1m")
	waitFor(t, "it to be deaf", 30*time.Second, func() bool { return strings.Contains(p.out.String(), "deaf now") })
	said := p.end(syscall.SIGTERM, false, 200*time.Millisecond)
	select {
	case <-p.done:
	default:
		t.Error("it still runs")
	}
	if !strings.Contains(said, "deaf (process ") || !strings.Contains(said, "-test.run ^TestAStuckProcessTellsWhereItIs$") {
		t.Errorf("it is said to be stuck so: %q", said)
	}
	if !strings.Contains(p.out.String(), "main.stuckHere") && !strings.Contains(p.out.String(), "cuttle.stuckHere") {
		t.Errorf("nothing says where it was stuck:\n%s", p.out)
	}
}

// failure is a test that only keeps what it failed of.
type failure struct{ fatal string }

func (s *failure) Fatal(a ...any) { s.fatal = fmt.Sprint(a...) }

func TestStopTellsTheGroupAndFailsTheTest(t *testing.T) {
	// It ends only when its child does, and the child only when it is told to itself.
	p := start(t, "pair", nil, "/bin/sh", "-c", `trap : TERM
(trap "echo told; exit 0" TERM; echo up; while :; do sleep 0.05; done) &
wait; wait`)
	waitFor(t, "the child", 30*time.Second, func() bool { return strings.Contains(p.out.String(), "up") })
	p.stopIn(t, syscall.SIGTERM, true, 20*time.Second)
	if !strings.Contains(p.out.String(), "told") {
		t.Errorf("the child wasn't told: %s", p.out)
	}
	if stuck := p.end(syscall.SIGTERM, true, 0); stuck != "" {
		t.Errorf("it has ended, and is stuck: %s", stuck)
	}

	p = start(t, "deaf", nil, "/bin/sh", "-c", `trap "" TERM; echo up; while :; do sleep 0.05; done`)
	waitFor(t, "it to be deaf", 30*time.Second, func() bool { return strings.Contains(p.out.String(), "up") })
	var s failure
	p.stopIn(&s, syscall.SIGTERM, false, 200*time.Millisecond)
	if !strings.Contains(s.fatal, "deaf (process ") {
		t.Errorf("the test goes on after a process that is stuck: %q", s.fatal)
	}
}

func TestCleanDoesNotWaitForAnothersOutput(t *testing.T) {
	p := start(t, "leaver", nil, "/bin/sh", "-c", `setsid sleep 300 & echo $! up; wait`)
	waitFor(t, "the child", 30*time.Second, func() bool { return strings.Contains(p.out.String(), " up") })
	var pid int
	fmt.Sscan(p.out.String(), &pid)
	waitFor(t, "its session", 30*time.Second, func() bool {
		g, err := syscall.Getpgid(pid)
		return err == nil && g == pid
	})
	held := p.clean(200 * time.Millisecond)
	syscall.Kill(pid, syscall.SIGKILL)
	if !strings.Contains(held, "leaver") {
		t.Errorf("%q", held)
	}
}

//go:noinline
func stuckHere() { time.Sleep(time.Hour) }

// A program that has said its version, and whose child holds its output, holds no start or stop up.
func TestAVersionWhoseChildHoldsTheOutput(t *testing.T) {
	for what, ask := range map[string]func(context.Context, string) (string, error){"naut": nautVersion, "agent": versionOut} {
		t.Run(what, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 300 &\necho $! > "+dir+"/pid\necho nautilus 1.2.3\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			ended := make(chan error, 1)
			go func() { _, err := ask(context.Background(), bin); ended <- err }()
			select {
			case err := <-ended:
				if !errors.Is(err, exec.ErrWaitDelay) {
					t.Errorf("%v", err)
				}
			case <-time.After(time.Minute):
				t.Error("it waits for the child")
			}
			var pid int
			b, _ := os.ReadFile(dir + "/pid")
			fmt.Sscan(string(b), &pid)
			if pid > 1 {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		})
	}
}
