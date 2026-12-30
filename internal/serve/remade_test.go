package serve

// A unit that main was without for a while, and that is there again: as it was, or as another one.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
)

// history is what the repo says of every version since c1: whether the unit was deleted in
// between, and whether its files are others now.
func (s *savedHost) history(gone, differ bool, err error) {
	s.h.Gaps = func(_ context.Context, from, to, unit string) ([]reconcile.Gap, error) {
		if gone && from == "c1" && to != "c1" && unit == "u" {
			return []reconcile.Gap{{Before: "c1", Back: to}}, err
		}
		return nil, err
	}
	s.h.Changes = func(context.Context, string, string) (map[string][]string, error) {
		if differ {
			return map[string][]string{"u": {"nautilus.yaml"}}, nil
		}
		return map[string][]string{"u": {"README.md"}, "": {"lib/shared.st"}, "w": {"nautilus.yaml"}}, nil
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
			remade, written := s.h.SavedByEarlier(s.h.Ctx, "u", "c3", "c3")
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
				s.asideNoted()
				s.leftover(stateA) // the disk as it was at that step
				if err := s.h.writeNote("u", 2, startNote{Commit: "c3", From: "c1", Remade: true}); err != nil {
					t.Fatal(err)
				}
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
	n := s.h.newest("u").n
	os.Remove(s.h.notePath("u", n)) // that one writes none
	// Nor does it go by one that is there from another start.
	for _, note := range []startNote{{}, {Commit: "c2", From: "c1", Remade: true}, {Commit: "c3", From: "c2", Remade: true}} {
		if note.Remade {
			if err := s.h.writeNote("u", n, note); err != nil {
				t.Fatal(err)
			}
		}
		s.again()
		s.history(true, true, nil)
		if ua := s.apply("c3", "", nil); !ua.OK || s.has() != stateA || s.saved() != stateA {
			t.Fatalf("%+v: %+v, started on %s, saved %q", note, ua, s.has(), s.saved())
		}
	}
}

// What the new unit saved before the old file was set aside is its own: that stays, also when Cuttle
// dies right then.
func TestAUnitMadeAgainThatSavesFirst(t *testing.T) {
	for _, dies := range []bool{false, true} {
		s := newSavedHost(t)
		s.wasDeleted()
		s.history(true, true, nil)
		func() {
			defer func() { recover() }()
			onStep(t, "recorded", func() {
				s.leftover(stateB)
				if dies {
					panic("died")
				}
			})
			s.h.StartKeep(s.h.Ctx, "u", "c3", false)
		}()
		if !dies {
			for i := 0; !s.h.noteOf("u", s.h.newest("u")).Aside; i++ {
				if i == 1000 {
					t.Fatal("it isn't written down")
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		if s.saved() != stateB || !s.hasCopy(stateA) {
			t.Fatalf("dies %v: saved %q (%s)", dies, s.saved(), s.kinds())
		}
		if !dies {
			continue
		}
		s.again()
		s.history(true, true, nil)
		if ua := s.apply("c3", "", nil); !ua.OK || s.has() != stateB {
			t.Errorf("%+v, started on %s (%s)", ua, s.has(), s.kinds())
		}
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

// The result goes by what the start did, whatever git says by then. The start asks twice, and when it
// can't be told the result says so: the card may have said something else.
func TestTheResultOfAUnitMadeAgainIsThatOfItsStart(t *testing.T) {
	for name, c := range map[string]struct {
		fails func(asked int) bool
		fresh bool
	}{
		"at the start": {fails: func(n int) bool { return n <= 2 }},
		"once":         {fails: func(n int) bool { return n == 1 }, fresh: true},
		"after it":     {fails: func(n int) bool { return n > 1 }, fresh: true},
	} {
		s := newSavedHost(t)
		s.wasDeleted()
		s.history(true, true, nil)
		gaps, asked := s.h.Gaps, 0
		s.h.Gaps = func(ctx context.Context, from, to, unit string) ([]reconcile.Gap, error) {
			if asked++; c.fails(asked) {
				return nil, errors.New("too slow")
			}
			return gaps(ctx, from, to, unit)
		}
		ua := s.apply("c3", "", nil)
		_, remade := kindsOf(ua.Lost)[contract.LostRemade]
		_, untold := kindsOf(ua.Lost)[contract.LostUntold]
		if !ua.OK || (s.has() == freshStart) != c.fresh || remade != c.fresh || untold == c.fresh {
			t.Errorf("git fails %s: started on %s, lost %+v", name, s.has(), ua.Lost)
		}
		if c.fresh {
			continue
		}
		// It ran with those values, so they are its own from here on, also when they are as they were and
		// git answers again. A result that wasn't kept says it once more.
		os.Remove(s.h.lostPath("u", s.h.newest("u").n))
		s.again()
		s.history(true, true, nil)
		ua = s.apply("c3", "", nil)
		if _, untold := kindsOf(ua.Lost)[contract.LostUntold]; !ua.OK || s.has() != stateA || !untold {
			t.Errorf("at the next start: started on %s, lost %+v", s.has(), ua.Lost)
		}
	}
}

// What a start decided can't be written down, or no copy made: then nothing is left out, and it is said.
func TestAUnitMadeAgainOnAFullDisk(t *testing.T) {
	for _, full := range []string{".start", kindStart + ".json", ""} {
		s := newSavedHost(t)
		s.wasDeleted()
		s.history(true, true, nil)
		testHookWrite = func(path string) error {
			if strings.Contains(path, "u.before") && strings.HasSuffix(path, full) && !strings.Contains(path, kindNoCopy) {
				return errors.New("no room")
			}
			return nil
		}
		ua := s.apply("c3", "", nil)
		testHookWrite = func(string) error { return nil }
		if _, untold := kindsOf(ua.Lost)[contract.LostUntold]; !ua.OK || s.has() != stateA || !untold {
			t.Errorf("no room for %q: started on %s, lost %+v (%s)", full, s.has(), ua.Lost, s.kinds())
		}
	}
}

// Cuttle died before the first result, and the new unit had saved values by then: those are its own, even
// if somebody entered all the old ones again. The result that comes now still says what was set aside.
func TestAUnitMadeAgainKeepsWhatItSavedBeforeTheResult(t *testing.T) {
	for _, saved := range []string{stateB, stateA} {
		s := newSavedHost(t)
		s.wasDeleted()
		s.history(true, true, nil)
		if _, err := s.h.StartKeep(s.h.Ctx, "u", "c3", false); err != nil {
			t.Fatal(err)
		}
		s.asideNoted()
		s.saves(saved)
		s.h.SaveRetain()
		s.again()
		s.history(true, true, errors.New("not asked any more"))
		ua := s.apply("c3", "", nil)
		want := map[string]string{contract.LostGone: "Pulses SP", contract.LostRemade: ""}
		if !ua.OK || s.has() != saved || !reflect.DeepEqual(kindsOf(ua.Lost), want) {
			t.Errorf("%+v, started on %s, lost %+v", ua, s.has(), ua.Lost)
		}
	}
}

// asideNoted waits until the old values are out of the way, and that is written down.
func (s *savedHost) asideNoted() {
	s.t.Helper()
	s.setAsideNow()
	for range 1000 {
		if s.h.noteOf("u", s.h.newest("u")).Aside {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.t.Fatal("it isn't written down")
}

// revertHistory: c1 is the old unit, c2 and c3 the one that was made again, c4 the old one back.
func (s *savedHost) revertHistory() {
	s.h.Gaps = func(_ context.Context, from, to, _ string) ([]reconcile.Gap, error) {
		all := []reconcile.Gap{{Before: "c1", Back: "c2"}, {Before: "c3", Back: "c4"}}
		if from != "c1" {
			all = all[1:]
		}
		if to != "c4" {
			all = all[:len(all)-1]
		}
		return all, nil
	}
	old := func(c string) bool { return c == "c1" || c == "c4" }
	s.h.Changes = func(_ context.Context, from, to string) (map[string][]string, error) {
		if old(from) == old(to) {
			return nil, nil
		}
		return map[string][]string{"u": {"nautilus.yaml"}}, nil
	}
}

// backToA checks that the failed unit left nothing behind: another try of it starts from its initial
// values, and the old unit, once it is back, on what it had. The card says so before.
func (s *savedHost) backToA(what string) {
	s.t.Helper()
	if s.saved() != stateA || wrote(s.h.copies("u")) != "c1" {
		s.t.Fatalf("%s: saved %q (%s)", what, s.saved(), s.kinds())
	}
	for _, c := range []string{"c3", "c4"} {
		if remade, _ := s.h.SavedByEarlier(s.h.Ctx, "u", c, c); remade != (c == "c3") {
			s.t.Errorf("%s: the card of %s: %v", what, c, remade)
		}
	}
}

// startedOn sends what the unit has once it runs commit, "" when it doesn't come to that.
func (s *savedHost) startedOn(commit string, seen chan<- string) {
	onStep(s.t, "copied", func() {
		h := s.h
		go func() {
			got := ""
			for range 300 {
				if h.Running()["u"] == commit {
					if got = s.has(); got != "" {
						break
					}
				}
				time.Sleep(2 * time.Millisecond)
			}
			seen <- got
		}()
	})
}

// told is what the result says of the values from before. The stand-in naut doesn't save on its own what
// it was given, so that it couldn't compare them is left out.
func told(l *contract.Lost) string {
	kinds := kindsOf(l)
	delete(kinds, contract.LostNotCompared)
	return strings.Join(slices.Sorted(maps.Keys(kinds)), " ")
}

const toldRemade = contract.LostGone + " " + contract.LostRemade

func TestAUnitMadeAgainThatFailsGivesTheValuesBack(t *testing.T) {
	for _, saves := range []bool{false, true} {
		s := newSavedHost(t)
		s.wasDeleted()
		s.revertHistory()
		for i := range 2 { // the second try is found out anew
			seen := make(chan string, 1)
			if saves {
				s.failedSaves()
			} else {
				s.startedOn("c2", seen)
			}
			if ua := s.apply("c2", "", nil); ua.OK || ua.RolledBack {
				t.Fatalf("try %d: %+v", i, ua)
			}
			if !saves {
				if got := <-seen; got != freshStart {
					t.Fatalf("try %d: started on %s", i, got)
				}
			}
			s.backToA("after the failure")
			if saves && !s.hasCopy(stateB) {
				t.Errorf("what the failed one saved is gone: %s", s.kinds())
			}
		}
		if ua := s.apply("c4", "", nil); !ua.OK || s.has() != stateA || told(ua.Lost) != "" {
			t.Errorf("the old unit is back: %+v, started on %s, lost %+v", ua, s.has(), ua.Lost)
		}
		if notes, _ := filepath.Glob(filepath.Join(s.h.beforeDir("u"), "*.start")); len(notes) == 0 || len(notes) > len(s.h.copies("u")) {
			t.Errorf("notes of starts that are over: %v (%s)", notes, s.kinds())
		}
	}
}

// git couldn't tell at the first start, so the unit started with what is saved, and failed: that is back as
// before the start, whether the unit is another one or not. So a revert of the deletion, held against the
// version that saved it, starts on it.
func TestAStartThatCouldNotTellAndFailsGivesTheValuesBack(t *testing.T) {
	for _, another := range []bool{true, false} {
		for _, saves := range []bool{false, true} {
			what := fmt.Sprintf("another unit %v, saves %v", another, saves)
			s := newSavedHost(t)
			s.wasDeleted()
			for range 2 {
				s.revertHistory()
				s.h.Gaps = func(context.Context, string, string, string) ([]reconcile.Gap, error) {
					return nil, errors.New("too slow")
				}
				seen := make(chan string, 1)
				if saves {
					s.failedSaves()
				} else {
					s.startedOn("c2", seen)
				}
				ua := s.apply("c2", "", nil)
				if ua.OK || ua.RolledBack || !strings.Contains(ua.Error, "are back in their place") {
					t.Fatalf("%s: %+v", what, ua)
				}
				if !saves {
					if got := <-seen; got != stateA {
						t.Fatalf("%s: started on %s", what, got)
					}
				}
				if s.saved() != stateA || wrote(s.h.copies("u")) != "c1" {
					t.Fatalf("%s: saved %q (%s)", what, s.saved(), s.kinds())
				}
				if saves && !s.hasCopy(stateB) {
					t.Errorf("%s: what the failed one saved is gone: %s", what, s.kinds())
				}
			}
			if another {
				s.revertHistory()
				s.backToA(what)
			} else {
				s.history(false, true, nil)
			}
			if remade, _ := s.h.SavedByEarlier(s.h.Ctx, "u", "c4", "c4"); remade {
				t.Errorf("%s: the card of the next one says that it starts from its initial values", what)
			}
			if ua := s.apply("c4", "", nil); !ua.OK || s.has() != stateA || told(ua.Lost) != "" {
				t.Errorf("%s: the next one: %+v, started on %s, lost %+v", what, ua, s.has(), ua.Lost)
			}
		}
	}
}

// An ordinary change of a unit that is down, of which that is known: what the failed version left stays.
func TestAnOrdinaryStartThatFailsGivesNothingBack(t *testing.T) {
	s := newSavedHost(t)
	s.wasDeleted()
	s.history(false, true, nil)
	s.failedSaves()
	ua := s.apply("c2", "", nil)
	if ua.OK || strings.Contains(ua.Error, "back in their place") || s.saved() != stateB || wrote(s.h.copies("u")) != "c2" || !s.hasCopy(stateA) {
		t.Errorf("%+v, saved %q (%s)", ua, s.saved(), s.kinds())
	}
}

// A first start whose process never came up changes nothing: the old values are still there, and the next
// try, or the old unit once it is back, gets what the card says.
func TestAUnitMadeAgainWhoseProcessCannotStart(t *testing.T) {
	for next, want := range map[string][2]string{"c3": {freshStart, toldRemade}, "c4": {stateA, ""}} {
		s := newSavedHost(t)
		s.wasDeleted()
		s.revertHistory()
		pool := s.h.Sup.Pool
		onStep(t, "copied", func() { s.h.Sup.Pool = nil })
		if ua := s.apply("c3", "", nil); ua.OK || ua.RolledBack {
			t.Fatalf("%+v", ua)
		}
		s.h.Sup.Pool = pool
		s.backToA("after the start that failed")
		if ua := s.apply(next, "", nil); !ua.OK || [2]string{s.has(), told(ua.Lost)} != want {
			t.Errorf("%s: %+v, started on %s, lost %+v (%s)", next, ua, s.has(), ua.Lost, s.kinds())
		}
	}
}

// Cuttle dies while the values are put back, or before the version was found to be sick.
func TestACrashWhileTheValuesAreGivenBack(t *testing.T) {
	for _, step := range []string{"recorded", "aside", "noted", "set aside", "put back"} {
		for _, next := range []string{"c2", "c4"} {
			if next == "c4" && (step == "recorded" || step == "aside") {
				continue // the new unit's start is the last word then
			}
			t.Run(step+" "+next, func(t *testing.T) {
				s := newSavedHost(t)
				s.wasDeleted()
				s.revertHistory()
				if step == "aside" {
					if _, err := s.h.StartKeep(s.h.Ctx, "u", "c2", false); err != nil {
						t.Fatal(err)
					}
					s.asideNoted()
					s.saves(stateB)
					s.h.SaveRetain()
				} else {
					func() {
						defer func() {
							if recover() == nil {
								t.Fatal("it didn't die")
							}
						}()
						onStep(t, step, func() { panic("died") })
						s.apply("c2", "", nil)
					}()
				}
				s.again()
				s.revertHistory()
				ua := s.apply(next, "", nil)
				if next == "c4" {
					if !ua.OK || s.has() != stateA {
						t.Fatalf("%+v, started on %s (%s)", ua, s.has(), s.kinds())
					}
					return
				}
				if ua.OK {
					t.Fatalf("%+v", ua)
				}
				s.backToA("after the next start")
			})
		}
	}
}

// What people did with the new unit stays: once it was well, or when it is long since it was tried first.
// That also goes for one of which its start couldn't tell what it is.
func TestAUnitMadeAgainThatRanKeepsItsValues(t *testing.T) {
	for _, why := range []string{"it was well", "long ago", "it was well, untold", "long ago, untold"} {
		s := newSavedHost(t)
		s.wasDeleted()
		s.revertHistory()
		why, untold := strings.CutSuffix(why, ", untold")
		if untold {
			s.h.Gaps = func(context.Context, string, string, string) ([]reconcile.Gap, error) {
				return nil, errors.New("too slow")
			}
		}
		if why == "it was well" {
			if ua := s.apply("c3", "", nil); !ua.OK {
				t.Fatalf("%+v", ua)
			}
		} else if _, err := s.h.StartKeep(s.h.Ctx, "u", "c3", false); err != nil {
			t.Fatal(err)
		}
		if n := s.h.noteOf("u", s.h.newest("u")); n.Untold != untold || n.Remade == untold {
			t.Fatalf("%s, untold %v: noted %+v", why, untold, n)
		}
		if !untold {
			s.asideNoted()
		}
		s.saves(stateB)
		s.h.SaveRetain()
		if why == "long ago" {
			s.copiesAge(3 * time.Hour)
		}
		s.again()
		s.revertHistory()
		s.r.Host = sickHost{s.h, map[string]bool{"c3": true}}
		s.r.HealthWait = 700 * time.Millisecond
		if _, err := s.r.Apply(s.h.Ctx, contract.ApplyRequest{Commit: "c3"}); err != nil {
			t.Fatal(err)
		}
		if s.saved() != stateB || !s.hasCopy(stateA) {
			t.Errorf("%s, untold %v: saved %q (%s)", why, untold, s.saved(), s.kinds())
		}
	}
}

// A unit that never stopped here can be another one by now: main was without it in between.
func TestAUnitThatRunsCanBeAnEarlierOne(t *testing.T) {
	for _, c := range []string{"c3", "c4"} {
		s := newSavedHost(t)
		s.runsA()
		s.h.SaveRetain()
		s.revertHistory()
		fresh := c == "c3"
		if remade, _ := s.h.SavedByEarlier(s.h.Ctx, "u", c, c); remade != fresh {
			t.Errorf("%s: the card says %v", c, remade)
		}
		want := map[bool][2]string{true: {freshStart, toldRemade}, false: {stateA, ""}}[fresh]
		if ua := s.apply(c, "c1", nil); !ua.OK || [2]string{s.has(), told(ua.Lost)} != want {
			t.Errorf("%s: %+v, started on %s, lost %+v", c, ua, s.has(), ua.Lost)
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
