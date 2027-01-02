package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/reconcile"
)

// savingNaut is the fake naut, and saves once more when it is told to end, as the real one does. With a file "deaf" it goes
// on then, and has to be killed.
var savingNaut = strings.Replace(fakeNaut, "class H(", `import signal
def end(*a):
    if os.path.exists("deaf"): return
    if os.path.exists("last.json"): os.replace("last.json", "retain.json")
    os._exit(0)
signal.signal(signal.SIGTERM, end)
class H(`, 1)

type releaseRig struct {
	t   *testing.T
	h   *NautHost
	r   *reconcile.Reconciler
	ctx context.Context
}

// newReleaseRig has u run, with retain as what it saved, and last as what it saves at its end.
func newReleaseRig(t *testing.T, retain, last string) *releaseRig {
	t.Helper()
	h, ctx := fakeHost(t)
	if err := os.WriteFile(h.Naut, []byte(savingNaut), 0o755); err != nil {
		t.Fatal(err)
	}
	g := &releaseRig{t, h, &reconcile.Reconciler{Host: h, Instance: "dev-1", HealthWait: 20 * time.Second}, ctx}
	g.start()
	g.put(retainFile, retain)
	if last != "" {
		g.put("last.json", last)
	}
	return g
}

func (g *releaseRig) start() {
	g.t.Helper()
	if res, err := g.r.Apply(g.ctx, contract.ApplyRequest{Commit: "c1"}); err != nil || !res.OK {
		g.t.Fatalf("%+v %v", res, err)
	}
}

func (g *releaseRig) root() string {
	g.h.mu.Lock()
	defer g.h.mu.Unlock()
	return g.h.roots["u"]
}

func (g *releaseRig) put(name, body string) {
	g.t.Helper()
	if err := os.WriteFile(filepath.Join(g.root(), name), []byte(body), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

func (g *releaseRig) runs() bool { return g.h.Running()["u"] != "" && g.h.Port("u") != 0 }

// has fails unless the copy is of these values, and out is its hash.
func (g *releaseRig) has(out reconcile.Released, values string) {
	g.t.Helper()
	c := g.h.readReleased("u", g.h.nextAfter("u"))
	if c == nil || c.First || string(c.Values) != values || c.released() != out {
		g.t.Fatalf("the copy %+v, released %+v, want %s", c, out, values)
	}
	if (out.Values == goahead.NoValues) != (values == "") {
		g.t.Errorf("values %q for %q", out.Values, values)
	}
}

// What counts is what the controller saved at its end, and the answer is the same from then on, also from the next serve.
func TestReleaseKeepsWhatWasSavedLast(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"before"}`, `{"gen":"last"}`)
	export := filepath.Dir(filepath.Dir(g.root()))
	out, err := g.r.Release(g.ctx, "u")
	if err != nil || g.runs() || !out.Clean || time.Since(out.At) > time.Minute {
		t.Fatalf("%+v %v", out, err)
	}
	g.has(out, `{"gen":"last"}`)
	if _, err := os.Stat(export); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the export is still there: %v", err)
	}
	if ua, _ := g.r.LastApply("u"); !ua.OK || ua.Action != contract.ActionStop {
		t.Errorf("%+v", ua)
	}
	next := &NautHost{Naut: g.h.Naut, StateDir: g.h.StateDir, Export: g.h.Export, Sup: g.h.Sup, Ctx: g.ctx}
	for _, h := range []*NautHost{g.h, next} {
		if again, err := h.Release(g.ctx, "u"); err != nil || again != out {
			t.Errorf("%+v %v, and before %+v", again, err, out)
		}
	}
	if fi, err := os.Stat(g.h.releasedPath("u")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", fi, err)
	}
	// It comes back and goes again: the values are of the new run, and so is the hash, even for the same ones.
	g.start()
	again, err := g.r.Release(g.ctx, "u")
	if err != nil || again.Values == out.Values {
		t.Errorf("%+v %v", again, err)
	}
	g.has(again, `{"gen":"last"}`)
	// Once more, and now it is down before it is released: the copy of the run before doesn't count.
	g.start()
	g.put(retainFile, `{"gen":"newer"}`)
	if err := g.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	if out, err = g.r.Release(g.ctx, "u"); err != nil || out.Clean {
		t.Errorf("%+v %v", out, err)
	}
	g.has(out, `{"gen":"newer"}`)
}

// A controller that had to be killed, or wasn't running, didn't save at its end, and that is said.
func TestReleaseSaysWhetherTheControllerEndedByItself(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"before"}`, `{"gen":"last"}`)
	g.h.Grace = 300 * time.Millisecond
	if err := g.h.Stop("u"); err != nil { // the grace is taken at a start
		t.Fatal(err)
	}
	g.start()
	g.put(retainFile, `{"gen":"before"}`)
	g.put("deaf", "")
	out, err := g.r.Release(g.ctx, "u")
	if err != nil || out.Clean {
		t.Fatalf("%+v %v", out, err)
	}
	g.has(out, `{"gen":"before"}`)
}

