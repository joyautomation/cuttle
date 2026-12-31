package gitws

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/builder"
)

var ctx = context.Background()

const (
	id1 = "r-20261210-0001"
	id2 = "r-20261210-0002"
	id3 = "r-20261210-0003"
)

// newRepo makes a repo whose main holds files (path → content; a path
// ending in "*" is executable).
func newRepo(t *testing.T, files map[string]string) (*Repo, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "system.git")
	if err := Init(ctx, dir); err != nil {
		t.Fatal(err)
	}
	r, err := Open(ctx, dir, filepath.Join(t.TempDir(), "scratch"), t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	return r, seed(t, r, "", files, nil)
}

// seed commits files (and raw entries) on main, on top of parent.
func seed(t *testing.T, r *Repo, parent string, files map[string]string, raw map[string]entry) string {
	t.Helper()
	ch := map[string]entry{}
	for p, v := range files {
		mode := modeFile
		if strings.HasSuffix(p, "*") {
			p, mode = strings.TrimSuffix(p, "*"), modeExec
		}
		oid := r.blobID([]byte(v))
		if err := r.writeBlob(ctx, []byte(v), oid); err != nil {
			t.Fatal(err)
		}
		ch[p] = entry{mode: mode, oid: oid}
	}
	for p, e := range raw {
		ch[p] = e
	}
	tree, err := r.writeTree(ctx, parent, ch)
	if err != nil {
		t.Fatal(err)
	}
	c, err := r.commitTree(ctx, tree, parent, "seed\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.setRef(ctx, "main", c, parent, ""); err != nil {
		t.Fatal(err)
	}
	return c
}

