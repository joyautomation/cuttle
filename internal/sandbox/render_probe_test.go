package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The probes that run inside the Render sandbox (see TestMain).

func renderProbe(args []string) int {
	switch args[0] {
	case "nested":
		// The rest of the arguments as root of a new user and network
		// namespace, with every capability there: what a page's process has
		// after a bug or two.
		c := exec.Command("/proc/self/exe", args[1:]...)
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		c.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWUSER | unix.CLONE_NEWNET,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}}
		if err := c.Run(); err != nil {
			fmt.Println("nested:", err)
			return 1
		}
		return 0
	case "doors":
		doors()
		return 0
	case "proc-sweep":
		return procSweep()
	case "exit":
		return 0
	case "try-write":
		for _, p := range args[1:] {
			err := os.WriteFile(p, []byte("1"), 0o644)
			var e syscall.Errno
			errors.As(err, &e)
			fmt.Printf("%s=%s\n", p, unix.ErrnoName(e))
		}
		return 0
	case "render-watch":
		return renderWatch(args[1:])
	case "mounts":
		b, _ := os.ReadFile("/proc/self/mountinfo")
		for l := range strings.Lines(string(b)) {
			fmt.Println(strings.Fields(l)[4])
		}
		return 0
	}
	return 2
}

// doors tries what the filter has a rule for, one line for each.
func doors() {
	runtime.LockOSThread()
	say := func(name string, e syscall.Errno) {
		s := "ok"
		if e != 0 {
			s = unix.ErrnoName(e)
		}
		fmt.Printf("%s=%s\n", name, s)
	}
	call := func(name string, nr uintptr, a ...uintptr) uintptr {
		var x [6]uintptr
		copy(x[:], a)
		r, _, e := unix.Syscall6(nr, x[0], x[1], x[2], x[3], x[4], x[5])
		say(name, e)
		return r
	}
	b, _ := os.ReadFile("/proc/self/status")
	for l := range strings.SplitSeq(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "CapEff:"); ok {
			fmt.Printf("caps=%v\n", strings.Trim(strings.TrimSpace(v), "0") != "")
		}
	}

	const high = 1 << 32 // the kernel reads an int: the bits above don't count
	none := ^uintptr(0)
	for _, n := range []uintptr{467, 500, 1000} { // the list's end, and well past it
		call(strconv.Itoa(int(n)), n, none, 0, none)
	}
	call("clone3", unix.SYS_CLONE3)
	for _, n := range []struct {
		name string
		flag uintptr
	}{{"mnt", unix.CLONE_NEWNS}, {"ipc", unix.CLONE_NEWIPC}, {"uts", unix.CLONE_NEWUTS}, {"cgroup", unix.CLONE_NEWCGROUP}, {"time", unix.CLONE_NEWTIME}, {"net", unix.CLONE_NEWNET}, {"pid", unix.CLONE_NEWPID}} {
		if n.name != "pid" { // the thread's children would go there
			call("unshare "+n.name, unix.SYS_UNSHARE, n.flag)
		}
		if n.name == "time" {
			continue
		}
		c := exec.Command("/proc/self/exe", "exit")
		c.SysProcAttr = &syscall.SysProcAttr{Cloneflags: n.flag}
		var e syscall.Errno
		if err := c.Run(); err != nil && !errors.As(err, &e) {
			fmt.Println("clone", n.name, err)
			continue
		}
		say("clone "+n.name, e)
	}
	call("unshare mnt high", unix.SYS_UNSHARE, unix.CLONE_NEWNS|high)

	socks := []struct {
		name         string
		fam, typ, pr uintptr
	}{{"unix", unix.AF_UNIX, unix.SOCK_STREAM, 0}, {"unix dgram", unix.AF_UNIX, unix.SOCK_DGRAM, 0},
		{"tcp", unix.AF_INET, unix.SOCK_STREAM | unix.SOCK_CLOEXEC | unix.SOCK_NONBLOCK, 0}, {"tcp 6", unix.AF_INET, unix.SOCK_STREAM, unix.IPPROTO_TCP},
		{"udp", unix.AF_INET, unix.SOCK_DGRAM, 0}, {"raw", unix.AF_INET, unix.SOCK_RAW, unix.IPPROTO_ICMP},
		{"sctp", unix.AF_INET, unix.SOCK_STREAM, unix.IPPROTO_SCTP}, {"mptcp", unix.AF_INET, unix.SOCK_STREAM, 262},
		{"smc", unix.AF_INET, unix.SOCK_STREAM, 256}, {"inet6", unix.AF_INET6, unix.SOCK_STREAM, 0},
		{"netlink", unix.AF_NETLINK, unix.SOCK_RAW, 0}, {"packet", unix.AF_PACKET, unix.SOCK_RAW, 0}, {"alg", unix.AF_ALG, unix.SOCK_SEQPACKET, 0},
		{"udp high", unix.AF_INET | high, unix.SOCK_DGRAM | high, 0}, {"mptcp high", unix.AF_INET, unix.SOCK_STREAM, 262 | high}, {"netlink high", unix.AF_NETLINK | high, unix.SOCK_RAW, 0}}
	for _, s := range socks {
		call("socket "+s.name, unix.SYS_SOCKET, s.fam, s.typ, s.pr)
	}
	for _, s := range []struct {
		name string
		fam  uintptr
	}{{"unix", unix.AF_UNIX}, {"inet", unix.AF_INET}, {"inet6", unix.AF_INET6}, {"netlink", unix.AF_NETLINK}, {"packet", unix.AF_PACKET}} {
		var fds [2]int32
		call("socketpair "+s.name, unix.SYS_SOCKETPAIR, s.fam, unix.SOCK_STREAM, 0, ptr(&fds[0]))
	}

	fd, _ := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0)
	s := uintptr(fd)
	var buf [256]byte
	copy(buf[:], "br0")
	for _, r := range []struct {
		name string
		req  uintptr
	}{{"0x8900", 0x8900}, {"SIOCGIFNAME", unix.SIOCGIFNAME}, {"SIOCGIFFLAGS", unix.SIOCGIFFLAGS}, {"SIOCBRADDBR", 0x89a0}, {"0x89ff", 0x89ff},
		{"SIOCGIFNAME high", unix.SIOCGIFNAME | high}, {"0x8a00", 0x8a00}, {"SIOCGIWNAME", 0x8b01}, {"0x8bff", 0x8bff}, {"0x8c00", 0x8c00}, {"FIONREAD", unix.TIOCINQ}} {
		call("ioctl "+r.name, unix.SYS_IOCTL, s, r.req, ptr(&buf[0]))
	}
	type opt struct {
		name     string
		lvl, opt uintptr
	}
	one := int32(1)
	for _, o := range []opt{
		{"SO_REUSEADDR", unix.SOL_SOCKET, unix.SO_REUSEADDR}, {"SO_KEEPALIVE", unix.SOL_SOCKET, unix.SO_KEEPALIVE}, {"SO_RCVBUF", unix.SOL_SOCKET, unix.SO_RCVBUF},
		{"TCP_NODELAY", unix.SOL_TCP, unix.TCP_NODELAY}, {"TCP_KEEPIDLE", unix.SOL_TCP, unix.TCP_KEEPIDLE}, {"TCP_KEEPINTVL", unix.SOL_TCP, unix.TCP_KEEPINTVL}, {"TCP_KEEPCNT", unix.SOL_TCP, unix.TCP_KEEPCNT},
		{"SO_MARK", unix.SOL_SOCKET, unix.SO_MARK}, {"SO_PRIORITY", unix.SOL_SOCKET, unix.SO_PRIORITY}, {"SO_ATTACH_FILTER", unix.SOL_SOCKET, unix.SO_ATTACH_FILTER}, {"SO_RCVBUFFORCE", unix.SOL_SOCKET, unix.SO_RCVBUFFORCE},
		{"IP_TRANSPARENT", unix.SOL_IP, unix.IP_TRANSPARENT}, {"IP_XFRM_POLICY", unix.SOL_IP, unix.IP_XFRM_POLICY}, {"iptables", unix.SOL_IP, 64},
		{"TCP_REPAIR", unix.SOL_TCP, unix.TCP_REPAIR}, {"TCP_ULP", unix.SOL_TCP, unix.TCP_ULP}, {"TCP_MD5SIG", unix.SOL_TCP, unix.TCP_MD5SIG}, {"TCP_CORK", unix.SOL_TCP, unix.TCP_CORK},
		{"UDP_ENCAP", unix.SOL_UDP, unix.UDP_ENCAP}, {"TCP_CORK high", unix.SOL_TCP | high, unix.TCP_CORK | high}} {
		call("set "+o.name, unix.SYS_SETSOCKOPT, s, o.lvl, o.opt, ptr(&one), 4)
	}
	for _, o := range []opt{{"SO_ERROR", unix.SOL_SOCKET, unix.SO_ERROR}, {"SO_RCVBUF", unix.SOL_SOCKET, unix.SO_RCVBUF},
		{"SO_PEERCRED", unix.SOL_SOCKET, unix.SO_PEERCRED}, {"SO_TYPE", unix.SOL_SOCKET, unix.SO_TYPE}, {"iptables", unix.SOL_IP, 64}, {"IP_TTL", unix.SOL_IP, unix.IP_TTL},
		{"TCP_INFO", unix.SOL_TCP, unix.TCP_INFO}, {"TCP_CONGESTION", unix.SOL_TCP, unix.TCP_CONGESTION}, {"SO_TYPE high", unix.SOL_SOCKET | high, unix.SO_TYPE | high}} {
		n := int32(len(buf))
		call("get "+o.name, unix.SYS_GETSOCKOPT, s, o.lvl, o.opt, ptr(&buf[0]), ptr(&n))
	}
	say("mount", errno(unix.Mount("none", "/tmp", "tmpfs", 0, "")))
	say("umount", errno(unix.Unmount("/proc/sys", unix.MNT_DETACH)))
	call("open_tree", unix.SYS_OPEN_TREE, none, 0, none)
	call("setns", unix.SYS_SETNS, none, 0)
	say("chroot", errno(unix.Chroot("/tmp")))
}

