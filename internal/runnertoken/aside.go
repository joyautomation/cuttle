package runnertoken

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// SetAside moves the tokens of runners, services and agents in state to files that nothing reads, for a builder that
// another one replaced: made the builder again one day, it would take the old tokens otherwise. It gives the new names.
// No reef serve may run on state meanwhile.
func SetAside(state string) (moved []string, err error) {
	for _, n := range []string{FileName, ServiceFileName, PATFileName} {
		to := n + ".replaced-" + time.Now().UTC().Format("20060102-150405")
		switch e := os.Rename(filepath.Join(state, n), filepath.Join(state, to)); {
		case e == nil:
			moved = append(moved, to)
		case !errors.Is(e, fs.ErrNotExist):
			err = errors.Join(err, e)
		}
	}
	return moved, err
}
