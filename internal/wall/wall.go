// Package wall shuts a unit's controller in. Reef starts a unit through
// itself: the process that starts is Reef's own binary (the helper), which
// gives up what the unit mustn't do and then becomes the controller. Process
// id, folder, open files and network stay as they are. It needs no root, no
// setup and no other program.
//
// There are two layers, and each has what the other lacks:
//
//   - Landlock says which files the process can open. It is a list of what is
//     allowed: a secret that is somewhere else is out of reach by itself.
//   - A seccomp filter (sandbox.UnitFilter) refuses kernel calls: signals to
//     others, Unix sockets, memory and queues that the user's programs share,
//     changes of a file by its name, new namespaces and sessions.
//
// Neither can be taken off again, and all that the controller starts has both.
//
// What stays open:
//
//   - The network. Processor, memory and disk.
//   - Names and what is kept beside a file's content: that a file exists, its
//     size, times and attributes, where a link leads, and the names of files as
//     they come and go in a folder (inotify).
//   - How the user's other processes are scheduled: their priority, for the disk
//     too, and the processors that they run on.
//   - Of a file that the unit may read and its user owns: the mode, times,
//     attributes and flags, and a lock on it that holds up who else locks it.
//   - Taking the name of an abstract Unix socket, so that no other program can.
//     Nothing can connect to it there.
//
// Programs that the controller starts lose more than it does: sandbox.UnitFilter
// says what. And "git init" fails, as does a git that changes its settings.
package wall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Spec says what runs behind a wall, and what it can reach there.
type Spec struct {
	// Base is a folder that only Reef writes. Write and Read are folders below
	// it, by their path from there. No part of that path may be a link: a unit
	// that ran without a wall could have put one there.
	//
	// And every file in those folders must have been put there by Reef, or by a
	// unit behind a wall. Landlock goes by the folder in which a file is reached.
	// A unit without a wall can make a hard link there, a second name for a key
	// of its user; behind the wall it could then read and change that key. Nothing
	// here looks for one: naut makes hard links of its own.
	Base string
	// Write are the folders in which it can make, change and remove files and
	// folders, hard links between them too. It can't make symbolic links, pipes,
	// sockets or devices there, and it can't execute a file there directly. (By
	// the system's loader it can, and then that program is behind the wall too.)
	Write []string
	// Read are the folders that it can read, with all that is in them.
	Read []string
	// Argv is the command. Argv[0] is the program's absolute path; the program
	// can read and run that file too.
	Argv []string
}

func (s Spec) check() error {
	if !filepath.IsAbs(s.Base) {
		return fmt.Errorf("wall: the folder %q isn't absolute", s.Base)
	}
	if len(s.Argv) == 0 || !filepath.IsAbs(s.Argv[0]) {
		return errors.New("wall: the program has no absolute path")
	}
	for _, p := range append(append([]string{}, s.Write...), s.Read...) {
		if !filepath.IsLocal(p) || filepath.Clean(p) == "." {
			return fmt.Errorf("wall: %q isn't a folder below %s", p, s.Base)
		}
	}
	return nil
}

// Why a controller isn't running, told apart because what to do differs.
var (
	// ErrKernel: this kernel can't make the wall (no Landlock, or one older
	// than minABI).
	ErrKernel = errors.New("this machine's kernel can't make the wall around a unit")
	// ErrWall: the kernel can, and it failed.
	ErrWall = errors.New("the wall around the unit couldn't be made")
	// ErrExec: the wall stood, and the program couldn't be executed.
	ErrExec = errors.New("the program couldn't be executed")
)

var kinds = map[string]error{"kernel": ErrKernel, "wall": ErrWall, "exec": ErrExec}

// helperName is the name under which Reef's binary is the helper: any
// program that imports this package can be it.
const helperName = "reef-wall"

// Start tells how a start went on: the process that starts is Reef's, and
// always starts.
type Start struct{ r, w *os.File }

// Command is the command that runs s behind the wall. The caller sets Dir and
// the outputs, adds to Env what the program needs, starts it, and then asks
// Start.Wait whether the program runs. Env is empty and not nil: with nil the
// program would get all of Reef's own, a token among it. Files for the
// program are appended to ExtraFiles: the first is taken. SysProcAttr has to
// keep Setsid: in a session of its own the kernel refuses the unit a place in
// serve's process group or another unit's.
func Command(ctx context.Context, s Spec) (*exec.Cmd, *Start, error) {
	if err := s.check(); err != nil {
		return nil, nil, err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return nil, nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	// Not by its path: an update puts another file there.
	c := exec.CommandContext(ctx, "/proc/self/exe")
	c.Args = []string{helperName, strconv.Itoa(reportFD), string(b)}
	c.Env = []string{}
	c.ExtraFiles = []*os.File{w}
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return c, &Start{r, w}, nil
}

// reportFD is where the helper finds its end of the pipe: ExtraFiles begin at 3.
const reportFD = 3

// Close is for a command that wasn't started. After Wait it does nothing.
func (s *Start) Close() {
	s.w.Close()
	s.r.Close()
}

// readyLine is the helper's last word before it becomes the program.
const readyLine = "ready\n"

// Wait returns nil once the program runs behind the wall, and else an error
// that is ErrKernel, ErrWall or ErrExec. Call it after the command's Start, at
// once. It returns when the helper has become the program or has ended; when
// ctx ends first, the caller has to end the process.
func (s *Start) Wait(ctx context.Context) error {
	defer s.Close()
	s.w.Close() // the helper's own is the last one then
	stop := context.AfterFunc(ctx, func() { s.r.Close() })
	defer stop()
	b, err := io.ReadAll(io.LimitReader(s.r, 1<<16))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrWall, err)
	}
	said, ready := strings.CutPrefix(string(b), readyLine)
	if said == "" {
		if ready {
			return nil // the pipe closed because the program took over
		}
		return fmt.Errorf("%w: the process ended before it stood", ErrWall)
	}
	kind, why, _ := strings.Cut(said, ": ")
	if e := kinds[kind]; e != nil {
		return fmt.Errorf("%w: %s", e, strings.TrimPrefix(why, e.Error()+": "))
	}
	return fmt.Errorf("%w: %s", ErrWall, said)
}
