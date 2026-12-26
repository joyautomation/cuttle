package sandbox

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"slices"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The seccomp filter every profile gets, on top of bubblewrap's
// namespaces and the dropped capabilities. It is a denylist modelled on
// flatpak's: calls that reach kernel attack surface or other processes and
// that no agent, naut check or naut run needs. A denied call fails with
// EPERM (ENOSYS for io_uring, so runtimes fall back to epoll). Three calls
// are checked by argument: ioctl refuses TIOCSTI and TIOCLINUX, socket
// opens only the profile's address families, and prlimit64 works only on
// the caller itself (pid 0). Otherwise a sandboxed process could lower
// another's core limit from the helper's 1 to 0, and with a piped
// core_pattern the kernel would hand that process's core, a setup-token in
// it, to the handler. Nor may a
// process change its own core limit: the helper adds coreLockProgram,
// below, once it has set the limit. A call from
// any other architecture (the 32-bit ABIs, x32) kills the process: the
// numbers below would not mean the same calls there.
//
// The program is classic BPF, built here because the host has no
// libseccomp; bwrap loads it from a file descriptor (--seccomp).

// deniedCommon is denied in every profile. Names are the x/sys/unix
// SYS_ constants for the build's architecture (see seccomp_<arch>.go).
var deniedCommon = []string{
	"ptrace", "process_vm_readv", "process_vm_writev", "pidfd_getfd",
	"kexec_load", "kexec_file_load", "init_module", "finit_module", "delete_module",
	"bpf", "perf_event_open", "userfaultfd", "fanotify_init",
	"keyctl", "add_key", "request_key",
	"open_by_handle_at", "name_to_handle_at",
	"mount", "umount2", "pivot_root", "chroot", "move_mount", "open_tree", "fsopen", "fsconfig", "fsmount", "fspick", "mount_setattr", "open_tree_attr",
	"swapon", "swapoff", "reboot", "acct", "quotactl", "quotactl_fd", "syslog",
	"settimeofday", "clock_settime", "clock_adjtime", "adjtimex",
	"sethostname", "setdomainname", "vhangup",
	"setns", "personality",
	"iopl", "ioperm", "uselib", "lookup_dcookie", "nfsservctl", "_sysctl",
}

// deniedENOSYS fail with ENOSYS rather than EPERM.
var deniedENOSYS = []string{"io_uring_setup", "io_uring_enter", "io_uring_register"}

// The calls that a rule of the filters looks at, by name. Each filter takes
// its numbers from these, and the table test asks every one of them for a
// number on each architecture, so a call added here can't be left without one.
var (
	// argCalls are checked by their arguments in every profile; the order is
	// the one seccompProgram reads them in (ioctl, socket, prlimit64).
	argCalls = []string{"ioctl", "socket", "prlimit64"}
	// renderCalls' rules, besides clone3, which Render refuses outright.
	renderRuleCalls = []string{"clone", "unshare", "socketpair", "setsockopt", "getsockopt"}
	renderClone3    = "clone3"
	// coreLockCalls are the calls that can set the core limit (setrlimit, prlimit64).
	coreLockCalls = []string{"setrlimit", "prlimit64"}
)

// socketFamilies are the address families socket() may open, per
// profile; any other fails with EAFNOSUPPORT. The helper needs AF_UNIX and
// AF_INET for the forwards (Out dials a unix socket, In dials loopback);
// the agent's CLI and naut run use loopback TCP. The gate has no forward
// and no network: AF_UNIX only. Netlink, packet, vsock and the rest are
// kernel attack surface nothing here needs.
var socketFamilies = map[Profile][]uint32{
	Agent: {unix.AF_UNIX, unix.AF_INET, unix.AF_INET6},
	Twin:  {unix.AF_UNIX, unix.AF_INET, unix.AF_INET6},
	Gate:  {unix.AF_UNIX},
	// AF_INET too, but only as TCP: renderRules.
	Render: {unix.AF_UNIX},
}

// deniedIoctls fail with EPERM whatever the fd: TIOCSTI pushes input into
// a terminal, TIOCLINUX reaches the console.
var deniedIoctls = []uint32{unix.TIOCSTI, unix.TIOCLINUX}

