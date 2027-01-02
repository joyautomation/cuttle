package serve

// One controller per unit, also after serve was killed outright.
//
// A unit's naut outlives a serve that is killed (kill -9, out of memory, a
// panic): it goes on controlling, which is the better failure for a plant.
// The next serve must end it before it starts its own.
//
// The proof is a file lock, not a recorded pid. Each run opens
// <state>/units/<unit>.lock, takes an flock on it and hands that open file to
// the child, then closes its own copy. The lock lives as long as any process
// holds the open file: naut, or anything naut started. So
//   - a lock we can take proves that no earlier run is left, and
//   - a process is ours exactly when the kernel says (in /proc/<pid>/fdinfo)
//     that it holds that lock. A reused pid, a look-alike, or a backup that
//     reads the file doesn't hold it.
// There is no moment between starting a process and writing it down: the
// child has the lock from fork on.
//
// No single rule decides about a signal. Who gets one holds the lock AND runs
// in the unit's directory of one of this state's exports, isn't this process
// or one above it, and is one of a few. A wrong rule here ends other people's
// processes, so the tests run in their own PID namespace only
// (internal/testns).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// ErrStateInUse is a second serve on one state directory.
var ErrStateInUse = errors.New("another reef serve already uses this state directory")

// LockState takes the state directory for this process's life: before
// anything else touches it, since opening the repo clears scratch that a
// running serve is using, and ending leftovers would end its units. The
// returned file must stay open.
func LockState(state string) (*os.File, error) {
	f, err := openLock(filepath.Join(state, "serve.lock"))
	if err != nil {
		return nil, err
	}
	ok, err := tryLock(f)
	if err == nil && !ok {
		err = ErrStateInUse
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// openLock opens a lock file, making it if needed. It is never removed or
// replaced: a lock is on the inode, and a new file would be a new lock.
func openLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("lock file: %w", err)
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("lock file %s is not a regular file", path)
	}
	return f, nil
}

func tryLock(f *os.File) (bool, error) {
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, unix.EWOULDBLOCK):
			return false, nil
		case !errors.Is(err, unix.EINTR):
			return false, fmt.Errorf("lock %s: %w", f.Name(), err)
		}
	}
}

// waitLock tries the lock until it has it or the time is up.
func waitLock(ctx context.Context, f *os.File, within time.Duration) (bool, error) {
	end := time.Now().Add(within)
	for {
		ok, err := tryLock(f)
		if ok || err != nil {
			return ok, err
		}
		if time.Now().After(end) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// lockSettle is how long a held lock gets before anyone is stopped for it.
// Any other child serve forks while a run starts has the open file until its
// exec, for well under a millisecond.
const lockSettle = 250 * time.Millisecond

// killWait is how long SIGKILL gets to take effect. A test shortens it.
var killWait = 5 * time.Second

// RunLock is a unit's run lock, and where its runs live.
type RunLock struct {
	Path    string
	Exports string // the exports directory of this state
	Unit    string
	Shared  string // the lock that this unit's runs of every state folder hold together (sharedlock.go), "" for none
}

// maxHolders is more processes than one unit's run has: naut, and a git call
// it makes at its start. If more hold the lock, or seem to, something is
// wrong with the question, and none is signalled.
const maxHolders = 8

// inRun: pid runs in the unit's directory of one of this state's exports.
// It is the second, independent proof that a process is ours.
func (l RunLock) inRun(pid int) bool {
	return l.Unit != "" && unitOf(l.Exports, pid) == l.Unit
}

// unitOf is the unit in whose directory, in one of exports, pid runs: "" for
// any other process.
func unitOf(exports string, pid int) string {
	cwd := folderOf(pid)
	if cwd == "" || exports == "" {
		return ""
	}
	rel, err := filepath.Rel(exports, cwd)
	if err != nil {
		return ""
	}
	p := strings.Split(strings.TrimSuffix(rel, " (deleted)"), string(filepath.Separator))
	if len(p) < 3 || p[0] == ".." || p[1] != "units" {
		return ""
	}
	return p[2]
}

// folderOf is the directory pid runs in, "" when it can't be read.
func folderOf(pid int) string {
	cwd, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "cwd"))
	if err != nil {
		return ""
	}
	return cwd
}

// maxListed is how many processes a message names.
const maxListed = 20

