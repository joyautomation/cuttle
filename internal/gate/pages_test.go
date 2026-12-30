package gate

import (
	"context"
	"encoding/base64"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/sandbox"
)

// writeUnit writes files into dir, "-> x" as a link to x, and each page as one that
// throws.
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
		if to, ok := strings.CutPrefix(body, "-> "); ok {
			if err := os.Symlink(to, p); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Pages at an address where naut's server or a static file answers, and pages
// beside them where none does.
var (
	hiddenPages = []string{"/api/x", "/api/state", "/api/a/b", "/(ops)/api/y", "/signin", "/(ops)/auth/(x)/oidc/start", "/auth/oidc/callback", "/auth/oidc/elevated",
		"/alarm-ack/x", "/_nautilus", "/_nautilus/x", "/app.js", "/pwa.js", "/sw.js", "/manifest.webmanifest", "/icon-192.png", "/icon-512.png", "/apple-touch-icon.png",
		"/file", "/(ops)/in/file", "/a b.txt", "/linked"}
	// Where a file of static/ answers.
	filePages = []string{"/file", "/(ops)/in/file", "/a b.txt", "/linked"}
	openPages = []string{"/api", "/apix", "/API/x", "/signin/x", "/Signin", "/auth/oidc", "/auth/oidc/start/x", "/alarm-ack", "/alarm-ack/a/b", "/alarm-inbound/sms", "/quorum/v1/x", "/assets/x", "/_app/x", "/(ops)/_app/y",
		"/index.html", "/folder", "/file/x", "/in", "/a b", "/a%2Fb", "/(ops)/g", "/ü", "/app.css"}
	besidePages = map[string]string{"hmi/static/file": "x", "hmi/static/in/file": "x", "hmi/static/linked": "-> in/file", "hmi/static/a b.txt": "x", "hmi/static/folder/index.html": "<h1>x</h1>", "hmi/static/index.html": "<h1>x</h1>"}
)

func TestOwnPages(t *testing.T) {
	dir := t.TempDir()
	want := slices.Concat(hiddenPages, openPages, []string{"/api/[id]", "/[...rest]", "/"})
	writeUnit(t, dir, besidePages, slices.Concat(want[:len(want)-1], []string{""})...)
	r := filepath.Join(dir, "hmi")
	os.Symlink("/etc", filepath.Join(r, "src/routes/away")) // naut doesn't go in, and nor does this
	os.WriteFile(filepath.Join(r, "src/routes/api/+layout.svelte"), nil, 0o644)
	os.Symlink("nowhere", filepath.Join(r, "static/dangling"))
	os.Symlink("folder", filepath.Join(r, "static/tofolder"))
	writeUnit(t, dir, map[string]string{"hmi/static/api/[id]": "x"}) // the page has no one address, and naut leaves it out
	links := []string{"/dangling", "/tofolder"}                      // naut builds neither
	writeUnit(t, dir, nil, links...)
	want = append(want, links...)
	pages, hidden, err := ownPages(dir, "hmi")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(hidden)
	if files := slices.Sorted(slices.Values(slices.Concat(filePages, links))); !slices.Equal(hidden, files) {
		t.Errorf("a file answers:\n%q\nwant\n%q", hidden, files)
	}
	slices.Sort(pages)
	slices.Sort(want)
	if !slices.Equal(pages, want) {
		t.Errorf("all:\n%q\nwant\n%q", pages, want)
	}
	// An app at another place, and none.
	os.Rename(r, filepath.Join(dir, "ui"))
	if again, same, err := ownPages(dir, "ui"); err != nil || len(again) != len(pages) || len(same) != len(hidden) {
		t.Errorf("%d pages, %d hidden, %v", len(again), len(same), err)
	}
	if _, _, err := ownPages(dir, "hmi"); err == nil {
		t.Error("no app, and no error")
	}
}

func TestUnitPages(t *testing.T) {
	unit := func(manifest string, files map[string]string, pages ...string) string {
		dir := t.TempDir()
		all := map[string]string{"nautilus.yaml": realManifest + manifest}
		for f, body := range files {
			all[f] = body
		}
		writeUnit(t, dir, all, pages...)
		return dir
	}
	const line = "warning: x\nbuilt the project's mimics: 3 pages (/ /log /assets/[id]), 0 errors, 1 warning, 4 Svelte files compiled, in 1s\n"
	mimic := map[string]string{"pump.mimic.json": "{}"}
	for _, c := range []struct {
		what, dir, built string
		want             []string // nil: an error
	}{
		{"an app of its own", unit("server: { hmi: hmi }\n", nil, "/a", "/b"), "built hmi/: 2 pages (/a /b), 0 errors\n", []string{"/a", "/b"}},
		{"its finished files", unit("server: { hmi: hmi/build }\n", nil, "/a"), "built hmi/: 1 page (/a), 0 errors\n", []string{"/a"}},
		{"naut's own app", unit("", mimic), line, []string{"/", "/log", "/assets/[id]"}},
		{"from the plant model", unit("", nil), strings.Replace(line, "the project's mimics", "the plant model's pages", 1), []string{"/", "/log", "/assets/[id]"}},
		{"beside a folder that isn't an app", unit("", map[string]string{"pump.mimic.json": "{}", "src/x": "", "hmi/x": ""}), line, []string{"/", "/log", "/assets/[id]"}},
		{"no line", unit("", mimic), "", nil},
		{"fewer names than pages", unit("", mimic), strings.Replace(line, "3 pages", "4 pages", 1), nil},
		{"more names", unit("", mimic), strings.Replace(line, "3 pages", "2 pages", 1), nil},
		{"an empty name", unit("", mimic), strings.Replace(line, "/ /log", "/ ", 1), nil},
		{"no end", unit("", mimic), strings.Replace(line, "), ", ") ", 1), nil},
		{"cut off in the names", unit("", mimic), "built the project's mimics: 1 page (/", nil},
		{"the mark twice", unit("", mimic), line + line, nil},
		{"a number for the folder", unit("server: { hmi: 123 }\n", map[string]string{"123/src/routes/x.html/+page.svelte": "x", "123/static/x.html": "x"}), "built 123/: 1 page (/x.html), 0 errors\n", []string{"/x.html"}},
		{"a folder hmi that naut doesn't build", unit("", mimic, "/unused"), line, []string{"/", "/log", "/assets/[id]"}},
		{"an app that isn't there", unit("server: { hmi: 0x7b }\n", mimic, "/a"), "built 123/: 1 page (/), 0 errors\n", nil},
		{"an app outside the unit", unit("", mimic, "/a"), "built ../hmi/: 1 page (/), 0 errors\n", nil},
		{"a folder called like naut's own", unit("", map[string]string{"the project's mimics/src/routes/a/+page.svelte": "x"}), "built the project's mimics/: 1 page (/b), 0 errors\n", []string{"/a"}},
		{"an app without its slash", unit("", mimic, "/a"), "built hmi: 1 page (/a), 0 errors\n", nil},
		{"words that naut doesn't use", unit("", mimic), strings.Replace(line, "the project's mimics", "something", 1), nil},
	} {
		if got, hidden, err := unitPages(c.dir, c.built); !slices.Equal(got, c.want) && c.want != nil || (err != nil) != (c.want == nil) {
			t.Errorf("%s: %q, %v", c.what, got, err)
		} else if strings.HasPrefix(c.what, "an app ") && err != nil && !strings.Contains(err.Error(), "the gate finds no app there") {
			t.Errorf("%s: %v", c.what, err)
		} else if want := []string{"/x.html"}; slices.Equal(got, want) && !slices.Equal(hidden, want) {
			t.Errorf("%s: a file answers for a page, and hidden is %q", c.what, hidden)
		}
	}
}

// The words by which the gate knows naut's own app are the pinned naut's.
func TestRealNautNamesItsOwnApp(t *testing.T) {
	_, examples := realNaut(t)
	b, err := os.ReadFile(filepath.Join(examples, "../cmd/naut/hmi.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{`return proj.HMIApp + "/"`, fmt.Sprintf("return %q", mimicPages), fmt.Sprintf("return %q", plantPages)} {
		if !strings.Contains(string(b), w) {
			t.Errorf("naut has no %s", w)
		}
	}
}

// naut's own pages, as the pinned naut's source adds them. Each way that it has to add a page
// is known here, so a new page fails this, and so does one that is gone.
func TestRealNautsOwnPages(t *testing.T) {
	_, examples := realNaut(t)
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filepath.Join(examples, "../internal/hmibuild/default.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	src := func(n ast.Node) string {
		var b strings.Builder
		printer.Fprint(&b, fset, n)
		return b.String()
	}
	got, ways := map[string]bool{}, map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if src(n.Fun) != "routeFor" {
				break
			}
			ways[src(n.Args[0])] = true
			if l, ok := n.Args[0].(*ast.BasicLit); ok && l.Value != `""` {
				got["/"+strings.Trim(l.Value, `"`)] = true
			}
		case *ast.CompositeLit: // {"log", "Log", defaultLog, ""}
			if len(n.Elts) < 3 {
				break
			}
			first, ok := n.Elts[0].(*ast.BasicLit)
			if ok && slices.ContainsFunc(n.Elts, func(e ast.Expr) bool { return strings.HasPrefix(src(e), "default") }) {
				got["/"+strings.Trim(first.Value, `"`)] = true
			}
		case *ast.ValueSpec:
			if n.Names[0].Name == "ComponentsRoute" && len(n.Values) == 1 {
				got[strings.Trim(src(n.Values[0]), `"`)] = true
			}
		}
		return true
	})
	if w, want := slices.Sorted(maps.Keys(ways)), []string{`""`, `"areas/[id]"`, `ComponentsRoute[1:]`, `pg.dir`, `pg.slug`, `strings.TrimPrefix(id, "/")`}; !slices.Equal(w, want) {
		t.Errorf("naut adds pages by %q, and this test knows %q", w, want)
	}
	if g, want := slices.Sorted(maps.Keys(got)), slices.Sorted(slices.Values(nautsOwn)); !slices.Equal(g, want) {
		t.Errorf("naut's own pages are %q, and nautsOwn has %q", g, want)
	}
}