// A unit without a place to save has no values, and none of an older version are passed on.
func TestReleaseOfAUnitThatSavesNothing(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"naut wrote no such file"}`, "")
	g.h.mu.Lock()
	g.h.places["u"] = savesNot
	g.h.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(g.h.retainPath("u")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.h.retainPath("u"), []byte(`{"gen":"an older version"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := g.r.Release(g.ctx, "u")
	if err != nil || out.Values != goahead.NoValues {
		t.Fatalf("%+v %v", out, err)
	}
	g.has(out, "")
}

// Without a copy the unit runs on, also when a plain change would go on without one.
func TestAUnitThatCannotBeCopiedRunsOn(t *testing.T) {
	disk := false
	for name, c := range map[string]struct {
		spoil func(g *releaseRig)
		mend  func(g *releaseRig)
		want  string
		anew  bool
	}{
		"damaged": {func(g *releaseRig) { g.put(retainFile, `{"gen":`) }, func(g *releaseRig) { g.put(retainFile, `{"gen":"good"}`) },
			"/units/u/retain.json is damaged", true},
		"damaged, and nothing copied before": {func(g *releaseRig) { os.Remove(g.h.retainPath("u")); g.put(retainFile, ``) }, func(g *releaseRig) { g.put(retainFile, `{"gen":"good"}`) },
			"retain.json is damaged", true},
		"gone": {func(g *releaseRig) { os.Remove(filepath.Join(g.root(), retainFile)) }, func(g *releaseRig) { g.put(retainFile, `{"gen":"good"}`) },
			"retain.json is gone, and there is an older copy", false},
		"a link": {func(g *releaseRig) {
			os.Remove(filepath.Join(g.root(), retainFile))
			os.Symlink("/etc/hostname", filepath.Join(g.root(), retainFile))
		}, func(g *releaseRig) {
			os.Remove(filepath.Join(g.root(), retainFile))
			g.put(retainFile, `{"gen":"good"}`)
		}, "can't be copied", false},
		"no room": {func(g *releaseRig) { disk = true }, func(g *releaseRig) { disk = false; g.put(retainFile, `{"gen":"good"}`) }, "no space left", false},
	} {
		t.Run(name, func(t *testing.T) {
			full(t, &disk)
			g := newReleaseRig(t, `{"gen":"before"}`, "")
			g.h.SaveRetain()
			c.spoil(g)
			g.h.Client = nil
			_, err := g.r.Release(g.ctx, "u")
			var no *reconcile.NoCopyError
			if !errors.As(err, &no) || !no.Runs || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "runs on here") {
				t.Fatalf("%v, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), "anew once one of the values changes") != c.anew || strings.Contains(err.Error(), g.h.StateDir) {
				t.Errorf("%v", err)
			}
			if !g.runs() {
				t.Fatal("it was stopped")
			}
			if ua, _ := g.r.LastApply("u"); ua.OK || !ua.Untouched || ua.Commit != "c1" {
				t.Errorf("%+v", ua)
			}
			c.mend(g)
			out, err := g.r.Release(g.ctx, "u")
			if err != nil || g.runs() {
				t.Fatalf("mended: %+v %v", out, err)
			}
			g.has(out, `{"gen":"good"}`)
		})
	}
}

// at has do run once Release comes to the step.
func at(t *testing.T, step string, do func()) {
	t.Helper()
	testHookStep = func(s string) {
		if s == step {
			do()
		}
	}
	t.Cleanup(func() { testHookStep = func(string) {} })
}

// The copy from before the stop is never taken for the last one. Once the last one can be made, it is.
func TestTheLastCopyFails(t *testing.T) {
	disk := false
	full(t, &disk)
	for name, step := range map[string]string{"the saved file": "stopped", "after a restart": "stopped"} {
		t.Run(name, func(t *testing.T) {
			g := newReleaseRig(t, `{"gen":"before"}`, `{"gen":"last"}`)
			disk = false
			at(t, step, func() { disk = true })
			h := g.h
			for range 2 {
				_, err := h.Release(g.ctx, "u")
				var no *reconcile.NoCopyError
				if !errors.As(err, &no) || no.Runs || no.First.IsZero() || !strings.Contains(err.Error(), "There is an older copy") {
					t.Fatalf("%v", err)
				}
				if g.runs() {
					t.Fatal("it runs")
				}
				if c := h.readReleased("u", h.nextAfter("u")); c == nil || !c.First || string(c.Values) != `{"gen":"before"}` {
					t.Fatalf("%+v", c)
				}
				if name == "after a restart" {
					h = &NautHost{Naut: g.h.Naut, StateDir: g.h.StateDir, Export: g.h.Export, Sup: g.h.Sup, Ctx: g.ctx}
					h.EndLeftovers(g.ctx)
				}
			}
			disk = false
			out, err := h.Release(g.ctx, "u")
			if err != nil || out.Clean { // whether it did isn't known any more
				t.Fatalf("%+v %v", out, err)
			}
			g.has(out, `{"gen":"last"}`)
		})
	}
}

