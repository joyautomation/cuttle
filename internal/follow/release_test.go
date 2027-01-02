package follow

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/goahead"
)

var pumpLeaves = goahead.Move{Unit: "pump", From: "b", To: "a", State: goahead.Ordered}

// newLeave has pump run on b, which is the instance here, and then a version on main that has it on a.
func newLeave(t *testing.T) (b *box, f *Follower, before string) {
	t.Helper()
	b = newBox(t)
	before = b.version(sysWith(pumpOnB))
	b.sign(nil)
	b.fresh()
	f = b.start()
	b.runs("tank="+before, "pump="+before)
	b.version(sysWith(pumpOnA))
	return b, f, before
}

// orders is the go-ahead that has b let go of pump.
func (b *box) orders(before string) {
	b.sign(func(r *goahead.Record) {
		b.stays(r, 0, before)
		r.Moves = []goahead.Move{pumpLeaves}
	})
}

func (b *box) releases(n int) {
	b.t.Helper()
	if len(b.plant.released) != n || slices.ContainsFunc(b.plant.released, func(u string) bool { return u != "pump" }) {
		b.t.Fatalf("released %q, want %d times pump\n%s", b.plant.released, n, strings.Join(b.log, "\n"))
	}
}

func TestAnOrderedUnitIsReleased(t *testing.T) {
	t.Parallel()
	b, f, before := newLeave(t)
	b.orders(before)
	b.turn(f)
	b.runs("tank=" + b.main)
	b.releases(1)
	if s := b.saved(); s.Units["pump"] != (unit{}) || s.Units["tank"].Good != b.main {
		t.Errorf("saved: %+v", s.Units)
	}
	b.turn(f)
	b.releases(1)
	// The next start asks once more: what it says is worked out by each process.
	b.plant.runs = map[string]string{}
	f = b.start()
	b.runs("tank=" + b.main)
	b.releases(2)
	// Once it is released by the go-ahead there is nothing more to do.
	m := pumpLeaves
	m.State, m.Order, m.Values = goahead.Released, b.prev, goahead.NoValues
	b.sign(func(r *goahead.Record) { r.Moves = []goahead.Move{m} })
	b.turn(f)
	b.turn(f)
	b.releases(2)
	if len(f.leaves) != 0 {
		t.Errorf("%+v", f.leaves)
	}
}

// What another instance is to let go of is left alone here.
func TestTheOrderOfAnotherInstanceReleasesNothing(t *testing.T) {
	t.Parallel()
	b, before := newMove(t)
	f := b.start()
	b.order(before)
	b.turn(f)
	if s := b.saved(); len(s.rec.Moves) != 1 {
		t.Fatalf("it obeys %+v", s.rec)
	}
	b.releases(0)
}

// A unit that can't be copied runs on, through the apply too, and is tried again with the next go-ahead only.
func TestAUnitThatCannotBeReleasedRunsOn(t *testing.T) {
	t.Parallel()
	b, f, before := newLeave(t)
	b.plant.noCopy = errors.New("its saved values can't be copied")
	b.orders(before)
	b.turn(f)
	b.turn(f)
	l := f.leaves["pump"]
	l.at = l.at.Add(-2 * tryAgain) // the minute is for one that is down
	f.leaves["pump"] = l
	b.turn(f)
	b.releases(1)
	b.runs("tank="+b.main, "pump="+before)
	req := b.plant.reqs[len(b.plant.reqs)-1]
	if req.Commit != b.main || req.Leave["pump"] != "its saved values can't be copied" {
		t.Errorf("%+v", req)
	}
	if b.saved().Units["pump"].Good != before {
		t.Errorf("saved: %+v", b.saved().Units)
	}
	if n := strings.Count(strings.Join(b.log, "\n"), "pump is to go to a, and isn't released: its saved values can't be copied"); n != 1 {
		t.Errorf("logged %d times", n)
	}
	b.plant.noCopy = nil
	b.orders(before)
	b.turn(f)
	b.releases(2)
	b.runs("tank=" + b.main)
}

// One that is down and has no copy yet is tried each minute, and at once with the next go-ahead and at a start.
func TestAUnitThatIsDownIsTriedAgain(t *testing.T) {
	t.Parallel()
	b, f, before := newLeave(t)
	b.orders(before)
	b.plant.noCopy = errors.New("no room")
	delete(b.plant.runs, "pump")
	b.turn(f)
	b.turn(f)
	b.releases(1)
	later := func(by time.Duration) {
		l := f.leaves["pump"]
		l.at = l.at.Add(-by)
		f.leaves["pump"] = l
	}
	later(tryAgain - 10*time.Second)
	b.turn(f)
	b.releases(1)
	later(10 * time.Second)
	b.turn(f)
	b.turn(f)
	b.releases(2)
	b.orders(before)
	b.turn(f)
	b.turn(f)
	b.releases(3)
	f = b.start()
	b.turn(f)
	b.releases(4)
	if n := strings.Count(strings.Join(b.log, "\n"), "pump is to go to a, and isn't released: no room"); n != 2 { // one for each serve
		t.Errorf("logged %d times", n)
	}
	b.plant.noCopy = nil
	later(tryAgain)
	b.turn(f)
	b.turn(f)
	b.releases(5)
	b.runs("tank=" + b.main)
}

