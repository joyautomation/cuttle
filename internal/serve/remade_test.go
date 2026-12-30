package serve

// A unit that main was without for a while, and that is there again: as it was, or as another one.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

// history is what the repo says of every version since c1: whether the unit was deleted in
// between, and whether its files are others now.
func (s *savedHost) history(gone, differ bool, err error) {
	s.h.Deleted = func(_ context.Context, from, to, unit string) (bool, error) {
		return gone && from == "c1" && to != "c1" && unit == "u", err
	}
	s.h.Changes = func(context.Context, string, string) (map[string][]string, error) {
		if differ {
			return map[string][]string{"u": {"nautilus.yaml"}}, nil
		}
		return map[string][]string{"u": {"README.md"}, "": {"system.yaml"}, "w": {"nautilus.yaml"}}, nil
	}
}

// wasDeleted is a unit that ran c1, saved stateA there, and was deleted.
func (s *savedHost) wasDeleted() {
	s.t.Helper()
	s.runsA()
	if err := s.h.Stop("u"); err != nil {
		s.t.Fatal(err)
	}
	if s.saved() != stateA {
		s.t.Fatalf("saved %s", s.saved())
	}
}

func TestAUnitThatIsMadeAgain(t *testing.T) {
	for name, c := range map[string]struct {
		gone, differ bool
		err          error
		fresh        bool
	}{
		"another unit":     {gone: true, differ: true, fresh: true},
		"back as it was":   {gone: true},
		"never deleted":    {differ: true},
		"it can't be told": {gone: true, differ: true, err: errors.New("cut off")},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSavedHost(t)
			s.wasDeleted()
			s.history(c.gone, c.differ, c.err)
			remade, written := s.h.DownSaved(s.h.Ctx, "u", "c3", "c3")
			if remade != c.fresh || time.Since(written) > time.Minute {
				t.Errorf("before the start: %v, written %v", remade, written)
			}
			ua := s.apply("c3", "", nil)
			if !ua.OK || !s.hasCopy(stateA) {
				t.Fatalf("%+v (%s)", ua, s.kinds())
			}
			if !c.fresh {
				if s.has() != stateA || s.saved() != stateA {
					t.Fatalf("started on %s, saved %s", s.has(), s.saved())
				}
				return
			}
			want := map[string]string{contract.LostGone: "Pulses SP", contract.LostRemade: ""}
			if s.has() != freshStart || !reflect.DeepEqual(kindsOf(ua.Lost), want) || ua.Stays != nil {
				t.Fatalf("started on %s, lost %+v, stays %+v", s.has(), ua.Lost, ua.Stays)
			}
			// What it saves itself is its own, at each later start of its process and of Cuttle.
			s.saves(stateB)
			s.h.SaveRetain()
			s.h.setAside("u", "c3", true)
			if s.saved() != stateB {
				t.Fatalf("saved %q", s.saved())
			}
			s.again()
			s.history(true, true, nil)
			if ua := s.apply("c3", "", nil); !ua.OK || s.has() != stateB {
				t.Fatalf("%+v, started on %s", ua, s.has())
			}
		})
	}
}

// The old file goes once the new unit runs, also when that never saves.
func TestTheFileOfADeletedUnitGoes(t *testing.T) {
	s := newSavedHost(t)
	s.wasDeleted()
	s.history(true, true, nil)
	if _, err := s.h.StartKeep(s.h.Ctx, "u", "c3", false); err != nil {
		t.Fatal(err)
	}
	s.setAsideNow()
	if !s.hasCopy(stateA) {
		t.Fatalf("no copy: %s", s.kinds())
	}
}

// Cuttle died before the old file was gone. The next start finds out again whose it is.
func TestACrashWhileAUnitIsMadeAgain(t *testing.T) {
	for _, step := range []string{"copied", "recorded", "aside copied"} {
		t.Run(step, func(t *testing.T) {
			s := newSavedHost(t)
			s.wasDeleted()
			s.history(true, true, nil)
			if step == "aside copied" {
				if _, err := s.h.StartKeep(s.h.Ctx, "u", "c3", false); err != nil {
					t.Fatal(err)
				}
				s.setAsideNow()
				s.leftover(stateA) // the disk as it was at that step
			} else {
				func() {
					defer func() { recover() }()
					onStep(t, step, func() { panic("died") })
					s.h.StartKeep(s.h.Ctx, "u", "c3", false)
				}()
			}
			if s.saved() != stateA {
				t.Fatalf("saved %q", s.saved())
			}
			s.again()
			s.history(true, true, nil)
			ua := s.apply("c3", "", nil)
			if !ua.OK || s.has() != freshStart || !s.hasCopy(stateA) || kindsOf(ua.Lost)[contract.LostGone] != "Pulses SP" {
				t.Fatalf("%+v, started on %s, lost %+v (%s)", ua, s.has(), ua.Lost, s.kinds())
			}
		})
	}
}

