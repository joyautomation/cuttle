package remote

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/goahead"
)

func assigned(units string) string {
	return "version: 1\ninstances: [{name: plc-1}, {name: plc-2}]\nassign: [" + units + "]\nroles: [{role: builder, on: plc-1}]\n"
}

// signs puts a go-ahead on the server that follows the last one, with these moves, as a builder that moves units will.
func (g *goFixture) signs(ms ...goahead.Move) goahead.Record {
	g.t.Helper()
	s := g.r.sign
	last, err := s.mine(ctx, g.goRefs()["go"])
	g.ok(err)
	rec := goahead.Record{Term: last.rec.Term, Number: last.rec.Number + 1, Prev: last.hash, At: last.rec.At, Complete: true, Instances: last.rec.Instances}
	rec, err = rec.Follow(&last.rec, last.hash, ms, s.look(ctx))
	g.ok(err)
	data, sig, err := g.key.Sign(rec)
	g.ok(err)
	oid, err := g.repo.WriteGoAhead(ctx, data, sig, parents(last, g.main, rec.Instances))
	g.ok(err)
	g.ok(g.repo.SetGoRef(ctx, "go", oid))
	g.server("fetch", "-q", g.sys, "+"+oid+":"+goRef)
	return rec
}

var fromPlc3 = goahead.Move{Unit: "pump", From: "plc-3", To: "plc-2", State: goahead.Never, Values: goahead.NoValues}

// The pushes that come after a move say of it what the one before said, and a try that is given up changes nothing of that.
func TestEachPushCarriesTheMovesOn(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, assigned("{unit: pump, on: plc-2}"))
	g.ok(g.r.PushMain(ctx, g.main))
	if r := g.has(g.main); len(r.Moves) != 0 {
		t.Fatalf("%+v", r.Moves)
	}
	g.signs(fromPlc3)
	// Each one that is saved is shown first, and isn't saved when that fails.
	var held []string
	full := errors.New("the disk is full")
	g.r.NoteMoves(func(x goahead.Record) error {
		held = append(held, fmt.Sprint(x.Number, len(x.Moves), g.goRefs()["pending"] != ""))
		return full
	}, func() ([]goahead.Move, error) { return nil, nil })
	was := g.goRefs()
	if err := g.r.PushMain(ctx, g.merge("f", "1")); !errors.Is(err, full) || !maps.Equal(was, g.goRefs()) {
		t.Fatalf("%v, saved %v", err, g.goRefs())
	}
	full, held = nil, nil
	g.change("2")
	if want := []string{"3 1 false", "3 1 true"}; !slices.Equal(held, want) {
		t.Errorf("held %q, want %q", held, want)
	}
	if r := g.has(g.main); len(r.Moves) != 1 || r.Moves[0] != fromPlc3 {
		t.Errorf("%+v", r.Moves)
	}
	// The same once more, also after a restart, is the same go-ahead.
	tip := g.at(goRef)
	g.open()
	g.ok(g.r.PushMain(ctx, g.main))
	if g.at(goRef) != tip {
		t.Error("it signed again")
	}
}

// A version that puts a unit where another instance may run it isn't signed, whoever asks.
func TestAMoveIsNotSigned(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, assigned("{unit: pump, on: plc-1}"))
	g.ok(g.r.PushMain(ctx, g.main))
	was, tip := g.main, g.at(goRef)
	g.merge("system.yaml", assigned("{unit: pump, on: plc-2}"))
	g.refused(g.r.PushMain(ctx, g.main), "it gives the unit pump to plc-2, and plc-1 may run it still")
	if g.at(goRef) != tip || g.at(mainRef) != was {
		t.Error("something went to the server")
	}
	// In two steps it is the same.
	g.main = was
	g.merge("system.yaml", assigned(""))
	g.ok(g.r.PushMain(ctx, g.main))
	g.merge("system.yaml", assigned("{unit: pump, on: plc-2}"))
	g.refused(g.r.PushMain(ctx, g.main), "plc-1 may run it still")
}

func (g *goFixture) gives(unit, instance string, want bool) {
	g.t.Helper()
	got, err := g.r.sign.gave(ctx, unit, instance)
	if err != nil || got != want {
		g.t.Errorf("%s on %s: %v %v, want %v", unit, instance, got, err, want)
	}
}

func TestWhoWasEverGivenAUnit(t *testing.T) {
	t.Parallel()
	// Before the first go-ahead pump was on plc-9, and this builder signed nothing.
	g := newGoFixture(t, strings.Replace(assigned("{unit: pump, on: plc-9}"), "{name: plc-2}", "{name: plc-2}, {name: plc-9}", 1))
	g.merge("system.yaml", assigned("{unit: tank, on: plc-1}"))
	g.server("fetch", "-q", g.sys, "+"+g.main+":refs/heads/main")
	g.ok(g.r.PushMain(ctx, g.main))
	g.gives("pump", "plc-9", true)
	g.gives("pump", "plc-2", false)
	g.gives("tank", "plc-1", true)
	g.gives("tank", "plc-2", false)
	g.merge("system.yaml", assigned("{unit: tank, on: plc-1}, {unit: lift, on: plc-2}"))
	g.ok(g.r.PushMain(ctx, g.main))
	g.merge("system.yaml", assigned("{unit: tank, on: plc-1}"))
	g.ok(g.r.PushMain(ctx, g.main))
	g.gives("lift", "plc-2", true) // two go-aheads back
	g.gives("lift", "plc-1", false)

	// One that waits, and one that was given up: the server may have them.
	main := g.main
	waits := func(unit string) {
		t.Helper()
		g.main = main
		g.merge("system.yaml", assigned("{unit: tank, on: plc-1}, {unit: "+unit+", on: plc-2}"))
		g.hook("pre-receive", "exit 1")
		if err := g.r.PushMain(ctx, g.main); err == nil {
			t.Fatal("the server took it")
		}
		g.hook("pre-receive", "")
	}
	waits("quay")
	if g.goRefs()["pending"] == "" {
		t.Fatalf("nothing waits: %v", g.goRefs())
	}
	g.gives("quay", "plc-2", true)
	waits("rake")
	if n := len(g.goRefs()); n != 3 {
		t.Fatalf("none was given up: %v", g.goRefs())
	}
	g.gives("quay", "plc-2", true)
	g.gives("rake", "plc-2", true)
	g.gives("rake", "plc-1", false)
}

