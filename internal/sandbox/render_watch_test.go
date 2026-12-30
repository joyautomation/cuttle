package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func goodWalls() string {
	var b strings.Builder
	for k, w := range chromeWalls {
		b.WriteString("kind=" + k + " " + w + " oom=300\n")
	}
	return b.String() + "kind=zygote " + wallsZygoteAdmin + " oom=1000\n"
}

func TestReadWalls(t *testing.T) {
	good := goodWalls()
	if said, err := ReadWalls("{\"a\": \"kind=\"}\n" + good); err != nil || said != "{\"a\": \"kind=\"}\n" {
		t.Errorf("%q %v", said, err)
	}
	for _, c := range []struct {
		what, why, old, new string
	}{
		{"a renderer that may gain rights", "renderer has", "kind=renderer " + chromeWalls["renderer"], "kind=renderer " + wallsApart + " filters=+1 nnp=0 caps=none"},
		{"the first zygote with rights", "zygote-unsandboxed has", "kind=zygote-unsandboxed " + chromeWalls["zygote-unsandboxed"], "kind=zygote-unsandboxed " + wallsSame + " filters=+0 nnp=1 caps=200000"},
		{"a renderer without its filter", "renderer has", "kind=renderer " + chromeWalls["renderer"], "kind=renderer " + wallsApart + " filters=+0" + wallsRest},
		{"a renderer in naut's namespaces", "renderer has", "kind=renderer " + chromeWalls["renderer"], "kind=renderer " + wallsSame + " filters=+1" + wallsRest},
		{"a GPU process without its filter", "gpu-process has", "kind=gpu-process " + chromeWalls["gpu-process"], "kind=gpu-process " + wallsSame + " filters=+0" + wallsRest},
		{"two GPU processes, both as they must be", "started 2 GPU processes", "kind=gpu-process ", "kind=gpu-process " + chromeWalls["gpu-process"] + " oom=200 briefly\nkind=gpu-process "},
		{"a renderer with rights", "renderer has", "kind=renderer " + chromeWalls["renderer"], "kind=renderer " + wallsZygoteAdmin},
		{"a kind that nobody knows", "doesn't know", "kind=broker ", "kind=helper "},
		{"no broker", "no broker process", "kind=broker " + chromeWalls["broker"], "x"},
	} {
		if !strings.Contains(good, c.old) {
			t.Fatalf("%s: nothing to change", c.what)
		}
		_, err := ReadWalls(strings.Replace(good, c.old, c.new, 1))
		var walls *WallsError
		if !errors.As(err, &walls) || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: want %q: %v", c.what, c.why, err)
			continue
		}
		// Only a kind that wasn't seen may be the fault of a busy machine.
		if seen := c.what != "no broker"; (len(walls.Wrong) > 0) != seen {
			t.Errorf("%s: seen %v: %+v", c.what, seen, walls)
		}
	}
	// One bad renderer among good ones.
	if _, err := ReadWalls(good + "kind=renderer " + wallsSame + " filters=+0" + wallsRest + " oom=300\n"); err == nil {
		t.Error("a second renderer without walls passed")
	}
	// The browser's test of namespaces, as it was once caught: no fault beside the
	// browser, but not in its place, and only as a browser with nothing else missing.
	const fork = "user=own pid=naut's net=naut's root=naut's filters=+0 nnp=1 caps=1ffffffffff oom=1000 briefly\n"
	if _, err := ReadWalls(good + "kind=browser " + fork); err != nil {
		t.Errorf("the browser's fork: %v", err)
	}
	var walls *WallsError
	if _, err := ReadWalls(strings.Replace(good, "kind=browser "+chromeWalls["browser"]+" oom=300\n", "kind=browser "+fork, 1)); !errors.As(err, &walls) || !slices.Equal(walls.Missing, []string{"browser"}) {
		t.Errorf("the fork alone: %v", err)
	}
	for _, l := range []string{
		"kind=browser " + strings.Replace(fork, " briefly", "", 1), // it stayed
		"kind=browser " + strings.Replace(fork, "nnp=1", "nnp=0", 1),
		"kind=gpu-process " + fork,
		"kind=renderer " + fork,
		"kind=gpu-process " + wallsSame + " filters=+0" + wallsRest + " oom=200 briefly\n", // a short life excuses nothing else
	} {
		if _, err := ReadWalls(good + l); !errors.As(err, &walls) || len(walls.Wrong) == 0 || !strings.Contains(walls.Wrong[0], " has ") {
			t.Errorf("%s passed: %v", l, err)
		}
	}
	// The same for the child that gives the first zygote its empty root.
	const helper = "user=own pid=own net=own root=naut's filters=+0 nnp=1 caps=1ffffffffff oom=1000 briefly\n"
	if _, err := ReadWalls(good + "kind=zygote " + helper); err != nil {
		t.Errorf("the zygote's helper: %v", err)
	}
	var alone strings.Builder
	for l := range strings.Lines(good) {
		if !strings.HasPrefix(l, "kind=zygote ") {
			alone.WriteString(l)
		}
	}
	if _, err := ReadWalls(alone.String() + "kind=zygote " + helper); !errors.As(err, &walls) || walls.Wrong != nil || !slices.Equal(walls.Missing, []string{"zygote"}) {
		t.Errorf("the helper alone: %v", err)
	}
	for _, l := range []string{
		"kind=zygote " + strings.Replace(helper, " briefly", "", 1), // it stayed
		"kind=renderer " + helper,                                   // it became a page's process
		"kind=browser " + helper,
		"kind=gpu-process " + helper,
		"kind=zygote-unsandboxed " + helper,
		"kind=zygote " + strings.Replace(helper, "user=own", "user=naut's", 1),
		"kind=zygote " + strings.Replace(helper, "pid=own", "pid=naut's", 1),
		"kind=zygote " + strings.Replace(helper, "net=own", "net=naut's", 1),
		"kind=zygote " + strings.Replace(helper, "root=naut's", "root=?", 1),
		"kind=zygote " + strings.Replace(helper, "filters=+0", "filters=-1", 1),
		"kind=zygote " + strings.Replace(helper, "nnp=1", "nnp=0", 1),
	} {
		if _, err := ReadWalls(good + l); !errors.As(err, &walls) || len(walls.Wrong) == 0 || !strings.Contains(walls.Wrong[0], " has ") {
			t.Errorf("%s passed: %v", l, err)
		}
	}
	if said, err := ReadWalls("{}\n"); err == nil || said != "{}\n" {
		t.Errorf("no process at all: %q %v", said, err)
	}
}

