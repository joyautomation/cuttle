package gitws

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/joyautomation/reef/internal/olddata"
)

// Each way to open a system repo refuses one of the old name, and leaves it as it was.
func TestOldSystemRepoIsRefused(t *testing.T) {
	r, main := newRepo(t, map[string]string{"system.yaml": "x"})
	all := func() string {
		out, err := r.run(ctx, nil, nil, "for-each-ref")
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	opens := map[string]func() error{
		"Open":          func() error { _, err := Open(ctx, r.dir, t.TempDir(), nil); return err },
		"OpenFollowing": func() error { _, err := OpenFollowing(ctx, r.dir, t.TempDir(), nil); return err },
		"OpenToRead":    func() error { _, err := OpenToRead(ctx, r.dir, t.TempDir()); return err },
	}
	refused := func(what string, want bool) {
		t.Helper()
		before := all()
		for name, open := range opens {
			if want {
				os.RemoveAll(IncomingObjects(r.dir))
			}
			if err := open(); errors.Is(err, olddata.ErrOld) != want || !want && err != nil {
				t.Errorf("%s, %s: %v", what, name, err)
			}
			if _, err := os.Stat(IncomingObjects(r.dir)); want && err == nil {
				t.Errorf("%s, %s made a folder in it", what, name)
			}
		}
		if now := all(); now != before {
			t.Errorf("%s: the refs are %s, they were %s", what, now, before)
		}
	}
	refused("a repo of Reef's", false)
	if _, err := r.run(ctx, nil, nil, "update-ref", olddata.Refs+"go", main); err != nil {
		t.Fatal(err)
	}
	refused("an old go-ahead", true)
	if _, err := r.run(ctx, nil, nil, "update-ref", "-d", olddata.Refs+"go"); err != nil {
		t.Fatal(err)
	}
	seed(t, r, main, map[string]string{olddata.Dir + "/requests/" + id1 + ".md": "{}"}, nil)
	refused("old records", true)
}

// The old folder is no place for an agent's file, and a file of it that gets into a tree is no record of Reef's.
func TestOldFolderIsNotReefs(t *testing.T) {
	r, main := newRepo(t, map[string]string{"system.yaml": "x"})
	d := t.TempDir()
	for p, v := range map[string]string{"system.yaml": "x", olddata.Dir + "/requests/a.md": "{}", ".reef/requests/a.md": "{}"} {
		f := filepath.Join(d, p)
		if err := errors.Join(os.MkdirAll(filepath.Dir(f), 0o755), os.WriteFile(f, []byte(v), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	in, err := r.Ingest(ctx, id1, main, d, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, x := range in.Refused {
		got[x.Path] = true
	}
	if !got[olddata.Dir+"/requests/a.md"] || !got[".reef/requests/a.md"] {
		t.Errorf("refused: %+v", in.Refused)
	}
	if inReef(olddata.Dir + "/requests/a.md") {
		t.Error("the old folder counts as Reef's own")
	}
}
