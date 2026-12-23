package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/sandbox"
)

// asked is a browser whose answers the test chooses, on a clock of its own.
type asked struct {
	*Browser
	at     time.Time
	may    error
	says   error
	looks  int
	during func()
}

func newAsked() *asked {
	a := &asked{Browser: &Browser{}, at: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}
	a.Now = func() time.Time { return a.at }
	a.MayRender = func() error { return a.may }
	a.Look = func(context.Context) error {
		a.looks++
		if a.during != nil {
			a.during()
		}
		return a.says
	}
	a.Runner = &says{}
	return a
}

// When the browser is looked at again, and what is kept of a look.
func TestTheBrowserIsLookedAtAgain(t *testing.T) {
	broken := errors.New("broken")
	for _, c := range []struct {
		what  string
		says  error
		after time.Duration
		again bool
	}{
		{"passed, a day less a second ago", nil, 24*time.Hour - time.Second, false},
		{"passed, a day ago", nil, 24 * time.Hour, true},
		{"failed, just now", broken, 0, false},
		{"failed, ten minutes less a second ago", broken, 10*time.Minute - time.Second, false},
		{"failed, ten minutes ago", broken, 10 * time.Minute, true},
		{"the clock was set back", nil, -time.Second, true},
		{"no memory, just now", NotNow(broken), 0, true},
	} {
		a := newAsked()
		g := &Gate{Browser: a.Browser}
		a.says = c.says
		ran := 0
		do := func(context.Context) error { ran++; return nil }
		why, err := g.withBrowser(context.Background(), do)
		if err != nil || !errors.Is(why, c.says) || a.looks != 1 || (ran == 1) != (c.says == nil) {
			t.Fatalf("%s: the first time: %v %v, %d looks, %d runs", c.what, why, err, a.looks, ran)
		}
		a.at = a.at.Add(c.after)
		a.says = nil // put right meanwhile
		why, err = g.withBrowser(context.Background(), do)
		if err != nil || (a.looks == 2) != c.again || (why == nil) != (c.again || c.says == nil) {
			t.Errorf("%s: %d looks, then %v %v", c.what, a.looks, why, err)
		}
	}
}

// What is in the way of a render now is asked first each time, and never kept.
func TestWhatIsInTheWayNow(t *testing.T) {
	a := newAsked()
	g := &Gate{Browser: a.Browser}
	ran := 0
	do := func(context.Context) error { ran++; return nil }
	a.may = errors.New("little memory")
	if why, err := g.withBrowser(context.Background(), do); err != nil || !IsNotNow(why) || !errors.Is(why, a.may) || a.looks != 0 || ran != 0 {
		t.Errorf("%v %v, %d looks, %d runs", why, err, a.looks, ran)
	}
	a.may = nil
	if why, err := g.withBrowser(context.Background(), do); why != nil || err != nil || a.looks != 1 || ran != 1 {
		t.Errorf("then: %v %v, %d looks, %d runs", why, err, a.looks, ran)
	}
	boom := errors.New("boom")
	if why, err := g.withBrowser(context.Background(), func(context.Context) error { return boom }); why != nil || err != boom {
		t.Errorf("do's own error: %v %v", why, err)
	}
	if NotNow(nil) != nil || IsNotNow(boom) || IsNotNow(nil) {
		t.Error("NotNow")
	}
	// Serve stops in the middle of a look: nothing is known then.
	ctx, stop := context.WithCancel(context.Background())
	a = newAsked()
	a.during, a.says = stop, errors.New("cut short")
	if why, err := (&Gate{Browser: a.Browser}).withBrowser(ctx, do); why != nil || err != context.Canceled || !a.looked.IsZero() {
		t.Errorf("stopped: %v %v, looked %v", why, err, a.looked)
	}
	for _, b := range []*Browser{nil, {}, {Runner: a.Runner, MayRender: a.MayRender}, {Runner: a.Runner, Look: a.Look}, {MayRender: a.MayRender, Look: a.Look}} {
		if why, err := (&Gate{Browser: b}).withBrowser(context.Background(), do); why == nil || err != nil {
			t.Errorf("no browser: %v %v", why, err)
		}
	}
}

