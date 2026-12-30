package system

import (
	"encoding/json"
	"fmt"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
)

// Two things in a screen's files that naut's <Mimic> can't draw, and that `naut check` says
// nothing clear about. It reads doc.canvas.width and .height with nothing to fall back on: without
// both above 0 the page shows nothing. A port's x and y are fractions of the symbol's box: given in
// pixels, its pipe runs far off the drawing.

const (
	IDScreenCanvas = "cuttle/screen-canvas"
	IDScreenPort   = "cuttle/screen-port"
)

// A port is a little outside its box on purpose now and then (a stub that sticks out). Further
// than a whole box away it can't be.
const (
	portFarLow  = -1.0
	portFarHigh = 2.0

	maxSidecars   = 100
	maxBadPorts   = 40
	exampleWidth  = 1600.0
	exampleHeight = 900.0
)

// The components that naut gives no ports from a .component.json.
var builtinComponents = map[string]bool{
	"Tank": true, "Heater": true, "Pump": true, "Valve": true, "Gauge": true, "Sparkline": true,
	"CommandButton": true, "WriteToggle": true, "OffPage": true, "SetpointGroup": true,
}

// canvas says whether the screen has a size to be drawn at. With an app of the unit's own it can
// only warn: the app may give <Mimic> one itself.
func (c *checker) canvas(u, f string, data []byte, ownApp bool) {
	var top, given map[string]json.RawMessage
	if json.Unmarshal(data, &top) != nil || top == nil {
		return // naut check says that it isn't a screen
	}
	above0 := func(m map[string]json.RawMessage, key string) (float64, bool) {
		var v float64
		return v, json.Unmarshal(m[key], &v) == nil && v > 0
	}
	raw, has := top["canvas"]
	_ = json.Unmarshal(raw, &given)
	w, wok := above0(given, "width")
	h, hok := above0(given, "height")
	if wok && hok {
		return
	}
	what := `"canvas" needs a "width" and a "height" that are numbers above 0`
	if !has {
		what = `the screen has no "canvas"`
	}
	moved := ""
	if !wok {
		if w, wok = above0(top, "width"); wok {
			moved = ` (move "width" and "height" into it)`
		} else {
			w = exampleWidth
		}
	}
	if !hok {
		if h, hok = above0(top, "height"); hok {
			moved = ` (move "width" and "height" into it)`
		} else {
			h = exampleHeight
		}
	}
	report, unless := c.add, ""
	if ownApp {
		report, unless = c.warn, ", unless the app gives <Mimic> one itself"
	}
	report(u, f, IDScreenCanvas, `%s, so the drawing is blank%s. Write the drawing's size at the top of the file: "canvas": { "width": %s, "height": %s }%s`, what, unless, number(w), number(h), moved)
}