// What the controller left at its end is damaged: that is no word for the copy from before.
func TestTheLastFileIsDamaged(t *testing.T) {
	lg := logs(t)
	g := newReleaseRig(t, `{"gen":"before"}`, `{"gen":`)
	for range 2 {
		_, err := g.r.Release(g.ctx, "u")
		var no *reconcile.NoCopyError
		if !errors.As(err, &no) || no.Runs || no.First.IsZero() || !strings.Contains(err.Error(), "is damaged") || strings.Contains(err.Error(), "anew") {
			t.Fatalf("%v", err)
		}
	}
	if ua, _ := g.r.LastApply("u"); ua.OK || ua.Untouched || ua.Commit != "" {
		t.Errorf("%+v", ua)
	}
	// A person removes the kept file.
	p := filepath.Join(g.h.StateDir, "exports", g.h.nextAfter("u"), "units", "u", retainFile)
	b, err := os.ReadFile(p)
	if err = errors.Join(err, os.Remove(p)); err != nil {
		t.Fatal(err)
	}
	g.refused("is gone")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if s := lg.String(); strings.Contains(s, "had no "+retainFile) {
		t.Errorf("each try says it: %s", s)
	}
	if run := g.h.nextAfter("u"); !g.h.wasKept("u", filepath.Join(g.h.StateDir, "exports", run)) {
		t.Errorf("the run %s, which has the file, isn't marked as kept", run)
	}
}

// A controller that an earlier serve left ends first, and what it saves then counts.
func TestReleaseEndsALeftover(t *testing.T) {
	logs(t)
	h, ctx := fakeHost(t)
	udir := lastRun(t, h, "u", `{"export":"c0-1"}`)
	c := leave(t, h.lock("u"), udir, "trap 'echo \"{\\\"gen\\\":\\\"on SIGTERM\\\"}\" > retain.json; exit' TERM; "+sleeps)
	out, err := h.Release(ctx, "u")
	if err != nil || out.Clean {
		t.Fatalf("%+v %v", out, err)
	}
	waitFor(t, "the leftover to be gone", func() bool { return gone(c.Process.Pid) })
	if c := h.readReleased("u", "c0-1"); c == nil || string(c.Values) != "{\"gen\":\"on SIGTERM\"}\n" {
		t.Errorf("%+v", c)
	}
}

