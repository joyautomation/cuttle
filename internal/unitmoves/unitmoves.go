// Package unitmoves says whether a unit may start on this instance, by what the go-aheads say of units that went from one
// instance to another. Every start of a unit asks it.
//
// A system that never moved a unit starts as if this package weren't there.
package unitmoves

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/reef/internal/goahead"
)

// markFile is in serve's state folder once a go-ahead with a move was held there.
const markFile = "units-have-moved"

// Mark notes that a go-ahead with a move is about to be held in the state folder. It is on the disk when Mark returns, and it
// stays for good: when no go-ahead can be read later, it says that the units can't just start.
func Mark(state string) error {
	p := filepath.Join(state, markFile)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString("A go-ahead that moves a unit between instances was held here. Leave this file here: without it a unit could start that runs on another instance.\n")
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	d, err := os.Open(state)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// MarkFor is Mark when r has a move, and nothing otherwise.
func MarkFor(state string, r goahead.Record) error {
	if len(r.Moves) == 0 {
		return nil
	}
	if err := Mark(state); err != nil {
		return fmt.Errorf("that units have moved can't be noted in the state folder: %w", err)
	}
	return nil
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

// MayStart is nil when unit may start here at commit.
func (c Check) MayStart(ctx context.Context, unit, commit string) error {
	held, err := c.Held(ctx)
	if err == nil && len(held.Record.Instances) == 0 {
		err = errors.New("there is none here")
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
	for _, m := range moves {
		if m.From == c.Instance {
			return fmt.Errorf("the unit is NOT started: it went from here to %s, by the go-ahead number %d", m.To, r.Number)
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
		return fmt.Errorf("the unit is NOT started: it was on %s, which may run it still, and the go-ahead number %d doesn't say that it has let go", strings.Join(left, " and "), r.Number)
	}
	return nil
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
	return fmt.Errorf("the unit is NOT started: it was on %s too, and the signed go-ahead, which says where it runs now, can't be used here (%w). "+
		"What to do: start reef serve again while the git server answers, which gives the go-ahead again", strings.Join(others, " and "), why)
}
