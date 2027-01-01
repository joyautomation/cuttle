package system

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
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
		{"an anchored run under it", doc(pump+`,{"id":"A","component":"Tank","x":-200,"y":80,"width":100},{"id":"B","component":"Tank","x":700,"y":80,"width":100}`,
			`{"points":[],"from":{"equip":"A"},"to":{"equip":"B"}}`), nil},
		{"an L across it", doc(pump, `{"points":[[145,0],[0,400]],"routing":"orthogonal"}`), nil},
		{"a diagonal through it", doc(pump, `{"points":[[0,0],[290,290]]}`), nil},
		{"an end of unknown size is not assumed large", doc(pump+`,{"id":"A","component":"Valve","x":0,"y":100},{"id":"B","component":"Tank","x":700,"y":80,"width":100}`,
			`{"points":[],"from":{"equip":"A"},"to":{"equip":"B"}}`), nil},
		{"between a tank and a point", doc(pump+`,{"id":"A","component":"Tank","x":-200,"y":80,"width":100}`,
			`{"points":[[500,145]],"from":{"equip":"A"}}`), nil},
		// Known, and accepted: the leg down from A is outside the gap to B.
		{"under a tank, on the leg down from it", doc(`{"id":"P","component":"Pump","x":105,"y":250,"width":90},`+
			`{"id":"A","component":"Tank","x":100,"y":0,"width":100},{"id":"B","component":"Tank","x":700,"y":500,"width":100}`,
			`{"points":[],"routing":"orthogonal","from":{"equip":"A","port":"bottom"},"to":{"equip":"B"}}`), []string{`pump "P"`}},
		{"equipment moved by its step", `{"units":[{"each":[1,2],"step":[0,300],"equipment":[{"id":"P{n}","component":"Pump","x":100,"y":100,"width":90}]}],` +
			`"pipes":[{"points":[[145,445]],"from":{"equip":"P1"}}]}`, nil},
		{"points moved by their step", `{"equipment":[{"id":"P","component":"Pump","x":100,"y":400,"width":90}],` +
			`"units":[{"each":[1,2],"step":[0,300],"pipes":[{"points":[[145,145]]}]}]}`, nil},
		{"to filled in", `{"equipment":[{"id":"P1","component":"Pump"},{"id":"P2","component":"Pump"}],` +
			`"units":[{"each":[1,2],"pipes":[{"to":{"equip":"P{n}"}}]}]}`, nil},
		{"a large number filled in", `{"units":[{"each":[1000001],"equipment":[{"id":"P{n}","component":"Pump"}]}],` +
			`"pipes":[{"from":{"equip":"P1000001"}}]}`, nil},
		{"no width is 120", doc(`{"id":"P","component":"Pump","x":100,"y":100}`, `{"points":[[210,145],[400,145]]}`), nil},
		{"width from props", doc(`{"id":"P","component":"Pump","x":100,"y":100,"props":{"width":300}}`, `{"points":[[400,145]]}`), nil},
		{"height from props", doc(`{"id":"P","component":"Pump","x":100,"y":100,"width":90,"props":{"height":300}}`, `{"points":[[145,400]]}`), nil},
		{"the unit's own drawing, no size", doc(`{"id":"V","component":"Valve","x":100,"y":100}`, far), nil},
		{"the unit's own drawing, sized", doc(`{"id":"V","component":"Valve","x":100,"y":100,"width":60}`, far), []string{`valve "V"`}},
		{"the kit's other pump", doc(`{"id":"P","component":"PeristalticPump","x":100,"y":100}`, far), []string{`pump "P"`}},
		{"the kit's other pump, piped", doc(`{"id":"P","component":"PeristalticPump","x":100,"y":100}`, `{"points":[[210,145],[400,145]]}`), nil},
		{"a copy of a pump", doc(`{"id":"P","component":"Dosing","x":100,"y":100}`, far), []string{`pump "P"`}},
		{"a copy of a pump, meant to stand alone", doc(`{"id":"P","component":"Dosing","x":100,"y":100,"ports":[]}`, far), nil},
		{"a copy of a tank", doc(`{"id":"P","component":"Silo","x":100,"y":100}`, far), nil},
		{"no more than 20 of a screen", `{"units":[{"each":[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20,21,22],"step":[0,200],` +
			`"equipment":[{"id":"P","component":"Pump","x":900}]}],"pipes":[{"points":[[0,0]]}]}`, slices.Repeat([]string{`pump "P"`}, 20)},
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
			write("units/u/a.mimic.json", sized(tc.doc))
			if strings.HasPrefix(tc.name, "the unit's own drawing") {
				write("units/u/hmi/src/lib/Valve.svelte", "<svg/>")
			}
			if strings.HasPrefix(tc.name, "a copy of ") {
				for name, like := range map[string]string{"Dosing": "PeristalticPump", "Silo": "Tank"} {
					write("units/u/hmi/src/lib/"+name+".svelte", "<svg/>")
					write("units/u/hmi/src/lib/"+name+".component.json", `{"like":"`+like+`"}`)
				}
			}
			// Left out, as naut leaves them out.
			for _, d := range []string{"build", "dist", "other"} {
				write("units/u/"+d+"/b.mimic.json", doc(pump, far))
			}
			write("units/u/other/nautilus.yaml", "name: other\n")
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

