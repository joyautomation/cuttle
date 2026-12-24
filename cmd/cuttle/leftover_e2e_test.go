package main

// What a serve that is killed outright leaves behind, and a second serve on
// one state directory.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A second serve is refused before it touches the state: the first one's
// scratch stays, and so do its units.
func TestSecondServeIsRefusedBeforeItTouchesTheState(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
	e.script("naut", servingNaut(t))
	e.serve(nil)
	first := controllers(t, e.state)
	if len(first) != 1 {
		t.Fatalf("controllers %v", first)
	}
	scratch := filepath.Join(e.state, "git", "work", "in-use")
	if err := os.WriteFile(scratch, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	lo := unitPorts()
	second := start(t, "second serve", []string{"CUTTLE_INSTANCE=a", "CUTTLE_TOKEN=" + e.frontToken}, e.cuttle, "serve",
		"--repo", e.repo, "--state", e.state, "--addr", fmt.Sprintf("127.0.0.1:%d", freePort(t)), "--naut", e.naut,
		"--port-lo", fmt.Sprint(lo), "--port-hi", fmt.Sprint(lo+20))
	select {
	case <-second.done:
	case <-time.After(30 * time.Second):
		t.Fatal("the second serve runs")
	}
	if second.cmd.ProcessState.ExitCode() != 1 || !strings.Contains(second.out.String(), "another cuttle serve already uses") {
		t.Fatalf("the second serve: %v\n%s", second.cmd.ProcessState, second.out)
	}
	if _, err := os.Stat(scratch); err != nil {
		t.Fatalf("the second serve cleared the first one's scratch: %v", err)
	}
	if now := controllers(t, e.state); len(now) != 1 || now[0] != first[0] {
		t.Fatalf("controllers %v, want %v untouched", now, first)
	}
}

// A unit that a killed serve ran and that nothing assigns any more: its
// controller ends all the same, though no unit starts in its place.
func TestUnassignedUnitsLeftoverEnds(t *testing.T) {
	assigned := "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n"
	e := newE2ESystem(t, assigned)
	// This one outlives its serve, as a real naut does: a shell that answers
	// nothing, so the first serve reports the unit unhealthy only after 30 s.
	e.script("naut", strings.Replace(fakeNaut, "run) exec sleep 60 ;;", "run) exec sleep 60.5 ;;", 1))
	t.Cleanup(func() {
		for _, pid := range controllers(t, e.state) {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	lo := unitPorts()
	srv := start(t, "first serve", []string{"CUTTLE_INSTANCE=a", "CUTTLE_TOKEN=" + e.frontToken}, e.cuttle, "serve",
		"--repo", e.repo, "--state", e.state, "--addr", fmt.Sprintf("127.0.0.1:%d", freePort(t)), "--naut", e.naut,
		"--port-lo", fmt.Sprint(lo), "--port-hi", fmt.Sprint(lo+20))
	waitFor(t, "the controller to run", 20*time.Second, func() bool { return len(controllers(t, e.state)) == 1 })
	srv.cmd.Process.Kill()
	<-srv.done
	if n := len(controllers(t, e.state)); n != 1 {
		t.Fatalf("%d controllers after the kill, want the one left over", n)
	}
	// A serve that can't read what it should run leaves the controller be:
	// it is better than none.
	seedRepo(t, e.repo, map[string]string{"system.yaml": "not: [a system\n"})
	broken := start(t, "serve on a broken system.yaml", []string{"CUTTLE_INSTANCE=a", "CUTTLE_TOKEN=" + e.frontToken}, e.cuttle, "serve",
		"--repo", e.repo, "--state", e.state, "--addr", fmt.Sprintf("127.0.0.1:%d", freePort(t)), "--naut", e.naut)
	select {
	case <-broken.done:
	case <-time.After(30 * time.Second):
		t.Fatal("serve runs on a broken system.yaml")
	}
	if n := len(controllers(t, e.state)); n != 1 || broken.cmd.ProcessState.ExitCode() != 1 {
		t.Fatalf("%d controllers after a start that could not happen (%v), want the one left over", n, broken.cmd.ProcessState)
	}
	seedRepo(t, e.repo, map[string]string{"system.yaml": "version: 1\ninstances: [{name: a}]\n",
		"units/lift/nautilus.yaml": "name: lift\n"})
	e.serve(nil)
	if left := controllers(t, e.state); len(left) != 0 {
		t.Fatalf("controllers %v of a unit nobody assigns", left)
	}
}

// A twin and a gate run end with serve, whatever ends it: they are in the
// sandbox, which dies with its parent.
func TestKilledServeLeavesNoSandbox(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\n")
	nano := time.Now().UnixNano() % 1_000_000
	twin, gate := fmt.Sprintf("sleep 301.%06d", nano), fmt.Sprintf("sleep 302.%06d", nano)
	// The twin sleeps beside a server that says it is sim-only, so that it
	// counts as started, and so does the gate of a program that says slow.
	naut := strings.Replace(fakeNaut, "[ \"$2\" = --sim-only ] && exit 1", "[ \"$2\" = --sim-only ] && { "+twin+" & exec python3 -c '"+simOnlyServer+"'; }", 1)
	naut = strings.Replace(naut, "check) ", "check) if grep -rqs slow units programs .; then exec "+gate+"; fi; ", 1)
	e.script("naut", naut)
	srv := e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", e.script("agent",
		"#!/bin/sh\ncase \"$(cat)\" in *\"slow gate\"*) echo '(* slow *)' >> units/lift/programs/main.st ;; *) echo '(* edited *)' >> units/lift/programs/main.st ;; esac\necho '@cost 0.01'\n"))
	runs := func(cmd string) bool {
		return exec.Command("pgrep", "-f", "^"+strings.ReplaceAll(cmd, ".", `\.`)+"$").Run() == nil
	}
	e.fileRequest()
	waitFor(t, "the twin to run", 60*time.Second, func() bool { return runs(twin) })
	e.fileText("slow gate")
	waitFor(t, "the gate to run", 60*time.Second, func() bool { return runs(gate) })
	if !runs(twin) {
		t.Fatal("the twin is gone before serve is: the test tests nothing")
	}
	srv.cmd.Process.Kill()
	<-srv.done
	waitFor(t, "the twin and the gate run to end with serve", 10*time.Second, func() bool { return !runs(twin) && !runs(gate) })
}

// simOnlyServer is a python program that answers as a naut in sim-only.
const simOnlyServer = `
import http.server, os
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        body = b"{\"simOnly\":{\"kernelBackstop\":\"on\"}}"
        self.send_response(200); self.send_header("Naut-Sim-Only", "1")
        self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
host, port = os.environ["NAUTILUS_ADDR"].rsplit(":", 1)
http.server.ThreadingHTTPServer((host, int(port)), H).serve_forever()
`