// BPF opcodes (linux/filter.h).
const (
	bpfLdWAbs = 0x20 // BPF_LD|BPF_W|BPF_ABS
	bpfJeqK   = 0x15 // BPF_JMP|BPF_JEQ|BPF_K
	bpfJgeK   = 0x35 // BPF_JMP|BPF_JGE|BPF_K
	bpfRetK   = 0x06 // BPF_RET|BPF_K
	bpfJsetK  = 0x45 // BPF_JMP|BPF_JSET|BPF_K
	bpfAndK   = 0x54 // BPF_ALU|BPF_AND|BPF_K

	// struct seccomp_data offsets. An argument is 64 bits; the low word
	// (first, on the little-endian arches here) is all the kernel reads of
	// an int or unsigned int argument such as socket's domain or ioctl's
	// request.
	offNr      = 0
	offArch    = 4
	offArg0Low = 16
	offArg1Low = 24
)

type insn struct {
	code   uint16
	jt, jf uint8
	k      uint32
}

// bpfAsm builds a program whose jumps name labels; assemble turns them into
// the forward offsets classic BPF wants.
type bpfAsm struct {
	ins    []insn
	jt, jf []string // "" falls through
	at     map[string]int
}

func (a *bpfAsm) emit(in insn, jt, jf string) {
	a.ins = append(a.ins, in)
	a.jt = append(a.jt, jt)
	a.jf = append(a.jf, jf)
}
func (a *bpfAsm) label(l string)              { a.at[l] = len(a.ins) }
func (a *bpfAsm) ld(off uint32)               { a.emit(insn{code: bpfLdWAbs, k: off}, "", "") }
func (a *bpfAsm) jeq(k uint32, jt, jf string) { a.emit(insn{code: bpfJeqK, k: k}, jt, jf) }
func (a *bpfAsm) jge(k uint32, jt, jf string) { a.emit(insn{code: bpfJgeK, k: k}, jt, jf) }
func (a *bpfAsm) jset(k uint32, jt, jf string) {
	a.emit(insn{code: bpfJsetK, k: k}, jt, jf)
}
func (a *bpfAsm) and(k uint32) { a.emit(insn{code: bpfAndK, k: k}, "", "") }
func (a *bpfAsm) ret(k uint32) { a.emit(insn{code: bpfRetK, k: k}, "", "") }

func (a *bpfAsm) assemble() ([]insn, error) {
	out := append([]insn(nil), a.ins...)
	for i := range out {
		for _, j := range []struct {
			l   string
			off *uint8
		}{{a.jt[i], &out[i].jt}, {a.jf[i], &out[i].jf}} {
			if j.l == "" {
				continue
			}
			t, ok := a.at[j.l]
			d := t - (i + 1)
			if !ok || d < 0 || d > 255 {
				return nil, fmt.Errorf("sandbox: seccomp jump to %q from %d", j.l, i)
			}
			*j.off = uint8(d)
		}
	}
	return out, nil
}

// syscallNumbers maps names to this architecture's numbers. A name missing
// from sysnum is an error unless sysAbsent says the architecture has no
// such call.
func syscallNumbers(names []string) ([]uint32, error) {
	var nrs []uint32
	for _, n := range names {
		nr, ok := sysnum[n]
		if !ok {
			if slices.Contains(sysAbsent, n) {
				continue
			}
			return nil, fmt.Errorf("sandbox: seccomp: no syscall number for %s on %s", n, runtime.GOARCH)
		}
		nrs = append(nrs, nr)
	}
	return nrs, nil
}