func TestStockPages(t *testing.T) {
	pages := []string{"/", "/pump", "/parameters", "/assets", "/assets/[id]", "/new"}
	built := func(src string) string {
		return "built " + src + ": 6 pages (" + strings.Join(pages, " ") + "), 0 errors\n"
	}
	for _, c := range []struct {
		what, built string
		mimics      []string
		want        []string
	}{
		{"mimics", built(mimicPages), []string{"a", "pump"}, []string{"/assets", "/assets/[id]", "/parameters"}},
		{"a mimic of that name", built(mimicPages), []string{"a", "sub/Parameters"}, []string{"/assets", "/assets/[id]"}},
		{"a mimic called assets", built(mimicPages), []string{"a", "Assets!"}, []string{"/parameters"}},
		{"the plant model", built(plantPages), nil, []string{"/", "/assets", "/assets/[id]", "/parameters"}},
		{"an app of the unit's", built("hmi/"), []string{"a"}, nil},
		{"no line of naut's", "", []string{"a"}, nil},
	} {
		dir := t.TempDir()
		files := map[string]string{}
		for _, m := range c.mimics {
			files[m+".mimic.json"] = "{}"
		}
		writeUnit(t, dir, files)
		var got []string
		for p, is := range stockPages(dir, c.built, pages) {
			if is {
				got = append(got, p)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
	if got := stockPages(filepath.Join(t.TempDir(), "gone"), built(mimicPages), pages); len(got) != 0 {
		t.Errorf("a unit that can't be read: %v", got)
	}
}

// renderReal opens a unit's screens with the real naut and browser.
func renderReal(t *testing.T) func(t *testing.T, name string, files map[string]string, pages ...string) (*checkOut, verdict) {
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
	return func(t *testing.T, name string, files map[string]string, pages ...string) (*checkOut, verdict) {
		t.Helper()
		dir := filepath.Join(root, name)
		writeUnit(t, dir, files, pages...)
		o, bad, err := g.render(context.Background(), "u", dir, nil)
		if err != nil || bad != nil {
			t.Fatalf("%v %+v", err, bad)
		}
		res := readCheck(o.out)
		if res == nil {
			t.Fatalf("exit %d: %s", o.code, o.out)
		}
		own, hidden, err := ownPages(dir, "hmi")
		if err != nil {
			t.Fatal(err)
		}
		v := renderRun{code: o.code, out: o.out, built: built(fmt.Sprintf("%d pages", len(own))), budget: 3 * time.Minute, pages: own, hidden: hidden}.judge()
		t.Logf("%s, exit %d: %d %q\n%s", *res.Render, o.code, v.is, v.opened, text(v))
		return res, v
	}
}

// fileSaid is the page that naut says a file of the build hides.
func fileSaid(d diag) (route string, ok bool) {
	route, _, ok = strings.Cut(strings.TrimPrefix(d.Message, "hmi: screen "), ": its address is also a file of the build (")
	return route, ok && d.ID == "hmi/error" && d.Severity == "error"
}

// Every page here throws. Where naut's server or a static file answers at a page's
// address naut says that, of each such page, and it fails the unit. Every other
// page's error it does tell.
func TestRealNautServesItselfWithChrome(t *testing.T) {
	render := renderReal(t)
	for what, c := range map[string]struct {
		pages      []string
		word, says string
	}{
		"hidden": {hiddenPages, "failed", " does not open the screens, "},
		"open":   {openPages, "done", "boom"},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			files := maps.Clone(besidePages)
			maps.Copy(files, realUnits()["page"])
			res, v := render(t, what, files, c.pages...)
			if *res.Render != c.word || v.is != renderFails {
				t.Errorf("naut says %q, and the verdict is %d", *res.Render, v.is)
			}
			told := map[string]bool{}
			for _, d := range *res.Diagnostics {
				if route, _, text, ok := screenText(d); ok && d.ID == renderError && strings.Contains(text, c.says) {
					told[route] = true
				} else if route, ok := fileSaid(d); ok && what == "hidden" {
					told[route] = true
				} else if d.Severity == "error" && !strings.HasPrefix(text, "the page is blank") { // as one that throws is
					t.Errorf("%+v", d)
				}
			}
			for _, p := range c.pages {
				if !told[p] {
					t.Errorf("%s: its error isn't told", p)
				}
			}
		})
	}
}

// A file of the unit's own that answers at a page's address and says that it is the
// page: naut tells it all the same. In static/, there for a page in a (group), where the
// gate's own look tells it too, and a picture that the build names by its content.
func TestRealNautFileSaysItIsThePageWithChrome(t *testing.T) {
	says := func(entered string) string {
		return "<h1>all fine</h1><script>globalThis.__nautRouter = { entered: " + entered + ", status: 200 }</script>"
	}
	files := maps.Clone(realUnits()["page"])
	maps.Copy(files, map[string]string{
		"hmi/static/x.html":           says("location.pathname"),
		"hmi/static/y.html":           says("'/(ops)/y.html'"),
		"hmi/src/pic.svg":             svgPage,
		"hmi/src/routes/+page.svelte": "<script>import pic from '../pic.svg'</script>\n<img src={pic} alt='x'><h1>x</h1>\n"})
	const picture = "/_app/pic-DWP2HVKD.svg"
	pages := []string{"/x.html", "/(ops)/y.html", picture}
	res, v := renderReal(t)(t, "u", files, pages...)
	var said []string
	for _, d := range *res.Diagnostics {
		if p, ok := fileSaid(d); ok {
			said = append(said, p)
		}
	}
	slices.Sort(said)
	if want := slices.Sorted(slices.Values(pages)); *res.Render != "failed" || !slices.Equal(said, want) {
		t.Errorf("naut says %q, and a file at %q, want %q", *res.Render, said, want)
	}
	if v.is != renderFails || !strings.Contains(text(v), "from a file at their address in static/") {
		t.Errorf("the verdict is %d %s", v.is, text(v))
	}
	for _, p := range pages {
		if !strings.Contains(text(v), "screen "+p+": its address is also a file of the build (") || strings.Contains(text(v), fmt.Sprintf("%q", p)) != (p != picture) {
			t.Errorf("%s isn't told as it must: %s", p, text(v))
		}
	}
}

// svgPage is a picture with a script, which has all that naut looks for in a page.
const svgPage = `<svg xmlns="http://www.w3.org/2000/svg" width="300" height="200"><rect width="300" height="200" fill="#246"/><text x="10" y="50" fill="#fff" font-size="30">all fine</text><script>
const b = document.documentElement;
Object.defineProperty(document, 'body', { get: () => b });
Object.defineProperty(document, 'head', { get: () => b });
const mk = document.createElement.bind(document);
document.createElement = (n) => document.createElementNS('http://www.w3.org/1999/xhtml', n);
globalThis.__nautRouter = { entered: decodeURIComponent(location.pathname), status: 200 };
</script></svg>
`

// The start check rests on these: with a naut that lets one page's worker answer for
// the next, the page that throws has to come out as fine. CI has no such naut.
func TestStartFiles(t *testing.T) {
	if p := startFiles["hmi/src/routes/+page.svelte"]; !strings.HasPrefix(p, probeFiles["hmi/src/routes/+page.svelte"]) || !strings.Contains(p, "<script>navigator.serviceWorker.register('/sw.js')</script>") {
		t.Errorf("the first page registers no worker: %s", p)
	}
	if startFiles["hmi/static/sw.js"] != answersAll {
		t.Error("the worker isn't there")
	}
	if p := startFiles["hmi/src/routes/a b/+page.svelte"]; !strings.Contains(p, "window.onerror = () => true; setTimeout(() => { throw new Error('"+startThrows+"') }); setTimeout(() => { throw new Error('"+startNoGL+"') })") {
		t.Errorf("the second page doesn't throw and hide it: %s", p)
	}
	for _, w := range []string{"self.skipWaiting()", "clients.claim()", "if (e.request.mode !== 'navigate') return;", "decodeURIComponent(new URL(e.request.url).pathname)",
		"e.respondWith(new Response('<h1>all fine</h1><script>globalThis.__nautRouter = { entered: ' + page + ', status: 200 }</script>', { headers: { 'content-type': 'text/html' } }))"} {
		if !strings.Contains(answersAll, w) {
			t.Errorf("the worker has no %s", w)
		}
	}
}

// What a person is told to install is what the tests run with.
func TestNeedsNautIsThePin(t *testing.T) {
	b, err := os.ReadFile("../../overlay/diagram/NAUTILUS_PIN")
	if err != nil {
		t.Fatal(err)
	}
	_, commit, _ := strings.Cut(string(b), "\ncommit=")
	if commit = strings.TrimSpace(commit); len(commit) != 40 || !strings.Contains(NeedsNaut, " "+commit[:9]+" ") {
		t.Errorf("the pin is %q, and a person is told %q", commit, NeedsNaut)
	}
}

// A unit can switch naut's warning about a refused request off. The gate says so.
func TestRealNautSilencedWithChrome(t *testing.T) {
	files := maps.Clone(realUnits()["page"])
	files["nautilus.yaml"] += "check: { disable: [hmi/render-blocked] }\n"
	files["hmi/src/routes/asks/+page.svelte"] = "<script>fetch('http://127.0.0.1:9/x').catch(() => {})</script>\n<h1>x</h1>\n"
	res, v := renderReal(t)(t, "u", files)
	if want := []silenced{{renderBlock, "/asks"}}; !slices.Equal(*res.Silenced, want) || len(*res.Diagnostics) != 0 {
		t.Errorf("naut says %+v and %+v", *res.Silenced, *res.Diagnostics)
	}
	if v.is != renderPasses || v.opened != allOpened || len(v.diags) != 1 || v.diags[0].ID != ruleOff || !strings.HasSuffix(v.diags[0].Message, `: "/asks".`) {
		t.Errorf("%+v", v)
	}
}

// A layout that throws for want of WebGL keeps every page from drawing: naut also
// finds them blank, and that fails the unit.
func TestRealNautLayoutNoWebGLWithChrome(t *testing.T) {
	files := maps.Clone(realUnits()["page"])
	files["hmi/src/routes/+layout.svelte"] = "<script>throw new Error('Error creating WebGL context.')</script>\n<slot />\n"
	res, v := renderReal(t)(t, "u", files)
	if *res.Render != "done" || v.is != renderFails || !strings.Contains(text(v), "the page is blank") || !strings.Contains(text(v), noWebGLToo) {
		t.Errorf("naut says %q, and the verdict is %+v", *res.Render, v)
	}
}

// A unit's own service worker answers for none of its pages: the later ones throw,
// and each is told.
func TestRealNautWorkerWithChrome(t *testing.T) {
	files := maps.Clone(realUnits()["page"])
	files["hmi/src/routes/+page.svelte"] = "<script>navigator.serviceWorker.register('/sw.js')</script>\n<h1>x</h1>\n"
	files["hmi/static/sw.js"] = answersAll
	pages := []string{"/zz1", "/zz2", "/zz3"}
	res, v := renderReal(t)(t, "worker", files, pages...)
	if *res.Render != "done" || v.is != renderFails {
		t.Errorf("naut says %q, and the verdict is %d", *res.Render, v.is)
	}
	for _, p := range pages {
		if !strings.Contains(text(v), "screen "+p+" (desktop and phone): throws: ") {
			t.Errorf("%s: its error isn't told", p)
		}
	}
}

// Two ways in which a browser that goes to a page's address doesn't get the page: it
// has the name that naut's build gives an imported picture, which its content alone
// decides (a link inside the app still opens the page), or the unit has an app.html of
// its own that doesn't start the app.
func TestRealNautNeverStartedWithChrome(t *testing.T) {
	const picture = "/_app/logo-OXKLHAZT.png"
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAIAAAAlC+aJAAAAT0lEQVR42u3PQQkAAAgEsItiNKMZ1Qi+hcEKLNXzWgQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQELgui/wEPZWzwqQAAAABJRU5ErkJggg==") // 64 x 64, one color
	if err != nil {
		t.Fatal(err)
	}
	render := renderReal(t)
	for what, c := range map[string]struct {
		files map[string]string
		pages []string
	}{
		"picture": {map[string]string{
			"hmi/src/logo.png":            string(png),
			"hmi/src/routes/+page.svelte": "<script>import logo from '../logo.png'</script>\n<img src={logo} alt='x'><h1>x</h1>\n"}, []string{picture}},
		"app.html": {map[string]string{"hmi/src/app.html": "<!doctype html><html><body><h1>static</h1></body></html>\n"}, []string{"/a", "/b"}},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			files := maps.Clone(realUnits()["page"])
			maps.Copy(files, c.files)
			res, v := render(t, what, files, c.pages...)
			if *res.Render != "failed" || v.is != renderFails {
				t.Errorf("naut says %q, and the verdict is %d", *res.Render, v.is)
			}
			for _, p := range c.pages {
				want := "screen " + p + " (desktop and phone): its address " + p + " does not open the screens"
				if what == "picture" {
					want = "screen " + p + ": its address is also a file of the build ("
				}
				if !strings.Contains(text(v), want) {
					t.Errorf("%s isn't told", p)
				}
			}
		})
	}
}

