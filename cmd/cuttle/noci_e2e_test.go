package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// A git server without CI, through the real routes: a built cuttle serve with
// --remote-no-ci and a bare file:// remote, whose pre-receive hook holds or
// refuses a push. An approval lands on both mains; serve killed while its branch,
// or then main, is being pushed finishes it after a restart; a refused push of
// the branch goes back to review with both mains unmoved, and a refused push of
// main is not applied. Nothing the card says speaks of CI.
func TestRemoteWithoutCIEndToEnd(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
	e.script("naut", servingNaut(t))
	remoteDir := filepath.Join(e.tmp, "remote.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", remoteDir).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	// hold-branch, hold-main: a push of that kind waits, and says that it does.
	// refuse-branch, refuse-main: it is refused.
	hook := `#!/bin/sh
D=` + e.tmp + `
while read old new ref; do
	case "$ref" in
	refs/heads/main) k=main ;;
	*) k=branch ;;
	esac
	case "$new" in *[!0]*) ;; *) continue ;; esac
	if [ -e $D/refuse-$k ]; then echo "no $k here" >&2; exit 1; fi
	if [ -e $D/hold-$k ]; then
		: > $D/held-$k
		while [ -e $D/hold-$k ]; do sleep 0.1; done
	fi
done
`
	if err := os.WriteFile(filepath.Join(remoteDir, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	set := func(name string) {
		if err := os.WriteFile(filepath.Join(e.tmp, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	unset := func(name string) { os.Remove(filepath.Join(e.tmp, name)) }
	tokenFile := filepath.Join(e.tmp, "remote.token")
	if err := os.WriteFile(tokenFile, []byte(e2eToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A note, not the program: servingNaut is sick once that was edited twice.
	script := e.script("agent", "#!/bin/sh\ncat >/dev/null\ndate +%s%N >> units/lift/NOTES.md\necho '@cost 0.01'\n")
	up := func() *proc {
		e.session = nil // a new port each time
		return e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", script,
			"--remote", "file://"+remoteDir, "--remote-token-file", tokenFile, "--remote-no-ci")
	}
	kill := func(p *proc) {
		syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL) // with the push and its hook
		<-p.done
	}
	srv := up()

	ciRe := regexp.MustCompile(`\bCI\b`)
	var c *client
	var d api.Detail
	until := func(id, what string, ok func(api.Detail) bool) {
		t.Helper()
		waitFor(t, id+" "+what, 90*time.Second, func() bool {
			d = c.detail(id)
			_, b := c.do("GET", "/_cuttle/api/requests/"+id, "", nil)
			if m := ciRe.FindIndex(b); m != nil {
				t.Fatalf("%s: the card speaks of CI: …%s…", id, b[max(0, m[0]-200):min(len(b), m[1]+200)])
			}
			return ok(d)
		})
	}
	approve := func(text string) string {
		t.Helper()
		var id string
		c, id = e.fileRequestText(text)
		until(id, "in review", func(d api.Detail) bool { return d.State == store.Review })
		if st, b := c.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json",
			strings.NewReader(fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q}`, d.Round, d.Commit, d.Tree))); st != 200 {
			t.Fatalf("approve %s: %d %s", id, st, b)
		}
		return id
	}
	applied := func(id string) {
		t.Helper()
		until(id, "applied", func(d api.Detail) bool { return d.State == store.Applied || d.State == store.ApplyFailed })
		if d.State != store.Applied || d.Remote == nil || !d.Remote.MainPushed || !d.Remote.NoCI {
			t.Fatalf("%s: %s %+v %+v\n%s", id, d.State, d.Remote, d.Apply, srv.out.String())
		}
		for _, dir := range []string{e.repo, remoteDir} {
			if got := gitOut(t, dir, "rev-parse", "refs/heads/main"); got != d.Merge {
				t.Errorf("%s: main of %s is %s, want %s", id, dir, got, d.Merge)
			}
		}
	}
	exists := func(name string) func() bool {
		return func() bool { _, err := os.Stat(filepath.Join(e.tmp, name)); return err == nil }
	}

	applied(approve("an edit"))

	// Killed while the branch is pushed, and then while main is.
	for _, k := range []string{"branch", "main"} {
		set("hold-" + k)
		before := gitOut(t, remoteDir, "rev-parse", "refs/heads/main")
		id := approve("an edit, held at " + k)
		waitFor(t, "the push of "+k, 90*time.Second, exists("held-"+k))
		kill(srv) // while the hook still holds the push
		if got := gitOut(t, remoteDir, "rev-parse", "refs/heads/main"); got != before {
			t.Fatalf("held at %s: the remote's main moved to %s", k, got)
		}
		unset("hold-" + k)
		unset("held-" + k)
		srv = up()
		c, _ = e.fileRequestText("only to sign in again")
		applied(id)
	}

	// A refused branch: back to review, neither main moved.
	set("refuse-branch")
	local, held := gitOut(t, e.repo, "rev-parse", "main"), gitOut(t, remoteDir, "rev-parse", "refs/heads/main")
	id := approve("an edit the server won't take")
	until(id, "back in review", func(d api.Detail) bool { return d.State == store.Review && d.Remote != nil })
	refused := false
	for _, f := range d.Flags {
		refused = refused || f.Kind == store.FlagRemoteRefused
	}
	if !refused || !strings.Contains(d.Remote.Detail, "no branch here") {
		t.Errorf("flags %+v remote %+v", d.Flags, d.Remote)
	}
	if gitOut(t, e.repo, "rev-parse", "main") != local || gitOut(t, remoteDir, "rev-parse", "refs/heads/main") != held {
		t.Error("a refused branch moved a main")
	}
	unset("refuse-branch")

	// A refused main: merged here, never applied.
	set("refuse-main")
	id = approve("an edit that main won't take")
	until(id, "ended", func(d api.Detail) bool { return d.State == store.ApplyFailed || d.State == store.Applied })
	if d.State != store.ApplyFailed || d.Apply != nil && d.Apply.OK || d.Remote.MainPushed || !strings.Contains(d.Remote.Detail, "no main here") {
		t.Errorf("%s: %+v %+v", d.State, d.Apply, d.Remote)
	}
	if gitOut(t, remoteDir, "rev-parse", "refs/heads/main") != held {
		t.Error("the remote's main moved")
	}
	if strings.Contains(srv.out.String(), e2eToken) {
		t.Error("the token is in the log")
	}
}
