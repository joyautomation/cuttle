package gate

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/sandbox"
)

// writeUnit writes files into dir, each page as one that throws.
func writeUnit(t *testing.T, dir string, files map[string]string, pages ...string) {
	t.Helper()
	all := map[string]string{}
	for f, body := range files {
		all[f] = body
	}
	for _, p := range pages {
		all["hmi/src/routes"+p+"/+page.svelte"] = "<script>throw new Error('boom')</script>\n<h1>x</h1>\n"
	}
	for f, body := range all {
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Pages whose address naut's server takes, and pages beside them that it doesn't.
var (
	hiddenPages = []string{"/api/x", "/api/state", "/api/a/b", "/(ops)/api/y", "/signin", "/(ops)/auth/(x)/oidc/start", "/auth/oidc/callback", "/auth/oidc/elevated",
		"/alarm-ack/x", "/_nautilus", "/_nautilus/x", "/app.js", "/pwa.js", "/sw.js", "/manifest.webmanifest", "/icon-192.png", "/icon-512.png", "/apple-touch-icon.png",
		"/file", "/(ops)/in/file", "/a b.txt"}
	openPages = []string{"/api", "/apix", "/API/x", "/signin/x", "/Signin", "/auth/oidc", "/auth/oidc/start/x", "/alarm-ack", "/alarm-ack/a/b", "/alarm-inbound/sms", "/quorum/v1/x", "/assets/x", "/_app/x",
		"/index.html", "/folder", "/file/x", "/in", "/a b", "/a%2Fb", "/(ops)/g", "/ü"}
	besidePages = map[string]string{"hmi/static/file": "x", "hmi/static/in/file": "x", "hmi/static/a b.txt": "x", "hmi/static/folder/index.html": "<h1>x</h1>", "hmi/static/index.html": "<h1>x</h1>"}
)

func TestOwnPages(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, besidePages, slices.Concat(hiddenPages, openPages, []string{"/api/[id]", "/[...rest]", "/app.css", "/dangling", "/linked", ""})...)
	r := filepath.Join(dir, "hmi")
	os.Symlink("nowhere", filepath.Join(r, "static", "dangling"))
	os.Symlink("folder", filepath.Join(r, "static", "linked"))
	os.Symlink("/etc", filepath.Join(r, "src/routes/away")) // naut doesn't go in, and nor does this
	os.WriteFile(filepath.Join(r, "src/routes/api/+layout.svelte"), nil, 0o644)
	pages, served, err := ownPages(dir, "hmi")
	if err != nil {
		t.Fatal(err)
	}
	sorted := func(l ...[]string) []string { s := slices.Concat(l...); slices.Sort(s); return s }
	also := []string{"/app.css", "/dangling", "/linked"}
	if got, want := sorted(served), sorted(hiddenPages, also); !slices.Equal(got, want) {
		t.Errorf("hidden:\n%q\nwant\n%q", got, want)
	}
	if got, want := sorted(pages), sorted(hiddenPages, openPages, also, []string{"/", "/api/[id]", "/[...rest]"}); !slices.Equal(got, want) {
		t.Errorf("all:\n%q\nwant\n%q", got, want)
	}
	// An app at another place, and none.
	os.Rename(r, filepath.Join(dir, "ui"))
	if again, _, err := ownPages(dir, "ui"); err != nil || len(again) != len(pages) {
		t.Errorf("%d pages, %v", len(again), err)
	}
	if _, _, err := ownPages(dir, "hmi"); err == nil {
		t.Error("no app, and no error")
	}
}

// The rule is as the pinned naut is: every page here throws. Of the hidden ones
// it says nothing. When it begins to, this fails, and the rule has to go (what
// naut says itself is better). Every other page's error it does tell.
func TestRealNautServesItselfWithChrome(t *testing.T) {
	naut, _ := realNaut(t)
	shell := os.Getenv("CUTTLE_TEST_SHELL")
	if shell == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_SHELL is not set")
		}
		t.Skip("CUTTLE_TEST_SHELL isn't set")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if naut, err = filepath.EvalSymlinks(naut); err != nil {
		t.Fatal(err)
	}
	g := &Gate{Naut: naut, Scratch: filepath.Join(root, "scratch"),
		Browser: &Browser{Runner: &sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true, Browser: shell}, MayRender: func() error { return nil }}}
	for what, pages := range map[string][]string{"hidden": hiddenPages, "open": openPages} {
		t.Run(what, func(t *testing.T) {
			dir := filepath.Join(root, what)
			writeUnit(t, dir, realUnits()["page"])
			writeUnit(t, dir, besidePages, pages...)
			o, bad, err := g.render(context.Background(), "u", dir, nil)
			if err != nil || bad != nil {
				t.Fatalf("%v %+v", err, bad)
			}
			res := readCheck(o.out)
			if res == nil || *res.Render != "done" {
				t.Fatalf("exit %d: %s", o.code, o.out)
			}
			told := map[string]bool{}
			for _, d := range *res.Diagnostics {
				if route, _, text, ok := screenText(d); ok && d.ID == renderError && strings.Contains(text, "boom") {
					told[route] = true
				} else if d.Severity == "error" && !strings.HasPrefix(text, "the page is blank") { // as one that throws is
					t.Errorf("%+v", d)
				}
			}
			for _, p := range pages {
				if told[p] != (what == "open") {
					t.Errorf("%s: its error is told: %v", p, told[p])
				}
			}
		})
	}
}
