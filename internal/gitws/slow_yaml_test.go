package gitws

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestIngestBoundsTheKeysOfAMapping(t *testing.T) {
	const p = "units/lift/nautilus.yaml"
	var b strings.Builder
	b.WriteString("x:\n")
	for i := range 10001 {
		fmt.Fprintf(&b, "  k%d: 1\n", i)
	}
	r, main := newRepo(t, map[string]string{p: "name: lift\n"})
	dir := export(t, r, main)
	write(t, dir, p, b.String())
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	const want = "a unit YAML file with a mapping of 10001 keys, and 10000 is the most: split it or take keys out"
	if len(ing.Refused) != 1 || ing.Refused[0].Why != want {
		t.Errorf("refused %+v", ing.Refused)
	}
}

// weighing is a file that weighs n: a comment.
func weighing(n int) string { return "# " + strings.Repeat("x", n*bytesWeight-3) + "\n" }

// The units' YAML files together have a bound, and a main that is past it already can still be
// changed by what doesn't make it larger.
func TestIngestBoundsTheUnitsYAMLTogether(t *testing.T) {
	line := weighing
	const a, b = "units/a/nautilus.yaml", "units/b/nautilus.yaml"
	for name, c := range map[string]struct {
		main    int // the size of each of the two files on main
		change  map[string]string
		refused int
	}{
		"up to the bound":           {100, map[string]string{a: line(900)}, 0},
		"past it":                   {100, map[string]string{a: line(901)}, 1},
		"past it in two files":      {100, map[string]string{a: line(600), b: line(600)}, 2},
		"a new file":                {500, map[string]string{"units/a/more.yml": line(100)}, 1},
		"past it already, the same": {600, map[string]string{a: line(600)[1:] + "\n"}, 0},
		"past it already, smaller":  {600, map[string]string{a: line(550)}, 0},
		"past it already, larger":   {600, map[string]string{a: line(601)}, 1},
		"other files aren't":        {500, map[string]string{"units/a/big.st": line(5000), "docs.yaml": line(5000)}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r, main := newRepo(t, map[string]string{a: line(c.main), b: line(c.main)})
			r.MaxYAML = 1000
			dir := export(t, r, main)
			for p, v := range c.change {
				write(t, dir, p, v)
			}
			ing, err := r.Ingest(ctx, id1, main, dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(ing.Refused) != c.refused {
				t.Errorf("refused %+v", ing.Refused)
			}
			for _, x := range ing.Refused {
				if !strings.Contains(x.Why, "together (a file weighs") {
					t.Errorf("%q", x.Why)
				}
			}
		})
	}
}

// What counts is the tree that would result, and the work of reading a file, not its bytes alone.
func TestIngestWeighsTheUnitsYAML(t *testing.T) {
	line := weighing
	const a, b, c = "units/a/nautilus.yaml", "units/b/nautilus.yaml", "units/c/nautilus.yaml"
	dense := "a: &a [" + strings.Repeat("x,", 1000) + "]\nl: [" + strings.Repeat("*a,", 100) + "]\n"
	for name, x := range map[string]struct {
		max     int64
		change  map[string]string
		refused []string
	}{
		// Main keeps what it has of a file whose change is refused.
		"refused files keep main's": {1000, map[string]string{a: "x: [", b: "x: [", c: line(900)}, []string{"parse", "parse", "together"}},
		"small and dense":           {600000, map[string]string{c: dense}, []string{"together"}},
		"small and dense, room":     {1000000, map[string]string{c: dense}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r, main := newRepo(t, map[string]string{a: line(450), b: line(450)})
			r.MaxYAML = x.max
			dir := export(t, r, main)
			for p, v := range x.change {
				write(t, dir, p, v)
			}
			ing, err := r.Ingest(ctx, id1, main, dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(ing.Refused) != len(x.refused) {
				t.Fatalf("refused %+v", ing.Refused)
			}
			for i, f := range ing.Refused {
				if !strings.Contains(f.Why, x.refused[i]) {
					t.Errorf("%s: %q, want %q", f.Path, f.Why, x.refused[i])
				}
			}
		})
	}
}