// seccompProgram returns the profile's filter as the bytes of a struct
// sock_filter array, in host byte order, for bwrap --seccomp.
func seccompProgram(profile Profile) ([]byte, error) {
	arch, ok := auditArch[runtime.GOARCH]
	if !ok {
		return nil, fmt.Errorf("sandbox: no seccomp filter for %s", runtime.GOARCH)
	}
	families, ok := socketFamilies[profile]
	if !ok {
		return nil, fmt.Errorf("sandbox: no seccomp filter for profile %q", profile)
	}
	render := profile == Render
	denied := deniedCommon
	if render {
		// Chrome's own sandbox needs it.
		denied = slices.DeleteFunc(slices.Clone(denied), func(n string) bool { return n == "chroot" })
	}
	eperm, err := syscallNumbers(denied)
	if err != nil {
		return nil, err
	}
	enosys, err := syscallNumbers(deniedENOSYS)
	if err != nil {
		return nil, err
	}
	special, err := syscallNumbers(argCalls)
	if err != nil {
		return nil, err
	}

	a := &bpfAsm{at: map[string]int{}}
	a.ld(offArch)
	a.jeq(arch, "", "kill")
	a.ld(offNr)
	if runtime.GOARCH == "amd64" {
		a.jge(0x40000000, "kill", "") // __X32_SYSCALL_BIT
	}
	a.jeq(special[0], "ioctl", "")
	a.jeq(special[1], "socket", "")
	a.jeq(special[2], "prlimit", "")
	if render {
		if err := a.renderCalls(); err != nil {
			return nil, err
		}
	}
	for _, nr := range eperm {
		a.jeq(nr, "eperm", "")
	}
	for _, nr := range enosys {
		a.jeq(nr, "enosys", "")
	}
	a.ret(unix.SECCOMP_RET_ALLOW)

	// ioctl: the request is args[1]. (Loading it replaces the syscall
	// number, so each argument check ends in its own returns.)
	a.label("ioctl")
	a.ld(offArg1Low)
	for _, req := range deniedIoctls {
		a.jeq(req, "eperm", "")
	}
	if render {
		a.jge(siocFirst, "", "allow")
		a.jge(siocEnd, "allow", "eperm")
	}
	a.ret(unix.SECCOMP_RET_ALLOW)

	// socket: the domain is args[0].
	a.label("socket")
	a.ld(offArg0Low)
	for _, f := range families {
		a.jeq(f, "allow", "")
	}
	if render {
		a.jeq(unix.AF_INET, "inet", "")
	}
	a.ret(unix.SECCOMP_RET_ERRNO | uint32(unix.EAFNOSUPPORT))
	if render {
		a.renderArgs()
	}

	// prlimit64: the pid is args[0], a pid_t (the kernel reads its low
	// word). 0 is the caller.
	a.label("prlimit")
	a.ld(offArg0Low)
	a.jeq(0, "allow", "eperm")

	a.label("allow")
	a.ret(unix.SECCOMP_RET_ALLOW)
	a.label("eperm")
	a.ret(unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM))
	a.label("enosys")
	a.ret(unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS))
	a.label("kill")
	a.ret(unix.SECCOMP_RET_KILL_PROCESS)

	p, err := a.assemble()
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(p)*8)
	for _, in := range p {
		var b [8]byte
		binary.NativeEndian.PutUint16(b[0:], in.code)
		b[2], b[3] = in.jt, in.jf
		binary.NativeEndian.PutUint32(b[4:], in.k)
		out = append(out, b[:]...)
	}
	return out, nil
}

// The Render profile's rules, beside the denylist. Chrome's own sandbox needs
// nested user namespaces, and in one a process has every capability over the
// network namespace it makes along: the rules close what that opens in the
// kernel. The socket options are an allowlist, taken from a logged render, so
// an option nobody thought of is refused.
const (
	// renderCeiling is the first call number the denylist was not written
	// for: from there on the kernel looks as if it had no such call.
	// (New numbers are the same on every architecture.)
	renderCeiling = 467
	// The kernel's range of socket ioctls: addresses, names, bridges, and
	// at the end the wireless ones.
	siocFirst, siocEnd = 0x8900, 0x8c00
	// The namespaces a process may not make: all but user, PID and network.
	// CLONE_NEWTIME counts for unshare only: in clone's flags that bit is
	// part of the exit signal.
	deniedNamespaces = unix.CLONE_NEWNS | unix.CLONE_NEWIPC | unix.CLONE_NEWUTS | unix.CLONE_NEWCGROUP
	// The kernel's SOCK_TYPE_MASK: the rest of socket's type are flags.
	sockTypeMask = 0xf
)

var (
	renderSetSock = []uint32{unix.SO_REUSEADDR, unix.SO_KEEPALIVE, unix.SO_RCVBUF, unix.SO_PASSCRED}
	renderSetTCP  = []uint32{unix.TCP_NODELAY, unix.TCP_KEEPIDLE, unix.TCP_KEEPINTVL, unix.TCP_KEEPCNT}
	renderGetSock = []uint32{unix.SO_ERROR, unix.SO_RCVBUF}
)

// renderCalls sends the calls that Render has rules for to them. The syscall
// number is loaded.
func (a *bpfAsm) renderCalls() error {
	names := renderRuleCalls
	nrs, err := syscallNumbers(append(slices.Clone(names), renderClone3))
	if err != nil {
		return err
	}
	a.jge(renderCeiling, "enosys", "")
	for i, n := range names {
		a.jeq(nrs[i], n, "")
	}
	// Its flags are behind a pointer, which a filter can't follow. The C
	// library falls back to clone.
	a.jeq(nrs[len(names)], "enosys", "")
	return nil
}

