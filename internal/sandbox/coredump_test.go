package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/joyautomation/cuttle/internal/crashlock"
	"golang.org/x/sys/unix"
)

// Core dumps and signals. The helper sets RLIMIT_CORE to 1,
// soft and hard. At exactly 1 the kernel dumps no core, not even to a
// piped core_pattern ("RLIMIT_CORE is set to 1, aborting core"), and the
// wait status says so (WCOREDUMP clear). At 0, with a piped core_pattern,
// the kernel hands the core to the handler, which decides for itself.

// coreHolder stands in for the CLI holding the setup-token in memory: it
// reads a dummy token from stdin, keeps copies of it, and dies of SIGABRT.
func coreHolder() int {
	tok, _ := io.ReadAll(os.Stdin)
	held := bytes.Repeat(append(tok, '\n'), 64)
	debug.SetTraceback("crash")
	unix.Kill(os.Getpid(), unix.SIGABRT)
	time.Sleep(5 * time.Second)
	runtime.KeepAlive(held)
	return 0
}

// coreParent runs a core holder as its child, the token on its stdin, and
// prints whether the kernel says it dumped core (WCOREDUMP).
func coreParent(token string) int {
	self, _ := os.Executable()
	cmd := exec.Command(self, "core-holder")
	cmd.Env = os.Environ()
	cmd.Stdin = strings.NewReader(token)
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			fmt.Printf("== child: signal %d, core dumped %v\n", int(ws.Signal()), ws.CoreDump())
			return 0
		}
	}
	fmt.Println("== child:", err)
	return 0
}

// coreLimits prints the process's own core limit, then tries what a
// hostile process in the sandbox would: raise its hard limit, lower
// another process's limit with prlimit (here its own child's), and lower
// its own (prlimit64, setrlimit, and prlimit64 with the new limit at an
// address whose low word is 0). As controls it reads its limit and sets
// another resource's, both of which must still work.
func coreLimits() int {
	var r unix.Rlimit
	unix.Getrlimit(unix.RLIMIT_CORE, &r)
	fmt.Printf("== core %d %d\n", r.Cur, r.Max)
	err := unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{Cur: unix.RLIM_INFINITY, Max: unix.RLIM_INFINITY})
	fmt.Printf("== raise: %v\n", err)
	child := exec.Command("/bin/sleep", "30")
	if err := child.Start(); err != nil {
		fmt.Println("== child:", err)
		return 1
	}
	defer child.Process.Kill()
	err = unix.Prlimit(child.Process.Pid, unix.RLIMIT_CORE, &unix.Rlimit{Cur: 0, Max: 0}, nil)
	fmt.Printf("== prlimit other: %v\n", err)
	soft, hard, _ := coreLimitOf(child.Process.Pid)
	fmt.Printf("== other now %s %s\n", soft, hard)
	lower := unix.Rlimit{Cur: 0, Max: r.Max}
	err = unix.Prlimit(0, unix.RLIMIT_CORE, &lower, nil)
	fmt.Printf("== prlimit self: %v\n", err)
	_, _, errno := unix.RawSyscall(unix.SYS_SETRLIMIT, unix.RLIMIT_CORE, uintptr(unsafe.Pointer(&lower)), 0)
	fmt.Printf("== setrlimit self: %v\n", errnoErr(errno))
	// The new limit at 0x10_0000_0000 (64 GiB, in reach of a 39-bit arm64
	// address space): a filter that reads only the
	// pointer's low word would take it for NULL.
	// (A memfd holding the struct, mapped there: no Go pointer to it.)
	const high = 0x10_0000_0000
	mfd, err := unix.MemfdCreate("rlimit", 0)
	if err == nil {
		buf := make([]byte, 16)
		binary.NativeEndian.PutUint64(buf, lower.Cur)
		binary.NativeEndian.PutUint64(buf[8:], lower.Max)
		_, err = unix.Write(mfd, buf)
	}
	addr, _, errno := unix.Syscall6(unix.SYS_MMAP, high, 4096, unix.PROT_READ, unix.MAP_PRIVATE|unix.MAP_FIXED_NOREPLACE, uintptr(mfd), 0)
	if err != nil || errno != 0 || addr != high {
		fmt.Printf("== mmap: %v %v %#x\n", err, errnoErr(errno), addr)
		return 1
	}
	_, _, errno = unix.RawSyscall6(unix.SYS_PRLIMIT64, 0, unix.RLIMIT_CORE, high, 0, 0, 0)
	fmt.Printf("== prlimit high pointer: %v\n", errnoErr(errno))
	var now unix.Rlimit
	err = unix.Prlimit(0, unix.RLIMIT_CORE, nil, &now)
	fmt.Printf("== read: %v, core %d %d\n", err, now.Cur, now.Max)
	// The lock is on every thread of the helper (TSYNC), not only on the
	// one that happened to fork this process.
	mine := seccompFilters(fmt.Sprintf("/proc/%d/status", os.Getpid()))
	tasks, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/status", os.Getppid()))
	fewer := 0
	for _, st := range tasks {
		if seccompFilters(st) < mine {
			fewer++
		}
	}
	fmt.Printf("== my filters (bwrap's and the lock, at least): %v\n", mine >= 2)
	fmt.Printf("== helper threads %d, with fewer filters than mine: %d\n", len(tasks), fewer)
	var nf unix.Rlimit
	unix.Getrlimit(unix.RLIMIT_NOFILE, &nf)
	err = unix.Prlimit(0, unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: nf.Cur - 1, Max: nf.Max}, nil)
	fmt.Printf("== nofile prlimit: %v\n", err)
	nf.Cur -= 2
	_, _, errno = unix.RawSyscall(unix.SYS_SETRLIMIT, unix.RLIMIT_NOFILE, uintptr(unsafe.Pointer(&nf)), 0)
	fmt.Printf("== nofile setrlimit: %v\n", errnoErr(errno))
	return 0
}

