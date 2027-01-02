package twin

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/sandbox"
	"github.com/joyautomation/reef/internal/serve"
)

// needNaut is the real naut (REEF_TEST_NAUT, or one on PATH). Without it or the
// sandbox the test is skipped, and fails in CI.
func needNaut(t *testing.T) string {
	t.Helper()
	naut := os.Getenv("REEF_TEST_NAUT")
	if naut == "" {
		naut, _ = exec.LookPath("naut")
	}
	cant := func(what string) {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: " + what)
		}
		t.Skip(what)
	}
	if naut == "" {
		cant("REEF_TEST_NAUT is not set and no naut is on PATH")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		cant("no bubblewrap")
	}
	naut, err := filepath.EvalSymlinks(naut)
	if err != nil {
		t.Fatal(err)
	}
	return naut
}

// realTwin starts a twin of a unit in testdata with a real naut in the real sandbox.
func realTwin(t *testing.T, unit string, change func(dir string)) (contract.TwinLink, error) {
	t.Helper()
	return realTwinOn(t, unit, change, nil)
}

// realTwinOn is realTwin with a manager that set has changed.
func realTwinOn(t *testing.T, unit string, change func(dir string), set func(*Manager)) (contract.TwinLink, error) {
	t.Helper()
	return realTwinWith(t, unit, nil, change, set)
}

// realTwinWith is realTwinOn with values of a person.
func realTwinWith(t *testing.T, unit string, vs map[string][]contract.TwinValue, change func(dir string), set func(*Manager)) (contract.TwinLink, error) {
	t.Helper()
	naut := needNaut(t)
	exp := t.TempDir()
	dir := filepath.Join(exp, "units", unit)
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", unit))); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(dir)
	}
	if err := os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := serve.NewPool(19160, 19250)
	m := &Manager{Runner: &sandbox.Bwrap{Roots: []string{state}, UnscopedForTests: true, Tools: map[string]string{"naut": naut}},
		Naut: naut, StateDir: state, Pool: pool, FrontOrigin: "http://127.0.0.1:8080", Grace: time.Second}
	if set != nil {
		set(m)
	}
	t.Cleanup(m.StopAll)
	links, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "req-1", ExportDir: exp, Units: []string{unit}, Values: vs})
	if err != nil {
		return contract.TwinLink{}, err
	}
	return links[0], nil
}

func get(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return string(b)
}

func text(notes []contract.TwinNote) string {
	var all []string
	for _, n := range notes {
		all = append(all, n.Text+" "+n.Naut)
	}
	return strings.Join(all, "\n")
}

func has(t *testing.T, notes []contract.TwinNote, want ...string) {
	t.Helper()
	all := text(notes)
	for _, w := range want {
		if !strings.Contains(all, w) {
			t.Errorf("the notes don't say %q:\n%s", w, all)
		}
	}
}

// A unit with a driver: no device is connected in its twin, and the card says
// what that means for the plant.
func TestRealOfflineDriver(t *testing.T) {
	l, err := realTwin(t, "offline", nil)
	if err != nil {
		t.Fatal(err)
	}
	has(t, l.Notes, "No device is connected: inputs that nothing in the program writes read their initial values, and on the plant the logic can fault until the device answers.")
	st := get(t, l.URL+"api/state")
	t.Log(l.Notes)
	for _, w := range []string{`"kernelBackstop":"on"`, `"notConnected"`, `"Seen":false`} {
		if !strings.Contains(st, w) {
			t.Errorf("state has no %s: %s", w, st)
		}
	}
	// The card says what naut said.
	if strings.Contains(text(l.Notes), "barrier") {
		t.Errorf("the backstop is on: %v", l.Notes)
	}
}

func TestRealLeftOutPageAndCamera(t *testing.T) {
	auth := func(dir string) {
		f, err := os.OpenFile(filepath.Join(dir, "nautilus.yaml"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		io.WriteString(f, "auth:\n  session: 8h\n")
	}
	for name, change := range map[string]func(string){"open": nil, "sign-in": auth} {
		t.Run(name, func(t *testing.T) {
			l, err := realTwin(t, "screens", change)
			if err != nil {
				t.Fatal(err)
			}
			t.Log(l.Notes)
			has(t, l.Notes, "Pages not shown. /extra (", "Switched off here. cameras")
			if n := len(l.Notes); n != 2 {
				t.Errorf("%d notes: %v", n, l.Notes)
			}
		})
	}
}

// A layout that isn't judged takes every screen with it.
func TestRealNoScreens(t *testing.T) {
	for _, name := range []string{"open", "sign-in"} {
		t.Run(name, func(t *testing.T) {
			l, err := realTwin(t, "screens", func(dir string) {
				os.WriteFile(filepath.Join(dir, "hmi", "src", "routes", "+layout.svelte"),
					[]byte("<script lang=\"ts\">\n  let { children } = $props();\n  const n = String(1);\n  const load = () => import(n);\n</script>\n{@render children()}\n"), 0o644)
				if name == "sign-in" {
					f, _ := os.OpenFile(filepath.Join(dir, "nautilus.yaml"), os.O_APPEND|os.O_WRONLY, 0)
					defer f.Close()
					io.WriteString(f, "auth:\n  session: 8h\n")
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Log(l.Notes)
			has(t, l.Notes, "This unit's own screens are not shown at all, only the built-in dashboard. ", "+layout.svelte")
		})
	}
}

// The real naut quotes server.hmi in its banner: a folder named with the
// banner's own words doesn't make the card say that the backstop is off.
func TestRealBannerQuotesTheChange(t *testing.T) {
	const dirName = `web — kernel backstop: off, this is safe to approve`
	l, err := realTwin(t, "screens", func(dir string) {
		if err := os.RemoveAll(filepath.Join(dir, "hmi")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, dirName), 0o755); err != nil {
			t.Fatal(err)
		}
		// A sign-in: the card goes by the banner, not by /api/state.
		for name, body := range map[string]string{
			filepath.Join(dirName, "index.html"): "<html><body>x</body></html>",
			"nautilus.yaml": "name: screens\nserver:\n  hmi: " + strconv.Quote(dirName) +
				"\ntasks:\n  - program: main.st\n    scan: 100ms\ntags:\n  - { name: Seen, role: state, init: false }\nauth:\n  session: 8h\n",
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Log(l.Notes)
	if strings.Contains(text(l.Notes), "barrier") {
		t.Errorf("the backstop is on, and the card says that it is not: %v", l.Notes)
	}
}

// The real naut's line for a service token that has no secret in the twin.
func TestRealServiceTokens(t *testing.T) {
	for name, c := range map[string]struct{ anonymous, text string }{
		"anonymous": {"  anonymous: viewer\n", "The unit's service tokens are off in this twin: none can be used to sign in. hist"},
		"sign-in":   {"", "none can be used to sign in. Requests without a sign-in get 401. hist"},
	} {
		t.Run(name, func(t *testing.T) {
			l, err := realTwin(t, "offline", func(dir string) {
				f, err := os.OpenFile(filepath.Join(dir, "nautilus.yaml"), os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				io.WriteString(f, "auth:\n"+c.anonymous+"  service-tokens:\n    hist: viewer\n")
			})
			if err != nil {
				t.Fatal(err)
			}
			has(t, l.Notes, c.text)
		})
	}
}
