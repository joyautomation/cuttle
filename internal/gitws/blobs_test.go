package gitws

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
)

// The tree of a change with every sort of entry. The id was made with one
// git per file, so it says that the tree is byte for byte what that made.
func TestIngestTreeOfAMixedChange(t *testing.T) {
	base := map[string]string{
		"AGENTS.md": "rules\n", ".gitignore": "x\n", "system.yaml": "version: 1\n",
		"units/x/main.st": "x\n", "units/x/run.sh*": "#!/bin/sh\n", "units/x/gone.st": "gone\n",
		"units/x/mode.st": "mode\n", "units/x/dir/kept.st": "kept\n", "units/x/big": "small\n",
	}
	r, main := newRepo(t, base)
	r.MaxFile = 4096
	dir := export(t, r, main)
	for _, p := range []string{"a b.txt", `q"uote.txt`, "-dash", "ünïcode.txt", "#hash", "$(x)", "*", "new\nline", `back\slash`, "bad\xffname"} {
		write(t, dir, "units/x/odd/"+p, "odd "+p+"\n")
	}
	write(t, dir, `"quoted at the top"`, "q\n")
	for i := range 300 {
		write(t, dir, fmt.Sprintf("units/x/d%d/f%03d.st", i%7, i), fmt.Sprintf("file %d\r\n", i%250)) // some the same twice
	}
	write(t, dir, "units/x/empty", "")
	write(t, dir, "units/x/bytes.png", "\x00\x01\xff\n")
	write(t, dir, "units/x/filtered.txt", "a\r\nb\r\n$Id$\n")
	write(t, dir, "units/x/main.st", "changed\n")
	write(t, dir, "units/x/big", string(make([]byte, 5000)))
	write(t, dir, "units/x/copy.st", "kept\n") // bytes that main has
	write(t, dir, "units/x/bad.yaml", "a: [\n")
	write(t, dir, "units/x/good.yaml", "a: 1\n")
	write(t, dir, "units/x/QUESTIONS.md", "why?\n")
	write(t, dir, "AGENTS.md", "new rules\n")
	must(t, os.Chmod(filepath.Join(dir, "units/x/mode.st"), 0o755))
	must(t, os.Chmod(filepath.Join(dir, "units/x/run.sh"), 0o644))
	must(t, os.Remove(filepath.Join(dir, "units/x/gone.st")))
	must(t, os.RemoveAll(filepath.Join(dir, "units/x/dir")))
	write(t, dir, "units/x/dir", "a file where a directory was\n")
	must(t, os.Symlink("/etc/passwd", filepath.Join(dir, "units/x/link")))
	write(t, dir, "units/x/hard", "hard\n")
	must(t, os.Link(filepath.Join(dir, "units/x/hard"), filepath.Join(dir, "units/x/hard2")))

	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("%s %d %d %q", ing.Tree, len(ing.Changed), len(ing.Refused), ing.Questions)
	t.Logf("%s", got)
	for _, p := range ing.Changed {
		b, err := os.ReadFile(filepath.Join(dir, p))
		if err != nil {
			continue // deleted
		}
		must(t, err)
		if in := treeFiles(t, r, ing.Commit)[p]; in != string(b) {
			t.Errorf("%q: %q, want %q", p, in, b)
		}
	}
	if got != golden {
		t.Errorf("got %s", got)
	}
}

const golden = `7df59abeae3683e9a8b14a7d3e803d340864d36b 319 9 "# From units/x/QUESTIONS.md\n\nwhy?\n"`

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestGitMustAgreeOnEveryBlobID(t *testing.T) {
	r, _ := newRepo(t, map[string]string{"system.yaml": "version: 1\n"})
	a, b := r.blobID([]byte("a")), r.blobID([]byte("b"))
	if err := r.writeBlobs(ctx, map[string][]byte{a: []byte("a"), b: []byte("other")}); err == nil {
		t.Error("a content under another's id was taken")
	}
	if left, _ := filepath.Glob(filepath.Join(r.tmp(), "*")); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}

