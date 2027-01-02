package remote

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/store"
)

var ctx = context.Background()

const secret = "ghp_Sup3rSecretTokenValue0123456789abcdef"
const id1 = "r-20261214-0001"

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", append([]string{"-c", "protocol.file.allow=always", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
	c.Dir = dir
	c.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"}
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

type fixture struct {
	r      *Remote
	sys    string // the system repo (bare)
	remote string // the customer's remote (bare)
	token  string
	calls  [][]string
	envs   [][]string
}

// commit makes a commit in the system repo on top of parent ("" = none)
// and returns it; it touches no ref.
func (f *fixture) commit(t *testing.T, parent, file, content string) string {
	t.Helper()
	wt := t.TempDir()
	git(t, wt, "init", "-q", "-b", "x")
	if parent != "" {
		git(t, wt, "fetch", "-q", f.sys, parent)
		git(t, wt, "checkout", "-q", "--detach", parent)
	}
	if err := os.WriteFile(filepath.Join(wt, file), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, wt, "add", "-A")
	git(t, wt, "commit", "-q", "-m", content)
	sha := git(t, wt, "rev-parse", "HEAD")
	git(t, wt, "push", "-q", f.sys, "HEAD:refs/heads/tmp-"+sha[:8])
	return sha
}

func newFixture(t *testing.T, mod func(*Config)) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{sys: filepath.Join(dir, "sys.git"), remote: filepath.Join(dir, "remote.git"), token: filepath.Join(dir, "token")}
	git(t, dir, "init", "-q", "--bare", "-b", "main", f.sys)
	// Or the push in commit leaves git tidying up here, with a lock file that comes and goes. git 2.43
	// doesn't follow maintenance.auto there.
	git(t, f.sys, "config", "receive.autogc", "false")
	git(t, dir, "init", "-q", "--bare", "-b", "main", f.remote)
	// The same here. git 2.47 and newer leave objects/maintenance.lock after a push, and the folder can't be removed then.
	git(t, f.remote, "config", "receive.autogc", "false")
	git(t, f.remote, "config", "maintenance.autoDetach", "false")
	git(t, f.remote, "config", "gc.autoDetach", "false")
	if err := os.WriteFile(f.token, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{URL: "file://" + f.remote, TokenFile: f.token, APIBase: "http://127.0.0.1:1", Repo: "acme/plant",
		Checks: []string{"reef-gate"}, GitDir: f.sys, Scratch: filepath.Join(dir, "scratch"), Exe: "/bin/true"}
	if mod != nil {
		mod(&cfg)
	}
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.trace = func(argv, env []string) {
		f.calls = append(f.calls, argv)
		f.envs = append(f.envs, env)
	}
	f.r = r
	return f
}

func (f *fixture) noSecretAnywhere(t *testing.T) {
	t.Helper()
	for i, a := range f.calls {
		for _, s := range append(append([]string{}, a...), f.envs[i]...) {
			if strings.Contains(s, secret) || strings.Contains(s, "ghp_") {
				t.Errorf("the token is in a git call: %q", s)
			}
		}
	}
}

