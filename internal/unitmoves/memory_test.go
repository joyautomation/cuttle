package unitmoves

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/joyautomation/reef/internal/goahead"
)

// Whether the state folder had the unit is settled by the first go-ahead with the order, and goes with that order.
func TestWasHere(t *testing.T) {
	m := func(from, to, state string) goahead.Move {
		return goahead.Move{Unit: "pump", From: from, To: to, State: state}
	}
	order, done := m("b", "a", goahead.Ordered), m("b", "a", goahead.Released)
	rec := func(ms ...goahead.Move) goahead.Record { return goahead.Record{Moves: ms} }
	type step struct {
		had  bool // what the folder's own records say then
		held []goahead.Record
		want bool
	}
	one := func(had bool, want bool, ms ...goahead.Move) step {
		return step{had, []goahead.Record{rec(ms...)}, want}
	}
	for name, steps := range map[string][]step{
		"it was here":                        {one(true, true, order)},
		"it wasn't":                          {one(false, false, order)},
		"released since, and asked again":    {one(true, true, order), one(false, true, order)},
		"no memory never becomes one":        {one(false, false, order), one(true, false, order)},
		"the order of another instance":      {one(true, false, m("c", "a", goahead.Ordered))},
		"it is over":                         {one(true, true, order), one(true, false, done)},
		"there, back, and away again":        {one(true, true, order), one(false, false, done), one(true, false, m("a", "b", goahead.Released)), one(true, true, order)},
		"back, and it never ran there again": {one(true, true, order), one(false, false, m("a", "b", goahead.Released)), one(false, false, order)},
		"back, and that wasn't seen":         {one(true, true, order), {false, []goahead.Record{rec(done), rec(m("a", "b", goahead.Released)), rec(order)}, false}},
		"back unseen, and it is still here":  {one(true, true, order), {true, []goahead.Record{rec(done), rec(m("a", "b", goahead.Released)), rec(order)}, true}},
		"nobody knows what came between":     {one(true, true, order), {false, []goahead.Record{{}, rec(order)}, false}},
		"asked again twice, one not seen":    {one(true, true, order), {false, []goahead.Record{rec(order), rec(order)}, true}},
		"to another one now":                 {one(true, true, order), one(false, false, m("b", "c", goahead.Ordered))},
	} {
		t.Run(name, func(t *testing.T) {
			state := t.TempDir()
			if here, err := WasHere(state, "pump"); here || err != nil {
				t.Fatal(here, err)
			}
			for i, s := range steps {
				box := Box{"b", func(unit string) bool { return unit == "pump" && s.had }}
				if err := MarkFor(state, box, s.held...); err != nil {
					t.Fatal(err)
				}
				if here, err := WasHere(state, "pump"); here != s.want || err != nil {
					t.Fatalf("step %d: %v %v", i, here, err)
				}
			}
			// Another state folder under the same name knows nothing of it.
			if here, _ := WasHere(t.TempDir(), "pump"); here {
				t.Error("a new folder had it")
			}
		})
	}

	had := Box{"b", func(string) bool { return true }}
	state := t.TempDir()
	p := filepath.Join(state, markFile)
	for name, c := range map[string]struct {
		file string
		box  Box
		err  bool
	}{
		"a note without the field": {`{"moves":[{"unit":"pump","from":"b","to":"a","state":"ordered","order":"","by":"","values":""}]}`, had, false},
		"a damaged note":           {"{", had, true},
		"nobody can tell":          {"{}", Box{Name: "b"}, false},
	} {
		if err := os.WriteFile(p, []byte(c.file), 0o600); err != nil {
			t.Fatal(err)
		}
		if here, err := WasHere(state, "pump"); here || (err != nil) != c.err {
			t.Errorf("%s: %v %v", name, here, err)
		}
		if err := MarkFor(state, c.box, rec(order)); err != nil {
			t.Fatal(err)
		}
		if here, err := WasHere(state, "pump"); here || err != nil {
			t.Errorf("%s, and then the order: %v %v", name, here, err)
		}
	}
}
