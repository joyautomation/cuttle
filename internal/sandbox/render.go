package sandbox

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// The Render profile: naut check with a browser, for a unit's own screens.
// Chrome runs with its own sandbox on, inside this one. It differs from the
// others in this:
//
//   - nested user namespaces and chroot are allowed, which Chrome's sandbox is
//     made of, and the filter has more rules for what that opens (seccomp.go);
//   - Bwrap.Browser is bound at BrowserDir, and naut told to use it;
//   - nothing is writable but the tmpfs dirs, and there are no forwards;
//   - of the Tools only naut is there. A page can import any file naut can
//     read and print it, so nothing that may not be printed is ever bound;
//   - /usr/local is empty, and so is all of /proc but the processes' folders:
//     they would tell a page about the machine;
//   - its processes start with the highest OOM score, so that the kernel
//     prefers them to a running unit when memory runs out. Chrome lowers some
//     of its own again, see renderOOMScore.

// BrowserDir is where Render has the browser.
const BrowserDir = "/opt/cuttle/browser"

// BrowserLauncher is the file in the browser's folder that naut starts, and
// BrowserLauncherText all it holds. The flag starts the GPU process inside
// Chrome's own filter, so a page gets no WebGL. Some versions of Chrome do so
// anyway; in others that process would have only our filter.
//
// naut asks for WebGL in software (--enable-unsafe-swiftshader). The launcher
// takes that out, also with white space around it, which Chrome trims, and
// passes on all else as it is. Together with our flag it gives
// no WebGL either, but it leaves a gap: Chrome 159 then starts three GPU processes
// one after the other, and the first ran for 0.2 to 0.4 s without Chrome's filter
// until it died. Without naut's flag there is one, which has the filter within
// some 20 to 70 ms.
//
// Either measure alone keeps WebGL off in Chrome 159, and without naut's flag the
// GPU process has its filter as soon without ours. So no test of a render as it
// is would miss ours: TestRenderRealNautNoWebGLWithChrome puts naut's back.
const (
	BrowserLauncher     = "launch"
	BrowserLauncherText = `#!/bin/sh
for a; do
	shift
	t=${a#"${a%%[![:space:]]*}"}
	t=${t%"${t##*[![:space:]]}"}
	case $t in
	-enable-unsafe-swiftshader | -enable-unsafe-swiftshader=* | --enable-unsafe-swiftshader | --enable-unsafe-swiftshader=*) ;;
	*) set -- "$@" "$a" ;;
	esac
done
exec ` + BrowserDir + `/chrome-headless-shell --gpu-sandbox-start-early "$@"
`
)

// ErrLauncher: the launcher holds another text than this Cuttle's.
var ErrLauncher = errors.New("the browser's " + BrowserLauncher + " isn't this Cuttle's: another version of Cuttle installed it, most likely")

// renderOOMScore is the oom_score_adj the helper sets, the most a process can
// ask for. naut, the browser, its network service and its zygotes keep it.
// Chrome sets its renderers to 300, and its GPU process and broker to 200.
const renderOOMScore = 1000

// browserFor is what NAUT_BROWSER says in a profile. A Spec can't change it.
func browserFor(p Profile) string {
	if p == Render {
		return BrowserDir + "/" + BrowserLauncher
	}
	return noBrowser
}

// checkRender applies the profile's own limits on a Spec.
func (b *Bwrap) checkRender(spec Spec) error {
	switch {
	case b.browser == "":
		return errors.New("sandbox: the render profile needs a browser")
	case len(spec.ReadWrite) > 0:
		return errors.New("sandbox: the render profile has no writable bind")
	case len(spec.Forwards) > 0:
		return errors.New("sandbox: the render profile has no forward")
	}
	return nil
}

// CheckBrowser is the same check for a browser that isn't about to start.
func CheckBrowser(path string) error {
	dir, _, _, err := openSrc(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return checkBrowserDir(dir, path)
}

// checkBrowserDir says whether the browser's folder can be trusted, at every
// start of a render: it, all in it and the folders above it are this user's or
// root's and nobody else can write to them, and the launcher holds its text.
// dir is the open folder that gets mounted, path where it is.
//
// It doesn't stop another process of this same user: that one can change any
// file after the check, or before it. It could as well change Cuttle's own
// files, or read what it keeps. Nothing in a sandbox is such a process: none has
// the folder writable.
func checkBrowserDir(dir *os.File, path string) error {
	us := uint32(os.Getuid())
	if err := checkParents(path, us); err != nil {
		return fmt.Errorf("sandbox: the browser: %w", err)
	}
	if err := checkTree(dir, path, us); err != nil {
		return fmt.Errorf("sandbox: the browser: %w", err)
	}
	return checkLauncher(dir)
}

// checkTree is checkBrowserDir's rule for the folder and all in it.
func checkTree(dir *os.File, path string, us uint32) error {
	fd := "/proc/self/fd/" + strconv.Itoa(int(dir.Fd()))
	var open []string
	err := filepath.WalkDir(fd+"/.", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		p = filepath.Join(path, strings.TrimPrefix(p, fd))
		if !fi.Mode().IsRegular() && !fi.IsDir() {
			return fmt.Errorf("%s is neither a file nor a folder", p)
		}
		othersWrite, err := onlyOurs(p, fi, us)
		if othersWrite {
			open = append(open, p)
		}
		return err
	})
	if err == nil && open != nil {
		err = &OthersCanWriteError{Paths: open}
	}
	return err
}

