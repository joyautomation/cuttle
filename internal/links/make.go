package links

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// ImportArgs are naut's arguments that make the files, in a folder that has SitesFile. The tag that
// asks an owner to say all its values again is left out: it is an output, and a link only reads.
var ImportArgs = []string{"sparkplug", "import", "--sites", SitesFile, "--tags-out", TagsFile, "--tags-skip", "*__Rebirth"}

// SitesFile is what Sites gives, in the folder that naut runs in.
const SitesFile = "sites.yaml"

// from is what naut calls the files that it makes.
var from = map[string]string{ManifestFile: "sparkplug_manifest.yaml", TypesFile: "sparkplug_types.st", TagsFile: TagsFile}

// maxMade caps a file that naut makes.
const maxMade = 4 << 20

// Make gives the files in Made for f, by name. dir is an empty folder; run runs naut in it with
// ImportArgs.
func (f *File) Make(dir string, run func() error) (map[string][]byte, error) {
	sites, err := f.Sites()
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, SitesFile), sites, 0o644); err != nil {
		return nil, err
	}
	if err := run(); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	out := map[string][]byte{}
	for _, name := range Made {
		if out[name], err = read(root, from[name]); err != nil {
			return nil, fmt.Errorf("naut made no %s that can be used: %w", from[name], err)
		}
		out[name] = head(name, out[name])
	}
	return out, nil
}

const madeBy = "Made by `cuttle links` from links.yaml. Don't edit it: change links.yaml and run that again."

// head puts our words over a file, in place of naut's, which tell how to use its own import.
func head(name string, b []byte) []byte {
	if filepath.Ext(name) == ".st" {
		if bytes.HasPrefix(b, []byte("(*")) {
			if i := bytes.Index(b, []byte("*)\n")); i >= 0 {
				b = b[i+3:]
			}
		}
		return append([]byte("(* "+madeBy+" *)\n"), b...)
	}
	for bytes.HasPrefix(b, []byte("#")) {
		_, b, _ = bytes.Cut(b, []byte("\n"))
	}
	return append([]byte("# "+madeBy+"\n"), b...)
}

// Stale names the files in the unit's folder udir that aren't what made has.
func Stale(udir string, made map[string][]byte) ([]string, error) {
	root, err := os.OpenRoot(udir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var out []string
	for _, name := range Made {
		if b, err := read(root, name); err != nil || !bytes.Equal(b, made[name]) {
			out = append(out, name)
		}
	}
	return out, nil
}

// Same says whether two folders of a unit have the same links.yaml and the same files of Made.
func Same(udir, other string) bool {
	a, err := os.OpenRoot(udir)
	if err != nil {
		return false
	}
	defer a.Close()
	b, err := os.OpenRoot(other)
	if err != nil {
		return false
	}
	defer b.Close()
	return !slices.ContainsFunc(append([]string{Name}, Made...), func(name string) bool {
		x, xerr := read(a, name)
		y, yerr := read(b, name)
		gone := errors.Is(xerr, fs.ErrNotExist) && errors.Is(yerr, fs.ErrNotExist)
		return !gone && (xerr != nil || yerr != nil || !bytes.Equal(x, y))
	})
}

// Write puts made into the unit's folder udir, and names the files that it changed.
func Write(udir string, made map[string][]byte) ([]string, error) {
	stale, err := Stale(udir, made)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(udir) // no link leads out of it
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for _, name := range stale {
		if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return nil, err
		}
		if err := root.WriteFile(name, made[name], 0o644); err != nil {
			return nil, err
		}
	}
	return stale, nil
}

// Clear takes links.yaml and all that was made from it out of the unit's folder udir.
func Clear(udir string) error {
	root, err := os.OpenRoot(udir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range append([]string{Name}, Made...) {
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// testHookLookedAt runs between the look at a file and its opening.
var testHookLookedAt = func() {}

func read(root *os.Root, name string) ([]byte, error) {
	fi, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	testHookLookedAt()
	// A unit that runs can put something else there after that look: it isn't waited for.
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err = f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, errors.Join(err, errors.New("not a regular file"))
	}
	b, err := io.ReadAll(io.LimitReader(f, maxMade+1))
	if err == nil && len(b) > maxMade {
		err = errors.New("too large")
	}
	return b, err
}
