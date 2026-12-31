package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
)

// savedHost is a host with a stand-in naut whose version c2 is sick, and what a cuttle
// serve that died leaves behind.
type savedHost struct {
	t *testing.T
	h *NautHost
	r *reconcile.Reconciler
}

func newSavedHost(t *testing.T) *savedHost {
	h, _ := fakeHost(t)
	s := &savedHost{t: t}
	s.use(h)
	return s
}

func (s *savedHost) use(h *NautHost) {
	s.h = h
	s.r = &reconcile.Reconciler{Host: sickHost{h, map[string]bool{"c2": true}}, Instance: "dev-1", HealthWait: 700 * time.Millisecond}
}

// again is the next cuttle serve on the same state, after this one died: nothing was saved
// at its end, and its controller is gone or left over.
func (s *savedHost) again() {
	old := s.h
	old.Sup.StopAll()
	sup := NewSupervisor(old.Sup.Pool)
	s.t.Cleanup(sup.StopAll)
	s.use(&NautHost{Naut: old.Naut, StateDir: old.StateDir, Export: old.Export, Sup: sup, Ctx: old.Ctx})
}

func (s *savedHost) apply(commit, prev string, back map[string]string) contract.UnitApply {
	s.t.Helper()
	wait := s.r.HealthWait
	if commit != "c2" { // a healthy version may take its time
		s.r.HealthWait = 20 * time.Second
	}
	res, err := s.r.Apply(s.h.Ctx, contract.ApplyRequest{Commit: commit, Prev: prev, Back: back,
		Changed: map[string][]string{"u": {"nautilus.yaml"}}})
	s.r.HealthWait = wait
	if err != nil || len(res.Units) != 1 {
		s.t.Fatalf("apply %s: %+v %v", commit, res, err)
	}
	return res.Units[0]
}

