package guest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A clean Linux guest's mounts, as /proc/self/mountinfo has them.
const cleanMounts = `22 1 254:1 / / rw,relatime shared:1 - ext4 /dev/vda1 rw,discard
23 22 0:21 / /proc rw,nosuid shared:12 - proc proc rw
24 22 0:22 / /sys rw,nosuid shared:7 - sysfs sysfs rw
25 22 0:5 / /dev rw,nosuid shared:2 - devtmpfs udev rw
26 22 0:24 / /run rw,nosuid - tmpfs tmpfs rw
`

// And the lines of its /proc/self/status that matter.
const cleanStatus = "Name:\tcuttle\nCapInh:\t0000000000000000\nCapPrm:\t0000000000000000\nCapEff:\t0000000000000000\n" +
	"CapBnd:\t000001ffffffffff\nCapAmb:\t0000000000000000\nNoNewPrivs:\t1\nSeccomp:\t0\n"

var testKinds = []Kind{
	{Name: "vm", VM: "apple", Types: []string{"ext4", "proc", "sysfs", "devtmpfs", "tmpfs", "fusectl", "fuse.x", "9p"},
		Paths: map[string][]Listed{"/mnt/config": {{Type: "iso9660"}}, "/usr/lib/shared": {{Type: "9p"}}, "/a b": {{Type: "9p"}},
			"/opt/ro": {{Type: "ext4"}}, "/binfmt": {{Type: "autofs", Writable: true}}, "/shared": {{Type: "virtiofs", Writable: true}}}},
	{Name: "empty", VM: "apple"},
}

// good is a host on which every check of kind "vm" passes. files are put under its root.
func good(t *testing.T, files map[string]string) *Host {
	t.Helper()
	root := t.TempDir()
	all := map[string]string{
		"proc/sys/kernel/osrelease": "6.8.0-49-generic\n",
		"proc/self/mountinfo":       cleanMounts,
		"proc/self/status":          cleanStatus,
	}
	for p, s := range files {
		all[p] = s
	}
	for p, s := range all {
		if s == "ABSENT" {
			continue
		}
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return &Host{
		Root: root, UID: 1001, GID: 1002, // not the same: a check that takes one for the other fails
		Groups: func() ([]int, error) { return []int{1002}, nil },
		VM:     func(context.Context) (string, error) { return "apple", nil },
		Account: func(_ context.Context, gid int) error {
			if gid != 1002 {
				return fmt.Errorf("asked about group %d", gid)
			}
			return nil
		},
		Dial:    func(string) error { return os.ErrNotExist },
		StateFS: func(string) (FS, error) { return FS{Magic: magicExt, MountID: 22, Size: 64 << 30}, nil },
		Now:     time.Now,
		kinds:   testKinds,
	}
}

func check(t *testing.T, h *Host, kind string) error {
	t.Helper()
	g, err := h.Declare(t.Context(), kind)
	if err != nil {
		return err
	}
	return g.Check(t.Context(), "/state")
}

// refused wants an error with each of the texts, on one line.
func refused(t *testing.T, what string, err error, texts ...string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: passed", what)
		return
	}
	if strings.Contains(err.Error(), "\n") {
		t.Errorf("%s: more than one line: %q", what, err)
	}
	for _, s := range texts {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("%s: %q doesn't say %q", what, err, s)
		}
	}
}

func TestGoodGuestPasses(t *testing.T) {
	if err := check(t, good(t, nil), "vm"); err != nil {
		t.Error(err)
	}
}

func TestDeclaredKindMustBeTheHosts(t *testing.T) {
	vm := func(s string, err error) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { return s, err }
	}
	for _, c := range []struct {
		what, kind string
		files      map[string]string
		vm         func(context.Context) (string, error)
		says       string
	}{
		{"no such kind", "docker", nil, vm("apple", nil), "docker"},
		{"no kind", "", nil, vm("apple", nil), "--guest"},
		{"vm on qemu", "vm", nil, vm("qemu", nil), "qemu"},
		{"vm on bare Linux", "vm", nil, vm("none", nil), "none"},
		{"vm, no answer", "vm", nil, vm("", errors.New("not found")), "not found"},
		{"vm in WSL", "vm", map[string]string{"run/WSL/1_interop": ""}, vm("apple", nil), "this is WSL"},
		{"vm, kernel unreadable", "vm", map[string]string{"proc/sys/kernel/osrelease": "ABSENT"}, vm("apple", nil), "osrelease"},
	} {
		h := good(t, c.files)
		h.VM = c.vm
		_, err := h.Declare(t.Context(), c.kind)
		refused(t, c.what, err, c.says)
	}
}

