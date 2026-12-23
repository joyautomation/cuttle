package gate

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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

// copyUnit copies a unit into a folder of its own in Scratch, for the caller to
// remove. The browser's sandbox may bind what lies in Scratch and nothing of the
// export, where the other units are. A page can print every file of the copy, so
// it holds nothing that a link points to: an export has none, and one is refused.
func (g *Gate) copyUnit(udir string) (dir string, err error) {
	return g.copyUnitOf(udir, copyBytes, copyFiles)
}

func (g *Gate) copyUnitOf(udir string, maxBytes int64, maxFiles int) (dir string, err error) {
	from, err := os.OpenRoot(udir)
	if err != nil {
		return "", err
	}
	defer from.Close()
	if err := os.MkdirAll(g.Scratch, 0o700); err != nil {
		return "", err
	}
	if dir, err = os.MkdirTemp(g.Scratch, copyPrefix); err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
			dir = ""
		}
	}()
	to, err := os.OpenRoot(dir)
	if err != nil {
		return dir, err
	}
	defer to.Close()
	files, left := 0, maxBytes
	return dir, fs.WalkDir(from.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == "." {
			return err
		}
		if files++; files > maxFiles {
			return fmt.Errorf("the unit has more than %d files and folders", maxFiles)
		}
		if d.IsDir() {
			return to.Mkdir(p, 0o700)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is neither a file nor a folder", name(p))
		}
		n, err := copyFile(from, to, p, left)
		if left -= n; err == nil && left < 0 {
			err = fmt.Errorf("the unit's files are larger than %d MiB together", maxBytes>>20)
		}
		return err
	})
}

// copyFile copies one file, and stops one byte after left.
func copyFile(from, to *os.Root, p string, left int64) (int64, error) {
	in, err := from.Open(p)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := to.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, io.LimitReader(in, left+1))
	if e := out.Close(); err == nil {
		err = e
	}
	return n, err
}

// Sweep removes what a serve that was killed left in Scratch. Only for a start,
// while this process has the state folder and no gate runs.
func (g *Gate) Sweep() error {
	ents, err := os.ReadDir(g.Scratch)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var first error
	for _, e := range ents {
		for _, p := range []string{runPrefix, ownPrefix, copyPrefix} {
			if e.IsDir() && strings.HasPrefix(e.Name(), p) {
				if err := os.RemoveAll(filepath.Join(g.Scratch, e.Name())); err != nil && first == nil {
					first = err
				}
			}
		}
	}
	return first
}
