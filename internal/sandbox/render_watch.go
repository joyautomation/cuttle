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
	// At its start the browser forks itself into a user namespace, only to see
	// whether that works. The fork is gone after about 1 ms and lacks nothing that
	// the browser has: its rights are rights in that namespace alone. It is no
	// fault, and it isn't the browser. One that stays is a fault.
	wallsForkTest = "user=own pid=naut's net=naut's root=naut's filters=+0 nnp=1 caps="
	// The first zygote gets its empty root from a child that calls chroot for both
	// and ends, after about 0.1 ms. It has the zygote's command line, the root of
	// before and all rights in the zygote's namespace. The zygote waits for it, so
	// nothing of a page is there yet. It is no fault, and it isn't the zygote. One
	// that stays is a fault.
	wallsChrootHelper = "user=own pid=own net=own root=naut's filters=+0 nnp=1 caps="
)

const (
	kindLine = "kind="
	// Chrome runs one GPU process. More, one after the other, mean that the first
	// ones ended, and such a one can have been without its filter for longer than
	// it was looked at. So each has a line of its own.
	gpuKind = "gpu-process"
)

// briefly ends the line of a process that was gone less than briefTime after it was
// first seen: from the first look with it to the first look without it. So a watcher
// that is held up while the process is there makes its life longer, not shorter. What
// went by before the first look doesn't count: nobody saw it.
const (
	briefly   = " briefly"
	briefTime = 200 * time.Millisecond
)

// WatchRender is the command for a Render sandbox that runs argv and looks at
// Chrome's processes meanwhile. ReadWalls reads what it prints.
func WatchRender(argv ...string) []string { return append([]string{helperPath, watchArg}, argv...) }

// WallsError says what is wrong with Chrome's own walls. Wrong is what was seen
// of a process that lacks one, or of a kind that nobody knows: a fact. Missing
// are the kinds that weren't seen, which a run that was cut short explains too.
type WallsError struct{ Wrong, Missing []string }

func (e *WallsError) Error() string {
	if len(e.Wrong) == 0 && len(e.Missing) == len(chromeWalls) {
		return "no process of Chrome was seen"
	}
	all := slices.Clone(e.Wrong)
	for _, k := range e.Missing {
		all = append(all, "no "+k+" process was seen")
	}
	return strings.Join(all, "; ")
}

