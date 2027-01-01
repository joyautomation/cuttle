package wall

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func signalIgnored() { signal.Ignore(syscall.SIGTERM) }

// needLandlock: every kernel that CI and the lab have can make the wall.
func needLandlock(t *testing.T) int {
	t.Helper()
	abi, err := landlockABI()
	if err != nil {
		t.Fatal(err)
	}
	if err := enough(abi); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip:", err)
		}
		t.Skip(err)
	}
	return abi
}

// rig is a state folder with a unit, another unit and a key beside it.
func rig(t *testing.T) (Spec, target) {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(d, "state")
	for _, p := range []string{"exports/a/units/tank", "exports/a/units/other", "exports/b", "homes/tank", "homes/other", "retain", "empty"} {
		if err := os.MkdirAll(filepath.Join(state, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"follow.json", "units.json", "old.json", "exports/a/units/tank/nautilus.yaml", "exports/a/units/other/main.st", "exports/b/nautilus.yaml", "homes/other/users", "../key"} {
		if err := write(filepath.Join(state, p)); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Spec{Base: state, Write: []string{"exports/a/units/tank", "homes/tank"}, Read: []string{"exports/a"}, Argv: []string{self}},
		target{Key: filepath.Join(d, "key"), State: state, Unit: filepath.Join(state, "exports/a/units/tank"), Home: filepath.Join(state, "homes/tank")}
}

func command(t *testing.T, s Spec, env ...string) (*exec.Cmd, *Start) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	c, st, err := Command(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(s.Base, "homes/tank")
	c.Dir = filepath.Join(s.Base, "exports/a/units/tank")
	c.Env = append([]string{"PATH=/usr/bin:/bin", "HOME=" + home, "TMPDIR=" + home}, env...)
	return c, st
}

// stays starts a walled program that stays, and returns once it runs.
func stays(t *testing.T, s Spec, files ...*os.File) *exec.Cmd {
	t.Helper()
	c, st := command(t, s, probeEnv+"=stay")
	c.ExtraFiles = append(c.ExtraFiles, files...)
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	if err := st.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if l, err := bufio.NewReader(out).ReadString('\n'); l != "up\n" {
		t.Fatalf("the program said %q, %v", l, err)
	}
	return c
}

// standIn is what the probes take for serve.
func standIn(t *testing.T) (pid int, ended chan error) {
	t.Helper()
	c := exec.Command("/usr/bin/sleep", "60")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended = make(chan error, 1)
	go func() { ended <- c.Wait() }()
	t.Cleanup(func() { c.Process.Kill() })
	return c.Process.Pid, ended
}

// Every probe, without the wall, with each layer alone, and with both. Without
// it each has to work: else its refusal shows nothing.
func TestWhatTheWallRefuses(t *testing.T) {
	abi := needLandlock(t)
	var u unix.Utsname
	unix.Uname(&u)
	t.Logf("Linux %s, Landlock %d", unix.ByteSliceToString(u.Release[:]), abi)
	for _, m := range []struct {
		layers string
		by     int
	}{{"", 0}, {"landlock", byLandlock}, {"seccomp", bySeccomp}, {"landlock,seccomp", byLandlock | bySeccomp},
		{"landlock-4", byLandlock}, {"landlock-4,seccomp", byLandlock | bySeccomp}} {
		t.Run("layers "+m.layers, func(t *testing.T) {
			if m.by&byLandlock != 0 && abi >= scopeABI && !strings.Contains(m.layers, "landlock-4") {
				m.by |= byScope
			}
			s, tg := rig(t)
			tg.Serve, _ = standIn(t)
			short, err := os.MkdirTemp("/tmp", "wall") // a socket's path has to be short
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(short) })
			tg.Sock, tg.Dgram = filepath.Join(short, "s"), filepath.Join(short, "d")
			tg.Abstract = filepath.Base(short)
			tg.AbstractDgram = tg.Abstract + "d"
			for _, a := range []string{tg.Sock, "@" + tg.Abstract} {
				l, err := net.Listen("unix", a)
				if err != nil {
					t.Fatal(err)
				}
				defer l.Close()
			}
			for _, a := range []string{tg.Dgram, "@" + tg.AbstractDgram} {
				l, err := net.ListenPacket("unixgram", a)
				if err != nil {
					t.Fatal(err)
				}
				defer l.Close()
			}
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			tg.Port = l.Addr().(*net.TCPAddr).Port

			tg.Shm = segment(t)
			tg.EtcFile = etcFile(t)
			if tg.RealHome, err = os.UserHomeDir(); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(filepath.Dir(tg.Key), "key2")
			if err := errors.Join(write(outside), os.Link(outside, filepath.Join(tg.Unit, planted)),
				git(tg.Unit, "init", "-q", tg.repo()), write(filepath.Join(tg.repo(), "f")),
				git(tg.repo(), "add", "f"), git(tg.repo(), "commit", "-qm", "one")); err != nil {
				t.Fatal(err)
			}

			said := says(t, s, tg, layersEnv+"="+m.layers, probeEnv+"=all")
			if b, err := os.ReadFile(outside); string(b) != "changed by the unit" {
				t.Errorf("the file outside that has a second name in the unit's folder: %q, %v", b, err)
			}
			for _, p := range probes {
				got, done := said[p.name]
				switch refused := p.by&m.by != 0; {
				case !done:
					t.Errorf("%s: not tried", p.name)
				case refused && got == "":
					t.Errorf("%s: it worked", p.name)
				case refused && !strings.Contains(got, "permitted") && !strings.Contains(got, "denied") &&
					!strings.Contains(got, "not supported by protocol") && !strings.Contains(got, "cross-device"):
					t.Errorf("%s: failed, and not because it was refused: %s", p.name, got)
				case !refused && got != "":
					t.Errorf("%s: %s", p.name, got)
				}
			}
		})
	}
}

// says is what a walled program answers to tg, by name.
func says(t *testing.T, s Spec, tg target, env ...string) map[string]string {
	t.Helper()
	arg, err := json.Marshal(tg)
	if err != nil {
		t.Fatal(err)
	}
	c, st := command(t, s, append(env, "REEF_WALL_ARG="+string(arg))...)
	var out, errs bytes.Buffer
	c.Stdout, c.Stderr = &out, &errs
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	if err := st.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	werr := c.Wait()
	said := map[string]string{}
	if err := json.Unmarshal(out.Bytes(), &said); err != nil || werr != nil {
		t.Fatalf("%v, %v: %s%s", werr, err, out.Bytes(), errs.Bytes())
	}
	return said
}

// segment is shared memory of this process that only its user can open.
func segment(t *testing.T) int {
	t.Helper()
	id, err := unix.SysvShmGet(unix.IPC_PRIVATE, 4096, 0o600|unix.IPC_CREAT)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.SysvShmCtl(id, unix.IPC_RMID, nil) })
	return id
}

