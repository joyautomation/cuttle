package gitws

import (
	"slices"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
)

const id4 = "r-20261210-0004"

// landed puts files on main as the request id, and gives the merge.
func landed(t *testing.T, r *Repo, id string, files map[string]string) string {
	t.Helper()
	main, err := r.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dir := export(t, r, main)
	for p, s := range files {
		write(t, dir, p, s)
	}
	in, err := r.Ingest(ctx, id, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.Merge(ctx, builder.MergeSpec{ID: id, Onto: main, Commit: in.Commit, Tree: in.Tree, Record: []byte("rec\n"),
		Message: "m", Trailers: [][2]string{{"Cuttle-Request", id}, {"Cuttle-Approved-By", "admin"}}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// A conflict names its files, and Touching finds who changed them since: a file by its name as
// it is, a folder with all in it.
func TestWhoIsInTheWay(t *testing.T) {
	const odd = "units/a/ä [1]*.st"
	r, _ := newRepo(t, map[string]string{"units/a/a.st": "a1\n", odd: "o1\n", "units/a/x 1.st": "s\n", "units/ab/b.st": "b1\n"})
	m1 := landed(t, r, id1, map[string]string{"units/a/a.st": "a2\n", odd: "o2\n"})
	m2 := landed(t, r, id2, map[string]string{odd: "o3\n"})
	m3 := landed(t, r, id3, map[string]string{"units/ab/b.st": "b2\n"})
	rp, err := r.RevertTree(ctx, []string{m1}, m3)
	if err != nil || rp.Conflict == "" || !slices.Equal(rp.Paths, []string{odd}) {
		t.Fatalf("%+v %v", rp, err)
	}
	if rp, err = r.RevertTree(ctx, []string{m3}, m3); err != nil || rp.Conflict != "" || rp.Paths != nil || rp.Tree == "" || rp.Empty {
		t.Errorf("a clean one: %+v %v", rp, err)
	}
	// Taken out by another commit: nothing is left to do, though the record files stay.
	m4 := landed(t, r, id4, map[string]string{"units/ab/b.st": "b1\n"})
	if rp, err = r.RevertTree(ctx, []string{m3}, m4); err != nil || rp.Conflict != "" || !rp.Empty {
		t.Errorf("out already: %+v %v", rp, err)
	}
	for _, c := range []struct {
		without string
		paths   []string
		want    []string
	}{
		{m1, []string{odd}, []string{m2}},
		{m1, []string{"units/a"}, []string{m2}},
		{m1, []string{"units/ab", odd}, []string{m4, m3, m2}},
		{m1, []string{"units/a/a.st", "units/none"}, nil},
		{m1, []string{"units/a/*"}, nil},
		{m1, nil, nil},
		{"", []string{"units/a/a.st"}, []string{m1}},
	} {
		ms, err := r.Touching(ctx, c.without, c.paths)
		var got []string
		for _, m := range ms {
			got = append(got, m.Commit)
		}
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%q: %v %v, want %v", c.paths, got, err, c.want)
		}
	}
	if _, err := r.Touching(ctx, "--all", []string{"a"}); err == nil {
		t.Error("a commit that is none")
	}
}

// Changed on one side and deleted on the other is a conflict that names the file too.
func TestAConflictOfADeletedFileNamesIt(t *testing.T) {
	r, _ := newRepo(t, map[string]string{"units/a/a.st": "a1\n"})
	m1 := landed(t, r, id1, map[string]string{"units/a/new.st": "n1\n"})
	m2 := landed(t, r, id2, map[string]string{"units/a/new.st": "n2\n"})
	rp, err := r.RevertTree(ctx, []string{m1}, m2)
	if err != nil || rp.Conflict == "" || !slices.Equal(rp.Paths, []string{"units/a/new.st"}) {
		t.Errorf("%+v %v", rp, err)
	}
}