// export exports commit into a new dir.
func export(t *testing.T, r *Repo, commit string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tree")
	if err := r.Export(ctx, commit, dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// files reads a dir into path → content, failing on anything that isn't
// a regular file or a dir.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		switch {
		case fi.IsDir():
		case fi.Mode().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if fi.Mode()&0o111 != 0 {
				rel += "*"
			}
			out[rel] = string(b)
		default:
			t.Errorf("export has %s, a %v", rel, fi.Mode())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func write(t *testing.T, dir, p, v string) {
	t.Helper()
	full := filepath.Join(dir, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(v), 0o644); err != nil {
		t.Fatal(err)
	}
}

// treeFiles is commit's tree as path → content (all entries, .cuttle
// included); symlinks and gitlinks show as "<mode>".
func treeFiles(t *testing.T, r *Repo, commit string) map[string]string {
	t.Helper()
	ents, err := r.lsTree(ctx, commit)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var keys []string
	for p, e := range ents {
		if e.mode == modeFile || e.mode == modeExec {
			keys = append(keys, p)
		} else {
			out[p] = "<" + e.mode + ">"
		}
	}
	sort.Strings(keys)
	if err := r.catBlobs(ctx, keys, ents, func(p string, e entry, data []byte) error {
		out[p] = string(data)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func refusedPaths(ing builder.Ingested) map[string]string {
	m := map[string]string{}
	for _, x := range ing.Refused {
		m[x.Path] = x.Why
	}
	return m
}

func sameMap(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %s = %q, want %q", what, k, got[k], v)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s: unexpected %s", what, k)
		}
	}
}

var plant = map[string]string{
	"system.yaml":                 "version: 1\n",
	"AGENTS.md":                   "rules\n",
	".gitignore":                  "*.st\nunits/*/extra/\n",
	".gitattributes":              "* text eol=crlf filter=evil diff=evil merge=evil export-ignore export-subst\n",
	".cuttle/requests/old.md":     "old record\n",
	"units/lift/nautilus.yaml":    "name: lift\nserver:\n  tls: false\n",
	"units/lift/programs/main.st": "PROGRAM main\r\nEND_PROGRAM\n",
	"units/lift/run.sh*":          "#!/bin/sh\necho $Format:%H$\n",
}

func TestExportIngestRoundTrip(t *testing.T) {
	r, main := newRepo(t, plant)
	dir := export(t, r, main)
	want := map[string]string{}
	for k, v := range plant {
		if !strings.HasPrefix(k, ".cuttle/") {
			want[k] = v
		}
	}
	// Byte for byte, with no ignore, attribute, eol or export-subst applied,
	// and no .cuttle/.
	sameMap(t, "export", files(t, dir), want)

	// An unchanged tree is no commit.
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ing.Commit != main || len(ing.Changed) != 0 || len(ing.Refused) != 0 || ing.Changed == nil {
		t.Fatalf("no-op ingest %+v", ing)
	}

	// Ignored files, an LF/CRLF edit, a delete, a mode change and a new
	// executable all go in exactly.
	write(t, dir, "units/lift/new.st", "ignored by .gitignore\n")
	write(t, dir, "units/lift/extra/x.st", "also ignored\n")
	write(t, dir, "units/lift/programs/main.st", "PROGRAM main\nEND_PROGRAM\r\n")
	os.Remove(filepath.Join(dir, "units/lift/run.sh"))
	write(t, dir, "units/lift/tool.sh", "#!/bin/sh\n")
	os.Chmod(filepath.Join(dir, "units/lift/tool.sh"), 0o755)
	os.Chmod(filepath.Join(dir, "system.yaml"), 0o755)
	write(t, dir, "QUESTIONS.md", "1. Which pump?\n")
	ing, err = r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantChanged := []string{"system.yaml", "units/lift/extra/x.st", "units/lift/new.st", "units/lift/programs/main.st", "units/lift/run.sh", "units/lift/tool.sh"}
	if strings.Join(ing.Changed, ",") != strings.Join(wantChanged, ",") || len(ing.Refused) != 0 {
		t.Fatalf("changed %v refused %v", ing.Changed, ing.Refused)
	}
	if ing.Questions != "1. Which pump?\n" {
		t.Errorf("questions %q", ing.Questions)
	}
	if tr, _ := r.treeOf(ctx, ing.Commit); tr != ing.Tree {
		t.Errorf("tree %s vs %s", tr, ing.Tree)
	}
	if ref, _ := r.line(ctx, "rev-parse", "refs/heads/req/"+id1); ref != ing.Commit {
		t.Errorf("req ref %s", ref)
	}
	// The gated export is the agent's tree, minus QUESTIONS.md.
	got := files(t, export(t, r, ing.Commit))
	os.Remove(filepath.Join(dir, "QUESTIONS.md"))
	sameMap(t, "re-export", got, files(t, dir))
	// .cuttle/ is kept though the agent never saw it, and QUESTIONS.md
	// isn't committed.
	all := treeFiles(t, r, ing.Commit)
	if all[".cuttle/requests/old.md"] != "old record\n" || all["QUESTIONS.md"] != "" {
		t.Errorf("tree %v", all)
	}
	msg, _ := r.run(ctx, nil, nil, "log", "-1", "--format=%B", ing.Commit)
	if string(msg) != "Round of request "+id1+"\n\n" {
		t.Errorf("message %q", msg)
	}
}

// Stays are the files that Ingest leaves when an agent's tree has no unit any more.
func TestStaysIsWhatIngestKeeps(t *testing.T) {
	r, main := newRepo(t, map[string]string{
		"system.yaml": "x: 1\n", ".gitignore": "x\n", "units/lift/nautilus.yaml": "name: lift\nserve:\n  auth:\n    password-file: secrets/pw\n",
		"units/lift/main.st": "x\n", "units/lift/secrets/pw": "x\n", "units/lift/.gitignore": "x\n", "units/lift/sub/.env.local": "x\n",
		"units/tank/nautilus.yaml": "name: tank\n", "units/tank/hmi/build/app.js": "x\n", "units/tank/hmi/app.js": "x\n", "units/tank/audit/1": "x\n",
		"units/tank/retain.json": "{}\n", "units/tank/hmi/node_modules/a.js": "x\n", "units/fan/nautilus.yaml": "name: fan\n", "units/fan/QUESTIONS.md": "x\n",
	})
	link := r.blobID([]byte("/etc/passwd"))
	r.writeBlob(ctx, []byte("/etc/passwd"), link)
	main = seed(t, r, main, nil, map[string]entry{"units/pump/leak.st": {mode: "120000", oid: link}})
	got, err := r.Stays(ctx, main)
	if err != nil {
		t.Fatal(err)
	}
	dir := export(t, r, main)
	if err := os.RemoveAll(filepath.Join(dir, "units")); err != nil {
		t.Fatal(err)
	}
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ents, err := r.lsTree(ctx, ing.Commit)
	if err != nil {
		t.Fatal(err)
	}
	left := []string{}
	for p := range ents {
		if strings.HasPrefix(p, "units/") {
			left = append(left, p)
		}
	}
	slices.Sort(left)
	if !slices.Equal(got, left) || len(left) != 9 {
		t.Errorf("Stays says  %v\nIngest left %v", got, left)
	}
}

func TestExportRefusesNonEmptyAndSkipsLinks(t *testing.T) {
	r, main := newRepo(t, map[string]string{"a.txt": "a\n"})
	link := r.blobID([]byte("/etc/passwd"))
	r.writeBlob(ctx, []byte("/etc/passwd"), link)
	main = seed(t, r, main, nil, map[string]entry{
		"units/x/leak.st": {mode: "120000", oid: link},
		"vendor/sub":      {mode: "160000", oid: main},
	})
	dir := export(t, r, main)
	sameMap(t, "export", files(t, dir), map[string]string{"a.txt": "a\n"})
	if err := r.Export(ctx, main, dir); err == nil {
		t.Error("export into a non-empty dir")
	}
	// What Export didn't write isn't a deletion, and the agent can't
	// replace it.
	write(t, dir, "units/x/leak.st", "mine\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ing.Commit != main || refusedPaths(ing)["units/x/leak.st"] == "" {
		t.Errorf("ingest %+v", ing)
	}
	if err := r.Export(ctx, "main", filepath.Join(t.TempDir(), "x")); err == nil {
		t.Error("export of a ref name, not an id")
	}
}

func TestRebaseRevertMerge(t *testing.T) {
	r, main := newRepo(t, map[string]string{
		"units/a/a.st": "a1\n", "units/b/b.st": "b1\n", ".cuttle/requests/old.md": "old\n",
	})
	// Two rounds of request 1.
	dir := export(t, r, main)
	write(t, dir, "units/a/a.st", "a2\n")
	r1, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir = export(t, r, r1.Commit)
	write(t, dir, "units/a/new.st", "new\n")
	r2, err := r.Ingest(ctx, id1, r1.Commit, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	// main moves: another request merges.
	dir = export(t, r, main)
	write(t, dir, "units/b/b.st", "b2\n")
	o, _ := r.Ingest(ctx, id2, main, dir, nil)
	m2, err := r.Merge(ctx, builder.MergeSpec{ID: id2, Onto: main, Commit: o.Commit, Tree: o.Tree, Record: []byte("rec2\n"),
		Message: "b2", Trailers: [][2]string{{"Cuttle-Request", id2}, {"Cuttle-Approved-By", "admin"}}})
	if err != nil {
		t.Fatal(err)
	}
	// Both rounds replay onto the new main.
	was, _ := r.line(ctx, "rev-parse", "refs/heads/req/"+id1)
	look, err := r.RebaseTree(ctx, r2.Commit, m2)
	if now, _ := r.line(ctx, "rev-parse", "refs/heads/req/"+id1); err != nil || look.Conflict != "" || look.Commit != "" || was == "" || now != was {
		t.Fatalf("a look: %+v %v, and req/ was at %q and is at %q", look, err, was, now)
	}
	export(t, r, look.Tree) // it takes a tree
	rb, err := r.Rebase(ctx, id1, r2.Commit, m2)
	if err != nil || rb.Conflict != "" || rb.Tree != look.Tree {
		t.Fatalf("rebase %+v %v, and the look gave %s", rb, err, look.Tree)
	}
	sameMap(t, "rebased", treeFiles(t, r, rb.Commit), map[string]string{
		"units/a/a.st": "a2\n", "units/a/new.st": "new\n", "units/b/b.st": "b2\n",
		".cuttle/requests/old.md": "old\n", ".cuttle/requests/" + id2 + ".md": "rec2\n",
	})
	// The stale merge is refused; the rebased one goes on.
	if _, err := r.Merge(ctx, builder.MergeSpec{ID: id1, Onto: main, Commit: r2.Commit, Tree: r2.Tree, Record: []byte("x"),
		Trailers: [][2]string{{"Cuttle-Approved-By", "admin"}}}); !errors.Is(err, ErrMoved) {
		t.Errorf("merge onto a moved main: %v", err)
	}
	if _, err := r.Merge(ctx, builder.MergeSpec{ID: id1, Onto: m2, Commit: r2.Commit, Tree: r2.Tree, Record: []byte("x"),
		Trailers: [][2]string{{"Cuttle-Approved-By", "admin"}}}); err == nil || !strings.Contains(err.Error(), "isn't on top") {
		t.Errorf("merge of a commit not on main: %v", err)
	}
	if _, err := r.Merge(ctx, builder.MergeSpec{ID: id1, Onto: m2, Commit: rb.Commit, Tree: r2.Tree, Record: []byte("x"),
		Trailers: [][2]string{{"Cuttle-Approved-By", "admin"}}}); err == nil || !strings.Contains(err.Error(), "gated") {
		t.Errorf("merge of another tree: %v", err)
	}
	if _, err := r.Merge(ctx, builder.MergeSpec{ID: id1, Onto: m2, Commit: rb.Commit, Tree: rb.Tree, Record: []byte("x")}); err == nil {
		t.Error("merge with no approver")
	}
	if _, ok, _ := r.Merged(ctx, id1); ok {
		t.Error("merged before the merge")
	}
	m1, err := r.Merge(ctx, builder.MergeSpec{ID: id1, Onto: m2, Commit: rb.Commit, Tree: rb.Tree, Record: []byte("rec1\n"),
		Message: "a2 and new\n\nCuttle-Request: " + id3, Trailers: [][2]string{{"Cuttle-Request", id1}, {"Cuttle-Approved-By", "admin\nCuttle-Request: " + id3}}})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok, err := r.Merged(ctx, id1); got != m1 || !ok || err != nil {
		t.Errorf("merged %s %v %v", got, ok, err)
	}
	if got, err := r.Merges(ctx, ""); err != nil || len(got) == 0 || got[0] != (builder.Merge{ID: id1, Commit: m1}) {
		t.Errorf("merges: %v %v", got, err)
	}
	if got, err := r.Merges(ctx, m2); err != nil || len(got) != 1 || got[0].Commit != m1 {
		t.Errorf("merges that %s lacks: %v %v", m2, got, err)
	}
	if got, err := r.Merges(ctx, m1); err != nil || len(got) != 0 {
		t.Errorf("merges that main's head lacks: %v %v", got, err)
	}
	for _, bad := range []string{strings.Repeat("0", 39) + "1", "main", "--all"} {
		if got, err := r.Merges(ctx, bad); err == nil {
			t.Errorf("merges that %q lacks: %v", bad, got)
		}
	}
	for _, c := range []struct {
		commit, old string
		want        bool
	}{{m1, m1, true}, {m1, m2, true}, {m2, m1, false}, {m1, rb.Commit, false}, {m1, strings.Repeat("0", 39) + "1", false},
		{"main", m2, false}, {m1, "--all", false}, {"", m2, false}, {m1, "", false}} {
		if got := r.Holds(ctx, c.commit, c.old); got != c.want {
			t.Errorf("%q holds %q: %v", c.commit, c.old, got)
		}
		_, there := map[string]bool{m1: true, m2: true, rb.Commit: true}[c.old]
		there = there && (c.commit == m1 || c.commit == m2)
		if got, err := r.After(ctx, c.commit, c.old); got != c.want || (err == nil) != there {
			t.Errorf("%q after %q: %v %v", c.commit, c.old, got, err)
		}
	}
	off, stop := context.WithCancel(ctx)
	stop()
	if got, err := r.After(off, m2, m1); got || err == nil {
		t.Errorf("cut off, and it answers %v", got)
	}
	// Newlines in the subject or a trailer value make no trailer.
	if _, ok, _ := r.Merged(ctx, id3); ok {
		t.Error("a trailer smuggled through a subject or value")
	}
	msg, _ := r.run(ctx, nil, nil, "log", "-1", "--format=%B", m1)
	if string(msg) != "a2 and new Cuttle-Request: "+id3+"\n\nCuttle-Request: "+id1+"\nCuttle-Approved-By: admin Cuttle-Request: "+id3+"\n\n" {
		t.Errorf("message %q", msg)
	}

	// A conflicting rebase gives the conflict and no commit.
	dir = export(t, r, m1)
	write(t, dir, "units/b/b.st", "b3\n")
	c3, _ := r.Ingest(ctx, id3, m1, dir, nil)
	dir = export(t, r, m1)
	write(t, dir, "units/b/b.st", "b4\n")
	o4, _ := r.Ingest(ctx, "r-20261210-0004", m1, dir, nil)
	m4, err := r.Merge(ctx, builder.MergeSpec{ID: "r-20261210-0004", Onto: m1, Commit: o4.Commit, Tree: o4.Tree, Record: []byte("r4"),
		Trailers: [][2]string{{"Cuttle-Approved-By", "admin"}}})
	if err != nil {
		t.Fatal(err)
	}
	cf, err := r.Rebase(ctx, id3, c3.Commit, m4)
	if err != nil || cf.Commit != "" || !strings.Contains(cf.Conflict, "CONFLICT") || !strings.Contains(cf.Conflict, "units/b/b.st") {
		t.Errorf("conflict %+v %v", cf, err)
	}

	// Reverting request 1 undoes its change and keeps its record. The tree alone can be
	// had before, with no commit and no branch.
	only, err := r.RevertTree(ctx, []string{m1}, m4)
	if err != nil || only.Conflict != "" || only.Commit != "" {
		t.Fatalf("the tree of the revert %+v %v", only, err)
	}
	if _, err := r.line(ctx, "rev-parse", "--verify", "refs/heads/req/r-20261210-0005"); err == nil {
		t.Error("the tree of a revert left a branch")
	}
	rv, err := r.Revert(ctx, "r-20261210-0005", []string{m1}, m4)
	if err != nil || rv.Conflict != "" || rv.Tree != only.Tree {
		t.Fatalf("revert %+v %v, its tree was %s", rv, err, only.Tree)
	}
	if other, err := r.RevertTree(ctx, []string{m2}, m4); err != nil || other.Conflict == "" && other.Tree == only.Tree {
		t.Errorf("the tree of another revert: %+v %v", other, err)
	}
	sameMap(t, "reverted", treeFiles(t, r, rv.Commit), map[string]string{
		"units/a/a.st": "a1\n", "units/b/b.st": "b4\n",
		".cuttle/requests/old.md": "old\n", ".cuttle/requests/" + id2 + ".md": "rec2\n",
		".cuttle/requests/" + id1 + ".md": "rec1\n", ".cuttle/requests/r-20261210-0004.md": "r4",
	})

	// The record of a rejection or a withdrawal is on main, but it isn't a merge.
	rec, err := r.Record(ctx, builder.MergeSpec{ID: id3, Onto: m4, Record: []byte("rejected\n"), Message: "Withdrawn: x",
		Trailers: [][2]string{{"Cuttle-Request", id3}, {"Cuttle-Rejected-By", "ana"}}})
	if err != nil {
		t.Fatal(err)
	}
	if h, _ := r.Head(ctx); h != rec {
		t.Errorf("head %s", h)
	}
	if _, ok, _ := r.Merged(ctx, id3); ok {
		t.Error("a rejection counted as a merge")
	}
	if _, err := r.Record(ctx, builder.MergeSpec{ID: id3, Onto: m4, Record: []byte("again")}); !errors.Is(err, ErrMoved) {
		t.Errorf("record onto a moved main: %v", err)
	}
	if _, err := r.Merge(ctx, builder.MergeSpec{ID: id3, Onto: rec, Commit: rec, Tree: rec, Record: nil,
		Trailers: [][2]string{{"Cuttle-Request", id1}, {"Cuttle-Approved-By", "a"}}}); err == nil {
		t.Error("a Cuttle-Request trailer for another request")
	}
}

// Changes compares the two commits themselves, whatever lies between them, and a
// commit that isn't there is an error, never "nothing changed".
func TestChanges(t *testing.T) {
	r, c0 := newRepo(t, map[string]string{"system.yaml": "1", "units/a/main.st": "1", "units/a/tags/x.yaml": "1", "units/b/run.sh": "1"})
	c1 := seed(t, r, c0, map[string]string{"units/a/tags/x.yaml": "2", "units/a/main.st": "2", ".cuttle/requests/r-1.md": "x"}, nil)
	c2 := seed(t, r, c1, map[string]string{"units/a/main.st": "1", "units/b/run.sh*": "1", "shared/limits.yaml": "1", "units/loose": "1"}, nil)
	for _, c := range []struct {
		from, to string
		want     map[string][]string
	}{
		{c0, c1, map[string][]string{"a": {"main.st", "tags/x.yaml"}}},
		{c0, c2, map[string][]string{"a": {"tags/x.yaml"}, "b": {"run.sh"}, "": {"shared/limits.yaml", "units/loose"}}},
		{c2, c2, map[string][]string{}},
	} {
		if got, err := r.Changes(ctx, c.from, c.to); err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s..%s: %v, %v, want %v", c.from[:8], c.to[:8], got, err, c.want)
		}
	}
	for _, bad := range []string{"", "main", strings.Repeat("1", 40)} {
		if got, err := r.Changes(ctx, bad, c2); err == nil {
			t.Errorf("from %q: %v", bad, got)
		}
		if got, err := r.Changes(ctx, c2, bad); err == nil {
			t.Errorf("to %q: %v", bad, got)
		}
	}
}

func TestDiff(t *testing.T) {
	r, main := newRepo(t, map[string]string{"a.txt": "one\n", "gone.txt": "x\n", "bin.dat": "a\x00b"})
	dir := export(t, r, main)
	write(t, dir, "a.txt", "two\n")
	write(t, dir, "new.txt", "new\n")
	write(t, dir, "bin.dat", "c\x00d")
	os.Remove(filepath.Join(dir, "gone.txt"))
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	d, err := r.Diff(ctx, main, ing.Commit)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]api.FileDiff{}
	for _, f := range d {
		got[f.Path] = f
	}
	if len(d) != 4 || got["a.txt"].Change != api.Modified || got["new.txt"].Change != api.Added || got["gone.txt"].Change != api.Deleted {
		t.Fatalf("diff %+v", d)
	}
	if !strings.Contains(got["a.txt"].Unified, "-one\n+two\n") || !got["bin.dat"].Binary || got["bin.dat"].Unified != "" {
		t.Errorf("diff %+v", d)
	}
	if d, err := r.Diff(ctx, main, main); err != nil || d == nil || len(d) != 0 {
		t.Errorf("empty diff %v %v", d, err)
	}
}

func TestManifestKeys(t *testing.T) {
	r, main := newRepo(t, map[string]string{
		"units/a/nautilus.yaml": "name: a\nserver:\n  tls:\n    cert: /x/cert.pem\n",
		"units/b/nautilus.yaml": "name: b\nauth:\n  password-file: pw.txt\n",
		"units/c/nautilus.yaml": "name: c\n",
		"units/d/nautilus.yaml": "name: d\n",
		"units/e/nautilus.yaml": "base: &b\n  state-dir: s\nname: e\n<<: *b\n",
		"units/f/other.yaml":    "password-file: x\n",
	})
	dir := export(t, r, main)
	write(t, dir, "units/a/nautilus.yaml", "name: a2\nserver:\n  tls:\n    cert: /x/cert.pem\n") // no key changed
	write(t, dir, "units/b/nautilus.yaml", "name: b\nauth:\n  password-file: /etc/shadow\n")
	write(t, dir, "units/c/nautilus.yaml", "name: c\naudit: {dir: /tmp}\n")
	write(t, dir, "units/d/nautilus.yaml", "name: [\n")
	write(t, dir, "units/e/nautilus.yaml", "base: &b\n  state-dir: /var\nname: e\n<<: *b\n")
	write(t, dir, "units/f/other.yaml", "password-file: y\n")
	write(t, dir, "units/g/field.yaml", "retain: /etc\n")
	bomb := "a: &a [x,x,x,x,x,x,x,x,x]\n"
	for i, prev := 0, "a"; i < 8; i++ {
		n := string(rune('b' + i))
		bomb += n + ": &" + n + " [*" + prev + ",*" + prev + ",*" + prev + ",*" + prev + ",*" + prev + ",*" + prev + ",*" + prev + ",*" + prev + ",*" + prev + "]\n"
		prev = n
	}
	write(t, dir, "units/h/nautilus.yaml", bomb+"tls: *i\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	// One that doesn't parse (or is a bomb) is refused at ingest.
	ref := refusedPaths(ing)
	if ref["units/d/nautilus.yaml"] == "" || ref["units/h/nautilus.yaml"] == "" {
		t.Errorf("refused %v", ref)
	}
	keys, err := r.ManifestKeys(ctx, main, ing.Commit)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, k := range keys {
		got[k.Path] = k.Why
	}
	sameMap(t, "keys", got, map[string]string{
		"units/b/nautilus.yaml": "changed: auth, password-file",
		"units/c/nautilus.yaml": "changed: audit",
		"units/f/other.yaml":    "changed: password-file", // any YAML under units/
		"units/e/nautilus.yaml": "changed: state-dir",
		"units/g/field.yaml":    "changed: retain",
	})
	// On main (seeded, or by a rebase) one that doesn't parse is flagged.
	c := seed(t, r, main, map[string]string{"units/d/nautilus.yaml": "name: [\n", "units/h/nautilus.yaml": bomb + "tls: *i\n"}, nil)
	keys, _ = r.ManifestKeys(ctx, main, c)
	got = map[string]string{}
	for _, k := range keys {
		got[k.Path] = k.Why
	}
	sameMap(t, "seeded keys", got, map[string]string{
		"units/d/nautilus.yaml": "the manifest doesn't parse",
		"units/h/nautilus.yaml": "the manifest is too large or too deep to check, counting what its aliases repeat",
	})
	// A deleted manifest drops its keys: that's a change too.
	dir = export(t, r, main)
	os.Remove(filepath.Join(dir, "units/b/nautilus.yaml"))
	ing, _ = r.Ingest(ctx, id2, main, dir, nil)
	if keys, _ := r.ManifestKeys(ctx, main, ing.Commit); len(keys) != 1 || keys[0].Path != "units/b/nautilus.yaml" {
		t.Errorf("deleted manifest: %+v", keys)
	}
}

func TestOpenRefuses(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, ".git"), 0o700)
	if _, err := Open(ctx, dir, t.TempDir(), t.Logf); err == nil {
		t.Error("opened a non-bare repo")
	}
	if err := Init(ctx, dir); err == nil {
		t.Error("init over a non-empty dir")
	}
	for s, ok := range map[string]bool{"git version 2.43.0": true, "git version 2.40.1": true, "git version 2.39.5": false, "git version 3.0.0": true, "nope": false} {
		if versionOK(s) != ok {
			t.Errorf("versionOK(%q)", s)
		}
	}
}

