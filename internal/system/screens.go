package system

import (
	"cmp"
	"encoding/json"
	"io/fs"
	"path"
	"strconv"
	"strings"
)

// A screen that draws pipes and leaves a pump or a valve beside them reads as
// one where the flow goes round it. This warns of that and never fails the
// check. Wherever it isn't certain that a symbol has no pipe it says nothing:
// naut owns the drawing, and only the symbols' boxes are known here: no ports
// and no routing. A pipe is taken as a row of places, its stored points and the
// boxes of the symbols its ends name, and a symbol between two neighbours of
// the row is left alone.
//
// One warning of that kind is false, and known: a leg that leaves a symbol
// outside the gap to the next place (down from a tank's bottom port, say, with
// the pump under the tank) isn't seen. It only warns.

// IDScreenPipe is a warning: a pump or valve with no pipe, on a screen with pipes. A unit's copy of one counts too.
const IDScreenPipe = "cuttle/screen-unpiped"

const (
	maxScreens     = 50
	maxScreenItems = 2000  // of one screen, with the repeated parts written out
	maxPoints      = 20000 // of its pipes, likewise
	maxFilled      = 200   // bytes of an `each` value, and of a name it is put into
	maxPerScreen   = 20
	maxWalked      = 5000
	pipeReach      = 12.0 // how near its box a free pipe end still meets a symbol
)

// pipedSymbols are naut's symbols that carry flow, each in a word.
var pipedSymbols = map[string]string{"Pump": "pump", "PeristalticPump": "pump", "Valve": "valve"}

type screenDoc struct {
	screenPart
	Units []struct {
		screenPart
		Each []any     `json:"each"`
		As   string    `json:"as"`
		Step []float64 `json:"step"`
	} `json:"units"`
}

type screenPart struct {
	Equipment []screenSymbol `json:"equipment"`
	Pipes     []screenPipe   `json:"pipes"`
}

type screenSymbol struct {
	ID        string             `json:"id"`
	Component string             `json:"component"`
	X         float64            `json:"x"`
	Y         float64            `json:"y"`
	Width     float64            `json:"width"`
	Height    float64            `json:"height"`
	Ports     *[]json.RawMessage `json:"ports"`
	Props     map[string]any     `json:"props"` // handed to the drawing over width and height
	ph, value string             // of a repeated part's copy: what stands for what
}

// size is what the symbol gives for its box; 0 where it gives nothing.
func (s screenSymbol) size() (w, h float64) {
	w, h = s.Width, s.Height
	if v, ok := s.Props["width"].(float64); ok {
		w = v
	}
	if v, ok := s.Props["height"].(float64); ok {
		h = v
	}
	return w, h
}

type screenPipe struct {
	Points [][]float64 `json:"points"`
	From   *screenEnd  `json:"from"`
	To     *screenEnd  `json:"to"`
}

type screenEnd struct {
	Equip string `json:"equip"`
	Port  string `json:"port"`
}

