package gitws

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func assign(on string) map[string]string {
	return map[string]string{"system.yaml": "assign: [{unit: lift, on: " + on + "}]\n"}
}

// Every version counts that main ever had below it: also one that was changed back, one that
// came with a merge that didn't take it, and one that would be refused today.
func TestHomes(t *testing.T) {
	r, c1 := newRepo(t, assign("a"))
	c2 := seed(t, r, c1, assign("b"), nil)
	c3 := seed(t, r, c2, map[string]string{"system.yaml": "assign: [{unit: lift, on: c}, {unit: lift, on: d}]\n"}, nil)
	bad := seed(t, r, c3, map[string]string{"system.yaml": "{"}, nil)
	c4 := seed(t, r, bad, assign("a"), nil)
	side := seed(t, r, c1, assign("side"), nil)
	tree, err := r.line(ctx, "rev-parse", c4+"^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	merge, err := r.line(ctx, "-c", "user.name=x", "-c", "user.email=x@x", "commit-tree", "-m", "m", "-p", c4, "-p", side, tree)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, commit string
		want         []string
	}{
		{"the first", c1, []string{"a"}},
		{"all", merge, []string{"a", "b", "c", "d", "side"}},
		{"without the side", c4, []string{"a", "b", "c", "d"}},
	} {
		got, err := r.Homes(ctx, c.commit)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		want := map[string]bool{}
		for _, i := range c.want {
			want[i] = true
		}
		if !reflect.DeepEqual(got["lift"], want) {
			t.Errorf("%s: %v, want %v", c.name, got["lift"], want)
		}
	}
	for _, c := range []string{"main", strings.Repeat("1", 40)} {
		if got, err := r.Homes(ctx, c); err == nil {
			t.Errorf("%v: %v", c, got)
		}
	}
	if p, err := r.Parents(ctx, merge); err != nil || !reflect.DeepEqual(p, []string{c4, side}) {
		t.Errorf("parents %v %v", p, err)
	}
	if p, err := r.Parents(ctx, c1); err != nil || len(p) != 0 {
		t.Errorf("parents of the first: %v %v", p, err)
	}
}

// What a killed fetch leaves is gone at the next start, and what is obeyed stays.
func TestSweepFetch(t *testing.T) {
	r, c1 := newRepo(t, assign("a"))
	c2 := seed(t, r, c1, assign("b"), nil)
	if err := r.SweepFetch(ctx); err != nil {
		t.Fatalf("with nothing to sweep: %v", err)
	}
	if err := r.KeepFetched(ctx, c1); err != nil {
		t.Fatal(err)
	}
	if _, err := r.run(ctx, nil, nil, "update-ref", Incoming, c2); err != nil {
		t.Fatal(err)
	}
	if got, err := r.Fetched(ctx); err != nil || got != c2 {
		t.Fatalf("fetched %s %v", got, err)
	}
	pack := filepath.Join(r.dir, "objects", "pack")
	left := []string{filepath.Join(r.dir, Incoming+".lock"), filepath.Join(r.dir, obeyed+".lock"),
		filepath.Join(pack, "tmp_pack_x1"), filepath.Join(pack, ".tmp-1-pack-x")}
	whole := filepath.Join(pack, "pack-x.keep")
	for _, p := range append(left, whole) {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.KeepFetched(ctx, c2); err == nil {
		t.Error("the control: a lock that was left didn't stop git")
	}
	if err := r.SweepFetch(ctx); err != nil {
		t.Fatal(err)
	}
	for _, p := range left {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s is still there", p)
		}
	}
	if _, err := os.Lstat(whole); err != nil {
		t.Error("a file that isn't a fetch's leftover is gone")
	}
	if got, err := r.Fetched(ctx); err == nil {
		t.Errorf("what was fetched before is still there: %s", got)
	}
	if got, err := r.line(ctx, "rev-parse", obeyed); err != nil || got != c1 {
		t.Errorf("obeyed is %s %v", got, err)
	}
	if err := r.KeepFetched(ctx, c2); err != nil {
		t.Error(err)
	}
	if err := r.KeepFetched(ctx, "main"); err == nil {
		t.Error("a name for a commit")
	}
}

// What lies among the fetched objects is read before it is kept, moves when it is, and goes with a sweep.
func TestIncomingObjects(t *testing.T) {
	r, _ := newRepo(t, assign("a"))
	f, err := OpenFollowing(ctx, r.dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	in, own := filepath.Join(IncomingObjects(r.dir), "pack"), filepath.Join(r.dir, "objects", "pack")
	// fetched is a commit that only a pack among the incoming objects has.
	fetched := func(on string) string {
		t.Helper()
		src, _ := newRepo(t, assign("a"))
		c := seed(t, src, "", assign(on), nil)
		if err := os.MkdirAll(in, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := src.run(ctx, nil, []byte(c+"\n"), "pack-objects", "--quiet", "--revs", filepath.Join(in, "pack")); err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := fetched("b")
	if !f.HasCommit(ctx, c) || r.HasCommit(ctx, c) {
		t.Error("it must be read by the one that follows, and not be among the repo's own")
	}
	if err := f.SweepFetch(ctx); err != nil {
		t.Fatal(err)
	}
	if f.HasCommit(ctx, c) {
		t.Error("it is still there after a sweep")
	}
	c = fetched("c")
	if err := f.KeepFetched(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := f.SweepFetch(ctx); err != nil {
		t.Fatal(err)
	}
	if !r.HasCommit(ctx, c) {
		t.Error("what was kept is gone")
	}
	if l, _ := filepath.Glob(filepath.Join(own, "*.idx")); len(l) != 1 {
		t.Errorf("indexes: %v", l)
	}
	// Something that no fetch leaves is no reason to take a go-ahead whose objects may not all be here.
	if err := os.Mkdir(filepath.Join(IncomingObjects(r.dir), "ab"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.KeepFetched(ctx, c); err == nil || !strings.Contains(err.Error(), "isn't a pack") {
		t.Errorf("a loose object: %v", err)
	}
}
