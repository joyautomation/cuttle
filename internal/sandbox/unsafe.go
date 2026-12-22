package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// UnsafeEnv must be "1" for the Unsafe runner to start anything.
const UnsafeEnv = "CUTTLE_DEV_UNSAFE"

// ErrUnsafeOff is returned when the Unsafe runner is used without UnsafeEnv.
var ErrUnsafeOff = errors.New("sandbox: the unsafe runner needs " + UnsafeEnv + "=1")

// Unsafe runs a Spec on the host with no isolation at all. It exists for
// tests and for development before the bubblewrap runner, and it never
// runs agent-written code from a real model: only test scripts.
//
// It refuses to start unless UnsafeEnv is "1" and the profile is in Allow.
// It keeps the Spec's contract where it can, so callers don't change when
// the real runner replaces it:
//   - the environment is the Spec's Env only, plus PATH and NAUT_BROWSER=none,
//     never inherited;
//   - sandbox paths are mapped to host paths through the binds: Dir, and
//     each argv element or env value that is a bind's Dst or under it;
//   - forwards work: In creates Socket before Start returns, Out listens on
//     127.0.0.1:Port (which, with no network namespace, is the host's);
//   - the process runs in its own process group, which Stop signals.
type Unsafe struct {
	Allow []Profile
	// Path is the PATH given to the process. Default /usr/bin:/bin.
	Path string
	// AnyBrowserForTests lets naut use the host's browser: without it the
	// environment says NAUT_BROWSER=none and a Spec can't say otherwise, as
	// in the real runner. Tests only.
	AnyBrowserForTests bool
}

var _ Runner = (*Unsafe)(nil)

// Start implements Runner.
func (u *Unsafe) Start(ctx context.Context, spec Spec) (Handle, error) {
	if os.Getenv(UnsafeEnv) != "1" {
		return nil, ErrUnsafeOff
	}
	allowed := false
	for _, p := range u.Allow {
		allowed = allowed || p == spec.Profile
	}
	if !allowed {
		return nil, fmt.Errorf("sandbox: the unsafe runner is not allowed profile %q", spec.Profile)
	}
	if len(spec.Argv) == 0 {
		return nil, errors.New("sandbox: empty argv")
	}
	if v, ok := spec.Env[browserEnv]; ok && v != noBrowser && !u.AnyBrowserForTests {
		return nil, fmt.Errorf("sandbox: %s can only be %q, not %q", browserEnv, noBrowser, v)
	}
	binds := append(append([]Bind{}, spec.ReadOnly...), spec.ReadWrite...)
	// Longest Dst first, so /cuttle/attachments maps before /cuttle.
	sort.Slice(binds, func(i, j int) bool { return len(binds[i].Dst) > len(binds[j].Dst) })
	host := func(p string) string {
		for _, b := range binds {
			if p == b.Dst {
				return b.Src
			}
			if strings.HasPrefix(p, b.Dst+"/") {
				return filepath.Join(b.Src, p[len(b.Dst)+1:])
			}
		}
		return p
	}

	argv := make([]string, len(spec.Argv))
	for i, a := range spec.Argv {
		argv[i] = host(a)
	}
	path := u.Path
	if path == "" {
		path = "/usr/bin:/bin"
	}
	env := []string{"PATH=" + path}
	keys := make([]string, 0, len(spec.Env))
	for k := range spec.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k == "PATH" {
			continue
		}
		env = append(env, k+"="+host(spec.Env[k]))
	}
	if _, ok := spec.Env[browserEnv]; !ok && !u.AnyBrowserForTests {
		env = append(env, browserEnv+"="+noBrowser)
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Dir = host(spec.Dir)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = spec.Stdin, spec.Stdout, spec.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	h := &unsafeHandle{cmd: cmd, done: make(chan struct{})}
	for _, f := range spec.Forwards {
		l, err := forward(f)
		if err != nil {
			h.closeForwards()
			return nil, err
		}
		h.forwards = append(h.forwards, l)
	}
	if err := cmd.Start(); err != nil {
		h.closeForwards()
		return nil, err
	}
	go func() {
		h.err = cmd.Wait()
		h.closeForwards()
		close(h.done)
	}()
	go func() {
		select {
		case <-ctx.Done():
			h.Stop(DefaultGrace)
		case <-h.done:
		}
	}()
	return h, nil
}

type unsafeHandle struct {
	cmd      *exec.Cmd
	done     chan struct{}
	err      error
	mu       sync.Mutex
	forwards []net.Listener
}

func (h *unsafeHandle) closeForwards() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, l := range h.forwards {
		l.Close()
	}
	h.forwards = nil
}

func (h *unsafeHandle) Wait() (int, error) {
	<-h.done
	var ee *exec.ExitError
	if errors.As(h.err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), nil
		}
		return ee.ExitCode(), nil
	}
	if h.err != nil {
		return -1, h.err
	}
	return 0, nil
}

func (h *unsafeHandle) Stop(grace time.Duration) error {
	select {
	case <-h.done:
		return nil
	default:
	}
	pgid := -h.cmd.Process.Pid
	syscall.Kill(pgid, syscall.SIGTERM)
	select {
	case <-h.done:
		return nil
	case <-time.After(grace):
	}
	syscall.Kill(pgid, syscall.SIGKILL)
	<-h.done
	return nil
}

// forward starts one forward's listener and its copy loop.
func forward(f Forward) (net.Listener, error) {
	var l net.Listener
	var err error
	var dial func() (net.Conn, error)
	switch f.Dir {
	case In:
		os.Remove(f.Socket)
		l, err = net.Listen("unix", f.Socket)
		dial = func() (net.Conn, error) { return net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", f.Port)) }
	case Out:
		l, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", f.Port))
		dial = func() (net.Conn, error) { return net.Dial("unix", f.Socket) }
	default:
		return nil, fmt.Errorf("sandbox: forward direction %q", f.Dir)
	}
	if err != nil {
		return nil, err
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				d, err := dial()
				if err != nil {
					return
				}
				defer d.Close()
				go io.Copy(d, c)
				io.Copy(c, d)
			}()
		}
	}()
	return l, nil
}
