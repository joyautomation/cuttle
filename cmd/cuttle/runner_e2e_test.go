package main

// The runner end to end: a real `cuttle serve` and real
// `cuttle runner` processes over loopback HTTP. Runner A is SIGKILLed while
// its agent runs; its lease lapses and the cut is counted; runner B then
// takes the request and its upload is accepted.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/gitws"
)

// needRunnerHost skips when this host can't run the runner's sandbox
// (bubblewrap and a systemd user manager for its scope), except in CI,
// where the test must run.
func needRunnerHost(t *testing.T) {
	t.Helper()
	why := ""
	if err := exec.Command("bwrap", "--unshare-all", "--unshare-user", "--disable-userns", "--die-with-parent",
		"--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin", "--symlink", "usr/lib", "/lib",
		"--symlink", "usr/lib64", "/lib64", "--proc", "/proc", "--dev", "/dev", "/bin/true").Run(); err != nil {
		why = fmt.Sprintf("bubblewrap can't run here: %v", err)
	} else if exec.Command("systemctl", "--user", "show-environment").Run() != nil {
		why = "no systemd user manager"
	}
	if why == "" {
		return
	}
	if os.Getenv("CI") != "" {
		t.Fatal(why + " (CI must run the runner end to end)")
	}
	t.Skip(why)
}

// fakeNaut answers what serve, the runner and the gate ask of naut. It runs
// inside the sandbox too, so it uses the shell's builtins only.
const fakeNaut = `#!/bin/sh
[ "$2" = --sim-only ] && exit 1 # no twin: these tests look at none
case "$1" in
--version) echo "nautilus 0.0.0-test" ;;
check) echo '{"schema":1,"ok":true,"complete":true,"files":1,"errors":0,"diagnostics":[],"render":"no-hmi"}' ;;
run) exec sleep 60 ;;
*) echo "fake naut: $*" >&2; exit 2 ;;
esac
`

// proc is a started subprocess with its output kept for the failure log.
type proc struct {
	name string
	cmd  *exec.Cmd
	out  *syncBuf
	done chan struct{}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// startHere starts cmd from one thread that lives as long as this process:
// Pdeathsig goes by the thread that started the child, and Go may end any
// other. So what start starts ends with the test process, also when that is
// killed or times out and no Cleanup runs.
func startHere(cmd *exec.Cmd) error {
	starterOnce.Do(func() {
		go func() {
			runtime.LockOSThread() // never unlocked
			for f := range starter {
				f()
			}
		}()
	})
	err := make(chan error)
	starter <- func() { err <- cmd.Start() }
	return <-err
}

var (
	starter     = make(chan func())
	starterOnce sync.Once
)

func start(t *testing.T, name string, env []string, bin string, args ...string) *proc {
	t.Helper()
	p := &proc{name: name, cmd: exec.Command(bin, args...), out: &syncBuf{}, done: make(chan struct{})}
	p.cmd.Env = append(os.Environ(), env...)
	p.cmd.Stdout, p.cmd.Stderr = p.out, p.out
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
	if err := startHere(p.cmd); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	go func() { p.cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		if held := p.clean(10 * time.Second); held != "" {
			t.Error(held)
		}
		if t.Failed() {
			t.Logf("--- %s output:\n%s", name, p.out)
		}
	})
	return p
}

// client is a logged-in browser session on the front.
type client struct {
	t      *testing.T
	origin string
	hc     *http.Client
}

func (c *client) do(method, path, ctype string, body io.Reader) (int, []byte) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.origin+path, body)
	req.Header.Set("X-Cuttle-Req", "1")
	req.Header.Set("Origin", c.origin)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (c *client) detail(id string) api.Detail {
	c.t.Helper()
	st, b := c.do(http.MethodGet, "/_cuttle/api/requests/"+id, "", nil)
	var d api.Detail
	if st != http.StatusOK || json.Unmarshal(b, &d) != nil {
		c.t.Fatalf("detail: %d %s", st, b)
	}
	return d
}

func (c *client) events(id string) api.EventsResponse {
	c.t.Helper()
	st, b := c.do(http.MethodGet, "/_cuttle/api/requests/"+id+"/events", "", nil)
	var e api.EventsResponse
	if st != http.StatusOK || json.Unmarshal(b, &e) != nil {
		c.t.Fatalf("events: %d %s", st, b)
	}
	return e
}

