package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/joyautomation/reef/internal/gate"
	"github.com/joyautomation/reef/internal/gatebrowser"
	"github.com/joyautomation/reef/internal/sandbox"
)

// gateBrowser is the browser of serve's gate: which one, where it is, and the
// one sandbox that has it.
type gateBrowser struct {
	pin    gatebrowser.Pin
	zipSum string // of this machine's zip
	dir    string
	// sandbox makes the one sandbox that has the browser. A Bwrap keeps what it
	// found at its first start, also that there was no browser, so each check
	// makes a new one: bw, which the gate then uses.
	sandbox func() *sandbox.Bwrap
	bw      atomic.Pointer[sandbox.Bwrap]
	// whyNot is Bwrap.WhyNoBrowser, but in a test.
	whyNot func(*sandbox.Bwrap, context.Context, func(*sandbox.Left)) error
	now    func() time.Time      // time.Now, but in tests
	copy   func() string         // sandbox.CopyWarning
	free   func() (int64, error) // freeMemory
	log    func(line string)     // to serve's log
	said   string                // the last line about the browser
	forG   *gate.Browser
}

var _ sandbox.Runner = (*gateBrowser)(nil)

// Start implements sandbox.Runner for the gate.
func (b *gateBrowser) Start(ctx context.Context, spec sandbox.Spec) (sandbox.Handle, error) {
	return b.bw.Load().Start(ctx, spec)
}

// newGateBrowser looks at nothing on the disk yet: check does. The error is why
// there can be no browser here at all.
func newGateBrowser(state, naut string) (*gateBrowser, error) {
	pin, err := gatebrowser.Pinned()
	if err != nil {
		return nil, err
	}
	dl, ok := pin.Platforms[gatebrowser.Platform()]
	if !ok {
		return nil, errors.New("there is none for this kind of machine")
	}
	root, err := gatebrowser.DefaultRoot()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, pin.Version)
	// The gate's other sandbox, the twins' and the runners' never have it.
	var b *gateBrowser
	bw := func() *sandbox.Bwrap {
		return &sandbox.Bwrap{Tools: map[string]string{"naut": naut}, Roots: []string{filepath.Join(state, "gate")},
			Refuse: []string{state}, Scope: true, Browser: dir,
			Logf: func(f string, a ...any) { b.log(fmt.Sprintf(f, a...)) }}
	}
	b = &gateBrowser{pin: pin, zipSum: dl.SHA256, dir: dir, sandbox: bw, now: time.Now, copy: sandbox.CopyWarning, free: freeMemory, whyNot: (*sandbox.Bwrap).WhyNoBrowser,
		log: func(l string) { fmt.Fprintln(os.Stderr, "reef serve:", l) }}
	b.bw.Store(bw())
	b.forG = &gate.Browser{Runner: b, MayRender: b.mayRender, Now: func() time.Time { return b.now() }}
	return b, nil
}

// forGate is what the gate gets, the same at every call.
func (b *gateBrowser) forGate() *gate.Browser { return b.forG }

// lookWith makes g's browser one that can be looked at. Before g runs.
func (b *gateBrowser) lookWith(g *gate.Gate) {
	b.forG.Look = func(ctx context.Context) error {
		first, err := b.check(ctx, g)
		if ctx.Err() == nil {
			if l := b.line(first, err); l != b.said {
				b.said = l
				b.log(l)
			}
		}
		return err
	}
}

var (
	errOldCopy  = errors.New("Reef's copy of bubblewrap isn't known to be up to date")
	errNoMemory = errors.New("this machine has too little memory free")
	errMemory   = errors.New("can't tell how much memory is free")
)

// mayRender is asked before every render: what can change while the browser
// stays as it is.
func (b *gateBrowser) mayRender() error {
	if err := b.pin.MayRender(b.now()); err != nil {
		return err
	}
	if b.copy() != "" {
		return errOldCopy
	}
	// The cap on a render's memory keeps nothing free for the running units.
	need := sandbox.RenderMemory()
	switch free, err := b.free(); {
	case err != nil:
		return fmt.Errorf("%w: %w", errMemory, err)
	case free < need:
		return fmt.Errorf("%w: %d MiB, and opening screens can take %d", errNoMemory, free>>20, need>>20)
	}
	return nil
}

// limits is what freeMemory asks for the limits around the sandboxes.
var limits = &memoryLimits{left: sandbox.MemoryLeft, logf: log.Printf}

type memoryLimits struct {
	left func() (int64, error)
	logf func(string, ...any)
	said sync.Once
}

// atMost is free, or less when a limit leaves less. One that can't be read doesn't count, and the log says so once.
func (l *memoryLimits) atMost(free int64) int64 {
	n, err := l.left()
	if err != nil {
		l.said.Do(func() {
			l.logf("reef serve: a memory limit around the twins and the gate's browser can't be read, so only the machine's free memory counts: %v. This is said once", err)
		})
		return free
	}
	return min(free, n)
}

