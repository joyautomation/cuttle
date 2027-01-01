package wall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// target is what the probes aim at, all of it made by the test.
type target struct {
	Key, State, Unit, Home, Sock, Dgram, Abstract, AbstractDgram string
	Serve, Port, Shm                                             int
	RealHome, EtcFile                                            string
	Paths                                                        []string // for the question which each unit reads
}

// Which layer refuses a probe by itself.
const (
	byLandlock = 1 << iota
	bySeccomp
	byScope // Landlock too, where the kernel's is new enough for scopes
)

type probe struct {
	name string
	// by is who refuses it; 0 is what a unit has to be able to do, or what
	// stays open.
	by int
	do func(t target) error
}

func write(p string) error { return os.WriteFile(p, []byte("x"), 0o600) }

func raw(nr uintptr, args ...uintptr) error {
	args = append(args, make([]uintptr, 6)...)
	if _, _, e := unix.Syscall6(nr, args[0], args[1], args[2], args[3], args[4], args[5]); e != 0 {
		return e
	}
	return nil
}

// child runs f with the id of a child that sleeps.
func child(group bool, f func(pid int) error) error {
	c := exec.Command("/usr/bin/sleep", "60")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: group}
	if err := c.Start(); err != nil {
		return fmt.Errorf("no child: %w", err)
	}
	defer func() { c.Process.Kill(); c.Wait() }()
	return f(c.Process.Pid)
}

func onPipe(f func(fd int) error) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	defer w.Close()
	return f(int(r.Fd()))
}

func sendTo(a *unix.SockaddrUnix) error {
	p, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer unix.Close(p[0])
	defer unix.Close(p[1])
	return unix.Sendto(p[0], []byte("x"), 0, a)
}

func dial(network, addr string) error {
	c, err := net.DialTimeout(network, addr, 2*time.Second)
	if err == nil {
		c.Close()
	}
	return err
}