// listed names pids for a person who has to act on them: one a line, with
// its folder, and then what to run.
func listed(pids []int, do string) string {
	var b strings.Builder
	var nums []string
	for i, pid := range pids {
		if i == maxListed {
			fmt.Fprintf(&b, "\n  and %d more", len(pids)-i)
			break
		}
		dir := folderOf(pid)
		if dir == "" {
			dir = "a folder this user can't see"
		}
		fmt.Fprintf(&b, "\n  pid %d, in %s", pid, dir)
		nums = append(nums, strconv.Itoa(pid))
	}
	return b.String() + "\n" + fmt.Sprintf(do, strings.Join(nums, " "), strings.Join(nums, ","))
}

// above: pid is init, this process, or one of its ancestors.
func above(pid int) bool {
	if pid <= 1 {
		return true
	}
	for p := os.Getpid(); p > 1; p = parentOf(p) {
		if p == pid {
			return true
		}
	}
	return false
}

// parentOf is the parent's pid, 0 when it can't be read.
func parentOf(pid int) int {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "status"))
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "PPid:"); ok {
			n, _ := strconv.Atoi(strings.TrimSpace(v))
			return n
		}
	}
	return 0
}

// lockRun takes the run lock l, ending whoever still holds it: SIGTERM
// (naut saves its retained state on it), then SIGKILL after grace. It returns
// the locked file, or an error that says who is left. With an error nothing
// may be started.
func lockRun(ctx context.Context, l RunLock, grace time.Duration) (*os.File, error) {
	path := l.Path
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	var f *os.File
	if err == nil {
		f, err = openLock(path)
	}
	if err != nil {
		return nil, fmt.Errorf("the unit is NOT started: %w. Without %s nothing says whether a controller is left over: one may be running unseen. What to do: let the user that runs reef serve read and write that file and its folder, then restart reef serve.", err, path)
	}
	ok, err := waitLock(ctx, f, lockSettle)
	for _, step := range []struct {
		sig  unix.Signal
		wait time.Duration
	}{{unix.SIGTERM, grace}, {unix.SIGKILL, killWait}} {
		if ok || err != nil {
			break
		}
		sent, herr := endHolders(f, l, step.sig)
		if herr != nil {
			err = herr
			break
		}
		for _, pid := range sent {
			log.Printf("reef: %s: process %d is left over from an earlier run: sent %s", filepath.Base(path), pid, unix.SignalName(step.sig))
		}
		ok, err = waitLock(ctx, f, step.wait)
	}
	if err == nil && !ok {
		who := fmt.Sprintf("\nThis user can't see which process it is.\nWhat to do: run \"sudo fuser -v %s\" to find it, end it, then restart reef serve.", path)
		if pids := holders(f); len(pids) > 0 {
			who = listed(pids, "What to do: look at what it is (\"ps -fp %[2]s\"), end it (\"kill %[1]s\", and \"kill -9 %[1]s\" if it stays), then restart reef serve.")
		}
		err = fmt.Errorf("the unit is NOT started: a process left over from an earlier run still holds %s and could not be ended, so a second controller might run beside it.%s", path, who)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// endHolders signals the processes of l's run that hold f's lock, and returns
// them. With more holders than a run can have it signals none.
func endHolders(f *os.File, l RunLock, sig unix.Signal) ([]int, error) {
	found := holders(f)
	if len(found) > maxHolders {
		return nil, fmt.Errorf("the unit is NOT started: %d processes hold %s, more than one unit has, so Reef stopped none of them.%s", len(found), l.Path,
			listed(found, "What to do: look at what they are (\"ps -fp %[2]s\"), end them (\"kill %[1]s\"), then restart reef serve."))
	}
	var sent []int
	for _, pid := range found {
		if endHolder(f, l, pid, sig) {
			sent = append(sent, pid)
		}
	}
	return sent, nil
}

// testHookFound runs between finding a holder and signalling it.
var testHookFound = func(pid int) {}

// endHolder signals pid if it holds f's lock and runs in l's run. The pidfd
// pins the process first and the checks come after, so the signal can't reach
// another process that got the pid in between.
func endHolder(f *os.File, l RunLock, pid int, sig unix.Signal) bool {
	testHookFound(pid)
	pfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return false
	}
	defer unix.Close(pfd)
	id, err := idOf(f)
	if err != nil || above(pid) || !holdsLock(pid, id) || !l.inRun(pid) {
		return false
	}
	return unix.PidfdSendSignal(pfd, sig, nil, 0) == nil
}

// holders are the processes whose open file holds the lock on f's inode.
func holders(f *os.File) []int {
	id, err := idOf(f)
	if err != nil {
		return nil
	}
	var out []int
	for _, pid := range pids() {
		if holdsLock(pid, id) {
			out = append(out, pid)
		}
	}
	return out
}

func pids() []int {
	ents, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range ents {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, pid)
		}
	}
	return out
}