// One at a time, serve's own look at its start included. Whoever waits can give up.
func TestOneRenderAtATime(t *testing.T) {
	a := newAsked()
	var now, most atomic.Int32
	busy := func() {
		most.Store(max(most.Load(), now.Add(1)))
		time.Sleep(5 * time.Millisecond)
		now.Add(-1)
	}
	a.during = busy
	a.says = NotNow(errors.New("x")) // so everyone looks
	g := &Gate{Browser: a.Browser}
	done := make(chan struct{})
	for i := range 12 {
		go func() {
			if i%2 == 0 {
				a.LookNow(context.Background())
			} else {
				g.withBrowser(context.Background(), func(context.Context) error { busy(); return nil })
			}
			done <- struct{}{}
		}()
	}
	for range 12 {
		<-done
	}
	if most.Load() != 1 || a.looks != 12 {
		t.Errorf("%d at once, %d looks", most.Load(), a.looks)
	}
	mine, release, err := a.turn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	if why, err := g.withBrowser(ctx, func(context.Context) error { t.Error("ran"); return nil }); why != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("waiting: %v %v", why, err)
	}
	// Whoever has the turn needs no other, and gives none back by it.
	_, inner, err := a.turn(mine)
	if err != nil {
		t.Fatal(err)
	}
	inner()
	if len(a.busy) != 1 {
		t.Error("a turn within a turn gave the turn back")
	}
	other := newAsked()
	if _, _, err := other.turn(mine); err != nil || len(other.busy) != 1 {
		t.Errorf("the turn of one browser counts for another: %v", err)
	}
	short, end := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer end()
	g.Scratch = t.TempDir()
	if _, err := g.CheckBrowser(short); !errors.Is(err, context.DeadlineExceeded) { // a render by itself waits too
		t.Errorf("a render without the turn: %v", err)
	}
	release()
	release()
	_, next, err := a.turn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	old, stop := context.WithTimeout(mine, 20*time.Millisecond) // that turn is over
	defer stop()
	if _, _, err := a.turn(old); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a turn that is over still counts: %v", err)
	}
	release() // of an earlier turn: this one stays
	if len(a.busy) != 1 {
		t.Error("an old release gave a turn back that isn't its own")
	}
	next()
}

// ends is a Runner whose run ends as the test says.
type ends struct {
	code int
	err  error
	out  string
	hang bool
	no   error
	took func()
}

func (e ends) Start(_ context.Context, sp sandbox.Spec) (sandbox.Handle, error) {
	if e.took != nil {
		e.took()
	}
	if e.no != nil {
		return nil, e.no
	}
	sp.Stdout.Write([]byte(e.out))
	if e.hang {
		return hung(make(chan struct{})), nil
	}
	return e, nil
}
func (e ends) Wait() (int, error)       { return e.code, e.err }
func (ends) Stop(_ time.Duration) error { return nil }

