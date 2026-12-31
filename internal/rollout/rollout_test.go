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
// - has nothing to do for the change.
func newPlant(t *testing.T, names ...string) *plant {
	x := &plant{t: t, now: time.Now(), off: map[string]func(*Seen){},
		p: Plan{Commit: "v2", Window: window, Grace: grace}, landed: Landed{Term: 1, Commits: map[string]string{}}}
	for _, n := range names {
		b := Box{Name: strings.Trim(n, "+-"), New: strings.HasSuffix(n, "+")}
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

// Each silence has the whole of Grace.
func TestSilenceIsCountedFromItsStart(t *testing.T) {
	x := newPlant(t, "a", "b")
	x.brings(0, "a")
	for range 3 {
		x.off["a"] = func(s *Seen) { s.Heard = false }
		if s, _ := x.after(grace - tick); s.Do != Wait {
			t.Fatalf("%+v", s)
		}
		delete(x.off, "a")
		x.after(tick)
	}
	x.off["a"] = func(s *Seen) { s.Heard = false }
	x.ends(grace, Halt, Stop{Box: "a", Why: Silent})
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
	x.ends(window, Done, Stop{})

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
