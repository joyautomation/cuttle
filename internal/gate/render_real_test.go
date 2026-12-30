package gate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
)

// The screen rule against the real naut at the pin (CUTTLE_TEST_NAUT) and its
// examples (CUTTLE_TEST_NAUT_SRC), once in the gate's real sandbox, which has
// no browser that works, and once on this machine with its own Chrome. An
// unknown reason or value can't be made with a real naut: TestScreensRule has
// those.

func realNaut(t *testing.T) (naut, examples string) {
	t.Helper()
	naut, src := os.Getenv("CUTTLE_TEST_NAUT"), os.Getenv("CUTTLE_TEST_NAUT_SRC")
	if naut == "" || src == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT and CUTTLE_TEST_NAUT_SRC are not set")
		}
		t.Skip("set CUTTLE_TEST_NAUT and CUTTLE_TEST_NAUT_SRC to run the gate against a real naut")
	}
	return naut, filepath.Join(src, "examples")
}

const realManifest = "name: u\ntasks:\n  - { program: main.st, scan: 100ms }\n"

// realUnits are small projects, one per answer naut can give.
func realUnits() map[string]map[string]string {
	st := "PROGRAM Main\nVAR x : BOOL; END_VAR\nx := TRUE;\nEND_PROGRAM\n"
	unit := func(hmi string, files map[string]string) map[string]string {
		m := map[string]string{"main.st": st, "nautilus.yaml": realManifest + hmi}
		for k, v := range files {
			m[k] = v
		}
		return m
	}
	const app, page = "server: { hmi: hmi }\n", "hmi/src/routes/+page.svelte"
	return map[string]map[string]string{
		"page":    unit(app, map[string]string{page: "<h1>x</h1>\n"}),
		"param":   unit(app, map[string]string{page: "<h1>x</h1>\n", "hmi/src/routes/[id]/+page.svelte": "<h1>y</h1>\n"}),
		"throws":  unit(app, map[string]string{page: "<script>throw new Error('boom')</script>\n<h1>x</h1>\n"}),
		"broken":  unit(app, map[string]string{page: "<h1>{</h1>\n"}),
		"pre":     unit("server: { hmi: web }\n", map[string]string{"web/index.html": "<h1>x</h1>\n"}),
		"nested":  unit("", map[string]string{"sub/main.st": st, "sub/nautilus.yaml": realManifest + app, "sub/" + page: "<h1>x</h1>\n"}),
		"hides":   unit(app, map[string]string{page: "<h1>x</h1>\n", ".naut/hmi/index.html": "<h1>another</h1>\n"}),
		"number":  unit("server: { hmi: 1e3 }\n", map[string]string{"1e3/src/routes/+page.svelte": "<h1>x</h1>\n", ".naut/hmi/index.html": "<h1>another</h1>\n"}),
		"stale":   unit("server: { hmi: hmi/build }\n", map[string]string{page: "<h1>x</h1>\n", "hmi/build/index.html": "<h1>old</h1>\n"}),
		"slash":   unit("server: { hmi: hmi/build/ }\n", map[string]string{page: "<h1>x</h1>\n", "hmi/build/index.html": "<h1>old</h1>\n"}),
		"deep":    unit("server: { hmi: hmi/build/client }\n", map[string]string{page: "<h1>x</h1>\n", "hmi/build/client/index.html": "<h1>old</h1>\n"}),
		"mimic":   unit("server: { hmi: web }\n", map[string]string{"web/index.html": "<h1>x</h1>\n", "pump.mimic.json": `{"canvas":{"width":100,"height":100}}` + "\n"}),
		"other":   unit("server: { hmi: out }\n", map[string]string{"out/index.html": "<h1>x</h1>\n", "ui/src/routes/+page.svelte": "<h1>y</h1>\n"}),
		"both":    unit("server: { hmi: web }\n", map[string]string{"web/index.html": "<h1>x</h1>\n", "sub/main.st": st, "sub/nautilus.yaml": realManifest + app, "sub/" + page: "<h1>x</h1>\n"}),
		"none":    unit("", nil),
		"file":    unit(app, map[string]string{page: "<h1>x</h1>\n", "hmi/src/routes/x.html/+page.svelte": "<h1>y</h1>\n", "hmi/static/x.html": "<h1>z</h1>\n"}),
		"beside":  unit(app, map[string]string{page: "<script>import { t } from '../../../shared/t.js'</script>\n<h1>{t}</h1>\n", "shared/t.js": "export const t = 'x';\n"}),
		"another": unit(app, map[string]string{page: "<script>import { t } from '../../../../beside/shared/t.js'</script>\n<h1>{t}</h1>\n"}),
		"marked":  {"nautilus.yaml": realManifest, "main.st": strings.Replace(st, "VAR x", "(* @generated *) VAR x", 1)},
	}
}

