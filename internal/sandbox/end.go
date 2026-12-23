package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// StopLimit is how much longer than its grace a stop may take, before whoever
// asked for it goes on without its end.
const StopLimit = 30 * time.Second

// Left is a run of which something may still be alive, though it was stopped or
// its Wait has returned.
type Left struct {
	h       Handle
	stopped <-chan struct{} // closed when Stop has returned
}

// End stops h, and returns after grace+more at the latest. It gives nil when all of
// the run has ended, else what is left of it: that was sent SIGKILL, or systemd
// didn't answer. Then nobody may wait for h, nor read what it still prints to.
func End(h Handle, grace, more time.Duration) (*Left, error) {
	stopped := make(chan struct{})
	var err error
	go func() { err = h.Stop(grace); close(stopped) }()
	l := &Left{h: h, stopped: stopped}
	late := time.NewTimer(grace + more)
	defer late.Stop()
	select {
	case <-stopped:
	case <-late.C:
		if l.Gone() {
			return nil, nil
		}
		return l, nil
	}
	for !l.Gone() {
		select {
		case <-late.C:
			return l, err
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil, err
}

// Rest is what is left of a run whose Wait has returned, nil when nothing is. It
// doesn't wait: a scope can take a moment to end after a run that did nothing wrong.
func Rest(h Handle) *Left {
	stopped := make(chan struct{})
	close(stopped)
	if l := (&Left{h: h, stopped: stopped}); !l.Gone() {
		return l
	}
	return nil
}

// Gone says whether all of the run has ended by now. It never blocks. A Handle can
// know better than by its Stop, with a Gone of its own.
func (l *Left) Gone() bool {
	if g, ok := l.h.(interface{ Gone() bool }); ok {
		return g.Gone()
	}
	select {
	case <-l.stopped:
		return true
	default:
		return false
	}
}

// String names the run for a log: its scope, when it has one.
func (l *Left) String() string {
	if n, ok := l.h.(fmt.Stringer); ok {
		return n.String()
	}
	return "a sandbox"
}

// String is the name of the sandbox's scope.
func (h *bwrapHandle) String() string {
	if h.unit == "" {
		return "a sandbox without a scope"
	}
	return h.unit + ".scope"
}

// Gone says whether no process is left in the sandbox's scope. It asks the kernel
// and not systemd, which may be what doesn't answer. A sandbox without a scope is
// gone when bubblewrap has ended and nobody holds its output. So is one whose scope
// findScope never saw: that ended at once, and one that is stuck did not.
func (h *bwrapHandle) Gone() bool {
	h.mu.Lock()
	dir := h.scopeDir
	h.mu.Unlock()
	if dir != "" {
		return noneIn(dir)
	}
	select {
	case <-h.done:
		return true
	default:
		return false
	}
}

// noneIn says whether a cgroup is gone, or has no process in it or below it.
func noneIn(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENODEV) { // removed, before or while it was read
		return true
	}
	for line := range strings.Lines(string(b)) {
		if strings.TrimSpace(line) == "populated 0" {
			return err == nil
		}
	}
	return false
}

// findScope keeps where the kernel has the sandbox's scope. systemd-run moves itself
// there, some time after its start, and then becomes bubblewrap.
func (h *bwrapHandle) findScope() {
	for wait := 5 * time.Millisecond; ; wait = min(2*wait, time.Second) {
		if dir := scopeOf("/proc/"+strconv.Itoa(h.cmd.Process.Pid)+"/cgroup", "/sys/fs/cgroup", h.unit); dir != "" {
			h.mu.Lock()
			h.scopeDir = dir
			h.mu.Unlock()
			return
		}
		select {
		case <-h.done:
			return
		case <-time.After(wait):
		}
	}
}

// scopeOf reads from a process's cgroup file where the scope of the unit is, "" when
// the process isn't in it, or it can't be read there.
func scopeOf(file, root, unit string) string {
	b, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(b)) {
		p, ok := strings.CutPrefix(strings.TrimSpace(line), "0::")
		if !ok || filepath.Base(p) != unit+".scope" {
			continue
		}
		dir := filepath.Join(root, p)
		if _, err := os.Stat(filepath.Join(dir, "cgroup.events")); err == nil {
			return dir
		}
	}
	return ""
}

// systemctlLimit is how long one call of systemctl may take. Variable for tests.
var systemctlLimit = 10 * time.Second

// systemctl asks the user's systemd, which may be slow or restarting.
func systemctl(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), systemctlLimit)
	defer cancel()
	c := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...)
	c.WaitDelay = time.Second // for whoever else holds its output
	return c.Output()
}
