package serve

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// The run lock of a unit is in the state folder, so it says nothing of a controller that a serve with another state folder
// left running. So each run also holds a lock at a place that all of them know, by the system's id and the unit. They hold
// it together (shared), so it keeps no run from starting. Who can take it alone knows that no run of the unit is left on
// this machine. A container with a /run of its own doesn't see it.

// SharedLocks is NautHost.SystemLocks for the system with this id, "" for none.
func SharedLocks(system string) string {
	if system == "" {
		return ""
	}
	return lockFolder + "/reef-" + system + "-"
}

// lockFolder is where every user may make a file. Nothing in it is trusted.
const lockFolder = "/run/lock"

// shareLock gives the file at path for the child, and whether the lock is on it. Nil: there is no path, or the file can't be
// had. Without the lock that is logged once, and the run goes on: anybody can put a file there.
func shareLock(ctx context.Context, path string) (f *os.File, has bool) {
	if path == "" {
		return nil, false
	}
	f, err := openShared(path)
	if err == nil {
		if err = waitShared(ctx, f); err == nil {
			unshared.Delete(path)
			return f, true
		}
	}
	if _, was := unshared.LoadOrStore(path, true); !was && ctx.Err() == nil {
		log.Printf("reef: the lock %s can't be had, and the unit starts without it: %v. It would show a controller that another reef serve on this machine left running", path, err)
	}
	return f, false
}

var unshared sync.Map // the paths for which that was logged

// openShared opens the file, or makes it. It follows no link and waits for nobody: a named pipe there opens at once.
func openShared(path string) (*os.File, error) {
	open := func() (*os.File, error) {
		return os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	}
	f, err := open()
	if errors.Is(err, fs.ErrNotExist) {
		f, err = os.OpenFile(path, os.O_RDONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o644)
		if err == nil {
			err = f.Chmod(0o644) // a serve of another user has to open it
			if err != nil {
				f.Close()
			}
		} else if errors.Is(err, fs.ErrExist) { // another serve was quicker
			f, err = open()
		}
	}
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("it is not a regular file")
	}
	return f, nil
}

// lockLater is for a run that started with f and without the lock on it. The child has the same open file, and the lock is on
// that and not on a process: taken here, the child has it until it ends, whatever becomes of this process. It returns with
// true once it is, and with false when ended is closed first.
func lockLater(f *os.File, ended <-chan struct{}) bool {
	t := time.NewTicker(lockAgain)
	defer t.Stop()
	for {
		select {
		case <-ended:
			return false
		case <-t.C:
			if unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB) == nil {
				return true
			}
		}
	}
}

// lockAgain is the time between two tries of lockLater. A test shortens it.
var lockAgain = time.Second

// waitShared tries for a moment, lockSettle. Who takes the lock alone (nobodyHas) has it for far less than that, or a run that
// starts just then would be without it for a while.
func waitShared(ctx context.Context, f *os.File) error {
	end := time.Now().Add(lockSettle)
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB)
		if err == nil || !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			return err
		}
		if time.Now().After(end) {
			return errors.New("somebody has it alone")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}
