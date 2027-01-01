package sandbox

import (
	"fmt"
	"runtime"
	"slices"

	"golang.org/x/sys/unix"
)

// The filter of a unit's controller (internal/wall). It has no bubblewrap
// around it, so no namespaces of its own: it runs beside serve and the other
// units, as the same user. Landlock says which files it can open. This filter
// has what Landlock doesn't: signals to others, Unix sockets, and changes of a
// file by its name that open nothing. (Newer kernels' Landlock has the first
// two; Ubuntu 24.04's first kernel, 6.8, has neither.)

// unitDenied is denied to a unit on top of deniedCommon.
var unitDenied = []string{
	// Signals to a thread or with a value: kill and tgkill do for the unit itself.
	"tkill", "rt_sigqueueinfo", "rt_tgsigqueueinfo",
	// Mode, owner, attributes and times by a file's name. By an open file they
	// work: saving needs that. So a unit can change the mode of a file that it
	// may only read, where its user owns it. git sets the mode of its settings by
	// name: behind the wall "git init" and "git config" with a value fail. Reading,
	// "git add" and "git commit" work.
	"chmod", "fchmodat", "fchmodat2", "chown", "lchown", "fchownat",
	"setxattr", "lsetxattr", "setxattrat", "removexattr", "lremovexattr", "removexattrat",
	"utime", "utimes", "futimesat",
	"unshare",
	// A session of its own. A unit's processes stay in the one that it started in.
	// So as long as one of them lives, the kernel gives the unit's number, which
	// this filter allows, to no other process. And a stop can find them all, once
	// serve stops by session: it goes by process group now, and a child can have
	// one of its own.
	"setsid",
	// Memory, queues and semaphores that the user's programs share by a number
	// or a name. Landlock knows nothing of them.
	"shmget", "shmat", "shmctl", "shmdt",
	"msgget", "msgsnd", "msgrcv", "msgctl", "semget", "semop", "semtimedop", "semctl",
	"mq_open", "mq_unlink", "mq_timedsend", "mq_timedreceive", "mq_notify", "mq_getsetattr",
}

// unitArgCalls are checked by their arguments; each has a label of its name in
// UnitFilter.
var unitArgCalls = []string{
	"ioctl", "socket", "socketpair", "prlimit64", "kill", "tgkill", "pidfd_open", "fcntl", "setpgid", "utimensat", "clone",
}

const unitClone3 = "clone3"

// Netlink besides, for the machine's addresses and routes only.
var unitFamilies = []uint32{unix.AF_INET, unix.AF_INET6}

// Each names a process that the kernel is to signal when something comes in on
// a file. They are in no package of Go (asm-generic/sockios.h, fcntl.h).
const (
	fioSetOwn  = 0x8901 // FIOSETOWN
	siocSPGrp  = 0x8902 // SIOCSPGRP
	fSetOwnEx  = 15     // F_SETOWN_EX
	fSetSig    = 10     // F_SETSIG
	fSetDeleg  = 1040   // F_SETDELEG, a lease on a folder
	cloneNewNS = unix.CLONE_NEWNS | unix.CLONE_NEWIPC | unix.CLONE_NEWUTS | unix.CLONE_NEWCGROUP |
		unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWNET
	offArg1High = 28
)

var (
	unitDeniedIoctls = append(slices.Clone(deniedIoctls), fioSetOwn, siocSPGrp)
	// A lease makes another's open of the file wait, for 45 s by default.
	unitDeniedFcntls = []uint32{unix.F_SETOWN, fSetOwnEx, fSetSig, unix.F_SETLEASE, fSetDeleg}
)

