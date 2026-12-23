// Package scopetest runs the real gate in real scopes of systemd, whose limits
// hold. It is a package of its own because internal/gate's tests run where a
// stand-in for systemd-run drops them (internal/testns).
package scopetest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/gate"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
)

// A page that uses up the memory fails its unit, and the words say so. A page
// beside it that doesn't passes under the same limit.
func TestRealNautMemoryWithChrome(t *testing.T) {
	if os.Getenv("GITHUB_ACTIONS") == "" {
		t.Skip("only on GitHub's runner: it fills the memory of a scope, and nobody works on that machine")
	}
	env := func(name string) string {
		p, err := filepath.EvalSymlinks(os.Getenv(name))
		if err != nil || p == "" {
			t.Fatalf("%s: %q %v", name, p, err)
		}
		return p
	}
	naut, shell := env("CUTTLE_TEST_NAUT"), env("CUTTLE_TEST_SHELL")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exp := filepath.Join(root, "export")
	write := func(name, body string) {
		p := filepath.Join(exp, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("system.yaml", "version: 1\ninstances: [{name: a}]\nassign: [{unit: eats, on: a}, {unit: page, on: a}]\n")
	for unit, script := range map[string]string{
		"page": "",
		// It stops by itself at 3 GiB. So a limit that isn't there makes this test
		// red and doesn't take the machine's memory.
		"eats": "<script>\n\tconst all = [];\n\tfor (let i = 0; i < 48; i++) all.push(new Uint8Array(1 << 26).fill(1));\n</script>\n",
	} {
		write("units/"+unit+"/nautilus.yaml", "name: u\ntasks:\n  - { program: main.st, scan: 100ms }\nserver: { hmi: hmi }\n")
		write("units/"+unit+"/main.st", "PROGRAM Main\nVAR x : BOOL; END_VAR\nx := TRUE;\nEND_PROGRAM\n")
		write("units/"+unit+"/hmi/src/routes/+page.svelte", script+"<h1>x</h1>\n")
	}

	for _, c := range []struct {
		unit string
		ok   bool
		want []string
	}{
		{"page", true, []string{"All screens were opened in a browser"}},
		{"eats", false, []string{"used up the memory", "It was tried twice, and the gate's own page did open"}},
	} {
		t.Run(c.unit, func(t *testing.T) {
			g := &gate.Gate{Naut: naut, Scratch: filepath.Join(root, "gate", c.unit), Logf: t.Logf,
				Runner: &sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true}}
			if err := os.MkdirAll(g.Scratch, 0o700); err != nil {
				t.Fatal(err)
			}
			g.Browser = &gate.Browser{MayRender: func() error { return nil },
				Runner: &sandbox.Bwrap{Roots: []string{g.Scratch}, Refuse: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true, Browser: shell}}
			g.Browser.Look = func(ctx context.Context) error {
				first, err := g.CheckBrowser(ctx)
				t.Logf("a look at the browser: first %v, then %v", first, err)
				return err
			}
			limits := watchScopes()
			from := time.Now()
			st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{c.unit}, Changed: []string{"units/" + c.unit + "/x"}})
			seen := limits()
			if err != nil {
				t.Fatal(err)
			}
			ok, said := len(st) > 0, ""
			for _, s := range st {
				ok = ok && s.OK
				if s.Step == store.StepScreens {
					for _, d := range s.Diagnostics {
						said += d.Message + "\n"
					}
				}
			}
			t.Logf("%.1f s, passed %v, scopes %q:\n%s", time.Since(from).Seconds(), ok, seen, said)
			// Before the verdict: without the limit that says nothing.
			if len(seen) == 0 {
				t.Error("no scope of a render was seen")
			}
			for scope, l := range seen {
				if want := fmt.Sprintf("max %d, swap 0", 2<<30); l != want {
					t.Errorf("the limits of %s are %q, want %q", scope, l, want)
				}
			}
			if ok != c.ok {
				t.Errorf("the gate passes: %v: %+v", ok, st)
			}
			for _, w := range c.want {
				if !strings.Contains(said, w) {
					t.Errorf("no %q", w)
				}
			}
		})
	}
}

// watchScopes reads from outside, until its answer is called, which memory limits
// the kernel holds each render's scope to.
func watchScopes() (limits func() map[string]string) {
	stop, done := make(chan struct{}), make(chan map[string]string)
	uid := os.Getuid()
	scopes := fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service/app.slice/cuttle-%s-*.scope", uid, uid, sandbox.Render)
	go func() {
		seen := map[string]string{}
		for {
			dirs, _ := filepath.Glob(scopes)
			for _, d := range dirs {
				most, err := os.ReadFile(filepath.Join(d, "memory.max"))
				swap, err2 := os.ReadFile(filepath.Join(d, "memory.swap.max"))
				if err == nil && err2 == nil { // else it is gone already
					seen[filepath.Base(d)] = "max " + strings.TrimSpace(string(most)) + ", swap " + strings.TrimSpace(string(swap))
				}
			}
			select {
			case <-stop:
				done <- seen
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	return func() map[string]string { close(stop); return <-done }
}