// Without --guest only one host is told apart. Everything else goes on as
// if this package weren't there, also where nothing can be read.
func TestUndeclared(t *testing.T) {
	for _, c := range []struct {
		what, kernel, vm string
		vmErr            error
		refuses          bool
	}{
		{what: "bare Linux", kernel: "6.8.0-49-generic", vm: "none"},
		{what: "a cloud VM on Hyper-V", kernel: "6.17.0-1010-azure", vm: "microsoft"},
		{what: "a cloud VM on KVM", kernel: "6.14.0-1018-aws", vm: "amazon"},
		{what: "qemu", kernel: "6.8.0-49-generic", vm: "qemu"},
		{what: "no systemd-detect-virt", kernel: "6.8.0-49-generic", vmErr: exec.ErrNotFound},
		{what: "nothing readable", kernel: "ABSENT", vmErr: exec.ErrNotFound},
		{what: "WSL2", kernel: "6.6.87.2-microsoft-standard-WSL2", vm: "microsoft"},
		{what: "a machine that could be a guest on Hyper-V", kernel: "6.8.0-163-generic", vm: "microsoft"},
		{what: "a Mac's VM", kernel: "6.8.0-49-generic", vm: "apple", refuses: true},
	} {
		h := good(t, map[string]string{"proc/sys/kernel/osrelease": c.kernel, "proc/self/mountinfo": "ABSENT", "proc/self/status": "ABSENT"})
		h.VM = func(context.Context) (string, error) { return c.vm, c.vmErr }
		h.kinds = Kinds
		err := h.Undeclared(t.Context())
		if (err != nil) != c.refuses {
			t.Errorf("%s: %v", c.what, err)
		}
		if c.refuses {
			refused(t, c.what, err, "this is a virtual machine on a Mac, and runners aren't ready for one")
			if strings.Contains(err.Error(), "--guest") {
				t.Errorf("%s: it names a flag that refuses too: %v", c.what, err)
			}
		}
	}
}