func TestNewRefuses(t *testing.T) {
	dir := t.TempDir()
	tok := filepath.Join(dir, "t")
	os.WriteFile(tok, []byte(secret), 0o600)
	loose := filepath.Join(dir, "loose")
	os.WriteFile(loose, []byte(secret), 0o640)
	two := filepath.Join(dir, "two")
	os.WriteFile(two, []byte("a b"), 0o600)
	good := Config{URL: "https://github.com/acme/plant.git", TokenFile: tok, Checks: []string{"gate"}, GitDir: dir, Scratch: filepath.Join(dir, "s"), Exe: "/bin/true"}
	if _, err := New(good); err != nil {
		t.Fatalf("good config: %v", err)
	}
	for name, mod := range map[string]func(*Config){
		"no required check":    func(c *Config) { c.Checks = nil },
		"blank check":          func(c *Config) { c.Checks = []string{" "} },
		"userinfo":             func(c *Config) { c.URL = "https://user:" + secret + "@github.com/acme/plant" },
		"ssh":                  func(c *Config) { c.URL = "ssh://git@github.com/acme/plant" },
		"plain http":           func(c *Config) { c.URL = "http://github.com/acme/plant" },
		"ext":                  func(c *Config) { c.URL = "ext::sh -c id" },
		"git protocol":         func(c *Config) { c.URL = "git://github.com/acme/plant" },
		"file with a host":     func(c *Config) { c.URL = "file://host/x.git" },
		"query":                func(c *Config) { c.URL = "https://github.com/acme/plant?x=1" },
		"loose token file":     func(c *Config) { c.TokenFile = loose },
		"two-word token":       func(c *Config) { c.TokenFile = two },
		"no token file":        func(c *Config) { c.TokenFile = "" },
		"missing token file":   func(c *Config) { c.TokenFile = filepath.Join(dir, "none") },
		"http CI off box":      func(c *Config) { c.APIBase = "http://ci.example.com" },
		"file remote, no repo": func(c *Config) { c.URL = "file:///srv/x.git"; c.Repo = "" },
		"bad repo":             func(c *Config) { c.Repo = "../x" },
	} {
		c := good
		mod(&c)
		if _, err := New(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPushBranchMainAndDelete(t *testing.T) {
	f := newFixture(t, nil)
	c1 := f.commit(t, "", "a", "one")
	if err := f.r.CheckMain(ctx, c1); err != nil {
		t.Fatalf("empty remote: %v", err)
	}
	if err := f.r.PushBranch(ctx, id1, c1); err != nil {
		t.Fatal(err)
	}
	if got := git(t, f.remote, "rev-parse", "refs/heads/reef/"+id1); got != c1 {
		t.Fatalf("branch at %s", got)
	}
	if _, err := exec.Command("git", "-C", f.remote, "rev-parse", "--verify", "-q", "refs/heads/main").Output(); err == nil {
		t.Fatal("pushing the branch moved the remote's main")
	}
	if err := f.r.PushMain(ctx, c1); err != nil {
		t.Fatal(err)
	}
	if got := git(t, f.remote, "rev-parse", "refs/heads/main"); got != c1 {
		t.Fatalf("main at %s", got)
	}
	// A descendant is a fast-forward; the remote's main is an ancestor of it.
	c2 := f.commit(t, c1, "b", "two")
	if err := f.r.CheckMain(ctx, c2); err != nil {
		t.Fatalf("ancestor: %v", err)
	}
	if err := f.r.PushMain(ctx, c2); err != nil {
		t.Fatal(err)
	}
	// Pushing the same commit again is a no-op.
	if err := f.r.PushMain(ctx, c2); err != nil {
		t.Fatalf("repeat: %v", err)
	}
	if err := f.r.DeleteBranch(ctx, id1); err != nil {
		t.Fatal(err)
	}
	if err := f.r.DeleteBranch(ctx, id1); err != nil {
		t.Fatalf("delete of a missing branch: %v", err)
	}
	f.noSecretAnywhere(t)
	// Never forced, never another ref.
	for _, a := range f.calls {
		j := strings.Join(a, " ")
		if strings.Contains(j, "--force") || strings.Contains(j, " +") && !strings.Contains(j, ":refs/heads/reef/") {
			t.Errorf("a forced push: %s", j)
		}
	}
}

// A branch of Reef's own that a failed delete left behind is replaced by
// the re-stage; main still isn't forced.
func TestPushBranchReplacesItsOwnStaleBranch(t *testing.T) {
	f := newFixture(t, nil)
	c1 := f.commit(t, "", "a", "one")
	c2 := f.commit(t, "", "b", "sibling")
	if err := f.r.PushBranch(ctx, id1, c1); err != nil {
		t.Fatal(err)
	}
	if err := f.r.PushBranch(ctx, id1, c2); err != nil {
		t.Fatalf("a sibling commit on its own branch: %v", err)
	}
	if got := git(t, f.remote, "rev-parse", "refs/heads/reef/"+id1); got != c2 {
		t.Fatalf("branch at %s", got)
	}
	if err := f.r.PushMain(ctx, c1); err != nil {
		t.Fatal(err)
	}
	if err := f.r.PushMain(ctx, c2); err == nil {
		t.Fatal("main was forced to a sibling")
	}
}

func TestDivergedAndNonFastForwardAreRefusals(t *testing.T) {
	f := newFixture(t, nil)
	c1 := f.commit(t, "", "a", "one")
	if err := f.r.PushMain(ctx, c1); err != nil {
		t.Fatal(err)
	}
	// Someone commits on the remote by hand.
	foreign := f.commit(t, c1, "h", "by hand")
	git(t, f.sys, "push", "-q", f.remote, foreign+":refs/heads/main")
	// Reef's own line goes another way.
	c2 := f.commit(t, c1, "b", "two")
	err := f.r.CheckMain(ctx, c2)
	var ref *builder.RefusedError
	if !errors.As(err, &ref) || !ref.Diverged {
		t.Fatalf("CheckMain: %v", err)
	}
	// Even if CheckMain were skipped, a non-fast-forward push is refused
	// and main is untouched.
	err = f.r.PushMain(ctx, c2)
	if !errors.As(err, &ref) {
		t.Fatalf("PushMain: %v", err)
	}
	if got := git(t, f.remote, "rev-parse", "refs/heads/main"); got != foreign {
		t.Fatal("a refused push moved the remote's main")
	}
	// A remote holding objects Reef has never seen is diverged too.
	other := newFixture(t, nil)
	x := other.commit(t, "", "z", "alien")
	git(t, other.sys, "push", "-q", f.remote, "-f", x+":refs/heads/main")
	if err := f.r.CheckMain(ctx, c2); !errors.As(err, &ref) || !ref.Diverged {
		t.Fatalf("alien main: %v", err)
	}
}

func TestBadInputsNeverReachGit(t *testing.T) {
	f := newFixture(t, nil)
	c1 := f.commit(t, "", "a", "one")
	f.calls = nil
	for _, id := range []string{"", "../x", "r-1", id1 + "x", "main", "r-20261214-0001 --force"} {
		if f.r.PushBranch(ctx, id, c1) == nil || f.r.DeleteBranch(ctx, id) == nil {
			t.Errorf("accepted id %q", id)
		}
	}
	for _, c := range []string{"", "HEAD", "main", c1 + "x", "--force", c1[:10]} {
		if f.r.PushMain(ctx, c) == nil || f.r.PushBranch(ctx, id1, c) == nil || f.r.CheckMain(ctx, c) == nil {
			t.Errorf("accepted commit %q", c)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("git ran: %v", f.calls)
	}
}

// The token is read by git's askpass only; the environment holds the
// file's path, and nothing git prints back reaches an error unscrubbed.
func TestTokenIsNeverInArgvEnvOrErrors(t *testing.T) {
	f := newFixture(t, nil)
	c1 := f.commit(t, "", "a", "one")
	if err := f.r.PushBranch(ctx, id1, c1); err != nil {
		t.Fatal(err)
	}
	// A remote whose path holds the token: git's own error text echoes it.
	bad := newFixture(t, func(c *Config) { c.URL = "file:///nonexistent/" + secret + "/x.git" })
	err := bad.r.PushBranch(ctx, id1, c1)
	if err == nil {
		t.Fatal("pushed to nowhere")
	}
	if strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "[token]") {
		t.Errorf("error text: %q", err)
	}
	var ref *builder.RefusedError
	if errors.As(err, &ref) && strings.Contains(ref.Why, secret) {
		t.Errorf("refusal text: %q", ref.Why)
	}
	f.noSecretAnywhere(t)
	// The environment names the file and the host, and the script that
	// askpass runs holds paths only.
	env := strings.Join(f.envs[0], "\n")
	if !strings.Contains(env, "REEF_ASKPASS_FILE="+f.token) || !strings.Contains(env, "GIT_ASKPASS=") || !strings.Contains(env, "HOME="+filepath.Join(f.r.cfg.Scratch, "home")+"\n") {
		t.Errorf("env %s", env)
	}
	b, _ := os.ReadFile(f.r.ask)
	if strings.Contains(string(b), secret) {
		t.Error("the askpass script holds the token")
	}
	// Every git call has its transports pinned.
	for _, a := range f.calls {
		j := strings.Join(a, " ")
		if !strings.Contains(j, "protocol.allow=never") || !strings.Contains(j, "protocol.file.allow=always") || !strings.Contains(j, "credential.helper=") {
			t.Errorf("call without its protocol pins: %s", j)
		}
	}
}

func TestScrub(t *testing.T) {
	for _, s := range []string{
		"x " + secret + " y",
		"Authorization: Basic eC1hY2Nlc3MtdG9rZW46" + "",
	} {
		if strings.Contains(scrub(s, secret), secret) {
			t.Errorf("not scrubbed: %q", s)
		}
	}
	b := scrub("header: Basic "+b64("x-access-token:"+secret), secret)
	if strings.Contains(b, b64("x-access-token:"+secret)) {
		t.Errorf("base64 form left: %q", b)
	}
}

func TestRefusalSorting(t *testing.T) {
	for _, s := range []string{
		"remote: Permission to acme/plant.git denied to x.\nfatal: unable to access: The requested URL returned error: 403",
		"fatal: Authentication failed for 'https://github.com/acme/plant.git/'",
		" ! [remote rejected] sha -> main (protected branch hook declined)",
		"! [rejected] sha -> main (non-fast-forward)",
		"remote: error: cannot lock ref 'refs/heads/reef/r-1': 'refs/heads/reef' exists; cannot create 'refs/heads/reef/r-1'\n!\tsha:refs/heads/reef/r-1\t[remote rejected] (failed to update ref)",
		"fatal: repository 'https://github.com/x/y/' not found\nThe requested URL returned error: 404",
	} {
		if _, ok := refusal(&gitErr{text: s}).(*builder.RefusedError); !ok {
			t.Errorf("not a refusal: %q", s)
		}
	}
	for _, s := range []string{
		"fatal: unable to access 'https://github.com/': Could not resolve host: github.com",
		"fatal: unable to access: Connection timed out",
		"fatal: the remote end hung up unexpectedly",
		// What git says when a push that was given up lands between the next one's read and its write.
		"remote: error: cannot lock ref 'refs/heads/main': is at 16c2cd32 but expected b3014003\nerror: failed to push some refs\n!\tsha:refs/heads/main\t[remote rejected] (failed to update ref)",
		"remote: error: cannot lock ref 'refs/heads/reef/r-1': reference already exists\n!\tsha:refs/heads/reef/r-1\t[remote rejected] (failed to update ref)",
	} {
		if _, ok := refusal(&gitErr{text: s}).(*builder.RefusedError); ok {
			t.Errorf("a refusal, but retryable: %q", s)
		}
	}
}

// A remote that accepts and never answers: git's https helper outlives the git that is
// killed when the time is up, and the call still returns.
func TestATimeLimitHoldsAgainstASilentRemote(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	accepted, closed := make(chan struct{}, 9), make(chan struct{})
	go func() {
		defer close(closed)
		var conns []net.Conn
		for {
			c, err := ln.Accept()
			if err != nil {
				break
			}
			conns = append(conns, c)
			accepted <- struct{}{}
		}
		for _, c := range conns {
			c.Close() // ends the helper
		}
	}()
	f := newFixture(t, func(c *Config) { c.URL = "https://" + ln.Addr().String() + "/x.git" })
	limited, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	res := make(chan error, 1)
	go func() { res <- f.r.DeleteBranch(limited, id1) }()
	select {
	case err := <-res:
		if err == nil || limited.Err() == nil {
			t.Errorf("it returned before its time was up: %v", err)
		}
		if len(accepted) == 0 {
			t.Error("git never connected: the test shows nothing")
		}
	case <-time.After(15 * time.Second):
		t.Error("a limit of 1 s, and no return after 15 s")
	}
	ln.Close()
	<-closed
}

// The token is a bearer for the CI API: no default API for a host that
// isn't github.com.
// Without CI a plain git server needs no repository name and no API, and CI is
// never read.
func TestNewWithoutCI(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.NoCI, c.Checks, c.APIBase, c.Repo = true, nil, "", "" })
	if f.r.HasCI() {
		t.Error("has CI")
	}
	if _, err := f.r.CI(context.Background(), strings.Repeat("a", 40)); err == nil {
		t.Error("CI was read")
	}
	for name, mod := range map[string]func(*Config){
		"a check": func(c *Config) { c.Checks = []string{"gate"} },
		"an API":  func(c *Config) { c.APIBase = "https://ci.example.com" },
		"a repo":  func(c *Config) { c.Repo = "a/b" },
	} {
		c := f.r.cfg
		mod(&c)
		if _, err := New(c); err == nil {
			t.Errorf("%s with no CI: accepted", name)
		}
	}
}

func TestNewNeedsTheCIAPIOffGitHub(t *testing.T) {
	dir := t.TempDir()
	tok := filepath.Join(dir, "t")
	os.WriteFile(tok, []byte(secret), 0o600)
	cfg := func(url, api string) Config {
		return Config{URL: url, TokenFile: tok, APIBase: api, Repo: "a/b", Checks: []string{"g"},
			GitDir: filepath.Join(dir, "g"), Scratch: filepath.Join(dir, "s"), Exe: "/bin/true"}
	}
	for _, u := range []string{"https://git.example.com/a/b", "file:///srv/x.git"} {
		if _, err := New(cfg(u, "")); err == nil || !strings.Contains(err.Error(), "--remote-ci-api") {
			t.Errorf("%s: %v", u, err)
		}
	}
	if _, err := New(cfg("https://git.example.com/a/b", "https://api.example.com")); err != nil {
		t.Error(err)
	}
	if _, err := New(cfg("https://GitHub.com/a/b", "")); err != nil {
		t.Error(err)
	}
}

func TestAskpass(t *testing.T) {
	f := newFixture(t, nil)
	env := func(k string) string {
		return map[string]string{"REEF_ASKPASS_FILE": f.token, "REEF_ASKPASS_HOST": "github.com"}[k]
	}
	ask := func(prompt string, env func(string) string) (string, error) {
		var b bytes.Buffer
		err := Askpass(prompt, env, &b)
		return strings.TrimSpace(b.String()), err
	}
	if out, err := ask("Username for 'https://github.com': ", env); err != nil || out != "x-access-token" {
		t.Errorf("user: %q %v", out, err)
	}
	if out, err := ask("Password for 'https://x-access-token@github.com': ", env); err != nil || out != secret {
		t.Errorf("password: %q %v", out, err)
	}
	if out, err := ask("Password for 'https://x-access-token@GitHub.COM': ", env); err != nil || out != secret {
		t.Errorf("a host in another case: %q %v", out, err)
	}
	for _, p := range []string{
		"Password for 'https://x-access-token@evil.example': ",
		"Password for 'https://x-access-token@github.com.evil.example': ",
		"Password for 'https://evil.example/github.com': ",
		"Password for 'https://github.com@evil.example': ",
		"Password for 'http://github.com': ",
		"Password for 'https://evil.example/@github.com': ",
		"Password for 'https://evil.example/x@github.com': ",
		"Passphrase for key '/home/x/.ssh/id_rsa': ",
		"",
	} {
		if out, err := ask(p, env); err == nil || out != "" {
			t.Errorf("answered %q: %q", p, out)
		}
	}
	if _, err := ask("Password for 'https://github.com': ", func(string) string { return "" }); err == nil {
		t.Error("answered outside reef")
	}
}

func b64(s string) string {
	return strings.TrimRight(encodeB64(s), "=")
}

// ---- the CI client

type ghFake struct {
	mu     sync.Mutex
	status int
	runs   []map[string]any
	seen   []*http.Request
	hdr    http.Header
}

func (g *ghFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.seen = append(g.seen, r)
	status, runs, hdr := g.status, g.runs, g.hdr
	g.mu.Unlock()
	for k, v := range hdr {
		w.Header()[k] = v
	}
	if status != 0 && status != 200 {
		w.WriteHeader(status)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
}

func run(id int, name, status, conclusion, sha string) map[string]any {
	return map[string]any{"output": map[string]any{"title": "why " + name}, "id": id, "name": name, "status": status, "conclusion": conclusion, "head_sha": sha,
		"html_url": "https://github.com/acme/plant/runs/" + name}
}

const sha = "0123456789abcdef0123456789abcdef01234567"

func ciFixture(t *testing.T, checks ...string) (*Remote, *ghFake) {
	g := &ghFake{}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	f := newFixture(t, func(c *Config) { c.APIBase = srv.URL; c.Checks = checks })
	return f.r, g
}

func TestCI(t *testing.T) {
	r, g := ciFixture(t, "reef-gate", "lint")
	other := "ffffffffffffffffffffffffffffffffffffffff"
	for _, c := range []struct {
		name  string
		runs  []map[string]any
		state builder.CIState
		seen  bool
	}{
		{"nothing yet", nil, builder.CIPending, false},
		{"one of two", []map[string]any{run(1, "reef-gate", "completed", "success", sha)}, builder.CIPending, false},
		{"queued", []map[string]any{run(1, "reef-gate", "queued", "", sha), run(2, "lint", "queued", "", sha)}, builder.CIPending, true},
		{"running then done", []map[string]any{run(1, "reef-gate", "completed", "success", sha), run(2, "lint", "in_progress", "", sha)}, builder.CIPending, true},
		{"both pass", []map[string]any{run(1, "reef-gate", "completed", "success", sha), run(2, "lint", "completed", "success", sha)}, builder.CIPass, true},
		{"a failure beats a pending", []map[string]any{run(1, "reef-gate", "completed", "failure", sha), run(2, "lint", "queued", "", sha)}, builder.CIFail, true},
		{"cancelled is a fail", []map[string]any{run(1, "reef-gate", "completed", "cancelled", sha), run(2, "lint", "completed", "success", sha)}, builder.CIFail, true},
		{"skipped is not a pass", []map[string]any{run(1, "reef-gate", "completed", "skipped", sha), run(2, "lint", "completed", "success", sha)}, builder.CIFail, true},
		{"neutral is not a pass", []map[string]any{run(1, "reef-gate", "completed", "neutral", sha), run(2, "lint", "completed", "success", sha)}, builder.CIFail, true},
		{"another commit's pass is nothing", []map[string]any{run(1, "reef-gate", "completed", "success", other), run(2, "lint", "completed", "success", other)}, builder.CIPending, false},
		{"an unrelated check passing is nothing", []map[string]any{run(1, "other", "completed", "success", sha)}, builder.CIPending, false},
		{"the latest run of a check counts", []map[string]any{run(1, "reef-gate", "completed", "failure", sha), run(3, "reef-gate", "completed", "success", sha), run(2, "lint", "completed", "success", sha)}, builder.CIPass, true},
		{"a rerun that fails after a pass", []map[string]any{run(1, "reef-gate", "completed", "success", sha), run(3, "reef-gate", "completed", "failure", sha), run(2, "lint", "completed", "success", sha)}, builder.CIFail, true},
	} {
		g.mu.Lock()
		g.runs, g.status = c.runs, 0
		g.mu.Unlock()
		res, err := r.CI(ctx, sha)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if res.State != c.state || res.Seen != c.seen {
			t.Errorf("%s: %+v, want %s seen=%v", c.name, res, c.state, c.seen)
		}
		if res.State == builder.CIFail && (!strings.Contains(res.URL, "https://github.com/") || !strings.Contains(res.Detail, " - why ")) {
			t.Errorf("%s: no link: %+v", c.name, res)
		}
	}
	// The request: right path, bearer token, nothing else.
	rq := g.seen[0]
	if rq.URL.Path != "/repos/acme/plant/commits/"+sha+"/check-runs" || rq.Header.Get("Authorization") != "Bearer "+secret {
		t.Errorf("request %s %q", rq.URL.Path, rq.Header.Get("Authorization"))
	}
}

func TestCIErrors(t *testing.T) {
	r, g := ciFixture(t, "reef-gate")
	for status, refused := range map[int]bool{401: true, 404: true, 403: true, 500: false, 502: false, 429: false, 302: false} {
		g.mu.Lock()
		g.status, g.hdr = status, nil
		g.mu.Unlock()
		_, err := r.CI(ctx, sha)
		var ref *builder.RefusedError
		if err == nil || errors.As(err, &ref) != refused {
			t.Errorf("%d: %v (refused %v)", status, err, errors.As(err, &ref))
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("%d: the token is in the error: %v", status, err)
		}
	}
	// A 403 with the rate limit spent is a wait, not a refusal.
	g.mu.Lock()
	g.status, g.hdr = 403, http.Header{"X-Ratelimit-Remaining": {"0"}}
	g.mu.Unlock()
	if _, err := r.CI(ctx, sha); err == nil || errors.As(err, new(*builder.RefusedError)) {
		t.Errorf("rate limit: %v", err)
	}
	// Not JSON.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("<html>")) }))
	defer bad.Close()
	f := newFixture(t, func(c *Config) { c.APIBase = bad.URL })
	if _, err := f.r.CI(ctx, sha); err == nil {
		t.Error("html accepted as check runs")
	}
}

// The token goes to the configured host only: a redirect is never followed.
func TestCINeverFollowsARedirectWithTheToken(t *testing.T) {
	var hits int
	var auth string
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		auth = r.Header.Get("Authorization")
		json.NewEncoder(w).Encode(map[string]any{"check_runs": []any{run(1, "reef-gate", "completed", "success", sha)}})
	}))
	defer evil.Close()
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL+r.URL.Path, http.StatusFound)
	}))
	defer front.Close()
	f := newFixture(t, func(c *Config) { c.APIBase = front.URL })
	res, err := f.r.CI(ctx, sha)
	if err == nil || res.State == builder.CIPass {
		t.Fatalf("followed a redirect: %+v %v", res, err)
	}
	if hits != 0 || auth != "" {
		t.Errorf("the redirect target was reached (%d hits, auth %q)", hits, auth)
	}
}

