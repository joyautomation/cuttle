package sandbox

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Bwrap runs a Spec under bubblewrap. Every profile gets (Render differs in
// some of it, see render.go):
//
//   - all namespaces unshared, nested user namespaces disabled, every
//     capability dropped, a new session, and death with its parent;
//   - the seccomp denylist of seccomp.go;
//   - a read-only /usr (with the /bin, /lib* links), a few /etc files and a
//     made-up /etc/passwd, group and hosts; a fresh /proc; a read-only /dev;
//   - /tmp, $HOME (/home/sandbox) and /dev/shm as size-capped tmpfs; the
//     root itself read-only;
//   - an environment built only from the profile's base and the Spec's Env,
//     with NAUT_BROWSER=none, so that naut check never looks for a browser;
//   - the Runner's tool binaries read-only at /opt/reef/bin, on PATH;
//   - a systemd user scope that caps CPU, memory and tasks (Scope; Start
//     refuses to run without it unless UnscopedForTests is set);
//   - a watchdog that kills the sandbox when its writable binds pass a size
//     cap, or their filesystem's free space falls below a floor (the
//     stopgap for a disk quota).
//
// A caller's bind is accepted only if, with every symlink resolved, it is
// the same path, it lies strictly under one of Roots, or it is exactly one
// of the Tools bound read-only. Paths with a .git component, under /run or
// under ~/.claude are refused whatever the roots say. The Runner opens each
// source without following symlinks, checks the path the open file really
// has, and hands bwrap the file descriptor, so a source swapped for a
// symlink after the check is never mounted. No bind's sandbox path may lie
// under another's.
//
// Forwards pass through a helper inside the sandbox: the reef binary
// itself (or the test binary), bound read-only and run under the name
// HelperName, which this package's init recognises. An In forward's
// socket is made by the Runner on the host and only its listening file
// descriptor enters the sandbox; an Out forward's socket file (never its
// directory) is bound in read-only. Either way the socket must sit in a
// 0700 directory of ours that no bind and no root covers.
type Bwrap struct {
	// Bwrap is the bubblewrap binary. Default: Reef's own copy at CopyPath
	// when it is there (Ubuntu, ubuntu.go), else "bwrap" on PATH.
	Bwrap string
	// Tools are host binaries (or directories) bound read-only at
	// /opt/reef/bin/<name>, e.g. "naut", "claude".
	Tools map[string]string
	// Browser is the folder of the browser that naut check opens a unit's
	// screens in, with BrowserLauncher in it; "" for none. It is bound in the
	// Render profile only. Not one of the Tools, which every profile gets.
	Browser string
	// Roots are the host directories under which a caller's binds may lie:
	// the per-run agent, gate and twin dirs. Not the whole state dir.
	Roots []string
	// Refuse lists paths no root may be or contain: the state dir, which
	// holds the store and every attachment.
	Refuse []string
	// Scope runs each sandbox in a systemd user scope with Limits: the only
	// cap on memory (the tmpfs mounts included) and tasks. Required.
	Scope bool
	// UnscopedForTests lets Start run without Scope, so with no memory or
	// task cap. Tests only, on hosts without a systemd user manager.
	UnscopedForTests bool
	// MinFreeBytes is the free-space floor: the watchdog kills a sandbox
	// when the filesystem of one of its writable binds has less free space
	// than this, and Start refuses below it. It bounds what DiskBytes can't
	// see, such as a file deleted while still open. Default 2 GiB.
	MinFreeBytes int64
	// Helper is the binary run inside as the forward helper. Default: this
	// process's own executable.
	Helper string
	// WatchEvery is the disk watchdog's period. Default 2 s.
	WatchEvery time.Duration
	// Logf gets what no run's result says: that a scope was never seen. May be nil.
	Logf func(format string, a ...any)

	// coreLimitForTests replaces the helper's core limit of 1, as N or
	// SOFT:HARD (tests only: the controls that show a core is dumped
	// without it, and that the helper's round check refuses either half).
	coreLimitForTests string
	// coreCheckHookForTests runs in CoreCheck after the dummy has died,
	// before the crash dirs are compared (tests only: it makes a file
	// appear there).
	coreCheckHookForTests func()
	// stopLimit replaces StopLimit for the checks (tests only).
	stopLimit time.Duration

	once    sync.Once
	cfgErr  error
	roots   []string
	tools   map[string]string // name -> resolved host path
	byPath  map[string]string // resolved host path -> name
	bwrap   string
	helper  string
	browser string // Browser, resolved
	homeDir string
}

var _ Runner = (*Bwrap)(nil)

// Paths inside every sandbox.
const (
	HelperName  = "reef-sandbox-init"
	helperPath  = "/.reef/" + HelperName
	ToolsDir    = "/opt/reef/bin"
	SandboxHome = "/home/sandbox"
	fwdDir      = "/.reef/fwd"
)

// Inside says whether this process runs in one of Bwrap's sandboxes: each has the helper.
func Inside() bool {
	_, err := os.Lstat(helperPath)
	return err == nil
}

// naut check opens a unit's screens in the browser that NAUT_BROWSER names,
// or else in one it finds on PATH, and prints what the page's script throws.
// The script is the agent's and can hold any file the sandbox can read, so no
// sandbox but Render gets a browser: with this value naut doesn't look for one.
const (
	browserEnv = "NAUT_BROWSER"
	noBrowser  = "none"
)

// Errors a Handle's Wait reports, with the exit code, when the sandbox was
// killed by something other than its own exit or Stop.
var (
	ErrOOM         = errors.New("sandbox: killed: out of memory")
	ErrDiskCap     = errors.New("sandbox: killed: its writable dirs passed their size cap, or their filesystem its free-space floor")
	ErrScopeKilled = errors.New("sandbox: killed by its scope")
)

// ToolPlaceError is a tool that lies where nothing is bound from. The host can run a sandbox:
// the program has to be moved.
type ToolPlaceError struct {
	Tool string
	Err  error
}

func (e *ToolPlaceError) Error() string { return fmt.Sprintf("sandbox: tool %s: %v", e.Tool, e.Err) }
func (e *ToolPlaceError) Unwrap() error { return e.Err }

// Limits defaults per profile.
var defaultLimits = map[Profile]Limits{
	Agent:  {CPUQuotaPercent: 200, MemoryBytes: 4 << 30, TasksMax: 512, TmpBytes: 512 << 20, DiskBytes: 1 << 30, DiskFiles: 100000},
	Gate:   {CPUQuotaPercent: 200, MemoryBytes: 2 << 30, TasksMax: 512, TmpBytes: 512 << 20, DiskBytes: 1 << 30, DiskFiles: 100000},
	Twin:   {CPUQuotaPercent: 100, MemoryBytes: 1 << 30, TasksMax: 256, TmpBytes: 256 << 20, DiskBytes: 512 << 20, DiskFiles: 50000},
	Render: {CPUQuotaPercent: 200, MemoryBytes: 2 << 30, TasksMax: 512, TmpBytes: 512 << 20},
}

// RenderMemory is the most memory that one render may take.
func RenderMemory() int64 { return defaultLimits[Render].MemoryBytes }

// TwinMemory is the most memory that one unit of a twin may take.
func TwinMemory() int64 { return defaultLimits[Twin].MemoryBytes }

func (l Limits) withDefaults(p Profile) Limits {
	d := defaultLimits[p]
	if l.CPUQuotaPercent == 0 {
		l.CPUQuotaPercent = d.CPUQuotaPercent
	}
	if l.MemoryBytes == 0 {
		l.MemoryBytes = d.MemoryBytes
	}
	if l.TasksMax == 0 {
		l.TasksMax = d.TasksMax
	}
	if l.TmpBytes == 0 {
		l.TmpBytes = d.TmpBytes
	}
	if l.DiskBytes == 0 {
		l.DiskBytes = d.DiskBytes
	}
	if l.DiskFiles == 0 {
		l.DiskFiles = d.DiskFiles
	}
	return l
}

// canonical returns p with every symlink resolved, and an error unless that
// is p itself (cleaned).
func canonical(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("not absolute: %q", p)
	}
	c := filepath.Clean(p)
	r, err := filepath.EvalSymlinks(c)
	if err != nil {
		return "", err
	}
	if r != c {
		return "", fmt.Errorf("%q has a symlink in it (resolves to %q)", p, r)
	}
	return c, nil
}