// A saved file that is there and empty is no word that the unit has no values.
func TestAnEmptySavedFileIsDamaged(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"before"}`, "")
	if err := g.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.h.retainPath("u"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := g.r.Release(g.ctx, "u")
	var no *reconcile.NoCopyError
	if !errors.As(err, &no) || no.Runs || !strings.Contains(err.Error(), "is damaged") {
		t.Fatalf("%v", err)
	}
	if err := os.Remove(g.h.retainPath("u")); err != nil {
		t.Fatal(err)
	}
	out, err := g.r.Release(g.ctx, "u")
	if err != nil || out.Values != goahead.NoValues {
		t.Fatalf("no file: %+v %v", out, err)
	}
	g.has(out, "")
}

// Killed at any step, the next serve ends the release with the values that were saved last.
func TestAServeKilledInTheMiddleOfARelease(t *testing.T) {
	for _, step := range []string{"first copy", "stopped", "last copy"} {
		t.Run(step, func(t *testing.T) {
			g := newReleaseRig(t, `{"gen":"before"}`, `{"gen":"last"}`)
			at(t, step, func() { panic("killed") })
			func() {
				defer func() { recover() }()
				g.h.Release(g.ctx, "u")
				t.Error("it wasn't killed")
			}()
			testHookStep = func(string) {}
			if step == "first copy" { // the controller is left over, here without its supervisor's restarts
				g.h.Sup.Stop("unit:u")
			}
			h := &NautHost{Naut: g.h.Naut, StateDir: g.h.StateDir, Export: g.h.Export, Sup: NewSupervisor(nil), Ctx: g.ctx}
			h.EndLeftovers(g.ctx)
			out, err := h.Release(g.ctx, "u")
			if err != nil {
				t.Fatal(err)
			}
			g.has(out, `{"gen":"last"}`)
		})
	}
}

// It runs on, since its file is damaged or gone, and then it ends in another way. The good copy from before is older, and isn't
// given as its values.
func TestAnEndIsNoWayAroundADamagedFile(t *testing.T) {
	disk := false
	full(t, &disk)
	ends := map[string]func(g *releaseRig){
		"serve was killed": func(g *releaseRig) { g.h.Sup.Stop("unit:u") },
		"a plain stop":     func(g *releaseRig) { g.h.Stop("u") },
		"and no room for a note": func(g *releaseRig) {
			disk = true
			g.h.Stop("u")
			disk = false
		},
		"and no room for a note or a mark": func(g *releaseRig) {
			inTheWay := []string{g.h.releasedPath("u"), g.h.markPath("u")}
			for _, p := range inTheWay {
				if err := os.MkdirAll(filepath.Join(p, "x"), 0o700); err != nil {
					g.t.Fatal(err)
				}
			}
			g.h.Stop("u")
			for _, p := range inTheWay {
				if err := os.RemoveAll(p); err != nil {
					g.t.Fatal(err)
				}
			}
		},
	}
	for name, end := range ends {
		for what, spoil := range map[string]func(g *releaseRig){
			"is damaged": func(g *releaseRig) { g.put(retainFile, `{"gen":`) },
			"is gone":    func(g *releaseRig) { os.Remove(filepath.Join(g.root(), retainFile)) },
			"its folder": func(g *releaseRig) { os.RemoveAll(g.root()) },
			"its export": func(g *releaseRig) { os.RemoveAll(filepath.Dir(filepath.Dir(g.root()))) },
		} {
			t.Run(name+", "+what, func(t *testing.T) {
				g := newReleaseRig(t, `{"gen":"before"}`, "")
				g.h.SaveRetain()
				spoil(g)
				var no *reconcile.NoCopyError
				if _, err := g.h.Release(g.ctx, "u"); !errors.As(err, &no) || !no.Runs || !g.runs() {
					t.Fatalf("%v, runs %v", err, g.runs())
				}
				end(g)
				h := &NautHost{Naut: g.h.Naut, StateDir: g.h.StateDir, Export: g.h.Export, Sup: NewSupervisor(nil), Ctx: g.ctx}
				h.EndLeftovers(g.ctx)
				for range 2 {
					out, err := h.Release(g.ctx, "u")
					if !errors.As(err, &no) || no.Runs || no.First.IsZero() || out.Values != "" {
						t.Fatalf("%+v %v", out, err)
					}
					if noted := !strings.Contains(name, "no room") && strings.HasPrefix(what, "is "); noted && !strings.Contains(err.Error(), what) ||
						!noted && !strings.Contains(err.Error(), "is gone") && !strings.Contains(err.Error(), "nothing says") {
						t.Errorf("%v", err)
					}
				}
				g.exports(0)
				if b, err := os.ReadFile(h.retainPath("u")); err != nil || string(b) != `{"gen":"before"}` {
					t.Errorf("the older copy: %s %v", b, err)
				}
				// The note is of that run alone.
				pool, err := testPool()
				if err != nil {
					t.Fatal(err)
				}
				h.Sup = NewSupervisor(pool)
				t.Cleanup(h.Sup.StopAll)
				g.h, g.r = h, &reconcile.Reconciler{Host: h, Instance: "dev-1", HealthWait: 20 * time.Second}
				g.start()
				if b, err := os.ReadFile(filepath.Join(g.root(), retainFile)); err != nil || string(b) != `{"gen":"before"}` {
					t.Errorf("the next start loads %s %v, and not the copy as before", b, err)
				}
				g.put(retainFile, `{"gen":"newer"}`)
				out, err := g.h.Release(g.ctx, "u")
				if err != nil {
					t.Fatal(err)
				}
				g.has(out, `{"gen":"newer"}`)
			})
		}
	}
}

// The older copy's time is that of its values, and not of the note, also when the run's folder couldn't be removed.
func TestTheOlderCopysTimeIsNotTheNotes(t *testing.T) {
	for _, stays := range []bool{false, true} {
		t.Run(fmt.Sprintf("the folder stays: %v", stays), func(t *testing.T) {
			g := newReleaseRig(t, `{"gen":"before"}`, "")
			g.h.SaveRetain()
			g.put(retainFile, `{"gen":`)
			root, aside := g.root(), t.TempDir()
			if err := os.CopyFS(aside, os.DirFS(root)); err != nil {
				t.Fatal(err)
			}
			g.h.Stop("u")
			if c := g.h.readReleased("u", g.h.nextAfter("u")); c == nil || !c.Damaged {
				t.Fatalf("no note: %+v", c)
			}
			if stays {
				if err := os.CopyFS(root, os.DirFS(aside)); err != nil {
					t.Fatal(err)
				}
			}
			old := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
			if err := os.Chtimes(g.h.retainPath("u"), old, old); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				_, err := g.h.Release(g.ctx, "u")
				var no *reconcile.NoCopyError
				if !errors.As(err, &no) || no.Runs || !no.First.Equal(old) || !strings.Contains(err.Error(), "is damaged") {
					t.Fatalf("%v, want the copy of %v", err, old)
				}
			}
		})
	}
}

// A plain stop of a unit that saves, and whose controller puts the missing file back at its end, notes nothing. Nor does one of
// a unit that never saved anything.
func TestAnEndWithItsFileIsNotNoted(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"before"}`, `{"gen":"last"}`)
	g.h.SaveRetain()
	os.Remove(filepath.Join(g.root(), retainFile))
	g.h.Stop("u")
	out, err := g.h.Release(g.ctx, "u")
	if err != nil {
		t.Fatal(err)
	}
	g.has(out, `{"gen":"last"}`)

	g = newReleaseRig(t, `{"gen":"before"}`, "")
	os.Remove(filepath.Join(g.root(), retainFile))
	g.h.Stop("u")
	if _, err := os.Lstat(g.h.releasedPath("u")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("there is a note: %v", err)
	}
	if out, err = g.h.Release(g.ctx, "u"); err != nil || out.Values != goahead.NoValues {
		t.Errorf("%+v %v", out, err)
	}
}

