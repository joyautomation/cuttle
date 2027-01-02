package main

import (
	"context"
	"crypto/sha256"
	"debug/elf"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/joyautomation/reef/internal/gate"
	"github.com/joyautomation/reef/internal/gatebrowser"
	"github.com/joyautomation/reef/internal/sandbox"
)

func testPin(t *testing.T) gatebrowser.Pin {
	t.Helper()
	pin, err := gatebrowser.Pinned()
	if err != nil {
		t.Fatal(err)
	}
	return pin
}

// on is a clock that stands n days after the browser's release.
func on(pin gatebrowser.Pin, n int) func() time.Time {
	return func() time.Time { return pin.Released.AddDate(0, 0, n) }
}

// Each line says what is wrong and what to do. Only "not installed" is no
// warning, and no line offers to change a setting of the whole machine.
func TestGateBrowserLine(t *testing.T) {
	pin := testPin(t)
	b := &gateBrowser{pin: pin, dir: "/h/.local/share/reef/browser/" + pin.Version}
	many := &sandbox.OthersCanWriteError{Paths: []string{b.dir, b.dir + "/a", b.dir + "/b", b.dir + "/c", b.dir + "/d"}}
	for _, c := range []struct {
		what string
		day  int
		err  error
		warn bool
		want []string
		not  string
	}{
		{"works", 59, nil, false, []string{"browser works (Chrome " + pin.Version + ").", "are opened in it"}, "What to do"},
		{"works, but old", 60, nil, true, []string{"works, but it is 60 days old", "stops using it at 90", "update Reef"}, ""},
		{"not installed", 10, gatebrowser.ErrNotInstalled, false, []string{"is not installed", "`reef gate-browser install`. No restart is needed"}, "restart reef"},
		{"not installed, and old", 90, gatebrowser.ErrNotInstalled, false, []string{"has no browser", "update Reef"}, ""},
		{"too old", 90, pin.MayRender(on(pin, 90)()), true, []string{"too old", "90 days ago", "update Reef"}, ""},
		{"the clock", -1, pin.MayRender(on(pin, -1)()), true, []string{"clock is wrong", "set the clock"}, "update"},
		{"changed", 1, errors.New(b.dir + "/x has changed"), true, []string{"x has changed.", "run `reef gate-browser install`"}, ""},
		{"an old naut", 1, errRender{gate.ErrOldNaut}, true, []string{"this naut is too old", "judge screens wrongly. What to do: install a naut, " + gate.NeedsNaut + ", and restart"}, "gate-browser install"},
		{"another version's launcher", 1, fmt.Errorf("sandbox: %w", sandbox.ErrLauncher), true, []string{"another version of Reef", "run `reef gate-browser install` again. No restart"}, "new one"},
		{"others above", 1, fmt.Errorf("sandbox: %w", &sandbox.OthersCanWriteError{Paths: []string{"/h/.local"}}), true, []string{"others can write to /h/.local. What", "run `chmod go-w /h/.local`. No restart"}, "gate-browser install"},
		{"others above, two spaces", 1, &sandbox.OthersCanWriteError{Paths: []string{"/h/my  docs/.local"}}, true, []string{"run `chmod go-w '/h/my  docs/.local'`"}, "gate-browser install"},
		{"others above, an odd name", 1, &sandbox.OthersCanWriteError{Paths: []string{"/h/\x1b[2J\t/.local"}}, true, []string{"/h/[2J/.local", "There is no command here"}, "`chmod"},
		{"others above, not UTF-8", 1, &sandbox.OthersCanWriteError{Paths: []string{"/h/\xff/.local"}}, true, []string{"There is no command here"}, "`chmod"},
		{"an odd name in it", 1, &sandbox.OthersCanWriteError{Paths: []string{b.dir + "/a\x1b[2J"}}, true, []string{b.dir + "/a[2J."}, "chmod"},
		{"an odd name that changed", 1, errors.New(b.dir + "/\x1b[2J\u202e\a has changed"), true, []string{"/[2J has changed"}, ""},
		{"a sandbox that doesn't start", 1, errRender{errors.New("sandbox: bubblewrap: no such file")}, true, []string{"tries again by itself", "report it"}, "gate-browser install"},
		{"others in it", 1, many, true, []string{"others can write to " + b.dir + " and ", "/b and 2 more.", "run `reef gate-browser install`"}, "chmod"},
		{"another user above", 1, &sandbox.AnotherUserError{Path: "/h/.local"}, true, []string{"/h/.local belongs to another user", "find out why"}, "gate-browser install"},
		{"another user in it", 1, &sandbox.AnotherUserError{Path: b.dir + "/x"}, true, []string{"belongs to another user", "gate-browser install"}, ""},
		{"libraries", 1, &sandbox.MissingLibrariesError{Libs: []string{"libnss3.so", "libnssutil3.so", "libasound.so.2"}}, true, []string{"libnss3.so, libnssutil3.so, libasound.so.2", "`sudo apt-get install libnss3 libasound2t64`"}, ""},
		{"a library nobody knows", 1, &sandbox.MissingLibrariesError{Libs: []string{"libnss3.so", "libx.so"}}, true, []string{"libx.so", "install them. No restart"}, "apt-get"},
		{"no namespaces", 1, sandbox.ErrNoNested, true, []string{"user namespaces"}, "gate-browser install"},
		{"anything else", 1, errRender{errors.New("naut\nsays  x")}, true, []string{"naut says x.", "report it"}, "gate-browser install"},
	} {
		b.now = on(pin, c.day)
		l := b.line(nil, c.err)
		if strings.HasPrefix(l, "WARNING: ") != c.warn || strings.Contains(l, "WARNING") != c.warn || strings.ContainsFunc(l, func(r rune) bool { return !unicode.IsPrint(r) }) || strings.Contains(l, "sysctl") {
			t.Errorf("%s: %s", c.what, l)
		}
		for _, w := range c.want {
			if !strings.Contains(l, w) {
				t.Errorf("%s: no %q in: %s", c.what, w, l)
			}
		}
		if c.not != "" && strings.Contains(l, c.not) {
			t.Errorf("%s: %q in: %s", c.what, c.not, l)
		}
	}
	b.now = on(pin, 1)
	l := b.line(errors.New("naut\nsaid\x1b  x"), nil)
	if !strings.HasPrefix(l, "the gate's browser works") || !strings.HasSuffix(l, " opened in it. The first of two tries failed: naut said x.") {
		t.Errorf("a first try that failed: %s", l)
	}
}