// How a unit's render ended, as the verdict wants it. A fault of the machine is
// never the unit's.
func TestRenderUnit(t *testing.T) {
	for _, c := range []struct {
		what string
		r    ends
		want renderRun
		why  string
	}{
		{"an answer", ends{code: 1, out: "{}"}, renderRun{code: 1, out: "{}"}, ""},
		{"no answer", ends{code: 3}, renderRun{code: 3}, ""},
		{"out of memory", ends{code: 137, err: sandbox.ErrOOM, out: "{}"}, renderRun{end: endMemory}, ""},
		{"killed by its scope", ends{code: 143, err: fmt.Errorf("%w (signal)", sandbox.ErrScopeKilled), out: "{}"}, renderRun{code: 137}, ""},
		{"out of time", ends{hang: true, out: "{}"}, renderRun{end: endTime}, ""},
		{"too much", ends{out: strings.Repeat("x", maxOutput+1)}, renderRun{end: endOutput}, ""},
		{"no sandbox", ends{no: errors.New("no bubblewrap")}, renderRun{}, "no bubblewrap"},
		{"a run that can't be waited for", ends{code: -1, err: errors.New("lost")}, renderRun{}, "lost"},
	} {
		a := newAsked()
		c.r.took = func() { a.at = a.at.Add(time.Minute) }
		a.Runner, a.looked = c.r, a.at
		g := &Gate{Scratch: t.TempDir(), Timeout: time.Minute, Browser: a.Browser}
		if c.r.hang {
			g.Timeout = 50 * time.Millisecond
		}
		spent := &renderTime{used: time.Minute}
		got, why, err := g.renderUnit(context.Background(), "u", aCopy(t, g), spent)
		if err != nil || fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", c.want) || (why == nil) != (c.why == "") || why != nil && !strings.Contains(why.Error(), c.why) {
			t.Errorf("%s: %+v %v %v", c.what, got, why, err)
		}
		if a.looked.IsZero() != (c.why != "") {
			t.Errorf("%s: looked at %v", c.what, a.looked)
		}
		if spent.used != 2*time.Minute {
			t.Errorf("%s: %s used", c.what, spent.used)
		}
	}
	a := newAsked()
	a.may, a.looked = errors.New("too old by now"), a.at
	g := &Gate{Scratch: t.TempDir(), Browser: a.Browser}
	if _, why, err := g.renderUnit(context.Background(), "u", aCopy(t, g), &renderTime{}); !errors.Is(why, a.may) || err != nil || a.looked.IsZero() {
		t.Errorf("%v %v, looked at %v", why, err, a.looked)
	}
	// Or it is so only when the render starts, after it was asked.
	asks := 0
	a.MayRender = func() error {
		if asks++; asks > 1 {
			return a.may
		}
		return nil
	}
	if _, why, err := g.renderUnit(context.Background(), "u", aCopy(t, g), &renderTime{}); !errors.Is(why, a.may) || err != nil || a.looked.IsZero() || asks != 2 {
		t.Errorf("%v %v, looked at %v, asked %d times", why, err, a.looked, asks)
	}
	a.may, a.Runner = nil, ends{out: "{}"}
	for _, dir := range []string{"", t.TempDir(), filepath.Join(t.TempDir(), "unit-1"), g.Scratch, filepath.Join(g.Scratch, "gate-1"), filepath.Join(g.Scratch, "unit-1/x"), filepath.Join(g.Scratch, "unit-1/..")} {
		if _, why, err := g.renderUnit(context.Background(), "u", unitCopy{dir}, &renderTime{}); why == nil || !strings.Contains(why.Error(), "than a copy") || err != nil {
			t.Errorf("%q is no copy: %v %v", dir, why, err)
		}
	}
	for what, b := range map[string]*Browser{"none": nil, "no look": {MayRender: func() error { return nil }}} {
		if say, err := (&Gate{Browser: b}).ownWord(context.Background()); say != "not done: the gate has no browser" || err != nil {
			t.Errorf("%s: %q %v", what, say, err)
		}
	}
	if _, why, err := (&Gate{}).renderUnit(context.Background(), "u", unitCopy{"/x"}, &renderTime{}); why == nil || err != nil {
		t.Errorf("no browser: %v %v", why, err)
	}
	ctx, stop := context.WithCancel(context.Background())
	a = newAsked()
	a.Runner = ends{took: stop, err: sandbox.ErrOOM}
	g.Browser = a.Browser
	if _, why, err := g.renderUnit(ctx, "u", aCopy(t, g), &renderTime{}); why != nil || err != context.Canceled {
		t.Errorf("serve stops: %v %v", why, err)
	}
}

// aCopy is an empty unit where copyUnit puts one.
func aCopy(t *testing.T, g *Gate) unitCopy {
	t.Helper()
	dir, err := os.MkdirTemp(g.Scratch, copyPrefix)
	if err != nil {
		t.Fatal(err)
	}
	return unitCopy{dir}
}

// Two renders at once in one turn would each take the memory that was free for one.
func TestOneRenderInATurn(t *testing.T) {
	a := newAsked()
	g := &Gate{Scratch: t.TempDir(), Browser: a.Browser}
	var second error
	a.Runner = ends{out: "{}"}
	if why, err := g.withBrowser(context.Background(), func(ctx context.Context) error {
		one := true
		a.Runner = ends{out: "{}", took: func() {
			if one {
				one = false
				_, second, _ = g.renderUnit(ctx, "u", aCopy(t, g), &renderTime{})
			}
		}}
		for range 2 { // one after the other is fine
			if _, why, err := g.renderUnit(ctx, "u", aCopy(t, g), &renderTime{}); why != nil || err != nil {
				t.Errorf("%v %v", why, err)
			}
		}
		return nil
	}); why != nil || err != nil {
		t.Error(why, err)
	}
	if second == nil || !strings.Contains(second.Error(), "two renders at once") {
		t.Errorf("the second one: %v", second)
	}
}