type mimicPort struct {
	Name string  `json:"name"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	Part string  `json:"part"`
}

func (p mimicPort) inBox() bool { return p.X >= 0 && p.X <= 1 && p.Y >= 0 && p.Y <= 1 }

// far is past what can be meant. A port of a part of the drawing is a fraction of that part,
// which may be small, so of it nothing is certain.
func (p mimicPort) far() bool {
	return p.Part == "" && (min(p.X, p.Y) < portFarLow || max(p.X, p.Y) > portFarHigh)
}

func readPorts(raw []json.RawMessage) (out []mimicPort) {
	for _, r := range raw {
		var p mimicPort
		if json.Unmarshal(r, &p) == nil {
			out = append(out, p)
		}
	}
	return out
}

type sidecar struct {
	file  string
	w, h  float64
	ports []mimicPort
}

// badPorts collects a unit's ports outside their box, each once however many screens use it.
type badPorts struct {
	sidecars map[string]sidecar // by component
	found    map[string]*badPort
	order    []string
}

type badPort struct {
	file, of string
	port     mimicPort
	w, h     float64 // the box's size, 0 where nothing says it
	wOfFile  bool    // w is the component file's, which naut doesn't read
	hOfFile  bool
	used     bool // a pipe ends on it
}

// ports reads the unit's {Name}.component.json files, as naut takes them: of two for one name,
// the one with the shorter path, then the first by name.
func (c *checker) ports(files []string) *badPorts {
	b := &badPorts{sidecars: map[string]sidecar{}, found: map[string]*badPort{}}
	slices.SortFunc(files, func(a, z string) int {
		if len(a) != len(z) {
			return len(a) - len(z)
		}
		return strings.Compare(a, z)
	})
	for _, f := range files[:min(len(files), maxSidecars)] {
		name := strings.TrimSuffix(path.Base(f), ".component.json")
		if _, ok := b.sidecars[name]; ok || name == "" || builtinComponents[name] {
			continue
		}
		data, err := c.read(f)
		if err != nil {
			continue
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(data, &obj) != nil || obj == nil {
			continue
		}
		s := sidecar{file: f}
		var raw []json.RawMessage
		_ = json.Unmarshal(obj["ports"], &raw)
		_ = json.Unmarshal(obj["width"], &s.w)
		_ = json.Unmarshal(obj["height"], &s.h)
		s.ports = readPorts(raw)
		b.sidecars[name] = s
	}
	return b
}

func (b *badPorts) note(file, of string, p mimicPort, w, h float64, ofFile, used bool) {
	if p.inBox() {
		return
	}
	key := fmt.Sprintf("%q %q %q %g %g %q", file, of, p.Name, p.X, p.Y, p.Part)
	at := b.found[key]
	if at == nil {
		if len(b.found) >= maxBadPorts && !(used && p.far()) || len(b.found) >= 2*maxBadPorts {
			return
		}
		at = &badPort{file: file, of: of, port: p}
		b.found[key] = at
		b.order = append(b.order, key)
	}
	at.used = at.used || used
	if at.w <= 0 {
		at.w, at.wOfFile = w, ofFile
	}
	if at.h <= 0 {
		at.h, at.hOfFile = h, ofFile
	}
}

// screen notes the ports that a screen's symbols take: their own, else their component's.
func (b *badPorts) screen(f string, all screenPart) {
	ends := map[[2]string]bool{}
	for _, p := range all.Pipes {
		for _, e := range []*screenEnd{p.From, p.To} {
			if e != nil {
				ends[[2]string{e.Equip, e.Port}] = true
			}
		}
	}
	for _, s := range all.Equipment {
		w, h := s.size()
		file, of := f, clipText(s.Component, 40)+" "+strconv.Quote(clipText(s.ID, 40))
		var ports []mimicPort
		if s.Ports != nil {
			ports = readPorts(*s.Ports)
		} else if side, ok := b.sidecars[s.Component]; ok {
			file, of, ports = side.file, clipText(s.Component, 40), side.ports
		}
		for _, p := range ports {
			b.note(file, of, p, w, h, false, ends[[2]string{s.ID, p.Name}])
		}
	}
}

// report says what was found, and looks at the components that no screen uses.
func (b *badPorts) report(c *checker, u string) {
	var names []string
	for n := range b.sidecars {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		s := b.sidecars[n]
		for _, p := range s.ports {
			b.note(s.file, clipText(n, 40), p, s.w, s.h, true, false)
		}
	}
	for _, key := range b.order {
		at := b.found[key]
		p := at.port
		var has, write []string
		for _, a := range []struct {
			name, side string
			v, size    float64
			ofFile     bool
		}{{"x", "width", p.X, at.w, at.wOfFile}, {"y", "height", p.Y, at.h, at.hOfFile}} {
			if a.v >= 0 && a.v <= 1 {
				continue
			}
			has = append(has, a.name+" "+number(a.v))
			if f := a.v / a.size; a.size > 0 && f >= 0 && f <= 1 {
				from := ""
				if a.ofFile {
					from = ", as the component file gives it"
				}
				write = append(write, fmt.Sprintf(`"%s": %s (%s of a %s of %s%s)`, a.name, number(math.Round(f*1000)/1000), number(a.v), a.side, number(a.size), from))
			}
		}
		name := strconv.Quote(clipText(p.Name, 40))
		if !at.used || !p.far() {
			c.warn(u, at.file, IDScreenPort, "port %s of %s has %s, outside the symbol's box: x and y are fractions of it, 0 to 1. A pipe to it ends off the symbol, which is right only if the drawing itself reaches there", name, at.of, strings.Join(has, " and "))
			continue
		}
		fix := `divide each pixel position by the box's width (x) or height (y)`
		if len(write) == len(has) {
			fix = "write " + strings.Join(write, " and ")
		}
		c.add(u, at.file, IDScreenPort, "port %s of %s has %s, but x and y are fractions of the symbol's box (0 left or top, 1 right or bottom), not pixels, so its pipe runs off the drawing: %s", name, at.of, strings.Join(has, " and "), fix)
	}
}

// number is a number as one would type it.
func number(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