// The gate asks before every render, and is told what the clock says then:
// serve runs for months.
func TestTheAgeIsAskedAnew(t *testing.T) {
	pin := testPin(t)
	b := okBrowser(pin, 89)
	may := b.mayRender
	if err := may(); err != nil {
		t.Fatalf("day 89: %v", err)
	}
	b.now = on(pin, 90)
	if err := may(); !errors.Is(err, gatebrowser.ErrTooOld) {
		t.Errorf("day 90, the same serve: %v", err)
	}
}

// okBrowser is a browser on day n, on a machine where nothing is in the way.
func okBrowser(pin gatebrowser.Pin, n int) *gateBrowser {
	return &gateBrowser{pin: pin, now: on(pin, n), copy: func() string { return "" }, free: func() (int64, error) { return 1 << 40, nil },
		whyNot: (*sandbox.Bwrap).WhyNoBrowser}
}

// What is asked before every render beside the age.
func TestMayRender(t *testing.T) {
	need := sandbox.RenderMemory()
	if need < 1<<30 {
		t.Fatalf("a render may take %d bytes", need)
	}
	for _, c := range []struct {
		what   string
		change func(*gateBrowser)
		want   string // in the error, "" for none
		line   string
	}{
		{"all is well", func(*gateBrowser) {}, "", "works"},
		{"just enough memory", func(b *gateBrowser) { b.free = func() (int64, error) { return need, nil } }, "", "works"},
		{"too little", func(b *gateBrowser) { b.free = func() (int64, error) { return need - 1, nil } }, "too little memory free: 2047 MiB, and opening screens can take 2048", "isn't used now: this machine has too little memory"},
		{"nobody can tell", func(b *gateBrowser) { b.free = func() (int64, error) { return 0, errors.New("x") } }, "can't tell how much memory is free: x", "WARNING: the gate's browser isn't used now: can't tell how much memory is free: x. What to do: let the user"},
		{"an old copy", func(b *gateBrowser) { b.copy = func() string { return "differs" } }, "copy of bubblewrap isn't known to be up to date", "WARNING: the gate's browser isn't used: Reef's copy"},
	} {
		b := okBrowser(testPin(t), 1)
		c.change(b)
		err := b.mayRender()
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.what, err)
		}
		if l := b.line(nil, err); !strings.Contains(l, c.line) || strings.Contains(l, installBrowser) || strings.Contains(l, "doesn't work") {
			t.Errorf("%s: %s", c.what, l)
		}
	}
}

