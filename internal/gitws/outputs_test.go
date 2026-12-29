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
	got, err := r.Outputs(ctx, main)
	if want := []string{"field", "file", "group", "merge", "row", "tag", "upper"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("%v %v, want %v", got, err, want)
	}
	if _, err := r.Outputs(ctx, "--help"); err == nil {
		t.Error("an argument that is no commit")
	}
}
