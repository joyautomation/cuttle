package sandbox

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// watchRender runs a command and, while it runs, looks at every process that
// Chrome starts. At the end it prints a line for each kind, as the process was
// when last seen: Chrome puts its walls up after a process has started. One
// that lived for less than half a second is left out. onPage is called once,
// when a page is open.
func watchRender(argv []string, onPage func()) int {
	self := procOf("self")
	type seen struct {
		first time.Time
		procInfo
	}
	procs := map[string]*seen{}
	c := exec.Command(argv[0], argv[1:]...)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	if err := c.Start(); err != nil {
		fmt.Println(err)
		return 1
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	lines := map[string]bool{}
	for {
		ents, _ := os.ReadDir("/proc")
		for _, e := range ents {
			if _, err := strconv.Atoi(e.Name()); err != nil {
				continue
			}
			p := procOf(e.Name())
			if p.kind == "" {
				continue
			}
			s := procs[e.Name()]
			if s == nil {
				s = &seen{first: time.Now()}
				procs[e.Name()] = s
			}
			if s.kind != p.kind { // the zygote's children start as zygotes
				s.first = time.Now()
			}
			s.procInfo = p
			if time.Since(s.first) > 500*time.Millisecond {
				if p.kind == "renderer" && onPage != nil {
					onPage()
					onPage = nil
				}
			}
		}
		select {
		case <-done:
			for _, p := range procs {
				if time.Since(p.first) < 500*time.Millisecond {
					continue
				}
				lines[fmt.Sprintf("kind=%s user=%s pid=%s net=%s root=%s filters=%+d nnp=%s caps=%s oom=%s", p.kind, rel(p.user, self.user), rel(p.pid, self.pid),
					rel(p.net, self.net), p.root, p.filters-self.filters, p.nnp, p.caps, p.oom)] = true
			}
			for _, l := range slices.Sorted(maps.Keys(lines)) {
				fmt.Println(l)
			}
			return 0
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

func procOf(id string) (p procInfo) {
	dir := "/proc/" + id
	cl, _ := os.ReadFile(dir + "/cmdline")
	args := strings.FieldsFunc(string(cl), func(r rune) bool { return r == 0 || r == ' ' })
	if len(args) > 0 && strings.HasSuffix(args[0], "chrome-headless-shell") {
		p.kind = "browser"
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, "--type="); ok {
				p.kind = v
			}
		}
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, "--utility-sub-type="); ok {
				p.kind = v
			}
			if a == "--no-zygote-sandbox" {
				p.kind += "-unsandboxed"
			}
		}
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
	return p
}
