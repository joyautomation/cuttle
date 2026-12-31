package serve

// What a disk damaged: the note that a start wrote down beside its copy, and the copy itself.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/contract"
)

// c5 started on nothing, so no list says that it had a result: its note alone does.
func TestThatAVersionWasWellIsNotedOverADamagedNote(t *testing.T) {
	for _, c := range []struct {
		note  string
		again bool
	}{{`{"commit":"c5","fr`, true}, {`{"commit":"c5","fr`, false}, {"", true}, {"\x00\x00\x00\x00", true}} {
		t.Run(fmt.Sprintf("%q, a restart: %v", c.note, c.again), func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			s.bare("", "c3")
			if ua := s.apply("c3", "c1", nil); !ua.OK {
				t.Fatalf("%+v", ua)
			}
			damaged := false
			onStep(t, "copied", func() {
				if n := s.h.newest("u"); n.to == "c5" {
					damaged = os.WriteFile(s.h.notePath("u", n.n), []byte(c.note), 0o600) == nil
				}
			})
			if ua := s.apply("c5", "c3", nil); !ua.OK || !damaged {
				t.Fatalf("%+v, damaged %v", ua, damaged)
			}
			s.saves(stateB)
			if err := s.h.Stop("u"); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(s.h.lostPath("u", s.h.newest("u").n)); err == nil {
				t.Fatal("this shows nothing: it has a list")
			}
			if c.again {
				s.again()
				s.bare("", "c3")
			}
			s.othersValues(s.back(), "c5", "SP")
		})
	}
}

// A note that can't be read for a moment stays as it is: here it says whose the values are, and they go back
// when the unit that was made again fails.
func TestANoteThatCannotBeReadStays(t *testing.T) {
	s := newSavedHost(t)
	s.wasDeleted()
	s.revertHistory()
	b := logs(t)
	var note, away string
	onStep(t, "aside copied", func() {
		note = s.h.notePath("u", s.h.newest("u").n)
		away = note + ".away"
		// A link isn't read, and a write would take its place.
		if err := errors.Join(os.Rename(note, away), os.Symlink(away, note)); err != nil {
			t.Error(err)
		}
	})
	k, err := s.h.StartKeep(s.h.Ctx, "u", "c2", false)
	if err != nil {
		t.Fatal(err)
	}
	s.setAsideNow()
	l := s.h.savedLock("u")
	l.Lock() // until that is done
	fi, err := os.Lstat(note)
	if err != nil || fi.Mode().IsRegular() {
		t.Errorf("it was written over: %v %v", fi, err)
	}
	err = os.Rename(away, note)
	l.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if n := s.h.noteOf("u", s.h.newest("u")); !n.Remade || n.Place != placeYes {
		t.Errorf("noted %+v", n)
	}
	if !strings.Contains(b.String(), "nothing is added to it") {
		t.Errorf("nothing says it: %s", b.String())
	}
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	if back, err := s.h.GiveBack("u", "c2", k); !back || err != nil {
		t.Errorf("nothing went back: %v (%s)", err, s.kinds())
	}
	s.backToA("after the failure")
}

// The values of a unit that was deleted, in a copy that can't be read, don't go back when the unit that was
// made again fails: neither when that is found before, nor when Cuttle finishes what it has begun.
func TestADamagedCopyIsNotGivenBack(t *testing.T) {
	for _, at := range []string{"aside", "noted"} {
		t.Run(at, func(t *testing.T) {
			s := newSavedHost(t)
			s.wasDeleted()
			s.revertHistory()
			b := logs(t)
			var steps []string
			testHookStep = func(step string) {
				if step == at {
					s.damage("c1")
				}
				if step == "noted" || step == "put back" {
					steps = append(steps, step)
				}
			}
			t.Cleanup(func() { testHookStep = func(string) {} })
			ua := s.apply("c2", "", nil)
			if ua.OK || !strings.HasSuffix(ua.Error, "; the values that were saved before this start could not be put back: their copy is damaged") {
				t.Errorf("%+v", ua)
			}
			if want := map[string]string{"aside": "", "noted": "noted put back"}[at]; strings.Join(steps, " ") != want {
				t.Errorf("steps %q, not %q", steps, want)
			}
			if strings.HasPrefix(s.saved(), `{"tags":{"SP":7`) || wrote(s.h.copies("u")) != "c2" || strings.Contains(s.kinds(), kindFailed) {
				t.Errorf("saved %q (%s)", s.saved(), s.kinds())
			}
			if !strings.Contains(b.String(), "damaged") {
				t.Errorf("nothing says it: %s", b.String())
			}
		})
	}
}

// killedBack has c2 fail, having saved stateB, and Cuttle killed at a step of putting back what was saved before.
// The copy with that is damaged then.
func (s *savedHost) killedBack(at, prev string) {
	s.t.Helper()
	s.failedSaves()
	copied := testHookStep
	testHookStep = func(step string) {
		if copied(step); step == at {
			panic("died")
		}
	}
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
	s.damage("c1")
}

