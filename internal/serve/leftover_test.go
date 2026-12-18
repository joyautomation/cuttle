package serve

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// unitRun is the run lock of unit u in a new state directory, and the
// directory its run is in.
func unitRun(t *testing.T) (RunLock, string) {
	t.Helper()
	state := t.TempDir()
	l := (&NautHost{StateDir: state}).lock("u")
	dir := filepath.Join(l.Exports, "c0-1", "units", "u")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return l, dir
}

// leave starts a process that holds the run lock at path, as a child that a
// killed serve left behind: our copy of the open file is closed. The script
// runs in dir with the lock on fd 3 and says "up" first.
func leave(t *testing.T, l RunLock, dir, script string) *exec.Cmd {
	t.Helper()
	path := l.Path
	os.MkdirAll(filepath.Dir(path), 0o700)
	f, err := openLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := tryLock(f); !ok || err != nil {
		t.Fatalf("lock: %v %v", ok, err)
	}
	c := process(t, dir, script, f)
	f.Close()
	return c
}

// process starts a bash script and waits for its "up"; it is killed and
// reaped when the test ends.
func process(t *testing.T, dir, script string, files ...*os.File) *exec.Cmd {
	t.Helper()
	return started(t, exec.Command("bash", "-c", script, "naut"), dir, files...)
}

// stranger is a controller for dir's unit that has no lock: its command line
// is the one that strangers looks for.
func stranger(t *testing.T, dir string) *exec.Cmd {
	t.Helper()
	return started(t, exec.Command("bash", append([]string{"-c", sleeps, "naut"}, runArgs...)...), dir)
}

func started(t *testing.T, c *exec.Cmd, dir string, files ...*os.File) *exec.Cmd {
	t.Helper()
	c.Dir, c.ExtraFiles = dir, files
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := c.StdinPipe() // what sleeps waits on
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	io.ReadFull(out, make([]byte, 3))
	go func() { c.Process.Wait(); close(reaped) }()
	t.Cleanup(func() { syscall.Kill(-c.Process.Pid, syscall.SIGKILL); <-reaped; in.Close() })
	return c
}

// sleeps waits without ever forking. Between fork and exec a child has its
// parent's command line, folder and open files, so for that moment it is one
// more stranger, or one more holder: a loop around sleep(1) has such a child
// 20 times a second. It waits on its stdin, where nothing comes (see started),
// in short turns so that a trap runs soon; at the end of its stdin it exits.
const (
	sleeps  = "echo up; while :; do read -t 0.05; [ $? -gt 128 ] || exit; done"
	ignores = "trap '' TERM; " + sleeps
)

// gone says whether a process has ended. A zombie has: it still answers kill 0,
// so its state is read.
func gone(pid int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	_, state, _ := strings.Cut(string(b[bytes.LastIndexByte(b, ')')+1:]), " ")
	return strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X")
}

// survived says whether a process runs on: it gives a signal that was sent
// just now the time to end it.
func survived(pid int) bool {
	time.Sleep(100 * time.Millisecond)
	return !gone(pid)
}

// A check that something survived is worth nothing if it can't fail.
func TestGoneSeesAZombie(t *testing.T) {
	c := exec.Command("sleep", "60")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	if gone(c.Process.Pid) {
		t.Error("a running process counts as gone")
	}
	c.Process.Kill() // and not reaped
	waitFor(t, "a zombie to count as gone", func() bool { return gone(c.Process.Pid) })
	if syscall.Kill(c.Process.Pid, 0) != nil {
		t.Error("it wasn't a zombie: the test tests nothing")
	}
	c.Wait()
	if !gone(c.Process.Pid) {
		t.Error("a reaped process doesn't count as gone")
	}
}