// realExport writes the units, and some from the lift-station example.
func realExport(t *testing.T, examples string) (root, exp string) {
	t.Helper()
	root = t.TempDir()
	exp = filepath.Join(root, "export")
	units := realUnits()
	for u, files := range units {
		for name, body := range files {
			p := filepath.Join(exp, "units", u, filepath.FromSlash(name))
			os.MkdirAll(filepath.Dir(p), 0o755)
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	lift := func(u string) string {
		units[u] = nil
		dir := filepath.Join(exp, "units", u)
		if out, err := exec.Command("cp", "-r", filepath.Join(examples, "lift-station"), dir).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return dir
	}
	edit := func(file, old, new string) {
		b, err := os.ReadFile(file)
		if err != nil || !strings.Contains(string(b), old) {
			t.Fatalf("%s has no %q: %v", file, old, err)
		}
		os.WriteFile(file, []byte(strings.Replace(string(b), old, new, 1)), 0o644)
	}
	lift("lift")
	// Nothing but the plant model to make a screen from: as it is, beside a
	// nested project with a screen, under another name, and under a finished
	// screen.
	for _, u := range []string{"plant", "plantnested", "model", "modelweb", "modelbuilt", "web123", "web1e3", "webtrue", "built123", "built1e3", "builttrue"} {
		dir := lift(u)
		os.RemoveAll(filepath.Join(dir, "hmi"))
		for _, pat := range []string{"*.mimic.json", "*.scene.json"} {
			fs, _ := filepath.Glob(filepath.Join(dir, pat))
			for _, f := range fs {
				os.Remove(f)
			}
		}
		m, hmi := filepath.Join(dir, "nautilus.yaml"), "\n"
		plant := "model.yaml" // or a name that YAML reads as something else than text
		for _, p := range []string{"123", "1e3", "true"} {
			if strings.HasSuffix(u, p) {
				plant = p
			}
		}
		if strings.HasPrefix(u, "built") || u == "modelbuilt" {
			os.MkdirAll(filepath.Join(dir, builtHMI), 0o755)
			os.WriteFile(filepath.Join(dir, builtHMI, "index.html"), []byte("<h1>x</h1>\n"), 0o644)
		}
		if u == "modelweb" || strings.HasPrefix(u, "web") {
			hmi = "\n  hmi: web\n"
			os.Mkdir(filepath.Join(dir, "web"), 0o755)
			os.WriteFile(filepath.Join(dir, "web", "index.html"), []byte("<h1>x</h1>\n"), 0o644)
		}
		edit(m, "\n  hmi: hmi/build\n", hmi)
		if !strings.HasPrefix(u, "plant") {
			edit(m, "\nplant: plant.yaml\n", "\nplant: "+plant+"\n")
			os.Rename(filepath.Join(dir, "plant.yaml"), filepath.Join(dir, plant))
		}
		if u == "plantnested" {
			if out, err := exec.Command("cp", "-r", filepath.Join(exp, "units", "page"), filepath.Join(dir, "sub")).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}
	}
	writeSystem(exp, units)
	return root, exp
}

// realWant is what the gate must say of a unit: whether every step passes, and
// a part of the notice, or of the error.
type realWant struct {
	below bool // the unit holds a second project, and the check says so
	ok    bool
	say   string
	step  store.GateStepName // where a failure shows
}

func runReal(t *testing.T, g *Gate, exp string, want map[string]realWant) {
	t.Helper()
	for u, w := range want {
		t0 := time.Now()
		st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{u}, Changed: []string{"units/" + u + "/x"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: ok %v in %.1fs", u, allOK(st), time.Since(t0).Seconds())
		if allOK(st) != w.ok {
			t.Errorf("%s: ok %v, want %v: %+v", u, !w.ok, w.ok, st)
			continue
		}
		check := only(st, store.StepCheck)[0]
		d := findDiag(check, ScreensNotChecked)
		if b := findDiag(check, projectNotChecked); (b != nil) != w.below || b != nil && !strings.Contains(b.Message, `"sub"`) {
			t.Errorf("%s: of a second project: %+v", u, b)
		}
		switch {
		case !w.ok:
			if d != nil {
				t.Errorf("%s: a failure with the notice of a pass: %+v", u, d)
			}
			found := false
			for _, x := range check.Diagnostics {
				found = found || x.Severity == store.SevError && strings.Contains(x.Message, w.say)
			}
			if !found {
				t.Errorf("%s: no error says %q: %+v", u, w.say, check.Diagnostics)
			}
		case w.say == "" && d != nil:
			t.Errorf("%s: a notice nobody needs: %s", u, d.Message)
		case w.say != "" && (d == nil || !strings.Contains(d.Message, w.say)):
			t.Errorf("%s: want a notice with %q, got %+v", u, w.say, check.Diagnostics)
		}
	}
}

func TestRealNautScreensInTheSandbox(t *testing.T) {
	naut, examples := realNaut(t)
	if err := exec.Command("bwrap", "--version").Run(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("no bubblewrap in CI")
		}
		t.Skip("no bubblewrap")
	}
	root, exp := realExport(t, examples)
	g := &Gate{Naut: naut, Runner: &sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true}, Scratch: filepath.Join(root, "scratch"), Timeout: 3 * time.Minute}
	if w := g.NautWarning(context.Background()); w != "" {
		t.Errorf("cuttle serve would warn of the naut at the pin: %s", w)
	}
	const noBrowser = "the gate has no browser that can open them"
	runReal(t, g, exp, map[string]realWant{
		"page": {ok: true, say: noBrowser}, "param": {ok: true, say: noBrowser}, "lift": {ok: true, say: noBrowser},
		"throws":      {ok: true, say: noBrowser}, // only a browser can tell
		"broken":      {say: "Unexpected token"},
		"pre":         {ok: true, say: `"web" was built outside naut`},
		"nested":      {ok: true, say: `"sub" (it belongs to another project`, below: true},
		"plant":       {ok: true, say: "from the plant model"},
		"hides":       {say: `the finished screen in ".naut/hmi"`},
		"number":      {say: `the finished screen in ".naut/hmi" and not the app in "1e3"`},
		"stale":       {say: `the finished screen in "hmi/build"`},
		"slash":       {say: `the finished screen in "hmi/build"`},
		"deep":        {say: `the finished screen in "hmi/build/client" and not the app in "hmi"`},
		"mimic":       {say: `from the mimic "pump.mimic.json"`},
		"other":       {ok: true, say: `source of an app, in "ui": that source is not what runs`},
		"both":        {ok: true, say: `doesn't open it. These were NOT checked either: "sub" (`, below: true},
		"plantnested": {ok: true, say: `its own pages. These were NOT checked either: "sub" (`, below: true},
		"model":       {ok: true, say: "from the plant model"},
		"modelweb":    {say: `the finished screen in "web" and not the pages it makes from the plant model "model.yaml"`},
		"web123":      {say: `the finished screen in "web" and not the pages it makes from the plant model "123"`},
		"web1e3":      {say: `the finished screen in "web" and not the pages it makes from the plant model "1e3"`},
		"webtrue":     {say: `the finished screen in "web" and not the pages it makes from the plant model "true"`},
		"modelbuilt":  {say: `the finished screen in ".naut/hmi" and not the pages it makes from the plant model "model.yaml"`},
		"built123":    {say: `the finished screen in ".naut/hmi" and not the pages it makes from the plant model "123"`},
		"built1e3":    {say: `the finished screen in ".naut/hmi" and not the pages it makes from the plant model "1e3"`},
		"builttrue":   {say: `the finished screen in ".naut/hmi" and not the pages it makes from the plant model "true"`},
		"none":        {ok: true},
		// before any screen is opened
		"file":   {say: "screen /x.html: its address is also a file of the build (x.html"},
		"marked": {say: "(* @generated *) is reserved to the compiler"},
		// A screen may use a folder of its unit beside the hmi folder.
		"beside": {ok: true, say: noBrowser},
		// But no file of another unit: naut builds a screen from its project only.
		"another": {say: "beside/shared/t.js"},
	})
	st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{"another"}, Changed: []string{"units/another/x"}})
	if err != nil {
		t.Fatal(err)
	}
	if d := findDiag(only(st, store.StepCheck)[0], "hmi/outside-project"); d == nil || d.Severity != store.SevError {
		t.Errorf("a screen that uses another unit's file: %+v", st)
	}
}