func under(p, dir string) bool {
	return dir == "/" || strings.HasPrefix(p, dir+"/")
}

func hasGitComponent(p string) bool {
	for _, c := range strings.Split(p, "/") {
		if strings.EqualFold(c, ".git") {
			return true
		}
	}
	return false
}

// alwaysRefused reports a host path no bind or root may touch.
func (b *Bwrap) alwaysRefused(p string) error {
	copyDir := filepath.Dir(CopyPath)
	switch {
	case b.browser != "" && (p == b.browser || under(p, b.browser) || under(b.browser, p)):
		return fmt.Errorf("%q is, holds or is in the browser's folder, which only the render profile gets", p)
	case hasGitComponent(p):
		return fmt.Errorf("%q has a .git component", p)
	case p == "/run" || under(p, "/run"):
		return fmt.Errorf("%q is under /run", p)
	case p == filepath.Join(b.homeDir, ".claude") || under(p, filepath.Join(b.homeDir, ".claude")):
		return fmt.Errorf("%q is under ~/.claude", p)
	case p == copyDir || under(p, copyDir) || under(copyDir, p):
		return fmt.Errorf("%q is, holds or is in %s, where Reef's copy of bubblewrap is", p, copyDir)
	}
	return nil
}

// notBoundEverywhere refuses a browser's folder that is, holds or is in
// something every profile binds: the agent's sandbox would have it too.
func (b *Bwrap) notBoundEverywhere(dir string) error {
	bound := append([]string{usrDir, b.helper}, rootDirs...)
	for _, f := range etcFiles {
		bound = append(bound, "/etc/"+f)
	}
	for _, p := range bound {
		real, err := filepath.EvalSymlinks(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if dir == real || under(dir, real) || under(real, dir) {
			return fmt.Errorf("%q is, holds or is in %s, which every sandbox gets", dir, p)
		}
	}
	return nil
}

func (b *Bwrap) config() error {
	b.once.Do(func() { b.cfgErr = b.loadConfig() })
	return b.cfgErr
}

func (b *Bwrap) loadConfig() error {
	if !b.Scope && !b.UnscopedForTests {
		return errors.New("sandbox: Scope is off: a sandbox without its systemd scope has no memory or task cap")
	}
	// $HOME is needed to refuse it and ~/.claude: no home, no sandbox.
	h, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(h) {
		return fmt.Errorf("sandbox: no home directory to keep out (%v)", err)
	}
	if b.homeDir, err = filepath.EvalSymlinks(h); err != nil {
		return fmt.Errorf("sandbox: home directory: %w", err)
	}
	var p string
	if b.Bwrap == "" {
		p, err = findBwrap()
	} else {
		p, err = exec.LookPath(b.Bwrap)
	}
	if err != nil {
		return fmt.Errorf("sandbox: bubblewrap: %w", err)
	}
	// It is started in /, where a relative path would name another file.
	if b.bwrap, err = filepath.Abs(p); err != nil {
		return fmt.Errorf("sandbox: bubblewrap: %w", err)
	}
	b.helper = b.Helper
	if b.helper == "" {
		if b.helper, err = os.Executable(); err != nil {
			return fmt.Errorf("sandbox: the helper binary: %w", err)
		}
	}
	if b.helper, err = filepath.EvalSymlinks(b.helper); err != nil {
		return fmt.Errorf("sandbox: the helper binary: %w", err)
	}
	if b.Browser != "" {
		br, err := canonical(b.Browser)
		if err != nil {
			return fmt.Errorf("sandbox: the browser: %w", err)
		}
		if err := b.alwaysRefused(br); err != nil {
			return fmt.Errorf("sandbox: the browser: %w", err)
		}
		if br == b.homeDir || under(b.homeDir, br) {
			return fmt.Errorf("sandbox: the browser's folder %q is $HOME or holds it", br)
		}
		if err := b.notBoundEverywhere(br); err != nil {
			return fmt.Errorf("sandbox: the browser: %w", err)
		}
		// Set last: from here on no root, tool or bind may touch it.
		b.browser = br
	}
	var refuse []string
	for _, r := range b.Refuse {
		c := filepath.Clean(r)
		if rr, err := filepath.EvalSymlinks(c); err == nil {
			c = rr
		}
		refuse = append(refuse, c)
	}
	for _, r := range b.Roots {
		c, err := canonical(r)
		if err != nil {
			return fmt.Errorf("sandbox: root: %w", err)
		}
		if err := b.alwaysRefused(c); err != nil {
			return fmt.Errorf("sandbox: root: %w", err)
		}
		if c == b.homeDir || under(b.homeDir, c) {
			return fmt.Errorf("sandbox: root %q is $HOME or holds it", c)
		}
		for _, x := range refuse {
			if c == x || under(x, c) {
				return fmt.Errorf("sandbox: root %q is or holds the refused path %q", c, x)
			}
		}
		b.roots = append(b.roots, c)
	}
	b.tools = map[string]string{}
	b.byPath = map[string]string{}
	for name, hp := range b.Tools {
		if name == "" || strings.ContainsAny(name, "/\x00") || name == "." || name == ".." {
			return fmt.Errorf("sandbox: tool name %q", name)
		}
		r, err := filepath.EvalSymlinks(hp)
		if err != nil {
			return fmt.Errorf("sandbox: tool %s: %w", name, err)
		}
		if err := b.alwaysRefused(r); err != nil {
			return &ToolPlaceError{Tool: name, Err: err}
		}
		b.tools[name] = r
		b.byPath[r] = name
	}
	return nil
}

var reservedDst = []string{"/usr", "/etc", "/proc", "/dev", "/sys", "/run", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/.reef", "/opt/reef"}

func checkDst(d string) error {
	if !filepath.IsAbs(d) || filepath.Clean(d) != d || d == "/" {
		return fmt.Errorf("sandbox path %q must be absolute, clean and not /", d)
	}
	for _, r := range reservedDst {
		if d == r || under(d, r) {
			return fmt.Errorf("sandbox path %q is under the reserved %s", d, r)
		}
	}
	return nil
}

// openSrc opens a host path without following a symlink in its last
// component, and returns the file with the path it really has: the kernel's
// own name for the open file, read back from /proc/self/fd. A symlink
// anywhere in p makes that differ from p. The checks then run on the real
// path, and bwrap mounts the open file (--bind-fd), never the path, so a
// source renamed or swapped for a symlink after the check changes nothing.
func openSrc(p string) (*os.File, string, unix.Stat_t, error) {
	var st unix.Stat_t
	if !filepath.IsAbs(p) {
		return nil, "", st, fmt.Errorf("not absolute: %q", p)
	}
	fd, err := unix.Open(p, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", st, &fs.PathError{Op: "open", Path: p, Err: err}
	}
	f := os.NewFile(uintptr(fd), p)
	real, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
	if err == nil {
		err = unix.Fstat(fd, &st)
	}
	if err != nil {
		f.Close()
		return nil, "", st, err
	}
	if real != filepath.Clean(p) {
		f.Close()
		return nil, "", st, fmt.Errorf("%q has a symlink in it (it is %q)", p, real)
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		f.Close()
		return nil, "", st, fmt.Errorf("%q is a symlink", p)
	}
	return f, real, st, nil
}

// openBind opens a caller's bind and applies the rule in Bwrap's doc to
// the path the open file really has.
func (b *Bwrap) openBind(bd Bind, rw bool) (mount, error) {
	if err := checkDst(bd.Dst); err != nil {
		return mount{}, err
	}
	f, src, st, err := openSrc(bd.Src)
	if err != nil {
		return mount{}, fmt.Errorf("bind %s: %w", bd.Dst, err)
	}
	m := mount{Bind: Bind{Src: src, Dst: bd.Dst}, rw: rw, file: f}
	fail := func(err error) (mount, error) {
		f.Close()
		return mount{}, fmt.Errorf("bind %s: %w", bd.Dst, err)
	}
	if err := b.alwaysRefused(src); err != nil {
		return fail(err)
	}
	if _, ok := b.byPath[src]; ok {
		if rw {
			return fail(errors.New("a tool binary is bound read-only only"))
		}
		return m, nil
	}
	for _, r := range b.roots {
		if under(src, r) {
			if rw && st.Mode&unix.S_IFMT != unix.S_IFDIR {
				return fail(errors.New("a writable bind must be a directory"))
			}
			return m, nil
		}
	}
	return fail(fmt.Errorf("%q is not under a sandbox root and is not a tool", src))
}

// checkSocketDir checks the directory a forward's socket lives in: ours,
// 0700, with no symlink in its path, and outside every bind and root.
func (b *Bwrap) checkSocketDir(sock string, binds []Bind) error {
	if !filepath.IsAbs(sock) || filepath.Clean(sock) != sock {
		return fmt.Errorf("socket %q must be absolute and clean", sock)
	}
	dir, err := canonical(filepath.Dir(sock))
	if err != nil {
		return fmt.Errorf("socket dir: %w", err)
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, _ := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 || st == nil || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("socket dir %q must be a 0700 directory of ours", dir)
	}
	for _, r := range b.roots {
		if dir == r || under(dir, r) || under(r, dir) {
			return fmt.Errorf("socket %q is inside the sandbox root %q", sock, r)
		}
	}
	for _, bd := range binds {
		if dir == bd.Src || under(dir, bd.Src) || under(bd.Src, dir) {
			return fmt.Errorf("socket %q is inside the bind of %q", sock, bd.Src)
		}
	}
	return nil
}

func isOurSocket(p string) error {
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	st, _ := fi.Sys().(*syscall.Stat_t)
	if fi.Mode()&fs.ModeSocket == 0 || st == nil || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%q is not a unix socket of ours", p)
	}
	return nil
}

// mount is a checked bind, with its source open.
type mount struct {
	Bind
	rw   bool
	file *os.File
	fd   int // the file's number in bwrap, once Start has placed it
}

// plan is a checked Spec, ready to run. Its open files are closed by
// close, on every path.
type plan struct {
	spec   Spec
	limits Limits
	mounts []mount
	ins    []Forward
	outs   []mount // Out forwards' sockets, opened; Dst inside fwdDir
	outFwd []Forward
	fixed  []mount // the helper and the tools, opened; read-only
}

func (p *plan) close() {
	for _, m := range p.mounts {
		m.file.Close()
	}
	for _, m := range p.outs {
		m.file.Close()
	}
	for _, m := range p.fixed {
		m.file.Close()
	}
}

// checkNoNesting refuses a sandbox path under another's: bwrap makes the
// inner mount point inside the outer bind, following a symlink planted
// there by whoever can write the outer tree, out to the host.
func checkNoNesting(ms []mount) error {
	for _, a := range ms {
		for _, b := range ms {
			if under(a.Dst, b.Dst) {
				return fmt.Errorf("sandbox: %s is under the bind at %s", a.Dst, b.Dst)
			}
		}
	}
	return nil
}

func (b *Bwrap) check(spec Spec) (*plan, error) {
	if _, ok := defaultLimits[spec.Profile]; !ok {
		return nil, fmt.Errorf("sandbox: unknown profile %q", spec.Profile)
	}
	if len(spec.Argv) == 0 || !filepath.IsAbs(spec.Argv[0]) {
		return nil, errors.New("sandbox: Argv[0] must be an absolute path inside the sandbox")
	}
	if spec.Dir != "" && (!filepath.IsAbs(spec.Dir) || filepath.Clean(spec.Dir) != spec.Dir) {
		return nil, fmt.Errorf("sandbox: Dir %q must be absolute and clean", spec.Dir)
	}
	if (spec.TokenPipe != nil || len(spec.Hosts) > 0) && spec.Profile != Agent {
		return nil, errors.New("sandbox: TokenPipe and Hosts are the agent profile's only")
	}
	if spec.TokenPipe != nil && !hasOut(spec.Forwards) {
		return nil, errors.New("sandbox: a TokenPipe needs an Out forward: its first connection is where the helper checks the pipe")
	}
	for _, h := range spec.Hosts {
		if !hostRE.MatchString(h) || h == "localhost" {
			return nil, fmt.Errorf("sandbox: host name %q", h)
		}
	}
	for k, v := range spec.Env {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
			return nil, fmt.Errorf("sandbox: bad env %q", k)
		}
		if k == "PATH" {
			return nil, errors.New("sandbox: PATH is the profile's")
		}
		// Empty is refused too: naut takes it for unset and looks on PATH.
		if want := browserFor(spec.Profile); k == browserEnv && v != want {
			return nil, fmt.Errorf("sandbox: %s can only be %q, not %q", browserEnv, want, v)
		}
	}
	if spec.Profile == Render {
		if err := b.checkRender(spec); err != nil {
			return nil, err
		}
	}
	p := &plan{spec: spec, limits: spec.Limits.withDefaults(spec.Profile)}
	ok := false
	defer func() {
		if !ok {
			p.close()
		}
	}()
	dsts := map[string]bool{}
	for _, list := range []struct {
		in []Bind
		rw bool
	}{{spec.ReadOnly, false}, {spec.ReadWrite, true}} {
		for _, bd := range list.in {
			m, err := b.openBind(bd, list.rw)
			if err != nil {
				return nil, fmt.Errorf("sandbox: %w", err)
			}
			p.mounts = append(p.mounts, m)
			if _, tool := b.byPath[m.Src]; spec.Profile == Render && (tool || slices.Contains(b.roots, m.Src)) {
				return nil, fmt.Errorf("sandbox: bind %s: the render profile binds no tool and no whole root: a page can print what is in there", m.Dst)
			}
			if dsts[m.Dst] {
				return nil, fmt.Errorf("sandbox: two binds at %s", m.Dst)
			}
			dsts[m.Dst] = true
		}
	}
	if err := checkNoNesting(p.mounts); err != nil {
		return nil, err
	}
	var all []Bind
	for _, m := range p.mounts {
		all = append(all, m.Bind)
	}
	ports := map[int]bool{}
	for _, f := range spec.Forwards {
		if f.Port < 1 || f.Port > 65535 || ports[f.Port] {
			return nil, fmt.Errorf("sandbox: forward port %d", f.Port)
		}
		ports[f.Port] = true
		if err := b.checkSocketDir(f.Socket, all); err != nil {
			return nil, fmt.Errorf("sandbox: forward: %w", err)
		}
		switch f.Dir {
		case In:
			p.ins = append(p.ins, f)
		case Out:
			sf, _, st, err := openSrc(f.Socket)
			if err != nil {
				return nil, fmt.Errorf("sandbox: forward: %w", err)
			}
			p.outs = append(p.outs, mount{Bind: Bind{Src: f.Socket, Dst: fmt.Sprintf("%s/out-%d.sock", fwdDir, len(p.outs))}, file: sf})
			if st.Mode&unix.S_IFMT != unix.S_IFSOCK || int(st.Uid) != os.Getuid() {
				return nil, fmt.Errorf("sandbox: forward: %q is not a unix socket of ours", f.Socket)
			}
			p.outFwd = append(p.outFwd, f)
		default:
			return nil, fmt.Errorf("sandbox: forward direction %q", f.Dir)
		}
	}
	// The helper and the tools, opened like the binds: what was resolved
	// at config time is what gets mounted.
	fixed := []Bind{{Src: b.helper, Dst: helperPath}}
	names := make([]string, 0, len(b.tools))
	for n := range b.tools {
		if spec.Profile == Render && n != "naut" {
			continue
		}
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fixed = append(fixed, Bind{Src: b.tools[n], Dst: ToolsDir + "/" + n})
	}
	if spec.Profile == Render {
		fixed = append(fixed, Bind{Src: b.browser, Dst: BrowserDir})
	}
	for _, bd := range fixed {
		f, _, _, err := openSrc(bd.Src)
		if err != nil {
			return nil, fmt.Errorf("sandbox: %s: %w", bd.Dst, err)
		}
		p.fixed = append(p.fixed, mount{Bind: bd, file: f})
	}
	if spec.Profile == Render {
		if err := checkBrowserDir(p.fixed[len(p.fixed)-1].file, b.browser); err != nil {
			return nil, err
		}
	}
	ok = true
	return p, nil
}

