package serve

// The look over every process of this machine for a controller of one unit. Anybody can have started it: a serve with another
// state folder, a person, an older Reef. None is ever signalled.
//
// What is not seen must never pass for what isn't there. By proc(5) each user can read the command line, the name and the state
// of a process, unless /proc is mounted with hidepid. Its folder and its program only its own user can read, and root.
//
// Known: a controller in a container isn't seen where this serve runs in another one, nor is a naut whose file, command line
// and name all say something else.

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/reef/internal/contract"
)

// procAt is where the processes of this machine are. A test has a folder of its own.
var procAt = "/proc"

// looks is how often we look again when a process ended before it could be told what it was.
const looks = 10

// lookFor is nil when no controller of unit runs on this machine. The error is a *NoClaim.
func lookFor(unit string) error {
	cant := func(format string, a ...any) error { return noClaim(contract.NoClaimCantLook, format, a...) }
	if hidden, err := procHides(); err != nil {
		return cant("whether this machine shows the processes of other users can't be told: %w", err)
	} else if hidden {
		return cant("this machine hides the processes of other users (/proc is mounted with hidepid), so a controller of %s could run unseen. What to do: mount /proc without hidepid for reef serve", unit)
	}
	for range looks {
		pids, err := allPids()
		if err != nil {
			return cant("the processes of this machine can't be listed: %w", err)
		}
		var found, unseen []int
		again := false
		for _, pid := range pids {
			switch kindOf(pid, unit) {
			case runsUnit:
				found = append(found, pid)
			case notSeen:
				unseen = append(unseen, pid)
			case hasEnded: // what it started can have a number that was passed already
				again = true
			}
		}
		if len(found) > 0 {
			return noClaim(contract.NoClaimStranger, "a controller that this reef didn't start runs for %s. Reef doesn't stop it.%s", unit,
				listed(found, "What to do: run \"kill %[1]s\", and check that it is gone (\"ps -p %[2]s\" lists no process)."))
		}
		if len(unseen) > 0 {
			return cant("a controller of another user runs, and this user can't see of which unit: %s. What to do: if it is one of %s, end it. Else it has to run as the user of reef serve, or end for as long as this takes",
				named(unseen), unit)
		}
		if !again {
			return nil
		}
		time.Sleep(lookGap)
	}
	return cant("processes end faster here than they can be looked at. It is tried again")
}

type kind int

const (
	isOther kind = iota
	runsUnit
	notSeen
	hasEnded
)

// kindOf says what pid is to unit. What looks like a controller and can't be seen is notSeen.
func kindOf(pid int, unit string) kind {
	if pid == os.Getpid() {
		return isOther
	}
	dir := filepath.Join(procAt, strconv.Itoa(pid))
	stat, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return unread(err)
	}
	name, ended := nameOf(stat)
	if ended {
		return isOther
	}
	line, err := os.ReadFile(filepath.Join(dir, "cmdline"))
	if err != nil {
		return unread(err)
	}
	args := strings.Split(strings.TrimSuffix(string(line), "\x00"), "\x00")
	exe, _ := os.Readlink(filepath.Join(dir, "exe")) // for one of our own user
	if !isNaut(name) && !isNaut(args[0]) && !isNaut(exe) && !strings.HasSuffix(string(line), "\x00"+strings.Join(runArgs, "\x00")+"\x00") {
		return isOther
	}
	if slices.ContainsFunc(args, func(a string) bool { return strings.Contains(filepath.Clean(a)+"/", "/units/"+unit+"/") }) {
		return runsUnit // started in another folder
	}
	cwd, err := os.Readlink(filepath.Join(dir, "cwd"))
	if err != nil {
		return unread(err)
	}
	if strings.HasSuffix(strings.TrimSuffix(cwd, " (deleted)"), "/units/"+unit) {
		return runsUnit
	}
	return isOther
}

func unread(err error) kind {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ESRCH) {
		return hasEnded
	}
	return notSeen
}

