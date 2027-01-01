package rollout

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	window = 5 * time.Minute
	grace  = 10 * time.Minute
	least  = time.Minute
	tick   = 15 * time.Second
)

// plant is instances that do what the go-ahead says, but for what a test changes in them.
type plant struct {
	t      *testing.T
	now    time.Time
	w      Watch
	p      Plan
	landed Landed
	off    map[string]func(*Seen) // what is wrong with an instance
}

// newPlant makes a plant on the version v1, and the change v2 for it. A name with a + is new, one with a
// - has nothing to do for the change, and one with a ! has what the change, a revert, takes out.
func newPlant(t *testing.T, names ...string) *plant {
	x := &plant{t: t, now: time.Now(), off: map[string]func(*Seen){},
		p: Plan{Commit: "v2", Window: window, Grace: grace, Least: least}, landed: Landed{Term: 1, Commits: map[string]string{}}}
	for _, n := range names {
		b := Box{Name: strings.Trim(n, "+-!"), New: strings.HasSuffix(n, "+"), Back: strings.HasSuffix(n, "!")}
		if !strings.HasSuffix(n, "-") {
			b.Runs = []string{"u-" + b.Name}
		}
		if !b.New {
			x.landed.Commits[b.Name] = "v1"
		}
		x.p.Boxes = append(x.p.Boxes, b)
	}
	x.sign()
	return x
}

func (x *plant) sign(names ...string) {
	x.landed.Commits = maps.Clone(x.landed.Commits)
	for _, b := range x.p.Boxes {
		if slices.Contains(names, b.Name) || b.New && len(names) > 0 {
			x.landed.Commits[b.Name] = x.p.Commit
		}
	}
	x.landed.Number++
	x.landed.Hash = fmt.Sprint("h", x.landed.Number)
}

func (x *plant) next() Step {
	seen := map[string]Seen{}
	for _, b := range x.p.Boxes {
		s := Seen{CanReport: true, Heard: true, OK: true, Boot: "1", Term: x.landed.Term, Number: x.landed.Number, Hash: x.landed.Hash, Units: map[string]Unit{}}
		for _, u := range b.Runs {
			s.Units[u] = Unit{Commit: x.landed.Commits[b.Name], Healthy: true}
		}
		if f := x.off[b.Name]; f != nil {
			f(&s)
		}
		seen[b.Name] = s
	}
	return x.w.Next(x.now, x.p, x.landed, seen)
}

// after asks each tick for so long, and gives the first answer that isn't to wait, with when it came.
func (x *plant) after(d time.Duration) (Step, time.Duration) {
	start := x.now
	for {
		s := x.next()
		if s.Do != Wait || x.now.Sub(start) >= d {
			return s, x.now.Sub(start)
		}
		x.now = x.now.Add(tick)
	}
}

// brings signs what comes next, which has to come after exactly d and name these.
func (x *plant) brings(d time.Duration, names ...string) {
	x.t.Helper()
	s, at := x.after(time.Hour)
	if s.Do != Bring || !slices.Equal(s.Boxes, names) || at != d {
		x.t.Fatalf("%+v after %v, want %v after %v", s, at, names, d)
	}
	x.sign(s.Boxes...)
}

func (x *plant) ends(d time.Duration, do Do, stop Stop) {
	x.t.Helper()
	if s, at := x.after(time.Hour); s.Do != do || s.Stop != stop || at != d {
		x.t.Fatalf("%+v after %v, want %v %+v after %v", s, at, do, stop, d)
	}
}

func TestOneAfterTheOther(t *testing.T) {
	x := newPlant(t, "a", "b", "idle-", "c")
	x.brings(0, "a")
	if s := x.next(); s.Do != Wait || !slices.Equal(s.Boxes, []string{"a"}) || s.Left != window {
		t.Errorf("%+v", s)
	}
	x.brings(window, "b")
	x.brings(window, "a", "b", "idle", "c")
	x.ends(window, Done, Stop{})
}

func TestNobodyIsWaitedForWithNothingToDo(t *testing.T) {
	x := newPlant(t, "a-", "b-")
	x.brings(0, "a", "b")
	x.ends(0, Done, Stop{})

	x = newPlant(t, "a", "b")
	x.landed.Commits = map[string]string{} // the first go-ahead of all
	x.brings(0, "a", "b")
}