// What keeps this instance from its own version doesn't keep the unit here.
func TestAReleaseWhileOtherVersionsWait(t *testing.T) {
	t.Parallel()
	b, f, before := newLeave(t)
	b.must(os.WriteFile(f.Dir.file(backFile), []byte("{"), 0o600))
	b.plant.runs = map[string]string{}
	f = b.start()
	b.runs("tank="+before, "pump="+before)
	if f.wayBad == "" {
		t.Fatal("back.json was read")
	}
	b.orders(before)
	b.turn(f)
	b.releases(1)
	if _, runs := b.plant.runs["pump"]; runs {
		t.Errorf("runs %v", b.plant.runs)
	}
}

// A person holds the units on an older version. The order ends that, and the unit goes also when that can't be told.
func TestAReleaseWhileAPersonHoldsTheUnits(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		spoil func(b *box, f *Follower)
		held  bool
	}{
		"the hold ends":      {func(*box, *Follower) {}, false},
		"nobody can compare": {func(_ *box, f *Follower) { f.Repo = noChanges{f.Repo} }, true},
		"its end can't be written": {func(b *box, f *Follower) {
			b.must(os.RemoveAll(f.Dir.file(backFile + ".tmp")))
			b.must(os.MkdirAll(f.Dir.file(backFile+".tmp")+"/x", 0o700))
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, f, v1, v2 := changed(t)
			b.must(b.goBack(f, v2))
			b.runs("pump="+v2, "tank="+v1)
			b.version(map[string]string{"system.yaml": strings.Replace(sysPump, "{unit: pump, on: b}", "{unit: pump, on: a}", 1)})
			c.spoil(b, f)
			b.orders(v2)
			b.turn(f)
			b.releases(1)
			if _, runs := b.plant.runs["pump"]; runs || (f.News().Held != nil) != c.held {
				t.Errorf("runs %v, news %+v", b.plant.runs, f.News())
			}
			if c.held && b.plant.runs["tank"] != v1 {
				t.Errorf("tank runs %v", b.plant.runs)
			}
			b.turn(f)
			b.releases(1)
		})
	}
}

// Before the first apply nothing is stopped: a version that can't be read ends no controller.
func TestNoReleaseBeforeTheUnitsHadTheirTurn(t *testing.T) {
	t.Parallel()
	b, f, before := newLeave(t)
	b.orders(before)
	b.kill = "save: state synced"
	if !b.turn(f) {
		t.Fatal("it didn't die")
	}
	b.releases(0)
	b.plant.fails = errors.New("it can't be read")
	f = b.start()
	b.turn(f)
	b.releases(0)
	const says = "pump is to go to a, and isn't released before the units here have had their start"
	if f.began {
		t.Fatal("the units had their start")
	}
	f.turn(ctx)
	if n := f.News(); !strings.HasSuffix(n.Trouble, "it can't be read. "+says) || strings.Count(strings.Join(b.log, "\n"), says) != 1 {
		t.Errorf("the page has %q, and the log %q", n.Trouble, b.log)
	}
	f.holds(hearHold, "The server is silent")
	if n := f.News(); n.Waiting != says+". The server is silent" {
		t.Errorf("the page has %q", n.Waiting)
	}
	f.hold = free
	b.plant.fails = nil
	b.turn(f)
	b.releases(1)
	if f.holds(copyHold, "x"); f.News().Waiting != says+". x" {
		t.Errorf("the page has %q", f.News().Waiting)
	}
	f.st.rec.Moves = nil
	if f.holds(hearHold, "x"); f.News().Waiting != "x" {
		t.Errorf("without an order the page has %q", f.News().Waiting)
	}
}

// Serve ends in the middle: no word of a failure, and the next start does it.
func TestAReleaseThatIsCutOff(t *testing.T) {
	t.Parallel()
	b, f, before := newLeave(t)
	b.plant.noCopy = contract.ErrCutOff
	b.orders(before)
	b.turn(f)
	if len(f.leaves) != 0 {
		t.Errorf("%+v", f.leaves)
	}
}