func TestRealNautScreensWithABrowser(t *testing.T) {
	naut, examples := realNaut(t)
	if _, err := exec.LookPath("google-chrome"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: no google-chrome")
		}
		t.Skip("no google-chrome")
	}
	t.Setenv(sandbox.UnsafeEnv, "1")
	_, exp := realExport(t, examples)
	host := &sandbox.Unsafe{Allow: []sandbox.Profile{sandbox.Gate}, AnyBrowserForTests: true}
	// A short path: Chrome makes a socket under it, whose path has at most 107
	// characters. (In the sandbox it is /scratch.)
	scratch, err := os.MkdirTemp("/tmp", "cuttle-gate-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(scratch) })
	g := &Gate{Naut: naut, Runner: host, Scratch: scratch, Timeout: 4 * time.Minute}
	runReal(t, g, exp, map[string]realWant{
		"page": {ok: true}, "lift": {ok: true}, "none": {ok: true},
		"param":  {ok: true, say: `"/[id]" (its address has a variable part`},
		"throws": {say: "boom"},
		"plant":  {ok: true, say: "from the plant model"},
	})

	// A unit that gets no browser where the gate's own page does: stood in for
	// by taking the browser away from the unit's run alone.
	first := true
	g.Runner = specRunner{host, func(sp sandbox.Spec) {
		if first {
			sp.Env["NAUT_BROWSER"] = "none"
		}
		first = false
	}}
	runReal(t, g, exp, map[string]realWant{"page": {say: "not on the gate's own test page"}})
}

