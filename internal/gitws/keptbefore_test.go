package gitws

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const liftManifest = "units/lift/nautilus.yaml"

// flagOf is what the card gets of a change of the lift's retain: the plain line, and the flag.
func flagOf(t *testing.T, r *Repo, from, to string) (line, red string) {
	t.Helper()
	got, err := r.ManifestKeys(ctx, from, to)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range got {
		if k.Path != liftManifest {
			continue
		}
		if k.Keeps != "" {
			line = k.Keeps
		} else {
			red = k.Why
		}
	}
	return line, red
}

// A unit that kept values once, on any version of main, may start with those old ones when it
// gets a place to save again: the red flag stays and says so, and the plain line isn't there.
// Only a history that shows that it never had one takes the flag off.
func TestAUnitGetsItsPlaceBack(t *testing.T) {
	before, unknown := "changed: retain"+placeBefore.words(), "changed: retain"+placeUnknown.words()
	const bare, empty = "name: l\n", "name: l\nretain: {}\n"
	type step = map[string]string // "": the file goes
	lift := func(texts ...string) (out []step) {
		for _, s := range texts {
			out = append(out, step{liftManifest: s})
		}
		return out
	}
	for name, c := range map[string]struct {
		main []step // one version after the other
		to   string // the change; empty when ""
		red  string // "": the line
	}{
		"never":                      {main: lift(bare, "name: x\n", "retain:\n", bare)},
		"taken away":                 {main: lift(empty, bare), red: before},
		"at once":                    {main: lift(bare, empty, bare), red: before},
		"long ago":                   {main: lift(empty, bare, "name: x\n", "name: y\n", bare), red: before},
		"with a file":                {main: lift("retain: { file: x }\n", bare), red: before},
		"spelled another way":        {main: lift("Retain: {}\n", bare), red: unknown},
		"by a merge key":             {main: lift("b: &b { retain: {} }\n<<: *b\n", bare), red: unknown},
		"nothing after it, now":      {main: lift(empty, "retain:\n"), red: before},
		"a file, now":                {main: lift(bare, "retain: { file: x }\n"), red: before},
		"deleted and made again":     {main: lift(empty, ""), red: "sets: retain (" + keyMeans["retain"] + ")" + placeBefore.words()},
		"deleted, and back without":  {main: lift(empty, "", bare), red: before},
		"deleted, never had one":     {main: lift(bare, "", "name: x\n")},
		"it doesn't parse":           {main: lift("a: [\n", bare), red: unknown},
		"more documents":             {main: lift("name: l\n---\nx: 1\n", bare), red: unknown},
		"both":                       {main: lift("a: [\n", empty, bare), red: before},
		"another unit's":             {main: append([]step{{"units/tank/nautilus.yaml": empty}, {"units/tank/nautilus.yaml": bare}}, lift(bare)...)},
		"another file's":             {main: append([]step{{"units/lift/old/nautilus.yaml": empty, "units/lift/x.yaml": empty}, {"units/lift/old/nautilus.yaml": bare, "units/lift/x.yaml": bare}}, lift(bare)...)},
		"in other case":              {main: append([]step{{"units/Lift/nautilus.yaml": empty}, {"units/Lift/nautilus.yaml": ""}}, lift(bare)...), red: before},
		"the same text in two units": {main: append([]step{{"units/a/nautilus.yaml": empty, liftManifest: empty}}, lift(bare)...), red: before},
		"back in another form":       {main: lift(empty, bare), to: "name: l\nretain: { file: retain.json }\n", red: before},
		"back with an anchor":        {main: lift(empty, bare), to: "name: l\nretain: &a {}\n", red: before},
		"spelled right":              {main: lift("name: l\nRetain: {}\n"), red: unknown},
		"spelled right, with more":   {main: lift("Retain: {}\n"), to: "name: l\nretain: &a {}\n", red: unknown},
		"never, in another form":     {main: lift(bare), to: "name: l\nretain: { file: retain.json }\n", red: "changed: retain"},
		"another file as the place":  {main: lift(empty), to: "name: l\nretain: { file: x }\n", red: "changed: retain"},
		"taken away now":             {main: lift(empty), to: bare, red: "changed: retain"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, main := newRepo(t, map[string]string{"system.yaml": "version: 1\n"})
			for _, s := range c.main {
				main = stepTo(t, r, main, s)
			}
			to := c.to
			if to == "" {
				to = empty
			}
			line, red := flagOf(t, r, main, seed(t, r, main, step{liftManifest: to}, nil))
			if red != c.red || (line != "") != (c.red == "") {
				t.Errorf("line %q, flag %q, want %q", line, red, c.red)
			}
		})
	}
}

// stepTo is seed, where an empty text deletes the file.
func stepTo(t *testing.T, r *Repo, parent string, files map[string]string) string {
	t.Helper()
	files, raw := maps.Clone(files), map[string]entry{}
	for p, s := range files {
		if s == "" {
			raw[p] = entry{}
			delete(files, p)
		}
	}
	return seed(t, r, parent, files, raw)
}

