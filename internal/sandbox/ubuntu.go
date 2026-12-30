package sandbox

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Ubuntu 24.04 lets only a program with an AppArmor profile make user
// namespaces (kernel.apparmor_restrict_unprivileged_userns), so its own
// bubblewrap can't start a sandbox. The owner runs UbuntuSetup once: it
// installs a copy of bubblewrap for Cuttle, with a profile for that path.
// docs/Ubuntu-setup.md is the owner's page.

// UbuntuSetup is the setup, a shell script run with sudo.
//
//go:embed ubuntu-setup.sh
var UbuntuSetup string

const (
	// CopyPath is the copy. Its AppArmor profile goes by this path, so it
	// is run by this path and no other.
	CopyPath = "/opt/cuttle/libexec/cuttle-bwrap"
	// installedPath is what the setup copies.
	installedPath = "/usr/bin/bwrap"
	limitFile     = "/proc/sys/kernel/apparmor_restrict_unprivileged_userns"
	uidMapFile    = "/proc/self/uid_map"
	setupPage     = "docs/Ubuntu-setup.md"
)

// findBwrap is the bubblewrap to run when none is named: the copy when it is
// there, else the one on PATH. A copy that others could have changed, or
// that this user can't run, is an error and not a reason to take the other.
func findBwrap() (string, error) {
	switch _, err := os.Lstat(CopyPath); {
	case errors.Is(err, fs.ErrNotExist):
		return exec.LookPath("bwrap")
	case err != nil:
		return "", lookError(err)
	}
	if err := checkCopy(CopyPath, 0, "/"); err != nil {
		return "", err
	}
	return CopyPath, nil
}

// lookError is for a path to the copy that can't be followed, so nobody can
// say whether there is a copy.
func lookError(err error) error {
	dir := filepath.Dir(CopyPath)
	switch {
	case errors.Is(err, syscall.ENOTDIR):
		return fmt.Errorf("%s and the directory above it must be directories, and one of them is a file. Cuttle looks there for its copy of bubblewrap: move that file away (%w)", dir, err)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("this user can't look into %s, where Cuttle's copy of bubblewrap would be. Let everyone enter it and the directory above it (mode 0755) (%w)", dir, err)
	}
	return fmt.Errorf("can't look for Cuttle's copy of bubblewrap: %w", err)
}

// checkCopy says whether path is a file that only owner can have put there:
// it and every directory above it, up to top, are owner's, nobody else may
// write to them, and none is a symlink. Users outside the file's group get
// nothing. (Tests pass themselves and a directory of theirs; else it is root
// and "/".)
func checkCopy(path string, owner uint32, top string) error {
	for p := path; ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != owner {
			return ownerError(p, inUserns(uidMapFile))
		}
		if p == path {
			if !fi.Mode().IsRegular() || fi.Mode()&(fs.ModeSetuid|fs.ModeSetgid) != 0 || fi.Mode().Perm()&0o027 != 0 {
				return fmt.Errorf("%s has the mode %v and must be a file with the mode 0750: run the setup again: %s", p, fi.Mode(), setupSteps())
			}
		} else if !fi.IsDir() || fi.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("%s has the mode %v and must be a directory that only root can write to", p, fi.Mode())
		}
		if p == top || p == filepath.Dir(p) {
			break
		}
	}
	if unix.Access(path, unix.X_OK) != nil {
		return fmt.Errorf("this user can't run %s: only the group %s can, and only if /opt isn't mounted noexec. Add the user to that group and sign in again. If it is the wrong group, set up one for every account that runs Cuttle (%s)", path, groupOf(path), setupPage)
	}
	return nil
}

// ownerError is for a path that doesn't look like root's. Inside a user
// namespace root's files never do, so there it says nothing about anybody.
func ownerError(p string, userns bool) error {
	if userns {
		return fmt.Errorf("%s doesn't look like root's from inside this user namespace (a rootless container, most likely), so Cuttle can't check its copy of bubblewrap. Run Cuttle outside it, or keep the machine's /opt/cuttle out of the container", p)
	}
	return fmt.Errorf("%s doesn't belong to root, so it can't be trusted: find out who changed it, then run the setup again: %s", p, setupSteps())
}

// inUserns reports whether uidMap is that of a user namespace other than the
// machine's own, which maps every id to itself.
func inUserns(uidMap string) bool {
	b, err := os.ReadFile(uidMap)
	return err == nil && strings.Join(strings.Fields(string(b)), " ") != "0 0 4294967295"
}

// CopyState is how the copy compares with Ubuntu's bubblewrap.
type CopyState int

const (
	NoCopy      CopyState = iota // the setup never ran here: nothing to compare
	CopySame                     // the same bytes
	CopyDiffers                  // an update of Ubuntu's, most likely: run the setup again
)

// CompareCopy compares the copy with Ubuntu's bubblewrap. It reads both
// files on every call, since an update can come while Cuttle runs. The state
// means nothing when there is an error: a file that can't be read is never
// "the same".
func CompareCopy() (CopyState, error) { return compareCopy(CopyPath, installedPath) }

func compareCopy(cp, installed string) (CopyState, error) {
	have, err := os.ReadFile(cp)
	if errors.Is(err, fs.ErrNotExist) {
		return NoCopy, nil
	}
	if err != nil {
		return CopyDiffers, err
	}
	want, err := os.ReadFile(installed)
	if err != nil {
		return CopyDiffers, err
	}
	if !bytes.Equal(have, want) {
		return CopyDiffers, nil
	}
	return CopySame, nil
}

// CopyWarning is the line for a start's log when the copy isn't known to be
// the same as Ubuntu's bubblewrap: it doesn't get Ubuntu's updates by
// itself. Empty when all is well or there is no copy.
func CopyWarning() string { return copyWarning(CopyPath, installedPath) }

