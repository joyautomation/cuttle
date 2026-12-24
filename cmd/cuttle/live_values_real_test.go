package main

import (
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
	m := strings.Replace(string(man), "\ntags:\n", "\ntags:\n  - { name: Big, role: setpoint, type: LINT, init: 9007199254740993 }\n", 1) + more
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
	s := liveSectionFromNaut(t, "")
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