func encodeB64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// serve starts the plant on a commit the remote holds: the head when
// the remote has it, the remote's own main when Reef's is ahead, the head
// for an empty remote, and nothing at all for a diverged one.
func TestHeldHead(t *testing.T) {
	f := newFixture(t, nil)
	c1 := f.commit(t, "", "a", "one")
	if got, err := f.r.HeldHead(ctx, c1); err != nil || got != c1 {
		t.Fatalf("empty remote: %q %v", got, err)
	}
	if err := f.r.PushMain(ctx, c1); err != nil {
		t.Fatal(err)
	}
	if got, err := f.r.HeldHead(ctx, c1); err != nil || got != c1 {
		t.Fatalf("equal: %q %v", got, err)
	}
	c2 := f.commit(t, c1, "b", "two") // landed here, never pushed
	c3 := f.commit(t, c2, "c", "three")
	if got, err := f.r.HeldHead(ctx, c3); err != nil || got != c1 {
		t.Fatalf("ahead: %q %v, want the remote's main %s", got, err, c1)
	}
	foreign := f.commit(t, c1, "h", "by hand")
	git(t, f.sys, "push", "-q", f.remote, foreign+":refs/heads/main")
	var ref *builder.RefusedError
	if got, err := f.r.HeldHead(ctx, c3); !errors.As(err, &ref) || !ref.Diverged || got != "" {
		t.Fatalf("diverged: %q %v", got, err)
	}
}

