package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// What a unit may hold for its screens to be opened: more than a change may.
const (
	copyBytes = 1 << 30
	copyFiles = 100_000
)

// tempPrefixes are the folders that the gate makes in Scratch, each for one run.
const (
	runPrefix  = "gate-"
	ownPrefix  = "probe-"
	copyPrefix = "unit-"
)

// unitCopy is a folder that copyUnit made: nothing else of Scratch is opened.
type unitCopy struct{ dir string }

func (c unitCopy) remove() {
	if c.dir != "" {
		removeAll(c.dir)
	}
}

// cantCopy is what is wrong with the unit itself, in words for a card. Any other
// error of a copy is this machine's or ctx's, and may name its folders.
type cantCopy struct{ error }

func cantCopyf(format string, a ...any) error { return cantCopy{fmt.Errorf(format, a...)} }

// copyUnit copies a unit into a folder of its own in Scratch, for the caller to
// remove. The browser's sandbox may bind what lies in Scratch and nothing of the
// export, where the other units are. A page can print every file of the copy, so
// it holds nothing that a link points to: an export has none, and one is refused.
// Not looked at are the folders above the unit's, which Cuttle makes.
func (g *Gate) copyUnit(ctx context.Context, udir string) (unitCopy, error) {
	return g.copyUnitOf(ctx, udir, copyBytes, copyFiles)
}

func (g *Gate) copyUnitOf(ctx context.Context, udir string, maxBytes int64, maxFiles int) (c unitCopy, err error) {
	if fi, err := os.Lstat(udir); err != nil {
		return c, err
	} else if !fi.IsDir() { // OpenRoot would follow a link
		return c, cantCopyf("it is not a plain folder")
	}
	from, err := os.OpenRoot(udir)
	if err != nil {
		return c, err
	}
	defer from.Close()
	if err := os.MkdirAll(g.Scratch, 0o700); err != nil {
		return c, err
	}
	if c.dir, err = os.MkdirTemp(g.Scratch, copyPrefix); err != nil {
		return unitCopy{}, err
	}
	defer func() {
		if err != nil {
			c.remove()
			c = unitCopy{}
		}
	}()
	to, err := os.OpenRoot(c.dir)
	if err != nil {
		return c, err
	}
	defer to.Close()
	files, left := 0, maxBytes
	return c, fs.WalkDir(from.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || p == "." {
			return err
		}
		if files++; files > maxFiles {
			return cantCopyf("the unit has more than %d files and folders", maxFiles)
		}
		if d.IsDir() {
			return to.Mkdir(p, 0o700)
		}
		if !d.Type().IsRegular() {
			return cantCopyf("%s is neither a file nor a folder", name(p))
		}
		n, err := copyFile(ctx, from, to, p, left)
		if left -= n; err == nil && left < 0 {
			err = cantCopyf("the unit's files are larger than %d MiB together", maxBytes>>20)
		}
		return err
	})
}

// copyFile copies one file, and stops one byte after left.
func copyFile(ctx context.Context, from, to *os.Root, p string, left int64) (int64, error) {
	in, err := from.Open(p)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := to.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, untilDone{ctx, io.LimitReader(in, left+1)})
	if e := out.Close(); err == nil {
		err = e
	}
	return n, err
}

// untilDone reads until ctx ends.
type untilDone struct {
	ctx context.Context
	r   io.Reader
}

func (u untilDone) Read(p []byte) (int, error) {
	if err := u.ctx.Err(); err != nil {
		return 0, err
	}
	return u.r.Read(p)
}

// removeAll removes dir, also when there are folders in it that may not be
// written. No link is followed.
func removeAll(dir string) error {
	if os.RemoveAll(dir) == nil {
		return nil
	}
	// Whatever the error was: with a link in such a folder it is none of permission.
	root, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		return err
	}
	defer root.Close()
	// A folder is opened up before it is read, so the walk gets into it.
	fs.WalkDir(root.FS(), filepath.Base(dir), func(p string, d fs.DirEntry, err error) error {
		if d != nil && d.IsDir() && err == nil {
			root.Chmod(p, 0o700)
		}
		return nil
	})
	if err := os.RemoveAll(dir); err != nil {
		// The error's own text can be one that Go doesn't let anybody print.
		why := ""
		if no := syscall.Errno(0); errors.As(err, &no) {
			why = ": " + no.Error()
		}
		return fmt.Errorf("%s can't be removed%s", dir, why)
	}
	return nil
}

// Sweep removes what a serve that was killed left in Scratch. Only for a start,
// while this process has the state folder and no gate runs.
func (g *Gate) Sweep() error {
	fi, err := os.Lstat(g.Scratch)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() { // what it links to isn't the gate's to remove
		return fmt.Errorf("%s is not a plain folder", g.Scratch)
	}
	ents, err := os.ReadDir(g.Scratch)
	if err != nil {
		return err
	}
	var first error
	for _, e := range ents {
		for _, p := range []string{runPrefix, ownPrefix, copyPrefix} {
			if e.IsDir() && strings.HasPrefix(e.Name(), p) {
				if err := removeAll(filepath.Join(g.Scratch, e.Name())); err != nil && first == nil {
					first = err
				}
			}
		}
	}
	return first
}
