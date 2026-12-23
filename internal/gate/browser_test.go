package gate

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/sandbox"
)

// chrome is what the watcher prints about a Chrome that has all its walls.
const chrome = `
kind=broker user=naut's pid=naut's net=naut's root=naut's filters=+1 nnp=1 caps=none oom=200
kind=browser user=naut's pid=naut's net=naut's root=naut's filters=+0 nnp=1 caps=none oom=1000
kind=gpu-process user=naut's pid=naut's net=naut's root=naut's filters=+1 nnp=1 caps=none oom=200
kind=network.mojom.NetworkService user=naut's pid=naut's net=naut's root=naut's filters=+0 nnp=1 caps=none oom=1000
kind=renderer user=own pid=own net=own root=empty filters=+1 nnp=1 caps=none oom=300
kind=zygote user=own pid=own net=own root=empty filters=+0 nnp=1 caps=200000 oom=1000
kind=zygote-unsandboxed user=naut's pid=naut's net=naut's root=naut's filters=+0 nnp=1 caps=none oom=1000
`

// opened is naut's answer when both of the gate's pages were opened.
var opened = strings.Replace(rendered(`"done"`, ""), `"diagnostics":[]`, `"diagnostics":[{"severity":"error","id":"hmi/render-error","message":"hmi: screen /a b (desktop and phone): throws: Error: `+startThrows+`"},{"severity":"error","id":"hmi/render-error","message":"hmi: screen /a b (desktop and phone): the page is blank: no text, drawing or control shows"},{"severity":"error","id":"hmi/no-webgl","message":"hmi: screen /a b (desktop and phone): the page throws: Error: `+startNoGL+`"}]`, 1)

// says is a Runner whose n-th run prints the n-th answer.
type says struct {
	t       *testing.T
	answers []string
	code    int
	specs   []sandbox.Spec
	page    string
	start   error  // instead of a run
	during  func() // in every run
	hangs   int    // the first runs that end only when they are stopped
}

func (s *says) Start(_ context.Context, sp sandbox.Spec) (sandbox.Handle, error) {
	b, err := os.ReadFile(sp.ReadOnly[0].Src + "/hmi/src/routes/+page.svelte")
	if err != nil {
		s.t.Error(err)
	}
	s.page = string(b)
	io.WriteString(sp.Stdout, s.answers[len(s.specs)])
	s.specs = append(s.specs, sp)
	if s.during != nil {
		s.during()
	}
	if s.start != nil {
		return nil, s.start
	}
	if len(s.specs) <= s.hangs {
		return hung(make(chan struct{})), nil
	}
	return ended(s.code), nil
}

type hung chan struct{}

func (h hung) Wait() (int, error)         { <-h; return 137, nil }
func (h hung) Stop(_ time.Duration) error { close(h); return nil }

type ended int

func (e ended) Wait() (int, error)       { return int(e), nil }
func (ended) Stop(_ time.Duration) error { return nil }

