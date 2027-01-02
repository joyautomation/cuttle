// Package unitmoves says whether a unit may start on this instance, by what the go-aheads say of units that went from one
// instance to another. Every start of a unit asks it.
//
// A system that never moved a unit starts as if this package weren't there.
package unitmoves

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/joyautomation/reef/internal/goahead"
)

// markFile is in serve's state folder once a go-ahead with a move was held there.
const markFile = "units-have-moved"

// note is what is in it. The moves are those of the newest go-ahead with any, for a start over with new keys, which takes the
// go-aheads away.
type note struct {
	About string         `json:"about"`
	Moves []goahead.Move `json:"moves"`
	// Here are the units that one of Moves orders away from this instance, and whether this state folder had them when it was
	// first told so (memory.go). One that isn't in it counts as not had.
	Here map[string]bool `json:"here,omitempty"`
}

const about = "A go-ahead that moves a unit between instances was held here. Leave this file here: without it a unit could start that runs on another instance."

// mark writes the file, which is on the disk when mark returns. It stays for good: when no go-ahead can be read later, it says
// that the units can't just start.
func mark(state string, n note) error {
	p := filepath.Join(state, markFile)
	data, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return err
	}
	if was, err := os.ReadFile(p); err == nil && bytes.Equal(was, data) {
		return syncDir(state) // a serve that was killed after the rename hadn't done that yet
	}
	f, err := os.CreateTemp(state, markFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // it is there only after an error
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), p); err != nil {
		return err
	}
	return syncDir(state)
}

// syncDir is a variable for the tests.
var syncDir = func(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// MarkFor notes the moves of the last of rs, which is about to be held in the state folder of box. Those before it are the ones
// that this instance never held, oldest first: an empty one stands for any that it knows nothing of. Where no unit ever moved it
// does nothing.
func MarkFor(state string, box Box, rs ...goahead.Record) error {
	r := rs[len(rs)-1]
	if len(r.Moves) == 0 && !marked(state) {
		return nil
	}
	was, err := read(state)
	if err != nil { // what this folder had isn't known any more, and isn't guessed
		box.Had = nil
	}
	if err := mark(state, note{about, r.Moves, box.here(was, rs)}); err != nil {
		return fmt.Errorf("that units have moved can't be noted in the state folder: %w", err)
	}
	return nil
}

// read gives an empty note when there is none.
func read(state string) (n note, err error) {
	data, err := os.ReadFile(filepath.Join(state, markFile))
	if errors.Is(err, fs.ErrNotExist) {
		return note{}, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &n)
	}
	if err != nil {
		return note{}, fmt.Errorf("which units have moved can't be read from the state folder: %w", err)
	}
	return n, nil
}

// Ordered are the moves that no instance was heard to have finished, by the newest go-ahead with moves that was held here.
func Ordered(state string) ([]goahead.Move, error) {
	n, err := read(state)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(n.Moves, func(m goahead.Move) bool { return m.State != goahead.Ordered }), nil
}

// marked: what can't be looked at counts.
func marked(state string) bool {
	_, err := os.Lstat(filepath.Join(state, markFile))
	return !errors.Is(err, fs.ErrNotExist)
}

// Held is the newest go-ahead that this instance holds and has checked: never one that waits, and never main.
type Held struct {
	Record goahead.Record // without an instance: there is none
	// Mine: this instance signed it, whatever its name was then.
	Mine bool
}

// Check is what a start asks.
type Check struct {
	State    string // serve's state folder
	Instance string
	Held     func(ctx context.Context) (Held, error)
	At       func(ctx context.Context, commit string) (goahead.Places, error) // who has which unit at commit
	Homes    func(ctx context.Context, commit string) (goahead.Places, error) // and by any version up to it
}

var errNone = errors.New("there is none here")