// Start implements Runner.
func (b *Bwrap) Start(ctx context.Context, spec Spec) (Handle, error) {
	if err := b.config(); err != nil {
		return nil, err
	}
	p, err := b.check(spec)
	if err != nil {
		return nil, err
	}
	defer p.close() // bwrap has its own copies once it has started
	if testHookChecked != nil {
		testHookChecked(p)
	}
	floor := b.minFree()
	// The watchdog's own copies of the writable binds' open sources: it
	// measures what was mounted, never a path that may have changed since.
	var watched []*os.File
	defer func() {
		if watched != nil { // not handed to the watchdog
			for _, f := range watched {
				f.Close()
			}
		}
	}()
	for _, m := range p.mounts {
		if !m.rw {
			continue
		}
		fd, err := unix.FcntlInt(m.file.Fd(), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			return nil, err
		}
		f := os.NewFile(uintptr(fd), m.Src)
		watched = append(watched, f)
		if free, err := freeBytes(f); err != nil {
			return nil, fmt.Errorf("sandbox: statfs %s: %w", m.Src, err)
		} else if free < floor {
			return nil, fmt.Errorf("sandbox: %s's filesystem has %d bytes free, below the floor of %d", m.Src, free, floor)
		}
	}
	tmp, err := filepath.Abs(os.TempDir()) // bubblewrap gets paths in it, and is started in /
	if err != nil {
		return nil, err
	}
	rt, err := os.MkdirTemp(tmp, "reef-sbx-")
	if err != nil {
		return nil, err
	}
	h := &bwrapHandle{rt: rt, done: make(chan struct{}), watchStop: make(chan struct{})}
	ok := false
	defer func() {
		if !ok {
			if h.ctl != nil {
				h.ctl.Close()
			}
			h.cleanup()
		}
	}()

	var extra []*os.File
	closeExtra := func() {
		for _, f := range extra {
			f.Close()
		}
	}
	defer closeExtra()

	// fd 3: the seccomp program.
	prog, err := seccompProgram(spec.Profile)
	if err != nil {
		return nil, err
	}
	pf := filepath.Join(rt, "seccomp.bpf")
	if err := os.WriteFile(pf, prog, 0o600); err != nil {
		return nil, err
	}
	sf, err := os.Open(pf)
	if err != nil {
		return nil, err
	}
	extra = append(extra, sf)
	// fd 4: the control pipe (a byte T asks the helper to SIGTERM, and its close ends the
	// sandbox). Nobody else gets the write end: it is close-on-exec.
	cr, cw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	extra = append(extra, cr)
	h.ctl = cw
	// fd 5...: the In forwards' listeners.
	helperArgs := []string{helperPath, "--ctl", "4"}
	if b.coreLimitForTests != "" {
		helperArgs = append(helperArgs, "--core-limit", b.coreLimitForTests)
	}
	if spec.Profile == Render {
		helperArgs = append(helperArgs, "--oom-score-adj", strconv.Itoa(renderOOMScore))
	}
	if spec.TokenPipe != nil {
		// Our own copy, closed with the others once bwrap has started; the
		// caller's stays the caller's.
		fd, err := unix.FcntlInt(spec.TokenPipe.Fd(), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			return nil, fmt.Errorf("sandbox: token pipe: %w", err)
		}
		helperArgs = append(helperArgs, "--token-fd", strconv.Itoa(3+len(extra)))
		extra = append(extra, os.NewFile(uintptr(fd), "token-pipe"))
	}
	for _, f := range p.ins {
		if fi, err := os.Lstat(f.Socket); err == nil {
			if fi.Mode()&fs.ModeSocket == 0 {
				return nil, fmt.Errorf("sandbox: %q exists and is not a socket", f.Socket)
			}
			os.Remove(f.Socket)
		}
		l, err := net.Listen("unix", f.Socket)
		if err != nil {
			return nil, err
		}
		h.sockets = append(h.sockets, f.Socket)
		lf, err := l.(*net.UnixListener).File()
		l.(*net.UnixListener).SetUnlinkOnClose(false)
		l.Close()
		if err != nil {
			return nil, err
		}
		helperArgs = append(helperArgs, "--in", fmt.Sprintf("%d:%d", 3+len(extra), f.Port))
		extra = append(extra, lf)
	}

	// Then the binds' sources, open: bwrap mounts these, not paths.
	for i := range p.mounts {
		p.mounts[i].fd = 3 + len(extra)
		extra = append(extra, p.mounts[i].file)
	}
	for i := range p.fixed {
		p.fixed[i].fd = 3 + len(extra)
		extra = append(extra, p.fixed[i].file)
	}
	for i := range p.outs {
		p.outs[i].fd = 3 + len(extra)
		extra = append(extra, p.outs[i].file)
		helperArgs = append(helperArgs, "--out", fmt.Sprintf("%d:%s", p.outFwd[i].Port, p.outs[i].Dst))
	}

	args, err := b.args(p, rt)
	if err != nil {
		return nil, err
	}
	for _, m := range p.outs {
		args = append(args, "--ro-bind-fd", strconv.Itoa(m.fd), m.Dst)
	}
	args = append(args, "--seccomp", "3", "--remount-ro", "/dev", "--remount-ro", "/", "--")
	args = append(args, helperArgs...)
	args = append(args, "--")
	args = append(args, spec.Argv...)

	argv := append([]string{b.bwrap}, args...)
	if b.Scope {
		h.unit = "reef-" + string(spec.Profile) + "-" + randHex(6)
		l := p.limits
		scope := []string{"systemd-run", "--user", "--scope", "--quiet", "--unit", h.unit,
			"-p", "CPUQuota=" + strconv.Itoa(l.CPUQuotaPercent) + "%",
			"-p", "MemoryMax=" + strconv.FormatInt(l.MemoryBytes, 10),
			"-p", "MemorySwapMax=0",
			"-p", "TasksMax=" + strconv.Itoa(l.TasksMax),
			"--"}
		argv = append(scope, argv...)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = outerEnv()
	cmd.Dir = "/" // the sandbox can read bubblewrap's PWD: not where Reef was started
	cmd.Stdin, cmd.Stdout, cmd.Stderr = spec.Stdin, spec.Stdout, spec.Stderr
	cmd.ExtraFiles = extra
	// A signal to Reef's own group (Ctrl-C in a terminal) is Reef's to act on: Stop ends the sandbox.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("sandbox: start: %w", err)
	}
	h.cmd = cmd
	ok = true
	closeExtra()
	extra = nil

	if h.unit != "" {
		go h.findScope("/proc/"+strconv.Itoa(cmd.Process.Pid), "/sys/fs/cgroup", func() { b.logUnseen(h) })
	}
	go h.watch(watched, p.limits, floor, b.watchEvery())
	watched = nil
	go func() {
		killRest(cmd.Process.Pid)
		// Before Wait, which waits for whoever holds the output: a sandbox that has left the
		// group and isn't bound to bubblewrap yet ends itself now.
		h.ctl.Close()
		h.err = cmd.Wait()
		close(h.watchStop)
		if h.unit != "" {
			h.scopeResult = scopeResult(h.unit)
		}
		h.cleanup()
		close(h.done)
	}()
	go func() {
		select {
		case <-ctx.Done():
			h.Stop(DefaultGrace)
		case <-h.done:
		}
	}()
	return h, nil
}