// isNaut goes by the name of a file, with or without its folder: also naut-0.24, but not nautilus, GNOME's file manager.
func isNaut(path string) bool {
	return strings.Contains(strings.ReplaceAll(filepath.Base(path), "nautilus", ""), "naut")
}

// nameOf reads /proc/<pid>/stat. ended: it has, and only its parent hasn't asked yet. One whose first thread alone has ended
// still runs.
func nameOf(stat []byte) (name string, ended bool) {
	open, end := bytes.IndexByte(stat, '('), bytes.LastIndexByte(stat, ')')
	if open < 0 || end < open {
		return "naut?", false // not a form that we know: look closer
	}
	name = string(stat[open+1 : end])
	f := strings.Fields(string(stat[end+1:])) // from field 3, the state; field 20 is the number of threads
	if len(f) < 18 {
		return name, false
	}
	threads, err := strconv.Atoi(f[17])
	return name, (f[0] == "Z" || f[0] == "X") && err == nil && threads <= 1
}

func allPids() ([]int, error) {
	ents, err := os.ReadDir(procAt)
	if err != nil {
		return nil, err
	}
	var out []int
	for _, e := range ents {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, pid)
		}
	}
	if !slices.Contains(out, os.Getpid()) {
		return nil, errors.New("/proc doesn't show this process, so it is that of other ones")
	}
	return out, nil
}

// named lists pids with the user of each.
func named(pids []int) string {
	var out []string
	for _, pid := range pids[:min(len(pids), maxListed)] {
		who := "an unknown user"
		if id, ok := statusOf(strconv.Itoa(pid), "Uid:"); ok {
			who = "user " + id
			if u, err := user.LookupId(id); err == nil {
				who = "user " + u.Username
			}
		}
		out = append(out, fmt.Sprintf("pid %d of %s", pid, who))
	}
	if n := len(pids) - len(out); n > 0 {
		out = append(out, fmt.Sprintf("and %d more", n))
	}
	return strings.Join(out, ", ")
}

// statusOf is the first word after key in /proc/<pid>/status.
func statusOf(pid, key string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(procAt, pid, "status"))
	if err != nil {
		return "", false
	}
	for l := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(l, key); ok {
			if f := strings.Fields(v); len(f) > 0 {
				return f[0], true
			}
		}
	}
	return "", false
}

// procHides reports whether processes of other users are left out of /proc for this one.
func procHides() (bool, error) {
	mounts, err := os.ReadFile(filepath.Join(procAt, "self", "mountinfo"))
	if err != nil {
		return false, err
	}
	hides, err := hidepid(string(mounts))
	if err != nil || !hides {
		return false, err
	}
	// It hides nothing from who may trace every process: root, and not one of a user namespace.
	ids, err := os.ReadFile(filepath.Join(procAt, "self", "uid_map"))
	if err != nil {
		return false, err
	}
	caps, _ := statusOf("self", "CapEff:")
	return !tracesAll(caps, string(ids)), nil
}

func tracesAll(caps, ids string) bool {
	c, err := strconv.ParseUint(caps, 16, 64)
	return err == nil && c&(1<<unix.CAP_SYS_PTRACE) != 0 && slices.Equal(strings.Fields(ids), []string{"0", "0", "4294967295"})
}

// hidepid reports whether a mount at /proc, by the form of proc_pid_mountinfo(5), has that option. Of several on each other any
// one counts.
func hidepid(mounts string) (bool, error) {
	found, hides := false, false
	for l := range strings.Lines(mounts) {
		own, super, ok := strings.Cut(l, " - ")
		o, s := strings.Fields(own), strings.Fields(super)
		if !ok || len(o) < 6 || len(s) < 3 || o[4] != "/proc" || s[0] != "proc" {
			continue
		}
		found = true
		for _, x := range strings.Split(s[2], ",") {
			v, is := strings.CutPrefix(x, "hidepid=")
			hides = hides || is && v != "0" && v != "off"
		}
	}
	if !found {
		return false, errors.New("nothing says how /proc is mounted")
	}
	return hides, nil
}
