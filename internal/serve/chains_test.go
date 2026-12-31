package serve

// Versions that Cuttle's end cut off in their first try, and what the ones after them start with and say.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
)

// cutOff is Cuttle killed in the first health wait of to, which has a place and saved b.
func (s *savedHost) cutOff(to, b string, bare ...string) {
	s.t.Helper()
	if s.h.Running()["u"] != "" {
		if err := s.h.Stop("u"); err != nil {
			s.t.Fatal(err)
		}
	}
	if _, err := s.h.StartKeep(s.h.Ctx, "u", to, false); err != nil {
		s.t.Fatal(err)
	}
	s.saves(b)
	s.h.SaveRetain()
	s.again()
	s.bare("", bare...)
}

func (s *savedHost) back() contract.UnitApply {
	s.t.Helper()
	return s.apply("c2", "", map[string]string{"u": "c1"})
}

func lineOf(u *contract.Undone, kind string) *contract.UndoneLine {
	if u != nil {
		for _, l := range u.Lines {
			if l.Kind == kind {
				return &l
			}
		}
	}
	return nil
}

// ownValues: c1 has what it saved itself, the result lists what the versions since had changed, and
// that is in a copy.
func (s *savedHost) ownValues(ua contract.UnitApply) {
	s.t.Helper()
	if !ua.RolledBack || s.has() != stateA || !s.hasCopy(stateB) {
		s.t.Fatalf("%+v, started on %s (%s)", ua, s.has(), s.kinds())
	}
	if ua.Undone == nil || !ua.Undone.Back || !strings.Contains(fmt.Sprint(ua.Undone.Lines), "SP") || strings.Contains(fmt.Sprint(ua.Undone.Lines), "Pulses") || lineOf(ua.Undone, contract.UndoneOthers) != nil {
		s.t.Errorf("the result says %+v", ua.Undone)
	}
}

// othersValues: c1 has what by saved, and the result says so, with the names that c1 had otherwise.
func (s *savedHost) othersValues(ua contract.UnitApply, by, names string) {
	s.t.Helper()
	whose, own := lineOf(ua.Undone, contract.UndoneOthers), lineOf(ua.Undone, contract.UndoneOwn)
	if !ua.RolledBack || s.has() != stateB || !s.hasCopy(stateB) {
		s.t.Fatalf("%+v, started on %s (%s)", ua, s.has(), s.kinds())
	}
	if whose == nil || strings.Join(whose.Names, " ") != by || (own == nil) != (names == "") || own != nil && strings.Join(own.Names, " ") != names || ua.Undone.At.IsZero() {
		s.t.Errorf("the result says %+v", ua.Undone)
	}
}

func TestARollBackPastATryThatWasCutOff(t *testing.T) {
	for name, c := range map[string]struct {
		first bool     // a version without a place is cut off before
		bare  []string // which ones have no place
		two   bool     // two with a place are cut off
	}{
		"one kill":                         {},
		"one kill, the failed has none":    {bare: []string{"c2"}},
		"after one without a place":        {first: true, bare: []string{"c3"}},
		"between two without a place":      {first: true, bare: []string{"c3", "c2"}},
		"two with a place":                 {two: true},
		"two with a place, failed has not": {two: true, bare: []string{"c2"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			s.bare("", c.bare...)
			if c.first {
				s.dead("c3", "c1", c.bare...)
			}
			if c.two {
				s.cutOff("c4", `{"tags":{"SP":1}}`, c.bare...)
			}
			s.cutOff("c5", stateB, c.bare...)
			s.ownValues(s.back())
		})
	}
}

// What the failed version made of them is in the list as well.
func TestTheFailedVersionSavedToo(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.cutOff("c5", `{"tags":{"SP":1}}`)
	s.failedSaves()
	if ua := s.back(); !ua.RolledBack || s.has() != stateA || !s.hasCopy(`{"tags":{"SP":1}}`) || !s.hasCopy(stateB) || ua.Undone == nil || !ua.Undone.Back {
		t.Fatalf("%+v, undone %+v, started on %s (%s)", ua, ua.Undone, s.has(), s.kinds())
	}
}

// The failed version was itself cut off in its first try, and fails in the second.
func TestTheFailedVersionWasCutOffBefore(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.cutOff("c5", stateB)
	s.cutOff("c2", stateB)
	s.ownValues(s.back())
}

