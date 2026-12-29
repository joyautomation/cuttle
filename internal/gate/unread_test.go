package gate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A manifest that doesn't read is not one with no screen and no plant.
func TestAManifestThatDoesNotReadIsSaid(t *testing.T) {
	var b strings.Builder
	b.WriteString("plant: p.yaml\nm:\n")
	for i := range 10001 {
		fmt.Fprintf(&b, "  k%d: 1\n", i)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nautilus.yaml"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	what, fix, _ := hidesSource(dir, builtHMI)
	for _, s := range []string{what, fix, ownScreen(dir)} {
		if !strings.Contains(s, "nautilus.yaml") {
			t.Errorf("%q", s)
		}
	}
	if !strings.Contains(fix, "too many keys") {
		t.Errorf("%q", fix)
	}
	if what, _, _ := hidesSource(t.TempDir(), builtHMI); what != "" || ownScreen(t.TempDir()) != "" {
		t.Errorf("with no manifest: %q", what)
	}
}

func TestTheGateReadsAManifestKeyedByTag(t *testing.T) {
	var b strings.Builder
	b.WriteString("plant: p.yaml\ntag-meta:\n")
	for i := range 2500 {
		fmt.Fprintf(&b, "  k%d: { description: a pump }\n", i)
	}
	b.WriteString("target:\n  logix:\n    definitions:\n      tags:\n")
	for i := range 5000 {
		fmt.Fprintf(&b, "        k%d: a\n", i)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nautilus.yaml"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if m, err := readScreenKeys(dir); err != nil || m.Plant != "p.yaml" {
		t.Errorf("%v, plant %q", err, m.Plant)
	}
}
