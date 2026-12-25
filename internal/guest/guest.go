// Package guest looks at the Linux that a runner is in, when that Linux is a
// guest made for the runner on a person's Windows PC or Mac. There a second
// wall stands between the sandbox and the person's files, and these checks
// see from inside that it has no hole: no folder of the host, no way to
// root. What can't be read is refused.
package guest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Kind is a way to make a guest, by its name in --guest.
type Kind struct {
	Name string
	// The marks: WSL's own, or what systemd-detect-virt --vm prints.
	WSL bool
	VM  string
	// Types are the filesystems that may be mounted, from a capture of a
	// real guest. Never one that shows a folder of the host.
	Types []string
	// Paths are mounts allowed beside those, by their exact path, with their
	// type, and only read-only.
	Paths map[string]string
	// Unfinished: some of the kind's checks don't exist yet, so no runner
	// may count on it.
	Unfinished bool
}

// Kinds are the guests that --guest names. A kind without a mount list
// refuses every guest: its list comes from a real one, not from a guess.
var Kinds = []Kind{
	{Name: "lima", VM: "apple"},
	{Name: "wsl", WSL: true, Unfinished: true},
}

// Lookup is the kind of that name.
func Lookup(name string) (Kind, error) { return lookup(Kinds, name) }

func lookup(kinds []Kind, name string) (Kind, error) {
	var names []string
	for _, k := range kinds {
		if k.Name == name {
			return k, nil
		}
		names = append(names, k.Name)
	}
	return Kind{}, fmt.Errorf("--guest %q: there is no such kind of guest, only %s", name, strings.Join(names, " and "))
}

// Host is what the checks look at: this machine, or a test's.
type Host struct {
	Root     string // where /proc and /run are
	UID, GID int
	Groups   func() ([]int, error)
	VM       func(context.Context) (string, error) // systemd-detect-virt --vm
	Sudo     func(context.Context) error           // nil: sudo gives no root
	Dial     func(path string) error               // connects to a unix socket
	StateFS  func(dir string) (FS, error)
	Now      func() time.Time

	kinds []Kind
}

// FS is the filesystem that a directory is on.
type FS struct {
	Magic   int64
	MountID uint64
	Size    int64 // bytes
}

const (
	magicExt   = unix.EXT4_SUPER_MAGIC // ext2's and ext3's too
	magicXFS   = unix.XFS_SUPER_MAGIC
	magicBtrfs = unix.BTRFS_SUPER_MAGIC
)

// Each program that a check starts has this long. No answer is a refusal.
const (
	virtTimeout = 5 * time.Second
	sudoTimeout = 15 * time.Second
	dialTimeout = time.Second
)

// sudoEvery is how often sudo is tried: each try is a line in the guest's log.
const sudoEvery = time.Hour

// ThisHost is the machine that the runner is on.
func ThisHost() *Host {
	return &Host{
		Root: "/", UID: os.Getuid(), GID: os.Getgid(), Groups: os.Getgroups,
		VM: detectVM,
		Sudo: func(ctx context.Context) error {
			return sudoProbe(ctx, viaManager, "sudo", sudoTimeout)
		},
		Dial: dialSocket, StateFS: stateFS, Now: time.Now, kinds: Kinds,
	}
}

func (h *Host) read(path string) (string, error) {
	b, err := os.ReadFile(filepath.Join(h.Root, path))
	return string(b), err
}

const osrelease = "/proc/sys/kernel/osrelease"

// wslMark is what says that this is WSL, or "".
func (h *Host) wslMark(kernel string) string {
	if strings.Contains(strings.ToLower(kernel), "microsoft") {
		return "its kernel is " + strconv.Quote(kernel)
	}
	for _, p := range []string{"/run/WSL", "/proc/sys/fs/binfmt_misc/WSLInterop*"} {
		if m, _ := filepath.Glob(filepath.Join(h.Root, p)); len(m) > 0 {
			return "it has " + p
		}
	}
	return ""
}

