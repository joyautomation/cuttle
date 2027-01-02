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

// A damaged blob that main has too is written again, and another git packs it before Reef has
// synced its file, or its directory. Or git had it in a pack all along and writes no file. Each
// time the pack is put on the disk, with its directory: setRef wouldn't do it for this blob.
func TestARepairedBlobThatIsPackedIsSynced(t *testing.T) {
	data, id, good := looseOf(t)
	for _, c := range []struct {
		what                string
		before, stay, inOne bool // before: the sync of the directory; inOne: in a pack already
	}{
		{"before the file", false, false, false},
		{"before the directory", true, false, false},
		{"before a directory that stays", true, true, false},
		{"in a pack already", false, false, true},
	} {
		t.Run(c.what, func(t *testing.T) {
			var r *Repo
			if c.inOne {
				r, _, _ = packed(t, data)
			} else {
				r, _ = newRepo(t, map[string]string{"system.yaml": "version: 1\n", "a": string(data)})
			}
			file := r.looseFile(id)
			plantFile(t, file, good[:len(good)/2])
			if c.stay {
				must(t, os.WriteFile(filepath.Join(filepath.Dir(file), "other"), []byte("x"), 0o600))
			}
			at := map[bool]string{false: file, true: filepath.Dir(file)}[c.before]
			packs := filepath.Join(r.dir, "objects", "pack")
			var synced []string
			done := c.inOne
			r.sync = func(p string) (time.Time, error) {
				if p == at && !done {
					done = true
					otherGit(t, r)
					if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
						t.Fatalf("git left the file: %v", err)
					}
					if _, err := os.Stat(filepath.Dir(file)); (err == nil) != c.stay {
						t.Fatalf("the directory: %v", err)
					}
				}
				when, err := syncPath(p)
				if err == nil {
					synced = append(synced, p)
				}
				return when, err
			}
			must(t, r.writeBlobs(ctx, map[string][]byte{id: data}))
			if !done {
				t.Fatal("nothing was packed")
			}
			pack := slices.IndexFunc(synced, func(p string) bool { return filepath.Dir(p) == packs && strings.HasSuffix(p, ".pack") })
			if dir := slices.Index(synced, packs); pack < 0 || dir < pack {
				t.Errorf("a pack and then its directory, got %q", synced)
			}
		})
	}
}

// One that went away after it was written again, and is in no pack, stops the change. So does one
// whose sync fails.
func TestARepairedBlobThatIsLostStopsTheChange(t *testing.T) {
	data, id, good := looseOf(t)
	for _, dir := range []bool{false, true} {
		for _, fails := range []bool{false, true} {
			r, _ := newRepo(t, map[string]string{"system.yaml": "version: 1\n", "a": string(data)})
			file := r.looseFile(id)
			plantFile(t, file, good[:len(good)/2])
			at := map[bool]string{false: file, true: filepath.Dir(file)}[dir]
			r.sync = func(p string) (time.Time, error) {
				if p == at && fails {
					return time.Time{}, unix.EIO
				} else if p == at {
					must(t, os.RemoveAll(filepath.Dir(file)))
				}
				return syncPath(p)
			}
			err := r.writeBlobs(ctx, map[string][]byte{id: data})
			if err == nil || errors.Is(err, unix.EIO) != fails || !fails && !strings.Contains(err.Error(), id) {
				t.Errorf("at the directory %v, a failed sync %v: %v", dir, fails, err)
			}
		}
	}
}

// Another git removes a damaged file, since it has the object in a pack: before Reef looks at the
// file once more, or just before Reef removes it.
func TestADamagedFileThatAnotherGitRemoves(t *testing.T) {
	data, id, good := looseOf(t)
	for _, late := range []bool{false, true} {
		r, _, _ := packed(t, data)
		plantFile(t, r.looseFile(id), good[:len(good)/2])
		pruned := false
		prune := func() {
			if pruned {
				return
			}
			pruned = true
			if _, err := r.run(ctx, nil, nil, "prune-packed", "-q"); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(r.looseFile(id)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("git left the file: %v", err)
			}
		}
		if late {
			r.Logf = func(f string, _ ...any) {
				if strings.Contains(f, "written again") {
					prune()
				}
			}
		} else {
			// Git is asked for the other blob once the damaged file has been read.
			r.trace = func(argv, _ []string, _ string) {
				if slices.Contains(argv, "cat-file") {
					prune()
				}
			}
		}
		other := []byte("version: 1\n")
		err := r.writeBlobs(ctx, map[string][]byte{id: data, r.blobID(other): other})
		if err != nil || !pruned {
			t.Errorf("late %v: %v, pruned %v", late, err, pruned)
		}
	}
}

// Somebody puts a whole file in the place of the damaged one after Reef has read that one. It may
// be the only whole copy, so it stays: the same file, not one that was written again.
func TestAWholeFileThatCameMeanwhileIsNotRemoved(t *testing.T) {
	data, id, good := looseOf(t)
	r, _ := newRepo(t, map[string]string{"system.yaml": "version: 1\n", "a": string(data)})
	other := []byte("version: 1\n")
	// The other blob has no file of its own, so git is asked for it once the damaged file has been read.
	otherGit(t, r)
	file := r.looseFile(id)
	plantFile(t, file, good[:len(good)/2])
	var put fs.FileInfo
	r.trace = func(argv, _ []string, _ string) {
		if put == nil && slices.Contains(argv, "cat-file") {
			packs, err := filepath.Glob(filepath.Join(r.dir, "objects/pack/*"))
			must(t, err)
			if len(packs) == 0 {
				t.Fatal("no pack")
			}
			plantFile(t, file+".new", good)
			must(t, os.Rename(file+".new", file))
			put, err = os.Stat(file)
			must(t, err)
		}
	}
	must(t, r.writeBlobs(ctx, map[string][]byte{id: data, r.blobID(other): other}))
	if put == nil {
		t.Fatal("no file was put there")
	}
	if now, err := os.Stat(file); err != nil || !os.SameFile(put, now) {
		t.Errorf("the whole file was removed: %v", err)
	}
}
