package gate

import (
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
)

// naut check says with complete whether it looked at everything. It doesn't say what
// it left out. By the source of the pinned naut (store.NautPin), everything that keeps
// complete from being true comes with an error, but for one thing: a second manifest
// below the directory, whose programs are compiled and whose tags are not checked. So
// with no error of naut's but rules', and the unit's own manifest there, a second one
// is the one reason, and Cuttle, which runs only the unit's own, lets the unit through
// and says what was not checked. A new pin has to look at this again.

const projectNotChecked = builder.ProjectNotChecked

// projectsIn says whether udir holds a manifest of its own, and in which folders below
// it there are others, as naut check walks them. Both are empty if the folder can't be
// read.
func projectsIn(udir string) (own bool, below []string) {
	err := filepath.WalkDir(udir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor":
				if p != udir {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if d.Name() != "nautilus.yaml" {
			return nil
		}
		dir, err := filepath.Rel(udir, filepath.Dir(p))
		if err != nil {
			return err
		}
		if dir == "." {
			own = true
		} else {
			below = append(below, name(filepath.ToSlash(dir)))
		}
		return nil
	})
	if err != nil {
		return false, nil
	}
	return own, below
}

func belowNotice(below []string) store.Diagnostic {
	return store.Diagnostic{Severity: store.SevWarning, ID: projectNotChecked, Message: clip(fmt.Sprintf(
		"naut checked the unit's own project only. These projects in folders of the unit were NOT checked: %s. Cuttle doesn't run them.",
		list(below, listRoom)), maxMessage)}
}

// whyIncomplete is for a check that ended without an error and says that it didn't
// look at everything.
func whyIncomplete(own bool, below []string, pinned bool) string {
	switch {
	case own && len(below) > 0 && !pinned:
		return fmt.Sprintf("naut says that it didn't check everything. The unit has projects in folders of its own (%s), which naut doesn't check, "+
			"but with this naut Cuttle can't be sure that nothing else was left out. The person who runs Cuttle has to install naut built from Nautilus %s",
			list(below, listRoom), store.NautPin[:12])
	case !own && len(below) > 0:
		return fmt.Sprintf("naut didn't check any project: the unit has no nautilus.yaml of its own, only in folders below it (%s). "+
			"Put the unit's nautilus.yaml at the top of the unit's folder", list(below, listRoom))
	}
	return "naut says that it didn't check everything, and doesn't say what it left out. Run naut check --json in the unit's folder, " +
		"and tell the person who runs Cuttle: nothing may be wrong with the unit"
}