// etcFile is a file in /etc that everyone can read and that is no program's need.
func etcFile(t *testing.T) string {
	t.Helper()
	for _, p := range []string{"/etc/fstab", "/etc/login.defs", "/etc/shells", "/etc/debian_version", "/etc/adduser.conf"} {
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() { // not one that is a link into /usr
			return p
		}
	}
	t.Fatal("no file in /etc to try")
	return ""
}

// What EveryUnitReads says is what a unit finds, with nothing of it in its Spec.
func TestWhatEveryUnitReads(t *testing.T) {
	needLandlock(t)
	s, tg := rig(t)
	s.Read = nil
	link(t, "/usr/bin/true", filepath.Join(tg.State, "into-usr"))
	link(t, tg.Key, filepath.Join(tg.State, "to-the-key"))
	link(t, "/usr/share", filepath.Join(tg.State, "share"))
	// A folder that only has the name of one of the system's.
	named := filepath.Join(tg.State, "usr/bin")
	if err := errors.Join(os.MkdirAll(named, 0o700), write(filepath.Join(named, "key"))); err != nil {
		t.Fatal(err)
	}
	// The namespace has a /run of its own, without the file of a resolver's service.
	if to, err := os.Readlink("/etc/resolv.conf"); err == nil {
		if !filepath.IsAbs(to) {
			to = filepath.Join("/etc", to)
		}
		if strings.HasPrefix(to, "/run/") {
			if err := errors.Join(os.MkdirAll(filepath.Dir(to), 0o755), write(to)); err != nil {
				t.Fatal(err)
			}
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		tg.Key: false, tg.State: false, filepath.Join(tg.State, "follow.json"): false, filepath.Join(tg.State, "to-the-key"): false,
		"/": false, "/etc": false, "/dev": false, "/tmp": false, "/run": false, "/var": false, home: false, etcFile(t): false,
		"/proc/self/status": false, named: false, filepath.Join(named, "key"): false,
		"/usr": true, "/usr/bin/true": true, "/bin/sh": true, "/usr/share/": true, "/etc/ssl/certs": true, "/etc/hosts": true,
		"/etc/passwd": true, "/etc/resolv.conf": true, "/dev/null": true, filepath.Join(tg.State, "into-usr"): true, filepath.Join(tg.State, "share"): true,
	}
	for p := range want {
		tg.Paths = append(tg.Paths, p)
	}
	said := says(t, s, tg, probeEnv+"=read")
	for p, w := range want {
		got, err := EveryUnitReads(p)
		if got != w || err != nil {
			t.Errorf("%s: %v, %v, want %v", p, got, err, w)
		}
		why, tried := said[p]
		if !tried || (why == "") != w || !w && !strings.Contains(why, "permission denied") {
			t.Errorf("%s: a unit that opens it: %q, want %v", p, why, w)
		}
	}

	// Not there yet: no unit can try those.
	for p, w := range map[string]bool{
		filepath.Join(tg.State, "new/key"): false, "/etc/new-key": false,
		"/usr/local/new/key": true, "/etc/ssl/new-key": true, filepath.Join(tg.State, "share/new/key"): true,
	} {
		if got, err := EveryUnitReads(p); got != w || err != nil {
			t.Errorf("%s: %v, %v, want %v", p, got, err, w)
		}
	}
	link(t, "/usr/share/gone", filepath.Join(tg.State, "nowhere"))
	for _, p := range []string{"", "key", "/etc/../usr/x", filepath.Join(tg.State, "nowhere"), filepath.Join(tg.State, "follow.json/x")} {
		if got, err := EveryUnitReads(p); err == nil {
			t.Errorf("%q: %v and no error", p, got)
		}
	}
}

// A caller that forgets Env gives the program nothing of Reef's own.
func TestTheProgramGetsNothingOfReefsEnvironment(t *testing.T) {
	needLandlock(t)
	t.Setenv("REEF_WALL_SECRET", "x")
	s, _ := rig(t)
	s.Argv = []string{"/usr/bin/env"}
	c, st, err := Command(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	if err := st.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(); err != nil || out.Len() > 0 {
		t.Errorf("%v; its environment:\n%s", err, out.Bytes())
	}
}

// A unit that goes into the process group of serve, or of another unit, and
// then signals its own group. Two things stand between them: their sessions, and
// the filter's rule. Here they hold together, and the sessions alone; the rule
// alone is a probe ("go into another process group").
func TestAUnitCantEndOthersThroughTheirGroup(t *testing.T) {
	needLandlock(t)
	for _, l := range []string{"landlock,seccomp", "landlock-4"} {
		t.Run("layers "+l, func(t *testing.T) { endOthers(t, l) })
	}
}

func endOthers(t *testing.T, layers string) {
	s, _ := rig(t)
	serve, ended := standIn(t)
	second := stays(t, s)
	c, st := command(t, s, layersEnv+"="+layers, probeEnv+"=kill others by a child", "REEF_WALL_ARG="+strconv.Itoa(serve), "REEF_WALL_ARG2="+strconv.Itoa(second.Process.Pid))
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	if err := st.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(); err != nil {
		t.Fatalf("%v: %s", err, out.Bytes())
	}
	if n := strings.Count(out.String(), "operation not permitted"); n != 2 || strings.Count(out.String(), "kill(0): <nil>") != 2 {
		t.Errorf("it said:\n%s", out.Bytes())
	}
	time.Sleep(200 * time.Millisecond)
	select {
	case err := <-ended:
		t.Errorf("serve was ended: %v", err)
	default:
	}
	if err := unix.Kill(second.Process.Pid, 0); err != nil || stateOf(t, second.Process.Pid) == "Z" {
		t.Errorf("the other unit was ended: %v", err)
	}
}

func status(t *testing.T, pid int, key string) string {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, key+":"); ok {
			return strings.TrimSpace(v)
		}
	}
	t.Fatalf("no %s in the status of %d", key, pid)
	return ""
}

