package gitws

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"golang.org/x/sys/unix"
)

// Each way to move a ref: what the new commit needs is on the disk before,
// with its directories, and nothing is written after that; the ref's own
// directories follow before the call returns. Only what an earlier
// step here was seen to sync, and no git touched since, is left out.
func TestARefMovesOnlyToWhatIsOnTheDisk(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/a/x.st": "1\n2\n3\n4\n5\n", "units/b/y.st": "b\n"})
	t.Cleanup(func() { syncfs = unix.Syncfs })
	syncfs = func(int) error { t.Error("a sync of the whole disk"); return nil }
	var events []string // git's arguments, or "sync <path below the repo>"
	real := r.sync
	r.sync = func(p string) (time.Time, error) {
		rel, _ := filepath.Rel(r.dir, p)
		at, err := real(p)
		if err == nil {
			events = append(events, "sync "+rel)
		}
		return at, err
	}
	r.trace = func(argv, _ []string, _ string) {
		i := slices.Index(argv, "attr.tree="+r.emptyTree)
		for _, d := range []string{"core.fsync=objects,derived-metadata,reference", "core.fsyncMethod=fsync"} {
			if j := slices.Index(argv, d); j < 1 || argv[j-1] != "-c" || j > i {
				t.Errorf("a git call without %s: %q", d, argv)
			}
		}
		events = append(events, "git "+strings.Join(argv[i+1:], " "))
	}
	objects := func(commit, base string) []string {
		t.Helper()
		ids, err := r.run(ctx, nil, nil, "rev-list", "--objects", "--no-object-names", commit, "^"+base)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(ids))
	}
	seen := map[string]time.Time{} // what the steps so far synced, and its file's time then
	check := func(what, ref, base, commit string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		all := events
		moved := slices.IndexFunc(all, func(e string) bool {
			return strings.HasPrefix(e, "git update-ref --no-deref refs/heads/"+ref+" "+commit)
		})
		if moved < 0 {
			t.Fatalf("%s: %s didn't move: %q", what, ref, all)
		}
		before, after := all[:moved], all[moved+1:]
		oids := objects(commit, base)
		if len(oids) < 3 {
			t.Fatalf("%s: only %q is new", what, oids)
		}
		wrote := -1
		for i, e := range before {
			for _, w := range []string{"git hash-object -w", "git write-tree", "git commit-tree", "git merge-tree"} {
				if strings.HasPrefix(e, w) || strings.Contains(e, " unpack-objects ") {
					wrote = i
				}
			}
		}
		synced := before[wrote+1:]
		need := []string{"objects"}
		for _, o := range oids {
			st, err := os.Stat(r.file(o))
			if err != nil {
				t.Fatal(err)
			}
			// One that git was about to write again has a new time, and counts as new.
			if was, ok := seen[o]; ok && was.Equal(st.ModTime()) {
				if slices.Contains(synced, "sync objects/"+o[:2]+"/"+o[2:]) {
					t.Errorf("%s: %s is synced again", what, o)
				}
				continue
			}
			seen[o] = st.ModTime()
			need = append(need, "objects/"+o[:2]+"/"+o[2:])
			file, dir := slices.Index(synced, "sync objects/"+o[:2]+"/"+o[2:]), slices.Index(synced, "sync objects/"+o[:2])
			if file < 0 || dir < file {
				t.Errorf("%s: %s: its file and then its directory should be synced: %q", what, o, synced)
			}
		}
		for _, n := range need {
			if !slices.Contains(synced, "sync "+n) {
				t.Errorf("%s: %s isn't synced before %s moves: %q", what, n, ref, synced)
			}
		}
		for _, e := range synced {
			if o, ok := strings.CutPrefix(e, "sync "); ok && strings.Count(o, "/") == 2 && !slices.Contains(need, o) {
				t.Errorf("%s: %s is synced for nothing", what, o)
			}
		}
		for d := filepath.Dir("refs/heads/" + ref); d != "."; d = filepath.Dir(d) {
			if !slices.Contains(after, "sync "+d) {
				t.Errorf("%s: %s isn't synced after %s moved: %q", what, d, ref, after)
			}
		}
		events = nil
	}
	spec := func(id, onto, commit, tree string) builder.MergeSpec {
		return builder.MergeSpec{ID: id, Onto: onto, Commit: commit, Tree: tree, Record: []byte("record of " + id + "\n"),
			Trailers: [][2]string{{"Cuttle-Approved-By", "admin"}}}
	}

	dir := export(t, r, main)
	write(t, dir, "units/a/x.st", "one\n2\n3\n4\n5\n")
	write(t, dir, "units/new/deep/z.st", "z\n")
	events = nil
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	check("ingest", "req/"+id1, main, ing.Commit, err)

	write(t, dir, "units/a/x.st", "1\n2\n3\n4\nfive\n")
	other, err := r.Ingest(ctx, id2, main, dir, nil)
	check("a second ingest", "req/"+id2, main, other.Commit, err)

	merged, err := r.Merge(ctx, spec(id1, main, ing.Commit, ing.Tree))
	check("merge", "main", main, merged, err)

	rp, err := r.Rebase(ctx, id2, other.Commit, merged)
	if rp.Conflict != "" {
		t.Fatal(rp.Conflict)
	}
	check("rebase", "req/"+id2, merged, rp.Commit, err)

	staged, err := r.Stage(ctx, spec(id2, merged, rp.Commit, rp.Tree))
	check("stage", "cuttle-stage/"+id2, merged, staged, err)
	landed, err := r.Land(ctx, spec(id2, merged, rp.Commit, rp.Tree), staged)
	check("land", "main", merged, landed, err)

	rv, err := r.Revert(ctx, id3, []string{landed}, landed)
	if rv.Conflict != "" {
		t.Fatal(rv.Conflict)
	}
	check("revert", "req/"+id3, landed, rv.Commit, err)

	rec, err := r.Record(ctx, spec(id3, landed, "", ""))
	check("record", "main", landed, rec, err)
}

