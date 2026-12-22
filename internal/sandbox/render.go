package sandbox

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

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
const (
	BrowserLauncher     = "launch"
	BrowserLauncherText = "#!/bin/sh\nexec " + BrowserDir + "/chrome-headless-shell --gpu-sandbox-start-early \"$@\"\n"
)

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
		return fmt.Errorf("sandbox: the browser's %s doesn't hold the text it must", BrowserLauncher)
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
