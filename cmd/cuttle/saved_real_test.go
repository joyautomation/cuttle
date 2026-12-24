package main

// A change that really fails, through a whole cuttle serve with the real naut: its program
// faults at every scan. What the unit had saved is there afterwards, and after a restart.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

const (
	savedManifest = "name: lift\nserver:\n  addr: \"localhost:8080\"\nretain:\n  file: retain.json\n" +
		"tasks:\n  - program: main.st\n    scan: 100ms\ntags:\n  - { name: Setpoint, role: setpoint, type: REAL, init: 50.0 }\n  - { name: Out, role: output, type: REAL }\ndriver:\n  type: memory\n"
	// The change makes Setpoint a DINT, which 61.5 doesn't fit, and reads past an array's end.
	agentBreaks = "#!/bin/sh\ncd units/lift || exit 1\n" +
		"sed -i 's/type: REAL, init: 50.0/type: DINT, init: 50/' nautilus.yaml\n" +
		"printf 'PROGRAM PSt\\nVAR Few : ARRAY[0..3] OF REAL; Nth : INT := 99; END_VAR\\nOut := Few[Nth];\\nEND_PROGRAM\\n' > main.st\n" +
		"echo '@cost 0.01'\n"
)

func TestAChangeThatFailsLosesNoSavedValue(t *testing.T) {
	naut := realNaut(t)
	const system = "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n"
	e := newE2ESystem(t, system)
	seedRepo(t, e.repo, map[string]string{"system.yaml": system, "AGENTS.md": "# agents\n",
		"units/lift/nautilus.yaml": savedManifest, "units/lift/main.st": "PROGRAM PSt\nOut := Setpoint;\nEND_PROGRAM\n"})
	e.naut = naut
	noneLeft(t, e.state)
	args := []string{"--fake-agent", e.script("agent", agentBreaks)}
	env := []string{"CUTTLE_DEV_UNSAFE=1"}
	srv := e.serve(env, args...)
	defer func() { endServe(t, srv) }()

	one := func() int {
		t.Helper()
		ps := controllers(t, e.state)
		if len(ps) != 1 {
			t.Fatalf("controllers %v, want one", ps)
		}
		return ps[0]
	}
	resp, err := http.Post("http://"+nautAddr(t, one())+"/api/tags", "application/json", strings.NewReader(`{"name":"Setpoint","value":61.5}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		t.Fatalf("writing the setpoint: %s", resp.Status)
	}

	c, id := e.fileRequestText("make the lift faster")
	var d api.Detail
	until := func(s store.State) {
		t.Helper()
		waitFor(t, id+" "+string(s), 3*time.Minute, func() bool { d = c.detail(id); return d.State == s })
	}
	until(store.Review)
	if st, b := c.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json",
		strings.NewReader(fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q}`, d.Round, d.Commit, d.Tree))); st != http.StatusOK {
		t.Fatalf("approve: %d %s", st, b)
	}
	until(store.ApplyFailed)
	ua := d.Apply.Units[0]
	if !ua.RolledBack || !strings.Contains(ua.Error, "out of bounds") || ua.Undone == nil || !ua.Undone.Back {
		t.Fatalf("the change should fail by its own fault and be put back: %+v", ua)
	}
	if l := ua.Undone.Lines; len(l) != 1 || l[0].Kind != contract.UndoneRest || len(l[0].Names) != 1 || l[0].Names[0] != "Setpoint" {
		t.Errorf("undone: %+v", l)
	}
	if v := setpoint(t, one()); v != 61.5 {
		t.Fatalf("after the roll-back the setpoint is %v, want 61.5", v)
	}

	// No value in what other programs read, in the log, or on main.
	clean := func(what string, b []byte) {
		t.Helper()
		if strings.Contains(string(b), "61.5") {
			t.Errorf("%s gives the value away", what)
		}
	}
	_, b := c.do("GET", "/_cuttle/api/requests/"+id, "", nil)
	clean("the request", b)
	_, b = c.do("GET", "/_cuttle/api/requests/"+id+"/events", "", nil)
	clean("its activity", b)
	_, b = c.do("GET", "/_cuttle/api/instance", "", nil)
	clean("the instance", b)
	clean("main", []byte(gitOut(t, e.repo, "log", "-p", "main")))
	clean("the log", []byte(srv.out.String()))

	// Main keeps the change, so the next start tries it again, and puts the unit back again.
	endServe(t, srv)
	e.session = nil
	srv = e.serve(env, args...)
	if v := setpoint(t, one()); v != 61.5 {
		t.Fatalf("after a restart of Cuttle the setpoint is %v, want 61.5", v)
	}
	c, _ = e.fileRequestText("make the lift faster")
	var st api.InstanceStatus
	if code, b := c.do("GET", "/_cuttle/api/instance", "", nil); code != http.StatusOK || json.Unmarshal(b, &st) != nil {
		t.Fatalf("instance: %d %s", code, b)
	}
	if len(st.StartFailed) != 1 || st.StartFailed[0].Request != id || st.Units[0].LastApply == nil || st.Units[0].LastApply.Undone == nil {
		t.Errorf("the start says %+v, %+v", st.StartFailed, st.Units)
	}
	if fi, err := os.Stat(filepath.Join(e.state, "retain", "lift.before")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("the copies' folder: %v %v", fi, err)
	}
}
