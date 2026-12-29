package gitws

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestOutputs(t *testing.T) {
	r, main := newRepo(t, map[string]string{
		"units/tag/nautilus.yaml":     "tags:\n  - { name: Run, role: output, type: BOOL }\n",
		"units/upper/nautilus.yaml":   "tags: [{ name: Run, Role: Output }]\n",
		"units/file/tags/more.yml":    "- { name: Run, role: output }\n",
		"units/field/field.yaml":      "a: 1\n---\ntags: [{ role: output }]\n",
		"units/merge/nautilus.yaml":   "o: &o { role: output }\ntags:\n  - { <<: *o, name: Run }\n",
		"units/row/io.yaml":           "signals:\n  - { signal: P.Run, kind: DO, at: P }\n",
		"units/group/io.yaml":         "modules:\n  - { id: RIO, groups: { AO: { channels: 2 } } }\n",
		"units/none/nautilus.yaml":    "name: output\ntags: [{ name: output, role: state, desc: 'role: output' }, { name: DO, role: input }]\n",
		"units/none/io.yaml":          "signals: [{ signal: P.Run, kind: DI }]\n",
		"units/suite/nautilus.yaml":   "name: suite\n",
		"units/suite/suite_test.yaml": "tests: [{ role: output }]\n",
		"system.yaml":                 "role: output\n",
	})
	got, err := r.Declared(ctx, main)
	if want := []string{"field", "file", "group", "merge", "row", "tag", "upper"}; err != nil || !slices.Equal(got.Outputs, want) || got.TagFiles != nil || got.Unclear != nil {
		t.Errorf("%v %v, want %v", got, err, want)
	}
	if _, err := r.Declared(ctx, "--help"); err == nil {
		t.Error("an argument that is no commit")
	}
}

// A file that a manifest names under tag-files is read whatever its name. What can't be read
// makes its unit unclear.
func TestDeclaredTagFiles(t *testing.T) {
	const o = "- { name: Run, role: output }\n"
	r, main := newRepo(t, map[string]string{
		"units/odd/nautilus.yaml":        "tag-files: [tags/out.tags, ./notes.md]\n",
		"units/odd/tags/out.tags":        o,
		"units/odd/notes.md":             "- { name: P, role: state }\n",
		"units/suite/nautilus.yaml":      "tag-files:\n  - x_test.yaml\n",
		"units/suite/x_test.yaml":        o,
		"units/alias/nautilus.yaml":      "x: &l [a.txt]\ntag-files: *l\n",
		"units/alias/a.txt":              o,
		"units/plain/nautilus.yaml":      "tag-files: [tags.yaml]\n",
		"units/plain/tags.yaml":          "- { name: P, role: state }\n",
		"units/unnamed/nautilus.yaml":    "name: a\ntag-files:\n",
		"units/unnamed/out.tags":         o,
		"units/unnamed/hmi/broken.yaml":  "a: [\n",
		"units/gone/nautilus.yaml":       "tag-files: [gone.yaml]\n",
		"units/outside/nautilus.yaml":    "tag-files: [../odd/tags/out.tags]\n",
		"units/broken/nautilus.yaml":     "tag-files: [t.txt]\n",
		"units/broken/t.txt":             "a: [\n",
		"units/brokenyaml/nautilus.yaml": "tag-files: [tags/t.yaml]\n",
		"units/brokenyaml/tags/t.yaml":   "a: [\n",
		"units/manifest/nautilus.yaml":   "tags: [\n",
		"units/shape/nautilus.yaml":      "tag-files: { a: b }\n",
	})
	got, err := r.Declared(ctx, main)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"alias", "odd", "suite"}; !slices.Equal(got.Outputs, want) {
		t.Errorf("outputs %v, want %v", got.Outputs, want)
	}
	if want := []string{"units/alias/a.txt", "units/broken/t.txt", "units/brokenyaml/tags/t.yaml", "units/odd/notes.md", "units/odd/tags/out.tags", "units/plain/tags.yaml", "units/suite/x_test.yaml"}; !slices.Equal(got.TagFiles, want) {
		t.Errorf("tag files %v, want %v", got.TagFiles, want)
	}
	if want := []string{"broken", "brokenyaml", "gone", "manifest", "outside", "shape"}; !slices.Equal(got.Unclear, want) {
		t.Errorf("unclear %v, want %v", got.Unclear, want)
	}
}

// Aliases make a small file long: what is taken of it, and the work, stay small. The unit is
// unclear, never one without outputs. Without the bounds the first one takes many gigabytes.
func TestDeclaredIsBounded(t *testing.T) {
	names := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "f%d,", i)
		}
		return "[" + b.String() + "]"
	}
	nest := "a0: &a0 { x: 1 }\n"
	for i := 1; i < 12; i++ {
		nest += fmt.Sprintf("a%d: &a%d [%s]\n", i, i, strings.Repeat(fmt.Sprintf("*a%d,", i-1), 10))
	}
	for name, c := range map[string]struct {
		file    string
		unclear bool
	}{
		"a list many times":       {"l: &l " + names(10000) + "\n" + strings.Repeat("tag-files: *l\n", 10000), true},
		"a short list many times": {"l: &l " + names(900) + "\n" + strings.Repeat("tag-files: *l\n", 10000), true},
		"a long name many times":  {"n: &n " + strings.Repeat("n", 200000) + "\ntag-files: [" + strings.Repeat("*n,", 50000) + "]\n", true},
		"a long value many times": {"n: &n " + strings.Repeat("N", 200000) + "\nm:\n" + strings.Repeat("  - role: *n\n", 50000), true},
		"nested":                  {nest, true},
		"merged":                  {"m: &m { l: " + names(10000) + " }\nx:\n" + strings.Repeat("  - { <<: *m }\n", 10000), true},
		"too many names":          {"tag-files: " + names(maxTagFiles+1) + "\n", true},
		"a big file, and no bomb": {strings.Repeat("- { name: P, role: state, type: BOOL }\n", 20000), false},
	} {
		t.Run(name, func(t *testing.T) {
			r, main := newRepo(t, map[string]string{"units/lift/nautilus.yaml": "tag-files: [t.txt]\n", "units/lift/t.txt": c.file})
			var a, b runtime.MemStats
			runtime.ReadMemStats(&a)
			got, err := r.Declared(ctx, main)
			runtime.ReadMemStats(&b)
			if err != nil || slices.Equal(got.Unclear, []string{"lift"}) != c.unclear || got.Outputs != nil {
				t.Errorf("%+v %v", got, err)
			}
			mb := (b.TotalAlloc - a.TotalAlloc) >> 20
			t.Logf("%d MB allocated in all", mb)
			if mb > 1024 {
				t.Errorf("%d MB allocated for a file of %d KB", mb, len(c.file)>>10)
			}
		})
	}
}

// A manifest that is a link isn't read.
func TestDeclaredLink(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/lift/real.txt": "name: lift\n", "units/well/nautilus.yaml": "name: well\n"})
	main = seed(t, r, main, nil, map[string]entry{"units/lift/nautilus.yaml": {mode: "120000", oid: writeBlobT(t, r, "real.txt")}})
	if got, err := r.Declared(ctx, main); err != nil || !slices.Equal(got.Unclear, []string{"lift"}) {
		t.Errorf("%+v %v", got, err)
	}
}