func TestMounts(t *testing.T) {
	add := func(l string) string { return cleanMounts + l + "\n" }
	for what, c := range map[string]struct{ text, says string }{
		"a Windows drive":               {add(`90 22 0:50 / /mnt/c rw,noatime - 9p C:\134 rw,dirsync`), `"/mnt/c"`},
		"a drive under another name":    {add(`90 22 0:50 / /home/x/c ro - 9p C:\134 ro`), `"/home/x/c"`},
		"a shared folder":               {add("90 22 0:50 / /Users/x rw - virtiofs mount0 rw"), "virtiofs"},
		"sshfs":                         {add("90 22 0:50 / /Users/x ro - fuse.sshfs :/Users/x ro"), "fuse.sshfs"},
		"fuse, wrongly listed":          {add("90 22 0:50 / /y rw - fuse.x x rw"), "fuse.x"},
		"a type nobody listed":          {add("90 22 0:50 / /data rw - zfs tank rw"), "zfs"},
		"a listed type under /mnt":      {add("90 22 0:50 / /mnt/wsl rw - tmpfs none rw"), `"/mnt/wsl"`},
		"/mnt itself":                   {add("90 22 0:50 / /mnt rw - tmpfs none rw"), `"/mnt"`},
		"a listed path, writable":       {add("90 22 0:50 / /mnt/config rw - iso9660 /dev/sr0 rw"), "/mnt/config"},
		"a listed path, half writable":  {add("90 22 0:50 / /usr/lib/shared rw - 9p x rw,ro_not"), "/usr/lib/shared"},
		"a listed path, another type":   {add("90 22 0:50 / /mnt/config ro - 9p x ro"), "/mnt/config"},
		"below a listed path":           {add("90 22 0:50 / /mnt/config/x ro - iso9660 /dev/sr0 ro"), "/mnt/config/x"},
		"an escaped path":               {add(`90 22 0:50 / /Users/a\040b rw - virtiofs m rw`), `"/Users/a b"`},
		"a line break in a path":        {add(`90 22 0:50 / /x\012y rw - virtiofs m rw`), `"/x\ny"`},
		"a listed path, a listed type":  {add("90 22 0:50 / /opt/ro ro - tmpfs none ro"), "/opt/ro"},
		"the same, writable":            {add("90 22 0:50 / /opt/ro rw - ext4 /dev/vdb rw"), "/opt/ro"},
		"a writable path, another type": {add("90 22 0:50 / /binfmt rw - tmpfs none rw"), "/binfmt"},
		"a share, listed as writable":   {add("90 22 0:50 / /shared rw - virtiofs m rw"), "/shared"},
		"stacked on a listed path":      {add("90 22 0:50 / /usr/lib/shared ro - 9p x ro\n91 90 0:51 / /usr/lib/shared rw - virtiofs m rw"), "/usr/lib/shared"},
		"a cut line":                    {add("90 22 0:50 / /data"), "mountinfo"},
		"a line cut in the middle":      {add("90 22 0:50 / /data - ext4 /dev/vda rw"), "mountinfo"},
		"a line cut at the end":         {add("90 22 0:50 / /data rw - ext4 /dev/vda"), "mountinfo"},
		"a blank at a path's end":       {add(`90 22 0:50 / /x\040 rw - virtiofs m rw`), `"/x "`},
		"no separator":                  {add("90 22 0:50 / /data rw shared:1 ext4 /dev/vda rw"), "mountinfo"},
		"a bad id":                      {add("x 22 0:50 / /data rw - ext4 /dev/vda rw"), "mountinfo"},
		"empty":                         {"", "mountinfo"},
		"absent":                        {"ABSENT", "can't read /proc/self/mountinfo"},
	} {
		refused(t, what, check(t, good(t, map[string]string{"proc/self/mountinfo": c.text}), "vm"), c.says)
	}
	for what, l := range map[string]string{
		"a listed path, read-only":         "90 22 0:50 / /mnt/config ro,nosuid shared:9 master:1 - iso9660 /dev/sr0 rw",
		"read-only as a whole":             "90 22 0:50 / /usr/lib/shared rw - 9p x ro,trans=fd",
		"a listed path with a blank in it": `90 22 0:50 / /a\040b ro - 9p x ro`,
		"the kernel's fuse control":        "90 22 0:50 / /sys/fs/fuse/connections rw - fusectl fusectl rw",
		"a path listed as writable":        "90 22 0:50 / /binfmt rw - autofs systemd-1 rw,fd=29,direct",
		"beside /mnt":                      "90 22 0:50 / /mntx rw - tmpfs none rw",
	} {
		if err := check(t, good(t, map[string]string{"proc/self/mountinfo": add(l)}), "vm"); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	// A kind whose list isn't written yet takes no guest at all.
	refused(t, "no list", check(t, good(t, nil), "empty"), `"/"`, "4 more")
}

// No list of types lets a folder of the host in, or a place where one appears
// at its first use.
func TestTypesThatNoListAllows(t *testing.T) {
	for _, fs := range []string{"9p", "drvfs", "virtiofs", "vboxsf", "prl_fs", "vmhgfs", "cifs", "smb3", "nfs", "nfs4",
		"fuse", "fuseblk", "fuse.sshfs", "autofs"} {
		h := good(t, map[string]string{"proc/self/mountinfo": cleanMounts + "90 22 0:50 / /x ro - " + fs + " m ro\n"})
		h.kinds = []Kind{{Name: "vm", VM: "apple", Types: append([]string{fs}, testKinds[0].Types...)}}
		refused(t, fs, check(t, h, "vm"), "("+fs+")")
	}
}

// The mounts of each kind are from a capture of a real guest, which its tests have.
func TestKinds(t *testing.T) {
	captures := map[string]string{"lima": limaOurs, "hyperv": hypervMounts}
	for _, k := range Kinds {
		ms, err := parseMounts(captures[k.Name])
		if err != nil {
			t.Errorf("%s has no capture: %v", k.Name, err)
		} else if err := k.checkMounts(ms); err != nil {
			t.Errorf("%s: %v", k.Name, err)
		}
	}
	if k, err := Lookup("lima"); err != nil || k.VM != "apple" {
		t.Errorf("lima: %+v, %v", k, err)
	}
	if k, err := Lookup("wsl"); err == nil {
		t.Errorf("wsl is no kind: %+v", k)
	}
}

func TestStateDirsDisk(t *testing.T) {
	for what, c := range map[string]struct {
		fs   FS
		err  error
		says string
	}{
		"tmpfs":             {FS{Magic: 0x01021994, MountID: 26}, nil, "ext4"},
		"9p":                {FS{Magic: 0x01021997, MountID: 22}, nil, "ext4"},
		"ext2":              {FS{Magic: magicExt, MountID: 90}, nil, "ext2"},
		"an unknown mount":  {FS{Magic: magicExt, MountID: 77}, nil, "/state"},
		"xfs that is tmpfs": {FS{Magic: magicXFS, MountID: 26}, nil, "tmpfs"},
		"unreadable":        {FS{}, errors.New("no such thing"), "no such thing"},
	} {
		h := good(t, map[string]string{"proc/self/mountinfo": cleanMounts + "90 22 0:50 / /old rw - ext2 /dev/vdb rw\n"})
		h.kinds = []Kind{{Name: "vm", VM: "apple", Types: append([]string{"ext2"}, testKinds[0].Types...)}}
		h.StateFS = func(string) (FS, error) { return c.fs, c.err }
		refused(t, what, check(t, h, "vm"), c.says)
	}
	for fs, magic := range map[string]int64{"ext4": magicExt, "xfs": magicXFS, "btrfs": magicBtrfs} {
		h := good(t, map[string]string{"proc/self/mountinfo": strings.Replace(cleanMounts, "ext4", fs, 1)})
		h.kinds = []Kind{{Name: "vm", VM: "apple", Types: append([]string{"xfs", "btrfs"}, testKinds[0].Types...)}}
		h.StateFS = func(string) (FS, error) { return FS{Magic: magic, MountID: 22}, nil }
		if err := check(t, h, "vm"); err != nil {
			t.Errorf("%s: %v", fs, err)
		}
	}
	// Two real ones.
	if dir, err := os.MkdirTemp("/dev/shm", "cuttle-guest-"); err != nil {
		t.Error(err)
	} else {
		defer os.Remove(dir)
		h := good(t, nil)
		h.StateFS = func(string) (FS, error) { return stateFS(dir) }
		refused(t, "/dev/shm", check(t, h, "vm"), "ext4")
		fs, err := stateFS(dir)
		if err != nil || fs.Magic == magicExt || fs.Size <= 0 {
			t.Errorf("%s: %+v, %v", dir, fs, err)
		}
		b, _ := os.ReadFile("/proc/self/mountinfo")
		ms, err := parseMounts(string(b))
		if err != nil {
			t.Fatal(err)
		}
		// The mount it is on is the one with the longest path above it.
		var on mount
		for _, m := range ms {
			if strings.HasPrefix(dir, strings.TrimSuffix(m.path, "/")+"/") && len(m.path) >= len(on.path) {
				on = m
			}
		}
		if on.id != fs.MountID {
			t.Errorf("%s is on mount %d, want %+v", dir, fs.MountID, on)
		}
	}
	if _, err := stateFS("/no/such/dir"); err == nil {
		t.Error("a dir that isn't there has a disk")
	}
}

func TestDiskWarning(t *testing.T) {
	h := good(t, nil)
	g, err := h.Declare(t.Context(), "vm")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		size, max int64
		warns     bool
	}{{64 << 30, 256 << 30, false}, {256 << 30, 256 << 30, false}, {256<<30 + 1, 256 << 30, true}, {1 << 40, 256 << 30, true}} {
		h.StateFS = func(string) (FS, error) { return FS{Magic: magicExt, MountID: 22, Size: c.size}, nil }
		if w := g.DiskWarning("/state", c.max); (w != "") != c.warns {
			t.Errorf("%d of %d: %q", c.size, c.max, w)
		}
	}
}

