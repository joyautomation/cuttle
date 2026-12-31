package gitws

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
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
		filepath.Join(r.dir, "packed-refs.lock"), filepath.Join(pack, "tmp_pack_x1"), filepath.Join(pack, ".tmp-1-pack-x"),
		filepath.Join(pack, "pack-cut.pack"), filepath.Join(pack, "pack-cut.rev")}
	whole := []string{filepath.Join(pack, "pack-x.keep"), filepath.Join(pack, "pack-x.pack"), filepath.Join(pack, "pack-x.rev"), filepath.Join(pack, "pack-x.idx")}
	for _, p := range append(left, whole...) {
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
	for _, p := range whole {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s isn't a fetch's leftover, and is gone", p)
		}
		os.Remove(p) // git can't read it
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
	// Once more, or one that is older, takes nothing.
	if err := f.KeepFetched(ctx, c); err != nil {
		t.Error(err)
	}
	if l, _ := filepath.Glob(filepath.Join(own, "*.idx")); len(l) != 1 {
		t.Errorf("indexes: %v", l)
	}
}

// Only what the version leads to is kept, and all of that, whatever the server has put around it.
func TestOnlyTheVersionIsKept(t *testing.T) {
	r, _ := newRepo(t, assign("a"))
	f, err := OpenFollowing(ctx, r.dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	src, c1 := newRepo(t, assign("b"))
	in := filepath.Join(IncomingObjects(r.dir), "pack")
	have := func(c string) bool { return r.HasCommit(ctx, c) }
	var before string
	for i, on := range []string{"b", "c"} {
		c := seed(t, src, c1, assign(on), nil)
		junk := seed(t, src, "", assign("junk"+on), nil)
		goAhead, err := src.WriteGoAhead(ctx, []byte("rec"), []byte("sig"), []string{junk, c})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(in, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := src.run(ctx, nil, []byte(goAhead+"\n"), "pack-objects", "--quiet", "--revs", filepath.Join(in, "pack")); err != nil {
			t.Fatal(err)
		}
		if !f.HasCommit(ctx, junk) {
			t.Fatal("the control: no junk came")
		}
		if err := f.KeepFetched(ctx, c); err != nil {
			t.Fatal(err)
		}
		if err := f.SweepFetch(ctx); err != nil {
			t.Fatal(err)
		}
		if !have(c) || !have(c1) || have(junk) || have(goAhead) {
			t.Errorf("version %v, before it %v, junk %v, go-ahead %v", have(c), have(c1), have(junk), have(goAhead))
		}
		if _, err := r.run(ctx, nil, nil, "fsck", "--full", "--strict", "--connectivity-only"); err != nil {
			t.Errorf("not all of it is here: %v", err)
		}
		if got, err := r.line(ctx, "rev-parse", obeyed); err != nil || got != c {
			t.Errorf("obeyed is %s %v, want %s", got, err, c)
		}
		if l, _ := filepath.Glob(filepath.Join(r.dir, "objects", "pack", "*.idx")); len(l) != i+1 {
			t.Errorf("indexes: %v", l)
		}
		before, c1 = c, c
	}
	if err := f.KeepFetched(ctx, strings.Repeat("1", 40)); err == nil {
		t.Error("a version that didn't come was kept")
	}
	if got, err := r.line(ctx, "rev-parse", obeyed); err != nil || got != before {
		t.Errorf("then obeyed is %s %v", got, err)
	}
}

// The server's deltas can rest on what isn't kept. The version doesn't take much more room for that.
func TestAKeptVersionIsNoLargerThanItCame(t *testing.T) {
	r, _ := newRepo(t, assign("a"))
	f, err := OpenFollowing(ctx, r.dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	src, c := newRepo(t, assign("b"))
	large := make([]byte, 300_000)
	rand.NewChaCha8([32]byte{}).Read(large)
	for i := range 10 {
		c = seed(t, src, c, map[string]string{"units/a/data": string(large) + strconv.Itoa(i)}, nil)
	}
	junk := seed(t, src, "", map[string]string{"units/a/data": string(large) + strings.Repeat("junk", 1000)}, nil)
	// packed is the size of the pack in dir that args make of revs.
	packed := func(dir, revs string, args ...string) int64 {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := src.run(ctx, nil, []byte(revs), append(append([]string{"pack-objects", "--quiet", "--revs"}, args...), filepath.Join(dir, "pack"))...); err != nil {
			t.Fatal(err)
		}
		return packSize(t, dir)
	}
	came := packed(filepath.Join(IncomingObjects(r.dir), "pack"), c+"\n"+junk+"\n", "--window=50")
	if whole := packed(t.TempDir(), c+"\n", "--window=0"); came > 2*int64(len(large)) || whole < 5*came {
		t.Fatalf("the control: %d bytes came, and %d without deltas", came, whole)
	}
	if err := f.KeepFetched(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := f.SweepFetch(ctx); err != nil {
		t.Fatal(err)
	}
	if kept := packSize(t, filepath.Join(r.dir, "objects", "pack")); kept > came+came/10 {
		t.Errorf("%d bytes came and %d are kept", came, kept)
	}
	if !r.HasCommit(ctx, c) || r.HasCommit(ctx, junk) {
		t.Error("the version must be here, and the junk not")
	}
}

// packSize is how many bytes the packs in dir have.
func packSize(t *testing.T, dir string) (n int64) {
	t.Helper()
	packs, _ := filepath.Glob(filepath.Join(dir, "*.pack"))
	for _, p := range packs {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		n += st.Size()
	}
	return n
}

// A repo of a Cuttle that kept the commit of the go-ahead goes on: that commit is what obeyed is on there.
func TestAKeptGoAheadGoesOn(t *testing.T) {
	r, c1 := newRepo(t, assign("a"))
	old, err := r.WriteGoAhead(ctx, []byte("rec"), []byte("sig"), []string{c1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.run(ctx, nil, nil, "update-ref", "--no-deref", obeyed, old); err != nil {
		t.Fatal(err)
	}
	f, err := OpenFollowing(ctx, r.dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	c2 := seed(t, r, c1, assign("b"), nil)
	if err := f.KeepFetched(ctx, c2); err != nil {
		t.Fatal(err)
	}
	if got, err := r.line(ctx, "rev-parse", obeyed); err != nil || got != c2 {
		t.Errorf("obeyed is %s %v", got, err)
	}
	l, _ := filepath.Glob(filepath.Join(r.dir, "objects", "pack", "*.idx"))
	if len(l) != 1 {
		t.Fatalf("indexes: %v", l)
	}
	if out, err := r.run(ctx, nil, nil, "verify-pack", "-v", l[0]); err != nil || strings.Contains(string(out), c1) || !strings.Contains(string(out), c2) {
		t.Errorf("it packs what is here already: %v\n%s", err, out)
	}
}

// Git looks for a pack by its index. So a move that breaks off leaves no index without its pack.
func TestAPacksIndexMovesLast(t *testing.T) {
	r, _ := newRepo(t, assign("a"))
	from, own := t.TempDir(), filepath.Join(r.dir, "objects", "pack")
	for _, ext := range []string{".pack", ".rev", ".idx"} {
		if err := os.WriteFile(filepath.Join(from, "pack-q"+ext), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(own, "pack-q.pack", "in the way"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.movePacks(from); err == nil {
		t.Error("the control: nothing was in the way")
	}
	if _, err := os.Lstat(filepath.Join(own, "pack-q.idx")); !os.IsNotExist(err) {
		t.Errorf("the index is there: %v", err)
	}
}
