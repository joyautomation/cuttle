package gate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/gatebrowser"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
)

const page = "hmi/src/routes/+page.svelte"

// screenUnit is a unit with two pages that passes check, test and hmi build in a
// gate without a browser. skips are what naut leaves out.
func screenUnit(skips string) map[string]string {
	return map[string]string{"nautilus.yaml": "name: u\nserver: { hmi: hmi }\n", page: "<h1>x</h1>\n", "hmi/src/routes/a/+page.svelte": "<h1>a</h1>\n",
		"check.json": notOpened(rendered(`"no-browser"`, skips)), "hmi.out": built("2 pages")}
}

// opener is a gate whose browser gives the answers in turn. A run past them is
// none that the test expects.
type opener struct {
	*asked
	g    *Gate
	exp  string
	runs []ends
	dirs []string // what each run opened
	log  []string
}

func newOpener(t *testing.T, units map[string]map[string]string, runs ...ends) *opener {
	t.Helper()
	g, exp := setup(t, units)
	probeSays(t, g, `"no-browser"`)
	o := &opener{asked: newAsked(), g: g, exp: exp, runs: runs}
	o.Runner = o
	g.Browser = o.Browser
	g.Logf = func(f string, a ...any) { o.log = append(o.log, fmt.Sprintf(f, a...)) }
	t.Cleanup(func() {
		if len(o.dirs) != len(o.runs) {
			t.Errorf("%d renders, want %d", len(o.dirs), len(o.runs))
		}
		if ents, _ := os.ReadDir(g.Scratch); len(ents) != 0 {
			t.Errorf("%d folders left", len(ents))
		}
	})
	return o
}

func (o *opener) Start(ctx context.Context, sp sandbox.Spec) (sandbox.Handle, error) {
	n := len(o.dirs)
	o.dirs = append(o.dirs, sp.ReadOnly[0].Src)
	if n >= len(o.runs) {
		return nil, errors.New("a render that nobody expects")
	}
	return o.runs[n].Start(ctx, sp)
}