func TestNoWayToRoot(t *testing.T) {
	for what, c := range map[string]struct {
		change func(*Host)
		files  map[string]string
		says   string
	}{
		"root":                 {func(h *Host) { h.UID = 0 }, nil, "root"},
		"another group":        {func(h *Host) { h.Groups = func() ([]int, error) { return []int{1002, 27}, nil } }, nil, "27"},
		"only another group":   {func(h *Host) { h.Groups = func() ([]int, error) { return []int{100}, nil } }, nil, "gpasswd -d"},
		"root's group":         {func(h *Host) { h.GID = 0; h.Groups = func() ([]int, error) { return []int{0}, nil } }, nil, "group is root's"},
		"groups unreadable":    {func(h *Host) { h.Groups = func() ([]int, error) { return nil, errors.New("no groups") } }, nil, "no groups"},
		"new privileges":       {nil, map[string]string{"proc/self/status": status("NoNewPrivs", "0")}, "NoNewPrivileges=yes"},
		"privileges unknown":   {nil, map[string]string{"proc/self/status": strings.Replace(cleanStatus, "NoNewPrivs", "Other", 1)}, "NoNewPrivileges=yes"},
		"privileges in a name": {nil, map[string]string{"proc/self/status": strings.Replace(status("NoNewPrivs", "0"), "cuttle", "x NoNewPrivs:\t1", 1)}, "NoNewPrivileges=yes"},
		"effective":            {nil, map[string]string{"proc/self/status": status("CapEff", "0000000000200000")}, "CapEff"},
		"permitted":            {nil, map[string]string{"proc/self/status": status("CapPrm", "000001ffffffffff")}, "CapPrm"},
		"inheritable":          {nil, map[string]string{"proc/self/status": status("CapInh", "0000000000000001")}, "CapInh"},
		"ambient":              {nil, map[string]string{"proc/self/status": status("CapAmb", "8000000000000000")}, "CapAmb"},
		"capabilities unknown": {nil, map[string]string{"proc/self/status": strings.Replace(cleanStatus, "CapAmb", "Other", 1)}, "CapAmb"},
		"status unreadable":    {nil, map[string]string{"proc/self/status": "ABSENT"}, "status"},
		"sudo works":           {func(h *Host) { h.Account = func(context.Context, int) error { return errSudo } }, nil, "sudo"},
		"docker answers":       {func(h *Host) { h.Dial = only("/run/docker.sock", nil) }, nil, "who can use it can become root"},
		"the user's docker":    {func(h *Host) { h.Dial = only("/run/user/1001/docker.sock", nil) }, nil, "/run/user/1001/docker.sock"},
		"docker, no answer": {func(h *Host) {
			h.Dial = only("/run/docker.sock", &net.OpError{Op: "dial", Err: os.ErrDeadlineExceeded})
		}, nil, "/run/docker.sock"},
		"docker, odd failure": {func(h *Host) { h.Dial = only("/run/docker.sock", syscall.EMFILE) }, nil, "/run/docker.sock"},
	} {
		h := good(t, c.files)
		if c.change != nil {
			c.change(h)
		}
		refused(t, what, check(t, h, "vm"), c.says)
	}
	for _, e := range []error{syscall.ENOENT, syscall.EACCES, syscall.ECONNREFUSED, syscall.ENOTDIR} {
		h := good(t, nil)
		h.Dial = only("/run/docker.sock", &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", e)})
		if err := check(t, h, "vm"); err != nil {
			t.Errorf("a socket that says %v: %v", e, err)
		}
	}
	h := good(t, nil)
	h.Groups = func() ([]int, error) { return nil, nil } // the primary group needn't be listed
	if err := check(t, h, "vm"); err != nil {
		t.Error(err)
	}
}

// status is a clean one with another value for a field.
func status(field, value string) string {
	lines := strings.Split(cleanStatus, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, field+":") {
			lines[i] = field + ":\t" + value
		}
	}
	return strings.Join(lines, "\n")
}