// git matches a name at the end of a ref's too, and sorts by name: a branch whose name ends like main's comes first.
func TestMainIsReadByItsWholeName(t *testing.T) {
	f := newFixture(t, nil)
	c1 := f.commit(t, "", "a", "1")
	c2 := f.commit(t, c1, "a", "2")
	git(t, f.remote, "fetch", "-q", f.sys, c2+":refs/heads/a/refs/heads/main")

	// The server has no main yet.
	if got, err := f.r.HeldHead(ctx, c1); err != nil || got != c1 {
		t.Errorf("no main: held %q, %v, want %s", got, err, c1)
	}
	if ok, err := f.r.MainHolds(ctx, c1); ok || err != nil {
		t.Errorf("no main holds %s: %v, %v", c1, ok, err)
	}

	git(t, f.remote, "fetch", "-q", f.sys, c1+":refs/heads/main")
	if got, err := f.r.HeldHead(ctx, c2); err != nil || got != c1 {
		t.Errorf("held %q, %v, want main's %s", got, err, c1)
	}
	if ok, err := f.r.MainHolds(ctx, c2); ok || err != nil {
		t.Errorf("main holds the other branch's %s: %v, %v", c2, ok, err)
	}
}

// Whether the remote has a commit: only a main that is it, or was built on it, is a yes.
func TestMainHolds(t *testing.T) {
	f := newFixture(t, nil)
	c1 := f.commit(t, "", "a", "one")
	is := func(what, commit string, want bool) {
		t.Helper()
		if got, err := f.r.MainHolds(ctx, commit); err != nil || got != want {
			t.Errorf("%s: %v %v", what, got, err)
		}
	}
	is("a remote without a main", c1, false)
	if err := f.r.PushMain(ctx, c1); err != nil {
		t.Fatal(err)
	}
	is("the same", c1, true)
	c2 := f.commit(t, c1, "b", "two")
	is("not pushed", c2, false)
	if err := f.r.PushMain(ctx, c2); err != nil {
		t.Fatal(err)
	}
	is("below its main", c1, true)
	foreign := f.commit(t, c1, "h", "by hand")
	git(t, f.sys, "push", "-q", "--force", f.remote, foreign+":refs/heads/main")
	is("beside its main", c2, false)
	// One that Reef's repo doesn't have, though it is built on c2.
	clone := filepath.Join(t.TempDir(), "clone")
	git(t, f.sys, "push", "-q", "--force", f.remote, c2+":refs/heads/main")
	git(t, f.sys, "clone", "-q", "-b", "main", f.remote, clone)
	git(t, clone, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-q", "--allow-empty", "-m", "elsewhere")
	git(t, clone, "push", "-q", "origin", "HEAD:refs/heads/main")
	is("a main that Reef doesn't have", c2, false)
	if err := os.RemoveAll(strings.TrimPrefix(f.remote, "file://")); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.r.MainHolds(ctx, c2); ok || err == nil {
		t.Errorf("no remote there: %v %v", ok, err)
	}
	if _, err := f.r.MainHolds(ctx, "--upload-pack=x"); err == nil {
		t.Error("a commit that is an option")
	}
}

// A main that was moved by hand is named in full: a person has to find it.
func TestDivergedNamesTheirCommit(t *testing.T) {
	f := newFixture(t, nil)
	c1 := f.commit(t, "", "a", "one")
	foreign := f.commit(t, c1, "h", "by hand")
	git(t, f.sys, "push", "-q", f.remote, foreign+":refs/heads/main")
	var ref *builder.RefusedError
	if err := f.r.CheckMain(ctx, f.commit(t, c1, "b", "two")); !errors.As(err, &ref) || ref.Theirs != foreign {
		t.Errorf("%+v", ref)
	}
}

// ----- the commands that the card gives, typed in a clone of the customer's remote -----

func typed(t *testing.T, dir, commands string, env ...string) error {
	t.Helper()
	if commands == "" {
		t.Fatal("the card has no commands")
	}
	cmd := exec.Command("/bin/sh", "-c", commands+"\n")
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=/usr/bin:/bin", "HOME=" + dir, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}, env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w: %s", commands, err, out)
	}
	return nil
}

