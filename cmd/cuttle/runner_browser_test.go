package main

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/adapter/fake"
	"github.com/joyautomation/cuttle/internal/gatebrowser"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// browserHome is a home folder with a browser where the installer puts it, and
// returns that folder.
func browserHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	root, err := gatebrowser.DefaultRoot()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "1.2.3.4")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sandbox.BrowserLauncher), []byte(sandbox.BrowserLauncherText), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func fakeRunnerOpts(t *testing.T) runnerOpts {
	t.Helper()
	dir := t.TempDir()
	naut := filepath.Join(dir, "naut")
	os.WriteFile(naut, []byte("#!/bin/sh\necho nautilus 0.0.0-test\n"), 0o755)
	script := filepath.Join(dir, "agent")
	os.WriteFile(script, []byte("#!/bin/sh\necho hi\n"), 0o755)
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return runnerOpts{State: state, Naut: naut, Script: script, DailyBudgetUSD: 50}
}

// A runner can't be given the gate's browser, and one that has it all the same
// doesn't start, not even unsandboxed.
func TestRunnerRefusesABrowser(t *testing.T) {
	dir := browserHome(t)
	for i := range reflect.TypeFor[runnerOpts]().NumField() {
		if n := reflect.TypeFor[runnerOpts]().Field(i).Name; strings.Contains(strings.ToLower(n), "browser") {
			t.Errorf("a runner has the option %s", n)
		}
	}
	t.Setenv(sandbox.UnsafeEnv, "1")
	made := runnerSandbox
	defer func() { runnerSandbox = made }()
	runnerSandbox = func(tools map[string]string, roots, refuse []string) *sandbox.Bwrap {
		b := made(tools, roots, refuse)
		b.Browser = dir
		return b
	}
	r, err := newRunner(context.Background(), fakeRunnerOpts(t))
	if err == nil {
		r.Lock.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "gets no browser") {
		t.Errorf("a runner with a browser: %v", err)
	}
}

// The agent's sandbox as newRunner makes it, on a machine with the browser: the
// browser isn't in it, can't be bound, and doesn't work when it is there anyway.
func TestRunnersAgentSeesNoBrowserWithChrome(t *testing.T) {
	dir := browserHome(t)
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	shells, _ := filepath.Glob(filepath.Join(realHome, ".cache/ms-playwright/chromium_headless_shell-*/chrome-headless-shell-linux64"))
	if dir := os.Getenv("CUTTLE_TEST_SHELL"); dir != "" {
		shells = []string{dir}
	}
	if naut == "" || len(shells) == 0 {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run: it needs CUTTLE_TEST_NAUT and CUTTLE_TEST_SHELL")
		}
		t.Skip("CUTTLE_TEST_NAUT isn't set, or there is no headless shell")
	}
	o := fakeRunnerOpts(t)
	o.Naut = naut
	forced := false
	made := runnerSandbox
	defer func() { runnerSandbox = made }()
	runnerSandbox = func(tools map[string]string, roots, refuse []string) *sandbox.Bwrap {
		if forced {
			tools["shell"] = shells[len(shells)-1]
		}
		return made(tools, roots, refuse)
	}
	// start runs argv in the agent's profile of a new runner.
	start := func(ro []sandbox.Bind, argv ...string) (int, string, error) {
		t.Helper()
		r, err := newRunner(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Lock.Close()
		unit := filepath.Join(o.State, "rounds", "unit")
		writeScreenUnit(t, unit)
		var out bytes.Buffer
		sb, ok := r.Adapter.(*fake.Fake).Runner.(*sandbox.Bwrap)
		if !ok {
			t.Fatal("not in the sandbox")
		}
		h, err := sb.Start(context.Background(), sandbox.Spec{Profile: sandbox.Agent, Argv: argv, Dir: "/work",
			ReadOnly: append(ro, sandbox.Bind{Src: unit, Dst: "/work"}), Stdout: &out, Stderr: &out})
		if err != nil {
			return 0, "", err
		}
		code, err := h.Wait()
		return code, out.String(), err
	}
	if code, out, err := start(nil, "/bin/ls", "/work/nautilus.yaml", sandbox.BrowserDir, dir); err != nil || code == 0 || strings.Count(out, "No such file") != 2 {
		t.Errorf("want the unit, and neither %s nor %s: %d %v %s", sandbox.BrowserDir, dir, code, err, out)
	}
	if _, _, err := start([]sandbox.Bind{{Src: dir, Dst: "/b"}}, "/bin/true"); err == nil || !strings.Contains(err.Error(), "not under a sandbox root") {
		t.Errorf("a bind of the browser: %v", err)
	}
	forced = true
	shell := sandbox.ToolsDir + "/shell/chrome-headless-shell"
	if code, out, err := start(nil, shell, "--version"); err != nil || code != 0 || !strings.Contains(out, "Chrome") {
		t.Fatalf("the forced browser proves nothing: %d %v %s", code, err, out)
	}
	_, out, err := start(nil, "/usr/bin/env", "NAUT_BROWSER="+shell, sandbox.ToolsDir+"/naut", "check", "--json", ".")
	if err != nil || !strings.Contains(strings.ReplaceAll(out, " ", ""), `"render":"no-browser"`) || strings.Contains(out, "no Chrome, Chromium or Edge") {
		t.Errorf("a browser that is there and named must not start: %v %s", err, out)
	}
}

// realHome is the home folder before a test sets another.
var realHome, _ = os.UserHomeDir()

// writeScreenUnit writes a unit with one screen of its own.
func writeScreenUnit(t *testing.T, dir string) {
	t.Helper()
	for name, text := range map[string]string{
		"main.st":                     "PROGRAM Main\nVAR x : BOOL; END_VAR\nx := TRUE;\nEND_PROGRAM\n",
		"nautilus.yaml":               "name: u\ntasks:\n  - { program: main.st, scan: 100ms }\nserver: { hmi: hmi }\n",
		"hmi/src/app.html":            "<!doctype html><html><head>%sveltekit.head%</head><body><div>%sveltekit.body%</div></body></html>\n",
		"hmi/src/routes/+layout.ts":   "export const ssr = false;\nexport const prerender = false;\n",
		"hmi/src/routes/+page.svelte": "<h1>Pump</h1>\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Only the command that a person types installs a browser.
func TestOnlyTheCommandInstallsABrowser(t *testing.T) {
	found := 0
	for _, dir := range []string{"..", "../../internal"} {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			b, err := os.ReadFile(p)
			if strings.Contains(string(b), "gatebrowser.Installer") {
				found++
				if filepath.Base(p) != "gate_browser.go" {
					t.Errorf("%s installs a browser", p)
				}
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if found == 0 {
		t.Error("the command doesn't either: this test looks for the wrong words")
	}
}
