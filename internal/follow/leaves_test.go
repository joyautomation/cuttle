package follow

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/unitmoves"
)

func (b *box) wasHere(want bool) {
	b.t.Helper()
	if here, err := unitmoves.WasHere(b.state, "pump"); here != want || err != nil {
		b.t.Fatalf("pump was here: %v %v, want %v", here, err, want)
	}
}

func TestTheOrderIsRemembered(t *testing.T) {
	t.Parallel()
	b, f, before := newLeave(t)
	b.orders(before)
	b.turn(f)
	b.releases(1)
	b.wasHere(true)
	b.orders(before) // pump is off the state since
	b.turn(f)
	b.wasHere(true)
	b.plant.runs = map[string]string{}
	f = b.start()
	b.wasHere(true)
	if log := strings.Join(b.log, "\n"); !strings.Contains(log, "pump is released") || strings.Contains(log, "pump is to go") {
		t.Error("it was here, and was released:", log)
	}
	if had, joined := f.Dir.Had("tank"); !had || !joined {
		t.Error("tank runs here")
	}
	if had, joined := f.Dir.Had("pump"); had || !joined {
		t.Error("pump is gone")
	}
	if (state{Units: map[string]unit{"tank": {Refused: "c"}}}).had("tank") {
		t.Error("tank never ran well")
	}
	if _, joined := OpenDir(t.TempDir()).Had("tank"); joined {
		t.Error("nobody joined there")
	}

	// Another machine under this name, or this one with an empty folder.
	b.fresh()
	b.log = nil
	f = b.start()
	b.wasHere(false)
	b.orders(before)
	b.turn(f)
	b.wasHere(false)
	if log := strings.Join(b.log, "\n"); strings.Contains(log, "is released") || !strings.Contains(log, "pump is to go to a. It doesn't run here, but it isn't released") {
		t.Error("it never was here:", log)
	}
	if page, err := json.Marshal(f.News()); err != nil || strings.Contains(string(page), "released") {
		t.Errorf("the page has it as released: %s %v", page, err)
	}
}

// Killed between the note and the state, it has the same answer after the next start.
func TestTheOrderIsRememberedThroughAKill(t *testing.T) {
	t.Parallel()
	b, f, before := newLeave(t)
	b.orders(before)
	b.kill = "save: marker written"
	if !b.turn(f) {
		t.Fatal("it didn't die")
	}
	b.wasHere(true)
	f = b.start()
	b.turn(f)
	b.wasHere(true)
}

// pump went away, came back and is ordered away once more while this instance was cut off. It had it only before that.
func TestAnOrderAfterAStayThatWasNotSeen(t *testing.T) {
	t.Parallel()
	b, f, before := newLeave(t)
	b.orders(before)
	b.turn(f)
	b.wasHere(true)
	onA := b.main
	out := pumpLeaves
	out.State, out.Order, out.Values = goahead.Released, b.prev, goahead.NoValues
	b.sign(func(r *goahead.Record) { r.Moves = []goahead.Move{out} })
	back := goahead.Move{Unit: "pump", From: "a", To: "b", State: goahead.Ordered}
	onB := b.version(sysWith(pumpOnB))
	b.sign(func(r *goahead.Record) { b.stays(r, 1, onA); r.Moves = []goahead.Move{back, out} })
	back.State, back.Order, back.Values = goahead.Released, b.prev, goahead.NoValues
	b.sign(func(r *goahead.Record) { r.Moves = []goahead.Move{back} })
	b.version(sysWith(pumpOnA))
	b.sign(func(r *goahead.Record) { b.stays(r, 0, onB); r.Moves = []goahead.Move{back, pumpLeaves} })
	b.turn(f)
	if s := b.saved(); s.rec.Number != b.last.Number {
		t.Fatalf("it obeys number %d, not %d: %+v", s.rec.Number, b.last.Number, f.News())
	}
	b.wasHere(false)
}

// A join names a go-ahead that this instance never saw, and what came before that isn't known.
func TestAnOrderAfterAJoinThatSkipsSome(t *testing.T) {
	t.Parallel()
	b, f, before := newLeave(t)
	b.orders(before)
	b.turn(f)
	b.wasHere(true)
	b.orders(before)
	if _, err := OpenDir(b.state).Join(b.join(), JoinOpts{Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	b.plant.runs = map[string]string{}
	b.start()
	if s := b.saved(); s.rec.Number != b.last.Number {
		t.Fatalf("it obeys number %d, not %d", s.rec.Number, b.last.Number)
	}
	b.wasHere(false)
}

// What a report is made from: nothing before the units had their turn by just that go-ahead.
func TestLeaving(t *testing.T) {
	t.Parallel()
	b, f, before := newLeave(t)
	if l := f.Leaving(); len(l.Units) != 0 {
		t.Errorf("before the order: %+v", l)
	}
	b.plant.noCopy = &reconcile.NoCopyError{Runs: true, Err: errors.New("x")}
	b.orders(before)
	b.turn(f)
	want := func(noCopy bool) {
		t.Helper()
		if l := f.Leaving(); l.By != b.prev || !slices.Equal(l.Units, []Leave{{"pump", "a", noCopy}}) {
			t.Errorf("%+v", l)
		}
	}
	want(true)
	b.plant.noCopy = &reconcile.NoCopyError{Err: errors.New("x")} // stopped all the same
	b.orders(before)
	b.turn(f)
	want(false)
	b.plant.noCopy = nil
	b.orders(before)
	b.turn(f)
	want(false)
	s := f.st.clone()
	s.Seen.Hash = "newer"
	f.setState(s)
	if l := f.Leaving(); l.By != "" || len(l.Units) != 0 {
		t.Errorf("by a go-ahead whose turn hasn't come: %+v", l)
	}
	b.plant.runs = map[string]string{}
	b.plant.fails = errors.New("it can't be read") // so there is no first apply
	f = b.start()
	if l := f.Leaving(); !f.began && len(l.Units) != 0 {
		t.Errorf("before the units had their turn: %+v", l)
	}
	f.setState(state{})
	if l := f.Leaving(); l.By != "" || len(l.Units) != 0 {
		t.Errorf("it obeys nothing: %+v", l)
	}
}