func TestCheckBrowser(t *testing.T) {
	good := opened + chrome
	bad := strings.Replace(good, "root=empty filters=+1", "root=empty filters=+0", 1)
	unseen := strings.Replace(good, "kind=zygote-unsandboxed ", "x=", 1)
	noBrowser := notOpened(rendered(`"no-browser"`, "")) + chrome
	withError := strings.Replace(good, `"diagnostics":[`, `"diagnostics":[{"severity":"error","id":"hmi/render-error","message":"x"},`, 1)
	for _, c := range []struct {
		what    string
		answers []string
		code    int    // naut's exit code, if not 1
		first   string // in the first try's, "" when there was one only
		want    string // in the error, "" for none
	}{
		{"all is well", []string{good}, 0, "", ""},
		// Spoiled by a busy machine, it may be: a second try.
		{"a kind that wasn't seen", []string{unseen, good}, 0, "no zygote-unsandboxed process", ""},
		{"no Chrome seen", []string{opened, opened}, 0, "no process of Chrome", "no process of Chrome"},
		{"no browser", []string{noBrowser, noBrowser}, 0, `"no-browser"`, `naut says "no-browser" about the gate's own page: hmi: not rendered`},
		{"no browser at first", []string{noBrowser, good}, 0, `"no-browser"`, ""},
		{"no JSON", []string{"x", good}, 0, "no answer (exit 1)", ""},
		{"naut fails", []string{good, good}, 2, "no answer (exit 2)", "no answer (exit 2)"},
		{"an error, and the exit code of none", []string{good, good}, -1, "ended with exit 0", "ended with exit 0"},
		{"no answer, then a wall missing", []string{"x", bad}, 0, "no answer", "renderer has"},
		// It may have been in the middle of its start: a second try, which must be right in all.
		{"a renderer without its filter, once", []string{bad, good}, 0, "its own sandbox as it must: renderer has", ""},
		{"a renderer that never has its filter", []string{bad, bad}, 0, "renderer has", "its own sandbox as it must: renderer has"},
		{"another wall missing the second time", []string{bad, strings.Replace(good, "kind=browser ", "kind=new ", 1)}, 0, "renderer has", "a kind of process that Cuttle doesn't know"},
		{"a wall missing, then a kind that wasn't seen", []string{bad, unseen}, 0, "renderer has", "no zygote-unsandboxed process"},
		{"a wall missing, then no answer", []string{bad, "x"}, 0, "renderer has", "no answer"},
		{"a wall missing, and a kind that wasn't seen", []string{strings.Replace(bad, "kind=zygote-unsandboxed ", "x=", 1), bad}, 0, "renderer has", "renderer has"},
		{"a wall missing, and no browser", []string{strings.Replace(noBrowser, "root=empty filters=+1", "root=empty filters=+0", 1), bad}, 0, "renderer has", "renderer has"},
		{"a wall missing, and no JSON", []string{"x" + strings.TrimPrefix(bad, opened), bad}, 0, "renderer has", "renderer has"},
		// Final at once.
		{"an old naut", []string{rendered("", "") + chrome}, 0, "", "too old"},
		{"one that doesn't say which rules are off", []string{strings.Replace(good, `"silenced":[]`, `"x":[]`, 1)}, 0, "", "too old"},
		{"a naut that doesn't notice the page that throws", []string{rendered(`"done"`, "") + chrome}, -1, "", "too old"},
		{"only that the page is blank", []string{strings.Replace(good, `"message":"hmi: screen /a b (desktop and phone): throws`, `"severity":"warning","message":"x`, 1)}, 0, "", "too old"},
		{"a naut without an ID for no WebGL", []string{strings.Replace(good, `"id":"hmi/no-webgl","message":"hmi: screen /a b (desktop and phone): the page throws`, `"id":"hmi/render-error","message":"hmi: screen /a b (desktop and phone): throws`, 1)}, 0, "", "too old"},
		{"one that doesn't tell that at all", []string{strings.Replace(good, `"severity":"error","id":"hmi/no-webgl"`, `"severity":"info","id":"hmi/no-webgl"`, 1)}, 0, "", "too old"},
		{"no WebGL on the other page", []string{strings.Replace(good, "/a b (desktop and phone): the page throws", "/ (phone): the page throws", 1)}, 0, "", "has an error in it"},
		{"the other page is blank", []string{strings.Replace(good, "/a b (desktop and phone): the page", "/ (phone): the page", 1)}, 0, "", "has an error in it"},
		{"one that says so of the other page", []string{strings.Replace(good, "/a b (", "/ (", 1)}, 0, "", "has an error in it"},
		{"another error on that page", []string{strings.Replace(good, startThrows, "x", 1)}, 0, "", "has an error in it"},
		{"it opened another page there", []string{strings.Replace(good, "throws: Error", "its address opens", 1)}, 0, "", "has an error in it"},
		{"an error on the page", []string{withError}, 0, "", "has an error in it"},
		{"not every page", []string{rendered(`"incomplete"`, "") + chrome}, 0, "", `naut says "incomplete"`},
		{"a page that fails the browser", []string{rendered(`"failed"`, "") + chrome}, 0, "", `naut says "failed"`},
	} {
		code := max(c.code, 0)
		if c.code == 0 {
			code = 1
		}
		r := &says{t: t, answers: c.answers, code: code}
		g := &Gate{Scratch: t.TempDir(), Browser: &Browser{Runner: r, MayRender: func() error { return nil }}}
		first, err := g.CheckBrowser(context.Background())
		if (first == nil) != (c.first == "") || first != nil && !strings.Contains(first.Error(), c.first) {
			t.Errorf("%s: the first try: want %q: %v", c.what, c.first, first)
		}
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want %q: %v", c.what, c.want, err)
		}
		if len(r.specs) != len(c.answers) {
			t.Errorf("%s: %d runs, want %d", c.what, len(r.specs), len(c.answers))
		}
		sp := r.specs[0]
		if want := sandbox.WatchRender(sandbox.ToolsDir+"/naut", "check", "--json", "."); sp.Profile != sandbox.Render || !slices.Equal(sp.Argv, want) || len(sp.ReadWrite) != 0 || r.page != startFiles["hmi/src/routes/+page.svelte"] {
			t.Errorf("%s: it ran %+v on %q", c.what, sp, r.page)
		}
		if left, _ := os.ReadDir(g.Scratch); len(left) != 0 {
			t.Errorf("%s: left in the scratch folder: %v", c.what, left)
		}
	}
}

