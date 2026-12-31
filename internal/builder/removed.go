package builder

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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
// person who decides: which instance system.yaml has it on, what becomes of its values, who reads its tags
// and which other units the change touches. A unit whose manifest goes and that isn't gone has none:
// the checks refuse the change, and say why.
func (b *Builder) removedFlags(ctx context.Context, id, base, commit string, diffs []api.FileDiff) ([]store.Flag, error) {
	if len(RemovedUnits(diffs)) == 0 {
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
	dir := filepath.Join(b.State, "export", id, "removed")
	defer os.RemoveAll(dir)
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	was, is := filepath.Join(dir, "was"), filepath.Join(dir, "is")
	for at, c := range map[string]string{was: base, is: commit} {
		if err := os.MkdirAll(at, 0o700); err != nil {
			return nil, err
		}
		if err := b.WS.Export(ctx, c, at); err != nil {
			return nil, err
		}
	}
	units := goneFrom(is, RemovedUnits(diffs))
	var others []string
	for _, u := range Units(pathsOf(diffs)) {
		if !slices.Contains(units, u) {
			others = append(others, u)
		}
	}
	var out []store.Flag
	for _, u := range units {
		// Only what system.yaml says: what an instance does is known once it has taken the change.
		where := "Cuttle can't tell which instance system.yaml has it on. "
		if prev != nil {
			where = "system.yaml has it on no instance. "
			if on := prev.On(u); on != "" {
				where = "system.yaml has it on " + on + " until now: the result says whether it stopped there. "
			}
		}
		say := "This takes the unit " + inQuotes(u) + " away. " + where +
			"Whether another instance, or one that is cut off, still runs it is something that Cuttle can't see from here. " +
			"What it has saved is kept: a revert of this starts it with that again, if Cuttle can still read it and no other unit of that name has run since. "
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

// goneFrom are those of units that are gone from the files at dir, by the rule of the gate: nothing is left of
// the unit, and system.yaml can be read and doesn't assign it. One that can't be looked for isn't known to be gone.
func goneFrom(dir string, units []string) (gone []string) {
	defer func() { // the files are an agent's
		if x := recover(); x != nil {
			log.Printf("cuttle: looking for units that are gone: %v", x)
			gone = nil // the gate meets the same, and fails
		}
	}()
	assigned, err := system.AssignedUnits(dir)
	if err != nil {
		return nil
	}
	for _, u := range units {
		if _, err := os.Lstat(filepath.Join(dir, "units", u)); errors.Is(err, fs.ErrNotExist) && !assigned[u] {
			gone = append(gone, u)
		}
	}
	return gone
}

// inQuotes is a name that can be the agent's: in quotes and not long, so that nobody takes it for Cuttle's words.
func inQuotes(name string) string { return fmt.Sprintf("%.100q", name) }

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

// few names at most 20 of names, quoted.
func few(names []string) string {
	var some []string
	for _, n := range names[:min(len(names), 20)] {
		some = append(some, inQuotes(n))
	}
	s := strings.Join(some, ", ")
	if len(names) > 20 {
		s += fmt.Sprintf(" and %d more", len(names)-20)
	}
	return s
}
