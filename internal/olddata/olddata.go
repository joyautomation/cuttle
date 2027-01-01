// Package olddata meets what Reef left behind under the name it had before. Reef takes none of that over: each
// place that opens such data asks here first, says one sentence and touches nothing. No other code has the old name.
package olddata

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	// Refs is where the old go-aheads are, in a system repo and on a git server.
	Refs = "refs/cuttle/" // keep-old-name
	// Dir is the folder of the old records in a system repo.
	Dir = ".cuttle" // keep-old-name

	was = "Cuttle, as Reef was called before" // keep-old-name

	// Marker is the file that Reef puts into each state folder before anything else.
	Marker = "reef-state"
)

// ErrOld is data that was made under the old name.
var ErrOld = errors.New("Reef doesn't take it over, and nothing in it was changed")

// Serve and Runner are the files that the old one had in its state folders, any one of them enough to know it by:
// serve's lock and its token files, and a runner's lock.
var (
	Serve  = []string{"serve.lock", "runners.json", "services.json", "pats.json", "instances.json"}
	Runner = []string{"lock"}
)

// Look refuses a state folder that has one of these files and no Marker. One that isn't there is fine.
func Look(state string, files []string) error {
	if _, err := os.Lstat(filepath.Join(state, Marker)); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("state directory: %w", err)
	}
	for _, f := range files {
		if _, err := os.Lstat(filepath.Join(state, f)); err == nil {
			return fmt.Errorf("%s is a state folder of %s: %w. Give a new folder", state, was, ErrOld)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("state directory: %w", err)
		}
	}
	return nil
}

// Take is Look, and then marks the folder, which is there, as Reef's. It comes before the folder's lock: a stop
// between the two must not leave a folder that looks like an old one.
func Take(state string, files []string) error {
	if err := Look(state, files); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(state, Marker), os.O_WRONLY|os.O_CREATE|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	return f.Close()
}

// Repo is the refusal of a system repo.
func Repo(dir string) error {
	return fmt.Errorf("%s is a system repo of %s: %w. Make a new one with reef init", dir, was, ErrOld)
}

// Server is the refusal of a git server, without a full stop.
func Server() string {
	return "the repo on the git server has a go-ahead of " + was + ": Reef doesn't take it over, and nothing in it was changed. Give a new, empty repo"
}

// IsRef reports whether a ref is one of the old go-aheads.
func IsRef(name string) bool { return strings.HasPrefix(name, Refs) }