// Whether the gate's own page opens is told by the look that serve starts with, not
// by a word of naut's alone.
func TestOwnWord(t *testing.T) {
	good := opened + chrome
	bad := strings.Replace(good, "root=empty filters=+1", "root=empty filters=+0", 1)
	for _, c := range []struct {
		what    string
		answers []string
		want    string
	}{
		{"all is well", []string{good}, "done"},
		{"well at the second try", []string{"x", good}, "done"},
		{"done, and no process seen", []string{opened, opened}, "not done: Chrome doesn't have its own sandbox"},
		{"done, and a wall missing twice", []string{bad, bad}, "not done: Chrome doesn't have its own sandbox"},
		{"done, and a wall missing once", []string{bad, good}, "done"},
		{"no browser", []string{notOpened(rendered(`"no-browser"`, "")) + chrome, notOpened(rendered(`"no-browser"`, "")) + chrome}, `not done: naut says "no-browser"`},
	} {
		r := &says{t: t, answers: c.answers, code: 1}
		a := newAsked()
		a.Runner = r
		g := &Gate{Scratch: t.TempDir(), Browser: a.Browser}
		a.Look = func(ctx context.Context) error { _, err := g.CheckBrowser(ctx); return err }
		if say, err := g.ownWord(context.Background()); err != nil || !strings.HasPrefix(say, c.want) || (say == "done") != (c.want == "done") || len(r.specs) != len(c.answers) {
			t.Errorf("%s: %q, %v", c.what, say, err)
		}
		// The next unit is opened only in a browser that was fine.
		ran := false
		why, err := g.withBrowser(context.Background(), func(context.Context) error { ran = true; return nil })
		if err != nil || ran != (c.want == "done") || (why == nil) != ran || len(r.specs) != len(c.answers) {
			t.Errorf("%s, and then: opened %v, %v, %v, %d runs", c.what, ran, why, err, len(r.specs))
		}
	}
	ctx, stop := context.WithCancel(context.Background())
	r := &says{t: t, answers: []string{good}, code: 1, during: stop}
	a := newAsked()
	a.Runner = r
	g := &Gate{Scratch: t.TempDir(), Browser: a.Browser}
	a.Look = func(ctx context.Context) error { _, err := g.CheckBrowser(ctx); return err }
	if say, err := g.ownWord(ctx); say != "" || err != context.Canceled {
		t.Errorf("serve stops: %q, %v", say, err)
	}
}

// How the first run ends, apart from what it says.
func TestCheckBrowserTries(t *testing.T) {
	good := opened + chrome
	bad := strings.Replace(good, "root=empty filters=+1", "root=empty filters=+0", 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, c := range []struct {
		what        string
		r           says
		ctx         context.Context
		runs        int
		first, want string
	}{
		{"a wall missing, and naut fails", says{answers: []string{bad, good}, code: 2}, nil, 2, "renderer has", "no answer (exit 2)"},
		{"stopped for its time", says{answers: []string{good, good}, hangs: 1}, nil, 2, "ran longer than", ""},
		{"too much output", says{answers: []string{good + strings.Repeat("x", maxOutput), good}}, nil, 2, "more than 4 MiB", ""},
		{"no sandbox", says{answers: []string{"", good}, start: errors.New("no bubblewrap")}, nil, 1, "", "no bubblewrap"},
		{"serve stops", says{answers: []string{"x", good}, during: cancel}, ctx, 1, "", "canceled"},
	} {
		c.r.t, c.r.code = t, max(c.r.code, 1)
		if c.ctx == nil {
			c.ctx = context.Background()
		}
		limit := time.Minute
		if c.r.hangs > 0 { // only here does it matter: a busy machine takes longer for the others
			limit = 50 * time.Millisecond
		}
		g := &Gate{Scratch: t.TempDir(), Timeout: limit, Browser: &Browser{Runner: &c.r, MayRender: func() error { return nil }}}
		first, err := g.CheckBrowser(c.ctx)
		has := func(err error, want string) bool {
			return (err == nil) == (want == "") && (err == nil || strings.Contains(err.Error(), want))
		}
		if !has(first, c.first) || !has(err, c.want) || len(c.r.specs) != c.runs {
			t.Errorf("%s: %d runs, first %v, then %v", c.what, len(c.r.specs), first, err)
		}
	}
}

// Before every render the gate asks whether there may be one, also when an
// earlier one was fine.
func TestEveryRenderAsks(t *testing.T) {
	good := opened + chrome
	r := &says{t: t, answers: []string{good, good}, code: 1}
	var no error
	g := &Gate{Scratch: t.TempDir(), Browser: &Browser{Runner: r, MayRender: func() error { return no }}}
	if _, err := g.CheckBrowser(context.Background()); err != nil {
		t.Fatal(err)
	}
	no = errors.New("too old")
	if _, err := g.CheckBrowser(context.Background()); !errors.Is(err, no) || !IsNotNow(err) || len(r.specs) != 1 {
		t.Errorf("%d runs: %v", len(r.specs), err)
	}
	for _, b := range []*Browser{nil, {}, {Runner: r}, {MayRender: func() error { return nil }}} {
		g.Browser = b
		if _, err := g.CheckBrowser(context.Background()); err == nil || !strings.Contains(err.Error(), "no browser") {
			t.Errorf("%+v: %v", b, err)
		}
	}
}