// Check runs /bin/true in each profile, so a host that can't run the
// sandboxes (no bubblewrap, user namespaces off, no systemd user manager
// with Scope) is found at startup rather than at the first request. When
// Ubuntu's limit on user namespaces is why, the error says so and names the
// setup that fixes it. Render isn't tried: without it all else still works.
func (b *Bwrap) Check(ctx context.Context) error {
	for _, p := range []Profile{Agent, Gate, Twin} {
		var out strings.Builder
		h, err := b.Start(ctx, Spec{Profile: p, Argv: []string{"/bin/true"}, Stdout: &out, Stderr: &out})
		if err != nil {
			return err
		}
		code, err := WaitOrEnd(ctx, h, 0, cmp.Or(b.stopLimit, StopLimit))
		if errors.Is(err, ErrLeft) {
			return err // out may still be written to
		}
		if code != 0 || err != nil {
			return b.explain(ctx, fmt.Errorf("sandbox: the %s profile can't run here (exit %d, %v): %s", p, code, err, strings.TrimSpace(out.String())))
		}
	}
	return nil
}

// testHookChecked, when set, runs between the checks and bwrap's start.
var testHookChecked func(*plan)

func (b *Bwrap) minFree() int64 {
	if b.MinFreeBytes > 0 {
		return b.MinFreeBytes
	}
	return 2 << 30
}

