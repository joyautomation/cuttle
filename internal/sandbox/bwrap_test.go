package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The test binary doubles as a probe run inside the sandbox: the Runner
// binds it as the tool "probe", and with CUTTLE_SBX_PROBE set it does one
// hostile thing and reports.
func TestMain(m *testing.M) {
	if os.Getenv("CUTTLE_SBX_PROBE") == "1" {
		os.Exit(probe(os.Args[1:]))
	}
	if os.Getenv("CUTTLE_SBX_PARENT") == "1" {
		os.Exit(parentMain(os.Args[1:]))
	}
	if os.Getenv(starterEnv) != "" {
		os.Exit(starterMain(os.Args[1], os.Args[2]))
	}
	os.Exit(m.Run())
}

func probe(args []string) int {
	switch args[0] {
	case "syscalls":
		// Each must fail.
		try := func(name string, err error) {
			fmt.Printf("%s=%v\n", name, err)
		}
		_, _, e := unix.Syscall(unix.SYS_PTRACE, unix.PTRACE_TRACEME, 0, 0)
		try("ptrace", errnoOrNil(e))
		_, _, e = unix.Syscall6(unix.SYS_KEYCTL, 0, 0, 0, 0, 0, 0)
		try("keyctl", errnoOrNil(e))
		_, _, e = unix.Syscall(unix.SYS_BPF, 0, 0, 0)
		try("bpf", errnoOrNil(e))
		_, _, e = unix.Syscall(unix.SYS_IO_URING_SETUP, 1, 0, 0)
		try("io_uring_setup", errnoOrNil(e))
		try("mount", unix.Mount("none", "/tmp", "tmpfs", 0, ""))
		try("unshare_user", unix.Unshare(unix.CLONE_NEWUSER))
		try("unshare_net", unix.Unshare(unix.CLONE_NEWNET))
		try("chroot", unix.Chroot("/tmp"))
		return 0
	case "environ":
		b, err := os.ReadFile("/proc/self/environ")
		if err != nil {
			fmt.Println("err", err)
			return 1
		}
		os.Stdout.Write(bytes.ReplaceAll(b, []byte{0}, []byte{'\n'}))
		return 0
	case "read":
		b, err := os.ReadFile(args[1])
		if err != nil {
			fmt.Println("err", err)
			return 1
		}
		os.Stdout.Write(b)
		return 0
	case "write":
		err := os.WriteFile(args[1], []byte("x"), 0o644)
		fmt.Println("write", err)
		if err != nil {
			return 1
		}
		return 0
	case "dial":
		c, err := net.DialTimeout("tcp", args[1], 2*time.Second)
		if err != nil {
			fmt.Println("dial", err)
			return 1
		}
		c.Close()
		fmt.Println("dial ok")
		return 0
	case "get":
		resp, err := http.Get(args[1])
		if err != nil {
			fmt.Println("get", err)
			return 1
		}
		b, _ := io.ReadAll(resp.Body)
		fmt.Printf("get %d %s\n", resp.StatusCode, b)
		return 0
	case "serve":
		l, err := net.Listen("tcp", args[1])
		if err != nil {
			fmt.Println("listen", err)
			return 1
		}
		fmt.Println("serving")
		http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "inside "+r.URL.Path)
		}))
		return 0
	case "fill", "fill-unlinked":
		// At most 32 MiB, then exit 0: with a cap removed, a test fails
		// instead of filling the host's disk or memory.
		f, err := os.Create(args[1])
		if err != nil {
			fmt.Println("create", err)
			return 1
		}
		if args[0] == "fill-unlinked" {
			// Only the open file keeps it: no walk of the tree can see it.
			os.Remove(args[1])
		}
		buf := make([]byte, 1<<20)
		for i := 0; i < 32; i++ {
			if _, err := f.Write(buf); err != nil {
				fmt.Println("fill", err)
				return 1
			}
			f.Sync()
			time.Sleep(20 * time.Millisecond)
		}
		fmt.Println("filled 32 MiB")
		time.Sleep(time.Second) // give the watchdog its look
		return 0
	case "eat":
		var keep [][]byte
		for {
			b := make([]byte, 16<<20)
			for i := range b {
				b[i] = 1
			}
			keep = append(keep, b)
		}
	case "denied-calls":
		// Arguments that fail with something other than EPERM when the call
		// gets past the filter: unknown flags, and an fd that isn't open.
		none := ^uintptr(0)
		_, _, e := unix.Syscall6(unix.SYS_OPEN_TREE_ATTR, none, 0, none, 0, 0, 0)
		fmt.Printf("open_tree_attr=%v\n", errnoOrNil(e))
		_, _, e = unix.Syscall6(unix.SYS_QUOTACTL_FD, none, 0, 0, 0, 0, 0)
		fmt.Printf("quotactl_fd=%v\n", errnoOrNil(e))
		return 0
	case "nested", "doors", "proc-sweep", "exit", "try-write", "render-watch", "mounts":
		return renderProbe(args)
	case "ioctls":
		f, err := os.Open("/dev/null")
		if err != nil {
			fmt.Println("err", err)
			return 1
		}
		for _, r := range []struct {
			name string
			req  uint
		}{{"TIOCSTI", unix.TIOCSTI}, {"TIOCLINUX", unix.TIOCLINUX}, {"TCGETS", unix.TCGETS}} {
			c := byte('x')
			_, _, e := unix.Syscall(unix.SYS_IOCTL, f.Fd(), uintptr(r.req), uintptr(unsafe.Pointer(&c)))
			fmt.Printf("%s=%v\n", r.name, errnoOrNil(e))
		}
		return 0
	case "sockets":
		for _, fam := range []struct {
			name string
			af   int
		}{{"unix", unix.AF_UNIX}, {"inet", unix.AF_INET}, {"inet6", unix.AF_INET6}, {"netlink", unix.AF_NETLINK}, {"packet", unix.AF_PACKET}} {
			typ := unix.SOCK_STREAM
			if fam.af == unix.AF_NETLINK || fam.af == unix.AF_PACKET {
				typ = unix.SOCK_RAW
			}
			fd, err := unix.Socket(fam.af, typ, 0)
			if err == nil {
				unix.Close(fd)
			}
			fmt.Printf("%s=%v\n", fam.name, err)
		}
		return 0
	case "parent-fds":
		// The helper is the probe's parent, and non-dumpable.
		_, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", os.Getppid()))
		fmt.Println("parent-fds", err)
		return 0
	case "session":
		sid, err := unix.Getsid(0)
		fmt.Println("sid", sid, err)
		return 0
	case "caps":
		b, _ := os.ReadFile("/proc/self/status")
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "Cap") {
				fmt.Println(l)
			}
		}
		return 0
	case "writable":
		// Every mount point the process can create a file in.
		b, err := os.ReadFile("/proc/self/mountinfo")
		if err != nil {
			fmt.Println("err", err)
			return 1
		}
		seen := map[string]bool{}
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			mp := strings.Fields(l)[4]
			if seen[mp] {
				continue
			}
			seen[mp] = true
			if fi, err := os.Stat(mp); err != nil || !fi.IsDir() {
				continue
			}
			if f, err := os.CreateTemp(mp, ".w"); err == nil {
				f.Close()
				os.Remove(f.Name())
				fmt.Println("writable", mp)
			}
		}
		return 0
	case "token-holder", "token-holder-undrained", "token-holder-inherit", "token-holder-core0":
		return tokenHolder(args[0], args[1])
	case "core-holder":
		return coreHolder()
	case "core-parent":
		return coreParent(args[1])
	case "core-limits":
		return coreLimits()
	case "nondumpable":
		return nondumpable(args[1], args[2])
	case "apport-socket":
		return apportSocket()
	case "fds":
		ents, _ := os.ReadDir("/proc/self/fd")
		for _, e := range ents {
			t, _ := os.Readlink("/proc/self/fd/" + e.Name())
			fmt.Println(e.Name(), t)
		}
		return 0
	}
	return 2
}

