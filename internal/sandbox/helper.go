package sandbox

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"golang.org/x/sys/unix"
)

// The forward helper runs inside every bwrap sandbox as the parent of the
// sandboxed process. Any binary that imports this package can be it: the
// Runner binds its own executable at /.cuttle/cuttle-sandbox-init and runs
// it under that name, which init recognises. It
//
//   - makes itself non-dumpable, so the sandboxed process (same uid) can't
//     ptrace it or take its file descriptors;
//   - serves the forwards: for --in FD:PORT it accepts on the listening
//     socket the host passed as FD and dials 127.0.0.1:PORT inside; for
//     --out PORT:PATH it listens on 127.0.0.1:PORT and dials the socket
//     file bound in at PATH;
//   - sets RLIMIT_CORE to 1, soft and hard, before it starts the command:
//     at exactly 1 the kernel dumps no core, not even to a piped
//     core_pattern, and nothing in the
//     sandbox can raise a hard limit (no CAP_SYS_RESOURCE); then it adds
//     a seccomp filter (coreLockProgram) under which no process in the
//     sandbox can change any core limit, lowering its own to 0 included;
//   - with --token-fd, gives the command that pipe as its fd 4 and keeps
//     its own copy until the first connection on an Out forward, when it
//     checks the pipe is drained, the command's fd 4 close-on-exec and its
//     core limit 1 (ending the run with PrecheckFailed if not);
//   - starts the command after "--" in its own process group, passes on a
//     SIGTERM (its own, or a T byte on the --ctl pipe) to that group, and
//     exits with the command's code (128+signal when it was killed, after
//     a line on stderr saying whether the kernel dumped its core);
//   - ends all that runs in the sandbox, at once, when the --ctl pipe closes.
//     Only Cuttle holds the other end, so it closes when Cuttle dies, however
//     it dies. bubblewrap's --die-with-parent isn't enough: it is in force
//     only some time after the start.
//
// Run as "cuttle-sandbox-init --crash-for-check", it is instead the dummy
// that CoreCheck crashes: it stays dumpable and dies of SIGABRT. render_watch.go
// has more such modes, for looking at a browser.
func init() {
	if filepath.Base(os.Args[0]) == HelperName && len(os.Args) > 1 {
		os.Exit(helperMain(os.Args[1:]))
	}
}

// parseLimit reads a --core-limit value: a number or "unlimited".
func parseLimit(v string) (uint64, error) {
	if v == "unlimited" {
		return unix.RLIM_INFINITY, nil
	}
	return strconv.ParseUint(v, 10, 64)
}

