package system

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

	maxSidecars = 100
	maxBadPorts = 40
	// The work is symbols times ports, so both are bounded: of a symbol or a component file the
	// first ports, and over a unit's screens so many in all. Past either a warning says so.
	maxPortsEach  = 100
	maxPortLooks  = 200000
	exampleWidth  = 1600.0
	exampleHeight = 900.0
)

// The components that naut gives no ports from a .component.json.
var builtinComponents = map[string]bool{
	"Tank": true, "Heater": true, "Pump": true, "PeristalticPump": true, "Valve": true, "Motor": true, "Conveyor": true,
	"Loop": true, "Gauge": true, "Sparkline": true, "CommandButton": true, "WriteToggle": true, "OffPage": true, "SetpointGroup": true,
}

// servesBuilt says whether naut draws none of the unit's mimics: .naut/hmi holds a build, or
// server.hmi names a folder that is no app, and is there or has no app above it. There a fault in
// a drawing only warns, since nobody sees it.
func (c *checker) servesBuilt(u, hmi string) bool {
	dir := "units/" + u
	if fi, err := c.root.Stat(dir + "/.naut/hmi/index.html"); err == nil && fi.Mode().IsRegular() {
		return true
	}
	d := path.Clean(hmi)
	if hmi == "" || !fs.ValidPath(d) {
		return false
	}
	app := func(d string) bool {
		fi, err := c.root.Stat(path.Join(dir, d, "src", "routes"))
		return err == nil && fi.IsDir()
	}
	switch fi, err := c.root.Stat(path.Join(dir, d)); {
	case errors.Is(err, fs.ErrNotExist):
		return !app(path.Dir(d)) // an app's build that isn't there: naut builds the app
	case err != nil || !fi.IsDir():
		return false // naut refuses the unit
	}
	return !app(d)
}

const notDrawn = "server.hmi or .naut/hmi has naut draw no mimic here"

