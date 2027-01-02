package serve

// The word of this instance that it has let go of a unit: no controller of it runs on this machine, and what it saved last is
// copied. Another instance starts the unit by it, so each doubt is a no. It is worked out anew each time and kept nowhere.
//
// It only looks. It ends no process, and makes no copy: that is Release.

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/reconcile"
)

// Ran reports whether a run of unit was ever noted in the state folder, by a record that can be read.
func Ran(state, unit string) bool {
	run, err := (&NautHost{StateDir: state}).lastRun(unit)
	return err == nil && run != ""
}

// NoClaim is why there is no claim.
type NoClaim struct {
	Code string // a contract.NoClaim value
	Err  error  // what a person can do about it
}

func (e *NoClaim) Error() string { return e.Err.Error() }

func noClaim(code, format string, a ...any) error { return &NoClaim{code, fmt.Errorf(format, a...)} }

// startCount has the starts of a unit that are under way, and all that there were.
type startCount struct{ now, all int }

// starting is for the caller that has h.mu, and startOver for the one that hasn't.
func (h *NautHost) starting(unit string) {
	if h.starts == nil {
		h.starts = map[string]startCount{}
	}
	c := h.starts[unit]
	h.starts[unit] = startCount{c.now + 1, c.all + 1}
}

func (h *NautHost) startOver(unit string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.starts[unit]
	h.starts[unit] = startCount{c.now - 1, c.all}
}

// down gives the count of unit's starts, or an error when it runs or is about to.
func (h *NautHost) down(unit string) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.starts[unit]
	if _, runs := h.units[unit]; runs || c.now > 0 {
		return c.all, noClaim(contract.NoClaimRuns, "%s runs here, or is being started", unit)
	}
	return c.all, nil
}

// Claim is what unit left here, once nothing of it runs on this machine any more. The error is a *NoClaim.
//
// A start and a claim can't cross: a start is counted under h.mu before it does anything, and the count is the same before and
// after all that is looked at here. Nothing is locked meanwhile, since a start can take as long as an export does.
func (h *NautHost) Claim(unit string) (reconcile.Released, error) {
	none := reconcile.Released{}
	before, err := h.down(unit)
	if err != nil {
		return none, err
	}
	rel, err := h.claim(unit)
	testHookStep("looked")
	if after, _ := h.down(unit); before != after {
		return none, noClaim(contract.NoClaimRuns, "%s was being started meanwhile", unit)
	}
	return rel, err
}

func (h *NautHost) claim(unit string) (reconcile.Released, error) {
	none := reconcile.Released{}
	// Our own lock first: this state folder's last run, and whatever it started.
	l := h.lock(unit)
	lf, err := openLock(l.Path)
	if err != nil {
		return none, noClaim(contract.NoClaimHeld, "the lock of its runs can't be looked at: %w", h.plain(err))
	}
	defer lf.Close()
	if ok, err := tryLock(lf); err != nil {
		return none, noClaim(contract.NoClaimHeld, "the lock of its runs can't be looked at: %w", h.plain(err))
	} else if !ok {
		return none, noClaim(contract.NoClaimHeld, "a process that is left over from an earlier run of it still has the lock %s. What to do: run \"sudo fuser -v %[1]s\" to find it, and end it", l.Path)
	}
	// Then every process, and the lock that all state folders share after that: who starts one during the look has it.
	if err := lookFor(unit); err != nil {
		return none, err
	}
	if err := h.nobodyHas(l.Shared); err != nil {
		return none, err
	}
	s := h.savedLock(unit)
	s.Lock()
	defer s.Unlock()
	run, err := h.lastRun(unit)
	if err != nil {
		return none, noClaim(contract.NoClaimNoCopy, "the record of its last run can't be read: %w", h.plain(err))
	}
	c := h.readReleased(unit, run)
	if c == nil || c.First || c.Damaged {
		return none, noClaim(contract.NoClaimNoCopy, "what it saved last isn't copied")
	}
	return c.released(), nil
}

// nobodyHas is nil when no run of any state folder on this machine holds the lock at path. It takes the lock alone and lets go
// of it at once: a run that starts waits only a moment for it (waitShared), and would go on without it.
func (h *NautHost) nobodyHas(path string) error {
	if path == "" {
		return noClaim(contract.NoClaimNoLock, "this system has no id, so a controller that another reef serve on this machine left running can't be told")
	}
	if runs := h.Sup.Unlocked(); len(runs) > 0 {
		return noClaim(contract.NoClaimNoLock, "%s runs without the lock in %s that shows it to every reef serve on this machine. %s", strings.Join(runs, ", "), filepath.Dir(path), lockCure)
	}
	f, err := openShared(path)
	if err != nil {
		return noClaim(contract.NoClaimNoLock, "the lock %s can't be had: %w. %s", path, err, lockCure)
	}
	defer f.Close()
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	switch {
	case errors.Is(err, unix.EWOULDBLOCK):
		return noClaim(contract.NoClaimHeld, "something has the lock %s, as each controller of it on this machine does, also one of another reef serve. What to do: run \"sudo fuser -v %[1]s\" to find it, and end it", path)
	case err != nil:
		return noClaim(contract.NoClaimNoLock, "the lock %s can't be had: %w. %s", path, err, lockCure)
	}
	return nil
}

// lockCure is for a machine on which only root can write in lockFolder. The name of the file matters: of two that have the
// same path systemd takes the first by name, and its own is legacy.conf.
const lockCure = "What to do: if " + lockFolder + " can't be written by the user that runs reef serve, put the line \"d " + lockFolder +
	" 1777 root root -\" into /etc/tmpfiles.d/00-reef.conf and run \"sudo systemd-tmpfiles --create /etc/tmpfiles.d/00-reef.conf\". Then restart reef serve"
