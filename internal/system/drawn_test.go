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
		{"the kit's own PeristalticPump", map[string]string{"PeristalticPump.component.json": side(80, 24),
			"a.mimic.json": meter(`{"id":"FT","component":"PeristalticPump","x":100,"y":100}`, toFM)}, nil},
		{"the kit's own Motor", map[string]string{"Motor.component.json": side(80, 24),
			"a.mimic.json": meter(`{"id":"FT","component":"Motor","x":100,"y":100}`, toFM)}, nil},
		{"the kit's own Conveyor", map[string]string{"Conveyor.component.json": side(80, 24),
			"a.mimic.json": meter(`{"id":"FT","component":"Conveyor","x":100,"y":100}`, toFM)}, nil},
		{"the kit's own Loop", map[string]string{"Loop.component.json": side(80, 24),
			"a.mimic.json": meter(`{"id":"FT","component":"Loop","x":100,"y":100}`, toFM)}, nil},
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
		{"the file's size before a symbol's", map[string]string{"Meter.component.json": `{"width":160,"height":48,"ports":[{"name":"right","x":160,"y":24}]}`,
			"a.mimic.json": meter(`{"id":"A","component":"Meter","width":640,"height":96},`+`{"id":"FT","component":"Meter","width":160,"height":48}`, toFM)},
			[]string{`write "x": 1 (160 of a width of 160, as the component file gives it) and "y": 0.5 (24 of a height of 48, as`}},
		{"the file's size on a larger symbol", map[string]string{"Meter.component.json": `{"width":160,"height":48,"ports":[{"name":"right","x":80,"y":24}]}`,
			"a.mimic.json": meter(`{"id":"FT","component":"Meter","width":320,"height":96}`, toFM)}, []string{`write "x": 0.5 `, `and "y": 0.5 `}},
		{"symbols of two sizes", map[string]string{"Meter.component.json": side(80, 24),
			"a.mimic.json": meter(fm+`,{"id":"B","component":"Meter","width":160,"height":48}`, toFM)},
			[]string{`error `, `divide each pixel position`}},
		{"symbols of two sizes, the other first", map[string]string{"Meter.component.json": side(80, 24),
			"a.mimic.json": meter(`{"id":"B","component":"Meter","width":160,"height":48},`+fm, toFM)},
			[]string{`error `, `divide each pixel position`}},
		{"a symbol with no size", map[string]string{"Meter.component.json": side(80, 24),
			"a.mimic.json": meter(`{"id":"B","component":"Meter"},`+fm, toFM)}, []string{`error `, `divide each pixel position`}},
		{"the first of a name counts", map[string]string{"Meter.component.json": `{"ports":[{"name":"right","x":1,"y":0.5},{"name":"right","x":80,"y":24}]}`,
			"a.mimic.json": meter(fm, toFM)}, nil},
		{"the first of a name, as text", map[string]string{"Meter.component.json": `{"ports":[{"name":"right","x":"1","y":0},{"name":"right","x":80,"y":24}]}`,
			"a.mimic.json": meter(fm, toFM)}, nil},
		{"an empty list of its own", map[string]string{"Meter.component.json": side(80, 24),
			"a.mimic.json": meter(`{"id":"FT","component":"Meter","width":80,"height":48,"ports":[]}`, toFM)},
			[]string{`warning cuttle/screen-port Meter.component.json`}},
		{"its own port named by the copy", map[string]string{"a.mimic.json": `{"canvas":{"width":800,"height":600},"units":[{"each":[2],"equipment":` +
			`[{"id":"FT{n}","component":"Meter","width":80,"height":48,"ports":[{"name":"p{n}","x":80,"y":24}]}],"pipes":[{"from":{"equip":"FT{n}","port":"p{n}"}}]}]}`},
			[]string{`error cuttle/screen-port a.mimic.json: port "p2" of Meter "FT2"`, `write "x": 1`}},
		{"a component named by the copy", map[string]string{"Meter.component.json": side(80, 24), "a.mimic.json": `{"canvas":{"width":800,"height":600},"units":[{"each":["Meter"],"equipment":` +
			`[{"id":"FT","component":"{n}","width":80,"height":48}],"pipes":[{"from":{"equip":"FT","port":"right"}}]}]}`}, []string{`error `, `write "x": 1`}},
		{"one name once filled", map[string]string{"a.mimic.json": `{"canvas":{"width":800,"height":600},"units":[{"each":[1],"equipment":` +
			`[{"id":"FT","component":"Meter","ports":[{"name":"p{n}","x":1,"y":0},{"name":"p1","x":80,"y":0}]}],"pipes":[{"from":{"equip":"FT","port":"p1"}}]}]}`}, nil},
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
	for i := range maxPortsEach - 1 {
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

// Where naut serves a finished screen it draws no mimic, so a fault in one only warns.
func TestAFinishedScreenOnlyWarns(t *testing.T) {
	files := func(hmi string, more ...string) map[string]string {
		m := map[string]string{
			"nautilus.yaml":        "name: u\n" + hmi,
			"Meter.component.json": `{"ports":[{"name":"right","x":80,"y":24}]}`,
			"a.mimic.json":         `{"equipment":[` + fm + `],"pipes":[` + toFM + `]}`,
		}
		for _, f := range more {
			m[f] = "x"
		}
		return m
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		level string
	}{
		{"a finished build", files("server: { hmi: web }\n", "web/index.html"), "warning "},
		{"a build that naut made", files("", ".naut/hmi/index.html"), "warning "},
		{"an app", files("server: { hmi: web }\n", "web/src/routes/x.txt"), "error "},
		{"not built yet", files("server: { hmi: web/build }\n", "web/src/routes/x.txt"), "error "},
		{"a folder that isn't there", files("server: { hmi: web }\n"), "warning "},
		{"a build folder that isn't there", files("server: { hmi: out/web }\n", "out/x.txt"), "warning "},
		{"no server.hmi", files("", "web/index.html"), "error "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := drawnUnit(t, tc.files)
			got = slices.DeleteFunc(got, func(s string) bool { return strings.Contains(s, IDScreenPipe) })
			if len(got) != 2 {
				t.Fatalf("got %q", got)
			}
			for _, g := range got {
				if !strings.HasPrefix(g, tc.level) || strings.Contains(g, notDrawn) != (tc.level == "warning ") {
					t.Errorf("got %q", g)
				}
			}
		})
	}
}

