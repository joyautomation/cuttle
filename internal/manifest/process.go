package manifest

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Process is the site's process vocabulary:
// what each PLC data type is to an operator, which of its members mean what,
// and how its faceplate reads. The format names no data type, member or tag of
// its own; a site without this section shows its points as they are.
type Process struct {
	Label ProcessLabel           `yaml:"label,omitempty" json:"label,omitempty"`
	Types map[string]ProcessType `yaml:"types,omitempty" json:"types,omitempty"`
	// Screens are the site's process screens, by name; a device shows one
	// by naming it (devices.<id>.screen).
	Screens map[string]Screen `yaml:"screens,omitempty" json:"screens,omitempty"`
	// Symbols is the site's symbols.json (relative to the site manifest),
	// the art its screens place; read so the check can hold a pipe's
	// anchors to its symbols' ports. The app loads it from site-assets.
	Symbols string `yaml:"symbols,omitempty" json:"-"`
	// symbolPorts are its symbols' port names, once read.
	symbolPorts map[string]map[string]bool
}

// ProcessLabel is how a point is named on a screen: its description less
// DescStrip, else its tag less Strip (regular expressions: typically the
// PLC's prefix on a tag, its name in brackets after a description).
type ProcessLabel struct {
	Strip     string `yaml:"strip,omitempty" json:"strip,omitempty"`
	DescStrip string `yaml:"desc-strip,omitempty" json:"descStrip,omitempty"`
}

// The kinds a viewer draws, and the roles each one reads. A role maps to a
// member of the type; every role is optional, and a faceplate shows what
// the type gives it.
var ProcessKinds = map[string][]string{
	// A motor: its run state and mode, and the operator's commands
	// (momentary: true, then false once the PLC has acted).
	"motor": {"running", "feedback", "auto", "remote", "manual-cmd", "auto-cmd", "start-cmd", "stop-cmd", "reset-cmd"},
	// A scaled analog: its value against its range and limits, a trend.
	"analog": {"value", "low-scale", "high-scale"},
	// One bit and what it means.
	"discrete": {"value"},
	// Sections only, no header: a schedule, a totalizer, a block of settings.
	"block": {},
}

// ProcessType is one PLC data type, by its name in the host manifest.
type ProcessType struct {
	Kind  string            `yaml:"kind" json:"kind"`
	Roles map[string]string `yaml:"roles,omitempty" json:"roles,omitempty"`
	// Faults are members that mean trouble when true, worst first.
	Faults Faults `yaml:"faults,omitempty" json:"faults,omitempty"`
	// Limits are an analog's alarm limits, highest first.
	Limits []Limit `yaml:"limits,omitempty" json:"limits,omitempty"`
	// FlowingAbove is the value above which an analog reads as flowing, for
	// a pipe's flow animation (default 0).
	FlowingAbove *float64 `yaml:"flowing-above,omitempty" json:"flowingAbove,omitempty"`
	// Sections are the faceplate under the kind's header, in order.
	Sections []Section `yaml:"sections,omitempty" json:"sections,omitempty"`
	// Companions are sibling points that ride with this one, found by tag
	// suffix, each a tab of its faceplate.
	Companions Companions `yaml:"companions,omitempty" json:"companions,omitempty"`
}

// Fault is a member that means trouble when true.
type Fault struct {
	Member string `json:"member"`
	Text   string `json:"text"`
	// Severity is bad (the default), warn, or info (shown, not a fault).
	Severity string `json:"severity"`
}

// Faults keeps the order the site wrote them in: `MEMBER: text`, or
// `MEMBER: {text: ..., severity: warn}`.
type Faults []Fault

