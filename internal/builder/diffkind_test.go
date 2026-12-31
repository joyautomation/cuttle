package builder

import "testing"

// The old folders decide, whatever is in them; elsewhere in a unit a file goes by what it is.
func TestDiffKind(t *testing.T) {
	for p, want := range map[string]string{
		"units/u/programs/main.st": "logic", "units/u/programs/x.mimic.json": "logic", "units/u/programs/notes.md": "logic",
		"units/u/hmi/x.mimic.json": "screens", "units/u/hmi/x.st": "screens", "units/u/hmi/src/+page.svelte": "screens",
		"units/u/tests/t.st": "tests", "units/u/tests/data.csv": "tests",
		"units/u/main.st": "logic", "units/u/seal.ld": "logic", "units/u/x.fbd": "logic", "units/u/seq.sfc": "logic",
		"units/u/MAIN.ST": "logic", "units/u/lib/pump.st": "logic", "units/u/lib/deep/pump.fbd": "logic",
		"units/u/tank.mimic.json": "screens", "units/u/drawings/tank.mimic.json": "screens",
		"units/u/u_test.yaml": "tests", "units/u/deep/u_test.yaml": "tests", "units/u/hmi/u_test.yaml": "tests",
		"units/u/nautilus.yaml": "config", "units/u/tags/more.yaml": "config", "units/u/mimic.json": "config",
		"units/u/main.st.bak": "config", "units/u/st": "config", "units/u/hmi": "config", "units/u/x.json": "config",
		"system.yaml": "system", "main.st": "system", "shared/x.mimic.json": "system", "units/main.st": "system",
	} {
		if got := DiffKind(p); got != want {
			t.Errorf("%s: %s, want %s", p, got, want)
		}
	}
}