// UnitFilter is the filter for a unit whose process is pid. The process that
// loads it keeps that id when it becomes the controller. It has to lead a
// process group: kill(0) is allowed, and reaches its group.
//
// Programs that the controller starts get the filter too, with the same pid in
// it. So they can't signal by number, not even themselves:
//
//   - A Go program among them can hang for good: Go stops its own threads by a
//     signal, to collect garbage. And it can't end its own children.
//   - In a shell, "kill $$" does nothing. raise and abort fail in a C program: one
//     that cleans up on a signal and then sends it to itself again goes on.
//
// The controller isn't hit by this, and it can end its children: Go gives it a
// handle (pidfd) on each. And a stop reaches them all, as it comes from outside.
func UnitFilter(pid int) ([]unix.SockFilter, error) {
	if pid <= 0 {
		return nil, fmt.Errorf("sandbox: no unit's filter for process %d", pid)
	}
	arch, ok := auditArch[runtime.GOARCH]
	if !ok {
		return nil, fmt.Errorf("sandbox: no seccomp filter for %s", runtime.GOARCH)
	}
	eperm, err := syscallNumbers(slices.Concat(deniedCommon, unitDenied))
	if err != nil {
		return nil, err
	}
	enosys, err := syscallNumbers(append(slices.Clone(deniedENOSYS), unitClone3))
	if err != nil {
		return nil, err
	}
	a := &bpfAsm{at: map[string]int{}}
	a.ld(offArch)
	a.jeq(arch, "", "kill-process")
	a.ld(offNr)
	if runtime.GOARCH == "amd64" {
		a.jge(0x40000000, "kill-process", "") // __X32_SYSCALL_BIT
	}
	a.jge(renderCeiling, "enosys", "")
	for _, n := range unitArgCalls {
		nr, err := syscallNumbers([]string{n})
		if err != nil {
			return nil, err
		}
		if len(nr) != 1 {
			return nil, fmt.Errorf("sandbox: %s has no %s", runtime.GOARCH, n)
		}
		a.jeq(nr[0], n, "")
	}
	for _, nr := range eperm {
		a.jeq(nr, "eperm", "")
	}
	for _, nr := range enosys {
		a.jeq(nr, "enosys", "")
	}
	a.ret(unix.SECCOMP_RET_ALLOW)

	// Every argument below is an int to the kernel, so its low word is all of
	// it; but for utimensat's path, and clone's flags, whose high word no
	// clone reads.
	among := func(call string, off uint32, then, other string, vals ...uint32) {
		a.label(call)
		a.ld(off)
		for _, v := range vals {
			a.jeq(v, then, "")
		}
		a.jeq(0, other, other)
	}
	self := uint32(pid)
	among("ioctl", offArg1Low, "eperm", "allow", unitDeniedIoctls...)
	among("fcntl", offArg1Low, "eperm", "allow", unitDeniedFcntls...)
	among("kill", offArg0Low, "allow", "eperm", self, 0)
	among("tgkill", offArg0Low, "allow", "eperm", self)
	among("pidfd_open", offArg0Low, "allow", "eperm", self)
	among("prlimit64", offArg0Low, "allow", "eperm", self, 0)
	// setpgid(pid, group): only a group of its own. In serve's group, kill(0)
	// would reach serve.
	among("setpgid", offArg1Low, "allow", "eperm", 0)

	// The other netlinks tell of the machine's sockets, devices and audit.
	a.label("socket")
	a.ld(offArg0Low)
	for _, f := range unitFamilies {
		a.jeq(f, "allow", "")
	}
	a.jeq(unix.AF_NETLINK, "", "family")
	a.ld(offArg2Low)
	a.jeq(unix.NETLINK_ROUTE, "allow", "eperm")

	// A pair of datagram sockets can send to any socket by its address.
	a.label("socketpair")
	a.ld(offArg1Low)
	a.and(sockTypeMask)
	a.jeq(unix.SOCK_STREAM, "allow", "eperm")

	// utimensat(dir, path, ...): no path is the open file itself.
	a.label("utimensat")
	a.ld(offArg1Low)
	a.jeq(0, "", "eperm")
	a.ld(offArg1High)
	a.jeq(0, "allow", "eperm")

	a.label("clone")
	a.ld(offArg0Low)
	a.jset(cloneNewNS, "eperm", "allow")

	a.label("allow")
	a.ret(unix.SECCOMP_RET_ALLOW)
	a.label("eperm")
	a.ret(unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM))
	a.label("enosys")
	a.ret(unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS))
	a.label("family")
	a.ret(unix.SECCOMP_RET_ERRNO | uint32(unix.EAFNOSUPPORT))
	a.label("kill-process")
	a.ret(unix.SECCOMP_RET_KILL_PROCESS)
	return a.sockFilters()
}

// sockFilters is the program in the form that the kernel takes from a process.
func (a *bpfAsm) sockFilters() ([]unix.SockFilter, error) {
	p, err := a.assemble()
	if err != nil {
		return nil, err
	}
	out := make([]unix.SockFilter, len(p))
	for i, in := range p {
		out[i] = unix.SockFilter{Code: in.code, Jt: in.jt, Jf: in.jf, K: in.k}
	}
	return out, nil
}
