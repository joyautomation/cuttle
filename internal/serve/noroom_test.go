package serve

// A put-back that the disk doesn't let through: no room for the old values, or their copy can't be read.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
)

// refuses has the disk take no write of these from now on, while on.
func refuses(t *testing.T, on *bool, which func(path string) bool) {
	testHookWrite = func(path string) error {
		if *on && which(path) {
			return fmt.Errorf("%s: %w", path, errFull)
		}
		return nil
	}
	t.Cleanup(func() { testHookWrite = func(string) error { return nil } })
}

// alsoOnStep runs f at each such step, beside what is there for the steps already.
func alsoOnStep(t *testing.T, step string, f func()) {
	was := testHookStep
	testHookStep = func(s string) {
		if was(s); s == step {
			f()
		}
	}
	t.Cleanup(func() { testHookStep = func(string) {} })
}

// killedWhole is killedBack without the damage.
func (s *savedHost) killedWhole(at, prev string) {
	s.t.Helper()
	s.failedSaves()
	alsoOnStep(s.t, at, func() { panic("died") })
	func() {
		defer func() {
			if recover() == nil {
				s.t.Fatal("it didn't die")
			}
		}()
		s.apply("c2", prev, nil)
	}()
	testHookStep = func(string) {}
	s.again()
}

// The old values can't be written back over what c2 left, whether that got into a copy or only its mark, or
// not even that. The file is c2's then, and not the old version's.
func TestNoRoomInTheMiddleOfAPutBack(t *testing.T) {
	for name, c := range map[string]struct {
		kinds []string // that aren't written
		marks string   // what the give-back leaves
	}{
		"the copy fits":      {nil, "c1>c2 start, c2>c1 failed, c1>c2 notrun"},
		"only its mark fits": {[]string{kindFailed}, "c1>c2 start, c2>c1 nocopy, c1>c2 notrun"},
		"not even its mark":  {[]string{kindFailed, kindNoCopy}, "c1>c2 start"},
		"the copy fits, and not that it says nothing":      {[]string{kindNotRun}, "c1>c2 start"},
		"only its mark fits, and not that it says nothing": {[]string{kindFailed, kindNotRun}, "c1>c2 start"},
	} {
		setUp := func(t *testing.T, s *savedHost) (on *bool) {
			on = new(bool)
			s.failedSaves()
			alsoOnStep(t, "noted", func() { *on = true })
			alsoOnStep(t, "put back", func() { *on = false })
			refuses(t, on, func(path string) bool {
				for _, k := range c.kinds {
					if strings.HasSuffix(path, "."+k+".json") {
						return true
					}
				}
				return path == s.h.retainPath("u")
			})
			return on
		}
		t.Run("a unit made again, "+name, func(t *testing.T) {
			s := newSavedHost(t)
			s.wasDeleted()
			s.revertHistory()
			setUp(t, s)
			ua := s.apply("c2", "", nil)
			if ua.OK || !ua.NotBack || !strings.Contains(ua.Error, "before this start could not be put back: ") || !strings.HasSuffix(ua.Error, errFull.Error()) || strings.Contains(ua.Error, s.h.StateDir) {
				t.Errorf("%+v", ua)
			}
			if s.saved() != stateB || wrote(s.h.copies("u")) != "c2" || !strings.HasSuffix(s.kinds(), c.marks) {
				t.Errorf("saved %q (%s)", s.saved(), s.kinds())
			}
			if remade, _ := s.h.SavedByEarlier(s.h.Ctx, "u", "c4", "c4"); !remade {
				t.Error("the card of c4 says that the values are its own")
			}
			ua = s.apply("c4", "", nil)
			if !ua.OK || ua.NotBack || s.has() != freshStart || !hasLine(ua.Lost, contract.LostRemade) || hasLine(ua.Lost, contract.LostNotBack) || !s.hasCopy(stateA) {
				t.Errorf("%+v, lost %+v, started on %s (%s)", ua, ua.Lost, s.has(), s.kinds())
			}
		})
		t.Run("a roll-back, "+name, func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			setUp(t, s)
			ua := s.apply("c2", "c1", nil)
			if !ua.RolledBack || !ua.NotBack || s.has() != stateB || ua.Undone == nil || ua.Undone.Back || !s.hasCopy(stateA) {
				t.Fatalf("%+v, undone %+v, started on %s (%s)", ua, ua.Undone, s.has(), s.kinds())
			}
			if wrote(s.h.copies("u")) != "c1" || !s.hasCopy(stateB) {
				t.Errorf("c1 runs on c2's values without a copy of them (%s)", s.kinds())
			}
			if ua := s.apply("c5", "c1", nil); !ua.OK || s.has() != stateB || hasLine(ua.Lost, contract.LostNotBack) || hasLine(ua.Lost, contract.LostRemade) {
				t.Errorf("%+v, lost %+v, started on %s (%s)", ua, ua.Lost, s.has(), s.kinds())
			}
		})
	}
}

