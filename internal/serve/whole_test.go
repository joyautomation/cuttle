package serve

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/contract"
)

// halves are what a power cut can leave of a file that was not synced.
var halves = map[string]string{
	"empty": "",
	"cut":   stateB[:len(stateB)/2],
	"zeros": strings.Repeat("\x00", len(stateB)),
}

func (s *savedHost) root() string {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	return s.h.roots["u"]
}

func (s *savedHost) copyIs(what, want string) {
	s.t.Helper()
	if got := s.saved(); got != want {
		s.t.Fatalf("%s: the copy is %q, not %q", what, got, want)
	}
}

// The next serve finds the run's export with a saved file that is not whole.
func TestAHalvedSavedFileIsNotTakenOverAfterARestart(t *testing.T) {
	for name, half := range halves {
		t.Run(name, func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			s.h.SaveRetain()
			old := filepath.Dir(filepath.Dir(s.root()))
			s.saves(half)
			s.again()
			s.starts()
			s.copyIs("after the start", stateA)
			if got := s.has(); got != stateA {
				t.Errorf("the unit started on %q", got)
			}
			if k := s.h.Kept("u"); k != nil {
				t.Errorf("a file that holds nothing is named: %+v", k)
			}
			if _, err := os.Stat(old); !os.IsNotExist(err) {
				t.Errorf("its export is still there: %v", err)
			}
		})
	}
}

// The export of such a run never takes the place of a file that holds values.
func TestAHalvedSavedFileReplacesNoKeptFile(t *testing.T) {
	for name, half := range halves {
		t.Run(name, func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			s.h.SaveRetain()
			s.endsOver(`{"n":1}`)
			s.endsOver(`{"n":2}`)
			s.saves(half)
			if err := s.h.Stop("u"); err != nil {
				t.Fatal(err)
			}
			s.keptAre("both as before", `{"n":1}`, `{"n":2}`)
			s.starts()
			s.copyIs("after the start", stateA)
		})
	}
}

// The other ways to the copy: the timer, the check before an apply, and a Stop that
// has no export to remove. The check lets the apply go on.
func TestAHalvedSavedFileIsNeverCopied(t *testing.T) {
	for name, half := range halves {
		t.Run(name, func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			s.h.SaveRetain()
			s.saves(half)
			s.h.SaveRetain()
			s.copyIs("after the timer", stateA)
			damaged := func(when string) {
				t.Helper()
				if n := s.h.NotCopied("u"); n == nil || n.Why != contract.NotCopiedDamaged || n.Copy == nil {
					t.Errorf("%s: %+v", when, n)
				}
			}
			damaged("after the timer")
			if err := s.h.TryKeep("u"); err != nil {
				t.Errorf("an apply would be refused: %v", err)
			}
			damaged("after the check")
			s.copyIs("after the check", stateA)
			s.h.mu.Lock()
			delete(s.h.exports, "u")
			s.h.mu.Unlock()
			if err := s.h.Stop("u"); err != nil {
				t.Fatal(err)
			}
			s.copyIs("after the stop", stateA)
		})
	}
}

