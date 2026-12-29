package gitws

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIngestBoundsTheKeysOfAMapping(t *testing.T) {
	const p = "units/lift/nautilus.yaml"
	var b strings.Builder
	b.WriteString("x:\n")
	for i := range 2001 {
		fmt.Fprintf(&b, "  k%d: 1\n", i)
	}
	r, main := newRepo(t, map[string]string{p: "name: lift\n"})
	dir := export(t, r, main)
	write(t, dir, p, b.String())
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	const want = "a unit YAML file that has too many keys in one mapping, or in several large ones (2,000 in one is the most)"
	if len(ing.Refused) != 1 || ing.Refused[0].Why != want {
		t.Errorf("refused %+v", ing.Refused)
	}
}

// The units' YAML files together have a bound, and a main that is past it already can still be
// changed by what doesn't make it larger.
func TestIngestBoundsTheUnitsYAMLTogether(t *testing.T) {
	line := func(n int) string { return "# " + strings.Repeat("x", n-3) + "\n" }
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
				if !strings.Contains(x.Why, "MiB together") {
					t.Errorf("%q", x.Why)
				}
			}
		})
	}
}

// What counts is the tree that would result, and the work of reading a file, not its bytes alone.
func TestIngestWeighsTheUnitsYAML(t *testing.T) {
	line := func(n int) string { return "# " + strings.Repeat("x", n-3) + "\n" }
	const a, b, c = "units/a/nautilus.yaml", "units/b/nautilus.yaml", "units/c/nautilus.yaml"
	dense := "a: &a [" + strings.Repeat("x,", 1000) + "]\nl: [" + strings.Repeat("*a,", 100) + "]\n"
	for name, x := range map[string]struct {
		max     int64
		change  map[string]string
		refused []string
	}{
		// Main keeps what it has of a file whose change is refused.
		"refused files keep main's": {2 << 20, map[string]string{a: "x: [", b: "x: [", c: line(900)}, []string{"parse", "parse", "together"}},
		"refused files count":       {1000, map[string]string{a: "x: [", c: line(50)}, []string{"parse", "together"}},
		"small and dense":           {300000, map[string]string{c: dense}, []string{"together"}},
		"small and dense, room":     {500000, map[string]string{c: dense}, nil},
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
	line := func(n int) string { return "# " + strings.Repeat("x", n-3) + "\n" }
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
