package gitws

import (
	"slices"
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