// renderArgs are the argument checks. Every argument here is an int to the
// kernel, but for the flags of clone and unshare: clone reads the low word,
// and unshare refuses a flag it doesn't know.
func (a *bpfAsm) renderArgs() {
	allowOnly := func(ks []uint32) {
		for _, k := range ks {
			a.jeq(k, "allow", "")
		}
		a.ret(unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM))
	}
	a.label("inet") // socket(AF_INET, type, protocol)
	a.ld(offArg1Low)
	a.and(sockTypeMask)
	a.jeq(unix.SOCK_STREAM, "", "eperm")
	a.ld(offArg2Low)
	allowOnly([]uint32{0, unix.IPPROTO_TCP})

	a.label("socketpair")
	a.ld(offArg0Low)
	a.jeq(unix.AF_UNIX, "allow", "")
	a.ret(unix.SECCOMP_RET_ERRNO | uint32(unix.EAFNOSUPPORT))

	a.label("clone")
	a.ld(offArg0Low)
	a.jset(deniedNamespaces, "eperm", "allow")
	a.label("unshare")
	a.ld(offArg0Low)
	a.jset(deniedNamespaces|unix.CLONE_NEWTIME, "eperm", "allow")

	a.label("setsockopt") // (fd, level, option, ...)
	a.ld(offArg1Low)
	a.jeq(unix.SOL_TCP, "settcp", "")
	a.jeq(unix.SOL_SOCKET, "", "eperm")
	a.ld(offArg2Low)
	allowOnly(renderSetSock)
	a.label("settcp")
	a.ld(offArg2Low)
	allowOnly(renderSetTCP)
	a.label("getsockopt")
	a.ld(offArg1Low)
	a.jeq(unix.SOL_SOCKET, "", "eperm")
	a.ld(offArg2Low)
	allowOnly(renderGetSock)
}

var auditArch = map[string]uint32{
	"amd64": unix.AUDIT_ARCH_X86_64,
	"arm64": unix.AUDIT_ARCH_AARCH64,
}

// More struct seccomp_data offsets, for the core lock's prlimit64 rule.
const (
	offArg2Low  = 32
	offArg2High = 36
)

// coreLockProgram is the second filter, the one the helper adds on top of
// bwrap's once it has set its own RLIMIT_CORE. It denies, with EPERM, every change of a
// core limit: setrlimit(RLIMIT_CORE, ...) and prlimit64(_, RLIMIT_CORE,
// new, _) with new not NULL. Reading the limit (prlimit64 with new NULL,
// getrlimit) still works. bwrap's own filter can't carry this rule: the
// helper runs under it and must set the limit first. Filters stack and are
// inherited, so from the helper's next instruction nothing in the sandbox
// can change a core limit, its own included (the CLI could otherwise
// lower its own to 0, where a piped core_pattern dumps).
func coreLockProgram() ([]unix.SockFilter, error) {
	arch, ok := auditArch[runtime.GOARCH]
	if !ok {
		return nil, fmt.Errorf("sandbox: no seccomp filter for %s", runtime.GOARCH)
	}
	nrs, err := syscallNumbers(coreLockCalls)
	if err != nil {
		return nil, err
	}
	a := &bpfAsm{at: map[string]int{}}
	a.ld(offArch)
	a.jeq(arch, "", "kill")
	a.ld(offNr)
	a.jeq(nrs[0], "setrlimit", "")
	a.jeq(nrs[1], "prlimit", "")
	a.ret(unix.SECCOMP_RET_ALLOW)

	// setrlimit(resource, rlim): the resource is args[0].
	a.label("setrlimit")
	a.ld(offArg0Low)
	a.jeq(unix.RLIMIT_CORE, "eperm", "allow")

	// prlimit64(pid, resource, new, old): the resource is args[1], new is
	// args[2], a pointer: NULL only when both its words are 0.
	a.label("prlimit")
	a.ld(offArg1Low)
	a.jeq(unix.RLIMIT_CORE, "", "allow")
	a.ld(offArg2Low)
	a.jeq(0, "", "eperm")
	a.ld(offArg2High)
	a.jeq(0, "allow", "eperm")

	a.label("allow")
	a.ret(unix.SECCOMP_RET_ALLOW)
	a.label("eperm")
	a.ret(unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM))
	a.label("kill")
	a.ret(unix.SECCOMP_RET_KILL_PROCESS)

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

// lockCoreLimit loads coreLockProgram on every thread of the calling
// process (TSYNC: the helper is a Go program, and a child inherits the
// filter of whichever thread forks it). bwrap has set no_new_privs, which
// an unprivileged filter needs.
func lockCoreLimit() error {
	prog, err := coreLockProgram()
	if err != nil {
		return err
	}
	fp := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	r, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&fp)))
	runtime.KeepAlive(prog)
	if errno != 0 {
		return fmt.Errorf("sandbox: the core lock filter: %w", errno)
	}
	if r != 0 {
		return fmt.Errorf("sandbox: the core lock filter: thread %d couldn't be synchronised", r)
	}
	return nil
}
