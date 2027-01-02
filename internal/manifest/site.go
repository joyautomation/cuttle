package manifest

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// This file holds what only a `reef: 1` design has: who says what (status, about), and the sections for networks,
// instances, units, equipment, flows and tweaks (docs/GAP-REPORT.md section 2a).

// Said is what a place, device, link, network, instance, unit, equipment item or flow may say about itself.
type Said struct {
	// Status is "planned" (to be built) or "existing" (somebody says that it is there), which is the default.
	Status string `yaml:"status,omitempty"`
	// About says where a value comes from, by its path inside the item; "." stands for the whole item.
	About map[string]About `yaml:"about,omitempty"`
}

// About is where one value comes from.
type About struct {
	From    string  `yaml:"from"`
	Ref     string  `yaml:"ref,omitempty"`
	By      string  `yaml:"by,omitempty"`
	Assumed string  `yaml:"assumed,omitempty"` // why it is assumed; "" when it isn't
	Others  []Other `yaml:"others,omitempty"`  // sources that say another value
}

// Other is a source that disagrees.
type Other struct {
	Value any    `yaml:"value"`
	From  string `yaml:"from"`
	Ref   string `yaml:"ref,omitempty"`
}

// Network is one range of the address plan.
type Network struct {
	CIDR    string `yaml:"cidr"`
	Gateway string `yaml:"gateway,omitempty"`
	Vlan    *int   `yaml:"vlan,omitempty"`
	Meta    `yaml:",inline"`
	Said    `yaml:",inline"`
}

// Instance is an instance of Reef, by its name in system.yaml, and the device that it is on.
type Instance struct {
	On   string `yaml:"on,omitempty"`
	Meta `yaml:",inline"`
	Said `yaml:",inline"`
}

// Unit is one controller program, by the name of its folder in units/.
type Unit struct {
	Title      string `yaml:"title,omitempty"`
	Role       string `yaml:"role"` // control | scada
	In         string `yaml:"in"`
	On         string `yaml:"on,omitempty"` // an instance
	Redundancy string `yaml:"redundancy"`   // none | standby
	MayStopFor string `yaml:"may-stop-for,omitempty"`
	Meta       `yaml:",inline"`
	Said       `yaml:",inline"`
}

// PlantItem is one piece of equipment, by its id in the unit's plant.yaml. Type and Class are Nautilus's words.
type PlantItem struct {
	Type  string `yaml:"type"`
	Class string `yaml:"class,omitempty"`
	In    string `yaml:"in"`
	Unit  string `yaml:"unit,omitempty"`
	Label string `yaml:"label,omitempty"`
	Meta  `yaml:",inline"`
	Said  `yaml:",inline"`
}

// Flow is what goes from one piece of equipment to another.
type Flow struct {
	From   string `yaml:"from"`
	To     string `yaml:"to"`
	Medium string `yaml:"medium,omitempty"`
	Meta   `yaml:",inline"`
	Said   `yaml:",inline"`
}

// Tweak is a value of the design that a person may move. Its numbers and durations are kept as written.
type Tweak struct {
	ID      string   `yaml:"id"`
	Label   string   `yaml:"label"`
	Group   string   `yaml:"group"`
	Set     string   `yaml:"set"`   // the path of the value in this file
	Value   string   `yaml:"value"` // its type: number | duration | choice | text | network
	Min     string   `yaml:"min,omitempty"`
	Max     string   `yaml:"max,omitempty"`
	Step    string   `yaml:"step,omitempty"`
	Unit    string   `yaml:"unit,omitempty"`
	Choices []string `yaml:"choices,omitempty"`
	Affects string   `yaml:"affects"`
	By      string   `yaml:"by"` // agent | person
}

// MaxAgentTweaks is how many tweaks of one group may be the agent's own.
const MaxAgentTweaks = 6

var (
	// An equipment id is one of Nautilus's: it is the same in the unit's plant.yaml.
	equipmentID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,62}$`)
	siteID      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`)

	saidFrom = set("talk", "document", "import", "network", "standard", "agent")
	// The keys of an item that are about it. None of them is a value of the site.
	itemWords = set("status", "about", "unverified", "evidence", "note")

	standardRef = regexp.MustCompile(`^(project|customer|joy)[ :,]+[^ :,]`)
	fileHash    = regexp.MustCompile(`(^|[^0-9a-f])[0-9a-f]{64}($|[^0-9a-f])`)
)

// reefFormat holds a `reef: 1` design to what the file alone can decide. What is still missing in a design that is
// being made (a unit with no instance, an instance with no machine) is no error.
func (c *checker) reefFormat() {
	*c.fs = append(*c.fs, c.m.early...)
	c.ids()
	c.networks()
	c.plant()
	if c.m.doc == nil {
		c.fs.add(Error, "site.yaml", "not loaded from a file, so its paths can't be checked")
		return
	}
	x := newFields()
	c.said(x)
	c.tweaks(x)
}