func errnoOrNil(e syscall.Errno) error {
	if e == 0 {
		return nil
	}
	return e
}

var bwrapOK struct {
	once sync.Once
	err  error
}

// needBwrap skips when bubblewrap can't run here, except in CI, where the
// sandbox tests must run.
func needBwrap(t *testing.T) {
	t.Helper()
	bwrapOK.once.Do(func() {
		bw, err := findBwrap()
		if err != nil {
			bwrapOK.err = err
			return
		}
		bwrapOK.err = exec.Command(bw, "--unshare-all", "--unshare-user", "--disable-userns", "--die-with-parent",
			"--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin", "--symlink", "usr/lib", "/lib",
			"--symlink", "usr/lib64", "/lib64", "--proc", "/proc", "--dev", "/dev", "/bin/true").Run()
	})
	if bwrapOK.err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("bubblewrap can't run in CI: %v", bwrapOK.err)
		}
		t.Skipf("bubblewrap can't run here: %v", bwrapOK.err)
	}
}

func haveUserSystemd() bool {
	return exec.Command("systemctl", "--user", "show-environment").Run() == nil
}

// tb is a test Runner: one root, the probe tool.
type tb struct {
	*Bwrap
	root string
}

func newTB(t *testing.T) tb {
	t.Helper()
	needBwrap(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return tb{testBwrap(root), root}
}

// testBwrap is the tests' Runner: in a scope where there is a systemd user
// manager (CI has one), else explicitly unscoped.
func testBwrap(root string) *Bwrap {
	self, _ := os.Executable()
	scoped := haveUserSystemd()
	return &Bwrap{Roots: []string{root}, Tools: map[string]string{"probe": self}, WatchEvery: 50 * time.Millisecond,
		Scope: scoped, UnscopedForTests: !scoped}
}

func (b tb) dir(t *testing.T, name string) string {
	t.Helper()
	d := filepath.Join(b.root, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

// run starts spec, waits, and returns the exit code, the error and the
// output.
func run(t *testing.T, r Runner, spec Spec) (int, error, string) {
	t.Helper()
	var out bytes.Buffer
	spec.Stdout, spec.Stderr = &out, &out
	if spec.Env == nil {
		spec.Env = map[string]string{}
	}
	spec.Env["CUTTLE_SBX_PROBE"] = "1"
	h, err := r.Start(context.Background(), spec)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	code, err := h.Wait()
	return code, err, out.String()
}

func probeArgv(a ...string) []string { return append([]string{ToolsDir + "/probe"}, a...) }

func TestBwrapEnvAndBinds(t *testing.T) {
	b := newTB(t)
	t.Setenv("CUTTLE_SECRET_TEST", "leak")
	tree, cdir := b.dir(t, "tree"), b.dir(t, "ctx")
	os.WriteFile(filepath.Join(cdir, "context.md"), []byte("ctx"), 0o600)
	var out bytes.Buffer
	h, err := b.Start(context.Background(), Spec{
		Profile:   Agent,
		Argv:      []string{"/bin/sh", "-c", `env | sort; pwd; id -un; cat /cuttle/context.md; echo; echo hi > made; echo no > /cuttle/x; touch /usr/x; touch /x; echo done`},
		Env:       map[string]string{"ROUND": "2"},
		ReadWrite: []Bind{{Src: tree, Dst: "/work"}},
		ReadOnly:  []Bind{{Src: cdir, Dst: "/cuttle"}},
		Dir:       "/work",
		Stdout:    &out,
		Stderr:    &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	if code, err := h.Wait(); code != 0 || err != nil {
		t.Fatalf("exit %d %v: %s", code, err, out.String())
	}
	s := out.String()
	if strings.Contains(s, "CUTTLE_SECRET_TEST") || strings.Contains(s, "XDG_RUNTIME_DIR") || strings.Contains(s, "DBUS") {
		t.Errorf("environment inherited:\n%s", s)
	}
	for _, want := range []string{"ROUND=2", "HOME=/home/sandbox", "PATH=/opt/cuttle/bin:/usr/bin:/bin", "\n/work\n", "sandbox\n", "ctx\n", "done"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(tree, "made")); string(b) != "hi\n" {
		t.Errorf("tree not writable")
	}
	if _, err := os.Stat(filepath.Join(cdir, "x")); err == nil {
		t.Errorf("wrote into a read-only bind")
	}
	if strings.Count(s, "Read-only file system") < 3 {
		t.Errorf("expected /cuttle, /usr and / to be read-only:\n%s", s)
	}
}

func TestBwrapBindRule(t *testing.T) {
	b := newTB(t)
	tree := b.dir(t, "tree")
	outside, _ := filepath.EvalSymlinks(t.TempDir())
	home, _ := os.UserHomeDir()
	home, _ = filepath.EvalSymlinks(home)
	link := filepath.Join(b.root, "link")
	os.Symlink(outside, link)
	gitDir := b.dir(t, "x/.git")
	os.MkdirAll(filepath.Join(outside, "sub"), 0o755)
	cases := map[string]Spec{
		"outside the roots":    {ReadOnly: []Bind{{Src: outside, Dst: "/x"}}},
		"home":                 {ReadOnly: []Bind{{Src: home, Dst: "/x"}}},
		"ssh":                  {ReadOnly: []Bind{{Src: filepath.Join(home, ".ssh"), Dst: "/x"}}},
		"/run":                 {ReadOnly: []Bind{{Src: "/run", Dst: "/x"}}},
		"/etc":                 {ReadOnly: []Bind{{Src: "/etc", Dst: "/x"}}},
		"the root itself":      {ReadOnly: []Bind{{Src: b.root, Dst: "/x"}}},
		"a symlink":            {ReadOnly: []Bind{{Src: link, Dst: "/x"}}},
		"a symlinked parent":   {ReadOnly: []Bind{{Src: filepath.Join(link, "sub"), Dst: "/x"}}},
		"a dst under a rw dst": {ReadWrite: []Bind{{Src: tree, Dst: "/work"}}, ReadOnly: []Bind{{Src: b.dir(t, "ctx"), Dst: "/work/ctx"}}},
		"a dst under a ro dst": {ReadOnly: []Bind{{Src: tree, Dst: "/a"}, {Src: b.dir(t, "ctx2"), Dst: "/a/b/c"}}},
		"a .git dir":           {ReadOnly: []Bind{{Src: gitDir, Dst: "/x"}}},
		"a tool read-write":    {ReadWrite: []Bind{{Src: b.Tools["probe"], Dst: "/x"}}},
		"a reserved dst":       {ReadOnly: []Bind{{Src: tree, Dst: "/usr/local"}}},
		"a relative dst":       {ReadOnly: []Bind{{Src: tree, Dst: "x"}}},
		"two binds at a dst":   {ReadOnly: []Bind{{Src: tree, Dst: "/x"}, {Src: tree, Dst: "/x"}}},
		"PATH":                 {Env: map[string]string{"PATH": "/x"}},
		"a relative argv[0]":   {Argv: []string{"sh"}},
		"an unknown profile":   {Profile: "root"},
		"a writable file":      {ReadWrite: []Bind{{Src: writeFile(t, b.root, "f"), Dst: "/x"}}},
		"socket in the root":   {Forwards: []Forward{{Dir: In, Port: 9, Socket: filepath.Join(tree, "s.sock")}}},
		"socket dir not 0700":  {Forwards: []Forward{{Dir: In, Port: 9, Socket: filepath.Join(mkdirMode(t, 0o755), "s.sock")}}},
	}
	for name, spec := range cases {
		if spec.Profile == "" {
			spec.Profile = Agent
		}
		if spec.Argv == nil {
			spec.Argv = []string{"/bin/true"}
		}
		if _, err := b.Start(context.Background(), spec); err == nil {
			t.Errorf("%s: started", name)
		}
	}
	// A tool bound read-only by its host path is accepted (the gate binds
	// naut this way).
	code, err, out := run(t, b, Spec{Profile: Gate, Argv: []string{"/cuttle-bin/probe", "read", "/proc/self/comm"},
		ReadOnly: []Bind{{Src: b.Tools["probe"], Dst: "/cuttle-bin/probe"}}})
	if code != 0 || err != nil {
		t.Fatalf("tool bind: %d %v %s", code, err, out)
	}
}

func TestBwrapCheck(t *testing.T) {
	b := newTB(t)
	if err := b.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := (&Bwrap{Bwrap: "/nonexistent/bwrap", UnscopedForTests: true}).Check(context.Background()); err == nil {
		t.Fatal("no bwrap passed the check")
	}
	// Without its scope a sandbox has no memory cap: refused unless a test
	// opts out by name.
	err := (&Bwrap{Roots: []string{b.root}}).Check(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Scope") {
		t.Fatalf("an unscoped Runner started: %v", err)
	}
}

func TestBwrapConfigRefusesRoots(t *testing.T) {
	needBwrap(t)
	home, _ := os.UserHomeDir()
	state := t.TempDir()
	for name, b := range map[string]*Bwrap{
		"home":            {Roots: []string{home}},
		"an ancestor":     {Roots: []string{"/home"}},
		"/":               {Roots: []string{"/"}},
		"the state dir":   {Roots: []string{state}, Refuse: []string{state}},
		"above the state": {Roots: []string{filepath.Dir(state)}, Refuse: []string{state}},
		"/run":            {Roots: []string{"/run/user"}},
	} {
		b.UnscopedForTests = true // so the root is what's refused
		if _, err := b.Start(context.Background(), Spec{Profile: Agent, Argv: []string{"/bin/true"}}); err == nil {
			t.Errorf("%s: accepted as a root", name)
		}
	}
}

func TestBwrapNoNetworkNoHostFiles(t *testing.T) {
	b := newTB(t)
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-host-secret")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	home, _ := os.UserHomeDir()
	for _, p := range []Profile{Agent, Gate, Twin} {
		if code, _, out := run(t, b, Spec{Profile: p, Argv: probeArgv("dial", l.Addr().String())}); code == 0 {
			t.Errorf("%s reached a host port: %s", p, out)
		}
		if code, _, out := run(t, b, Spec{Profile: p, Argv: probeArgv("dial", "1.1.1.1:443")}); code == 0 {
			t.Errorf("%s reached the internet: %s", p, out)
		}
		if _, _, out := run(t, b, Spec{Profile: p, Argv: probeArgv("environ")}); strings.Contains(out, "sk-ant") {
			t.Errorf("%s: the key is in /proc/self/environ:\n%s", p, out)
		}
		for _, f := range []string{filepath.Join(home, ".ssh/id_ed25519"), filepath.Join(home, ".config/bw-session"), "/run/user/1000/bus", "/etc/shadow", "/proc/1/environ"} {
			if code, _, out := run(t, b, Spec{Profile: p, Argv: probeArgv("read", f)}); code == 0 && f != "/proc/1/environ" {
				t.Errorf("%s read %s: %s", p, f, out)
			} else if f == "/proc/1/environ" && strings.Contains(out, "sk-ant") {
				t.Errorf("%s: pid 1's environ holds the key", p)
			}
		}
	}
}

func TestBwrapSeccompAndUserns(t *testing.T) {
	b := newTB(t)
	for _, p := range []Profile{Agent, Gate, Twin} {
		code, err, out := run(t, b, Spec{Profile: p, Argv: probeArgv("syscalls")})
		if code != 0 || err != nil {
			t.Fatalf("%s: %d %v %s", p, code, err, out)
		}
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			name, res, _ := strings.Cut(line, "=")
			if res == "<nil>" {
				t.Errorf("%s: %s succeeded", p, name)
			}
			if name == "io_uring_setup" && res != syscall.ENOSYS.Error() {
				t.Errorf("%s: io_uring_setup: %s, want ENOSYS", p, res)
			}
		}
	}
}

// The newer forms of mount_setattr and quotactl are denied like the old ones.
func TestBwrapDeniedCalls(t *testing.T) {
	b := newTB(t)
	for _, p := range []Profile{Agent, Gate, Twin} {
		code, err, out := run(t, b, Spec{Profile: p, Argv: probeArgv("denied-calls")})
		if code != 0 || err != nil {
			t.Fatalf("%s: %d %v %s", p, code, err, out)
		}
		for _, name := range []string{"open_tree_attr", "quotactl_fd"} {
			if want := name + "=" + syscall.EPERM.Error() + "\n"; !strings.Contains(out, want) {
				t.Errorf("%s: want %q in:\n%s", p, want, out)
			}
		}
	}
}

func TestBwrapFdsClosed(t *testing.T) {
	b := newTB(t)
	// An fd this process holds without close-on-exec (as a CI runner's
	// pipes are) passes through bwrap: the helper must not hand it on.
	fd, err := unix.Open("/etc/hostname", unix.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	sd := mkdirMode(t, 0o700)
	code, err, out := run(t, b, Spec{Profile: Twin, Argv: probeArgv("fds"),
		Forwards: []Forward{{Dir: In, Port: 18080, Socket: filepath.Join(sd, "t.sock")}}})
	if code != 0 || err != nil {
		t.Fatalf("%d %v %s", code, err, out)
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fd, target, _ := strings.Cut(line, " ")
		if target == "" { // the probe's own ReadDir, closed by now
			continue
		}
		if fd != "0" && fd != "1" && fd != "2" && !strings.HasPrefix(target, "/proc/") {
			t.Errorf("fd %s (%s) leaked into the sandboxed process:\n%s", fd, target, out)
		}
	}
}

func TestBwrapForwardIn(t *testing.T) {
	b := newTB(t)
	sd := mkdirMode(t, 0o700)
	sock := filepath.Join(sd, "t.sock")
	pr, pw := io.Pipe()
	h, err := b.Start(context.Background(), Spec{Profile: Twin, Argv: probeArgv("serve", "127.0.0.1:18080"),
		Env:      map[string]string{"CUTTLE_SBX_PROBE": "1"},
		Forwards: []Forward{{Dir: In, Port: 18080, Socket: sock}}, Stdout: pw, Stderr: pw})
	if err != nil {
		t.Fatal(err)
	}
	if err := isOurSocket(sock); err != nil {
		t.Fatalf("the socket isn't there when Start returns: %v", err)
	}
	line, _ := bufio.NewReader(pr).ReadString('\n')
	go io.Copy(io.Discard, pr)
	if line != "serving\n" {
		t.Fatalf("inside: %q", line)
	}
	c := http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return net.Dial("unix", sock)
	}}}
	resp, err := c.Get("http://twin/hello")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "inside /hello" {
		t.Fatalf("got %q", body)
	}
	h.Stop(time.Second)
	h.Wait()
	pw.Close()
	if _, err := os.Lstat(sock); err == nil {
		t.Errorf("the socket outlived the sandbox")
	}
}

func TestBwrapForwardOut(t *testing.T) {
	b := newTB(t)
	sd := mkdirMode(t, 0o700)
	sock := filepath.Join(sd, "m.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "outside "+r.URL.Path)
	}))
	code, err, out := run(t, b, Spec{Profile: Agent, Argv: probeArgv("get", "http://127.0.0.1:18443/v1/messages"),
		Forwards: []Forward{{Dir: Out, Port: 18443, Socket: sock}}})
	if code != 0 || err != nil || !strings.Contains(out, "get 200 outside /v1/messages") {
		t.Fatalf("%d %v %s", code, err, out)
	}
	// The socket's directory is not visible inside.
	if code, _, out := run(t, b, Spec{Profile: Agent, Argv: probeArgv("read", sock),
		Forwards: []Forward{{Dir: Out, Port: 18443, Socket: sock}}}); code == 0 {
		t.Errorf("the host socket path is visible inside: %s", out)
	}
}

