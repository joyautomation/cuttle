package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// Starting with nothing: init without an example, a plant that comes up with no unit, and a
// request as the front page files it. Its agent makes the first unit and leaves a question
// beside it, which the reviewer gets with the change. Approved, the unit runs.
func TestFromNothingToTheFirstUnit(t *testing.T) {
	e := newE2E(t)
	e.script("naut", strings.Replace(servingNaut(t), "run) ",
		`test) echo '{"suite":"tank_test.yaml","name":"the level","passed":true,"status":"passed"}' ;;`+"\nrun) ", 1))
	if err := os.RemoveAll(e.repo); err != nil { // the harness's own, which has a unit
		t.Fatal(err)
	}
	if rc := runInit([]string{"--repo", e.repo}); rc != 0 {
		t.Fatalf("init exited %d", rc)
	}
	agent := e.script("agent", `#!/bin/sh
cat >/dev/null
mkdir -p units/tank/programs
echo 'name: tank' > units/tank/nautilus.yaml
printf 'PROGRAM main\nEND_PROGRAM\n' > units/tank/programs/main.st
echo 'tests: [{ name: the level, scans: 1 }]' > units/tank/tank_test.yaml
printf 'assign:\n  - { unit: tank, on: dev-1 }\n' >> system.yaml
printf '1. How wide is the tank? Proposal: 8 m\n' > QUESTIONS.md
echo '@cost 0.01'
`)
	e.serve([]string{"CUTTLE_DEV_UNSAFE=1", "CUTTLE_INSTANCE=dev-1"}, "--fake-agent", agent)

	c, id := e.fileRequestText("A drinking water tank, 5 m high. Show me the level.")
	units := func() []api.UnitStatus {
		t.Helper()
		var st api.InstanceStatus
		if code, b := c.do("GET", "/_cuttle/api/instance", "", nil); code != http.StatusOK || json.Unmarshal(b, &st) != nil || st.Instance != "dev-1" {
			t.Fatalf("instance: %d %s", code, b)
		}
		return st.Units
	}
	if u := units(); len(u) != 0 {
		t.Fatalf("units of an empty plant: %+v", u)
	}
	var d api.Detail
	until := func(s store.State) {
		t.Helper()
		waitFor(t, string(s), 90*time.Second, func() bool {
			d = c.detail(id)
			if d.State == store.Failed {
				t.Fatalf("failed: %s", d.FailedReason)
			}
			return d.State == s
		})
	}
	until(store.Review)
	r := d.Rounds[len(d.Rounds)-1]
	if d.Commit == "" || r.Commit == "" || !slices.ContainsFunc(r.Questions, func(q string) bool { return strings.Contains(q, "How wide is the tank?") }) {
		t.Fatalf("a change with a question beside it: commit %q, round commit %q, questions %q", d.Commit, r.Commit, r.Questions)
	}
	if st, b := c.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json",
		strings.NewReader(fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q}`, d.Round, d.Commit, d.Tree))); st != http.StatusOK {
		t.Fatalf("approve: %d %s", st, b)
	}
	until(store.Applied)
	if u := units(); len(u) != 1 || u[0].Unit != "tank" || !u[0].Healthy {
		t.Fatalf("after the approval: %+v", u)
	}
}
