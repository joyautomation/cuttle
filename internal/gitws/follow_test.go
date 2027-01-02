package gitws

import (
	"bytes"
	"compress/flate"
	"crypto/sha1"
	"encoding/binary"
	"hash/adler32"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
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

// A version that breaks a rule still says who has a unit; one that isn't YAML, or has no system.yaml, says nothing.
func TestUnitsAt(t *testing.T) {
	r, c1 := newRepo(t, assign("a"))
	two := seed(t, r, c1, map[string]string{"system.yaml": "assign: [{unit: lift, on: c}, {unit: lift, on: d}, {unit: tank, on: c}]\n"}, nil)
	bad := seed(t, r, two, map[string]string{"system.yaml": "{"}, nil)
	for c, want := range map[string]map[string]map[string]bool{c1: {"lift": {"a": true}}, two: {"lift": {"c": true, "d": true}, "tank": {"c": true}}} {
		if got, err := r.UnitsAt(ctx, c); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%v %v, want %v", got, err, want)
		}
	}
	for _, c := range []string{bad, "main", strings.Repeat("1", 40)} {
		if got, err := r.UnitsAt(ctx, c); err == nil {
			t.Errorf("%s: %v", c, got)
		}
	}
}

// Others may run when one version named two instances, or a go-ahead is saved. One box that got another name is alone.
func TestOthersMayRun(t *testing.T) {
	sys := func(names ...string) map[string]string {
		var all []string
		for _, n := range names {
			all = append(all, "{name: "+n+"}")
		}
		return map[string]string{"system.yaml": "instances: [" + strings.Join(all, ", ") + "]\n"}
	}
	r, one := newRepo(t, sys("a"))
	renamed := seed(t, r, one, sys("a2"), nil)
	bad := seed(t, r, renamed, map[string]string{"system.yaml": "{"}, nil)
	two := seed(t, r, bad, sys("a2", "b"), nil)
	after := seed(t, r, two, sys("a2"), nil)
	want := func(commit, name string, others bool, names ...string) {
		t.Helper()
		if got, err := r.OthersMayRun(ctx, commit); err != nil || got != others {
			t.Errorf("%s: %v %v", name, got, err)
		}
		if got, err := r.EverNamed(ctx, commit); err != nil || !slices.Equal(got, names) {
			t.Errorf("%s: named %v %v", name, got, err)
		}
	}
	want(one, "one box", false, "a")
	want(renamed, "one box renamed", false, "a", "a2")
	want(bad, "a version that isn't YAML", false, "a", "a2")
	want(two, "two", true, "a", "a2", "b")
	want(after, "the second one is taken out", true, "a", "a2", "b")
	for _, c := range []string{"main", strings.Repeat("1", 40)} {
		if got, err := r.OthersMayRun(ctx, c); err == nil || !got {
			t.Errorf("%s: %v %v", c, got, err)
		}
	}
	for _, name := range []string{"go", "pending", "replaced-by"} {
		if err := r.SetGoRef(ctx, name, one); err != nil {
			t.Fatal(err)
		}
		want(one, "one box, saved "+name, true, "a")
		if err := r.DropGoRef(ctx, name); err != nil {
			t.Fatal(err)
		}
	}
	want(one, "one box, the go-ahead gone", false, "a")
}