// The example's screen connects what it draws, and its units would pass as new ones.
func TestExampleScreenHasNoUnpipedSymbol(t *testing.T) {
	fs, err := CheckChange("../example/remote-fleet", Change{Added: []string{"scada", "well-1", "well-2", "booster-1"}, Unkept: map[string]Marks{}})
	if err != nil {
		t.Fatal(err)
	}
	var unkept []string
	for _, f := range fs {
		if f.ID == IDSetpoints && f.Warning { // its field units have no retain:, and the README says so
			unkept = append(unkept, f.Unit)
			continue
		}
		t.Errorf("%s", f)
	}
	if want := []string{"booster-1", "well-1", "well-2"}; !slices.Equal(unkept, want) {
		t.Errorf("setpoints that nothing keeps in %q, want %q", unkept, want)
	}
}

// The same through Check, from a file, and a screen just under the limits.
func TestCheckStaysSmallOnAHugeScreenFile(t *testing.T) {
	values := strings.Repeat("1,", 1998) + "1"
	points := strings.Repeat("[1,1],", 19999) + "[1,1]"
	dir := t.TempDir()
	for name, text := range map[string]string{
		"system.yaml":           "version: 1\ninstances:\n  - { name: a }\nassign:\n  - { unit: u, on: a }\n",
		"units/u/nautilus.yaml": "name: u\n",
		"units/u/a.mimic.json":  sized(`{"units":[{"each":[` + values + `],"pipes":[{"points":[` + points + `]}]}]}`),
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fs, err := Check(dir)
	runtime.ReadMemStats(&after)
	if err != nil || len(fs) != 0 {
		t.Fatal(fs, err)
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 64<<20 {
		t.Errorf("allocated %d bytes", n)
	}
}

// A small file can ask for far more than it holds. None of it is written out.
func TestCheckDoesNotWriteOutAHugeScreen(t *testing.T) {
	values := strings.Repeat("1,", 1998) + "1"
	points := strings.Repeat("[1,1],", 19999) + "[1,1]"
	long := strings.Repeat("x", 100_000)
	for name, unit := range map[string]string{
		"points":        `{"each":[` + values + `],"pipes":[{"points":[` + points + `]}]}`,
		"items":         `{"each":[` + values + `],"equipment":[{},{},{},{},{},{},{},{},{},{},{},{},{},{},{},{}]}`,
		"a long name":   `{"each":[` + values + `],"equipment":[{"id":"` + long + `{n}"}]}`,
		"a long value":  `{"each":["` + long + `"],"equipment":[{"id":"` + strings.Repeat("{n}", 100_000) + `"}]}`,
		"a filled name": `{"each":["` + long[:200] + `"],"equipment":[{"id":"` + strings.Repeat("{n}", 66) + `"}]}`,
		"not one value": `{"each":[{"a":1}],"equipment":[{"id":"{n}"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			var doc screenDoc
			text := `{"equipment":[{"id":"P","component":"Pump","x":900}],"pipes":[{"points":[[0,0]]}],"units":[` + unit + `]}`
			if err := json.Unmarshal([]byte(text), &doc); err != nil {
				t.Fatal(err)
			}
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, ok := doc.written()
			runtime.ReadMemStats(&after)
			if ok {
				t.Error("the screen was looked at")
			}
			if n := after.TotalAlloc - before.TotalAlloc; n > 4<<20 {
				t.Errorf("allocated %d bytes", n)
			}
		})
	}
}

// sized gives a screen the size that it needs to be drawn.
func sized(doc string) string {
	return strings.Replace(doc, "{", `{"canvas":{"width":800,"height":600},`, 1)
}