// seccompFilters reads Seccomp_filters from a /proc status file; -1 if
// it can't.
func seccompFilters(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return -1
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "Seccomp_filters:"); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				return n
			}
		}
	}
	return -1
}

func errnoErr(e syscall.Errno) error {
	if e == 0 {
		return nil
	}
	return e
}

// crashDirsAnd lists the regular files in CrashDirs and dirs.
func crashDirsAnd(dirs ...string) map[string]time.Time {
	m := crashFiles()
	for _, d := range dirs {
		ents, _ := os.ReadDir(d)
		for _, e := range ents {
			if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() {
				m[d+"/"+e.Name()] = fi.ModTime()
			}
		}
	}
	return m
}

func newFiles(t *testing.T, before, after map[string]time.Time, token string) {
	t.Helper()
	for p, m := range after {
		if old, ok := before[p]; (ok && old.Equal(m)) || apportOwnReport(p) {
			continue
		}
		data, err := os.ReadFile(p)
		t.Errorf("new file %s after the crash: %d bytes, err %v, holds the token %v", p, len(data), err, bytes.Contains(data, []byte(token)))
	}
}

// holdCrashLock keeps another package's core check off this test's crashes, until the
// test is over, settleCrashDirs included.
func holdCrashLock(t *testing.T) {
	t.Helper()
	release, err := crashlock.Hold()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
}

