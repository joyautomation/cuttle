package system

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestReaders(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		unit  string
		want  []string
		sure  bool
	}{
		"an import in the field":      {goodRepo(), "prod", []string{"cons"}, true},
		"it reads, and nobody reads":  {goodRepo(), "cons", nil, true},
		"no such unit":                {goodRepo(), "gone", nil, true},
		"publishes in the field only": {fieldPublisher(), "prod", []string{"cons"}, true},
		"another group": {with(func(m map[string]string) {
			m["units/cons/sparkplug_manifest.yaml"] = "group: Air\ntags: [{node: Well1, metric: Level}]\n"
		}), "prod", nil, true},
		"another node": {with(func(m map[string]string) {
			m["units/cons/sparkplug_manifest.yaml"] = "group: Water\ntags: [{node: Well2, metric: Level}]\n"
		}), "prod", nil, true},
		"a tag that isn't there": {with(func(m map[string]string) {
			m["units/cons/sparkplug_manifest.yaml"] = "group: Water\ntags: [{node: Well1, metric: Nix}]\n"
		}), "prod", []string{"cons"}, true},
		"itself": {with(func(m map[string]string) {
			m["units/prod/field.yaml"] = consField
			m["units/prod/sparkplug_manifest.yaml"] = consMan
		}), "prod", []string{"cons"}, true},
		"two": {with(func(m map[string]string) {
			m["units/a/nautilus.yaml"], m["units/a/field.yaml"], m["units/a/sparkplug_manifest.yaml"] = "name: a\n", consField, consMan
		}), "prod", []string{"a", "cons"}, true},
		"one that can't be read":   {with(func(m map[string]string) { m["units/bad/nautilus.yaml"] = "{" }), "prod", []string{"cons"}, false},
		"an import without a file": {with(func(m map[string]string) { delete(m, "units/cons/sparkplug_manifest.yaml") }), "prod", nil, false},
		"an import without a group": {with(func(m map[string]string) {
			m["units/cons/field.yaml"] = "driver: {type: sparkplug-host, manifest: sparkplug_manifest.yaml}\n"
		}), "prod", nil, false},
		"it has no node, and an import names none": {with(func(m map[string]string) {
			m["units/quiet/nautilus.yaml"] = "name: quiet\n"
			m["units/cons/field.yaml"] = "driver: {type: sparkplug-host, group-ids: [Water, Air], manifest: sparkplug_manifest.yaml}\n"
			m["units/cons/sparkplug_manifest.yaml"] = "tags: [{metric: Level}]\n"
		}), "quiet", nil, true},
		"more errors than are kept": {with(func(m map[string]string) {
			m["units/noisy/nautilus.yaml"] = "name: noisy\ndrivers: [" + strings.Repeat("1, ", maxFindings+1) + "]\n"
		}), "prod", []string{"cons"}, false},
		"more warnings than are kept": {with(func(m map[string]string) {
			var tags strings.Builder
			for i := range maxFindings + 1 {
				fmt.Fprintf(&tags, "  - {name: T%d, role: input}\n", i)
			}
			m["units/noisy/nautilus.yaml"] = "name: noisy\ndriver: {type: memory}\ntags:\n" + tags.String()
		}), "prod", []string{"cons"}, true},
		"an import by OPC UA": {with(func(m map[string]string) { m["units/cons/field.yaml"] = "driver: {type: opcua-client}\n" }), "prod", nil, false},
	} {
		got, sure, err := Readers(repo(t, c.files), c.unit)
		if err != nil || sure != c.sure || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, sure %v, %v", name, got, sure, err)
		}
	}
	if _, _, err := Readers(t.TempDir()+"/none", "prod"); err == nil {
		t.Error("no repo, and no error")
	}
}