// ReadWalls takes the output of WatchRender apart: what the command itself
// printed, and a WallsError unless every kind of process that Chrome runs was
// seen, with the walls it must have, and one GPU process only. The lines come from inside the sandbox, so
// they say something only about a page that is known to be harmless: they are
// never read for a unit's.
func ReadWalls(out string) (said string, err error) {
	said, lines := out, ""
	if at := strings.Index("\n"+out, "\n"+kindLine); at >= 0 {
		said, lines = out[:at], out[at:]
	}
	var bad WallsError
	seen := map[string]int{}
	for l := range strings.Lines(lines) {
		l, ok := strings.CutPrefix(strings.TrimSpace(l), kindLine)
		if !ok {
			continue
		}
		kind, walls, _ := strings.Cut(l, " ")
		walls, rest, _ := strings.Cut(walls, " oom=")
		if strings.HasSuffix(rest, briefly) && (kind == "browser" && strings.HasPrefix(walls, wallsForkTest) ||
			kind == "zygote" && strings.HasPrefix(walls, wallsChrootHelper)) {
			continue
		}
		seen[kind]++
		switch want := chromeWalls[kind]; {
		case want == "":
			bad.Wrong = append(bad.Wrong, fmt.Sprintf("a kind of process that Cuttle doesn't know: %.200q", l))
		case walls != want && !(kind == "zygote" && walls == wallsZygoteAdmin):
			bad.Wrong = append(bad.Wrong, fmt.Sprintf("%s has %.200q and must have %q", kind, walls, want))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(chromeWalls)) {
		if seen[k] == 0 {
			bad.Missing = append(bad.Missing, k)
		}
	}
	if n := seen[gpuKind]; n > 1 {
		bad.Wrong = append(bad.Wrong, fmt.Sprintf("Chrome started %d GPU processes and must start one", n))
	}
	if bad.Wrong != nil || bad.Missing != nil {
		return said, &bad
	}
	return said, nil
}

// watchRender runs a command and, while it runs, looks at every process that
// Chrome starts. At the end it prints a line for each kind, and for each GPU
// process, as the process was when last seen: Chrome puts its walls up after a process has started. One
// first seen in the last half second of the run is left out, and one that lives
// for less than the 20 ms between two looks can be missed. onPage is called once,
// when a page is open.
//
// It reads /proc: of every process there the command line, and of Chrome's own
// also the namespaces, the root, the oom_score_adj and the status. In a render
// /proc has the processes of that render and no other.
func watchRender(argv []string, onPage func()) int {
	self, _ := procOf("/proc", "self")
	type seen struct {
		first, gone time.Time // gone: the first look without it, zero while it is there
		look        int       // the last one that saw it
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
	for look := 1; ; look++ {
		ents, _ := os.ReadDir("/proc")
		for _, e := range ents {
			if _, err := strconv.Atoi(e.Name()); err != nil {
				continue
			}
			p, ok := procOf("/proc", e.Name())
			if !ok {
				continue
			}
			s := procs[e.Name()]
			if s == nil || s.kind != p.kind { // the zygote's children start as zygotes
				s = &seen{first: time.Now()}
				procs[e.Name()] = s
			}
			s.procInfo, s.look, s.gone = p, look, time.Time{}
			if p.kind == "renderer" && onPage != nil && time.Since(s.first) > settled {
				onPage()
				onPage = nil
			}
		}
		for _, s := range procs {
			if s.look != look && s.gone.IsZero() {
				s.gone = time.Now()
			}
		}
		select {
		case <-done:
			var lines []string
			for _, p := range procs {
				if time.Since(p.first) < settled {
					continue
				}
				l := p.line(self)
				if !p.gone.IsZero() && p.gone.Sub(p.first) < briefTime {
					l += briefly
				}
				lines = append(lines, l)
			}
			fmt.Println()
			slices.Sort(lines)
			for i, l := range lines {
				if i == 0 || l != lines[i-1] || strings.HasPrefix(l, kindLine+gpuKind+" ") {
					fmt.Println(l)
				}
			}
			return c.ProcessState.ExitCode()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// rel compares a namespace with naut's. One that can't be read is neither.
func rel(a, naut string) string {
	switch {
	case a == "" || naut == "":
		return "?"
	case a == naut:
		return "naut's"
	}
	return "own"
}

type procInfo struct {
	kind                 string
	user, pid, net, root string
	nnp, oom, caps       string
	filters              int
}

// line is what ReadWalls reads. self is the watcher's own process, which has
// what naut has.
func (p procInfo) line(self procInfo) string {
	return fmt.Sprintf(kindLine+"%s user=%s pid=%s net=%s root=%s filters=%+d nnp=%s caps=%s oom=%s", p.kind, rel(p.user, self.user), rel(p.pid, self.pid),
		rel(p.net, self.net), p.root, p.filters-self.filters, p.nnp, p.caps, p.oom)
}

// procOf reads what a process is and has. proc is /proc, but in tests. ok is
// false for one that isn't Chrome's, and for one that ended or became another
// kind on the way: what was read then is of no process.
func procOf(proc, id string) (p procInfo, ok bool) {
	dir := proc + "/" + id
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

// What one run that looks for the reason may take (a variable for its test) and
// print.
var whyTime = 30 * time.Second

const whyOutput = 64 << 10

// tryRender runs a command in a Render sandbox of r's for at most limit, and
// returns the start of what it printed. A run that is out of time, or that ctx
// stops, is waited for as long as End does. left gets what remains of any run.
func tryRender(ctx context.Context, r Runner, left func(*Left), limit time.Duration, argv ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	lctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	out := head{max: whyOutput}
	h, err := r.Start(lctx, Spec{Profile: Render, Argv: argv, Stdout: &out})
	if err != nil {
		return "", err
	}
	ch := make(chan error, 1)
	go func() { _, err := h.Wait(); ch <- err }()
	var l *Left
	select {
	case err = <-ch:
		l = Rest(h)
	case <-lctx.Done():
		// From here on neither h nor out may be waited for or read: what is left may
		// hold them.
		l, _ = End(h, DefaultGrace, StopLimit)
	}
	if l != nil {
		left(l)
	}
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case lctx.Err() != nil:
		return "", fmt.Errorf("sandbox: %s ran longer than %s", argv[0], limit)
	}
	return string(out.b), err
}

// head keeps the first max bytes that are written to it.
type head struct {
	b   []byte
	max int
}

func (h *head) Write(p []byte) (int, error) {
	h.b = append(h.b, p[:min(len(p), h.max-len(h.b))]...)
	return len(p), nil
}

// WhyNoBrowser looks for the reason that the browser doesn't start: a
// MissingLibrariesError, ErrNoNested, or nil when it is neither. Any other error
// is about the search and not the reason. left gets what remains of a run of the
// search that ended or was stopped.
func (b *Bwrap) WhyNoBrowser(ctx context.Context, left func(*Left)) error {
	return whyNoBrowser(ctx, b, left)
}

func whyNoBrowser(ctx context.Context, r Runner, left func(*Left)) error {
	// The loader lists what the program needs and doesn't start it.
	out, err := tryRender(ctx, r, left, whyTime, "/usr/bin/env", "LD_TRACE_LOADED_OBJECTS=1", BrowserDir+"/chrome-headless-shell")
	if err != nil {
		return err
	}
	if libs := missingLibs(out); libs != nil {
		return &MissingLibrariesError{Libs: libs}
	}
	out, err = tryRender(ctx, r, left, whyTime, helperPath, nestedArg)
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