// What is not whole JSON may still take the place of what isn't either.
func TestAFileTakesThePlaceOfACopyThatIsNotWhole(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	if err := os.MkdirAll(filepath.Dir(s.h.retainPath("u")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.h.retainPath("u"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.saves("{{")
	s.h.SaveRetain()
	s.copyIs("after the timer", "{{")
}

// The run's saved file is written in one step that a power cut can't halve.
func TestTheRunsSavedFileIsWrittenSynced(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	var got []string
	s.onRunsFile(func(p string) error { got = append(got, p); return nil })
	s.starts()
	if len(got) != 1 || got[0] != filepath.Join(s.root(), retainFile) {
		t.Fatalf("synced writes into the export: %q", got)
	}
}

// A unit whose run's saved file can't be written is not started on an empty one.
func TestNoStartWithoutTheRunsSavedFile(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	before, left := s.kinds(), s.exports()
	s.onRunsFile(func(string) error { return errors.New("no room (this test's)") })
	if ua := s.apply("c3", "", nil); ua.OK || s.h.Running()["u"] != "" {
		t.Fatalf("%+v", ua)
	}
	s.copyIs("after the start that failed", stateA)
	if s.exports() != left || wrote(s.h.copies("u")) != "c1" {
		t.Errorf("%d exports, not %d; copies %s, before %s", s.exports(), left, s.kinds(), before)
	}
}

// onRunsFile runs f at each synced write of a run's saved file in its export.
func (s *savedHost) onRunsFile(f func(path string) error) {
	testHookWrite = func(p string) error {
		if filepath.Base(p) == retainFile && strings.HasPrefix(p, filepath.Join(s.h.StateDir, "exports")) {
			return f(p)
		}
		return nil
	}
	s.t.Cleanup(func() { testHookWrite = func(string) error { return nil } })
}

// naut writes whole files, so a running unit's file that isn't one was damaged. An apply,
// and the one that goes back, stops the unit and starts it on the copy.
func TestAHalvedSavedFileHoldsUpNoApply(t *testing.T) {
	for name, half := range halves {
		t.Run(name, func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			s.h.SaveRetain()
			for _, c := range [][2]string{{"c3", "c1"}, {"c1", "c3"}} {
				old := s.root()
				s.saves(half)
				if ua := s.apply(c[0], c[1], nil); !ua.OK || s.h.Running()["u"] != c[0] {
					t.Fatalf("%+v", ua)
				}
				if got := s.has(); got != stateA {
					t.Errorf("%s started on %q", c[0], got)
				}
				s.copyIs("after "+c[0], stateA)
				if _, err := os.Stat(old); !os.IsNotExist(err) || s.h.Kept("u") != nil {
					t.Errorf("the run before: %v, kept %+v", err, s.h.Kept("u"))
				}
			}
		})
	}
}

// Any other copy that fails still refuses the apply.
func TestAnApplyIsRefusedWhenTheCopyCantBeWritten(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	testHookWrite = func(p string) error {
		if p == s.h.retainPath("u") {
			return errors.New("no room (this test's)")
		}
		return nil
	}
	t.Cleanup(func() { testHookWrite = func(string) error { return nil } })
	s.saves(stateB)
	if ua := s.apply("c3", "c1", nil); ua.OK || s.h.Running()["u"] != "c1" {
		t.Fatalf("%+v", ua)
	}
}

// A copy that can't be read may hold everything: a file that isn't whole doesn't take its
// place, and no apply goes on over it. The ended run's file holds nothing to keep, and is
// not named beside, or instead of, those that do.
func TestAHalvedSavedFileReplacesNoCopyThatCantBeRead(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	s.endsOver(`{"n":1}`)
	s.endsOver(`{"n":2}`)
	unread := sized(stateA, MaxSaved+1)
	if err := os.WriteFile(s.h.retainPath("u"), []byte(unread), 0o600); err != nil {
		t.Fatal(err)
	}
	old := s.root()
	s.saves(halves["cut"])
	s.h.SaveRetain()
	s.copyIs("after the timer", unread)
	if n := s.h.NotCopied("u"); n == nil || n.Why != contract.NotCopiedFailed {
		t.Errorf("%+v", n)
	}
	if err := s.h.TryKeep("u"); err == nil {
		t.Error("an apply would go on")
	}
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	s.copyIs("after the stop", unread)
	s.keptAre("both as before", `{"n":1}`, `{"n":2}`)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("its export is still there: %v", err)
	}
}

// An earlier serve marked the export and ended before it forgot the run. Found again with a
// file that isn't whole, it stays, and stays named.
func TestAKeptExportFoundHalvedStays(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	old := s.root()
	s.stopsOver(`{"n":1}`)
	if err := os.Rename(s.h.lastPath("u"), s.h.recordPath("u")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, retainFile), []byte(halves["cut"]), 0o600); err != nil {
		t.Fatal(err)
	}
	s.again()
	s.starts()
	s.copyIs("after the start", stateA)
	if _, err := os.Stat(old); err != nil {
		t.Errorf("an export that the mark names was removed: %v", err)
	}
	if k := s.h.Kept("u"); len(k) != 1 {
		t.Errorf("kept: %+v", k)
	}
}