// A planted symlink at a socket path
// is never dialed or bound.
func TestBwrapSocketSymlinkRefused(t *testing.T) {
	b := newTB(t)
	sd := mkdirMode(t, 0o700)
	other := filepath.Join(mkdirMode(t, 0o700), "real.sock")
	l, err := net.Listen("unix", other)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	link := filepath.Join(sd, "s.sock")
	os.Symlink(other, link)
	for _, dir := range []Direction{In, Out} {
		if _, err := b.Start(context.Background(), Spec{Profile: Agent, Argv: []string{"/bin/true"},
			Forwards: []Forward{{Dir: dir, Port: 18443, Socket: link}}}); err == nil {
			t.Errorf("%s: a symlink at the socket path was accepted", dir)
		}
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the planted symlink was touched")
	}
	// A symlinked socket dir is refused too.
	ld := filepath.Join(t.TempDir(), "ld")
	os.Symlink(sd, ld)
	if _, err := b.Start(context.Background(), Spec{Profile: Twin, Argv: []string{"/bin/true"},
		Forwards: []Forward{{Dir: In, Port: 18443, Socket: filepath.Join(ld, "x.sock")}}}); err == nil {
		t.Errorf("a symlinked socket dir was accepted")
	}
}

func TestBwrapStop(t *testing.T) {
	b := newTB(t)
	tree := b.dir(t, "tree")
	// The command traps SIGTERM: Stop's SIGTERM reaches it.
	var out lockedBuf
	h, err := b.Start(context.Background(), Spec{Profile: Agent,
		Argv:      []string{"/bin/sh", "-c", `trap 'echo term; exit 7' TERM; echo up; while :; do sleep 0.05; done`},
		ReadWrite: []Bind{{Src: tree, Dst: "/work"}}, Stdout: &out, Stderr: &out})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return strings.Contains(out.String(), "up") })
	h.Stop(5 * time.Second)
	if code, err := h.Wait(); code != 7 || err != nil {
		t.Errorf("exit %d %v: %s", code, err, out.String())
	}
	// It ignores SIGTERM and leaves a setsid'd grandchild writing to the
	// tree: after Stop, nothing is left writing.
	h, err = b.Start(context.Background(), Spec{Profile: Agent,
		Argv:      []string{"/bin/sh", "-c", `trap '' TERM; setsid sh -c 'trap "" TERM; while :; do date +%s%N > /work/beat; sleep 0.02; done' & while :; do sleep 0.05; done`},
		ReadWrite: []Bind{{Src: tree, Dst: "/work"}}, Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, err := os.Stat(filepath.Join(tree, "beat")); return err == nil })
	start := time.Now()
	h.Stop(300 * time.Millisecond)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Stop took %v", d)
	}
	b1, _ := os.ReadFile(filepath.Join(tree, "beat"))
	time.Sleep(300 * time.Millisecond)
	b2, _ := os.ReadFile(filepath.Join(tree, "beat"))
	if !bytes.Equal(b1, b2) {
		t.Errorf("a process survived Stop")
	}
}