type fileID struct{ dev, ino uint64 }

func idOf(f *os.File) (fileID, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return fileID{}, err
	}
	return fileID{uint64(st.Dev), st.Ino}, nil
}

// holdsLock: pid has the file open, and through an open file that carries a
// lock. The kernel lists a lock in fdinfo only on the open file it was taken
// on, and only a child of the one who took it has that.
func holdsLock(pid int, id fileID) bool {
	dir := filepath.Join("/proc", strconv.Itoa(pid))
	fds, err := os.ReadDir(filepath.Join(dir, "fd"))
	if err != nil {
		return false
	}
	for _, fd := range fds {
		var st unix.Stat_t
		if unix.Stat(filepath.Join(dir, "fd", fd.Name()), &st) != nil || (fileID{uint64(st.Dev), st.Ino}) != id {
			continue
		}
		info, err := os.ReadFile(filepath.Join(dir, "fdinfo", fd.Name()))
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(info), "\n") {
			if strings.HasPrefix(l, "lock:") && strings.Contains(l, "FLOCK") {
				return true
			}
		}
	}
	return false
}

// controllers are the units in this state's exports that a controller runs
// in, each with its pids: by the folder and the command line only, so it
// finds one that holds no lock too.
func controllers(exports string) map[string][]int {
	out := map[string][]int{}
	for _, pid := range pids() {
		unit := unitOf(exports, pid)
		if unit == "" {
			continue
		}
		cmd, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
		if err == nil && strings.HasSuffix(string(cmd), "\x00"+strings.Join(runArgs, "\x00")+"\x00") {
			out[unit] = append(out[unit], pid)
		}
	}
	return out
}

// strangers are controllers that run in l's unit while we hold its lock: one
// an older reef left (it took no lock), or one a person started there.
// Only one of the two proofs holds, so they are never stopped, and the unit
// doesn't start beside them. found says that the first look saw any; pids are
// those that were seen twice, the ones to name.
func strangers(l RunLock) (pids []int, found bool) {
	return seenTwice(func() []proc {
		var out []proc
		for _, pid := range controllers(l.Exports)[l.Unit] {
			out = append(out, proc{pid, startOf(pid)})
		}
		return out
	}, func() {
		testHookLooked(l)
		time.Sleep(lookGap)
	})
}

// proc is one process: a pid alone may name another one a moment later.
type proc struct {
	pid   int
	start string
}

// startOf is when pid started, in the kernel's ticks since boot: "" when it
// can't be read, which is then the same in every look. A test replaces it.
var startOf = func(pid int) string {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return ""
	}
	// Field 22. The name, field 2, may hold spaces and parentheses.
	f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
	if len(f) < 20 {
		return ""
	}
	return f[19]
}

// lookGap is the time between two looks, longer than a fork takes to its
// exec; moreLooks is how often we look again at most.
const (
	lookGap   = 5 * time.Millisecond
	moreLooks = 5
)

// testHookLooked runs between two looks for strangers.
var testHookLooked = func(l RunLock) {}

// seenTwice looks again when the first look found something, until two looks
// in a row agree. One look isn't enough to name a process: between fork and
// exec a child (naut calls git) has its parent's command line and folder, and
// is gone, or another program, right after. Finding nothing later doesn't
// take found back: a controller may be between two runs.
func seenTwice(look func() []proc, wait func()) (pids []int, found bool) {
	last := look()
	if len(last) == 0 {
		return nil, false
	}
	seen := map[proc]int{}
	for _, p := range last {
		seen[p]++
	}
	for range moreLooks {
		wait()
		now := look()
		for _, p := range now {
			seen[p]++
		}
		if len(now) > 0 && slices.Equal(now, last) {
			break
		}
		last = now
	}
	for p, n := range seen {
		if n > 1 {
			pids = append(pids, p.pid)
		}
	}
	slices.Sort(pids)
	return slices.Compact(pids), true
}
