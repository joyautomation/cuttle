package gitws

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/joyautomation/cuttle/internal/reconcile"
)

func TestGapsOnMain(t *testing.T) {
	r, first := newRepo(t, map[string]string{"system.yaml": "version: 1\n", liftManifest: "name: l\n", "units/tank/nautilus.yaml": "name: t\n"})
	merge := func(text string, parents ...string) string {
		t.Helper()
		tree, err := r.treeOf(ctx, stepTo(t, r, parents[0], map[string]string{liftManifest: text}))
		if err != nil {
			t.Fatal(err)
		}
		args := []string{"commit-tree", "-m", "merge"}
		for _, p := range parents {
			args = append(args, "-p", p)
		}
		c, err := r.line(ctx, append(args, tree)...)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	type step = map[string]string // "": the file goes
	other := stepTo(t, r, first, step{liftManifest: "name: x\n", "units/lift/main.st": "x"})
	noTank := stepTo(t, r, other, step{"units/tank/nautilus.yaml": "", "units/lift/main.st": ""})
	gone := stepTo(t, r, noTank, step{liftManifest: ""})
	back := stepTo(t, r, gone, step{liftManifest: "name: x\n"})
	later := stepTo(t, r, back, step{"notes.md": "n"})

	// A branch on which the unit was gone for a while, merged: main always had it.
	side := stepTo(t, r, stepTo(t, r, first, step{liftManifest: ""}), step{liftManifest: "name: s\n"})
	merged := merge("name: s\n", first, side)
	// A version on a side that went on from there and was merged: main never had it.
	onSide := stepTo(t, r, first, step{liftManifest: "name: s\n"})
	wentOn := merge("name: s\n", first, stepTo(t, r, onSide, step{"notes.md": "s"}))
	// One that deletes it, merged: main hasn't.
	cut := merge("", first, stepTo(t, r, first, step{liftManifest: ""}))

	for name, c := range map[string]struct {
		from, to   string
		gone, fail bool
	}{
		"the same":                 {from: other, to: other},
		"other files of it went":   {from: first, to: noTank},
		"gone":                     {from: first, to: gone, gone: true},
		"and back":                 {from: first, to: back, gone: true},
		"long since":               {from: noTank, to: later, gone: true},
		"gone before":              {from: gone, to: later},
		"backwards":                {from: later, to: first, fail: true},
		"another line":             {from: other, to: merged, fail: true},
		"from a side":              {from: side, to: merged, fail: true},
		"from a side that went on": {from: onSide, to: wentOn, fail: true},
		"only on a side":           {from: first, to: merged},
		"by a merge":               {from: first, to: cut, gone: true},
		"no commit":                {from: "unknown", to: first, fail: true},
		"one that isn't there":     {from: "1111111111111111111111111111111111111111", to: first, fail: true},
	} {
		gaps, err := r.Gaps(ctx, c.from, c.to, "lift")
		if got := len(gaps) > 0; got != c.gone || (err != nil) != c.fail {
			t.Errorf("%s: %v, %v", name, gaps, err)
		}
	}
	again := stepTo(t, r, stepTo(t, r, back, step{liftManifest: ""}), step{"notes.md": "m"})
	want := []reconcile.Gap{{Before: noTank, Back: back}, {Before: back}}
	if got, err := r.Gaps(ctx, first, again, "lift"); err != nil || !slices.Equal(got, want) {
		t.Errorf("twice: %v, %v", got, err)
	}
	if _, err := r.Gaps(ctx, first, back, "../x"); err == nil {
		t.Error("a unit that is no name")
	}
	if err := os.WriteFile(filepath.Join(r.dir, "shallow"), []byte(noTank+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := r.Gaps(ctx, first, back, "lift"); err == nil || got != nil {
		t.Errorf("cut off: %v, %v", got, err)
	}
}
