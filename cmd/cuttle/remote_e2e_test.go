package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/remote/standin"
	"github.com/joyautomation/cuttle/internal/store"
)

const e2eToken = "ghp_E2eSecretTokenValue0123456789abcdefgh"

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir", dir}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "HOME=/nonexistent"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v in %s: %v", args, dir, err)
	}
	return strings.TrimSpace(string(out))
}

// CI/CD mode through the real routes: a built cuttle
// serve with --remote, a person approving over HTTP, a real bare remote and
// the CI stand-in answering GitHub's check-runs call. Request 1 passes both
// gates and lands on both mains as one commit; request 2 passes Cuttle's
// gate and fails CI, so it goes back to review with both mains unmoved.
func TestRemoteModeEndToEnd(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
	e.script("naut", servingNaut(t))
	remoteDir := filepath.Join(e.tmp, "remote.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", remoteDir).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	tokenFile := filepath.Join(e.tmp, "remote.token")
	if err := os.WriteFile(tokenFile, []byte(e2eToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var ciLog strings.Builder
	ci := httptest.NewServer(standin.New(standin.Config{Remote: remoteDir, Repo: "acme/plant", Check: "cuttle-gate",
		Token: e2eToken, Delay: time.Second, Logf: func(f string, a ...any) { fmt.Fprintf(&ciLog, f+"\n", a...) }}))
	defer ci.Close()

	// One agent for both requests: a request that says "leave a TODO"
	// gets a TODO file, the other a clean edit.
	script := e.script("agent", `#!/bin/sh
B=$(cat)
echo '(* edited *)' >> units/lift/programs/main.st
case "$B" in *"leave a TODO"*) echo x > units/lift/notes.TODO ;; esac
echo '@cost 0.01'
`)
	srv := e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", script,
		"--remote", "file://"+remoteDir, "--remote-token-file", tokenFile,
		"--remote-ci-api", ci.URL, "--remote-ci-repo", "acme/plant", "--remote-ci-check", "cuttle-gate",
		"--remote-ci-poll", "500ms", "--remote-ci-start", "20s", "--remote-ci-timeout", "2m")

	c, id1 := e.fileRequestText("make the lift faster")
	var d api.Detail
	waitFor(t, id1+" in review", 90*time.Second, func() bool { d = c.detail(id1); return d.State == store.Review })
	main0 := gitOut(t, e.repo, "rev-parse", "main")
	if st, b := c.do("POST", "/_cuttle/api/requests/"+id1+"/approve", "application/json",
		strings.NewReader(fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q}`, d.Round, d.Commit, d.Tree))); st != 200 {
		t.Fatalf("approve: %d %s", st, b)
	}
	// While CI runs, the card says so, and neither main has the merge.
	waitFor(t, "the request to wait for CI", 60*time.Second, func() bool {
		d = c.detail(id1)
		return d.State == store.Approved && d.Remote != nil && d.Remote.Phase == store.RemoteWaiting
	})
	if d.Remote.Staged == "" || gitOut(t, e.repo, "rev-parse", "main") != main0 {
		t.Fatalf("while waiting: %+v", d.Remote)
	}
	if got := gitOut(t, remoteDir, "rev-parse", "refs/heads/cuttle/"+id1); got != d.Remote.Staged {
		t.Errorf("remote branch %s, staged %s", got, d.Remote.Staged)
	}
	staged := d.Remote.Staged
	waitFor(t, id1+" applied", 90*time.Second, func() bool { d = c.detail(id1); return d.State == store.Applied || d.State == store.ApplyFailed })
	if d.State != store.Applied || d.Merge != staged {
		t.Fatalf("%s: merge %s, staged %s", d.State, d.Merge, staged)
	}
	if got := gitOut(t, e.repo, "rev-parse", "main"); got != staged {
		t.Errorf("Cuttle's main %s", got)
	}
	if got := gitOut(t, remoteDir, "rev-parse", "refs/heads/main"); got != staged {
		t.Errorf("the remote's main %s, want the commit CI saw, %s", got, staged)
	}
	if !d.Remote.MainPushed {
		t.Errorf("remote %+v", d.Remote)
	}

	// Request 2 fails the stand-in's rule.
	_, id2 := e.fileRequestText("make the lift slower and leave a TODO")
	waitFor(t, id2+" in review", 90*time.Second, func() bool { d = c.detail(id2); return d.State == store.Review })
	main1 := gitOut(t, e.repo, "rev-parse", "main")
	if st, b := c.do("POST", "/_cuttle/api/requests/"+id2+"/approve", "application/json",
		strings.NewReader(fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q}`, d.Round, d.Commit, d.Tree))); st != 200 {
		t.Fatalf("approve 2: %d %s", st, b)
	}
	waitFor(t, id2+" back in review", 90*time.Second, func() bool {
		d = c.detail(id2)
		return d.State == store.Review && d.Remote != nil && d.Remote.Phase == store.RemoteFailed
	})
	red := false
	for _, f := range d.Flags {
		red = red || f.Kind == store.FlagCIFailed && f.Severity == store.Red
	}
	if !red || !strings.Contains(d.Remote.Detail, "failure") && !strings.Contains(d.Remote.Detail, "cuttle-gate") {
		t.Errorf("flags %+v remote %+v", d.Flags, d.Remote)
	}
	if gitOut(t, e.repo, "rev-parse", "main") != main1 || gitOut(t, remoteDir, "rev-parse", "refs/heads/main") != staged {
		t.Error("a failed CI moved a main")
	}
	if out := gitOut(t, remoteDir, "for-each-ref", "refs/heads/cuttle/"); out != "" {
		t.Errorf("a branch was left on the remote: %s", out)
	}

	// The token is nowhere serve could have written it.
	for _, s := range []string{srv.out.String(), ciLog.String()} {
		if strings.Contains(s, e2eToken) {
			t.Error("the token is in a log")
		}
	}
	err := filepath.Walk(e.state, func(p string, fi os.FileInfo, err error) error {
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > 8<<20 {
			return nil
		}
		if b, _ := os.ReadFile(p); strings.Contains(string(b), e2eToken) {
			t.Errorf("the token is in state: %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if out := gitOut(t, e.repo, "log", "--all", "-p"); strings.Contains(out, e2eToken) {
		t.Error("the token is in the system repo")
	}
	for _, id := range []string{id1, id2} {
		if _, b := c.do("GET", "/_cuttle/api/requests/"+id, "", nil); strings.Contains(string(b), e2eToken) {
			t.Errorf("the token is on the card of %s", id)
		}
	}
}

// Fail closed: CI/CD mode with no named check, or a
// remote-* flag without --remote, or a token anyone can read, never starts.
func TestRemoteFlagsFailClosed(t *testing.T) {
	tmp := t.TempDir()
	tok := filepath.Join(tmp, "tok")
	os.WriteFile(tok, []byte(e2eToken), 0o600)
	loose := filepath.Join(tmp, "loose")
	os.WriteFile(loose, []byte(e2eToken), 0o644)
	for name, args := range map[string][]string{
		"no check":          {"--remote", "https://github.com/a/b", "--remote-token-file", tok},
		"no token":          {"--remote", "https://github.com/a/b", "--remote-ci-check", "g"},
		"loose token":       {"--remote", "https://github.com/a/b", "--remote-token-file", loose, "--remote-ci-check", "g"},
		"flag without url":  {"--remote-ci-check", "g"},
		"token without url": {"--remote-token-file", tok},
		"secret in the url": {"--remote", "https://u:" + e2eToken + "@github.com/a/b", "--remote-token-file", tok, "--remote-ci-check", "g"},
		"ssh":               {"--remote", "ssh://git@github.com/a/b", "--remote-token-file", tok, "--remote-ci-check", "g"},
	} {
		fs := newFlagSetForTest()
		rf := addRemoteFlags(fs)
		if err := fs.Parse(args); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if r, _, err := rf.build(fs, tmp, tmp); err == nil || r != nil {
			t.Errorf("%s: started (%v)", name, err)
		}
	}
	fs := newFlagSetForTest()
	rf := addRemoteFlags(fs)
	fs.Parse(nil)
	if r, _, err := rf.build(fs, tmp, tmp); r != nil || err != nil {
		t.Errorf("no remote flags: %v %v", r, err)
	}
}

func newFlagSetForTest() *flag.FlagSet {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// fileRequestText is fileRequest with the request's own text, on the
// session of e.fileRequest's first call.
func (e *e2e) fileRequestText(text string) (*client, string) {
	t := e.t
	t.Helper()
	if e.session == nil {
		jar, _ := cookiejar.New(nil)
		e.session = &client{t: t, origin: e.origin, hc: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
		if st, b := e.session.do(http.MethodPost, "/_cuttle/login", "application/json", strings.NewReader(`{"token":"`+e.frontToken+`"}`)); st != http.StatusNoContent {
			t.Fatalf("login: %d %s", st, b)
		}
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("text", text)
	mw.WriteField("where", `{"page":"/"}`)
	mw.Close()
	st, b := e.session.do(http.MethodPost, "/_cuttle/api/requests", mw.FormDataContentType(), &body)
	var created api.CreateResponse
	if st != http.StatusCreated || json.Unmarshal(b, &created) != nil || created.ID == "" {
		t.Fatalf("create: %d %s", st, b)
	}
	return e.session, created.ID
}

// F2: `cuttle serve` starts the plant through startPlant: with a remote that
// can't be asked it still comes up, and says which commit it chose and why.
func TestServeStartsWhenTheRemoteIsDown(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
	e.script("naut", servingNaut(t))
	tokenFile := filepath.Join(e.tmp, "remote.token")
	if err := os.WriteFile(tokenFile, []byte(e2eToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", e.script("agent", "#!/bin/sh\ncat >/dev/null\necho '@cost 0.01'\n"),
		"--remote", "file://"+filepath.Join(e.tmp, "no-such-remote.git"), "--remote-token-file", tokenFile,
		"--remote-ci-api", "http://127.0.0.1:1", "--remote-ci-repo", "acme/plant", "--remote-ci-check", "cuttle-gate")
	waitFor(t, "the start log", 30*time.Second, func() bool {
		return strings.Contains(srv.out.String(), "the remote can't be asked") && strings.Contains(srv.out.String(), "no request ever went through the remote")
	})
	if strings.Contains(srv.out.String(), e2eToken) {
		t.Error("the token is in serve's output")
	}
}