// canvas says whether the screen has a size to be drawn at. With an app of the unit's own it can
// only warn: the app may give <Mimic> one itself.
func (c *checker) canvas(u, f string, data []byte, ownApp, built bool) {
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
	switch {
	case built:
		report, unless = c.warn, " where naut draws it ("+notDrawn+")"
	case ownApp:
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

// readPorts is the first ports of a list, and of two with one name the first, as naut takes it.
// left says that some weren't looked at.
func readPorts(raw []json.RawMessage) (out []mimicPort, left bool) {
	if len(raw) > maxPortsEach {
		raw, left = raw[:maxPortsEach], true
	}
	seen := map[string]bool{}
	for _, r := range raw {
		var p mimicPort
		err := json.Unmarshal(r, &p) // the name is read where a number isn't one
		if len(p.Name) > maxFilled || len(p.Part) > maxFilled {
			left = true
			continue
		}
		if seen[p.Name] {
			continue
		}
		seen[p.Name] = err == nil || p.Name != ""
		if err == nil {
			out = append(out, p)
		}
	}
	return out, left
}

type sidecar struct {
	file  string
	w, h  float64
	ports []mimicPort
	like  string // the built-in symbol that it is a copy of
}

// badPorts collects a unit's ports outside their box, each once however many screens use it.
type badPorts struct {
	sidecars map[string]sidecar // by component
	found    map[string]*badPort
	order    []string
	looks    int      // ports looked at, on all screens
	cut      string   // the screen where that reached maxPortLooks
	unread   bool     // a screen wasn't looked at at all
	long     []string // screens with a symbol whose ports weren't all looked at
}

type badPort struct {
	file, of string
	port     mimicPort
	fw, fh   float64 // the box's size as the component file gives it, which naut doesn't read
	w, h     float64 // that of the symbols with the port: -1 where they differ or one gives none
	sized    bool
	used     bool // a pipe ends on it
}

// symbol takes the size of one symbol that has the port.
func (at *badPort) symbol(w, h float64) {
	one := func(have, v float64) float64 {
		if at.sized && have != v {
			return -1
		}
		return v
	}
	at.w, at.h, at.sized = one(at.w, w), one(at.h, h), true
}

// ports reads the unit's {Name}.component.json files, as naut takes them: of two for one name,
// the one with the shorter path, then the first by name.
func (c *checker) ports(u string, files []string) *badPorts {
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
		_ = json.Unmarshal(obj["like"], &s.like)
		var left bool
		if s.ports, left = readPorts(raw); left {
			c.leftOut(u, f)
		}
		b.sidecars[name] = s
	}
	return b
}

func (c *checker) leftOut(u, f string) {
	c.warn(u, f, IDScreenPort, "not all ports here were looked at: of a symbol or a component only the first %d are, and none with a name over %d bytes", maxPortsEach, maxFilled)
}

// note keeps a port that is outside its box, and gives nil for one inside or past the bound.
func (b *badPorts) note(file, of string, p mimicPort, used bool) *badPort {
	if p.inBox() {
		return nil
	}
	key := fmt.Sprintf("%q %q %q %g %g %q", file, of, p.Name, p.X, p.Y, p.Part)
	at := b.found[key]
	if at == nil {
		if len(b.found) >= maxBadPorts && !(used && p.far()) || len(b.found) >= 2*maxBadPorts {
			return nil
		}
		at = &badPort{file: file, of: of, port: p}
		b.found[key] = at
		b.order = append(b.order, key)
	}
	at.used = at.used || used
	return at
}

// screen notes the ports that a screen's symbols take: their own, else their component's.
func (b *badPorts) screen(f string, all screenPart) {
	ends := map[string]map[string]bool{}
	for _, p := range all.Pipes {
		for _, e := range []*screenEnd{p.From, p.To} {
			if e != nil {
				if ends[e.Equip] == nil {
					ends[e.Equip] = map[string]bool{}
				}
				ends[e.Equip][e.Port] = true
			}
		}
	}
	// A repeated part's copies share one list: it is read once.
	parsed := map[*[]json.RawMessage][]mimicPort{}
	long := false
	defer func() {
		if long {
			b.long = append(b.long, f)
		}
	}()
	for _, s := range all.Equipment {
		if b.cut != "" {
			return
		}
		var ports []mimicPort
		var side sidecar
		own := s.Ports != nil
		if own {
			var ok bool
			if ports, ok = parsed[s.Ports]; !ok {
				var left bool
				ports, left = readPorts(*s.Ports)
				parsed[s.Ports], long = ports, long || left
			}
		} else {
			side = b.sidecars[s.Component]
			ports = side.ports
		}
		if len(ports) == 0 {
			continue
		}
		if b.looks+len(ports) > maxPortLooks {
			b.cut = f
			return
		}
		b.looks += len(ports)
		file, of := side.file, clipText(s.Component, 40)
		if own {
			file, of = f, of+" "+strconv.Quote(clipText(s.ID, 40))
		}
		w, h := s.size()
		used := ends[s.ID]
		var named map[string]bool // two names may be one once filled
		for _, p := range ports {
			// A copy's value goes into its own port names, as into its pipes'.
			if own && s.ph != "" {
				if n := strings.Count(p.Name, s.ph); n > 0 {
					if len(p.Name)+n*(len(s.value)-len(s.ph)) > maxFilled {
						long = true
						continue
					}
					p.Name = strings.ReplaceAll(p.Name, s.ph, s.value)
				}
				if named[p.Name] {
					continue
				}
				if named == nil {
					named = map[string]bool{}
				}
				named[p.Name] = true
			}
			if at := b.note(file, of, p, used[p.Name]); at != nil {
				at.symbol(w, h)
			}
		}
	}
}

// report says what was found, and looks at the components that no screen uses.
func (b *badPorts) report(c *checker, u string, built bool) {
	var names []string
	for n := range b.sidecars {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, f := range b.long {
		c.leftOut(u, f)
	}
	if b.cut != "" {
		c.warn(u, b.cut, IDScreenPort, "not all ports were looked at: the screens of this unit have over %d, counted on each symbol that has them", maxPortLooks)
	}
	for _, n := range names {
		s := b.sidecars[n]
		for _, p := range s.ports {
			if at := b.note(s.file, clipText(n, 40), p, false); at != nil {
				at.fw, at.fh = s.w, s.h
			}
		}
	}
	for _, key := range b.order {
		at := b.found[key]
		p := at.port
		var has, write []string
		for _, a := range []struct {
			name, side    string
			v, file, size float64
		}{{"x", "width", p.X, at.fw, at.w}, {"y", "height", p.Y, at.fh, at.h}} {
			if a.v >= 0 && a.v <= 1 {
				continue
			}
			has = append(has, a.name+" "+number(a.v))
			// The file's size first. The symbols' only when all of them were seen.
			ofFile := a.file > 0
			if ofFile {
				a.size = a.file
			} else if b.cut != "" || b.unread {
				a.size = 0
			}
			if f := a.v / a.size; a.size > 0 && f >= 0 && f <= 1 {
				from := ""
				if ofFile {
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
		report := c.add
		if built {
			report, fix = c.warn, fix+" ("+notDrawn+")"
		}
		report(u, at.file, IDScreenPort, "port %s of %s has %s, but x and y are fractions of the symbol's box (0 left or top, 1 right or bottom), not pixels, so its pipe runs off the drawing: %s", name, at.of, strings.Join(has, " and "), fix)
	}
}

// number is a number as one would type it.
func number(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
