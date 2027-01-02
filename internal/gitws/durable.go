package gitws

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Durable is passed as -c to every git call that may write to the system
// repo. By default git syncs no loose object and no ref: after a power cut
// main could be on a commit whose files are empty. The index isn't here:
// ours are temporary. The method is named, so that the repo's own config
// can't choose a weaker one. writeBlobs alone names another, batch, which
// flushes once for all of a round's files. setRef syncs each of them again.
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
// a Reef that didn't sync, wrote there just before.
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

// syncPath fsyncs a file or a directory. It gives the time of the very file
// that it synced, whatever has the name by now.
func syncPath(p string) (time.Time, error) {
	f, err := os.Open(p)
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err == nil {
		err = notEmpty(p, st)
	}
	if err != nil {
		return time.Time{}, err
	}
	return st.ModTime(), f.Sync()
}

// notEmpty: an object of the system repo is never empty. One that is was lost
// in a power cut, and git takes it for written.
func notEmpty(p string, st fs.FileInfo) error {
	if st.Mode().IsRegular() && st.Size() == 0 {
		return fmt.Errorf("gitws: %s is empty: it was lost, most likely in a power cut", p)
	}
	return nil
}

// syncAll puts everything in the repo on the disk, and then counts base and
// what the refs named before that as durable. A ref that moves meanwhile isn't
// counted. After a sync of the whole disk that failed another one proves
// nothing, since Linux reports a lost write only once: then each file is asked.
// At the start, with base "", that is left to the first change.
func (r *Repo) syncAll(ctx context.Context, base string) error {
	refs, err := r.run(ctx, nil, nil, "for-each-ref", "--format=%(objectname)", "refs/heads")
	if err != nil {
		return err
	}
	if !r.syncFailed {
		r.logf("gitws: syncing the disk of %s", r.dir)
		if err := Sync(r.dir); err != nil {
			r.syncFailed = true
			if base == "" {
				return err
			}
			r.logf("%v", err)
		}
	}
	if r.syncFailed {
		r.logf("gitws: syncing every object of %s: a sync of its whole disk failed", r.dir)
		if err := r.syncEach(ctx); err != nil {
			return err
		}
	}
	for _, c := range append(strings.Fields(string(refs)), base) {
		r.durable[c] = true
	}
	return nil
}

// syncEach syncs each file and directory below objects, a directory after what
// is in it. What is empty was lost before, and no sync brings it back: that is
// no reason to stop a change that doesn't need it. The packs come last: another
// git may put objects into one meanwhile, and take their own files away.
func (r *Repo) syncEach(ctx context.Context) error {
	objects := filepath.Join(r.dir, "objects")
	all, err := os.ReadDir(objects)
	if err != nil {
		return err
	}
	for _, d := range all {
		if d.Name() == "pack" {
			continue
		}
		if err := r.syncBelow(ctx, filepath.Join(objects, d.Name())); err != nil {
			return err
		}
	}
	if err := r.syncBelow(ctx, filepath.Join(objects, "pack")); err != nil {
		return err
	}
	_, err = r.sync(objects)
	return err
}

// syncBelow is syncEach for root, which is below objects, with all that is in
// it. What goes away meanwhile is no error, root neither: another git removes
// its temporary files, and the files of objects that it has put into a pack,
// with their directories.
func (r *Repo) syncBelow(ctx context.Context, root string) error {
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil && d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		if err == nil && d.Type().IsRegular() {
			var st fs.FileInfo
			if st, err = d.Info(); err == nil && st.Size() > 0 {
				_, err = r.sync(p)
			}
			if errors.Is(err, fs.ErrPermission) { // git can't read it either
				r.logf("gitws: not synced: %v", err)
				return nil
			}
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	})
	if err != nil {
		return err
	}
	for _, d := range slices.Backward(dirs) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, err := r.sync(d); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return ctx.Err()
}

// isDurable: what a durable commit comes after is durable, too. Main is the one
// that matters: a request may have begun on a main of before the start.
func (r *Repo) isDurable(ctx context.Context, commit string) bool {
	if r.durable[commit] {
		return true
	}
	main, err := r.Head(ctx)
	return err == nil && r.durable[main] && r.Holds(ctx, main, commit)
}

// syncObjects puts all that commit needs on the disk, with the directories
// that it is in. What base has is there already, or is put there first: it is
// left out. What this process synced for an earlier ref is only looked at,
// unless its file has another time now: somebody may have pruned it, and git
// wrote it again (or git, about to write it, only touched it). An object that
// isn't a file of its own is in a pack. Reef syncs the ones that it makes, but
// another git may make one at any moment, and then it removes the files and
// their directories. Git doesn't sync the directory of a pack, so that is done here, and then git is
// asked whether all of it is there: what went away may not be in a pack.
func (r *Repo) syncObjects(ctx context.Context, commit, base string) error {
	args := []string{"rev-list", "--objects", "--no-object-names", commit}
	if base != "" {
		// Somebody else moved base's ref since the start, or the start's sync failed.
		if !r.isDurable(ctx, base) {
			if err := r.syncAll(ctx, base); err != nil {
				return err
			}
		}
		args = append(args, "^"+base)
	}
	out, err := r.run(ctx, nil, nil, args...)
	if err != nil {
		return err
	}
	oids := strings.Fields(string(out))
	synced := map[string]time.Time{}
	objects := filepath.Join(r.dir, "objects")
	dirs := map[string]bool{}
	for _, oid := range oids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := checkOID("object", oid); err != nil {
			return err
		}
		d := filepath.Join(objects, oid[:2])
		p := filepath.Join(d, oid[2:])
		if was, ok := r.synced[oid]; ok {
			// One that is gone or empty is for the sync below.
			if st, err := os.Stat(p); err == nil && st.ModTime().Equal(was) {
				continue
			}
		}
		at, err := r.sync(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		dirs[d] = true
		synced[strings.Clone(oid)] = at // a copy: oid would keep all of out
	}
	for d := range dirs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, err := r.sync(d); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	// Looked at after the directories: until then a file that was synced can go.
	if slices.ContainsFunc(oids, func(oid string) bool {
		_, err := os.Lstat(filepath.Join(objects, oid[:2], oid[2:]))
		return errors.Is(err, fs.ErrNotExist)
	}) {
		if err := r.syncBelow(ctx, filepath.Join(objects, "pack")); err != nil {
			return err
		}
		if _, err := r.run(ctx, nil, nil, args...); err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, err := r.sync(objects); err != nil {
		return err
	}
	maps.Copy(r.synced, synced)
	return nil
}

// syncRef puts the directories of refs/heads/<name> on the disk. The ref has
// moved by then, so an error is only reported: whoever is told that it didn't
// move would do the change again.
func (r *Repo) syncRef(name string) {
	for d := path.Dir("refs/heads/" + name); d != "."; d = path.Dir(d) {
		if _, err := r.sync(filepath.Join(r.dir, d)); err != nil {
			r.logf("gitws: %s moved, but syncing %s failed (a power cut now may undo it): %v", name, d, err)
		}
	}
}
