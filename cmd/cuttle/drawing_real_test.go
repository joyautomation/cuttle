package main

// The round for the drawing through a whole cuttle serve, with the real naut and the gate's own
// browser: a pipe that runs off the drawing, since its end is a text and not a number, passes
// every check with a warning.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// homeWithBrowser is a home that has the gate's browser installed, for a serve.
func homeWithBrowser(t *testing.T) string {
	t.Helper()
	shell := os.Getenv("CUTTLE_TEST_SHELL")
	if shell == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run: it needs CUTTLE_TEST_SHELL")
		}
		t.Skip("CUTTLE_TEST_SHELL isn't set")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(home, 0o755)
	dir := filepath.Join(home, ".local/share/cuttle/browser", filepath.Base(shell))
	os.MkdirAll(filepath.Dir(dir), 0o755)
	if out, err := exec.Command("cp", "-r", "--preserve=mode", "--reflink=auto", shell, dir).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v %s", err, out)
	}
	return home
}

func TestABrokenPipeGoesBackOnceWithARealNautAndChrome(t *testing.T) {
	const brokenPage = `<script>
	const end = '130';
</script>
<svg viewBox="0 0 400 200" style="width: 100%; height: 80vh"><path d={'M 20 100 H ' + (end + 8)} stroke="black" stroke-width="4" fill="none" /></svg>
`
	const first = `sed -i 's/^server:$/server:\n  hmi: hmi/' units/lift/nautilus.yaml
mkdir -p units/lift/hmi/src/routes
cat > units/lift/hmi/src/routes/+page.svelte <<'X'
` + brokenPage + `X
`
	pipe := func(d api.Detail) (n int) {
		for _, g := range d.Rounds[len(d.Rounds)-1].Gate {
			if !g.OK {
				t.Errorf("a check fails: %+v", g)
			}
			for _, x := range g.Diagnostics {
				t.Logf("round %d, %s: %s %s: %s", d.Round, g.Step, x.Severity, x.ID, x.Message)
				if x.ID == "hmi/render-warning" && strings.Contains(x.Message, "far outside") {
					n++
				}
			}
		}
		return n
	}
	for _, c := range []struct {
		what, second string
		stop         bool // serve is stopped while the agent works on the drawing
		rounds, left int
		state, why   string
	}{
		{"mended", "sed -i \"s/'130'/130/\" units/lift/hmi/src/routes/+page.svelte", false, 2, 0, store.DrawingTaken, ""},
		{"not mended", "echo '<!-- tried -->' >> units/lift/hmi/src/routes/+page.svelte", false, 2, 1, store.DrawingTaken, ""},
		{"on main before", "", false, 1, 1, "", ""}, // the agent changes a program: the warning isn't its doing
		{"serve stopped", "sleep 60", true, 1, 1, store.DrawingDropped, store.DrawingCut},
	} {
		t.Run(c.what, func(t *testing.T) {
			agent := "#!/bin/sh\ncase \"$(cat)\" in\n*'This round is for the drawing'*'far outside'*) " + c.second + " ;;\n*) " + first + " ;;\nesac\necho '@cost 0.01'\n"
			manifest, more := placeManifest, []string(nil)
			if c.state == "" {
				manifest = strings.Replace(manifest, "server:\n", "server:\n  hmi: hmi\n", 1)
				more = []string{"hmi/src/routes/+page.svelte", brokenPage}
				agent = "#!/bin/sh\necho '(* faster *)' >> units/lift/main.st\necho '@cost 0.01'\n"
			}
			l := realLiftToStart(t, agent, manifest, placeProgram, more...)
			l.env = []string{"HOME=" + homeWithBrowser(t)}
			l.up()
			defer func() { l.down() }()
			var id string
			l.c, id = l.fileRequestText("draw the lift")
			if c.stop {
				waitFor(t, "the round for the drawing", 3*time.Minute, func() bool {
					d := l.c.detail(id)
					return d.State == store.Working && len(d.Rounds) == 2 && d.Lease != nil && d.Lease.ContextFetched != nil
				})
				l.down()
				l.up()
				l.login()
			}
			d := l.until(id, store.Review)
			if len(d.Rounds) != c.rounds {
				t.Fatalf("%d rounds, want %d", len(d.Rounds), c.rounds)
			}
			if got := d.Rounds[0].Drawing; c.state == "" {
				if got != nil {
					t.Errorf("drawing %+v", got)
				}
			} else if got == nil || got.State != c.state || got.Why != c.why || d.Rounds[0].DrawingBack != nil {
				t.Errorf("drawing %+v", got)
			}
			if n := pipe(d); n != c.left {
				t.Errorf("%d warnings of the pipe on the card, want %d", n, c.left)
			}
		})
	}
}
