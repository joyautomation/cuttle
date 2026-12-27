package gitws

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Durable is passed as -c to every git call that may write to the system
// repo. By default git syncs no loose object and no ref: after a power cut
// main could be on a commit whose files are empty. The index isn't here:
// ours are temporary. The method is named, so that the repo's own config
// can't choose a weaker one.
//
// Git never syncs a directory, and merge-tree reads no config before git
// 2.41. So setRef syncs by itself, too.
var Durable = []string{
	"core.fsync=objects,derived-metadata,reference",
	"core.fsyncMethod=fsync",
}

// syncfs is a variable for tests.
var syncfs = unix.Syncfs

// Sync puts everything on dir's filesystem on the disk: what another git, or
// a Cuttle that didn't sync, wrote there just before.
func Sync(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := syncfs(int(d.Fd())); err != nil {
		return fmt.Errorf("gitws: syncing the disk of %s: %w", dir, err)
	}
	return nil
}

// syncPath fsyncs a file or a directory. An object of the system repo is
// never empty: one that is was lost in a power cut, and git takes it for
// written.
func syncPath(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return err
	} else if st.Mode().IsRegular() && st.Size() == 0 {
		return fmt.Errorf("gitws: %s is empty: it was lost, most likely in a power cut", p)
	}
	return f.Sync()
}

// syncObjects puts what commit has and base hasn't on the disk, with the
// directories that it is in. An object that isn't a file of its own is in a
// pack, which git syncs.
func (r *Repo) syncObjects(ctx context.Context, commit, base string) error {
	args := []string{"rev-list", "--objects", "--no-object-names", commit}
	if base != "" {
		args = append(args, "^"+base)
	}
	out, err := r.run(ctx, nil, nil, args...)
	if err != nil {
		return err
	}
	objects := filepath.Join(r.dir, "objects")
	dirs := map[string]bool{objects: true}
	for _, oid := range strings.Fields(string(out)) {
		if err := checkOID("object", oid); err != nil {
			return err
		}
		d := filepath.Join(objects, oid[:2])
		if err := r.sync(filepath.Join(d, oid[2:])); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		dirs[d] = true
	}
	for d := range dirs {
		if err := r.sync(d); err != nil {
			return err
		}
	}
	return nil
}

// syncRef puts the directories of refs/heads/<name> on the disk. The ref has
// moved by then, so an error is only reported: whoever is told that it didn't
// move would do the change again.
func (r *Repo) syncRef(name string) {
	for d := path.Dir("refs/heads/" + name); d != "."; d = path.Dir(d) {
		if err := r.sync(filepath.Join(r.dir, d)); err != nil && r.Logf != nil {
			r.Logf("gitws: %s moved, but syncing %s failed (a power cut now may undo it): %v", name, d, err)
		}
	}
}
