package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// The record of a rejected request is a commit on main that no unit is put on. The
// next change restarts the unit that it touches, and no other one.
func TestOnlyTheChangedUnitRestartsAfterARejection(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\n")
	seedRepo(t, e.repo, map[string]string{
		"system.yaml":                 "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}, {unit: fan, on: a}]\n",
		"AGENTS.md":                   "# agents\n",
		"units/lift/nautilus.yaml":    "name: lift\n",
		"units/lift/programs/main.st": "PROGRAM main\nEND_PROGRAM\n",
		"units/fan/nautilus.yaml":     "name: fan\n",
		"units/fan/programs/main.st":  "PROGRAM main\nEND_PROGRAM\n",
	})
	e.script("naut", servingNaut(t))
	e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", e.script("agent", agentEdits))
	runs := func(unit string) string {
		b, err := os.ReadFile(e.state + "/units/" + unit + ".run.json")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	until := func(c *client, id string, s store.State) (d api.Detail) {
		t.Helper()
		waitFor(t, id+" "+string(s), 90*time.Second, func() bool { d = c.detail(id); return d.State == s })
		return d
	}
	post := func(c *client, id, what, body string) {
		t.Helper()
		if st, b := c.do(http.MethodPost, "/_cuttle/api/requests/"+id+"/"+what, "application/json", strings.NewReader(body)); st != http.StatusOK {
			t.Fatalf("%s %s: %d %s", what, id, st, b)
		}
	}
	c, no := e.fileRequestText("make the lift faster")
	until(c, no, store.Review)
	post(c, no, "reject", `{"reason":"not now"}`)
	waitFor(t, "the rejection's record", 30*time.Second, func() bool { return c.detail(no).Record != "" })

	lift, fan := runs("lift"), runs("fan")
	_, yes := e.fileRequestText("make the lift faster, again")
	d := until(c, yes, store.Review)
	post(c, yes, "approve", fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q}`, d.Round, d.Commit, d.Tree))
	d = until(c, yes, store.Applied)
	got := map[string]contract.Action{}
	for _, u := range d.Apply.Units {
		got[u.Unit] = u.Action
		if u.Commit != d.Merge {
			t.Errorf("%s is on %s, not on %s", u.Unit, u.Commit, d.Merge)
		}
	}
	if got["lift"] != contract.ActionRestart || got["fan"] != contract.ActionNone {
		t.Errorf("the apply did %v", got)
	}
	if runs("lift") == lift || runs("fan") != fan {
		t.Errorf("the lift runs %s, was %s; the fan runs %s, was %s", runs("lift"), lift, runs("fan"), fan)
	}
}