// One git for all the contents, however many there are.
func TestIngestStartsOneGitForTheBlobs(t *testing.T) {
	r, main := newRepo(t, map[string]string{"system.yaml": "version: 1\n"})
	dir := export(t, r, main)
	for i := range 200 {
		write(t, dir, fmt.Sprintf("units/x/f%d.txt", i), fmt.Sprint(i))
	}
	n := 0
	r.trace = func(argv, _ []string, _ string) {
		if slices.Contains(argv, "hash-object") || slices.Contains(argv, "unpack-objects") {
			n++
			if !slices.Contains(argv, "core.fsyncMethod=batch") {
				t.Errorf("not one flush for all: %q", argv)
			}
		}
	}
	if _, err := r.Ingest(ctx, id1, main, dir, nil); err != nil || n != 1 {
		t.Errorf("%d gits wrote blobs: %v", n, err)
	}
}

func TestIngestPastItsTimeIsRefused(t *testing.T) {
	r, main := newRepo(t, map[string]string{"system.yaml": "version: 1\n"})
	dir := export(t, r, main)
	write(t, dir, "units/x/a.txt", "a")
	// In the walk, in git once it reads the contents, and after them.
	for _, at := range []string{"", "unpack-objects", "write-tree"} {
		r.IngestTimeout = DefaultIngestTimeout
		if at == "" {
			r.IngestTimeout = time.Nanosecond
		} else {
			r.IngestTimeout = 2 * time.Second
			r.trace = func(argv, _ []string, _ string) {
				if slices.Contains(argv, at) {
					if at == "unpack-objects" { // as a git that is killed leaves it
						write(t, filepath.Join(r.dir, "objects", bulkDirs+"1"), "ab/cd", "half")
					}
					time.Sleep(3 * time.Second)
				}
			}
		}
		if _, err := r.Ingest(ctx, id1, main, dir, nil); !errors.Is(err, builder.ErrSlowIngest) {
			t.Errorf("at %q: %v", at, err)
		}
		if refs, err := r.line(ctx, "for-each-ref", "refs/heads/req"); err != nil || refs != "" {
			t.Errorf("at %q: a ref was moved: %q %v", at, refs, err)
		}
		if left, _ := filepath.Glob(filepath.Join(r.tmp(), "*")); len(left) != 0 {
			t.Errorf("at %q: left: %v", at, left)
		}
		if left, _ := filepath.Glob(filepath.Join(r.dir, "objects", bulkDirs+"*")); len(left) != 0 {
			t.Errorf("at %q: left: %v", at, left)
		}
	}
	// A stop isn't the change's fault.
	r.trace, r.IngestTimeout = nil, DefaultIngestTimeout
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.Ingest(stopped, id1, main, dir, nil); err == nil || errors.Is(err, builder.ErrSlowIngest) {
		t.Errorf("stopped: %v", err)
	}
	// Nor is a time limit of the caller's own.
	late, done := context.WithDeadline(ctx, time.Now())
	defer done()
	if _, err := r.Ingest(late, id1, main, dir, nil); err == nil || errors.Is(err, builder.ErrSlowIngest) {
		t.Errorf("the caller's deadline: %v", err)
	}
}

// The wait for another writer and the sync before the ref moves aren't the change's time.
func TestIngestsTimeIsOfReadingAndWriting(t *testing.T) {
	r, main := newRepo(t, map[string]string{"system.yaml": "version: 1\n"})
	dir := export(t, r, main)
	write(t, dir, "units/x/a.txt", "a")
	r.IngestTimeout = time.Second
	r.trace = func(argv, _ []string, _ string) {
		if slices.Contains(argv, "rev-list") || slices.Contains(argv, "update-ref") {
			time.Sleep(1500 * time.Millisecond)
		}
	}
	if _, err := r.Ingest(ctx, id1, main, dir, nil); err != nil {
		t.Errorf("a slow sync: %v", err)
	}
	r.trace = nil
	r.mu.Lock()
	go func() { time.Sleep(1500 * time.Millisecond); r.mu.Unlock() }()
	if _, err := r.Ingest(ctx, id2, main, dir, nil); err != nil {
		t.Errorf("another writer: %v", err)
	}
	r.ingestMu.Lock()
	go func() { time.Sleep(1500 * time.Millisecond); r.ingestMu.Unlock() }()
	if _, err := r.Ingest(ctx, id3, main, dir, nil); err != nil {
		t.Errorf("another tree being taken in: %v", err)
	}
}