// freeBytes is the space an unprivileged writer has left on the
// filesystem of an open file.
func freeBytes(f *os.File) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Fstatfs(int(f.Fd()), &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * st.Bsize, nil
}

// floorEvery is how often the watchdog checks the free-space floor: often,
// since a fast disk writes gigabytes between two walks.
const floorEvery = 100 * time.Millisecond

func (b *Bwrap) watchEvery() time.Duration {
	if b.WatchEvery > 0 {
		return b.WatchEvery
	}
	return 2 * time.Second
}

// outerEnv is the environment of systemd-run and bwrap themselves. The
// sandbox's own environment is set with --clearenv and --setenv.
func outerEnv() []string {
	env := []string{"PATH=/usr/bin:/bin", "PWD=/"}
	for _, k := range []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// The host's own files that every profile binds read-only: /usr, the folders
// beside it (often links into it), and these of /etc, when they exist.
const usrDir = "/usr"

// HostPaths are the machine's own paths that every sandbox can read, besides what a run
// mounts: a secret is in none of them.
func HostPaths() []string {
	out := append([]string{usrDir}, rootDirs...)
	for _, f := range etcFiles {
		out = append(out, "/etc/"+f)
	}
	return out
}

var rootDirs = []string{"/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32"}

var etcFiles = []string{"ld.so.cache", "ld.so.conf", "ld.so.conf.d", "nsswitch.conf", "localtime", "alternatives", "ssl/certs", "ca-certificates"}

func (b *Bwrap) args(p *plan, rt string) ([]string, error) {
	l := p.limits
	uid, gid := os.Getuid(), os.Getgid()
	files := map[string]string{
		"passwd": fmt.Sprintf("sandbox:x:%d:%d:sandbox:%s:/bin/sh\n", uid, gid, SandboxHome),
		"group":  fmt.Sprintf("sandbox:x:%d:\n", gid),
		"hosts":  "127.0.0.1 localhost\n::1 localhost\n",
	}
	for _, h := range p.spec.Hosts {
		files["hosts"] += "127.0.0.1 " + h + "\n"
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(rt, name), []byte(body), 0o644); err != nil {
			return nil, err
		}
	}
	a := []string{
		"--unshare-all", "--unshare-user",
		"--die-with-parent", "--new-session", "--cap-drop", "ALL",
		"--hostname", "sandbox", "--clearenv",
		"--ro-bind", usrDir, usrDir,
	}
	if p.spec.Profile != Render {
		a = append(a, "--disable-userns")
	}
	for _, d := range rootDirs {
		fi, err := os.Lstat(d)
		switch {
		case err != nil:
		case fi.Mode()&fs.ModeSymlink != 0:
			t, err := os.Readlink(d)
			if err != nil {
				return nil, err
			}
			a = append(a, "--symlink", t, d)
		case fi.IsDir():
			a = append(a, "--ro-bind", d, d)
		}
	}
	// /dev is bwrap's own tmpfs, remounted read-only at the end (Start);
	// /dev/shm, the one place in it to write, is capped like /tmp.
	a = append(a, "--proc", "/proc", "--dev", "/dev",
		"--size", strconv.FormatInt(l.TmpBytes, 10), "--tmpfs", "/dev/shm",
		"--size", strconv.FormatInt(l.TmpBytes, 10), "--tmpfs", "/tmp",
		"--size", strconv.FormatInt(l.TmpBytes, 10), "--tmpfs", SandboxHome,
		"--dir", "/etc")
	if p.spec.Profile == Render {
		m, err := renderArgs(rt)
		if err != nil {
			return nil, err
		}
		a = append(a, m...)
	}
	for _, f := range etcFiles {
		a = append(a, "--ro-bind-try", "/etc/"+f, "/etc/"+f)
	}
	for _, name := range []string{"passwd", "group", "hosts"} {
		a = append(a, "--ro-bind", filepath.Join(rt, name), "/etc/"+name)
	}
	for _, m := range p.fixed {
		a = append(a, "--ro-bind-fd", strconv.Itoa(m.fd), m.Dst)
	}
	ms := append([]mount(nil), p.mounts...)
	sort.SliceStable(ms, func(i, j int) bool { return ms[i].Dst < ms[j].Dst })
	for _, m := range ms {
		if m.rw {
			a = append(a, "--bind-fd", strconv.Itoa(m.fd), m.Dst)
		} else {
			a = append(a, "--ro-bind-fd", strconv.Itoa(m.fd), m.Dst)
		}
	}
	env := map[string]string{
		"PATH":   ToolsDir + ":/usr/bin:/bin",
		"HOME":   SandboxHome,
		"TMPDIR": "/tmp",
		"USER":   "sandbox",
		"LANG":   "C.UTF-8",
	}
	for k, v := range p.spec.Env {
		env[k] = v
	}
	env[browserEnv] = browserFor(p.spec.Profile)
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		a = append(a, "--setenv", k, env[k])
	}
	dir := p.spec.Dir
	if dir == "" {
		dir = SandboxHome
	}
	a = append(a, "--chdir", dir)
	return a, nil
}

var hostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

func hasOut(fs []Forward) bool {
	for _, f := range fs {
		if f.Dir == Out {
			return true
		}
	}
	return false
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

type bwrapHandle struct {
	cmd         *exec.Cmd
	ctl         *os.File
	rt          string
	sockets     []string
	unit        string
	done        chan struct{}
	watchStop   chan struct{}
	err         error
	scopeResult string

	mu       sync.Mutex
	diskKill bool
	stopped  bool
	scopeDir string // the scope's cgroup, once findScope has seen it
}

func (h *bwrapHandle) cleanup() {
	for _, s := range h.sockets {
		if isOurSocket(s) == nil {
			os.Remove(s)
		}
	}
	os.RemoveAll(h.rt)
}

// Wait implements Handle. When the sandbox was killed by its memory cap,
// its disk watchdog or its scope, the error wraps ErrOOM, ErrDiskCap or
// ErrScopeKilled and the exit code is still returned.
func (h *bwrapHandle) Wait() (int, error) {
	<-h.done
	code := 0
	var ee *exec.ExitError
	switch {
	case errors.As(h.err, &ee):
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			code = 128 + int(ws.Signal())
		} else {
			code = ee.ExitCode()
		}
	case h.err != nil:
		return -1, h.err
	}
	h.mu.Lock()
	disk, stopped := h.diskKill, h.stopped
	h.mu.Unlock()
	switch {
	case disk:
		return code, ErrDiskCap
	case h.scopeResult == "oom-kill":
		return code, ErrOOM
	case h.scopeResult != "" && h.scopeResult != "success" && !stopped:
		return code, fmt.Errorf("%w (%s)", ErrScopeKilled, h.scopeResult)
	}
	return code, nil
}