// The failed version never came to a copy: what is saved is still the other's file.
func TestTheFailedVersionCannotBeRead(t *testing.T) {
	for _, late := range []bool{false, true} {
		s := newSavedHost(t)
		s.runsA()
		s.cutOff("c5", stateB)
		if late {
			s.copiesAge(sameTry + time.Minute)
		}
		u, _, err := s.h.StartBack(s.h.Ctx, "u", "c1", reconcile.Kept{})
		if ua := (contract.UnitApply{RolledBack: err == nil, Undone: u}); late {
			s.othersValues(ua, "c5", "SP")
		} else {
			s.ownValues(ua)
		}
	}
}

func TestTenMinutes(t *testing.T) {
	now := time.Now()
	for name, x := range map[string]struct {
		made, file time.Time
		want       bool
	}{
		"right before":           {now.Add(-sameTry + time.Millisecond), now.Add(-sameTry + time.Millisecond), true},
		"exactly":                {now.Add(-sameTry), now.Add(-sameTry), false},
		"over":                   {now.Add(-sameTry - time.Second), now.Add(-time.Second), false},
		"in the future":          {now.Add(time.Minute), now.Add(time.Minute), false},
		"the file in the future": {now, now.Add(time.Minute), false},
		"the name in the future": {now.Add(time.Minute), now, false},
		"no time in the name":    {time.Time{}, now, false},
	} {
		if got := (savedCopy{made: x.made, at: x.file}).recent(now); got != x.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	for name, c := range map[string]struct {
		age time.Duration
		own bool
	}{"9 minutes": {9 * time.Minute, true}, "11 minutes": {11 * time.Minute, false}, "the clock was set back": {-time.Hour, false}} {
		t.Run(name, func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			s.cutOff("c5", stateB)
			s.copiesAge(c.age)
			if ua := s.back(); c.own {
				s.ownValues(ua)
			} else {
				s.othersValues(ua, "c5", "SP")
			}
		})
	}
	t.Run("a copy without a time in its name", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsA()
		s.cutOff("c5", stateB)
		c := s.h.newest("u")
		dir := s.h.beforeDir("u")
		if err := os.Rename(filepath.Join(dir, c.name), filepath.Join(dir, "000002.c1.c5.start.json")); err != nil {
			t.Fatal(err)
		}
		s.othersValues(s.back(), "c5", "SP")
	})
	// The first of several starts counts, not the newest.
	t.Run("started again since", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsA()
		s.cutOff("c5", stateB)
		s.copiesAge(sameTry + time.Minute)
		s.cutOff("c4", stateB)
		s.cutOff("c5", stateB)
		s.othersValues(s.back(), "c5", "SP")
	})
}

