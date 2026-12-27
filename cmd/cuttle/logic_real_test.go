package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/gitws"
	"github.com/joyautomation/cuttle/internal/instance"
	"github.com/joyautomation/cuttle/internal/runnertoken"
	"github.com/joyautomation/cuttle/internal/twin"
)

// "Show logic" against a real naut (set CUTTLE_TEST_NAUT to the naut built at
// the pinned commit, overlay/diagram/NAUTILUS_PIN) and the real bwrap sandbox:
// for a unit with 0, 1 and 3 library files and four tasks in four languages,
// two of them named by the manifest's name: and the others by their file's
// name, the hash this server answers must be the sha256 of the `source` the
// running controller gives at GET /api/program?task=, for every task, and the
// task must find its own file. A wrong copy of naut's task rule, or of what
// the controller runs, fails here and not as a diagram that never shows.
// realEnv is a real naut, the real sandbox and a repo whose commits the tests make.
type realEnv struct {
	t        *testing.T
	ctx      context.Context
	nautPath string
	work     string
	repo     string
	svc      *builder.Service
	logged   []string
	git      func(args ...string) string
}

func newRealEnv(t *testing.T) *realEnv {
	nautPath := os.Getenv("CUTTLE_TEST_NAUT")
	if nautPath == "" {
		skipUnlessLocal(t, "CUTTLE_TEST_NAUT is not set")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		skipUnlessLocal(t, "no bwrap")
	}
	ctx := context.Background()
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(state, 0o700)
	sb, err := newSandbox(ctx, state, nautPath)
	if err != nil {
		skipUnlessLocal(t, "this host can't run the sandbox: %v", err)
	}
	repo := filepath.Join(t.TempDir(), "sys.git")
	if err := gitws.Init(ctx, repo); err != nil {
		skipUnlessLocal(t, "gitws.Init: %v", err)
	}
	work := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", work, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	e := &realEnv{t: t, ctx: ctx, nautPath: nautPath, work: work, repo: repo, git: git}
	d, err := newDeps(ctx, repo, state, sb.Runner, t.Logf)
	if err != nil {
		skipUnlessLocal(t, "newDeps: %v", err)
	}
	t.Cleanup(func() { d.Store.Close() })
	svc, err := newService(d, &instance.Instance{Twins: &twin.Manager{}}, "i", state,
		serviceOpts{Naut: sb.Naut, NautVersion: "0.0.0", Tokens: runnertoken.OpenRegistry(state)})
	if err != nil {
		t.Fatal(err)
	}
	svc.Logf = func(f string, a ...any) { e.logged = append(e.logged, fmt.Sprintf(f, a...)) }
	e.svc = svc

	return e
}

// commit commits the work tree and pushes it as main; it returns the commit.
func (e *realEnv) commit(msg string) string {
	e.t.Helper()
	e.git("add", "-A")
	e.git("commit", "-q", "-m", msg)
	c := e.git("rev-parse", "HEAD")
	e.git("push", "-q", "-f", e.repo, "HEAD:refs/heads/main")
	return c
}

