package gitws

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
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

// emptyObjects are the loose objects whose file is empty: their ids. Git
// gives a file its object's name only when it is whole, so a power cut made
// them. What can't be read is logged and left out.
func (r *Repo) emptyObjects() []string {
	objects := filepath.Join(r.dir, "objects")
	dirs, err := os.ReadDir(objects)
	if err != nil {
		r.logf("gitws: looking for empty objects: %v", err)
	}
	var ids []string
	for _, d := range dirs {
		if !d.IsDir() || len(d.Name()) != 2 {
			continue
		}
		files, err := os.ReadDir(filepath.Join(objects, d.Name()))
		if err != nil {
			r.logf("gitws: looking for empty objects: %v", err)
		}
		for _, f := range files {
			id := d.Name() + f.Name()
			if len(id) != len(r.emptyTree) || checkOID("object", id) != nil {
				continue
			}
			if st, err := f.Info(); err != nil {
				r.logf("gitws: looking for empty objects: %v", err)
			} else if st.Mode().IsRegular() && st.Size() == 0 {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// dropEmpty removes the empty objects. Git takes such a file for the object
// and doesn't write it again, so no change that needs it could go through.
// When main itself is damaged nothing is removed, so that every start says
// the same; main's commit is then an error, since nothing runs without it.
func (r *Repo) dropEmpty(ctx context.Context) error {
	ids := r.emptyObjects()
	if len(ids) == 0 {
		return nil
	}
	const lost = "it was lost, most likely in a power cut"
	// The commit that main names, whether it can be read or not. No main yet: "".
	main, err := r.line(ctx, "for-each-ref", "--format=%(objectname)", "refs/heads/main")
	if err != nil {
		return err
	}
	if main != "" {
		if slices.Contains(ids, main) {
			return fmt.Errorf("gitws: main is on commit %s, whose file is empty: %s. Nothing was changed. "+
				"Bring the system repo back from a copy, or put main on the last commit that is whole", main, lost)
		}
		out, err := r.run(ctx, nil, nil, "rev-list", "--objects", "--no-object-names", "--no-walk", main)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		needs := strings.Fields(string(out))
		if err != nil || slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(needs, id) }) {
			r.logf("gitws: main's commit %s needs an object that can't be read: %s. Empty and left as they are: %s", main, lost, strings.Join(ids, " "))
			return nil
		}
	}
	for _, id := range ids {
		p := filepath.Join(r.dir, "objects", id[:2], id[2:])
		if err := os.Remove(p); err != nil {
			r.logf("gitws: %s is empty: %s. Removing it failed, so a change that needs it can't go through: %v", p, lost, err)
			continue
		}
		r.logf("gitws: removed %s, which was empty: %s. Git writes it again when a change needs it", p, lost)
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
// pack, which git syncs when it writes one with its defaults; Cuttle makes none.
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
		if err := r.sync(filepath.Join(r.dir, d)); err != nil {
			r.logf("gitws: %s moved, but syncing %s failed (a power cut now may undo it): %v", name, d, err)
		}
	}
}