// What main keeps counts, whether the walk refuses the agent's version or reading it does.
func TestIngestWeighsWhatMainKeeps(t *testing.T) {
	line := weighing
	const a, b, c = "units/a/nautilus.yaml", "units/b/nautilus.yaml", "units/c/nautilus.yaml"
	for name, x := range map[string]struct {
		max           int64
		onMain        int // the size of a and of b
		change        func(dir string)
		refused       int
		together, not string
	}{
		"a link in its place": {1000, 450, func(dir string) {
			os.Remove(filepath.Join(dir, a))
			os.Symlink("/etc/passwd", filepath.Join(dir, a))
			write(t, dir, c, line(200))
		}, 2, c, ""},
		"a large one that doesn't read": {4 << 20, 3 << 19, func(dir string) {
			write(t, dir, a, "x: [")
			write(t, dir, c, line(1<<20+100))
		}, 2, c, ""},
		"a smaller one that reads": {1000, 450, func(dir string) {
			write(t, dir, a, line(100))
			write(t, dir, c, line(400))
		}, 0, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r, main := newRepo(t, map[string]string{a: line(x.onMain), b: line(x.onMain)})
			r.MaxYAML = x.max
			dir := export(t, r, main)
			x.change(dir)
			ing, err := r.Ingest(ctx, id1, main, dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(ing.Refused) != x.refused {
				t.Fatalf("refused %+v", ing.Refused)
			}
			for _, f := range ing.Refused {
				if f.Path == x.together && !strings.Contains(f.Why, "together") {
					t.Errorf("%q", f.Why)
				}
			}
		})
	}
}

// What naut keys by tag name is read, at a real site's size.
func TestIngestTakesMappingsKeyedByTag(t *testing.T) {
	const p = "units/lift/nautilus.yaml"
	r, main := newRepo(t, map[string]string{p: "name: lift\n"})
	dir := export(t, r, main)
	write(t, dir, p, "name: lift\ntag-meta:\n"+mapping(2500, "{ description: a pump }")+
		"target:\n  logix:\n    definitions:\n      tags:\n"+strings.ReplaceAll(mapping(5000, "a"), "  ", "        ")+
		"      sources:\n"+strings.ReplaceAll(mapping(5000, "a"), "  ", "        "))
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil || len(ing.Refused) != 0 {
		t.Fatalf("%v, refused %+v", err, ing.Refused)
	}
}

// mapping is n keys, each with value.
func mapping(n int, value string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "  k%d: %s\n", i, value)
	}
	return b.String()
}

// A file that is on main over the bound on keys can be changed by what takes it no further over.
func TestIngestLetsAnOverFullMappingShrink(t *testing.T) {
	const p = "units/lift/nautilus.yaml"
	for name, c := range map[string]struct {
		main, change int
		refused      bool
	}{
		"smaller, still over": {10200, 10100, false},
		"the same size":       {10200, 10200, false},
		"one more":            {10200, 10201, true},
		"under":               {10200, 9000, false},
		"main isn't over":     {10000, 10001, true},
	} {
		t.Run(name, func(t *testing.T) {
			r, main := newRepo(t, map[string]string{p: "name: lift\nm:\n" + mapping(c.main, "1")})
			dir := export(t, r, main)
			write(t, dir, p, "name: pump\nm:\n"+mapping(c.change, "1"))
			ing, err := r.Ingest(ctx, id1, main, dir, nil)
			if err != nil || (len(ing.Refused) == 1) != c.refused {
				t.Errorf("%v, refused %+v", err, ing.Refused)
			}
		})
	}
}

