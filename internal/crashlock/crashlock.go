// Package crashlock keeps apart two kinds of tests that go test runs side by side, one
// package each: those that let the kernel dump a core for the host's handler, and those
// that run the sandbox's core check for real. A handler files its report seconds after
// the crash, and a check that runs then finds a new file and rightly refuses.
//
// It is for tests only. A test that makes such a crash holds the lock until the handler
// is done with it.
package crashlock

import (
	"errors"
	"os"
	"syscall"
)

// path is one for the machine, not for the job: its crash handler is too.
var path = "/tmp/cuttle-test-crash.lock"

// Hold waits for the lock and takes it. The kernel drops it if the process ends.
func Hold() (release func(), err error) {
	// Created only if missing: another user's file in /tmp can't be opened with O_CREATE.
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		f, err = os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o644)
	}
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}
