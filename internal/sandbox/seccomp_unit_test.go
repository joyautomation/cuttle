package sandbox

import (
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

// verdict runs a filter as the kernel would, on one call.
func verdict(t *testing.T, prog []unix.SockFilter, arch, nr uint32, args ...uint64) uint32 {
	t.Helper()
	word := map[uint32]uint32{offNr: nr, offArch: arch}
	for i, a := range args {
		word[uint32(offArg0Low+8*i)], word[uint32(offArg0Low+8*i+4)] = uint32(a), uint32(a>>32)
	}
	var acc uint32
	for pc := 0; pc < len(prog); pc++ {
		in := prog[pc]
		jump := func(yes bool) {
			if yes {
				pc += int(in.Jt)
			} else {
				pc += int(in.Jf)
			}
		}
		switch in.Code {
		case bpfLdWAbs:
			acc = word[in.K]
		case bpfAndK:
			acc &= in.K
		case bpfJeqK:
			jump(acc == in.K)
		case bpfJgeK:
			jump(acc >= in.K)
		case bpfJsetK:
			jump(acc&in.K != 0)
		case bpfRetK:
			return in.K
		default:
			t.Fatalf("instruction %d: code %#x", pc, in.Code)
		}
	}
	t.Fatal("the program has no end")
	return 0
}

// What the unit's filter says to each call that it is about. The calls are
// listed here again, so that one that falls out of the filter's own lists is
// missed. internal/wall has the same seen from inside a process.
func TestUnitFilter(t *testing.T) {
	const pid, other = 4711, 4712
	prog, err := UnitFilter(pid)
	if err != nil {
		t.Fatal(err)
	}
	const (
		allow  = uint32(unix.SECCOMP_RET_ALLOW)
		eperm  = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
		enosys = unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)
		family = unix.SECCOMP_RET_ERRNO | uint32(unix.EAFNOSUPPORT)
		kill   = uint32(unix.SECCOMP_RET_KILL_PROCESS)
		null   = 0
		ptr    = 0x7f00_0000_1000
		high   = 0x7f00_0000_0000 // a pointer whose low word is 0
		minus  = 1<<64 - 1
	)
	arch := auditArch[runtime.GOARCH]
	number := func(name string) (uint32, bool) {
		nr, err := syscallNumbers([]string{name})
		if err != nil {
			t.Fatal(err)
		}
		if len(nr) == 0 {
			return 0, false // this architecture has no such call
		}
		return nr[0], true
	}
	for _, name := range []string{
		"tkill", "rt_sigqueueinfo", "rt_tgsigqueueinfo",
		"chmod", "fchmodat", "fchmodat2", "chown", "lchown", "fchownat",
		"setxattr", "lsetxattr", "setxattrat", "removexattr", "lremovexattr", "removexattrat", "utime", "utimes", "futimesat",
		"setsid",
		"shmget", "shmat", "shmctl", "shmdt", "msgget", "msgsnd", "msgrcv", "msgctl", "semget", "semop", "semtimedop", "semctl",
		"mq_open", "mq_unlink", "mq_timedsend", "mq_timedreceive", "mq_notify", "mq_getsetattr",
		"unshare", "setns", "mount", "umount2", "pivot_root", "chroot", "move_mount", "open_tree", "fsopen", "fsmount", "mount_setattr",
		"ptrace", "process_vm_readv", "process_vm_writev", "pidfd_getfd", "bpf", "perf_event_open", "userfaultfd",
		"keyctl", "add_key", "request_key", "open_by_handle_at", "name_to_handle_at", "personality",
	} {
		if nr, ok := number(name); ok {
			if v := verdict(t, prog, arch, nr, pid, 0, 0, 0, 0, 0); v != eperm {
				t.Errorf("%s: %#x, want EPERM", name, v)
			}
		}
	}
	for _, name := range []string{"io_uring_setup", "io_uring_enter", "io_uring_register", "clone3"} {
		nr, _ := number(name)
		if v := verdict(t, prog, arch, nr, 0, 0); v != enosys {
			t.Errorf("%s: %#x, want ENOSYS", name, v)
		}
	}
	for _, c := range []struct {
		what, call string
		args       []uint64
		want       uint32
	}{
		{"itself", "kill", []uint64{pid, 9}, allow},
		{"its group", "kill", []uint64{0, 9}, allow},
		{"another", "kill", []uint64{other, 9}, eperm},
		{"init", "kill", []uint64{1, 9}, eperm},
		{"all", "kill", []uint64{minus, 9}, eperm},
		{"a group by number", "kill", []uint64{1<<64 - pid, 9}, eperm},
		{"itself", "tgkill", []uint64{pid, pid + 3, 23}, allow},
		{"another", "tgkill", []uint64{other, other, 23}, eperm},
		{"0", "tgkill", []uint64{0, other, 23}, eperm},
		{"itself", "pidfd_open", []uint64{pid, 0}, allow},
		{"another", "pidfd_open", []uint64{other, 0}, eperm},
		{"itself by 0", "prlimit64", []uint64{0, 7, ptr, 0}, allow},
		{"itself", "prlimit64", []uint64{pid, 7, ptr, 0}, allow},
		{"another", "prlimit64", []uint64{other, 7, ptr, 0}, eperm},
		{"a group of its own", "setpgid", []uint64{0, 0}, allow},
		{"a group of its own for a child", "setpgid", []uint64{other, 0}, allow},
		{"another's group", "setpgid", []uint64{0, other}, eperm},
		{"IPv4", "socket", []uint64{unix.AF_INET, unix.SOCK_STREAM, 0}, allow},
		{"IPv6", "socket", []uint64{unix.AF_INET6, unix.SOCK_DGRAM, 0}, allow},
		{"addresses and routes", "socket", []uint64{unix.AF_NETLINK, unix.SOCK_RAW, unix.NETLINK_ROUTE}, allow},
		{"the machine's sockets", "socket", []uint64{unix.AF_NETLINK, unix.SOCK_RAW, unix.NETLINK_INET_DIAG}, eperm},
		{"its devices", "socket", []uint64{unix.AF_NETLINK, unix.SOCK_DGRAM, unix.NETLINK_KOBJECT_UEVENT}, eperm},
		{"a protocol of IPv4", "socket", []uint64{unix.AF_INET, unix.SOCK_STREAM, unix.IPPROTO_TCP}, allow},
		{"unix", "socket", []uint64{unix.AF_UNIX, unix.SOCK_STREAM, 0}, family},
		{"packet", "socket", []uint64{unix.AF_PACKET, unix.SOCK_RAW, 0}, family},
		{"vsock", "socket", []uint64{unix.AF_VSOCK, unix.SOCK_STREAM, 0}, family},
		{"stream", "socketpair", []uint64{unix.AF_UNIX, unix.SOCK_STREAM | unix.SOCK_CLOEXEC, 0}, allow},
		{"datagrams", "socketpair", []uint64{unix.AF_UNIX, unix.SOCK_DGRAM | unix.SOCK_CLOEXEC, 0}, eperm},
		{"packets", "socketpair", []uint64{unix.AF_UNIX, unix.SOCK_SEQPACKET, 0}, eperm},
		{"size of the window", "ioctl", []uint64{1, unix.TIOCGWINSZ, ptr}, allow},
		{"TIOCSTI", "ioctl", []uint64{0, unix.TIOCSTI, ptr}, eperm},
		{"TIOCLINUX", "ioctl", []uint64{0, unix.TIOCLINUX, ptr}, eperm},
		{"FIOSETOWN", "ioctl", []uint64{5, 0x8901, ptr}, eperm},
		{"SIOCSPGRP", "ioctl", []uint64{5, 0x8902, ptr}, eperm},
		{"a high word that the kernel drops", "ioctl", []uint64{5, 0xff_0000_8901, ptr}, eperm},
		{"flags", "fcntl", []uint64{5, unix.F_SETFL, 0}, allow},
		{"a lock", "fcntl", []uint64{5, unix.F_OFD_SETLK, ptr}, allow},
		{"F_SETOWN", "fcntl", []uint64{5, unix.F_SETOWN, other}, eperm},
		{"F_SETOWN_EX", "fcntl", []uint64{5, 15, ptr}, eperm},
		{"F_SETSIG", "fcntl", []uint64{5, 10, 9}, eperm},
		{"F_SETLEASE", "fcntl", []uint64{5, unix.F_SETLEASE, 1}, eperm},
		{"F_SETDELEG", "fcntl", []uint64{5, 1040, ptr}, eperm},
		{"the open file", "utimensat", []uint64{5, null, ptr, 0}, allow},
		{"a name", "utimensat", []uint64{5, ptr, ptr, 0}, eperm},
		{"a name at a round address", "utimensat", []uint64{5, high, ptr, 0}, eperm},
		{"a thread", "clone", []uint64{unix.CLONE_VM | unix.CLONE_FS | unix.CLONE_FILES | unix.CLONE_SIGHAND | unix.CLONE_THREAD}, allow},
		{"a process with its handle", "clone", []uint64{unix.CLONE_VFORK | unix.CLONE_VM | unix.CLONE_PIDFD | 17}, allow},
		{"users", "clone", []uint64{unix.CLONE_NEWUSER | 17}, eperm},
		{"mounts", "clone", []uint64{unix.CLONE_NEWNS | 17}, eperm},
		{"processes", "clone", []uint64{unix.CLONE_NEWPID | 17}, eperm},
		{"network", "clone", []uint64{unix.CLONE_NEWNET | 17}, eperm},
		{"IPC", "clone", []uint64{unix.CLONE_NEWIPC | 17}, eperm},
		{"host name", "clone", []uint64{unix.CLONE_NEWUTS | 17}, eperm},
		{"cgroup", "clone", []uint64{unix.CLONE_NEWCGROUP | 17}, eperm},
	} {
		nr, ok := number(c.call)
		if !ok {
			t.Fatalf("no number for %s", c.call)
		}
		if v := verdict(t, prog, arch, nr, c.args...); v != c.want {
			t.Errorf("%s, %s: %#x, want %#x", c.call, c.what, v, c.want)
		}
	}
	for what, c := range map[string]struct{ arch, nr, want uint32 }{
		"read":                               {arch, unix.SYS_READ, allow},
		"fchmod":                             {arch, unix.SYS_FCHMOD, allow},
		"pidfd_send_signal":                  {arch, unix.SYS_PIDFD_SEND_SIGNAL, allow},
		"the last call that the list is for": {arch, 466, eperm},
		"a call that came after the list":    {arch, 469, enosys}, // file_setattr: a file's attributes by its name
		"another architecture":               {arch ^ 1, unix.SYS_READ, kill},
	} {
		if v := verdict(t, prog, c.arch, c.nr); v != c.want {
			t.Errorf("%s: %#x, want %#x", what, v, c.want)
		}
	}
	if runtime.GOARCH == "amd64" {
		if v := verdict(t, prog, arch, 0x40000000|unix.SYS_READ); v != kill {
			t.Errorf("x32: %#x", v)
		}
	}
	for _, p := range []int{0, -1} {
		if _, err := UnitFilter(p); err == nil {
			t.Errorf("a filter for process %d", p)
		}
	}
}