// freeMemory is what the kernel says can be used without swapping, or less when a limit around the sandboxes leaves less.
func freeMemory() (int64, error) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	free, err := memAvailable(string(b))
	if err != nil {
		return 0, err
	}
	return limits.atMost(free), nil
}

func memAvailable(meminfo string) (int64, error) {
	for l := range strings.Lines(meminfo) {
		if f := strings.Fields(l); len(f) == 3 && f[0] == "MemAvailable:" && f[2] == "kB" {
			n, err := strconv.ParseInt(f[1], 10, 53)
			if err != nil || n < 0 {
				break
			}
			return n << 10, nil
		}
	}
	return 0, errors.New("/proc/meminfo has no MemAvailable that can be read")
}

// check looks at the installed files, at what mayRender says and at one real
// render. first is what was wrong with the first of two tries. It takes some
// seconds.
func (b *gateBrowser) check(ctx context.Context, g *gate.Gate) (first, err error) {
	bw := b.sandbox()
	b.bw.Store(bw)
	err = gatebrowser.Check(b.dir, b.zipSum)
	if err == nil {
		err = gate.NotNow(b.mayRender())
	}
	if err == nil {
		if first, err = g.CheckBrowser(ctx); err != nil && ctx.Err() == nil && !gate.IsNotNow(err) {
			// Only a reason that it knows says more than the render did.
			// A wall that is missing is told before any of them.
			var libs *sandbox.MissingLibrariesError
			var walls *sandbox.WallsError
			var why error
			if !errors.As(err, &walls) || len(walls.Wrong) == 0 {
				why = b.whyNot(bw, ctx, func(l *sandbox.Left) { g.Keep(l, "why the browser doesn't start") })
			}
			if errors.As(why, &libs) || errors.Is(why, sandbox.ErrNoNested) {
				err = why
			} else {
				err = errRender{err}
			}
		}
	}
	return first, err
}

const (
	installBrowser = "reef gate-browser install"
	thenRestart    = ", and restart reef serve." // only for a new Reef or naut
	thenLook       = ". No restart is needed: the gate looks again before it opens screens, 10 minutes after its last look at the earliest."
)

// line is one line without control characters: naut, Chrome and the names of
// files have a part in it. first is what was wrong with the first of two tries.
func (b *gateBrowser) line(first, err error) string {
	l := b.verdict(err)
	if first != nil {
		l += " The first of two tries failed: " + oneLine(first.Error()) + "."
	}
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, l)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// verdict says that the browser works or, when err isn't nil, that it doesn't,
// why, and what to do about it.
func (b *gateBrowser) verdict(err error) string {
	name, old := "Chrome "+b.pin.Version, b.pin.MayRender(b.now())
	if err == nil {
		if d := b.pin.Days(b.now()); d >= gatebrowser.WarnDays {
			return "WARNING: the gate's browser works, but it is " + getsOld(d)
		}
		return "the gate's browser works (" + name + "). The screens of a unit that a request changes are opened in it."
	}
	if errors.Is(err, gatebrowser.ErrNotInstalled) {
		if errors.Is(old, gatebrowser.ErrTooOld) {
			return "the gate has no browser, and the one that this Reef installs is too old by now. To give it one, update Reef, run `" + installBrowser + "`" + thenRestart
		}
		return "the gate has no browser: " + name + " is not installed. To install it, run `" + installBrowser + "`" + thenLook
	}
	why, do := oneLine(err.Error()), ""
	var open *sandbox.OthersCanWriteError
	var owner *sandbox.AnotherUserError
	var libs *sandbox.MissingLibrariesError
	above := func(p string) bool { return p != b.dir && !strings.HasPrefix(p, b.dir+"/") }
	switch {
	case errors.Is(err, errOldCopy): // serve has a line of its own about that, with what to do
		return "WARNING: the gate's browser isn't used: " + why + "."
	case errors.Is(err, errNoMemory):
		return "WARNING: the gate's browser isn't used now: " + why + ". What to do: give this machine more memory, or run less on it."
	case errors.Is(err, errMemory):
		return "WARNING: the gate's browser isn't used now: " + why + ". What to do: let the user that runs reef serve read /proc/meminfo, which must have a line MemAvailable."
	case errors.Is(err, gatebrowser.ErrTooOld):
		do = "update Reef, run `" + installBrowser + "`" + thenRestart
	case errors.Is(err, gatebrowser.ErrClock):
		do = "set the clock" + thenLook
	case errors.As(err, &libs):
		do = "install them" + debianPackages(libs.Libs) + thenLook
	case errors.Is(err, sandbox.ErrNoNested):
		if do = sandbox.NestedSetup(); do != "" {
			do += thenLook
		} else {
			do = "ask whoever runs this machine: something on it, or the container that Reef is in, forbids them."
		}
	case errors.Is(err, gate.ErrOldNaut):
		do = "install a naut, " + gate.NeedsNaut + thenRestart
	case errors.Is(err, sandbox.ErrLauncher):
		do = "run `" + installBrowser + "` again" + thenLook
	case errors.As(err, &open) && above(open.Paths[0]):
		// The command isn't put on one line like the rest: that would change a
		// path with two spaces in it.
		why = "others can write to " + strings.Join(open.Paths, " and ")
		if do = open.Command(); do != "" {
			do = "run `" + do + "`" + thenLook
		} else {
			do = "take that away with chmod go-w. There is no command here, because the name has characters in it that can't be shown."
		}
	case errors.As(err, &open):
		// Whoever could write there may have changed the files and their list too.
		why = "others can write to " + strings.Join(open.Paths[:min(3, len(open.Paths))], " and ")
		if n := len(open.Paths) - 3; n > 0 {
			why += fmt.Sprintf(" and %d more", n)
		}
		do = "run `" + installBrowser + "`, which puts a new one there" + thenLook
	case errors.As(err, &owner) && above(owner.Path):
		do = "find out why. Everything from the home folder down to " + filepath.Dir(b.dir) + " must belong to the user that runs Reef, or to root."
	case errors.Is(err, errRender{}):
		do = "nothing now, the gate tries again by itself. If requests still say tomorrow that no screens were opened, report it: it is a fault in Reef or in this machine."
	default:
		do = "run `" + installBrowser + "`, which puts a new one there" + thenLook
	}
	return "WARNING: the gate's browser doesn't work: " + why + ". What to do: " + do
}