// Whoever has the browser for several units is told before each what became known
// since: a bad own page and a sandbox that doesn't start stop the next one too.
func TestTheNextUnitInOneTurn(t *testing.T) {
	broken := errors.New("a process without its walls")
	for what, c := range map[string]struct {
		first func(t *testing.T, a *asked, g *Gate, ctx context.Context)
		looks int // of the next unit
		why   string
	}{
		"nothing happened": {func(*testing.T, *asked, *Gate, context.Context) {}, 0, ""},
		"a bad own page": {func(t *testing.T, a *asked, g *Gate, ctx context.Context) {
			a.says = broken
			if say, err := g.ownWord(ctx); say != "not done: "+broken.Error() || err != nil {
				t.Errorf("%q %v", say, err)
			}
		}, 0, broken.Error()},
		"no sandbox": {func(t *testing.T, a *asked, g *Gate, ctx context.Context) {
			was := a.Runner
			a.Runner = ends{no: errors.New("no bubblewrap")}
			if _, why, err := g.renderUnit(ctx, "first", aCopy(t, g), &renderTime{}); why == nil || err != nil {
				t.Errorf("%v %v", why, err)
			}
			a.Runner = was
		}, 1, ""},
		"no sandbox, and then a bad look": {func(t *testing.T, a *asked, g *Gate, ctx context.Context) {
			was := a.Runner
			a.Runner = ends{no: errors.New("no bubblewrap")}
			g.renderUnit(ctx, "first", aCopy(t, g), &renderTime{})
			a.Runner, a.says = was, broken
		}, 1, broken.Error()},
	} {
		t.Run(what, func(t *testing.T) {
			a, ran := newAsked(), 0
			a.Runner = ends{out: "{}", took: func() { ran++; a.at = a.at.Add(time.Minute) }}
			a.during = func() { a.at = a.at.Add(time.Second) }
			g := &Gate{Scratch: t.TempDir(), Timeout: time.Minute, Browser: a.Browser}
			ctx, stop := context.WithTimeout(context.Background(), 10*time.Second) // a turn that isn't handed on would wait for itself
			defer stop()
			why, err := g.withBrowser(ctx, func(ctx context.Context) error {
				c.first(t, a, g, ctx)
				before, spent := a.looks, renderTime{}
				_, why, err := g.renderUnit(ctx, "next", aCopy(t, g), &spent)
				if (why == nil) != (c.why == "") || why != nil && why.Error() != c.why || a.looks-before != c.looks {
					t.Errorf("%v, after %d looks", why, a.looks-before)
				}
				if want := btoi(c.why == ""); ran != want || spent.used != time.Duration(want)*time.Minute {
					t.Errorf("%d renders, %s used", ran, spent.used)
				}
				return err
			})
			if why != nil || err != nil {
				t.Error(why, err)
			}
		})
	}
	// Serve stops in the look that comes first.
	ctx, stop := context.WithCancel(context.Background())
	a := newAsked()
	a.during = stop
	g := &Gate{Scratch: t.TempDir(), Browser: a.Browser}
	if _, why, err := g.renderUnit(ctx, "u", aCopy(t, g), &renderTime{}); why != nil || err != context.Canceled {
		t.Errorf("serve stops: %v %v", why, err)
	}
}