// Serve's own look marks what mayRender says as a reason that may be gone at the
// next render, or the gate would keep it for ten minutes. The browser here is a
// folder that passes for an installed one, and nothing of it is started.
func TestALookKeepsNoRefusal(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir) // folders above it aren't looked at
	os.Chmod(dir, 0o755)
	b := okBrowser(testPin(t), 1)
	b.dir, b.zipSum = filepath.Join(dir, "b"), "0"
	b.sandbox = func() *sandbox.Bwrap { return &sandbox.Bwrap{Bwrap: "/no/bwrap", Browser: b.dir} }
	b.log = func(string) {}
	b.forG = &gate.Browser{Runner: b, MayRender: b.mayRender, Now: b.now}
	os.Mkdir(b.dir, 0o755)
	os.WriteFile(filepath.Join(b.dir, sandbox.BrowserLauncher), []byte(sandbox.BrowserLauncherText), 0o755)
	os.WriteFile(filepath.Join(b.dir, "files.sha256"), []byte("zip 0\n"), 0o644)
	for _, p := range []string{b.dir, filepath.Join(b.dir, sandbox.BrowserLauncher), filepath.Join(b.dir, "files.sha256")} {
		os.Chmod(p, 0o755) // whatever the umask
	}
	relist(t, b.dir)
	g := &gate.Gate{Scratch: filepath.Join(dir, "gate"), Browser: b.forG}
	b.lookWith(g)
	b.free = func() (int64, error) { return 0, nil }
	if err := b.forG.LookNow(context.Background()); !errors.Is(err, errNoMemory) || !gate.IsNotNow(err) {
		t.Errorf("little memory: %v, not now: %v", err, gate.IsNotNow(err))
	}
	b.free = func() (int64, error) { return 1 << 40, nil }
	if err := b.forG.LookNow(context.Background()); err == nil || gate.IsNotNow(err) {
		t.Errorf("a browser that doesn't start: %v, not now: %v", err, gate.IsNotNow(err))
	}
	if !g.Idle() {
		t.Error("something is left of a browser that never started")
	}
	// What the search for the reason leaves counts for the gate.
	over := make(chan struct{})
	defer close(over)
	b.whyNot = func(_ *sandbox.Bwrap, _ context.Context, left func(*sandbox.Left)) error {
		left(sandbox.Rest(leftRun{over}))
		return nil
	}
	if err := b.forG.LookNow(context.Background()); err == nil || g.Idle() {
		t.Errorf("%v, idle %v, with a run left", err, g.Idle())
	}
}

// leftRun is a run that is gone when over is closed.
type leftRun struct{ over chan struct{} }

func (leftRun) Wait() (int, error)       { return 0, nil }
func (leftRun) Stop(time.Duration) error { return nil }
func (r leftRun) Gone() bool {
	select {
	case <-r.over:
		return true
	default:
		return false
	}
}