func (fs *Faults) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: faults: a map of member: text", n.Line)
	}
	if err := noMerge(n, "faults"); err != nil {
		return err
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		f := Fault{Member: keyText(n.Content[i]), Severity: "bad"}
		v := n.Content[i+1]
		switch v.Kind {
		case yaml.ScalarNode:
			f.Text = v.Value
		case yaml.MappingNode:
			var x faultWords
			if err := v.Decode(&x); err != nil {
				return err
			}
			f.Text = x.Text
			if x.Severity != "" {
				f.Severity = x.Severity
			}
		default:
			return fmt.Errorf("line %d: faults.%s: text, or {text, severity}", v.Line, f.Member)
		}
		if f.Text == "" {
			f.Text = strings.ToLower(f.Member)
		}
		*fs = append(*fs, f)
	}
	return nil
}

type faultWords struct {
	Text     string `yaml:"text"`
	Severity string `yaml:"severity"`
}

func (*Faults) Shape(*yaml.Node) any { return map[string]faultWords{} }

// noMerge refuses a merge in a mapping whose keys are read one by one: `<<` would be one of them.
func noMerge(n *yaml.Node, what string) error {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if isMerge(n.Content[i]) {
			return fmt.Errorf("line %d: %s can't have a merge (<<): write the keys out", n.Content[i].Line, what)
		}
	}
	return nil
}

// Limit is one alarm limit of an analog.
type Limit struct {
	Name     string `yaml:"name" json:"name"`
	Alarm    string `yaml:"alarm" json:"alarm"`
	Setpoint string `yaml:"setpoint,omitempty" json:"setpoint,omitempty"`
	Enable   string `yaml:"enable,omitempty" json:"enable,omitempty"`
	// Severity is bad or warn.
	Severity string `yaml:"severity" json:"severity"`
}

// Companion is a sibling point found by its tag: this point's tag plus Suffix.
type Companion struct {
	Suffix string `json:"suffix"`
	Type   string `json:"type"`
}

// Companions keeps the order the site wrote them in: `_SUFFIX: Type`.
type Companions []Companion

func (cs *Companions) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: companions: a map of suffix: type", n.Line)
	}
	if err := noMerge(n, "companions"); err != nil {
		return err
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		*cs = append(*cs, Companion{Suffix: keyText(n.Content[i]), Type: real(n.Content[i+1]).Value})
	}
	return nil
}

func (*Companions) Shape(*yaml.Node) any { return map[string]string{} }

// Section is one part of a faceplate: rows, or a table.
type Section struct {
	Name  string `yaml:"name,omitempty" json:"name,omitempty"`
	Rows  []Row  `yaml:"rows,omitempty" json:"rows,omitempty"`
	Table *Table `yaml:"table,omitempty" json:"table,omitempty"`
}

// Table is rows of cells under named columns.
type Table struct {
	Columns []string `yaml:"columns" json:"columns"`
	Rows    []Row    `yaml:"rows" json:"rows"`
}

// Row is one line of a faceplate: a label and exactly one widget, each
// naming the member it shows. In a table, a row is a label and a cell per
// column instead, each cell a row of its own (a bare member is a readout).
// `{n}` in a label or member repeats the row over Each.
type Row struct {
	Label string `yaml:"label,omitempty" json:"label,omitempty"`
	// Role names the screen equipment a panel row reads (panels only).
	Role string `yaml:"role,omitempty" json:"role,omitempty"`

	// The widgets.
	Light   string `yaml:"light,omitempty" json:"light,omitempty"`
	Readout string `yaml:"readout,omitempty" json:"readout,omitempty"`
	Toggle  string `yaml:"toggle,omitempty" json:"toggle,omitempty"`
	Number  string `yaml:"number,omitempty" json:"number,omitempty"`
	Time    string `yaml:"time,omitempty" json:"time,omitempty"`
	Command string `yaml:"command,omitempty" json:"command,omitempty"`

	// A light is lit when its member equals When (default true), in
	// Severity's colour (ok, the default, or bad, warn, info).
	When     *bool  `yaml:"when,omitempty" json:"when,omitempty"`
	Severity string `yaml:"severity,omitempty" json:"severity,omitempty"`
	// A readout's unit and decimals; States names its values ("true": in the
	// window, "2": tripped).
	Unit     string            `yaml:"unit,omitempty" json:"unit,omitempty"`
	Decimals *int              `yaml:"decimals,omitempty" json:"decimals,omitempty"`
	States   map[string]string `yaml:"states,omitempty" json:"states,omitempty"`
	// A number's bounds: fixed (Min, Max), or another member's value it
	// must stay above or below (a scale's high above its low).
	Whole bool     `yaml:"whole,omitempty" json:"whole,omitempty"`
	Min   *float64 `yaml:"min,omitempty" json:"min,omitempty"`
	Max   *float64 `yaml:"max,omitempty" json:"max,omitempty"`
	Above string   `yaml:"above,omitempty" json:"above,omitempty"`
	Below string   `yaml:"below,omitempty" json:"below,omitempty"`
	// A time is HHMM; None is the value that means no time (reads "none").
	None *float64 `yaml:"none,omitempty" json:"none,omitempty"`
	// A command asks Confirm first, when set.
	Confirm string `yaml:"confirm,omitempty" json:"confirm,omitempty"`

	Each  []int          `yaml:"each,omitempty" json:"each,omitempty"`
	Cells map[string]Row `yaml:"-" json:"cells,omitempty"`
}

