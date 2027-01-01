package wall

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	// minABI is the first Landlock that can refuse to truncate a file (kernel
	// 6.2). With an older one a unit could empty the files of others.
	minABI = 3
	// scopeABI is the first that refuses signals and abstract Unix sockets to
	// the outside (6.12). The filter refuses both on every kernel.
	scopeABI = 6

	runFile  = unix.LANDLOCK_ACCESS_FS_EXECUTE
	readFile = unix.LANDLOCK_ACCESS_FS_READ_FILE
	readDir  = readFile | unix.LANDLOCK_ACCESS_FS_READ_DIR
	// Saving in one step is a new file and a rename.
	writeFile = unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE
	writeDir  = writeFile | unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
		unix.LANDLOCK_ACCESS_FS_REMOVE_FILE | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REFER
	// onFile are the rights that a rule on a file can have.
	onFile = runFile | readFile | writeFile
	// handled is all that Landlock refuses where no rule allows it.
	handled = runFile | readDir | writeDir |
		unix.LANDLOCK_ACCESS_FS_MAKE_SYM | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_MAKE_SOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK
)

// systemFiles are what programs need of the machine. Not all machines have
// each, and there the rest counts. Nothing here may be a file that only its
// user can read.
var systemFiles = []struct {
	path   string
	rights uint64
}{
	{"/usr", readDir | runFile}, {"/bin", readDir | runFile}, {"/sbin", readDir | runFile},
	{"/lib", readDir | runFile}, {"/lib64", readDir | runFile},
	{"/etc/ld.so.cache", readFile},
	// Certificates.
	{"/etc/ssl", readDir}, {"/etc/ca-certificates", readDir}, {"/etc/pki/tls", readDir}, {"/etc/pki/ca-trust", readDir},
	// Names of machines, services and users, and the time zone. (resolv.conf: resolver.)
	{"/etc/hosts", readFile}, {"/etc/host.conf", readFile}, {"/etc/nsswitch.conf", readFile}, {"/etc/gai.conf", readFile},
	{"/etc/services", readFile}, {"/etc/protocols", readFile}, {"/etc/passwd", readFile}, {"/etc/group", readFile},
	{"/etc/localtime", readFile}, {"/etc/timezone", readFile},
	{"/etc/mime.types", readFile}, {"/etc/gitconfig", readFile},
	{"/dev/null", readFile | writeFile}, {"/dev/urandom", readFile},
}

// resolver is where the rule for /etc/resolv.conf goes. A rule is on the file
// that is there at the start, and a resolver's service makes its own anew: so
// for one in /run it is the folder. In /etc the folder would be all of /etc.
func resolver(link string) string {
	p, err := filepath.EvalSymlinks(link)
	if err != nil {
		return link
	}
	if d := filepath.Dir(p); strings.HasPrefix(d, "/run/") {
		return d
	}
	return p
}

// EveryUnitReads says whether path lies where each unit can read behind its
// wall, whatever its Spec: among the system's files. A key, a token or Reef's
// state mustn't be there. The path has to be absolute; it may be one that isn't
// there yet. On an error the answer isn't known, and the caller has to refuse.
//
// What a Spec adds is for its caller to know: its folders and its program. So is
// a hard link to the file from one of these places.
func EveryUnitReads(path string) (bool, error) {
	if !filepath.IsAbs(path) || slices.Contains(strings.Split(path, "/"), "..") {
		return false, fmt.Errorf("wall: %q isn't a plain absolute path", path)
	}
	p, err := leadsTo(filepath.Clean(path))
	if err != nil {
		return false, err
	}
	allowed := []string{resolver("/etc/resolv.conf")}
	for _, f := range systemFiles {
		allowed = append(allowed, f.path)
	}
	var at []os.FileInfo
	for _, a := range allowed {
		switch fi, err := os.Stat(a); {
		case err == nil:
			at = append(at, fi)
		case !missing(err): // those have no rule
			return false, err
		}
	}
	// As Landlock does it: from the file up through its folders, by what they
	// are and not by their names.
	for ; ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		if err == nil && slices.ContainsFunc(at, func(a os.FileInfo) bool { return os.SameFile(a, fi) }) {
			return true, nil
		}
		if p == "/" {
			return false, nil
		}
	}
}

