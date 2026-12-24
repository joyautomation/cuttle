package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Escape tests from a review. Each was checked by removing
// the fix it covers and watching it fail.

// Finding 1: a file deleted while still open is invisible to the tree walk;
// the free-space floor still catches it.
func TestBwrapFreeSpaceFloor(t *testing.T) {
	b := newTB(t)
	tree := b.dir(t, "tree")
	tf, err := os.Open(tree)
	if err != nil {
		t.Fatal(err)
	}
	defer tf.Close()
	// The walk never runs here: only the floor's own fast poll can catch
	// the writer (a 2 s poll once let 400 MiB
	// past the floor).
	b.WatchEvery = time.Hour
	var free int64
	// The filesystem is shared with everything else on the host: a floor
	// a few MiB under what is free now, so only this sandbox's writes
	// cross it. When another program frees more than that meanwhile (the tests of
	// other packages build and delete whole binaries), they don't, and it is measured
	// again. Free space that stays below the floor with nobody killed is the floor's failure.
	for try := 1; ; try++ {
		if free, err = freeBytes(tf); err != nil {
			t.Fatal(err)
		}
		b.MinFreeBytes = free - 8<<20
		below := belowFor(tf, b.MinFreeBytes)
		code, err, out := run(t, b, Spec{Profile: Agent, Argv: probeArgv("fill-unlinked", "/work/gone"),
			ReadWrite: []Bind{{Src: tree, Dst: "/work"}}, Limits: Limits{DiskBytes: 1 << 30}})
		long := below()
		if errors.Is(err, ErrDiskCap) && code != 0 {
			break
		}
		msg := fmt.Sprintf("an unlinked file passed the floor, and the disk was below it for %v: %d %v %s", long, code, err, out)
		if try == 5 || long >= 500*time.Millisecond {
			t.Fatal(msg)
		}
		t.Log(msg)
	}
	// Below the floor, nothing starts.
	b.MinFreeBytes = free + 1<<40
	if _, err := b.Start(context.Background(), Spec{Profile: Agent, Argv: []string{"/bin/true"},
		ReadWrite: []Bind{{Src: tree, Dst: "/work"}}}); err == nil || !strings.Contains(err.Error(), "floor") {
		t.Fatalf("started below the floor: %v", err)
	}
}