var rowKeys = map[string]bool{}

func init() {
	for _, k := range []string{"label", "role", "light", "readout", "toggle", "number", "time", "command", "when", "severity", "unit", "decimals", "states", "whole", "min", "max", "above", "below", "none", "confirm", "each"} {
		rowKeys[k] = true
	}
}

func (r *Row) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*r = Row{Readout: n.Value}
		return nil
	}
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: a row is a member (a readout) or a map", n.Line)
	}
	var p plainRow
	if err := n.Decode(&p); err != nil {
		return err
	}
	*r = Row(p)
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := keyText(n.Content[i])
		if rowKeys[k] {
			continue
		}
		if k == "<<" && !isMerge(n.Content[i]) {
			k = `"<<"` // written in quotes: a key of its own, and no merge
		}
		var c Row
		if err := n.Content[i+1].Decode(&c); err != nil {
			return err
		}
		if r.Cells == nil {
			r.Cells = map[string]Row{}
		}
		r.Cells[k] = c
	}
	return nil
}

// rowShape is what a row's keys are decoded into: its own, and a cell for each other.
type rowShape struct {
	Own   plainRow       `yaml:",inline"`
	Cells map[string]Row `yaml:",inline"`
}

type plainRow Row

func (*Row) Shape(n *yaml.Node) any {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	return rowShape{}
}

// Widget is the row's widget and the member it shows; "" when it has none.
func (r Row) Widget() (kind, member string) {
	for _, w := range [][2]string{{"light", r.Light}, {"readout", r.Readout}, {"toggle", r.Toggle}, {"number", r.Number}, {"time", r.Time}, {"command", r.Command}} {
		if w[1] != "" {
			if kind != "" {
				return "two", ""
			}
			kind, member = w[0], w[1]
		}
	}
	return kind, member
}

// Expand is the row once per Each, with {n} replaced in its label and
// members; the row itself when it has no Each.
func (r Row) Expand() []Row {
	if len(r.Each) == 0 {
		return []Row{r}
	}
	out := make([]Row, 0, len(r.Each))
	for _, n := range r.Each {
		out = append(out, r.with(fmt.Sprint(n)))
	}
	return out
}

func (r Row) with(n string) Row {
	s := func(v string) string { return strings.ReplaceAll(v, "{n}", n) }
	x := r
	x.Each = nil
	x.Label, x.Light, x.Readout, x.Toggle, x.Number, x.Time, x.Command, x.Confirm = s(r.Label), s(r.Light), s(r.Readout), s(r.Toggle), s(r.Number), s(r.Time), s(r.Command), s(r.Confirm)
	x.Above, x.Below = s(r.Above), s(r.Below)
	if r.Cells != nil {
		x.Cells = map[string]Row{}
		for k, c := range r.Cells {
			x.Cells[k] = c.with(n)
		}
	}
	return x
}