func helperMain(args []string) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "cuttle-sandbox-init:", err)
		return 125
	}
	if len(args) == 1 && args[0] == crashArg {
		return crashForCheck()
	}
	switch {
	case len(args) > 1 && args[0] == watchArg:
		return watchRender(args[1:], nil)
	case len(args) == 1 && args[0] == nestedArg:
		return nestedCheck()
	case len(args) == 1 && args[0] == nestedChildArg:
		return nestedChild()
	}
	ctlFD, tokenFD := -1, -1
	coreSoft, coreHard := uint64(1), uint64(1)
	var argv []string
	type in struct{ fd, port int }
	type out struct {
		port int
		path string
	}
	var ins []in
	var outs []out
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			argv = args[i+1:]
			break
		}
		if i+1 >= len(args) {
			return fail(fmt.Errorf("%s needs a value", a))
		}
		v := args[i+1]
		i++
		switch a {
		case "--ctl":
			n, err := strconv.Atoi(v)
			if err != nil {
				return fail(err)
			}
			ctlFD = n
		case "--token-fd":
			n, err := strconv.Atoi(v)
			if err != nil || n < 3 {
				return fail(fmt.Errorf("--token-fd %q", v))
			}
			tokenFD = n
		case "--oom-score-adj":
			// Before anything starts, so every process inherits it.
			if err := os.WriteFile("/proc/self/oom_score_adj", []byte(v), 0); err != nil {
				return fail(err)
			}
		case "--core-limit": // tests only (Bwrap.coreLimitForTests): N or SOFT:HARD
			soft, hard, ok := strings.Cut(v, ":")
			if !ok {
				hard = soft
			}
			var err1, err2 error
			coreSoft, err1 = parseLimit(soft)
			coreHard, err2 = parseLimit(hard)
			if err1 != nil || err2 != nil {
				return fail(fmt.Errorf("--core-limit %q", v))
			}
		case "--in":
			f, p, ok := strings.Cut(v, ":")
			fd, err1 := strconv.Atoi(f)
			port, err2 := strconv.Atoi(p)
			if !ok || err1 != nil || err2 != nil {
				return fail(fmt.Errorf("--in %q", v))
			}
			ins = append(ins, in{fd, port})
		case "--out":
			p, path, ok := strings.Cut(v, ":")
			port, err := strconv.Atoi(p)
			if !ok || err != nil {
				return fail(fmt.Errorf("--out %q", v))
			}
			outs = append(outs, out{port, path})
		default:
			return fail(fmt.Errorf("unknown flag %q", a))
		}
	}
	if len(argv) == 0 {
		return fail(errors.New("no command"))
	}
	// After the flags: a non-dumpable process can't write its own /proc files
	// (--oom-score-adj). Nothing else runs in the sandbox yet.
	unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0)
	// Nothing but stdin, stdout and stderr reaches the command: every other
	// fd is marked close-on-exec. That covers what the Runner passed (the
	// seccomp program, the control pipe, the listeners, which are dup'd
	// below) and any fd the cuttle process itself inherited without
	// close-on-exec, which bwrap passes on.
	closeOnExecFrom3()
	if err := unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{Cur: coreSoft, Max: coreHard}); err != nil {
		return fail(fmt.Errorf("core limit: %w", err))
	}
	// And then no one changes it, the helper included.
	if err := lockCoreLimit(); err != nil {
		return fail(err)
	}
	var token *os.File
	if tokenFD >= 0 {
		token = os.NewFile(uintptr(tokenFD), "token")
		if token == nil {
			return fail(errors.New("--token-fd isn't open"))
		}
	}
	for _, f := range ins {
		file := os.NewFile(uintptr(f.fd), "forward-in")
		l, err := net.FileListener(file) // dups the fd, close-on-exec
		file.Close()
		if err != nil {
			return fail(fmt.Errorf("--in fd %d: %w", f.fd, err))
		}
		port := f.port
		go serve(l, func() (net.Conn, error) { return net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)) })
	}
	// The Out listeners are bound before the command starts (so it finds
	// them), and served once its pid is known (for the token check).
	var outLs []net.Listener
	for _, f := range outs {
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", f.port))
		if err != nil {
			return fail(fmt.Errorf("--out port %d: %w", f.port, err))
		}
		outLs = append(outLs, l)
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if token != nil {
		// fd 3 closed (nil), the pipe as fd 4.
		cmd.ExtraFiles = []*os.File{nil, token}
	}
	if ctlFD >= 0 && hungUp(ctlFD) {
		return fail(errors.New("Cuttle ended before the command started"))
	}
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	var precheckFailed atomic.Bool
	gate := func() bool { return true }
	if token != nil {
		pid := cmd.Process.Pid
		gate = sync.OnceValue(func() bool {
			err := precheck(token, pid)
			token.Close()
			if err != nil {
				fmt.Fprintln(os.Stderr, "cuttle-sandbox-init: the token check failed, ending the run:", err)
				precheckFailed.Store(true)
				syscall.Kill(-pid, syscall.SIGKILL)
				return false
			}
			return true
		})
	}
	for i, f := range outs {
		path := f.path
		go serveGated(outLs[i], gate, func() (net.Conn, error) { return net.Dial("unix", path) })
	}
	term := func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		for range sigs {
			term()
		}
	}()
	if ctlFD >= 0 {
		ctl := os.NewFile(uintptr(ctlFD), "ctl")
		go func() {
			b := make([]byte, 1)
			for {
				n, err := ctl.Read(b)
				if n == 1 && b[0] == 'T' {
					term()
				}
				if err != nil {
					endAll(cmd.Process.Pid)
				}
			}
		}()
	}
	err := cmd.Wait()
	if precheckFailed.Load() {
		return PrecheckFailed
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			fmt.Fprintf(os.Stderr, "%s %d, core dumped: %s\n", killedLine, int(ws.Signal()), yesNo(ws.CoreDump()))
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	}
	if err != nil {
		return fail(err)
	}
	return 0
}

// hungUp says whether nobody holds the write end of the pipe fd any more.
func hungUp(fd int) bool {
	p := []unix.PollFd{{Fd: int32(fd)}}
	for {
		n, err := unix.Poll(p, 0)
		if err == unix.EINTR {
			continue
		}
		return err == nil && n == 1 && p[0].Revents&unix.POLLHUP != 0
	}
}

// endAll kills all that runs in the sandbox, and ends the helper. The helper's end alone isn't
// the sandbox's: bubblewrap's process 1 waits for every other one, and dies with bubblewrap
// only when it has got so far. The helper is process 2 in every sandbox, and never outside:
// there, "all" would be all that the user runs. command is the command's process group.
func endAll(command int) {
	if os.Getpid() == 2 {
		syscall.Kill(-1, syscall.SIGKILL) // all but process 1 and the helper
	} else {
		syscall.Kill(-command, syscall.SIGKILL)
	}
	os.Exit(128 + int(syscall.SIGKILL))
}