// settleCrashDirs waits, after a control crash the kernel was let dump,
// until the host's crash handler is done with it: until CrashDirs have
// been still, with no handler at work, for 6 s in a row. It fails the test,
// naming what still went on, if that takes more than 60 s.
//
// Why: a control's core goes to the
// host's handler, which may go on writing after the test has moved on. On
// GitHub's ubuntu-24.04 runner systemd-coredump stores the core at once,
// then apport, handed it, crashes on the sandbox-only exe path and files
// its own report (see apportOwnReport), measured 4.4 to 6.2 s after the
// core and later still on a slow machine. Without this wait that file lands
// inside the next test's CoreCheck or newFiles and fails it. Silence in the
// dirs alone doesn't show that the handler is done, so its units are asked
// too. The check can't let the file pass on its name alone: there it is
// root's, 0640, so unreadable, and only a read shows it holds no core; so
// the wait is here, in the tests that make the crash, and the check stays
// closed.
//
// Where the handler isn't a unit (apport straight from core_pattern) or
// systemctl can't be asked, the 6 s of silence are all there is.
func settleCrashDirs(t *testing.T) {
	t.Helper()
	start := time.Now()
	var unitsErr error
	seen := map[string]bool{}
	changed, err := settle(250*time.Millisecond, 6*time.Second, 60*time.Second, crashFiles, func() []string {
		units, err := crashHandlers()
		if err != nil {
			unitsErr = err
		}
		for _, u := range units {
			seen[u] = true
		}
		return units
	})
	if err != nil {
		t.Fatalf("after a control crash: %v", err)
	}
	if unitsErr != nil {
		t.Logf("the crash handlers' units couldn't be asked, so only the crash dirs were watched: %v", unitsErr)
	} else if pat, _ := os.ReadFile("/proc/sys/kernel/core_pattern"); len(seen) == 0 && bytes.Contains(pat, []byte("systemd-coredump")) {
		t.Logf("no unit of systemd-coredump was seen at work after a control crash: it was done before the wait began, or its units have other names")
	}
	if changed != nil {
		t.Logf("the crash dirs settled %v after a control crash; last change: %v; handlers seen: %d", time.Since(start).Round(time.Millisecond), changed, len(seen))
	}
}

// settle looks every poll until files has stayed the same and busy has
// named nothing for still in a row, and returns the last change seen. It is
// an error if that takes more than limit.
func settle(poll, still, limit time.Duration, files func() map[string]time.Time, busy func() []string) (changed []string, err error) {
	start := time.Now()
	last, lastChange := files(), start
	for time.Since(lastChange) < still {
		if time.Since(start) > limit {
			return changed, fmt.Errorf("the crash dirs or their handlers were still at work after %v: %v", limit, changed)
		}
		time.Sleep(poll)
		// The handlers first: a file written between the two looks is then
		// in this look at the dirs or makes the next one differ.
		diff := busy()
		now := files()
		for p, m := range now {
			if old, ok := last[p]; !ok || !old.Equal(m) {
				diff = append(diff, p)
			}
		}
		for p := range last {
			if _, ok := now[p]; !ok {
				diff = append(diff, p+" (gone)")
			}
		}
		if len(diff) > 0 {
			changed, last, lastChange = diff, now, time.Now()
		}
	}
	return changed, nil
}

// crashHandlers names the systemd units at work on a crash:
// systemd-coredump's, which stores the core, and Ubuntu's, which hands it to
// apport next. It needs no root.
func crashHandlers() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", "list-units", "--all", "--plain", "--no-legend", "--no-pager",
		"systemd-coredump@*", "apport-coredump-hook@*").Output()
	if err != nil {
		return nil, fmt.Errorf("systemctl list-units: %w", err)
	}
	return unitsAtWork(string(out)), nil
}

// unitsAtWork picks the units that are neither inactive nor failed from
// systemctl list-units' lines (UNIT LOAD ACTIVE SUB DESCRIPTION). Both
// kinds stay listed once they are done.
func unitsAtWork(list string) []string {
	var units []string
	for _, l := range strings.Split(list, "\n") {
		if f := strings.Fields(l); len(f) >= 3 && f[2] != "inactive" && f[2] != "failed" {
			units = append(units, f[0]+" ("+f[2]+")")
		}
	}
	return units
}