// The whole history counts: what came in from a side, what only a merge itself had, and a
// version that is no plain file. One that is cut off, or too much to look through, isn't known.
func TestTheHistoryIsLookedThroughWhole(t *testing.T) {
	const bare, empty = "name: l\n", "name: l\nretain: {}\n"
	merge := func(r *Repo, text string, parents ...string) string {
		t.Helper()
		c := seed(t, r, parents[0], map[string]string{liftManifest: text}, nil)
		tree, err := r.treeOf(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		args := []string{"commit-tree", "-m", "merge"}
		for _, p := range parents {
			args = append(args, "-p", p)
		}
		out, err := r.line(ctx, append(args, tree)...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	start := func(t *testing.T) (*Repo, string) { return newRepo(t, map[string]string{liftManifest: bare}) }
	look := func(t *testing.T, r *Repo, main string, want place) {
		t.Helper()
		line, red := flagOf(t, r, main, seed(t, r, main, map[string]string{liftManifest: empty}, nil))
		if want == placeNever && (line == "" || red != "") || want != placeNever && (line != "" || red != "changed: retain"+want.words()) {
			t.Errorf("line %q, flag %q, want %v", line, red, want)
		}
	}
	t.Run("a side", func(t *testing.T) {
		r, main := start(t)
		side := seed(t, r, seed(t, r, main, map[string]string{liftManifest: empty}, nil), map[string]string{liftManifest: bare}, nil)
		look(t, r, merge(r, bare, main, side), placeBefore)
	})
	t.Run("only the merge", func(t *testing.T) {
		r, main := start(t)
		one, two := seed(t, r, main, map[string]string{"a": "1"}, nil), seed(t, r, main, map[string]string{"b": "1"}, nil)
		m := merge(r, empty, one, two)
		look(t, r, seed(t, r, m, map[string]string{liftManifest: bare}, nil), placeBefore)
	})
	t.Run("a merge without one", func(t *testing.T) {
		r, main := start(t)
		one, two := seed(t, r, main, map[string]string{"a": "1"}, nil), seed(t, r, main, map[string]string{"b": "1"}, nil)
		look(t, r, merge(r, bare, one, two), placeNever)
	})
	t.Run("a link", func(t *testing.T) {
		r, main := start(t)
		oid := r.blobID([]byte("x"))
		if err := r.writeBlob(ctx, []byte("x"), oid); err != nil {
			t.Fatal(err)
		}
		m := seed(t, r, main, nil, map[string]entry{liftManifest: {mode: "120000", oid: oid}})
		look(t, r, seed(t, r, m, map[string]string{liftManifest: bare}, nil), placeUnknown)
	})
	t.Run("cut off", func(t *testing.T) {
		r, main := start(t)
		main = seed(t, r, main, map[string]string{"a": "1"}, nil)
		if err := os.WriteFile(filepath.Join(r.dir, "shallow"), []byte(main+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		look(t, r, main, placeUnknown)
	})
	t.Run("limits", func(t *testing.T) {
		r, main := start(t)
		main = seed(t, r, main, map[string]string{liftManifest: "name: x\n"}, nil)
		look(t, r, main, placeNever)
		reads, size, long := maxPlaceReads, maxPlaceBytes, maxPlaceTime
		defer func() { maxPlaceReads, maxPlaceBytes, maxPlaceTime = reads, size, long }()
		maxPlaceReads = 1
		look(t, r, main, placeUnknown)
		maxPlaceReads, maxPlaceBytes = reads, 10
		look(t, r, main, placeUnknown)
		maxPlaceBytes, maxPlaceTime = size, time.Nanosecond
		look(t, r, main, placeUnknown)
	})
	t.Run("many units", func(t *testing.T) {
		r, main := newRepo(t, map[string]string{"units/a/nautilus.yaml": empty, liftManifest: empty, "units/pump/nautilus.yaml": bare, "units/tank/nautilus.yaml": empty})
		got, err := r.placesBefore(ctx, main, []string{"units/a", "units/lift", "units/pump", "units/Tank", "units/new"})
		want := map[string]place{"units/a": placeBefore, "units/lift": placeBefore, "units/pump": placeNever, "units/Tank": placeBefore, "units/new": placeNever}
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("%v %v", err, got)
		}
	})
	t.Run("the words", func(t *testing.T) {
		if a, b := placeBefore.words(), placeUnknown.words(); !strings.HasPrefix(a, ". This unit kept") || !strings.HasPrefix(b, ". It can't be told") || placeNever.words() != "" {
			t.Errorf("%q, %q", a, b)
		}
	})
	t.Run("the caller stops", func(t *testing.T) {
		r, main := start(t)
		gone, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := r.placesBefore(gone, main, []string{"units/lift"}); !errors.Is(err, context.Canceled) {
			t.Errorf("%v", err)
		}
	})
}

// One look at the history and one list of the files, however many units change.
func TestManyUnitsAreOneLook(t *testing.T) {
	first, then := map[string]string{}, map[string]string{}
	for i := range 40 {
		p := fmt.Sprintf("units/u%02d/nautilus.yaml", i)
		first[p], then[p] = "name: l\n", "name: l\nretain: {}\n"
	}
	r, main := newRepo(t, first)
	to, calls := seed(t, r, main, then, nil), map[string]int{}
	r.trace = func(argv, _ []string, _ string) {
		for _, a := range argv {
			if a == "ls-tree" || a == "log" || a == "cat-file" {
				calls[a]++
			}
		}
	}
	got, err := r.ManifestKeys(ctx, main, to)
	if err != nil || len(got) != 40 || strings.Contains(fmt.Sprint(got), "changed") {
		t.Fatalf("%v %+v", err, got)
	}
	if calls["ls-tree"] != 2 || calls["log"] != 1 || calls["cat-file"] != 3 {
		t.Errorf("%v", calls)
	}
}