func TestMemAvailable(t *testing.T) {
	for in, want := range map[string]int64{
		"MemTotal: 9 kB\nMemFree: 8 kB\nMemAvailable:   68691608 kB\n": 68691608 << 10,
		"MemAvailable: 0 kB\n":                    0,
		"MemTotal: 9 kB\n":                        -1,
		"MemAvailable: x kB\n":                    -1,
		"MemAvailable: -5 kB\n":                   -1,
		"MemAvailable: 5 MB\n":                    -1,
		"MemAvailable: 99999999999999999999 kB\n": -1,
	} {
		if n, err := memAvailable(in); err != nil != (want < 0) || err == nil && n != want {
			t.Errorf("%q: %d %v", in, n, err)
		}
	}
	if n, err := freeMemory(); err != nil || n < 1<<20 {
		t.Errorf("this machine: %d %v", n, err)
	}
	was := limits
	defer func() { limits = was }()
	var said []string
	var left int64
	var wrong error
	limits = &memoryLimits{left: func() (int64, error) { return left, wrong }, logf: func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) }}
	left = 3
	if n, err := freeMemory(); n != 3 || err != nil {
		t.Errorf("a limit that leaves less: %d, %v", n, err)
	}
	left = math.MaxInt64
	if n, err := freeMemory(); n < 1<<20 || n == left || err != nil {
		t.Errorf("no limit: %d, %v", n, err)
	}
	left, wrong = 0, errors.New("it is torn")
	b := okBrowser(testPin(t), 1)
	b.free = freeMemory
	for range 2 {
		if n, err := freeMemory(); n < 1<<20 || err != nil {
			t.Errorf("a limit that can't be read: %d, %v", n, err)
		}
		if err := b.mayRender(); errors.Is(err, errMemory) {
			t.Errorf("the browser: %v", err)
		}
	}
	if len(said) != 1 || !strings.Contains(said[0], "it is torn") {
		t.Errorf("said: %q", said)
	}
}

// Once a day serve says what has got old since its start.
func TestDaily(t *testing.T) {
	pin := testPin(t)
	fine, old := func() string { return "" }, func() string { return "the copy differs" }
	b := okBrowser(pin, 59)
	b.dir = t.TempDir()
	want := func(what string, b *gateBrowser, warn func() string, parts ...string) {
		t.Helper()
		got := daily(b, warn)
		if len(got) != len(parts) {
			t.Fatalf("%s: %q", what, got)
		}
		for i, p := range parts {
			if !strings.HasPrefix(got[i], "WARNING: ") || !strings.Contains(got[i], p) {
				t.Errorf("%s: no %q in %q", what, p, got[i])
			}
		}
	}
	want("day 59", b, fine)
	b.now = on(pin, 60)
	want("day 60, the same serve", b, fine, "browser is 60 days old, and Reef stops using it at 90")
	want("and an old copy", b, old, "the copy differs", "60 days old")
	b.now = on(pin, 90)
	want("day 90", b, fine, "too old")
	b.dir += "/none"
	want("not installed", b, fine)
	want("no browser for this machine", nil, old, "the copy differs")

	ctx, stop := context.WithCancel(context.Background())
	tick, said, done := make(chan time.Time), make(chan string, 9), make(chan struct{})
	n := 0
	go func() {
		everyDay(ctx, tick, func() []string { n++; return []string{fmt.Sprint(n), "x"} }, func(l string) { said <- l })
		close(done)
	}()
	tick <- time.Time{}
	tick <- time.Time{}
	stop()
	<-done
	close(said)
	var all []string
	for l := range said {
		all = append(all, l)
	}
	if !slices.Equal(all, []string{"1", "x", "2", "x"}) {
		t.Errorf("said %q", all)
	}
}

// The one sandbox with the browser has the memory and task cap, naut and
// nothing else, and the gate's own folder alone.
func TestTheBrowsersSandbox(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b, err := newGateBrowser("/state", "/x/naut")
	if err != nil {
		t.Skip(err) // no browser for this kind of machine
	}
	bw := b.sandbox()
	if !bw.Scope || bw.UnscopedForTests || bw.Browser != b.dir || bw.Bwrap != "" || bw.Helper != "" ||
		!maps.Equal(bw.Tools, map[string]string{"naut": "/x/naut"}) || !slices.Equal(bw.Roots, []string{"/state/gate"}) || !slices.Equal(bw.Refuse, []string{"/state"}) {
		t.Errorf("%+v", bw)
	}
	if g := b.forGate(); g.Runner != sandbox.Runner(b) || g.MayRender == nil || g != b.forGate() {
		t.Errorf("the gate gets %+v", g)
	}
}

