package serve

import (
	"os"
	"os/exec"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// procGroup is the process group of a command that is started with Setpgid. Its number is the command's process
// number, which nobody else can get until the command has been waited for. Only before that is a signal sent.
type procGroup struct {
	mu  sync.Mutex
	pid int // 0: there is none to signal
}

// start starts cmd. Its context can end before that has returned.
func (g *procGroup) start(cmd *exec.Cmd) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := cmd.Start(); err != nil {
		return err
	}
	g.pid = cmd.Process.Pid
	return nil
}

func (g *procGroup) signal(sig syscall.Signal) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pid <= 1 { // 0 would be Cuttle's own group, and 1 every process there is
		return os.ErrProcessDone
	}
	return syscall.Kill(-g.pid, sig)
}

// wait is cmd.Wait, and kills what cmd started and left behind.
func (g *procGroup) wait(cmd *exec.Cmd) error {
	var err error
	for err = unix.EINTR; err == unix.EINTR; {
		err = unix.Waitid(unix.P_PID, cmd.Process.Pid, nil, unix.WEXITED|unix.WNOWAIT, nil)
	}
	if err == nil {
		g.signal(syscall.SIGKILL) //nolint:errcheck // nobody may be left
	}
	g.mu.Lock()
	g.pid = 0
	g.mu.Unlock()
	return cmd.Wait()
}