// saves is the running controller saving its state.
func (s *savedHost) saves(b string) {
	s.t.Helper()
	s.h.mu.Lock()
	root := s.h.roots["u"]
	s.h.mu.Unlock()
	if root == "" {
		s.t.Error("nothing runs that could save")
		return
	}
	if err := os.WriteFile(filepath.Join(root, retainFile), []byte(b), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

// has is what the running controller started on.
func (s *savedHost) has() string {
	s.h.mu.Lock()
	root := s.h.roots["u"]
	s.h.mu.Unlock()
	b, _ := os.ReadFile(filepath.Join(root, retainFile))
	return string(b)
}

const (
	stateA = `{"tags":{"SP":71.5,"Pulses":9007199254740993}}`
	stateB = `{"tags":{"SP":62,"Pulses":9007199254740993}}`
)

// onStep runs f once, at the named step.
func onStep(t *testing.T, step string, f func()) {
	done := false
	testHookStep = func(s string) {
		if s == step && !done {
			done = true
			f()
		}
	}
	t.Cleanup(func() { testHookStep = func(string) {} })
}

// failedSaves makes the sick version save stateB while its health is waited for.
func (s *savedHost) failedSaves() { s.failedSavesThis(stateB) }

func (s *savedHost) failedSavesThis(b string) {
	saved := make(chan struct{})
	host, again := s.r.Host.(stopsAfter)
	if !again {
		host.sickHost = s.r.Host.(sickHost)
	}
	host.saved = saved
	s.r.Host = host
	onStep(s.t, "copied", func() {
		h := s.h
		go func() {
			defer close(saved)
			for range 10000 {
				if h.Running()["u"] == "c2" {
					s.saves(b)
					return
				}
				time.Sleep(2 * time.Millisecond)
			}
		}()
	})
}

// stopsAfter is a sickHost that stops c2 only once saved is closed, however slow the machine is.
type stopsAfter struct {
	sickHost
	saved chan struct{}
}

func (s stopsAfter) Stop(unit string) error {
	if s.Running()[unit] == "c2" {
		select {
		case <-s.saved:
		case <-time.After(30 * time.Second):
			return errors.New("c2 never saved (this test's fake)")
		}
	}
	return s.sickHost.Stop(unit)
}

func (s *savedHost) runsA() {
	s.t.Helper()
	if ua := s.apply("c1", "", nil); !ua.OK || ua.NoCopy {
		s.t.Fatalf("first apply: %+v", ua)
	}
	s.saves(stateA)
}

func (s *savedHost) kinds() string {
	var out []string
	for _, c := range s.h.copies("u") {
		out = append(out, fmt.Sprintf("%s>%s %s", c.from, c.to, c.kind))
	}
	return strings.Join(out, ", ")
}

func TestARollBackStartsOnTheCopy(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.failedSaves()
	ua := s.apply("c2", "c1", nil)
	if ua.OK || !ua.RolledBack || ua.Commit != "c1" || ua.Undone == nil || !ua.Undone.Back || ua.Undone.At.IsZero() {
		t.Fatalf("%+v", ua)
	}
	if got := s.has(); got != stateA {
		t.Fatalf("the old version started on %s", got)
	}
	if want := []contract.UndoneLine{{Kind: contract.UndoneRest, Names: []string{"SP"}}}; !reflect.DeepEqual(ua.Undone.Lines, want) {
		t.Fatalf("undone: %+v", ua.Undone.Lines)
	}
	// What the failed version left is kept too, and the file is the old version's again.
	cs := s.h.copies("u")
	last := cs[len(cs)-1]
	b, _ := os.ReadFile(filepath.Join(s.h.beforeDir("u"), last.name))
	if last.kind != kindFailed || last.to != "c1" || string(b) != stateB {
		t.Fatalf("%+v %s", last, b)
	}
	err := filepath.WalkDir(filepath.Join(s.h.StateDir, "retain"), func(p string, d fs.DirEntry, err error) error {
		fi, _ := d.Info()
		if want := map[bool]fs.FileMode{true: 0o700, false: 0o600}[d.IsDir()]; fi.Mode().Perm() != want {
			t.Errorf("%s is %v", p, fi.Mode())
		}
		if n := d.Name(); n == noteFile || n == trialFile || strings.HasSuffix(n, ".tmp") {
			t.Errorf("%s is left over", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Cuttle dies at a step of a failing apply. Whatever the next start does, what the old
// version had saved is there again once that version runs.
func TestACrashDuringAFailedApplyLosesNothing(t *testing.T) {
	type died struct{}
	for _, step := range []string{"copied", "noted", "set aside", "put back"} {
		for _, back := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, back known %v", step, back), func(t *testing.T) {
				s := newSavedHost(t)
				s.runsA()
				if step == "copied" {
					onStep(t, step, func() { panic(died{}) })
				} else {
					// The failed version saves, then the crash comes in the roll-back.
					n := 0
					testHookStep = func(at string) {
						if n++; n == 1 {
							h := s.h
							go func() {
								for h.Running()["u"] != "c2" {
									time.Sleep(2 * time.Millisecond)
								}
								s.saves(stateB)
							}()
						} else if at == step {
							testHookStep = func(string) {}
							panic(died{})
						}
					}
					t.Cleanup(func() { testHookStep = func(string) {} })
				}
				func() {
					defer func() {
						if r := recover(); r != (died{}) {
							t.Fatalf("it didn't die at %q: %v", step, r)
						}
					}()
					s.apply("c2", "c1", nil)
				}()
				testHookStep = func(string) {}
				s.again()
				if back {
					// The start tries c2 again and goes back.
					ua := s.apply("c2", "", map[string]string{"u": "c1"})
					if ua.OK || !ua.RolledBack || ua.Commit != "c1" {
						t.Fatalf("%+v", ua)
					}
				} else if ua := s.apply("c1", "", nil); !ua.OK {
					t.Fatalf("%+v", ua)
				}
				if got := s.has(); got != stateA {
					t.Fatalf("the old version started on %s (%s)", got, s.kinds())
				}
				if step != "copied" && !back { // what the failed version left is still the newest of its kind
					cs := s.h.copies("u")
					i := slices.IndexFunc(cs, func(c savedCopy) bool { return c.kind == kindFailed })
					if i < 0 {
						t.Fatalf("no copy of what the failed version left: %s", s.kinds())
					}
					if b, _ := os.ReadFile(filepath.Join(s.h.beforeDir("u"), cs[i].name)); string(b) != stateB {
						t.Fatalf("the copy of what the failed version left holds %s", b)
					}
				}
			})
		}
	}
}

// Cuttle is told to stop while the failed version runs, which has saved already. The copy goes
// back before Cuttle ends, so the next start's roll-back has the old version's values.
func TestAStopInTheHealthWaitLosesNothing(t *testing.T) {
	for _, back := range []bool{true, false} {
		t.Run(fmt.Sprintf("back known %v", back), func(t *testing.T) {
			s := newSavedHost(t)
			ctx := s.h.Ctx
			var stop func()
			s.h.Ctx, stop = context.WithCancel(ctx)
			s.runsA()
			h := s.h
			onStep(t, "copied", func() {
				go func() {
					for h.Running()["u"] != "c2" {
						time.Sleep(2 * time.Millisecond)
					}
					s.saves(stateB)
					stop()
				}()
			})
			s.r.HealthWait = 20 * time.Second
			at := time.Now()
			_, err := s.r.Apply(context.Background(), contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"u": {"nautilus.yaml"}}})
			if !errors.Is(err, contract.ErrCutOff) || time.Since(at) > 15*time.Second {
				t.Fatalf("%v after %v", err, time.Since(at))
			}
			h.StopAll()
			s.again()
			s.h.Ctx = ctx
			if back {
				if ua := s.apply("c2", "", map[string]string{"u": "c1"}); !ua.RolledBack || ua.Commit != "c1" {
					t.Fatalf("%+v", ua)
				}
			} else if ua := s.apply("c1", "", nil); !ua.OK {
				t.Fatalf("%+v", ua)
			}
			if got := s.has(); got != stateA {
				t.Fatalf("the old version started on %s (%s)", got, s.kinds())
			}
		})
	}
}

// Told to stop before an apply reads system.yaml: that fails then, and it is the stop's doing.
func TestAStopBeforeSystemIsReadCutsOff(t *testing.T) {
	s := newSavedHost(t)
	export := s.h.Export
	s.h.Export = func(ctx context.Context, c, dir string) error { // git runs under ctx
		if err := ctx.Err(); err != nil {
			return err
		}
		return export(ctx, c, dir)
	}
	var stop func()
	s.h.Ctx, stop = context.WithCancel(s.h.Ctx)
	s.runsA()
	stop()
	if _, err := s.r.Apply(context.Background(), contract.ApplyRequest{Commit: "c2", Prev: "c1"}); !errors.Is(err, contract.ErrCutOff) {
		t.Errorf("not cut off: %v", err)
	}
}

// Told to stop after the copy and before the controller starts: the version never ran, so the
// file isn't its own. With nothing to go back to in that apply (the unit was down), the next
// start still makes its copy, and the old version gets its values.
func TestAStopBeforeTheControllerStartsLeavesNoMark(t *testing.T) {
	for _, down := range []bool{true, false} {
		t.Run(fmt.Sprintf("down before %v", down), func(t *testing.T) {
			s := newSavedHost(t)
			ctx := s.h.Ctx
			var stop func()
			s.h.Ctx, stop = context.WithCancel(ctx)
			s.runsA()
			if down {
				if err := s.h.Stop("u"); err != nil {
					t.Fatal(err)
				}
			}
			onStep(t, "copied", stop)
			_, err := s.r.Apply(context.Background(), contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"u": {"nautilus.yaml"}}})
			if !errors.Is(err, contract.ErrCutOff) {
				t.Fatal(err)
			}
			if r := s.h.Running(); len(r) != 0 {
				t.Errorf("it says that %v runs", r)
			}
			s.h.StopAll()
			if w := wrote(s.h.copies("u")); w == "c2" {
				t.Errorf("c2 never ran, and the file is said to be its own (%s)", s.kinds())
			}
			s.again()
			s.h.Ctx = ctx
			s.failedSaves()
			if ua := s.apply("c2", "", map[string]string{"u": "c1"}); !ua.RolledBack || ua.Commit != "c1" {
				t.Fatalf("%+v", ua)
			}
			if got := s.has(); got != stateA {
				t.Errorf("the old version started on %s (%s)", got, s.kinds())
			}
		})
	}
}

