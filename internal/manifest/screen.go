package manifest

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Screen is one process screen: a
// drawing the site supplies as a mimic document, the equipment on it found
// on each device by pattern, the device's status bits, and the panels beside
// the drawing. One screen serves every device of the same layout; a piece of
// equipment a device lacks is left off its drawing.
type Screen struct {
	// Mimic is the drawing, a mimic document (.mimic.json, as the VS Code
	// mimic editor writes it), relative to the site manifest. Its
	// equipment and pipes name roles, not tags.
	Mimic string `yaml:"mimic,omitempty" json:"-"`
	// Doc is the document Mimic names, read with the manifest (ReadScreens).
	Doc json.RawMessage `yaml:"-" json:"doc,omitempty"`
	// Scene is the screen in 3D, a scene document (.scene.json: a camera,
	// the ground, and parts placed in metres, bound to roles), relative to
	// the site manifest. A screen has a mimic, a scene, or both.
	Scene string `yaml:"scene,omitempty" json:"-"`
	// SceneDoc is the document Scene names, read with the manifest.
	SceneDoc json.RawMessage `yaml:"-" json:"scene,omitempty"`
	// Equipment is each role and how it is found on a device.
	Equipment map[string]Equipment `yaml:"equipment,omitempty" json:"equipment,omitempty"`
	// Status are the device's status bits, shown as chips.
	Status []StatusBit `yaml:"status,omitempty" json:"status,omitempty"`
	// Panels are shown beside the drawing, in order.
	Panels []Panel `yaml:"panels,omitempty" json:"panels,omitempty"`
}

// Equipment is a role on a screen: the point of Type whose tag matches Tag
// (a regular expression; the first in tag order), or every one with Many.
type Equipment struct {
	Type string `yaml:"type,omitempty" json:"type,omitempty"`
	Tag  string `yaml:"tag" json:"tag"`
	Many bool   `yaml:"many,omitempty" json:"many,omitempty"`
	// FlowingAbove is the value above which this analog reads as flowing,
	// for a pipe's flow animation (it overrides its type's).
	FlowingAbove *float64 `yaml:"flowing-above,omitempty" json:"flowingAbove,omitempty"`
}

// StatusBit is a plain Boolean point shown as a chip: its tag pattern, what
// it is, and the value that means trouble (a fail-safe supply contact reads
// false when it has failed).
type StatusBit struct {
	Tag     string `yaml:"tag" json:"tag"`
	Label   string `yaml:"label" json:"label"`
	Trouble bool   `yaml:"trouble" json:"trouble"`
}

// Panel is one block beside the drawing: a role's summary (its kind's:
// a motor's state, mode and faults; an analog's value), a heading, and rows
// each reading a role's member; or, written as the bare word status, the
// device's comms and status bits.
type Panel struct {
	Role   string `yaml:"role,omitempty" json:"role,omitempty"`
	Name   string `yaml:"name,omitempty" json:"name,omitempty"`
	Note   string `yaml:"note,omitempty" json:"note,omitempty"`
	Rows   []Row  `yaml:"rows,omitempty" json:"rows,omitempty"`
	Status bool   `yaml:"-" json:"status,omitempty"`
}

// unknown are the keys of a panel's row, or of a table's cell, that are none of a row's. What a row merges is a cell with the key `<<`.
func (r Row) unknown() []string {
	var out []string
	for _, k := range sortedKeys(r.Cells) {
		if k == "<<" {
			out = append(out, r.Cells[k].unknown()...)
			continue
		}
		out = append(out, k)
	}
	return out
}

func (p *Panel) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		if n.Value != "status" {
			return fmt.Errorf("line %d: a panel is a map, or the word status", n.Line)
		}
		*p = Panel{Status: true}
		return nil
	}
	var x plainPanel
	if err := n.Decode(&x); err != nil {
		return err
	}
	*p = Panel(x)
	return nil
}

type plainPanel Panel

func (*Panel) Shape(n *yaml.Node) any {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	return plainPanel{}
}

var indexed = regexp.MustCompile(`\[\d+\]$`)

// The components a screen is drawn with.
var screenComponents = map[string]bool{
	// The site's raster symbol (symbols.json) for a role, or a plain P&ID
	// symbol where it has none.
	"Symbol": true,
	// Grade, the earth below it, and a shaft into it (a well's casing).
	"Ground": true,
	// What the screen hands on to: a plant, a reservoir, not on this PLC.
	"Boundary": true,
}

// mimicDoc is what the check reads of a mimic document.
type mimicDoc struct {
	Canvas *struct {
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	} `json:"canvas"`
	Equipment []struct {
		ID        string                  `json:"id"`
		Component string                  `json:"component"`
		Props     map[string]any          `json:"props"`
		Bind      map[string]string       `json:"bind"`
		Ports     []struct{ Name string } `json:"ports"`
	} `json:"equipment"`
	Pipes []struct {
		ID    string            `json:"id"`
		From  *anchor           `json:"from"`
		To    *anchor           `json:"to"`
		Props map[string]any    `json:"props"`
		Bind  map[string]string `json:"bind"`
	} `json:"pipes"`
	Labels []struct {
		Text string `json:"text"`
		Bind string `json:"bind"`
	} `json:"labels"`
}

