package sandbox

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Only NAUT_BROWSER=none is accepted, in every profile. Empty would be as good
// as unset.
func TestBwrapRefusesABrowser(t *testing.T) {
	b := newTB(t)
	for _, p := range []Profile{Agent, Gate, Twin} {
		for _, v := range []string{"", "None", "none ", "/opt/cuttle/bin/chromium"} {
			h, err := b.Start(context.Background(), Spec{Profile: p, Argv: []string{"/bin/true"}, Env: map[string]string{"NAUT_BROWSER": v}})
			if err == nil {
				h.Wait()
				t.Errorf("%s: NAUT_BROWSER=%q was accepted", p, v)
			} else if !strings.Contains(err.Error(), "NAUT_BROWSER") {
				t.Errorf("%s: NAUT_BROWSER=%q: refused for another reason: %v", p, v, err)
			}
		}
		for _, env := range []map[string]string{nil, {"NAUT_BROWSER": "none"}} {
			code, err, out := run(t, b, Spec{Profile: p, Argv: []string{"/usr/bin/env"}, Env: env})
			if code != 0 || err != nil || !strings.Contains("\n"+out, "\nNAUT_BROWSER=none\n") {
				t.Errorf("%s: want NAUT_BROWSER=none: %d %v\n%s", p, code, err, out)
			}
		}
	}
}

// naut check (the real one, CUTTLE_TEST_NAUT) doesn't look for a browser, even
// with one on PATH that works in the sandbox: Chrome behind a wrapper that turns
// Chrome's own sandbox off. The control runs the same check without the switch.
func TestBwrapRealNautFindsNoBrowser(t *testing.T) {
	missing := func(what string) {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: " + what)
		}
		t.Skip(what)
	}
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		missing("CUTTLE_TEST_NAUT is not set")
	}
	chrome, err := exec.LookPath("google-chrome")
	if err == nil {
		chrome, err = filepath.EvalSymlinks(chrome)
	}
	if err != nil {
		missing("no google-chrome")
	}
	b := newTB(t)
	wrapper := filepath.Join(b.dir(t, "wrapper"), "google-chrome")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec "+ToolsDir+"/chrome-files/chrome --no-sandbox \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b.Tools["naut"] = naut
	b.Tools["google-chrome"] = wrapper // the first name naut looks for
	b.Tools["chrome-files"] = filepath.Dir(chrome)

	unit := hmiUnit(t, b.dir(t, "unit"), "")

	// check returns naut's "render" and all it printed.
	check := func(t *testing.T, p Profile, argv ...string) (render, out string) {
		t.Helper()
		// The agent profile's limits for all three: a twin's are tight for Chrome.
		_, err, out := run(t, b, Spec{Profile: p, Argv: append(argv, ToolsDir+"/naut", "check", "--json", "."),
			ReadOnly: []Bind{{Src: unit, Dst: "/work"}}, Dir: "/work", Limits: defaultLimits[Agent]})
		if err != nil {
			t.Fatalf("naut: %v %s", err, out)
		}
		var res struct{ Render string }
		if i := strings.Index(out, "{"); i >= 0 {
			json.NewDecoder(strings.NewReader(out[i:])).Decode(&res)
		}
		return res.Render, out
	}
	const none = "no Chrome, Chromium or Edge on this machine"
	for _, p := range []Profile{Agent, Gate, Twin} {
		t.Run(string(p), func(t *testing.T) {
			if render, out := check(t, p, "/usr/bin/env"); render != "no-browser" || !strings.Contains(out, none) {
				t.Errorf("naut looked for a browser: render %q, want %q in:\n%s", render, none, out)
			}
			render, out := check(t, p, "/usr/bin/env", "-u", "NAUT_BROWSER")
			if strings.Contains(out, none) {
				t.Errorf("control: naut didn't find the browser, so the check above proves nothing:\n%s", out)
			}
			// The gate has no loopback TCP, so there the page can't be served.
			if p != Gate && render != "done" {
				t.Errorf("control: the browser doesn't work: render %q:\n%s", render, out)
			}
		})
	}
}

// hmiUnit writes a unit with one screen into dir, whose page runs body.
func hmiUnit(t *testing.T, dir, body string) string {
	t.Helper()
	for name, text := range map[string]string{
		"main.st":       "PROGRAM Main\nVAR x : BOOL; END_VAR\nx := TRUE;\nEND_PROGRAM\n",
		"nautilus.yaml": "name: u\ntasks:\n  - { program: main.st, scan: 100ms }\nserver: { hmi: hmi }\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	hmiApp(t, dir, body)
	return dir
}
