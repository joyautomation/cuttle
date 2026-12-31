package serve

// What a start writes down beside its copy, and what a roll-back makes of it.

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
)

// without removes the unit's files of one kind beside the copies.
func (s *savedHost) without(ext string) {
	s.t.Helper()
	all, _ := filepath.Glob(filepath.Join(s.h.beforeDir("u"), "*"+ext))
	if len(all) == 0 {
		s.t.Fatalf("no %s is there (%s)", ext, s.kinds())
	}
	for _, p := range all {
		os.Remove(p)
	}
}

func hasLine(l *contract.Lost, kind string) bool {
	return l != nil && slices.ContainsFunc(l.Lines, func(l contract.UndoneLine) bool { return l.Kind == kind })
}

// On an instance that follows another the files of a version that was cut off can't be had any more.
func TestARollBackAsksForNoFilesOfTheVersionsBetween(t *testing.T) {
	for name, c := range map[string]struct {
		place bool   // the one between has a place
		note  string // what became of what its start wrote down
		own   bool
	}{
		"a place":              {true, "", true},
		"none":                 {false, "", true},
		"a place, no note":     {true, "gone", false},
		"none, no note":        {false, "gone", false},
		"a place, a bad note":  {true, "bad", false},
		"none, a note of old":  {false, "old", false},
		"a place, note of old": {true, "old", false},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			if c.place {
				s.cutOff("c5", stateB)
			} else {
				s.bare("", "c5")
				s.dead("c5", "c1", "c5")
			}
			n := s.h.newest("u")
			switch c.note {
			case "gone":
				s.without(".start")
			case "bad":
				os.WriteFile(s.h.notePath("u", n.n), []byte(`{"commit":"c5","fr`), 0o600)
			case "old":
				os.WriteFile(s.h.notePath("u", n.n), []byte(`{"commit":"c5","from":"c1","remade":false}`), 0o600)
			}
			s.bare("c5")
			ua := s.back()
			switch {
			case c.own && c.place:
				s.ownValues(ua)
			case c.own:
				if !ua.RolledBack || s.has() != stateA {
					t.Errorf("%+v, undone %+v, started on %s", ua, ua.Undone, s.has())
				}
			case c.place:
				s.othersValues(ua, "c5", "SP")
			default:
				s.initial(name, ua, "SP")
			}
		})
	}
}

// Its files can still be read where every version can: a note of an older Cuttle, or none, changes nothing.
func TestARollBackWithoutANoteAsksForTheFiles(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.cutOff("c5", stateB)
	s.without(".start")
	s.ownValues(s.back())
}

// A start of the same version again writes down what an older Cuttle didn't.
func TestASecondStartNotesThePlace(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.cutOff("c5", stateB)
	s.without(".start")
	s.cutOff("c5", stateB)
	if n := s.h.noteOf("u", s.h.newest("u")); n.Place != placeYes || n.inDoubt() || n.Well {
		t.Fatalf("%+v", n)
	}
	s.bare("c5")
	s.ownValues(s.back())
}

// Its list is gone or could never be made: that it was well is enough.
func TestThatAVersionWasWellIsNoted(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	if ua := s.apply("c5", "c1", nil); !ua.OK {
		t.Fatalf("%+v", ua)
	}
	s.saves(stateB)
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	s.without(".lost")
	s.again()
	s.othersValues(s.back(), "c5", "SP")
}

// An older Cuttle didn't note it. Then its list says that it had a result.
func TestAListOfAnOlderCuttleIsAResult(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	if ua := s.apply3(stateB, ""); !ua.OK {
		t.Fatalf("%+v", ua)
	}
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	s.without(".start")
	if _, ok := s.h.readLost("u", s.h.newest("u").n); !ok {
		t.Fatal("this shows nothing: it has no list")
	}
	s.again()
	s.othersValues(s.back(), "c3", "SP")
}

// There is room for the small note, and none for a copy of what is saved now: that stays.
func TestNoRoomForACopyOfWhatIsSavedNow(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.cutOff("c5", stateB)
	testHookWrite = func(path string) error {
		if n := filepath.Base(path); n == trialFile || strings.HasSuffix(n, "."+kindFailed+".json") {
			return errFull
		}
		return nil
	}
	t.Cleanup(func() { testHookWrite = func(string) error { return nil } })
	u, _, err := s.h.StartBack(s.h.Ctx, "u", "c1", reconcile.Kept{})
	if err != nil || s.has() != stateB || lineOf(u, contract.UndoneOthers) == nil {
		t.Errorf("%+v %v, started on %s (%s)", u, err, s.has(), s.kinds())
	}
}