// Stop implements Handle: the helper sends SIGTERM to the sandboxed
// process group; after grace, bwrap is killed, and the sandbox's pid
// namespace with it.
func (h *bwrapHandle) Stop(grace time.Duration) error {
	select {
	case <-h.done:
		return nil
	default:
	}
	h.mu.Lock()
	h.stopped = true
	h.mu.Unlock()
	h.ctl.Write([]byte("T"))
	select {
	case <-h.done:
		return nil
	case <-time.After(grace):
	}
	h.kill()
	<-h.done
	return nil
}

// killRest waits for the end of pid, which leads a process group, and kills the rest of that
// group. bubblewrap's child waits for a word from bubblewrap before it sets the sandbox up. When
// bubblewrap is killed before it has given it, the child waits for ever, --die-with-parent isn't in
// force yet, and the child holds the sandbox's output open, so that Wait wouldn't return.
// pid stays a zombie meanwhile, so its number is no other group's. After any other error nobody
// can say that, so nothing is killed.
func killRest(pid int) {
	for {
		err := unix.Waitid(unix.P_PID, pid, nil, unix.WEXITED|unix.WNOWAIT, nil)
		if err == unix.EINTR {
			continue
		}
		if err == nil {
			syscall.Kill(-pid, syscall.SIGKILL)
		}
		return
	}
}

