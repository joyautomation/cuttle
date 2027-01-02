package goahead

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// world is a system repo that is made up: each version has units on instances, and a history.
type world struct {
	at, homes map[string]Places
	gave      map[string]bool // "pump on a"
	asked     int             // how often the history was read
}

// v is the commit with this digit.
func v(n string) string { return strings.Repeat(n, 40) }

// places reads "pump:a tank:b".
func places(s string) Places {
	p := Places{}
	for _, f := range strings.Fields(s) {
		u, on, _ := strings.Cut(f, ":")
		if p[u] == nil {
			p[u] = map[string]bool{}
		}
		p[u][on] = true
	}
	return p
}

func (w *world) look() Look {
	get := func(m map[string]Places, c string) (Places, error) {
		if p, ok := m[c]; ok {
			return p, nil
		}
		return nil, errors.New("no such version")
	}
	return Look{
		At:    func(c string) (Places, error) { return get(w.at, c) },
		Homes: func(c string) (Places, error) { w.asked++; return get(w.homes, c) },
		Gave:  func(u, on string) (bool, error) { return w.gave[u+" on "+on], nil },
	}
}

// runs is a record by which each instance has the version, "a1 b2".
func runs(s string, ms ...Move) Record {
	r := Record{Term: 1, Number: 1, At: at, Complete: true, Moves: ms}
	for _, f := range strings.Fields(s) {
		r.Instances = append(r.Instances, Instance{f[:1], v(f[1:]), filesA})
	}
	return r
}

var (
	hash1, hash2 = strings.Repeat("1", 64), strings.Repeat("2", 64)
	ordered      = Move{Unit: "pump", From: "a", To: "b", State: Ordered}
	released     = Move{Unit: "pump", From: "a", To: "b", State: Released, Order: hash1, Values: hash2}
	off          = Move{Unit: "pump", From: "a", To: "b", State: Off, By: "ann", Values: NoValues}
	never        = Move{Unit: "pump", From: "c", To: "b", State: Never, Values: NoValues}
)

// pump is on a in version 1 and on b in version 2, where a branch once had it on c too in version 3.
func moving() *world {
	return &world{
		at:    map[string]Places{v("1"): places("pump:a tank:b"), v("2"): places("pump:b tank:b"), v("3"): places("pump:b tank:b"), v("4"): places("pump:a tank:b"), v("5"): places("pump:c tank:b"), v("6"): places("tank:b")},
		homes: map[string]Places{v("1"): places("pump:a tank:b"), v("2"): places("pump:a pump:b tank:b"), v("3"): places("pump:a pump:b pump:c tank:b"), v("4"): places("pump:a pump:b tank:b"), v("5"): places("pump:a pump:b pump:c tank:b"), v("6"): places("pump:a pump:b tank:b")},
	}
}

func refusal(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Errorf("refused: %v", err)
		}
		return
	}
	refusedFor(t, err, want)
}

func with(m Move, f func(*Move)) Move { f(&m); return m }

