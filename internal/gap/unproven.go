package gap

import (
	"fmt"
	"strings"
)

// unprovenCheck gives one finding for each network, instance, unit, piece of equipment and flow of a `reef: 1` design,
// so that none of them passes in silence: no check of this version proves one. A check that proves a kind of them
// takes its loop out of Run.
type unprovenCheck struct{}

func (unprovenCheck) Layer() string       { return "site" }
func (unprovenCheck) CaptureKind() string { return "" }

func (unprovenCheck) Run(in *Input) []Finding {
	m := in.Design.Site
	var out []Finding
	add := func(what, entity, key, path, unverified, closer string, expected ...string) {
		status := StatusUnobserved
		if unverified != "" {
			status = StatusUnverified
		}
		var words []string
		for _, w := range expected {
			if w != "" {
				words = append(words, w)
			}
		}
		var tests []string
		if key == "" { // what covers one end of a flow doesn't cover the flow
			tests = testsCovering(in.Design, entity)
		}
		out = append(out, mk("site", entity, what, key, status, None, strings.Join(words, ", "), "this version has no check that proves this "+what,
			&DesignRef{File: "site.yaml", Path: path}, nil, tests, closer))
	}
	part := func(word, v string) string {
		if v == "" {
			return ""
		}
		return word + " " + v
	}
	for _, id := range sortedMapKeys(m.Networks) {
		n := m.Networks[id]
		add("network", id, "", "networks."+id, n.Unverified, CloserPerson, n.CIDR, part("gateway", n.Gateway))
	}
	for _, id := range sortedMapKeys(m.Instances) {
		i := m.Instances[id]
		add("instance", id, "", "instances."+id, i.Unverified, CloserPerson, part("on", i.On))
	}
	for _, id := range sortedMapKeys(m.Units) {
		u := m.Units[id]
		add("unit", id, "", "units."+id, u.Unverified, CloserAgent, "role "+u.Role, part("on", u.On))
	}
	for _, id := range sortedMapKeys(m.Equipment) {
		e := m.Equipment[id]
		add("equipment", id, "", "equipment."+id, e.Unverified, CloserPerson, strings.TrimSpace(e.Type+" "+e.Class), part("unit", e.Unit))
	}
	for i, f := range m.Flows {
		add("flow", f.From, f.To, fmt.Sprintf("flows[%d]", i), f.Unverified, CloserPerson, "to "+f.To, f.Medium)
	}
	return out
}
