package system

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// drawnUnit writes a plant of one unit with these files and checks it.
func drawnUnit(t *testing.T, files map[string]string) (out []string) {
	t.Helper()
	dir := t.TempDir()
	all := map[string]string{
		"system.yaml":           "version: 1\ninstances:\n  - { name: a }\nassign:\n  - { unit: u, on: a }\n",
		"units/u/nautilus.yaml": "name: u\n",
	}
	for n, text := range files {
		all["units/u/"+n] = text
	}
	for n, text := range all {
		p := filepath.Join(dir, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fs, err := Check(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fs {
		level := "error"
		if f.Warning {
			level = "warning"
		}
		out = append(out, fmt.Sprintf("%s %s %s: %s", level, f.ID, strings.TrimPrefix(f.File, "units/u/"), f.Message))
	}
	return out
}

func TestAScreenNeedsACanvas(t *testing.T) {
	const lines = `Write the drawing's size at the top of the file: "canvas": { "width": `
	for _, tc := range []struct {
		name, doc, says, size string // says "" for a screen that passes
	}{
		{"sized", `{"canvas":{"width":800,"height":600}}`, "", ""},
		{"a fraction", `{"canvas":{"width":0.5,"height":600}}`, "", ""},
		{"none", `{}`, `the screen has no "canvas"`, `1600, "height": 900 }`},
		{"beside it", `{"width":1880,"height":1000}`, `the screen has no "canvas"`, `1880, "height": 1000 } (move "width" and "height" into it)`},
		{"one beside it", `{"canvas":{"width":700},"height":500}`, `needs a "width" and a "height"`, `700, "height": 500 } (move`},
		{"null", `{"canvas":null}`, `needs`, `1600, "height": 900 }`},
		{"empty", `{"canvas":{}}`, `needs`, `1600, "height": 900 }`},
		{"a list", `{"canvas":[800,600]}`, `needs`, `1600`},
		{"no height", `{"canvas":{"width":800}}`, `needs`, `800, "height": 900 }`},
		{"no width", `{"canvas":{"height":600}}`, `needs`, `1600, "height": 600 }`},
		{"nothing wide", `{"canvas":{"width":0,"height":600}}`, `needs`, `1600, "height": 600 }`},
		{"below 0", `{"canvas":{"width":800,"height":-600}}`, `needs`, `800, "height": 900 }`},
		{"as text", `{"canvas":{"width":"800","height":600}}`, `needs`, `1600, "height": 600 }`},
		{"another case", `{"Canvas":{"width":800,"height":600}}`, `no "canvas"`, `1600`},
		{"keys in another case", `{"canvas":{"Width":800,"Height":600}}`, `needs`, `1600`},
		{"not JSON", `{`, "", ""},
		{"not an object", `[]`, "", ""},
		{"null file", `null`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := drawnUnit(t, map[string]string{"a.mimic.json": tc.doc})
			if tc.says == "" {
				if len(got) != 0 {
					t.Fatal(got)
				}
				return
			}
			if len(got) != 1 || !strings.HasPrefix(got[0], "error cuttle/screen-canvas a.mimic.json: ") ||
				!strings.Contains(got[0], tc.says) || !strings.Contains(got[0], lines+tc.size) {
				t.Fatalf("got %q", got)
			}
		})
	}
	// An app of the unit's own can give <Mimic> a size, so there it only warns.
	got := drawnUnit(t, map[string]string{"a.mimic.json": `{}`, "hmi/src/routes/+page.svelte": ""})
	if len(got) != 1 || !strings.HasPrefix(got[0], "warning cuttle/screen-canvas ") || !strings.Contains(got[0], "unless the app gives") {
		t.Fatalf("got %q", got)
	}
}

// meter is a screen with one component of the unit's own and a pipe on its port "right".
func meter(equipment, pipes string) string {
	return `{"canvas":{"width":800,"height":600},"equipment":[` + equipment + `],"pipes":[` + pipes + `]}`
}

const (
	fm    = `{"id":"FT","component":"Meter","x":100,"y":100,"width":80,"height":48}`
	toFM  = `{"from":{"equip":"FT","port":"right"},"to":{"equip":"T","port":"left"}}`
	sideP = `{"ports":[{"name":"right","x":%g,"y":%g}]}`
)

func TestAPortIsAFractionOfItsBox(t *testing.T) {
	side := func(x, y float64) string { return fmt.Sprintf(sideP, x, y) }
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string // a part of each finding
	}{
		{"fractions", map[string]string{"Meter.component.json": side(1, 0.5), "a.mimic.json": meter(fm, toFM)}, nil},
		{"pixels", map[string]string{"Meter.component.json": side(80, 24), "a.mimic.json": meter(fm, toFM)},
			[]string{`error cuttle/screen-port Meter.component.json: port "right" of Meter has x 80 and y 24, `,
				`write "x": 1 (80 of a width of 80) and "y": 0.5 (24 of a height of 48)`}},
		{"one of the two", map[string]string{"Meter.component.json": side(1, 24), "a.mimic.json": meter(fm, toFM)},
			[]string{`has y 24, `, `write "y": 0.5 (24 of a height of 48)`}},
		{"the size from the component's file", map[string]string{"Meter.component.json": `{"width":160,"height":40,"ports":[{"name":"right","x":80,"y":0}]}`,
			"a.mimic.json": meter(`{"id":"FT","component":"Meter"}`, toFM)}, []string{`write "x": 0.5 (80 of a width of 160, as the component file gives it)`}},
		{"no size", map[string]string{"Meter.component.json": side(80, 0), "a.mimic.json": meter(`{"id":"FT","component":"Meter"}`, toFM)},
			[]string{`error `, `divide each pixel position by the box's width`}},
		{"past the box's size", map[string]string{"Meter.component.json": side(200, 0), "a.mimic.json": meter(fm, toFM)},
			[]string{`error `, `divide each pixel position`}},
		{"a stub", map[string]string{"Meter.component.json": side(1.25, 0.5), "a.mimic.json": meter(fm, toFM)},
			[]string{`warning cuttle/screen-port Meter.component.json: port "right" of Meter has x 1.25, outside`}},
		{"as far as can be meant", map[string]string{"Meter.component.json": side(2, -1), "a.mimic.json": meter(fm, toFM)}, []string{`warning `}},
		{"farther right", map[string]string{"Meter.component.json": side(2.01, 0), "a.mimic.json": meter(fm, toFM)}, []string{`error `}},
		{"farther up", map[string]string{"Meter.component.json": side(0, -1.01), "a.mimic.json": meter(fm, toFM)}, []string{`error `}},
		{"no pipe on it", map[string]string{"Meter.component.json": side(80, 24), "a.mimic.json": meter(fm, ``)}, []string{`warning `}},
		{"no screen uses it", map[string]string{"Meter.component.json": side(80, 24)}, []string{`warning cuttle/screen-port Meter.component.json`}},
		{"a pipe's other end", map[string]string{"Meter.component.json": side(80, 24), "a.mimic.json": meter(fm, `{"to":{"equip":"FT","port":"right"}}`)}, []string{`error `}},
		{"a part of the drawing", map[string]string{"Meter.component.json": `{"ports":[{"name":"right","x":80,"y":0,"part":"body"}]}`,
			"a.mimic.json": meter(fm, toFM)}, []string{`warning `}},
		{"the symbol's own ports", map[string]string{"Meter.component.json": side(1, 0.5),
			"a.mimic.json": meter(`{"id":"FT","component":"Meter","width":80,"height":48,"ports":[{"name":"right","x":80,"y":24}]}`, toFM)},
			[]string{`error cuttle/screen-port a.mimic.json: port "right" of Meter "FT" has x 80`, `write "x": 1`}},
		{"its own ports win", map[string]string{"Meter.component.json": side(80, 24),
			"a.mimic.json": meter(`{"id":"FT","component":"Meter","ports":[{"name":"right","x":1,"y":0.5}]}`, toFM)},
			[]string{`warning cuttle/screen-port Meter.component.json`}},
		{"the kit's own", map[string]string{"Pump.component.json": side(80, 24),
			"a.mimic.json": meter(`{"id":"FT","component":"Pump","x":100,"y":100}`, toFM)}, nil},
		{"the shorter path wins", map[string]string{"hmi/src/lib/Meter.component.json": side(80, 24), "Meter.component.json": side(1, 0.5),
			"a.mimic.json": meter(fm, toFM)}, nil},
		{"repeated", map[string]string{"Meter.component.json": side(80, 24), "a.mimic.json": `{"canvas":{"width":800,"height":600},"units":[{"each":[1,2],"step":[0,100],` +
			`"equipment":[{"id":"FT{n}","component":"Meter","width":80,"height":48}],"pipes":[{"from":{"equip":"FT{n}","port":"{n}"}}]}]}`}, []string{`warning `}},
		{"a port named by the copy", map[string]string{"Meter.component.json": `{"ports":[{"name":"p2","x":80,"y":0}]}`,
			"a.mimic.json": `{"canvas":{"width":800,"height":600},"units":[{"each":[1,2],"equipment":[{"id":"FT{n}","component":"Meter"}],` +
				`"pipes":[{"from":{"equip":"FT{n}","port":"p{n}"}}]}]}`}, []string{`error `}},
		{"two screens, said once", map[string]string{"Meter.component.json": side(80, 24), "a.mimic.json": meter(fm, ``), "b.mimic.json": meter(fm, toFM)},
			[]string{`error `}},
		{"not JSON", map[string]string{"Meter.component.json": `{`, "a.mimic.json": meter(fm, toFM)}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := drawnUnit(t, tc.files)
			got = slices.DeleteFunc(got, func(s string) bool { return strings.Contains(s, IDScreenPipe) })
			if len(tc.want) == 0 {
				if len(got) != 0 {
					t.Fatal(got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("got %d findings: %q", len(got), got)
			}
			for _, w := range tc.want {
				if !strings.Contains(got[0], w) {
					t.Errorf("no %q in %q", w, got[0])
				}
			}
		})
	}
}

// The ports that are said are bounded, and one that a pipe runs off is said among any number.
func TestBadPortsAreBounded(t *testing.T) {
	var ports []map[string]any
	for i := range 500 {
		ports = append(ports, map[string]any{"name": "p" + strconv.Itoa(i), "x": 1.5, "y": 0})
	}
	ports = append(ports, map[string]any{"name": "right", "x": 80, "y": 0})
	side, err := json.Marshal(map[string]any{"ports": ports})
	if err != nil {
		t.Fatal(err)
	}
	got := drawnUnit(t, map[string]string{"Meter.component.json": string(side), "a.mimic.json": meter(fm, toFM)})
	errors := 0
	for _, g := range got {
		if strings.HasPrefix(g, "error ") {
			errors++
		}
	}
	if len(got) != maxBadPorts+1 || errors != 1 {
		t.Errorf("%d findings, %d errors", len(got), errors)
	}
}