// One that the change takes out stays in the go-ahead until the others have it.
func TestOneThatIsTakenOut(t *testing.T) {
	x := newPlant(t, "a")
	x.landed.Commits["old"] = "v1"
	x.brings(0, "a", "old")
	if s, _ := x.after(window); s.Do != Bring || !slices.Equal(s.Boxes, []string{"a", "old"}) {
		t.Errorf("the go-ahead names it still: %+v", s)
	}
	delete(x.landed.Commits, "old")
	x.ends(0, Done, Stop{})
}

// New ones are named with the first go-ahead, so they are looked at with the one before them.
func TestNewOnes(t *testing.T) {
	x := newPlant(t, "n+", "a", "m+", "b")
	x.brings(0, "n")
	x.off["m"] = func(s *Seen) { s.Heard = false } // not its turn
	x.brings(window, "a")
	if s := x.next(); !slices.Equal(s.Boxes, []string{"a", "m"}) {
		t.Errorf("%+v", s)
	}
	x.ends(grace, Halt, Stop{Box: "m", Why: Silent})
	x.off = map[string]func(*Seen){}
	x.brings(window, "n", "a", "m", "b")
	x.off["a"] = func(s *Seen) { s.Heard = false }
	x.ends(window, Done, Stop{})
}

func TestItStops(t *testing.T) {
	unit := func(u Unit) func(*Seen) { return func(s *Seen) { s.Units["u-a"] = u } }
	older := func(s *Seen) { s.Number, s.Hash = 1, "h1" }
	for name, c := range map[string]struct {
		off   func(*Seen)
		want  Stop
		first time.Duration // when it is so from the go-ahead on
		later time.Duration // and when it was well for a minute
	}{
		"no token":             {func(s *Seen) { s.CanReport = false }, Stop{"a", "", NoToken}, 0, 0},
		"two of it":            {func(s *Seen) { s.Twice = true }, Stop{"a", "", Twice}, 0, 0},
		"silent":               {func(s *Seen) { s.Heard = false }, Stop{"a", "", Silent}, grace, grace},
		"says trouble":         {func(s *Seen) { s.OK = false }, Stop{"a", "", NotTaken}, grace, grace},
		"an older go-ahead":    {older, Stop{"a", "", NotTaken}, grace, -1},
		"back to an older":     {older, Stop{"a", "", WentBack}, -1, 0},
		"a newer go-ahead":     {func(s *Seen) { s.Number++; s.Hash = "x" }, Stop{"a", "", WentBack}, 0, 0},
		"a newer term":         {func(s *Seen) { s.Term, s.Number, s.Hash = 2, 1, "x" }, Stop{"a", "", WentBack}, 0, 0},
		"another of that name": {func(s *Seen) { s.Hash = "x" }, Stop{"a", "", WentBack}, 0, 0},
		"refused":              {unit(Unit{Commit: "v1", Healthy: true, Refused: "v2"}), Stop{"a", "u-a", Refused}, 0, 0},
		"on the old version":   {unit(Unit{Commit: "v1", Healthy: true}), Stop{"a", "u-a", NotTaken}, grace, -1},
		"off the version":      {unit(Unit{Commit: "v1", Healthy: true}), Stop{"a", "u-a", Unwell}, -1, 0},
		"never healthy":        {unit(Unit{Commit: "v2"}), Stop{"a", "u-a", NotTaken}, grace, -1},
		"unhealthy":            {unit(Unit{Commit: "v2"}), Stop{"a", "u-a", Unwell}, -1, 0},
		"down":                 {unit(Unit{}), Stop{"a", "u-a", Unwell}, -1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			for at, d := range []time.Duration{c.first, c.later} {
				if d < 0 {
					continue
				}
				x := newPlant(t, "a", "b")
				x.brings(0, "a")
				if at == 1 {
					x.after(time.Minute)
				}
				x.off["a"] = c.off
				x.ends(d, Halt, c.want)
			}
		})
	}
}

// Another unit of the instance, and what another one does, stop nothing.
func TestOnlyWhatTheChangeTouchesCounts(t *testing.T) {
	x := newPlant(t, "a", "b", "c")
	x.brings(0, "a")
	x.off["a"] = func(s *Seen) { s.Units["other"] = Unit{Refused: "v0"} }
	x.off["b"] = func(s *Seen) { s.CanReport = false }
	x.brings(window, "b")
	x.ends(0, Halt, Stop{Box: "b", Why: NoToken})
}