func TestBadName(t *testing.T) {
	for name, bad := range map[string]bool{
		"main.st": false, ".github": false, "gitx": false, ".gitkeep": false,
		".git": true, ".GIT": true, ".Git.": true, ".git ": true, ".git. . ": true, "GIT~1": true,
		".gitmodules": true, ".GITMODULES ": true, "gitmod~1": true,
		"a\nb": true, "a\x01": true, "a\\b": true, "a:b": true, "\xff": true, "": true, "..": true,
	} {
		if (badName(name) != "") != bad {
			t.Errorf("badName(%q) = %q", name, badName(name))
		}
	}
}

var _ = bytes.Contains

// A QUESTIONS.md in a unit's folder (the real agent wrote one there) is read
// out like the top-level one, and neither is committed or reads as a delete.
func TestQuestionsAtAnyDepth(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/lift/a.st": "a\n"})
	dir := export(t, r, main)
	write(t, dir, "units/lift/QUESTIONS.md", "1. Which pump?\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ing.Commit != main || len(ing.Changed) != 0 || len(ing.Refused) != 0 {
		t.Fatalf("a nested QUESTIONS.md changed the tree: %+v", ing)
	}
	if want := "# From units/lift/QUESTIONS.md\n\n1. Which pump?\n"; ing.Questions != want {
		t.Errorf("nested only: %q", ing.Questions)
	}
	write(t, dir, "QUESTIONS.md", "1. Latch it?\n")
	write(t, dir, "units/a/QUESTIONS.md", "1. Hand mode?\n")
	ing, err = r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "1. Latch it?\n\n# From units/a/QUESTIONS.md\n\n1. Hand mode?\n\n# From units/lift/QUESTIONS.md\n\n1. Which pump?\n"
	if ing.Questions != want || ing.Commit != main {
		t.Errorf("both: %q", ing.Questions)
	}
	if got, _ := builder.SplitQuestions(ing.Questions); len(got) != 3 {
		t.Errorf("split %q", got)
	}
}