// Git itself does what the setting says, whatever the repo's config has: it
// counts its syncs.
func TestGitSyncsWhatItWrites(t *testing.T) {
	r, main := newRepo(t, map[string]string{"a": "a\n"})
	cfg, err := os.OpenFile(filepath.Join(r.dir, "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	cfg.WriteString("[core]\n\tfsync = none\n\tfsyncMethod = writeout-only\n")
	cfg.Close()
	log := filepath.Join(t.TempDir(), "trace")
	script := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nGIT_TRACE2_EVENT='"+log+"' exec '"+r.git+"' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.git = script
	synced := func(what string, atLeast int, f func() error) {
		t.Helper()
		os.Remove(log)
		if err := f(); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(log)
		n := 0
		for _, l := range strings.Split(string(b), "\n") {
			// A counter, and before git 2.41 or so a data event.
			if strings.Contains(l, `"category":"fsync","name":"hardware-flush"`) || strings.Contains(l, `"category":"fsync","key":"fsync/hardware-flush"`) {
				n++
			}
		}
		if n < atLeast {
			t.Errorf("%s: %d git calls synced, want %d:\n%s", what, n, atLeast, b)
		}
	}
	var tree, c string
	oid := r.blobID([]byte("b\n"))
	synced("a blob", 1, func() error { return r.writeBlob(ctx, []byte("b\n"), oid) })
	synced("a tree", 1, func() (err error) {
		tree, err = r.writeTree(ctx, main, map[string]entry{"d/b": {mode: modeFile, oid: oid}})
		return err
	})
	synced("a commit", 1, func() (err error) { c, err = r.commitTree(ctx, tree, main, "x\n"); return err })
	synced("a ref", 1, func() error { return r.setRef(ctx, "main", c, main, main) })
}

// What a power cut left empty is never put on a ref. Git takes such a file for
// the object, so it doesn't write it again.
func TestAnEmptyObjectStopsTheRef(t *testing.T) {
	r, main := newRepo(t, map[string]string{"a": "a\n"})
	oid := r.blobID([]byte("new\n"))
	if err := r.writeBlob(ctx, []byte("new\n"), oid); err != nil {
		t.Fatal(err)
	}
	p := r.looseFile(oid)
	os.Chmod(p, 0o600)
	if err := os.Truncate(p, 0); err != nil {
		t.Fatal(err)
	}
	tree, err := r.writeTree(ctx, main, map[string]entry{"b": {mode: modeFile, oid: oid}})
	must(t, err)
	c, err := r.commitTree(ctx, tree, main, "x\n")
	must(t, err)
	if err := r.setRef(ctx, "req/"+id1, c, main, ""); err == nil || !strings.Contains(err.Error(), "is empty") {
		t.Errorf("setRef: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "refs/heads/req", id1)); err == nil {
		t.Error("the ref moved")
	}
}

// A sync that fails before the ref moves stops it. One that fails after
// is reported, and the change counts as made.
func TestASyncThatFails(t *testing.T) {
	r, main := newRepo(t, map[string]string{"a": "a\n"})
	dir := export(t, r, main)
	write(t, dir, "b", "b\n")
	bad := errors.New("bad disk")
	var said []string
	r.Logf = func(f string, a ...any) { said = append(said, f) }
	for _, fails := range []string{"/objects", "/refs/heads"} {
		r.sync = func(p string) (time.Time, error) {
			if p == r.dir+fails {
				return time.Time{}, bad
			}
			return syncPath(p)
		}
		ing, err := r.Ingest(ctx, id1, main, dir, nil)
		_, gone := os.Stat(filepath.Join(r.dir, "refs/heads/req", id1))
		if fails == "/objects" && (!errors.Is(err, bad) || gone == nil || len(said) > 0) {
			t.Errorf("%s: %v, ref %v, said %q", fails, err, gone, said)
		}
		if fails == "/refs/heads" && (err != nil || ing.Commit == "" || gone != nil || len(said) != 1) {
			t.Errorf("%s: %v, ref %v, said %q", fails, err, gone, said)
		}
	}
	// Only a ref that isn't where it should be is a main that moved.
	r.sync = func(p string) (time.Time, error) { return time.Time{}, bad }
	if _, err := r.Record(ctx, builder.MergeSpec{ID: id2, Onto: main, Record: []byte("r\n")}); !errors.Is(err, bad) || errors.Is(err, ErrMoved) {
		t.Errorf("a merge on a bad disk: %v", err)
	}
	r.sync = syncPath
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.setRef(ctx, "main", ing.Commit, main, ing.Commit); !errors.Is(err, ErrMoved) {
		t.Errorf("a compare and swap that fails: %v", err)
	}
}

// syncPath does ask the disk: a device that can't be synced is an error.
func TestSyncPathSyncs(t *testing.T) {
	if _, err := syncPath("/dev/null"); !errors.Is(err, unix.EINVAL) {
		t.Errorf("/dev/null: %v", err)
	}
	for _, p := range []string{t.TempDir(), "durable_test.go"} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if at, err := syncPath(p); err != nil || !at.Equal(st.ModTime()) {
			t.Errorf("%s: %v, %v, want its time %v", p, err, at, st.ModTime())
		}
	}
}

// Objects in a pack have no file of their own, and aren't missed.
func TestPackedObjectsNeedNoFile(t *testing.T) {
	r, main := newRepo(t, map[string]string{"a": "a\n"})
	if _, err := r.run(ctx, nil, nil, "repack", "-a", "-d", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := r.setRef(ctx, "again", main, "", ""); err != nil {
		t.Error(err)
	}
}

// Open syncs what an older Cuttle may have left. A disk that reports an error,
// which can be an old one of any program, is no reason not to start.
func TestOpenSyncsTheDisk(t *testing.T) {
	r, main := newRepo(t, map[string]string{"a": "a\n"})
	t.Cleanup(func() { syncfs = unix.Syncfs })
	for _, bad := range []error{nil, errors.New("bad disk")} {
		var said []string
		calls := 0
		syncfs = func(int) error {
			if calls++; len(said) != 1 || !strings.Contains(said[0], "syncing the disk of "+r.dir) {
				t.Errorf("said before the sync: %q", said)
			}
			return bad
		}
		o, err := Open(ctx, r.dir, t.TempDir(), sayTo(&said))
		if err != nil || calls != 1 {
			t.Fatalf("%v: %v after %d calls", bad, err, calls)
		}
		if h, err := o.Head(ctx); err != nil || h != main {
			t.Errorf("%v: head %s, %v", bad, h, err)
		}
		if bad == nil && len(said) != 1 || bad != nil && (len(said) != 2 || !strings.Contains(said[1], "bad disk")) {
			t.Errorf("%v: said %q", bad, said)
		}
	}
	if err := Sync(filepath.Join(r.dir, "nothing")); err == nil {
		t.Error("synced a directory that isn't there")
	}
}

func sayTo(said *[]string) func(string, ...any) {
	return func(f string, a ...any) { *said = append(*said, fmt.Sprintf(f, a...)) }
}

func (r *Repo) file(oid string) string { return filepath.Join(r.dir, "objects", oid[:2], oid[2:]) }

// empty makes an object's file what a power cut can leave.
func empty(t *testing.T, r *Repo, oid string) {
	t.Helper()
	p := r.file(oid)
	if err := errors.Join(os.Chmod(p, 0o600), os.Truncate(p, 0)); err != nil {
		t.Fatal(err)
	}
}

// A change whose blob, trees and commit a power cut left empty: the next
// start removes them, and the same change, to the byte, goes through.
func TestOpenRemovesEmptyObjects(t *testing.T) {
	r, main := newRepo(t, map[string]string{"a": "a\n"})
	now := func() time.Time { return time.Unix(1700000000, 0) }
	r.Now = now
	dir := export(t, r, main)
	write(t, dir, "d/b", "new\n")
	first, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := r.run(ctx, nil, nil, "rev-list", "--objects", "--no-object-names", first.Commit, "^"+main)
	if err != nil {
		t.Fatal(err)
	}
	lost := strings.Fields(string(ids))
	if len(lost) != 4 {
		t.Fatalf("%q is new, want a commit, two trees and a blob", lost)
	}
	if err := os.Remove(filepath.Join(r.dir, "refs/heads/req", id1)); err != nil {
		t.Fatal(err)
	}
	for _, o := range lost {
		empty(t, r, o)
	}
	if _, err := r.Ingest(ctx, id1, main, dir, nil); err == nil {
		t.Fatal("the empty objects were no obstacle")
	}
	// Ingest wrote the blob again, as it does a damaged one. Empty it once more for Open.
	empty(t, r, r.blobID([]byte("new\n")))
	// Not objects: git's temporary file, names that are no id, and a directory.
	fan := filepath.Join(r.dir, "objects", lost[0][:2])
	other := filepath.Join(r.dir, "objects", "info")
	keep := []string{filepath.Join(fan, "tmp_obj_AbCdEf"), filepath.Join(fan, strings.Repeat("a", 37)), filepath.Join(fan, strings.Repeat("a", 62)),
		filepath.Join(fan, strings.Repeat("g", 38)), filepath.Join(other, strings.Repeat("a", 38)), filepath.Join(fan, strings.Repeat("b", 38), "x"),
		filepath.Join(r.dir, "objects", "abc", strings.Repeat("a", 37))}
	for _, p := range keep {
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	link, fifo := filepath.Join(fan, strings.Repeat("c", 38)), filepath.Join(fan, strings.Repeat("d", 38))
	if err := errors.Join(os.Symlink(keep[0], link), unix.Mkfifo(fifo, 0o600)); err != nil {
		t.Fatal(err)
	}
	var said []string
	o, err := Open(ctx, r.dir, t.TempDir(), sayTo(&said))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range lost {
		if _, err := os.Lstat(r.file(id)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there: %v", id, err)
		}
		if n := strings.Count(strings.Join(said, "\n"), "removed "+r.file(id)+","); n != 1 {
			t.Errorf("%s is said %d times: %q", id, n, said)
		}
	}
	for _, p := range append(keep, link, fifo, r.file(main)) {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("it took more: %v", err)
		}
	}
	if len(said) != len(lost)+1 { // and the sync
		t.Errorf("said %q", said)
	}
	o.Now = now
	if again, err := o.Ingest(ctx, id1, main, dir, nil); err != nil || again.Commit != first.Commit {
		t.Errorf("the same change: %+v, %v", again, err)
	}
}

// One that can't be removed is said, and the start goes on.
func TestOpenGoesOnWhenAnEmptyObjectStays(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root removes anything")
	}
	r, _ := newRepo(t, map[string]string{"a": "a\n"})
	oid := r.blobID([]byte("new\n"))
	if err := r.writeBlob(ctx, []byte("new\n"), oid); err != nil {
		t.Fatal(err)
	}
	empty(t, r, oid)
	fan := filepath.Dir(r.file(oid))
	os.Chmod(fan, 0o500)
	defer os.Chmod(fan, 0o700)
	var said []string
	if _, err := Open(ctx, r.dir, t.TempDir(), sayTo(&said)); err != nil {
		t.Fatal(err)
	}
	if all := strings.Join(said, "\n"); len(said) != 2 || !strings.Contains(all, r.file(oid)+" is empty") || !strings.Contains(all, "permission denied") {
		t.Errorf("said %q", said)
	}
}

// A repo with no main yet has nothing that could need them. A start that is
// told to stop while git looks at main takes nothing.
func TestOpenRemovesEmptyObjectsWithoutMain(t *testing.T) {
	r, _ := newRepo(t, map[string]string{"a": "a\n"})
	oid := r.blobID([]byte("new\n"))
	if err := r.writeBlob(ctx, []byte("new\n"), oid); err != nil {
		t.Fatal(err)
	}
	empty(t, r, oid)
	stopped, stop := context.WithCancel(ctx)
	r.trace = func(argv, _ []string, _ string) {
		if slices.Contains(argv, "rev-list") {
			stop()
		}
	}
	if err := r.dropEmpty(stopped); !errors.Is(err, context.Canceled) {
		t.Errorf("told to stop: %v", err)
	}
	if _, err := os.Stat(r.file(oid)); err != nil {
		t.Error(err)
	}
	if err := os.Remove(filepath.Join(r.dir, "refs/heads/main")); err != nil {
		t.Fatal(err)
	}
	var said []string
	if _, err := Open(ctx, r.dir, t.TempDir(), sayTo(&said)); err != nil || len(said) != 2 || !strings.Contains(said[0], "removed "+r.file(oid)) {
		t.Errorf("%v, said %q", err, said)
	}
}

// When main itself needs an empty object, nothing is removed: each start says
// the same. Without main's commit there is no start.
func TestOpenLeavesADamagedMain(t *testing.T) {
	for _, what := range []string{"main", "main^{tree}", "main:d", "main:d/b"} {
		r, main := newRepo(t, map[string]string{"d/b": "b\n"})
		oid, err := r.line(ctx, "rev-parse", "--verify", "refs/heads/"+what)
		if err != nil {
			t.Fatal(err)
		}
		loose := r.blobID([]byte("new\n"))
		if err := r.writeBlob(ctx, []byte("new\n"), loose); err != nil {
			t.Fatal(err)
		}
		empty(t, r, loose)
		empty(t, r, oid)
		for range 2 {
			var said []string
			_, err := Open(ctx, r.dir, t.TempDir(), sayTo(&said))
			if what == "main" {
				if err == nil || !strings.Contains(err.Error(), "main is on commit "+main+", whose file is empty") || len(said) > 0 {
					t.Errorf("%s: %v, said %q", what, err, said)
				}
			} else if err != nil || len(said) != 2 || !strings.Contains(said[0], "main's commit "+main+" needs an object") || !strings.Contains(said[0], oid) {
				t.Errorf("%s: %v, said %q", what, err, said)
			}
			for _, id := range []string{oid, loose} {
				if _, err := os.Stat(r.file(id)); err != nil {
					t.Errorf("%s: %v", what, err)
				}
			}
		}
	}
}

// handCommit is a commit with one more file that no setRef has seen.
func handCommit(t *testing.T, r *Repo, parent, file string) (commit, tree, blob string) {
	t.Helper()
	blob = r.blobID([]byte(file + "\n"))
	err := r.writeBlob(ctx, []byte(file+"\n"), blob)
	if err == nil {
		tree, err = r.writeTree(ctx, parent, map[string]entry{file: {mode: modeFile, oid: blob}})
	}
	if err == nil {
		commit, err = r.commitTree(ctx, tree, parent, file+"\n")
	}
	if err != nil {
		t.Fatal(err)
	}
	return commit, tree, blob
}

func handRef(t *testing.T, r *Repo, name, commit string) {
	t.Helper()
	if _, err := r.run(ctx, nil, nil, "update-ref", "refs/heads/"+name, commit); err != nil {
		t.Fatal(err)
	}
}

func mergeSpec(onto, commit, tree string) builder.MergeSpec {
	return builder.MergeSpec{ID: id1, Onto: onto, Commit: commit, Tree: tree, Record: []byte("r\n"),
		Trailers: [][2]string{{"Cuttle-Approved-By", "admin"}}}
}

// What a request's commit has is left out of a merge only when it is known to
// be on the disk because this process put it there: a ref that names it is not enough.
func TestOnlyADurableCommitIsLeftOut(t *testing.T) {
	t.Cleanup(func() { syncfs = unix.Syncfs })
	open := func(r *Repo) *Repo {
		o, err := Open(ctx, r.dir, t.TempDir(), t.Logf)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	for _, c := range []struct {
		what      string
		reopen    func(r *Repo, move func()) *Repo // move puts the request's ref there
		req, base bool                             // whether the merge syncs the request's blob, and main's
	}{
		{"named before a start that synced", func(r *Repo, move func()) *Repo { move(); return open(r) }, true, false},
		{"named before a start whose sync failed", func(r *Repo, move func()) *Repo {
			move()
			syncfs = func(int) error { return errors.New("bad disk") }
			return open(r)
		}, true, true},
		{"named while the start synced", func(r *Repo, move func()) *Repo {
			syncfs = func(int) error { move(); return nil }
			return open(r)
		}, true, false},
		{"moved by hand since", func(r *Repo, move func()) *Repo { r = open(r); move(); return r }, true, false},
		{"no ref at all", func(r *Repo, move func()) *Repo { return open(r) }, true, false},
	} {
		syncfs = unix.Syncfs
		r, main := newRepo(t, map[string]string{"a": "a\n"})
		commit, tree, blob := handCommit(t, r, main, "b")
		r = c.reopen(r, func() { handRef(t, r, "req/"+id1, commit) })
		syncfs = func(int) error { t.Errorf("%s: a sync of the whole disk", c.what); return nil }
		var synced []string
		r.sync = func(p string) (time.Time, error) { synced = append(synced, p); return syncPath(p) }
		merged, err := r.Merge(ctx, mergeSpec(main, commit, tree))
		if err != nil {
			t.Errorf("%s: %v", c.what, err)
			continue
		}
		old := r.file(r.blobID([]byte("a\n")))
		if got := slices.Contains(synced, r.file(blob)); got != c.req {
			t.Errorf("%s: the request's blob is synced: %v, want %v", c.what, got, c.req)
		}
		if got := slices.Contains(synced, old); got != c.base {
			t.Errorf("%s: main's blob is synced: %v, want %v", c.what, got, c.base)
		}
		if !slices.Contains(synced, r.file(merged)) {
			t.Errorf("%s: the new commit isn't synced", c.what)
		}
		// From then on all of main is known to be there, and what it was before.
		other, _, _ := handCommit(t, r, main, "c")
		synced = nil
		if err := r.setRef(ctx, "req/"+id2, other, main, ""); err != nil || slices.Contains(synced, old) || !slices.Contains(synced, r.file(other)) {
			t.Errorf("%s: another request on the main before: %v, synced %q", c.what, err, synced)
		}
		synced = nil
		if _, err := r.Record(ctx, mergeSpec(merged, "", "")); err != nil || slices.Contains(synced, old) || slices.Contains(synced, r.file(blob)) || len(synced) == 0 {
			t.Errorf("%s: the change after it: %v, synced %q", c.what, err, synced)
		}
	}
}

// A main that somebody else moved while Cuttle runs: the whole disk is synced
// before a change goes on it, or each file when that fails, or failed before.
func TestAMainMovedByHandIsSyncedFirst(t *testing.T) {
	t.Cleanup(func() { syncfs = unix.Syncfs })
	bad := errors.New("bad disk")
	for _, c := range []struct {
		what        string
		start, then error
		calls       int
		each        bool // each file is synced
	}{
		{"a good disk", nil, nil, 1, false},
		{"a sync that fails", nil, bad, 1, true},
		{"a start whose sync failed", bad, nil, 0, true},
	} {
		syncfs = unix.Syncfs
		r, main := newRepo(t, map[string]string{"a": "a\n"})
		syncfs = func(int) error { return c.start }
		r, err := Open(ctx, r.dir, t.TempDir(), t.Logf)
		if err != nil {
			t.Fatal(err)
		}
		hand, _, blob := handCommit(t, r, main, "b")
		handRef(t, r, "main", hand)
		calls := 0
		var synced []string
		r.sync = func(p string) (time.Time, error) { synced = append(synced, p); return syncPath(p) }
		syncfs = func(int) error {
			if calls++; len(synced) > 0 {
				t.Errorf("%s: the whole disk is synced after %q", c.what, synced)
			}
			return c.then
		}
		for i := range 2 {
			synced = nil
			rec, err := r.Record(ctx, builder.MergeSpec{ID: id1, Onto: hand, Record: []byte(fmt.Sprint(i))})
			if err != nil {
				t.Fatalf("%s: %v", c.what, err)
			}
			for _, o := range []string{hand, blob, main} {
				if got, want := slices.Contains(synced, r.file(o)), c.each && i == 0; got != want {
					t.Errorf("%s: change %d: %s is synced: %v, want %v", c.what, i, o, got, want)
				}
			}
			hand = rec
		}
		if calls != c.calls {
			t.Errorf("%s: %d syncs of the whole disk, want %d", c.what, calls, c.calls)
		}
	}
}

// What is left out must still be there and whole.
func TestWhatIsLeftOutIsLookedAt(t *testing.T) {
	for _, c := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
		gone, land := c[0], c[1]
		r, main := newRepo(t, map[string]string{"a": "a\n"})
		commit, tree, blob := handCommit(t, r, main, "d/b")
		if err := r.setRef(ctx, "req/"+id1, commit, main, ""); err != nil {
			t.Fatal(err)
		}
		now := func() time.Time { return time.Unix(1700000000, 0) }
		r.Now = now
		staged, err := r.Stage(ctx, mergeSpec(main, commit, tree))
		if err != nil {
			t.Fatal(err)
		}
		if r.synced[blob].IsZero() || r.synced[staged].IsZero() {
			t.Fatal("the request's commit and the staged one aren't left out")
		}
		if gone {
			err = os.Remove(r.file(blob))
		} else {
			empty(t, r, blob)
		}
		if err != nil {
			t.Fatal(err)
		}
		if land {
			_, err = r.Land(ctx, mergeSpec(main, commit, tree), staged)
		} else {
			_, err = r.Merge(ctx, mergeSpec(main, commit, tree))
		}
		if h, _ := r.Head(ctx); err == nil || h != main || !gone && !strings.Contains(err.Error(), r.file(blob)+" is empty") {
			t.Errorf("gone %v, land %v: %v, main moved: %v", gone, land, err, h != main)
		}
	}
}

// A stop is seen between any two syncs, and no ref moves after it.
func TestAStopEndsTheSyncs(t *testing.T) {
	r, main := newRepo(t, map[string]string{"a": "a\n"})
	total := 0
	for at := 1; ; at++ {
		stopped, stop := context.WithCancel(ctx)
		n := 0
		r.sync = func(p string) (time.Time, error) {
			if n++; n == at {
				stop()
			}
			return syncPath(p)
		}
		_, err := r.Record(stopped, builder.MergeSpec{ID: id1, Onto: main, Record: []byte("r\n")})
		stop()
		if h, _ := r.Head(ctx); h != main {
			total = at - 1 // the stop came after the ref moved
			break
		}
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrMoved) || !strings.Contains(err.Error(), "no ref was moved") || n != at {
			t.Fatalf("stopped at sync %d: %d syncs, %v", at, n, err)
		}
	}
	if total < 5 { // a commit, three trees, a blob, and their directories
		t.Errorf("only %d syncs before the ref moved", total)
	}
}

// A request that began on a main of before the start costs no more than one on
// the main of now, whatever the start's sync said.
func TestAnOlderMainIsDurableToo(t *testing.T) {
	t.Cleanup(func() { syncfs = unix.Syncfs })
	r, m0 := newRepo(t, map[string]string{"a": "a\n"})
	seed(t, r, m0, map[string]string{"b": "b\n"}, nil)
	r, err := Open(ctx, r.dir, t.TempDir(), t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	syncfs = func(int) error { t.Error("a sync of the whole disk"); return nil }
	commit, _, blob := handCommit(t, r, m0, "c")
	var synced []string
	r.sync = func(p string) (time.Time, error) { synced = append(synced, p); return syncPath(p) }
	if err := r.setRef(ctx, "req/"+id1, commit, m0, ""); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(synced, r.file(blob)) || slices.Contains(synced, r.file(m0)) || slices.Contains(synced, r.file(r.blobID([]byte("a\n")))) {
		t.Errorf("synced %q", synced)
	}
}

// A file that only main's history needs was lost: changes go on, also when
// every object is synced first. So they do beside an empty one that stays.
func TestOldDamageStopsNoChange(t *testing.T) {
	t.Cleanup(func() { syncfs = unix.Syncfs })
	for _, bad := range []error{nil, errors.New("bad disk")} {
		for _, left := range []bool{false, true} {
			syncfs = unix.Syncfs
			r, m0 := newRepo(t, map[string]string{"a": "old\n"})
			m1 := seed(t, r, m0, map[string]string{"a": "new\n"}, nil)
			m2 := seed(t, r, m1, map[string]string{"b": "b\n"}, nil)
			lost := r.blobID([]byte("old\n"))
			if !left {
				empty(t, r, lost)
			}
			syncfs = func(int) error { return bad }
			r, err := Open(ctx, r.dir, t.TempDir(), t.Logf)
			if err != nil {
				t.Fatal(err)
			}
			if left {
				empty(t, r, lost)
			}
			for i, onto := range []string{m2, m1} {
				c, _, _ := handCommit(t, r, onto, "c")
				if err := r.setRef(ctx, fmt.Sprint("req/", i), c, onto, ""); err != nil {
					t.Errorf("start %v, left %v, change %d: %v", bad, left, i, err)
				}
			}
		}
	}
}

// All of the repo is synced for a main moved by hand: a file before its
// directory, that before the ones above, packs too. An error stops the ref, and so does a stop.
func TestEachFileIsSyncedInOrder(t *testing.T) {
	t.Cleanup(func() { syncfs = unix.Syncfs })
	bad := errors.New("bad disk")
	syncfs = func(int) error { return bad }
	r, main := newRepo(t, map[string]string{"a": "a\n"})
	hand, _, blob := handCommit(t, r, main, "b")
	handRef(t, r, "main", hand)
	pack := filepath.Join(r.dir, "objects", "pack")
	if err := os.WriteFile(filepath.Join(pack, "pack-x.keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.syncFailed = true
	want := []string{r.file(blob), filepath.Dir(r.file(blob)), filepath.Join(pack, "pack-x.keep"), pack, filepath.Join(r.dir, "objects")}
	change := func(ctx context.Context) error {
		_, err := r.Record(ctx, builder.MergeSpec{ID: id1, Onto: hand, Record: []byte("r\n")})
		return err
	}
	for i, p := range want {
		r.sync = func(q string) (time.Time, error) {
			if q == p {
				return time.Time{}, bad
			}
			return syncPath(q)
		}
		if err := change(ctx); !errors.Is(err, bad) || r.durable[hand] {
			t.Errorf("%s can't be synced: %v, durable %v", p, err, r.durable[hand])
		}
		stopped, stop := context.WithCancel(ctx)
		after := 0
		r.sync = func(q string) (time.Time, error) {
			if stopped.Err() != nil {
				after++
			}
			if q == p {
				stop()
			}
			return syncPath(q)
		}
		err := change(stopped)
		stop()
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrMoved) || !strings.Contains(err.Error(), "no ref was moved") || after > 0 {
			t.Errorf("a stop at %s: %v, %d syncs after it", want[i], err, after)
		}
	}
	if h, _ := r.Head(ctx); h != hand {
		t.Error("main moved")
	}
	r.sync = func(p string) (time.Time, error) {
		if p == want[2] {
			return time.Time{}, os.ErrNotExist // as git's temporary files do
		}
		return syncPath(p)
	}
	if err := r.syncEach(ctx); err != nil {
		t.Errorf("a file that went away: %v", err)
	}
	delete(r.durable, hand) // the last stop came when all was synced
	var synced []string
	r.sync = func(p string) (time.Time, error) { synced = append(synced, p); return syncPath(p) }
	if err := change(ctx); err != nil {
		t.Fatal(err)
	}
	for _, o := range [][2]int{{0, 1}, {1, 4}, {2, 3}, {3, 4}} {
		if a, b := slices.Index(synced, want[o[0]]), slices.Index(synced, want[o[1]]); a < 0 || b < a {
			t.Errorf("%s should be synced before %s: %q", want[o[0]], want[o[1]], synced)
		}
	}
}

// A base that main doesn't come after, or that got its ref while the start
// synced, has the whole disk synced once.
func TestABaseThatNothingVouchesFor(t *testing.T) {
	t.Cleanup(func() { syncfs = unix.Syncfs })
	for _, during := range []bool{false, true} {
		syncfs = unix.Syncfs
		r, main := newRepo(t, map[string]string{"a": "a\n"})
		hand, _, _ := handCommit(t, r, main, "b")
		if during {
			syncfs = func(int) error { handRef(t, r, "main", hand); return nil }
		}
		r, err := Open(ctx, r.dir, t.TempDir(), t.Logf)
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		syncfs = func(int) error { calls++; return nil }
		for i := range 2 {
			c, _, _ := handCommit(t, r, hand, fmt.Sprint(i))
			if err := r.setRef(ctx, fmt.Sprint("req/", i), c, hand, ""); err != nil || calls != 1 {
				t.Errorf("during %v, change %d: %v, %d syncs of the whole disk", during, i, err, calls)
			}
		}
	}
}

// A round on top of one from before the start: the merge syncs what the first
// one has, though this process synced the second.
func TestARoundOfBeforeTheStartIsSynced(t *testing.T) {
	r, main := newRepo(t, map[string]string{"a": "a\n"})
	first, _, old := handCommit(t, r, main, "b")
	handRef(t, r, "req/"+id1, first)
	r, err := Open(ctx, r.dir, t.TempDir(), t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	second, tree, blob := handCommit(t, r, first, "c")
	if err := r.setRef(ctx, "req/"+id1, second, first, ""); err != nil {
		t.Fatal(err)
	}
	var synced []string
	r.sync = func(p string) (time.Time, error) { synced = append(synced, p); return syncPath(p) }
	if _, err := r.Merge(ctx, mergeSpec(main, second, tree)); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(synced, r.file(old)) || slices.Contains(synced, r.file(blob)) {
		t.Errorf("synced %q, want %s and not %s", synced, r.file(old), r.file(blob))
	}
}

// What a stopped or failed step synced doesn't count: its directories weren't.
func TestAFailedStepSavesNoSync(t *testing.T) {
	r, main := newRepo(t, map[string]string{"a": "a\n"})
	c, _, blob := handCommit(t, r, main, "b")
	bad := errors.New("bad disk")
	r.sync = func(p string) (time.Time, error) {
		if p == filepath.Dir(r.file(blob)) {
			return time.Time{}, bad
		}
		return syncPath(p)
	}
	if err := r.setRef(ctx, "req/"+id1, c, main, ""); !errors.Is(err, bad) {
		t.Fatal(err)
	}
	again := false
	r.sync = func(p string) (time.Time, error) { again = again || p == r.file(blob); return syncPath(p) }
	if err := r.setRef(ctx, "req/"+id1, c, main, ""); err != nil || !again {
		t.Errorf("%v, synced again: %v", err, again)
	}
}

// A file below objects that nobody can read stops no change.
func TestAnUnreadableFileStopsNoChange(t *testing.T) {
	r, _ := newRepo(t, map[string]string{"a": "a\n"})
	stray := filepath.Join(r.dir, "objects", "pack", "stray")
	if err := os.WriteFile(stray, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.sync = func(p string) (time.Time, error) {
		if p == stray {
			return time.Time{}, &os.PathError{Op: "open", Path: p, Err: os.ErrPermission}
		}
		return syncPath(p)
	}
	var said []string
	r.Logf = sayTo(&said)
	if err := r.syncEach(ctx); err != nil || len(said) != 1 || !strings.Contains(said[0], stray) {
		t.Errorf("%v, said %q", err, said)
	}
}

// An object that was synced, pruned by somebody and written again is a new
// file: it is synced again, and then its directory, once. So is one that was
// replaced right after its sync, before the step was over.
func TestAnObjectWrittenAgainIsSyncedAgain(t *testing.T) {
	for _, during := range []bool{false, true} {
		r, main := newRepo(t, map[string]string{"a": "a\n"})
		commit, _, blob := handCommit(t, r, main, "b")
		file := r.file(blob)
		again := func() {
			was, err := os.Stat(file)
			if err == nil {
				err = os.Remove(file)
			}
			if err == nil {
				err = r.writeBlob(ctx, []byte("b\n"), blob)
			}
			is, err2 := os.Stat(file)
			if err := errors.Join(err, err2); err != nil {
				t.Fatal(err)
			}
			if is.ModTime().Equal(was.ModTime()) { // a disk with coarse times
				if err := os.Chtimes(file, time.Time{}, was.ModTime().Add(time.Second)); err != nil {
					t.Fatal(err)
				}
			}
		}
		r.sync = func(p string) (time.Time, error) {
			at, err := syncPath(p)
			if during && p == file {
				again()
			}
			return at, err
		}
		if err := r.setRef(ctx, "req/"+id1, commit, main, ""); err != nil {
			t.Fatal(err)
		}
		if !during {
			again()
		}
		for i, want := range []bool{true, false} {
			var synced []string
			r.sync = func(p string) (time.Time, error) { synced = append(synced, p); return syncPath(p) }
			if err := r.setRef(ctx, fmt.Sprint("req/x", i), commit, main, ""); err != nil {
				t.Fatal(err)
			}
			f, d := slices.Index(synced, file), slices.Index(synced, filepath.Dir(file))
			if want && (f < 0 || d < f) || !want && f >= 0 {
				t.Errorf("during %v, ref %d: the file and then its directory are synced: want %v, got %q", during, i, want, synced)
			}
		}
	}
}