// The disk takes neither a copy of what c2 left nor its mark, and would take the old values: they stay out, as
// they would count as c2's.
func TestOldValuesStayOutWhenNothingCanSayWhoseTheyAre(t *testing.T) {
	for _, next := range []string{"c4", "c2"} {
		s := newSavedHost(t)
		s.wasDeleted()
		s.revertHistory()
		s.failedSaves()
		on := false
		alsoOnStep(t, "noted", func() { on = true })
		alsoOnStep(t, "put back", func() { on = false })
		refuses(t, &on, noMark)
		ua := s.apply("c2", "", nil)
		if ua.OK || !ua.NotBack || !strings.Contains(ua.Error, "could not be put back: what the failed version saved can't be copied: ") || strings.Contains(ua.Error, s.h.StateDir) {
			t.Errorf("%+v", ua)
		}
		if s.saved() != stateB || wrote(s.h.copies("u")) != "c2" || !s.hasCopy(stateA) {
			t.Errorf("saved %q (%s)", s.saved(), s.kinds())
		}
		if next == "c2" {
			s.r.Host = sickHost{s.h, nil}
		}
		// c2 too tells what of the earlier unit it didn't take over: its first result was of a failed start.
		ua = s.apply(next, "", nil)
		if want := map[string]string{"c4": freshStart, "c2": stateB}[next]; !ua.OK || ua.NotBack || s.has() != want || !hasLine(ua.Lost, contract.LostRemade) || !s.hasCopy(stateA) {
			t.Errorf("%+v, lost %+v, started on %s (%s)", ua, ua.Lost, s.has(), s.kinds())
		}
	}
}

// The same in a roll-back: the version before goes on with what c2 left, and both are kept.
func TestARollBackWithoutAMarkKeepsBoth(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.failedSaves()
	on := false
	alsoOnStep(t, "noted", func() { on = true })
	alsoOnStep(t, "put back", func() { on = false })
	refuses(t, &on, noMark)
	ua := s.apply("c2", "c1", nil)
	if !ua.RolledBack || !ua.NotBack || ua.Undone == nil || ua.Undone.Back || s.has() != stateB || !s.hasCopy(stateA) || !s.hasCopy(stateB) || wrote(s.h.copies("u")) != "c1" {
		t.Errorf("%+v, undone %+v, started on %s (%s)", ua, ua.Undone, s.has(), s.kinds())
	}
}