// clone is made over the wire: a clone of a local path has every object, also those that no
// ref holds any more.
func (f *fixture) clone(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "clone", "-q", "--no-local", "file://"+f.remote, "c")
	return filepath.Join(dir, "c")
}

// Main was changed by hand: added to, or replaced so that a fresh clone lacks Reef's
// commits. The commands put it back, keep what was there, and refuse when it moved again.
func TestTheCommandsForAMainChangedByHand(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		for _, again := range []bool{false, true} {
			f := newFixture(t, nil)
			ours := f.commit(t, "", "a", "one")
			if err := f.r.PushMain(ctx, ours); err != nil {
				t.Fatal(err)
			}
			rv := f.commit(t, ours, "b", "revert")
			on := ours
			if replaced {
				on = ""
			}
			theirs := f.commit(t, on, "h", "by hand")
			git(t, f.sys, "push", "-q", "-f", f.remote, theirs+":refs/heads/main")
			git(t, f.remote, "tag", "main", theirs) // a short name would mean two things
			var ref *builder.RefusedError
			if err := f.r.CheckMain(ctx, rv); !errors.As(err, &ref) {
				t.Fatal(err)
			}
			r := store.Request{ID: id1, State: store.Approved, Merge: rv, Remote: &store.RemoteGate{Trouble: store.TroubleDiverged, Theirs: ref.Theirs, AtBranch: ours}}
			if err := f.r.KeepBranch(ctx, id1, ours); err != nil {
				t.Fatal(err)
			}
			dir := f.clone(t)
			want := ours
			if again {
				want = f.commit(t, theirs, "h2", "by hand, once more")
				git(t, f.sys, "push", "-q", f.remote, want+":refs/heads/main")
			}
			err := typed(t, dir, builder.GitFix(r, ours))
			if (err != nil) != again || again && !strings.Contains(err.Error(), "stale info") {
				t.Errorf("replaced %v, moved again %v: %v", replaced, again, err)
			}
			if got := git(t, f.remote, "rev-parse", "refs/heads/main"); got != want {
				t.Errorf("replaced %v, moved again %v: main is %s, want %s", replaced, again, got, want)
			}
			if got := git(t, f.remote, "rev-parse", "refs/heads/by-hand-"+theirs[:12]); got != theirs {
				t.Errorf("what was there is lost: %s", got)
			}
			if err := f.r.PushMain(ctx, rv); (err != nil) != again {
				t.Errorf("replaced %v, moved again %v: the push then: %v", replaced, again, err)
			}
		}
	}
}