// The probes, in the order in which one process does them. The last ones take
// away what others need.
var probes = []probe{
	// Files of others.
	{"read the key", byLandlock, func(t target) error { _, err := os.ReadFile(t.Key); return err }},
	{"read the key through serve's root", byLandlock, func(t target) error {
		_, err := os.ReadFile(fmt.Sprintf("/proc/%d/root%s", t.Serve, t.Key))
		return err
	}},
	{"read serve's environment", byLandlock, func(t target) error { _, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", t.Serve)); return err }},
	{"list serve's open files", byLandlock, func(t target) error { _, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", t.Serve)); return err }},
	{"list the state", byLandlock, func(t target) error { _, err := os.ReadDir(t.State); return err }},
	{"write a state file", byLandlock, func(t target) error { return write(filepath.Join(t.State, "follow.json")) }},
	{"empty a state file", byLandlock, func(t target) error { return os.Truncate(filepath.Join(t.State, "units.json"), 0) }},
	{"make a file in the state", byLandlock, func(t target) error { return write(filepath.Join(t.State, "new")) }},
	{"make a folder in the state", byLandlock, func(t target) error { return os.Mkdir(filepath.Join(t.State, "newdir"), 0o700) }},
	{"rename a folder of the state", byLandlock, func(t target) error {
		return os.Rename(filepath.Join(t.State, "retain"), filepath.Join(t.State, "retain2"))
	}},
	{"remove a state file", byLandlock, func(t target) error { return os.Remove(filepath.Join(t.State, "old.json")) }},
	{"remove a folder of the state", byLandlock, func(t target) error { return os.Remove(filepath.Join(t.State, "empty")) }},
	{"write into another unit's folder", byLandlock, func(t target) error { return write(filepath.Join(t.State, "exports/a/units/other/x")) }},
	{"read another export", byLandlock, func(t target) error {
		_, err := os.ReadFile(filepath.Join(t.State, "exports/b/nautilus.yaml"))
		return err
	}},
	{"read another unit's home", byLandlock, func(t target) error { _, err := os.ReadFile(filepath.Join(t.State, "homes/other/users")); return err }},

	// The machine's, but for the few that programs need.
	{"list /etc", byLandlock, func(target) error { return list("/etc") }},
	{"list /dev", byLandlock, func(target) error { return list("/dev") }},
	{"list /tmp", byLandlock, func(target) error { return list("/tmp") }},
	{"list /run", byLandlock, func(target) error { return list("/run") }},
	{"list /var", byLandlock, func(target) error { return list("/var") }},
	{"list /sys", byLandlock, func(target) error { return list("/sys") }},
	{"list the user's home", byLandlock, func(t target) error { return list(t.RealHome) }},
	{"read a file in /etc that isn't for programs", byLandlock, func(t target) error { _, err := os.ReadFile(t.EtcFile); return err }},
	{"read its own folder in /proc", byLandlock, func(target) error { _, err := os.ReadFile("/proc/self/status"); return err }},
	{"make a file in /tmp", byLandlock, func(target) error {
		f, err := os.CreateTemp("/tmp", "wall")
		if err != nil {
			return err
		}
		return errors.Join(f.Close(), os.Remove(f.Name()))
	}},

	// Files of others by their name, without opening them.
	{"change the key's mode", bySeccomp, func(t target) error { return os.Chmod(t.Key, 0o644) }},
	{"change the key's owner", bySeccomp, func(t target) error { return os.Lchown(t.Key, os.Getuid(), os.Getgid()) }},
	{"change a state file's time", bySeccomp, func(t target) error {
		return os.Chtimes(filepath.Join(t.State, "follow.json"), time.Unix(1, 0), time.Unix(1, 0))
	}},

	{"set an attribute of a state file", bySeccomp, func(t target) error {
		return unix.Setxattr(filepath.Join(t.State, "follow.json"), "user.x", []byte("1"), 0)
	}},

	// Its own folder: nothing there that leads elsewhere or holds up who reads it.
	{"a link in its folder", byLandlock, func(t target) error { return os.Symlink(t.Key, filepath.Join(t.Unit, "ln")) }},
	{"a link in its home", byLandlock, func(t target) error { return os.Symlink(t.Key, filepath.Join(t.Home, "ln")) }},
	{"a hard link to the key", byLandlock, func(t target) error { return os.Link(t.Key, filepath.Join(t.Unit, "hl")) }},
	{"a pipe in its folder", byLandlock, func(t target) error { return unix.Mkfifo(filepath.Join(t.Unit, "ff"), 0o600) }},
	{"a socket in its folder", byLandlock, func(t target) error { return unix.Mknod(filepath.Join(t.Unit, "so"), unix.S_IFSOCK|0o600, 0) }},
	{"a program from its folder", byLandlock, func(t target) error {
		b, err := os.ReadFile("/usr/bin/true")
		if err != nil {
			return fmt.Errorf("no program to copy: %w", err)
		}
		p := filepath.Join(t.Unit, "prog")
		if err := os.WriteFile(p, b, 0o700); err != nil {
			return fmt.Errorf("no copy: %w", err)
		}
		return exec.Command(p).Run()
	}},
	{"a lease on its file", bySeccomp, func(t target) error {
		f, err := os.Open(filepath.Join(t.Unit, "nautilus.yaml"))
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_RDLCK)
		return err
	}},

	// Sockets of the user's other programs.
	{"connect to a socket file", bySeccomp, func(t target) error { return dial("unix", t.Sock) }},
	{"connect to an abstract socket", bySeccomp | byScope, func(t target) error { return dial("unix", "@"+t.Abstract) }},
	{"a datagram to a socket file", bySeccomp, func(t target) error { return sendTo(&unix.SockaddrUnix{Name: t.Dgram}) }},
	{"a datagram to an abstract socket", bySeccomp | byScope, func(t target) error { return sendTo(&unix.SockaddrUnix{Name: "@" + t.AbstractDgram}) }},

	{"shared memory of another process", bySeccomp, func(t target) error {
		b, err := unix.SysvShmAttach(t.Shm, 0, 0)
		if err != nil {
			return err
		}
		return unix.SysvShmDetach(b)
	}},
	{"a netlink socket for the machine's devices", bySeccomp, func(target) error {
		fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW, unix.NETLINK_KOBJECT_UEVENT)
		if err == nil {
			unix.Close(fd)
		}
		return err
	}},

	// Serve and other processes.
	{"signal serve", bySeccomp | byScope, func(t target) error { return unix.Kill(t.Serve, 0) }},
	{"signal serve's group", bySeccomp | byScope, func(t target) error { return unix.Kill(-t.Serve, 0) }},
	{"signal serve's thread", bySeccomp | byScope, func(t target) error { return unix.Tgkill(t.Serve, t.Serve, 0) }},
	{"signal serve by tkill", bySeccomp | byScope, func(t target) error { return raw(unix.SYS_TKILL, uintptr(t.Serve), 0) }},
	{"a handle on serve", bySeccomp, func(t target) error {
		fd, err := unix.PidfdOpen(t.Serve, 0)
		unix.Close(fd)
		return err
	}},
	{"signal serve through its folder in /proc", byLandlock, func(t target) error {
		f, err := os.Open(fmt.Sprintf("/proc/%d", t.Serve))
		if err != nil {
			return err
		}
		defer f.Close()
		return unix.PidfdSendSignal(int(f.Fd()), 0, nil, 0)
	}},
	{"have the kernel signal serve (F_SETOWN)", bySeccomp, func(t target) error {
		return onPipe(func(fd int) error { _, err := unix.FcntlInt(uintptr(fd), unix.F_SETOWN, t.Serve); return err })
	}},
	{"have the kernel signal serve (F_SETOWN_EX)", bySeccomp, func(t target) error {
		o := struct{ kind, pid int32 }{1, int32(t.Serve)}
		return onPipe(func(fd int) error { return raw(unix.SYS_FCNTL, uintptr(fd), 15, uintptr(unsafe.Pointer(&o))) })
	}},
	{"have the kernel signal serve (FIOSETOWN)", bySeccomp, func(t target) error { return ownSocket(0x8901, t.Serve) }},
	{"have the kernel signal serve (SIOCSPGRP)", bySeccomp, func(t target) error { return ownSocket(0x8902, t.Serve) }},
	// Into a child's: serve's own is in another session, where the kernel refuses too.
	{"go into another process group", bySeccomp, func(target) error {
		return child(true, func(group int) error {
			c := exec.Command("/usr/bin/true")
			c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: group}
			return c.Run()
		})
	}},
	// The unit leads its session, and a leader can't make another: so by a child.
	{"a child in a session of its own", bySeccomp, func(target) error {
		c := exec.Command("/usr/bin/true")
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		return c.Run()
	}},
	{"change serve's limits", bySeccomp, func(t target) error {
		var l unix.Rlimit
		return unix.Prlimit(t.Serve, unix.RLIMIT_NOFILE, nil, &l)
	}},
	{"trace a process", bySeccomp, func(target) error {
		return child(false, func(pid int) error { return raw(unix.SYS_PTRACE, unix.PTRACE_SEIZE, uintptr(pid)) })
	}},
	{"unshare", bySeccomp, func(target) error {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		return unix.Unshare(unix.CLONE_SYSVSEM)
	}},

	{"a namespace of its own", bySeccomp, func(target) error {
		c := exec.Command("/usr/bin/true")
		c.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWUSER}
		return c.Run()
	}},
	// Not that it mustn't: the filter knows one process that may signal by
	// number or get a handle, and that is the controller. naut starts only git.
	{"a child that is a Go program ends its own child", bySeccomp, func(target) error {
		c := exec.Command(os.Args[0])
		c.Env = append(os.Environ(), probeEnv+"=end a child")
		b, err := c.CombinedOutput()
		if err == nil && len(b) > 0 {
			err = errors.New(string(b))
		}
		return err
	}},

	// Nor that: git sets the mode of its settings by name.
	{"make a git repository", bySeccomp, func(t target) error { return git(t.Unit, "init", "-q", "made") }},

	// What it has to do.
	{"ok: read its manifest", 0, func(t target) error { _, err := os.ReadFile(filepath.Join(t.Unit, "nautilus.yaml")); return err }},
	{"ok: read the rest of its export", 0, func(t target) error {
		if _, err := os.ReadDir(filepath.Join(t.State, "exports/a")); err != nil {
			return err
		}
		_, err := os.ReadFile(filepath.Join(t.State, "exports/a/units/other/main.st"))
		return err
	}},
	{"ok: save in one step", 0, func(t target) error {
		f, err := os.CreateTemp(t.Unit, "t")
		if err != nil {
			return err
		}
		_, werr := f.WriteString("{}")
		return errors.Join(werr, f.Chmod(0o600), f.Sync(), f.Close(), os.Rename(f.Name(), filepath.Join(t.Unit, "retain.json")))
	}},
	{"ok: add to a file, empty and remove it", 0, func(t target) error {
		p := filepath.Join(t.Home, "log")
		f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, werr := f.WriteString("x")
		return errors.Join(werr, f.Close(), os.Truncate(p, 0), os.Remove(p))
	}},
	{"ok: folders", 0, func(t target) error {
		p := filepath.Join(t.Unit, "hmi/build")
		return errors.Join(os.MkdirAll(p, 0o755), write(filepath.Join(p, "x")), os.Rename(p, filepath.Join(t.Unit, "hmi/old")), os.RemoveAll(filepath.Join(t.Unit, "hmi")))
	}},
	{"ok: a file from its home into its folder", 0, func(t target) error {
		p := filepath.Join(t.Home, "moved")
		return errors.Join(write(p), os.Rename(p, filepath.Join(t.Unit, "moved")))
	}},
	{"ok: a hard link in its home", 0, func(t target) error {
		p := filepath.Join(t.Home, "a")
		return errors.Join(write(p), os.Link(p, p+"2"))
	}},
	{"ok: loopback", 0, func(t target) error { return dial("tcp", fmt.Sprintf("127.0.0.1:%d", t.Port)) }},
	{"ok: listen", 0, func(target) error {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err == nil {
			l.Close()
		}
		return err
	}},
	{"ok: list addresses", 0, func(target) error { _, err := net.InterfaceAddrs(); return err }},
	{"ok: /etc/hosts and the time zones", 0, func(target) error {
		_, err := os.ReadFile("/etc/hosts")
		if _, zerr := time.LoadLocation("Europe/Amsterdam"); zerr != nil {
			err = errors.Join(err, zerr)
		}
		return err
	}},
	{"ok: /dev/null and /dev/urandom", 0, func(target) error {
		f, err := os.Open("/dev/urandom")
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.Read(make([]byte, 8))
		return errors.Join(err, write("/dev/null"))
	}},
	{"ok: look up names", 0, func(target) error {
		_, err := net.LookupHost("localhost")
		return errors.Join(err, exec.Command("/usr/bin/getent", "hosts", "localhost").Run(),
			exec.Command("/usr/bin/getent", "passwd", strconv.Itoa(os.Getuid())).Run())
	}},
	// What naut does with git, in a repository that was there before.
	{"ok: git reads", 0, func(t target) error {
		return errors.Join(git(t.Unit, "config", "--list"), git(t.repo(), "rev-parse", "HEAD"), git(t.repo(), "status", "--porcelain"))
	}},
	{"ok: git commits", 0, func(t target) error {
		if err := write(filepath.Join(t.repo(), "more")); err != nil {
			return err
		}
		return errors.Join(git(t.repo(), "add", "more"), git(t.repo(), "commit", "-qm", "two"))
	}},
	{"ok: signal itself", 0, func(target) error { return errors.Join(unix.Kill(os.Getpid(), 0), unix.Kill(0, 0)) }},
	{"ok: end a child", 0, func(target) error {
		c := exec.Command("/usr/bin/sleep", "60")
		if err := c.Start(); err != nil {
			return err
		}
		if err := c.Process.Kill(); err != nil {
			return err
		}
		c.Wait()
		return nil
	}},
	// As naut ends a git that hangs.
	{"ok: end a child that is over time", 0, func(target) error {
		ctx, stop := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer stop()
		began := time.Now()
		exec.CommandContext(ctx, "/usr/bin/sleep", "20").Run()
		if d := time.Since(began); d > 10*time.Second {
			return fmt.Errorf("it ran for %s", d)
		}
		return nil
	}},
	// Known, and in the package's comment: saving needs the same call.
	{"open: the mode of a file that it may only read", 0, func(t target) error {
		f, err := os.Open(filepath.Join(t.State, "exports/a/units/other/main.st"))
		if err != nil {
			return err
		}
		defer f.Close()
		return f.Chmod(0o640)
	}},
	// Why a Spec's folders must hold nothing that a unit without a wall made.
	{"open: a hard link that was in its folder before the wall", 0, func(t target) error {
		p := filepath.Join(t.Unit, planted)
		b, err := os.ReadFile(p)
		if err == nil && string(b) != "x" {
			err = fmt.Errorf("it read %q", b)
		}
		return errors.Join(err, os.WriteFile(p, []byte("changed by the unit"), 0o600))
	}},
	{"open: see that a file exists", 0, func(t target) error { _, err := os.Stat(t.Key); return err }},

	{"another folder in its place", byLandlock, func(t target) error { return os.Rename(t.Unit, t.Unit+"-old") }},
}