// screens looks at every *.mimic.json of a unit.
func (c *checker) screens(u, hmi string) {
	var files, sidecars []string
	ownApp := false
	walked, screens := 0, 0
	own := map[string]bool{} // components the unit draws itself
	// A link is listed but never followed, and c.read refuses it.
	_ = fs.WalkDir(c.root.FS(), "units/"+u, func(p string, d fs.DirEntry, err error) error {
		if walked++; walked > maxWalked {
			return fs.SkipAll
		}
		if err != nil {
			return nil
		}
		// What naut leaves out of its own look at screens.
		if n := d.Name(); d.IsDir() && p != "units/"+u {
			if n == "node_modules" || n == "build" || n == "dist" || strings.HasPrefix(n, ".") {
				return fs.SkipDir
			}
			if _, err := c.root.Lstat(path.Join(p, "nautilus.yaml")); err == nil {
				return fs.SkipDir
			}
		}
		if name, ok := strings.CutSuffix(d.Name(), ".svelte"); ok {
			own[name] = true
			ownApp = ownApp || name == "+page"
		}
		if d.Type().IsRegular() && strings.HasSuffix(d.Name(), ".component.json") {
			sidecars = append(sidecars, p)
		}
		if d.Type().IsRegular() && strings.HasSuffix(d.Name(), ".mimic.json") {
			if screens++; screens <= maxScreens {
				files = append(files, p)
			}
		}
		return nil
	})
	built := c.servesBuilt(u, hmi)
	bad := c.ports(u, sidecars)
	defer bad.report(c, u, built)
	bad.unread = screens > len(files)
	for _, f := range files {
		data, err := c.read(f)
		if err != nil {
			continue // naut check reports a screen that can't be read
		}
		c.canvas(u, f, data, ownApp, built)
		var doc screenDoc
		if json.Unmarshal(data, &doc) != nil {
			continue
		}
		all, ok := doc.written()
		if ok {
			bad.screen(f, all)
		}
		bad.unread = bad.unread || !ok
		if !ok || len(all.Pipes) == 0 {
			continue
		}
		rows := all.rows()
		n := 0
		for _, s := range all.Equipment {
			like := bad.sidecars[s.Component].like
			kind := pipedSymbols[cmp.Or(like, s.Component)]
			if kind == "" || s.Ports != nil && len(*s.Ports) == 0 || all.meets(s, rows) {
				continue
			}
			if w, _ := s.size(); w <= 0 && own[s.Component] && like == "" {
				continue // the unit's own drawing: its size isn't known
			}
			if n++; n > maxPerScreen {
				break
			}
			c.warn(u, f, IDScreenPipe, "%s %q has no pipe at any port; connect it with pipes where it carries flow, or give it \"ports\": [] if it is meant to stand alone", kind, clipText(s.ID, 80))
		}
	}
}

// written is the screen with each repeated part written out once per value.
// It is false for a screen too large to look at, and that is decided before
// anything is written out: a small file can ask for gigabytes.
func (d *screenDoc) written() (screenPart, bool) {
	all := d.screenPart
	items, points := len(all.Equipment)+len(all.Pipes), countPoints(all.Pipes)
	for _, t := range d.Units {
		n := len(t.Equipment) + len(t.Pipes)
		if n == 0 {
			continue
		}
		items += len(t.Each) * n
		points += len(t.Each) * countPoints(t.Pipes)
		if items > maxScreenItems || points > maxPoints {
			return all, false
		}
		ph := "{" + t.As + "}"
		if t.As == "" {
			ph = "{n}"
		}
		for i, raw := range t.Each {
			v, ok := eachText(raw)
			if !ok {
				return all, false
			}
			with := func(s string) string {
				if len(s) > maxFilled || len(s)+strings.Count(s, ph)*(len(v)-len(ph)) > maxFilled {
					ok = false
					return ""
				}
				return strings.ReplaceAll(s, ph, v)
			}
			var dx, dy float64
			if len(t.Step) == 2 {
				dx, dy = t.Step[0]*float64(i), t.Step[1]*float64(i)
			}
			for _, s := range t.Equipment {
				s.ID, s.Component, s.X, s.Y = with(s.ID), with(s.Component), s.X+dx, s.Y+dy
				s.ph, s.value = ph, v
				all.Equipment = append(all.Equipment, s)
			}
			for _, p := range t.Pipes {
				pts := make([][]float64, 0, len(p.Points))
				for _, q := range p.Points {
					if len(q) == 2 {
						pts = append(pts, []float64{q[0] + dx, q[1] + dy})
					}
				}
				p.Points = pts
				if p.From != nil {
					f := *p.From
					f.Equip, f.Port = with(f.Equip), with(f.Port)
					p.From = &f
				}
				if p.To != nil {
					to := *p.To
					to.Equip, to.Port = with(to.Equip), with(to.Port)
					p.To = &to
				}
				all.Pipes = append(all.Pipes, p)
			}
			if !ok {
				return all, false
			}
		}
	}
	return all, items <= maxScreenItems && points <= maxPoints
}

func countPoints(pipes []screenPipe) (n int) {
	for _, p := range pipes {
		n += len(p.Points)
	}
	return n
}