// The release is on the disk, and power is cut before the end of the run is: its folder is back, with a file that is cut off,
// or without one.
func TestAPowerCutAfterTheLastCopy(t *testing.T) {
	for name, left := range map[string]func(path string) error{
		"cut off":   func(p string) error { return os.WriteFile(p, []byte(`{"gen":`), 0o600) },
		"gone":      os.Remove,
		"as before": func(p string) error { return os.WriteFile(p, []byte(`{"gen":"before"}`), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			g := newReleaseRig(t, `{"gen":"before"}`, `{"gen":"last"}`)
			file := filepath.Join(g.root(), retainFile)
			at(t, "last copy", func() { panic("killed") })
			func() {
				defer func() { recover() }()
				g.h.Release(g.ctx, "u")
				t.Error("it wasn't killed")
			}()
			testHookStep = func(string) {}
			if err := errors.Join(left(file), os.Rename(g.h.lastPath("u"), g.h.recordPath("u"))); err != nil {
				t.Fatal(err)
			}
			h := &NautHost{Naut: g.h.Naut, StateDir: g.h.StateDir, Export: g.h.Export, Sup: NewSupervisor(nil), Ctx: g.ctx}
			h.SystemLocks = filepath.Join(t.TempDir(), "reef-s-")
			h.EndLeftovers(g.ctx)
			if out, err := h.Claim("u"); err != nil {
				t.Error("no claim before the next release:", err)
			} else {
				g.has(out, `{"gen":"last"}`)
			}
			out, err := h.Release(g.ctx, "u")
			if err != nil {
				t.Fatal(err)
			}
			g.has(out, `{"gen":"last"}`)
		})
	}
}