// waitFor polls cond every 100 ms until it holds or the deadline passes.
func waitFor(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	end := time.Now().Add(within)
	for !cond() {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// The ports that freePort hands out, below the range the kernel picks from for
// a listener on :0 (32768 and up). A port taken from there and given back could
// be another listener's by the time serve, which starts its units first, gets
// to listen on it. They end below 18000: the tests of other packages, which run
// beside these, give ports from there on to units.
const portLo, portSpan = 10000, 8000

var portNext atomic.Uint32 // the offset from portLo to try next

func init() { portNext.Store(rand.Uint32N(portSpan)) }

// freePort gives a port that nothing listens on now, and never the same one
// twice in a test run.
func freePort(t *testing.T) int {
	t.Helper()
	for range portSpan {
		port := portLo + int(portNext.Add(1)%portSpan)
		if l, err := net.Listen("tcp", ":"+itoa(port)); err == nil {
			l.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

// unitPorts returns the first of the 21 ports that a test gives serve's units.
// They are above freePort's: a unit must never get the front's port.
func unitPorts() int { return 20000 + rand.IntN(10000) }

// e2e is a built cuttle, a fake naut, a seeded repo and a state dir, all
// on paths with no symlink (the sandbox binds only those). naut and the
// agent scripts live outside every state dir: state is refused as a root.
type e2e struct {
	t                                   *testing.T
	tmp, bin, cuttle, naut, repo, state string
	origin                              string
	host                                string // the front's address; default 127.0.0.1
	frontToken                          string
	session                             *client
}

func newE2E(t *testing.T) *e2e {
	t.Helper()
	return newE2ESystem(t, "version: 1\ninstances: [{name: a}]\n")
}

// newE2ESystem is newE2E with its own system.yaml.
func newE2ESystem(t *testing.T, system string, more ...map[string]string) *e2e {
	t.Helper()
	needRunnerHost(t)
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &e2e{t: t, tmp: tmp, bin: filepath.Join(tmp, "bin"), repo: filepath.Join(tmp, "repo.git"),
		state: filepath.Join(tmp, "state"), frontToken: "front-token-for-the-e2e-test"}
	os.Mkdir(e.bin, 0o755)
	os.Mkdir(e.state, 0o700)
	e.cuttle, e.naut = filepath.Join(e.bin, "cuttle"), e.script("naut", fakeNaut)
	if out, err := exec.Command("go", "build", "-o", e.cuttle, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	if err := gitws.Init(context.Background(), e.repo); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"system.yaml":                 system,
		"AGENTS.md":                   "# agents\n",
		"units/lift/nautilus.yaml":    "name: lift\n",
		"units/lift/programs/main.st": "PROGRAM main\nEND_PROGRAM\n",
	}
	for _, m := range more {
		maps.Copy(files, m)
	}
	seedRepo(t, e.repo, files)
	return e
}

// script writes an executable into bin.
func (e *e2e) script(name, body string) string {
	p := filepath.Join(e.bin, name)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		e.t.Fatal(err)
	}
	return p
}

// serve starts cuttle serve with short lease times and waits for it to
// listen.
func (e *e2e) serve(env []string, args ...string) *proc {
	t := e.t
	t.Helper()
	if e.host == "" {
		e.host = "127.0.0.1"
	}
	addr := net.JoinHostPort(e.host, fmt.Sprint(freePort(t)))
	e.origin = "http://" + addr
	lo := unitPorts()
	env = append([]string{"CUTTLE_INSTANCE=a", "CUTTLE_TOKEN=" + e.frontToken,
		"CUTTLE_TEST_LEASE_TIMES=heartbeat=1s,ttl=3s,sweep=200ms"}, env...)
	srv := start(t, "serve", env, e.cuttle, append([]string{"serve", "--repo", e.repo, "--state", e.state, "--addr", addr,
		"--naut", e.naut, "--port-lo", fmt.Sprint(lo), "--port-hi", fmt.Sprint(lo + 20), "--round-timeout", "2m"}, args...)...)
	// A unit that isn't well at the start holds it for the reconciler's 30 s.
	// serve's own line, which it prints once it listens: an answer on the port
	// could be another process's, with serve still on its way to fail.
	waitFor(t, "serve to listen", 75*time.Second, func() bool {
		select {
		case <-srv.done:
			t.Fatalf("serve exited: %v", srv.cmd.ProcessState)
		default:
		}
		return strings.Contains(srv.out.String(), "cuttle serve: instance ")
	})
	return srv
}

// login logs a browser session in and files one request; it returns the
// session and the request's id.
func (e *e2e) fileRequest() (*client, string) {
	e.t.Helper()
	return e.fileText("make the lift faster")
}

// fileText is fileRequest with its own text.
func (e *e2e) fileText(text string) (*client, string) {
	t := e.t
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &client{t: t, origin: e.origin, hc: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
	if st, b := c.do(http.MethodPost, "/_cuttle/login", "application/json", strings.NewReader(`{"token":"`+e.frontToken+`"}`)); st != http.StatusNoContent {
		t.Fatalf("login: %d %s", st, b)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("text", text)
	mw.WriteField("where", `{"page":"/"}`)
	mw.Close()
	st, b := c.do(http.MethodPost, "/_cuttle/api/requests", mw.FormDataContentType(), &body)
	var created api.CreateResponse
	if st != http.StatusCreated || json.Unmarshal(b, &created) != nil || created.ID == "" {
		t.Fatalf("create: %d %s", st, b)
	}
	return c, created.ID
}

// acceptedBy waits for a round of runner's with its upload accepted.
func acceptedBy(t *testing.T, c *client, id, runner string) api.Detail {
	t.Helper()
	var d api.Detail
	waitFor(t, runner+"'s upload to be accepted", 90*time.Second, func() bool {
		d = c.detail(id)
		for _, r := range d.Rounds {
			if r.Runner == runner && r.UploadSHA256 != "" {
				return true
			}
		}
		return false
	})
	return d
}

// agentEdits is an agent that edits the unit's program and finishes.
const agentEdits = "#!/bin/sh\necho agent-running\necho '(* edited *)' >> units/lift/programs/main.st\necho '@cost 0.01'\n"

func TestRunnerKilledMidRound(t *testing.T) {
	e := newE2E(t)
	// A's sleep is unique to this run, so pgrep finds its agent and nothing
	// else (anchored: not a shell whose command line names it).
	sleepA := fmt.Sprintf("sleep 30.%06d", time.Now().UnixNano()%1_000_000)
	// A says it runs, then outlives the lease (bounded, so a leak ends).
	scriptA := e.script("agent-a", "#!/bin/sh\necho agent-a-running\nexec "+sleepA+"\n")
	scriptB := e.script("agent-b", agentEdits)
	// This naut has no guide: serve says so, and the rounds below go on without it.
	srv := e.serve(nil)
	waitFor(t, "serve to say that naut gave no guide", 30*time.Second, func() bool {
		return strings.Contains(srv.out.String(), "WARNING: naut gave no guide for the agents (naut agents ended with exit 2; stderr: fake naut: agents .)")
	})

	// Two runner tokens, two state dirs: no token-in-use wait, no lock.
	tokens := map[string]string{}
	for _, n := range []string{"runner-a", "runner-b"} {
		tokens[n] = filepath.Join(e.tmp, n+".token")
		if out, err := exec.Command(e.cuttle, "runner-token", "add", "--state", e.state, "--name", n, "--out", tokens[n]).CombinedOutput(); err != nil {
			t.Fatalf("runner-token add %s: %v\n%s", n, err, out)
		}
	}
	runner := func(name, script string) *proc {
		return start(t, name, nil, e.cuttle, "runner", "--server", e.origin, "--token-file", tokens[name],
			"--fake-agent", script, "--naut", e.naut, "--state", filepath.Join(e.tmp, name+"-state"))
	}
	c, id := e.fileRequest()

	// Runner A takes it; once its agent runs (its line is in the events,
	// so the context was fetched), A dies with no word to Cuttle.
	a := runner("runner-a", scriptA)
	waitFor(t, "runner A's agent to run", 60*time.Second, func() bool {
		for _, e := range c.events(id).Events {
			if strings.Contains(e.Text, "agent-a-running") {
				return true
			}
		}
		return false
	})
	if d := c.detail(id); d.Lease == nil || d.Lease.Runner != "runner-a" || d.Lease.ContextFetched == nil {
		t.Fatalf("lease while A runs: %+v", d.Lease)
	}
	agentA := exec.Command("pgrep", "-f", "^"+strings.ReplaceAll(sleepA, ".", `\.`)+"$")
	if err := agentA.Run(); err != nil {
		t.Fatalf("A's agent isn't found running (%v): the check below would prove nothing", err)
	}
	if err := a.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	<-a.done

	// The lease lapses (ttl 3s, sweep 200ms) and the cut is counted. This
	// is checked before B runs: an accepted upload clears last_cut.
	var d api.Detail
	waitFor(t, "A's lease to lapse", 30*time.Second, func() bool {
		d = c.detail(id)
		return d.Lease == nil && d.LastCut != nil
	})
	if d.Interrupted != 1 || d.LastCut.Runner != "runner-a" || d.LastCut.Cut != "lease-lost" || !d.LastCut.Counted {
		t.Fatalf("after the lapse: interrupted %d, last_cut %+v", d.Interrupted, d.LastCut)
	}
	if len(d.Rounds) == 0 || d.Rounds[0].Runner != "runner-a" || d.Rounds[0].Cut != "lease-lost" {
		t.Fatalf("round 1: %+v", d.Rounds)
	}
	// The sandboxed agent died with its runner (bwrap --die-with-parent).
	waitFor(t, "A's agent to die with it", 10*time.Second, func() bool {
		return exec.Command(agentA.Path, agentA.Args[1:]...).Run() != nil
	})

	// Runner B takes the next round and its upload is accepted.
	runner("runner-b", scriptB)
	d = acceptedBy(t, c, id, "runner-b")
	if d.Rounds[0].Runner != "runner-a" || d.Rounds[0].Cut != "lease-lost" {
		t.Errorf("round 1 after B: %+v", d.Rounds[0])
	}
}

// serve --fake-agent runs the dev runner in-process: the same
// runner code over serve's own front, with an in-memory token and its
// state under <state>/dev-runner.
func TestServeDevRunner(t *testing.T) {
	e := newE2E(t)
	// This naut has a guide, and the agent looks for it where the brief says it is. It gives
	// it only once serve listens: serve doesn't wait for it, and the first round does.
	e.naut = e.script("naut-guide", strings.Replace(fakeNaut, "run) ",
		"agents) : >asked; until [ -e listens ]; do sleep 0.1; done; echo 'how to build a unit' >AGENTS.md ;;\nrun) ", 1))
	script := e.script("agent", strings.Replace(agentEdits, "echo agent-running\n",
		"grep -q "+builder.GuideFile+" && echo \"the guide says: $(cat "+builder.GuideFile+")\"\n", 1))
	srv := e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", script)
	var asked string // in the folder that naut writes the guide in
	waitFor(t, "naut to be asked for its guide while serve listens", 15*time.Second, func() bool {
		filepath.WalkDir(e.state, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.Name() == "asked" {
				asked = p
			}
			return nil
		})
		return asked != ""
	})
	if err := os.WriteFile(filepath.Join(filepath.Dir(asked), "listens"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	c, id := e.fileRequest()
	d := acceptedBy(t, c, id, "dev-runner")
	seen := false
	for _, ev := range c.events(id).Events {
		seen = seen || strings.Contains(ev.Text, "the guide says: how to build a unit")
	}
	if !seen {
		t.Errorf("the agent didn't see naut's guide: %+v", c.events(id).Events)
	}
	if strings.Contains(srv.out.String(), "gave no guide") {
		t.Error("serve says that there is no guide")
	}
	if d.Interrupted != 0 || d.LastCut != nil {
		t.Errorf("cuts: %d %+v", d.Interrupted, d.LastCut)
	}
	if st, err := os.Stat(filepath.Join(e.state, "dev-runner", "rounds")); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("dev runner state: %v %v", st, err)
	}
}

// seedRepo makes main's first commit in the bare repo.
func seedRepo(t *testing.T, repo string, files map[string]string) {
	t.Helper()
	work := t.TempDir()
	for p, v := range files {
		full := filepath.Join(work, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"PATH=/usr/bin:/bin", "GIT_DIR=" + repo, "GIT_WORK_TREE=" + work, "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1",
		"GIT_INDEX_FILE=" + filepath.Join(t.TempDir(), "index"), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"}
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Env, cmd.Dir = env, work
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	run("add", "-A")
	c := run("commit-tree", run("write-tree"), "-m", "seed")
	run("update-ref", "refs/heads/main", c)
}
