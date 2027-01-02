// Package testns runs a package's tests in a PID namespace of their own, with
// a fresh /proc: for code that looks for processes and signals them. Outside
// processes can't be seen there, let alone signalled, whatever the code under
// test gets wrong. On 2026-12-15 a mutant of internal/serve that ran on the
// host stopped every process of its user that held a file lock.
//
// The user's systemd is hidden too: a pid from in here would name another
// process out there. Stand-ins for systemd-run and systemctl run the command
// without a scope, and so WITHOUT its limits on memory, CPU and processes. A test
// of a limit belongs elsewhere: internal/sandbox, internal/scopetest.
package testns

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// marker is on a tmpfs that only the namespace has.
const marker = "/run/reef-testns"

// hostPIDs is the first PID namespace's name: a constant of the kernel
// (PROC_PID_INIT_INO).
const hostPIDs = "pid:[4026531836]"

// Inside reports whether this process is in a namespace that Main made.
func Inside() bool {
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil || ns == hostPIDs {
		return false
	}
	fi, err := os.Stat(marker)
	return err == nil && fi.IsDir()
}

// Args is the command line that runs argv inside.
func Args(dir string, argv ...string) []string {
	return append([]string{"bwrap", "--die-with-parent", "--unshare-pid", "--dev-bind", "/", "/", "--proc", "/proc",
		"--tmpfs", "/run", "--dir", marker, "--perms", "1777", "--dir", "/run/lock", "--unsetenv", "XDG_RUNTIME_DIR", "--unsetenv", "DBUS_SESSION_BUS_ADDRESS",
		"--chdir", dir, "--"}, argv...)
}

// Main is a TestMain: it runs the tests inside, and none of them when it
// can't.
func Main(m *testing.M) {
	if Inside() {
		if err := standIns(); err != nil {
			fmt.Fprintln(os.Stderr, "testns:", err)
			os.Exit(1)
		}
		os.Exit(m.Run())
	}
	fmt.Fprintln(os.Stderr, "testns: these tests run only in a PID namespace of their own:", enter())
	os.Exit(1)
}

// enter replaces this process with itself inside; it returns only an error.
func enter() error {
	if os.Getenv("REEF_TESTNS") != "" {
		return fmt.Errorf("bwrap did not make one")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return err
	}
	return syscall.Exec(bwrap, Args(dir, append([]string{self}, os.Args[1:]...)...), append(os.Environ(), "REEF_TESTNS=1"))
}

func standIns() error {
	bin := filepath.Join(marker, "bin")
	if path := os.Getenv("PATH"); !strings.HasPrefix(path, bin+":") {
		os.Setenv("PATH", bin+":"+path)
	}
	if _, err := os.Stat(bin); err == nil {
		return nil // a helper process of a test
	}
	if err := os.Mkdir(bin, 0o755); err != nil {
		return err
	}
	for name, body := range map[string]string{
		"systemd-run": "while [ $# -gt 0 ]; do a=$1; shift; [ \"$a\" = -- ] && exec \"$@\"; done; exit 1",
		"systemctl":   "case \" $* \" in *' show '*) echo ActiveState=inactive; echo Result=success ;; esac; exit 0",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			return err
		}
	}
	return nil
}