// foldID is an id without the difference of capitals.
func foldID(s string) string { return strings.ToLower(strings.ToUpper(s)) }

// ids: each id is there once in all sections together, so that what covers it and the findings about it are clear.
func (c *checker) ids() {
	first := map[string]Entity{}
	for _, e := range c.m.Entities() {
		at := e.Section + "." + e.ID
		ok, can := true, ""
		switch e.Section {
		case "instances", "units":
			ok, can = ValidCuttleName(e.ID), "lower-case letters, digits and dashes"
		case "equipment":
			ok, can = equipmentID.MatchString(e.ID), "letters, digits and underscores, a letter first"
		case "networks":
			ok, can = siteID.MatchString(e.ID), "letters, digits, dashes and underscores"
		}
		if !ok {
			c.fs.add(Error, at, "%q can't be an id here (%s, at most 63)", e.ID, can)
		}
		if prev, taken := first[foldID(e.ID)]; taken {
			c.fs.add(Error, at, "the id is also that of %s.%s (capitals make no difference)", prev.Section, prev.ID)
			continue
		}
		first[foldID(e.ID)] = e
	}
}

// required says so when a word that the design needs is missing.
func (c *checker) required(at, v string) bool {
	if strings.TrimSpace(v) == "" {
		c.fs.add(Error, at, "required")
		return false
	}
	return true
}

func (c *checker) place(at, in string) {
	if _, ok := c.m.Places[in]; c.required(at, in) && !ok {
		c.fs.add(Error, at, "%q is not a declared place", in)
	}
}

func (c *checker) networks() {
	for _, id := range sortedKeys(c.m.Networks) {
		n, at := c.m.Networks[id], "networks."+id
		if c.required(at+".cidr", n.CIDR) {
			if _, err := ParseNetwork(n.CIDR); err != nil {
				c.fs.add(Error, at+".cidr", "%v", err)
			}
		}
		if n.Vlan != nil {
			c.vlanKnown(at+".vlan", *n.Vlan)
		}
	}
}

// plant: instances, units, equipment and flows.
func (c *checker) plant() {
	for _, id := range sortedKeys(c.m.Instances) {
		if on := c.m.Instances[id].On; on != "" {
			if _, ok := c.m.Devices[on]; !ok {
				c.fs.add(Error, "instances."+id+".on", "%q is not a device", on)
			}
		}
	}
	for _, id := range sortedKeys(c.m.Units) {
		u, at := c.m.Units[id], "units."+id
		if u.Role != "control" && u.Role != "scada" {
			c.fs.add(Error, at+".role", "%q: control or scada", u.Role)
		}
		if u.Redundancy != "none" && u.Redundancy != "standby" {
			c.fs.add(Error, at+".redundancy", "%q: none or standby", u.Redundancy)
		}
		c.place(at+".in", u.In)
		if _, ok := c.m.Instances[u.On]; u.On != "" && !ok {
			c.fs.add(Error, at+".on", "%q is not in instances", u.On)
		}
		if u.MayStopFor != "" {
			if _, err := ParseAge(u.MayStopFor); err != nil {
				c.fs.add(Error, at+".may-stop-for", "%q is not a duration (30m, 1h)", u.MayStopFor)
			}
		}
	}
	for _, id := range sortedKeys(c.m.Equipment) {
		e, at := c.m.Equipment[id], "equipment."+id
		c.required(at+".type", e.Type)
		c.place(at+".in", e.In)
		if _, ok := c.m.Units[e.Unit]; e.Unit != "" && !ok {
			c.fs.add(Error, at+".unit", "%q is not in units", e.Unit)
		}
	}
	seen := map[[2]string]int{}
	for i, f := range c.m.Flows {
		at := fmt.Sprintf("flows[%d]", i)
		for _, e := range [][2]string{{".from", f.From}, {".to", f.To}} {
			if _, ok := c.m.Equipment[e[1]]; c.required(at+e[0], e[1]) && !ok {
				c.fs.add(Error, at+e[0], "%q is not in equipment", e[1])
			}
		}
		if f.From == f.To {
			c.fs.add(Error, at, "a flow from %q to itself", f.From)
		}
		k := [2]string{f.From, f.To}
		if prev, twice := seen[k]; twice {
			c.fs.add(Error, at, "the flow from %q to %q is also flows[%d]", f.From, f.To, prev)
			continue
		}
		seen[k] = i
	}
}

