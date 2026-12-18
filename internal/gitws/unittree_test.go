package gitws

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
)

// A unit's tree moves only with its own files: a change to another unit
// or to system.yaml leaves it, and it is what `git rev-parse
// <commit>:units/<unit>` gives in any clone (what reef compares).
func TestUnitTree(t *testing.T) {
	r, c1 := newRepo(t, map[string]string{"units/a/a.st": "a1\n", "units/b/b.st": "b1\n", "system.yaml": "v1\n", "units/f": "a file\n"})
	ta1, err := r.UnitTree(ctx, c1, "a")
	if err != nil || len(ta1) != 40 {
		t.Fatalf("%q %v", ta1, err)
	}
	c2 := seed(t, r, c1, map[string]string{"units/b/b.st": "b2\n", "system.yaml": "v2\n"}, nil)
	if ta2, _ := r.UnitTree(ctx, c2, "a"); ta2 != ta1 {
		t.Errorf("a's tree moved with b and system.yaml: %s %s", ta1, ta2)
	}
	if tb1, _ := r.UnitTree(ctx, c1, "b"); tb1 == "" || tb1 == mustTree(t, r, c2, "b") {
		t.Error("b's tree didn't move with b")
	}
	c3 := seed(t, r, c2, map[string]string{"units/a/a.st*": "a1\n"}, nil)
	if mustTree(t, r, c3, "a") == ta1 {
		t.Error("an exec bit didn't move a's tree")
	}
	// What git itself says, as reef would ask it of its own clone.
	want, err := exec.Command("git", "--git-dir", r.dir, "rev-parse", c1+":units/a").Output()
	if err != nil || strings.TrimSpace(string(want)) != ta1 {
		t.Errorf("git rev-parse says %s, UnitTree %s", want, ta1)
	}
	for _, u := range []string{"none", "f"} {
		if tr, err := r.UnitTree(ctx, c1, u); tr != "" || err != nil {
			t.Errorf("%s: %q %v", u, tr, err)
		}
	}
	for _, bad := range [][2]string{{c1, "../a"}, {c1, "a/b"}, {c1, ""}, {c1, "-a"}, {"main", "a"}, {"", "a"}} {
		if _, err := r.UnitTree(ctx, bad[0], bad[1]); err == nil {
			t.Errorf("%q %q accepted", bad[0], bad[1])
		}
	}
}

func mustTree(t *testing.T, r *Repo, commit, unit string) string {
	t.Helper()
	tr, err := r.UnitTree(ctx, commit, unit)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// The merge carries each ref as a Cuttle-Ref trailer that git itself
// reads back, next to Cuttle-Approved-By, and Merged still finds it.
func TestMergeCarriesCuttleRef(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/a/a.st": "a1\n"})
	dir := export(t, r, main)
	write(t, dir, "units/a/a.st", "a2\n")
	in, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.Merge(ctx, builder.MergeSpec{ID: id1, Onto: main, Commit: in.Commit, Tree: in.Tree, Record: []byte("rec\n"), Message: "a2",
		Trailers: [][2]string{{"Cuttle-Request", id1}, {"Cuttle-Approved-By", "admin"},
			{"Cuttle-Ref", "reef-gap:lift/req-7.2/trip-latency"}, {"Cuttle-Ref", "reef-gap:second"}}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "--git-dir", r.dir, "log", "-1", "--format=%(trailers:key=Cuttle-Ref,valueonly,separator=%x2c)|%(trailers:key=Cuttle-Approved-By,valueonly)", m).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != "reef-gap:lift/req-7.2/trip-latency,reef-gap:second|admin" {
		t.Errorf("trailers %q", got)
	}
	if c, ok, err := r.Merged(ctx, id1); err != nil || !ok || c != m {
		t.Errorf("Merged: %s %v %v", c, ok, err)
	}
}
