package gitws

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
)

// Bounds for a git that reads what a git server gave, before anything of it is known to be signed: on its
// memory, on the files it writes, and on what is kept of its answer.

// ReadMemory is the most memory, in KB, of a git that reads a go-ahead.
const ReadMemory = 128 << 10

// ErrTooMuch is an answer of git's that is longer than its caller takes. Nothing of it is given.
var ErrTooMuch = errors.New("git's answer is longer than it may be")

// NotRun is the exit code of a command of Limits whose limits can't be set. The shell gives 126 and 127 itself, for a git
// that can't be run or isn't there.
const NotRun = 125

// ErrNotRun is a git that couldn't be run, or not under its limits: it says nothing of what it was asked.
var ErrNotRun = errors.New("git couldn't be run")

// NoRun reports whether a command of Limits that exited with code didn't run git.
func NoRun(code int) bool { return code >= NotRun && code <= 127 }

// Limits is a command that runs git under limits: name, and what comes before git's own arguments. memory is
// in KB, for each process that git starts too. It is what the kernel counts as data: not the packs, which git maps, nor
// address space that is only set aside. file is in blocks of 512 bytes, the largest file that they may write, 0
// for no limit. Only the soft limit on memory is set: LiftMemory takes it away again. NoRun tells
// the shell's exit codes from git's.
func Limits(git string, memory, file int) (name string, before []string, err error) {
	if name, err = exec.LookPath("sh"); err != nil {
		return "", nil, err
	}
	set := "ulimit -S -d " + strconv.Itoa(memory)
	if file > 0 {
		set += " && ulimit -f " + strconv.Itoa(file)
	}
	return name, []string{"-c", "{ " + set + "; } || exit " + strconv.Itoa(NotRun) + `; exec "$0" "$@"`, git}, nil
}

// LimitsHold reports whether this machine holds git to the limit on memory of Limits. Some take the limit and don't: macOS,
// Linux before 4.7, and some sandboxes. It says no as well when git fails without a limit too, which shows nothing.
func LimitsHold(ctx context.Context, git string) bool {
	name, args, err := Limits(git, 4<<10, 0)
	if err != nil {
		return true
	}
	runs := func(name string, args ...string) bool {
		c := exec.CommandContext(ctx, name, append(args, "hash-object", "--stdin")...)
		c.Dir = "/"
		c.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
		c.Stdin = io.LimitReader(zeros{}, 16<<20) // git reads all of it into its memory
		return c.Run() == nil
	}
	return !runs(name, args...) && runs(git) || ctx.Err() != nil
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// LiftMemory is a line of shell for a program that git starts and that the limit isn't meant for.
const LiftMemory = `ulimit -S -d "$(ulimit -H -d)"`

// QuotePath is a path as git reads it in a list of object folders: in quotes, with anything but plain ASCII as
// octal numbers, the one form that git knows for any byte.
func QuotePath(p string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, c := range []byte(p) {
		if c < ' ' || c > '~' || c == '"' || c == '\\' {
			fmt.Fprintf(&b, "\\%03o", c)
		} else {
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Output is a buffer for a command's output, as its Stdout or Stderr.
type Output struct {
	bytes.Buffer
	Most int  // the most bytes that are taken, 0 for any number
	Drop bool // what comes after Most is read and dropped: else it ends the command
	Cut  bool // the output was given up before its end
	Over bool // there was more than Most
}

// ReadFrom is what os/exec's copy of the output comes to.
func (o *Output) ReadFrom(r io.Reader) (n int64, err error) {
	if o.Most == 0 {
		n, err = o.Buffer.ReadFrom(r)
		o.Cut = err != nil
		return n, err
	}
	if n, err = o.Buffer.ReadFrom(io.LimitReader(r, int64(o.Most)+1)); err == nil && n > int64(o.Most) {
		o.Over = true
		o.Truncate(o.Most)
		if err = ErrTooMuch; o.Drop {
			_, err = io.Copy(io.Discard, r)
		}
	}
	o.Cut = err != nil
	return n, err
}

// runFew is run for what a git server gave: with a limit on git's memory, and ErrTooMuch for more than most
// bytes.
func (r *Repo) runFew(ctx context.Context, most int, args ...string) ([]byte, error) {
	name, before, err := Limits(r.git, r.readMemory, 0)
	if err != nil {
		return nil, fmt.Errorf("gitws: %w", err)
	}
	return r.runAs(ctx, name, before, most, nil, nil, args...)
}