// The roll-back came before the failed version had a copy, so it made one from before a start itself.
func TestWhatARollBackSaidIsNotSaidAgain(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c3")
	s.dead("c3", "c1", "c3")
	u, _, err := s.h.StartBack(s.h.Ctx, "u", "c6", reconcile.Kept{})
	if err != nil || lineOf(u, contract.UndoneInitial) == nil || !strings.Contains(s.kinds(), "c3>c6 "+kindStart) {
		t.Fatalf("%+v %v (%s)", u, err, s.kinds())
	}
	if ua := s.apply("c5", "c6", nil); !ua.OK || hasLine(ua.Lost, contract.LostAside) {
		t.Errorf("%+v, lost %+v", ua, ua.Lost)
	}
}

// Nor is one that said nothing taken for one that did.
func TestARollBackThatSaidNothingHidesNothing(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c3")
	s.dead("c3", "c1", "c3")
	s.cutOff("c5", stateB, "c3")
	u, _, err := s.h.StartBack(s.h.Ctx, "u", "c5", reconcile.Kept{})
	if err != nil || u != nil {
		t.Fatalf("%+v %v", u, err)
	}
	if ua := s.apply("c4", "c5", nil); !ua.OK || !hasLine(ua.Lost, contract.LostAside) {
		t.Errorf("%+v, lost %+v", ua, ua.Lost)
	}
}

// damage cuts the copy off that from's values are in.
func (s *savedHost) damage(from string) {
	s.t.Helper()
	for _, c := range s.h.copies("u") {
		if c.from == from && c.size > 0 {
			if err := os.WriteFile(filepath.Join(s.h.beforeDir("u"), c.name), []byte(`{"tags":{"SP":7`), 0o600); err != nil {
				s.t.Fatal(err)
			}
			return
		}
	}
	s.t.Fatalf("no copy of %s (%s)", from, s.kinds())
}

func TestADamagedCopyIsNotPutBack(t *testing.T) {
	wants := func(t *testing.T, s *savedHost, ua contract.UnitApply, by string, back bool) {
		t.Helper()
		l := lineOf(ua.Undone, contract.UndoneOthers)
		if !ua.RolledBack || s.has() != stateB || l == nil || strings.Join(l.Names, " ") != by || lineOf(ua.Undone, contract.UndoneOwn) == nil || ua.Undone.Back != back {
			t.Errorf("%+v, undone %+v, started on %s (%s)", ua, ua.Undone, s.has(), s.kinds())
		}
	}
	t.Run("past one that was cut off", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsA()
		s.cutOff("c5", stateB)
		s.damage("c1")
		wants(t, s, s.back(), "c5", true) // what that one had saved is
	})
	t.Run("an ordinary roll-back", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsA()
		s.failedSaves()
		copied := testHookStep
		testHookStep = func(at string) {
			if copied(at); at == "copied" && s.h.newest("u").to == "c2" {
				s.damage("c1")
			}
		}
		wants(t, s, s.apply("c2", "c1", nil), "c2", false)
	})
	t.Run("the failed one has no place", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsA()
		s.bare("", "c3", "c2")
		s.dead("c3", "c1", "c3", "c2")
		s.damage("c1")
		ua := s.back()
		if !ua.RolledBack || s.has() != freshStart || lineOf(ua.Undone, contract.UndoneInitial) == nil || lineOf(ua.Undone, contract.UndoneUnknown) == nil {
			t.Errorf("%+v, undone %+v, started on %s", ua, ua.Undone, s.has())
		}
	})
}

// X's copy goes back whole, and Y had changed nothing: the values are back all the same.
func TestACopyThatIsBackIsSaidToBe(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.cutOff("c5", stateB)
	s.copiesAge(11 * time.Minute)
	ua := s.back()
	s.othersValues(ua, "c5", "SP")
	if !ua.Undone.Back {
		t.Errorf("%+v", ua.Undone)
	}
}

