package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// What can be said about a browser only by starting it: whether Chrome has put
// its own walls up inside ours, and why it doesn't start. All of it runs in the
// Render profile, through the helper.

// The helper's modes for this.
const (
	watchArg       = "--watch-render"
	nestedArg      = "--nested-check"
	nestedChildArg = "--nested-child"
)

// chromeWalls is every kind of process that Chrome runs, and the walls each has.
// naut's own are the outer ones. A kind or a wall that isn't here is a fault:
// that is what notices a Chrome that runs without its sandbox.
var chromeWalls = map[string]string{
	"browser":                      wallsSame + " filters=+0" + wallsRest,
	"network.mojom.NetworkService": wallsSame + " filters=+0" + wallsRest,
	"gpu-process":                  wallsSame + " filters=+1" + wallsRest,
	"broker":                       wallsSame + " filters=+1" + wallsRest,
	"zygote-unsandboxed":           wallsSame + " filters=+0" + wallsRest,  // starts the GPU process
	"zygote":                       wallsApart + " filters=+0" + wallsRest, // starts the renderers
	"renderer":                     wallsApart + " filters=+1" + wallsRest,
}

const (
	wallsSame  = "user=naut's pid=naut's net=naut's root=naut's"
	wallsApart = "user=own pid=own net=own root=empty"
	wallsRest  = " nnp=1 caps=none"
	// There are two zygotes: the first process of the renderers' namespace, and
	// the one that starts them, which keeps CAP_SYS_ADMIN there to give each a
	// PID namespace of its own.
	wallsZygoteAdmin = wallsApart + " filters=+0 nnp=1 caps=200000"
)

const kindLine = "kind="

// WatchRender is the command for a Render sandbox that runs argv and looks at
// Chrome's processes meanwhile. ReadWalls reads what it prints.
func WatchRender(argv ...string) []string { return append([]string{helperPath, watchArg}, argv...) }

// ReadWalls takes the output of WatchRender apart: what the command itself
// printed, and an error unless every kind of process that Chrome runs was seen,
// with the walls it must have. The lines come from inside the sandbox, so they
// say something only about a page that is known to be harmless.
func ReadWalls(out string) (said string, err error) {
	at := strings.Index("\n"+out, "\n"+kindLine)
	if at < 0 {
		return out, errors.New("no process of Chrome was seen")
	}
	said = out[:at]
	var bad []string
	seen := map[string]bool{}
	for l := range strings.Lines(out[at:]) {
		l, ok := strings.CutPrefix(strings.TrimSpace(l), kindLine)
		if !ok {
			continue
		}
		kind, walls, _ := strings.Cut(l, " ")
		walls, _, _ = strings.Cut(walls, " oom=")
		seen[kind] = true
		switch want := chromeWalls[kind]; {
		case want == "":
			bad = append(bad, fmt.Sprintf("a kind of process that Cuttle doesn't know: %.200q", l))
		case walls != want && !(kind == "zygote" && walls == wallsZygoteAdmin):
			bad = append(bad, fmt.Sprintf("%s has %.200q and must have %q", kind, walls, want))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(chromeWalls)) {
		if !seen[k] {
			bad = append(bad, "no "+k+" process was seen")
		}
	}
	if bad != nil {
		return said, errors.New(strings.Join(bad, "; "))
	}
	return said, nil
}

// watchRender runs a command and, while it runs, looks at every process that
// Chrome starts. At the end it prints a line for each kind, as the process was
// when last seen: Chrome puts its walls up after a process has started. One
// that lived for less than half a second is left out. onPage is called once,
// when a page is open.
//
// It reads /proc: of every process there the command line, and of Chrome's own
// also the namespaces, the root, the oom_score_adj and the status. In a render
// /proc has the processes of that render and no other.
func watchRender(argv []string, onPage func()) int {
	self, _ := procOf("self")
	type seen struct {
		first time.Time
		procInfo
	}
	const settled = 500 * time.Millisecond
	procs := map[string]*seen{}
	c := exec.Command(argv[0], argv[1:]...)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	if err := c.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 125
	}
	done := make(chan struct{})
	go func() { c.Wait(); close(done) }()
	for {
		ents, _ := os.ReadDir("/proc")
		for _, e := range ents {
			if _, err := strconv.Atoi(e.Name()); err != nil {
				continue
			}
			p, ok := procOf(e.Name())
			if !ok {
				continue
			}
			s := procs[e.Name()]
			if s == nil || s.kind != p.kind { // the zygote's children start as zygotes
				s = &seen{first: time.Now()}
				procs[e.Name()] = s
			}
			s.procInfo = p
			if p.kind == "renderer" && onPage != nil && time.Since(s.first) > settled {
				onPage()
				onPage = nil
			}
		}
		select {
		case <-done:
			lines := map[string]bool{}
			for _, p := range procs {
				if time.Since(p.first) < settled {
					continue
				}
				lines[fmt.Sprintf(kindLine+"%s user=%s pid=%s net=%s root=%s filters=%+d nnp=%s caps=%s oom=%s", p.kind, rel(p.user, self.user), rel(p.pid, self.pid),
					rel(p.net, self.net), p.root, p.filters-self.filters, p.nnp, p.caps, p.oom)] = true
			}
			fmt.Println()
			for _, l := range slices.Sorted(maps.Keys(lines)) {
				fmt.Println(l)
			}
			return c.ProcessState.ExitCode()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func rel(a, b string) string {
	if a == b {
		return "naut's"
	}
	if a == "" {
		return "?"
	}
	return "own"
}

type procInfo struct {
	kind                 string
	user, pid, net, root string
	nnp, oom, caps       string
	filters              int
}

// procOf reads what a process is and has. ok is false for one that isn't
// Chrome's, and for one that ended or became another kind on the way: what was
// read then is of no process.
func procOf(id string) (p procInfo, ok bool) {
	dir := "/proc/" + id
	if p.kind = kindOf(dir); p.kind == "" && id != "self" {
		return p, false
	}
	ns := func(n string) string { l, _ := os.Readlink(dir + "/ns/" + n); return l }
	p.user, p.pid, p.net = ns("user"), ns("pid"), ns("net")
	p.root = "?"
	if ents, err := os.ReadDir(dir + "/root/"); err == nil && len(ents) > 0 {
		p.root = "naut's"
	} else if l, _ := os.Readlink(dir + "/root"); err == nil || errors.Is(err, unix.ESRCH) && strings.HasSuffix(l, "/fdinfo") {
		// Chrome's chroot is the folder of a process that has ended.
		p.root = "empty"
	}
	oom, _ := os.ReadFile(dir + "/oom_score_adj")
	p.oom = strings.TrimSpace(string(oom))
	st, _ := os.ReadFile(dir + "/status")
	for l := range strings.SplitSeq(string(st), "\n") {
		k, v, _ := strings.Cut(l, ":")
		v = strings.TrimSpace(v)
		switch k {
		case "Seccomp_filters":
			p.filters, _ = strconv.Atoi(v)
		case "NoNewPrivs":
			p.nnp = v
		case "CapEff":
			if p.caps = strings.TrimLeft(v, "0"); p.caps == "" {
				p.caps = "none"
			}
		}
	}
	return p, id == "self" || kindOf(dir) == p.kind
}

// kindOf is the kind of a process of Chrome's, from its command line; "" for
// any other process, and for one that has ended.
func kindOf(dir string) (kind string) {
	cl, _ := os.ReadFile(dir + "/cmdline")
	args := strings.FieldsFunc(string(cl), func(r rune) bool { return r == 0 || r == ' ' })
	if len(args) == 0 || !strings.HasSuffix(args[0], "chrome-headless-shell") {
		return ""
	}
	kind = "browser"
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "--type="); ok {
			kind = v
		}
	}
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "--utility-sub-type="); ok {
			kind = v
		}
		if a == "--no-zygote-sandbox" {
			kind += "-unsandboxed"
		}
	}
	return kind
}