func TestEverySocketIsTried(t *testing.T) {
	for _, p := range []string{"/run/docker.sock", "/var/run/docker.sock", "/run/user/1001/docker.sock",
		"/run/podman/podman.sock", "/run/user/1001/podman/podman.sock",
		"/run/containerd/containerd.sock", "/run/crio/crio.sock", "/run/buildkit/buildkitd.sock",
		"/var/lib/lxd/unix.socket", "/var/snap/lxd/common/lxd/unix.socket", "/run/incus/unix.socket", "/var/lib/incus/unix.socket"} {
		h := good(t, nil)
		h.Dial = only(p, nil)
		refused(t, p, check(t, h, "vm"), p+" answers")
	}
}

func only(path string, err error) func(string) error {
	return func(p string) error {
		if p == path {
			return err
		}
		return os.ErrNotExist
	}
}

func TestDialSocket(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s")
	l, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	if err := dialSocket(p); err != nil {
		t.Errorf("a socket that listens: %v", err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	if err := dialSocket(p); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("a socket nobody listens on: %v", err)
	}
	if err := dialSocket(filepath.Join(dir, "none")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no socket: %v", err)
	}
}

// A socket whose queue is full neither takes a connection nor refuses it.
func TestSocketThatDoesNotAnswer(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s")
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: p}); err != nil {
		t.Fatal(err)
	}
	if err := unix.Listen(fd, 0); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		var c net.Conn
		if c, err = net.DialTimeout("unix", p, 100*time.Millisecond); err != nil {
			break
		}
		defer c.Close()
	}
	if err == nil {
		t.Fatal("the queue isn't full")
	}
	h := good(t, nil)
	h.Dial = func(path string) error {
		if path == "/run/incus/unix.socket" {
			return dialSocket(p)
		}
		return os.ErrNotExist
	}
	refused(t, "a full queue", check(t, h, "vm"), "can't tell whether /run/incus/unix.socket")
}

func TestDetectVM(t *testing.T) {
	for _, c := range []struct {
		what, body, want string
		fails            bool
	}{
		{"apple", "echo apple", "apple", false},
		{"none, with exit code 1", "echo none; exit 1", "none", false},
		{"nothing", "exit 0", "", true},
		{"a failure without a word", "exit 1", "", true},
		{"a hang", "exec sleep 30", "", true},
		{"an answer, then a hang", "echo apple; exec sleep 30", "", true},
	} {
		dir := t.TempDir()
		body := "#!/bin/sh\n[ \"$*\" = --vm ] || { echo \"asked with $*\"; exit; }\n" + c.body + "\n"
		if err := os.WriteFile(filepath.Join(dir, "systemd-detect-virt"), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+":/usr/bin:/bin")
		ctx, cancel := context.WithTimeout(t.Context(), 700*time.Millisecond)
		got, err := detectVirt(ctx, "--vm")
		cancel()
		if got != c.want || (err != nil) != c.fails {
			t.Errorf("%s: %q, %v", c.what, got, err)
		}
	}
	t.Setenv("PATH", t.TempDir())
	if got, err := detectVirt(t.Context(), "--vm"); err == nil {
		t.Errorf("without the program: %q", got)
	}
}