// A small file that is broken doesn't refuse the change that makes another one smaller, a named
// file that the agent deletes stays counted, and pairs of keys weigh.
func TestIngestWeighsWhatStays(t *testing.T) {
	line := weighing
	const a, b, c = "units/a/nautilus.yaml", "units/b/nautilus.yaml", "units/c/nautilus.yaml"
	for name, x := range map[string]struct {
		max     int64
		onMain  map[string]string
		change  func(dir string)
		refused []string
	}{
		"a broken one beside a shrink": {1000, map[string]string{a: line(900), b: line(900)}, func(dir string) {
			write(t, dir, a, "x: [")
			write(t, dir, b, line(100))
		}, []string{"parse"}},
		"many that don't read": {1 << 20, map[string]string{a: "name: a\n"}, func(dir string) {
			for i := range 17 {
				write(t, dir, fmt.Sprintf("units/a/b%02d.yaml", i), "x: [")
			}
		}, append(slices.Repeat([]string{"parse"}, 16), "doesn't read to look at all")},
	} {
		t.Run(name, func(t *testing.T) {
			r, main := newRepo(t, x.onMain)
			r.MaxYAML = x.max
			dir := export(t, r, main)
			x.change(dir)
			ing, err := r.Ingest(ctx, id1, main, dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(ing.Refused) != len(x.refused) {
				t.Fatalf("refused %+v", ing.Refused)
			}
			for i, f := range ing.Refused {
				if !strings.Contains(f.Why, x.refused[i]) {
					t.Errorf("%s: %q, want %q", f.Path, f.Why, x.refused[i])
				}
			}
		})
	}
}

// A site of 20 units with 20,000 tags and 2,500 described names each stays well under the bound.
func TestIngestTakesALargeSite(t *testing.T) {
	if testing.Short() {
		t.Skip("some tens of megabytes")
	}
	r, main := newRepo(t, map[string]string{"units/u0/nautilus.yaml": "name: u0\n"})
	dir := export(t, r, main)
	var tags strings.Builder
	for i := range 20000 {
		fmt.Fprintf(&tags, "- {name: PUMP_%05d_SPEED, role: state, unit: rpm, desc: the speed of the pump as it is now}\n", i)
	}
	total := 0
	for i := range 20 {
		unit := fmt.Sprintf("units/u%d/", i)
		man := fmt.Sprintf("name: u%d\ntag-files: [tags.yaml]\ntag-meta:\n", i) + mapping(2500, "{ description: a pump }")
		write(t, dir, unit+"nautilus.yaml", man)
		write(t, dir, unit+"tags.yaml", tags.String())
		for _, s := range []string{man, tags.String()} {
			k, err := sensitive([]byte(s))
			if err != nil {
				t.Fatal(err)
			}
			total += weight([]byte(s), k)
		}
	}
	if total > DefaultMaxYAML*7/10 {
		t.Errorf("the site weighs %d of %d", total, DefaultMaxYAML)
	}
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil || len(ing.Refused) != 0 {
		t.Fatalf("%v, refused %+v", err, ing.Refused)
	}
}

// Pairs of keys alone are bounded too: a file that main has over them may not get more of them,
// though no mapping of it is past the bound on keys.
func TestIngestLetsOverFullPairsShrink(t *testing.T) {
	const p = "units/lift/nautilus.yaml"
	mappings := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "m%d:\n%s", i, mapping(9000, "1"))
		}
		return b.String()
	}
	for name, c := range map[string]struct {
		change  int
		refused bool
	}{"one mapping fewer, still over": {4, false}, "one more": {6, true}} {
		t.Run(name, func(t *testing.T) {
			r, main := newRepo(t, map[string]string{p: mappings(5)})
			dir := export(t, r, main)
			write(t, dir, p, mappings(c.change))
			ing, err := r.Ingest(ctx, id1, main, dir, nil)
			if err != nil || (len(ing.Refused) == 1) != c.refused {
				t.Errorf("%v, refused %+v", err, ing.Refused)
			}
		})
	}
}

// A file with large mappings weighs by their pairs of keys, which its size and nodes don't show.
func TestIngestWeighsPairsOfKeys(t *testing.T) {
	const p = "units/lift/nautilus.yaml"
	r, main := newRepo(t, map[string]string{p: "name: lift\n"})
	r.MaxYAML = 150000
	dir := export(t, r, main)
	write(t, dir, p, "m:\n"+mapping(5000, "1"))
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil || len(ing.Refused) != 1 || !strings.Contains(ing.Refused[0].Why, "together (a file weighs") {
		t.Errorf("%v, refused %+v", err, ing.Refused)
	}
}

// A file that has too many keys and, further on, one twice isn't said to be too much work.
func TestIngestSaysTheSameKeyOfAFileWithTooManyKeys(t *testing.T) {
	const p = "units/lift/nautilus.yaml"
	r, main := newRepo(t, map[string]string{p: "name: lift\n"})
	dir := export(t, r, main)
	write(t, dir, p, "m:\n"+mapping(10001, "1")+"n:\n  a: 1\n  a: 2\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	const want = "a unit YAML file that has the same key twice in one mapping"
	if err != nil || len(ing.Refused) != 1 || ing.Refused[0].Why != want {
		t.Errorf("%v, refused %+v", err, ing.Refused)
	}
}