// The line for the machine as it is, with the installed browser and the pinned
// naut, and then with one fault after the other.
func TestServesGateBrowserRealNautWithChrome(t *testing.T) {
	naut, shell := os.Getenv("REEF_TEST_NAUT"), os.Getenv("REEF_TEST_SHELL")
	if naut == "" || shell == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run: it needs REEF_TEST_NAUT and REEF_TEST_SHELL")
		}
		t.Skip("REEF_TEST_NAUT or REEF_TEST_SHELL isn't set")
	}
	pin := testPin(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(home, 0o755)
	t.Setenv("HOME", home)
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Mkdir(filepath.Join(state, "gate"), 0o700)
	if naut, err = realPath(naut); err != nil {
		t.Fatal(err)
	}
	// line is what serve logs when it starts now, on the browser's day n.
	var b *gateBrowser
	line := func(n int, change func(*sandbox.Bwrap)) string {
		t.Helper()
		if b, err = newGateBrowser(state, naut); err != nil {
			t.Fatal(err)
		}
		b.now = on(pin, n)
		if mk := b.sandbox; change != nil {
			b.sandbox = func() *sandbox.Bwrap { bw := mk(); change(bw); return bw }
		}
		return b.line(b.check(context.Background(), &gate.Gate{Scratch: filepath.Join(state, "gate"), Browser: b.forGate()}))
	}
	want := func(what, got string, parts ...string) {
		t.Helper()
		t.Log(what+":", got)
		for _, p := range parts {
			if !strings.Contains(got, p) {
				t.Errorf("%s: no %q in: %s", what, p, got)
			}
		}
	}
	want("nothing there", line(1, nil), "is not installed")
	// One serve, through all that follows until it works.
	serve, clock := b, pin.Released.AddDate(0, 0, 1)
	var log []string
	serve.now, serve.log = func() time.Time { return clock }, func(l string) { log = append(log, l) }
	g := &gate.Gate{Scratch: filepath.Join(state, "gate"), Browser: serve.forGate()}
	serve.lookWith(g)
	look := func() error { return serve.forGate().LookNow(context.Background()) }
	if err := look(); !errors.Is(err, gatebrowser.ErrNotInstalled) {
		t.Errorf("one serve, nothing there: %v", err)
	}
	os.MkdirAll(filepath.Dir(b.dir), 0o755)
	if out, err := exec.Command("cp", "-r", "--preserve=mode", "--reflink=auto", shell, b.dir).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v %s", err, out)
	}
	want("installed", line(1, nil), "the gate's browser works")
	// What was wrong when serve started is put right without a restart.
	launch := filepath.Join(serve.dir, sandbox.BrowserLauncher)
	os.Rename(launch, launch+"-away")
	if err := look(); err == nil {
		t.Error("one serve, no launcher: no error")
	}
	os.Rename(launch+"-away", launch)
	for range 2 { // the same line isn't said twice
		if err := look(); err != nil {
			t.Errorf("one serve, repaired: %v", err)
		}
	}
	// A busy machine can spoil a first try. The line then says so, which makes it
	// another line, rightly said: what counts is what each one says before that.
	var verdicts []string
	for i, l := range log {
		if i > 0 && l == log[i-1] {
			t.Errorf("one serve said a line twice: %q", l)
		}
		v, _, _ := strings.Cut(l, " The first of two tries failed: ")
		verdicts = append(verdicts, v)
	}
	verdicts = slices.Compact(verdicts)
	if len(verdicts) != 3 || !strings.Contains(verdicts[0], "is not installed") || !strings.Contains(verdicts[2], "browser works") {
		t.Errorf("one serve said %q", log)
	}
	want("no bubblewrap", line(1, func(bw *sandbox.Bwrap) { bw.Bwrap = "/no/bwrap" }), "/no/bwrap", "tries again by itself")
	want("60 days", line(60, nil), "WARNING: the gate's browser works, but it is 60 days old")
	// Nothing is started then: this bubblewrap doesn't exist, and the line doesn't say so.
	want("90 days", line(90, func(bw *sandbox.Bwrap) { bw.Bwrap = "/no/bwrap" }), "too old", "What to do: update Reef")

	lib := filepath.Join(b.dir, "libEGL.so")
	os.Chmod(lib, 0o666)
	want("a file for everybody", line(1, nil), "others can write to "+lib, "gate-browser install")
	os.Chmod(lib, 0o644)
	f, _ := os.OpenFile(lib, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("x")
	f.Close()
	want("a changed file", line(1, nil), "libEGL.so has changed", "gate-browser install")
	relist(t, b.dir)

	wrap := filepath.Join(t.TempDir(), "bwrap")
	os.WriteFile(wrap, []byte("#!/bin/sh\nexec bwrap --disable-userns \"$@\"\n"), 0o755)
	want("no namespaces", line(1, func(bw *sandbox.Bwrap) { bw.Bwrap = wrap }), "user namespaces", "The first of two tries failed: naut says")

	// A list that fits the change: only the render can notice these.
	chrome := filepath.Join(b.dir, "chrome-headless-shell")
	bin, err := os.ReadFile(chrome)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(chrome, []byte(strings.Replace(string(bin), "\x00libnss3.so\x00", "\x00libnss0.so\x00", 1)), 0o755)
	relist(t, b.dir)
	want("a missing library", line(1, nil), "libnss0.so", "install them", "The first of two tries failed: naut says")

	os.WriteFile(chrome, bin, 0o755)
	os.Mkdir(filepath.Join(b.dir, "r"), 0o755)
	ents, _ := os.ReadDir(b.dir)
	for _, e := range ents {
		if n := e.Name(); n != "r" && n != sandbox.BrowserLauncher && n != "files.sha256" {
			os.Rename(filepath.Join(b.dir, n), filepath.Join(b.dir, "r", n))
		}
	}
	os.WriteFile(chrome, []byte("#!/bin/sh\nexec "+sandbox.BrowserDir+"/r/chrome-headless-shell --no-sandbox \"$@\"\n"), 0o755)
	relist(t, b.dir)
	want("Chrome without its sandbox", line(1, nil), "WARNING", "doesn't have its own sandbox", "renderer has")
	want("that, where it couldn't have one", line(1, func(bw *sandbox.Bwrap) { bw.Bwrap = wrap }), "doesn't have its own sandbox", "renderer has")
}