// Members are every member a type's faceplate and kind read, with where each
// is named and the widget that names it ("" for a role or a fault), {n}
// expanded.
func (t ProcessType) Members(path string) []MemberUse {
	var out []MemberUse
	for _, k := range sortedKeys(t.Roles) {
		// A role's widget is what it needs of its member: a command, a flag
		// (a Boolean), or a value (a number).
		w := "flag"
		switch {
		case strings.HasSuffix(k, "-cmd"):
			w = "command"
		case t.Kind == "analog":
			w = "value"
		}
		out = append(out, MemberUse{path + ".roles." + k, t.Roles[k], w})
	}
	for _, f := range t.Faults {
		out = append(out, MemberUse{path + ".faults." + f.Member, f.Member, "light"})
	}
	for i, l := range t.Limits {
		p := fmt.Sprintf("%s.limits[%d]", path, i)
		out = append(out, MemberUse{p + ".alarm", l.Alarm, "light"})
		if l.Setpoint != "" {
			out = append(out, MemberUse{p + ".setpoint", l.Setpoint, "number"})
		}
		if l.Enable != "" {
			out = append(out, MemberUse{p + ".enable", l.Enable, "toggle"})
		}
	}
	for i, s := range t.Sections {
		p := fmt.Sprintf("%s.sections[%d]", path, i)
		rows := s.Rows
		if s.Table != nil {
			rows = s.Table.Rows
		}
		for j, r := range rows {
			for _, x := range r.Expand() {
				rp := fmt.Sprintf("%s.rows[%d]", p, j)
				out = append(out, x.uses(rp)...)
				for _, k := range sortedKeys(x.Cells) {
					out = append(out, x.Cells[k].uses(rp+"."+k)...)
				}
			}
		}
	}
	return out
}

// uses are the members one row reads: its widget's, and a number's bounds.
func (r Row) uses(path string) []MemberUse {
	var out []MemberUse
	if w, m := r.Widget(); m != "" {
		out = append(out, MemberUse{path, m, w})
	}
	if r.Above != "" {
		out = append(out, MemberUse{path + ".above", r.Above, "value"})
	}
	if r.Below != "" {
		out = append(out, MemberUse{path + ".below", r.Below, "value"})
	}
	return out
}

// MemberUse is one member a type's screens read.
type MemberUse struct {
	Path, Member, Widget string
}