// Any sign that c5 had a result ends it, also one from right before the kill.
func TestAVersionThatHadAResult(t *testing.T) {
	kill := func(s *savedHost, bare ...string) {
		s.saves(stateB)
		s.h.SaveRetain()
		s.again()
		s.bare("", bare...)
	}
	t.Run("on saved values", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsA()
		if ua := s.apply("c5", "c1", nil); !ua.OK {
			t.Fatalf("%+v", ua)
		}
		kill(s)
		s.othersValues(s.back(), "c5", "SP")
	})
	t.Run("on nothing", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsBare("c3")
		if ua := s.apply("c5", "c3", nil); !ua.OK || ua.Lost != nil {
			t.Fatalf("%+v", ua)
		}
		kill(s, "c3")
		s.othersValues(s.back(), "c5", "SP")
	})
	t.Run("only the note says so", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsA()
		s.cutOff("c5", stateB)
		c := s.h.newest("u")
		if err := s.h.writeNote("u", c.n, startNote{Commit: c.to, From: c.from, Untold: true, Well: true}); err != nil {
			t.Fatal(err)
		}
		s.othersValues(s.back(), "c5", "SP") // also once there is a newer copy
	})
	t.Run("something was rolled back to it", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsA()
		s.cutOff("c5", stateB)
		for _, c := range [][3]string{{"c5", "c4", kindStart}, {"c4", "c5", kindFailed}} {
			name := nextCopy(s.h.copies("u"), c[0], c[1], c[2], time.Now())
			if err := os.WriteFile(filepath.Join(s.h.beforeDir("u"), name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if w := s.h.goBack(s.h.Ctx, "u", "c1", reconcile.Kept{}, nil, false); w.own != nil || !w.others || w.by != "c5" {
			t.Errorf("%+v", w)
		}
	})
}

// A copy of c1's own isn't there: what it starts with is said to be another one's, without names.
func TestOthersValuesWithoutAnOwnCopy(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.cutOff("c5", stateB)
	s.othersValues(s.apply("c2", "", map[string]string{"u": "c6"}), "c5", "")
}

// An ordinary roll-back says nothing of it, also when the unit was only given another commit's name.
func TestAnOrdinaryRollBackIsToOwnValues(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.Changes = func(context.Context, string, string) (map[string][]string, error) {
		return map[string][]string{"": {"README.md"}}, nil
	}
	s.h.Relabel("u", "c4")
	s.failedSaves()
	s.ownValues(s.apply("c2", "c4", nil))
}

func TestACrashWhileTheOwnValuesComeBack(t *testing.T) {
	for _, bare := range []bool{false, true} {
		for _, step := range []string{"brought back", "noted", "set aside", "put back", "copied", "recorded"} {
			t.Run(fmt.Sprint(step, ", the failed one has no place: ", bare), func(t *testing.T) {
				var none []string
				if bare {
					none = []string{"c2"}
				}
				s := newSavedHost(t)
				s.runsA()
				s.cutOff("c5", stateB, none...)
				func() {
					defer func() { recover() }()
					starts := 0
					testHookStep = func(at string) {
						if at == "copied" || at == "recorded" { // the failed one comes there first
							if starts++; starts <= 2 {
								return
							}
						}
						if at == step {
							panic("died")
						}
					}
					s.back()
					t.Error("it didn't die")
				}()
				testHookStep = func(string) {}
				s.again()
				s.bare("", none...)
				if ua := s.back(); !ua.RolledBack || s.has() != stateA || !s.hasCopy(stateB) || !strings.Contains(fmt.Sprint(ua.Undone), "SP") || strings.Contains(fmt.Sprint(ua.Undone), "Pulses") {
					t.Fatalf("%+v, undone %+v, started on %s (%s)", ua, ua.Undone, s.has(), s.kinds())
				}
			})
		}
	}
}

func TestOwnValuesOnAFullDisk(t *testing.T) {
	// c5's values are in a copy already, and a link takes no room.
	t.Run("the failed one has no place", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsA()
		s.cutOff("c5", stateB, "c2")
		on := false
		full(t, &on)
		onStep(t, "brought back", func() { on = true })
		s.ownValues(s.back())
	})
	// Without room for a copy of what is saved now, that stays.
	t.Run("the failed one saves", func(t *testing.T) {
		s := newSavedHost(t)
		s.runsA()
		s.cutOff("c5", stateB)
		on := true
		full(t, &on)
		k := reconcile.Kept{}
		u, _, err := s.h.StartBack(s.h.Ctx, "u", "c1", k)
		if err != nil || s.has() != stateB || lineOf(u, contract.UndoneOthers) == nil || lineOf(u, contract.UndoneOwn) == nil {
			t.Fatalf("%+v %v, started on %s", u, err, s.has())
		}
	})
}

// The empty copies between two with values name what ran there. None with values goes because of them.
func TestTheChainBetweenTwoCopiesWithValuesStays(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c3")
	s.dead("c3", "c1", "c3")
	s.cutOff("c5", stateB, "c3")
	s.dead("c3", "", "c3")
	if got := s.kinds(); !strings.Contains(got, "c3>c5") {
		t.Fatalf("copies %s", got)
	}
	two := []string{"c3", "c4"}
	for i := range keepEmpty + 3 {
		s.keep(two[i%2], two[1-i%2], kindStart)
	}
	s.h.prune("u")
	empty := 0
	for _, c := range s.h.copies("u") {
		if c.size == 0 {
			empty++
		}
	}
	if empty != keepEmpty || !s.hasCopy(stateA) || !s.hasCopy(stateB) {
		t.Errorf("%d empty (%s)", empty, s.kinds())
	}
}

// A copy that is gone from between isn't passed over, also where the ones around it fit.
func TestAMissingNumberIsAGap(t *testing.T) {
	s := newSavedHost(t)
	s.runsBare("c3", "c4")
	s.keep("c3", "c4", kindStart)
	s.keep("c4", "c3", kindStart)
	cs := s.h.copies("u")
	if own, _ := s.ownCopy("c1", reconcile.Kept{}); own == nil {
		t.Fatal("this shows nothing")
	}
	s.keep("c3", "c4", kindStart)
	for _, c := range cs[len(cs)-2:] {
		os.Remove(filepath.Join(s.h.beforeDir("u"), c.name))
	}
	if own, old := s.ownCopy("c1", reconcile.Kept{}); own != nil || old == nil {
		t.Errorf("own %v, old %v (%s)", own, old, s.kinds())
	}
}

