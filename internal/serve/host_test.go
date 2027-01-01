package serve

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
)

// liftSystem is a system tree with one unit, a copy of the example at src.
func liftSystem(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "units"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cp", "-a", src, filepath.Join(dir, "units", "lift-station")).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	system := "version: 1\ninstances: [{name: dev-1}]\nassign: [{unit: lift-station, on: dev-1}]\n"
	if err := os.WriteFile(filepath.Join(dir, "system.yaml"), []byte(system), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// copyExport "exports" by copying a directory: the system repo's tree.
func copyExport(src string) ExportFunc {
	return func(_ context.Context, _ string, dir string) error {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		return exec.Command("cp", "-a", src+"/.", dir).Run()
	}
}

// The real-naut test needs a naut binary (CUTTLE_TEST_NAUT) and a system tree
// with units/lift-station and system.yaml: CUTTLE_TEST_SYSTEM, or one made of
// the example in CUTTLE_TEST_NAUT_SRC.
func TestNautHostRestartKeepsRetainAndTracksPort(t *testing.T) {
	naut, sys := os.Getenv("CUTTLE_TEST_NAUT"), os.Getenv("CUTTLE_TEST_SYSTEM")
	if src := os.Getenv("CUTTLE_TEST_NAUT_SRC"); sys == "" && src != "" {
		sys = liftSystem(t, filepath.Join(src, "examples", "lift-station"))
	}
	if naut == "" || sys == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT or CUTTLE_TEST_NAUT_SRC is not set")
		}
		t.Skip("set CUTTLE_TEST_NAUT and CUTTLE_TEST_NAUT_SRC to run against a real naut")
	}
	pool, _ := NewPool(18400, 18450)
	sup := NewSupervisor(pool)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer sup.StopAll()
	h := &NautHost{Naut: naut, StateDir: t.TempDir(), Export: copyExport(sys), Sup: sup, Ctx: ctx}
	r := &reconcile.Reconciler{Host: h, Instance: "dev-1", HealthWait: 90 * time.Second}

	res, err := r.Apply(ctx, contract.ApplyRequest{Commit: "c1"})
	if err != nil || !res.OK || res.Units[0].Action != contract.ActionStart {
		t.Fatalf("first apply: %+v %v", res, err)
	}
	port1 := h.Port("lift-station")
	// A retained file the controller would have written.
	h.mu.Lock()
	root := h.roots["lift-station"]
	h.mu.Unlock()
	if err := os.WriteFile(filepath.Join(root, "retain.json"), []byte(`{"marker":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = r.Apply(ctx, contract.ApplyRequest{Commit: "c2", Changed: map[string][]string{"lift-station": {"sim.st"}}})
	if err != nil || !res.OK || res.Units[0].Action != contract.ActionRestart {
		t.Fatalf("second apply: %+v %v", res, err)
	}
	if h.Port("lift-station") == 0 {
		t.Fatal("no port after restart")
	}
	_ = port1
	if _, err := os.Stat(h.retainPath("lift-station")); err != nil {
		t.Fatalf("retain not carried: %v", err)
	}
}

func TestActivateIsUnavailable(t *testing.T) {
	h := &NautHost{}
	// What serve.log says when a program change restarts the unit.
	err := h.Activate(context.Background(), "u", "c")
	if !errors.Is(err, reconcile.ErrNotActivatable) || !strings.HasPrefix(err.Error(), "this host can't swap a running program yet") {
		t.Fatal(err)
	}
}

func TestStopWarnsWhenRetainDisappears(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	h := &NautHost{StateDir: t.TempDir(), Sup: NewSupervisor(nil)}
	h.init()
	root := t.TempDir()
	h.units["u"], h.roots["u"] = "c1", root
	defer func() {
		if _, err := os.Stat(root); err != nil {
			t.Fatalf("Stop removed a directory it did not create: %v", err)
		}
	}()
	os.MkdirAll(filepath.Dir(h.retainPath("u")), 0o755)
	os.WriteFile(h.retainPath("u"), []byte("{}"), 0o600)
	h.Stop("u") // root has no retain.json
	if !strings.Contains(buf.String(), "WARNING") {
		t.Fatalf("no warning: %q", buf.String())
	}
	buf.Reset()
	h.units["v"], h.roots["v"] = "c1", t.TempDir()
	h.Stop("v") // never had one: quiet
	if buf.Len() != 0 {
		t.Fatalf("unexpected log: %q", buf.String())
	}
}

// fakeNaut is a stand-in naut: it serves the two health endpoints on
// NAUTILUS_ADDR, writes env.txt, and writes retain.json once if absent. A file "answer" holds
// the status of /api/state, one "meta.json" what /api/meta says, and with one "slow" that hangs. One
// "sick" ends it at once. "state.json" is what /api/state says when it is asked for some tags, and with "mute"
// that is refused.
const fakeNaut = `#!/usr/bin/env python3
import http.server, json, os, sys, time
if os.path.exists("sick"): sys.exit(1)
open("args.txt", "w").write(" ".join(sys.argv[1:]))
open("env.txt", "w").write("\n".join(k + "=" + v for k, v in os.environ.items()))
if not os.path.exists("retain.json"):
    open("retain.json", "w").write('{"gen":"first"}')
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        body = json.dumps({"scans": 5, "programs": []} if self.path == "/api/program" else {"tags": {}}).encode()
        if self.path == "/api/meta" and os.path.exists("slow"): time.sleep(20)
        if self.path == "/api/meta" and os.path.exists("meta.json"): body = open("meta.json", "rb").read()
        some = self.path.startswith("/api/state?tags=")
        if some and os.path.exists("state.json"): body = open("state.json", "rb").read()
        code = 401 if some and os.path.exists("mute") else int(open("answer").read()) if self.path.startswith("/api/state") and os.path.exists("answer") else 200
        self.send_response(code); self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
host, port = os.environ["NAUTILUS_ADDR"].rsplit(":", 1)
http.server.ThreadingHTTPServer((host, int(port)), H).serve_forever()
`

// portBlock claims 50 ports for this test process: those after the one that it listens on until the
// process ends. Without it, another test process could take a port between the look and the start.
// The process id can't tell them apart: each may be in a PID namespace of its own, on one network.
// Other tests take ports up to 30020, and the kernel hands out those from 32768.
var portBlock = sync.OnceValues(func() (ln net.Listener, err error) {
	for port := 30100; port+50 < 32768; port += 51 {
		if ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			return ln, nil
		}
	}
	return nil, fmt.Errorf("no block of ports is free: %w", err)
})

// testPool is one for all fake hosts of this process: with a pool each, two that run side by side could take
// one port, and a host would hear the other's unit.
var testPool = sync.OnceValues(func() (*Pool, error) {
	block, err := portBlock()
	if err != nil {
		return nil, err
	}
	lo := block.Addr().(*net.TCPAddr).Port + 1
	return NewPool(lo, lo+49)
})

func fakeHost(t *testing.T) (*NautHost, context.Context) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "naut")
	if err := os.WriteFile(bin, []byte(fakeNaut), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "repo")
	os.MkdirAll(filepath.Join(src, "units", "u"), 0o755)
	os.WriteFile(filepath.Join(src, "units", "u", "nautilus.yaml"), []byte("name: u\nretain: {}\n"), 0o644)
	os.WriteFile(filepath.Join(src, "system.yaml"), []byte("version: 1\ninstances:\n  - name: dev-1\nassign:\n  - { unit: u, on: dev-1 }\n"), 0o644)
	pool, err := testPool()
	if err != nil {
		t.Fatal(err)
	}
	sup := NewSupervisor(pool)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); sup.StopAll() })
	return &NautHost{Naut: bin, StateDir: filepath.Join(dir, "state"), Export: copyExport(src), Sup: sup, Ctx: ctx}, ctx
}

func TestFakeNautRetainEnvAndFreshExports(t *testing.T) {
	t.Setenv("FOO_SECRET", "hunter2")
	h, ctx := fakeHost(t)
	r := &reconcile.Reconciler{Host: h, Instance: "dev-1", HealthWait: 20 * time.Second}
	res, err := r.Apply(ctx, contract.ApplyRequest{Commit: "c1"})
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	h.mu.Lock()
	root1 := h.roots["u"]
	h.mu.Unlock()
	env, _ := os.ReadFile(filepath.Join(root1, "env.txt"))
	if strings.Contains(string(env), "FOO_SECRET") || !strings.Contains(string(env), "NAUTILUS_ADDR=127.0.0.1:") {
		t.Fatalf("child env: %s", env)
	}
	// A unit of the plant runs for real: sim-only is the twins' alone.
	if args, _ := os.ReadFile(filepath.Join(root1, "args.txt")); string(args) != "run -m nautilus.yaml" {
		t.Fatalf("the plant's naut: %q", args)
	}
	// The controller changes its retained state while running.
	os.WriteFile(filepath.Join(root1, "retain.json"), []byte(`{"gen":"edited"}`), 0o600)
	res, err = r.Apply(ctx, contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"u": {"nautilus.yaml"}}})
	if err != nil || !res.OK || res.Units[0].Action != contract.ActionRestart {
		t.Fatalf("%+v %v", res, err)
	}
	h.mu.Lock()
	root2 := h.roots["u"]
	h.mu.Unlock()
	if root1 == root2 {
		t.Fatal("the restart reused the export")
	}
	if _, err := os.Stat(root1); !os.IsNotExist(err) {
		t.Fatal("the old run's export was not removed")
	}
	got, _ := os.ReadFile(filepath.Join(root2, "retain.json"))
	if string(got) != `{"gen":"edited"}` {
		t.Fatalf("retain not carried into the new export: %s", got)
	}
	// Shutdown saves too.
	os.WriteFile(filepath.Join(root2, "retain.json"), []byte(`{"gen":"last"}`), 0o600)
	h.StopAll()
	saved, _ := os.ReadFile(h.retainPath("u"))
	if string(saved) != `{"gen":"last"}` {
		t.Fatalf("StopAll did not save retain: %s", saved)
	}
}

func TestRetainSymlinkIsNotFollowed(t *testing.T) {
	d := t.TempDir()
	secret := filepath.Join(d, "secret")
	os.WriteFile(secret, []byte("s3cret"), 0o600)
	os.Symlink(secret, filepath.Join(d, "retain.json"))
	if _, err := readRegular(filepath.Join(d, "retain.json")); err == nil {
		t.Fatal("followed a symlink")
	}
}

// Stop removes only the export this host made for the unit: a sibling
// directory under exports/ and a path outside it both survive.
func TestStopRemovesOnlyItsOwnExport(t *testing.T) {
	h, ctx := fakeHost(t)
	r := &reconcile.Reconciler{Host: h, Instance: "dev-1", HealthWait: 20 * time.Second}
	if res, err := r.Apply(ctx, contract.ApplyRequest{Commit: "c1"}); err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	h.mu.Lock()
	own := h.exports["u"]
	h.mu.Unlock()
	if own == "" || filepath.Dir(own) != filepath.Join(h.StateDir, "exports") {
		t.Fatalf("export %q not directly under exports/", own)
	}
	sibling := filepath.Join(h.StateDir, "exports", "sibling")
	outside := filepath.Join(filepath.Dir(h.StateDir), "outside")
	for _, d := range []string{sibling, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(d, "keep"), []byte("x"), 0o644)
	}
	if err := h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(own); !os.IsNotExist(err) {
		t.Fatal("own export not removed")
	}
	for _, d := range []string{sibling, outside, filepath.Join(h.StateDir, "exports")} {
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("%s removed: %v", d, err)
		}
	}
	// A tampered record pointing above exports/ removes nothing.
	h.mu.Lock()
	h.units["v"], h.roots["v"], h.exports["v"] = "c", outside, outside
	h.mu.Unlock()
	h.Stop("v")
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Fatalf("outside path touched: %v", err)
	}
}

func TestRelabelOnlyChangesARunningUnit(t *testing.T) {
	h := &NautHost{units: map[string]string{"a": "c0"}}
	h.Relabel("a", "c1")
	h.Relabel("gone", "c1")
	if got := h.Running(); len(got) != 1 || got["a"] != "c1" {
		t.Fatalf("Running = %v", got)
	}
}

// A file that can't be executed is told to Pick at the next start, once; a controller that ran
// and ended isn't.
func TestAFileThatCantBeExecutedIsToldToPick(t *testing.T) {
	h, ctx := fakeHost(t)
	bad := filepath.Join(filepath.Dir(h.Naut), "bad")
	if err := os.WriteFile(bad, []byte("not a program"), 0o755); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var told []string
	h.Pick = func(failed string) string {
		mu.Lock()
		defer mu.Unlock()
		if told = append(told, failed); len(told) == 1 {
			return bad
		}
		return "/bin/false" // starts, and ends at once
	}
	if err := h.Start(ctx, "u", "c1"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		mu.Lock()
		got := slices.Clone(told)
		mu.Unlock()
		if len(got) >= 3 {
			if !slices.Equal(got[:3], []string{"", bad, ""}) {
				t.Errorf("Pick was told %q", got[:3])
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no third start: %q", got)
		}
	}
}