// One that an older Cuttle started with the old values has worked with them since: they are its own.
func TestAnUpdateTakesNoValuesFromAUnitThatRan(t *testing.T) {
	s := newSavedHost(t)
	s.wasDeleted()
	if ua := s.apply("c3", "", nil); !ua.OK || s.has() != stateA {
		t.Fatalf("%+v, started on %s", ua, s.has())
	}
	s.again()
	s.history(true, true, nil)
	if ua := s.apply("c3", "", nil); !ua.OK || s.has() != stateA || s.saved() != stateA {
		t.Fatalf("%+v, started on %s, saved %q", ua, s.has(), s.saved())
	}
}

// Without a copy of them the old values aren't left out: they would be gone.
func TestAUnitMadeAgainWithoutACopy(t *testing.T) {
	s := newSavedHost(t)
	s.wasDeleted()
	s.history(true, true, nil)
	testHookWrite = func(path string) error {
		if strings.Contains(path, "u.before") && !strings.Contains(path, kindNoCopy) {
			return errors.New("no room")
		}
		return nil
	}
	defer func() { testHookWrite = func(string) error { return nil } }()
	if _, err := s.h.StartKeep(s.h.Ctx, "u", "c3", false); err != nil {
		t.Fatal(err)
	}
	if s.has() != stateA || s.saved() != stateA {
		t.Fatalf("started on %s, saved %q (%s)", s.has(), s.saved(), s.kinds())
	}
}

// An instance that was off while the unit was deleted and made again goes from the one to the other,
// which fails: the old unit is back with its values.
func TestARollBackFromAUnitMadeAgain(t *testing.T) {
	for _, saves := range []bool{true, false} {
		s := newSavedHost(t)
		s.runsA()
		s.history(true, true, nil)
		if saves {
			s.failedSaves()
		}
		ua := s.apply("c2", "c1", nil)
		if !ua.RolledBack || ua.Commit != "c1" || s.has() != stateA {
			t.Fatalf("saves %v: %+v, runs on %s (%s)", saves, ua, s.has(), s.kinds())
		}
		if _, err := os.Lstat(s.h.retainPath("u")); err != nil {
			t.Error(err)
		}
	}
}

// The result goes by what the start did, whatever git says by then.
func TestTheResultOfAUnitMadeAgainIsThatOfItsStart(t *testing.T) {
	for _, fails := range []string{"at the start", "after it"} {
		s := newSavedHost(t)
		s.wasDeleted()
		s.history(true, true, nil)
		deleted, asked := s.h.Deleted, 0
		s.h.Deleted = func(ctx context.Context, from, to, unit string) (bool, error) {
			if asked++; (asked == 1) == (fails == "at the start") {
				return false, errors.New("too slow")
			}
			return deleted(ctx, from, to, unit)
		}
		ua := s.apply("c3", "", nil)
		_, remade := kindsOf(ua.Lost)[contract.LostRemade]
		if fresh := fails == "after it"; !ua.OK || (s.has() == freshStart) != fresh || remade != fresh {
			t.Errorf("git fails %s: started on %s, lost %+v", fails, s.has(), ua.Lost)
		}
	}
}

// Cuttle died before the first result, and the new unit had saved values by then: those are its own. The
// result that comes now still says what was set aside, or that this can't be told.
func TestAUnitMadeAgainKeepsWhatItSavedBeforeTheResult(t *testing.T) {
	for _, fails := range []error{nil, errors.New("too slow")} {
		s := newSavedHost(t)
		s.wasDeleted()
		s.history(true, true, nil)
		if _, err := s.h.StartKeep(s.h.Ctx, "u", "c3", false); err != nil {
			t.Fatal(err)
		}
		s.setAsideNow()
		s.saves(stateB)
		s.h.SaveRetain()
		s.again()
		s.history(true, true, fails)
		ua := s.apply("c3", "", nil)
		want := map[string]string{contract.LostGone: "Pulses SP", contract.LostRemade: ""}
		if fails != nil {
			want = map[string]string{contract.LostNotCompared: ""}
		}
		if !ua.OK || s.has() != stateB || !reflect.DeepEqual(kindsOf(ua.Lost), want) {
			t.Errorf("%v: %+v, started on %s, lost %+v", fails, ua, s.has(), ua.Lost)
		}
		if fails == nil {
			continue
		}
		// That wasn't kept: once git answers, the next start says it.
		s.again()
		s.history(true, true, nil)
		ua = s.apply("c3", "", nil)
		if _, remade := kindsOf(ua.Lost)[contract.LostRemade]; !ua.OK || !remade {
			t.Errorf("git answers again: %+v, lost %+v", ua, ua.Lost)
		}
	}
}

// A roll-back that comes too late for the copy goes on with what the version that failed left, here too:
// the result names what differs, and the old values are still in the copy.
func TestALateRollBackFromAUnitMadeAgain(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.history(true, true, nil)
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.h.StartKeep(s.h.Ctx, "u", "c2", false); err != nil {
		t.Fatal(err)
	}
	s.setAsideNow()
	s.copiesAge(3 * time.Hour)
	s.again()
	s.history(true, true, nil)
	ua := s.apply("c2", "", map[string]string{"u": "c1"})
	if u := ua.Undone; !ua.RolledBack || s.has() != freshStart || !s.hasCopy(stateA) || u == nil || u.Back || !strings.Contains(fmt.Sprint(u.Lines), "SP") {
		t.Errorf("%+v, undone %+v, started on %s (%s)", ua, ua.Undone, s.has(), s.kinds())
	}
}
