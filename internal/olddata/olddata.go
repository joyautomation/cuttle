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

// The files that the old one had in its state folders, any one of them enough to know it by: serve's lock and its token
// files, and a runner's lock.
var files = []string{serveLock, "runners.json", "services.json", "pats.json", "instances.json", runnerLock}

const serveLock, runnerLock = "serve.lock", "lock"

// Look refuses a state folder that has one of these files and no Marker, serve's and a runner's alike: a command can be
// given the wrong one. It writes nothing. A folder that isn't there is fine.
func Look(state string) error {
	_, err := marked(state)
	return err
}

func marked(state string) (bool, error) {
	m := filepath.Join(state, Marker)
	if fi, err := os.Lstat(m); err == nil {
		if !fi.Mode().IsRegular() {
			return false, fmt.Errorf("%s is not a file but a link, a folder or the like, and Reef didn't make that. Find out who did, and remove it", m)
		}
		return true, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("state directory: %w", err)
	}
	for _, f := range files {
		if _, err := os.Lstat(filepath.Join(state, f)); err == nil {
			return false, fmt.Errorf("%s is a state folder of %s: %w. %s", state, was, ErrOld, first(state, f))
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("state directory: %w", err)
		}
	}
	return false, nil
}

// first is what a person does before they give a new folder. Reef finds the units that an earlier serve left running by
// the state folder alone, so with a new one it would start a second controller beside each.
func first(state, file string) string {
	if file == runnerLock {
		return "Stop the old runner first, and then give a new folder"
	}
	now := ""
	if held(filepath.Join(state, serveLock)) {
		now = "ITS SERVE STILL RUNS. "
	}
	locks, _ := filepath.Glob(filepath.Join(state, "units", "*.lock"))
	var units []string
	for _, l := range locks {
		if held(l) {
			units = append(units, strings.TrimSuffix(filepath.Base(l), ".lock"))
		}
	}
	if len(units) > 0 {
		now += "UNITS OF IT STILL RUN: " + strings.Join(units, ", ") + ". "
	}
	return now + "Stop the old serve first, and see that none of its units still runs: with a new folder, Reef starts a second controller beside one that does. " +
		"Only then give a new folder (see \"From before the app was named Reef\" in the README)"
}

// held reports whether a process has the lock file p locked. One that can't be read counts as not held: the words hold
// either way.
func held(p string) bool {
	f, err := os.OpenFile(p, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close() // and with it a lock that was had
	return errors.Is(unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB), unix.EWOULDBLOCK)
}

// Take is Look, and then marks the folder, which is there, as Reef's, if it isn't yet. It comes before the folder's lock:
// a stop between the two must not leave a folder that looks like an old one.
func Take(state string) error {
	if ok, err := marked(state); ok || err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(state, Marker), os.O_WRONLY|os.O_CREATE|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	d, err := os.Open(state)
	if err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	return nil
}

// Repo is the refusal of a system repo.
func Repo(dir string) error {
	return fmt.Errorf("%s is a system repo of %s: %w. Make a new one with reef init", dir, was, ErrOld)
}

// Server is the refusal of a git server that has ref, one of the old go-aheads, without a full stop. Such a ref can also have
// come into a repo that is Reef's.
func Server(ref string) string {
	return "the repo on the git server has " + ref + ", a go-ahead of " + was + ": Reef doesn't take it over, and nothing in it was changed. " +
		"Give a new, empty repo. Only if Reef has pushed to this one since it got its new name, delete that ref there instead"
}

// IsRef reports whether a ref is one of the old go-aheads.
func IsRef(name string) bool { return strings.HasPrefix(name, Refs) }
