package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/remote/standin"
	"github.com/joyautomation/cuttle/internal/store"
)

// The git server is down when a bad change has to go. A person puts the approved revert on
// the plant from its card, all over HTTP. It stays there over a restart, holds back the next
// change, and goes to the server by itself once that is back.
func TestARevertGoesOntoThePlantBeforeItsPush(t *testing.T) {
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
	stand := standin.New(standin.Config{Remote: remoteDir, Repo: "acme/plant", Check: "cuttle-gate",
		Token: e2eToken, Delay: 100 * time.Millisecond, Logf: func(string, ...any) {}})
	var down atomic.Bool
	ci := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			panic(http.ErrAbortHandler) // no answer
		}
		stand.ServeHTTP(w, r)
	}))
	defer ci.Close()
	args := []string{"--fake-agent", e.script("agent", agentEdits), "--remote", "file://" + remoteDir, "--remote-token-file", tokenFile,
		"--remote-ci-api", ci.URL, "--remote-ci-repo", "acme/plant", "--remote-ci-check", "cuttle-gate", "--remote-ci-poll", "500ms"}
	var srv *proc
	var c *client
	serve := func() {
		t.Helper()
		if srv != nil {
			srv.cmd.Process.Signal(syscall.SIGTERM)
			<-srv.done
			e.session = nil
		}
		srv = e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, args...)
	}
	post := func(path string, body any, want int) []byte {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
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
	change := func() (id string) { c, id = e.fileRequestText("make the lift faster"); return id }

	serve()
	bad := change()
	approve(bad)
	badMerge := until(bad, "applied", applied).Merge
	var made api.CreateResponse
	if err := json.Unmarshal(post(bad+"/revert", struct{}{}, http.StatusCreated), &made); err != nil {
		t.Fatal(err)
	}
	rv := made.ID
	until(rv, "in review", func(d api.Detail) bool { return d.State == store.Review })

	// Down: its CI gives no answer, and a push of main dies at its side.
	hook := filepath.Join(remoteDir, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nwhile read old new ref; do [ \"$ref\" = refs/heads/main ] && kill -9 $PPID; done\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	down.Store(true)
	approve(rv)
	d := until(rv, "waits for the server", func(d api.Detail) bool { return d.ApplyNow != nil && d.ApplyNow.Why == store.TroubleDown })
	if !slices.Contains(d.Can, api.CanApplyNow) || len(d.ApplyNow.Along) != 0 {
		t.Fatalf("offer %+v, can %v", d.ApplyNow, d.Can)
	}
	lift(badMerge)
	old := api.ApplyNowBody{Round: d.ApplyNow.Round, Commit: d.ApplyNow.Commit, Tree: d.ApplyNow.Tree, At: d.ApplyNow.At, Why: d.ApplyNow.Why, Along: []string{"r-other"}}
	post(rv+"/apply-now", old, http.StatusConflict)
	post(rv+"/apply-now", d.ApplyNow, http.StatusOK) // as it came
	ahead := func(d api.Detail) bool {
		return d.State == store.Applying && d.Decision.ApplyNow.AppliedAt != nil && d.Remote.Trouble == store.TroubleDown
	}
	d = until(rv, "ahead of the server", ahead)
	rvMerge := d.Merge
	lift(rvMerge)
	if a := inst().Ahead; len(a) != 1 || a[0].Request != rv || !a[0].OK {
		t.Errorf("instance says %+v", a)
	}
	if got := gitOut(t, e.repo, "log", "-1", "--format=%B", rvMerge); !strings.Contains(got, "Cuttle-Sent-Before-Push: admin (at the click: remote down)") {
		t.Errorf("the merge says %q", got)
	}

	// A restart leaves it there, although the server still has the bad change.
	serve()
	next := change()
	approve(next)
	lift(rvMerge)
	if got := gitOut(t, remoteDir, "rev-parse", "main"); got != badMerge {
		t.Fatalf("the server has %s", got)
	}
	until(rv, "ahead of the server", ahead)
	until(next, "says what it waits for", func(d api.Detail) bool {
		return d.State == store.Approved && d.Remote != nil && d.Remote.Detail == "waits until the git server has the revert "+rv
	})

	down.Store(false)
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	d = until(rv, "applied", applied)
	if d.Merge != rvMerge || !d.Remote.MainPushed {
		t.Errorf("it ended with %s, %+v", d.Merge, d.Remote)
	}
	nextMerge := until(next, "applied", applied).Merge
	lift(nextMerge)
	if got := gitOut(t, remoteDir, "rev-list", "-3", "main"); got != fmt.Sprintf("%s\n%s\n%s", nextMerge, rvMerge, badMerge) {
		t.Errorf("the server has %s", got)
	}
	if a := inst().Ahead; len(a) != 0 {
		t.Errorf("after the push: %+v", a)
	}
}