// said checks status, unverified and about of every item that can have them.
func (c *checker) said(x *fields) {
	m := c.m
	section := func(name string, of func(id string) Said) {
		s, _ := x.get(m.doc, name)
		for _, f := range x.of(s.val) {
			c.saidOf(x, name+"."+f.key, f.val, of(f.key))
		}
	}
	section("places", func(id string) Said { return m.Places[id].Said })
	section("devices", func(id string) Said { return m.Devices[id].Said })
	section("networks", func(id string) Said { return m.Networks[id].Said })
	section("instances", func(id string) Said { return m.Instances[id].Said })
	section("units", func(id string) Said { return m.Units[id].Said })
	section("equipment", func(id string) Said { return m.Equipment[id].Said })
	list := func(name string, n int, of func(i int) Said) {
		s, _ := x.get(m.doc, name)
		if n > 0 && (s.val == nil || len(s.val.Content) != n) {
			c.fs.add(Error, name, "the list can't be told from the file")
			return
		}
		for i := range n {
			c.saidOf(x, fmt.Sprintf("%s[%d]", name, i), real(s.val.Content[i]), of(i))
		}
	}
	list("links", len(m.Links), func(i int) Said { return m.Links[i].Said })
	list("flows", len(m.Flows), func(i int) Said { return m.Flows[i].Said })
}

func (c *checker) saidOf(x *fields, at string, n *yaml.Node, s Said) {
	if _, there := x.get(n, "status"); there && s.Status != "planned" && s.Status != "existing" {
		c.fs.add(Error, at+".status", "%q: planned or existing (that something is confirmed is worked out from evidence, never written)", s.Status)
	}
	why, unverified := x.get(n, "unverified")
	if unverified && (why.val.Kind != yaml.ScalarNode || isNull(why.val) || strings.TrimSpace(why.val.Value) == "") {
		c.fs.add(Error, at+".unverified", "say why")
	}
	for _, p := range sortedKeys(s.About) {
		a, ap := s.About[p], at+".about."+p
		c.source(ap, a.From, a.Ref)
		switch {
		case p == ".":
			if a.Assumed != "" {
				c.fs.add(Error, ap+".assumed", "a whole item isn't assumed but `unverified`")
			}
			if len(a.Others) > 0 {
				c.fs.add(Error, ap+".others", "sources disagree about a value: give its path")
			}
			if a.From == "agent" && !unverified {
				c.fs.add(Error, ap, "an item that the agent came up with is `unverified`")
			}
		case a.From == "agent" && strings.TrimSpace(a.Assumed) == "":
			c.fs.add(Error, ap, "a value that the agent came up with is assumed: say why in `assumed`")
		}
		for i, o := range a.Others {
			op := fmt.Sprintf("%s.others[%d]", ap, i)
			if o.Value == nil {
				c.fs.add(Error, op+".value", "required: what this source says")
			}
			c.source(op, o.From, o.Ref)
			if o.From == "agent" {
				c.fs.add(Error, op+".from", "the agent is no source that can disagree")
			}
		}
		if p == "." {
			continue
		}
		switch is := x.at(n, p); {
		case len(is) == 0 || len(is) == 1 && isNull(is[0].node):
			c.fs.add(Error, ap, "there is no value at this path in %s", at)
		case len(is) > 1:
			c.fs.add(Error, ap, "the path can mean more than one value of %s", at)
		case itemWords[is[0].steps[0]]:
			c.fs.add(Error, ap, "%s is no value of the site", is[0].steps[0])
		case !isValue(is[0].node):
			c.fs.add(Error, ap, "this is more than one value: give the path of one")
		}
	}
}

// source checks where a value is said to come from. Nothing here can say whether it is true.
func (c *checker) source(at, from, ref string) {
	if !saidFrom[from] {
		c.fs.add(Error, at+".from", "%q: %s", from, strings.Join(sortedKeys(saidFrom), ", "))
		return
	}
	switch {
	case from == "standard" && !standardRef.MatchString(ref):
		c.fs.add(Error, at+".ref", "%q: whose standard (project, customer or joy), and then the rule", ref)
	case from == "document" && !fileHash.MatchString(ref):
		c.fs.add(Error, at+".ref", "%q: the file's name, its sha256 (64 lower-case hex digits) and the page or cell", ref)
	case (from == "talk" || from == "network") && strings.TrimSpace(ref) == "":
		c.fs.add(Error, at+".ref", "required: the id of the %s", map[string]string{"talk": "request", "network": "capture"}[from])
	}
}

