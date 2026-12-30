package sandbox

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// stubborn is a command that ignores SIGTERM, with a child in a session of its own that does
// too. Both end by themselves after some 30 s. Every process of the sandbox but sleep has mark
// in its arguments: the command's stand in those of bubblewrap and the helper too.
func stubborn(mark string) []string {
	loop := `trap "" TERM HUP; i=0; while [ $i -lt 600 ]; do i=$((i+1)); echo $i > /work/`
	const rest = `; sleep 0.05; done`
	return []string{"/bin/sh", "-c", "setsid /bin/sh -c '" + loop + "child" + rest + "' " + mark + " & " + loop + "beat" + rest, mark}
}

// marked are the processes with mark in their arguments that have not ended, but for those that
// firstRead is true of.
func marked(mark string) (runs, waits []string) {
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, d := range dirs {
		args, err := os.ReadFile(d + "/cmdline")
		pid := filepath.Base(d)
		n, _ := strconv.Atoi(pid)
		if err != nil || !strings.Contains(string(args), mark) || n == os.Getpid() || ended(pid) {
			continue
		}
		wchan, _ := os.ReadFile(d + "/wchan")
		said := fmt.Sprintf("%s in %s: %.300q", pid, wchan, args)
		if firstRead(n, string(args)) {
			waits = append(waits, said)
		} else {
			runs = append(runs, said)
		}
	}
	return runs, waits
}

// firstRead says whether a process is bubblewrap's child that waits for its first word from a
// bubblewrap that is gone: it is still in bubblewrap's group. It has run nothing of the
// sandbox's, and never will. A sandbox that is being set up looks the same for a moment.
func firstRead(pid int, args string) bool {
	name, _, _ := strings.Cut(args, "\x00")
	g, err := syscall.Getpgid(pid)
	return strings.HasSuffix(name, "bwrap") && err == nil && g != pid
}

