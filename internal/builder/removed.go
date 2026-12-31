package builder

import (
	"context"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// A change that takes a unit away.

// RemovedUnits are the units whose manifest the change deletes. The gate holds a unit's tests to more
// than that before they may go with it.
func RemovedUnits(diffs []api.FileDiff) []string {
	var out []string
	for _, d := range diffs {
		if u := UnitOf(d.Path); u != "" && d.Change == api.Deleted && path.Clean(d.Path) == "units/"+u+"/nautilus.yaml" {
			out = append(out, u)
		}
	}
	return out
}

// removedFlags are a red flag for each unit that the change from base to commit takes away, for the
// person who decides: where it stops, what becomes of its values, who reads its tags and which other
// units the change touches.
func (b *Builder) removedFlags(ctx context.Context, id, base, commit string, diffs []api.FileDiff) ([]store.Flag, error) {
	units := RemovedUnits(diffs)
	if len(units) == 0 {
		return nil, nil
	}
	var prev *system.System
	if b.System != nil {
		p, err := b.System(base)
		if Ending(ctx) {
			return nil, ctx.Err()
		}
		if err == nil {
			prev = p
		}
	}
	was := filepath.Join(b.State, "export", id, "removed")
	defer os.RemoveAll(was)
	if err := os.RemoveAll(was); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(was, 0o700); err != nil {
		return nil, err
	}
	if err := b.WS.Export(ctx, base, was); err != nil {
		return nil, err
	}
	var others []string
	for _, u := range Units(pathsOf(diffs)) {
		if !slices.Contains(units, u) {
			others = append(others, u)
		}
	}
	var out []store.Flag
	for _, u := range units {
		where := "Cuttle can't tell which instance runs it. "
		if prev != nil {
			where = "No instance runs it. "
			if on := prev.On(u); on != "" {
				where = "It runs on " + on + ", and stops there once this is approved. "
			}
		}
		say := "This takes the unit " + u + " away. " + where +
			"What it has saved is kept: a revert of this starts it with that again, unless another unit named " + u + " has run since. The card of the revert says which values it starts with. "
		readers, sure := readersOf(was, u)
		if len(readers) > 0 {
			say += "Its tags are read by " + few(readers) + ". "
		}
		if !sure {
			say += "Cuttle couldn't read every unit, so others may read its tags. "
		}
		say += "Cuttle sees only units that read them by a Sparkplug import."
		if len(others) > 0 {
			say += " This also changes " + few(others) + "."
		}
		out = append(out, store.Flag{Kind: store.FlagUnitRemoved, Severity: store.Red, Detail: say, Paths: []string{"units/" + u + "/nautilus.yaml"}})
	}
	return out, nil
}

// readersOf is system.Readers. sure is false when a unit couldn't be read.
func readersOf(dir, unit string) (readers []string, sure bool) {
	defer func() { // the files are an agent's, from earlier on
		if x := recover(); x != nil {
			log.Printf("cuttle: looking for units that read %s: %v", unit, x)
			readers, sure = nil, false
		}
	}()
	readers, sure, err := system.Readers(dir, unit)
	return readers, sure && err == nil
}

// few names at most 20 of names.
func few(names []string) string {
	s := strings.Join(names[:min(len(names), 20)], ", ")
	if len(names) > 20 {
		s += fmt.Sprintf(" and %d more", len(names)-20)
	}
	return s
}
