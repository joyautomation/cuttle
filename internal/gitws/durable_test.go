package gitws

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
	"golang.org/x/sys/unix"
)

// Each way to move a ref: what the new commit needs is on the disk before,
// with its directories, and nothing is written after that; the ref's own
// directories follow before the call returns.
func TestARefMovesOnlyToWhatIsOnTheDisk(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/a/x.st": "1\n2\n3\n4\n5\n", "units/b/y.st": "b\n"})
	var events []string // git's arguments, or "sync <path below the repo>"
	real := r.sync
	r.sync = func(p string) error {
		rel, _ := filepath.Rel(r.dir, p)
		err := real(p)
		if err == nil {
			events = append(events, "sync "+rel)
		}
		return err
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
		ids, err := r.run(ctx, nil, nil, "rev-list", "--objects", "--no-object-names", commit, "^"+base)
		if err != nil {
			t.Fatal(err)
		}
		oids := strings.Fields(string(ids))
		if len(oids) < 3 {
			t.Fatalf("%s: only %q is new", what, oids)
		}
		wrote := -1
		for i, e := range before {
			for _, w := range []string{"git hash-object -w", "git write-tree", "git commit-tree", "git merge-tree"} {
				if strings.HasPrefix(e, w) {
					wrote = i
				}
			}
		}
		synced := before[wrote+1:]
		need := []string{"objects"}
		for _, o := range oids {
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

	rv, err := r.Revert(ctx, id3, landed, landed)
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
			if strings.Contains(l, `"event":"counter"`) && strings.Contains(l, `"category":"fsync","name":"hardware-flush"`) {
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
	p := filepath.Join(r.dir, "objects", oid[:2], oid[2:])
	os.Chmod(p, 0o600)
	if err := os.Truncate(p, 0); err != nil {
		t.Fatal(err)
	}
	dir := export(t, r, main)
	write(t, dir, "b", "new\n")
	if _, err := r.Ingest(ctx, id1, main, dir, nil); err == nil || !strings.Contains(err.Error(), "is empty") {
		t.Errorf("ingest: %v", err)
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
		r.sync = func(p string) error {
			if p == r.dir+fails {
				return bad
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
}

// syncPath does ask the disk: a device that can't be synced is an error.
func TestSyncPathSyncs(t *testing.T) {
	if err := syncPath("/dev/null"); !errors.Is(err, unix.EINVAL) {
		t.Errorf("/dev/null: %v", err)
	}
	if err := errors.Join(syncPath(t.TempDir()), syncPath("durable_test.go")); err != nil {
		t.Error(err)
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

// Open syncs what an older Cuttle may have left, and says when it can't.
func TestOpenSyncsTheDisk(t *testing.T) {
	r, _ := newRepo(t, map[string]string{"a": "a\n"})
	t.Cleanup(func() { syncfs = unix.Syncfs })
	calls := 0
	bad := errors.New("bad disk")
	syncfs = func(int) error { calls++; return bad }
	if _, err := Open(ctx, r.dir, t.TempDir()); !errors.Is(err, bad) || calls != 1 {
		t.Errorf("%v after %d calls", err, calls)
	}
}