// MayStart is nil when unit may start here at commit.
//
// That it went from here is asked first, before anything that can fail: this instance may have said that it let go of the unit,
// and the other one runs it by that word. So from the moment that a go-ahead with the order is held, no start gets past this.
func (c Check) MayStart(ctx context.Context, unit, commit string) error {
	held, err := c.Held(ctx)
	if err == nil && len(held.Record.Instances) == 0 {
		err = errNone
	}
	if err == nil {
		if m, ok := c.away(held.Record.Moves, unit); ok {
			return fmt.Errorf("the unit is NOT started: it went from here to %s, by the go-ahead number %d. "+
				"If it must run here, %s", m.To, held.Record.Number, goahead.ByNewName(unit, m.To, c.Instance))
		}
	}
	here := false
	if err == nil {
		if here, err = c.gives(ctx, held.Record, unit); err != nil {
			err = fmt.Errorf("its version can't be read: %w", err)
		}
	}
	if err != nil {
		return c.unread(ctx, unit, commit, err)
	}
	r := held.Record
	var moves []goahead.Move
	for _, m := range r.Moves {
		if m.Unit == unit {
			moves = append(moves, m)
		}
	}
	if here && len(moves) == 0 {
		return nil // it was here before any unit moved
	}
	homes, err := c.Homes(ctx, commit)
	if err != nil {
		return c.unread(ctx, unit, commit, err)
	}
	others := maps.Clone(homes[unit])
	if held.Mine && len(moves) == 0 {
		delete(others, r.Builder) // this instance had that name
	}
	if left := r.Unfinished(unit, c.Instance, others); len(left) > 0 {
		who := strings.Join(left, " and ")
		return fmt.Errorf("the unit is NOT started: it was on %[1]s, which may run it still, and the go-ahead number %[2]d doesn't say that it has let go. "+
			"It can start here once a go-ahead says so of %[1]s. Or %[3]s", who, r.Number, goahead.ByNewName(unit, who, c.Instance))
	}
	return nil
}

// away is the move that takes unit from this instance.
func (c Check) away(moves []goahead.Move, unit string) (goahead.Move, bool) {
	i := slices.IndexFunc(moves, func(m goahead.Move) bool { return m.Unit == unit && m.From == c.Instance })
	if i < 0 {
		return goahead.Move{}, false
	}
	return moves[i], true
}

// gives reports whether r has this instance run unit.
func (c Check) gives(ctx context.Context, r goahead.Record, unit string) (bool, error) {
	i, ok := r.For(c.Instance)
	if !ok {
		return false, nil
	}
	p, err := c.At(ctx, i.Commit)
	return p[unit][c.Instance], err
}

// unread is the answer when the go-ahead can't say it, and why is the reason. Where no unit ever moved, that keeps none down.
func (c Check) unread(ctx context.Context, unit, commit string, why error) error {
	if !marked(c.State) {
		return nil
	}
	if n, err := read(c.State); err == nil {
		if m, ok := c.away(n.Moves, unit); ok {
			return fmt.Errorf("the unit is NOT started: it went from here to %s, by the last go-ahead that was held here, which can't be used now (%w). "+
				"If it must run here, %s", m.To, why, goahead.ByNewName(unit, m.To, c.Instance))
		}
	}
	homes, err := c.Homes(ctx, commit)
	if err != nil {
		return fmt.Errorf("the unit is NOT started: units have moved between instances here, and whether this one did can't be read: %w", err)
	}
	var others []string
	for _, h := range slices.Sorted(maps.Keys(homes[unit])) {
		if h != c.Instance {
			others = append(others, h)
		}
	}
	if len(others) == 0 {
		return nil
	}
	if errors.Is(why, errNone) {
		return fmt.Errorf("the unit is NOT started: it was on %s too, and no signed go-ahead, which says where it runs now, is held here yet. "+
			"What to do: see in the log why none has come, as after a start over with new keys. Once there is one, start reef serve again", strings.Join(others, " and "))
	}
	return fmt.Errorf("the unit is NOT started: it was on %s too, and the signed go-ahead, which says where it runs now, can't be used here (%w). "+
		"What to do: start reef serve again while the git server answers, which gives the go-ahead again", strings.Join(others, " and "), why)
}