// The lines are from GitHub's ubuntu-24.04 runner.
func TestUnitsAtWork(t *testing.T) {
	const core, hook = "systemd-coredump@0-25706-0.service", "apport-coredump-hook@0-25706-0.service"
	for _, c := range []struct{ name, list, want string }{
		{"none", "", "[]"},
		{"the core is being stored", hook + " loaded inactive dead    " + hook + "\n" +
			core + "     loaded active   running Process Core Dump (PID 25706/UID 0)\n", "[" + core + " (active)]"},
		{"apport has it", hook + " loaded activating start start " + hook + "\n" +
			core + "     loaded inactive   dead        Process Core Dump (PID 25706/UID 0)\n", "[" + hook + " (activating)]"},
		{"on its way out", hook + " loaded deactivating stop " + hook + "\n", "[" + hook + " (deactivating)]"},
		{"both done, apport having failed", hook + " loaded failed   failed " + hook + "\n" +
			core + "     loaded inactive dead   Process Core Dump (PID 25706/UID 0)\n", "[]"},
	} {
		if got := fmt.Sprint(unitsAtWork(c.list)); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// settle waits for a handler that is silent for longer than still, and for
// the report it files at the end; it doesn't wait for ever.
func TestSettle(t *testing.T) {
	const poll, still = 5 * time.Millisecond, 100 * time.Millisecond
	const works = 4 * still
	start := time.Now()
	done := func() bool { return time.Since(start) > works }
	files := func() map[string]time.Time {
		if done() {
			return map[string]time.Time{"report": start}
		}
		return map[string]time.Time{}
	}
	idle := func() []string { return nil }
	handler := func() []string {
		if done() {
			return nil
		}
		return []string{"hook"}
	}
	changed, err := settle(poll, still, time.Minute, files, handler)
	if took := time.Since(start); err != nil || fmt.Sprint(changed) != "[report]" || took < works+still {
		t.Errorf("a silent handler: last change %v, %v, after %v; want its report and at least %v", changed, err, took, works+still)
	}
	start = time.Now()
	if changed, err := settle(poll, still, time.Minute, files, idle); err != nil || changed != nil {
		t.Errorf("control: without the handler's word the report is missed: last change %v, %v", changed, err)
	}
	start = time.Now()
	if _, err := settle(poll, still, 2*still, files, handler); err == nil || !strings.Contains(err.Error(), "hook") {
		t.Errorf("a handler that goes on past the limit: %v", err)
	}
}

// The helper's core limit holds in the agent profile: it is 1/1, it can't
// be raised, and prlimit can't lower another process's (seccomp), so a
// crash dumps no core, whatever core_pattern is. Runs anywhere bwrap does.
func TestCoreLimit(t *testing.T) {
	holdCrashLock(t)
	b := newTB(t)
	_, tokens := dummyCred(t)
	if cp, err := os.ReadFile("/proc/sys/kernel/core_pattern"); err == nil {
		// A file pattern (as on many CI hosts) makes this the run of the
		// file path that needs root to set up by hand.
		t.Logf("core_pattern: %s", strings.TrimSpace(string(cp)))
	}
	t.Run("limits", func(t *testing.T) {
		code, err, out := run(t, b, Spec{Profile: Agent, Argv: probeArgv("core-limits")})
		if code != 0 || err != nil {
			t.Fatalf("exit %d %v:\n%s", code, err, out)
		}
		for _, want := range []string{"== core 1 1\n", "== raise: operation not permitted\n",
			"== prlimit other: operation not permitted\n", "== other now 1 1\n",
			// not even its own, by either call.
			"== prlimit self: operation not permitted\n", "== setrlimit self: operation not permitted\n",
			"== prlimit high pointer: operation not permitted\n", "== read: <nil>, core 1 1\n",
			"== nofile prlimit: <nil>\n", "== nofile setrlimit: <nil>\n", "== my filters (bwrap's and the lock, at least): true\n", "with fewer filters than mine: 0\n"} {
			if !strings.Contains(out, want) {
				t.Errorf("want %q in:\n%s", want, out)
			}
		}
	})
	t.Run("control: the same calls work without the filters", func(t *testing.T) {
		self, _ := os.Executable()
		cmd := exec.Command(self, "core-limits")
		cmd.Env = append(os.Environ(), "CUTTLE_SBX_PROBE=1")
		out, _ := cmd.CombinedOutput()
		for _, want := range []string{"== prlimit other: <nil>\n", "== other now 0 0\n", "== prlimit self: <nil>\n",
			"== setrlimit self: <nil>\n", "== prlimit high pointer: <nil>\n"} {
			if !strings.Contains(string(out), want) {
				t.Errorf("on the host, %q is missing, so the check above proves nothing:\n%s", want, out)
			}
		}
	})
	t.Run("a crash dumps no core", func(t *testing.T) {
		tree := b.dir(t, "core-1")
		before := crashDirsAnd(tree)
		code, err, out := run(t, b, Spec{Profile: Agent, Argv: probeArgv("core-parent", tokens[0]),
			ReadWrite: []Bind{{Src: tree, Dst: "/work"}}, Dir: "/work"})
		if code != 0 || err != nil || !strings.Contains(out, "== child: signal 6, core dumped false\n") {
			t.Errorf("exit %d %v:\n%s", code, err, out)
		}
		time.Sleep(500 * time.Millisecond)
		newFiles(t, before, crashDirsAnd(tree), tokens[0])
	})
	t.Run("control: without the limit the kernel dumps it", func(t *testing.T) {
		bu := newTB(t)
		bu.coreLimitForTests = "unlimited"
		code, err, out := run(t, bu, Spec{Profile: Agent, Argv: probeArgv("core-parent", "not-a-token")})
		if code != 0 || err != nil || !strings.Contains(out, "== child: signal 6, core dumped true\n") {
			t.Errorf("exit %d %v:\n%s", code, err, out)
		}
		settleCrashDirs(t)
	})
}

// CoreCheck, the start-time check: it passes under the helper's limit and
// fails without it.
func TestCoreCheck(t *testing.T) {
	holdCrashLock(t)
	b := newTB(t)
	if err := b.CoreCheck(context.Background()); err != nil {
		t.Errorf("CoreCheck: %v", err)
	}
	if ents, _ := os.ReadDir(b.root); len(ents) != 0 {
		t.Errorf("CoreCheck left %v in its root", ents)
	}
	bu := newTB(t)
	bu.coreLimitForTests = "unlimited"
	err := bu.CoreCheck(context.Background())
	if err == nil || !strings.Contains(err.Error(), "dumped") {
		t.Errorf("control: CoreCheck without the limit: %v", err)
	}
	settleCrashDirs(t)
}

// apportLog returns /var/log/apport.log's lines after the first n. A log that
// isn't there yet has none.
func apportLog(n int) ([]string, int, error) {
	f, err := os.Open("/var/log/apport.log")
	if errors.Is(err, os.ErrNotExist) {
		return nil, n, nil
	}
	if err != nil {
		return nil, n, err
	}
	defer f.Close()
	var out []string
	i := 0
	s := bufio.NewScanner(f)
	for s.Scan() {
		if i >= n {
			out = append(out, s.Text())
		}
		i++
	}
	return out, i, s.Err()
}

// Where core_pattern pipes to apport (the dev box): what apport does with a
// crash in the agent profile. At the
// helper's limit of 1 the kernel never calls it. At 0 and unlimited (the
// helper told otherwise) it is called, sees other mount and pid namespaces,
// forwards the crash to /run/apport.socket in the process's root, finds
// none, and drops it. That drop is a second layer, not the rule; it rests
// on the sandbox having no /run/apport.socket and a cgroup outside
// system.slice, which this checks too. Token-free: the token is random.
func TestCoreDumpHandler(t *testing.T) {
	pat, _ := os.ReadFile("/proc/sys/kernel/core_pattern")
	if !strings.HasPrefix(string(pat), "|/usr/share/apport/apport ") {
		if os.Getenv("CUTTLE_REQUIRE_APPORT") != "" {
			t.Fatalf("this job must run this test, not skip it: core_pattern doesn't pipe to apport: %q", pat)
		}
		t.Skipf("core_pattern doesn't pipe to apport: %q", pat)
	}
	holdCrashLock(t)
	b := newTB(t)
	_, tokens := dummyCred(t)
	token := tokens[0]
	_, logN, logErr := apportLog(0)
	t.Run("no apport socket, not system.slice", func(t *testing.T) {
		// The probe waits on stdin, so its cgroup can be read from the host
		// (inside, the cgroup namespace shows "/"): apport reads it from the
		// host too.
		var out bytes.Buffer
		pr, pw := io.Pipe()
		h, err := b.Start(context.Background(), Spec{Profile: Agent, Argv: probeArgv("apport-socket"),
			Env: withProbe(map[string]string{}), Stdin: pr, Stdout: &out, Stderr: &out})
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		var cg string
		waitFor(t, func() bool { cg = hostCgroup("apport-socket"); return cg != "" })
		pw.Close()
		if code, err := h.Wait(); code != 0 || err != nil {
			t.Fatalf("exit %d %v:\n%s", code, err, out.String())
		}
		t.Logf("%shost cgroup: %s", out.String(), cg)
		if !strings.Contains(out.String(), "== bind /run/apport.socket: refused") {
			t.Errorf("the sandbox could make /run/apport.socket, so it could receive a forwarded core:\n%s", out.String())
		}
		if strings.Contains(cg, "/system.slice") {
			t.Errorf("the sandbox's cgroup is under system.slice, where apport handles a crash locally: %s", cg)
		}
	})
	for _, limit := range []string{"", "0", "unlimited"} {
		name := "crash at the helper's limit"
		if limit != "" {
			name = "crash at limit " + limit
		}
		t.Run(name, func(t *testing.T) {
			bl := b
			if limit != "" {
				bl = newTB(t)
				bl.coreLimitForTests = limit
			}
			tree := bl.dir(t, "core")
			before := crashDirsAnd(tree)
			code, err, out := run(t, bl, Spec{Profile: Agent, Argv: probeArgv("core-parent", token),
				ReadWrite: []Bind{{Src: tree, Dst: "/work"}}, Dir: "/work"})
			if code != 0 || err != nil {
				t.Fatalf("exit %d %v:\n%s", code, err, out)
			}
			wantDumped := limit != ""
			if !strings.Contains(out, fmt.Sprintf("core dumped %v\n", wantDumped)) {
				t.Errorf("want core dumped %v:\n%s", wantDumped, out)
			}
			// Apport runs after the process is gone. When it is due, wait
			// for its first line; when it isn't, the whole time, so that a
			// late line is seen. Its wording differs by version, so any new
			// line counts (the log is read by group adm).
			var lines []string
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) && (!wantDumped || len(lines) == 0) {
				var l []string
				l, logN, logErr = apportLog(logN)
				lines = append(lines, l...)
				time.Sleep(200 * time.Millisecond)
			}
			for _, l := range lines {
				t.Logf("apport: %s", l)
			}
			if !wantDumped && len(lines) > 0 {
				t.Errorf("apport was called at the limit of 1")
			}
			// The control for that: where apport is called, its log shows it.
			if limit == "unlimited" && len(lines) == 0 {
				t.Logf("apport.log gained nothing when apport was called (read error: %v): the check that it isn't called at the limit of 1 PROVED NOTHING", logErr)
			}
			newFiles(t, before, crashDirsAnd(tree), token)
			if wantDumped {
				settleCrashDirs(t)
				// A late line of this crash isn't the next one's.
				_, logN, logErr = apportLog(logN)
			}
		})
	}
}

// apportSocket tries to make /run/apport.socket, where apport forwards a
// crash from another namespace, then waits for stdin to close.
func apportSocket() int {
	err := os.MkdirAll("/run", 0o755)
	if err == nil {
		var fd int
		if fd, err = unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0); err == nil {
			err = unix.Bind(fd, &unix.SockaddrUnix{Name: "/run/apport.socket"})
		}
	}
	if err != nil {
		fmt.Println("== bind /run/apport.socket: refused:", err)
	} else {
		fmt.Println("== bind /run/apport.socket: bound")
	}
	io.Copy(io.Discard, os.Stdin)
	return 0
}