// crashes ends the unit's process, found by its folder, and waits until it is there again.
func (s *savedHost) crashes() {
	s.t.Helper()
	s.h.mu.Lock()
	root := s.h.roots["u"]
	s.h.mu.Unlock()
	all, _ := filepath.Glob("/proc/[0-9]*/cwd")
	killed := false
	for _, p := range all {
		if at, err := os.Readlink(p); err != nil || root == "" || at != root {
			continue
		}
		if pid, err := strconv.Atoi(filepath.Base(filepath.Dir(p))); err == nil && pid > 1 && pid != os.Getpid() {
			killed = syscall.Kill(pid, syscall.SIGKILL) == nil || killed
		}
	}
	if !killed {
		s.t.Fatal("this shows nothing: no process to end")
	}
	for range 2000 {
		for _, st := range s.h.Sup.Statuses() {
			if st.Name == "unit:u" && st.Restarts > 0 && st.Running && s.h.Port("u") != 0 {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.t.Fatal("it didn't come back")
}

// noMark: neither a copy nor its mark of what a version left.
func noMark(path string) bool {
	return strings.HasSuffix(path, "."+kindFailed+".json") || strings.HasSuffix(path, "."+kindNoCopy+".json")
}

// The version before was started again and the disk took nothing that says so, so that what it saves is under
// the failed version's name. That one is tried again: what was saved in between is never written over
// without a copy.
func TestWhatIsSavedAfterARollBackWithoutAMarkIsKept(t *testing.T) {
	const later, worse = `{"tags":{"SP":40,"Pulses":3}}`, `{"tags":{"SP":33,"Pulses":1}}`
	for what, from := range map[string]string{"no mark from the start": "noted", "the copy went again": "set aside"} {
		setUp := func(t *testing.T) (*savedHost, *bool) {
			s, on := newSavedHost(t), new(bool)
			s.runsA()
			s.failedSaves()
			alsoOnStep(t, from, func() { *on = true })
			refuses(t, on, func(path string) bool {
				return noMark(path) || from == "set aside" && (path == s.h.retainPath("u") || strings.HasSuffix(path, "."+kindNotRun+".json"))
			})
			if ua := s.apply("c2", "c1", nil); !ua.RolledBack || !ua.NotBack || !ua.NoCopy || s.has() != stateB || wrote(s.h.copies("u")) != "c2" {
				t.Fatalf("this shows nothing: %+v, started on %s (%s)", ua, s.has(), s.kinds())
			}
			testHookStep = func(string) {}
			// From here on there is room for what the unit saves, and for no copy of it, of any kind.
			refuses(t, on, func(path string) bool { return noMark(path) || strings.HasSuffix(path, "."+kindStart+".json") })
			s.saves(later)
			return s, on
		}
		t.Run(what+", it fails again", func(t *testing.T) {
			s, on := setUp(t)
			*on = false
			s.failedSavesThis(worse)
			ua := s.apply("c2", "c1", nil)
			if !ua.RolledBack || ua.NotBack || ua.Undone == nil || !ua.Undone.Back || s.has() != later || !s.hasCopy(later) || !s.hasCopy(worse) || !s.hasCopy(stateA) {
				t.Errorf("%+v, undone %+v, started on %s (%s)", ua, ua.Undone, s.has(), s.kinds())
			}
		})
		t.Run(what+", another one", func(t *testing.T) {
			s, on := setUp(t)
			*on = false
			if ua := s.apply("c5", "c1", nil); !ua.OK || s.has() != later || !s.hasCopy(later) || !strings.HasSuffix(s.kinds(), "c2>c1 nocopy, c1>c5 start") {
				t.Errorf("%+v, started on %s (%s)", ua, s.has(), s.kinds())
			}
		})
		// One that is down gets its mark in the start itself, and that takes a number: what is known of the start
		// has to be with its copy all the same.
		t.Run(what+", another one after it was down", func(t *testing.T) {
			s, on := setUp(t)
			if err := s.h.Stop("u"); err != nil {
				t.Fatal(err)
			}
			*on = false
			ua := s.apply("c5", "", nil)
			c := s.h.newest("u")
			if n := s.h.noteOf("u", c); !ua.OK || s.has() != later || !strings.HasSuffix(s.kinds(), "c2>c1 nocopy, c1>c5 start") || n.Place != placeYes {
				t.Errorf("%+v, started on %s (%s), the start of %s has the note %+v", ua, s.has(), s.kinds(), c.to, n)
			}
		})
		// Only a change to a unit that runs is refused, and before its stop.
		for _, next := range []string{"c2", "c5"} {
			t.Run(what+", still no room, "+next+" for the one that runs", func(t *testing.T) {
				s, _ := setUp(t)
				root := s.h.roots["u"]
				ua := s.apply(next, "c1", nil)
				if ua.OK || !ua.Untouched || ua.Commit != "c1" || !strings.Contains(ua.Error, "the unit was not stopped: ") || strings.Contains(ua.Error, s.h.StateDir) || s.h.Running()["u"] != "c1" || s.h.roots["u"] != root {
					t.Errorf("%+v (%s)", ua, s.kinds())
				}
			})
		}
		// One that is down is started: a revert, or the version that it ran.
		for _, next := range []string{"c1", "c4"} {
			t.Run(what+", still no room, "+next+" for one that is down", func(t *testing.T) {
				s, _ := setUp(t)
				if err := s.h.Stop("u"); err != nil {
					t.Fatal(err)
				}
				b := logs(t)
				ua := s.apply(next, "", nil)
				if !ua.OK || !ua.NoCopy || s.h.Running()["u"] != next || s.has() != later || !strings.Contains(b.String(), "unit u starts on "+next) {
					t.Errorf("%+v, started on %s (%s): %s", ua, s.has(), s.kinds(), b.String())
				}
			})
		}
		// It goes back also after a try that itself had no room.
		t.Run(what+", still no room, a way back", func(t *testing.T) {
			s, _ := setUp(t)
			if err := s.h.Stop("u"); err != nil {
				t.Fatal(err)
			}
			ua := s.apply("c2", "", map[string]string{"u": "c1"})
			if ua.OK || !ua.RolledBack || !ua.NotTried || !ua.NoCopy || s.h.Running()["u"] != "c1" || s.has() != later {
				t.Errorf("%+v, started on %s (%s)", ua, s.has(), s.kinds())
			}
		})
		t.Run(what+", still no room, it crashes", func(t *testing.T) {
			s, _ := setUp(t)
			s.crashes()
			if s.h.Running()["u"] != "c1" || s.has() != later {
				t.Errorf("runs %s on %s (%s)", s.h.Running()["u"], s.has(), s.kinds())
			}
		})
		t.Run(what+", still no room, Cuttle starts again", func(t *testing.T) {
			s, _ := setUp(t)
			s.again()
			b := logs(t)
			if ua := s.apply("c1", "", nil); !ua.OK || !ua.NoCopy || s.has() != later || !strings.Contains(b.String(), "unit u starts on c1") {
				t.Errorf("%+v, started on %s (%s): %s", ua, s.has(), s.kinds(), b.String())
			}
		})
		t.Run(what+", Cuttle starts again", func(t *testing.T) {
			s, on := setUp(t)
			*on = false
			s.again()
			if ua := s.apply("c1", "", nil); !ua.OK || s.has() != later || !s.hasCopy(later) || wrote(s.h.copies("u")) != "c1" {
				t.Errorf("%+v, started on %s (%s)", ua, s.has(), s.kinds())
			}
		})
	}
}

// Which runs a late mark is for: each that came to be, as long as nothing else named the file since.
func TestMarksThatComeLate(t *testing.T) {
	h := &NautHost{StateDir: t.TempDir(), Sup: NewSupervisor(nil)}
	on := false
	refuses(t, &on, func(string) bool { return on })
	kinds := func() (out string) {
		for _, c := range h.copies("u") {
			out += c.from + ">" + c.to + " " + c.kind + ", "
		}
		return out
	}
	start := func(commit string, room, need bool) (reconcile.Kept, error) {
		on = !room
		h.markLate("u") // as carry does
		return h.keepBefore("u", commit, kindStart, need)
	}
	if err := os.MkdirAll(filepath.Dir(h.retainPath("u")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.retainPath("u"), []byte(stateA), 0o600); err != nil {
		t.Fatal(err)
	}
	start("c1", true, false)
	start("c2", true, false)
	first := kinds()
	start("c1", false, false)
	if k, err := start("c2", false, true); !errors.Is(err, reconcile.ErrNotCopied) || k.Own {
		t.Errorf("c2 is started on what c1 saved: %+v %v", k, err)
	}
	if k, err := start("c2", false, false); err != nil || !k.None || k.Own {
		t.Errorf("%+v %v", k, err)
	}
	// c2 a third time: c1 ran in between, so it isn't the same try.
	if k, err := start("c2", false, true); !errors.Is(err, reconcile.ErrNotCopied) || k.Own {
		t.Errorf("%+v %v", k, err)
	}
	if kinds() != first {
		t.Fatalf("%s, not %s", kinds(), first)
	}
	k, err := start("c2", true, true)
	if want := first + "c2>c1 nocopy, c1>c2 nocopy, "; err != nil || !k.Own || kinds() != want {
		t.Errorf("%+v %v: %s, want %s", k, err, kinds(), want)
	}
	// One that never came to be gets none.
	first = kinds()
	k, _ = start("c3", false, false)
	h.neverRan("u", "c3", k)
	if k, err := start("c2", true, true); err != nil || !k.Own || kinds() != first {
		t.Errorf("%+v %v: %s, want %s", k, err, kinds(), first)
	}
	// Nor one that something else came after.
	start("c3", false, false)
	on = false
	if _, err := h.addCopy("u", "c4", kindStart, false); err != nil {
		t.Fatal(err)
	}
	first = kinds()
	if k, err := start("c4", true, true); err != nil || !k.Own || kinds() != first {
		t.Errorf("%+v %v: %s, want %s", k, err, kinds(), first)
	}
}

// The mark can't be written, and what the copy of the failed version's values holds is nowhere else: it stays.
func TestACopyThatIsTheOnlyOneStays(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.failedSaves()
	if ua := s.apply("c2", "c1", nil); !ua.RolledBack || s.saved() != stateA {
		t.Fatalf("%+v", ua)
	}
	c, on := s.h.newest("u"), true
	if c.kind != kindFailed {
		t.Fatalf("this shows nothing: %s", s.kinds())
	}
	refuses(t, &on, func(path string) bool { return strings.HasSuffix(path, "."+kindNotRun+".json") })
	kinds := s.kinds()
	if s.h.stillOf("u", c); s.kinds() != kinds || !s.hasCopy(stateB) {
		t.Errorf("%s, not %s", s.kinds(), kinds)
	}
	// Nor does it go if the saved file can't be read: then the copy can be the only one.
	path := s.h.retainPath("u")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if s.h.stillOf("u", c); s.kinds() != kinds || !s.hasCopy(stateB) {
		t.Errorf("not read: %s, not %s", s.kinds(), kinds)
	}
}

// The old version had saved nothing, and what c2 left can neither be taken away nor read: that it can't be read
// doesn't say that it is gone.
func TestAFileThatCannotBeReadIsNotTakenForPutBack(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	h := &NautHost{StateDir: t.TempDir(), Sup: NewSupervisor(nil)}
	path := h.retainPath("u")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Dir(path), 0o700))
	_, err := h.keepBefore("u", "c1", kindStart, false)
	must(err)
	k, err := h.keepBefore("u", "c2", kindStart, true)
	must(err)
	must(os.WriteFile(path, []byte(stateB), 0o600))
	must(os.WriteFile(filepath.Join(h.beforeDir("u"), noteFile), []byte(k.Copy), 0o600))
	_, err = h.addCopy("u", "c1", kindFailed, false)
	must(err)
	must(os.Chmod(path, 0))
	must(os.Chmod(filepath.Dir(path), 0o500))
	t.Cleanup(func() { os.Chmod(filepath.Dir(path), 0o700) })
	back, err := h.finishRestore("u")
	if back || err == nil || wrote(h.copies("u")) != "c2" {
		t.Errorf("back %v, %v, the file counts as %s's", back, err, wrote(h.copies("u")))
	}
}

// The values got to their place, and the disk had something to say after.
func TestAPutBackThatIsThereIsDone(t *testing.T) {
	s := newSavedHost(t)
	s.wasDeleted()
	s.revertHistory()
	s.failedSaves()
	b, there := logs(t), false
	alsoOnStep(t, "set aside", func() {
		testHookWrite = func(path string) error {
			if path != s.h.retainPath("u") {
				return nil
			}
			there = os.WriteFile(path, []byte(stateA), 0o600) == nil
			return errFull
		}
	})
	t.Cleanup(func() { testHookWrite = func(string) error { return nil } })
	ua := s.apply("c2", "", nil)
	if ua.OK || ua.NotBack || !there || !strings.HasSuffix(ua.Error, "are back in their place") || !strings.Contains(b.String(), "a power cut now can undo that") {
		t.Errorf("%+v, there %v: %s", ua, there, b.String())
	}
	s.backToA("after the failure")
}

// Cuttle was killed in a put-back, and the next one has no room to finish it, or can't read the copy. That is
// said with the reason, whatever starts then, and the values aren't taken for the old version's.
func TestAPutBackThatTheDiskDoesNotLetFinish(t *testing.T) {
	for _, why := range []string{"no room", "unreadable"} {
		// next has one start with that fault.
		next := func(t *testing.T, s *savedHost, start func() contract.UnitApply) contract.UnitApply {
			t.Helper()
			if why == "no room" {
				on := true
				refuses(t, &on, func(path string) bool { return path == s.h.retainPath("u") })
				alsoOnStep(t, "put back", func() { on = false })
				return start()
			}
			if os.Geteuid() == 0 {
				t.Skip("root reads every file")
			}
			name := s.h.named("u", noteFile)
			path := filepath.Join(s.h.beforeDir("u"), name)
			if err := os.Chmod(path, 0); err != nil || name == "" {
				t.Fatal(name, err)
			}
			alsoOnStep(t, "put back", func() { os.Chmod(path, 0o600) })
			return start()
		}
		reason := map[string]string{"no room": errFull.Error(), "unreadable": "permission denied"}[why]
		says := func(t *testing.T, s *savedHost, ua contract.UnitApply) {
			t.Helper()
			_, after, ok := strings.Cut(ua.Error, "; the values that were saved before an earlier start that failed could not be put back: ")
			if ua.OK || !ua.NotBack || !ok || !strings.HasSuffix(after, reason) || strings.Contains(after, "damaged") || strings.Contains(after, s.h.StateDir) ||
				strings.HasPrefix(after, "their copy can't be read: ") != (why == "unreadable") {
				t.Errorf("%+v (%s)", ua, s.kinds())
			}
		}
		for _, at := range []string{"noted", "set aside"} {
			// The failed version has its first copy still, and that can be read again when it fails again.
			heals := why == "unreadable" && at == "noted"
			remade := func(t *testing.T) *savedHost {
				s := newSavedHost(t)
				s.wasDeleted()
				s.revertHistory()
				s.killedWhole(at, "")
				s.revertHistory()
				return s
			}
			t.Run(why+", "+at+", made again, it fails again", func(t *testing.T) {
				s := remade(t)
				ua := next(t, s, func() contract.UnitApply { return s.apply("c2", "", nil) })
				if heals {
					if ua.OK || !strings.HasSuffix(ua.Error, "are back in their place") {
						t.Errorf("%+v (%s)", ua, s.kinds())
					}
					s.backToA("after the second failure")
					return
				}
				says(t, s, ua)
				if wrote(s.h.copies("u")) != "c2" {
					t.Errorf("the file counts as another version's (%s)", s.kinds())
				}
				if ua := s.apply("c4", "", nil); !ua.OK || s.has() != freshStart || !hasLine(ua.Lost, contract.LostRemade) || hasLine(ua.Lost, contract.LostNotBack) {
					t.Errorf("%+v, lost %+v, started on %s (%s)", ua, ua.Lost, s.has(), s.kinds())
				}
			})
			t.Run(why+", "+at+", made again, reverted", func(t *testing.T) {
				s := remade(t)
				ua := next(t, s, func() contract.UnitApply { return s.apply("c4", "", nil) })
				if !ua.OK || s.has() != freshStart || !hasLine(ua.Lost, contract.LostRemade) || !hasLine(ua.Lost, contract.LostNotBack) || !s.hasCopy(stateA) {
					t.Errorf("%+v, lost %+v, started on %s (%s)", ua, ua.Lost, s.has(), s.kinds())
				}
			})
			t.Run(why+", "+at+", rolled back", func(t *testing.T) {
				s := newSavedHost(t)
				s.runsA()
				s.killedWhole(at, "c1")
				ua := next(t, s, s.back)
				want := map[bool]string{true: stateA, false: stateB}[heals]
				if !ua.RolledBack || ua.NotBack == heals || ua.Undone == nil || ua.Undone.Back != heals || s.has() != want || !strings.Contains(fmt.Sprint(ua.Undone.Lines), "[SP]") || !s.hasCopy(stateA) || !s.hasCopy(stateB) {
					t.Errorf("%+v, undone %+v, started on %s (%s)", ua, ua.Undone, s.has(), s.kinds())
				}
			})
			t.Run(why+", "+at+", another version's process can't start", func(t *testing.T) {
				s := newSavedHost(t)
				s.runsA()
				s.killedWhole(at, "c1")
				alsoOnStep(t, "copied", func() { s.h.Sup.Pool = nil })
				says(t, s, next(t, s, func() contract.UnitApply { return s.apply("c1", "", nil) }))
			})
			t.Run(why+", "+at+", the failed one is well now", func(t *testing.T) {
				s := newSavedHost(t)
				s.runsA()
				s.killedWhole(at, "c1")
				s.r.Host = sickHost{s.h, nil}
				ua := next(t, s, func() contract.UnitApply { return s.apply("c2", "", nil) })
				if !ua.OK || !ua.NotBack || s.has() != stateB || !hasLine(ua.Lost, contract.LostNotBack) || ua.Lost.At.IsZero() {
					t.Errorf("%+v, lost %+v, started on %s (%s)", ua, ua.Lost, s.has(), s.kinds())
				}
			})
		}
	}
	t.Run("in one go, unreadable", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads every file")
		}
		s := newSavedHost(t)
		s.wasDeleted()
		s.revertHistory()
		s.failedSaves()
		var path string
		alsoOnStep(t, "aside", func() {
			for _, c := range s.h.copies("u") {
				if c.from == "c1" && c.size > 0 {
					path = filepath.Join(s.h.beforeDir("u"), c.name)
				}
			}
			os.Chmod(path, 0)
		})
		t.Cleanup(func() { os.Chmod(path, 0o600) })
		ua := s.apply("c2", "", nil)
		if ua.OK || !strings.Contains(ua.Error, "before this start could not be put back: their copy can't be read: ") || strings.Contains(ua.Error, "damaged") || strings.Contains(ua.Error, s.h.StateDir) {
			t.Errorf("%+v", ua)
		}
	})
}

