package runner

// Subscription mode's setup-token: the owner's file,
// named by --claude-token-file, moved into a pipe the CLI reads at fd 4.
// The runner strips the whitespace and checks the shape, and otherwise
// doesn't read, keep or send the token. It never holds it as a string,
// never puts it in an error, a log or the redactor, and clears its bytes
// once they are in the pipe (Go doesn't promise more than that).

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// SetupTokenPrefix is a setup-token's prefix. The packer leaves out any
// file holding it (treetar.LeaveOut, unsent why key-shaped).
const SetupTokenPrefix = "sk-ant-oat01-"

// systemDirs may never hold the token file: the sandbox binds them.
var systemDirs = []string{"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/etc"}

// CheckClaudeTokenPath refuses a --claude-token-file the sandbox could
// read (mode 0600 means nothing there: it runs as the same uid): under
// one of refused (the state dir, every sandbox root, every tool), or a
// system directory the sandbox binds. Symlinks are resolved first.
func CheckClaudeTokenPath(path string, refused []string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("--claude-token-file %q must be an absolute path", path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("--claude-token-file: %w", err)
	}
	for _, r := range append(append([]string(nil), systemDirs...), refused...) {
		rr := filepath.Clean(r)
		if x, err := filepath.EvalSymlinks(rr); err == nil {
			rr = x
		}
		if real == rr || strings.HasPrefix(real, rr+"/") || filepath.Clean(path) == rr || strings.HasPrefix(filepath.Clean(path), rr+"/") {
			return fmt.Errorf("--claude-token-file %s is under %s, which the sandbox can read: keep it elsewhere", path, r)
		}
	}
	return nil
}

// TokenPipe reads the token file and returns the read end of a pipe
// holding the token, its write end closed, so the CLI reads it to EOF. The
// file must be ours, mode 0600 or stricter, a regular file and no symlink,
// and hold one setup-token (whitespace removed). Called at the start of
// each round, so a replaced token takes effect at the next.
func TokenPipe(path string) (*os.File, error) {
	tok, err := readSetupToken(path)
	defer clear(tok)
	if err != nil {
		return nil, err
	}
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC); err != nil {
		return nil, fmt.Errorf("token pipe: %w", err)
	}
	// Far under the pipe's buffer: the write never blocks.
	n, err := unix.Write(p[1], tok)
	unix.Close(p[1])
	if err != nil || n != len(tok) {
		unix.Close(p[0])
		return nil, errors.New("token pipe: the write was short")
	}
	return os.NewFile(uintptr(p[0]), "claude-token"), nil
}

// readSetupToken reads and checks the file; the caller clears the bytes.
// No error carries the file's content.
func readSetupToken(path string) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("--claude-token-file %s is a symlink", path)
		}
		return nil, fmt.Errorf("--claude-token-file: %w", err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Mode&0o077 != 0 || int(st.Uid) != os.Getuid() {
		return nil, fmt.Errorf("--claude-token-file %s must be a regular file of ours with mode 0600", path)
	}
	buf := make([]byte, 4097)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		clear(buf)
		return nil, fmt.Errorf("--claude-token-file: %w", err)
	}
	if n > 4096 {
		clear(buf)
		return nil, fmt.Errorf("--claude-token-file %s is too big to be a setup-token", path)
	}
	// Strip all whitespace in place: a token copied from a terminal can
	// carry the line break where it wrapped.
	w := 0
	for _, c := range buf[:n] {
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			buf[w] = c
			w++
		}
	}
	clear(buf[w:])
	tok := buf[:w]
	if !setupTokenShape(tok) {
		clear(buf)
		return nil, fmt.Errorf("--claude-token-file %s doesn't hold a setup-token (%s and URL-safe base64)", path, SetupTokenPrefix)
	}
	return tok, nil
}

// setupTokenShape checks the prefix (once: two tokens on two lines would
// join when the whitespace goes) and that the rest is URL-safe base64,
// at least 32 characters. It doesn't parse the token.
func setupTokenShape(b []byte) bool {
	p := SetupTokenPrefix
	if len(b) < len(p)+32 || string(b[:len(p)]) != p || bytes.Count(b, []byte(p)) != 1 {
		return false
	}
	for _, c := range b[len(p):] {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// Guard makes the runner non-dumpable and checks the host, before
// subscription mode reads the token: a non-dumpable process is
// never dumped, whatever its core limit and the host's core_pattern, and
// only root (or the same uid with CAP_SYS_PTRACE) reads its memory. The
// runner never re-execs itself, so the setting holds for its life
// (execve would reset it).
//
// It refuses a runner run as a system service: apport treats a crash in
// system.slice as the host's own and keeps it. And it refuses
// Yama's ptrace_scope 0 (or no Yama): any process of the owner's could
// then attach to the CLI, which holds the token.
func Guard() error {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("making the runner non-dumpable: %w", err)
	}
	if err := CheckCorePattern(); err != nil {
		return err
	}
	cg, err := os.ReadFile(cgroupFile)
	if err != nil {
		return fmt.Errorf("reading the runner's cgroup: %w", err)
	}
	if err := checkCgroup(string(cg)); err != nil {
		return err
	}
	ps, err := os.ReadFile(ptraceScopeFile)
	return checkPtraceScope(string(ps), err)
}

// ptraceScopeFile and cgroupFile are what Guard reads; variables for
// tests.
var (
	ptraceScopeFile = "/proc/sys/kernel/yama/ptrace_scope"
	cgroupFile      = "/proc/self/cgroup"
)

// checkPtraceScope accepts Yama's ptrace_scope 1, 2 or 3 (err is the
// file's read error).
func checkPtraceScope(text string, err error) error {
	if err != nil {
		return errors.New("subscription mode needs Yama's ptrace_scope (1 or more): this kernel has no Yama")
	}
	switch strings.TrimSpace(text) {
	case "1", "2", "3":
		return nil
	case "0":
		return errors.New("subscription mode needs Yama's ptrace_scope 1 or more, and it is 0: any process of yours could read the CLI's memory")
	}
	return fmt.Errorf("subscription mode needs Yama's ptrace_scope 1 or more, and it reads %q", strings.TrimSpace(text))
}

// corePatternFile is read at start and before each round; a variable for
// tests.
var corePatternFile = "/proc/sys/kernel/core_pattern"

// CheckCorePattern refuses a socket core_pattern, or one that can't be read. The core limit of 1 stops a
// pipe and a file pattern in the kernel, but a socket (@path, @@path)
// ignores the limit and its handler decides per crash, so the start
// self-check can't speak for the CLI there. Run at start and before each
// subscription round: the pattern can change while the runner runs.
func CheckCorePattern() error {
	b, err := os.ReadFile(corePatternFile)
	return checkCorePattern(string(b), err)
}

func checkCorePattern(text string, err error) error {
	if err != nil {
		return fmt.Errorf("subscription mode needs to read the kernel's core_pattern: %w", err)
	}
	if strings.HasPrefix(strings.TrimSpace(text), "@") {
		return fmt.Errorf("subscription mode refuses a socket core_pattern (%q): the core limit doesn't apply to it", strings.TrimSpace(text))
	}
	return nil
}

func checkCgroup(cg string) error {
	for _, line := range strings.Split(cg, "\n") {
		if strings.Contains(line, "/system.slice/") || strings.HasSuffix(line, "/system.slice") {
			return errors.New("subscription mode can't run as a system service (system.slice): run it in your user session (systemd --user)")
		}
	}
	return nil
}