func serve(l net.Listener, dial func() (net.Conn, error)) {
	serveGated(l, func() bool { return true }, dial)
}

// serveGated serves l, each connection only if gate says so (it is
// called, and may block, before any is passed).
func serveGated(l net.Listener, gate func() bool, dial func() (net.Conn, error)) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		if !gate() {
			c.Close()
			continue
		}
		go func() {
			defer c.Close()
			d, err := dial()
			if err != nil {
				return
			}
			defer d.Close()
			done := make(chan struct{})
			go func() {
				io.Copy(d, c)
				closeWrite(d)
				close(done)
			}()
			io.Copy(c, d)
			closeWrite(c)
			<-done
		}()
	}
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
	}
}

// closeOnExecFrom3 marks every fd from 3 up close-on-exec.
func closeOnExecFrom3() {
	if unix.CloseRange(3, ^uint(0), unix.CLOSE_RANGE_CLOEXEC) == nil {
		return
	}
	ents, _ := os.ReadDir("/proc/self/fd")
	for _, e := range ents {
		if fd, err := strconv.Atoi(e.Name()); err == nil && fd >= 3 {
			unix.CloseOnExec(fd)
		}
	}
}

// killedLine starts the helper's stderr line for a command killed by a
// signal: "<killedLine> <signal>, core dumped: yes|no".
const killedLine = "cuttle-sandbox-init: the command was killed by signal"

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// precheck is the token check: the pipe the helper still holds a
// copy of is empty (the command drained it), and the command's fd 4 is
// close-on-exec and its core limit 1, both read from /proc (the helper is
// its parent, so Yama allows it).
func precheck(token *os.File, pid int) error {
	n, err := unix.IoctlGetInt(int(token.Fd()), unix.TIOCINQ) // FIONREAD
	if err != nil {
		return fmt.Errorf("the token pipe: %w", err)
	}
	if n != 0 {
		return fmt.Errorf("the token pipe still holds %d bytes", n)
	}
	info, err := os.ReadFile(fmt.Sprintf("/proc/%d/fdinfo/4", pid))
	if err != nil {
		return fmt.Errorf("the command's fd 4: %w", err)
	}
	flags := -1
	for _, line := range strings.Split(string(info), "\n") {
		if v, ok := strings.CutPrefix(line, "flags:"); ok {
			if f, err := strconv.ParseInt(strings.TrimSpace(v), 8, 64); err == nil {
				flags = int(f)
			}
		}
	}
	if flags < 0 {
		return errors.New("the command's fd 4 has no flags line")
	}
	if flags&unix.O_CLOEXEC == 0 {
		return errors.New("the command's fd 4 isn't close-on-exec: its children would get it")
	}
	soft, hard, err := coreLimitOf(pid)
	if err != nil {
		return err
	}
	if soft != "1" || hard != "1" {
		return fmt.Errorf("the command's core limit is %s/%s, not 1/1", soft, hard)
	}
	return nil
}

// coreLimitOf reads a process's RLIMIT_CORE from /proc/<pid>/limits.
func coreLimitOf(pid int) (soft, hard string, err error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/limits", pid))
	if err != nil {
		return "", "", fmt.Errorf("the command's limits: %w", err)
	}
	s := bufio.NewScanner(bytes.NewReader(b))
	for s.Scan() {
		if rest, ok := strings.CutPrefix(s.Text(), "Max core file size"); ok {
			f := strings.Fields(rest)
			if len(f) >= 2 {
				return f[0], f[1], nil
			}
		}
	}
	return "", "", errors.New("the command's limits have no core line")
}

// crashArg makes the helper the dummy CoreCheck crashes.
const crashArg = "--crash-for-check"

// crashForCheck holds what stdin gives it (a random marker) and dies of
// SIGABRT, which dumps core if the kernel lets it. It doesn't make itself
// non-dumpable, which would make the check pass for the wrong reason.
// dummyDumpableLine is how the core check's dummy reports its dumpable
// flag, before it dies.
const dummyDumpableLine = "cuttle-sandbox-init: the core check's dummy is dumpable:"

func crashForCheck() int {
	marker, _ := io.ReadAll(io.LimitReader(os.Stdin, 4096))
	held := bytes.Repeat(marker, 16)
	// CoreCheck requires 1: a dummy the kernel wouldn't dump anyway (one
	// made non-dumpable at exec) would pass for the wrong reason.
	d, _ := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0)
	fmt.Fprintf(os.Stderr, "%s %d\n", dummyDumpableLine, d)
	debug.SetTraceback("crash")
	unix.Kill(os.Getpid(), unix.SIGABRT)
	runtime.KeepAlive(held)
	select {}
}