// Cuttle dies while the failed version runs, which has saved already. The next start of that
// version makes no copy. Its roll-back starts on the one from before the first try if that was
// a moment ago; else, or if the clock can't say, on what the failed version left. People get the
// list either way.
func TestWhatARollBackStartsOnAfterADeath(t *testing.T) {
	for name, tc := range map[string]struct {
		age   time.Duration
		noted func(s *savedHost) // what else is among the copies
		back  bool
	}{
		"at once":                    {0, nil, true},
		"9 minutes":                  {9 * time.Minute, nil, true},
		"11 minutes":                 {11 * time.Minute, nil, false},
		"the clock went back":        {-time.Minute, nil, false},
		"no copy at that try":        {0, func(s *savedHost) { s.keep("c1", "c2", kindNoCopy) }, false},
		"another version in between": {0, func(s *savedHost) { s.keep("c2", "c3", kindStart); s.keep("c3", "c2", kindNotRun) }, true}, // it never ran, and c2 had no result
		"9 minutes, and died once more": {9 * time.Minute, func(s *savedHost) {
			s.dies()
			s.again()
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			s.dies()
			cs := s.h.copies("u")
			at := time.Now().Add(-tc.age)
			if err := os.Chtimes(filepath.Join(s.h.beforeDir("u"), cs[len(cs)-1].name), at, at); err != nil {
				t.Fatal(err)
			}
			s.again()
			if tc.noted != nil {
				tc.noted(s)
			}
			ua := s.apply("c2", "", map[string]string{"u": "c1"})
			if ua.OK || !ua.RolledBack || ua.Commit != "c1" || ua.Undone == nil || ua.Undone.Back != tc.back {
				t.Fatalf("%+v (%s)", ua, s.kinds())
			}
			// The list goes by the newest copy, here one that holds nothing.
			lines := []contract.UndoneLine{{Kind: contract.UndoneRest, Names: []string{"SP"}}}
			if name != "another version in between" && !reflect.DeepEqual(ua.Undone.Lines, lines) {
				t.Errorf("differs: %+v", ua.Undone.Lines)
			}
			want := stateB
			if tc.back {
				want = stateA
			}
			if got := s.has(); got != want {
				t.Errorf("started on %s (%s)", got, s.kinds())
			}
			cs = s.h.copies("u")
			if last := cs[len(cs)-1]; last.kind != kindFailed || last.to != "c1" {
				t.Errorf("the failed version's file counts as a good one: %s", s.kinds())
			}
		})
	}
}

