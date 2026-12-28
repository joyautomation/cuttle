package system

import (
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

// IDScreenPipe is a warning: a pump or valve with no pipe, on a screen with pipes.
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
	From   *struct {
		Equip string `json:"equip"`
	} `json:"from"`
	To *struct {
		Equip string `json:"equip"`
	} `json:"to"`
}

// screens looks at every *.mimic.json of a unit.
func (c *checker) screens(u string) {
	var files []string
	walked := 0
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
		}
		if d.Type().IsRegular() && strings.HasSuffix(d.Name(), ".mimic.json") && len(files) < maxScreens {
			files = append(files, p)
		}
		return nil
	})
	for _, f := range files {
		data, err := c.read(f)
		if err != nil {
			continue // naut check reports a screen that can't be read
		}
		var doc screenDoc
		if json.Unmarshal(data, &doc) != nil {
			continue
		}
		all, ok := doc.written()
		if !ok || len(all.Pipes) == 0 {
			continue
		}
		boxes := map[string]box{} // where a pipe's named end lies
		for _, s := range all.Equipment {
			w, h := s.size()
			if w <= 0 {
				w = 220 // no built-in symbol is drawn wider than a tank,
			}
			if h <= 0 {
				h = w * 260 / 220 // or taller for its width
			}
			boxes[s.ID] = box{s.X, s.Y, s.X + w, s.Y + h}
		}
		n := 0
		for _, s := range all.Equipment {
			if (s.Component != "Pump" && s.Component != "Valve") || s.Ports != nil && len(*s.Ports) == 0 || all.meets(s, boxes) {
				continue
			}
			if w, _ := s.size(); w <= 0 && own[s.Component] {
				continue // the unit's own drawing: its size isn't known
			}
			if n++; n > maxPerScreen {
				break
			}
			c.warn(u, f, IDScreenPipe, "%s %q has no pipe at any port; connect it with pipes where it carries flow, or give it \"ports\": [] if it is meant to stand alone", strings.ToLower(s.Component), clipText(s.ID, 80))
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
				s.ID, s.X, s.Y = with(s.ID), s.X+dx, s.Y+dy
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
					f.Equip = with(f.Equip)
					p.From = &f
				}
				if p.To != nil {
					to := *p.To
					to.Equip = with(to.Equip)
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

// between is where a pipe from one place to the next is taken to run: on each
// axis the gap between the two, or both where they overlap.
func between(a, b box) box {
	axis := func(a0, a1, b0, b1 float64) (float64, float64) {
		switch {
		case a1 < b0:
			return a1, b0
		case b1 < a0:
			return b1, a0
		}
		return min(a0, b0), max(a1, b1)
	}
	var r box
	r.x0, r.x1 = axis(a.x0, a.x1, b.x0, b.x1)
	r.y0, r.y1 = axis(a.y0, a.y1, b.y0, b.y1)
	return r
}

// meets says whether some pipe ends on the symbol by name, has a stored point
// or a straight run of them at its box, or passes it between two places.
func (p screenPart) meets(s screenSymbol, boxes map[string]box) bool {
	w, h := s.size()
	if w <= 0 {
		w = 120 // naut draws a pump 120 wide by default and a valve 90: the larger serves both
	}
	if h <= 0 {
		h = w // neither is drawn taller than it is wide
	}
	own := box{s.X, s.Y, s.X + w, s.Y + h}
	near := box{own.x0 - pipeReach, own.y0 - pipeReach, own.x1 + pipeReach, own.y1 + pipeReach}
	for _, pipe := range p.Pipes {
		var row []box
		if pipe.From != nil {
			if pipe.From.Equip == s.ID {
				return true
			}
			if b, ok := boxes[pipe.From.Equip]; ok {
				row = append(row, b)
			}
		}
		for i, q := range pipe.Points {
			if len(q) != 2 {
				continue
			}
			at := box{q[0], q[1], q[0], q[1]}
			if at.touches(near) {
				return true
			}
			row = append(row, at)
			if i == 0 {
				continue
			}
			// A straight run counts as near the box as its points do.
			if a := pipe.Points[i-1]; len(a) == 2 && (a[0] == q[0] || a[1] == q[1]) &&
				(box{min(a[0], q[0]), min(a[1], q[1]), max(a[0], q[0]), max(a[1], q[1])}).touches(near) {
				return true
			}
		}
		if pipe.To != nil {
			if pipe.To.Equip == s.ID {
				return true
			}
			if b, ok := boxes[pipe.To.Equip]; ok {
				row = append(row, b)
			}
		}
		for i := 1; i < len(row); i++ {
			if between(row[i-1], row[i]).touches(own) {
				return true
			}
		}
	}
	return false
}