func TestTheFormOfAMove(t *testing.T) {
	a := newKey(t, "a", "")
	keys := keysOf(t, a)
	for name, tc := range map[string]struct {
		ms   []Move
		want string
	}{
		"each state":           {[]Move{never, with(off, func(m *Move) { m.Unit = "quay" }), with(ordered, func(m *Move) { m.Unit = "rake" }), with(released, func(m *Move) { m.Unit = "silo" })}, ""},
		"two instances":        {[]Move{released, never}, ""},
		"an unknown state":     {[]Move{with(ordered, func(m *Move) { m.State = "paused" })}, "state"},
		"no state":             {[]Move{with(ordered, func(m *Move) { m.State = "" })}, "state"},
		"to itself":            {[]Move{with(ordered, func(m *Move) { m.To = "a" })}, "name"},
		"no unit":              {[]Move{with(ordered, func(m *Move) { m.Unit = "" })}, "name"},
		"a bad from":           {[]Move{with(ordered, func(m *Move) { m.From = "../a" })}, "name"},
		"a bad to":             {[]Move{with(ordered, func(m *Move) { m.To = "B" })}, "name"},
		"released, no order":   {[]Move{with(released, func(m *Move) { m.Order = "" })}, "order"},
		"ordered, an order":    {[]Move{with(ordered, func(m *Move) { m.Order = hash1 })}, "order"},
		"never, an order":      {[]Move{with(never, func(m *Move) { m.Order = hash1 })}, "order"},
		"off, nobody":          {[]Move{with(off, func(m *Move) { m.By = "" })}, "person"},
		"off, a line end":      {[]Move{with(off, func(m *Move) { m.By = "a\nb" })}, "person"},
		"off, a long name":     {[]Move{with(off, func(m *Move) { m.By = strings.Repeat("a", maxBy+1) })}, "person"},
		"released, a person":   {[]Move{with(released, func(m *Move) { m.By = "ann" })}, "person"},
		"ordered, with values": {[]Move{with(ordered, func(m *Move) { m.Values = NoValues })}, "values"},
		"released, no values":  {[]Move{with(released, func(m *Move) { m.Values = "" })}, "values"},
		"twice from one":       {[]Move{ordered, released}, "twice"},
		"out of order":         {[]Move{never, released}, "not in order"},
	} {
		t.Run(name, func(t *testing.T) {
			r := runs("a1 b1", tc.ms...)
			r.V, r.System, r.Builder, r.Key = Format, a.System, a.Builder, a.ID()
			b, err := r.encode()
			if err != nil {
				t.Fatal(err)
			}
			got, err := keys.Open(raw(a, string(b)))
			refusal(t, err, tc.want)
			if err == nil && !reflect.DeepEqual(got.Moves, tc.ms) {
				t.Errorf("%+v", got.Moves)
			}
			if _, _, err := a.Sign(r); (err == nil) != (tc.want == "") {
				t.Errorf("signed: %v", err)
			}
		})
	}
}

// What a system that never moved a unit signs is the same, byte for byte, as before there were moves.
func TestARecordWithoutMovesIsAsBefore(t *testing.T) {
	w := &world{at: map[string]Places{v("1"): places("tank:b")}, homes: map[string]Places{}}
	first := runs("a1 b1")
	r, err := first.Follow(&first, hash1, nil, w.look())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := r.encode()
	want := `{"v":0,"system":"","term":1,"number":1,"builder":"","key":"","prev":"","at":"` + at + `","complete":true,"instances":[{"name":"a","commit":"` +
		v("1") + `","files":"` + filesA + `"},{"name":"b","commit":"` + v("1") + `","files":"` + filesA + `"}],"moves":[]}` + "\n"
	if string(b) != want {
		t.Errorf("%s", b)
	}
	if w.asked != 0 {
		t.Error("the whole history was read, and no unit is new")
	}
}

func TestOnceReadsEachVersionOnce(t *testing.T) {
	n, bad := map[string]int{}, true
	read := func(c string) (Places, error) {
		if n[c]++; c == "bad" && bad {
			return nil, errors.New("no")
		}
		return Places{c: nil}, nil
	}
	l := Once(Look{At: read, Homes: read})
	for range 2 {
		for _, f := range []func(string) (Places, error){l.At, l.Homes} {
			if p, err := f("a"); err != nil || len(p) != 1 {
				t.Error(p, err)
			}
		}
	}
	if n["a"] != 2 {
		t.Errorf("read %d times by two", n["a"])
	}
	if _, err := l.At("bad"); err == nil {
		t.Error("no error")
	}
	bad = false
	if p, err := l.At("bad"); err != nil || len(p) != 1 {
		t.Error("an error is kept")
	}
}