// A start's list is lost when Cuttle dies again before the result is saved. The next start's
// has it too: what people typed on the failed version is undone, and that must be said.
func TestTheListOfALostResultComesBack(t *testing.T) {
	const (
		before = `{"tags":{"SP":71.5,"Typed":1}}`
		typed  = `{"tags":{"SP":62,"Typed":5}}`
		failed = `{"tags":{"SP":62,"Typed":1}}` // what c2 makes of the copy by itself
	)
	back := map[string]string{"u": "c1"}
	putBack := func(s *savedHost) { s.apply("c2", "", back) }
	for name, tc := range map[string]struct {
		first func(s *savedHost)
		again bool // Cuttle died after that
		age   time.Duration
		names string
	}{
		"dead before the result was saved": {putBack, true, 0, "SP Typed"},
		"dead at the note": {func(s *savedHost) {
			defer func() { recover() }()
			onStep(s.t, "noted", func() { panic("died") })
			putBack(s)
		}, true, 0, "SP Typed"},
		"the same Cuttle, which gave the list": {putBack, false, 0, "SP"},
		"11 minutes later":                     {putBack, true, 11 * time.Minute, "SP"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			s.saves(before)
			s.dies()
			s.leftover(typed)
			s.again()
			tc.first(s)
			if tc.age > 0 {
				for _, c := range s.h.copies("u") {
					os.Chtimes(filepath.Join(s.h.beforeDir("u"), c.name), time.Now(), time.Now().Add(-tc.age))
				}
			}
			prev := "c1"
			if tc.again {
				s.again()
				prev = ""
			}
			s.waitSaves(failed)
			ua := s.apply("c2", prev, map[string]string{"u": "c1"})
			if ua.Undone == nil || !ua.Undone.Back || s.has() != before {
				t.Fatalf("%+v, runs on %s (%s)", ua, s.has(), s.kinds())
			}
			if l := ua.Undone.Lines; len(l) != 1 || strings.Join(l[0].Names, " ") != tc.names {
				t.Errorf("the list: %+v, want %s (%s)", l, tc.names, s.kinds())
			}
			kept := false
			for _, c := range s.h.copies("u") {
				b, _ := os.ReadFile(filepath.Join(s.h.beforeDir("u"), c.name))
				kept = kept || string(b) == typed
			}
			if !kept {
				t.Errorf("what was typed is in no copy: %s", s.kinds())
			}
		})
	}
}

