package follow

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/goahead"
)

// A unit that goes from a to b, as a builder that moves units will sign it: b is the instance here.

func sysWith(assign string) map[string]string {
	return map[string]string{"system.yaml": strings.Replace(sysV1, "[{unit: tank, on: b}]", "["+assign+"]", 1), "units/pump/nautilus.yaml": "name: pump\n"}
}

const (
	pumpOnA = "{unit: tank, on: b}, {unit: pump, on: a}"
	pumpOnB = "{unit: tank, on: b}, {unit: pump, on: b}"
)

// newMove has pump on a, both instances on that version, and then a version on main that has it on b.
func newMove(t *testing.T) (b *box, before string) {
	t.Helper()
	b = newBox(t)
	before = b.version(sysWith(pumpOnA))
	b.sign(nil)
	b.fresh()
	b.version(sysWith(pumpOnB))
	return b, before
}

// stays has the instance at place i stay on the version c.
func (b *box) stays(r *goahead.Record, i int, c string) {
	b.t.Helper()
	sum, err := b.repo.FilesSum(ctx, c)
	if err != nil {
		b.t.Fatal(err)
	}
	r.Instances[i].Commit, r.Instances[i].Files = c, sum
}

var pumpAway = goahead.Move{Unit: "pump", From: "a", To: "b", State: goahead.Ordered}

// order is the go-ahead that has a let go of pump, and released the one after it.
func (b *box) order(before string) {
	b.t.Helper()
	b.sign(func(r *goahead.Record) {
		b.stays(r, 1, before)
		r.Moves = []goahead.Move{pumpAway}
	})
}

func (b *box) release() goahead.Move {
	m := pumpAway
	m.State, m.Order, m.Values = goahead.Released, b.prev, goahead.NoValues
	return m
}

func TestAUnitComesOnceTheOtherOneLetGo(t *testing.T) {
	t.Parallel()
	for name, asleep := range map[string]bool{"it hears each": false, "it hears the last alone": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, before := newMove(t)
			f := b.start()
			b.runs("tank=" + before)
			b.order(before)
			if !asleep {
				b.turn(f)
				b.runs("tank=" + before)
				if s := b.saved(); len(s.rec.Moves) != 1 || s.rec.Number != b.last.Number {
					t.Fatalf("it obeys %+v", s.rec)
				}
			}
			m := b.release()
			b.sign(func(r *goahead.Record) { r.Moves = []goahead.Move{m} })
			b.turn(f)
			b.runs("tank="+b.main, "pump="+b.main)
			// A start, and the next version, carry it on.
			b.plant.runs = map[string]string{}
			f = b.start()
			b.runs("tank="+b.main, "pump="+b.main)
			b.version(map[string]string{"units/x": "1"})
			b.sign(func(r *goahead.Record) { r.Moves = []goahead.Move{m} })
			b.turn(f)
			b.runs("tank="+b.main, "pump="+b.main)
			// One that joins again later takes the word of the one who signed.
			b.fresh()
			b.start()
			b.runs("tank="+b.main, "pump="+b.main)
		})
	}
}

// That units have moved is noted before the first go-ahead that says so is held, and not by any other.
func TestTheFirstMoveIsNoted(t *testing.T) {
	t.Parallel()
	b, before := newMove(t)
	noted := func() bool {
		_, err := os.Stat(filepath.Join(b.state, "units-have-moved"))
		return err == nil
	}
	f := b.start()
	b.version(map[string]string{"units/x": "1"})
	b.sign(func(r *goahead.Record) { b.stays(r, 0, before); b.stays(r, 1, before) })
	b.turn(f)
	if s := b.saved(); s.rec.Number != b.last.Number || noted() {
		t.Fatalf("it obeys %d, noted %v", s.rec.Number, noted())
	}
	b.order(before)
	b.kill = "save: marker written"
	if !b.turn(f) {
		t.Fatal("it didn't die")
	}
	if s := b.saved(); s.rec.Number == b.last.Number || !noted() {
		t.Errorf("it obeys %d, noted %v", s.rec.Number, noted())
	}
	// One that can't be noted isn't obeyed.
	os.Remove(filepath.Join(b.state, "units-have-moved"))
	if err := os.Mkdir(filepath.Join(b.state, "units-have-moved"), 0o700); err != nil {
		t.Fatal(err)
	}
	f = b.start()
	b.turn(f)
	if s := b.saved(); s.rec.Number == b.last.Number || !strings.Contains(f.News().Trouble, "can't be noted") {
		t.Errorf("it obeys %d: %+v", s.rec.Number, f.News())
	}
	if h, err := f.Obeyed(ctx); err != nil || h.Record.Number != b.saved().rec.Number || h.Mine {
		t.Errorf("%+v %v", h, err)
	}
}