// Each of instances and assign counts when it can be read, whatever the other is. A version whose instances can't be
// read may have named two.
func TestOddInstances(t *testing.T) {
	for name, odd := range map[string]string{
		"a map":                "instances: {a: 1, b: 2}\n",
		"a name is a map":      "instances: [{name: {x: 1}}, {name: b}]\n",
		"a list of lists":      "instances: [[a], [b]]\n",
		"a word":               "instances: many\n",
		"a name that's a list": "instances: [{name: [a, b]}]\n",
	} {
		t.Run(name, func(t *testing.T) {
			r, c1 := newRepo(t, map[string]string{"system.yaml": "instances: [{name: a}]\nassign: [{unit: lift, on: a}]\n"})
			c2 := seed(t, r, c1, map[string]string{"system.yaml": odd + "assign: [{unit: lift, on: b}]\n"}, nil)
			c3 := seed(t, r, c2, map[string]string{"system.yaml": "instances: [{name: a}]\nassign: [{unit: lift, on: a}]\n"}, nil)
			if got, err := r.Homes(ctx, c3); err != nil || !reflect.DeepEqual(got["lift"], map[string]bool{"a": true, "b": true}) {
				t.Errorf("homes %v %v", got, err)
			}
			if got, err := r.OthersMayRun(ctx, c3); err != nil || !got {
				t.Errorf("others %v %v", got, err)
			}
			if got, err := r.EverNamed(ctx, c3); err != nil || !slices.Equal(got, []string{"a"}) {
				t.Errorf("named %v %v", got, err)
			}
			// And the other way round: an assign that can't be read hides no name.
			c4 := seed(t, r, c3, map[string]string{"system.yaml": "instances: [{name: a}, {name: c}]\nassign: {lift: c}\n"}, nil)
			if got, err := r.EverNamed(ctx, c4); err != nil || !slices.Equal(got, []string{"a", "c"}) {
				t.Errorf("named %v %v", got, err)
			}
		})
	}
	// Without instances at all, a version names none: that is no doubt.
	r, c1 := newRepo(t, map[string]string{"system.yaml": "instances: [{name: a}]\n"})
	c2 := seed(t, r, c1, map[string]string{"system.yaml": "assign: [{unit: lift, on: a}]\n"}, nil)
	if got, err := r.OthersMayRun(ctx, c2); err != nil || got {
		t.Errorf("no instances: %v %v", got, err)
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

// The server chooses how its pack holds the signed objects, and so how large it is. What is kept is as large as git
// makes it here.
func TestTheServerDoesNotChooseTheRoomOfAVersion(t *testing.T) {
	src, c := newRepo(t, map[string]string{"system.yaml": "assign: []\n", "units/a/text": strings.Repeat("IF a THEN b := c; END_IF;\n", 20_000)})
	c = seed(t, src, c, map[string]string{"units/a/more": "x\n"}, nil)
	revs := []byte(c + "\n")
	kept := map[string]int64{}
	for _, how := range []string{"as git packs", "not compressed", "padded"} {
		r, _ := newRepo(t, assign("a"))
		f, err := OpenFollowing(ctx, r.dir, t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		in, own := filepath.Join(IncomingObjects(r.dir), "pack"), filepath.Join(r.dir, "objects", "pack")
		if err := os.MkdirAll(in, 0o700); err != nil {
			t.Fatal(err)
		}
		switch how {
		case "padded":
			paddedPack(t, src, f, c, filepath.Join(in, "pack-x.pack"), 1<<20)
		default:
			level := map[string]string{"as git packs": "-1", "not compressed": "0"}[how]
			if _, err := src.run(ctx, nil, revs, "-c", "pack.compression="+level, "pack-objects", "--no-reuse-object", "--quiet", "--revs", filepath.Join(in, "pack")); err != nil {
				t.Fatal(err)
			}
		}
		if came := packSize(t, in); (came > 400_000) != (how != "as git packs") {
			t.Fatalf("the control, %s: %d bytes came", how, came)
		}
		if err := f.KeepFetched(ctx, c); err != nil {
			t.Fatal(err)
		}
		if err := f.SweepFetch(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := r.run(ctx, nil, nil, "rev-list", "--objects", "--missing=error", c); err != nil {
			t.Errorf("%s: it isn't whole: %v", how, err)
		}
		if kept[how] = packSize(t, own); kept[how] > 10_000 || kept[how] != kept["as git packs"] {
			t.Errorf("%s: %d bytes are kept, and %d of one as git packs", how, kept[how], kept["as git packs"])
		}
	}
}

// paddedPack writes at p what commit in src leads to, each object whole in a zlib stream that begins with empty blocks:
// pad bytes in all.
func paddedPack(t *testing.T, src, to *Repo, commit, p string, pad int) {
	t.Helper()
	out, err := src.run(ctx, nil, nil, "rev-list", "--objects", commit)
	if err != nil {
		t.Fatal(err)
	}
	list := strings.Split(strings.TrimSpace(string(out)), "\n")
	b := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32([]byte("PACK"), 2), uint32(len(list)))
	for _, l := range list {
		id, _, _ := strings.Cut(l, " ")
		kind, err := src.line(ctx, "cat-file", "-t", id)
		if err != nil {
			t.Fatal(err)
		}
		data, err := src.run(ctx, nil, nil, "cat-file", kind, id)
		if err != nil {
			t.Fatal(err)
		}
		size := len(data)
		head := map[string]byte{"commit": 1, "tree": 2, "blob": 3}[kind]<<4 | byte(size&15)
		for size >>= 4; size > 0; size >>= 7 {
			b, head = append(b, head|0x80), byte(size&0x7f)
		}
		b = append(b, head, 0x78, 0x01)
		for range pad / len(list) / 5 {
			b = append(b, 0, 0, 0, 0xff, 0xff)
		}
		var z bytes.Buffer
		w, _ := flate.NewWriter(&z, flate.BestCompression)
		w.Write(data)
		w.Close()
		b = binary.BigEndian.AppendUint32(append(b, z.Bytes()...), adler32.Checksum(data))
	}
	sum := sha1.Sum(b)
	if err := os.WriteFile(p, append(b, sum[:]...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := to.run(ctx, nil, nil, "index-pack", "--strict", p); err != nil {
		t.Fatal(err)
	}
}

// The git that packs a version has its limits, and one that came to them changes nothing: the next sweep takes what is
// left, and the version can be kept after that.
func TestTheGitThatPacksHasLimits(t *testing.T) {
	r, c1 := newRepo(t, assign("a"))
	f, err := OpenFollowing(ctx, r.dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.KeepFetched(ctx, c1); err != nil {
		t.Fatal(err)
	}
	big := raw(t, r, "", strings.Repeat("a", 64<<20))
	memory, long := f.keepMemory, f.keepTime
	for _, c := range []struct {
		memory int
		time   time.Duration
		says   string
	}{{32 << 10, long, "emory"}, {memory, time.Millisecond, "took longer than 1ms"}} {
		f.keepMemory, f.keepTime = c.memory, c.time
		if err := f.KeepFetched(ctx, big); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%d KB, %v: %v", c.memory, c.time, err)
		}
		if got, err := r.line(ctx, "rev-parse", obeyed); err != nil || got != c1 {
			t.Errorf("obeyed is %s %v", got, err)
		}
		if err := f.SweepFetch(ctx); err != nil {
			t.Fatal(err)
		}
		if l, _ := filepath.Glob(filepath.Join(r.dir, "objects", "pack", "*")); len(l) != 3 { // c1's
			t.Errorf("%d KB, %v: it left %v", c.memory, c.time, l)
		}
	}
	// A file that is larger than the limit goes through in pieces.
	f.keepMemory, f.keepTime = 48<<10, long
	blob, err := r.run(ctx, nil, bytes.Repeat([]byte("b"), 64<<20), "hash-object", "-w", "--stdin")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.KeepFetched(ctx, raw(t, r, "100644 blob "+strings.TrimSpace(string(blob))+"\tf\n", "x")); err != nil {
		t.Errorf("a file larger than the limit: %v", err)
	}
	f.keepMemory, f.keepTime = memory, long
	if err := f.KeepFetched(ctx, big); err != nil {
		t.Errorf("under the real limits: %v", err)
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

// A repo of a Reef that kept the commit of the go-ahead goes on: that commit is what obeyed is on there.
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

// A change has the title of its merge, and one to another unit isn't listed.
func TestTitles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "r.git")
	if err := Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	r, err := Open(t.Context(), dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	git := func(in string, args ...string) string {
		t.Helper()
		c := exec.Command("git", args...)
		c.Stdin = strings.NewReader(in)
		c.Env = []string{"PATH=/usr/bin:/bin", "GIT_DIR=" + dir, "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	version := func(title, tank, pump string, parents ...string) string {
		dirOf := func(s string) string {
			return git("100644 blob "+git(s, "hash-object", "-w", "--stdin")+"\tf\n", "mktree")
		}
		units := git("040000 tree "+dirOf(pump)+"\tpump\n040000 tree "+dirOf(tank)+"\ttank\n", "mktree")
		args := []string{"commit-tree", git("040000 tree "+units+"\tunits\n", "mktree"), "-m", title}
		for _, p := range parents {
			args = append(args, "-p", p)
		}
		return git("", args...)
	}
	v1 := version("one", "1", "1")
	v2 := version("Raise the limit", "2", "1", v1, version("the agent's own words", "2", "1", v1))
	v3 := version("Another pump", "2", "3", v2)
	v4 := version("Lower it", "4", "3", v3)
	for _, c := range []struct {
		from, unit string
		most       int
		want       []string
	}{
		{v1, "tank", 5, []string{"Lower it", "Raise the limit"}}, {v1, "tank", 1, []string{"Lower it"}},
		{v2, "pump", 5, []string{"Another pump"}}, {v4, "tank", 5, nil},
	} {
		if got, err := r.Titles(t.Context(), c.from, v4, c.unit, c.most); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s from %s: %q, %v, want %q", c.unit, c.from, got, err, c.want)
		}
	}
	if _, err := r.Titles(t.Context(), "--all", v4, "tank", 5); err == nil {
		t.Error("an option passed as a version")
	}
}

// main goes forward to the version that a new builder goes on from, and never back or aside.
func TestBringMain(t *testing.T) {
	t.Parallel()
	r, one := newRepo(t, map[string]string{"units/p/nautilus.yaml": "name: p\n"})
	two := commitOf(t, r, one, "two")
	three := commitOf(t, r, two, "three")
	beside := commitOf(t, r, one, "beside")
	is := func(want string) {
		t.Helper()
		if got, err := r.Head(ctx); err != nil || got != want {
			t.Errorf("main is at %s (%v), want %s", got, err, want)
		}
	}
	if _, err := r.run(ctx, nil, nil, "update-ref", "-d", "refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ bring, main string }{{two, two}, {two, two}, {three, three}, {one, three}, {two, three}} {
		if err := r.BringMain(ctx, c.bring); err != nil {
			t.Fatal(err)
		}
		is(c.main)
	}
	if err := r.BringMain(ctx, beside); err == nil {
		t.Error("main went aside")
	}
	if err := r.BringMain(ctx, "main"); err == nil {
		t.Error("a name for a version")
	}
	is(three)
}