func (h *bwrapHandle) kill() {
	h.cmd.Process.Signal(syscall.SIGKILL)
	if h.unit != "" {
		systemctl("kill", "--signal=SIGKILL", h.unit+".scope")
	}
}

// watch kills the sandbox when its writable binds pass the size or file
// count cap (a walk every `every`), or when one of their filesystems has
// less than floor bytes free (a statfs every floorEvery). It works on the
// binds' open sources, never their paths, and closes them when it ends.
// It is a stopgap for a real disk quota: between two looks the
// sandbox can write past the cap, and the walk sees only files with a
// name, so a file deleted while still open or mapped counts only against
// the floor.
func (h *bwrapHandle) watch(dirs []*os.File, l Limits, floor int64, every time.Duration) {
	defer func() {
		for _, f := range dirs {
			f.Close()
		}
	}()
	if len(dirs) == 0 {
		return
	}
	walk := time.NewTicker(every)
	defer walk.Stop()
	fast := time.NewTicker(min(floorEvery, every))
	defer fast.Stop()
	for {
		over := false
		select {
		case <-h.watchStop:
			return
		case <-fast.C:
			for _, f := range dirs {
				if free, err := freeBytes(f); err == nil && free < floor {
					over = true
				}
			}
		case <-walk.C:
			var bytes, files int64
			for _, f := range dirs {
				// The magic link reaches the mounted directory itself; the
				// trailing slash makes WalkDir follow it.
				filepath.WalkDir(fmt.Sprintf("/proc/self/fd/%d/", f.Fd()), func(_ string, d fs.DirEntry, err error) error {
					if err != nil {
						return nil
					}
					files++
					if fi, err := d.Info(); err == nil {
						sz := fi.Size()
						if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Blocks*512 > sz {
							sz = st.Blocks * 512
						}
						bytes += sz
					}
					return nil
				})
			}
			over = bytes > l.DiskBytes || files > l.DiskFiles
		}
		if over {
			h.mu.Lock()
			h.diskKill = true
			h.mu.Unlock()
			h.kill()
			return
		}
	}
}

// scopeResult waits for a scope to stop and returns its Result, then
// clears a failed scope so its name doesn't linger.
func scopeResult(unit string) string {
	name := unit + ".scope"
	var res string
	for i := 0; i < 40; i++ {
		out, err := systemctl("show", "-p", "ActiveState", "-p", "Result", name)
		if err != nil {
			return ""
		}
		state := ""
		res = ""
		for _, line := range strings.Split(string(out), "\n") {
			if v, ok := strings.CutPrefix(line, "ActiveState="); ok {
				state = v
			}
			if v, ok := strings.CutPrefix(line, "Result="); ok {
				res = v
			}
		}
		if state != "active" && state != "deactivating" {
			if state == "failed" {
				systemctl("reset-failed", name)
			}
			return res
		}
		time.Sleep(50 * time.Millisecond)
	}
	return res
}
