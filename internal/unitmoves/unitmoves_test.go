package unitmoves

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/goahead"
)

func places(s string) goahead.Places {
	p := goahead.Places{}
	for _, f := range strings.Fields(s) {
		u, on, _ := strings.Cut(f, ":")
		if p[u] == nil {
			p[u] = map[string]bool{}
		}
		p[u][on] = true
	}
	return p
}

var errGit = errors.New("git is broken")

func TestMayStart(t *testing.T) {
	mv := func(unit, from, to, state string) goahead.Move {
		return goahead.Move{Unit: unit, From: from, To: to, State: state}
	}
	const ordered, released = goahead.Ordered, goahead.Released
	for name, c := range map[string]struct {
		held       string // who has what by the version of this instance, a, in the go-ahead that landed; "" for no go-ahead
		homes      string // and by the history of the version that starts
		moves      []goahead.Move
		builder    string // who signed it
		mine       bool
		err, errAt error
		errHomes   error
		marked     bool
		noted      []goahead.Move // in the mark
		want       string         // "" when it starts
	}{
		// A system that never moved a unit: nothing keeps it down.
		"its own":                            {held: "pump:a", homes: "pump:a"},
		"new here, and by no go-ahead yet":   {held: "tank:a", homes: "pump:a tank:a"},
		"here by the go-ahead, and a rename": {held: "pump:a", homes: "pump:a pump:old pump:side"},
		"renamed since the last go-ahead":    {held: "pump:old", homes: "pump:a pump:old", builder: "old", mine: true},
		"no go-ahead":                        {homes: "pump:a pump:old"},
		"no go-ahead, no history":            {homes: "pump:a", errHomes: errGit},
		"a go-ahead that can't be read":      {held: "pump:a", homes: "pump:a pump:old", err: errGit},
		"its version can't be read":          {held: "pump:a", homes: "pump:a pump:old", errAt: errGit},
		"another unit moved":                 {held: "pump:a", homes: "pump:a pump:old", moves: []goahead.Move{mv("tank", "a", "b", released)}, marked: true},

		// Here by main alone: the go-ahead that gives it to a hasn't landed.
		"main is ahead":                         {held: "pump:b", homes: "pump:a pump:b", want: "it was on b, which may run it still"},
		"main is ahead, signed by who has it":   {held: "pump:b", homes: "pump:a pump:b", builder: "b", want: "it was on b"},
		"main is ahead, the history is unread":  {held: "pump:b", errHomes: errGit, marked: true, want: "whether this one did can't be read: git is broken"},
		"ordered":                               {held: "tank:a", homes: "pump:a pump:b tank:a", moves: []goahead.Move{mv("pump", "b", "a", ordered)}, want: "it was on b"},
		"ordered, and signed by its old name":   {held: "tank:a", homes: "pump:a pump:b", builder: "b", mine: true, moves: []goahead.Move{mv("pump", "b", "a", ordered)}, want: "it was on b"},
		"released":                              {held: "pump:a", homes: "pump:a pump:b", moves: []goahead.Move{mv("pump", "b", "a", released)}},
		"released, and another home has no say": {held: "pump:a", homes: "pump:a pump:b pump:c", moves: []goahead.Move{mv("pump", "b", "a", released)}, want: "once a go-ahead says so of c. Or do it in two changes: first take pump out of system.yaml, and only when it has ended on c, put it on a with a new name"},

		// It went away: whatever version starts.
		"away, ordered":   {held: "tank:a", homes: "pump:a tank:a", moves: []goahead.Move{mv("pump", "a", "b", ordered)}, want: "it went from here to b, by the go-ahead number 7. If it must run here, do it in two changes: first take pump out of system.yaml, and only when it has ended on b, put it on a with a new name"},
		"away, released":  {held: "tank:a", homes: "pump:a tank:a", moves: []goahead.Move{mv("pump", "a", "b", released)}, want: "it went from here to b"},
		"away, and given": {held: "pump:a", homes: "pump:a", moves: []goahead.Move{mv("pump", "a", "b", released)}, want: "it went from here to b"},

		// This instance may have said already that it let go of it: no doubt about anything else lets it start.
		"away, its version unread":        {held: "pump:a", homes: "pump:a", moves: []goahead.Move{mv("pump", "a", "b", ordered)}, errAt: errGit, marked: true, want: "it went from here to b"},
		"away, and no go-ahead any more":  {homes: "pump:a", noted: []goahead.Move{mv("pump", "a", "b", ordered)}, marked: true, want: "it went from here to b"},
		"away, and the go-ahead unread":   {held: "pump:a", homes: "pump:a", noted: []goahead.Move{mv("pump", "a", "b", released)}, err: errGit, marked: true, want: "it went from here to b, by the last go-ahead that was held here, which can't be used now (git is broken). If it must run here, do it in two changes"},
		"another one away, and none held": {homes: "pump:a", noted: []goahead.Move{mv("tank", "a", "b", ordered), mv("pump", "b", "a", released)}, marked: true},

		// Units have moved here once, and nothing says now where they run.
		"marked, no go-ahead":                 {homes: "pump:a pump:b", marked: true, want: "is held here yet. What to do: see in the log why none has come"},
		"marked, unread":                      {held: "pump:a", homes: "pump:a pump:b", err: errGit, marked: true, want: "can't be used here (git is broken). What to do: start reef serve again while the git server answers"},
		"marked, its version unread":          {held: "pump:a", homes: "pump:a pump:b", errAt: errGit, marked: true, want: "its version can't be read: git is broken"},
		"marked, unread, and no other home":   {held: "pump:a", homes: "pump:a tank:b", err: errGit, marked: true},
		"marked, and it was here all along":   {held: "pump:a", homes: "pump:a pump:old", marked: true},
		"marked, unread, and the history too": {err: errGit, errHomes: errGit, marked: true, want: "can't be read: git is broken"},
	} {
		t.Run(name, func(t *testing.T) {
			state := t.TempDir()
			if c.marked {
				if err := mark(state, note{Moves: c.noted}); err != nil {
					t.Fatal(err)
				}
			}
			r := goahead.Record{Builder: c.builder, Number: 7, Moves: c.moves}
			if c.held != "" {
				r.Instances = []goahead.Instance{{Name: "a", Commit: "landed"}, {Name: "b", Commit: "other"}}
				if c.builder == "old" {
					r.Instances = []goahead.Instance{{Name: "old", Commit: "landed"}}
				}
			}
			err := Check{State: state, Instance: "a", Held: func(context.Context) (Held, error) { return Held{r, c.mine}, c.err },
				At: func(_ context.Context, v string) (goahead.Places, error) {
					if v != "landed" {
						t.Errorf("it looks at the version %s", v)
					}
					return places(c.held), c.errAt
				},
				Homes: func(_ context.Context, v string) (goahead.Places, error) {
					if v != "start" {
						t.Errorf("it looks at the history of %s", v)
					}
					return places(c.homes), c.errHomes
				}}.MayStart(t.Context(), "pump", "start")
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "the unit is NOT started")) {
				t.Errorf("%v, want %q", err, c.want)
			}
		})
	}
}

