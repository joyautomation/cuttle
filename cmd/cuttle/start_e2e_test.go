package main

import (
	"encoding/json"
	"fmt"
	"net/http"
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

// A change is undone while cuttle serve runs without --remote, and the git server still has
// the change. Started again with --remote the plant stays on the revert, which says so until
// the next change takes it to the server. Then a change that its unit can't run: started
// again, the unit runs what it ran.
func TestRestartsKeepWhatThePlantRuns(t *testing.T) {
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
	ci := httptest.NewServer(standin.New(standin.Config{Remote: remoteDir, Repo: "acme/plant", Check: "cuttle-gate",
		Token: e2eToken, Delay: 100 * time.Millisecond, Logf: func(string, ...any) {}}))
	defer ci.Close()
	args := []string{"--fake-agent", e.script("agent", agentEdits)}
	with := append(args[:2:2], "--remote", "file://"+remoteDir, "--remote-token-file", tokenFile,
		"--remote-ci-api", ci.URL, "--remote-ci-repo", "acme/plant", "--remote-ci-check", "cuttle-gate", "--remote-ci-poll", "500ms")

	var srv *proc
	var c *client
	serve := func(args []string) {
		t.Helper()
		if srv != nil {
			srv.cmd.Process.Signal(syscall.SIGTERM)
			<-srv.done
			e.session = nil
		}
		srv = e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, args...)
	}
	until := func(id string, s store.State) (d api.Detail) {
		t.Helper()
		waitFor(t, id+" "+string(s), 90*time.Second, func() bool { d = c.detail(id); return d.State == s })
		return d
	}
	approve := func(id string) {
		t.Helper()
		d := until(id, store.Review)
		if st, b := c.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json",
			strings.NewReader(fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q}`, d.Round, d.Commit, d.Tree))); st != http.StatusOK {
			t.Fatalf("approve %s: %d %s", id, st, b)
		}
	}
	land := func(id string, s store.State) string {
		t.Helper()
		approve(id)
		return until(id, s).Merge
	}
	change := func() (id string) { c, id = e.fileRequestText("make the lift faster"); return id }
	inst := func() (st api.InstanceStatus) {
		t.Helper()
		if code, b := c.do("GET", "/_cuttle/api/instance", "", nil); code != http.StatusOK || json.Unmarshal(b, &st) != nil {
			t.Fatalf("instance: %d %s", code, b)
		}
		return st
	}
	lift := func(want string) {
		t.Helper()
		if u := inst().Units; len(u) != 1 || u[0].Commit != want || !u[0].Healthy {
			t.Fatalf("lift: %+v, want it on %s", u, want)
		}
	}
	last := func() string {
		b, _ := os.ReadFile(filepath.Join(e.state, "last-applied"))
		return strings.TrimSpace(string(b))
	}

	serve(args)
	bad := change()
	badMerge := land(bad, store.Applied)
	if out, err := exec.Command("git", "--git-dir", e.repo, "push", "-q", remoteDir, "main").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	st, b := c.do("POST", "/_cuttle/api/requests/"+bad+"/revert", "application/json", strings.NewReader("{}"))
	var made api.CreateResponse
	if json.Unmarshal(b, &made) != nil || made.ID == "" {
		t.Fatalf("revert: %d %s", st, b)
	}
	rv := made.ID
	rvMerge := land(rv, store.Applied)
	if last() != rvMerge {
		t.Fatalf("last-applied has %q", last())
	}

	serve(with)
	waiting := change() // logs in
	lift(rvMerge)
	v := inst().UnpushedRevert
	if v == nil || v.Request != rv || v.Commit != rvMerge || v.Why != api.UnpushedBehind || len(v.Along)+len(v.WentBack) != 0 {
		t.Fatalf("instance says %+v", v)
	}
	if ev := c.events(rv).Events; len(ev) == 0 || !strings.Contains(ev[len(ev)-1].Text, "The git server doesn't have it") {
		t.Errorf("the revert's activity: %+v", ev)
	}
	if got := gitOut(t, remoteDir, "rev-parse", "main"); got != badMerge {
		t.Fatalf("the start pushed %s", got)
	}
	next := land(waiting, store.Applied)
	if v := inst().UnpushedRevert; v != nil {
		t.Errorf("after the push: %+v", v)
	}
	if got := gitOut(t, remoteDir, "rev-list", "-3", "main"); got != next+"\n"+rvMerge+"\n"+badMerge {
		t.Errorf("the server has %s", got)
	}

	// A second edit makes the lift sick: it is put back, and stays so over a restart, which
	// doesn't try it again.
	sick := change()
	sickMerge := land(sick, store.ApplyFailed)
	lift(next)
	serve(with)
	change()
	lift(next)
	if f := inst().StartFailed; len(f) != 1 || f[0] != (api.StartFailed{Unit: "lift", Commit: next, Request: sick, NotTried: true}) {
		t.Errorf("start_failed %+v", f)
	}
	if last() != next || !strings.Contains(srv.out.String(), "this start, on "+sickMerge+", doesn't try it again") || strings.Contains(srv.out.String(), "lift can't run") {
		t.Errorf("last-applied %s", last())
	}

	// The server's side of a push of main dies: that is no refusal, so the next merge waits,
	// applied nowhere. Started without the server, on that merge, the lift runs what it ran.
	hookFile := filepath.Join(remoteDir, "hooks", "pre-receive")
	dies := "#!/bin/sh\nwhile read old new ref; do [ \"$ref\" = refs/heads/main ] && kill -9 $PPID; done\nexit 0\n"
	if err := os.WriteFile(hookFile, []byte(dies), 0o755); err != nil {
		t.Fatal(err)
	}
	waits := change()
	approve(waits)
	waitFor(t, "the push waits", 90*time.Second, func() bool {
		d := c.detail(waits)
		return d.State == store.Applying && d.Remote != nil && strings.Contains(d.Remote.Detail, "push pending")
	})
	if d := c.detail(waits); d.Apply != nil {
		t.Fatalf("it was applied: %+v", d.Apply)
	}
	serve(args)
	change()
	lift(next)
	if f := inst().StartFailed; len(f) != 1 || f[0] != (api.StartFailed{Unit: "lift", Commit: next, Request: sick, NotTried: true}) {
		t.Errorf("start_failed %+v", f)
	}
	until(waits, store.ApplyFailed) // without a remote it gives up
	serve(with)

	// Main is protected at the server from now on: the next change is merged and applied
	// nowhere either.
	hook := "#!/bin/sh\nwhile read old new ref; do [ \"$ref\" = refs/heads/main ] && { echo 'protected branch' >&2; exit 1; }; done\nexit 0\n"
	if err := os.WriteFile(hookFile, []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	refused := change()
	refusedMerge := land(refused, store.ApplyFailed)
	if a := c.detail(refused).Apply; a == nil || len(a.Units) != 0 {
		t.Fatalf("it was applied: %+v", a)
	}
	lift(next)
	serve(args)
	change()
	lift(next)
	if f := inst().StartFailed; len(f) != 1 || f[0] != (api.StartFailed{Unit: "lift", Commit: next, Request: sick, NotTried: true}) {
		t.Errorf("start_failed %+v", f)
	}
	if !strings.Contains(srv.out.String(), "this start, on "+refusedMerge) {
		t.Errorf("it didn't start on %s", refusedMerge)
	}

	// Say that merge once ran everywhere. A start on the server's commit goes below it, and
	// the lift didn't take that one either: it isn't noted as what ran everywhere any more.
	if err := os.WriteFile(filepath.Join(e.state, "last-applied"), []byte(refusedMerge+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	serve(with)
	change()
	lift(next)
	if last() != "" || !strings.Contains(srv.out.String(), "this start, on "+sickMerge) {
		t.Errorf("last-applied has %q", last())
	}
}