// The reasons that a browser doesn't start, each with the real one: a library
// that isn't there, and a sandbox in which nothing can make a namespace.
func TestWhyNoBrowserWithChrome(t *testing.T) {
	b := newRTB(t)
	why := func(b *Bwrap) error { return b.WhyNoBrowser(context.Background(), func(*Left) {}) }
	if err := why(b.Bwrap); err != nil {
		t.Fatalf("a browser that works: %v", err)
	}

	wrap := filepath.Join(b.dir(t, "wrap"), "bwrap")
	if err := os.WriteFile(wrap, []byte("#!/bin/sh\nexec "+b.bwrap+" --disable-userns \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	closed := testBwrap(b.root)
	closed.Bwrap, closed.Browser, closed.Tools["naut"] = wrap, b.Browser, b.Tools["naut"]
	if err := why(closed); !errors.Is(err, ErrNoNested) {
		t.Errorf("no namespaces: %v", err)
	}

	shell := filepath.Join(b.Browser, "chrome-headless-shell")
	bin, err := os.ReadFile(shell)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"libnss3.so", "libgbm.so.1"} {
		if !bytes.Contains(bin, []byte("\x00"+l+"\x00")) {
			t.Fatalf("the browser doesn't need %s", l)
		}
		bin = bytes.Replace(bin, []byte("\x00"+l+"\x00"), []byte("\x00"+strings.Replace(l, "lib", "lob", 1)+"\x00"), 1)
	}
	if err := os.WriteFile(shell, bin, 0o755); err != nil {
		t.Fatal(err)
	}
	var libs *MissingLibrariesError
	if err := why(b.Bwrap); !errors.As(err, &libs) {
		t.Fatalf("two missing libraries: %v", err)
	}
	slices.Sort(libs.Libs)
	if !slices.Equal(libs.Libs, []string{"lobgbm.so.1", "lobnss3.so"}) {
		t.Errorf("missing: %v", libs.Libs)
	}
}

// The watcher reads /proc, and in a render that holds the render's own processes
// only: one outside that looks like Chrome's isn't seen. Without the sandbox the
// same watcher sees it.
func TestWatchSeesOnlyTheRenderWithChrome(t *testing.T) {
	b := newRTB(t)
	decoy := exec.Command("/bin/sleep", "60")
	decoy.Args[0] = "/x/chrome-headless-shell --type=decoy"
	if err := decoy.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { decoy.Process.Kill(); decoy.Wait() }()
	argv := WatchRender("/bin/sleep", "1")

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	outside := exec.Command(self, argv[1:]...)
	outside.Args[0] = HelperName
	if out, err := outside.CombinedOutput(); err != nil || !strings.Contains(string(out), "kind=decoy ") {
		t.Fatalf("the control: %v %s", err, out)
	}
	if code, err, out := run(t, b, Spec{Profile: Render, Argv: argv}); code != 0 || err != nil || strings.Contains(out, kindLine) {
		t.Errorf("in a render: %d %v %s", code, err, out)
	}
}

// watched runs the watcher over a bash script and gives what it printed. The
// watcher has a PID namespace of its own, as in a render: it reads all of /proc,
// and would else take the Chrome of another test, or of the machine, for the
// script's.
//
// A script's stand-in for a process of Chrome's is exec'd under a name that holds
// its arguments, and starts nothing: a child has its parent's command line until
// it execs, and the watcher counts it as one more such process.
func watched(t *testing.T, script string) (string, error) {
	t.Helper()
	needBwrap(t)
	bw, err := findBwrap()
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The test binary is the helper when it is started by the helper's name.
	args := []string{"--unshare-pid", "--die-with-parent", "--dev-bind", "/", "/", "--proc", "/proc",
		"/bin/bash", "-c", `exec -a "$0" "$@"`, HelperName, self}
	out, err := exec.Command(bw, append(args, WatchRender("/bin/bash", "-c", script)[1:]...)...).CombinedOutput()
	return string(out), err
}

// A process that was there for a moment at the start, without a wall, is in the
// report at the end.
func TestWatchKeepsAShortLife(t *testing.T) {
	const script = `(exec -a "/x/chrome-headless-shell --type=gpu-process" sleep 0.1) & sleep 1`
	if out, err := watched(t, script); err != nil || !strings.Contains(out, "kind=gpu-process ") || !strings.Contains(out, " filters=+0 ") {
		t.Errorf("%v %s", err, out)
	}
}

// The watcher says which processes were there only briefly, and forgets none. It
// has a line for each GPU process, and one for others that are alike.
func TestWatchSaysBriefly(t *testing.T) {
	const script = `
(exec -a "/x/chrome-headless-shell --type=short" sleep 0.06) &
(exec -a "/x/chrome-headless-shell --type=gpu-process" sleep 0.06) &
(exec -a "/x/chrome-headless-shell --type=short" sleep 0.06) &
(exec -a "/x/chrome-headless-shell --type=gpu-process" sleep 0.06) &
(exec -a "/x/chrome-headless-shell --type=stays" sleep 2 > /dev/null 2>&1) &
(exec -a "/x/chrome-headless-shell --type=long" sleep 0.6) & sleep 1.2`
	out, err := watched(t, script)
	if n, m := strings.Count(out, kindLine+gpuKind+" "), strings.Count(out, kindLine+"short "); n != 2 || m != 1 {
		t.Errorf("%d and %d lines: %s", n, m, out)
	}
	for kind, brief := range map[string]bool{"short": true, "long": false, "stays": false} {
		_, l, ok := strings.Cut(out, kindLine+kind+" ")
		l, _, _ = strings.Cut(l, "\n")
		if err != nil || !ok || strings.HasSuffix(l, briefly) != brief {
			t.Errorf("%s: %v %s", kind, err, out)
		}
	}
}

// A watcher that is held up in the life of a process doesn't call that life brief:
// how long it was is not known then.
func TestWatchHeldUpSaysNothingBrief(t *testing.T) {
	const script = `
(exec -a "/x/chrome-headless-shell --type=held" sleep 0.6) &
sleep 0.1; kill -STOP $PPID; sleep 1; kill -CONT $PPID; sleep 0.3`
	out, err := watched(t, script)
	if err != nil || !strings.Contains(out, kindLine+"held ") || strings.Contains(out, briefly) {
		t.Errorf("%v %s", err, out)
	}
}

// What the watcher makes of a /proc that it can't read all of: never a wall
// that must be there.
func TestWhatCantBeReadIsNoWall(t *testing.T) {
	proc := t.TempDir()
	const mine, theirs = "user:[1]", "user:[2]"
	make := func(id, args, ns, filters string) string {
		d := filepath.Join(proc, id)
		os.MkdirAll(filepath.Join(d, "ns"), 0o755)
		os.MkdirAll(filepath.Join(d, "root"), 0o755)
		os.WriteFile(filepath.Join(d, "cmdline"), []byte(strings.ReplaceAll(args, " ", "\x00")), 0o644)
		os.WriteFile(filepath.Join(d, "oom_score_adj"), []byte("300\n"), 0o644)
		os.WriteFile(filepath.Join(d, "status"), []byte("NoNewPrivs:\t1\nSeccomp_filters:\t"+filters+"\nCapEff:\t0000000000000000\n"), 0o644)
		for _, n := range []string{"user", "pid", "net"} {
			os.Symlink(ns, filepath.Join(d, "ns", n))
		}
		return d
	}
	os.WriteFile(filepath.Join(make("self", "watch", mine, "2"), "root", "usr"), nil, 0o644)
	const args = "/x/chrome-headless-shell --type=renderer"
	d := make("7", args, theirs, "3")
	line := func() string {
		t.Helper()
		self, _ := procOf(proc, "self")
		p, ok := procOf(proc, "7")
		if !ok {
			t.Fatal("not Chrome's")
		}
		l, _, _ := strings.Cut(p.line(self), " oom=")
		return l
	}
	good := kindLine + "renderer " + chromeWalls["renderer"]
	if l := line(); l != good {
		t.Fatalf("a good renderer: %s", l)
	}
	for _, c := range []struct{ gone, want string }{
		{"7/ns/user", "user=? "}, {"7/ns/pid", "pid=? "}, {"7/ns/net", "net=? "}, {"7/root", "root=? "}, {"7/status", "nnp= "},
		{"self/ns/user", "user=? "}, {"self/ns/pid", "pid=? "}, {"self/ns/net", "net=? "}, {"self/status", "filters=+3 "},
	} {
		p := filepath.Join(proc, c.gone)
		os.Rename(p, p+".gone")
		l := line()
		if !strings.Contains(l+" ", c.want) {
			t.Errorf("without %s: %s", c.gone, l)
		}
		if _, err := ReadWalls(strings.Replace(goodWalls(), good, l, 1)); err == nil {
			t.Errorf("without %s it passes: %s", c.gone, l)
		}
		os.Rename(p+".gone", p)
	}
	// In naut's own namespaces, and both unreadable, isn't the same namespace.
	if rel("", "") != "?" {
		t.Error("two namespaces that can't be read are the same")
	}
	if l := line(); l != good {
		t.Fatalf("not as it was: %s", l)
	}
	os.WriteFile(filepath.Join(d, "root", "x"), nil, 0o644)
	if l := line(); !strings.Contains(l, "root=naut's") {
		t.Errorf("a root with something in it: %s", l)
	}
}

// Each of the two runs that look for the reason has its limit.
func TestWhyNoBrowserStops(t *testing.T) {
	b := newTB(t)
	b.Browser = filepath.Join(ourDir(t), "browser")
	if err := os.Mkdir(b.Browser, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.Browser, BrowserLauncher), []byte(BrowserLauncherText), 0o755); err != nil {
		t.Fatal(err)
	}
	real, err := exec.LookPath("bwrap")
	if err != nil {
		t.Fatal(err)
	}
	b.Bwrap.Bwrap = filepath.Join(filepath.Dir(b.Browser), "bwrap")
	defer func(d time.Duration) { whyTime = d }(whyTime)
	if whyTime > time.Minute {
		t.Errorf("a run may take %s", whyTime)
	}
	for _, arg := range []string{"LD_TRACE_LOADED_OBJECTS=1", nestedArg} {
		script := "#!/bin/sh\ncase \" $* \" in *\" " + arg + " \"*|*\" " + arg + "\") exec sleep 30 ;; esac\nexec " + real + " \"$@\"\n"
		if err := os.WriteFile(b.Bwrap.Bwrap, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		whyTime = 2 * time.Second
		if err := b.WhyNoBrowser(context.Background(), func(*Left) {}); err == nil || !strings.Contains(err.Error(), "ran longer than 2s") {
			t.Errorf("%s: %v", arg, err)
		}
	}
}

// The search for a reason takes no longer than it may, and keeps no more.
func TestTryRenderHasLimitsWithChrome(t *testing.T) {
	b := newRTB(t)
	t0 := time.Now()
	if out, err := tryRender(context.Background(), b, func(*Left) {}, 500*time.Millisecond, "/bin/sleep", "60"); err == nil || !strings.Contains(err.Error(), "longer than 500ms") || time.Since(t0) > 20*time.Second {
		t.Errorf("after %s: %q %v", time.Since(t0), out, err)
	}
	out, err := tryRender(context.Background(), b, func(*Left) {}, whyTime, "/bin/sh", "-c", "echo first; head -c 1000000 /dev/zero | tr '\\0' x")
	if err != nil || len(out) != whyOutput || !strings.HasPrefix(out, "first\nxxx") {
		t.Errorf("%d bytes, %v", len(out), err)
	}
}