type anchor struct{ Equip, Port string }

// The ports a symbol has when the site supplies no art for it: on its box.
var genericPorts = map[string]bool{"in": true, "out": true, "top": true, "bottom": true}

// A text's placeholders: {role}, the role's point's name, and {role~RE},
// the first group RE captures from its tag. {place}, {unit} and {n} are
// not roles.
var placeholder = regexp.MustCompile(`\{([A-Za-z][\w-]*(?:\[\d+\])?)(?:~[^}]*)?\}`)

func (c *checker) placeholders(path, text string, roles map[string]bool) {
	for _, m := range placeholder.FindAllStringSubmatch(text, -1) {
		r := indexed.ReplaceAllString(m[1], "")
		if r == "place" || r == "unit" || r == "n" {
			continue
		}
		if !roles[r] {
			c.fs.add(Error, path, "{%s}: not in this screen's equipment", m[1])
		}
	}
}

// ReadScreens reads each screen's mimic document, relative to the site manifest's
// directory (the root of fsys), into its Doc. A document that cannot be read is left
// empty, and the check says why. Absolute paths and paths that leave fsys are not read.
func (m *Manifest) ReadScreens(fsys fs.FS) {
	if m.Process == nil {
		return
	}
	read := func(p string) []byte {
		if p == "" || !fs.ValidPath(path.Clean(p)) {
			return nil
		}
		raw, err := fs.ReadFile(fsys, path.Clean(p))
		if err != nil {
			return nil
		}
		return raw
	}
	if p := m.Process.Symbols; p != "" {
		var set map[string]struct {
			Ports map[string]any `json:"ports"`
		}
		if raw := read(p); raw != nil && json.Unmarshal(raw, &set) == nil {
			m.Process.symbolPorts = map[string]map[string]bool{}
			for name, d := range set {
				m.Process.symbolPorts[name] = map[string]bool{}
				for port := range d.Ports {
					m.Process.symbolPorts[name][port] = true
				}
			}
		}
	}
	for name, s := range m.Process.Screens {
		if raw := read(s.Mimic); raw != nil && json.Valid(raw) {
			s.Doc = raw
		}
		if raw := read(s.Scene); raw != nil && json.Valid(raw) {
			s.SceneDoc = raw
		}
		m.Process.Screens[name] = s
	}
}