// exitMarked ends what a test left.
func exitMarked(mark string) {
	runs, waits := marked(mark)
	for _, s := range append(runs, waits...) {
		n, _, _ := strings.Cut(s, " ")
		if pid, err := strconv.Atoi(n); err == nil && pid > 1 {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func startStubborn(t *testing.T, mark string, out *strings.Builder) *bwrapHandle {
	t.Helper()
	b := newTB(t)
	h, err := b.Start(context.Background(), Spec{Profile: Agent, Argv: stubborn(mark),
		ReadWrite: []Bind{{Src: b.dir(t, "tree"), Dst: "/work"}}, Stdout: out, Stderr: out})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { exitMarked(mark) })
	return h.(*bwrapHandle)
}

func waitRun(t *testing.T, h *bwrapHandle, what string) {
	t.Helper()
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: the run doesn't end", what)
	}
}

// All of a sandbox ends when the pipe from Cuttle closes, also what ignores SIGTERM.
func TestTheSandboxEndsWhenItsPipeCloses(t *testing.T) {
	mark := "mark-" + randHex(8)
	var out strings.Builder
	h := startStubborn(t, mark, &out)
	for i := 0; ; i++ {
		if runs, _ := marked(mark); len(runs) >= 5 { // bubblewrap, process 1, the helper, the command, its child
			break
		} else if i > 1000 {
			t.Fatalf("the sandbox doesn't come up: %q", runs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.ctl.Close()
	waitRun(t, h, "the pipe closed")
	if code, _ := h.Wait(); code != 128+int(syscall.SIGKILL) {
		t.Errorf("exit %d: %s", code, out.String())
	}
	if runs, waits := marked(mark); len(runs)+len(waits) > 0 {
		t.Errorf("left: %q %q", runs, waits)
	}
}

// A pipe that closes before the command has started: the command isn't started at all.
func TestNoCommandStartsAfterThePipeClosed(t *testing.T) {
	const said = "Cuttle ended before the command started"
	for range 20 { // on a slow machine the sandbox can be faster than this test
		var out strings.Builder
		h := startStubborn(t, "mark-"+randHex(8), &out)
		h.ctl.Close()
		waitRun(t, h, "the pipe closed")
		if code, _ := h.Wait(); code == 125 && strings.Contains(out.String(), said) {
			return
		}
	}
	t.Error("the command was started each time")
}

// waitOwnSession returns once the child of bubblewrap, process pid, has a session of its own.
func waitOwnSession(t *testing.T, pid int) {
	t.Helper()
	for until := time.Now().Add(10 * time.Second); ; {
		b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/children", pid, pid))
		child, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		if child > 0 {
			if s, err := unix.Getsid(child); err == nil && s == child {
				return
			}
		}
		if time.Now().After(until) {
			t.Fatal("the child has no session of its own")
		}
	}
}

// A command that runs in a sandbox whose bubblewrap is dead, and that isn't bound to it, ends
// with the pipe too, and so does its child in a session of its own.
func TestTheSandboxEndsWithoutBubblewrap(t *testing.T) {
	for range 100 {
		mark := "mark-" + randHex(8)
		var out strings.Builder
		h := startStubborn(t, mark, &out)
		waitOwnSession(t, h.cmd.Process.Pid)
		// A copy, which stays open when Start's is closed.
		var ctl *os.File
		c, err := h.ctl.SyscallConn()
		if err == nil {
			err = c.Control(func(from uintptr) {
				if fd, err := unix.FcntlInt(from, unix.F_DUPFD_CLOEXEC, 0); err == nil {
					ctl = os.NewFile(uintptr(fd), "ctl")
				}
			})
		}
		if err != nil || ctl == nil {
			t.Fatal("no copy of the pipe: ", err)
		}
		h.cmd.Process.Signal(syscall.SIGKILL)
		up := false
		for i := 0; i < 500 && !up; i++ {
			runs, waits := marked(mark)
			if len(runs)+len(waits) == 0 {
				break // it was bound to bubblewrap already
			}
			up = len(runs) >= 4 // process 1, the helper, the command, its child
			time.Sleep(10 * time.Millisecond)
		}
		ctl.Close()
		waitRun(t, h, "the pipe closed")
		runs, waits := marked(mark)
		for i := 0; i < 500 && len(runs)+len(waits) > 0; i++ {
			time.Sleep(10 * time.Millisecond)
			runs, waits = marked(mark)
		}
		if len(runs)+len(waits) > 0 {
			t.Fatalf("left: %q %q", runs, waits)
		}
		if up {
			return
		}
	}
	t.Fatal("bubblewrap was never killed in time")
}

// bubblewrap killed once its child has a session of its own, so is out of its group, and mostly
// before the child is bound to it.
func TestBubblewrapKilledWhileItsChildLeavesTheGroup(t *testing.T) {
	for range 25 {
		mark := "mark-" + randHex(8)
		var out strings.Builder
		h := startStubborn(t, mark, &out)
		waitOwnSession(t, h.cmd.Process.Pid)
		h.cmd.Process.Signal(syscall.SIGKILL)
		waitRun(t, h, "bubblewrap killed")
		for i := 0; ; i++ {
			runs, waits := marked(mark)
			if len(runs)+len(waits) == 0 {
				break
			} else if i > 500 {
				t.Fatalf("left: %q %q", runs, waits)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// starterEnv has this test binary start a stubborn sandbox and then signal its own process group,
// as a closed terminal, Ctrl-\ or a kill of the whole group does: "<signal> <delay> <mark>".
const starterEnv = "CUTTLE_SBX_STARTER"

func starterMain(root, tree string) int {
	var sig int
	var wait time.Duration
	var delay, mark string
	fmt.Sscan(os.Getenv(starterEnv), &sig, &delay, &mark)
	wait, err := time.ParseDuration(delay)
	if err != nil || syscall.Getpgrp() != os.Getpid() {
		fmt.Println("not a group of its own, or", err)
		return 1
	}
	_, err = testBwrap(root).Start(context.Background(), Spec{Profile: Agent, Argv: stubborn(mark),
		ReadWrite: []Bind{{Src: tree, Dst: "/work"}}})
	if err != nil {
		fmt.Println(err)
		return 1
	}
	// Another child, which outlives this process. It must not keep the sandbox's pipe open.
	other := exec.Command("/bin/sleep", "15")
	other.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := other.Start(); err != nil {
		fmt.Println(err)
		return 1
	}
	time.Sleep(wait)
	syscall.Kill(0, syscall.Signal(sig))
	time.Sleep(time.Minute)
	return 1
}

// A Cuttle that is ended at once takes its sandboxes along, at whatever moment of their start.
func TestNoSandboxOutlivesASignalToCuttlesGroup(t *testing.T) {
	b := newTB(t)
	self, _ := os.Executable()
	t.Logf("in a scope: %v", b.Scope)
	runs := 2
	if n, err := strconv.Atoi(os.Getenv("CUTTLE_TEST_SBX_RUNS")); err == nil {
		runs = n
	}
	for _, sig := range []syscall.Signal{syscall.SIGKILL, syscall.SIGHUP, syscall.SIGQUIT} {
		for _, delay := range []string{"0s", "200us", "1ms", "3ms", "10ms", "30ms", "100ms"} {
			late, waiting, longest := 0, 0, time.Duration(0)
			for i := range runs {
				mark := "mark-" + randHex(8)
				t.Cleanup(func() { exitMarked(mark) })
				tree := b.dir(t, fmt.Sprintf("%v-%s-%d", int(sig), delay, i))
				log, err := os.Create(filepath.Join(t.TempDir(), "log"))
				if err != nil {
					t.Fatal(err)
				}
				defer log.Close()
				p := exec.Command(self, b.root, tree)
				p.Env = append(os.Environ(), fmt.Sprintf("%s=%d %s %s", starterEnv, int(sig), delay, mark))
				p.Stdout, p.Stderr = log, log
				p.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				err = p.Run()
				if ws, ok := p.ProcessState.Sys().(syscall.WaitStatus); err == nil || ok && ws.Exited() && ws.ExitStatus() == 1 {
					said, _ := os.ReadFile(log.Name())
					t.Fatalf("the starter: %v %s", err, said)
				}
				from := time.Now()
				var left []string
				for {
					if left, _ = marked(mark); len(left) == 0 {
						break
					}
					if time.Since(from) > 10*time.Second {
						t.Errorf("%v after %s: left: %q", sig, delay, left)
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				took := time.Since(from)
				time.Sleep(200 * time.Millisecond)
				left, first := marked(mark)
				if len(left) > 0 {
					t.Errorf("%v after %s: there again: %q", sig, delay, left)
				}
				waiting += len(first)
				longest = max(longest, took)
				if took > time.Second {
					late++
				}
			}
			t.Logf("%v after %s: %d runs, the last process ended after %v, %d took over 1 s, %d wait for their first word", sig, delay, runs, longest.Round(time.Millisecond), late, waiting)
		}
	}
}