func TestAUnitThatIsTakenAway(t *testing.T) {
	x := newPlant(t, "a-", "b")
	x.p.Boxes[0].Stops = []string{"gone"}
	x.brings(0, "a")
	runs := true
	x.off["a"] = func(s *Seen) {
		if runs {
			s.Units["gone"] = Unit{Commit: "v1", Healthy: true}
		}
	}
	x.after(time.Minute)
	runs = false
	x.brings(window, "a", "b")
}

// The window is one stretch in which the instance was well, was heard, didn't start again, and was looked at.
func TestTheWindowStartsAgain(t *testing.T) {
	for name, cut := range map[string]func(x *plant){
		"it was silent": func(x *plant) {
			x.off["a"] = func(s *Seen) { s.Heard = false }
			x.after(tick)
		},
		"it started again": func(x *plant) { x.off["a"] = func(s *Seen) { s.Boot = "2" }; x.next() },
		"the builder did":  func(x *plant) { x.w = Watch{} },
		"nobody looked":    func(x *plant) { x.now = x.now.Add(Unwatched + time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			x := newPlant(t, "a", "b")
			x.brings(0, "a")
			if s, _ := x.after(window - tick); s.Do != Wait || s.Left != tick {
				t.Fatalf("%+v", s)
			}
			cut(x)
			if x.off["a"] != nil && name == "it was silent" {
				delete(x.off, "a")
			}
			x.brings(window, "a", "b")
		})
	}
}

// Each silence has the whole of Grace, until it was looked at for Grace and two windows in all.
func TestSilenceIsCountedFromItsStart(t *testing.T) {
	x := newPlant(t, "a", "b")
	x.brings(0, "a")
	x.off["a"] = func(s *Seen) { s.Heard = false }
	if s, _ := x.after(grace - tick); s.Do != Wait {
		t.Fatalf("%+v", s)
	}
	delete(x.off, "a")
	x.after(tick)
	x.off["a"] = func(s *Seen) { s.Heard = false }
	x.ends(grace, Halt, Stop{Box: "a", Why: Silent})
}

// One that is silent, or ill, for half a minute in every five never has its window. That ends.
func TestOneThatComesAndGoes(t *testing.T) {
	for why, off := range map[Why]func(*Seen){Silent: func(s *Seen) { s.Heard = false }, NotTaken: func(s *Seen) { s.OK = false }} {
		x := newPlant(t, "a", "b")
		x.brings(0, "a")
		start := x.now
		for {
			delete(x.off, "a")
			if s, _ := x.after(window - time.Minute); s.Do != Wait {
				t.Fatalf("%s: %+v", why, s)
			}
			x.off["a"] = off
			s, _ := x.after(time.Minute)
			if d := x.now.Sub(start); s.Do == Halt {
				if s.Stop != (Stop{Box: "a", Why: why}) || d < grace+2*window || d > grace+3*window {
					t.Errorf("%+v after %v", s, d)
				}
				break
			} else if d > time.Hour {
				t.Fatalf("%s: never", why)
			}
		}
	}
}

