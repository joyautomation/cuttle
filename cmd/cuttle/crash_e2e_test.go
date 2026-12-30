package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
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
func TestServeKilledInTheHealthWait(t *testing.T)  { endsInTheApply(t, syscall.SIGKILL, false, true) }
func TestServeStoppedInTheHealthWait(t *testing.T) { endsInTheApply(t, syscall.SIGTERM, false, true) }

// The same when it is told to stop before the apply touches a unit, while it reads system.yaml.
func TestServeStoppedBeforeTheFirstUnit(t *testing.T) { endsInTheApply(t, syscall.SIGTERM, true, true) }

// And with a unit that has no place to save in: it goes back the same way, and gets no file.
func TestServeKilledWithAUnitThatSavesNothing(t *testing.T) {
	endsInTheApply(t, syscall.SIGKILL, false, false)
}

// slowGit is a PATH whose git takes a second for a whole tree (an export) once flag is there,
// and notes in hits which one.
func slowGit(t *testing.T) (path, flag, hits string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	flag, hits = filepath.Join(dir, "flag"), filepath.Join(dir, "hits")
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(fmt.Sprintf(`#!/bin/sh
if [ -e %q ]; then case "$*" in *"ls-tree -r -z --full-tree"*) echo "$*" >> %q; sleep 1 ;; esac; fi
exec %q "$@"
`, flag, hits, git)), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir + ":" + os.Getenv("PATH"), flag, hits
}

func endsInTheApply(t *testing.T, how syscall.Signal, early, place bool) {
	manifest := "name: lift\n"
	if place {
		manifest += "retain: {}\n"
	}
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n",
		map[string]string{"units/lift/nautilus.yaml": manifest})
	e.script("naut", servingNaut(t))
	args := []string{"--fake-agent", e.script("agent", agentEdits)}
	env := []string{"CUTTLE_DEV_UNSAFE=1"}
	var flag, hits string
	if early {
		var path string
		path, flag, hits = slowGit(t)
		env = append(env, "PATH="+path)
	}
	srv := e.serve(env, args...)
	var c *client
	until := func(id string, s store.State) (d api.Detail) {
		t.Helper()
		waitFor(t, id+" "+string(s), 90*time.Second, func() bool { d = c.detail(id); return d.State == s })
		return d
	}
	slow := false
	approved := func() (id string) {
		t.Helper()
		c, id = e.fileRequestText("make the lift faster")
		d := until(id, store.Review)
		if slow {
			if err := os.WriteFile(flag, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			c.hc.Timeout = time.Minute // the approval reads trees too
		}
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

	slow = early
	sick := approved()
	// Its controller runs: from here on serve waits 30 s for it.
	waitFor(t, "the apply", 60*time.Second, func() bool {
		if early { // the first tree of the merge that is read is for its system.yaml
			d := c.detail(sick)
			b, _ := os.ReadFile(hits)
			return d.Merge != "" && strings.Contains(string(b), d.Merge)
		}
		for _, pid := range controllers(t, e.state) {
			b, _ := os.ReadFile(filepath.Join("/proc", fmt.Sprint(pid), "cwd", "programs", "main.st"))
			if strings.Count(string(b), "(* edited *)") >= 2 {
				saves(pid, `{"tags":{"SP":62}}`)
				return true
			}
		}
		return false
	})
	if !early {
		time.Sleep(time.Second)
	}
	if d := c.detail(sick); d.State != store.Applying || d.Apply != nil {
		t.Fatalf("the apply isn't under way: %s %+v", d.State, d.Apply)
	}
	merge := c.detail(sick).Merge
	at := time.Now()
	srv.cmd.Process.Signal(how)
	<-srv.done
	t.Logf("%v: serve ended after %v", how, time.Since(at).Round(100*time.Millisecond))
	if took := time.Since(at); took > 15*time.Second {
		t.Errorf("serve took %v to end", took)
	}
	e.session = nil

	if early {
		if b, _ := os.ReadFile(hits); strings.Count(string(b), merge) != 1 {
			t.Fatalf("not the first read:\n%s", b)
		}
	} else if how == syscall.SIGTERM {
		// Told to stop in the next start's try too, before it listens: it ends well, and the
		// start after it does what this one would have done.
		lo := unitPorts()
		srv = start(t, "serve", []string{"CUTTLE_INSTANCE=a", "CUTTLE_TOKEN=" + e.frontToken, "CUTTLE_DEV_UNSAFE=1"}, e.cuttle,
			append([]string{"serve", "--repo", e.repo, "--state", e.state, "--addr", fmt.Sprintf("127.0.0.1:%d", freePort(t)),
				"--naut", e.naut, "--port-lo", fmt.Sprint(lo), "--port-hi", fmt.Sprint(lo + 20)}, args...)...)
		waitFor(t, "the change's controller in the start", 60*time.Second, func() bool { return len(controllers(t, e.state)) == 1 })
		time.Sleep(time.Second)
		srv.cmd.Process.Signal(how)
		<-srv.done
		if c := srv.cmd.ProcessState.ExitCode(); c != 0 || len(controllers(t, e.state)) != 0 {
			t.Errorf("a stop during the start: exit %d, controllers %v", c, controllers(t, e.state))
		}
	}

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
	if !place {
		if _, err := os.Lstat(filepath.Join("/proc", fmt.Sprint(pids[0]), "cwd", "retain.json")); !os.IsNotExist(err) {
			t.Errorf("a unit without a place was given a file: %v", err)
		}
		return
	}
	// After a kill nothing was put back, so the next start does it: it follows at once.
	if b, err := os.ReadFile(filepath.Join("/proc", fmt.Sprint(pids[0]), "cwd", "retain.json")); err != nil || string(b) != before {
		t.Errorf("the lift runs on %s %v, want %s", b, err, before)
	}
}
