package twin

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/contract"
)

// unitBeside starts testdata/values as a unit runs on a plant, beside the manager's twins, with its port from their
// pool under the unit's name. It gives what the unit has: its setpoints with who wrote them, its journal and its files.
func unitBeside(t *testing.T, m *Manager, naut string) (has func() string) {
	t.Helper()
	l, err := m.Pool.Acquire("values")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Release)
	dir := filepath.Join(t.TempDir(), "values")
	if err := os.CopyFS(dir, os.DirFS("testdata/values")); err != nil {
		t.Fatal(err)
	}
	at := "127.0.0.1:" + strconv.Itoa(l.Port)
	cmd := exec.Command(naut, "run", "-m", "nautilus.yaml", ".")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "NAUTILUS_ADDR="+at)
	out := newSaid()
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() }) //nolint:errcheck // the test is over
	read := func(path string) (string, error) {
		resp, err := http.Get("http://" + at + path)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			err = errors.Join(err, errors.New(path+": "+resp.Status+" "+string(b)))
		}
		return string(b), err
	}
	for until := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		// Once the program has run it stays as it is: its first scan writes its own setpoint Own.
		if said, err := read("/api/parameters"); err == nil && strings.Contains(said, `"name":"Own","value":7,`) {
			break
		} else if time.Now().After(until) {
			t.Fatalf("the unit doesn't answer: %v; %s", err, out.last())
		}
	}
	return func() string {
		t.Helper()
		var all strings.Builder
		for _, p := range []string{"/api/parameters", "/api/audit"} {
			s, err := read(p)
			if err != nil {
				t.Fatal(err)
			}
			all.WriteString(s + "\n")
		}
		manifest, err := fs.ReadFile(os.DirFS(dir), "nautilus.yaml")
		if err != nil {
			t.Fatal(err)
		}
		return all.String() + string(manifest)
	}
}

// A real unit runs beside the twin of its change, under the same name. Whatever is asked of the twin, and whether there
// is one, the unit stays as it is.
func TestRealValuesNeverReachTheRunningUnit(t *testing.T) {
	var m *Manager
	var has func() string
	l, err := realTwinOn(t, "values", nil, func(x *Manager) { m, has = x, unitBeside(t, x, x.Naut) })
	if err != nil {
		t.Fatal(err)
	}
	was := has()
	if !strings.Contains(was, `"name":"Start","value":50,`) {
		t.Fatalf("the unit has %s", was)
	}
	if l.Ran.Values["Start/init"] != "50" {
		t.Fatalf("%v", l.Ran)
	}
	same := func(when string) {
		t.Helper()
		if now := has(); now != was {
			t.Errorf("%s: the running unit changed from\n%s\nto\n%s", when, was, now)
		}
	}
	good := contract.TwinSet{RequestID: "req-1", Unit: "values", Values: []contract.TwinValue{startAt("62.5"),
		{ID: "setpoint/COUNT/init", Value: "4", Tag: "Count", Type: "integer"}, {ID: "setpoint/AUTO/init", Value: "true", Tag: "Auto", Type: "switch"}}}
	ran, err := m.Set(context.Background(), good)
	if err != nil || ran.Values["Start/init"] != "62.5" || ran.Values["Count/init"] != "4" || ran.Values["Auto/init"] != "true" {
		t.Fatalf("%v %v", ran, err)
	}
	same("a set that the twin takes")
	ctx := context.Background()
	with := func(change func(*contract.TwinSet)) contract.TwinSet {
		s := good
		change(&s)
		return s
	}
	for name, s := range map[string]contract.TwinSet{
		"another request":       with(func(s *contract.TwinSet) { s.RequestID = "req-2" }),
		"no request":            with(func(s *contract.TwinSet) { s.RequestID = "" }),
		"the unit as request":   with(func(s *contract.TwinSet) { s.RequestID = "values" }),
		"another commit":        with(func(s *contract.TwinSet) { s.Commit = "main" }),
		"another start":         with(func(s *contract.TwinSet) { s.Run++ }),
		"an address for a unit": with(func(s *contract.TwinSet) { s.Unit = "../values" }),
		"outside its limits":    with(func(s *contract.TwinSet) { s.Values = []contract.TwinValue{startAt("101")} }),
	} {
		if _, err := m.Set(ctx, s); err == nil {
			t.Errorf("%s: taken", name)
		}
		same(name)
	}
	m.Stop("req-1")
	if _, err := m.Set(ctx, good); !errors.Is(err, contract.ErrNoTwin) {
		t.Errorf("after the stop: %v", err)
	}
	same("after the stop")
}

func TestRealStartWithValues(t *testing.T) {
	vs := map[string][]contract.TwinValue{"values": {startAt("62.5"), {ID: "setpoint/START/max", Value: "80"}, {ID: "alarm/high/on-delay", Value: "7s"}}}
	for name, c := range map[string]struct{ auth, start, max string }{
		"no sign-in":     {"", "62.5", "80"},
		"read by all":    {"auth:\n  anonymous: viewer\n", "62.5", "80"},
		"read by nobody": {"auth:\n  anonymous: none\n", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var m *Manager
			l, err := realTwinWith(t, "values", vs, func(dir string) {
				f, err := os.OpenFile(filepath.Join(dir, "nautilus.yaml"), os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				io.WriteString(f, c.auth)
			}, func(x *Manager) { m = x })
			if err != nil {
				t.Fatal(err)
			}
			if l.Ran.Values["Start/init"] != c.start || l.Ran.Values["Start/max"] != c.max || len(l.Ran.Left) != 0 {
				t.Errorf("%v", l.Ran)
			}
			if _, said := l.Ran.Values["Wait/init"]; said {
				t.Error("naut lists a TIME now: a running twin could take one")
			}
			_, err = m.Set(context.Background(), contract.TwinSet{RequestID: "req-1", Unit: "values", Values: []contract.TwinValue{startAt("70")}})
			if (err != nil) != (c.auth != "") {
				t.Errorf("set: %v", err)
			}
		})
	}
}