// What an instance does after its window counts too: before the next one gets the change, and before the end. Only what is
// known to be wrong stops it, and one that nobody hears by then is named at the end.
func TestAfterItsWindow(t *testing.T) {
	unit := func(u Unit) func(*Seen) { return func(s *Seen) { s.Units["u-a"] = u } }
	for name, c := range map[string]struct {
		off     func(*Seen)
		want    Why // "": it goes on
		unheard bool
	}{
		"refused":           {unit(Unit{Commit: "v1", Healthy: true, Refused: "v2"}), Refused, false},
		"off the version":   {unit(Unit{Commit: "v1", Healthy: true}), Unwell, false},
		"another go-ahead":  {func(s *Seen) { s.Hash = "x" }, WentBack, false},
		"a newer one":       {func(s *Seen) { s.Number++; s.Hash = "x" }, WentBack, false},
		"a newer term":      {func(s *Seen) { s.Term++; s.Number = 1 }, WentBack, false},
		"the one before":    {func(s *Seen) { s.Number--; s.Hash = "h" }, "", false}, // it hasn't fetched the last one yet
		"unhealthy":         {unit(Unit{Commit: "v2"}), "", false},
		"silent":            {func(s *Seen) { s.Heard = false }, "", true},
		"two of it":         {func(s *Seen) { s.Twice = true }, "", true},
		"silent and off it": {func(s *Seen) { s.Heard = false; s.Units = nil }, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			stop := Stop{Box: "a", Why: c.want}
			if c.want == Refused || c.want == Unwell {
				stop.Unit = "u-a"
			}
			for _, end := range []bool{false, true} { // before c, and before the end
				x := newPlant(t, "a", "b", "c")
				x.brings(0, "a")
				x.brings(window, "b")
				if end {
					x.brings(window, "a", "b", "c")
				}
				x.off["a"] = c.off
				if c.want != "" {
					x.ends(window, Halt, stop)
					continue
				}
				if !end {
					x.brings(window, "a", "b", "c")
				}
				s, at := x.after(time.Hour)
				if s.Do != Done || at != window || slices.Equal(s.Unheard, []string{"a"}) != c.unheard || !c.unheard && s.Unheard != nil {
					t.Errorf("%+v after %v", s, at)
				}
			}
		})
	}
}

// A reboot after the window, or in it: the instance reports before its units are up. That has Grace, and then it is a stop.
func TestAReboot(t *testing.T) {
	for _, passed := range []bool{true, false} {
		for _, comes := range []bool{true, false} {
			x := newPlant(t, "a", "b", "c")
			x.brings(0, "a")
			if passed {
				x.brings(window, "b")
				x.after(window - tick)
			} else {
				x.after(time.Minute)
			}
			x.off["a"] = func(s *Seen) { s.Boot, s.Units = "2", nil }
			if !comes {
				want := grace
				if passed {
					want += tick
				}
				s, at := x.after(time.Hour)
				if s.Do != Halt || s.Stop.Box != "a" || s.Stop.Unit != "u-a" || at != want {
					t.Errorf("passed %v: %+v after %v", passed, s, at)
				}
				continue
			}
			if s, _ := x.after(time.Minute); s.Do != Wait || !slices.Contains(s.Boxes, "a") {
				t.Fatalf("passed %v: %+v", passed, s)
			}
			x.off["a"] = func(s *Seen) { s.Boot = "2" }
			if passed {
				x.brings(0, "a", "b", "c")
			} else {
				x.brings(window, "b")
			}
		}
	}
}

// Each reboot has the whole of Grace.
func TestTwoReboots(t *testing.T) {
	x := newPlant(t, "a", "b", "c")
	x.brings(0, "a")
	x.brings(window, "b")
	down := func(s *Seen) { s.Boot, s.Units = "2", nil }
	x.off["a"] = down
	if s, _ := x.after(window + grace - tick); s.Do != Wait {
		t.Fatalf("%+v", s)
	}
	delete(x.off, "a")
	x.brings(0, "a", "b", "c")
	x.off["a"] = down
	if s, at := x.after(time.Hour); s.Do != Halt || at != window+grace {
		t.Errorf("%+v after %v", s, at)
	}
}

// One that starts again every four minutes never has its window. That ends, too.
func TestOneThatKeepsStarting(t *testing.T) {
	x := newPlant(t, "a", "b")
	x.brings(0, "a")
	start := x.now
	for boot := 2; ; boot++ {
		x.off["a"] = func(s *Seen) { s.Boot = fmt.Sprint(boot) }
		s, _ := x.after(4 * time.Minute)
		d := x.now.Sub(start)
		if s.Do == Halt {
			if s.Stop != (Stop{Box: "a", Why: NotTaken}) || d < grace+2*window || d > grace+3*window {
				t.Errorf("%+v after %v", s, d)
			}
			return
		}
		if s.Do != Wait || d > time.Hour {
			t.Fatalf("%+v after %v", s, d)
		}
	}
}

// A unit that the change takes away runs again.
func TestAUnitThatIsBackAfterTheWindow(t *testing.T) {
	x := newPlant(t, "a-", "b", "c")
	x.p.Boxes[0].Stops = []string{"gone"}
	x.brings(0, "a")
	x.brings(window, "b")
	x.off["a"] = func(s *Seen) { s.Units["gone"] = Unit{Commit: "v1", Healthy: true} }
	x.ends(window, Halt, Stop{Box: "a", Unit: "gone", Why: Unwell})
}

