package gitws

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// otherGit does what the upkeep of a git that isn't Reef's does: all loose
// objects go into a pack, and their files and directories go away.
func otherGit(t *testing.T, r *Repo) {
	t.Helper()
	if _, err := r.run(ctx, nil, nil, "repack", "--geometric=2", "-d", "-q"); err != nil {
		t.Fatal(err)
	}
}

// Another git packs the objects while Reef syncs them: before the first file,
// or between the files and their directories, also when a directory stays since
// something else is in it. The ref moves once the pack is on the disk, with its
// directory and the one above. No sync of the whole disk is needed.
func TestObjectsPackedDuringTheSync(t *testing.T) {
	t.Cleanup(func() { syncfs = unix.Syncfs })
	for _, c := range []struct {
		what      string
		dir, stay bool
		each      bool // by syncEach
	}{
		{"before a file", false, false, false},
		{"before a directory", true, false, false},
		{"before a directory that stays", true, true, false},
		{"before a file, each file", false, false, true},
		{"before a directory, each file", true, false, true},
		{"before a directory that stays, each file", true, true, true},
	} {
		syncfs = unix.Syncfs
		r, main := newRepo(t, map[string]string{"a": "a\n"})
		commit, _, _ := handCommit(t, r, main, "b")
		syncfs = func(int) error { t.Errorf("%s: a sync of the whole disk", c.what); return nil }
		objects := filepath.Join(r.dir, "objects")
		var events []string
		packed := false
		r.sync = func(p string) (time.Time, error) {
			rel, _ := filepath.Rel(objects, p)
			if !packed && len(rel) == map[bool]int{false: 41, true: 2}[c.dir] {
				packed = true
				if c.stay {
					loose, _ := filepath.Glob(filepath.Join(objects, "??"))
					for _, d := range loose {
						if err := os.WriteFile(filepath.Join(d, "other"), []byte("x"), 0o600); err != nil {
							t.Fatal(err)
						}
					}
				}
				otherGit(t, r)
				if _, err := os.Stat(r.file(commit)); err == nil {
					t.Fatalf("%s: git left the file", c.what)
				}
				if _, err := os.Stat(filepath.Dir(r.file(commit))); (err == nil) != c.stay {
					t.Fatalf("%s: the directory: %v", c.what, err)
				}
			}
			at, err := syncPath(p)
			if err == nil {
				events = append(events, rel)
			}
			return at, err
		}
		r.trace = func(argv, _ []string, _ string) {
			if slices.Contains(argv, "update-ref") {
				events = append(events, "the ref")
			}
		}
		var err error
		if c.each {
			err = r.syncEach(ctx)
			events = append(events, "the ref")
		} else {
			err = r.SetGoRef(ctx, "go", commit)
		}
		if err != nil || !packed {
			t.Errorf("%s: %v, packed %v", c.what, err, packed)
			continue
		}
		file := slices.IndexFunc(events, func(e string) bool { return strings.HasPrefix(e, "pack/") && strings.HasSuffix(e, ".pack") })
		pack, top, ref := slices.Index(events, "pack"), slices.Index(events, "."), slices.Index(events, "the ref")
		if file < 0 || pack < file || top < pack || ref < top {
			t.Errorf("%s: a pack, its directory, the one above and then the ref, got %q", c.what, events)
		}
	}
}

// An object that went away and is in no pack stops the ref.
func TestAnObjectThatIsGoneStopsTheRef(t *testing.T) {
	r, main := newRepo(t, map[string]string{"a": "a\n"})
	commit, _, blob := handCommit(t, r, main, "b")
	dir := filepath.Dir(r.file(blob))
	r.sync = func(p string) (time.Time, error) {
		if p == dir {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}
		return syncPath(p)
	}
	if err := r.setRef(ctx, "req/"+id1, commit, main, ""); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("git should say what is missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "refs/heads/req", id1)); err == nil {
		t.Error("the ref moved")
	}
}

// Without the directory of all objects nothing was synced.
func TestObjectsThemselvesGone(t *testing.T) {
	r, main := newRepo(t, map[string]string{"a": "a\n"})
	commit, _, _ := handCommit(t, r, main, "b")
	objects := filepath.Join(r.dir, "objects")
	r.sync = func(p string) (time.Time, error) {
		if p == objects {
			return time.Time{}, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
		}
		return syncPath(p)
	}
	if err := r.setRef(ctx, "req/"+id1, commit, main, ""); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a change: %v", err)
	}
	if err := r.syncEach(ctx); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("gone at the end of each file: %v", err)
	}
	r.sync = syncPath
	if err := os.RemoveAll(objects); err != nil {
		t.Fatal(err)
	}
	if err := r.syncEach(ctx); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("gone before each file: %v", err)
	}
}