func TestBwrapContextCancel(t *testing.T) {
	b := newTB(t)
	ctx, cancel := context.WithCancel(context.Background())
	h, err := b.Start(ctx, Spec{Profile: Gate, Argv: []string{"/bin/sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	done := make(chan struct{})
	go func() { h.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("cancel did not stop the sandbox")
	}
}

func TestBwrapExitCode(t *testing.T) {
	b := newTB(t)
	if code, err, out := run(t, b, Spec{Profile: Gate, Argv: []string{"/bin/sh", "-c", "exit 3"}}); code != 3 || err != nil {
		t.Errorf("%d %v %s", code, err, out)
	}
	if code, _, out := run(t, b, Spec{Profile: Gate, Argv: []string{"/bin/sh", "-c", "kill -9 $$"}}); code != 137 {
		t.Errorf("killed: %d %s", code, out)
	}
}

func TestBwrapDiskWatchdog(t *testing.T) {
	b := newTB(t)
	tree := b.dir(t, "tree")
	code, err, out := run(t, b, Spec{Profile: Agent, Argv: probeArgv("fill", "/work/big"),
		ReadWrite: []Bind{{Src: tree, Dst: "/work"}}, Limits: Limits{DiskBytes: 4 << 20}})
	if !errors.Is(err, ErrDiskCap) || code == 0 {
		t.Fatalf("%d %v %s", code, err, out)
	}
	// Too many files trips it too.
	code, err, out = run(t, b, Spec{Profile: Agent,
		Argv:      []string{"/bin/sh", "-c", `i=0; while :; do : > /work/f$i; i=$((i+1)); done`},
		ReadWrite: []Bind{{Src: tree, Dst: "/work"}}, Limits: Limits{DiskFiles: 200}})
	if !errors.Is(err, ErrDiskCap) {
		t.Fatalf("files: %d %v %s", code, err, out)
	}
}

func TestBwrapTmpCapped(t *testing.T) {
	b := newTB(t)
	code, _, out := run(t, b, Spec{Profile: Agent, Argv: probeArgv("fill", "/tmp/big"), Limits: Limits{TmpBytes: 4 << 20}})
	if code == 0 || !strings.Contains(out, "no space left") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestBwrapOOM(t *testing.T) {
	b := newTB(t)
	if !haveUserSystemd() {
		if os.Getenv("CI") != "" {
			t.Log("no systemd user manager in CI: scope limits untested here")
		}
		t.Skip("no systemd user manager")
	}
	b.Scope = true
	code, err, out := run(t, b, Spec{Profile: Agent, Argv: probeArgv("eat"), Limits: Limits{MemoryBytes: 64 << 20}})
	if !errors.Is(err, ErrOOM) {
		t.Fatalf("%d %v %s", code, err, out)
	}
	// A clean run in a scope reports nothing.
	if code, err, out := run(t, b, Spec{Profile: Agent, Argv: []string{"/bin/true"}}); code != 0 || err != nil {
		t.Fatalf("%d %v %s", code, err, out)
	}
}

// The gate on a symlinked .st, and a manifest naming a host path,
// read nothing outside the export.
func TestBwrapGateSymlinkAndAbsolutePaths(t *testing.T) {
	b := newTB(t)
	secretDir, _ := filepath.EvalSymlinks(t.TempDir())
	secret := filepath.Join(secretDir, "secret.txt")
	os.WriteFile(secret, []byte("SECRET"), 0o644)
	unit := b.dir(t, "export/units/x")
	os.Symlink(secret, filepath.Join(unit, "main.st"))
	os.WriteFile(filepath.Join(unit, "nautilus.yaml"), []byte("password-file: "+secret+"\n"), 0o644)
	for _, p := range []Profile{Gate, Twin} {
		for _, f := range []string{"/work/main.st", secret} {
			code, _, out := run(t, b, Spec{Profile: p, Argv: probeArgv("read", f), ReadOnly: []Bind{{Src: unit, Dst: "/work"}}, Dir: "/work"})
			if code == 0 || strings.Contains(out, "SECRET") {
				t.Errorf("%s read %s: %s", p, f, out)
			}
		}
	}
}

func writeFile(t *testing.T, dir, name string) string {
	p := filepath.Join(dir, name)
	os.WriteFile(p, []byte("x"), 0o644)
	return p
}

func mkdirMode(t *testing.T, mode os.FileMode) string {
	t.Helper()
	// Socket paths must stay short: a fresh dir under the temp root.
	d, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	os.Chmod(d, mode)
	d, _ = filepath.EvalSymlinks(d)
	return d
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// Real naut (CUTTLE_TEST_NAUT, or one on PATH) in the gate and twin profiles:
// naut check passes, and naut run answers through an In forward.
func TestBwrapNaut(t *testing.T) {
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		naut, _ = exec.LookPath("naut")
	}
	if naut == "" {
		skipOrFail(t, "CUTTLE_TEST_NAUT is not set and no naut is on PATH")
	}
	naut, err := filepath.EvalSymlinks(naut)
	if err != nil {
		t.Fatal(err)
	}
	b := newTB(t)
	b.Tools["naut"] = naut
	proj := b.dir(t, "proj")
	nc := exec.Command(naut, "new", "--template", "minimal", "u")
	nc.Dir = proj
	if out, err := nc.CombinedOutput(); err != nil {
		t.Fatalf("naut new: %v %s", err, out)
	}
	unit := filepath.Join(proj, "u")
	os.RemoveAll(filepath.Join(unit, ".git"))
	scratch := b.dir(t, "scratch")
	code, err, out := run(t, b, Spec{Profile: Gate, Argv: []string{ToolsDir + "/naut", "check", "."},
		ReadOnly: []Bind{{Src: unit, Dst: "/work"}}, ReadWrite: []Bind{{Src: scratch, Dst: "/scratch"}},
		Env: map[string]string{"HOME": "/scratch", "TMPDIR": "/scratch"}, Dir: "/work"})
	if code != 0 || err != nil {
		t.Fatalf("naut check: %d %v %s", code, err, out)
	}
	sd := mkdirMode(t, 0o700)
	sock := filepath.Join(sd, "t.sock")
	var log lockedBuf
	h, err := b.Start(context.Background(), Spec{Profile: Twin, Argv: []string{ToolsDir + "/naut", "run", "-m", "nautilus.yaml"},
		Env:       map[string]string{"NAUTILUS_ADDR": "127.0.0.1:18101"},
		ReadWrite: []Bind{{Src: unit, Dst: "/scratch"}}, Dir: "/scratch",
		Forwards: []Forward{{Dir: In, Port: 18101, Socket: sock}}, Stdout: &log, Stderr: &log})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { h.Stop(time.Second); h.Wait() }()
	c := http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return net.Dial("unix", sock)
	}}}
	var status int
	waitFor(t, func() bool {
		req, _ := http.NewRequest("GET", "http://127.0.0.1:18101/", nil)
		resp, err := c.Do(req)
		if err != nil {
			return false
		}
		resp.Body.Close()
		status = resp.StatusCode
		return true
	})
	if status != 200 {
		t.Fatalf("naut run: %d\n%s", status, log.String())
	}
}

// Subscription mode's Spec fields: Hosts lands in /etc/hosts;
// both fields are the agent profile's only, and a TokenPipe needs an Out
// forward.
func TestBwrapHostsAndTokenPipeRules(t *testing.T) {
	b := newTB(t)
	code, err, out := run(t, b, Spec{Profile: Agent, Argv: probeArgv("read", "/etc/hosts"), Hosts: []string{"api.anthropic.com"}})
	if code != 0 || err != nil || !strings.Contains(out, "127.0.0.1 api.anthropic.com\n") {
		t.Errorf("hosts: %d %v %s", code, err, out)
	}
	pr, pw, _ := os.Pipe()
	defer pr.Close()
	pw.Close()
	for name, spec := range map[string]Spec{
		"bad host":          {Profile: Agent, Argv: probeArgv("x"), Hosts: []string{"a b"}},
		"localhost":         {Profile: Agent, Argv: probeArgv("x"), Hosts: []string{"localhost"}},
		"hosts in the gate": {Profile: Gate, Argv: probeArgv("x"), Hosts: []string{"api.anthropic.com"}},
		"pipe in the gate":  {Profile: Gate, Argv: probeArgv("x"), TokenPipe: pr},
		"pipe, no forward":  {Profile: Agent, Argv: probeArgv("x"), TokenPipe: pr},
	} {
		if _, err := b.Start(context.Background(), spec); err == nil {
			t.Errorf("%s: started", name)
		}
	}
}

// The helper's own program under another name, as the agent's `cuttle` is: one more file on
// PATH, the same one that each sandbox has, and nothing else changes.
func TestTheHelperAsAToolAddsOneMount(t *testing.T) {
	b := newTB(t)
	tree := b.dir(t, "tree")
	look := func(b *Bwrap) (at map[string]string, rest string) {
		t.Helper()
		code, err, out := run(t, b, Spec{Profile: Agent, Dir: "/work", ReadWrite: []Bind{{Src: tree, Dst: "/work"}},
			Argv: []string{"/bin/sh", "-c", "cat /proc/self/mountinfo; echo; env | sort; ls -A / /tmp $HOME /.cuttle; ls -l /proc/self/fd | wc -l"}})
		if code != 0 || err != nil {
			t.Fatalf("%d %v %s", code, err, out)
		}
		// Each run has a folder of its own for its /etc files.
		out = regexp.MustCompile(`cuttle-sbx-\d+`).ReplaceAllString(out, "cuttle-sbx")
		mounts, rest, _ := strings.Cut(out, "\n\n")
		at = map[string]string{}
		for l := range strings.Lines(mounts) {
			f := strings.Fields(l)
			at[f[4]] = f[3] + " " + strings.Split(f[5], ",")[0]
		}
		return at, rest
	}
	was, envWas := look(b.Bwrap)
	tools := map[string]string{"cuttle": b.helper}
	for n, p := range b.Tools {
		tools[n] = p
	}
	now, envNow := look(&Bwrap{Tools: tools, Roots: b.Roots, Refuse: b.Refuse, Scope: b.Scope, UnscopedForTests: b.UnscopedForTests, Helper: b.Helper})
	const name = ToolsDir + "/cuttle"
	if now[name] == "" || now[name] != now[helperPath] || !strings.HasSuffix(now[name], " ro") {
		t.Errorf("%s shows %q, the helper %q", name, now[name], now[helperPath])
	}
	delete(now, name)
	if !maps.Equal(was, now) || envWas != envNow {
		t.Errorf("before:\n%v\n%s\nafter:\n%v\n%s", was, envWas, now, envNow)
	}
}