// The same after a plain stop, which has no copy but the saved file: the record says that it was copied.
func TestAPowerCutAfterAPlainStop(t *testing.T) {
	for name, file := range map[string]string{"cut off": `{"gen":`, "gone": "", "as before": `{"gen":"before"}`} {
		t.Run(name, func(t *testing.T) {
			g := newReleaseRig(t, `{"gen":"before"}`, `{"gen":"last"}`)
			root := g.root()
			g.h.Stop("u")
			if err := errors.Join(os.MkdirAll(root, 0o700), os.Rename(g.h.lastPath("u"), g.h.recordPath("u"))); err != nil {
				t.Fatal(err)
			}
			if file != "" {
				if err := os.WriteFile(filepath.Join(root, retainFile), []byte(file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			g.next()
			g.released(`{"gen":"last"}`)
			g.exports(0)
		})
	}
}

// next is the next serve on this state folder, before its first start.
func (g *releaseRig) next() {
	g.t.Helper()
	pool, err := testPool()
	if err != nil {
		g.t.Fatal(err)
	}
	g.h = &NautHost{Naut: g.h.Naut, StateDir: g.h.StateDir, Export: g.h.Export, Sup: NewSupervisor(pool), Ctx: g.ctx}
	g.t.Cleanup(g.h.Sup.StopAll)
	g.r = &reconcile.Reconciler{Host: g.h, Instance: "dev-1", HealthWait: 20 * time.Second}
	g.h.EndLeftovers(g.ctx)
}

func (g *releaseRig) released(values string) {
	g.t.Helper()
	out, err := g.h.Release(g.ctx, "u")
	if err != nil {
		g.t.Fatal(err)
	}
	g.has(out, values)
}

// refused: the unit is down, and there is no more than an older copy.
func (g *releaseRig) refused(words string) {
	g.t.Helper()
	var no *reconcile.NoCopyError
	if out, err := g.h.Release(g.ctx, "u"); !errors.As(err, &no) || no.Runs || no.First.IsZero() || !strings.Contains(err.Error(), words) {
		g.t.Fatalf("%+v %v, want %q", out, err, words)
	}
}

func (g *releaseRig) exports(n int) {
	g.t.Helper()
	if ents, err := os.ReadDir(filepath.Join(g.h.StateDir, "exports")); err != nil || len(ents) != n {
		g.t.Errorf("%d exports are left, want %d: %v", len(ents), n, err)
	}
}

// Killed at the end of a run, once its values are copied and before the record says so: they are copied again.
func TestAServeKilledBeforeTheRecordSaysSo(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"before"}`, `{"gen":"last"}`)
	at(t, "copied at its end", func() { panic("killed") })
	func() {
		defer func() { recover() }()
		g.h.Stop("u")
		t.Error("it wasn't killed")
	}()
	testHookStep = func(string) {}
	if r, err := readRecord(g.h.recordPath("u")); err != nil || r.Saved != "" {
		t.Fatalf("%+v %v", r, err)
	}
	g.next()
	g.released(`{"gen":"last"}`)
}

// The record of a run that ended under an older Reef doesn't say whether its values were copied. One more run does.
func TestARecordWithoutAWordIsNone(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"before"}`, "")
	g.h.Stop("u")
	r, err := readRecord(g.h.lastPath("u"))
	if err != nil || r.Saved != savedCopied {
		t.Fatalf("%+v %v", r, err)
	}
	for _, word := range []string{"", "a word of a newer Reef"} {
		r.Saved = word
		b, _ := json.Marshal(r)
		if err := os.WriteFile(g.h.lastPath("u"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		g.refused("nothing says")
	}
	if err := os.Remove(g.h.lastPath("u")); err != nil {
		t.Fatal(err)
	}
	g.refused("nothing says")
	g.start()
	g.h.Stop("u")
	g.released(`{"gen":"before"}`)
}

// The word is only for the run that the record names: another run's values may not be copied.
func TestTheRecordOfAnotherRunSaysNothing(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"before"}`, "")
	if err := g.h.noteSaved("u", "exports/another", savesSome); err == nil {
		t.Error("it was noted")
	}
	r, err := readRecord(g.h.recordPath("u"))
	if err != nil || r.Saved != "" {
		t.Fatalf("%+v %v", r, err)
	}
	if err := g.h.noteSaved("u", r.Export, savesSome); err != nil {
		t.Fatal(err)
	}
	if !g.h.wasCopied("u", r.Export) || g.h.wasCopied("u", "exports/another") {
		t.Error("the word isn't for the run that it names, and no other")
	}
}

// A start that fails before its controller runs leaves it as it was: the run before is still the last one.
func TestAStartThatNeverRanChangesNoAnswer(t *testing.T) {
	for name, fail := range map[string]func(g *releaseRig){
		"serve ends": func(g *releaseRig) {
			ctx, cancel := context.WithCancel(g.ctx)
			g.h.Ctx = ctx
			at(g.t, "recorded", cancel)
		},
		"no supervisor": func(g *releaseRig) { g.h.Sup = NewSupervisor(nil) },
	} {
		for what, lost := range map[string]bool{"copied": false, "lost": true} {
			t.Run(name+", "+what, func(t *testing.T) {
				g := newReleaseRig(t, `{"gen":"before"}`, "")
				g.h.SaveRetain()
				if lost {
					os.Remove(filepath.Join(g.root(), retainFile))
				}
				g.h.Stop("u")
				before, err := g.h.lastRecord("u")
				if err != nil {
					t.Fatal(err)
				}
				fail(g)
				if _, err := g.h.StartKeep(g.ctx, "u", "c1", false); err == nil {
					t.Fatal("it started")
				}
				testHookStep = func(string) {}
				g.next()
				if r, err := g.h.lastRecord("u"); err != nil || r != before {
					t.Errorf("%+v %v, and before %+v", r, err, before)
				}
				g.exports(0)
				if lost {
					g.refused("is gone")
				} else {
					g.released(`{"gen":"before"}`)
				}
			})
		}
	}

	// The record that is there isn't of the run before: its word is for an older one.
	g := newReleaseRig(t, `{"gen":"before"}`, "")
	g.h.Stop("u")
	at(t, "recorded", func() {
		if err := os.WriteFile(g.h.lastPath("u"), []byte(`{"export":"c0-9","saved":"copied"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	g.h.Sup = NewSupervisor(nil)
	if _, err := g.h.StartKeep(g.ctx, "u", "c1", false); err == nil {
		t.Fatal("it started")
	}
	g.next()
	g.refused("nothing says")
}

// A version that saves nothing has no values, also when it is down before it is released.
func TestAnEndedUnitThatSavesNothing(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"before"}`, "")
	g.h.SaveRetain()
	os.Remove(filepath.Join(g.root(), retainFile))
	g.h.mu.Lock()
	g.h.places["u"] = savesNot
	g.h.mu.Unlock()
	g.h.Stop("u")
	if _, err := os.Lstat(g.h.releasedPath("u")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("there is a note: %v", err)
	}
	g.released("")
}

// The last copy finds no room. The values are in the saved file, and the record says so; where that finds no room either, the
// run's folder stays.
func TestAReleaseWithoutRoomCanBeTriedAgain(t *testing.T) {
	for name, c := range map[string]struct {
		left int
		full func(path string) bool
	}{
		"for the copy": {0, func(p string) bool { return strings.HasSuffix(p, ".released") }},
		"for anything": {1, func(string) bool { return true }},
	} {
		t.Run(name, func(t *testing.T) {
			disk := false
			refuses(t, &disk, c.full)
			g := newReleaseRig(t, `{"gen":"before"}`, "")
			g.h.SaveRetain()
			at(t, "stopped", func() { disk = true })
			g.refused("no space left")
			g.exports(c.left)
			disk = false
			g.released(`{"gen":"before"}`)
		})
	}
}

// A system that moves no unit: a run whose file is gone leaves no folder, whatever can't be written.
func TestEndedRunsDoNotPileUp(t *testing.T) {
	for name, inTheWay := range map[string]func(h *NautHost) []string{
		"nothing":      func(h *NautHost) []string { return nil },
		"no note":      func(h *NautHost) []string { return []string{h.releasedPath("u")} },
		"nor the mark": func(h *NautHost) []string { return []string{h.releasedPath("u"), h.markPath("u")} },
	} {
		t.Run(name, func(t *testing.T) {
			g := newReleaseRig(t, `{"gen":"before"}`, "")
			g.h.SaveRetain()
			g.h.Stop("u")
			if err := os.Remove(g.h.retainPath("u")); err != nil {
				t.Fatal(err)
			}
			for _, p := range append(inTheWay(g.h), g.h.retainPath("u")) {
				if err := os.MkdirAll(filepath.Join(p, "x"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for range 3 {
				g.start()
				os.Remove(filepath.Join(g.root(), retainFile))
				g.h.Stop("u")
				g.exports(0)
			}
		})
	}
}

// Serve ends in the middle, and its Stop is quicker than the release once the controller has ended.
func TestAStopThatIsQuickerThanTheRelease(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"before"}`, `{"gen":"last"}`)
	at(t, "stopped", func() { g.h.Stop("u") })
	out, err := g.h.Release(g.ctx, "u")
	if err != nil {
		t.Fatal(err)
	}
	g.has(out, `{"gen":"last"}`)
}

// A copy whose salt isn't whole is made again.
func TestACopyWithoutItsSaltIsNone(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"before"}`, "")
	if _, err := g.h.Release(g.ctx, "u"); err != nil {
		t.Fatal(err)
	}
	run := g.h.nextAfter("u")
	c := g.h.readReleased("u", run)
	for _, n := range []int{0, saltLen - 1, saltLen + 1} {
		c.Salt = make([]byte, n)
		b, err := json.Marshal(c)
		if err != nil || os.WriteFile(g.h.releasedPath("u"), b, 0o600) != nil {
			t.Fatal(err)
		}
		if g.h.readReleased("u", run) != nil {
			t.Errorf("a salt of %d bytes is taken", n)
		}
	}
	out, err := g.h.Release(g.ctx, "u")
	if err != nil {
		t.Fatal(err)
	}
	g.has(out, `{"gen":"before"}`)
}

// Three runs in a row whose files can't be copied: the third one's takes the place of the second one's, whose values are
// nowhere else. A third whose file is damaged has nothing to keep, and leaves it.
func TestADamagedRunTakesNoKeptRunsPlace(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"before"}`, "")
	g.h.SaveRetain()
	link := func() (export string) {
		t.Helper()
		p := filepath.Join(g.root(), retainFile)
		export = filepath.Dir(filepath.Dir(filepath.Dir(p)))
		if err := errors.Join(os.Remove(p), os.Mkdir(p, 0o700)); err != nil {
			t.Fatal(err)
		}
		g.h.Stop("u")
		return export
	}
	first := link()
	g.start()
	second := link()
	g.start()
	g.put("last.json", `{"gen":`)
	third := filepath.Dir(filepath.Dir(g.root()))
	for range 2 {
		var no *reconcile.NoCopyError
		if _, err := g.h.Release(g.ctx, "u"); !errors.As(err, &no) || no.Runs || !strings.Contains(err.Error(), "is damaged") {
			t.Fatalf("%v", err)
		}
	}
	for _, e := range []string{first, second} {
		if _, err := os.Stat(e); err != nil || !g.h.wasKept("u", e) {
			t.Errorf("a kept run is gone: %v", err)
		}
	}
	if _, err := os.Stat(third); !errors.Is(err, fs.ErrNotExist) || g.h.wasKept("u", third) {
		t.Errorf("the damaged run is still there: %v", err)
	}
}