func (c *checker) screens() {
	p := c.m.Process
	for _, id := range sortedKeys(c.m.Devices) {
		d := c.m.Devices[id]
		if d.Screen == "" {
			continue
		}
		if _, ok := p.Screen(d.Screen); !ok {
			c.fs.add(Error, "devices."+id+".screen", "%q is not in process.screens", d.Screen)
		}
	}
	if p == nil {
		return
	}
	for _, name := range sortedKeys(p.Screens) {
		s := p.Screens[name]
		path := "process.screens." + name
		roles := map[string]bool{}
		for _, r := range sortedKeys(s.Equipment) {
			e := s.Equipment[r]
			roles[r] = true
			ep := path + ".equipment." + r
			if _, err := regexp.Compile(e.Tag); err != nil || e.Tag == "" {
				c.fs.add(Error, ep+".tag", "a pattern for the point's tag: %v", err)
			}
			if t, ok := p.Types[e.Type]; e.Type != "" && !ok {
				c.fs.add(Error, ep+".type", "%q is not in process.types", e.Type)
			} else if e.FlowingAbove != nil && t.Kind != "analog" {
				c.fs.add(Error, ep+".flowing-above", "belongs to an analog")
			}
		}
		for i, b := range s.Status {
			if _, err := regexp.Compile(b.Tag); err != nil || b.Tag == "" {
				c.fs.add(Error, fmt.Sprintf("%s.status[%d].tag", path, i), "a pattern for the bit's tag: %v", err)
			}
		}
		for i, pn := range s.Panels {
			pp := fmt.Sprintf("%s.panels[%d]", path, i)
			c.placeholders(pp+".name", pn.Name+" "+pn.Note, roles)
			for j, r := range pn.Rows {
				c.placeholders(fmt.Sprintf("%s.rows[%d].label", pp, j), r.Label, roles)
			}
			if pn.Role != "" && !roles[pn.Role] {
				c.fs.add(Error, pp+".role", "%q is not in this screen's equipment", pn.Role)
			}
			for j, r := range pn.Rows {
				rp := fmt.Sprintf("%s.rows[%d]", pp, j)
				if r.Role == "" || !roles[r.Role] {
					c.fs.add(Error, rp+".role", "%q: a panel row names the equipment it reads", r.Role)
				}
				c.row(rp, r, r.Each)
				if more := r.unknown(); len(more) > 0 {
					c.fs.add(Error, rp, "unknown key %s (cells belong to a table)", strings.Join(more, ", "))
				}
			}
		}
		if s.Scene != "" {
			c.scene3d(path, s, roles)
		}
		if s.Mimic == "" {
			if s.Scene == "" {
				c.fs.add(Error, path+".mimic", "the screen's drawing: a mimic document, a scene, or both")
			}
			continue
		}
		if s.Doc == nil {
			c.fs.add(Error, path+".mimic", "%s: not read, or not JSON", s.Mimic)
			continue
		}
		var doc mimicDoc
		if err := json.Unmarshal(s.Doc, &doc); err != nil || doc.Canvas == nil {
			c.fs.add(Error, path+".mimic", "%s: not a mimic document (canvas, equipment, pipes): %v", s.Mimic, err)
			continue
		}
		ref := func(at, v string) {
			// "role", "role.member", "role[1]" (the second of a many-role).
			r := indexed.ReplaceAllString(strings.SplitN(v, ".", 2)[0], "")
			if r != "" && !roles[r] {
				c.fs.add(Error, path+".mimic", "%s: %s names %q, not in this screen's equipment", s.Mimic, at, r)
			}
		}
		if p.Symbols != "" && p.symbolPorts == nil {
			c.fs.add(Error, "process.symbols", "%s: not read, or not JSON", p.Symbols)
		}
		ids := map[string]bool{}
		ports := map[string]map[string]bool{} // equipment -> its port names; nil: unknown
		for _, e := range doc.Equipment {
			ids[e.ID] = true
			sym, _ := e.Props["symbol"].(string)
			switch {
			case len(e.Ports) > 0:
				ports[e.ID] = map[string]bool{}
				for _, pt := range e.Ports {
					ports[e.ID][pt.Name] = true
				}
			case e.Component == "Ground":
				ports[e.ID] = map[string]bool{}
			case sym == "":
				ports[e.ID] = genericPorts
			case p.symbolPorts != nil:
				if sp, ok := p.symbolPorts[sym]; ok {
					ports[e.ID] = sp
				} else {
					ports[e.ID] = genericPorts // drawn as a plain symbol
					c.fs.add(Warning, path+".mimic", "%s: equipment %s: symbol %q is not in %s (a plain symbol is drawn)", s.Mimic, e.ID, sym, p.Symbols)
				}
			}
			if re, ok := e.Props["captionStrip"].(string); ok {
				if _, err := regexp.Compile(re); err != nil {
					c.fs.add(Error, path+".mimic", "%s: equipment %s: captionStrip: %v", s.Mimic, e.ID, err)
				}
			}
			for _, k := range []string{"caption", "title", "subtitle"} {
				if t, ok := e.Props[k].(string); ok {
					c.placeholders(path+".mimic", t, roles)
				}
			}
			if !screenComponents[e.Component] {
				c.fs.add(Error, path+".mimic", "%s: equipment %s: component %q (Symbol, Ground or Boundary)", s.Mimic, e.ID, e.Component)
			}
			if r, ok := e.Props["role"].(string); ok {
				ref("equipment "+e.ID, r)
			}
			for _, k := range sortedKeys(e.Bind) {
				ref("equipment "+e.ID+" bind."+k, e.Bind[k])
			}
		}
		for _, pp := range doc.Pipes {
			for _, a := range []*anchor{pp.From, pp.To} {
				switch {
				case a == nil:
				case !ids[a.Equip]:
					c.fs.add(Error, path+".mimic", "%s: pipe %s is anchored to %q, not equipment in it", s.Mimic, pp.ID, a.Equip)
				case ports[a.Equip] != nil && !ports[a.Equip][a.Port]:
					c.fs.add(Error, path+".mimic", "%s: pipe %s is anchored to %s's port %q, which it does not have (%s)", s.Mimic, pp.ID, a.Equip, a.Port, strings.Join(sortedKeys(ports[a.Equip]), ", "))
				}
			}
			if r, ok := pp.Props["role"].(string); ok {
				ref("pipe "+pp.ID, r)
			}
			for _, k := range sortedKeys(pp.Bind) {
				ref("pipe "+pp.ID+" bind."+k, pp.Bind[k])
			}
		}
		for _, l := range doc.Labels {
			if l.Bind != "" {
				ref("label "+l.Text, l.Bind)
			}
			c.placeholders(path+".mimic", l.Text, roles)
		}
	}
}

// Screen is the named screen, if the site has it.
func (p *Process) Screen(name string) (Screen, bool) {
	if p == nil {
		return Screen{}, false
	}
	s, ok := p.Screens[name]
	return s, ok
}