// belowFor watches how long f's disk has less than floor free, at one stretch, until the
// function that it returns is called.
func belowFor(f *os.File, floor int64) func() time.Duration {
	stop, longest := make(chan struct{}), make(chan time.Duration)
	go func() {
		var most time.Duration
		since := time.Now()
		for {
			if free, err := freeBytes(f); err != nil || free >= floor {
				since = time.Now()
			}
			most = max(most, time.Since(since))
			select {
			case <-stop:
				longest <- most
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	return func() time.Duration { close(stop); return <-longest }
}

// Finding 2: /dev is read-only and /dev/shm capped; the only writable
// mount points are /tmp, $HOME, /dev/shm and the ReadWrite binds.
func TestBwrapWritableMounts(t *testing.T) {
	b := newTB(t)
	tree := b.dir(t, "tree")
	code, _, out := run(t, b, Spec{Profile: Agent, Argv: probeArgv("fill", "/dev/shm/big"), Limits: Limits{TmpBytes: 4 << 20}})
	if code == 0 || !strings.Contains(out, "no space left") {
		t.Errorf("/dev/shm took more than its cap: %d %s", code, out)
	}
	if code, _, out := run(t, b, Spec{Profile: Agent, Argv: probeArgv("write", "/dev/x")}); code == 0 {
		t.Errorf("/dev is writable: %s", out)
	}
	if code, _, out := run(t, b, Spec{Profile: Agent, Argv: []string{"/bin/sh", "-c", "echo x > /dev/null"}}); code != 0 {
		t.Errorf("/dev/null isn't writable: %s", out)
	}
	for _, p := range []Profile{Agent, Gate, Twin} {
		code, err, out := run(t, b, Spec{Profile: p, Argv: probeArgv("writable"), ReadWrite: []Bind{{Src: tree, Dst: "/work"}}})
		if code != 0 || err != nil {
			t.Fatalf("%s: %d %v %s", p, code, err, out)
		}
		var got []string
		for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
			if mp, ok := strings.CutPrefix(l, "writable "); ok {
				got = append(got, mp)
			}
		}
		slices.Sort(got)
		want := []string{"/dev/shm", SandboxHome, "/tmp", "/work"}
		if !slices.Equal(got, want) {
			t.Errorf("%s: writable mount points %v, want %v", p, got, want)
		}
	}
}

// Finding 4: a bind's source swapped for a symlink after the checks is
// not what gets mounted.
func TestBwrapBindSourceSwap(t *testing.T) {
	b := newTB(t)
	src := b.dir(t, "ctx")
	os.WriteFile(filepath.Join(src, "marker"), []byte("CHECKED"), 0o644)
	outside, _ := filepath.EvalSymlinks(t.TempDir())
	os.WriteFile(filepath.Join(outside, "marker"), []byte("OUTSIDE"), 0o644)
	testHookChecked = func(*plan) {
		if err := os.Rename(src, src+".moved"); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(outside, src); err != nil {
			t.Error(err)
		}
	}
	defer func() { testHookChecked = nil }()
	code, err, out := run(t, b, Spec{Profile: Gate, Argv: probeArgv("read", "/ctx/marker"), ReadOnly: []Bind{{Src: src, Dst: "/ctx"}}})
	if code != 0 || err != nil || out != "CHECKED" {
		t.Fatalf("mounted something other than the checked source: %d %v %q", code, err, out)
	}
}

// Finding 5: each hardening flag, by what it does.
func TestBwrapHardening(t *testing.T) {
	b := newTB(t)
	for _, p := range []Profile{Agent, Gate, Twin} {
		// --disable-userns: no nested user namespace. (A Go probe can't
		// test this: unshare(CLONE_NEWUSER) fails in any multithreaded
		// process anyway.)
		if code, _, out := run(t, b, Spec{Profile: p, Argv: []string{"/usr/bin/unshare", "-U", "/bin/true"}}); code == 0 || !strings.Contains(out, "unshare failed: No space left on device") {
			t.Errorf("%s: made a user namespace, or failed for another reason than --disable-userns: %d %s", p, code, out)
		}
		// PR_SET_DUMPABLE in the helper: its fds are closed to the process.
		_, _, out := run(t, b, Spec{Profile: p, Argv: probeArgv("parent-fds")})
		if !strings.Contains(out, "permission denied") {
			t.Errorf("%s: read the helper's fds: %s", p, out)
		}
		// --new-session: the session leader is inside the sandbox (getsid
		// gives 0 for a leader outside the pid namespace), so no host
		// terminal is reachable.
		_, _, out = run(t, b, Spec{Profile: p, Argv: probeArgv("session")})
		if !strings.HasPrefix(out, "sid ") || strings.HasPrefix(out, "sid 0 ") {
			t.Errorf("%s: shares the host's session: %s", p, out)
		}
		// No capability in any set.
		_, _, out = run(t, b, Spec{Profile: p, Argv: probeArgv("caps")})
		if strings.Count(out, "0000000000000000") != 5 {
			t.Errorf("%s: capabilities:\n%s", p, out)
		}
	}
	// Unprivileged bwrap drops every capability with or without
	// --cap-drop ALL, so no probe can see that flag go: assert the flags.
	if err := b.config(); err != nil {
		t.Fatal(err)
	}
	p, err := b.check(Spec{Profile: Agent, Argv: []string{"/bin/true"}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	args, err := b.args(p, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	joined := " " + strings.Join(args, " ") + " "
	for _, f := range []string{"--unshare-all", "--unshare-user", "--disable-userns", "--die-with-parent", "--new-session", "--cap-drop ALL", "--clearenv"} {
		if !strings.Contains(joined, " "+f+" ") {
			t.Errorf("missing %s", f)
		}
	}
}

// Finding 5: the sandbox dies with the process that started it.
func TestBwrapDiesWithParent(t *testing.T) {
	b := newTB(t)
	tree := b.dir(t, "tree")
	pidFile := filepath.Join(t.TempDir(), "pid")
	logf, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logf.Close()
	self, _ := os.Executable()
	parent := exec.Command(self, b.root, tree, pidFile)
	parent.Env = append(os.Environ(), "CUTTLE_SBX_PARENT=1")
	parent.Stdout, parent.Stderr = logf, logf
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	beat := filepath.Join(tree, "beat")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(beat); err == nil {
			break
		}
		if time.Now().After(deadline) {
			parent.Process.Kill()
			parent.Wait()
			lb, _ := os.ReadFile(logf.Name())
			t.Fatalf("no heartbeat: %s", lb)
		}
		time.Sleep(20 * time.Millisecond)
	}
	pidUnit, _ := os.ReadFile(pidFile)
	parent.Process.Kill()
	parent.Wait()
	pidS, unit, _ := strings.Cut(strings.TrimSpace(string(pidUnit)), " ")
	pid, _ := strconv.Atoi(pidS)
	gone := func() bool {
		b1, _ := os.ReadFile(beat)
		time.Sleep(200 * time.Millisecond)
		b2, _ := os.ReadFile(beat)
		return string(b1) == string(b2) && syscall.Kill(pid, 0) != nil
	}
	deadline = time.Now().Add(5 * time.Second)
	for !gone() {
		if time.Now().After(deadline) {
			// Clean up the straggler before failing.
			if pid > 0 {
				syscall.Kill(pid, syscall.SIGKILL)
			}
			if unit != "" {
				exec.Command("systemctl", "--user", "kill", "--signal=SIGKILL", unit+".scope").Run()
			}
			t.Fatal("the sandbox outlived its parent")
		}
	}
}

// parentMain is the parent TestBwrapDiesWithParent kills: it starts a
// sandbox writing a heartbeat, records bwrap's pid and scope, and waits.
func parentMain(args []string) int {
	root, tree, pidFile := args[0], args[1], args[2]
	b := testBwrap(root)
	h, err := b.Start(context.Background(), Spec{Profile: Agent,
		Argv:      []string{"/bin/sh", "-c", `while :; do date +%s%N > /work/beat; sleep 0.02; done`},
		ReadWrite: []Bind{{Src: tree, Dst: "/work"}}, Stdout: os.Stdout, Stderr: os.Stderr})
	if err != nil {
		fmt.Println(err)
		return 1
	}
	bh := h.(*bwrapHandle)
	os.WriteFile(pidFile, []byte(fmt.Sprintf("%d %s", bh.cmd.Process.Pid, bh.unit)), 0o600)
	h.Wait()
	return 0
}

// Finding 6: seccomp by argument.
func TestBwrapSeccompArgs(t *testing.T) {
	b := newTB(t)
	for _, p := range []Profile{Agent, Gate, Twin} {
		code, err, out := run(t, b, Spec{Profile: p, Argv: probeArgv("ioctls")})
		if code != 0 || err != nil {
			t.Fatalf("%s: %d %v %s", p, code, err, out)
		}
		for _, want := range []string{"TIOCSTI=operation not permitted", "TIOCLINUX=operation not permitted", "TCGETS=inappropriate ioctl for device"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: want %s in:\n%s", p, want, out)
			}
		}
		_, _, out = run(t, b, Spec{Profile: p, Argv: probeArgv("sockets")})
		const refused = "address family not supported by protocol"
		want := map[string]string{"unix": "<nil>", "inet": "<nil>", "inet6": "<nil>", "netlink": refused, "packet": refused}
		if p == Gate {
			want["inet"], want["inet6"] = refused, refused
		}
		for fam, w := range want {
			if !strings.Contains(out, fam+"="+w+"\n") {
				t.Errorf("%s: socket %s: want %s in:\n%s", p, fam, w, out)
			}
		}
	}
}

// Nit: a denied call with no number on this architecture is an error, not
// a silent gap in the filter.
func TestSeccompMissingSyscallIsAnError(t *testing.T) {
	saved := deniedCommon
	defer func() { deniedCommon = saved }()
	deniedCommon = append(slices.Clone(saved), "no_such_call")
	if _, err := seccompProgram(Agent); err == nil {
		t.Fatal("a denied call with no number was skipped")
	}
}

// The watchdog measures the mounted directory through its open fd: a
// source renamed after the check, with an empty directory left at its
// path, still trips the cap.
func TestBwrapWatchdogFollowsTheMount(t *testing.T) {
	b := newTB(t)
	tree := b.dir(t, "tree")
	testHookChecked = func(*plan) {
		if err := os.Rename(tree, tree+".moved"); err != nil {
			t.Error(err)
		}
		os.Mkdir(tree, 0o755)
	}
	defer func() { testHookChecked = nil }()
	code, err, out := run(t, b, Spec{Profile: Agent, Argv: probeArgv("fill", "/work/big"),
		ReadWrite: []Bind{{Src: tree, Dst: "/work"}}, Limits: Limits{DiskBytes: 4 << 20}})
	if !errors.Is(err, ErrDiskCap) || code == 0 {
		t.Fatalf("the watchdog measured the path, not the mount: %d %v %s", code, err, out)
	}
}
