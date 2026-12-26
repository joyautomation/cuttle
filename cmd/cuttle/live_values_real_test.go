package main

import (
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contextb"
	"github.com/joyautomation/cuttle/internal/store"
)

// The "Live values" section the agent is given, from a real controller
// (CUTTLE_TEST_NAUT): a stand-in that answers a flat map of tags hid that
// the controller's answer holds them under "tags".
func liveSectionFromNaut(t *testing.T, more string) string {
	t.Helper()
	return liveSectionFromUnit(t, func(_, man string) string { return man + more }, nil)
}

// liveSectionFromUnit runs the unit of testdata/unitread, its manifest as
// change leaves it, and builds the section once ready has returned.
func liveSectionFromUnit(t *testing.T, change func(dir, man string) string, ready func(addr string)) string {
	t.Helper()
	naut := realNaut(t)
	tree := t.TempDir()
	dir := filepath.Join(tree, "units", "lift")
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "unitread"))); err != nil {
		t.Fatal(err)
	}
	man, err := os.ReadFile(filepath.Join(dir, "nautilus.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m := strings.Replace(string(man), "\ntags:\n", "\ntags:\n  - { name: Big, role: setpoint, type: LINT, init: 9007199254740993 }\n", 1)
	m = change(dir, m)
	if err := os.WriteFile(filepath.Join(dir, "nautilus.yaml"), []byte(m), 0o644); err != nil {
		t.Fatal(err)
	}
	addr := freeAddr(t)
	cmd := exec.Command(naut, "run", "-m", "nautilus.yaml")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "NAUTILUS_ADDR="+addr)
	cmd.Stderr = os.Stderr // why it did not start
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	waitFor(t, "the controller", 20*time.Second, func() bool {
		resp, err := http.Get("http://" + addr + "/api/state")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return true
	})
	if ready != nil {
		ready(addr)
	}
	_, p, _ := net.SplitHostPort(addr)
	port, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	b := &contextb.Builder{Live: liveValues(func(string) int { return port })}
	out := t.TempDir()
	if err := b.Build(t.Context(), store.Request{ID: "r-20261224-0001", Where: store.Where{Unit: "lift"}}, tree, out); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(out, "context.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, s, ok := strings.Cut(string(got), "## Live values\n")
	if !ok {
		t.Fatalf("no live values section:\n%s", got)
	}
	s, _, _ = strings.Cut(s, "\n## ")
	t.Log(s)
	return s
}

func TestLiveValuesFromARealController(t *testing.T) {
	// An input is stale until its first read.
	s := liveSectionFromUnit(t, func(_, man string) string { return man }, func(addr string) {
		waitFor(t, "every value good", 20*time.Second, func() bool {
			state := apiAnswer(addr, "/api/state")
			return strings.Contains(state, `"tags":`) && !strings.Contains(state, `"quality":{`)
		})
	})
	for _, want := range []string{
		"- `Level` = `4.5`\n",
		"- `Big` = `9007199254740993`\n",
		"- `P101` = `{\"",
		"- `Bank` = `[0,0,0]`\n",
		"- `Note` = `[key-shaped string hidden]`\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "AAAABBBB") {
		t.Errorf("a key-shaped value is in the context:\n%s", s)
	}
}

// A unit with a sign-in (auth: in its manifest) refuses the read: the agent
// is told that, not that the controller is silent.
func TestLiveValuesOfAUnitWithSignIn(t *testing.T) {
	users := t.TempDir() // naut's users file: not writable by others
	if err := os.Chmod(users, 0o700); err != nil {
		t.Fatal(err)
	}
	s := liveSectionFromNaut(t, "auth:\n  state-dir: "+users+"\n  users:\n    alice: [operator]\n")
	if want := "No live values: `the unit asks for a sign-in, and Cuttle has none for it yet`"; !strings.Contains(s, want) {
		t.Errorf("no %q in:\n%s", want, s)
	}
}

// apiAnswer is what the controller answers on path, or "".
func apiAnswer(addr, path string) string {
	resp, err := http.Get("http://" + addr + path)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// A forced value and one from a device that doesn't answer are said to be,
// in the controller's own names.
func TestLiveValuesSayForcedAndUnhealthy(t *testing.T) {
	var state string
	s := liveSectionFromUnit(t, func(dir, man string) string {
		// A port nothing listens on.
		_, port, _ := net.SplitHostPort(freeAddr(t))
		devices := "sources:\n  - { id: D1, host: 127.0.0.1, port: " + port + ", unitid: 1 }\n" +
			"tags:\n  - { name: Level, source: D1, table: input, address: 0, format: int16 }\n"
		if err := os.WriteFile(filepath.Join(dir, "modbus_manifest.yaml"), []byte(devices), 0o644); err != nil {
			t.Fatal(err)
		}
		m := strings.Replace(man, "driver:\n  type: memory\n", "driver:\n  type: modbus\n  manifest: modbus_manifest.yaml\n  scan-rate: 100ms\n", 1)
		if m == man {
			t.Fatal("the fixture's driver is not where it was")
		}
		return m
	}, func(addr string) {
		resp, err := http.Post("http://"+addr+"/api/forces", "application/json", strings.NewReader(`{"name":"Bank[2]","value":7}`))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("the force: %v %v", resp, err)
		}
		resp.Body.Close()
		waitFor(t, "a quality and the force in the state", 20*time.Second, func() bool {
			state = apiAnswer(addr, "/api/state") + apiAnswer(addr, "/api/meta")
			return strings.Contains(state, `"quality":{"Level":"notConnected"}`) && strings.Contains(state, `"forces":{`)
		})
	})
	t.Log(state)
	for _, want := range []string{
		"A name with an index is the controller's",
		"- `Level` = `4.5` (quality `notConnected`)\n",
		"- `Bank` = `[0,7,0]` (`Bank[2]` forced)\n",
		"- `Big` = `9007199254740993`\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "unknown") {
		t.Errorf("this controller does say what is good:\n%s", s)
	}
}

// A tag's own name may hold a dot or a slash: it keeps its line and its mark.
func TestLiveValuesOfNamesWithADotOrASlash(t *testing.T) {
	tools := map[string]string{}
	s := liveSectionFromUnit(t, func(_, man string) string {
		return strings.Replace(man, "\ntags:\n", "\ntags:\n"+
			"  - { name: Area/Level, role: setpoint, type: REAL, init: 2 }\n"+
			"  - { name: Area/Flow, role: setpoint, type: REAL, init: 3 }\n"+
			"  - { name: Site.Level, role: setpoint, type: REAL, init: 2 }\n", 1)
	}, func(addr string) {
		for _, name := range []string{"Area/Level", "Site.Level"} {
			resp, err := http.Post("http://"+addr+"/api/forces", "application/json", strings.NewReader(`{"name":"`+name+`","value":9}`))
			if err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("the force of %s: %v %v", name, resp, err)
			}
			resp.Body.Close()
		}
		waitFor(t, "both forces and a first read", 20*time.Second, func() bool {
			state := apiAnswer(addr, "/api/state")
			return strings.Contains(state, `"Area/Level":9`) && strings.Contains(state, `"Site.Level":9`) && !strings.Contains(state, `"quality":{`)
		})
		for _, pattern := range []string{"*", "Area*", "Area/F*"} {
			tools[pattern] = readTags(t, addr, pattern)
		}
	})
	for _, want := range []string{
		"- `Area/Level` = `9` (forced)\n",
		"- `Area/Flow` = `3`\n",
		"- `Site.Level` = `9` (forced)\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	// The tag tool too, where * spans a slash as it does a dot.
	for pattern, names := range map[string][]string{
		"*":       {`"forced":true,"name":"Area/Level"`, `"name":"Area/Flow"`, `"name":"Level"`},
		"Area*":   {`"name":"Area/Level"`, `"name":"Area/Flow"`},
		"Area/F*": {`"name":"Area/Flow"`, `"total_rows":1`},
	} {
		for _, want := range names {
			if !strings.Contains(tools[pattern], want) {
				t.Errorf("%s: no %s in %s", pattern, want, tools[pattern])
			}
		}
	}
}