// What a unit's render prints about Chrome's walls is the unit's to forge. Nothing
// looks at the processes there, and lines that look like the watcher's are no answer.
func TestNoWallsFromAUnit(t *testing.T) {
	r := &says{t: t, answers: []string{said("done", nil) + chrome}}
	a := newAsked()
	a.Runner = r
	g := &Gate{Scratch: t.TempDir(), Browser: a.Browser}
	c := aCopy(t, g)
	writeUnit(t, c.dir, nil, "")
	got, why, err := g.renderUnit(context.Background(), "u", c, &renderTime{})
	if why != nil || err != nil {
		t.Fatal(why, err)
	}
	if want := []string{sandbox.ToolsDir + "/naut", "check", "--json", "."}; !slices.Equal(r.specs[0].Argv, want) {
		t.Errorf("it ran %q", r.specs[0].Argv)
	}
	if v := got.judge(); v.is != renderFails || !strings.Contains(text(v), "no complete answer") {
		t.Errorf("%d %s", v.is, text(v))
	}
	// And the only code that reads walls opens the gate's own files.
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var readers []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(b), "sandbox.ReadWalls"); n > 0 && !strings.HasSuffix(f, "_test.go") {
			readers = append(readers, fmt.Sprintf("%s: %d", f, n))
		}
	}
	if !slices.Equal(readers, []string{"browser.go: 1"}) {
		t.Errorf("walls are read in %q", readers)
	}
}

func TestTheTimeOfARequest(t *testing.T) {
	for used, want := range map[time.Duration]bool{0: true, 10 * time.Minute: true, 10*time.Minute + 1: false, 15 * time.Minute: false} {
		if got := (&renderTime{used}).enough(5 * time.Minute); got != want {
			t.Errorf("%s used: %v", used, got)
		}
	}
}

func TestCopyUnit(t *testing.T) {
	export := t.TempDir()
	udir := filepath.Join(export, "units", "u")
	writeUnit(t, udir, map[string]string{"nautilus.yaml": "name: u\n", "a b/ü.st": "x", "run.sh": "#!/bin/sh\n"}, "/(ops)/a b")
	os.Chmod(filepath.Join(udir, "run.sh"), 0o755)
	os.Mkdir(filepath.Join(udir, "empty"), 0o755)
	writeUnit(t, filepath.Join(export, "units", "other"), map[string]string{"secret": "theirs"})
	g := &Gate{Scratch: filepath.Join(t.TempDir(), "gate")}
	left := func() int { ents, _ := os.ReadDir(g.Scratch); return len(ents) }
	ctx := context.Background()
	c, err := g.copyUnit(ctx, udir)
	if err != nil {
		t.Fatal(err)
	}
	dir := c.dir
	if filepath.Dir(dir) != g.Scratch || !strings.HasPrefix(filepath.Base(dir), copyPrefix) {
		t.Errorf("the copy is in %s", dir)
	}
	list := func(dir string) (all []string) {
		filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			rel, _ := filepath.Rel(dir, p)
			b, _ := os.ReadFile(p)
			all = append(all, rel+"="+string(b))
			return err
		})
		return all
	}
	if got, want := list(dir), list(udir); !slices.Equal(got, want) || len(got) < 10 {
		t.Errorf("the copy:\n%q\nwant\n%q", got, want)
	}
	// Nobody else reads it, whatever the unit's own modes are.
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		want := os.FileMode(0o600)
		if d.IsDir() {
			want = os.ModeDir | 0o700
		}
		if fi, err := d.Info(); err != nil || fi.Mode() != want {
			t.Errorf("%s: %v %v, want %v", p, fi.Mode(), err, want)
		}
		return nil
	})
	os.RemoveAll(dir)

	// Nothing that isn't the unit's own comes along, and a refused copy leaves nothing.
	bad := filepath.Join(udir, "x")
	for what, mk := range map[string]func() error{
		"a link out of the unit": func() error { return os.Symlink("../other/secret", bad) },
		"a link inside the unit": func() error { return os.Symlink("nautilus.yaml", bad) },
		"a link to a folder":     func() error { return os.Symlink("/etc", bad) },
		"a pipe":                 func() error { return syscall.Mkfifo(bad, 0o644) },
	} {
		if err := mk(); err != nil {
			t.Fatal(err)
		}
		if c, err := g.copyUnit(ctx, udir); !errors.As(err, &cantCopy{}) || c.dir != "" || !strings.Contains(err.Error(), `"x" is neither a file nor a folder`) || left() != 0 {
			t.Errorf("%s: %q %v, %d left", what, c.dir, err, left())
		}
		os.Remove(bad)
	}
	link := filepath.Join(export, "link")
	os.Symlink("units/u", link)
	if _, err := g.copyUnit(ctx, link); !errors.As(err, &cantCopy{}) || left() != 0 {
		t.Errorf("a link for a unit: %v", err)
	}
	if _, err := g.copyUnit(ctx, export+"/none"); err == nil || errors.As(err, &cantCopy{}) || left() != 0 {
		t.Errorf("no unit: %v", err)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if _, err := g.copyUnit(stopped, udir); err != context.Canceled || left() != 0 {
		t.Errorf("serve stops: %v", err)
	}
	folders := t.TempDir()
	os.Mkdir(filepath.Join(folders, "a"), 0o755)
	if _, err := g.copyUnit(stopped, folders); err != context.Canceled || left() != 0 {
		t.Errorf("serve stops among folders: %v", err)
	}
	if n, err := io.Copy(io.Discard, untilDone{stopped, strings.NewReader("x")}); n != 0 || err != context.Canceled {
		t.Errorf("serve stops in a large file: %d %v", n, err)
	}
	// What the machine is to blame for is no fault of the unit's.
	if os.Getuid() != 0 {
		os.WriteFile(bad, nil, 0o000)
		if _, err := g.copyUnit(ctx, udir); !errors.Is(err, os.ErrPermission) || errors.As(err, &cantCopy{}) || left() != 0 {
			t.Errorf("a file that can't be read: %v", err)
		}
		os.Remove(bad)
	}

	size, n := int64(0), len(list(udir))-1
	filepath.WalkDir(udir, func(p string, d os.DirEntry, err error) error {
		if fi, e := d.Info(); e == nil && fi.Mode().IsRegular() {
			size += fi.Size()
		}
		return err
	})
	for _, c := range []struct {
		bytes int64
		files int
		want  string
	}{{size, n, ""}, {size - 1, n, "larger than"}, {size, n - 1, "more than"}} {
		got, err := g.copyUnitOf(ctx, udir, c.bytes, c.files)
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) || err != nil && left() != 0 {
			t.Errorf("%d bytes, %d files: %v, %d left", c.bytes, c.files, err, left())
		}
		if err != nil && !errors.As(err, &cantCopy{}) {
			t.Errorf("not the unit's: %v", err)
		}
		got.remove()
	}
}