// hostCgroup is the cgroup, as the host sees it, of a probe whose argv is
// exactly the probe and mode; "" if none is running.
func hostCgroup(mode string) string {
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		cmd, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil || string(cmd) != ToolsDir+"/probe\x00"+mode+"\x00" {
			continue
		}
		cg, _ := os.ReadFile("/proc/" + e.Name() + "/cgroup")
		return strings.TrimSpace(string(cg))
	}
	return ""
}

// nondumpable makes the process non-dumpable, as the runner makes itself
// in subscription mode, then either starts a sandbox and runs
// CoreCheck (mode "start": what the runner does afterwards, /proc/self
// reads included, must still work) or dies of SIGABRT at an unlimited core
// limit (mode "crash": the kernel must dump no core of it).
func nondumpable(mode, root string) int {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		fmt.Println("== prctl:", err)
		return 1
	}
	switch mode {
	case "crash":
		var r unix.Rlimit
		unix.Getrlimit(unix.RLIMIT_CORE, &r)
		unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{Cur: r.Max, Max: r.Max})
		debug.SetTraceback("crash")
		unix.Kill(os.Getpid(), unix.SIGABRT)
		time.Sleep(5 * time.Second)
		return 0
	case "start":
		b := testBwrap(root)
		var out bytes.Buffer
		h, err := b.Start(context.Background(), Spec{Profile: Agent, Argv: probeArgv("environ"), Env: map[string]string{"CUTTLE_SBX_PROBE": "1"}, Stdout: &out, Stderr: &out})
		if err != nil {
			fmt.Println("== start:", err)
			return 1
		}
		code, err := h.Wait()
		fmt.Printf("== sandbox exit %d %v\n", code, err)
		fmt.Printf("== core check: %v\n", b.CoreCheck(context.Background()))
		return 0
	}
	return 2
}