// A new one has the change before its turn. That it isn't there yet stops nothing until then, and that it refused it does.
func TestANewOneBeforeItsTurn(t *testing.T) {
	x := newPlant(t, "a", "b", "n+", "c")
	x.brings(0, "a")
	x.off["n"] = func(s *Seen) { s.Units = nil }
	x.brings(window, "b")
	x = newPlant(t, "a", "b", "c", "n+")
	x.brings(0, "a")
	x.off["n"] = func(s *Seen) { s.Units["u-n"] = Unit{Refused: "v2"} }
	x.ends(window, Halt, Stop{Box: "n", Unit: "u-n", Why: Refused})
}

func TestGoOnWithout(t *testing.T) {
	x := newPlant(t, "a", "b", "c")
	x.brings(0, "a")
	x.brings(window, "b")
	x.off["b"] = func(s *Seen) { s.Heard = false }
	x.ends(grace, Halt, Stop{Box: "b", Why: Silent})
	x.p.Boxes[1].Without = true
	x.w = Watch{}
	x.brings(0, "a", "b", "c") // a was well for its window, or b wouldn't have the change
	if s, at := x.after(time.Hour); s.Do != Done || at != window || !slices.Equal(s.Unheard, []string{"b"}) {
		t.Errorf("%+v after %v", s, at)
	}
	x.off["b"] = func(s *Seen) { s.Units["u-b"] = Unit{Commit: "v1", Healthy: true} } // back, and not there yet
	unwell := func(want ...Ill) {
		t.Helper()
		if s, at := x.after(0); s.Do != Done || at != 0 || s.Unheard != nil || !slices.Equal(s.Unwell, want) {
			t.Errorf("%+v after %v, want %+v", s, at, want)
		}
	}
	unwell(Ill{"b", "u-b", OtherVersion, "v1"})
	x.off["b"] = func(s *Seen) { s.Units["u-b"] = Unit{} }
	unwell(Ill{"b", "u-b", UnitDown, ""})
	x.off["b"] = func(s *Seen) { s.Units["u-b"] = Unit{Commit: "v2"} }
	unwell(Ill{"b", "u-b", UnitUnwell, ""})
	x.off["b"] = func(s *Seen) { s.OK = false }
	unwell(Ill{"b", "", InTrouble, ""})
	delete(x.off, "b")
	unwell()
	if got := ill("v2", Box{Name: "b", Stops: []string{"old"}}, Seen{OK: true, Units: map[string]Unit{"old": {Commit: "v1"}}}); got == nil || *got != (Ill{"b", "old", StillRuns, ""}) {
		t.Errorf("a unit that the change takes away: %+v", got)
	}

	b := Box{Name: "b", Runs: []string{"u"}}
	for _, why := range []Why{ByHand, NoToken, Silent, NotTaken, Refused, Unwell, WentBack, Twice, Disagrees} {
		if got := (Stop{Box: "b", Why: why}).CanGoOnWithout(b); got != (why == Silent || why == NoToken) {
			t.Errorf("%s: %v", why, got)
		}
	}
	if (Stop{Box: "a", Why: Silent}).CanGoOnWithout(b) {
		t.Error("another one than the silent one")
	}
	if b.Stops = []string{"v"}; (Stop{Box: "b", Why: Silent}).CanGoOnWithout(b) {
		t.Error("it may run still what the change takes away")
	}
}

// Only one that a person left out is named as not waited for: b had its window.
func TestOneThatHadItsWindowIsNotCalledLeftOut(t *testing.T) {
	x := newPlant(t, "a", "b", "c")
	x.brings(0, "a")
	x.brings(window, "b")
	x.brings(window, "a", "b", "c")
	x.off["b"] = func(s *Seen) { s.Units["u-b"] = Unit{Commit: "v2"} }
	if s, _ := x.after(time.Hour); s.Do != Done || s.Unwell != nil {
		t.Errorf("%+v", s)
	}
}

func TestAGoAheadThatNamesOneBeforeItsTurn(t *testing.T) {
	x := newPlant(t, "a", "b", "c")
	x.sign("b")
	x.ends(0, Halt, Stop{Box: "b", Why: Disagrees})
}