// Of a file that is larger than what is left, one byte more is read and no other.
func TestCopyFileStops(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "x"), make([]byte, 1000), 0o644)
	from, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	n, err := copyFile(context.Background(), from, to, "x", 10)
	fi, serr := to.Stat("x")
	if err != nil || serr != nil || n != 11 || fi.Size() != 11 {
		t.Errorf("%d bytes, %v %v", n, err, serr)
	}
}

// A start removes what a killed serve left, and nothing else.
func TestSweep(t *testing.T) {
	g := &Gate{Scratch: filepath.Join(t.TempDir(), "gate")}
	if err := g.Sweep(); err != nil {
		t.Errorf("no folder yet: %v", err)
	}
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "keep"), nil, 0o600)
	for _, d := range []string{"gate-1/x", "probe-2", "unit-3/a/b", "other", "agate-1"} {
		os.MkdirAll(filepath.Join(g.Scratch, d), 0o700)
	}
	os.Symlink(outside, filepath.Join(g.Scratch, "unit-3", "link"))
	for _, d := range []string{"unit-3/a/b", "unit-3/a", "unit-3"} { // as a program in the sandbox may leave one
		os.Chmod(filepath.Join(g.Scratch, d), 0o000)
	}
	for i, to := range []string{"nowhere", "../x", outside} { // with a link in it, Go gives another error
		ro := filepath.Join(g.Scratch, fmt.Sprintf("gate-ro%d", i), "ro")
		os.MkdirAll(ro, 0o700)
		os.Symlink(to, filepath.Join(ro, "link"))
		os.Chmod(ro, 0o500)
	}
	mode, _ := os.Stat(outside)
	os.Symlink(outside, filepath.Join(g.Scratch, "unit-link"))
	os.WriteFile(filepath.Join(g.Scratch, "unit-file"), nil, 0o600)
	if err := g.Sweep(); err != nil {
		t.Fatal(err)
	}
	var left []string
	ents, _ := os.ReadDir(g.Scratch)
	for _, e := range ents {
		left = append(left, e.Name())
	}
	if want := []string{"agate-1", "other", "unit-file", "unit-link"}; !slices.Equal(left, want) {
		t.Errorf("left %q, want %q", left, want)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Error(err)
	}
	if now, err := os.Stat(outside); err != nil || now.Mode() != mode.Mode() {
		t.Errorf("a linked folder has another mode now: %v %v", now, err)
	}
	// What can't be removed is said in words that can be printed.
	if os.Getuid() != 0 {
		stays := filepath.Join(t.TempDir(), "gate")
		os.MkdirAll(filepath.Join(stays, "gate-1"), 0o700)
		os.Symlink("x", filepath.Join(stays, "gate-1", "link"))
		os.Chmod(stays, 0o500)
		if err := (&Gate{Scratch: stays}).Sweep(); err == nil || err.Error() != filepath.Join(stays, "gate-1")+" can't be removed: permission denied" {
			t.Errorf("a folder that stays: %v", err)
		}
		os.Chmod(stays, 0o700)
	}
	// A linked Scratch is not swept.
	os.Mkdir(filepath.Join(outside, "gate-1"), 0o700)
	link := filepath.Join(t.TempDir(), "gate")
	os.Symlink(outside, link)
	if err := (&Gate{Scratch: link}).Sweep(); err == nil {
		t.Error("a linked folder: no error")
	}
	if _, err := os.Stat(filepath.Join(outside, "gate-1")); err != nil {
		t.Error(err)
	}
}