// What can't be read back to the first go-ahead is no "never".
func TestAChainThatIsNotWhole(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, assigned("{unit: tank, on: plc-1}"))
	g.ok(g.r.PushMain(ctx, g.main))
	g.change("2")
	g.gives("pump", "plc-2", false)
	data, sig, err := g.repo.ReadGoAhead(ctx, g.goRefs()["go"])
	g.ok(err)
	oid, err := g.repo.WriteGoAhead(ctx, data, sig, []string{g.main}) // without the one before it
	g.ok(err)
	g.ok(g.repo.SetGoRef(ctx, "go", oid))
	if got, err := g.r.sign.gave(ctx, "pump", "plc-2"); err == nil {
		t.Errorf("nobody can say, and it says %v", got)
	}
}

// The signer asks the go-aheads before it signs that an instance never had a unit.
func TestNeverIsAskedOfTheGoAheads(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, assigned("{unit: pump, on: plc-2}"))
	g.ok(g.r.PushMain(ctx, g.main))
	g.merge("system.yaml", assigned(""))
	g.ok(g.r.PushMain(ctx, g.main))
	g.merge("g", "1") // pump was given two go-aheads back
	g.ok(g.r.PushMain(ctx, g.main))
	s := g.r.sign
	last, err := s.mine(ctx, g.goRefs()["go"])
	g.ok(err)
	never := goahead.Move{Unit: "pump", From: "plc-2", To: "plc-1", State: goahead.Never, Values: goahead.NoValues}
	rec := goahead.Record{Term: 1, Number: last.rec.Number + 1, Prev: last.hash, At: last.rec.At, Complete: true, Instances: last.rec.Instances}
	if _, err := rec.Follow(&last.rec, last.hash, []goahead.Move{never}, s.look(ctx)); err == nil || !strings.Contains(err.Error(), "a go-ahead gave it there") {
		t.Errorf("%v", err)
	}
	never.From = "plc-3"
	if _, err := rec.Follow(&last.rec, last.hash, []goahead.Move{never}, s.look(ctx)); err != nil {
		t.Error(err)
	}
}

// After a start over with new keys nothing says any more that plc-2 was to let go of pump, but for the note of it here.
func TestAStartOverWhileAMoveIsHalfway(t *testing.T) {
	t.Parallel()
	pump := goahead.Move{Unit: "pump", From: "plc-2", To: "plc-1", State: goahead.Ordered}
	over := func(units string, ms []goahead.Move, err error) *goFixture {
		g := newGoFixture(t, assigned(units))
		g.r.NoteMoves(func(goahead.Record) error { return nil }, func() ([]goahead.Move, error) { return ms, err })
		return g
	}
	g := over("{unit: pump, on: plc-1}, {unit: tank, on: plc-2}", []goahead.Move{pump}, nil)
	g.refused(g.r.PushMain(ctx, g.main), "gives the unit pump to plc-1, and by the go-aheads before it plc-2 was to let go of it and wasn't heard to have done so. plc-2 may run it still. What to do: put pump back on plc-2 in system.yaml. Or do it in two changes: first take pump out of system.yaml, and only when it has ended on plc-2, put it on plc-1 with a new name. After either, ")
	if g.at(goRef) != "" || len(g.goRefs()) != 0 {
		t.Errorf("a go-ahead was made: %v", g.goRefs())
	}
	// What it says to do helps.
	g.merge("system.yaml", assigned("{unit: tank, on: plc-2}"))
	g.refused(g.r.PushMain(ctx, g.main), "Push Reef's main there by hand once") // as for any first go-ahead
	g.server("fetch", "-q", g.sys, "+"+g.main+":refs/heads/main")
	g.ok(g.r.PushMain(ctx, g.main))
	g.has(g.main)

	for name, units := range map[string]string{"nowhere": "", "where it was": "{unit: pump, on: plc-2}"} {
		g := over(units, []goahead.Move{pump}, nil)
		if err := g.r.PushMain(ctx, g.main); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := errors.New("the disk is broken")
	g = over("", nil, bad)
	if err := g.r.PushMain(ctx, g.main); !errors.Is(err, bad) {
		t.Errorf("%v", err)
	}
	// It is asked of the first go-ahead alone.
	g = over("{unit: pump, on: plc-1}", nil, nil)
	g.ok(g.r.PushMain(ctx, g.main))
	g.r.NoteMoves(func(goahead.Record) error { return nil }, func() ([]goahead.Move, error) { return []goahead.Move{pump}, nil })
	g.change("1")
}