// damaged is what a power cut or a bad disk can leave of the loose file good.
func damaged(good []byte) map[string][]byte {
	flipped := slices.Clone(good)
	flipped[len(flipped)-20] ^= 0xff
	garbage := make([]byte, len(good))
	rand.NewChaCha8([32]byte{2}).Read(garbage)
	return map[string][]byte{"empty": {}, "half": good[:len(good)/2], "garbage": garbage,
		"a flipped byte": flipped, "more after it": append(slices.Clone(good), 'x')}
}

// looseOf is data, its id and the loose file that git makes of it.
func looseOf(t *testing.T) (data []byte, id string, good []byte) {
	t.Helper()
	noise := make([]byte, 4000)
	rand.NewChaCha8([32]byte{1}).Read(noise)
	data = []byte(fmt.Sprintf("%x\n", noise))
	r, _ := newRepo(t, map[string]string{"system.yaml": "version: 1\n"})
	id = r.blobID(data)
	must(t, r.writeBlob(ctx, data, id))
	good, err := os.ReadFile(r.looseFile(id))
	must(t, err)
	return data, id, good
}

func plantFile(t *testing.T, p string, data []byte) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(p), 0o755))
	os.Remove(p)
	must(t, os.WriteFile(p, data, 0o444))
}

// A damaged file under a content's id is written again, and never believed.
func TestADamagedBlobIsWrittenAgain(t *testing.T) {
	data, id, good := looseOf(t)
	for how, bad := range damaged(good) {
		t.Run(how, func(t *testing.T) {
			r, main := newRepo(t, map[string]string{"system.yaml": "version: 1\n"})
			plantFile(t, r.looseFile(id), bad)
			dir := export(t, r, main)
			write(t, dir, "units/x/a.txt", string(data))
			ing, err := r.Ingest(ctx, id1, main, dir, nil)
			must(t, err)
			if got := treeFiles(t, r, ing.Commit)["units/x/a.txt"]; got != string(data) {
				t.Errorf("%d bytes in the tree", len(got))
			}
			_, err = r.run(ctx, nil, nil, "fsck", "--full", "--strict")
			must(t, err)
		})
	}
}

// One that is damaged again after it was written stops the change.
func TestABlobThatStaysDamagedMovesNoRef(t *testing.T) {
	data, id, good := looseOf(t)
	r, main := newRepo(t, map[string]string{"system.yaml": "version: 1\n"})
	dir := export(t, r, main)
	write(t, dir, "units/x/a.txt", string(data))
	r.trace = func(argv, _ []string, _ string) {
		if slices.Contains(argv, "unpack-objects") {
			plantFile(t, r.looseFile(id), good[:len(good)/2])
		}
	}
	if _, err := r.Ingest(ctx, id1, main, dir, nil); err == nil || !strings.Contains(err.Error(), id) {
		t.Errorf("%v", err)
	}
	if refs, err := r.line(ctx, "for-each-ref", "refs/heads/req"); err != nil || refs != "" {
		t.Errorf("a ref was moved: %q %v", refs, err)
	}
}