// The change after a stop is another commit: those that run its files already have nothing to do.
func TestAnotherTry(t *testing.T) {
	x := newPlant(t, "a", "b", "c")
	x.brings(0, "a")
	x.brings(window, "b")
	x.off["b"] = func(s *Seen) { s.Units["u-b"] = Unit{Commit: "v1", Healthy: true, Refused: "v2"} }
	x.ends(0, Halt, Stop{Box: "b", Unit: "u-b", Why: Refused})
	delete(x.off, "b")
	x.p.Commit, x.p.Boxes[0].Runs = "v3", nil
	x.brings(0, "b")
	x.brings(window, "a", "b", "c")
	x.ends(window, Done, Stop{})
}

// What was seen with one change counts for no other.
func TestAnotherChangeStartsAnew(t *testing.T) {
	x := newPlant(t, "a", "b")
	x.brings(0, "a")
	x.after(time.Minute)
	x.p.Commit = "v3"
	x.brings(0, "a")
	x.brings(window, "a", "b")
}

// Of those that are waited for together, the one that was well last says how long.
func TestTheLongestWindowCounts(t *testing.T) {
	for _, late := range []string{"a", "m"} {
		x := newPlant(t, "a", "m+", "b")
		x.brings(0, "a")
		x.off[late] = func(s *Seen) { s.Heard = false }
		x.after(time.Minute)
		delete(x.off, late)
		if s := x.next(); s.Left != window || len(s.Boxes) != 2 {
			t.Errorf("%s: %+v", late, s)
		}
		x.brings(window, "a", "m", "b")
	}
}

// A unit that refused an earlier version, and runs this one, is well.
func TestAnEarlierRefusal(t *testing.T) {
	x := newPlant(t, "a", "b")
	x.brings(0, "a")
	x.off["a"] = func(s *Seen) { s.Units["u-a"] = Unit{Commit: "v2", Healthy: true, Refused: "v0"} }
	x.brings(window, "a", "b")
}

// The builder starts again in the middle of a window: the plan is the saved one, and that instance is waited for.
func TestAStartOfTheBuilderBringsNobodyFurther(t *testing.T) {
	x := newPlant(t, "a", "b", "idle-")
	x.brings(0, "a")
	x.after(window / 2)
	x.w = Watch{}
	if s := x.next(); s.Do != Wait || !slices.Equal(s.Boxes, []string{"a"}) || s.Left != window {
		t.Errorf("%+v", s)
	}
	x.off["a"] = func(s *Seen) { s.Units["u-a"] = Unit{Commit: "v1", Healthy: true, Refused: "v2"} }
	x.ends(0, Halt, Stop{Box: "a", Unit: "u-a", Why: Refused})
}

// A revert goes to those that have the bad change first, quickly, and to the others as any change.
func TestARevertGoesBackFirst(t *testing.T) {
	x := newPlant(t, "a!", "b!", "c!", "d", "e", "idle-")
	x.brings(0, "a")
	x.brings(least, "b")
	x.brings(least, "c")
	x.brings(least, "d")
	x.brings(window, "a", "b", "c", "d", "e", "idle")
	x.ends(window, Done, Stop{})
}