// Nor is a version that no copy says anything of, but for the one after it.
func TestAVersionThatIsOnlyNamedIsAGap(t *testing.T) {
	s := newSavedHost(t)
	s.runsBare("c3", "c4")
	s.keep("c5", "c4", kindStart)
	if own, old := s.ownCopy("c1", reconcile.Kept{}); own != nil || old == nil {
		t.Errorf("own %v, old %v (%s)", own, old, s.kinds())
	}
}

// c1's values were set aside, and the version after that was cut off before its result. The next one's says it.
func TestTheNextResultSaysItPastATryThatWasCutOff(t *testing.T) {
	for _, saved := range []bool{true, false} {
		s := newSavedHost(t)
		s.runsA()
		s.bare("", "c3")
		s.dead("c3", "c1", "c3")
		if saved {
			s.cutOff("c5", `{"tags":{"SP":62,"Pulses":9007199254740993}}`, "c3")
		} else {
			s.keep("c3", "c5", kindStart)
		}
		ua := s.apply("c4", "", nil)
		want := "Pulses SP"
		if !ua.OK || ua.Lost == nil || strings.Join(ua.Lost.Lines[0].Names, " ") != want || ua.Lost.Lines[1].Kind != contract.LostAside {
			if !saved || ua.Lost == nil || strings.Join(ua.Lost.Lines[0].Names, " ") != "SP" {
				t.Fatalf("saved %v: %+v, lost %+v", saved, ua, ua.Lost)
			}
		}
		if ua := s.apply("c6", "c4", nil); !ua.OK || strings.Contains(fmt.Sprint(ua.Lost), contract.LostAside) {
			t.Errorf("said again: %+v", ua.Lost)
		}
	}
}

// It had a result, so the next one has nothing to say of what was before.
func TestTheNextResultIsQuietAfterOneThatSaidIt(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c3")
	s.dead("c3", "c1", "c3")
	if ua := s.apply("c5", "", nil); !ua.OK || ua.Lost == nil {
		t.Fatalf("%+v", ua)
	}
	s.saves(stateB)
	if ua := s.apply("c4", "c5", nil); !ua.OK || ua.Lost != nil && slices.ContainsFunc(ua.Lost.Lines, func(l contract.UndoneLine) bool { return l.Kind == contract.LostAside }) {
		t.Errorf("%+v", ua.Lost)
	}
}

// No copy could be made at the start, of nothing: the values from before are said all the same.
func TestAResultWithoutACopySaysWhatWasSetAside(t *testing.T) {
	for _, aside := range []bool{true, false} {
		s := newSavedHost(t)
		s.runsA()
		if aside {
			s.bare("", "c3")
			s.dead("c3", "c1", "c3")
		} else if err := s.h.Stop("u"); err != nil {
			t.Fatal(err)
		}
		on := true
		full(t, &on)
		ua := s.apply("c5", "", nil)
		if !ua.OK || !ua.NoCopy || (ua.Lost != nil) != aside || aside && !strings.Contains(fmt.Sprint(ua.Lost.Lines), "SP") {
			t.Errorf("set aside %v: %+v, lost %+v", aside, ua, ua.Lost)
		}
		on = false
	}
	// This one starts with what the one before it had made of them: they weren't set aside.
	s := newSavedHost(t)
	s.runsA()
	s.cutOff("c5", stateB)
	on := true
	full(t, &on)
	if ua := s.apply("c4", "", nil); !ua.OK || !ua.NoCopy || ua.Lost != nil || s.has() != stateB {
		t.Errorf("%+v, lost %+v, started on %s", ua, ua.Lost, s.has())
	}
	on = false
}

// c1 starts on a file of its project, with nothing of what the unit had.
func TestInitialValuesFromTheProjectAreSaid(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c2", "c3")
	s.dead("c3", "c1", "c2", "c3")
	s.keep("c4", "c4", kindStart) // a gap
	export := s.h.Export
	s.h.Export = func(ctx context.Context, commit, dir string) error {
		return errors.Join(export(ctx, commit, dir), os.WriteFile(filepath.Join(dir, "units", "u", retainFile), []byte(`{"tags":{"SP":50,"Pulses":9007199254740993}}`), 0o600))
	}
	ua := s.back()
	if u := ua.Undone; !ua.RolledBack || u == nil || u.Lines[0].Kind != contract.UndoneInitial || !strings.Contains(fmt.Sprint(u.Lines), "SP") || strings.Contains(fmt.Sprint(u.Lines), "Pulses") {
		t.Errorf("%+v, undone %+v", ua, ua.Undone)
	}
}

