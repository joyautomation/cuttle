package main

// Serve killed outright and started again, with the real naut: exactly one
// controller runs per unit, and what the first one kept while Cuttle was
// down is still there. Needs CUTTLE_TEST_NAUT; CI builds naut at
// the pin.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// controllers are the processes that run in one of state's exports.
func controllers(t *testing.T, state string) []int {
	t.Helper()
	ents, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		cwd, err := os.Readlink(filepath.Join("/proc", e.Name(), "cwd"))
		if err == nil && strings.HasPrefix(cwd, filepath.Join(state, "exports")+"/") {
			out = append(out, pid)
		}
	}
	return out
}

func TestServeKilledLeavesOneController(t *testing.T) {
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		skipUnlessLocal(t, "CUTTLE_TEST_NAUT is not set")
	}
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
	seedRepo(t, e.repo, map[string]string{
		"system.yaml": "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n",
		"units/lift/nautilus.yaml": "name: lift\nserver:\n  addr: \"localhost:8080\"\nretain:\n  file: retain.json\n" +
			"tasks:\n  - program: main.st\n    scan: 100ms\ntags:\n  - { name: Setpoint, role: setpoint, type: REAL, init: 50.0 }\n  - { name: Out, role: output, type: REAL }\ndriver:\n  type: memory\n",
		"units/lift/main.st": "PROGRAM PSt\nOut := Setpoint;\nEND_PROGRAM\n",
	})
	e.naut = naut
	t.Cleanup(func() {
		for _, pid := range controllers(t, e.state) {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	srv := e.serve(nil)
	first := controllers(t, e.state)
	if len(first) != 1 {
		t.Fatalf("controllers %v after the start, want one", first)
	}
	srv.cmd.Process.Kill()
	<-srv.done
	time.Sleep(500 * time.Millisecond)
	if now := controllers(t, e.state); len(now) != 1 || now[0] != first[0] {
		t.Fatalf("controllers %v after serve was killed, want %v to run on", now, first)
	}
	// The controller runs on while cuttle is down, and an operator changes a
	// setpoint on it.
	before := setpoint(t, first[0])
	if before != 50 {
		t.Fatalf("setpoint %v before the write", before)
	}
	resp, err := http.Post("http://"+nautAddr(t, first[0])+"/api/tags", "application/json", strings.NewReader(`{"name":"Setpoint","value":61.5}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		t.Fatalf("writing the setpoint: %s", resp.Status)
	}

	e.serve(nil)
	now := controllers(t, e.state)
	if len(now) != 1 || now[0] == first[0] {
		t.Fatalf("controllers %v after the second start, want one new one (the first was %v)", now, first)
	}
	if v := setpoint(t, now[0]); v != 61.5 {
		t.Fatalf("setpoint %v, want the 61.5 written while cuttle was down", v)
	}
	if ents, _ := os.ReadDir(filepath.Join(e.state, "exports")); len(ents) != 1 {
		t.Fatalf("%d exports, want the running one's only", len(ents))
	}
}

// nautAddr is where a controller serves its tag API.
func nautAddr(t *testing.T, pid int) string {
	t.Helper()
	env, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range strings.Split(string(env), "\x00") {
		if v, ok := strings.CutPrefix(kv, "NAUTILUS_ADDR="); ok {
			return v
		}
	}
	t.Fatalf("process %d has no NAUTILUS_ADDR", pid)
	return ""
}

func setpoint(t *testing.T, pid int) float64 {
	t.Helper()
	resp, err := http.Get("http://" + nautAddr(t, pid) + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var st struct {
		Tags struct{ Setpoint float64 }
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	return st.Tags.Setpoint
}