func (o *opener) run(t *testing.T, spec builder.GateSpec) []store.GateStep {
	t.Helper()
	spec.Dir = o.exp
	if spec.Units == nil {
		spec.Units = []string{"u"}
	}
	st, err := o.g.Run(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func answers(s string) ends {
	code := 0
	if strings.Contains(s, `"severity":"error"`) {
		code = 1
	}
	return ends{out: s, code: code}
}

func stepText(s *store.GateStep) string {
	if s == nil {
		return "no step"
	}
	return fmt.Sprintf("ok %v\n%s", s.OK, text(verdict{diags: s.Diagnostics}))
}

// What the gate does with each way that a render can go, and what the card gets.
func TestOpenScreens(t *testing.T) {
	good, nope := answers(said("done", nil)), answers(said("no-browser", nil))
	none := ends{code: 3}
	broken := errors.New("/home/someone/browser is broken")
	for _, c := range []struct {
		what  string
		runs  []ends
		looks []error // after the first look, which is fine
		ok    bool
		want  string
		not   string
	}{
		{"opened", []ends{good}, nil, true, ScreensOpened + ": " + allOpened, ""},
		{"a page throws", []ends{answers(said("done", nil, throws("/a", "phone", "boom")))}, nil, false, "boom", ScreensOpened},
		{"no answer, then one", []ends{none, good}, nil, true, allOpened, ""},
		{"no answer, then a page throws", []ends{none, answers(said("done", nil, throws("/a", "phone", "boom")))}, nil, false, "boom", ""},
		{"no answer twice, the gate's page opens", []ends{none, none}, []error{nil}, false, "It was tried twice, and the gate's own page did open", ""},
		{"no answer twice, nor does the gate's page open", []ends{none, none}, []error{errors.New("x")}, true, "gave no answer about them twice", ScreensOpened},
		{"no browser, the gate's page neither", []ends{nope}, []error{errors.New("x")}, true, "none opens the gate's own page either", ScreensOpened},
		{"no browser, but for the gate's page", []ends{nope, nope}, []error{nil, nil}, false, "but not on the gate's own page", ""},
		{"no browser twice, and then not for the gate's page", []ends{nope, nope}, []error{nil, errors.New("x")}, true, "none opens the gate's own page either", ScreensOpened},
		{"no browser once", []ends{nope, good}, []error{nil}, true, allOpened, ""},
		{"no browser, then no answer", []ends{nope, none}, []error{nil, nil}, false, "It was tried twice, and the gate's own page did open", ""},
		{"no sandbox", []ends{{no: broken}}, nil, true, whyBroken, "/home"},
		{"a run that is lost", []ends{{code: -1, err: broken}}, nil, true, whyBroken, "/home"},
		{"no sandbox the second time", []ends{none, {no: broken}}, nil, true, whyBroken, "/home"},
	} {
		t.Run(c.what, func(t *testing.T) {
			o := newOpener(t, map[string]map[string]string{"u": screenUnit("")}, c.runs...)
			o.during = func() {
				if o.looks > 1 {
					o.says = c.looks[o.looks-2]
				}
			}
			st := o.run(t, builder.GateSpec{Changed: []string{"units/u/" + page}})
			s := steps(st, store.StepScreens, "u")
			if s == nil || s.OK != c.ok || !strings.Contains(stepText(s), c.want) || c.not != "" && strings.Contains(stepText(s), c.not) {
				t.Errorf("%s", stepText(s))
			}
			if allOK(st) != c.ok || o.looks != 1+len(c.looks) {
				t.Errorf("the gate passes: %v, after %d looks", allOK(st), o.looks)
			}
			for _, id := range []string{ScreensNotChecked, notRendered} {
				if d := findDiag(only(st, store.StepCheck)[0], id); d != nil {
					t.Errorf("the check still says: %s", d.Message)
				}
			}
			if s != nil && strings.Contains(stepText(s), "that no finding here names count as NOT checked.") == c.ok {
				t.Errorf("what no finding names: %s", stepText(s))
			}
			if c.not == "/home" && (len(o.log) != 1 || !strings.Contains(o.log[0], broken.Error())) {
				t.Errorf("the log: %q", o.log)
			}
			for _, d := range o.dirs {
				if filepath.Dir(d) != o.g.Scratch {
					t.Errorf("it opened %s", d)
				}
			}
		})
	}
}

// A unit that fails still says which screens the first check left out.
func TestFailsAndLeftOut(t *testing.T) {
	param := skip("/[id]", "route-parameter")
	o := newOpener(t, map[string]map[string]string{"u": screenUnit(param)}, answers(said("incomplete", []skipped{{"/[id]", "route-parameter"}}, throws("/a", "phone", "boom"))))
	s := steps(o.run(t, builder.GateSpec{}), store.StepScreens, "u")
	if want := `names count as NOT checked. These too: "/[id]" (its address has a variable part`; s == nil || s.OK || !strings.Contains(stepText(s), "boom") || !strings.Contains(stepText(s), want) {
		t.Errorf("no %q in %s", want, stepText(s))
	}
}

// A file of the unit's own at a page's address fails it, though naut found nothing.
func TestFileAtAPage(t *testing.T) {
	files := screenUnit("")
	files["hmi/static/a"] = "x"
	o := newOpener(t, map[string]map[string]string{"u": files}, answers(said("done", nil)))
	s := steps(o.run(t, builder.GateSpec{}), store.StepScreens, "u")
	if want := `Give the screen's folder another name: "/a"`; s == nil || s.OK || !strings.Contains(stepText(s), want) {
		t.Errorf("no %q in %s", want, stepText(s))
	}
}

// When the gate can't name the unit's pages, nothing says that all were opened, so
// the unit fails before any is.
func TestPagesWithoutNames(t *testing.T) {
	for out, want := range map[string]string{
		strings.Replace(built("2 pages"), "built hmi/", "built gone/", 1): `naut built screens from "gone/", and the gate finds no app there`,
		"built something else\n": "the gate can't tell which screens naut built for the unit",
	} {
		files := screenUnit("")
		files["hmi.out"] = out
		s := steps(newOpener(t, map[string]map[string]string{"u": files}).run(t, builder.GateSpec{}), store.StepScreens, "u")
		if s == nil || s.OK || !strings.Contains(stepText(s), "can't be checked: "+want) || strings.Contains(stepText(s), ScreensOpened) {
			t.Errorf("%q: %s", out, stepText(s))
		}
	}
}

// Whatever keeps the browser from a unit is a notice with the reason, and never
// lets go of what the first check left out.
func TestNotOpened(t *testing.T) {
	broken := errors.New("/home/someone/browser is broken")
	nested := skip("sub", "nested-project")
	for _, c := range []struct {
		what  string
		setup func(o *opener)
		spec  builder.GateSpec
		want  string
	}{
		{"a revert", nil, builder.GateSpec{Revert: true}, "The screens as they are without it were not opened either"},
		{"little memory", func(o *opener) { o.may = errors.New("too little memory") }, builder.GateSpec{}, "can't be used now: too little memory"},
		{"a browser that doesn't work", func(o *opener) { o.says = broken }, builder.GateSpec{}, whyBroken},
		{"a link", func(o *opener) { os.Symlink("main.st", filepath.Join(o.exp, "units/u/link")) }, builder.GateSpec{}, `"link" is neither a file nor a folder`},
		{"a file that can't be read", func(o *opener) {
			os.WriteFile(filepath.Join(o.exp, "units/u/closed"), nil, 0o000)
		}, builder.GateSpec{}, "couldn't copy the unit"},
		{"no browser installed", func(o *opener) { o.says = fmt.Errorf("x: %w", gatebrowser.ErrNotInstalled) }, builder.GateSpec{}, whyNone},
		{"no look at all", func(o *opener) { o.g.Browser.Look = nil }, builder.GateSpec{}, whyBroken},
	} {
		t.Run(c.what, func(t *testing.T) {
			if c.what == "a file that can't be read" && os.Getuid() == 0 {
				t.Skip("root reads everything")
			}
			o := newOpener(t, map[string]map[string]string{"u": screenUnit(nested)})
			if c.setup != nil {
				c.setup(o)
			}
			st := o.run(t, c.spec)
			got := stepText(steps(st, store.StepScreens, "u"))
			if !allOK(st) || !strings.Contains(got, c.want) || !strings.Contains(got, `"sub" (it belongs to another project`) || strings.Contains(got, ScreensOpened) || strings.Contains(got, "/home") {
				t.Errorf("ok %v: %s", allOK(st), got)
			}
			if c.want == whyNone && len(o.log) != 0 { // most machines, at each change
				t.Errorf("the log: %q", o.log)
			}
			if d := findDiag(only(st, store.StepCheck)[0], ScreensNotChecked); d != nil {
				t.Errorf("the check still says: %s", d.Message)
			}
		})
	}
}

// Which units get a second pass: those whose screens were built, and where naut said that
// a browser was missing.
func TestWhoIsOpened(t *testing.T) {
	with := func(k, v string) map[string]string { u := screenUnit(""); u[k] = v; return u }
	suite := with("a_test.yaml", "x")
	suite["test.json"] = `{"suite":"a_test.yaml","name":"n","passed":false,"status":"failed"}`
	suite["test.exit"] = "1"
	for what, files := range map[string]map[string]string{
		"the check fails":        with("check.json", dirty),
		"the build fails":        with("hmi.exit", "1"),
		"no screen":              {"check.json": clean},
		"a screen built outside": with("check.json", rendered(`"incomplete"`, skip("hmi", "prebuilt"))),
		"all were opened":        with("check.json", rendered(`"done"`, "")),
	} {
		o := newOpener(t, map[string]map[string]string{"u": files})
		if s := steps(o.run(t, builder.GateSpec{}), store.StepScreens, "u"); s != nil || o.looks != 0 {
			t.Errorf("%s: %s, %d looks", what, stepText(s), o.looks)
		}
	}
	// After a failed test they are opened too, so the agent gets all in one go. That passes nothing.
	tests := newOpener(t, map[string]map[string]string{"u": suite}, answers(said("done", nil)))
	all := tests.run(t, builder.GateSpec{})
	if s := steps(all, store.StepScreens, "u"); s == nil || !s.OK || !strings.Contains(stepText(s), ScreensOpened) || allOK(all) || steps(all, store.StepTest, "u").OK {
		t.Errorf("after a failed test: %+v", all)
	}
	// Without a browser the check's own notice stays, and naut's line.
	o := newOpener(t, map[string]map[string]string{"u": screenUnit("")})
	o.g.Browser = nil
	st := o.run(t, builder.GateSpec{})
	if c := only(st, store.StepCheck)[0]; findDiag(c, ScreensNotChecked) == nil || findDiag(c, notRendered) == nil || steps(st, store.StepScreens, "u") != nil {
		t.Errorf("%+v", st)
	}
}

// What the first pass knew reaches the verdict: what was left out, the unit's
// pages and their number, naut's time, and which pages the change touches.
func TestWhatTheVerdictGets(t *testing.T) {
	nested := skip("sub", "nested-project")
	forged := newOpener(t, map[string]map[string]string{"u": screenUnit(nested)}, answers(said("done", nil)))
	if s := steps(forged.run(t, builder.GateSpec{}), store.StepScreens, "u"); s.OK || !strings.Contains(stepText(s), "doesn't say so after the browser ran") {
		t.Errorf("a page hides what was left out: %s", stepText(s))
	}
	other := newOpener(t, map[string]map[string]string{"u": screenUnit("")}, answers(said("incomplete", []skipped{{"/forged", "budget"}})))
	if s := steps(other.run(t, builder.GateSpec{}), store.StepScreens, "u"); s.OK || !strings.Contains(stepText(s), "a screen that the unit doesn't have") {
		t.Errorf("a page that isn't there: %s", stepText(s))
	}
	// 20 pages in 3 minutes: 12 loaded are slow enough for the time to run out, 11 aren't.
	for loaded, ok := range map[int]bool{12: true, 11: false} {
		u := screenUnit("")
		u["hmi.out"] = built("20 pages")
		delete(u, "hmi/src/routes/a/+page.svelte")
		var late []skipped
		for i := range 19 {
			u[fmt.Sprintf("hmi/src/routes/p%02d/+page.svelte", i)] = "x"
			if i < 20-loaded {
				late = append(late, skipped{fmt.Sprintf("/p%02d", i), "budget"})
			}
		}
		o := newOpener(t, map[string]map[string]string{"u": u}, answers(said("incomplete", late)))
		s := steps(o.run(t, builder.GateSpec{Changed: []string{"units/u/hmi/src/routes/p05/+page.js"}}), store.StepScreens, "u")
		if s.OK != ok {
			t.Errorf("%d loaded: %s", loaded, stepText(s))
		}
		if ok && !strings.Contains(stepText(s), `decides which: "/p05"; "/p00"`) {
			t.Errorf("the page that the change touches isn't the first: %s", stepText(s))
		}
	}
}

// Several units: each has the browser in a turn of its own, in the order of the
// change, until the time of the request is used up. A bad look at the gate's own
// page counts for all that follow.
func TestSeveralUnits(t *testing.T) {
	units := map[string]map[string]string{"a": screenUnit(""), "b": screenUnit(""), "c": screenUnit(""), "d": screenUnit("")}
	spec := builder.GateSpec{Units: []string{"d", "b"}, Changed: []string{"system.yaml", "units/b/" + page, "units/d/" + page}}
	slow := answers(said("done", nil))
	o := newOpener(t, units, slow, slow, slow)
	for i := range o.runs {
		o.runs[i].took = func() { o.at = o.at.Add(4 * time.Minute) }
	}
	o.g.Timeout = 5 * time.Minute
	var order []string
	for _, s := range only(o.run(t, spec), store.StepScreens) {
		order = append(order, fmt.Sprintf("%s %v", s.Unit, findDiag(s, ScreensOpened) != nil))
		if s.Unit == "c" && !strings.Contains(stepText(&s), "a unit can need 5 minutes of the browser, and less than that is left of the 15 that one request gets") {
			t.Errorf("%s", stepText(&s))
		}
	}
	if want := []string{"d true", "b true", "a true", "c false"}; !slices.Equal(order, want) {
		t.Errorf("%q, want %q", order, want)
	}

	// Slow looks count too, though the renders here take no time: else each unit could
	// take 20 minutes of them.
	o = newOpener(t, units, answers(said("no-browser", nil)), answers(said("done", nil)))
	o.during = func() { o.at = o.at.Add(5*time.Minute + time.Second) }
	o.g.Timeout = 5 * time.Minute
	order = nil
	for _, s := range only(o.run(t, spec), store.StepScreens) {
		order = append(order, fmt.Sprintf("%s %v", s.Unit, findDiag(s, ScreensOpened) != nil))
	}
	if want := []string{"d true", "b false", "a false", "c false"}; !slices.Equal(order, want) {
		t.Errorf("slow looks: %q, want %q", order, want)
	}

	o = newOpener(t, units, answers(said("no-browser", nil)))
	o.during = func() {
		if o.looks > 1 {
			o.says = errors.New("broken by now")
		}
	}
	for i, s := range only(o.run(t, spec), store.StepScreens) {
		if want := []string{"none opens the gate's own page either", whyBroken}[min(i, 1)]; !s.OK || !strings.Contains(stepText(&s), want) {
			t.Errorf("%s: %s", s.Unit, stepText(&s))
		}
	}
}

// A serve that stops is no verdict, at any point.
func TestStopWhileOpening(t *testing.T) {
	for _, when := range []string{"the look", "the render", "the gate's own page"} {
		ctx, stop := context.WithCancel(context.Background())
		o := newOpener(t, map[string]map[string]string{"u": screenUnit("")}, answers(said("no-browser", nil)))
		switch when {
		case "the look":
			o.during, o.runs = stop, nil
		case "the render":
			o.runs[0].took = stop
		default:
			o.during = func() {
				if o.looks == 2 {
					stop()
				}
			}
		}
		st, err := o.g.Run(ctx, builder.GateSpec{Dir: o.exp, Units: []string{"u"}})
		if err != context.Canceled || st != nil {
			t.Errorf("%s: %v %+v", when, err, st)
		}
		stop()
	}
}

func TestChangedPages(t *testing.T) {
	from := func(src string) string { return strings.Replace(built("2 pages"), "built hmi/", "built "+src, 1) }
	pages := []string{"/", "/a", "/a/b", "/(g)/c d"}
	got := changedPages("u", from("ui/"), []string{"units/u/ui/src/routes/+layout.svelte", "units/u/ui/src/routes/a/b/x.js", "units/u/ui/src/routes/(g)/c d/+page.svelte",
		"units/v/ui/src/routes/a/+page.svelte", "units/u/ui/src/routesa/+page.svelte", "units/u/hmi/src/routes/a/+page.svelte", "units/u/ui/src/routes/gone/+page.svelte"}, pages)
	if want := map[string]bool{"/": true, "/a/b": true, "/(g)/c d": true}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%v, want %v", got, want)
	}
	// The folder is naut's word, as with server.hmi: 123. Naut's own app has none.
	for src, want := range map[string]int{"123/": 1, mimicPages: 0, plantPages: 0} {
		if got := changedPages("u", from(src), []string{"units/u/123/src/routes/a/+page.svelte"}, pages); len(got) != want {
			t.Errorf("built %s: %v", src, got)
		}
	}
}

// naut's time for all pages, as its source has it: a longer one there would fail
// honest units here.
func TestNautsTime(t *testing.T) {
	_, examples := realNaut(t)
	b, err := os.ReadFile(filepath.Join(examples, "../cmd/naut/hmi.go"))
	if err != nil {
		t.Fatal(err)
	}
	def, err := os.ReadFile(filepath.Join(examples, "../internal/hmicheck/browser.go"))
	if err != nil {
		t.Fatal(err)
	}
	_, f, _ := strings.Cut(string(b), "\nfunc renderHMI(")
	f, _, _ = strings.Cut(f, "\n}\n")
	if strings.Count(f, "budget, err := hmicheck.RenderTimeout()") != 1 || strings.Count(f, "context.WithTimeout(context.Background(), budget)") != 1 ||
		strings.Count(string(def), "\nconst DefaultRenderTimeout = 3 * time.Minute\n") != 1 || nautTime != 3*time.Minute {
		t.Error("naut's time for a unit's pages isn't 3 minutes any more")
	}
}

// All of the gate on real units, with the real naut and browser: what stands on
// the card of each. No limit on memory holds in this package (internal/testns), so
// the unit that uses it up is in internal/scopetest.
func TestRealNautGateOpensScreensWithChrome(t *testing.T) {
	naut, examples := realNaut(t)
	shell := os.Getenv("CUTTLE_TEST_SHELL")
	if shell == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_SHELL is not set")
		}
		t.Skip("CUTTLE_TEST_SHELL isn't set")
	}
	root, exp := realExport(t, examples)
	var err error
	for _, p := range []*string{&root, &exp, &naut} {
		if *p, err = filepath.EvalSymlinks(*p); err != nil {
			t.Fatal(err)
		}
	}
	hangs := realUnits()["page"]
	hangs[page] = "<script>for (;;) {}</script>\n<h1>x</h1>\n"
	writeUnit(t, filepath.Join(exp, "units/hangs"), hangs)
	drawnUnit(t, examples, filepath.Join(exp, "units/drawn"))
	// A screen of the unit's own, and a second project below it: naut's run in the
	// browser says that it isn't complete, as the check before it did.
	for u, of := range map[string]string{"under": "page", "underthrows": "throws"} {
		files := realUnits()[of]
		for name, body := range realUnits()["nested"] {
			if strings.HasPrefix(name, "sub/") {
				files[name] = body
			}
		}
		writeUnit(t, filepath.Join(exp, "units", u), files)
	}
	units := map[string]map[string]string{}
	ents, _ := os.ReadDir(filepath.Join(exp, "units"))
	for _, e := range ents {
		units[e.Name()] = nil
	}
	writeSystem(exp, units)
	for _, c := range []struct {
		unit   string
		revert bool
		ok     bool
		want   []string // in the screens step, none: there must be no such step
	}{
		{"page", false, true, []string{allOpened}},
		{"page", true, true, []string{whyRevert}},
		{"param", false, true, []string{otherOpened, `"/[id]" (its address has a variable part`}},
		{"throws", false, false, []string{"boom", inBrowser}},
		{"hangs", false, false, []string{renderFailed, "a hang or a crash"}},
		{"lift", false, true, []string{otherOpened, "these screens got no WebGL"}},
		{"drawn", false, true, []string{otherOpened, `"/assets/[id]" (its address has a variable part`}},
		{"none", false, true, nil},
		{"under", false, true, []string{otherOpened, `"sub" (it belongs to another project`}},
		{"underthrows", false, false, []string{"boom", inBrowser}},
	} {
		t.Run(fmt.Sprintf("%s, revert %v", c.unit, c.revert), func(t *testing.T) {
			t.Parallel()
			g := &Gate{Naut: naut, Scratch: filepath.Join(root, "gate", c.unit+fmt.Sprint(c.revert)), Runner: &sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true}}
			g.Browser = &Browser{Runner: &sandbox.Bwrap{Roots: []string{g.Scratch}, Refuse: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true, Browser: shell},
				MayRender: func() error { return nil }}
			g.Browser.Look = func(ctx context.Context) error { _, err := g.CheckBrowser(ctx); return err }
			g.Logf = t.Logf
			if err := os.MkdirAll(g.Scratch, 0o700); err != nil {
				t.Fatal(err)
			}
			from := time.Now()
			st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{c.unit}, Changed: []string{"units/" + c.unit + "/x"}, Revert: c.revert})
			if err != nil {
				t.Fatal(err)
			}
			s := steps(st, store.StepScreens, c.unit)
			t.Logf("%.1f s, %s", time.Since(from).Seconds(), stepText(s))
			if allOK(st) != c.ok || (s == nil) != (c.want == nil) {
				t.Fatalf("the gate passes: %v: %+v", allOK(st), st)
			}
			for _, w := range c.want {
				if !strings.Contains(stepText(s), w) {
					t.Errorf("no %q", w)
				}
			}
			for _, d := range only(st, store.StepCheck)[0].Diagnostics {
				if s != nil && (d.ID == ScreensNotChecked || d.ID == notRendered || strings.Contains(d.Message, "not rendered") || strings.Contains(d.Message, "no Chrome")) {
					t.Errorf("the check still says: %s: %s", d.ID, d.Message)
				}
			}
			if ents, _ := os.ReadDir(g.Scratch); len(ents) != 0 {
				t.Errorf("%d folders left", len(ents))
			}
		})
	}
}