func logs(t *testing.T) *syncBuffer {
	b := &syncBuffer{}
	log.SetOutput(b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return b
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestLockRunEndsTheLeftover(t *testing.T) {
	lg := logs(t)
	l, dir := unitRun(t)
	path := l.Path
	c := leave(t, l, dir, "trap 'echo saved > "+filepath.Dir(path)+"/saved; exit' TERM; "+sleeps)
	f, err := lockRun(context.Background(), l, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	waitFor(t, "the leftover to be gone", func() bool { return gone(c.Process.Pid) })
	// SIGTERM came first, so naut could save.
	if b, _ := os.ReadFile(filepath.Join(filepath.Dir(path), "saved")); string(b) != "saved\n" {
		t.Fatalf("the leftover was not asked to end first: %q", b)
	}
	if !strings.Contains(lg.String(), strconv.Itoa(c.Process.Pid)) {
		t.Fatalf("the log doesn't name process %d: %s", c.Process.Pid, lg)
	}
	// Ours now: nobody else takes it while we hold it.
	g, _ := openLock(path)
	defer g.Close()
	if ok, _ := tryLock(g); ok {
		t.Fatal("lockRun returned without the lock")
	}
}

func TestLockRunKillsOneThatIgnoresSIGTERM(t *testing.T) {
	l, dir := unitRun(t)
	c := leave(t, l, dir, ignores)
	start := time.Now()
	f, err := lockRun(context.Background(), l, 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if time.Since(start) < 300*time.Millisecond {
		t.Fatal("it was killed before its grace was over")
	}
	waitFor(t, "the leftover to be gone", func() bool { return gone(c.Process.Pid) })
}

// A grandchild keeps the lock when its parent is gone, so it is found too.
func TestLockRunEndsAGrandchild(t *testing.T) {
	l, dir := unitRun(t)
	c := leave(t, l, dir, "setsid bash -c '"+sleeps+"' <&0 & echo up; wait")
	syscall.Kill(c.Process.Pid, syscall.SIGKILL)
	waitFor(t, "the parent to be gone", func() bool { return gone(c.Process.Pid) })
	probe, _ := openLock(l.Path)
	defer probe.Close()
	left := holders(probe)
	if len(left) == 0 {
		t.Fatal("no grandchild holds the lock: the test tests nothing")
	}
	f, err := lockRun(context.Background(), l, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	for _, pid := range left {
		waitFor(t, "the grandchild to be gone", func() bool { return gone(pid) })
	}
}

// A leftover that can't be ended: here this very process, which is never
// signalled. The lock isn't given out, and the error says who has it.
func TestLockRunRefusesWhenItCannotEndTheHolder(t *testing.T) {
	l, dir := unitRun(t)
	t.Chdir(dir) // so only the rule about this process speaks for it
	os.MkdirAll(filepath.Dir(l.Path), 0o700)
	mine, _ := openLock(l.Path)
	defer mine.Close()
	if ok, _ := tryLock(mine); !ok {
		t.Fatal("no lock")
	}
	defer func(d time.Duration) { killWait = d }(killWait)
	killWait = 100 * time.Millisecond
	f, err := lockRun(context.Background(), l, 100*time.Millisecond)
	if err == nil {
		f.Close()
		t.Fatal("the lock was given out while someone holds it")
	}
	says(t, err.Error(), "NOT started", l.Path, fmt.Sprintf("\n  pid %d, in %s\n", os.Getpid(), dir), fmt.Sprintf(`"kill %d"`, os.Getpid()), "then restart cuttle serve")
}

// Processes that look like a leftover and aren't: one with the same command
// and directory, one that only reads the lock file (a backup), and one that
// holds another state directory's lock for a unit of the same name.
func TestLookAlikesSurvive(t *testing.T) {
	l, d := unitRun(t)
	other, otherDir := unitRun(t)
	left := leave(t, l, d, sleeps)
	r, err := os.Open(l.Path)
	if err != nil {
		t.Fatal(err)
	}
	another := l
	another.Path += ".other"
	survive := map[string]int{
		"one in the run with another lock": leave(t, another, d, sleeps).Process.Pid,
		"same command and directory":       process(t, d, sleeps).Process.Pid,
		"a reader of the lock file":        process(t, d, sleeps, r).Process.Pid,
		"another state's controller":       leave(t, other, otherDir, sleeps).Process.Pid,
	}
	r.Close()
	f, err := lockRun(context.Background(), l, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	waitFor(t, "the leftover to be gone", func() bool { return gone(left.Process.Pid) })
	time.Sleep(100 * time.Millisecond)
	for what, pid := range survive {
		if gone(pid) {
			t.Errorf("%s was ended", what)
		}
	}
}

// The process that a pid names may change between finding it and signalling
// it. What is signalled is checked again after it is pinned.
func TestAReusedPidIsNotSignalled(t *testing.T) {
	l, d := unitRun(t)
	// It gives the lock up on USR1: from then on it stands for a stranger
	// that has the leftover's pid.
	c := leave(t, l, d, "trap 'exec 3>&-; echo > "+d+"/closed' USR1; "+sleeps)
	defer func(f func(int)) { testHookFound = f }(testHookFound)
	found := 0
	testHookFound = func(pid int) {
		if pid != c.Process.Pid {
			return
		}
		found++
		syscall.Kill(pid, syscall.SIGUSR1)
		waitFor(t, "the lock to be given up", func() bool { _, err := os.Stat(d + "/closed"); return err == nil })
	}
	f, err := lockRun(context.Background(), l, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if found == 0 {
		t.Fatal("it was never found: the test tests nothing")
	}
	if !survived(c.Process.Pid) {
		t.Fatal("a process that no longer holds the lock was signalled")
	}
}

// The supervisor's child holds the lock and the supervisor doesn't, so the
// lock frees when the child's last process ends, not when serve does.
func TestSupervisedChildHoldsTheLock(t *testing.T) {
	l, dir := unitRun(t)
	path := l.Path
	sup := NewSupervisor(nil)
	defer sup.StopAll()
	var mu sync.Mutex
	var cmds []*exec.Cmd
	start := func(ctx context.Context, _ int) *exec.Cmd {
		c := exec.CommandContext(ctx, "sleep", "60")
		c.Env = []string{"PATH=/usr/bin:/bin"}
		mu.Lock()
		cmds = append(cmds, c)
		mu.Unlock()
		return c
	}
	// Someone has the lock: the child must not start, and then does.
	left := leave(t, l, dir, ignores)
	if err := sup.Start(context.Background(), Spec{Name: "u", Cmd: start, Lock: &l, Grace: 3 * time.Second}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if st := sup.Statuses(); st[0].Running || gone(left.Process.Pid) {
		t.Fatalf("started beside the leftover: %+v", st)
	}
	for end := time.Now().Add(20 * time.Second); !sup.Statuses()[0].Running; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the child never started")
		}
	}
	if !gone(left.Process.Pid) {
		t.Fatal("two runs at once")
	}
	probe, err := openLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	mu.Lock()
	pid := cmds[len(cmds)-1].Process.Pid
	mu.Unlock()
	hs := holders(probe)
	has := false
	for _, h := range hs {
		has = has || h == pid
		if h == os.Getpid() {
			t.Fatal("the supervisor kept the lock: it would never free")
		}
	}
	if !has {
		t.Fatalf("holders %v, want the child %d among them", hs, pid)
	}
	sup.Stop("u")
	if ok, err := waitLock(context.Background(), probe, time.Second); !ok || err != nil {
		t.Fatalf("the lock isn't free after the stop: %v", err)
	}
}

// The second proof: a process that holds the lock and runs anywhere else is
// not signalled, and the unit doesn't start beside it.
func TestAHolderOutsideTheUnitsRunIsNotSignalled(t *testing.T) {
	logs(t)
	defer func(d time.Duration) { killWait = d }(killWait)
	killWait = 100 * time.Millisecond
	l, dir := unitRun(t)
	otherUnit := filepath.Join(l.Exports, "c0-1", "units", "v")
	os.MkdirAll(otherUnit, 0o700)
	_, otherState := unitRun(t)
	notUnits := filepath.Join(l.Exports, "c0-1", "libs", "u")
	os.MkdirAll(notUnits, 0o700)
	for what, at := range map[string]string{"elsewhere": t.TempDir(), "another unit": otherUnit,
		"another state": otherState, "the export itself": filepath.Dir(filepath.Dir(dir)), "a folder of its name, not under units/": notUnits} {
		c := leave(t, l, at, sleeps)
		f, err := lockRun(context.Background(), l, 100*time.Millisecond)
		if err == nil {
			f.Close()
			t.Errorf("%s: the lock was given out", what)
		} else if !strings.Contains(err.Error(), strconv.Itoa(c.Process.Pid)) {
			t.Errorf("%s: the error doesn't name it: %v", what, err)
		}
		if !survived(c.Process.Pid) {
			t.Errorf("%s: it was signalled", what)
		}
		syscall.Kill(c.Process.Pid, syscall.SIGKILL)
		waitFor(t, "the lock to be free", func() bool {
			f, err := openLock(l.Path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			ok, _ := tryLock(f)
			return ok
		})
	}
}

// More holders than a run can have: none is signalled.
func TestTooManyHoldersAreLeftAlone(t *testing.T) {
	for n, ended := range map[int]bool{8: true, 9: false} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			logs(t)
			l, dir := unitRun(t)
			os.MkdirAll(filepath.Dir(l.Path), 0o700)
			mine, err := openLock(l.Path)
			if err != nil {
				t.Fatal(err)
			}
			if ok, _ := tryLock(mine); !ok {
				t.Fatal("no lock")
			}
			var all []*exec.Cmd
			for range n {
				// One process each: a child of its own would be a holder too.
				all = append(all, process(t, dir, "echo up; exec sleep 60", mine))
			}
			mine.Close()
			f, err := lockRun(context.Background(), l, 5*time.Second)
			if err == nil {
				f.Close()
			}
			if ended != (err == nil) {
				t.Fatalf("%d holders: %v", n, err)
			}
			if !ended {
				says(t, err.Error(), "NOT started", "stopped none of them", "then restart cuttle serve")
			}
			time.Sleep(100 * time.Millisecond)
			for _, c := range all {
				if gone(c.Process.Pid) != ended {
					t.Errorf("process %d: gone %v, want %v", c.Process.Pid, !ended, ended)
				}
				if !ended {
					says(t, err.Error(), fmt.Sprintf("\n  pid %d, in %s\n", c.Process.Pid, dir))
				}
			}
		})
	}
}

// says checks that a message for a person holds each of want.
func says(t *testing.T, msg string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(msg, w) {
			t.Errorf("the message doesn't say %q:\n%s", w, msg)
		}
	}
}

// Only a process with both proofs is signalled, never its group: another
// member, which holds no lock, lives on.
func TestAGroupIsNotSignalled(t *testing.T) {
	logs(t)
	l, dir := unitRun(t)
	file := filepath.Join(t.TempDir(), "member")
	c := leave(t, l, dir, "sleep 60 3>&- & echo $! > "+file+"; trap '' TERM; echo up; exec sleep 60")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	member, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if g, err := syscall.Getpgid(member); err != nil || g != c.Process.Pid {
		t.Fatalf("group %d of the member: %v, want %d", g, err, c.Process.Pid)
	}
	probe, err := openLock(l.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	// Until it has closed its copy, a new member holds the lock too.
	waitFor(t, "the member to give the lock up", func() bool { hs := holders(probe); return len(hs) == 1 && hs[0] == c.Process.Pid })
	f, err := lockRun(context.Background(), l, 200*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	waitFor(t, "the leftover to be gone", func() bool { return gone(c.Process.Pid) })
	if !survived(member) {
		t.Fatal("a member of the leftover's group was signalled")
	}
}

// The sweep at serve's start finds units that nothing assigns any more, also
// when the state's path looks like a pattern, and a controller that holds no
// lock: that one is named in the log and left alone.
func TestEndLeftoversOfUnassignedUnits(t *testing.T) {
	lg := logs(t)
	h, ctx := fakeHost(t)
	h.StateDir = filepath.Join(h.StateDir, `plant[1]*?\`)
	c := leave(t, h.lock("old"), lastRun(t, h, "old", ""), sleeps)
	dir := filepath.Join(h.StateDir, "exports", "c0-1", "units", "older")
	os.MkdirAll(dir, 0o700)
	s := stranger(t, dir)
	waitFor(t, "it to be seen", func() bool { return len(controllers(h.lock("older").Exports)["older"]) == 1 })
	h.EndLeftovers(ctx)
	waitFor(t, "the leftover to be gone", func() bool { return gone(c.Process.Pid) })
	if !survived(s.Process.Pid) {
		t.Fatal("a controller without our lock was signalled")
	}
	pid := s.Process.Pid
	says(t, lg.String(), "WARNING: unit older: the unit is NOT started", fmt.Sprintf("\n  pid %d, in %s\n", pid, dir),
		fmt.Sprintf(`run "kill %d"`, pid), fmt.Sprintf(`"ps -p %d" lists no process`, pid), "then restart cuttle serve")
	// The same again is not logged twice.
	h.EndLeftovers(ctx)
	if n := strings.Count(lg.String(), "WARNING"); n != 1 {
		t.Errorf("%d warnings, want 1:\n%s", n, lg)
	}
}

// What was in the way went away and came back, the very same: the log says so
// again.
func TestAWarningThatComesBackIsLoggedAgain(t *testing.T) {
	lg := logs(t)
	h, ctx := fakeHost(t)
	defer func(d time.Duration) { killWait = d }(killWait)
	killWait = 100 * time.Millisecond
	h.Grace = 100 * time.Millisecond
	os.MkdirAll(filepath.Dir(h.lock("u").Path), 0o700)
	var said []string
	for range 2 {
		mine, err := openLock(h.lock("u").Path) // held by this process, which is never ended
		if err != nil {
			t.Fatal(err)
		}
		if ok, _ := tryLock(mine); !ok {
			t.Fatal("no lock")
		}
		err = h.clear(ctx, "u")
		mine.Close()
		if err == nil {
			t.Fatal("cleared beside a holder")
		}
		said = append(said, err.Error())
		if err := h.clear(ctx, "u"); err != nil {
			t.Fatal(err)
		}
	}
	if said[0] != said[1] {
		t.Fatalf("not the same reason, so the test tests nothing: %q", said)
	}
	if n := strings.Count(lg.String(), "WARNING"); n != 2 {
		t.Errorf("%d warnings, want 2:\n%s", n, lg)
	}
}

func TestEndLeftoversSaysWhenItCannotLook(t *testing.T) {
	lg := logs(t)
	h, ctx := fakeHost(t)
	h.EndLeftovers(ctx) // a new state directory
	if lg.String() != "" {
		t.Errorf("logged: %s", lg)
	}
	os.MkdirAll(h.StateDir, 0o700)
	os.WriteFile(filepath.Join(h.StateDir, "units"), nil, 0o600)
	h.EndLeftovers(ctx)
	dir := filepath.Join(h.StateDir, "units")
	says(t, lg.String(), "WARNING: looking for controllers", "may be running unseen", "What to do: ", dir, "then restart cuttle serve")
	err := h.clear(ctx, "u")
	if err == nil {
		t.Fatal("cleared without a lock file")
	}
	says(t, err.Error(), "NOT started", h.lock("u").Path, "may be running unseen", "What to do: ", "then restart cuttle serve")
}

// Init, this process and the ones above it are never signalled.
func TestNeverUpwards(t *testing.T) {
	for _, pid := range []int{-1, 0, 1, os.Getpid(), os.Getppid()} {
		if !above(pid) {
			t.Errorf("process %d may be signalled", pid)
		}
	}
	if c := process(t, "", sleeps); above(c.Process.Pid) {
		t.Error("a child counts as above")
	}
}

func TestOnlyOneServePerState(t *testing.T) {
	d := t.TempDir()
	f, err := LockState(d)
	if err != nil {
		t.Fatal(err)
	}
	if g, err := LockState(d); !errors.Is(err, ErrStateInUse) {
		g.Close()
		t.Fatalf("a second serve got the state: %v", err)
	}
	f.Close()
	g, err := LockState(d)
	if err != nil {
		t.Fatalf("the state isn't free after the first serve: %v", err)
	}
	g.Close()
}

func TestLockFileIsNotFollowed(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "elsewhere"), nil, 0o600)
	os.Symlink(filepath.Join(d, "elsewhere"), filepath.Join(d, "u.lock"))
	if f, err := openLock(filepath.Join(d, "u.lock")); err == nil {
		f.Close()
		t.Fatal("followed a symlink")
	}
	if err := unix.Mkfifo(filepath.Join(d, "v.lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err := openLock(filepath.Join(d, "v.lock")); err == nil {
		f.Close()
		t.Fatal("took a fifo for a lock file")
	}
}

// lastRun lays out what a killed serve leaves of a unit: its export with a
// newer retain file, the copy in retain/, and the record as given.
func lastRun(t *testing.T, h *NautHost, unit, record string) (udir string) {
	t.Helper()
	export := filepath.Join(h.StateDir, "exports", "c0-1")
	udir = filepath.Join(export, "units", unit)
	for _, d := range []string{udir, filepath.Join(h.StateDir, "units"), filepath.Join(h.StateDir, "retain")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(udir, "retain.json"), []byte(`{"gen":"while cuttle was down"}`), 0o600)
	os.WriteFile(h.retainPath(unit), []byte(`{"gen":"last copy"}`), 0o600)
	if record != "" {
		os.WriteFile(h.recordPath(unit), []byte(record), 0o600)
	}
	return udir
}

func TestLeftoverEndsAndItsRetainedStateIsTakenOver(t *testing.T) {
	logs(t)
	h, ctx := fakeHost(t)
	// Nothing assigns this unit any more: its controller ends all the same.
	udir := lastRun(t, h, "old", `{"export":"c0-1"}`)
	c := leave(t, h.lock("old"), udir, "trap 'echo \"{\\\"gen\\\":\\\"on SIGTERM\\\"}\" > retain.json; exit' TERM; "+sleeps)
	h.EndLeftovers(ctx)
	waitFor(t, "the leftover to be gone", func() bool { return gone(c.Process.Pid) })
	if b, _ := os.ReadFile(h.retainPath("old")); string(b) != "{\"gen\":\"on SIGTERM\"}\n" {
		t.Fatalf("retained state: %s", b)
	}
	if _, err := os.Stat(filepath.Join(h.StateDir, "exports", "c0-1")); !os.IsNotExist(err) {
		t.Fatal("the last run's export is still there")
	}
	if _, err := os.Stat(h.recordPath("old")); !os.IsNotExist(err) {
		t.Fatal("the record of a run that ended is still there")
	}
}

// The leftover ended by itself before serve came back: what it retained
// still counts.
func TestRetainedStateOfARunThatIsGone(t *testing.T) {
	logs(t)
	h, ctx := fakeHost(t)
	lastRun(t, h, "u", `{"export":"c0-1"}`)
	if err := h.Start(ctx, "u", "c1"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(h.roots["u"], "retain.json"))
	if string(got) != `{"gen":"while cuttle was down"}` {
		t.Fatalf("the new run starts from %s", got)
	}
	var rec runRecord
	if b, err := os.ReadFile(h.recordPath("u")); err != nil || !strings.Contains(string(b), filepath.Base(h.exports["u"])) {
		t.Fatalf("the new run isn't recorded: %s %v (%+v)", b, err, rec)
	}
	if err := h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h.recordPath("u")); !os.IsNotExist(err) {
		t.Fatal("a stopped run is still recorded")
	}
}

// A damaged record never stops a start and never leads out of exports/. The
// leftover is found without it.
func TestDamagedRecord(t *testing.T) {
	for name, rec := range map[string]string{
		"missing": "", "half-written": `{"export":"c0`, "empty": `{}`,
		"parent": `{"export":".."}`, "a path": `{"export":"../outside"}`, "gone": `{"export":"nope"}`,
	} {
		t.Run(name, func(t *testing.T) {
			logs(t)
			h, ctx := fakeHost(t)
			udir := lastRun(t, h, "u", rec)
			outside := filepath.Join(h.StateDir, "outside", "units", "u")
			os.MkdirAll(outside, 0o700)
			os.WriteFile(filepath.Join(outside, "retain.json"), []byte(`{"gen":"outside"}`), 0o600)
			c := leave(t, h.lock("u"), udir, sleeps)
			if err := h.Start(ctx, "u", "c1"); err != nil {
				t.Fatal(err)
			}
			if !gone(c.Process.Pid) {
				t.Error("the leftover still runs")
			}
			if got, _ := os.ReadFile(filepath.Join(h.roots["u"], "retain.json")); string(got) != `{"gen":"last copy"}` {
				t.Errorf("the new run starts from %s", got)
			}
			for _, keep := range []string{outside, udir} {
				if _, err := os.Stat(keep); err != nil {
					t.Errorf("%s was removed: %v", keep, err)
				}
			}
		})
	}
}

// When the retained state can't be copied, the only good copy stays.
func TestExportIsKeptWhenItsRetainedStateCannotBeCopied(t *testing.T) {
	lg := logs(t)
	h, ctx := fakeHost(t)
	udir := lastRun(t, h, "u", `{"export":"c0-1"}`)
	os.MkdirAll(h.retainPath("u")+".tmp", 0o700) // the copy can't be written
	if err := h.clear(ctx, "u"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(udir, "retain.json")); err != nil {
		t.Fatalf("the only good copy was removed: %v", err)
	}
	if !strings.Contains(lg.String(), udir) {
		t.Fatalf("the log doesn't say where it is: %s", lg)
	}
}

// Start refuses a unit whose leftover can't be ended, and one that a
// controller without our lock runs for; that one is never signalled.
func TestUnitDoesNotStartBesideAnotherController(t *testing.T) {
	lg := logs(t)
	h, ctx := fakeHost(t)
	mine, err := func() (*os.File, error) {
		os.MkdirAll(filepath.Dir(h.lock("u").Path), 0o700)
		return openLock(h.lock("u").Path)
	}()
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := tryLock(mine); !ok {
		t.Fatal("no lock")
	}
	defer func(d time.Duration) { killWait = d }(killWait)
	killWait = 100 * time.Millisecond
	h.Grace = 100 * time.Millisecond
	if err := h.Start(ctx, "u", "c1"); err == nil || !strings.Contains(err.Error(), "NOT started") {
		t.Fatalf("Start beside a leftover that can't be ended: %v", err)
	}
	mine.Close()

	udir := lastRun(t, h, "u", "")
	c := stranger(t, udir)
	waitFor(t, "it to be seen", func() bool { return len(controllers(h.lock("u").Exports)["u"]) == 1 })
	err = h.Start(ctx, "u", "c1")
	if err == nil {
		t.Fatal("Start beside a controller without our lock")
	}
	says(t, err.Error(), fmt.Sprintf("\n  pid %d, in %s\n", c.Process.Pid, udir), "then restart cuttle serve")
	says(t, lg.String(), "WARNING: unit u: "+err.Error())
	if len(h.Sup.Statuses()) != 0 || !survived(c.Process.Pid) {
		t.Fatal("a unit was started, or the stranger was stopped")
	}
	// Another unit's start doesn't care.
	if s, found := strangers(h.lock("v")); len(s) != 0 || found {
		t.Fatalf("strangers of v: %v %v", s, found)
	}
}

// between runs do between two looks at unit: n counts them from 1.
func between(t *testing.T, unit string, do func(n int)) {
	t.Helper()
	old, n := testHookLooked, 0
	t.Cleanup(func() { testHookLooked = old })
	testHookLooked = func(l RunLock) {
		if l.Unit == unit {
			n++
			do(n)
		}
	}
}

// end kills a stranger and waits until no look can see it.
func end(t *testing.T, c *exec.Cmd) {
	t.Helper()
	syscall.Kill(c.Process.Pid, syscall.SIGKILL)
	waitFor(t, "it to be gone", func() bool { return gone(c.Process.Pid) })
}

// A controller that forks (naut calls git) has, until the child's exec, a
// twin: the same command line in the same folder. Here that moment lasts
// exactly until the first look is over. Only the controller is named, so the
// next warning is the same and is not logged again.
func TestAForkOfAControllerIsNotNamed(t *testing.T) {
	lg := logs(t)
	h, ctx := fakeHost(t)
	file := filepath.Join(t.TempDir(), "child")
	fork := "(trap 'exec sleep 60' USR1; echo $BASHPID > " + file + "; while :; do read -t 0.05; done) <&0 & " +
		"while ! [ -s " + file + " ]; do read -t 0.01; done; " + sleeps
	udir := lastRun(t, h, "u", "")
	c := started(t, exec.Command("bash", append([]string{"-c", fork, "naut"}, runArgs...)...), udir)
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	two := func() int { return len(controllers(h.lock("u").Exports)["u"]) }
	if n := two(); n != 2 {
		t.Fatalf("%d controllers before the exec, want 2: the test tests nothing", n)
	}
	between(t, "u", func(n int) {
		if n == 1 {
			syscall.Kill(child, syscall.SIGUSR1)
			waitFor(t, "the child's exec", func() bool { return two() == 1 })
		}
	})
	err = h.Start(ctx, "u", "c1")
	if err == nil {
		t.Fatal("Start beside a controller without our lock")
	}
	says(t, err.Error(), fmt.Sprintf("\n  pid %d, in %s\n", c.Process.Pid, udir), fmt.Sprintf(`"kill %d"`, c.Process.Pid))
	if strings.Contains(err.Error(), fmt.Sprintf("pid %d,", child)) {
		t.Errorf("the child is named:\n%s", err)
	}
	if h.clear(ctx, "u") == nil {
		t.Fatal("cleared beside a controller without our lock")
	}
	if n := strings.Count(lg.String(), "WARNING"); n != 1 {
		t.Errorf("%d warnings, want 1:\n%s", n, lg)
	}
}

// The first look saw a controller and no later one does: it may be between
// two runs, so the unit doesn't start, and the message names nobody.
func TestAControllerThatWasThereAMomentAgo(t *testing.T) {
	logs(t)
	h, ctx := fakeHost(t)
	c := stranger(t, lastRun(t, h, "u", ""))
	between(t, "u", func(n int) {
		if n == 1 {
			end(t, c)
		}
	})
	err := h.Start(ctx, "u", "c1")
	if err == nil {
		t.Fatal("Start right after a controller without our lock was seen")
	}
	says(t, err.Error(), "NOT started", "a moment ago", "What to do: restart cuttle serve")
	if strings.Contains(err.Error(), "pid") || len(h.Sup.Statuses()) != 0 {
		t.Fatalf("a process is named, or the unit was started: %v", err)
	}
	// The restart that the message asks for: nothing is seen any more.
	if err := h.Start(ctx, "u", "c1"); err != nil {
		t.Fatal(err)
	}
}

// One controller ends and another takes its place between the looks: the one
// that stays is named.
func TestAControllerThatTakesAnothersPlaceIsNamed(t *testing.T) {
	logs(t)
	h, ctx := fakeHost(t)
	udir := lastRun(t, h, "u", "")
	a := stranger(t, udir)
	var b *exec.Cmd
	between(t, "u", func(n int) {
		switch n {
		case 1:
			end(t, a)
		case 3:
			b = stranger(t, udir)
		}
	})
	err := h.Start(ctx, "u", "c1")
	if err == nil || b == nil {
		t.Fatalf("Start beside a controller without our lock: %v", err)
	}
	says(t, err.Error(), fmt.Sprintf("\n  pid %d, in %s\n", b.Process.Pid, udir))
	if strings.Contains(err.Error(), fmt.Sprintf("pid %d,", a.Process.Pid)) {
		t.Errorf("the one that ended is named:\n%s", err)
	}
}

func TestSeenTwice(t *testing.T) {
	p, q, r := proc{10, "1"}, proc{11, "2"}, proc{12, "3"}
	reused := proc{10, "9"}
	type looks = [][]proc
	for name, c := range map[string]struct {
		looks looks // the last one repeats
		pids  []int
		found bool
		n     int // how many looks it takes
	}{
		"nothing":                       {looks{{}, {p}}, nil, false, 1},
		"the same twice":                {looks{{p, q}}, []int{10, 11}, true, 2},
		"a child in the first look":     {looks{{p, q}, {p}}, []int{10}, true, 3},
		"a child in the second look":    {looks{{p}, {p, q}, {p}}, []int{10}, true, 4},
		"another child in each look":    {looks{{p, q}, {p, r}, {p}, {p, proc{13, "4"}}, {p}, {p, proc{14, "5"}}}, []int{10}, true, 6},
		"gone":                          {looks{{p}, {}}, nil, true, 6},
		"gone and back":                 {looks{{p}, {}, {p}, {}}, []int{10}, true, 6},
		"another one after a gap":       {looks{{p}, {}, {}, {q}}, []int{11}, true, 5},
		"another one in the last look":  {looks{{p}, {}, {}, {}, {}, {q}}, nil, true, 6},
		"the pid is another process":    {looks{{p}, {reused}, {}}, nil, true, 6},
		"the pid is another, and stays": {looks{{p}, {reused}}, []int{10}, true, 3},
		"the start time can't be read":  {looks{{proc{10, ""}}}, []int{10}, true, 2},
	} {
		t.Run(name, func(t *testing.T) {
			n, waits := 0, 0
			pids, found := seenTwice(func() []proc {
				n++
				return c.looks[min(n, len(c.looks))-1]
			}, func() { waits++ })
			if !slices.Equal(pids, c.pids) || found != c.found || n != c.n || waits != n-1 {
				t.Errorf("pids %v found %v after %d looks and %d waits, want %v %v after %d", pids, found, n, waits, c.pids, c.found, c.n)
			}
		})
	}
}

// A look goes by the start time too: the same pid with another one is
// another process.
func TestStrangersGoByTheStartTime(t *testing.T) {
	logs(t)
	h, _ := fakeHost(t)
	stranger(t, lastRun(t, h, "u", ""))
	defer func(f func(int) string) { startOf = f }(startOf)
	n := 0
	startOf = func(int) string { n++; return strconv.Itoa(n) }
	began := time.Now()
	if s, found := strangers(h.lock("u")); len(s) != 0 || !found || n != 1+moreLooks {
		t.Errorf("%v %v after %d looks: another process each time counts as one", s, found, n)
	}
	if d := time.Since(began); d < moreLooks*lookGap {
		t.Errorf("%d looks in %v: no time between them", n, d)
	}
}

func TestStartOf(t *testing.T) {
	// A name that looks like more fields.
	prog := filepath.Join(t.TempDir(), "x) R 1 2 (y")
	if err := os.Symlink("/bin/sleep", prog); err != nil {
		t.Fatal(err)
	}
	var starts []int
	for _, name := range []string{prog, "/bin/sleep"} {
		c := exec.Command(name, "60")
		c.Args[0] = "sleep" // what a sleep that is many programs in one goes by
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { c.Process.Kill(); c.Wait() }()
		n, err := strconv.Atoi(startOf(c.Process.Pid))
		if err != nil || startOf(c.Process.Pid) != strconv.Itoa(n) {
			t.Fatalf("start of %s: %d %v", name, n, err)
		}
		starts = append(starts, n)
		time.Sleep(50 * time.Millisecond)
	}
	// In ticks of 10 ms: the second one started a little later.
	if d := starts[1] - starts[0]; d < 4 || d > 6000 {
		t.Errorf("started %d ticks apart: %v", d, starts)
	}
	if s := startOf(-1); s != "" {
		t.Errorf("no process started at %q", s)
	}
}

func TestStartOfARunningUnitIsRefused(t *testing.T) {
	logs(t)
	h, ctx := fakeHost(t)
	if err := h.Start(ctx, "u", "c1"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the unit", func() bool { return h.Port("u") != 0 })
	port := h.Port("u")
	if err := h.Start(ctx, "u", "c2"); err == nil {
		t.Fatal("started twice")
	}
	if h.Port("u") != port || h.Running()["u"] != "c1" {
		t.Fatal("the second start touched the running unit")
	}
}
