package wall

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/reef/internal/sandbox"
)

func init() {
	if os.Args[0] == helperName && len(os.Args) == 3 {
		helper(os.Args[1], os.Args[2])
		os.Exit(125)
	}
}

// layer is one of the two; a test leaves one out to see what the other does.
type layer struct {
	name string
	on   func(Spec) error
}

var layers = []layer{{"landlock", landlock}, {"seccomp", seccomp}}

// helper becomes s's program behind the wall. It returns only when that
// failed, and then it has said why. Nothing is executed after a failure.
func helper(fd, spec string) {
	// What it gives up, this thread gives up; exec ends the others.
	runtime.LockOSThread()
	n, err := strconv.Atoi(fd)
	if err != nil {
		return
	}
	unix.CloseOnExec(n) // so that the pipe closes when the program runs
	report := os.NewFile(uintptr(n), "report")
	tell := func(kind string, err error) { fmt.Fprintf(report, "%s: %v", kind, err) }

	var s Spec
	if err := json.Unmarshal([]byte(spec), &s); err != nil {
		tell("wall", err)
		return
	}
	if err := s.check(); err != nil {
		tell("wall", err)
		return
	}
	if sid, err := unix.Getsid(0); err != nil || sid != os.Getpid() {
		tell("wall", errors.New("the process has no session of its own"))
		return
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		tell("wall", fmt.Errorf("no new privileges: %w", err))
		return
	}
	for _, l := range layers {
		if err := l.on(s); errors.Is(err, ErrKernel) {
			tell("kernel", err)
			return
		} else if err != nil {
			tell("wall", fmt.Errorf("%s: %w", l.name, err))
			return
		}
	}
	if _, err := report.WriteString(readyLine); err != nil {
		return
	}
	tell("exec", syscall.Exec(s.Argv[0], s.Argv, os.Environ()))
}

func seccomp(Spec) error {
	prog, err := sandbox.UnitFilter(os.Getpid())
	if err != nil {
		return err
	}
	fp := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	_, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&fp)))
	runtime.KeepAlive(prog)
	if errno != 0 {
		return errno
	}
	return nil
}
