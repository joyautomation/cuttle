package remote

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/builder"
)

// marked are the processes with mark in their environment that haven't ended. Each test has a mark of its own.
func marked(t *testing.T, mark string) (pids []int) {
	t.Helper()
	ents, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		if env, err := os.ReadFile("/proc/" + e.Name() + "/environ"); err == nil && strings.Contains(string(env), mark) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// nobody waits until none of mark's processes is there. One that was killed can take a moment.
func nobody(t *testing.T, what, mark string) {
	t.Helper()
	var left []int
	for range 100 {
		if left = marked(t, mark); len(left) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, p := range left {
		line, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", p))
		t.Errorf("%s: %d is left: %q", what, p, line)
	}
}

// silent is an https server that sends refs and then nothing more, and never hangs up. told has a word for each question.
func silent(t *testing.T) (url string, told chan struct{}) {
	t.Helper()
	const oid = "0123456789abcdef0123456789abcdef01234567"
	told = make(chan struct{}, 100)
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		service := q.URL.Query().Get("service")
		w.Header().Set("Content-Type", "application/x-"+service+"-advertisement")
		pkt := func(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }
		var b strings.Builder
		b.WriteString(pkt("# service="+service+"\n") + "0000" + pkt(oid+" HEAD\x00report-status atomic\n"))
		for i := range 10_000 {
			b.WriteString(pkt(fmt.Sprintf("%s refs/x/%07d\n", oid, i)))
		}
		w.Write([]byte(b.String()))
		w.(http.Flusher).Flush()
		told <- struct{}{}
		select {
		case <-release:
		case <-q.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.CloseClientConnections(); srv.Close() })
	return srv.URL + "/o/r", told
}

// hangs is a remote at a silent server, whose git's processes have a mark.
func hangs(t *testing.T) (f *fixture, mark string, told chan struct{}) {
	t.Helper()
	url, told := silent(t)
	f = newFixture(t, func(c *Config) { c.URL = url; c.NoCI, c.Checks, c.APIBase, c.Repo = true, nil, "", "" })
	mark = "REEF_MARK=" + t.TempDir()
	wrap := filepath.Join(t.TempDir(), "git")
	writeScript(t, wrap, "export "+mark+"\nexec "+f.r.git+" -c http.sslVerify=false \"$@\"\n")
	f.r.git = wrap
	return f, mark, told
}

// A server that keeps git waiting gets no process that stays, when its time is up and when Reef stops.
func TestNoHelperOfGitStays(t *testing.T) {
	t.Parallel()
	f, mark, told := hangs(t)
	f.r.cfg.GitTimeout = 2 * time.Second
	for what, ask := range map[string]func(context.Context) error{
		"asking for refs": func(ctx context.Context) error { _, err := f.r.serverRefs(ctx); return err },
		"a look":          func(ctx context.Context) error { _, _, _, err := f.r.fetchGoAhead(ctx); return err },
		"a push":          func(ctx context.Context) error { return f.r.DeleteBranch(ctx, "r-20260101-0001") },
	} {
		start := time.Now()
		err := ask(ctx)
		var ge *gitErr
		if !errors.As(err, &ge) || ge.code != -1 {
			t.Errorf("%s: %v", what, err)
		}
		if took := time.Since(start); took > f.r.cfg.GitTimeout+2*endGrace+5*time.Second {
			t.Errorf("%s took %v", what, took)
		}
		nobody(t, what, mark)
		for len(told) > 0 {
			<-told
		}
	}
	f.r.cfg.GitTimeout = time.Minute
	stop, cancel := context.WithCancel(ctx)
	defer cancel()
	seen := 0
	go func() {
		<-told
		for range 100 { // the control: there is a helper to end
			if seen = len(marked(t, mark)); seen > 1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	if _, err := f.r.serverRefs(stop); err == nil {
		t.Error("it had an answer")
	}
	if seen < 2 {
		t.Errorf("the control: %d processes were there", seen)
	}
	nobody(t, "a stop", mark)
}

// scripted is what a shell's script leaves behind, by runGroup.
func scripted(ctx context.Context, mark, script string) (bool, error, string) {
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Env = append(os.Environ(), mark)
	var out strings.Builder
	cmd.Stdout = &out
	told, err := runGroup(cmd)
	return told, err, out.String()
}

func TestRunGroup(t *testing.T) {
	t.Parallel()
	const deaf = `sh -c 'trap "" TERM; while :; do sleep 0.1; done' & `
	const closed = `sh -c 'exec 3>&- >/dev/null 2>&1; trap "" TERM; while :; do sleep 0.1; done' & `
	for name, c := range map[string]struct {
		script string
		limit  time.Duration
		told   bool
		code   int
		out    string
		most   time.Duration // 0: endGrace
	}{
		"nobody is left":                           {"echo a", time.Minute, false, 0, "a\n", 0},
		"it fails":                                 {"echo a; exit 3", time.Minute, false, 3, "a\n", 0},
		"one is left that holds the output":        {"sleep 300 & echo a", time.Minute, false, 0, "a\n", 0},
		"one is left that holds nothing":           {"sleep 300 >/dev/null 2>&1 & echo a; exit 3", time.Minute, false, 3, "a\n", 0},
		"one is left that wants to clean up":       {"sh -c 'trap \"echo clean; exit\" TERM; echo up; while :; do sleep 0.05; done' & sleep 0.5", time.Minute, false, 0, "up\nclean\n", 0},
		"one is left that doesn't listen":          {deaf + "sleep 0.5; echo a", time.Minute, false, 0, "a\n", 2 * endGrace},
		"one closed its files, and doesn't listen": {closed + "sleep 0.5; echo a", time.Minute, false, 0, "a\n", 0},
		"one closed its files, and is stopped":     {"sh -c 'exec 3>&- >/dev/null 2>&1; kill -STOP $$; sleep 300' & sleep 0.5; echo a", time.Minute, false, 0, "a\n", 0},
		"its time is up, and one closed its files": {closed + "sleep 300", time.Second, true, -1, "", 0},
		"its time is up":                           {"sleep 300 & sleep 300", time.Second, true, -1, "", 0},
		"its time is up, and it cleans up":         {"trap 'echo clean; exit 1' TERM; echo up; while :; do sleep 0.05; done", time.Second, true, 1, "up\nclean\n", 0},
		"its time is up, and all are told":         {"sh -c 'trap \"echo clean; exit\" TERM; echo up; while :; do sleep 0.05; done' & trap '' TERM; wait; echo done; exit 4", time.Second, true, 4, "up\nclean\ndone\n", 0},
		"its time is up, and nobody listens":       {deaf + "trap '' TERM; while :; do sleep 0.1; done", time.Second, true, -1, "", 3 * endGrace},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mark := "REEF_MARK=" + t.TempDir()
			ctx, cancel := context.WithTimeout(ctx, c.limit)
			defer cancel()
			start := time.Now()
			told, err, out := scripted(ctx, mark, c.script)
			took := time.Since(start)
			code := 0
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if told != c.told || code != c.code || out != c.out {
				t.Errorf("told %v, exit %d, %q", told, code, out)
			}
			if most := min(c.limit, 5*time.Second) + max(c.most, endGrace); took > most {
				t.Errorf("it took %v, more than %v", took, most)
			}
			nobody(t, "after it", mark)
		})
	}
}

// Reef's own group, and one that a command isn't the first of, get no signal: nor does a number that was given back.
// The test sends none itself: were the code wrong, it would end whatever runs here.
func TestAGroupIsSignalledOnlyWhileItIsGits(t *testing.T) {
	type sent struct {
		pid int
		sig syscall.Signal
	}
	var all []sent
	kill = func(pid int, sig syscall.Signal) error { all = append(all, sent{pid, sig}); return nil }
	defer func() { kill = syscall.Kill }()
	start := func(group *syscall.SysProcAttr) int {
		cmd := exec.Command("sleep", "300")
		cmd.SysProcAttr = group
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		return cmd.Process.Pid
	}
	first := start(&syscall.SysProcAttr{Setpgid: true})
	second := start(&syscall.SysProcAttr{Setpgid: true, Pgid: first})
	ours := start(nil) // in this test's own group
	gone := exec.Command("true")
	gone.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	const own = 4242 // the real one can be 0, in a PID namespace that it is outside of
	for pid, want := range map[int]bool{-5: false, -1: false, 0: false, 1: false, own: false, own + 1: true} {
		if another(pid, own) != want {
			t.Errorf("%d can be another group: %v", pid, !want)
		}
	}
	for what, pid := range map[string]int{"none": 0, "all": 1, "a negative one": -5, "its own": syscall.Getpgrp(), "one in its own": ours,
		"the second of a group": second, "one that ended": gone.Process.Pid} {
		g := group{pid: pid}
		for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
			if err := g.signal(sig); !errors.Is(err, os.ErrProcessDone) {
				t.Errorf("%s: %v", what, err)
			}
		}
		if err := g.cancel(); err == nil || g.told {
			t.Errorf("%s was told to end", what)
		}
		if len(all) > 0 {
			t.Errorf("%s: sent %v", what, all)
			all = nil
		}
	}
	// The control: the group that is git's gets it, as a whole.
	g := group{pid: first}
	if err := g.cancel(); err != nil || !g.told || len(all) != 1 || all[0] != (sent{-first, syscall.SIGTERM}) {
		t.Errorf("%v, told %v, sent %v", err, g.told, all)
	}
}

