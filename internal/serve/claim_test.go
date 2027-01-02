package serve

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/unitmoves"
)

// released has u stopped and copied, with a lock folder of the test's own.
func released(t *testing.T) *releaseRig {
	t.Helper()
	g := newReleaseRig(t, `{"a":1}`, `{"a":2}`)
	g.h.SystemLocks = filepath.Join(t.TempDir(), "reef-s-")
	if _, err := g.h.Release(g.ctx, "u"); err != nil {
		t.Fatal(err)
	}
	return g
}

func (g *releaseRig) no(code string, words ...string) {
	g.t.Helper()
	_, err := g.h.Claim("u")
	var no *NoClaim
	if !errors.As(err, &no) || no.Code != code {
		g.t.Fatalf("%v, want %s", err, code)
	}
	says(g.t, err.Error(), words...)
}

func (g *releaseRig) yes() {
	g.t.Helper()
	out, err := g.h.Claim("u")
	if err != nil {
		g.t.Fatal(err)
	}
	g.has(out, `{"a":2}`)
}

func TestAClaim(t *testing.T) {
	g := newReleaseRig(t, `{"a":1}`, `{"a":2}`)
	g.h.SystemLocks = filepath.Join(t.TempDir(), "reef-s-")
	g.no(contract.NoClaimRuns)
	if !g.runs() {
		t.Fatal("the look stopped it")
	}
	if _, err := g.h.Release(g.ctx, "u"); err != nil {
		t.Fatal(err)
	}
	g.yes()
	g.yes()

	// Each copy that isn't of the last run's end is none.
	p := g.h.releasedPath("u")
	good, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(c string) string{
		"first":       func(c string) string { return strings.Replace(c, "{", `{"first":true,`, 1) },
		"damaged":     func(c string) string { return strings.Replace(c, "{", `{"damaged":true,`, 1) },
		"another run": func(c string) string { return strings.Replace(c, `"run":"`, `"run":"x`, 1) },
		"no JSON":     func(c string) string { return c[1:] },
	} {
		if err := os.WriteFile(p, []byte(change(string(good))), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Log(name)
		g.no(contract.NoClaimNoCopy)
	}
	os.Remove(p)
	g.no(contract.NoClaimNoCopy)
	if err := os.WriteFile(p, good, 0o600); err != nil {
		t.Fatal(err)
	}
	g.yes()
	if err := os.WriteFile(g.h.lastPath("u"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.no(contract.NoClaimNoCopy, "record")
}

// A leftover of this state folder has the run lock, whatever it is and wherever it runs.
func TestNoClaimWhileTheRunLockIsHeld(t *testing.T) {
	g := released(t)
	f, err := openLock(g.h.lock("u").Path)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := tryLock(f); !ok || err != nil {
		t.Fatal(ok, err)
	}
	c := process(t, t.TempDir(), "echo up; exec sleep 60", f)
	f.Close()
	g.no(contract.NoClaimHeld, g.h.lock("u").Path)
	end(t, c)
	g.yes()
	if err := os.Remove(g.h.lock("u").Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(g.h.lock("u").Path, 0o700); err != nil {
		t.Fatal(err)
	}
	g.no(contract.NoClaimHeld, "can't be looked at")
}

// naut is a script with this name that runs with these arguments in dir.
func naut(t *testing.T, name, dir, body string, args ...string) *exec.Cmd {
	t.Helper()
	bin := filepath.Join(t.TempDir(), name)
	ready := filepath.Join(t.TempDir(), "ready")
	if err := os.WriteFile(bin, []byte("#!/usr/bin/python3\nimport time,ctypes\n"+body+"\nopen("+fmt.Sprintf("%q", ready)+",'w')\ntime.sleep(60)\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	c := exec.Command(bin, args...)
	c.Dir, c.Stderr = dir, os.Stderr
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			return c
		}
		if time.Now().After(end) {
			t.Fatal("it never ran")
		}
	}
}

// A controller that somebody else started is found by its folder or its arguments. What only looks like one isn't taken for it.
func TestNoClaimBesideAStranger(t *testing.T) {
	g := released(t)
	run := []string{"run", "-m", "nautilus.yaml"}
	elsewhere := t.TempDir()
	for name, c := range map[string]struct {
		bin, dir string
		args     []string
		found    bool
	}{
		"in another state folder":   {"naut", "units/u", run, true},
		"with other arguments":      {"naut-0.24", "units/u", []string{"run"}, true},
		"under another name":        {"controller", "units/u", run, true},
		"from another folder":       {"naut", "x", []string{"run", "-m", elsewhere + "/units/u/nautilus.yaml"}, true},
		"by a path from its parent": {"naut", "units", []string{"run", "-m", "../units/u/nautilus.yaml"}, true},
		"another unit":              {"naut", "units/u2", run, false},
		"something else there":      {"editor", "units/u", []string{"nautilus.yaml"}, false},
		"the file manager":          {"nautilus", "units/u", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			p := naut(t, c.bin, filepath.Join(t.TempDir(), c.dir), "", c.args...)
			h := &releaseRig{t, g.h, g.r, g.ctx}
			if !c.found {
				h.yes()
				return
			}
			h.no(contract.NoClaimStranger, fmt.Sprintf("pid %d, in ", p.Process.Pid))
			if gone(p.Process.Pid) {
				t.Error("the look ended it")
			}
			end(t, p)
			h.yes()
		})
	}
	// Its folder is gone, and it runs on.
	dir := filepath.Join(t.TempDir(), "units", "u")
	naut(t, "naut", dir, "", "run")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	g.no(contract.NoClaimStranger, "(deleted)")
}

// A process whose folder can't be read: here one that has made itself unreadable, which to a user is as one of another user.
func TestNoClaimWhenAControllerCannotBeSeen(t *testing.T) {
	g := released(t)
	const hide = "ctypes.CDLL(None).prctl(4, 0, 0, 0, 0)" // PR_SET_DUMPABLE
	quiet := naut(t, "editor", t.TempDir(), hide, "x")
	if _, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", quiet.Process.Pid)); err == nil {
		t.Skip("this user can read the folder of every process")
	}
	g.yes() // it isn't like a controller
	c := naut(t, "naut", t.TempDir(), hide, "run", "-m", "nautilus.yaml")
	g.no(contract.NoClaimCantLook, fmt.Sprintf("pid %d of user ", c.Process.Pid))
	end(t, c)
	g.yes()
}

// A controller whose process has another name is known by its first argument, or by its program.
func TestNoClaimBesideAControllerUnderAnotherName(t *testing.T) {
	g := released(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(bash)
	if err != nil {
		t.Fatal(err)
	}
	bin, link := filepath.Join(t.TempDir(), "naut"), filepath.Join(t.TempDir(), "runner")
	if err := errors.Join(os.WriteFile(bin, b, 0o755), os.Symlink(bin, link)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "units", "u")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	called := exec.Command(bash, "-c", sleeps)
	called.Args[0] = "/opt/naut"
	for _, c := range []*exec.Cmd{called, exec.Command(link, "-c", sleeps)} {
		started(t, c, dir)
		g.no(contract.NoClaimStranger, fmt.Sprint(c.Process.Pid))
		end(t, c)
		g.yes()
	}
}

// A /proc in which a controller could be missed gives no claim.
func TestNoClaimWithoutAWholeLook(t *testing.T) {
	g := released(t)
	old := procAt
	t.Cleanup(func() { procAt = old })
	me := fmt.Sprint(os.Getpid())
	for _, c := range []struct{ option, pid, words string }{
		{",hidepid=2", me, "mounted with hidepid"},
		{"", "1", "doesn't show this process"},
		{"", me, "processes end faster"}, // 7 has no files, as one that ended after the list was made
	} {
		procAt = t.TempDir()
		for p, body := range map[string]string{
			"self/mountinfo": "26 23 0:26 / /proc rw - proc proc rw" + c.option + "\n", "self/uid_map": "0 1000 1\n", "self/status": "CapEff:\t0000000000000000\n",
		} {
			p = filepath.Join(procAt, p)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(body), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		if err := errors.Join(os.Mkdir(filepath.Join(procAt, c.pid), 0o755), os.Mkdir(filepath.Join(procAt, "7"), 0o755)); err != nil {
			t.Fatal(err)
		}
		g.no(contract.NoClaimCantLook, c.words)
	}
	procAt = old
	g.yes()
}

func TestProcHides(t *testing.T) {
	const own = "26 23 0:26 / /proc rw,nosuid shared:13 - proc proc rw"
	for name, c := range map[string]struct {
		mounts     string
		hides, err bool
	}{
		"plain":              {own + "\n", false, false},
		"off":                {own + ",hidepid=0\n", false, false},
		"off by its name":    {own + ",hidepid=off\n", false, false},
		"noaccess":           {own + ",hidepid=noaccess\n", true, false},
		"a number":           {own + ",gid=5,hidepid=2\n", true, false},
		"ptraceable":         {own + ",hidepid=ptraceable\n", true, false},
		"one below another":  {own + ",hidepid=invisible\n" + own + "\n", true, false},
		"somewhere else":     {own + "\n27 23 0:27 / /x/proc rw - proc proc rw,hidepid=2\n", false, false},
		"no proc at all":     {"27 23 0:27 / /x rw - ext4 /dev/x rw\n", false, true},
		"nothing":            {"", false, true},
		"no optional fields": {"26 23 0:26 / /proc rw - proc proc rw,hidepid=2\n", true, false},
	} {
		if hides, err := hidepid(c.mounts); hides != c.hides || (err != nil) != c.err {
			t.Errorf("%s: %v %v", name, hides, err)
		}
	}
	const all, one = "         0          0 4294967295\n", "0 1000 1\n"
	if !tracesAll("000001ffffffffff", all) || tracesAll("000001ffffffffff", one) || tracesAll("0000000000000000", all) || tracesAll("000001fffff7ffff", all) || tracesAll("", all) {
		t.Error("who sees every process is told wrongly")
	}
	if hides, err := procHides(); err != nil || hides {
		t.Errorf("here: %v %v", hides, err)
	}
}

// The state and the number of threads in /proc/<pid>/stat.
func TestAnEndedProcessIsNoController(t *testing.T) {
	stat := func(name, state, threads string) []byte {
		return []byte("7 (" + name + ") " + state + strings.Repeat(" 0", 16) + " " + threads + " 0 99")
	}
	for name, c := range map[string]struct {
		stat  []byte
		name  string
		ended bool
	}{
		"it runs":                     {stat("naut", "S", "9"), "naut", false},
		"ended":                       {stat("naut", "Z", "1"), "naut", true},
		"its first thread ended":      {stat("naut", "Z", "3"), "naut", false},
		"a name with its own bracket": {stat("a) Z 1 (naut", "S", "1"), "a) Z 1 (naut", false},
		"cut off":                     {[]byte("7 (naut) Z"), "naut", false},
		"something else":              {[]byte("?"), "naut?", false},
	} {
		if got, ended := nameOf(c.stat); got != c.name || ended != c.ended {
			t.Errorf("%s: %q %v", name, got, ended)
		}
	}
	c := exec.Command("true")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer c.Wait()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", c.Process.Pid))
		if err != nil {
			t.Fatal(err)
		}
		if _, ended := nameOf(b); ended {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("it ended, and isn't taken so: %s", b)
		}
	}
}

// The lock that the runs of every state folder share: held, or not to be had.
func TestNoClaimWithoutTheSharedLock(t *testing.T) {
	g := released(t)
	path := g.h.lock("u").Shared
	f, has := shareLock(t.Context(), path)
	if !has {
		t.Fatal("no lock")
	}
	g.no(contract.NoClaimHeld, path)
	f.Close()
	g.yes()
	if !alone(t, path) {
		t.Error("the claim kept the lock")
	}

	prefix := g.h.SystemLocks
	g.h.SystemLocks = ""
	g.no(contract.NoClaimNoLock, "no id")
	// As on a machine where only root can write there.
	shut := filepath.Join(t.TempDir(), "shut")
	if err := os.Mkdir(shut, 0o500); err != nil {
		t.Fatal(err)
	}
	g.h.SystemLocks = filepath.Join(shut, "reef-s-")
	if os.Geteuid() != 0 {
		g.no(contract.NoClaimNoLock, "00-reef.conf", "d /run/lock 1777 root root -")
	}
	g.h.SystemLocks = prefix
	os.Remove(path)
	if err := os.Symlink(filepath.Join(t.TempDir(), "x"), path); err != nil {
		t.Fatal(err)
	}
	g.no(contract.NoClaimNoLock, path)
}

// A run that couldn't have the lock at its start gets it once it can, and has it until it ends. Before that no unit is claimed.
func TestARunGetsTheSharedLockLater(t *testing.T) {
	was := lockAgain
	lockAgain = 20 * time.Millisecond
	t.Cleanup(func() { lockAgain = was })
	g := released(t)
	path := filepath.Join(filepath.Dir(g.h.SystemLocks), "reef-s-other.lock")
	f, err := openShared(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	l, _ := unitRun(t)
	l.Shared = path
	if err := g.h.Sup.Start(t.Context(), Spec{Name: "other", Lock: &l, Grace: 3 * time.Second, Cmd: func(ctx context.Context, _ int) *exec.Cmd {
		c := exec.CommandContext(ctx, "sleep", "60")
		c.Env = []string{"PATH=/usr/bin:/bin"}
		return c
	}}); err != nil {
		t.Fatal(err)
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	runs := func() bool {
		return slices.ContainsFunc(g.h.Sup.Statuses(), func(s Status) bool { return s.Name == "other" && s.Running })
	}
	wait("it never started", runs)
	g.no(contract.NoClaimNoLock, "other runs without the lock")
	unix.Flock(int(f.Fd()), unix.LOCK_UN)
	wait("it never got the lock", func() bool { return len(g.h.Sup.Unlocked()) == 0 })
	if alone(t, path) {
		t.Error("the lock went with this process's file")
	}
	if !runs() {
		t.Error("it was started again")
	}
	g.yes()
	g.h.Sup.Stop("other")
	if !alone(t, path) {
		t.Error("it ended, and somebody has the lock")
	}

	// One that never gets it counts only as long as it runs.
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	sup := NewSupervisor(nil)
	if err := sup.Start(t.Context(), Spec{Name: "x", Lock: &l, Cmd: func(ctx context.Context, _ int) *exec.Cmd {
		c := exec.CommandContext(ctx, "sleep", "60")
		c.Env = []string{"PATH=/usr/bin:/bin"}
		return c
	}}); err != nil {
		t.Fatal(err)
	}
	wait("it isn't said to be without", func() bool { return slices.Equal(sup.Unlocked(), []string{"x"}) })
	sup.Stop("x")
	if got := sup.Unlocked(); len(got) != 0 {
		t.Errorf("%q", got)
	}
}

// A start that began before the claim was ready makes it none, whether it is still under way or over.
func TestAStartAndAClaimDoNotCross(t *testing.T) {
	g := released(t)
	no := errors.New("it runs elsewhere")
	in, out := make(chan struct{}), make(chan struct{})
	g.h.MayStart = func(context.Context, string, string) error { close(in); <-out; return no }
	done := make(chan error)
	go func() { done <- g.h.Start(g.ctx, "u", "c1") }()
	<-in
	g.no(contract.NoClaimRuns)
	close(out)
	if err := <-done; !errors.Is(err, no) {
		t.Fatal(err)
	}
	g.yes()

	g.h.MayStart = func(context.Context, string, string) error { return no }
	at(t, "looked", func() { g.h.Start(g.ctx, "u", "c1") })
	g.no(contract.NoClaimRuns, "meanwhile")
	testHookStep = func(string) {}
	g.yes()

	// Many at once, for the race detector: a claim that holds never comes while it runs.
	g.h.MayStart = nil
	var all sync.WaitGroup
	all.Go(func() {
		for range 3 {
			if err := g.h.Start(g.ctx, "u", "c1"); err != nil {
				t.Error(err)
			}
			if _, err := g.h.Claim("u"); err == nil {
				t.Error("it runs, and is claimed")
			}
			g.h.Stop("u")
		}
	})
	all.Go(func() {
		for range 30 {
			g.h.Claim("u")
		}
	})
	all.Wait()
	g.no(contract.NoClaimNoCopy) // it ran since
}

// A claim is sent a moment after the look. What keeps a start of that moment down is the order itself, which every start asks for
// once it is counted: one that asked before the order was held is under way, or runs, for each look after it.
func TestNoStartAfterAClaim(t *testing.T) {
	g := released(t)
	order := goahead.Record{Number: 7, Instances: []goahead.Instance{{Name: "a", Commit: "c1"}, {Name: "b", Commit: "c1"}},
		Moves: []goahead.Move{{Unit: "u", From: "a", To: "b", State: goahead.Ordered}}}
	var held atomic.Pointer[goahead.Record]
	held.Store(&goahead.Record{Number: 6, Instances: order.Instances})
	broken := errors.New("git is broken")
	asked, goOn := make(chan struct{}), make(chan struct{})
	onA := func(context.Context, string) (goahead.Places, error) { return goahead.Places{"u": {"a": true}}, nil }
	guard := unitmoves.Check{State: g.h.StateDir, Instance: "a", At: onA, Homes: onA,
		Held: func(context.Context) (unitmoves.Held, error) { return unitmoves.Held{Record: *held.Load()}, nil }}
	g.h.MayStart = func(ctx context.Context, unit, commit string) error {
		err := guard.MayStart(ctx, unit, commit)
		close(asked)
		<-goOn
		return err
	}
	done := make(chan error)
	go func() { done <- g.h.Start(g.ctx, "u", "c1") }()
	<-asked // by the go-ahead before the order
	if err := unitmoves.MarkFor(g.h.StateDir, unitmoves.Box{Name: "a"}, order); err != nil {
		t.Fatal(err)
	}
	held.Store(&order)
	g.no(contract.NoClaimRuns)
	close(goOn)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	g.no(contract.NoClaimRuns)

	g.put(retainFile, `{"a":2}`)
	if _, err := g.h.Release(g.ctx, "u"); err != nil {
		t.Fatal(err)
	}
	g.yes()
	guard.At = func(context.Context, string) (goahead.Places, error) { return nil, broken } // the worst for a start to go by
	g.h.MayStart = guard.MayStart
	for range 2 {
		if err := g.h.Start(g.ctx, "u", "c1"); err == nil || !strings.Contains(err.Error(), "it went from here to b") {
			t.Fatalf("%v", err)
		}
		if g.h.Running()["u"] != "" {
			t.Fatal("it runs after the claim")
		}
		g.yes()
	}
}

func TestRan(t *testing.T) {
	g := newReleaseRig(t, `{"a":1}`, "")
	for range 2 { // while it runs, and after
		if !Ran(g.h.StateDir, "u") || Ran(g.h.StateDir, "other") {
			t.Error("the record of its run isn't heeded")
		}
		g.h.Stop("u")
	}
	if err := os.WriteFile(g.h.lastPath("u"), []byte("{"), 0o600); err != nil || Ran(g.h.StateDir, "u") {
		t.Errorf("a record that can't be read says that it ran: %v", err)
	}
}