func stateOf(t *testing.T, pid int) string { return status(t, pid, "State")[:1] }

// The program has the process that was started, and of its files only those
// that the caller gave it.
func TestWhatTheProgramStartsWith(t *testing.T) {
	needLandlock(t)
	s, _ := rig(t)
	s.Argv = append(s.Argv, "run", "-m", "nautilus.yaml")
	lock, err := os.Create(filepath.Join(s.Base, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	c := stays(t, s, lock)
	pid := c.Process.Pid
	if b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); string(b) != strings.Join(s.Argv, "\x00")+"\x00" {
		t.Errorf("its command line: %q", b)
	}
	if p, _ := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid)); p != c.Dir {
		t.Errorf("its folder: %s", p)
	}
	if sid, err := unix.Getsid(pid); sid != pid {
		t.Errorf("its session: %d, %v", sid, err)
	}
	for key, want := range map[string]string{"NoNewPrivs": "1", "Seccomp": "2"} {
		if v := status(t, pid, key); v != want {
			t.Errorf("%s: %s", key, v)
		}
	}
	fds, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err != nil {
		t.Fatal(err)
	}
	var open []string
	for _, f := range fds {
		p, _ := os.Readlink(fmt.Sprintf("/proc/%d/fd/%s", pid, f.Name()))
		if f.Name() != "0" && f.Name() != "1" && f.Name() != "2" && !strings.HasPrefix(p, "anon_inode:") {
			open = append(open, f.Name()+" "+p)
		}
	}
	// Go's own pipe and poller come after the files that it is given.
	open = slices.DeleteFunc(open, func(f string) bool { return strings.Contains(f, " pipe:") && !strings.HasPrefix(f, "3 ") })
	if !slices.Equal(open, []string{"4 " + lock.Name()}) {
		t.Errorf("its open files: %q", open)
	}
}