// The file can be there from a serve that was killed before the folder was synced.
func TestTheMarkIsSyncedOnceMore(t *testing.T) {
	state, r := t.TempDir(), goahead.Record{Moves: []goahead.Move{{}}}
	was := syncDir
	defer func() { syncDir = was }()
	n, fails := 0, error(nil)
	syncDir = func(dir string) error {
		if n++; dir != state {
			t.Errorf("synced %s", dir)
		}
		return fails
	}
	for want := 1; want <= 2; want++ {
		if err := MarkFor(state, Box{}, r); err != nil || n != want {
			t.Errorf("synced %d times, want %d: %v", n, want, err)
		}
	}
	fails = errors.New("the disk is broken")
	if err := MarkFor(state, Box{}, r); !errors.Is(err, fails) {
		t.Errorf("%v", err)
	}
}

func TestTheMark(t *testing.T) {
	state := t.TempDir()
	if err := MarkFor(state, Box{}, goahead.Record{}); err != nil || marked(state) {
		t.Errorf("marked by a go-ahead without a move: %v", err)
	}
	r := goahead.Record{Moves: []goahead.Move{{}}}
	for range 2 { // once more is fine
		if err := MarkFor(state, Box{}, r); err != nil || !marked(state) {
			t.Errorf("not marked: %v", err)
		}
	}
	// What was ordered is known from it, as the newest one has it.
	on, off := goahead.Move{Unit: "pump", State: goahead.Ordered}, goahead.Move{Unit: "tank", State: goahead.Released}
	for _, ms := range [][]goahead.Move{{on, off}, {off}, {on}, nil} {
		if err := MarkFor(state, Box{}, goahead.Record{Moves: ms}); err != nil {
			t.Fatal(err)
		}
		if got, err := Ordered(state); err != nil || len(got) != len(slices.DeleteFunc(slices.Clone(ms), func(m goahead.Move) bool { return m == off })) || len(got) > 0 && got[0] != on {
			t.Errorf("%+v %v", got, err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(state, "*.*")); len(left) != 0 {
		t.Errorf("left over: %q", left)
	}
	if got, err := Ordered(t.TempDir()); err != nil || len(got) != 0 {
		t.Errorf("%+v %v", got, err)
	}
	if os.WriteFile(filepath.Join(state, markFile), []byte("{"), 0o600) != nil || !marked(state) {
		t.Error("a damaged mark is none")
	}
	if _, err := Ordered(state); err == nil {
		t.Error("a damaged mark says that nothing was ordered")
	}
	if err := MarkFor(filepath.Join(state, "none"), Box{}, r); err == nil {
		t.Error("no folder, and no error")
	}
	// What can't be looked at counts as marked.
	if p := filepath.Join(state, "file"); os.WriteFile(p, nil, 0o600) != nil || !marked(p) {
		t.Error("a state folder that isn't one has no mark")
	}
}
