package main

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/remote/standin"
	"github.com/joyautomation/cuttle/internal/store"
)

// A revert doesn't get through at the git server, over a restart too. Somebody pastes the
// line from its card into a clone made over the wire, and the revert ends by itself.
func TestTheCommandsOnTheCardLetARevertThrough(t *testing.T) {
	for _, name := range []string{"main is protected", "main was replaced"} {
		t.Run(name, func(t *testing.T) {
			replaced := name == "main was replaced"
			e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
			e.script("naut", servingNaut(t))
			env := []string{"PATH=/usr/bin:/bin", "HOME=" + e.tmp, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "MAY=1",
				"GIT_AUTHOR_NAME=x", "GIT_AUTHOR_EMAIL=x@example.com", "GIT_COMMITTER_NAME=x", "GIT_COMMITTER_EMAIL=x@example.com"}
			sh := func(dir, line string) string {
				t.Helper()
				cmd := exec.Command("/bin/sh", "-c", line+"\n")
				cmd.Dir, cmd.Env = dir, env
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%s: %v %s", line, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			remoteDir := filepath.Join(e.tmp, "remote.git")
			sh(e.tmp, "git init -q --bare -b main remote.git")
			tokenFile := filepath.Join(e.tmp, "remote.token")
			if err := os.WriteFile(tokenFile, []byte(e2eToken+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			ci := httptest.NewServer(standin.New(standin.Config{Remote: remoteDir, Repo: "acme/plant", Check: "cuttle-gate",
				Token: e2eToken, Delay: 100 * time.Millisecond, Logf: func(string, ...any) {}}))
			defer ci.Close()
			var srv *proc
			var c *client
			serve := func() {
				t.Helper()
				again := srv != nil
				if again {
					srv.cmd.Process.Signal(syscall.SIGTERM)
					<-srv.done
				}
				srv = e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", e.script("agent", agentEdits), "--remote", "file://"+remoteDir, "--remote-token-file", tokenFile,
					"--remote-ci-api", ci.URL, "--remote-ci-repo", "acme/plant", "--remote-ci-check", "cuttle-gate", "--remote-ci-poll", "500ms")
				if again { // sign in at the new address
					jar, _ := cookiejar.New(nil)
					c = &client{t: t, origin: e.origin, hc: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
					e.session = c
					if st, b := c.do(http.MethodPost, "/_cuttle/login", "application/json", strings.NewReader(`{"token":"`+e.frontToken+`"}`)); st != http.StatusNoContent {
						t.Fatalf("login: %d %s", st, b)
					}
				}
			}
			post := func(path string, body any, want int) []byte {
				t.Helper()
				b, _ := json.Marshal(body)
				st, out := c.do("POST", "/_cuttle/api/requests/"+path, "application/json", strings.NewReader(string(b)))
				if st != want {
					t.Fatalf("%s: %d %s", path, st, out)
				}
				return out
			}
			until := func(id, what string, ok func(api.Detail) bool) (d api.Detail) {
				t.Helper()
				waitFor(t, id+" "+what, 90*time.Second, func() bool { d = c.detail(id); return ok(d) })
				return d
			}
			approve := func(id string) {
				t.Helper()
				d := until(id, "in review", func(d api.Detail) bool { return d.State == store.Review })
				post(id+"/approve", api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree}, http.StatusOK)
			}
			applied := func(d api.Detail) bool { return d.State == store.Applied }

			serve()
			var bad string
			c, bad = e.fileRequestText("make the lift faster")
			approve(bad)
			until(bad, "applied", applied)
			var made api.CreateResponse
			if err := json.Unmarshal(post(bad+"/revert", struct{}{}, http.StatusCreated), &made); err != nil {
				t.Fatal(err)
			}
			rv := made.ID
			until(rv, "in review", func(d api.Detail) bool { return d.State == store.Review })

			theirs, trouble, state := "", store.TroubleRefused, store.Applying
			if replaced {
				trouble, state = store.TroubleDiverged, store.Approved
				sh(e.tmp, "git init -q -b main other && cd other && echo hand > hand.txt && git add . && git commit -q -m hand && git push -q -f file://"+remoteDir+" main")
				theirs = sh(remoteDir, "git rev-parse refs/heads/main")
			} else {
				hook := "#!/bin/sh\n[ \"$1\" != refs/heads/main ] || [ -n \"$MAY\" ] || { echo protected branch >&2; exit 1; }\n"
				if err := os.WriteFile(filepath.Join(remoteDir, "hooks", "update"), []byte(hook), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			approve(rv)
			waits := func(d api.Detail) bool {
				return d.State == state && d.Remote != nil && d.Remote.Trouble == trouble && d.GitFix != ""
			}
			until(rv, "waits, with the commands", waits)
			serve()
			d := until(rv, "waits, with the commands, after a restart", waits)

			sh(e.tmp, "git clone -q --no-local file://"+remoteDir+" clone")
			for _, one := range strings.Split(d.GitFix, " && ") {
				if !strings.HasPrefix(one, "git ") || strings.ContainsAny(one, ";&|`$<>\"'\\\n") {
					t.Errorf("a command with shell signs: %q", one)
				}
			}
			sh(filepath.Join(e.tmp, "clone"), d.GitFix)
			d = until(rv, "applied", applied)
			if got := sh(remoteDir, "git rev-parse refs/heads/main"); got != d.Merge || !d.Remote.MainPushed || d.GitFix != "" || d.Remote.Trouble != "" {
				t.Errorf("the server's main is %s; the revert ended with %s, %+v, %q", got, d.Merge, d.Remote, d.GitFix)
			}
			if replaced {
				if got := sh(remoteDir, "git rev-parse refs/heads/by-hand-"+theirs[:12]); got != theirs {
					t.Errorf("what was put on main by hand is lost: %s", got)
				}
			}
			waitFor(t, "the revert's branch is gone", 10*time.Second, func() bool {
				return sh(remoteDir, "git for-each-ref refs/heads/cuttle") == ""
			})
		})
	}
}