// Undeclared looks at a host whose runner has no --guest. A guest that the
// checks are ready for is refused, so that none goes without them unseen, and
// one that they aren't ready for gets a warning. Any other host, also one
// that can't be read, goes on as it is.
func (h *Host) Undeclared(ctx context.Context) (warning string, err error) {
	kernel, _ := h.read(osrelease)
	if h.wslMark(strings.TrimSpace(kernel)) != "" {
		return "this is WSL: the sandbox works as on any Linux, but whatever gets out of it reaches your Windows files; checks for a WSL of the runner's own are not finished", nil
	}
	vm, err := h.VM(ctx)
	if err != nil {
		return "", nil
	}
	for _, k := range h.kinds {
		if k.VM != "" && k.VM == vm && !k.Unfinished {
			return "", fmt.Errorf("this is a virtual machine on a Mac: start the runner with --guest=%s, which checks that it can't reach the Mac's files (docs/Remote-runner.md says how to set one up)", k.Name)
		}
	}
	return "", nil
}

// Guest is a guest whose kind was declared and is the host's.
type Guest struct {
	Kernel string // its release, as a runner may say it
	host   *Host
	kind   Kind
	sudoAt time.Time // the last try of sudo that gave no root
}

// Declare checks --guest against the host's own marks.
func (h *Host) Declare(ctx context.Context, name string) (*Guest, error) {
	k, err := lookup(h.kinds, name)
	if err != nil {
		return nil, err
	}
	kernel, err := h.read(osrelease)
	kernel = strings.TrimSpace(kernel)
	if err != nil || kernel == "" {
		return nil, fmt.Errorf("--guest=%s: can't tell what this machine is: %s gives nothing (%v)", name, osrelease, err)
	}
	mark := h.wslMark(kernel)
	switch {
	case k.WSL && mark == "":
		return nil, fmt.Errorf("--guest=%s: this isn't WSL: leave --guest out on an ordinary Linux", name)
	case !k.WSL && mark != "":
		return nil, fmt.Errorf("--guest=%s: this is WSL (%s)", name, mark)
	}
	if k.VM != "" {
		vm, err := h.VM(ctx)
		if err != nil {
			return nil, fmt.Errorf("--guest=%s: can't tell what this machine is: systemd-detect-virt: %v", name, err)
		}
		if vm != k.VM {
			return nil, fmt.Errorf("--guest=%s: systemd-detect-virt says %q here, not %q: make the guest as docs/Remote-runner.md says, or leave --guest out if this is no guest", name, vm, k.VM)
		}
	}
	return &Guest{Kernel: plain(kernel), host: h, kind: k}, nil
}

// plain is a kernel release as a version string of the runner protocol.
func plain(s string) string {
	s = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._:+-", r) {
			return r
		}
		return '_'
	}, s)
	return s[:min(len(s), 64)]
}

// Check looks at everything that can change while the guest runs. state is
// the runner's state dir.
func (g *Guest) Check(ctx context.Context, state string) error {
	if err := g.check(ctx, state); err != nil {
		return fmt.Errorf("--guest=%s: %w", g.kind.Name, err)
	}
	return nil
}

func (g *Guest) check(ctx context.Context, state string) error {
	text, err := g.host.read(mountinfo)
	if err != nil {
		return fmt.Errorf("can't read %s: %w", mountinfo, err)
	}
	ms, err := parseMounts(text)
	if err != nil {
		return err
	}
	if err := g.kind.checkMounts(ms); err != nil {
		return err
	}
	if err := g.checkState(state, ms); err != nil {
		return err
	}
	return g.checkRoot(ctx)
}

const mountinfo = "/proc/self/mountinfo"

type mount struct {
	id       uint64
	path     string
	fstype   string
	readOnly bool
}

// parseMounts reads mountinfo (proc_pid_mountinfo(5)). A line it can't read
// is an error: it could be the one that matters.
func parseMounts(text string) ([]mount, error) {
	var ms []mount
	for _, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		f := strings.Split(l, " ")
		sep := slices.Index(f, "-")
		if sep < 6 || len(f) < sep+4 {
			return nil, fmt.Errorf("%s has a line that can't be read: %q", mountinfo, l)
		}
		id, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s has a line that can't be read: %q", mountinfo, l)
		}
		ro := func(opts string) bool { return slices.Contains(strings.Split(opts, ","), "ro") }
		ms = append(ms, mount{id: id, path: unescape(f[4]), fstype: f[sep+1], readOnly: ro(f[5]) || ro(f[sep+3])})
	}
	return ms, nil
}