// nestedCheck tries what Chrome's sandbox is made of: a process in user, PID and
// network namespaces of its own that may chroot there. Ubuntu's limit lets the
// namespace be made and takes the rights in it away.
func nestedCheck() int {
	c := exec.Command("/proc/self/exe", nestedChildArg)
	c.Args[0] = HelperName
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	c.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWNET,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}}
	if err := c.Run(); err != nil {
		fmt.Println(nestedNo, err)
		return 1
	}
	return 0
}

func nestedChild() int {
	if err := unix.Chroot("/tmp"); err != nil {
		fmt.Println("chroot:", err)
		return 1
	}
	fmt.Println(nestedOK)
	return 0
}

const (
	nestedOK = "nested: ok"
	nestedNo = "nested: no:"
)

// MissingLibrariesError names the libraries of the system that the browser needs
// and doesn't find.
type MissingLibrariesError struct{ Libs []string }

func (e *MissingLibrariesError) Error() string {
	return "this machine lacks libraries that it needs: " + strings.Join(e.Libs, ", ")
}

// ErrNoNested: a process in the sandbox can't make a sandbox of its own.
var ErrNoNested = errors.New("this machine doesn't let a program in Cuttle's sandbox make user namespaces, which Chrome's own sandbox needs")

// WhyNoBrowser looks for the reason that the browser doesn't start: a
// MissingLibrariesError, ErrNoNested, or nil when it is neither.
func (b *Bwrap) WhyNoBrowser(ctx context.Context) error {
	try := func(argv ...string) (string, error) {
		var out strings.Builder
		h, err := b.Start(ctx, Spec{Profile: Render, Argv: argv, Stdout: &out})
		if err != nil {
			return "", err
		}
		_, err = h.Wait()
		return out.String(), err
	}
	// The loader lists what the program needs and doesn't start it.
	out, err := try("/usr/bin/env", "LD_TRACE_LOADED_OBJECTS=1", BrowserDir+"/chrome-headless-shell")
	if err != nil {
		return err
	}
	if libs := missingLibs(out); libs != nil {
		return &MissingLibrariesError{Libs: libs}
	}
	out, err = try(helperPath, nestedArg)
	if err != nil {
		return err
	}
	if strings.Contains(out, nestedNo) {
		return ErrNoNested
	}
	return nil
}

func missingLibs(out string) (libs []string) {
	for l := range strings.Lines(out) {
		if lib, ok := strings.CutSuffix(strings.TrimSpace(l), " => not found"); ok && !slices.Contains(libs, lib) {
			libs = append(libs, lib)
		}
	}
	return libs
}

// NestedSetup is what to do about ErrNoNested, "" when Cuttle can't tell. Only
// Ubuntu's own limit has a setup, and only while Cuttle's copy of bubblewrap
// isn't in use.
func NestedSetup() string {
	if _, err := os.Lstat(CopyPath); err == nil || !limitOn(limitFile) {
		return ""
	}
	return setupSteps()
}