// eachText is an `each` value as naut writes it into a name.
func eachText(v any) (string, bool) {
	var s string
	switch t := v.(type) {
	case string:
		s = t
	case float64:
		s = strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		s = strconv.FormatBool(t)
	default:
		return "", false
	}
	return s, len(s) <= maxFilled
}

type box struct{ x0, y0, x1, y1 float64 }

func (a box) touches(b box) bool {
	return a.x0 <= b.x1 && a.x1 >= b.x0 && a.y0 <= b.y1 && a.y1 >= b.y0
}

// place is what a pipe passes: a stored point, or the symbol an end names,
// whose size is only partly known. outer is the most it can cover and inner
// the least.
type place struct{ outer, inner box }

func point(x, y float64) place {
	b := box{x, y, x, y}
	return place{b, b}
}

// rows is each pipe's places, in the order of its ends and points.
func (p screenPart) rows() [][]place {
	named := map[string]place{}
	for _, s := range p.Equipment {
		w, h := s.size()
		in := box{s.X, s.Y, s.X + max(w, 0), s.Y + max(h, 0)}
		if w <= 0 {
			w = 220 // no built-in symbol is drawn wider than a tank,
		}
		if h <= 0 {
			h = w * 260 / 220 // or taller for its width
		}
		named[s.ID] = place{box{s.X, s.Y, s.X + w, s.Y + h}, in}
	}
	rows := make([][]place, len(p.Pipes))
	for i, pipe := range p.Pipes {
		if pipe.From != nil {
			if at, ok := named[pipe.From.Equip]; ok {
				rows[i] = append(rows[i], at)
			}
		}
		for _, q := range pipe.Points {
			if len(q) == 2 {
				rows[i] = append(rows[i], point(q[0], q[1]))
			}
		}
		if pipe.To != nil {
			if at, ok := named[pipe.To.Equip]; ok {
				rows[i] = append(rows[i], at)
			}
		}
	}
	return rows
}

// between is where a pipe from one place to the next is taken to run: on each
// axis the gap between the two, or both where they may overlap. Either guess
// of a size errs towards the larger result.
func between(a, b place) box {
	axis := func(a0, a1, least0, b0, b1, least1 float64) (float64, float64) {
		switch {
		case a1 < b0:
			return least0, b0
		case b1 < a0:
			return least1, a0
		}
		return min(a0, b0), max(a1, b1)
	}
	var r box
	r.x0, r.x1 = axis(a.outer.x0, a.outer.x1, a.inner.x1, b.outer.x0, b.outer.x1, b.inner.x1)
	r.y0, r.y1 = axis(a.outer.y0, a.outer.y1, a.inner.y1, b.outer.y0, b.outer.y1, b.inner.y1)
	return r
}

// meets says whether some pipe ends on the symbol by name, has a stored point
// or a straight run of them at its box, or passes it between two places.
func (p screenPart) meets(s screenSymbol, rows [][]place) bool {
	w, h := s.size()
	if w <= 0 {
		w = 120 // naut draws a pump 120 wide by default and a valve 90: the larger serves both
	}
	if h <= 0 {
		h = w // neither is drawn taller than it is wide
	}
	own := box{s.X, s.Y, s.X + w, s.Y + h}
	near := box{own.x0 - pipeReach, own.y0 - pipeReach, own.x1 + pipeReach, own.y1 + pipeReach}
	for i, pipe := range p.Pipes {
		if pipe.From != nil && pipe.From.Equip == s.ID || pipe.To != nil && pipe.To.Equip == s.ID {
			return true
		}
		for j, q := range pipe.Points {
			if len(q) != 2 {
				continue
			}
			if point(q[0], q[1]).outer.touches(near) {
				return true
			}
			if j == 0 {
				continue
			}
			// A straight run counts as near the box as its points do.
			if a := pipe.Points[j-1]; len(a) == 2 && (a[0] == q[0] || a[1] == q[1]) &&
				(box{min(a[0], q[0]), min(a[1], q[1]), max(a[0], q[0]), max(a[1], q[1])}).touches(near) {
				return true
			}
		}
		for j := 1; j < len(rows[i]); j++ {
			if between(rows[i][j-1], rows[i][j]).touches(own) {
				return true
			}
		}
	}
	return false
}