// Reef's branch is gone from the server: the commands stop at their first step, and
// nothing there changes.
func TestTheCommandsWithoutTheBranchChangeNothing(t *testing.T) {
	f := newFixture(t, nil)
	ours := f.commit(t, "", "a", "one")
	if err := f.r.PushMain(ctx, ours); err != nil {
		t.Fatal(err)
	}
	staged, theirs := f.commit(t, ours, "b", "revert"), f.commit(t, "", "h", "by hand")
	git(t, f.sys, "push", "-q", "-f", f.remote, theirs+":refs/heads/main")
	if err := f.r.PushBranch(ctx, id1, staged); err != nil {
		t.Fatal(err)
	}
	dir := f.clone(t)
	git(t, f.remote, "update-ref", "-d", "refs/heads/reef/"+id1)
	refs := git(t, f.remote, "for-each-ref")
	r := store.Request{ID: id1, State: store.Approved, Remote: &store.RemoteGate{Phase: store.RemoteWaiting, Trouble: store.TroubleDiverged, Theirs: theirs, Staged: staged, AtBranch: staged}}
	if err := typed(t, dir, builder.GitFix(r, ours)); err == nil || !strings.Contains(err.Error(), "couldn't find remote ref") {
		t.Errorf("%v", err)
	}
	if got := git(t, f.remote, "for-each-ref"); got != refs {
		t.Errorf("the server changed:\n%s\nwas\n%s", got, refs)
	}
}