// What V runs with is the copy that was put back, not what Y made of it.
func TestTheOwnValuesAreHeldAgainstWhatIsBack(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.cutOff("c5", stateB)
	s.copiesAge(11 * time.Minute)
	s.failedSavesThis(stateA)
	ua := s.back()
	s.othersValues(ua, "c5", "SP")
	if !ua.Undone.Back || !s.hasCopy(stateA) {
		t.Errorf("%+v (%s)", ua.Undone, s.kinds())
	}
}

// The note that says what is put back can't be written: the unit goes on with the failed one's values.
func TestNoRoomForThePutBacksNote(t *testing.T) {
	for _, cut := range []bool{false, true} {
		t.Run(fmt.Sprint("one was cut off before: ", cut), func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			prev := "c1"
			if cut {
				s.cutOff("c5", `{"tags":{"SP":1}}`)
				prev = ""
			}
			testHookWrite = func(path string) error {
				if filepath.Base(path) == noteFile {
					return errFull
				}
				return nil
			}
			t.Cleanup(func() { testHookWrite = func(string) error { return nil } })
			s.failedSaves()
			ua := s.apply("c2", prev, map[string]string{"u": "c1"})
			whose, own := lineOf(ua.Undone, contract.UndoneOthers), lineOf(ua.Undone, contract.UndoneOwn)
			if !ua.RolledBack || s.has() != stateB || ua.Undone.Back || whose == nil || strings.Join(whose.Names, " ") != "c2" || own == nil || !slices.Contains(own.Names, "SP") {
				t.Errorf("%+v, undone %+v, started on %s (%s)", ua, ua.Undone, s.has(), s.kinds())
			}
		})
	}
}

// c6 had saved nothing when the failed version started. What the unit had before that is in a copy.
func TestARollBackToOneThatHadSavedNothing(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c3")
	s.dead("c3", "c1", "c3")
	if ua := s.apply("c6", "", nil); !ua.OK {
		t.Fatalf("%+v", ua)
	}
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	os.Remove(s.h.retainPath("u"))
	s.failedSaves()
	s.initial("nothing saved", s.apply("c2", "", map[string]string{"u": "c6"}), "SP")
}

// The version before took everything over: there is nothing to repeat.
func TestAResultWithoutLossesIsNotRepeated(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	if ua := s.apply3(stateA, ""); !ua.OK || ua.Lost != nil {
		t.Fatalf("%+v, lost %+v", ua, ua.Lost)
	}
	if _, ok := s.h.readLost("u", s.h.newest("u").n); !ok {
		t.Fatal("this shows nothing: it has no list")
	}
	if l := s.h.saidBefore("u", savedCopy{n: s.h.newest("u").n + 1, from: "c3", to: "c4"}); l != nil {
		t.Errorf("%+v", l)
	}
	s.again()
	s.h.Repeat = true
	if ua := s.apply("c4", "", nil); !ua.OK || hasLine(ua.Lost, contract.LostBefore) {
		t.Errorf("%+v, lost %+v", ua, ua.Lost)
	}
}

// Without a copy, and with nothing set aside, there is no list to keep.
func TestNoListWithoutACopyOfNothing(t *testing.T) {
	s := newSavedHost(t)
	on := true
	full(t, &on)
	onStep(t, "recorded", func() { on = false })
	if ua := s.apply("c5", "", nil); !ua.OK || !ua.NoCopy || ua.Lost != nil {
		t.Fatalf("%+v, lost %+v", ua, ua.Lost)
	}
	if all, _ := filepath.Glob(filepath.Join(s.h.beforeDir("u"), "*.lost")); len(all) != 0 {
		t.Errorf("lists %v", all)
	}
}

// Empty copies from before the last ones with values go with the copy that they came after.
func TestEmptyCopiesGoWithTheirCopyWithValues(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	values := func(i int) {
		name := nextCopy(s.h.copies("u"), "v", fmt.Sprint("w", i), kindStart, time.Now())
		if err := os.WriteFile(filepath.Join(s.h.beforeDir("u"), name), []byte(stateA), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	values(0)
	s.keep("e1", "e2", kindStart)
	for i := range keepCopies {
		values(i + 1)
		if i == 0 {
			s.keep("e3", "e4", kindStart)
		}
	}
	s.h.prune("u")
	if got := s.kinds(); strings.Contains(got, "e1>e2") || !strings.Contains(got, "e3>e4") || strings.Contains(got, "v>w0") || !strings.Contains(got, "v>w1") {
		t.Errorf("copies %s", got)
	}
}
