// Package guest looks at the Linux that a runner is in, when that Linux is a
// guest made for the runner on a person's own computer. There a second
// wall stands between the sandbox and the person's files, and these checks
// see from inside that it has no hole: no folder of the host, no way to
// root. What can't be read is refused.
package guest

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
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
	VM   string // its mark: what systemd-detect-virt --vm prints
	// SharedMark: other machines have the mark too, so a runner without
	// --guest goes on there.
	SharedMark bool
	// Untried says why no runner may work in such a guest yet, or is empty. Only
	// Host.AllowUntried lifts that. When it goes, look at what tells people so:
	// Undeclared, the help of --guest, guest-setup and docs/Remote-runner.md.
	Untried string
	// Types are the filesystems that may be mounted, from a capture of a
	// real guest. Never one that shows a folder of the host.
	Types []string
	// Paths are mounts allowed beside those, by their exact path. Whose folder
	// it is can't be seen from inside: any of a listed type passes there. A
	// path may carry more than one mount (an autofs with the real filesystem
	// on top), so it has a list; a mount passes if any of it fits.
	Paths  map[string][]Listed
	marks  func(context.Context, *Host) error  // nil: VM is enough
	checks func(context.Context, *Guest) error // nil: the checks for every kind are enough
}

// Listed is what may be mounted at a path.
type Listed struct {
	Type     string
	Writable bool // never for a folder of the host
}

// Kinds are the guests that --guest names. A kind without a mount list
// refuses every guest: its list comes from a real one, not from a guess.
var Kinds = []Kind{
	{Name: "lima", VM: "apple", Untried: "no runner has worked on a real Mac yet", Types: limaTypes, Paths: limaPaths, marks: limaMarks, checks: limaChecks},
	{Name: "hyperv", VM: "microsoft", SharedMark: true, Types: hypervTypes, Paths: hypervPaths, marks: hypervMarks, checks: hypervChecks},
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
	VM       func(context.Context) (string, error)    // systemd-detect-virt --vm
	Account  func(ctx context.Context, gid int) error // nil: by the user database and sudo it has no way to root
	Dial     func(path string) error                  // connects to a unix socket
	StateFS  func(dir string) (FS, error)
	Now      func() time.Time

	AllowUntried bool // --guest-untried: a kind that is Untried passes that one refusal

	// For a kind with checks of its own.
	Container func(context.Context) (string, error) // systemd-detect-virt --container
	Getenv    func(string) string
	User      func() (string, error)              // the account's name
	Socket    func(family, kind, proto int) error // tries for such a socket, and does nothing with it
	Resolve   func(ctx context.Context, host string) (netip.Addr, error)
	Listen    func() (at netip.AddrPort, done func(), err error)                              // on 127.0.0.1
	Connect   func(family int, from netip.Addr, to netip.AddrPort, limit time.Duration) error // a stream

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
	virtTimeout    = 5 * time.Second
	accountTimeout = 15 * time.Second
	dialTimeout    = time.Second
)

// accountEvery is how often the account is asked about: each try of sudo is a
// line in the guest's log.
const accountEvery = time.Hour

// ThisHost is the machine that the runner is on.
func ThisHost() *Host {
	return &Host{
		Root: "/", UID: os.Getuid(), GID: os.Getgid(), Groups: os.Getgroups,
		VM:        func(ctx context.Context) (string, error) { return detectVirt(ctx, "--vm") },
		Container: func(ctx context.Context) (string, error) { return detectVirt(ctx, "--container") },
		Account: func(ctx context.Context, gid int) error {
			return askAccount(ctx, viaManager, programs{"sudo", "id", "getent"}, gid, accountTimeout)
		},
		Dial: dialSocket, StateFS: stateFS, Now: time.Now, kinds: Kinds,
		Getenv: os.Getenv, User: userName, Socket: openSocket, Resolve: resolve, Listen: listen, Connect: connect,
	}
}

func (h *Host) read(path string) (string, error) {
	b, err := os.ReadFile(filepath.Join(h.Root, path))
	return string(b), err
}

// dir are the names in a directory.
func (h *Host) dir(path string) ([]string, error) {
	es, err := os.ReadDir(filepath.Join(h.Root, path))
	if err != nil {
		return nil, err
	}
	names := make([]string, len(es))
	for i, e := range es {
		names[i] = e.Name()
	}
	return names, nil
}

func (h *Host) lstat(path string) (fs.FileInfo, error) { return os.Lstat(filepath.Join(h.Root, path)) }

func userName() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	return u.Username, nil
}

const osrelease = "/proc/sys/kernel/osrelease"