// leftover is what people typed on the failed version while Cuttle was dead.
func (s *savedHost) leftover(b string) {
	if err := os.WriteFile(s.h.retainPath("u"), []byte(b), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

// A state folder that was copied without its files' times makes no old copy new, and neither
// does one of a Cuttle that wrote no time into the name.
func TestAnOldCopyIsNotMadeNew(t *testing.T) {
	for name, stamp := range map[string]string{"3 days old": fmt.Sprintf("-%d", time.Now().Add(-72*time.Hour).Unix()), "no time": ""} {
		t.Run(name, func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			s.dies()
			cs := s.h.copies("u")
			c := cs[len(cs)-1]
			old := filepath.Join(s.h.beforeDir("u"), c.name)
			if err := os.Rename(old, filepath.Join(s.h.beforeDir("u"), fmt.Sprintf("%06d%s.c1.c2.start.json", c.n, stamp))); err != nil {
				t.Fatal(err)
			}
			s.again()
			if ua := s.apply("c2", "", map[string]string{"u": "c1"}); ua.Undone == nil || ua.Undone.Back || s.has() != stateB {
				t.Fatalf("%+v, runs on %s", ua, s.has())
			}
		})
	}
}

// A try that no copy could be made for, not even the mark that says so, has none: the newest
// one is from before the old version's own start.
func TestNoCopyAndNoMarkPutNothingBack(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(s.h.retainPath("u"), []byte(stateB), 0o600)
	if u, _, err := s.h.StartBack(s.h.Ctx, "u", "c9", reconcile.Kept{None: true}); err != nil || u != nil && u.Back || s.has() != stateB {
		t.Fatalf("%+v %v, runs on %s", u, err, s.has())
	}
}

// dies ends Cuttle in the health wait of c2, which has saved stateB.
func (s *savedHost) dies() {
	h := s.h
	prev := h.Running()["u"]
	var back map[string]string
	if prev == "" {
		back = map[string]string{"u": "c1"}
	}
	func() {
		defer func() { recover() }()
		onStep(s.t, "noted", func() { panic("died") })
		go func() {
			for h.Running()["u"] != "c2" {
				time.Sleep(2 * time.Millisecond)
			}
			s.saves(stateB)
		}()
		s.apply("c2", prev, back)
	}()
	os.Remove(filepath.Join(h.beforeDir("u"), noteFile)) // it died before the note
}

// keep adds a copy's name, as a start that ended there left it.
func (s *savedHost) keep(from, to, kind string) {
	s.t.Helper()
	cs := s.h.copies("u")
	name := fmt.Sprintf("%06d.%s.%s.%s.json", cs[len(cs)-1].n+1, from, to, kind)
	if err := os.WriteFile(filepath.Join(s.h.beforeDir("u"), name), nil, 0o600); err != nil {
		s.t.Fatal(err)
	}
}

// The copy that a list is made from: the start's own, or the newest from before a start,
// however many of other kinds came after it. A start that touched nothing has none.
func TestWhichCopyAListIsMadeFrom(t *testing.T) {
	h := &NautHost{StateDir: t.TempDir(), Sup: NewSupervisor(nil)}
	os.MkdirAll(filepath.Dir(h.retainPath("u")), 0o700)
	os.WriteFile(h.retainPath("u"), []byte(stateA), 0o600)
	first, _ := h.keepBefore("u", "c1", kindStart, false)
	second, _ := h.keepBefore("u", "c2", kindStart, false)
	h.keepBefore("u", "c1", kindFailed, false)
	on := true
	full(t, &on)
	if k, err := h.keepBefore("u", "c2", kindStart, false); err != nil || !k.None {
		t.Fatalf("%+v %v", k, err)
	}
	for k, want := range map[reconcile.Kept]string{first: first.Copy, {Own: true}: second.Copy, {None: true}: second.Copy, {}: ""} {
		got := ""
		if c := h.copyFor("u", k); c != nil {
			got = c.name
		}
		if got != want {
			t.Errorf("%+v: %q, want %q", k, got, want)
		}
	}
}

// The first copy that a roll-back started on since the last apply that was OK stays, through
// any number of tries.
func TestTheFirstCopyPutBackIsPinned(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	var first string
	for i := range 2 {
		if ua := s.apply("c2", "c1", nil); !ua.RolledBack {
			t.Fatalf("%+v", ua)
		}
		pin := s.h.named("u", pinFile)
		if i == 0 {
			first = pin
		}
		if pin == "" || pin != first {
			t.Fatalf("try %d: pinned %q, first %q", i+1, pin, first)
		}
	}
	if ua := s.apply("c3", "c1", nil); !ua.OK || s.h.named("u", pinFile) != "" {
		t.Fatalf("after an apply that was OK: %+v, pinned %q", ua, s.h.named("u", pinFile))
	}
}

var errFull error = syscall.ENOSPC

// full lets no write through that takes room, from now on.
func full(t *testing.T, on *bool) {
	testHookWrite = func(path string) error {
		if *on && !strings.HasSuffix(path, "."+kindNoCopy+".json") && !strings.HasSuffix(path, "."+kindNotRun+".json") &&
			!strings.HasSuffix(path, ".run.json") && // a start still writes its small record
			filepath.Base(path) != retainFile { // and, here, the file of its own run
			return fmt.Errorf("%s: %w", path, errFull)
		}
		return nil
	}
	t.Cleanup(func() { testHookWrite = func(string) error { return nil } })
}

func TestNoRoomForACopy(t *testing.T) {
	t.Run("something runs: the change is refused and the unit isn't touched", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsA()
		port, on := s.h.Port("u"), true
		full(t, &on)
		ua := s.apply("c3", "c1", nil)
		if ua.OK || !ua.RolledBack || !ua.Untouched || ua.Commit != "c1" || !strings.Contains(ua.Error, "not stopped") ||
			!strings.Contains(ua.Error, "Make room") || strings.Contains(ua.Error, s.h.StateDir) {
			t.Fatalf("%+v", ua)
		}
		if s.h.Port("u") != port || s.h.Running()["u"] != "c1" {
			t.Fatal("the unit was touched")
		}
		on = false
		if ua := s.apply("c3", "c1", nil); !ua.OK || s.has() != stateA {
			t.Fatalf("with room again: %+v, %s", ua, s.has())
		}
	})
	t.Run("the disk fills up after the stop: the copy from just before it counts", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsA()
		on := false
		full(t, &on)
		inner := s.h.Export
		s.h.Export = func(ctx context.Context, commit, dir string) error {
			on = s.h.Running()["u"] == "" && commit == "c2" // the export of the change comes after the stop
			return inner(ctx, commit, dir)
		}
		onStep(t, "copied", func() { on = false; s.waitSaves(stateB) })
		ua := s.apply("c2", "c1", nil)
		if ua.OK || ua.NoCopy || !ua.RolledBack || ua.Undone == nil || !ua.Undone.Back || s.has() != stateA {
			t.Fatalf("%+v, on %s", ua, s.has())
		}
	})
	t.Run("nothing runs and nothing to go back to: it starts and says so", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsA()
		s.h.StopAll()
		s.again()
		on := true
		full(t, &on)
		ua := s.apply("c3", "", nil)
		if !ua.OK || !ua.NoCopy || s.has() != stateA || !strings.HasSuffix(s.kinds(), "c1>c3 "+kindNoCopy) {
			t.Fatalf("%+v, on %s: %s", ua, s.has(), s.kinds())
		}
		// The file is c3's from here on: it doesn't pass for c1's once there is room.
		on = false
		s.saves(stateB)
		s.h.StopAll()
		s.again()
		if ua := s.apply("c3", "", nil); !ua.OK || ua.NoCopy || !strings.HasSuffix(s.kinds(), "c1>c3 "+kindNoCopy) {
			t.Fatalf("again: %+v, %s", ua, s.kinds())
		}
	})
	t.Run("nothing runs, with something to go back to: that starts", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsA()
		s.h.StopAll()
		s.again()
		on := true
		full(t, &on)
		ua := s.apply("c3", "", map[string]string{"u": "c1"})
		if ua.OK || !ua.RolledBack || ua.NoCopy || ua.Commit != "c1" || ua.Undone != nil || s.has() != stateA {
			t.Fatalf("%+v, on %s", ua, s.has())
		}
	})
}

