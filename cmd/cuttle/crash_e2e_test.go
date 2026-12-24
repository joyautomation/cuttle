package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// cuttle serve ends while it waits for a changed unit that never becomes healthy: it is
// killed, or told to stop. The next one puts the unit back on what it ran before, and ends
// the change with that.
func TestServeKilledInTheHealthWait(t *testing.T)  { endsInTheHealthWait(t, syscall.SIGKILL) }
func TestServeStoppedInTheHealthWait(t *testing.T) { endsInTheHealthWait(t, syscall.SIGTERM) }

func endsInTheHealthWait(t *testing.T, how syscall.Signal) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
	e.script("naut", servingNaut(t))
	args := []string{"--fake-agent", e.script("agent", agentEdits)}
	srv := e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, args...)
	var c *client
	until := func(id string, s store.State) (d api.Detail) {
		t.Helper()
		waitFor(t, id+" "+string(s), 90*time.Second, func() bool { d = c.detail(id); return d.State == s })
		return d
	}
	approved := func() (id string) {
		t.Helper()
		c, id = e.fileRequestText("make the lift faster")
		d := until(id, store.Review)
		if st, b := c.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json",
			strings.NewReader(fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q}`, d.Round, d.Commit, d.Tree))); st != http.StatusOK {
			t.Fatalf("approve %s: %d %s", id, st, b)
		}
		return id
	}
	good := until(approved(), store.Applied).Merge

	// What the unit has saved, and later what the change makes of it.
	saves := func(pid int, v string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join("/proc", fmt.Sprint(pid), "cwd", "retain.json"), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const before = `{"tags":{"SP":71.5}}`
	pids := controllers(t, e.state)
	if len(pids) != 1 {
		t.Fatalf("controllers %v", pids)
	}
	saves(pids[0], before)

	sick := approved()
	// Its controller runs: from here on serve waits 30 s for it.
	waitFor(t, "the change's controller", 60*time.Second, func() bool {
		for _, pid := range controllers(t, e.state) {
			b, _ := os.ReadFile(filepath.Join("/proc", fmt.Sprint(pid), "cwd", "programs", "main.st"))
			if strings.Count(string(b), "(* edited *)") >= 2 {
				saves(pid, `{"tags":{"SP":62}}`)
				return true
			}
		}
		return false
	})
	time.Sleep(time.Second)
	if d := c.detail(sick); d.State != store.Applying || d.Apply != nil {
		t.Fatalf("it isn't in the health wait: %s %+v", d.State, d.Apply)
	}
	at := time.Now()
	srv.cmd.Process.Signal(how)
	<-srv.done
	t.Logf("%v: serve ended after %v", how, time.Since(at).Round(100*time.Millisecond))
	if took := time.Since(at); took > 15*time.Second {
		t.Errorf("serve took %v to end", took)
	}
	e.session = nil

	srv = e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, args...)
	c, _ = e.fileRequestText("another")
	d := until(sick, store.ApplyFailed)
	if a := d.Apply; a == nil || !a.AtStart || len(a.Units) != 1 || !a.Units[0].RolledBack || a.Units[0].Commit != good {
		t.Errorf("the result: %+v", d.Apply)
	}
	var st api.InstanceStatus
	if code, b := c.do("GET", "/_cuttle/api/instance", "", nil); code != http.StatusOK || json.Unmarshal(b, &st) != nil {
		t.Fatalf("instance: %d %s", code, b)
	}
	if len(st.Units) != 1 || st.Units[0].Commit != good || !st.Units[0].Healthy {
		t.Errorf("the lift: %+v, want it well on %s", st.Units, good)
	}
	if n := strings.Count(srv.out.String(), "lift can't run "+d.Merge); n != 1 {
		t.Errorf("it was tried %d times:\n%s", n, srv.out)
	}
	if pids = controllers(t, e.state); len(pids) != 1 {
		t.Fatalf("controllers %v", pids)
	}
	// After a kill the values can be the change's: only a stop has time to put the copy back.
	if b, err := os.ReadFile(filepath.Join("/proc", fmt.Sprint(pids[0]), "cwd", "retain.json")); how == syscall.SIGTERM && (err != nil || string(b) != before) {
		t.Errorf("the lift runs on %s %v, want %s", b, err, before)
	}
}