// There was no room for a copy of what the failed version left, only for its mark, when Cuttle was killed: with
// the old values' copy damaged, nothing tells that they are back.
func TestAMarkAloneDoesNotSayThatTheValuesAreBack(t *testing.T) {
	s := newSavedHost(t)
	s.wasDeleted()
	s.revertHistory()
	on := true
	refuses(t, &on, func(path string) bool { return strings.HasSuffix(path, "."+kindFailed+".json") })
	s.killedBack("set aside", "")
	s.revertHistory()
	if !strings.HasSuffix(s.kinds(), "c2>c1 "+kindNoCopy) {
		t.Fatalf("this shows nothing: %s", s.kinds())
	}
	ua := s.apply("c4", "", nil)
	if !ua.OK || s.has() != freshStart || !hasLine(ua.Lost, contract.LostNotBack) || !hasLine(ua.Lost, contract.LostRemade) {
		t.Errorf("%+v, lost %+v, started on %s (%s)", ua, ua.Lost, s.has(), s.kinds())
	}
}

// The copy to put back is what a version that failed had saved, and the newest one. Nothing was set aside for it
// yet, so that the saved file is another one doesn't say that the values are back.
func TestAPutBackThatIsNotBegunIsNotTakenForDone(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.failedSaves()
	if ua := s.apply("c2", "c1", nil); !ua.RolledBack {
		t.Fatalf("%+v", ua)
	}
	c := s.h.newest("u")
	if c.from != "c2" || c.kind != kindFailed {
		t.Fatalf("this shows nothing: %s", s.kinds())
	}
	s.damage("c2")
	if err := os.WriteFile(filepath.Join(s.h.beforeDir("u"), noteFile), []byte(c.name), 0o600); err != nil {
		t.Fatal(err)
	}
	kinds, saved := s.kinds(), s.saved()
	if back, err := s.h.finishRestore("u"); back || !errors.Is(err, errDamaged) {
		t.Errorf("back %v, %v", back, err)
	}
	if s.kinds() != kinds || s.saved() != saved {
		t.Errorf("saved %q, not %q (%s, not %s)", s.saved(), saved, s.kinds(), kinds)
	}
}