// A CUTTLE-PLAN.md at the top is read out and never committed. In a folder, or where the repo has
// one of its own, it is a file like any other.
func TestPlanFile(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/lift/a.st": "a\n"})
	dir := export(t, r, main)
	write(t, dir, builder.PlanFile, "1. The tank\xff\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil || ing.Plan != "1. The tank\uFFFD\n" || ing.Commit != main || len(ing.Changed)+len(ing.Refused) != 0 {
		t.Fatalf("%+v %v", ing, err)
	}
	write(t, dir, "units/lift/"+builder.PlanFile, "1. Mine\n")
	if ing, err = r.Ingest(ctx, id1, main, dir, nil); err != nil || strings.Join(ing.Changed, ",") != "units/lift/"+builder.PlanFile || ing.Plan == "" {
		t.Fatalf("%+v %v", ing, err)
	}
	if all := treeFiles(t, r, ing.Commit); all[builder.PlanFile] != "" {
		t.Error("the plan was committed")
	}
	// The longest list that is taken fits, though it is over the size of a QUESTIONS.md; one byte more doesn't.
	for n, why := range map[int]string{builder.MaxPlanFile: "", builder.MaxPlanFile + 1: "over the size limit"} {
		dir = export(t, r, main)
		write(t, dir, builder.PlanFile, strings.Repeat("x", n))
		ing, err := r.Ingest(ctx, id1, main, dir, nil)
		if err != nil || (len(ing.Plan) == n) != (why == "") || (len(ing.Refused) == 1 && ing.Refused[0] == builder.Refusal{Path: builder.PlanFile, Why: why}) != (why != "") {
			t.Errorf("%d bytes: %d read, refused %v, %v", n, len(ing.Plan), ing.Refused, err)
		}
	}
	dir = export(t, r, main)
	if err := os.Symlink("units/lift/a.st", filepath.Join(dir, builder.PlanFile)); err != nil {
		t.Fatal(err)
	}
	if ing, err = r.Ingest(ctx, id1, main, dir, nil); err != nil || ing.Plan != "" || len(ing.Refused) != 1 || ing.Refused[0].Why != "a symlink" {
		t.Errorf("a symlink: %+v %v", ing, err)
	}

	r, main = newRepo(t, map[string]string{"units/lift/a.st": "a\n", builder.PlanFile: "1. Ours\n"})
	dir = export(t, r, main)
	if ing, err = r.Ingest(ctx, id1, main, dir, nil); err != nil || ing.Plan != "" || ing.Commit != main {
		t.Fatalf("the repo's own, untouched: %+v %v", ing, err)
	}
	write(t, dir, builder.PlanFile, "1. Ours\n2. More\n")
	if ing, err = r.Ingest(ctx, id1, main, dir, nil); err != nil || ing.Plan != "" || strings.Join(ing.Changed, ",") != builder.PlanFile {
		t.Fatalf("the repo's own, changed: %+v %v", ing, err)
	}
}