// The runner is non-dumpable in subscription mode: it still starts
// sandboxes and runs the core check, and the kernel dumps no core of it,
// whatever its limit and core_pattern.
func TestNonDumpableRunner(t *testing.T) {
	needBwrap(t)
	self, _ := os.Executable()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	cmd := exec.Command(self, "nondumpable", "start", root)
	cmd.Env = append(os.Environ(), "CUTTLE_SBX_PROBE=1")
	out, _ := cmd.CombinedOutput()
	if !strings.Contains(string(out), "== sandbox exit 0 <nil>\n") || !strings.Contains(string(out), "== core check: <nil>\n") {
		t.Errorf("a non-dumpable runner:\n%s", out)
	}
	cmd = exec.Command(self, "nondumpable", "crash", root)
	cmd.Env = append(os.Environ(), "CUTTLE_SBX_PROBE=1")
	err := cmd.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("the crash: %v", err)
	}
	ws := ee.Sys().(syscall.WaitStatus)
	if !ws.Signaled() || ws.Signal() != syscall.SIGABRT || ws.CoreDump() {
		t.Errorf("a non-dumpable process: signaled %v %v, core dumped %v", ws.Signaled(), ws.Signal(), ws.CoreDump())
	}
}

// cliPID finds, on the host, the process whose command line holds marker.
func cliPID(marker string) int {
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if bytes.HasPrefix(b, []byte(ToolsDir+"/claude\x00")) && bytes.Contains(b, []byte(marker)) {
			return pid
		}
	}
	return 0
}