// unescape undoes the kernel's \ooo for blanks, tabs, line breaks and backslashes.
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// hostShare: filesystems that show a folder of the host. No list of types
// can allow them.
func hostShare(fstype string) bool {
	switch fstype {
	case "9p", "drvfs", "virtiofs", "vboxsf", "prl_fs", "vmhgfs", "cifs", "smb3", "nfs", "nfs4":
		return true
	}
	return fstype == "fuse" || fstype == "fuseblk" || strings.HasPrefix(fstype, "fuse.") // not fusectl, the kernel's own
}

func (k Kind) allows(m mount) bool {
	if t, ok := k.Paths[m.path]; ok {
		return t == m.fstype && m.readOnly
	}
	if hostShare(m.fstype) || m.path == "/mnt" || strings.HasPrefix(m.path, "/mnt/") {
		return false
	}
	return slices.Contains(k.Types, m.fstype)
}

func (k Kind) checkMounts(ms []mount) error {
	var bad []string
	for _, m := range ms {
		if !k.allows(m) {
			bad = append(bad, fmt.Sprintf("%q (%s)", m.path, m.fstype))
		}
	}
	if len(bad) == 0 {
		return nil
	}
	more := ""
	if len(bad) > 1 {
		more = fmt.Sprintf(" and %d more", len(bad)-1)
	}
	return fmt.Errorf("%s%s is mounted here, which this guest shouldn't have: it may be a folder of the host. Take it out of the guest's settings and start the guest again", bad[0], more)
}

func (g *Guest) checkState(state string, ms []mount) error {
	f, err := g.host.StateFS(state)
	if err != nil {
		return fmt.Errorf("can't tell which disk %s is on: %w", state, err)
	}
	const want = "the state dir must be on the guest's own ext4, xfs or btrfs disk"
	if f.Magic != magicExt && f.Magic != magicXFS && f.Magic != magicBtrfs {
		return fmt.Errorf("%s is on another filesystem (magic %#x): %s", state, f.Magic, want)
	}
	i := slices.IndexFunc(ms, func(m mount) bool { return m.id == f.MountID })
	if i < 0 {
		return fmt.Errorf("the mount that %s is on isn't in %s: %s", state, mountinfo, want)
	}
	if t := ms[i].fstype; t != "ext4" && t != "xfs" && t != "btrfs" {
		return fmt.Errorf("%s is on %s: %s", state, t, want)
	}
	return nil
}

// DiskWarning is a line for the log when the guest's disk is larger than max:
// the runner keeps some of it free, but can't see that the host's is full.
func (g *Guest) DiskWarning(state string, max int64) string {
	f, err := g.host.StateFS(state)
	if err != nil || f.Size <= max {
		return "" // Check refuses a disk that can't be read
	}
	return fmt.Sprintf("the guest's disk may grow to %d GiB: if the host's disk is smaller, it can fill up without the runner seeing it. Make the guest's smaller, or set --max-disk", f.Size>>30)
}

// stateFS asks an open dir, not its path.
func stateFS(dir string) (FS, error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return FS{}, err
	}
	defer unix.Close(fd)
	var st unix.Statfs_t
	if err := unix.Fstatfs(fd, &st); err != nil {
		return FS{}, err
	}
	var sx unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &sx); err != nil {
		return FS{}, err
	}
	if sx.Mask&unix.STATX_MNT_ID == 0 {
		return FS{}, errors.New("this kernel doesn't say which mount a directory is on")
	}
	return FS{Magic: int64(st.Type), MountID: sx.Mnt_id, Size: int64(st.Blocks) * int64(st.Bsize)}, nil
}