// A git that is told to end gives no answer by the number that it exits with. It ran, though: what it said of the
// server until then stands.
func TestTheExitCodeOfAGitThatWasEnded(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"0", "1", "126"} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, nil)
			f.r.git = filepath.Join(t.TempDir(), "git")
			f.r.looked.Store(true) // the stand-in is for what comes after the look
			writeScript(t, f.r.git, "trap 'exit "+code+"' TERM\necho '! [remote rejected] main' >&2\nwhile :; do sleep 0.05; done\n")
			f.r.cfg.GitTimeout = time.Second
			_, err := f.r.run(ctx, "merge-base", "--is-ancestor", "a", "b")
			var ge *gitErr
			if !errors.As(err, &ge) || ge.code != -1 || ge.none {
				t.Fatalf("%+v", err)
			}
			var no *builder.RefusedError
			if !errors.As(refusal(ge), &no) {
				t.Errorf("what the server said is lost: %+v", ge)
			}
		})
	}
}

// A context that ends as the command starts, or as it ends, finds the group or nobody.
func TestATimeThatIsUpAtOnce(t *testing.T) {
	mark := "REEF_MARK=" + t.TempDir()
	for i := range 200 {
		ctx, cancel := context.WithTimeout(ctx, time.Duration(i)*20*time.Microsecond)
		scripted(ctx, mark, "sleep 0.001 & :") //nolint:errcheck // any of the ends will do
		cancel()
	}
	nobody(t, "after them all", mark)
}
