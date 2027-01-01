package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const linksOfScada = "reads:\n  - from: well\n    prefix: W\n    tags: [{ tag: Level, type: LREAL }]\n"

// A stand-in for naut's import: what it makes is the site list that it got.
const importer = `#!/bin/sh
[ "$1 $2" = "sparkplug import" ] || exit 3
mkdir -p tags; cat sites.yaml > sparkplug_manifest.yaml; echo 'TYPE END_TYPE' > sparkplug_types.st; echo '[]' > tags/links.yaml
`

func TestCuttleLinks(t *testing.T) {
	d := t.TempDir()
	udir := filepath.Join(d, "units", "scada")
	if err := os.MkdirAll(udir, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(p, s string, mode os.FileMode) string {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	naut := put(filepath.Join(d, "naut"), importer, 0o755)
	runs := func(code int, says string) {
		t.Helper()
		got, out := printed(t, func() int { return makeLinks(d, naut) })
		if got != code || !strings.Contains(out, says) {
			t.Errorf("exit %d, want %d with %q: %s", got, code, says, out)
		}
	}
	runs(0, "nothing to make")
	put(filepath.Join(udir, "nautilus.yaml"), "name: scada\n", 0o644)
	at := put(filepath.Join(udir, "links.yaml"), linksOfScada, 0o644)
	runs(0, "units/scada: made links_manifest.yaml, links_types.st, tags/links.yaml")
	runs(0, "units/scada: its files are as links.yaml says")
	put(filepath.Join(udir, "tags", "links.yaml"), "mine\n", 0o644)
	runs(0, "units/scada: made tags/links.yaml")
	put(at, "reads: 3\n", 0o644)
	runs(1, "units/scada/links.yaml: ")
	put(at, "", 0o644)
	runs(1, "is empty: write reads: []")
	put(at, "reads: []\n", 0o644)
	runs(0, "units/scada reads nothing: took links.yaml and the files made from it away")
	var left []string
	filepath.Walk(udir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			left = append(left, filepath.Base(p))
		}
		return err
	})
	if len(left) != 1 || left[0] != "nautilus.yaml" {
		t.Errorf("left: %q", left)
	}
	if code, out := printed(t, func() int { return runLinks([]string{"units/scada"}) }); code != 2 || !strings.Contains(out, "with nothing after it") {
		t.Errorf("%d: %s", code, out)
	}
}
