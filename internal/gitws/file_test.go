package gitws

import (
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
)

// File reads one root file at a commit, never following a link or loading
// a file over the limit, and tells a missing file from a git failure.
func TestFile(t *testing.T) {
	const p = "runner-labels.yaml"
	r, c1 := newRepo(t, map[string]string{"system.yaml": "version: 1\n"})
	c2 := seed(t, r, c1, map[string]string{p: "0123456789", "units/a/" + p: "not this one"}, nil)
	if b, err := r.File(ctx, c2, p, 10); err != nil || string(b) != "0123456789" {
		t.Errorf("at the limit: %q %v", b, err)
	}
	if _, err := r.File(ctx, c2, p, 9); !errors.Is(err, builder.ErrNotFile) {
		t.Errorf("over the limit: %v", err)
	}
	// Each commit has its own: main moving on changes nothing read at c1.
	if _, err := r.File(ctx, c1, p, 10); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("before it was added: %v", err)
	}
	link := seed(t, r, c1, nil, map[string]entry{p: {mode: "120000", oid: writeBlobT(t, r, "system.yaml")}})
	if _, err := r.File(ctx, link, p, 100); !errors.Is(err, builder.ErrNotFile) {
		t.Errorf("a symlink: %v", err)
	}
	dir := seed(t, r, c1, map[string]string{p + "/x": "y"}, nil)
	if _, err := r.File(ctx, dir, p, 100); !errors.Is(err, builder.ErrNotFile) {
		t.Errorf("a directory: %v", err)
	}
	for _, bad := range []struct{ commit, path string }{{"main", p}, {strings.Repeat("0", 40), p}, {c2, "../x"}, {c2, ""}} {
		if _, err := r.File(ctx, bad.commit, bad.path, 100); err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, builder.ErrNotFile) {
			t.Errorf("%+v: %v, want an error that says nothing of the file", bad, err)
		}
	}
}

func writeBlobT(t *testing.T, r *Repo, s string) string {
	t.Helper()
	oid := r.blobID([]byte(s))
	if err := r.writeBlob(ctx, []byte(s), oid); err != nil {
		t.Fatal(err)
	}
	return oid
}