func copyWarning(cp, installed string) string {
	switch st, err := compareCopy(cp, installed); {
	case err != nil:
		return fmt.Sprintf("can't tell whether Cuttle's copy of bubblewrap is up to date: %v", err)
	case st == CopyDiffers:
		return fmt.Sprintf("Cuttle's copy of bubblewrap (%s) differs from the installed %s, so it may miss a security update. To refresh it, run the setup again: %s", cp, installed, setupSteps())
	}
	return ""
}

// limitOn reports whether Ubuntu's limit is there and on.
func limitOn(file string) bool {
	b, err := os.ReadFile(file)
	return err == nil && strings.TrimSpace(string(b)) == "1"
}

// explain puts a failed Check in the owner's words when Ubuntu's limit is
// on and bubblewrap can't start even the plainest sandbox.
func (b *Bwrap) explain(ctx context.Context, cause error) error {
	if b.bwrap == "" || !limitOn(limitFile) {
		return cause
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := plainest(ctx, b.bwrap)
	if err == nil || ctx.Err() != nil {
		return cause
	}
	return limitError(b.bwrap, strings.TrimSpace(string(out)), cause)
}

// plainest runs /bin/true in the plainest sandbox, and returns what bubblewrap said.
func plainest(ctx context.Context, bwrap string) ([]byte, error) {
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, bwrap, "--unshare-all", "--unshare-user", "--die-with-parent", "--ro-bind", "/", "/", "/bin/true")
	cmd.Env = outerEnv()
	// With its child, which can outlive it and hold the output: see killRest.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd.Process.Pid) }
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	killRest(cmd.Process.Pid) // also when something else has killed bubblewrap
	err := cmd.Wait()
	return out.Bytes(), err
}

// killGroup is an exec.Cmd's Cancel for a whole process group. One that is gone is no error.
func killGroup(pid int) error {
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if err == syscall.ESRCH {
		return os.ErrProcessDone
	}
	return err
}

// limitSigns are what bubblewrap says when Ubuntu's limit stops it: it gets
// its namespace, but no rights in it. Other causes (a container, user
// namespaces turned off) fail earlier and in other words.
var limitSigns = []string{"loopback: Failed RTM_NEWADDR: Operation not permitted", "setting up uid map: Permission denied"}

// limitError blames the limit only when said, bubblewrap's own words, shows
// it. The setup is run as root, so nobody is sent there on a guess.
func limitError(bwrap, said string, cause error) error {
	sign := false
	for _, s := range limitSigns {
		sign = sign || strings.Contains(said, s)
	}
	switch {
	case !sign:
		return fmt.Errorf("bubblewrap can't start here. Ubuntu's limit on user namespaces is on and may be why, but its error isn't the usual one for that: %q. Inside a container the setup for Ubuntu doesn't help. See %s (%w)", said, setupPage, cause)
	case bwrap == CopyPath:
		return fmt.Errorf("Ubuntu's limit on user namespaces stops Cuttle's copy of bubblewrap too, so its AppArmor profile isn't loaded. Run the setup again: %s (%w)", setupSteps(), cause)
	}
	return fmt.Errorf("Ubuntu's limit on user namespaces stops bubblewrap. A one-time setup fixes this: %s (%w)", setupSteps(), cause)
}

// setupFile is where the person with sudo keeps the script. It is theirs, in
// their home, so what they read is what they run.
const setupFile = "~/cuttle-sandbox-setup.sh"

// setupSteps is how the person with sudo installs the copy or refreshes it.
func setupSteps() string {
	name := "#" + strconv.Itoa(os.Geteuid())
	if u, err := user.LookupId(strconv.Itoa(os.Geteuid())); err == nil {
		name = u.Username
	}
	exe, err := os.Executable()
	if err != nil {
		exe = "cuttle"
	}
	return stepsFor(name, exe, setupGroup(CopyPath, 0))
}

// stepsFor never has the person with sudo run exe with rights of their own:
// the account that runs Cuttle can usually change it. Their own cat writes
// the file, since a program that gets the file as its output could change it
// after it was read.
func stepsFor(account, exe, group string) string {
	s := fmt.Sprintf("someone with sudo runs `sudo -u %s %s sandbox-setup | cat > %s`, reads that file with `less %s`, and then runs `sudo sh %s ",
		shellQuote(account), shellQuote(exe), setupFile, setupFile, setupFile)
	if group == "" {
		return s + "GROUP`, where GROUP is a group that holds only the accounts that run Cuttle (" + setupPage + ")"
	}
	return s + shellQuote(group) + "` (" + setupPage + ")"
}

// setupGroup is the group for the setup: the copy's own when owner's copy is
// there, so a refresh takes it from nobody. Else it is empty: this process's
// group may be one that many accounts share, and nothing here can tell.
func setupGroup(cp string, owner uint32) string {
	fi, err := os.Lstat(cp)
	if err != nil {
		return ""
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid == owner && fi.Mode().IsRegular() {
		return groupName(st.Gid)
	}
	return ""
}

func groupName(gid uint32) string {
	id := strconv.FormatUint(uint64(gid), 10)
	if g, err := user.LookupGroupId(id); err == nil {
		return g.Name
	}
	return id
}

func groupOf(path string) string {
	fi, err := os.Stat(path)
	if err == nil {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			return groupName(st.Gid)
		}
	}
	return "it belongs to"
}

var shellPlain = regexp.MustCompile(`^[A-Za-z0-9_./+][A-Za-z0-9_./+@-]*$`)

func shellQuote(s string) string {
	if shellPlain.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
