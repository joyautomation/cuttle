package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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

// ErrLeft: a run was stopped, and something in it may still be alive.
var ErrLeft = errors.New("was stopped, and something in it may still be alive")

// WaitOrEnd is h's Wait, until ctx is done. Then it Ends h, and returns after grace+more at the
// latest. What hasn't ended by then is logged, and the error is ErrLeft: nobody may read what the
// run prints to then, nor trust a folder that it can write to.
func WaitOrEnd(ctx context.Context, h Handle, grace, more time.Duration) (int, error) {
	type end struct {
		code int
		err  error
	}
	ended := make(chan end, 1)
	go func() { code, err := h.Wait(); ended <- end{code, err} }()
	select {
	case e := <-ended:
		return e.code, e.err
	case <-ctx.Done():
	}
	late := time.After(grace + more)
	l, _ := End(h, grace, more)
	if l == nil { // so Wait returns, at once or when systemd has said how the scope ended
		select {
		case e := <-ended:
			return e.code, e.err
		case <-late:
			l = &Left{h: h}
		}
	}
	log.Printf("cuttle: %s %v", l, ErrLeft)
	return -1, fmt.Errorf("sandbox: %s %w", l, ErrLeft)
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
// findScope never saw, but there that is a guess: it ended too soon to be looked at,
// or this machine doesn't show where its scope is, and then a process in it can be
// left. findScope tells the second.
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

// findScope keeps where the kernel has the sandbox's scope, by the process's folder in
// /proc and the root of the cgroups. systemd-run moves itself into the scope once
// systemd has made it, and then becomes bubblewrap. Until scopeSoon after that it looks
// often, so as not to miss a short run, however long systemd took. unseen is called
// when bubblewrap has ended and its scope was never seen, though bubblewrap had run for
// longer than scopeSoon.
func (h *bwrapHandle) findScope(proc, root string, unseen func()) {
	var began time.Time // when it was first seen not to be systemd-run anymore
	wait := 5 * time.Millisecond
	for {
		if dir := scopeOf(filepath.Join(proc, "cgroup"), root, h.unit); dir != "" {
			h.mu.Lock()
			h.scopeDir = dir
			h.mu.Unlock()
			return
		}
		if began.IsZero() {
			// What can't be read counts as begun: nothing says that systemd is slow.
			if comm, _ := os.ReadFile(filepath.Join(proc, "comm")); string(comm) != "systemd-run\n" {
				began = time.Now()
			}
		}
		select {
		case <-h.watchStop:
			if !began.IsZero() && time.Since(began) > scopeSoon {
				unseen()
			}
			return
		case <-time.After(wait):
		}
		if !began.IsZero() && time.Since(began) > scopeSoon {
			wait = time.Second
		}
	}
}

// scopeSoon is how long after bubblewrap's start its scope has long been seen. A run
// that ends sooner can be missed on a machine where nothing is wrong.
const scopeSoon = time.Second

// unseenOnce: one line for each start of Cuttle, whichever Bwrap ran the sandbox.
var unseenOnce sync.Once

// logUnseen logs, the first time only, that a sandbox's scope was never seen.
func (b *Bwrap) logUnseen(h *bwrapHandle) {
	if b.Logf == nil {
		return
	}
	unseenOnce.Do(func() {
		b.Logf("sandbox: %s ended, and Cuttle never saw its scope below /sys/fs/cgroup. For such a run it can only guess that no process is left. This is said once", h)
	})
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