// A step's own folder goes away after it, whatever naut or a program that it
// started left there.
func TestAStepLeavesNothing(t *testing.T) {
	g := &Gate{Scratch: filepath.Join(t.TempDir(), "gate")}
	g.Runner = specRunner{ends{}, func(sp sandbox.Spec) {
		ro := filepath.Join(sp.ReadWrite[0].Src, "ro")
		os.Mkdir(ro, 0o700)
		os.Symlink("nowhere", filepath.Join(ro, "link"))
		os.WriteFile(filepath.Join(ro, "file"), nil, 0o600)
		os.Chmod(ro, 0o500)
	}}
	if _, bad, err := g.exec(context.Background(), "u", t.TempDir(), "check", "check"); bad != nil || err != nil {
		t.Fatalf("%+v %v", bad, err)
	}
	if ents, err := os.ReadDir(g.Scratch); err != nil || len(ents) != 0 {
		t.Errorf("left: %v %v", ents, err)
	}
}

// All of it with the real browser: a unit of an export that the browser's sandbox
// may not bind is opened from its copy, and nothing of it is left after.
func TestRealNautOpensACopyWithChrome(t *testing.T) {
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
	udir := filepath.Join(root, "export/1/units/u")
	writeUnit(t, udir, realUnits()["page"])
	writeUnit(t, udir, nil, "/a b")
	g := &Gate{Naut: naut, Scratch: filepath.Join(root, "gate")}
	if err := os.Mkdir(g.Scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	g.Browser = &Browser{Runner: &sandbox.Bwrap{Roots: []string{g.Scratch}, Refuse: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true, Browser: shell},
		MayRender: func() error { return nil }}
	g.Browser.Look = func(ctx context.Context) error { _, err := g.CheckBrowser(ctx); return err }
	var spent renderTime
	why, err := g.withBrowser(context.Background(), func(ctx context.Context) error {
		if _, bad, err := g.render(ctx, "u", udir, nil); err == nil || bad != nil || !strings.Contains(err.Error(), "bind /work") {
			t.Errorf("the export itself: %v %v", bad, err)
		}
		c, err := g.copyUnit(ctx, udir)
		if err != nil {
			return err
		}
		defer c.remove()
		r, why, err := g.renderUnit(ctx, "u", c, &spent)
		if why != nil || err != nil {
			return fmt.Errorf("%v %v", why, err)
		}
		if v := r.judge(); v.is != renderFails || !strings.Contains(text(v), "boom") {
			t.Errorf("%d: %s", v.is, text(v))
		}
		return nil
	})
	if why != nil || err != nil {
		t.Fatal(why, err)
	}
	if ents, _ := os.ReadDir(g.Scratch); len(ents) != 0 || spent.used < time.Second {
		t.Errorf("%d left, %s used", len(ents), spent.used)
	}
}
