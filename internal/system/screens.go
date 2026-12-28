package system

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
)

// A screen that draws pipes and leaves a pump or a valve beside them reads as
// one where the flow goes round it. This warns of that and never fails the
// check. Wherever it isn't certain that a symbol has no pipe it says nothing:
// naut owns the drawing, and only the symbol's box is known here.

// IDScreenPipe is a warning: a pump or valve with no pipe, on a screen with pipes.
const IDScreenPipe = "cuttle/screen-unpiped"

const (
	maxScreens     = 50
	maxScreenItems = 2000 // of one screen, with the repeated parts written out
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
	// A link is listed but never followed, and c.read refuses it.
	_ = fs.WalkDir(c.root.FS(), "units/"+u, func(p string, d fs.DirEntry, err error) error {
		if walked++; walked > maxWalked || len(files) == maxScreens {
			return fs.SkipAll
		}
		if err != nil {
			return nil
		}
		if d.IsDir() && (d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".")) {
			return fs.SkipDir
		}
		if d.Type().IsRegular() && strings.HasSuffix(d.Name(), ".mimic.json") {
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
		n := 0
		for _, s := range all.Equipment {
			if (s.Component != "Pump" && s.Component != "Valve") || s.Ports != nil && len(*s.Ports) == 0 || all.meets(s) {
				continue
			}
			if n++; n > maxPerScreen {
				break
			}
			c.warn(u, f, IDScreenPipe, "%s %q has no pipe at any port; connect it with pipes where it carries flow", strings.ToLower(s.Component), clipText(s.ID, 80))
		}
	}
}

// written is the screen with each repeated part written out once per value.
// It is false for a screen too large to look at.
func (d *screenDoc) written() (screenPart, bool) {
	all := d.screenPart
	for _, t := range d.Units {
		ph := "{" + t.As + "}"
		if t.As == "" {
			ph = "{n}"
		}
		for i, v := range t.Each {
			if len(all.Equipment)+len(all.Pipes) > maxScreenItems || i > maxScreenItems {
				return all, false
			}
			with := func(s string) string { return strings.ReplaceAll(s, ph, fmt.Sprint(v)) }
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
		}
	}
	return all, len(all.Equipment)+len(all.Pipes) <= maxScreenItems
}

// meets says whether some pipe ends on the symbol by name, or has a stored
// point or a straight run of them at its box.
func (p screenPart) meets(s screenSymbol) bool {
	w, h := s.Width, s.Height
	if w <= 0 {
		w = 120 // naut draws a pump 120 wide by default and a valve 90: the larger serves both
	}
	if h <= 0 {
		h = w // neither is drawn taller than it is wide
	}
	x0, x1, y0, y1 := s.X-pipeReach, s.X+w+pipeReach, s.Y-pipeReach, s.Y+h+pipeReach
	in := func(q []float64) bool {
		return len(q) == 2 && q[0] >= x0 && q[0] <= x1 && q[1] >= y0 && q[1] <= y1
	}
	for _, pipe := range p.Pipes {
		if pipe.From != nil && pipe.From.Equip == s.ID || pipe.To != nil && pipe.To.Equip == s.ID {
			return true
		}
		for i, q := range pipe.Points {
			if in(q) {
				return true
			}
			if i == 0 {
				continue
			}
			a := pipe.Points[i-1]
			if len(a) != 2 || len(q) != 2 || a[0] != q[0] && a[1] != q[1] {
				continue
			}
			if min(a[0], q[0]) <= x1 && max(a[0], q[0]) >= x0 && min(a[1], q[1]) <= y1 && max(a[1], q[1]) >= y0 {
				return true
			}
		}
	}
	return false
}