func errno(err error) syscall.Errno {
	var e syscall.Errno
	errors.As(err, &e)
	return e
}

var errTooLong = errors.New("too long")

// readSome reads a file with a limit on size and time.
func readSome(p string) ([]byte, error) {
	type res struct {
		b   []byte
		err error
	}
	c := make(chan res, 1)
	go func() {
		fd, err := unix.Open(p, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if err != nil {
			c <- res{nil, err}
			return
		}
		f := os.NewFile(uintptr(fd), p)
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
		if len(b) > 1<<20 {
			err = errTooLong
		}
		c <- res{b, err}
	}()
	select {
	case r := <-c:
		return r.b, r.err
	case <-time.After(3 * time.Second):
		return nil, errTooLong
	}
}

// procSweep reads every file under /proc, however deep, and prints a line for
// each that holds the kernel's release ("release"), each that didn't end
// ("endless"), and each outside the processes' folders that isn't empty
// ("shown"). Links aren't followed: what they lead to in /proc is walked anyway.
func procSweep() int {
	var u unix.Utsname
	if err := unix.Uname(&u); err != nil {
		fmt.Println("uname:", err)
		return 1
	}
	release := []byte(unix.ByteSliceToString(u.Release[:]))
	files, read := 0, 0
	filepath.WalkDir("/proc", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		files++
		b, err := readSome(p)
		if err == nil {
			read++
		}
		parts := strings.Split(p, "/")
		_, notPID := strconv.Atoi(parts[2])
		if bytes.Contains(b, release) {
			fmt.Println("release", p)
		}
		if errors.Is(err, errTooLong) {
			fmt.Println("endless", parts[len(parts)-1])
		}
		if notPID != nil && len(b) > 0 {
			fmt.Println("shown", p)
		}
		return nil
	})
	fmt.Printf("swept %d files, %d read\n", files, read)
	return 0
}