func getsOld(days int) string {
	return fmt.Sprintf("%d days old, and Reef stops using it at %d. What to do: update Reef, run `%s`%s", days, gatebrowser.StopDays, installBrowser, thenRestart)
}

// daily is what serve says once a day, since it runs for months: that the copy of
// bubblewrap or the browser has got old meanwhile. It starts nothing. b is nil
// when there can be no browser.
func daily(b *gateBrowser, copyWarning func() string) (lines []string) {
	if w := copyWarning(); w != "" {
		lines = append(lines, "WARNING: "+w)
	}
	if b == nil {
		return lines
	}
	if _, err := os.Lstat(b.dir); err != nil {
		return lines // not installed: said at the start, and no fault
	}
	if err := b.pin.MayRender(b.now()); err != nil {
		lines = append(lines, b.line(nil, err))
	} else if d := b.pin.Days(b.now()); d >= gatebrowser.WarnDays {
		lines = append(lines, "WARNING: the gate's browser is "+getsOld(d))
	}
	return lines
}

// everyDay logs daily's lines at each tick until ctx ends.
func everyDay(ctx context.Context, tick <-chan time.Time, lines func() []string, log func(string)) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			for _, l := range lines() {
				log(l)
			}
		}
	}
}

// errRender marks a render that failed though the installed files are right.
type errRender struct{ error }

func (e errRender) Unwrap() error { return e.error }

func (errRender) Is(target error) bool { _, ok := target.(errRender); return ok }

// libPackages are the packages of Ubuntu 24.04 with the libraries that the
// browser needs and a small server may lack.
var libPackages = map[string]string{
	"libglib-2.0.so.0": "libglib2.0-0t64", "libgobject-2.0.so.0": "libglib2.0-0t64", "libgio-2.0.so.0": "libglib2.0-0t64",
	"libnspr4.so": "libnspr4", "libnss3.so": "libnss3", "libnssutil3.so": "libnss3",
	"libatk-1.0.so.0": "libatk1.0-0t64", "libatk-bridge-2.0.so.0": "libatk-bridge2.0-0t64", "libatspi.so.0": "libatspi2.0-0t64",
	"libdbus-1.so.3": "libdbus-1-3", "libX11.so.6": "libx11-6", "libXcomposite.so.1": "libxcomposite1", "libXdamage.so.1": "libxdamage1",
	"libXext.so.6": "libxext6", "libXfixes.so.3": "libxfixes3", "libXrandr.so.2": "libxrandr2", "libgbm.so.1": "libgbm1",
	"libexpat.so.1": "libexpat1", "libxcb.so.1": "libxcb1", "libxkbcommon.so.0": "libxkbcommon0", "libudev.so.1": "libudev1",
	"libasound.so.2": "libasound2t64",
}

// debianPackages is the command for Ubuntu 24.04, "" when a library isn't on the
// list.
func debianPackages(libs []string) string {
	var pkgs []string
	for _, l := range libs {
		p := libPackages[l]
		if p == "" {
			return ""
		}
		if !slices.Contains(pkgs, p) {
			pkgs = append(pkgs, p)
		}
	}
	return " (on Ubuntu 24.04: `sudo apt-get install " + strings.Join(pkgs, " ") + "`)"
}

// checkGateBrowser looks at the browser, which logs the line. b is nil when there
// can be no browser, for the reason why.
func checkGateBrowser(ctx context.Context, b *gateBrowser, why error) {
	if b == nil {
		fmt.Fprintln(os.Stderr, "reef serve: the gate has no browser: "+why.Error()+".")
		return
	}
	b.forG.LookNow(ctx) // the gate keeps the answer
}