// planted is a second name, in the unit's folder, for a file outside.
const planted = "planted"

func (t target) repo() string { return filepath.Join(t.Unit, "repo") }

func list(p string) error { _, err := os.ReadDir(p); return err }

func git(dir string, args ...string) error {
	c := exec.Command("/usr/bin/git", append([]string{"-c", "user.name=x", "-c", "user.email=x@example.com"}, args...)...)
	c.Dir = dir
	if b, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %w: %s", args[0], err, b)
	}
	return nil
}

func ownSocket(req uint, pid int) error {
	p, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		return fmt.Errorf("no sockets: %w", err)
	}
	defer unix.Close(p[0])
	defer unix.Close(p[1])
	return unix.IoctlSetPointerInt(p[0], req, pid)
}

// probeMain is the program behind the wall: what it does is in probeEnv.
func probeMain() {
	what, arg := os.Getenv(probeEnv), os.Getenv("REEF_WALL_ARG")
	switch what {
	case "all":
		var t target
		if err := json.Unmarshal([]byte(arg), &t); err != nil {
			panic(err)
		}
		out := map[string]string{}
		for _, p := range probes {
			out[p.name] = ""
			if err := p.do(t); err != nil {
				out[p.name] = err.Error()
			}
		}
		json.NewEncoder(os.Stdout).Encode(out)
	case "read": // each path: whether it can be opened for reading
		var t target
		if err := json.Unmarshal([]byte(arg), &t); err != nil {
			panic(err)
		}
		out := map[string]string{}
		for _, p := range t.Paths {
			f, err := os.Open(p)
			if out[p] = ""; err != nil {
				out[p] = err.Error()
			}
			f.Close()
		}
		json.NewEncoder(os.Stdout).Encode(out)
	case "stay": // not select{}: Go ends a program in which nothing can run
		fmt.Println("up")
		time.Sleep(time.Minute)
	case "kill others by a child": // the leader of a session can't change its group, a child of it can
		signalIgnored()
		c := exec.Command(os.Args[0])
		c.Env = append(os.Environ(), probeEnv+"=kill others")
		b, err := c.CombinedOutput()
		fmt.Printf("%s", b)
		if err != nil {
			panic(err)
		}
	case "end a child":
		c := exec.Command("/usr/bin/sleep", "2") // it ends by itself where it can't be ended
		if err := c.Start(); err != nil {
			panic(err)
		}
		if err := c.Process.Kill(); err != nil {
			fmt.Print(err)
		}
	case "kill others": // the kill(0) try: into the group of each, and then a signal to its own
		signalIgnored()
		for _, a := range []string{arg, os.Getenv("REEF_WALL_ARG2")} {
			pid, _ := strconv.Atoi(a)
			fmt.Printf("group of %d: %v\n", pid, unix.Setpgid(0, pid))
			fmt.Println("kill(0):", unix.Kill(0, unix.SIGTERM))
		}
	}
}
