package main

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// TestRunnerLabelsEndToEnd: over a real serve, repo and runner. The
// runner polls without the label main's map asks for, so the request waits
// and the card names the label; the admin adds it to the token and, with
// no new token and no restart, the runner takes the request. Its agent
// deletes the map, and the card says in red which needs that drops.
func TestRunnerLabelsEndToEnd(t *testing.T) {
	e := newE2E(t)
	seedRepo(t, e.repo, map[string]string{
		"system.yaml":                 "version: 1\ninstances: [{name: a}]\n",
		"AGENTS.md":                   "# agents\n",
		"units/lift/nautilus.yaml":    "name: lift\n",
		"units/lift/programs/main.st": "PROGRAM main\nEND_PROGRAM\n",
		"runner-labels.yaml":          "version: 1\nneeds: {all: [in-plant], first: [strong-model]}\n",
	})
	e.serve(nil)
	tok := filepath.Join(e.tmp, "box.token")
	cli := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(e.cuttle, append([]string{"runner-token", args[0], "--state", e.state, "--name", "box"}, args[1:]...)...).CombinedOutput(); err != nil {
			t.Fatalf("runner-token %v: %v\n%s", args, err, out)
		}
	}
	cli("add", "--out", tok, "--label", "in-plant")
	c, id := e.fileRequest()
	start(t, "box", nil, e.cuttle, "runner", "--server", e.origin, "--token-file", tok,
		"--fake-agent", e.script("agent", "#!/bin/sh\nrm runner-labels.yaml\necho '@cost 0.01'\n"), "--naut", e.naut,
		"--state", filepath.Join(e.tmp, "box-state"))
	waitFor(t, "the runner to poll", 60*time.Second, func() bool {
		st, b := c.do("GET", "/_cuttle/api/instance", "", nil)
		return st == 200 && strings.Contains(string(b), `"polling":true`)
	})
	time.Sleep(time.Second) // several sweeps: it would have been taken by now
	d := c.detail(id)
	if d.State != store.Queued || len(d.Rounds) != 0 || d.Waiting == nil || d.Waiting.Why != api.WaitLabels ||
		d.Waiting.Text != "no runner that may take it has the label strong-model" || !slices.Equal(d.Waiting.Missing, []string{"strong-model"}) {
		t.Fatalf("without the label: %s, %d rounds, waiting %+v", d.State, len(d.Rounds), d.Waiting)
	}

	cli("label", "--set", "in-plant,strong-model")
	acceptedBy(t, c, id, "box")
	waitFor(t, "the review", 60*time.Second, func() bool { d = c.detail(id); return d.State == store.Review })
	if d.Waiting != nil {
		t.Errorf("in review, and waiting %+v", d.Waiting)
	}
	i := slices.IndexFunc(d.Flags, func(f store.Flag) bool { return slices.Contains(f.Paths, "runner-labels.yaml") })
	if i < 0 || d.Flags[i].Severity != store.Red ||
		!strings.HasSuffix(d.Flags[i].Detail, "Old needs: all: in-plant; first: strong-model. New needs: none (the file is deleted, so every need is dropped)") {
		t.Errorf("flags %+v", d.Flags)
	}
	for _, g := range d.Rounds[0].Gate {
		if !g.OK {
			t.Errorf("the gate fails a deleted map: %+v", g)
		}
	}
}