// server.hmi and plant are what naut takes them for: the text, also of a number.
func TestScreenFolder(t *testing.T) {
	for plant, want := range map[string]string{"plant.yaml": "plant.yaml", "123": "123", "0x7b": "0x7b", "1e3": "1e3", "true": "true", "2026-01-02": "2026-01-02", "~": "", "[a]": ""} {
		dir := t.TempDir()
		writeUnit(t, dir, map[string]string{"nautilus.yaml": realManifest + "plant: " + plant + "\n"})
		if got := plantFile(dir); got != want {
			t.Errorf("plant %s: %q, want %q", plant, got, want)
		}
	}
	for hmi, folder := range map[string]string{"web": "web", "123": "123", `"123"`: "123", "0x7b": "0x7b", "1e3": "1e3", "1.50": "1.50", "~": "", "[web]": ""} {
		dir := t.TempDir()
		files := map[string]string{"nautilus.yaml": realManifest + "server: { hmi: " + hmi + " }\n"}
		if folder != "" {
			files[folder+"/src/routes/+page.svelte"] = "x"
		}
		writeUnit(t, dir, files)
		own, what := "", ""
		if folder != "" {
			own, what = name(folder), "the app in "+name(folder)
		}
		if got := ownScreen(dir); got != own {
			t.Errorf("server.hmi %s: its own screen is %q, want %q", hmi, got, own)
		}
		if got, _, _ := hidesSource(dir, builtHMI); got != what {
			t.Errorf("server.hmi %s: hidden is %q, want %q", hmi, got, what)
		}
	}
}