// A file that can't be read is not known to be damaged: nothing removes it.
func TestAFileThatCantBeReadStays(t *testing.T) {
	data, id, good := looseOf(t)
	junk := filepath.Join(t.TempDir(), "junk")
	must(t, os.WriteFile(junk, []byte("junk"), 0o644))
	for how, c := range map[string]struct {
		plant func(p string) error
		says  string
	}{
		// Its reads give EIO.
		"a read error": {func(p string) error { return os.Symlink("/proc/self/mem", p) }, "can't be read"},
		"a directory":  {func(p string) error { return os.Mkdir(p, 0o755) }, "can't be read"},
		"no permission": {func(p string) error {
			return os.WriteFile(p, good[:len(good)/2], 0)
		}, "permission denied"},
		// Read and found wrong, but no file of git's.
		"a link to junk": {func(p string) error { return os.Symlink(junk, p) }, "isn't a plain file"},
	} {
		t.Run(how, func(t *testing.T) {
			if how == "no permission" && os.Geteuid() == 0 {
				t.Skip("root reads every file")
			}
			r, main := newRepo(t, map[string]string{"system.yaml": "version: 1\n"})
			p := r.looseFile(id)
			dir := export(t, r, main)
			write(t, dir, "units/x/a.txt", string(data))
			must(t, os.MkdirAll(filepath.Dir(p), 0o755))
			must(t, c.plant(p))
			before, err := os.Lstat(p)
			must(t, err)
			if _, err := r.Ingest(ctx, id1, main, dir, nil); err == nil || !strings.Contains(err.Error(), p) || !strings.Contains(err.Error(), c.says) {
				t.Errorf("%v", err)
			}
			if after, err := os.Lstat(p); err != nil || !os.SameFile(before, after) {
				t.Errorf("not the file that was there: %v", err)
			}
			if refs, err := r.line(ctx, "for-each-ref", "refs/heads/req"); err != nil || refs != "" {
				t.Errorf("a ref was moved: %q %v", refs, err)
			}
		})
	}
}

// failsAfter gives data and then err.
type failsAfter struct {
	data []byte
	err  error
}

