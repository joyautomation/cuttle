package serve

// A version that has no place to save in, c3 and c4 here, runs: what the unit had saved before is out
// of date from then on.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

const freshStart = `{"gen":"first"}` // what the stand-in naut saves when it was given nothing

// setAsideNow waits until the saved file is gone: the unit's process does that once it runs.
func (s *savedHost) setAsideNow() {
	s.t.Helper()
	for range 1000 {
		if _, err := os.Lstat(s.h.retainPath("u")); errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.t.Fatalf("the saved file is still there: %s (%s)", s.saved(), s.kinds())
}

// hasCopy says whether one of the copies holds b.
func (s *savedHost) hasCopy(b string) bool {
	for _, c := range s.h.copies("u") {
		if got, _ := os.ReadFile(filepath.Join(s.h.beforeDir("u"), c.name)); string(got) == b {
			return true
		}
	}
	return false
}

func (s *savedHost) runsBare(commits ...string) {
	s.t.Helper()
	s.runsA()
	s.bare("", commits...)
	if ua := s.apply(commits[0], "c1", nil); !ua.OK {
		s.t.Fatalf("%+v", ua)
	}
	s.setAsideNow()
}

func TestAVersionWithoutAPlaceSetsTheOldValuesAside(t *testing.T) {
	s := newSavedHost(t)
	s.runsBare("c3", "c4")
	if !s.hasCopy(stateA) {
		t.Fatalf("no copy: %s", s.kinds())
	}
	s.h.SaveRetain() // the stand-in wrote a file of that name, which naut wouldn't
	if s.saved() != "" {
		t.Fatalf("a file that the version didn't save was copied: %s", s.saved())
	}
	if ua := s.apply("c4", "c3", nil); !ua.OK || s.saved() != "" {
		t.Fatalf("%+v, saved %s", ua, s.saved())
	}
	ua := s.apply("c5", "c4", nil)
	if !ua.OK || ua.Lost != nil || s.has() != freshStart {
		t.Fatalf("%+v, started on %s", ua, s.has())
	}
}

// The old values wait for a person's tick, also when nothing is saved: they go into a file of their own.
func TestARevertStartsWithTheTickedOnly(t *testing.T) {
	for _, tick := range []bool{true, false} {
		s := newSavedHost(t)
		s.runsBare("c3")
		s.wantsSince("nothing is saved now", "tag Pulses 9007199254740993>, tag SP 71.5>")
		want, became := freshStart, "no choice"
		if tick {
			if err := s.chooses("SP"); err != nil {
				t.Fatal(err)
			}
			s.h.UsePutBack("u", "r-1", "c4", approvedAt)
			want, became = `{"tags":{"SP":71.5}}`, contract.PutDone+" SP"
		}
		ua := s.apply("c4", "c3", nil)
		if !ua.OK || s.has() != want || s.became() != became {
			t.Errorf("tick %v: %+v, started on %s, became %s", tick, ua, s.has(), s.became())
		}
	}
}

// A revert with ticks that fails leaves nothing of them for the version without a place.
func TestAFailedRevertOntoNothingSaved(t *testing.T) {
	s := newSavedHost(t)
	s.runsBare("c3")
	if err := s.chooses("SP"); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	if ua := s.apply("c2", "c3", nil); !ua.RolledBack || ua.Commit != "c3" {
		t.Fatalf("%+v", ua)
	}
	s.setAsideNow()
	if ua := s.apply("c4", "c3", nil); !ua.OK || s.has() != freshStart || !s.hasCopy(stateA) {
		t.Fatalf("%+v, started on %s (%s)", ua, s.has(), s.kinds())
	}
}

func TestARollBackFromAVersionWithoutAPlace(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c2")
	ua := s.apply("c2", "c1", nil)
	if !ua.RolledBack || ua.Undone != nil || s.has() != stateA {
		t.Fatalf("%+v, undone %+v, started on %s", ua, ua.Undone, s.has())
	}
}

// diesBare ends Cuttle in the health wait of c2, which has no place and runs, and makes the copies old.
func (s *savedHost) diesBare(prev string, back map[string]string) {
	s.t.Helper()
	func() {
		defer func() { recover() }()
		onStep(s.t, "brought back", func() { panic("died") })
		s.apply("c2", prev, back)
	}()
	for _, c := range s.h.copies("u") {
		at := time.Now().Add(-time.Hour)
		p := filepath.Join(s.h.beforeDir("u"), c.name)
		_, rest, _ := strings.Cut(c.name, ".")
		old := filepath.Join(s.h.beforeDir("u"), strings.Replace(c.name, c.name, nameAt(c.n, at)+"."+rest, 1))
		if os.Rename(p, old) != nil || os.Chtimes(old, at, at) != nil {
			s.t.Fatal("the copy can't be made old")
		}
	}
	s.again()
}

func nameAt(n int, at time.Time) string {
	name, _, _ := strings.Cut(nextCopy([]savedCopy{{n: n - 1}}, "x", "x", kindStart, at), ".")
	return name
}

// However late: the version that failed left nothing that could be preferred.
func TestALateRollBackFromAVersionWithoutAPlace(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c2")
	s.diesBare("c1", nil)
	os.Remove(s.h.retainPath("u")) // it was brought back before the end
	s.bare("", "c2")
	ua := s.apply("c2", "", map[string]string{"u": "c1"})
	if !ua.RolledBack || ua.Undone != nil || s.has() != stateA {
		t.Fatalf("%+v, undone %+v, started on %s (%s)", ua, ua.Undone, s.has(), s.kinds())
	}
}

// Only the version right before gets its values back so.
func TestNoRollBackTakesACopyOfAnOlderStory(t *testing.T) {
	s := newSavedHost(t)
	s.runsBare("c3", "c2")
	// V, W, and a W' that fails: back to W, which has nothing.
	onStep(t, "brought back", func() {
		if _, err := os.Lstat(s.h.retainPath("u")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a file was brought back although nothing was saved (%v)", err)
		}
	})
	if ua := s.apply("c2", "c3", nil); !ua.RolledBack || s.saved() != "" {
		t.Fatalf("back to a version without a place: %+v, saved %s", ua, s.saved())
	}
	if ua := s.apply("c5", "c3", nil); !ua.OK || s.has() != freshStart { // V'
		t.Fatalf("%+v, started on %s", ua, s.has())
	}
	s.saves(stateB)
	if ua := s.apply("c2", "c5", nil); !ua.RolledBack || s.has() != stateB { // W' fails: V' has its own
		t.Fatalf("%+v, started on %s", ua, s.has())
	}
	s.diesBare("c5", nil)
	os.Remove(s.h.retainPath("u"))
	s.bare("", "c3", "c2")
	// Late, and to a version that isn't the one before: neither copy is its own.
	if ua := s.apply("c2", "", map[string]string{"u": "c1"}); !ua.RolledBack || s.has() != freshStart {
		t.Fatalf("to c1: %+v, started on %s (%s)", ua, s.has(), s.kinds())
	}
}

func TestACrashWhileTheOldValuesAreSetAside(t *testing.T) {
	for _, step := range []string{"recorded", "aside copied", "aside"} {
		for _, next := range []string{"c3", "c4", "c1"} {
			t.Run(step+", then "+next, func(t *testing.T) {
				s := newSavedHost(t)
				s.runsA()
				s.bare("", "c3")
				had := ""
				if step == "recorded" {
					func() {
						defer func() { recover() }()
						onStep(t, step, func() { had = s.saved(); panic("died") })
						s.apply("c3", "c1", nil)
					}()
				} else {
					at := make(chan string, 1)
					onStep(t, step, func() { at <- s.saved() })
					if ua := s.apply("c3", "c1", nil); !ua.OK {
						t.Fatalf("%+v", ua)
					}
					had = <-at
					s.setAsideNow()
					if had != "" { // the disk as it was at that step
						s.leftover(had)
					}
					for _, c := range s.h.copies("u") { // its result came after that step
						os.Remove(s.h.lostPath("u", c.n))
					}
				}
				if (step == "aside") != (had == "") || !s.hasCopy(stateA) {
					t.Fatalf("at the step %q is saved (%s)", had, s.kinds())
				}
				s.again()
				s.bare("", "c3")
				ua := s.apply(next, "", nil)
				if !ua.OK || !s.hasCopy(stateA) {
					t.Fatalf("%+v (%s)", ua, s.kinds())
				}
				if next == "c4" && step == "aside" && ua.Lost == nil {
					t.Error("it started on nothing, and the result doesn't say so")
				}
				if next == "c3" {
					s.setAsideNow()
					if ua := s.apply("c4", "c3", nil); !ua.OK || s.has() != freshStart {
						t.Fatalf("after one more start: %+v, started on %s", ua, s.has())
					}
				} else if got := s.has(); (got == stateA) != (step != "aside") {
					t.Fatalf("started on %s", got)
				}
			})
		}
	}
}

// The only copy with the values outlives any number of starts of versions without a place.
func TestTheCopySetAsideIsNotPruned(t *testing.T) {
	s := newSavedHost(t)
	s.runsBare("c3", "c4", "c2")
	for i := range 2 * keepCopies {
		to, prev := "c4", "c3"
		if i%2 == 1 {
			to, prev = prev, to
		}
		if ua := s.apply(to, prev, nil); !ua.OK {
			t.Fatalf("%+v", ua)
		}
		if i%3 == 0 {
			if ua := s.apply("c2", to, nil); !ua.RolledBack {
				t.Fatalf("%+v", ua)
			}
		}
		s.keep(to, to, kindNotRun)
	}
	if !s.hasCopy(stateA) {
		t.Fatalf("it is gone: %s", s.kinds())
	}
	s.wantsSince("after them", "tag Pulses 9007199254740993>, tag SP 71.5>")
}

// No copy could be made at the start, and there is room again a moment later: the copy made then is as
// good for a roll-back.
func TestACopyMadeAfterTheStartComesBack(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c2")
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	on := true
	full(t, &on)
	onStep(t, "copied", func() { on = false })
	k, err := s.h.StartKeep(s.h.Ctx, "u", "c2", false)
	if err != nil || !k.None {
		t.Fatalf("%+v %v", k, err)
	}
	s.setAsideNow()
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	if u, _, err := s.h.StartBack(s.h.Ctx, "u", "c1", k); err != nil || u != nil || s.has() != stateA {
		t.Fatalf("%+v %v, started on %s (%s)", u, err, s.has(), s.kinds())
	}
}

// Without a copy that has the same values, nothing is taken away.
func TestNothingIsSetAsideWithoutItsCopy(t *testing.T) {
	s := newSavedHost(t)
	s.runsBare("c3")
	s.leftover(stateB) // as an older Cuttle left it, or a person
	on := true
	full(t, &on)
	s.h.setAside("u", "c3", false)
	if s.saved() != stateB {
		t.Fatalf("no room for a copy, and the file is gone (%s)", s.kinds())
	}
	on = false
	s.h.setAside("u", "c3", false)
	if s.saved() != "" || !s.hasCopy(stateB) || !s.hasCopy(stateA) {
		t.Fatalf("saved %q (%s)", s.saved(), s.kinds())
	}
	os.Mkdir(s.h.retainPath("u"), 0o700)
	s.h.setAside("u", "c3", false)
	if _, err := os.Lstat(s.h.retainPath("u")); err != nil {
		t.Fatal("what can't be read was taken away")
	}
}

// A version whose process never ran takes nothing away, nor does one whose manifest can't be read.
func TestOnlyAVersionThatRanSetsAside(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c3")
	tried := make(chan bool, 100)
	s.h.Pick = func(string) string { tried <- true; return filepath.Join(s.h.StateDir, "no-such-file") }
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	if err := s.h.Start(s.h.Ctx, "u", "c3"); err != nil {
		t.Fatal(err)
	}
	<-tried
	<-tried // so the first try is over
	if s.saved() != stateA {
		t.Fatalf("saved %q", s.saved())
	}
}

// What the project has under the name of the saved file isn't what the unit saved.
func TestAVersionWithoutAPlaceGetsNoFileOfItsProject(t *testing.T) {
	s := newSavedHost(t)
	s.runsBare("c3")
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	dir := rangeDir(t, "")
	own := filepath.Join(dir, retainFile)
	if err := os.WriteFile(own, []byte(stateB), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.h.carry("u", "c4", kindStart, false, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(own); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("it is still there (%v)", err)
	}
}

// The way back needs no room.
func TestTheValuesComeBackOntoAFullDisk(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c2")
	on := false
	full(t, &on)
	testHookStep = func(step string) {
		if step == "aside" {
			on = true
		}
	}
	t.Cleanup(func() { testHookStep = func(string) {} })
	if ua := s.apply("c2", "c1", nil); !ua.RolledBack || s.has() != stateA {
		t.Fatalf("%+v, started on %s (%s)", ua, s.has(), s.kinds())
	}
}
