package main

import (
	"fmt"
	"os"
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
	if stuck := p.end(sig, group, stopLimit); stuck != "" {
		t.Fatal(stuck) // its output comes in start's Cleanup
	}
}

// end is stop with a limit of its own. It returns "" when p has ended in time.
func (p *proc) end(sig syscall.Signal, group bool, limit time.Duration) string {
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

//go:noinline
func stuckHere() { time.Sleep(time.Hour) }
