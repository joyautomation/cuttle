package remote

import (
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// endGrace is how long what git started has to end once it is told to, before it is killed: git takes its locks and
// its half-written files away meanwhile. Variable for tests.
var endGrace = 2 * time.Second

// kill sends a signal. Variable for tests, which then send none.
var kill = syscall.Kill

// group is a process group of a command's own. Its number is the command's process number, which nobody else can get
// for as long as the command is there or, when it has ended, hasn't been waited for. Only then is a signal sent.
type group struct {
	mu   sync.Mutex
	pid  int  // 0: there is none to signal
	told bool // it was told to end because its time was up
}

// signal sends sig to all of the group.
func (g *group) signal(sig syscall.Signal) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.send(sig)
}

// send is signal for a caller that holds mu.
func (g *group) send(sig syscall.Signal) error {
	if !another(g.pid, syscall.Getpgrp()) || !leads(g.pid) {
		return os.ErrProcessDone
	}
	return kill(-g.pid, sig)
}

// another says whether pid can be a group that isn't own, Reef's: a signal to 0 is one to that, and one to -1 is to
// every process there is.
func another(pid, own int) bool { return pid > 1 && pid != own }

// leads says whether pid is there and the first of a group, whatever it was started as.
func leads(pid int) bool {
	of, err := syscall.Getpgid(pid)
	return err == nil && of == pid
}

// cancel tells the group that its time is up.
func (g *group) cancel() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	err := g.send(syscall.SIGTERM)
	g.told = g.told || err == nil
	return err
}

// runGroup is cmd.Run, cmd being of ctx (exec.CommandContext), for a command that starts others: when it returns, none
// of them is left, whether cmd ended by itself, or was ended with ctx. told says that it was: then its exit code says
// nothing. One that has left the group is not found: the call waits endGrace for it if it still has the pipe, and once
// more, and then fails, if it has the output too. cmd's Cancel, WaitDelay, SysProcAttr and ExtraFiles are set here.
func runGroup(cmd *exec.Cmd) (told bool, err error) {
	// Each process of the group has the other end of alive open, so that it ends when all have.
	alive, held, err := os.Pipe()
	if err != nil {
		return false, err
	}
	defer alive.Close()
	var g group
	cmd.ExtraFiles = []*os.File{held}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = g.cancel
	cmd.WaitDelay = endGrace // then cmd alone is killed, and the rest below
	g.mu.Lock()              // ctx can end before Start has returned
	err = cmd.Start()
	if err == nil {
		g.pid = cmd.Process.Pid
	}
	g.mu.Unlock()
	held.Close()
	if err != nil {
		return false, err
	}
	if ended(cmd.Process.Pid) {
		// It isn't waited for yet, so its number is still its own.
		g.signal(syscall.SIGTERM) //nolint:errcheck // nobody may be left
		alive.SetReadDeadline(time.Now().Add(endGrace))
		alive.Read(make([]byte, 1)) //nolint:errcheck // it ends when all have, or when their time is up
		// Also when all seem to have ended: one that closed its files is not seen, and may not have listened.
		g.signal(syscall.SIGKILL) //nolint:errcheck // as above
	}
	g.mu.Lock()
	g.pid, told = 0, g.told
	g.mu.Unlock()
	return told, cmd.Wait()
}

// RunGroup is runGroup for another package, without told: a cmd that was ended with its context can give no error.
func RunGroup(cmd *exec.Cmd) error {
	_, err := runGroup(cmd)
	return err
}

// ended waits for the end of pid, a child of Reef's, and leaves it to be waited for. It says no when that can't be
// known.
func ended(pid int) bool {
	for {
		err := unix.Waitid(unix.P_PID, pid, nil, unix.WEXITED|unix.WNOWAIT, nil)
		if err != unix.EINTR {
			return err == nil
		}
	}
}