func TestAMoveThatIsNotObeyed(t *testing.T) {
	t.Parallel()
	with := func(f func(*goahead.Move)) func(b *box, before string, r *goahead.Record) {
		return func(b *box, before string, r *goahead.Record) {
			m := b.release()
			f(&m)
			r.Moves = []goahead.Move{m}
		}
	}
	for name, c := range map[string]struct {
		change func(b *box, before string, r *goahead.Record) // of the go-ahead after the order
		why    string
	}{
		"not let go of yet": {func(b *box, _ string, r *goahead.Record) { r.Moves = []goahead.Move{pumpAway} }, "which was on a: that one may run it still"},
		"no word of it":     {func(b *box, _ string, r *goahead.Record) { r.Moves = nil }, "no longer says why a"},
		"another order":     {with(func(m *goahead.Move) { m.Order = strings.Repeat("3", 64) }), "can't follow"},
		"to another one":    {with(func(m *goahead.Move) { m.To = "c" }), "can't follow"},
		"on both": {func(b *box, before string, r *goahead.Record) {
			b.stays(r, 0, before)
			with(func(*goahead.Move) {})(b, before, r)
		}, "has the unit pump run on a and b"},
		"the other one's files aren't those": {func(b *box, before string, r *goahead.Record) {
			b.stays(r, 0, before)
			r.Instances[0].Files = strings.Repeat("0", 64)
			with(func(*goahead.Move) {})(b, before, r)
		}, "aren't the ones that were signed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, before := newMove(t)
			f := b.start()
			b.order(before)
			b.turn(f)
			number := b.last.Number
			b.sign(func(r *goahead.Record) { c.change(b, before, r) })
			b.turn(f)
			b.refused(f, c.why)
			b.runs("tank=" + before)
			if s := b.saved(); s.rec.Number != number {
				t.Errorf("it obeys number %d", s.rec.Number)
			}
		})
	}
}

// A step that can't be, in a go-ahead that this instance never heard, counts as one that it heard.
func TestABadStepOnTheWay(t *testing.T) {
	t.Parallel()
	b, before := newMove(t)
	f := b.start()
	// Nobody ordered a to let go.
	m := b.release()
	b.sign(func(r *goahead.Record) { b.stays(r, 1, before); r.Moves = []goahead.Move{m} })
	b.sign(func(r *goahead.Record) { r.Moves = []goahead.Move{m} })
	b.turn(f)
	b.refused(f, "which came before it, doesn't hold: it says that a let go")
	b.runs("tank=" + before)
}

// Each home that the history has needs a word: one that isn't an instance any more, and one from a branch.
func TestEveryEarlierHomeNeedsAWord(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	three := strings.Replace(sysWith(pumpOnA)["system.yaml"], "{name: b}", "{name: b}, {name: c}", 1)
	b.version(map[string]string{"system.yaml": strings.Replace(three, "on: a}]", "on: c}]", 1), "units/pump/nautilus.yaml": "name: pump\n"}) // never signed
	before := b.version(sysWith(pumpOnA))
	b.sign(nil)
	b.fresh()
	f := b.start()
	b.version(sysWith(pumpOnB))
	b.order(before)
	b.turn(f)
	m := b.release()
	b.sign(func(r *goahead.Record) { r.Moves = []goahead.Move{m} })
	b.turn(f)
	b.refused(f, "which was on c: that one may run it still")
	b.sign(func(r *goahead.Record) {
		r.Moves = []goahead.Move{m, {Unit: "pump", From: "c", To: "b", State: goahead.Off, By: "ann", Values: goahead.NoValues}}
	})
	b.turn(f)
	// The one that gave pump without a word of c stays in the chain, and only its own steps are looked at.
	if n := f.News(); n.Refused != "" {
		t.Errorf("refused: %s", n.Refused)
	}
	b.runs("tank="+b.main, "pump="+b.main)
}