// One that doesn't get well keeps none of the others on the bad change. Then it stops there: nobody that never had
// that change gets the revert, and it isn't done.
func TestOneThatDoesNotGoBack(t *testing.T) {
	unit := func(u Unit) func(*Seen) { return func(s *Seen) { s.Units["u-b"] = u } }
	for name, c := range map[string]struct {
		off    func(*Seen)
		passed time.Duration // from its go-ahead to the next one's
		want   Stop
		then   time.Duration // from the last one's go-ahead to the stop
	}{
		"no token":  {func(s *Seen) { s.CanReport = false }, 0, Stop{"b", "", NoToken}, 0},
		"two of it": {func(s *Seen) { s.Twice = true }, 0, Stop{"b", "", Twice}, 0},
		"refused":   {unit(Unit{Commit: "v1", Healthy: true, Refused: "v2"}), 0, Stop{"b", "u-b", Refused}, 0},
		// The whole of grace counts from when it was named.
		"silent":      {func(s *Seen) { s.Heard = false }, least, Stop{"b", "", Silent}, grace - least},
		"not there":   {unit(Unit{Commit: "v1", Healthy: true}), window, Stop{"b", "u-b", NotTaken}, grace - window},
		"not healthy": {unit(Unit{Commit: "v2"}), window, Stop{"b", "u-b", NotTaken}, grace - window},
	} {
		for _, others := range [][]string{{"d"}, {"idle-"}, nil} {
			t.Run(fmt.Sprint(name, others), func(t *testing.T) {
				start := func() *plant {
					x := newPlant(t, append([]string{"a!", "b!", "c!"}, others...)...)
					x.brings(0, "a")
					x.off["b"] = c.off
					x.brings(least, "b")
					switch { // the last one that has something to do takes the rest along
					case others == nil:
						x.brings(c.passed, "a", "b", "c")
					case others[0] == "idle-":
						x.brings(c.passed, "a", "b", "c", "idle")
					default:
						x.brings(c.passed, "c")
					}
					return x
				}
				start().ends(c.then, Halt, c.want)

				x := start()
				delete(x.off, "b") // it got there meanwhile
				if s, at := x.after(time.Hour); s.Do == Halt || s.Do == Wait || at != least {
					t.Errorf("%+v after %v", s, at)
				}

				x = start()
				x.p.Boxes[1].Without = true
				// Nobody waits for it. A refusal is known all the same.
				if s, at := x.after(time.Hour); (s.Do == Halt) != (name == "refused") || s.Do == Wait || at != least {
					t.Errorf("without it: %+v after %v", s, at)
				}
			})
		}
	}
}

// The last one with the bad change and the first without it: each is looked at by its own rule.
func TestAfterThoseThatWentBack(t *testing.T) {
	x := newPlant(t, "own", "b!", "new+", "d", "e")
	x.brings(0, "own")
	x.brings(window, "b") // the builder's own never had it
	if s := x.next(); !slices.Equal(s.Boxes, []string{"b", "new"}) || s.Left != window {
		t.Errorf("%+v", s)
	}
	x.brings(window, "d")
	x.off["b"] = func(s *Seen) { s.Heard = false } // it had its turn
	x.off["d"] = func(s *Seen) { s.Heard = false }
	x.ends(grace, Halt, Stop{Box: "d", Why: Silent})
}

// After a start of the builder the one that was named last is waited for again, and no other.
func TestAStartAmongThoseThatGoBack(t *testing.T) {
	x := newPlant(t, "a!", "b!", "c!", "d")
	x.brings(0, "a")
	x.brings(least, "b")
	x.w = Watch{}
	x.off["a"] = func(s *Seen) { s.Heard = false }
	x.brings(least, "c")
	x.ends(grace, Halt, Stop{Box: "a", Why: Silent})
}

// Many that go back one after the other take longer than one may be looked at. The first of them is judged anew when all have
// it: that it is silent for a moment then stops nothing.
func TestManyThatGoBack(t *testing.T) {
	var names []string
	for i := range 20 {
		names = append(names, fmt.Sprintf("b%02d!", i))
	}
	x := newPlant(t, append(names, "z")...)
	x.brings(0, "b00")
	for i := 1; i < len(names); i++ {
		x.brings(least, strings.Trim(names[i], "!"))
	}
	x.next()
	x.off["b00"] = func(s *Seen) { s.Heard = false }
	if s, _ := x.after(tick); s.Do != Wait {
		t.Fatalf("%+v", s)
	}
	delete(x.off, "b00")
	if s, _ := x.after(time.Hour); s.Do != Bring {
		t.Errorf("%+v", s)
	}
}

// Of those that go back first, one that may not be told keeps none of the others on the bad change. Let go of, it is next.
func TestABlockedOneThatGoesBack(t *testing.T) {
	x := newPlant(t, "a!", "b!", "c!", "d")
	x.off["b"] = func(s *Seen) { s.Blocked = HeldThere }
	x.brings(0, "a")
	x.brings(least, "c")
	x.ends(least, Halt, Stop{Box: "b", Why: HeldThere})
	delete(x.off, "b")
	x.w = Watch{}
	x.brings(least, "b") // c had it before b, and that is no disagreement
	x.brings(least, "a", "b", "c", "d")
}
