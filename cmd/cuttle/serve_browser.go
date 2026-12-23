package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/joyautomation/cuttle/internal/gate"
	"github.com/joyautomation/cuttle/internal/gatebrowser"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// gateBrowser is the browser of serve's gate: which one, where it is, and the
// one sandbox that has it.
type gateBrowser struct {
	pin    gatebrowser.Pin
	zipSum string // of this machine's zip
	dir    string
	bw     *sandbox.Bwrap
	now    func() time.Time // time.Now, but in tests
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
	bw := &sandbox.Bwrap{Tools: map[string]string{"naut": naut}, Roots: []string{filepath.Join(state, "gate")},
		Refuse: []string{state}, Scope: true, Browser: dir}
	return &gateBrowser{pin: pin, zipSum: dl.SHA256, dir: dir, bw: bw, now: time.Now}, nil
}

// forGate is what the gate gets.
func (b *gateBrowser) forGate() *gate.Browser {
	return &gate.Browser{Runner: b.bw, MayRender: func() error { return b.pin.MayRender(b.now()) }}
}

// check looks at the installed files, the browser's age and one real render, and
// returns the one line for serve's log. It takes some seconds.
func (b *gateBrowser) check(ctx context.Context, g *gate.Gate) string {
	var first error
	err := gatebrowser.Check(b.dir, b.zipSum)
	if err == nil {
		err = b.pin.MayRender(b.now())
	}
	if err == nil {
		if first, err = g.CheckBrowser(ctx); err != nil && ctx.Err() == nil {
			// Only a reason that it knows says more than the render did.
			// A wall that is missing is told before any of them.
			var libs *sandbox.MissingLibrariesError
			var walls *sandbox.WallsError
			var why error
			if !errors.As(err, &walls) || len(walls.Wrong) == 0 {
				why = b.bw.WhyNoBrowser(ctx)
			}
			if errors.As(why, &libs) || errors.Is(why, sandbox.ErrNoNested) {
				err = why
			} else {
				err = errRender{err}
			}
		}
	}
	return b.line(first, err)
}

const (
	installBrowser = "cuttle gate-browser install"
	thenRestart    = ", and restart cuttle serve."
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
			return fmt.Sprintf("WARNING: the gate's browser works, but it is %d days old, and Cuttle stops using it at %d. What to do: update Cuttle, run `%s`%s", d, gatebrowser.StopDays, installBrowser, thenRestart)
		}
		return "the gate's browser works (" + name + ")."
	}
	if errors.Is(err, gatebrowser.ErrNotInstalled) {
		if errors.Is(old, gatebrowser.ErrTooOld) {
			return "the gate has no browser, and the one that this Cuttle installs is too old by now. To give it one, update Cuttle, run `" + installBrowser + "`" + thenRestart
		}
		return "the gate has no browser: " + name + " is not installed. To install it, run `" + installBrowser + "`" + thenRestart
	}
	why, do := oneLine(err.Error()), ""
	var open *sandbox.OthersCanWriteError
	var owner *sandbox.AnotherUserError
	var libs *sandbox.MissingLibrariesError
	above := func(p string) bool { return p != b.dir && !strings.HasPrefix(p, b.dir+"/") }
	switch {
	case errors.Is(err, gatebrowser.ErrTooOld):
		do = "update Cuttle, run `" + installBrowser + "`" + thenRestart
	case errors.Is(err, gatebrowser.ErrClock):
		do = "set the clock" + thenRestart
	case errors.As(err, &libs):
		do = "install them" + debianPackages(libs.Libs) + thenRestart
	case errors.Is(err, sandbox.ErrNoNested):
		if do = sandbox.NestedSetup(); do != "" {
			do += thenRestart
		} else {
			do = "ask whoever runs this machine: something on it, or the container that Cuttle is in, forbids them."
		}
	case errors.Is(err, gate.ErrOldNaut):
		do = "install a naut, " + gate.NeedsNaut + thenRestart
	case errors.Is(err, sandbox.ErrLauncher):
		do = "run `" + installBrowser + "` again" + thenRestart
	case errors.As(err, &open) && above(open.Paths[0]):
		// The command isn't put on one line like the rest: that would change a
		// path with two spaces in it.
		why = "others can write to " + strings.Join(open.Paths, " and ")
		if do = open.Command(); do != "" {
			do = "run `" + do + "`" + thenRestart
		} else {
			do = "take that away with chmod go-w. There is no command here, because the name has characters in it that can't be shown."
		}
	case errors.As(err, &open):
		// Whoever could write there may have changed the files and their list too.
		why = "others can write to " + strings.Join(open.Paths[:min(3, len(open.Paths))], " and ")
		if n := len(open.Paths) - 3; n > 0 {
			why += fmt.Sprintf(" and %d more", n)
		}
		do = "run `" + installBrowser + "`, which puts a new one there" + thenRestart
	case errors.As(err, &owner) && above(owner.Path):
		do = "find out why. Everything from the home folder down to " + filepath.Dir(b.dir) + " must belong to the user that runs Cuttle, or to root."
	case errors.Is(err, errRender{}):
		do = "restart cuttle serve to try again. If this line comes back, report it: it is a fault in Cuttle or in this machine."
	default:
		do = "run `" + installBrowser + "`, which puts a new one there" + thenRestart
	}
	return "WARNING: the gate's browser doesn't work: " + why + ". What to do: " + do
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

// checkGateBrowser logs the line. b is nil when there can be no browser, for the
// reason why.
func checkGateBrowser(ctx context.Context, b *gateBrowser, why error, g *gate.Gate) {
	line := ""
	if b == nil {
		line = "the gate has no browser: " + why.Error() + "."
	} else {
		line = b.check(ctx, g)
	}
	if ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "cuttle serve:", line)
	}
}