// An instance that becomes the builder signs the moves again, halfway and after.
func TestAPromoteKeepsTheMoves(t *testing.T) {
	t.Parallel()
	for _, done := range []bool{false, true} {
		b := newPromoBox(t)
		before := b.version(sysWith(pumpOnA))
		b.sign(nil)
		b.fresh()
		b.version(sysWith(pumpOnB))
		b.start()
		b.order(before)
		want := pumpAway
		if done {
			want = b.release()
			b.sign(func(r *goahead.Record) { r.Moves = []goahead.Move{want} })
		}
		was, hash := b.last, b.prev
		if _, _, err, _ := b.promote(b.mine, yes); err != nil {
			t.Fatal(err)
		}
		b.builds(was, hash)
		if r, _ := b.top(); len(r.Moves) != 1 || r.Moves[0] != want {
			t.Errorf("done %v: %+v", done, r.Moves)
		}
	}
}

// A builder that can't build takes up the newest go-ahead that it signed itself, and notes its moves first.
func TestAnOwnGoAheadWithMovesIsNoted(t *testing.T) {
	t.Parallel()
	b, f, _ := leads(t)
	v2 := b.version(map[string]string{"units/tank/nautilus.yaml": tankTwo})
	b.signs(f, v2, pumpAway)
	b.down = true
	b.comes()
	if s := b.saved(); len(s.rec.Moves) != 1 {
		t.Fatalf("it obeys %+v", s.rec)
	}
	if _, err := os.Stat(filepath.Join(b.state, "units-have-moved")); err != nil {
		t.Error(err)
	}
}

// Who has which unit is taken from the files that had the signed hash, and no version is read twice for that.
func TestEachVersionIsReadOnce(t *testing.T) {
	t.Parallel()
	b, before := newMove(t)
	f := b.start()
	b.asked, b.exports = nil, nil
	count := func(in []string, c string) (n int) {
		for _, x := range in {
			if x == c {
				n++
			}
		}
		return n
	}
	// a is on a version that b doesn't run.
	b.version(map[string]string{"units/x": "1"})
	aOn := b.version(sysWith(pumpOnA))
	b.sign(func(r *goahead.Record) { b.stays(r, 1, before) })
	b.turn(f)
	if s := b.saved(); s.rec.Number != b.last.Number {
		t.Fatalf("it obeys %d: %+v", s.rec.Number, f.News())
	}
	if n := count(b.exports, aOn); n != 1 || len(b.asked) != 0 {
		t.Errorf("a's version was exported %d times, and the repo was asked for %q", n, b.asked)
	}
	// The next one names it again.
	b.exports = nil
	b.sign(func(r *goahead.Record) { b.stays(r, 0, aOn); b.stays(r, 1, before); r.Moves = nil })
	b.turn(f)
	if s := b.saved(); s.rec.Number != b.last.Number || count(b.exports, aOn) != 0 {
		t.Errorf("it obeys %d, and exported %q", s.rec.Number, b.exports)
	}
	// With another hash it is looked at again, and refused.
	b.sign(func(r *goahead.Record) {
		b.stays(r, 0, aOn)
		b.stays(r, 1, before)
		r.Instances[0].Files = strings.Repeat("0", 64)
	})
	b.turn(f)
	if s := b.saved(); s.rec.Number == b.last.Number || !strings.Contains(f.News().Refused, "aren't the ones that were signed") {
		t.Errorf("it obeys %d: %+v", s.rec.Number, f.News())
	}
}

// The go-ahead that b would have to sign gives pump to a, and c had it too, of which nothing says that it let go.
func TestAPromoteThatNobodyWouldObey(t *testing.T) {
	t.Parallel()
	b := newPromoBox(t)
	b.version(sysWith("{unit: tank, on: b}, {unit: pump, on: c}"))
	b.version(sysWith(pumpOnA))
	b.sign(func(r *goahead.Record) {
		r.Moves = []goahead.Move{{Unit: "pump", From: "x", To: "a", State: goahead.Never, Values: goahead.NoValues}}
	})
	b.fresh()
	b.start()
	if s := b.saved(); s.rec.Number != b.last.Number {
		t.Fatalf("it obeys %d", s.rec.Number)
	}
	tip := b.git(b.server, "rev-parse", "refs/reef/go")
	_, _, err, _ := b.promote(b.mine, yes)
	for _, w := range []string{"b can't become the builder", "the go-ahead that it has to sign", "c may run it still", "If the builder a can be reached", "start over with new keys"} {
		if !strings.Contains(fmt.Sprint(err), w) {
			t.Errorf("no %q in %v", w, err)
		}
	}
	if b.git(b.server, "rev-parse", "refs/reef/go") != tip {
		t.Error("it signed")
	}
}