// What a release says of a controller that may still run is no word for a start.
func TestAReleaseBesideAStranger(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"before"}`, "")
	g.h.Stop("u")
	c := stranger(t, lastRun(t, g.h, "u", ""))
	_, err := g.h.Release(g.ctx, "u")
	var no *reconcile.NoCopyError
	if err == nil || errors.As(err, &no) {
		t.Fatalf("%v", err)
	}
	says(t, err.Error(), "may still run here", "without a restart", "kill ")
	if strings.Contains(err.Error(), "NOT started") || strings.Contains(err.Error(), "restart reef serve") {
		t.Errorf("%v", err)
	}
	end(t, c)
	if _, err := g.h.Release(g.ctx, "u"); err != nil {
		t.Error(err)
	}
}

// Which run was the last isn't known, so neither is whose values the saved file has.
func TestNoReleaseByARecordThatCannotBeRead(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"before"}`, "")
	if err := g.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	for _, rec := range []string{"{", "{}", `{"export":".."}`} {
		if err := os.WriteFile(g.h.lastPath("u"), []byte(rec), 0o600); err != nil {
			t.Fatal(err)
		}
		var no *reconcile.NoCopyError
		if out, err := g.r.Release(g.ctx, "u"); !errors.As(err, &no) || no.Runs || !strings.Contains(err.Error(), "record of its last run") {
			t.Fatalf("%s: %+v %v", rec, out, err)
		}
	}
}