// The real claude CLI (the installed binary, in the agent profile, with a
// DUMMY token on fd 4 as in subscription mode) killed by a crash signal
// dumps no core and leaves no crash file. Control: at an unlimited core
// limit the same kill does dump (the kernel's bit is set).
func TestRealCLICrash(t *testing.T) {
	cli, err := exec.LookPath("claude")
	if err != nil {
		if os.Getenv("CUTTLE_REQUIRE_CLAUDE") != "" {
			t.Fatal("this job must run this test, not skip it: no claude CLI")
		}
		t.Skip("no claude CLI")
	}
	holdCrashLock(t)
	cli, _ = filepath.EvalSymlinks(cli)
	t.Logf("the CLI: %s", cli)
	tok := []byte("sk-ant-oat01-" + strings.Repeat("D", 90))
	crash := func(t *testing.T, limit string, sig unix.Signal) string {
		b := newTB(t)
		b.Tools["claude"] = cli
		b.coreLimitForTests = limit
		tree := b.dir(t, "tree")
		before := crashDirsAnd(tree)
		marker := "crash-" + strconv.Itoa(int(time.Now().UnixNano()))
		// An *os.File, so Wait doesn't wait on a copy: the CLI waits on
		// its brief, which never comes.
		stdin, keep, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer keep.Close()
		defer stdin.Close()
		var out lockedBuf
		h, err := b.Start(context.Background(), Spec{Profile: Agent,
			Argv: []string{ToolsDir + "/claude", "-p", "--output-format", "stream-json", "--verbose", "--model", marker},
			Env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR": "4", "ANTHROPIC_BASE_URL": "http://api.anthropic.com:18443",
				"DISABLE_AUTOUPDATER": "1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "DISABLE_TELEMETRY": "1", "DISABLE_ERROR_REPORTING": "1"},
			Hosts:     []string{"api.anthropic.com"},
			Forwards:  []Forward{{Dir: Out, Port: 18443, Socket: fwdServer(t)}},
			TokenPipe: tokenPipe(t, tok),
			ReadWrite: []Bind{{Src: tree, Dst: "/work"}}, Dir: "/work",
			Stdin: stdin, Stdout: &out, Stderr: &out})
		if err != nil {
			t.Fatal(err)
		}
		var pid int
		for i := 0; i < 100 && pid == 0; i++ {
			time.Sleep(50 * time.Millisecond)
			pid = cliPID(marker)
		}
		if pid == 0 {
			h.Stop(time.Second)
			t.Fatalf("the CLI didn't start:\n%s", out.String())
		}
		time.Sleep(time.Second) // let it start up and read its fd
		unix.Kill(pid, sig)
		waited := make(chan struct{})
		var code int
		go func() { code, err = h.Wait(); close(waited) }()
		select {
		case <-waited:
		case <-time.After(20 * time.Second):
			h.Stop(time.Second)
			<-waited
			t.Errorf("%v didn't end the CLI", sig)
		}
		time.Sleep(500 * time.Millisecond)
		if limit != "unlimited" {
			newFiles(t, before, crashDirsAnd(tree), string(tok))
		}
		o := out.String()
		if bytes.Contains([]byte(o), tok) {
			t.Error("the token is in the CLI's output")
		}
		t.Logf("%v at %s: exit %d %v; %s", sig, limit, code, err, lastLine(o, killedLine))
		return o
	}
	for _, sig := range []unix.Signal{unix.SIGSEGV, unix.SIGABRT, unix.SIGBUS, unix.SIGQUIT, unix.SIGILL} {
		t.Run(sig.String(), func(t *testing.T) {
			o := crash(t, "", sig)
			if strings.Contains(o, ", core dumped: yes") {
				t.Errorf("dumped:\n%s", o)
			}
		})
	}
	t.Run("control: unlimited", func(t *testing.T) {
		o := crash(t, "unlimited", unix.SIGABRT)
		if !strings.Contains(o, killedLine+" 6, core dumped: yes") {
			t.Errorf("the control didn't dump, so the cases above prove nothing:\n%s", o)
		}
		settleCrashDirs(t)
	})
}

func lastLine(s, prefix string) string {
	i := strings.LastIndex(s, prefix)
	if i < 0 {
		return "(no killed line)"
	}
	s = s[i:]
	if j := strings.IndexByte(s, '\n'); j >= 0 {
		s = s[:j]
	}
	return s
}