// The next Cuttle can't finish what the killed one had begun. c1 goes on with what c2 left, and isn't told that
// it is its own, however far that had come. Once the values are back, their copy doesn't matter.
func TestAPutBackThatCannotBeFinishedIsSaid(t *testing.T) {
	for _, at := range []string{"noted", "set aside", "put back"} {
		t.Run(at, func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			s.killedBack(at, "c1")
			ua := s.apply("c1", "", nil)
			if at == "put back" {
				if !ua.OK || s.has() != stateA || hasLine(ua.Lost, contract.LostNotBack) || wrote(s.h.copies("u")) != "c1" {
					t.Errorf("%+v, lost %+v, started on %s (%s)", ua, ua.Lost, s.has(), s.kinds())
				}
				return
			}
			if !ua.OK || s.has() != stateB || !hasLine(ua.Lost, contract.LostNotBack) || !strings.HasSuffix(s.kinds(), "c2>c1 "+kindStart) {
				t.Errorf("%+v, lost %+v, started on %s (%s)", ua, ua.Lost, s.has(), s.kinds())
			}
			if ua := s.apply("c5", "c1", nil); !ua.OK || hasLine(ua.Lost, contract.LostNotBack) {
				t.Errorf("said again: %+v, lost %+v", ua, ua.Lost)
			}
		})
		if at == "put back" {
			continue
		}
		t.Run(at+", it fails again", func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			s.killedBack(at, "c1")
			ua := s.back() // c1's own can't be read, so nothing names what differs
			if l := lineOf(ua.Undone, contract.UndoneOthers); !ua.RolledBack || s.has() != stateB || l == nil || strings.Join(l.Names, " ") != "c2" || lineOf(ua.Undone, contract.UndoneOwn) == nil {
				t.Errorf("%+v, undone %+v, started on %s (%s)", ua, ua.Undone, s.has(), s.kinds())
			}
		})
	}
}

// So it is with the values of a unit that was deleted: the card of the next version doesn't take what the unit
// that was made again left for the old one's.
func TestAGiveBackThatCannotBeFinishedIsSaid(t *testing.T) {
	for _, at := range []string{"noted", "set aside"} {
		for _, next := range []string{"c2", "c4"} {
			t.Run(at+" "+next, func(t *testing.T) {
				s := newSavedHost(t)
				s.wasDeleted()
				s.revertHistory()
				s.killedBack(at, "")
				s.revertHistory()
				if next == "c2" {
					if ua := s.apply("c2", "", nil); ua.OK || !strings.HasSuffix(ua.Error, "could not be put back: their copy is damaged") {
						t.Errorf("%+v (%s)", ua, s.kinds())
					}
					return
				}
				ua := s.apply("c4", "", nil)
				if !ua.OK || s.has() != freshStart || !hasLine(ua.Lost, contract.LostNotBack) || !hasLine(ua.Lost, contract.LostRemade) {
					t.Errorf("%+v, lost %+v, started on %s (%s)", ua, ua.Lost, s.has(), s.kinds())
				}
			})
		}
	}
}

// Cuttle was killed before c3's old values were out of the way, so c4 finds them. It lost nothing that c3 had,
// and c3's files can't be had: what its start wrote down is enough to say so.
func TestAResultAsksForNoFilesOfTheVersionBefore(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c3")
	s.dead("c3", "c1")
	s.leftover(stateA)
	s.bare("c3", "c4")
	ua := s.apply("c4", "", nil)
	if c := s.h.newest("u"); c.from != "c3" || !c.values() {
		t.Fatalf("this shows nothing: %s", s.kinds())
	}
	if !ua.OK || ua.Lost != nil {
		t.Errorf("%+v, lost %+v", ua, ua.Lost)
	}
}

// Neither the failed version nor the one to go back to can be started: no result says what was set aside, so
// the next one does.
func TestARollBackThatFailedSaidNothing(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c3")
	s.dead("c3", "c1", "c3")
	if _, err := s.h.StartKeep(s.h.Ctx, "u", "c5", false); err != nil {
		t.Fatal(err)
	}
	s.again() // before it saved anything
	export := s.h.Export
	s.h.Export = func(ctx context.Context, commit, dir string) error {
		return errors.Join(export(ctx, commit, dir), os.Remove(filepath.Join(dir, "units", "u", "nautilus.yaml")))
	}
	ua := s.apply("c2", "", map[string]string{"u": "c6"})
	if ua.OK || ua.RolledBack || lineOf(ua.Undone, contract.UndoneInitial) != nil {
		t.Fatalf("%+v, undone %+v", ua, ua.Undone)
	}
	if c := s.h.newest("u"); c.to != "c5" || c.values() {
		t.Fatalf("this shows nothing: %s", s.kinds())
	}
	s.h.Export = export
	if ua := s.apply("c4", "", nil); !ua.OK || !hasLine(ua.Lost, contract.LostAside) {
		t.Errorf("%+v, lost %+v (%s)", ua, ua.Lost, s.kinds())
	}
}