// A start that fails after its copy was made, or couldn't be, leaves the file with the version
// that wrote it: the next start makes its copy.
func TestAStartThatFailsLeavesTheMark(t *testing.T) {
	for _, noRoom := range []bool{false, true} {
		t.Run(fmt.Sprintf("no room %v", noRoom), func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			s.h.StopAll()
			s.again()
			on := noRoom
			full(t, &on)
			pool := s.h.Sup.Pool
			onStep(t, "copied", func() { s.h.Sup.Pool = nil }) // no process can start
			ua := s.apply("c3", "", nil)
			if ua.OK || ua.NoCopy || s.h.Running()["u"] != "" || wrote(s.h.copies("u")) != "c1" {
				t.Fatalf("%+v, %s", ua, s.kinds())
			}
			s.h.Sup.Pool, on = pool, false
			before := len(s.h.copies("u"))
			ua = s.apply("c3", "", nil)
			cs := s.h.copies("u")
			last := cs[len(cs)-1]
			b, _ := os.ReadFile(filepath.Join(s.h.beforeDir("u"), last.name))
			if !ua.OK || ua.NoCopy || last.kind != kindStart || last.from != "c1" || last.to != "c3" || string(b) != stateA || before == 0 {
				t.Fatalf("%+v, %s holds %s", ua, s.kinds(), b)
			}
		})
	}
}

// The roll-back of a start that failed has nothing to put back: no version wrote the file.
func TestTheRollBackOfAStartThatFailedPutsNothingBack(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.StopAll()
	s.again()
	pool := s.h.Sup.Pool
	testHookStep = func(step string) {
		switch step {
		case "copied":
			if s.h.Sup.Pool != nil && wrote(s.h.copies("u")) == "c3" {
				s.h.Sup.Pool = nil // c3's process can't start
			}
		case "noted":
			s.h.Sup.Pool = pool
		}
	}
	t.Cleanup(func() { testHookStep = func(string) {} })
	ua := s.apply("c3", "", map[string]string{"u": "c1"})
	if ua.OK || !ua.RolledBack || ua.Commit != "c1" || ua.Undone != nil || s.has() != stateA {
		t.Fatalf("%+v, on %s", ua, s.has())
	}
	if pin, k := s.h.named("u", pinFile), s.kinds(); pin != "" || strings.Contains(k, kindFailed) || !strings.HasSuffix(k, "c3>c1 "+kindNotRun) {
		t.Fatalf("pinned %q, %s", pin, k)
	}
}

// A stop that fails is followed by no start: the copy from before it isn't for a later one.
func TestAStopThatFailsDropsTheTrialCopy(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	if err := s.h.TryKeep("u"); err != nil || !s.h.trials["u"] {
		t.Fatal(err)
	}
	dir := filepath.Join(s.h.StateDir, "exports")
	os.Chmod(dir, 0o500) // the run's export can't be removed
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	err := s.h.Stop("u")
	if os.Getuid() == 0 && err == nil {
		t.Skip("root may remove it all the same")
	}
	if err == nil || s.h.trials["u"] || strings.Contains(err.Error(), s.h.StateDir) {
		t.Fatalf("%v, still there: %v", err, s.h.trials["u"])
	}
}

// An error text goes onto main: it names the file and not where the state folder is.
func TestTheErrorNamesTheFileOnly(t *testing.T) {
	h := &NautHost{StateDir: t.TempDir(), Sup: NewSupervisor(nil)}
	os.MkdirAll(filepath.Dir(h.retainPath("u")), 0o700)
	os.Mkdir(h.retainPath("u"), 0o700) // nothing that can be copied
	err := h.TryKeep("u")
	if err == nil || errors.Is(err, reconcile.ErrNoRoom) || strings.Contains(err.Error(), h.StateDir) || !strings.Contains(err.Error(), "retain/u.json is not a regular file") {
		t.Fatal(err)
	}
}

func (s *savedHost) waitSaves(b string) {
	h := s.h
	go func() {
		for h.Running()["u"] != "c2" {
			time.Sleep(2 * time.Millisecond)
		}
		s.saves(b)
	}()
}

// A unit that is sick isn't kept on its version because there is no room.
func TestASickUnitIsReplacedWithoutACopy(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.Relabel("u", "c2") // from here on Health says that it is sick
	on := true
	full(t, &on)
	if ua := s.apply("c3", "c2", nil); ua.OK || !ua.Untouched || s.h.Running()["u"] != "c2" {
		t.Fatalf("no room to start anything: %+v", ua)
	}
	testHookWrite = func(path string) error {
		if strings.Contains(path, ".before/") && !strings.HasSuffix(path, "."+kindNoCopy+".json") {
			return fs.ErrPermission
		}
		return nil
	}
	if ua := s.apply("c3", "c2", nil); !ua.OK || !ua.NoCopy || ua.Commit != "c3" {
		t.Fatalf("%+v", ua)
	}
}

// A unit that saves nothing: no copy is missing, and what a failed version saved goes away.
func TestNoSavedFileIsNotAFailedCopy(t *testing.T) {
	h := &NautHost{StateDir: t.TempDir(), Sup: NewSupervisor(nil)}
	k, err := h.keepBefore("u", "c1", kindStart, true)
	if err != nil || k.Copy == "" || k.None {
		t.Fatalf("%+v %v", k, err)
	}
	os.WriteFile(h.retainPath("u"), []byte(stateB), 0o600)
	os.WriteFile(filepath.Join(h.beforeDir("u"), noteFile), []byte(k.Copy), 0o600)
	if back, err := h.finishRestore("u"); !back || err != nil {
		t.Fatal("not put back")
	}
	if _, err := os.Stat(h.retainPath("u")); !os.IsNotExist(err) {
		t.Fatalf("the failed version's file is still there: %v", err)
	}
}

