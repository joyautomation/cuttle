package main

import (
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/gate"
)

// With a naut too old for the gate, serve says so at its start, before an
// agent's change fails on it, and runs the units all the same.
func TestServeWarnsOfAnOldNaut(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
	old := strings.Replace(servingNaut(t), `,"render":"no-hmi"`, "", 1)
	if old == servingNaut(t) {
		t.Fatal("the stand-in doesn't say render: the test tests nothing")
	}
	e.script("naut", old)
	srv := e.serve(nil)
	waitFor(t, "the warning", 20*time.Second, func() bool {
		return strings.Contains(srv.out.String(), "WARNING: this naut doesn't say") && strings.Contains(srv.out.String(), gate.NeedsNaut)
	})
	if n := len(controllers(t, e.state)); n != 1 {
		t.Fatalf("%d controllers, want the unit's", n)
	}
}
