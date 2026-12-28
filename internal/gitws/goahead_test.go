package gitws

import (
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/goahead"
)

// The hash from git's objects is that of the exported folder, and moves with every
// byte, mode and name that is exported, and with nothing under .cuttle/.
func TestFilesSumIsThatOfTheExport(t *testing.T) {
	files := map[string]string{"system.yaml": "v1\n", "units/a/a.st": "a1\n", "units/a.b": "", "units/a/run*": "#!/bin/sh\n", ".cuttle/requests/x.md": "one\n"}
	r, c1 := newRepo(t, files)
	s1, err := r.FilesSum(ctx, c1)
	if err != nil {
		t.Fatal(err)
	}
	dir := export(t, r, c1)
	if got, err := goahead.SumDir(dir); err != nil || got != s1 {
		t.Errorf("the export has %s (%v), the commit %s", got, err, s1)
	}
	if err := os.WriteFile(filepath.Join(dir, "units/a/a.st"), []byte("a2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := goahead.SumDir(dir); got == s1 {
		t.Error("an export with another file has the same hash")
	}
	if s, err := r.FilesSum(ctx, seed(t, r, c1, map[string]string{".cuttle/requests/y.md": "two\n"}, nil)); err != nil || s != s1 {
		t.Errorf("Cuttle's own record moved it: %s %v", s, err)
	}
	for name, change := range map[string]map[string]string{
		"a byte": {"units/a/a.st": "a2\n"}, "a mode": {"units/a/a.st*": "a1\n"}, "a new file": {"units/a/b.st": ""},
	} {
		if s, err := r.FilesSum(ctx, seed(t, r, c1, change, nil)); err != nil || s == s1 {
			t.Errorf("%s: %s %v", name, s, err)
		}
	}
	if _, err := r.FilesSum(ctx, "main"); err == nil {
		t.Error("a name for a commit")
	}
}

func TestFilesSumRefuses(t *testing.T) {
	r, c1 := newRepo(t, map[string]string{"system.yaml": "v1\n"})
	blob := writeBlobT(t, r, "x")
	link := entry{mode: "120000", oid: blob}
	for name, tc := range map[string]struct {
		raw  map[string]entry
		want string
	}{
		"a symlink":              {map[string]entry{"units/l": link}, "is a symlink"},
		"a symlink in .cuttle":   {map[string]entry{".cuttle/l": link}, "is a symlink"},
		"a submodule":            {map[string]entry{"sub": {mode: "160000", oid: c1}}, "is a submodule"},
		"a refused name":         {map[string]entry{"units/a\\b": {mode: modeFile, oid: blob}}, "backslash"},
		"a refused name, hidden": {map[string]entry{".cuttle/a\\b": {mode: modeFile, oid: blob}}, "backslash"},
		"a refused folder":       {map[string]entry{"a\u202eb/c": {mode: modeFile, oid: blob}}, "invisible"},
	} {
		_, err := r.FilesSum(ctx, seed(t, r, c1, nil, tc.raw))
		var u *UnsignableError
		if !errors.As(err, &u) || !strings.Contains(u.Why, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Trees that only a forger makes: git reads them.
	tree := func(ents ...[3]string) string {
		var b strings.Builder
		for _, e := range ents {
			raw, _ := hex.DecodeString(e[2])
			b.WriteString(e[0] + " " + e[1] + "\x00" + string(raw))
		}
		out, err := r.run(ctx, nil, []byte(b.String()), "hash-object", "-t", "tree", "-w", "--literally", "--stdin")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	sub := tree([3]string{modeFile, "b", blob})
	for name, tc := range map[string]struct{ tree, want string }{
		"a path twice":        {tree([3]string{modeFile, "f", blob}, [3]string{modeFile, "f", writeBlobT(t, r, "y")}), "in it twice"},
		"a file and a folder": {tree([3]string{modeFile, "a", blob}, [3]string{"40000", "a", sub}), "a file and a folder"},
	} {
		c, err := r.commitTree(ctx, tc.tree, "", "x\n")
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.FilesSum(ctx, c)
		var u *UnsignableError
		if !errors.As(err, &u) || !strings.Contains(u.Why, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestInstancesAt(t *testing.T) {
	r, c1 := newRepo(t, map[string]string{"system.yaml": "version: 1\ninstances: [{name: b}, {name: a}]\nassign: []\nroles: [{role: builder, on: a}]\n"})
	if got, err := r.InstancesAt(ctx, c1); err != nil || !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("%v %v", got, err)
	}
	if _, err := r.InstancesAt(ctx, seed(t, r, c1, map[string]string{"system.yaml": "version: 7\n"}, nil)); err == nil {
		t.Error("a bad system.yaml")
	}
}

// A go-ahead is on the disk, with what it names, before its ref is; and the ref before
// SetGoRef returns.
func TestGoAheadIsDurable(t *testing.T) {
	r, c1 := newRepo(t, map[string]string{"system.yaml": "v1\n"})
	g, err := r.WriteGoAhead(ctx, []byte("rec\n"), []byte("sig\n"), []string{c1})
	if err != nil {
		t.Fatal(err)
	}
	was := r.sync
	defer func() { r.sync = was }()
	var synced []string
	r.sync = func(p string) (at time.Time, err error) { synced = append(synced, p); return was(p) }
	if err := r.SetGoRef(ctx, "given-up/7", g); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"objects/" + g[:2] + "/" + g[2:], "refs/cuttle/given-up", "refs/cuttle", "refs"} {
		if !slices.Contains(synced, filepath.Join(r.dir, p)) {
			t.Errorf("%s wasn't synced: %v", p, synced)
		}
	}
	r.sync = func(p string) (time.Time, error) { return time.Time{}, errors.New("disk") }
	g2, _ := r.WriteGoAhead(ctx, []byte("rec2\n"), []byte("sig\n"), []string{g, c1})
	if err := r.SetGoRef(ctx, "pending", g2); err == nil {
		t.Error("a sync that failed was no error")
	}
	r.sync = was
	if refs, err := r.GoRefs(ctx); err != nil || len(refs) != 1 || refs["given-up/7"] != g {
		t.Errorf("%v %v", refs, err)
	}
	rec, sig, err := r.ReadGoAhead(ctx, g)
	if err != nil || string(rec) != "rec\n" || string(sig) != "sig\n" {
		t.Errorf("%q %q %v", rec, sig, err)
	}
	if _, _, err := r.ReadGoAhead(ctx, c1); !errors.Is(err, errNotGoAhead) {
		t.Errorf("a version as a go-ahead: %v", err)
	}
	if err := r.DropGoRef(ctx, "given-up/7"); err != nil {
		t.Fatal(err)
	}
	if refs, _ := r.GoRefs(ctx); len(refs) != 0 {
		t.Errorf("%v", refs)
	}
	for _, bad := range []string{"", "x", "../heads/main", "given-up/0", "given-up/x", "go/x"} {
		if r.SetGoRef(ctx, bad, g) == nil || r.DropGoRef(ctx, bad) == nil {
			t.Errorf("the ref %q", bad)
		}
	}
}