// The timer read which folder the unit runs in, and then the unit stopped and its copy came
// back: the ended run's file must not go over it.
func TestTheTimerLeavesAnEndedRunAlone(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	if b, _ := os.ReadFile(s.h.retainPath("u")); string(b) != stateA {
		t.Fatalf("the timer saved %s", b)
	}
	old := t.TempDir()
	os.WriteFile(filepath.Join(old, retainFile), []byte(stateB), 0o600)
	s.h.saveRunning("u", old)
	if b, _ := os.ReadFile(s.h.retainPath("u")); string(b) != stateA {
		t.Fatalf("an ended run's file was saved: %s", b)
	}
}

func TestWhichCopiesStay(t *testing.T) {
	h := &NautHost{StateDir: t.TempDir(), Sup: NewSupervisor(nil)}
	os.MkdirAll(filepath.Dir(h.retainPath("u")), 0o700)
	put := func(b string) { os.WriteFile(h.retainPath("u"), []byte(b), 0o600) }
	put(`{"good":1}`)
	good, err := h.keepBefore("u", "bad", kindStart, false)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(h.beforeDir("u"), pinFile), []byte(good.Copy), 0o600)
	for i := range 9 {
		put(fmt.Sprintf(`{"n":%d}`, i))
		h.keepBefore("u", "ok", kindFailed, false)
		h.keepBefore("u", "bad", kindStart, false)
	}
	count := func() (starts, failed int, pinned bool) {
		for _, c := range h.copies("u") {
			switch {
			case c.name == good.Copy:
				pinned = true
			case c.kind == kindStart:
				starts++
			case c.kind == kindFailed:
				failed++
			}
		}
		return
	}
	// Of what failed versions left: the first since the pin, and the newest ones.
	if s, f, p := count(); s != keepCopies || f != 1+keepCopies || !p || h.copies("u")[1].kind != kindFailed {
		t.Fatalf("%d from before a start, %d of a failed version, the pinned one: %v", s, f, p)
	}
	h.Well("u")
	h.keepBefore("u", "next", kindStart, false)
	if s, _, p := count(); s != keepCopies || p {
		t.Fatalf("after an apply that was OK: %d, the pinned one: %v", s, p)
	}
	// The same commit again: the file is its own, so there is nothing to copy.
	if k, err := h.keepBefore("u", "next", kindStart, true); err != nil || !k.Own || k.Copy != "" {
		t.Fatalf("%+v %v", k, err)
	}
}