// leadsTo is path with its links followed. What isn't there yet keeps its name.
func leadsTo(path string) (string, error) {
	p, err := filepath.EvalSymlinks(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return p, err
	}
	if _, lerr := os.Lstat(path); lerr == nil {
		return "", fmt.Errorf("wall: %s is a link that leads to nothing: %w", path, err)
	}
	d, err := leadsTo(filepath.Dir(path))
	return filepath.Join(d, filepath.Base(path)), err
}

// landlockABI is the version that the kernel has, 0 for none.
func landlockABI() (int, error) {
	v, _, e := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	switch e {
	case 0:
		return int(v), nil
	case unix.ENOSYS, unix.EOPNOTSUPP: // not built in; not switched on
		return 0, nil
	}
	return 0, e
}

// enough says whether the wall can be made with that version.
func enough(abi int) error {
	if abi == 0 {
		return fmt.Errorf("%w: it has no Landlock, or it isn't switched on", ErrKernel)
	}
	if abi < minABI {
		return fmt.Errorf("%w: its Landlock is version %d, and %d is the first that will do (Linux 6.2)", ErrKernel, abi, minABI)
	}
	return nil
}

func landlock(s Spec) error {
	abi, err := landlockABI()
	if err != nil {
		return err
	}
	return landlockAs(s, abi)
}

// landlockAs makes the rules with what version abi of Landlock has.
func landlockAs(s Spec, abi int) error {
	if err := enough(abi); err != nil {
		return err
	}
	attr := unix.LandlockRulesetAttr{Access_fs: handled}
	size := unsafe.Sizeof(attr.Access_fs) // an older kernel knows no more of it
	if abi >= scopeABI {
		attr.Scoped = unix.LANDLOCK_SCOPE_SIGNAL | unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET
		size = unsafe.Sizeof(attr)
	}
	r, _, e := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), size, 0)
	if e != 0 {
		return fmt.Errorf("the rules: %w", e)
	}
	rules := int(r)
	defer unix.Close(rules)

	base, err := unix.Open(s.Base, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%s: %w", s.Base, err)
	}
	defer unix.Close(base)
	for _, g := range []struct {
		paths  []string
		rights uint64
	}{{s.Write, readDir | writeDir}, {s.Read, readDir}} {
		for _, p := range g.paths {
			how := unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC,
				Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS}
			fd, err := unix.Openat2(base, p, &how)
			if err == nil {
				err = allow(rules, fd, g.rights)
			}
			if err != nil {
				return fmt.Errorf("%s: %w", filepath.Join(s.Base, p), err)
			}
		}
	}
	// One that isn't there is for the exec to say: that is another fault than the wall's.
	if err := allowPath(rules, s.Argv[0], readFile|runFile); err != nil && !missing(err) {
		return err
	}
	for _, f := range systemFiles {
		if err := allowPath(rules, f.path, f.rights); err != nil && !missing(err) {
			return err
		}
	}
	if err := allowPath(rules, resolver("/etc/resolv.conf"), readDir); err != nil && !missing(err) {
		return err
	}
	if _, _, e := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(rules), 0, 0); e != 0 {
		return e
	}
	return nil
}

func missing(err error) bool {
	return errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.EACCES)
}

// allowPath allows rights at what path leads to, links followed.
func allowPath(rules int, path string, rights uint64) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err == nil {
		err = allow(rules, fd, rights)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// allow adds the rule for the open fd and closes it.
func allow(rules, fd int, rights uint64) error {
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		rights &= onFile
	}
	a := unix.LandlockPathBeneathAttr{Allowed_access: rights, Parent_fd: int32(fd)}
	if _, _, e := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(rules), unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&a)), 0, 0, 0); e != 0 {
		return e
	}
	return nil
}