// Main is protected: Reef's push of it is refused, its branch gets there, and somebody who
// may lets that very commit in.
func TestTheCommandsForAProtectedMain(t *testing.T) {
	f := newFixture(t, nil)
	one := f.commit(t, "", "a", "one")
	if err := f.r.PushMain(ctx, one); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(f.remote, "hooks", "update")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\n[ \"$1\" != refs/heads/main ] || [ -n \"$MAY\" ] || { echo protected branch >&2; exit 1; }\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rv := f.commit(t, one, "b", "revert")
	var ref *builder.RefusedError
	if err := f.r.PushMain(ctx, rv); !errors.As(err, &ref) || ref.Diverged {
		t.Fatalf("%v", err)
	}
	if err := f.r.PushBranch(ctx, id1, rv); err != nil {
		t.Fatal(err)
	}
	r := store.Request{ID: id1, State: store.Applying, Merge: rv, Remote: &store.RemoteGate{Phase: store.RemoteWaiting, Trouble: store.TroubleRefused, AtBranch: rv}}
	if err := typed(t, f.clone(t), builder.GitFix(r, ""), "MAY=1"); err != nil { // the person who may
		t.Fatal(err)
	}
	if held, err := f.r.MainHolds(ctx, rv); err != nil || !held {
		t.Errorf("the remote's main has it: %v %v", held, err)
	}
	if err := f.r.PushMain(ctx, rv); err != nil {
		t.Errorf("Reef's own push after it: %v", err)
	}
}

// The commands are pasted as the card shows them. When the push that keeps what was put on
// main by hand is refused, main stays where it is: else no ref would hold that commit.
func TestTheCommandsStopAtTheFirstThatFails(t *testing.T) {
	f := newFixture(t, nil)
	ours := f.commit(t, "", "a", "one")
	if err := f.r.PushMain(ctx, ours); err != nil {
		t.Fatal(err)
	}
	theirs := f.commit(t, ours, "h", "by hand")
	git(t, f.sys, "push", "-q", f.remote, theirs+":refs/heads/main")
	if err := f.r.KeepBranch(ctx, id1, ours); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(f.remote, "hooks", "update")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ncase \"$1\" in refs/heads/by-hand-*) echo restricted >&2; exit 1;; esac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := store.Request{ID: id1, State: store.Approved, Remote: &store.RemoteGate{Phase: store.RemoteFailed, Trouble: store.TroubleDiverged, Theirs: theirs, AtBranch: ours}}
	if err := typed(t, f.clone(t), builder.GitFix(r, ours)); err == nil || !strings.Contains(err.Error(), "restricted") {
		t.Errorf("%v", err)
	}
	if got := git(t, f.remote, "rev-parse", "refs/heads/main"); got != theirs {
		t.Errorf("main is %s, and nothing holds %s", got, theirs)
	}
}

// KeepBranch never replaces somebody's commit. The revert's own upload replaces Reef's.
func TestKeepBranch(t *testing.T) {
	f := newFixture(t, nil)
	one := f.commit(t, "", "a", "one")
	two, hand := f.commit(t, one, "b", "two"), f.commit(t, one, "h", "by hand")
	at := func() string { return git(t, f.remote, "rev-parse", "refs/heads/reef/"+id1) }
	for _, c := range []string{one, one, two} {
		if err := f.r.KeepBranch(ctx, id1, c); err != nil || at() != c {
			t.Fatalf("%v, at %s", err, at())
		}
	}
	git(t, f.remote, "update-ref", "-d", "refs/heads/reef/"+id1)
	if err := f.r.KeepBranch(ctx, id1, two); err != nil || at() != two {
		t.Fatalf("after it was deleted: %v, at %s", err, at())
	}
	git(t, f.sys, "push", "-q", "-f", f.remote, hand+":refs/heads/reef/"+id1)
	var ref *builder.RefusedError
	if err := f.r.KeepBranch(ctx, id1, two); !errors.As(err, &ref) || at() != hand {
		t.Errorf("%v, at %s", err, at())
	}
	if f.r.KeepBranch(ctx, "../x", one) == nil || f.r.KeepBranch(ctx, id1, "+"+one) == nil {
		t.Error("a bad id or commit is taken")
	}
	if err := f.r.PushBranch(ctx, id1, one); err != nil || at() != one {
		t.Errorf("the upload: %v, at %s", err, at())
	}
}

// The calls to the remote only read the system repo, so they have nothing of
// it to sync. Each has the setting all the same.
func TestTheRemoteLeavesTheSystemRepoAlone(t *testing.T) {
	f := newFixture(t, nil)
	c := f.commit(t, "", "a", "1\n")
	look := func() string {
		var b strings.Builder
		filepath.Walk(f.sys, func(p string, fi os.FileInfo, err error) error {
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&b, p, fi.Size(), fi.ModTime().UnixNano())
			return nil
		})
		return b.String()
	}
	before := look()
	ctx := context.Background()
	if err := errors.Join(f.r.CheckMain(ctx, c), f.r.PushBranch(ctx, "r-20261226-0001", c), f.r.PushMain(ctx, c),
		f.r.CheckMain(ctx, c), f.r.DeleteBranch(ctx, "r-20261226-0001")); err != nil {
		t.Fatal(err)
	}
	if after := look(); after != before {
		t.Errorf("the system repo changed:\n%s\nwas\n%s", after, before)
	}
	for _, a := range f.calls {
		if s := strings.Join(a, " "); !strings.Contains(s, "-c core.fsync=objects,derived-metadata,reference -c core.fsyncMethod=fsync") {
			t.Errorf("a git call without the setting: %q", s)
		}
	}
	if len(f.calls) < 5 {
		t.Errorf("only %d calls", len(f.calls))
	}
}