// CheckParents says whether anyone but this user and root could swap path for
// something else: by a folder above it, up to and with the home folder, or up to
// / for a path outside it. path itself needn't exist, nor all the folders above
// it. An OthersCanWriteError names every folder that others can write to.
func CheckParents(path string) error { return checkParents(path, uint32(os.Getuid())) }

// checkParents takes the user's id, since a test can't make a folder of another
// user, but can ask as another user about its own.
func checkParents(path string, us uint32) error {
	home, err := os.UserHomeDir()
	if err == nil {
		home, err = filepath.EvalSymlinks(home)
	}
	if err != nil {
		return err
	}
	var open []string
	for p := filepath.Dir(path); ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return err
		case !fi.IsDir():
			return fmt.Errorf("%s is not a folder", p)
		default:
			othersWrite, err := onlyOurs(p, fi, us)
			if err != nil {
				return err
			}
			// In a folder like /tmp, with the sticky bit, others can't rename or
			// remove what isn't theirs.
			if othersWrite && fi.Mode()&fs.ModeSticky == 0 {
				open = append(open, p)
			}
		}
		if p == home || p == filepath.Dir(p) {
			break
		}
	}
	if open != nil {
		return &OthersCanWriteError{Paths: open}
	}
	return nil
}

// onlyOurs is an error when p isn't the user us's or root's, and says whether
// others can write to it. An access list that lets them shows in the group's bits.
func onlyOurs(p string, fi fs.FileInfo, us uint32) (othersWrite bool, err error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !trustedOwner(st.Uid, us) {
		return false, &AnotherUserError{Path: p}
	}
	return fi.Mode().Perm()&0o022 != 0, nil
}

func trustedOwner(owner, us uint32) bool { return owner == us || owner == 0 }

// AnotherUserError is for a path that is neither this user's nor root's.
type AnotherUserError struct{ Path string }

func (e *AnotherUserError) Error() string { return e.Path + " belongs to another user" }

// OthersCanWriteError is for paths that others may change. A group counts, also
// when it holds nobody else today. Cuttle says what to run and doesn't run it.
type OthersCanWriteError struct{ Paths []string }

func (e *OthersCanWriteError) Error() string {
	how := "chmod go-w"
	if c := e.Command(); c != "" {
		how = c
	}
	return printable(fmt.Sprintf("others can write to %s. Take that away with: %s", strings.Join(e.Paths, " and "), how))
}

// Command is what to run about it, "" when a path has a character that can't be
// shown: a command that names another path is worse than none.
func (e *OthersCanWriteError) Command() string {
	c := "chmod go-w"
	for _, p := range e.Paths {
		if !utf8.ValidString(p) || printable(p) != p {
			return ""
		}
		c += " " + shellQuote(p)
	}
	return c
}

// printable drops what a terminal wouldn't show, or would obey.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s)
}

// checkLauncher reads the launcher through the browser folder's open file, the
// one that gets mounted: it must be a plain file with exactly the text.
func checkLauncher(dir *os.File) error {
	fd, err := unix.Openat(int(dir.Fd()), BrowserLauncher, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("sandbox: the browser's %s: %w", BrowserLauncher, err)
	}
	f := os.NewFile(uintptr(fd), BrowserLauncher)
	defer f.Close()
	text, err := io.ReadAll(io.LimitReader(f, int64(len(BrowserLauncherText))+1))
	if err != nil {
		return fmt.Errorf("sandbox: the browser's %s: %w", BrowserLauncher, err)
	}
	if string(text) != BrowserLauncherText {
		return fmt.Errorf("sandbox: %w", ErrLauncher)
	}
	return nil
}

// procShown are the entries of /proc, beside the processes' folders, that
// Render leaves as they are. Chrome and naut need none.
var procShown = []string{}

// procMasks returns the bwrap arguments that empty /proc: every entry of the
// listing that isn't a process's folder or on the shown list, so one that a
// new kernel or a module adds is empty from the start. empty is an empty file
// on the host. A link into a process's folder stays: it shows no more than the
// folder does. So does one to /sys, which isn't in the sandbox. Any other link
// can't be covered and is an error.
func procMasks(proc, empty string, shown []string) ([]string, error) {
	ents, err := os.ReadDir(proc)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	var a []string
	for _, e := range ents {
		n, dst := e.Name(), "/proc/"+e.Name()
		if _, err := strconv.Atoi(n); err == nil || slices.Contains(shown, n) {
			continue
		}
		switch {
		case e.IsDir():
			a = append(a, "--tmpfs", dst, "--remount-ro", dst)
		case e.Type()&os.ModeSymlink != 0:
			to, err := os.Readlink(filepath.Join(proc, n))
			if err != nil {
				return nil, fmt.Errorf("sandbox: %w", err)
			}
			first, _, _ := strings.Cut(to, "/")
			_, notPID := strconv.Atoi(first)
			if first != "self" && notPID != nil && !strings.HasPrefix(to, "/sys/") {
				return nil, fmt.Errorf("sandbox: /proc/%s is a link to %q, which can't be hidden", n, to)
			}
		default:
			a = append(a, "--ro-bind", empty, dst)
		}
	}
	return a, nil
}

// renderArgs are Render's mounts, on top of the base's.
func renderArgs(rt string) ([]string, error) {
	empty := filepath.Join(rt, "empty")
	if err := os.WriteFile(empty, nil, 0o444); err != nil {
		return nil, err
	}
	masks, err := procMasks("/proc", empty, procShown)
	if err != nil {
		return nil, err
	}
	return append(masks, "--tmpfs", "/usr/local", "--remount-ro", "/usr/local"), nil
}