// tweaks checks that each one moves one value that is there, within its own limits.
func (c *checker) tweaks(x *fields) {
	ids, values, own := map[string]string{}, map[*yaml.Node]string{}, map[string]int{}
	for i, t := range c.m.Tweaks {
		at := fmt.Sprintf("tweaks[%d]", i)
		if !siteID.MatchString(t.ID) {
			c.fs.add(Error, at+".id", "%q can't be an id (letters, digits, dashes and underscores, at most 63)", t.ID)
		} else if prev, twice := ids[foldID(t.ID)]; twice {
			c.fs.add(Error, at+".id", "%q is also the id of %s (capitals make no difference)", t.ID, prev)
		} else {
			ids[foldID(t.ID)] = at
		}
		c.required(at+".label", t.Label)
		c.required(at+".group", t.Group)
		c.required(at+".affects", t.Affects)
		switch t.By {
		case "person":
		case "agent":
			g := foldID(strings.TrimSpace(t.Group))
			if own[g]++; own[g] == MaxAgentTweaks+1 {
				c.fs.add(Error, at, "more than %d tweaks of the group %q are the agent's", MaxAgentTweaks, t.Group)
			}
		default:
			c.fs.add(Error, at+".by", "%q: agent or person", t.By)
		}
		if !c.required(at+".set", t.Set) {
			continue
		}
		is := x.at(c.m.doc, t.Set)
		switch {
		case len(is) == 0 || len(is) == 1 && isNull(is[0].node):
			c.fs.add(Error, at+".set", "there is no value at %q", t.Set)
			continue
		case len(is) > 1:
			c.fs.add(Error, at+".set", "%q can mean more than one value", t.Set)
			continue
		}
		v := is[0]
		last := v.steps[len(v.steps)-1]
		switch {
		case v.node.Kind != yaml.ScalarNode:
			c.fs.add(Error, at+".set", "%q is more than one value", t.Set)
			continue
		case v.steps[0] == "reef" || v.steps[0] == "tweaks" || itemWords[last] || len(v.steps) > 2 && v.steps[2] == "about":
			c.fs.add(Error, at+".set", "%q is no value of the site", t.Set)
			continue
		case v.shared:
			c.fs.add(Error, at+".set", "%q is written once for more than one place (an anchor or an alias), so that moving it moves more", t.Set)
			continue
		}
		if prev, twice := values[v.node]; twice {
			c.fs.add(Error, at+".set", "%q is also what %s moves", t.Set, prev)
		} else {
			values[v.node] = at
		}
		c.tweakValue(at, t, v.node)
	}
}

// tweakValue holds the value that is there, and the limits, to the tweak's type.
func (c *checker) tweakValue(at string, t Tweak, n *yaml.Node) {
	var read func(s string) (float64, bool)
	ok := true
	switch t.Value {
	case "number":
		read = func(s string) (float64, bool) {
			v, err := strconv.ParseFloat(s, 64)
			return v, err == nil && !math.IsInf(v, 0) && !math.IsNaN(v)
		}
		ok = n.ShortTag() == "!!int" || n.ShortTag() == "!!float"
	case "duration":
		read = func(s string) (float64, bool) {
			d, err := ParseAge(s)
			return float64(d), err == nil
		}
	case "choice":
		seen := map[string]bool{}
		for _, w := range t.Choices {
			if seen[w] || w == "" {
				c.fs.add(Error, at+".choices", "%q is empty or there twice", w)
			}
			seen[w] = true
		}
		if len(t.Choices) < 2 {
			c.fs.add(Error, at+".choices", "a choice has at least two")
		}
		ok = seen[n.Value]
	case "text":
		ok = n.ShortTag() == "!!str"
	case "network":
		_, err := ParseNetwork(n.Value)
		ok = err == nil
	default:
		c.fs.add(Error, at+".value", "%q: number, duration, choice, text or network", t.Value)
		return
	}
	if t.Value != "choice" && len(t.Choices) > 0 {
		c.fs.add(Error, at+".choices", "only a choice has them")
	}
	if t.Value != "number" && t.Unit != "" {
		c.fs.add(Error, at+".unit", "only a number has one")
	}
	var now float64
	if read != nil && ok {
		now, ok = read(n.Value)
	}
	if !ok {
		c.fs.add(Error, at+".set", "%q is %q now, which isn't a %s it can have", t.Set, n.Value, t.Value)
	}
	limit := map[string]float64{}
	for _, l := range [][2]string{{"min", t.Min}, {"max", t.Max}, {"step", t.Step}} {
		if l[1] == "" {
			continue
		}
		if read == nil {
			c.fs.add(Error, at+"."+l[0], "only a number or a duration has one")
			continue
		}
		v, good := read(l[1])
		if !good || l[0] == "step" && v <= 0 {
			c.fs.add(Error, at+"."+l[0], "%q is not a %s it can be", l[1], t.Value)
			continue
		}
		limit[l[0]] = v
	}
	least, hasLeast := limit["min"]
	most, hasMost := limit["max"]
	if hasLeast && hasMost && least > most {
		c.fs.add(Error, at+".min", "%s is more than max, %s", t.Min, t.Max)
	} else if ok && (hasLeast && now < least || hasMost && now > most) {
		c.fs.add(Error, at+".set", "%q is %q now, outside min and max", t.Set, n.Value)
	}
}