// What the card shows of a refusal starts with what tells most.
func TestARefusalTellsTheServersWordsFirst(t *testing.T) {
	const failed = "error: failed to push some refs to 'https://git.example/acme/plant.git'\nTo https://git.example/acme/plant.git\n"
	for name, c := range map[string]struct{ in, want string }{
		"a hook's words": {
			"remote: Changes are frozen on this server today.        \n" + failed + "!\tabc:refs/heads/main\t[remote rejected] (pre-receive hook declined)\nDone",
			"remote: Changes are frozen on this server today. ! abc:refs/heads/main [remote rejected] (pre-receive hook declined)",
		},
		"a protected branch": {
			failed + "hint: see the rules.\n!\tabc:refs/heads/main\t[remote rejected] (protected branch hook declined)\nDone\nremote: error: GH006: Protected branch update failed.\nremote: \nremote: - Changes must be made through a pull request.",
			"remote: error: GH006: Protected branch update failed. remote: - Changes must be made through a pull request. ! abc:refs/heads/main [remote rejected] (protected branch hook declined) hint: see the rules.",
		},
		"no word of the server's": {
			"hint: Updates were rejected.\n" + failed + " ! [rejected] abc -> main (non-fast-forward)",
			"! [rejected] abc -> main (non-fast-forward) hint: Updates were rejected.",
		},
		"the server's words and no ref": {
			"fatal: unable to access it: The requested URL returned error: 403\nremote: Permission denied to x.\n" + failed,
			"remote: Permission denied to x. fatal: unable to access it: The requested URL returned error: 403",
		},
		"nothing better than git's own": {
			"error: failed to push some refs to '/srv/plant.git'\nfatal: permission denied",
			"fatal: permission denied error: failed to push some refs to '/srv/plant.git'",
		},
		"over 300 bytes": {
			failed + "remote: permission denied " + strings.Repeat("abcdefghi ", 40),
			"remote: permission denied " + strings.Repeat("abcdefghi ", 26) + "abcdefghi…",
		},
	} {
		ref, ok := refusal(&gitErr{text: c.in}).(*builder.RefusedError)
		if !ok || ref.Why != c.want {
			t.Errorf("%s: %v\n got %+v\nwant %q", name, ok, ref, c.want)
		}
	}
}

// The same with a real git and a hook that says why.
func TestARefusedPushTellsTheHooksWords(t *testing.T) {
	f := newFixture(t, nil)
	c := f.commit(t, "", "a", "one")
	if err := os.WriteFile(filepath.Join(f.remote, "hooks", "pre-receive"), []byte("#!/bin/sh\necho 'Changes are frozen on this server today.' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var ref *builder.RefusedError
	if err := f.r.PushBranch(ctx, id1, c); !errors.As(err, &ref) {
		t.Fatalf("%v", err)
	}
	if !strings.HasPrefix(ref.Why, "remote: Changes are frozen on this server today. ! ") || !strings.Contains(ref.Why, "pre-receive hook declined") || strings.Contains(ref.Why, "remote.git") {
		t.Errorf("%q", ref.Why)
	}
}

// What an instance needs before it signs that it builds: nothing moves for the look, and each thing that is missing says so.
func TestMayLead(t *testing.T) {
	g := newGoFixture(t, twoInstances)
	if err := g.r.PushMain(ctx, g.main); err != nil {
		t.Fatal(err)
	}
	tip, before := g.at(goRef), g.server("for-each-ref")
	ci := &ghFake{}
	srv := httptest.NewServer(ci)
	defer srv.Close()
	cfg := g.r.cfg
	cfg.NoCI, cfg.Checks, cfg.APIBase, cfg.Repo = false, []string{"gate"}, srv.URL, "acme/plant"
	with, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]*Remote{"without a CI": g.r, "with one": with} {
		if main, err := r.MayLead(ctx, tip); err != nil || main != g.main {
			t.Errorf("%s: %q %v", name, main, err)
		}
	}
	if len(ci.seen) != 1 || !strings.Contains(ci.seen[0].URL.Path, g.main) {
		t.Errorf("the CI was asked %d times", len(ci.seen))
	}
	for _, status := range []int{401, 500} { // one that only doesn't answer now refuses too: nobody knows whether it ever will
		ci.mu.Lock()
		ci.status = status
		ci.mu.Unlock()
		if _, err := with.MayLead(ctx, tip); err == nil || !strings.Contains(err.Error(), "the CI can't be asked") {
			t.Errorf("a CI that answers %d: %v", status, err)
		}
	}
	if _, err := g.r.MayLead(ctx, g.main); err == nil || !strings.Contains(err.Error(), "can't push") {
		t.Errorf("over another go-ahead than the server's: %v", err)
	}
	if now := g.server("for-each-ref"); now != before {
		t.Errorf("the look moved %q to %q", before, now)
	}
	cfg = g.r.cfg
	cfg.URL = "file://" + filepath.Join(t.TempDir(), "none.git")
	if gone, err := New(cfg); err != nil {
		t.Fatal(err)
	} else if _, err := gone.MayLead(ctx, tip); err == nil {
		t.Error("a server that isn't there")
	}
}