// Where results are kept in memory only, the first one of the next Cuttle says what the one before it had.
func TestTheFirstResultRepeatsTheOneBefore(t *testing.T) {
	for _, repeat := range []bool{true, false} {
		s := newSavedHost(t)
		s.runsBare("c3")
		s.again()
		s.bare("", "c3")
		s.h.Repeat = repeat
		ua := s.apply("c5", "", nil)
		if !ua.OK || (ua.Lost != nil) != repeat {
			t.Fatalf("repeat %v: %+v, lost %+v", repeat, ua, ua.Lost)
		}
		if repeat && (len(ua.Lost.Lines) != 1 || ua.Lost.Lines[0].Kind != contract.LostBefore || strings.Join(ua.Lost.Lines[0].Names, " ") != "Pulses SP" || ua.Lost.N == 0) {
			t.Errorf("%+v", ua.Lost)
		}
		s.saves(stateB)
		if ua := s.apply("c4", "c5", nil); !ua.OK || ua.Lost != nil && slices.ContainsFunc(ua.Lost.Lines, func(l contract.UndoneLine) bool { return l.Kind == contract.LostBefore }) {
			t.Errorf("the second says it too: %+v", ua.Lost)
		}
	}
	// The same version again has its own list, and that of one further back isn't said.
	s := newSavedHost(t)
	s.runsBare("c3")
	s.again()
	s.bare("", "c3")
	s.h.Repeat = true
	if ua := s.apply("c3", "", nil); !ua.OK || ua.Lost == nil || slices.ContainsFunc(ua.Lost.Lines, func(l contract.UndoneLine) bool { return l.Kind == contract.LostBefore }) {
		t.Errorf("%+v", ua.Lost)
	}
	c := s.h.newest("u")
	if l := s.h.saidBefore("u", savedCopy{n: c.n + 2, from: "c4", to: "c5"}); l != nil {
		t.Errorf("of another version: %+v", l)
	}
	// Nor its own, when it was started again and its list is there already.
	all, _ := filepath.Glob(filepath.Join(s.h.beforeDir("u"), "*.lost"))
	n, _ := strconv.Atoi(strings.TrimSuffix(filepath.Base(slices.Max(all)), ".lost"))
	if s.h.saidBefore("u", savedCopy{n: n + 1, from: "c3", to: "c3"}) == nil {
		t.Error("this shows nothing")
	}
	if l := s.h.saidBefore("u", savedCopy{n: n, from: "c3", to: "c3"}); l != nil {
		t.Errorf("its own: %+v", l)
	}
	// The second result is of the same Cuttle that gave the first.
	s = newSavedHost(t)
	s.runsA()
	s.again()
	s.bare("", "c3")
	s.h.Repeat = true
	if ua := s.apply("c3", "", nil); !ua.OK || ua.Lost == nil {
		t.Fatalf("%+v", ua)
	}
	if ua := s.apply("c5", "c3", nil); !ua.OK || ua.Lost != nil && slices.ContainsFunc(ua.Lost.Lines, func(l contract.UndoneLine) bool { return l.Kind == contract.LostBefore }) {
		t.Errorf("the second says it too: %+v", ua.Lost)
	}
}

// A roll-back came between: its result says what was set aside if the version that it went back to
// saves. If not, the next one's does.
func TestTheNextResultAfterARollBack(t *testing.T) {
	aside := func(l *contract.Lost) bool {
		return l != nil && slices.ContainsFunc(l.Lines, func(l contract.UndoneLine) bool { return l.Kind == contract.LostAside })
	}
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c3")
	s.dead("c3", "c1", "c3")
	if ua := s.apply("c2", "", map[string]string{"u": "c3"}); !ua.RolledBack || strings.Contains(fmt.Sprint(ua.Undone), "SP") {
		t.Fatalf("%+v, undone %+v", ua, ua.Undone)
	}
	if ua := s.apply("c5", "c3", nil); !ua.OK || !aside(ua.Lost) || !strings.Contains(fmt.Sprint(ua.Lost.Lines), "SP") {
		t.Errorf("no place: %+v, lost %+v (%s)", ua, ua.Lost, s.kinds())
	}

	s = newSavedHost(t)
	s.runsA()
	s.bare("", "c3")
	s.dead("c3", "c1", "c3")
	s.keep("c4", "c4", kindStart) // a gap, so c1 starts from its initial values
	s.initial("a gap", s.back(), "SP")
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	os.Remove(s.h.retainPath("u")) // it saved nothing
	s.without(".start")            // the roll-back was an older Cuttle's
	if ua := s.apply("c5", "", nil); !ua.OK || aside(ua.Lost) {
		t.Errorf("said already: %+v, lost %+v (%s)", ua, ua.Lost, s.kinds())
	}
}