// Symbols times ports is bounded, and what is left out is said.
func TestPortsLookedAtAreBounded(t *testing.T) {
	list := func(n int) string {
		var b []string
		for i := range n {
			b = append(b, fmt.Sprintf(`{"name":"%d","x":9}`, i))
		}
		return `[` + strings.Join(b, ",") + `]`
	}
	pieces := func(n int) string {
		var b []string
		for i := range n {
			b = append(b, fmt.Sprintf(`{"id":"%d","component":"Meter"}`, i))
		}
		return strings.Join(b, ",")
	}
	// As many as a file may hold, the first of them with names of their own.
	long := func(n int) string {
		return strings.TrimSuffix(list(maxPortsEach), "]") + strings.Repeat(`,{"x":9}`, n-maxPortsEach) + "]"
	}
	const each = `{"canvas":{"width":8,"height":6},"units":[{"each":[%s],"equipment":[{"id":"FT{n}","component":"Meter","ports":%s}]}]}`
	values := strings.TrimSuffix(strings.Repeat("1,", maxScreenItems), ",")
	says := func(got []string, part string) bool {
		return slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "warning ") && strings.Contains(s, part) })
	}
	const perSymbol, inAll = "not all ports here were looked at", "not all ports were looked at"
	for _, tc := range []struct {
		name  string
		files map[string]string
		says  []string
	}{
		{"a component of many ports", map[string]string{"Meter.component.json": `{"ports":` + long(70000) + `}`,
			"a.mimic.json": meter(pieces(maxScreenItems), "")}, []string{perSymbol}},
		{"many of its own, repeated", map[string]string{"a.mimic.json": fmt.Sprintf(each, values, long(60000))}, []string{perSymbol}},
		{"a long name", map[string]string{"Meter.component.json": `{"ports":[{"name":"` + strings.Repeat("n", maxFilled+1) + `","x":9}]}`}, []string{perSymbol}},
		{"too many in all", map[string]string{"Meter.component.json": `{"ports":` + list(maxPortsEach) + `}`,
			"a.mimic.json": meter(pieces(maxScreenItems), ""), "b.mimic.json": meter(pieces(1), "")}, []string{inAll}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := drawnUnit(t, tc.files)
			for _, w := range tc.says {
				if !says(got, w) {
					t.Errorf("no %q in %q", w, got[:min(len(got), 3)])
				}
			}
			if other := inAll; tc.says[0] == perSymbol && says(got, other) {
				t.Errorf("says %q", other)
			}
		})
	}
	// What was counted: each symbol's ports, no more than the bound, and then no more symbols.
	side, _ := readPorts(slices.Repeat([]json.RawMessage{json.RawMessage(`{}`)}, 2))
	if len(side) != 1 {
		t.Errorf("two of one name: %v", side)
	}
	var ports []mimicPort
	for i := range maxPortsEach {
		ports = append(ports, mimicPort{Name: strconv.Itoa(i)})
	}
	b := &badPorts{sidecars: map[string]sidecar{"Meter": {ports: ports}}, found: map[string]*badPort{}}
	all := screenPart{Equipment: slices.Repeat([]screenSymbol{{Component: "Meter"}}, maxScreenItems)}
	b.screen("a", all)
	if b.looks != maxPortLooks || b.cut != "" {
		t.Fatalf("looked at %d, cut %q", b.looks, b.cut)
	}
	b.screen("b", all)
	if b.looks != maxPortLooks || b.cut != "b" {
		t.Errorf("looked at %d, cut %q", b.looks, b.cut)
	}
}