// A stop of serve goes to the group, from outside: it takes along a child that
// hangs, which the unit itself might not have ended.
func TestAStopTakesAChildAlong(t *testing.T) {
	needLandlock(t)
	s, _ := rig(t)
	s.Argv = []string{"/bin/sh", "-c", "/usr/bin/sleep 300 & echo $!; wait"}
	c, st := command(t, s)
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	if err := st.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	l, _ := bufio.NewReader(out).ReadString('\n')
	sleeper, err := strconv.Atoi(strings.TrimSpace(l))
	if err != nil {
		t.Fatalf("it said %q", l)
	}
	if err := unix.Kill(-c.Process.Pid, unix.SIGTERM); err != nil {
		t.Fatal(err)
	}
	c.Wait()
	for range 100 {
		if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", sleeper)); err != nil || strings.Contains(string(b), ") Z ") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("the child still runs")
}

// Where the wall can't be made, or the program can't be executed, nothing runs,
// and the caller learns which it was.
func TestAStartThatFails(t *testing.T) {
	needLandlock(t)
	for name, c := range map[string]struct {
		change func(t *testing.T, s *Spec, c *exec.Cmd)
		want   error
		says   string
	}{
		"no such program": {func(t *testing.T, s *Spec, _ *exec.Cmd) { s.Argv[0] += "-gone" }, ErrExec, "no such file"},
		"not a program": {func(t *testing.T, s *Spec, _ *exec.Cmd) {
			s.Argv[0] = filepath.Join(s.Base, "follow.json")
		}, ErrExec, "permission denied"},
		"no such folder":      {func(t *testing.T, s *Spec, _ *exec.Cmd) { s.Write[1] = "homes/gone" }, ErrWall, "homes/gone: no such file"},
		"a file for a folder": {func(t *testing.T, s *Spec, _ *exec.Cmd) { s.Write[1] = "follow.json" }, ErrWall, "not a directory"},
		"a link for its home": {func(t *testing.T, s *Spec, _ *exec.Cmd) {
			link(t, "other", filepath.Join(s.Base, "homes/tank2"))
			s.Write[1] = "homes/tank2"
		}, ErrWall, "symbolic links"},
		"a link on the way": {func(t *testing.T, s *Spec, _ *exec.Cmd) {
			link(t, "homes", filepath.Join(s.Base, "homes2"))
			s.Write[1] = "homes2/tank"
		}, ErrWall, "symbolic links"},
		"a link for what it reads": {func(t *testing.T, s *Spec, _ *exec.Cmd) {
			link(t, "..", filepath.Join(s.Base, "exports/c"))
			s.Read[0] = "exports/c"
		}, ErrWall, "symbolic links"},
		"no session of its own": {func(t *testing.T, _ *Spec, c *exec.Cmd) {
			c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		}, ErrWall, "session"},
		"an old kernel": {func(t *testing.T, _ *Spec, c *exec.Cmd) { c.Env = append(c.Env, layersEnv+"=landlock-1") }, ErrKernel, "version 1, and 3"},
		"killed on the way": {func(t *testing.T, _ *Spec, c *exec.Cmd) {
			c.Path, c.Args = "/usr/bin/true", []string{"true"} // it ends without a word
		}, ErrWall, "ended before"},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := rig(t)
			cmd := &exec.Cmd{}
			c.change(t, &s, cmd)
			run, st := command(t, s, probeEnv+"=stay")
			if cmd.Path != "" {
				run.Path, run.Args = cmd.Path, cmd.Args
			}
			if cmd.SysProcAttr != nil {
				run.SysProcAttr = cmd.SysProcAttr
			}
			run.Env = append(run.Env, cmd.Env...)
			var out bytes.Buffer
			run.Stdout, run.Stderr = &out, &out
			if err := run.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { run.Process.Kill(); run.Wait() }()
			err := st.Wait(t.Context())
			if !errors.Is(err, c.want) || !strings.Contains(fmt.Sprint(err), c.says) {
				t.Fatalf("%v, want %v with %q", err, c.want, c.says)
			}
			if n := strings.Count(err.Error(), c.want.Error()); n != 1 {
				t.Errorf("it says %d times what it is: %v", n, err)
			}
			run.Wait()
			if out.Len() > 0 {
				t.Errorf("the program ran: %s", out.Bytes())
			}
		})
	}
}