// tellAddr is where renderWatch tells a page Chrome's DevTools port and path.
const tellAddr = "127.0.0.1:18099"

func tellDevTools(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	found, _ := filepath.Glob("/tmp/naut-render-*/DevToolsActivePort")
	for _, f := range found {
		b, _ := os.ReadFile(f)
		w.Write(b)
	}
}

// renderWatch is watchRender for the tests: it also tells a page the address of
// DevTools, and sweeps /proc while a page is open.
func renderWatch(argv []string) int {
	go http.ListenAndServe(tellAddr, http.HandlerFunc(tellDevTools))
	swept := make(chan int, 1)
	sweeping := false
	watchRender(argv, func() {
		sweeping = true
		go func() { swept <- procSweep() }()
	})
	if sweeping {
		<-swept
	}
	return 0 // a page with an error in it makes naut's 1
}

// watchRender runs a command and, while it runs, looks at every process that
// Chrome starts. At the end it prints a line for each kind, as the process was
// when last seen: Chrome puts its walls up after a process has started. One
// that lived for less than half a second is left out. onPage is called once,
// when a page is open.
func watchRender(argv []string, onPage func()) int {
	self := procOf("self")
	type seen struct {
		first time.Time
		procInfo
	}
	procs := map[string]*seen{}
	c := exec.Command(argv[0], argv[1:]...)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	if err := c.Start(); err != nil {
		fmt.Println(err)
		return 1
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	lines := map[string]bool{}
	for {
		ents, _ := os.ReadDir("/proc")
		for _, e := range ents {
			if _, err := strconv.Atoi(e.Name()); err != nil {
				continue
			}
			p := procOf(e.Name())
			if p.kind == "" {
				continue
			}
			s := procs[e.Name()]
			if s == nil {
				s = &seen{first: time.Now()}
				procs[e.Name()] = s
			}
			if s.kind != p.kind { // the zygote's children start as zygotes
				s.first = time.Now()
			}
			s.procInfo = p
			if time.Since(s.first) > 500*time.Millisecond {
				if p.kind == "renderer" && onPage != nil {
					onPage()
					onPage = nil
				}
			}
		}
		select {
		case <-done:
			for _, p := range procs {
				if time.Since(p.first) < 500*time.Millisecond {
					continue
				}
				lines[fmt.Sprintf("kind=%s user=%s pid=%s net=%s root=%s filters=%+d nnp=%s caps=%s oom=%s", p.kind, rel(p.user, self.user), rel(p.pid, self.pid),
					rel(p.net, self.net), p.root, p.filters-self.filters, p.nnp, p.caps, p.oom)] = true
			}
			for _, l := range slices.Sorted(maps.Keys(lines)) {
				fmt.Println(l)
			}
			return 0
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func rel(a, b string) string {
	if a == b {
		return "naut's"
	}
	if a == "" {
		return "?"
	}
	return "own"
}

type procInfo struct {
	kind                 string
	user, pid, net, root string
	nnp, oom, caps       string
	filters              int
}

func procOf(id string) (p procInfo) {
	dir := "/proc/" + id
	cl, _ := os.ReadFile(dir + "/cmdline")
	args := strings.FieldsFunc(string(cl), func(r rune) bool { return r == 0 || r == ' ' })
	if len(args) > 0 && strings.HasSuffix(args[0], "chrome-headless-shell") {
		p.kind = "browser"
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, "--type="); ok {
				p.kind = v
			}
		}
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, "--utility-sub-type="); ok {
				p.kind = v
			}
			if a == "--no-zygote-sandbox" {
				p.kind += "-unsandboxed"
			}
		}
	}
	ns := func(n string) string { l, _ := os.Readlink(dir + "/ns/" + n); return l }
	p.user, p.pid, p.net = ns("user"), ns("pid"), ns("net")
	p.root = "?"
	if ents, err := os.ReadDir(dir + "/root/"); err == nil && len(ents) > 0 {
		p.root = "naut's"
	} else if l, _ := os.Readlink(dir + "/root"); err == nil || errors.Is(err, unix.ESRCH) && strings.HasSuffix(l, "/fdinfo") {
		// Chrome's chroot is the folder of a process that has ended.
		p.root = "empty"
	}
	oom, _ := os.ReadFile(dir + "/oom_score_adj")
	p.oom = strings.TrimSpace(string(oom))
	st, _ := os.ReadFile(dir + "/status")
	for l := range strings.SplitSeq(string(st), "\n") {
		k, v, _ := strings.Cut(l, ":")
		v = strings.TrimSpace(v)
		switch k {
		case "Seccomp_filters":
			p.filters, _ = strconv.Atoi(v)
		case "NoNewPrivs":
			p.nnp = v
		case "CapEff":
			if p.caps = strings.TrimLeft(v, "0"); p.caps == "" {
				p.caps = "none"
			}
		}
	}
	return p
}

func ptr[T any](p *T) uintptr { return uintptr(unsafe.Pointer(p)) }
