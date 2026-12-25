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
)

// A clean Linux guest's mounts, as /proc/self/mountinfo has them.
const cleanMounts = `22 1 254:1 / / rw,relatime shared:1 - ext4 /dev/vda1 rw,discard
23 22 0:21 / /proc rw,nosuid shared:12 - proc proc rw
24 22 0:22 / /sys rw,nosuid shared:7 - sysfs sysfs rw
25 22 0:5 / /dev rw,nosuid shared:2 - devtmpfs udev rw
26 22 0:24 / /run rw,nosuid - tmpfs tmpfs rw
`

var testKinds = []Kind{
	{Name: "vm", VM: "apple", Types: []string{"ext4", "proc", "sysfs", "devtmpfs", "tmpfs", "fusectl", "fuse.x", "9p"},
		Paths: map[string]string{"/mnt/config": "iso9660", "/usr/lib/shared": "9p", "/a b": "9p"}},
	{Name: "sub", WSL: true, Types: []string{"ext4", "proc", "sysfs", "devtmpfs", "tmpfs"}},
	{Name: "empty", VM: "apple"},
}

// good is a host on which every check of kind "vm" passes. files are put under its root.
func good(t *testing.T, files map[string]string) *Host {
	t.Helper()
	root := t.TempDir()
	all := map[string]string{
		"proc/sys/kernel/osrelease": "6.8.0-49-generic\n",
		"proc/self/mountinfo":       cleanMounts,
		"proc/self/status":          "Name:\tcuttle\nNoNewPrivs:\t1\nSeccomp:\t0\n",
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
		Root: root, UID: 1001, GID: 1001,
		Groups:  func() ([]int, error) { return []int{1001}, nil },
		VM:      func(context.Context) (string, error) { return "apple", nil },
		Sudo:    func(context.Context) error { return nil },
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
	h := good(t, map[string]string{"proc/sys/kernel/osrelease": "6.6.87.2-microsoft-standard-WSL2\n"})
	h.VM = func(context.Context) (string, error) { return "microsoft", nil }
	if err := check(t, h, "sub"); err != nil {
		t.Error(err)
	}
}

func TestDeclaredKindMustBeTheHosts(t *testing.T) {
	vm := func(s string, err error) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { return s, err }
	}
	wsl := "6.6.87.2-microsoft-standard-WSL2\n"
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
		{"vm in WSL", "vm", map[string]string{"proc/sys/kernel/osrelease": wsl}, vm("apple", nil), "WSL"},
		{"sub on a VM", "sub", nil, vm("apple", nil), "WSL"},
		{"sub, kernel unreadable", "sub", map[string]string{"proc/sys/kernel/osrelease": "ABSENT"}, vm("none", nil), "osrelease"},
		{"vm, kernel unreadable", "vm", map[string]string{"proc/sys/kernel/osrelease": "ABSENT"}, vm("apple", nil), "osrelease"},
	} {
		h := good(t, c.files)
		h.VM = c.vm
		_, err := h.Declare(t.Context(), c.kind)
		refused(t, c.what, err, c.says)
	}
	// Any one mark is WSL's.
	for what, files := range map[string]map[string]string{
		"its kernel":     {"proc/sys/kernel/osrelease": wsl},
		"WSL1":           {"proc/sys/kernel/osrelease": "4.4.0-19041-Microsoft\n"},
		"its run dir":    {"run/WSL/1_interop": ""},
		"its binfmt":     {"proc/sys/fs/binfmt_misc/WSLInterop": "enabled\n"},
		"its new binfmt": {"proc/sys/fs/binfmt_misc/WSLInterop-late": "enabled\n"},
	} {
		h := good(t, files)
		h.VM = vm("none", nil)
		if _, err := h.Declare(t.Context(), "sub"); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// Without --guest only two hosts are told apart. Everything else goes on as
// if this package weren't there, also where nothing can be read.
func TestUndeclared(t *testing.T) {
	for _, c := range []struct {
		what, kernel, vm string
		vmErr            error
		warns, refuses   bool
	}{
		{what: "bare Linux", kernel: "6.8.0-49-generic", vm: "none"},
		{what: "a cloud VM on Hyper-V", kernel: "6.17.0-1010-azure", vm: "microsoft"},
		{what: "a cloud VM on KVM", kernel: "6.14.0-1018-aws", vm: "amazon"},
		{what: "qemu", kernel: "6.8.0-49-generic", vm: "qemu"},
		{what: "no systemd-detect-virt", kernel: "6.8.0-49-generic", vmErr: exec.ErrNotFound},
		{what: "nothing readable", kernel: "ABSENT", vmErr: exec.ErrNotFound},
		{what: "WSL2", kernel: "6.6.87.2-microsoft-standard-WSL2", vm: "microsoft", warns: true},
		{what: "a Mac's VM", kernel: "6.8.0-49-generic", vm: "apple", refuses: true},
	} {
		h := good(t, map[string]string{"proc/sys/kernel/osrelease": c.kernel, "proc/self/mountinfo": "ABSENT", "proc/self/status": "ABSENT"})
		h.VM = func(context.Context) (string, error) { return c.vm, c.vmErr }
		h.kinds = Kinds
		warn, err := h.Undeclared(t.Context())
		if (warn != "") != c.warns || (err != nil) != c.refuses {
			t.Errorf("%s: warning %q, error %v", c.what, warn, err)
		}
		if strings.Contains(warn, "\n") {
			t.Errorf("%s: more than one line: %q", c.what, warn)
		}
		if c.refuses {
			refused(t, c.what, err, "--guest=lima")
		}
	}
}

func TestMounts(t *testing.T) {
	add := func(l string) string { return cleanMounts + l + "\n" }
	for what, c := range map[string]struct{ text, says string }{
		"a Windows drive":              {add(`90 22 0:50 / /mnt/c rw,noatime - 9p C:\134 rw,dirsync`), `"/mnt/c"`},
		"a drive under another name":   {add(`90 22 0:50 / /home/x/c ro - 9p C:\134 ro`), `"/home/x/c"`},
		"a shared folder":              {add("90 22 0:50 / /Users/x rw - virtiofs mount0 rw"), "virtiofs"},
		"sshfs":                        {add("90 22 0:50 / /Users/x ro - fuse.sshfs :/Users/x ro"), "fuse.sshfs"},
		"fuse, wrongly listed":         {add("90 22 0:50 / /y rw - fuse.x x rw"), "fuse.x"},
		"a type nobody listed":         {add("90 22 0:50 / /data rw - zfs tank rw"), "zfs"},
		"a listed type under /mnt":     {add("90 22 0:50 / /mnt/wsl rw - tmpfs none rw"), `"/mnt/wsl"`},
		"/mnt itself":                  {add("90 22 0:50 / /mnt rw - tmpfs none rw"), `"/mnt"`},
		"a listed path, writable":      {add("90 22 0:50 / /mnt/config rw - iso9660 /dev/sr0 rw"), "/mnt/config"},
		"a listed path, half writable": {add("90 22 0:50 / /usr/lib/shared rw - 9p x rw,ro_not"), "/usr/lib/shared"},
		"a listed path, another type":  {add("90 22 0:50 / /mnt/config ro - 9p x ro"), "/mnt/config"},
		"below a listed path":          {add("90 22 0:50 / /mnt/config/x ro - iso9660 /dev/sr0 ro"), "/mnt/config/x"},
		"an escaped path":              {add(`90 22 0:50 / /Users/a\040b rw - virtiofs m rw`), `"/Users/a b"`},
		"a line break in a path":       {add(`90 22 0:50 / /x\012y rw - virtiofs m rw`), `"/x\ny"`},
		"a cut line":                   {add("90 22 0:50 / /data"), "mountinfo"},
		"a line cut in the middle":     {add("90 22 0:50 / /data - ext4 /dev/vda rw"), "mountinfo"},
		"a line cut at the end":        {add("90 22 0:50 / /data rw - ext4 /dev/vda"), "mountinfo"},
		"a blank at a path's end":      {add(`90 22 0:50 / /x\040 rw - virtiofs m rw`), `"/x "`},
		"no separator":                 {add("90 22 0:50 / /data rw shared:1 ext4 /dev/vda rw"), "mountinfo"},
		"a bad id":                     {add("x 22 0:50 / /data rw - ext4 /dev/vda rw"), "mountinfo"},
		"empty":                        {"", "mountinfo"},
		"absent":                       {"ABSENT", "can't read /proc/self/mountinfo"},
	} {
		refused(t, what, check(t, good(t, map[string]string{"proc/self/mountinfo": c.text}), "vm"), c.says)
	}
	for what, l := range map[string]string{
		"a listed path, read-only":         "90 22 0:50 / /mnt/config ro,nosuid shared:9 master:1 - iso9660 /dev/sr0 rw",
		"read-only as a whole":             "90 22 0:50 / /usr/lib/shared rw - 9p x ro,trans=fd",
		"a listed path with a blank in it": `90 22 0:50 / /a\040b ro - 9p x ro`,
		"the kernel's fuse control":        "90 22 0:50 / /sys/fs/fuse/connections rw - fusectl fusectl rw",
		"beside /mnt":                      "90 22 0:50 / /mntx rw - tmpfs none rw",
	} {
		if err := check(t, good(t, map[string]string{"proc/self/mountinfo": add(l)}), "vm"); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	// A kind whose list isn't written yet takes no guest at all.
	refused(t, "no list", check(t, good(t, nil), "empty"), `"/"`, "4 more")
}

// The finished kinds may only list what a capture from a real guest showed.
func TestKindsAreUnlistedUntilCaptured(t *testing.T) {
	for _, k := range Kinds {
		if len(k.Types) != 0 || len(k.Paths) != 0 {
			t.Errorf("%s has a mount list: give this test the capture it is from", k.Name)
		}
	}
	if k, err := Lookup("lima"); err != nil || k.Unfinished {
		t.Errorf("lima: %+v, %v", k, err)
	}
	if k, err := Lookup("wsl"); err != nil || !k.Unfinished {
		t.Errorf("wsl: %+v, %v", k, err)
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
		"root":                {func(h *Host) { h.UID = 0 }, nil, "root"},
		"another group":       {func(h *Host) { h.Groups = func() ([]int, error) { return []int{1001, 27}, nil } }, nil, "27"},
		"only another group":  {func(h *Host) { h.Groups = func() ([]int, error) { return []int{100}, nil } }, nil, "gpasswd -d"},
		"root's group":        {func(h *Host) { h.GID = 0; h.Groups = func() ([]int, error) { return []int{0}, nil } }, nil, "group"},
		"groups unreadable":   {func(h *Host) { h.Groups = func() ([]int, error) { return nil, errors.New("no groups") } }, nil, "no groups"},
		"new privileges":      {nil, map[string]string{"proc/self/status": "NoNewPrivs:\t0\n"}, "NoNewPrivileges=yes"},
		"privileges unknown":  {nil, map[string]string{"proc/self/status": "Name:\tx\n"}, "NoNewPrivileges=yes"},
		"status unreadable":   {nil, map[string]string{"proc/self/status": "ABSENT"}, "status"},
		"sudo works":          {func(h *Host) { h.Sudo = func(context.Context) error { return errSudo } }, nil, "sudo"},
		"docker answers":      {func(h *Host) { h.Dial = only("/run/docker.sock", nil) }, nil, "who can use it can become root"},
		"the user's docker":   {func(h *Host) { h.Dial = only("/run/user/1001/docker.sock", nil) }, nil, "/run/user/1001/docker.sock"},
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

// Each try of sudo is a line in the guest's log, so it isn't tried before every take.
func TestSudoIsTriedHourly(t *testing.T) {
	h, n, now := good(t, nil), 0, time.Now()
	var fails error
	h.Now = func() time.Time { return now }
	h.Sudo = func(context.Context) error { n++; return fails }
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

// sudoSays is a sudo that prints text and exits so.
func sudoSays(t *testing.T, text string, code int) string {
	p := filepath.Join(t.TempDir(), "sudo")
	s := fmt.Sprintf("#!/bin/sh\ncat >&2 <<'E'\n%s\nE\nexit %d\n", text, code)
	if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// direct runs the probe's command without the user manager.
func direct(args ...string) []string { return args }

func TestReadsSudosAnswer(t *testing.T) {
	probe := func(sudo string) error {
		return sudoProbe(t.Context(), direct, sudo, 5*time.Second)
	}
	for text, code := range map[string]int{
		"sudo: a password is required":                 1,
		"sudo: interactive authentication is required": 1,
		"Sorry, user cuttle may not run sudo on box.":  1,
		"cuttle is not in the sudoers file.":           1,
		"noise first\nsudo: a password is required\n":  1,
	} {
		if err := probe(sudoSays(t, text, code)); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
	if err := probe("/no/such/sudo"); err != nil {
		t.Errorf("no sudo: %v", err)
	}
	refused(t, "sudo works", probe(sudoSays(t, "", 0)), "without a password")
	refused(t, "sudo works and talks", probe(sudoSays(t, "sudo: a password is required", 0)), "without a password")
	refused(t, "an answer nobody knows", probe(sudoSays(t, "sudo: unable to stat /etc/sudoers", 1)), "unable to stat")
	refused(t, "the flag", probe(sudoSays(t, `sudo: The "no new privileges" flag is set, which prevents sudo from running as root.`, 1)), "no new privileges")
	refused(t, "killed", probe(sudoSays(t, "sudo: a password is required", 137)), "137")
}

func TestSudoThatHangs(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sudo")
	os.WriteFile(p, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755)
	t0 := time.Now()
	refused(t, "a sudo that hangs", sudoProbe(t.Context(), direct, p, 300*time.Millisecond), "no answer")
	if d := time.Since(t0); d > 5*time.Second {
		t.Errorf("it took %v", d)
	}
}

func TestNoUserManager(t *testing.T) {
	none := func(args ...string) []string { return append([]string{"/bin/false"}, args...) }
	refused(t, "no user manager", sudoProbe(t.Context(), none, "/usr/bin/sudo", 5*time.Second), "user manager")
	gone := func(args ...string) []string { return append([]string{"/no/such/systemd-run"}, args...) }
	refused(t, "no systemd-run", sudoProbe(t.Context(), gone, "/usr/bin/sudo", 5*time.Second), "user manager")
	// One that says it failed, whatever was printed.
	fails := func(args ...string) []string { return append([]string{"/bin/sh", "-c", `"$@"; exit 1`, "sh"}, args...) }
	refused(t, "a user manager that fails", sudoProbe(t.Context(), fails, sudoSays(t, "sudo: a password is required", 1), 5*time.Second), "user manager")
}

// The runner has no_new_privs, under which sudo fails whatever sudoers says.
// A program that the runner asks the user manager for doesn't have it, so
// only a sudo asked that way tells the truth. The stand-in answers as a real
// one does for an account that may use sudo without a password.
func TestSudoIsAskedWithoutNoNewPrivs(t *testing.T) {
	const child = "CUTTLE_GUEST_PROBE_SUDO"
	if sudo := os.Getenv(child); sudo != "" {
		err := sudoProbe(t.Context(), viaManager, sudo, 20*time.Second)
		if !errors.Is(err, errSudo) {
			t.Errorf("CHILD: got %v, want %v", err, errSudo)
		}
		return
	}
	if err := exec.Command("systemd-run", "--user", "--wait", "-q", "/bin/true").Run(); err != nil {
		t.Skipf("no systemd user manager here: %v", err)
	}
	sudo := filepath.Join(t.TempDir(), "sudo")
	os.WriteFile(sudo, []byte(`#!/bin/sh
grep -q 'NoNewPrivs:.0' /proc/self/status && exit 0
echo 'sudo: a password is required' >&2
exit 1
`), 0o755)
	cmd := exec.Command("setpriv", "--no-new-privs", os.Args[0], "-test.run", "^TestSudoIsAskedWithoutNoNewPrivs$", "-test.v")
	cmd.Env = append(os.Environ(), child+"="+sudo)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestKernel(t *testing.T) {
	for in, want := range map[string]string{
		"6.6.87.2-microsoft-standard-WSL2\n": "6.6.87.2-microsoft-standard-WSL2",
		"6.8.0+\n":                           "6.8.0+",
		"6.8.0 <b>~x\n":                      "6.8.0__b__x",
		strings.Repeat("9", 80):              strings.Repeat("9", 64),
	} {
		g, err := good(t, map[string]string{"proc/sys/kernel/osrelease": in}).Declare(t.Context(), map[bool]string{true: "sub", false: "vm"}[strings.Contains(in, "microsoft")])
		if err != nil || g.Kernel != want {
			t.Errorf("%q: %v, %v", in, g, err)
		}
	}
	refused(t, "an empty kernel release", check(t, good(t, map[string]string{"proc/sys/kernel/osrelease": "\n"}), "vm"), "osrelease")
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
	if _, err := h.Undeclared(t.Context()); err != nil {
		t.Error(err)
	}
}
