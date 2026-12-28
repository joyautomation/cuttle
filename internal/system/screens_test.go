package system

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCheckWarnsOfAPumpWithoutPipes(t *testing.T) {
	// A pump P at 100,100 to 190,190, and a pipe that doesn't meet it.
	const pump = `{"id":"P","component":"Pump","x":100,"y":100,"width":90}`
	const far = `{"points":[[400,400],[500,400]]}`
	doc := func(eq string, pipes ...string) string {
		return `{"equipment":[` + eq + `],"pipes":[` + strings.Join(pipes, ",") + `]}`
	}
	for _, tc := range []struct {
		name, doc string
		want      []string // the symbols warned of
	}{
		{"beside the pipes", doc(pump, far), []string{`pump "P"`}},
		{"a valve", doc(`{"id":"V","component":"Valve","x":100,"y":100,"width":60}`, far), []string{`valve "V"`}},
		{"no pipes", doc(pump), nil},
		{"not a pump or valve", doc(`{"id":"T","component":"Tank","x":100,"y":100,"width":90}`, far), nil},
		{"declared without ports", doc(`{"id":"P","component":"Pump","x":100,"y":100,"ports":[]}`, far), nil},
		{"from names it", doc(pump, `{"points":[],"from":{"equip":"P","port":"out"}}`), nil},
		{"to names it", doc(pump, `{"points":[[0,0]],"to":{"equip":"P","port":"in"}}`), nil},
		{"tees into another pipe", doc(pump, `{"points":[[400,400]],"from":{"pipe":"x"}}`), []string{`pump "P"`}},
		{"an end near its edge", doc(pump, `{"points":[[0,145],[92,145]]}`), nil},
		{"an end short of it", doc(pump, `{"points":[[0,145],[80,145]]}`), []string{`pump "P"`}},
		{"a bend on it", doc(pump, `{"points":[[0,0],[140,140],[500,0]]}`), nil},
		{"a run through it", doc(pump, `{"points":[[0,145],[500,145]]}`), nil},
		{"an anchored end is not a stored point", doc(pump, `{"points":[[140,140],[500,140]],"from":{"equip":"T"}}`), nil},
		{"repeated, one left out", `{"units":[{"each":[1,2],"step":[300,0],"equipment":[{"id":"P{n}","component":"Pump","x":100,"y":100,"width":90}]}],` +
			`"pipes":[{"points":[],"from":{"equip":"P1","port":"out"}}]}`, []string{`pump "P2"`}},
		{"pipes repeated too", `{"equipment":[{"id":"Pa","component":"Pump"}],"units":[{"each":["a"],"as":"s","pipes":[{"from":{"equip":"P{s}"}}]}]}`, nil},
		{"not JSON", `{`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, text string) {
				p := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write("system.yaml", "version: 1\ninstances:\n  - { name: a }\nassign:\n  - { unit: u, on: a }\n")
			write("units/u/nautilus.yaml", "name: u\n")
			write("units/u/a.mimic.json", tc.doc)
			fs, err := Check(dir)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, f := range fs {
				if f.ID != IDScreenPipe || !f.Warning || f.File != "units/u/a.mimic.json" {
					t.Fatalf("unexpected finding: %s", f)
				}
				got = append(got, f.Message[:strings.Index(f.Message, " has no")])
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("warned of %q, want %q", got, tc.want)
			}
		})
	}
}

// The example's screen connects what it draws.
func TestExampleScreenHasNoUnpipedSymbol(t *testing.T) {
	fs, err := Check("../example/remote-fleet")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fs {
		t.Errorf("%s", f)
	}
}