// process checks the process section's own shape; spsource holds its types
// and members against the host manifest.
func (c *checker) process() {
	p := c.m.Process
	if p == nil {
		return
	}
	for _, l := range [][2]string{{"strip", p.Label.Strip}, {"desc-strip", p.Label.DescStrip}} {
		if _, err := regexp.Compile(l[1]); err != nil {
			c.fs.add(Error, "process.label."+l[0], "%v", err)
		}
	}
	for _, name := range sortedKeys(p.Types) {
		t := p.Types[name]
		path := "process.types." + name
		roles, ok := ProcessKinds[t.Kind]
		if !ok {
			c.fs.add(Error, path+".kind", "%q: one of %s", t.Kind, strings.Join(sortedKeys(ProcessKinds), ", "))
		}
		known := set(roles...)
		for _, r := range sortedKeys(t.Roles) {
			if ok && !known[r] {
				c.fs.add(Error, path+".roles."+r, "not a role of a %s (%s)", t.Kind, strings.Join(roles, ", "))
			}
		}
		for _, f := range t.Faults {
			if !set("bad", "warn", "info")[f.Severity] {
				c.fs.add(Error, path+".faults."+f.Member, "severity %q: bad, warn or info", f.Severity)
			}
		}
		if len(t.Limits) > 0 && t.Kind != "analog" {
			c.fs.add(Error, path+".limits", "limits belong to an analog, not a %s", t.Kind)
		}
		for i, l := range t.Limits {
			lp := fmt.Sprintf("%s.limits[%d]", path, i)
			if l.Name == "" || l.Alarm == "" {
				c.fs.add(Error, lp, "a limit needs name and alarm (the member true while it is active)")
			}
			if !set("bad", "warn")[l.Severity] {
				c.fs.add(Error, lp+".severity", "%q: bad or warn", l.Severity)
			}
		}
		if t.FlowingAbove != nil && t.Kind != "analog" {
			c.fs.add(Error, path+".flowing-above", "belongs to an analog, not a %s", t.Kind)
		}
		for i, s := range t.Sections {
			sp := fmt.Sprintf("%s.sections[%d]", path, i)
			switch {
			case s.Table != nil && len(s.Rows) > 0:
				c.fs.add(Error, sp, "rows or a table, not both")
			case s.Table != nil:
				cols := set(s.Table.Columns...)
				if len(cols) == 0 {
					c.fs.add(Error, sp+".table.columns", "a table needs its columns")
				}
				for j, r := range s.Table.Rows {
					rp := fmt.Sprintf("%s.table.rows[%d]", sp, j)
					if w, _ := r.Widget(); w != "" {
						c.fs.add(Error, rp, "a table row is a label and a cell per column, not a %s", w)
					}
					for _, k := range sortedKeys(r.Cells) {
						if !cols[k] {
							c.fs.add(Error, rp+"."+k, "not a column (%s)", strings.Join(s.Table.Columns, ", "))
						}
						c.row(rp+"."+k, r.Cells[k], r.Each)
						if more := r.Cells[k].unknown(); len(more) > 0 {
							c.fs.add(Error, rp+"."+k, "unknown key %s (a cell has no cells)", strings.Join(more, ", "))
						}
					}
					c.repeats(rp, r)
				}
			default:
				for j, r := range s.Rows {
					rp := fmt.Sprintf("%s.rows[%d]", sp, j)
					if len(r.Cells) > 0 {
						c.fs.add(Error, rp, "unknown key %s (cells belong to a table)", strings.Join(sortedKeys(r.Cells), ", "))
					}
					c.row(rp, r, r.Each)
					c.repeats(rp, r)
				}
			}
		}
		for _, cp := range t.Companions {
			if _, ok := p.Types[cp.Type]; !ok {
				c.fs.add(Error, path+".companions."+cp.Suffix, "type %q is not in process.types", cp.Type)
			}
		}
	}
}

func (c *checker) row(path string, r Row, each []int) {
	w, _ := r.Widget()
	switch w {
	case "":
		c.fs.add(Error, path, "no widget: light, readout, toggle, number, time or command")
	case "two":
		c.fs.add(Error, path, "one widget per row")
	}
	if r.Severity != "" && !set("ok", "bad", "warn", "info")[r.Severity] {
		c.fs.add(Error, path+".severity", "%q: ok, bad, warn or info", r.Severity)
	}
	if r.None != nil && w != "time" {
		c.fs.add(Error, path+".none", "belongs to a time")
	}
	if (r.Above != "" || r.Below != "") && w != "number" {
		c.fs.add(Error, path, "above: and below: belong to a number")
	}
}

// repeats: {n} needs each, and each needs {n} somewhere.
func (c *checker) repeats(path string, r Row) {
	uses := strings.Contains(r.text(), "{n}")
	if uses && len(r.Each) == 0 {
		c.fs.add(Error, path, "{n} without each: (the values it repeats over)")
	}
	if !uses && len(r.Each) > 0 {
		c.fs.add(Warning, path+".each", "each: without {n}: every repeat is the same row")
	}
}

// text is every string of the row and its cells, for finding {n}.
func (r Row) text() string {
	t := strings.Join([]string{r.Label, r.Light, r.Readout, r.Toggle, r.Number, r.Time, r.Command, r.Confirm, r.Above, r.Below}, " ")
	for _, k := range sortedKeys(r.Cells) {
		t += " " + r.Cells[k].text()
	}
	return t
}