func TestWhatFits(t *testing.T) {
	for name, tc := range map[string]struct {
		r    Record
		want string
	}{
		"before":                  {runs("a1 b1"), ""},
		"on both":                 {runs("a1 b2"), "run on a and b"},
		"on both, and released":   {runs("a1 b2", released), "run on a and b"},
		"ordered":                 {runs("a2 b1", ordered), ""},
		"ordered, and there":      {runs("a2 b2", ordered), "before a has let go"},
		"ordered, and still on a": {runs("a1 b1", ordered), "moves it away from there"},
		"released":                {runs("a2 b2", released), ""},
		"released, and back":      {runs("a4 b4", released), "moves it away from there"},
		"a version that is gone":  {runs("a9 b1"), "no such version"},
	} {
		err := tc.r.Fits(moving().look())
		if name == "a version that is gone" {
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		t.Run(name, func(t *testing.T) { refusal(t, err, tc.want) })
	}
}

func TestStepsOfAMove(t *testing.T) {
	to := func(m Move, n string) Move { m.To = n; return m }
	for name, tc := range map[string]struct {
		last, r Record
		gave    string
		want    string
	}{
		"none":                                {runs("a1 b1"), runs("a2 b2"), "", ""},
		"ordered":                             {runs("a1 b1"), runs("a2 b1", ordered), "", ""},
		"ordered, never had it":               {runs("a6 b6"), runs("a2 b1", ordered), "", "which it doesn't have"},
		"waits":                               {runs("a2 b1", ordered), runs("a2 b1", ordered), "", ""},
		"released":                            {runs("a2 b1", ordered), runs("a2 b2", released), "", ""},
		"released under another order":        {runs("a2 b1", ordered), runs("a2 b2", with(released, func(m *Move) { m.Order = hash2 })), "", "can't follow"},
		"released to another one":             {runs("a2 b1", ordered), runs("a2 b1", to(released, "c")), "", "can't follow"},
		"released without an order":           {runs("a1 b1"), runs("a2 b2", released), "", "didn't order that"},
		"off after the order":                 {runs("a2 b1", ordered), runs("a2 b2", off), "", ""},
		"off without one":                     {runs("a1 b1"), runs("a2 b2", off), "", ""},
		"never after the order":               {runs("a2 b1", ordered), runs("a2 b2", with(never, func(m *Move) { m.From = "a" })), "", "can't follow"},
		"carried on":                          {runs("a2 b2", released), runs("a3 b2", released), "", ""},
		"other values later":                  {runs("a2 b2", released), runs("a2 b2", with(released, func(m *Move) { m.Values = NoValues })), "", "can't follow"},
		"ordered once more":                   {runs("a2 b2", released), runs("a2 b1", ordered), "", "can't follow"},
		"dropped":                             {runs("a2 b2", released), runs("a2 b2"), "", "no longer says why a"},
		"dropped as the unit goes":            {runs("a2 b2", released), runs("a6 b6"), "", "no longer says why a"},
		"back, and never there":               {runs("a2 b1", ordered), runs("a4 b4", Move{Unit: "pump", From: "b", To: "a", State: Never, Values: NoValues}), "", ""},
		"never":                               {runs("a1 b1"), runs("a1 b1", never), "", ""},
		"never, and the last one gave it":     {runs("a1 b1"), runs("a2 b2", with(never, func(m *Move) { m.From = "a" })), "", "a go-ahead gave it there"},
		"never, and an earlier one gave it":   {runs("a1 b1"), runs("a1 b1", never), "pump on c", "a go-ahead gave it there"},
		"never, carried on: not asked again":  {runs("a1 b1", never), runs("a1 b1", never), "pump on c", ""},
		"never, and another unit was there":   {runs("a1 b1"), runs("a1 b1", never), "tank on c", ""},
		"the order of one lets go of another": {runs("a2 b1", ordered), runs("a2 b2", released, with(released, func(m *Move) { m.From = "c" })), "", "c let go of the unit pump"},
	} {
		t.Run(name, func(t *testing.T) {
			w := moving()
			w.gave = map[string]bool{tc.gave: true}
			refusal(t, tc.r.Steps(tc.last, hash1, w.look()), tc.want)
		})
	}
}

func TestWhoMayRunItStill(t *testing.T) {
	homes := map[string]bool{"a": true, "b": true, "c": true, "gone": false}
	for name, tc := range map[string]struct {
		ms   []Move
		on   string
		want string
	}{
		"no move":                    {nil, "b", "a c"},
		"one of two":                 {[]Move{released}, "b", "c"},
		"both":                       {[]Move{released, never}, "b", ""},
		"still ordered":              {[]Move{ordered, never}, "b", "a"},
		"another unit's":             {[]Move{with(released, func(m *Move) { m.Unit = "tank" }), never}, "b", "a"},
		"for another instance alone": {[]Move{released, with(never, func(m *Move) { m.From = "b" })}, "c", "a b"},
	} {
		if got := strings.Join(runs("a1 b1", tc.ms...).Unfinished("pump", tc.on, homes), " "); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	if got := runs("a1 b1").Unfinished("tank", "b", map[string]bool{"b": true}); got != nil {
		t.Errorf("a unit without another home: %v", got)
	}
}

// pump goes from a to b, back, and on to c: an old word of a's never counts for a later move.
func TestThereAndBackAndOn(t *testing.T) {
	w := moving()
	look := w.look()
	first := runs("a1 b1 c1")
	next := func(last Record, hash, s, want string, change ...Move) Record {
		t.Helper()
		r, err := runs(s).Follow(&last, hash, change, look)
		refusal(t, err, want)
		return r
	}
	next(first, hash1, "a2 b2 c2", "a may run it still")
	next(first, hash1, "a2 b2 c2", "didn't order that", released)
	r := next(first, hash1, "a2 b1 c1", "", ordered)
	next(r, hash1, "a2 b2 c2", "before a has let go")
	r = next(r, hash1, "a2 b2 c2", "", released)
	if len(r.Moves) != 1 || r.Moves[0] != released {
		t.Fatalf("%+v", r.Moves)
	}
	// Back to a.
	next(r, hash2, "a4 b4 c4", "b may run it still")
	back := Move{Unit: "pump", From: "b", To: "a", State: Ordered}
	r = next(r, hash2, "a2 b4 c4", "", back)
	backed := with(back, func(m *Move) { m.State, m.Order, m.Values = Released, hash2, hash1 })
	r = next(r, hash2, "a4 b4 c4", "", backed)
	if len(r.Moves) != 1 || r.Moves[0] != backed {
		t.Fatalf("a's word is still there: %+v", r.Moves)
	}
	// On to c.
	next(r, hash1, "a5 b5 c5", "a and b may run it still")
	on := Move{Unit: "pump", From: "a", To: "c", State: Ordered}
	r = next(r, hash1, "a5 b5 c4", "", on)
	r = next(r, hash1, "a5 b5 c5", "", with(on, func(m *Move) { m.State, m.Order, m.Values = Released, hash1, NoValues }))
	if len(r.Moves) != 2 {
		t.Errorf("%+v", r.Moves)
	}
	// Once a unit moved, a home that the history gets later counts at the next go-ahead, not first at a start.
	w.homes[v("5")]["pump"]["d"] = true
	next(r, hash2, "a5 b5 c5", "d may run it still")
}

func TestWhatFollowRefuses(t *testing.T) {
	w := moving()
	if _, err := runs("a1 b1").Follow(nil, "", nil, w.look()); err != nil {
		t.Errorf("the first go-ahead: %v", err)
	}
	_, err := runs("a2 b1").Follow(nil, "", []Move{ordered}, w.look())
	refusedFor(t, err, "can't move a unit")
	last := runs("a1 b1")
	_, err = runs("a2 b1").Follow(&last, hash1, []Move{with(ordered, func(m *Move) { m.State = "x" })}, w.look())
	refusedFor(t, err, "state")
	// A home from a branch alone needs a word too.
	last = runs("a2 b1", ordered)
	_, err = runs("a2 b3").Follow(&last, hash1, []Move{released}, w.look())
	refusedFor(t, err, "c may run it still")
	if _, err = runs("a2 b3").Follow(&last, hash1, []Move{released, never}, w.look()); err != nil {
		t.Error(err)
	}
	// What can't be read is no refusal, and no go-ahead.
	delete(w.homes, v("3"))
	if _, err = runs("a2 b3").Follow(&last, hash1, []Move{released, never}, w.look()); err == nil || errors.As(err, new(*Refused)) {
		t.Errorf("a history that can't be read: %v", err)
	}
	// A unit that its instance had before, by a renamed instance say, goes on.
	w = &world{at: map[string]Places{v("1"): places("tank:b"), v("2"): places("tank:b")}, homes: map[string]Places{v("2"): places("tank:b tank:old")}}
	last = runs("a1 b1")
	if _, err = runs("a2 b2").Follow(&last, hash1, nil, w.look()); err != nil {
		t.Error(err)
	}
}