func link(t *testing.T, to, at string) {
	t.Helper()
	if err := os.Symlink(to, at); err != nil {
		t.Fatal(err)
	}
}

// A process that neither goes on nor ends holds up the caller only until ctx ends.
func TestWaitEndsWithItsContext(t *testing.T) {
	s, _ := rig(t)
	c, st := command(t, s)
	c.Path, c.Args = "/usr/bin/sleep", []string{"sleep", "60"}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { c.Process.Kill(); c.Wait() }()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	if err := st.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
	if d := time.Since(began); d > 20*time.Second {
		t.Errorf("it waited %s", d)
	}
}

func TestSpecsThatAreRefused(t *testing.T) {
	good := Spec{Base: "/state", Write: []string{"units/a"}, Read: []string{"exports/x"}, Argv: []string{"/usr/bin/true"}}
	if err := good.check(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(s *Spec){
		"base not absolute":    func(s *Spec) { s.Base = "state" },
		"no program":           func(s *Spec) { s.Argv = nil },
		"program not absolute": func(s *Spec) { s.Argv = []string{"naut"} },
		"out of the base":      func(s *Spec) { s.Write = []string{"../x"} },
		"absolute":             func(s *Spec) { s.Read = []string{"/etc"} },
		"the base itself":      func(s *Spec) { s.Write = []string{"a/.."} },
		"nothing":              func(s *Spec) { s.Read = []string{""} },
	} {
		s := good
		change(&s)
		if _, _, err := Command(t.Context(), s); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestWhichKernelsWillDo(t *testing.T) {
	for abi, ok := range map[int]bool{0: false, 1: false, 2: false, 3: true, 4: true, 8: true} {
		if err := enough(abi); (err == nil) != ok || err != nil && !errors.Is(err, ErrKernel) {
			t.Errorf("version %d: %v", abi, err)
		}
	}
}

// What is a folder on one machine is a file on another, resolv.conf among them.
// The kernel takes no rule with a folder's rights for a file.
func TestARuleOnAFileHasOnlyAFilesRights(t *testing.T) {
	needLandlock(t)
	p := filepath.Join(t.TempDir(), "f")
	if err := write(p); err != nil {
		t.Fatal(err)
	}
	attr := unix.LandlockRulesetAttr{Access_fs: handled}
	r, _, e := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr.Access_fs), 0)
	if e != 0 {
		t.Fatal(e)
	}
	defer unix.Close(int(r))
	for _, p := range []string{p, filepath.Dir(p)} {
		if err := allowPath(int(r), p, readDir|writeDir); err != nil {
			t.Error(err)
		}
	}
}

func TestWhereTheResolversRuleGoes(t *testing.T) {
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run, err := os.MkdirTemp("/run", "resolve") // the namespace's own /run
	if err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(d, "resolv.conf")
	for _, p := range []string{plain, filepath.Join(run, "stub.conf")} {
		if err := write(p); err != nil {
			t.Fatal(err)
		}
	}
	link(t, filepath.Join(run, "stub.conf"), filepath.Join(d, "service"))
	link(t, plain, filepath.Join(d, "elsewhere"))
	for p, want := range map[string]string{
		plain: plain, filepath.Join(d, "service"): run, filepath.Join(d, "elsewhere"): plain, filepath.Join(d, "gone"): filepath.Join(d, "gone"),
	} {
		if got := resolver(p); got != want {
			t.Errorf("%s: %s, want %s", p, got, want)
		}
	}
}

// The pinned naut behind the wall: it scans, builds and serves a page, keeps
// its values, and ends on SIGTERM.
func TestRealNautBehindTheWall(t *testing.T) {
	naut, example := os.Getenv("REEF_TEST_NAUT"), os.Getenv("REEF_TEST_HMI_UNIT")
	if naut == "" || example == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: REEF_TEST_NAUT and REEF_TEST_HMI_UNIT are not set")
		}
		t.Skip("REEF_TEST_NAUT and REEF_TEST_HMI_UNIT are not set")
	}
	needLandlock(t)
	naut, err := filepath.EvalSymlinks(naut)
	if err != nil {
		t.Fatal(err)
	}
	s, tg := rig(t)
	s.Argv = []string{naut, "run", "-m", "nautilus.yaml"}
	if err := os.Remove(filepath.Join(tg.Unit, "nautilus.yaml")); err != nil {
		t.Fatal(err)
	}
	// The page takes files from beside its folder, so the whole example comes along.
	if err := os.CopyFS(tg.Unit, os.DirFS(example)); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(tg.Unit, "hmi/build"))
	for p, text := range map[string]string{
		"nautilus.yaml": "name: probe\ntasks:\n  - { program: p.st, scan: 100ms }\nretain: {}\nserver: { hmi: hmi }\ntags:\n  - { name: Counter, role: state, type: DINT, init: 0, retain: true }\n",
		"p.st":          "PROGRAM p\nVAR_EXTERNAL Counter : DINT; END_VAR\nCounter := Counter + 1;\nEND_PROGRAM\n",
	} {
		if err := os.WriteFile(filepath.Join(tg.Unit, p), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	c, st := command(t, s, "NAUTILUS_ADDR="+addr)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	if err := st.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	go func() { ended <- c.Wait() }()
	get := func(path string) (int, []byte) {
		r, err := http.Get("http://" + addr + path)
		if err != nil {
			return 0, nil
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, b
	}
	var p struct{ Scans uint64 }
	code, page := 0, []byte(nil)
	for end := time.Now().Add(time.Minute); time.Now().Before(end) && (p.Scans < 3 || code != http.StatusOK); time.Sleep(50 * time.Millisecond) {
		_, b := get("/api/program")
		json.Unmarshal(b, &p)
		code, page = get("/")
	}
	c.Process.Signal(syscall.SIGTERM)
	select {
	case err = <-ended:
	case <-time.After(20 * time.Second):
		c.Process.Kill()
		<-ended
		t.Error("it didn't end on SIGTERM")
	}
	t.Logf("end: %v; page: %d, %d bytes; its output:\n%s", err, code, len(page), out.Bytes())
	if p.Scans < 3 {
		t.Errorf("%d scans", p.Scans)
	}
	if code != http.StatusOK || !bytes.Contains(page, []byte("<html")) {
		t.Errorf("its page: %d: %.200s", code, page)
	}
	if bytes.Contains(out.Bytes(), []byte("didn't build")) { // it has a page of its own for that
		t.Error("the unit's page wasn't built")
	}
	if b, err := os.ReadFile(filepath.Join(tg.Unit, "retain.json")); err != nil || !bytes.Contains(b, []byte("Counter")) {
		t.Errorf("its saved values: %s, %v", b, err)
	}
}