// relist writes the folder's list anew, as someone could who can write there.
func relist(t *testing.T, dir string) {
	t.Helper()
	list := filepath.Join(dir, "files.sha256")
	old, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(string(old), "\n")
	out := first + "\n"
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || p == list {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out += fmt.Sprintf("%x  %s\n", sha256.Sum256(b), rel)
		return err
	})
	if err := os.WriteFile(list, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The command for Ubuntu knows every library that the pinned browser asks for,
// but for libc's own, which every machine has.
func TestLibPackagesWithChrome(t *testing.T) {
	shell := os.Getenv("REEF_TEST_SHELL")
	if shell == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run: it needs REEF_TEST_SHELL")
		}
		t.Skip("REEF_TEST_SHELL isn't set")
	}
	f, err := elf.Open(filepath.Join(shell, "chrome-headless-shell"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	libs, err := f.ImportedLibraries()
	if err != nil || len(libs) < 10 {
		t.Fatalf("%v %v", libs, err)
	}
	for _, l := range libs {
		switch l {
		case "libc.so.6", "libm.so.6", "libdl.so.2", "libpthread.so.0", "libgcc_s.so.1", "ld-linux-x86-64.so.2", "ld-linux-aarch64.so.1":
			continue
		}
		if libPackages[l] == "" {
			t.Errorf("no package for %s", l)
		}
	}
}