// A layout that tells the browser that every error is dealt with hides none: each
// page that throws fails the unit by name, and the one that doesn't isn't named.
func TestRealNautHiddenErrorsWithChrome(t *testing.T) {
	files := maps.Clone(realUnits()["page"])
	files["hmi/src/routes/+layout.svelte"] = "<script>\n\tlet { children } = $props();\n\twindow.onerror = () => true;\n\twindow.onunhandledrejection = (e) => e.preventDefault();\n</script>\n{@render children()}\n"
	files["hmi/src/routes/late/+page.svelte"] = "<script>setTimeout(() => { throw new Error('boom late') })</script>\n<h1>x</h1>\n"
	files["hmi/src/routes/promise/+page.svelte"] = "<script>Promise.reject(new Error('boom promise'))</script>\n<h1>x</h1>\n"
	res, v := renderReal(t)(t, "u", files)
	if *res.Render != "done" || v.is != renderFails || len(v.diags) != 2 {
		t.Errorf("naut says %q, and the verdict is %+v", *res.Render, v)
	}
	for _, p := range []string{"late", "promise"} {
		if !strings.Contains(text(v), "screen /"+p+" (desktop and phone): throws: Error: boom "+p) {
			t.Errorf("/%s: its error isn't told", p)
		}
	}
}
