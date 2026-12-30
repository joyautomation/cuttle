package gitws

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	// In the walk, and in git once it reads the contents.
	for _, at := range []string{"", "unpack-objects", "update-ref"} {
		r.IngestTimeout = DefaultIngestTimeout
		if at == "" {
			r.IngestTimeout = time.Nanosecond
		} else {
			r.IngestTimeout = 2 * time.Second
			r.trace = func(argv, _ []string, _ string) {
				if slices.Contains(argv, at) {
					if at == "unpack-objects" { // as a git that is killed leaves it
						write(t, filepath.Join(r.dir, "objects", bulkDirs+"bulk-fsync-1"), "ab/cd", "half")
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

func TestOpenRemovesWhatAStoppedWriteLeft(t *testing.T) {
	r, _ := newRepo(t, map[string]string{"system.yaml": "version: 1\n"})
	left := filepath.Join(r.dir, "objects", bulkDirs+"bulk-fsync-1")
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