// checkRoot: the runner's user must have no way to root, which in a guest
// can mount the host's folders.
func (g *Guest) checkRoot(ctx context.Context) error {
	h := g.host
	if h.UID == 0 {
		return errors.New("the runner runs as root: give it an account of its own")
	}
	groups, err := h.Groups()
	if err != nil {
		return fmt.Errorf("can't read the runner's groups: %w", err)
	}
	if h.GID == 0 {
		return errors.New("the runner's group is root's: give its account a group of its own")
	}
	for _, id := range groups {
		if id != h.GID {
			return fmt.Errorf("the runner's account is in group %d beside its own, and a group can be a way to root: take it out (sudo gpasswd -d <account> <group>; `id` names them), then restart the guest", id)
		}
	}
	status, err := h.read("/proc/self/status")
	if err != nil {
		return fmt.Errorf("can't read /proc/self/status: %w", err)
	}
	if !strings.Contains("\n"+status, "\nNoNewPrivs:\t1\n") {
		return errors.New("the runner must be started with NoNewPrivileges=yes in its systemd unit (or by setpriv --no-new-privs)")
	}
	for _, p := range h.sockets() {
		err := h.Dial(p)
		switch {
		case err == nil:
			return fmt.Errorf("%s answers the runner's account, and who can use it can become root: turn that program off in this guest", p)
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.ENOTDIR):
		default:
			return fmt.Errorf("can't tell whether %s answers the runner's account: %w", p, err)
		}
	}
	if now := h.Now(); now.Sub(g.sudoAt) >= sudoEvery { // also at first: sudoAt is zero
		if err := h.Sudo(ctx); err != nil {
			return err
		}
		g.sudoAt = now
	}
	return nil
}

// sockets are those of the programs that run containers, which give root to
// whoever may talk to them.
func (h *Host) sockets() []string {
	run := fmt.Sprintf("/run/user/%d/", h.UID)
	return []string{"/run/docker.sock", "/var/run/docker.sock", run + "docker.sock", "/run/podman/podman.sock", run + "podman/podman.sock",
		"/run/containerd/containerd.sock", "/run/crio/crio.sock", "/run/buildkit/buildkitd.sock",
		"/var/lib/lxd/unix.socket", "/var/snap/lxd/common/lxd/unix.socket", "/run/incus/unix.socket", "/var/lib/incus/unix.socket"}
}

func dialSocket(path string) error {
	c, err := net.DialTimeout("unix", path, dialTimeout)
	if err == nil {
		c.Close()
	}
	return err
}

func detectVM(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, virtTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemd-detect-virt", "--vm")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	// It prints "none" with exit code 1.
	if s := strings.TrimSpace(string(out)); s != "" && ctx.Err() == nil {
		return s, nil
	}
	return "", first(ctx.Err(), err, errors.New("it says nothing"))
}

// first is the first of errs that is one.
func first(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

var errSudo = errors.New("the runner's account can use sudo without a password: take that right away (look in /etc/sudoers and /etc/sudoers.d)")

// viaManager has the user's systemd start a program. It starts it without the
// runner's no_new_privs, as it would for whatever got out of the sandbox.
func viaManager(args ...string) []string {
	return append([]string{"systemd-run", "--user", "--pipe", "--wait", "--collect", "--quiet",
		"--property=RuntimeMaxSec=" + strconv.Itoa(int(sudoTimeout/time.Second)), "--"}, args...)
}

// sudoProbe asks sudo for root, without a password. It must be asked by way
// of the user manager: with the runner's own no_new_privs sudo always fails,
// whatever it would give to a program without.
func sudoProbe(ctx context.Context, via func(...string) []string, sudo string, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	// "asked" says that the script ran, "sudo N" how sudo ended.
	const script = `echo asked; PATH=/usr/sbin:/usr/bin:/sbin:/bin; LC_ALL=C; export PATH LC_ALL
command -v "$1" >/dev/null || { echo "sudo none"; exit 0; }
"$1" -n true 2>&1; echo "sudo $?"`
	argv := via("/bin/sh", "-c", script, "sh", sudo)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("asking sudo for root, by way of the user manager (systemd --user), gave no answer within %v", limit)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	last := lines[len(lines)-1]
	if err != nil || lines[0] != "asked" || !strings.HasPrefix(last, "sudo ") {
		return fmt.Errorf("the user manager (systemd --user) can't start a program, so whether sudo gives root is unknown: %v: %q", err, out.String())
	}
	said := strings.Join(lines[1:len(lines)-1], " ")
	switch last {
	case "sudo none":
		return nil
	case "sudo 0":
		return errSudo
	case "sudo 1":
		for _, no := range []string{"a password is required", "interactive authentication is required", "may not run sudo", "not in the sudoers file"} {
			if strings.Contains(said, no) {
				return nil
			}
		}
	}
	return fmt.Errorf("sudo gave an answer that isn't known (%s): %q", strings.TrimPrefix(last, "sudo "), said)
}