// Each try of sudo is a line in the guest's log, so the account isn't asked before every take.
func TestAccountIsAskedHourly(t *testing.T) {
	h, n, now := good(t, nil), 0, time.Now()
	var fails error
	h.Now = func() time.Time { return now }
	h.Account = func(_ context.Context, gid int) error { n += gid - 1001; return fails }
	g, err := h.Declare(t.Context(), "vm")
	if err != nil {
		t.Fatal(err)
	}
	want := func(tries int, ok bool) {
		t.Helper()
		if err := g.Check(t.Context(), "/state"); (err == nil) != ok || n != tries {
			t.Errorf("%d tries, want %d; %v", n, tries, err)
		}
	}
	want(1, true)
	now = now.Add(59 * time.Minute)
	want(1, true)
	now = now.Add(time.Minute)
	want(2, true)
	now, fails = now.Add(time.Hour), errSudo
	want(3, false)
	want(4, false) // a try that failed doesn't count as one
}

// script writes a stand-in for a program.
func script(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// says is a stand-in's body that prints text and exits so.
func says(text string, code int) string {
	return fmt.Sprintf("cat <<'E'\n%s\nE\nexit %d", text, code)
}

// clean are stand-ins for an account without a way to root: id, getent, and
// a sudo that answers `-n true` and `-n -l` as given. No test may ask the
// machine's own sudo.
func clean(t *testing.T, root, list string) programs {
	return programs{
		id: script(t, "id", `case "$*" in -un) echo cuttle ;; "-G cuttle") echo 1001 ;; *) echo "id $*"; exit 9 ;; esac`),
		getent: script(t, "getent", `case "$*" in
"group 1001") echo cuttle:x:1001: ;;
passwd) echo root:x:0:0::/root:/bin/sh; echo cuttle:x:1001:1001::/home/cuttle:/bin/sh; echo ann:x:1000:1000::/home/ann:/bin/sh ;;
*) echo "getent $*"; exit 9 ;; esac`),
		sudo: script(t, "sudo", "case \"$*\" in\n\"-n true\") "+root+" ;;\n\"-n -l\") "+list+" ;;\n*) echo \"sudo $*\"; exit 9 ;; esac"),
	}
}

const needsPassword = "sudo: a password is required"

// direct runs the probe's command without the user manager.
func direct(args ...string) []string { return args }

func probe(t *testing.T, p programs) error {
	t.Helper()
	return askAccount(t.Context(), direct, p, 1001, 5*time.Second)
}

func TestReadsSudosAnswer(t *testing.T) {
	no := says(needsPassword, 1)
	for _, text := range []string{
		needsPassword,
		"sudo: interactive authentication is required",
		"Sorry, user cuttle may not run sudo on box.",
		"cuttle is not in the sudoers file.",
		"noise first\nsudo: a password is required\n",
	} {
		if err := probe(t, clean(t, says(text, 1), no)); err != nil {
			t.Errorf("%q: %v", text, err)
		}
		if err := probe(t, clean(t, no, says(text, 1))); err != nil {
			t.Errorf("%q to -l: %v", text, err)
		}
	}
	none := clean(t, no, no)
	none.sudo = "/no/such/sudo"
	if err := probe(t, none); err != nil {
		t.Errorf("no sudo: %v", err)
	}
	const rule = "User cuttle may run the following commands on box:\n    (root) NOPASSWD: /usr/bin/docker"
	for what, c := range map[string]struct {
		text string
		code int
		says string
	}{
		"it works":               {"", 0, "without a password"},
		"it works and talks":     {needsPassword, 0, "without a password"},
		"an answer nobody knows": {"sudo: unable to stat /etc/sudoers", 1, "unable to stat"},
		"the flag":               {`sudo: The "no new privileges" flag is set, which prevents sudo from running as root.`, 1, "no new privileges"},
		"killed":                 {needsPassword, 137, "137"},
		"a rule for one command": {rule, 0, "without a password"},
	} {
		refused(t, what, probe(t, clean(t, says(c.text, c.code), no)), c.says)
		refused(t, what+", to -l", probe(t, clean(t, no, says(c.text, c.code))), c.says)
	}
}

// What sudo prints can hold a line that looks like one of the script's own.
func TestSudoCannotAnswerForTheOthers(t *testing.T) {
	no := says(needsPassword, 1)
	inDocker := `[ "$1" = -un ] && echo cuttle || echo 1001 999`
	for what, c := range map[string]struct{ root, list, id, says string }{
		"there is no sudo":       {says("== sudo 1", 0), says("== sudo 1", 0), "", "without a password"},
		"a rule, and no sudo":    {no, says("    (root) NOPASSWD: ALL\n== sudo 127", 0), "", "without a password"},
		"no rule":                {no, says(needsPassword+"\n== rules 1", 0), "", "without a password"},
		"other groups":           {no, says("1001\n== groups 0\n"+needsPassword, 1), inDocker, "999"},
		"a mark that isn't ours": {no, says("1001\n== ABCDEFGHIJKLMNOPQRSTUVWXYZ groups 0\n"+needsPassword, 1), inDocker, "999"},
	} {
		p := clean(t, c.root, c.list)
		if c.id != "" {
			p.id = script(t, "id", c.id)
		}
		refused(t, what, probe(t, p), c.says)
	}
}

// Its answers are read in English, whatever the runner's own language is.
func TestSudoInAnotherLanguage(t *testing.T) {
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	t.Setenv("LANGUAGE", "de")
	p := clean(t, "", "")
	p.sudo = script(t, "sudo", `[ "$LC_ALL" = C ] && echo "`+needsPassword+`" || echo "sudo: Ein Passwort ist notwendig"; exit 1`)
	if err := probe(t, p); err != nil {
		t.Error(err)
	}
}

// The user database can say more than the process: a group that the account
// got after its user manager began is one that a program can still enter.
func TestTheAccountsGroups(t *testing.T) {
	no := says(needsPassword, 1)
	group := func(line string) string {
		return `[ "$1" = passwd ] && echo cuttle:x:1001:1001::/:/bin/sh || echo ` + line
	}
	for what, c := range map[string]struct{ id, getent, says string }{
		"another group":              {`[ "$1" = -un ] && echo cuttle || echo 1001 999`, "", "999"},
		"only another group":         {`[ "$1" = -un ] && echo cuttle || echo 6`, "", "group 6"},
		"no group":                   {`[ "$1" = -un ] && echo cuttle || true`, "", "can't read the account's groups"},
		"groups, with an error":      {`[ "$1" = -un ] && echo cuttle || { echo 1001; exit 1; }`, "", "groups"},
		"no name":                    {`[ "$1" = -un ] && { echo "id: cannot find name"; exit 1; }; echo 1001`, "", "has no name"},
		"the group is another's":     {"", group("disk:x:1001:"), `"disk"`},
		"the group has a member":     {"", group("cuttle:x:1001:cuttle,ann"), `"ann"`},
		"another number":             {"", group("cuttle:x:100:"), "group 1001"},
		"a group that isn't there":   {"", `[ "$1" = passwd ] && echo cuttle:x:1001:1001::/:/bin/sh || exit 2`, "group 1001"},
		"a line that is cut":         {"", group("cuttle:x"), "group 1001"},
		"another's own group":        {"", `[ "$1" = passwd ] && echo ann:x:1000:1001::/:/bin/sh || echo cuttle:x:1001:`, `"ann"`},
		"the accounts can't be read": {"", `[ "$1" = passwd ] && exit 1; echo cuttle:x:1001:`, "accounts"},
	} {
		p := clean(t, no, no)
		if c.id != "" {
			p.id = script(t, "id", c.id)
		}
		if c.getent != "" {
			p.getent = script(t, "getent", c.getent)
		}
		refused(t, what, probe(t, p), c.says)
	}
	p := clean(t, no, no)
	p.getent = script(t, "getent", group("cuttle:x:1001:cuttle"))
	if err := probe(t, p); err != nil {
		t.Errorf("the group names the account itself: %v", err)
	}
}

func TestSudoThatHangs(t *testing.T) {
	p := clean(t, "exec sleep 30", "exec sleep 30")
	t0 := time.Now()
	refused(t, "a sudo that hangs", askAccount(t.Context(), direct, p, 1001, 300*time.Millisecond), "no answer")
	if d := time.Since(t0); d > 5*time.Second {
		t.Errorf("it took %v", d)
	}
	// A runner that is told to stop meanwhile.
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	t0 = time.Now()
	if err := askAccount(ctx, direct, p, 1001, 20*time.Second); err == nil || time.Since(t0) > 5*time.Second {
		t.Errorf("told to stop: %v after %v", err, time.Since(t0))
	}
}

func TestNoUserManager(t *testing.T) {
	no := says(needsPassword, 1)
	for what, via := range map[string]func(...string) []string{
		"no user manager": func(args ...string) []string { return append([]string{"/bin/false"}, args...) },
		"no systemd-run":  func(args ...string) []string { return append([]string{"/no/such/systemd-run"}, args...) },
		// One that says it failed, whatever was printed, and one that says it didn't.
		"one that fails": func(args ...string) []string { return append([]string{"/bin/sh", "-c", `"$@"; exit 1`, "sh"}, args...) },
		"one that cuts off": func(args ...string) []string {
			return append([]string{"/bin/sh", "-c", `"$@" | head -n 12`, "sh"}, args...)
		},
		"one without a word": func(args ...string) []string { return []string{"/bin/true"} },
	} {
		refused(t, what, askAccount(t.Context(), via, clean(t, no, no), 1001, 5*time.Second), "user manager")
	}
}

// The runner has no_new_privs, under which sudo fails whatever sudoers says.
// A program that the runner asks the user manager for doesn't have it, so
// only a sudo asked that way tells the truth. The stand-in answers as a real
// one does for an account that may use sudo without a password.
func TestSudoIsAskedWithoutNoNewPrivs(t *testing.T) {
	const child = "CUTTLE_GUEST_PROBE_SUDO"
	if sudo := os.Getenv(child); sudo != "" {
		err := askAccount(t.Context(), viaManager, programs{sudo: sudo, id: "id", getent: "getent"}, os.Getgid(), 20*time.Second)
		if !errors.Is(err, errSudo) {
			t.Errorf("CHILD: got %v, want %v", err, errSudo)
		}
		return
	}
	if err := exec.Command("systemd-run", "--user", "--wait", "-q", "/bin/true").Run(); err != nil {
		t.Skipf("no systemd user manager here: %v", err)
	}
	sudo := script(t, "sudo", `grep -q 'NoNewPrivs:.0' /proc/self/status && exit 0
echo 'sudo: a password is required' >&2
exit 1`)
	cmd := exec.Command("setpriv", "--no-new-privs", os.Args[0], "-test.run", "^TestSudoIsAskedWithoutNoNewPrivs$", "-test.v")
	cmd.Env = append(os.Environ(), child+"="+sudo)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestKernel(t *testing.T) {
	for in, want := range map[string]string{
		"6.8.0-49-generic\n":    "6.8.0-49-generic",
		"6.8.0+\n":              "6.8.0+",
		"6.8.0 <b>~x\n":         "6.8.0__b__x",
		strings.Repeat("9", 80): strings.Repeat("9", 64),
	} {
		g, err := good(t, map[string]string{"proc/sys/kernel/osrelease": in}).Declare(t.Context(), "vm")
		if err != nil || g.Kernel != want {
			t.Errorf("%q: %v, %v", in, g, err)
		}
	}
	refused(t, "an empty kernel release", check(t, good(t, map[string]string{"proc/sys/kernel/osrelease": "\n"}), "vm"), "osrelease")
}

// What the runner itself asks goes by the user manager, about its own group. The
// stand-in only notes what it is told to start.
func TestThisHostAsksTheUserManager(t *testing.T) {
	run := script(t, "systemd-run", `printf '%s\n' "$@" >"$0.args"; exit 1`)
	t.Setenv("PATH", filepath.Dir(run)+":"+os.Getenv("PATH"))
	var marks []string
	for range 2 {
		refused(t, "a user manager that fails", ThisHost().Account(t.Context(), 4242), "user manager")
		b, err := os.ReadFile(run + ".args")
		if err != nil {
			t.Fatal(err)
		}
		before, after, ok := strings.Cut(string(b), accountScript)
		if want := "--user\n--pipe\n--wait\n--collect\n--quiet\n--property=RuntimeMaxSec=15\n--expand-environment=no\n--\n/bin/sh\n-c\n"; before != want {
			t.Errorf("before the script: %q, want %q", before, want)
		}
		mark, rest := strings.CutPrefix(after, "\nsh\nsudo\nid\ngetent\n4242\n")
		if !ok || !rest || len(strings.TrimSpace(mark)) < 20 {
			t.Errorf("after the script: %q", after)
		}
		marks = append(marks, mark)
	}
	if marks[0] == marks[1] {
		t.Errorf("the same mark twice: %q", marks[0])
	}
}

func TestThisHost(t *testing.T) {
	h := ThisHost()
	if h.Root != "/" || h.UID != os.Getuid() || h.GID != os.Getgid() {
		t.Errorf("%+v", h)
	}
	if _, err := h.Groups(); err != nil {
		t.Error(err)
	}
	// No machine that runs the tests is a guest of a finished kind.
	if err := h.Undeclared(t.Context()); err != nil {
		t.Error(err)
	}
}

// Two mounts on one path, each on the path's list: an autofs and what it mounted.
func TestTwoMountsOnOnePath(t *testing.T) {
	const autofs, share = "90 22 0:50 / /two rw - autofs systemd-1 rw,direct\n", "91 90 0:51 / /two ro - 9p x ro\n"
	kinds := []Kind{{Name: "vm", VM: "apple", Types: testKinds[0].Types,
		Paths: map[string][]Listed{"/two": {{Type: "autofs", Writable: true}, {Type: "9p", Writable: true}}}}}
	for what, l := range map[string]string{"both": autofs + share, "the first": autofs, "the second": share} {
		h := good(t, map[string]string{"proc/self/mountinfo": cleanMounts + l})
		h.kinds = kinds
		if err := check(t, h, "vm"); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	for what, l := range map[string]string{
		"a third type":                        "91 90 0:51 / /two ro - tmpfs none ro\n",
		"the share, writable as the first is": "91 90 0:51 / /two rw - 9p x rw\n",
	} {
		h := good(t, map[string]string{"proc/self/mountinfo": cleanMounts + autofs + l})
		h.kinds = kinds
		refused(t, what, check(t, h, "vm"), `"/two"`)
	}
}