// Serve ends: nothing is stopped for the release, and it is no failure.
func TestNoReleaseWhenServeEnds(t *testing.T) {
	g := newReleaseRig(t, `{"gen":"before"}`, "")
	over, end := context.WithCancel(context.Background())
	end()
	h := g.h
	was := h.Ctx
	h.Ctx = over
	_, err := g.r.Release(g.ctx, "u")
	h.Ctx = was
	if !errors.Is(err, contract.ErrCutOff) || !g.runs() {
		t.Errorf("%v, runs %v", err, g.runs())
	}
	if ua, _ := g.r.LastApply("u"); !ua.OK || ua.Action != contract.ActionStart {
		t.Errorf("%+v", ua)
	}
}

// With a real naut: what it saves at its end is in the copy, and a damaged file is written anew once a value changes.
func TestReleaseOfARealNaut(t *testing.T) {
	tree := probeTree(t, "  - { name: SP, role: setpoint, type: REAL, init: 1, retain: true }\n", "PROGRAM P\nEND_PROGRAM\n")
	g := newSavedRig(t, map[string]string{"c1": tree})
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK {
		t.Fatalf("%+v", ua)
	}
	g.write("SP", 7)
	root := g.h.roots["probe"]
	file := filepath.Join(root, retainFile)
	waitFor(t, "the first save", func() bool { b, _ := os.ReadFile(file); return strings.Contains(string(b), "7") })
	g.h.SaveRetain()
	if err := os.WriteFile(file, []byte(`{"tags":{"SP"`), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Second) // two of its saves
	_, err := g.r.Release(g.ctx, "probe")
	var no *reconcile.NoCopyError
	if !errors.As(err, &no) || !no.Runs {
		t.Fatalf("without a change: %v", err)
	}
	g.write("SP", 8)
	waitFor(t, "the next save", func() bool { b, _ := os.ReadFile(file); return strings.Contains(string(b), "8") })
	g.write("SP", 9) // and at once its end
	out, err := g.r.Release(g.ctx, "probe")
	if err != nil || !out.Clean {
		t.Fatalf("%+v %v", out, err)
	}
	c := g.h.readReleased("probe", g.h.nextAfter("probe"))
	if c == nil || !strings.Contains(strings.ReplaceAll(string(c.Values), " ", ""), `"SP":9`) {
		t.Errorf("%s", fmt.Sprint(c))
	}
}