// Where not every symbol was looked at, the sizes of those that were give no fraction.
func TestNoFractionFromSomeOfTheSymbols(t *testing.T) {
	ports := []string{`{"name":"right","x":80,"y":24}`}
	for i := range maxPortsEach - 1 {
		ports = append(ports, fmt.Sprintf(`{"name":"%d","x":0,"y":0}`, i))
	}
	var pieces []string
	for i := range maxScreenItems - 1 {
		pieces = append(pieces, fmt.Sprintf(`{"id":"%d","component":"Meter","width":80,"height":48}`, i))
	}
	doc := meter(strings.Join(pieces, ","), `{"from":{"equip":"0","port":"right"}}`)
	side := `{"ports":[` + strings.Join(ports, ",") + `]}`
	for _, tc := range []struct {
		more, says string
	}{
		{"", `write "x": 1 `},
		{meter(fm+`,`+strings.Replace(fm, "FT", "G", 1), ``), `divide each pixel position`},                                          // past the bound
		{`{"units":[{"each":[1],"equipment":[` + strings.Repeat(fm+`,`, maxScreenItems) + fm + `]}]}`, `divide each pixel position`}, // too large to read
	} {
		files := map[string]string{"Meter.component.json": side, "a.mimic.json": doc}
		if tc.more != "" {
			files["b.mimic.json"] = tc.more
		}
		got := drawnUnit(t, files)
		if tc.more == "" {
			// Nor where a screen is past the bound on screens.
			for i := range maxScreens {
				files[fmt.Sprintf("s%02d.mimic.json", i)] = `{}`
			}
			if past := drawnUnit(t, files); slices.ContainsFunc(past, func(s string) bool { return strings.Contains(s, `write "x"`) }) {
				t.Errorf("a fraction with a screen not looked at: %q", past[len(past)-1])
			}
		}
		if !slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "error ") && strings.Contains(s, tc.says) }) {
			t.Errorf("no %q in %q", tc.says, got[:min(len(got), 3)])
		}
	}
}

// Faults in drawings are counted apart from other errors, and the line that says there were more
// is one of theirs: a follower takes a version with any number of them, and none with another
// error that was cut off.
func TestDrawingFaultsAreCountedApart(t *testing.T) {
	for _, drawingFirst := range []bool{true, false} {
		c := &checker{}
		drawn := func() {
			for range maxFindings + 20 {
				c.add("u", "f", IDScreenCanvas, "x")
				c.add("u", "f", IDScreenPort, "x")
			}
		}
		other := func() {
			for range maxFindings + 20 {
				c.add("u", "f", IDManifest, "x")
			}
		}
		if drawingFirst {
			drawn()
			other()
		} else {
			other()
			drawn()
		}
		ids := map[string]int{}
		for _, f := range c.findings {
			ids[f.ID]++
		}
		if ids["cuttle/truncated"] != 1 || ids[IDManifest] != maxFindings || ids[IDScreenCanvas]+ids[IDScreenPort] != maxFindings+1 {
			t.Errorf("drawing first %v: %v", drawingFirst, ids)
		}
	}
	c := &checker{}
	for range maxFindings + 20 {
		c.add("u", "f", IDScreenCanvas, "x")
	}
	if len(c.findings) != maxFindings+1 || c.findings[maxFindings].ID != IDScreenCanvas || c.findings[maxFindings].Message != "more faults in drawings not shown" {
		t.Errorf("%d findings, the last %v", len(c.findings), c.findings[len(c.findings)-1])
	}
}
