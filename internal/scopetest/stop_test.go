package scopetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/gate"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// childRoot, when set, makes this test binary the gate that TestRealNautStopWithChrome
// kills: its folder.
const childRoot = "CUTTLE_TEST_STOP_ROOT"

// A unit's render that ends in the middle, because the gate is told to stop or is
// killed, leaves no process and no scope, and one that is told to stop leaves no
// folder either. What a killed one leaves is Sweep's, at the next start.
func TestRealNautStopWithChrome(t *testing.T) {
	if root := os.Getenv(childRoot); root != "" {
		_, err := hangingGate(root).Run(context.Background(), hangingSpec(root))
		t.Fatal("the gate that must be killed came to an end:", err)
	}
	// It stops only what it started. Still, not on a machine that people work on.
	if ns, _ := os.Readlink("/proc/self/ns/pid"); os.Getenv("GITHUB_ACTIONS") == "" && ns == "pid:[4026531836]" {
		t.Skip("only on GitHub's runner or in a PID namespace of its own")
	}
	for _, how := range []string{"told to stop", "killed"} {
		t.Run(how, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			tmp := filepath.Join(root, "tmp")
			for _, d := range []string{tmp, filepath.Join(root, "gate")} {
				if err := os.Mkdir(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			writeUnit(t, root, "hangs", "<script>for (;;) {}</script>\n")
			t.Setenv("TMPDIR", tmp)

			ended := make(chan error, 1)
			from, stop := os.Getpid(), func() {}
			if how == "killed" {
				c := exec.Command(os.Args[0], "-test.run", "^TestRealNautStopWithChrome$")
				c.Env = append(os.Environ(), childRoot+"="+root)
				var out bytes.Buffer
				c.Stdout, c.Stderr = &out, &out
				if err := c.Start(); err != nil {
					t.Fatal(err)
				}
				from, stop = c.Process.Pid, func() { c.Process.Kill() }
				go func() { c.Wait(); ended <- errors.New(out.String()) }()
			} else {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				stop = cancel
				go func() { _, err := hangingGate(root).Run(ctx, hangingSpec(root)); ended <- err }()
			}
			defer stop()

			// Until the page is open: Chrome has a renderer, and it works.
			var run map[int]process
			for end := time.Now().Add(3 * time.Minute); ; time.Sleep(100 * time.Millisecond) {
				run = below(from)
				if hasRenderer(run) {
					break
				}
				select {
				case err := <-ended:
					t.Fatal("the gate ended before a page was open: ", err)
				default:
				}
				if time.Now().After(end) {
					t.Fatalf("no page was opened: %v", run)
				}
			}
			time.Sleep(time.Second)
			run = below(from)
			scopes := map[string]bool{}
			for _, p := range run {
				if strings.Contains(p.cgroup, "/cuttle-"+string(sandbox.Render)+"-") {
					scopes["/sys/fs/cgroup"+p.cgroup] = true
				}
			}
			t.Logf("%d processes, scopes %v", len(run), scopes)
			if !hasRenderer(run) || haveScopes() != (len(scopes) == 1) {
				t.Fatalf("not in the middle of one render: %v", run)
			}

			stop()
			select {
			case err := <-ended:
				if how == "told to stop" && !errors.Is(err, context.Canceled) {
					t.Errorf("the gate ended with %v", err)
				}
			case <-time.After(30 * time.Second):
				t.Error("the gate didn't end")
			}
			left := []string{"something"}
			for end := time.Now().Add(10 * time.Second); len(left) > 0 && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
				left = nil
				for pid, p := range run {
					if now, ok := look(pid); ok && now.start == p.start && pid != os.Getpid() {
						left = append(left, fmt.Sprintf("%d %s %s", pid, p.name, now.state))
					}
				}
				for s := range scopes {
					if _, err := os.Stat(s); err == nil {
						left = append(left, s)
					}
				}
			}
			if len(left) != 0 {
				t.Errorf("left: %q", left)
			}
			if how == "killed" {
				if err := hangingGate(root).Sweep(); err != nil {
					t.Error(err)
				}
			}
			for _, d := range []string{filepath.Join(root, "gate"), tmp} {
				ents, err := os.ReadDir(d)
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range ents {
					if how == "killed" && d == tmp { // nobody sweeps the temp folder of the machine
						t.Logf("a killed gate leaves %s there", e.Name())
						continue
					}
					t.Errorf("left: %s", filepath.Join(d, e.Name()))
				}
			}
		})
	}
}

// haveScopes: there is a systemd user manager. On GitHub there must be.
func haveScopes() bool {
	return os.Getenv("GITHUB_ACTIONS") != "" || exec.Command("systemctl", "--user", "show-environment").Run() == nil
}

func hangingSpec(root string) builder.GateSpec {
	return builder.GateSpec{Dir: filepath.Join(root, "export"), Units: []string{"hangs"}, Changed: []string{"units/hangs/x"}}
}

// hangingGate doesn't look at the browser first, so the only Chrome is the unit's.
func hangingGate(root string) *gate.Gate {
	g := realGate(root, filepath.Join(root, "gate"), haveScopes())
	g.Browser.Look = func(context.Context) error { return nil }
	return g
}

type process struct {
	parent             int
	name, state        string
	start, cmd, cgroup string
}

// look reads a process, also one of another user namespace: of those only what all
// may read.
func look(pid int) (p process, ok bool) {
	dir := "/proc/" + strconv.Itoa(pid)
	b, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return p, false
	}
	s := string(b)
	from, to := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	f := strings.Fields(s[to+1:])
	if from < 0 || len(f) < 20 {
		return p, false
	}
	p.name, p.state, p.start = s[from+1:to], f[0], f[19]
	p.parent, _ = strconv.Atoi(f[1])
	cmd, _ := os.ReadFile(dir + "/cmdline")
	p.cmd = strings.ReplaceAll(string(cmd), "\x00", " ")
	cg, _ := os.ReadFile(dir + "/cgroup")
	_, p.cgroup, _ = strings.Cut(strings.TrimSpace(string(cg)), "::")
	return p, true
}

// below are the processes that pid started, and those that they did.
func below(pid int) map[int]process {
	all := map[int]process{}
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err == nil {
			if p, ok := look(n); ok {
				all[n] = p
			}
		}
	}
	in := map[int]process{}
	for n, p := range all {
		for up, i := p.parent, 0; up > 0 && i < 100; up, i = all[up].parent, i+1 {
			if up == pid {
				in[n] = p
				break
			}
		}
	}
	return in
}

func hasRenderer(ps map[int]process) bool {
	for _, p := range ps {
		if strings.HasPrefix(p.name, "chrome") && strings.Contains(p.cmd, "--type=renderer") {
			return true
		}
	}
	return false
}