func (f *failsAfter) Read(p []byte) (int, error) {
	if len(f.data) == 0 {
		return 0, f.err
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	return n, nil
}

// Wherever the reading fails, the error is the reading's own and no verdict on the file.
func TestAReadErrorIsNoDamage(t *testing.T) {
	data, _, good := looseOf(t)
	failed := errors.New("the disk failed")
	for _, n := range []int{0, 1, 2, len(good) / 2, len(good) - 4, len(good) - 1, len(good)} {
		if same, err := isLooseBlob(&failsAfter{good[:n], failed}, data); same || err != failed {
			t.Errorf("after %d bytes: %v %v", n, same, err)
		}
	}
}

// packed commits data in main and leaves it in a pack only.
func packed(t *testing.T, data []byte) (r *Repo, main, id string) {
	t.Helper()
	r, main = newRepo(t, map[string]string{"system.yaml": "version: 1\n", "a": string(data)})
	_, err := r.run(ctx, nil, nil, "repack", "-a", "-d")
	must(t, err)
	return r, main, r.blobID(data)
}

// A damaged file beside a good copy in a pack is removed, and git writes no other.
func TestADamagedFileBesideAPackIsRemoved(t *testing.T) {
	data, _, _ := looseOf(t)
	r, main, id := packed(t, data)
	dir := export(t, r, main)
	write(t, dir, "b", string(data))
	plantFile(t, r.looseFile(id), []byte("junk"))
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	must(t, err)
	if got := treeFiles(t, r, ing.Commit)["b"]; got != string(data) {
		t.Errorf("%d bytes in the tree", len(got))
	}
	if _, err := os.Lstat(r.looseFile(id)); !os.IsNotExist(err) {
		t.Errorf("still loose: %v", err)
	}
	_, err = r.run(ctx, nil, nil, "fsck", "--full", "--strict")
	must(t, err)
}

// A pack that is damaged refuses the change and names the object.
func TestADamagedPackNamesTheObject(t *testing.T) {
	data, _, _ := looseOf(t)
	for _, off := range []int{3, 1000} {
		t.Run(strconv.Itoa(off), func(t *testing.T) {
			r, main, id := packed(t, data)
			dir := export(t, r, main)
			write(t, dir, "b", string(data))
			idx, err := filepath.Glob(filepath.Join(r.dir, "objects/pack/*.idx"))
			must(t, err)
			out, err := r.run(ctx, nil, nil, "verify-pack", "-v", idx[0])
			must(t, err)
			at := 0
			for _, l := range strings.Split(string(out), "\n") {
				if f := strings.Fields(l); len(f) >= 5 && f[0] == id {
					at, err = strconv.Atoi(f[4])
					must(t, err)
				}
			}
			if at == 0 {
				t.Fatal("not in the pack")
			}
			pack := strings.TrimSuffix(idx[0], ".idx") + ".pack"
			b, err := os.ReadFile(pack)
			must(t, err)
			b[at+off] ^= 0xff
			plantFile(t, pack, b)
			if _, err := r.Ingest(ctx, id1, main, dir, nil); err == nil || !strings.Contains(err.Error(), id) {
				t.Errorf("%v", err)
			}
			if refs, err := r.line(ctx, "for-each-ref", "refs/heads/req"); err != nil || refs != "" {
				t.Errorf("a ref was moved: %q %v", refs, err)
			}
		})
	}
}

// A blob that git has in a pack has no file of its own.
func TestABlobInAPackIsReadBack(t *testing.T) {
	r, main := newRepo(t, map[string]string{"system.yaml": "version: 1\n", "a": "packed\n"})
	_, err := r.run(ctx, nil, nil, "repack", "-a", "-d")
	must(t, err)
	id := r.blobID([]byte("packed\n"))
	if _, err := os.Stat(r.looseFile(id)); !os.IsNotExist(err) {
		t.Fatalf("still loose: %v", err)
	}
	dir := export(t, r, main)
	write(t, dir, "b", "packed\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	must(t, err)
	if got := treeFiles(t, r, ing.Commit)["b"]; got != "packed\n" {
		t.Errorf("%q", got)
	}
	if err := r.writeBlobs(ctx, map[string][]byte{id: []byte("other")}); err == nil {
		t.Error("a pack's object that differs was believed")
	}
}

// What main has too is none of the objects that setRef syncs, so a repaired one is synced at once.
func TestARepairedBlobOfMainIsSynced(t *testing.T) {
	data, id, good := looseOf(t)
	r, main := newRepo(t, map[string]string{"system.yaml": "version: 1\n", "a": string(data)})
	dir := export(t, r, main)
	write(t, dir, "b", string(data))
	plantFile(t, r.looseFile(id), good[:len(good)/2])
	var synced []string
	sync := r.sync
	r.sync = func(p string) (time.Time, error) {
		synced = append(synced, p)
		return sync(p)
	}
	_, err := r.Ingest(ctx, id1, main, dir, nil)
	must(t, err)
	if !slices.Contains(synced, r.looseFile(id)) || !slices.Contains(synced, filepath.Dir(r.looseFile(id))) {
		t.Errorf("synced %q", synced)
	}
}

func TestOpenRemovesWhatAStoppedWriteLeft(t *testing.T) {
	r, _ := newRepo(t, map[string]string{"system.yaml": "version: 1\n"})
	left := filepath.Join(r.dir, "objects", bulkDirs+"1")
	write(t, left, "ab/cd", "half")
	if _, err := Open(ctx, r.dir, r.scratch, t.Logf); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Errorf("still there: %v", err)
	}
}

// Every object is a loose file, of each size that the pack's header writes differently.
func TestWriteBlobsOfAllSizes(t *testing.T) {
	r, _ := newRepo(t, map[string]string{"system.yaml": "version: 1\n"})
	blobs := map[string][]byte{}
	for _, n := range []int{0, 1, 15, 16, 2047, 2048, 262143, 262144, 3 << 20} {
		b := bytes.Repeat([]byte{'x'}, n)
		blobs[r.blobID(b)] = b
	}
	if err := r.writeBlobs(ctx, blobs); err != nil {
		t.Fatal(err)
	}
	for id, b := range blobs {
		if _, err := os.Stat(filepath.Join(r.dir, "objects", id[:2], id[2:])); err != nil {
			t.Errorf("%d bytes: %v", len(b), err)
		}
		if got, err := r.run(ctx, nil, nil, "cat-file", "blob", id); err != nil || !bytes.Equal(got, b) {
			t.Errorf("%d bytes: %d back, %v", len(b), len(got), err)
		}
	}
}