func (e *realEnv) write(unit, rel, body string) {
	e.t.Helper()
	f := filepath.Join(e.work, "units", unit, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(f), 0o755)
	if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *realEnv) copyFile(src, dst string) {
	e.t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		e.t.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(dst), 0o755)
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func TestLogicHashIsWhatTheControllerRuns(t *testing.T) {
	e := newRealEnv(t)
	work := e.work
	libs := []string{"motor.ld", "physics.st", "pump.st", "deep/extra.st"}
	copyFile := e.copyFile
	variants := map[string]int{"u0": 0, "u1": 1, "u3": 3, "u4": 4}
	for unit, n := range variants {
		for _, f := range []string{"nautilus.yaml", "m.st", "lad.ld", "blocks.fbd", "step.sfc", "programs/sub.ld", "programs/subfb.fbd", "programs/substep.sfc"} {
			copyFile(filepath.Join("testdata", "logic", f), filepath.Join(work, "units", unit, f))
		}
		for _, l := range libs[:n] {
			copyFile(filepath.Join("testdata", "logic", "lib", l), filepath.Join(work, "units", unit, "lib", l))
		}
	}
	commit := e.commit("units")

	tasks := []struct{ task, file, lang string }{
		{"main", "m.st", ""}, {"lad", "lad.ld", "ld"}, {"fb", "blocks.fbd", "fbd"}, {"step", "step.sfc", "sfc"},
		// programs in a subfolder: compose by itself takes that folder as the root
		{"sub", "programs/sub.ld", "ld"}, {"subfb", "programs/subfb.fbd", "fbd"}, {"substep", "programs/substep.sfc", "sfc"},
	}
	for unit, n := range variants {
		progs := e.controller(unit, tasks2names(tasks))
		for _, c := range tasks {
			e.checkTask(unit, commit, c.task, c.file, c.lang, progs, fmt.Sprintf("%d libs", n))
		}
	}
}

// controller runs the unit's real controller from the work tree and returns the source it gives
// at /api/program for each task (what the controller runs).
func (e *realEnv) controller(unit string, tasks []string) map[string]string {
	t := e.t
	t.Helper()
	addr := freeAddr(t)
	cmd := exec.Command(e.nautPath, "run", "-m", "nautilus.yaml")
	cmd.Dir = filepath.Join(e.work, "units", unit)
	cmd.Env = append(os.Environ(), "NAUTILUS_ADDR="+addr)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if progs := livePrograms(addr, tasks); progs != nil {
			return progs
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("%s: the controller did not come up", unit)
	return nil
}

// checkTask: the task finds its own file, and the hash is the sha256 of what the controller runs.
func (e *realEnv) checkTask(unit, commit, task, file, lang string, progs map[string]string, what string) {
	t := e.t
	t.Helper()
	sum := sha256.Sum256([]byte(progs[task]))
	want := hex.EncodeToString(sum[:])
	r, err := e.svc.Logic.Logic(e.ctx, commit, unit, task)
	if err != nil {
		t.Errorf("%s/%s (%s): %v", unit, task, what, err)
		return
	}
	if lang == "" { // ST has no diagram: a reason, and no model
		if r.Diagram.Model != nil || r.Diagram.Fallback == "" {
			t.Errorf("%s/%s: ST must fall back: %+v", unit, task, r)
		}
		return
	}
	if r.Path != "units/"+unit+"/"+file || r.Lang != lang || r.Diagram.Fallback != "" || r.Diagram.Model == nil {
		t.Errorf("%s/%s: %+v (log %v)", unit, task, r, e.logged)
	}
	if r.SourceSHA256 != want || r.SourceBytes != len(progs[task]) {
		t.Errorf("%s/%s (%s): hash %s (%d bytes), the controller runs %s (%d bytes)", unit, task, what, r.SourceSHA256, r.SourceBytes, want, len(progs[task]))
	}
}

// skipUnlessLocal skips on a developer's machine and FAILS when CI is set: a
// test of the hash that CI skips protects nothing.
func skipUnlessLocal(t *testing.T, format string, a ...any) {
	t.Helper()
	if os.Getenv("CI") != "" {
		t.Fatalf("in CI this test must run, not skip: "+format, a...)
	}
	t.Skipf(format, a...)
}

func tasks2names(ts []struct{ task, file, lang string }) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.task)
	}
	return out
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// livePrograms reads every task's source from the running controller, or nil
// if it is not up yet.
func livePrograms(addr string, tasks []string) map[string]string {
	out := map[string]string{}
	for _, task := range tasks {
		r, err := http.Get("http://" + addr + "/api/program?task=" + task)
		if err != nil {
			return nil
		}
		var j struct {
			Source string `json:"source"`
		}
		err = json.NewDecoder(r.Body).Decode(&j)
		r.Body.Close()
		if err != nil || r.StatusCode != 200 || j.Source == "" {
			return nil
		}
		out[task] = j.Source
	}
	return out
}