// Undeclared looks at a host whose runner has no --guest. A guest that the
// checks are for is refused, so that none goes without them unseen, if its
// mark is its alone: Hyper-V's is also that of a cloud machine and of WSL. Any
// other host, also one that can't be read, goes on as it is.
func (h *Host) Undeclared(ctx context.Context) error {
	vm, err := h.VM(ctx)
	if err != nil {
		return nil
	}
	for _, k := range h.kinds {
		if k.VM == vm && !k.SharedMark {
			return errors.New("this is a virtual machine on a Mac, and runners aren't ready for one: use a Linux machine that isn't on a Mac (docs/Remote-runner.md)")
		}
	}
	return nil
}

// Guest is a guest whose kind was declared and is the host's.
type Guest struct {
	Kernel   string // its release, as a runner may say it
	Reach    Reach  // for a kind whose firewall is checked
	Log      func(format string, a ...any)
	net      *network // nil until the firewall was first seen at work
	host     *Host
	kind     Kind
	askedAt  time.Time // when the account last had no way to root
	probedAt time.Time // when the guest's firewall was last seen at work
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
	if isWSL(h.Root) {
		return nil, fmt.Errorf("--guest=%s: this is WSL", name)
	}
	vm, err := h.VM(ctx)
	if err != nil {
		return nil, fmt.Errorf("--guest=%s: can't tell what this machine is: systemd-detect-virt: %v", name, err)
	}
	if vm != k.VM {
		return nil, fmt.Errorf("--guest=%s: systemd-detect-virt says %q here, not %q: make the guest as docs/Remote-runner.md says. Without --guest a runner checks nothing, so leave it out only on a machine that is no guest on somebody's own computer", name, vm, k.VM)
	}
	if k.marks != nil {
		if err := k.marks(ctx, h); err != nil {
			return nil, fmt.Errorf("--guest=%s: %w", name, err)
		}
	}
	if k.Untried != "" && !h.AllowUntried {
		return nil, fmt.Errorf("--guest=%s isn't ready: %s, so none starts in this version. Use a Linux machine that isn't on a Mac (docs/Remote-runner.md)", name, k.Untried)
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
	if err := g.checkRoot(ctx); err != nil {
		return err
	}
	if g.kind.checks != nil {
		return g.kind.checks(ctx, g)
	}
	return nil
}

const mountinfo = "/proc/self/mountinfo"

type mount struct {
	id       uint64
	path     string
	fstype   string
	readOnly bool
	super    []string // the filesystem's own options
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
		ms = append(ms, mount{id: id, path: unescape(f[4]), fstype: f[sep+1], readOnly: ro(f[5]) || ro(f[sep+3]), super: strings.Split(f[sep+3], ",")})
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
	if ls, ok := k.Paths[m.path]; ok {
		return slices.ContainsFunc(ls, func(l Listed) bool {
			return l.Type == m.fstype && (m.readOnly || l.Writable && !hostShare(m.fstype))
		})
	}
	// autofs: a place where something is mounted at its first use.
	if hostShare(m.fstype) || m.fstype == "autofs" || m.path == "/mnt" || strings.HasPrefix(m.path, "/mnt/") {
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
	return fmt.Errorf("%s%s is mounted here, which this guest shouldn't have. If it is a folder of the host, take it out of the guest's settings and start the guest again. If something that was installed in the guest brought it, such as a snap, take that out", bad[0], more)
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
	if statusField(status, "NoNewPrivs") != "1" {
		return errors.New("the runner must be started with NoNewPrivileges=yes in its systemd unit (or by setpriv --no-new-privs)")
	}
	for _, f := range []string{"CapEff", "CapPrm", "CapInh", "CapAmb"} {
		if v := statusField(status, f); v == "" || strings.Trim(v, "0") != "" {
			return fmt.Errorf("the runner must have no capabilities, and /proc/self/status has %s %q: take AmbientCapabilities= out of its systemd unit", f, v)
		}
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
	if now := h.Now(); now.Sub(g.askedAt) >= accountEvery { // also at first: askedAt is zero
		if err := h.Account(ctx, h.GID); err != nil {
			return err
		}
		g.askedAt = now
	}
	return nil
}

// statusField is the value on a field's own line of /proc/self/status, or "".
func statusField(status, field string) string {
	for _, l := range strings.Split(status, "\n") {
		if v, ok := strings.CutPrefix(l, field+":\t"); ok {
			return v
		}
	}
	return ""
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

func detectVirt(ctx context.Context, what string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, virtTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemd-detect-virt", what)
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

var errSudo = errors.New("the runner's account can use sudo without a password, for everything or for some commands: take that right away (look in /etc/sudoers and /etc/sudoers.d)")

// viaManager has the user's systemd start a program. It starts it without the
// runner's no_new_privs, as it would for whatever got out of the sandbox.
// Without --expand-environment=no (systemd 254 and later) it would put its own
// values into a script that says ${...} or $$.
func viaManager(args ...string) []string {
	return append([]string{"systemd-run", "--user", "--pipe", "--wait", "--collect", "--quiet",
		"--property=RuntimeMaxSec=" + strconv.Itoa(int(accountTimeout/time.Second)), "--expand-environment=no", "--"}, args...)
}

// programs are what askAccount starts.
type programs struct{ sudo, id, getent string }

// accountScript prints each answer, then "== mark name exit-code" on a line of its
// own. The mark is new each time, so nothing that sudo prints can be taken for one.
const accountScript = `LC_ALL=C; PATH=/usr/sbin:/usr/bin:/sbin:/bin; export LC_ALL PATH
mark=$5
ask() { k=$1; shift; "$@" 2>&1; printf '\n== %s %s %s\n' "$mark" "$k" "$?"; }
name=$("$2" -un)
ask name "$2" -un
ask groups "$2" -G "$name"
ask group "$3" group "$4"
ask accounts "$3" passwd
ask sudo command -v "$1"
if command -v "$1" >/dev/null; then
  ask root "$1" -n true
  ask rules "$1" -n -l
fi
ask end true`

type answer struct {
	text string
	code string
}

// askAccount looks for what the runner's own process doesn't show. sudo must be
// asked by way of the user manager: with the runner's own no_new_privs it
// always fails, whatever it would give to a program without. And the user
// database can name a group that the account got after the user manager
// began: a program that has no no_new_privs can enter it (sg).
func askAccount(ctx context.Context, via func(...string) []string, p programs, gid int, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	mark := rand.Text()
	argv := via("/bin/sh", "-c", accountScript, "sh", p.sudo, p.id, p.getent, strconv.Itoa(gid), mark)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("asking sudo and the user database, by way of the user manager (systemd --user), gave no answer within %v", limit)
	}
	said := map[string]answer{}
	var text []string
	for _, l := range strings.Split(out.String(), "\n") {
		if f := strings.Fields(l); len(f) == 4 && f[0] == "==" && f[1] == mark {
			said[f[2]] = answer{strings.TrimSpace(strings.Join(text, "\n")), f[3]}
			text = nil
		} else {
			text = append(text, l)
		}
	}
	if err != nil || said["end"].code != "0" {
		return fmt.Errorf("the user manager (systemd --user) can't start a program, so whether the account has a way to root is unknown: %v: %s", err, short(out.String()))
	}
	if said["sudo"].code == "0" {
		for _, q := range []string{"root", "rules"} { // -n true, and -n -l: exit code 0 as soon as one rule needs no password
			if err := sudoRefuses(said[q]); err != nil {
				return err
			}
		}
	}
	return ownGroup(said, gid)
}

// sudoRefuses is nil when sudo said that it gives nothing without a password.
func sudoRefuses(a answer) error {
	switch a.code {
	case "0":
		return errSudo
	case "1":
		for _, no := range []string{"a password is required", "interactive authentication is required", "may not run sudo", "not in the sudoers file"} {
			if strings.Contains(a.text, no) {
				return nil
			}
		}
	}
	return fmt.Errorf("sudo gave an answer that isn't known (%s): %s", a.code, short(a.text))
}

// ownGroup is nil when the user database has the account in one group, gid,
// that has its name and nobody else.
func ownGroup(said map[string]answer, gid int) error {
	name := said["name"].text
	if said["name"].code != "0" || name == "" {
		return fmt.Errorf("the user database has no name for the runner's account: %s", short(name))
	}
	groups := strings.Fields(said["groups"].text)
	if said["groups"].code != "0" || len(groups) == 0 {
		return fmt.Errorf("can't read the account's groups in the user database: %s", short(said["groups"].text))
	}
	own := strconv.Itoa(gid)
	for _, id := range groups {
		if id != own {
			return fmt.Errorf("the user database has the runner's account in group %s beside its own, and a group can be a way to root: take it out (sudo gpasswd -d <account> <group>; `id %s` names them)", id, short(name))
		}
	}
	g := strings.Split(said["group"].text, ":")
	if said["group"].code != "0" || len(g) != 4 || g[2] != own {
		return fmt.Errorf("can't read group %d, the runner's own, in the user database: %s", gid, short(said["group"].text))
	}
	const want = "give its account a group of its own, with its name and no other member"
	if g[0] != name {
		return fmt.Errorf("the runner's group is %s and its account is %s: %s", short(g[0]), short(name), want)
	}
	for _, m := range strings.Split(g[3], ",") {
		if m != "" && m != name {
			return fmt.Errorf("%s is in the runner's own group too: %s", short(m), want)
		}
	}
	if said["accounts"].code != "0" {
		return fmt.Errorf("can't read the accounts in the user database: %s", short(said["accounts"].text))
	}
	for _, l := range strings.Split(said["accounts"].text, "\n") {
		if f := strings.Split(l, ":"); len(f) > 3 && f[3] == own && f[0] != name {
			return fmt.Errorf("%s has the runner's own group too: %s", short(f[0]), want)
		}
	}
	return nil
}

// short is a program's words, quoted for one line of a log.
func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return strconv.Quote(s)
}