func TestUndone(t *testing.T) {
	now := time.UnixMilli(1_000_000)
	const before = `{"tags":{"SP":71.5,"Gone":1,"Big":9007199254740993,"Tbl":[7, 8],"Count":1,"Same":2,"Spaced":[1, 2]},
		"members":{"Pump":{"Limits.Hi":{"type":"REAL","value":1}}},"locals":{"main":{"Total":5}},
		"paramEdits":{"Same":{"by":"kim","atMs":5}},
		"alarms":{"A1":{"shelfUntilMs":2000000,"shelfBy":"kim"},"A2":{"shelfUntilMs":10},"A3":{"oosUntilMs":2000000},"A4":{"acked":true},"A8":{"acked":true,"occurrence":"o1"}},
		"substitutes":{"entries":[{"id":1,"name":"PT-1","value":4,"untilMs":2000000},{"id":2,"name":"PT-2","value":4,"untilMs":2000000,"deadlineMs":900000}]},
		"push":{"rows":[{"id":"p1","principal":"kim"}]}}`
	const after = `{"tags":{"SP":62,"Big":9007199254740992,"Tbl":[7,9],"Count":2,"Same":2,"Spaced":[1,2],"New":1},
		"members":{"Pump":{"Limits.Hi":{"type":"REAL","value":3}}},"locals":{"main":{"Total":6}},"io":{"x":1},"programs":{"main":"PROGRAM"},
		"paramEdits":{"SP":{"by":"kim","atMs":9},"Same":{"by":"kim","atMs":5}},
		"alarms":{"A4":{"acked":true},"A5":{"acked":true},"A6":{"shelfUntilMs":2000000},"A7":{"oosUntilMs":2000000},"A8":{"acked":true,"occurrence":"o2"}},
		"substitutes":{"entries":[{"id":3,"name":"PT-3","value":4,"untilMs":2000000}]},
		"push":{"rows":[{"id":"p2","principal":"lee"},{"id":"p3","principal":"lee"}]}}`
	u := undone([]byte(before), []byte(after), now)
	n := func(s ...string) []string { return s }
	want := []contract.UndoneLine{
		{Kind: contract.UndoneSubstituteEnded, Names: n("PT-1")},
		{Kind: contract.UndoneSubstituteStarted, Names: n("PT-3")},
		{Kind: contract.UndoneUnshelved, Names: n("A1")},
		{Kind: contract.UndoneShelved, Names: n("A6")},
		{Kind: contract.UndoneInService, Names: n("A3")},
		{Kind: contract.UndoneOutOfService, Names: n("A7")},
		{Kind: contract.UndoneAcked, Names: n("A5", "A8")},
		{Kind: contract.UndonePhoneRemoved, More: 1},
		{Kind: contract.UndonePhoneAdded, More: 2},
		{Kind: contract.UndoneTyped, Names: n("SP")},
		{Kind: contract.UndoneIO},
		{Kind: contract.UndoneProgram, Names: n("main")},
		{Kind: contract.UndoneEither, Names: n("Pump.Limits.Hi", "Tbl")},
		{Kind: contract.UndoneRest, Names: n("Big", "Count", "Gone", "main.Total")},
	}
	if !reflect.DeepEqual(u.Lines, want) {
		t.Fatalf("got  %+v\nwant %+v", u.Lines, want)
	}
	b, _ := json.Marshal(u)
	for _, v := range []string{"71.5", "62", "kim", "lee", "PROGRAM"} {
		if strings.Contains(string(b), v) {
			t.Errorf("the list gives %q away: %s", v, b)
		}
	}
	if u := undone([]byte(before), []byte(before), now); u != nil {
		t.Errorf("no difference: %+v", u)
	}
	const edited = `{"io":{"x":1},"programs":{"main":"PROGRAM"}}`
	for _, tc := range []struct {
		before, after string
		want          []contract.UndoneLine
	}{
		{edited, `{"io":null}`, []contract.UndoneLine{{Kind: contract.UndoneIOBack}, {Kind: contract.UndoneProgramBack, Names: n("main")}}},
		{`{}`, edited, []contract.UndoneLine{{Kind: contract.UndoneIO}, {Kind: contract.UndoneProgram, Names: n("main")}}},
		{edited, `{"io":{"x":2},"programs":{"main":"PROGRAM"}}`, []contract.UndoneLine{{Kind: contract.UndoneIOBack}, {Kind: contract.UndoneIO}}},
		{`{"tags":{"A":1}}`, `{"tags":{"A":1},"paramCommitted":{"A":2}}`, []contract.UndoneLine{{Kind: contract.UndoneOther}}},
		{`{"tags":{"A":1}}`, `{"tags":{"A":2},"paramCommitted":{"A":2}}`, []contract.UndoneLine{{Kind: contract.UndoneRest, Names: n("A")}}},
	} {
		if u := undone([]byte(tc.before), []byte(tc.after), now); u == nil || !reflect.DeepEqual(u.Lines, tc.want) {
			t.Errorf("%s then %s: %+v", tc.before, tc.after, u)
		}
	}
	if u := undone(nil, nil, now); u != nil {
		t.Errorf("nothing saved: %+v", u)
	}
	if u := undone([]byte(before), []byte(`{"tags":{"SP":71.5`), now); u == nil || u.Lines[0].Kind != contract.UndoneUnknown {
		t.Errorf("a damaged file: %+v", u)
	}
	many := map[string]any{}
	for i := range 100 {
		many[fmt.Sprintf("T%02d%s", i, strings.Repeat("x", 200))] = 1
	}
	b, _ = json.Marshal(map[string]any{"tags": many})
	l := undone(b, nil, now).Lines[0]
	if len(l.Names) != maxUndone || l.More != 100-maxUndone || len([]rune(l.Names[0])) != maxUndoneName+1 {
		t.Errorf("not cut: %d names, %d more", len(l.Names), l.More)
	}
}

// A version that failed is tried again as a new commit with the same files. That start is like any other of a new
// version: on the values that the unit has now, and none of what the failed try left.
func TestTheSameFilesInANewCommitStartOnTheValuesOfNow(t *testing.T) {
	for _, well := range []bool{true, false} {
		s := newSavedHost(t)
		s.runsA()
		s.failedSaves()
		if ua := s.apply("c2", "c1", nil); ua.OK || !ua.RolledBack || s.has() != stateA {
			t.Fatalf("the first try: %+v, on %s", ua, s.has())
		}
		now := strings.Replace(stateA, "71.5", "73", 1)
		s.saves(now)
		if !well {
			s.r.Host = sickHost{s.h, map[string]bool{"c2": true, "c3": true}}
			s.r.HealthWait = 700 * time.Millisecond
			res, err := s.r.Apply(s.h.Ctx, contract.ApplyRequest{Commit: "c3"})
			if err != nil || len(res.Units) != 1 {
				t.Fatalf("%+v %v", res, err)
			}
			if ua := res.Units[0]; ua.OK || !ua.RolledBack || ua.Commit != "c1" || s.has() != now {
				t.Errorf("another failure: %+v, on %s", ua, s.has())
			}
			continue
		}
		ua := s.apply("c3", "", nil)
		if !ua.OK || ua.Commit != "c3" || ua.NoCopy || ua.NotBack || ua.Undone != nil || s.has() != now {
			t.Errorf("the second try: %+v, on %s", ua, s.has())
		}
		// What it says of the values is what the first try of a version says, whatever this naut can tell.
		first := newSavedHost(t)
		first.runsA()
		first.saves(now)
		lines := func(ua contract.UnitApply) string {
			var all []any
			for _, l := range []*contract.Lost{ua.Lost, ua.Stays} {
				if l != nil {
					all = append(all, l.Lines)
				}
			}
			b, _ := json.Marshal(all)
			return string(b)
		}
		if got, want := lines(ua), lines(first.apply("c3", "", nil)); got != want {
			t.Errorf("the second try says %s, a first one %s", got, want)
		}
	}
}
