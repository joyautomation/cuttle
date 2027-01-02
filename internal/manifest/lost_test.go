package manifest

import (
	"fmt"
	"strings"
	"testing"
)

// What YAML accepts and the decoder leaves out, or takes for another value, without an error.
func TestNothingOfADesignIsLost(t *testing.T) {
	const places = "site: {id: x}\nplaces: {y: {kind: site}}\n"
	for name, c := range map[string]struct {
		y        string
		argonaut bool // refused in `argonaut: 1` too: there is something that is dropped or changed
	}{
		"a device under null":             {"devices: {null: {kind: server}}", true},
		"a device under ~":                {"devices: {~: {kind: server}}", true},
		"a device under nothing":          {"devices:\n  : {kind: server}", true},
		"a device under NULL":             {"devices: {NULL: {kind: server}}", true},
		"a device under a tagged null":    {"devices: {!!null null: {kind: server}}", true},
		"a device under an aliased null":  {"sources: {s: {type: &n ~}}\ndevices: {*n : {kind: server}}", true},
		"a null key at the top":           {"~: {a: 1}", true},
		"a null key in a place":           {"devices: {d: {kind: server, ~: planned}}", true},
		"a null key in a list's item":     {"links: [{a: plant, b: plant, kind: wire, ~: 1}]", true},
		"a null key in a map of words":    {"devices: {d: {kind: server, bmc: {addr: 192.0.2.1, serial: S, bios: {~: Enabled}}}}", true},
		"a null key in a serial":          {"devices: {d: {kind: server, serial: {~: S}}}", true},
		"a null VLAN":                     {"vlans: {~: {name: a}}", true},
		"a null in a list of items":       {"links: [~]", true},
		"a null in a list of words":       {"devices: {d: {kind: server, bmc: {addr: 192.0.2.1, serial: S, ntp: [~]}}}", true},
		"a null in a list of numbers":     {"devices: {d: {kind: switch, switch: {os: fsos, vlans: {1: a}, ports: {p: {mode: trunk, vlans: [1, ~]}}}}}", true},
		"an aliased null in a list":       {"sources: {s: {type: &n ~}}\nlinks: [*n]", true},
		"a null key in a merge":           {"devices: {d: {kind: server, <<: {~: 1}}}", true},
		"a VLAN twice, in two bases":      {"vlans: {10: {name: a}, 0xA: {name: b}}", true},
		"a device twice, once in base64":  {"devices: {abc: {kind: server}, !!binary YWJj: {kind: nas}}", true},
		"a device twice, once by alias":   {"sources: {s: {type: &n abc}}\ndevices: {abc: {kind: server}, *n : {kind: nas}}", true},
		"a part of a VLAN":                {"devices: {d: {kind: switch, switch: {os: fsos, vlans: {10: a}, ports: {p: {mode: access, vlan: 10.7}}}}}", true},
		"a number twice, in free form":    {"bindings: {a: {10: x, 0xA: y}}", true},
		"a truth twice, in free form":     {"bindings: {a: [{true: x, True: y}]}", true},
		"a null key in free form":         {"bindings: {a: {~: x}}", true},
		"a VLAN under a fraction":         {"vlans: {10.5: {name: a}}", true},
		"a switch's VLAN under one":       {"devices: {d: {kind: switch, switch: {os: fsos, vlans: {10.5: a}}}}", true},
		"a huge number of a VLAN":         {"links: [{a: plant, b: plant, kind: wire, vlan: -1e300}]", true},
		"a merge over the item's own key": {"devices: {10: {kind: server}, <<: {10: {kind: nas}}}", true},

		"an empty key":                {`devices: {"": {kind: server}}`, false},
		"a key with a tag":            {"devices: {!!str d: {kind: server}}", false},
		"a key in base64":             {"devices: {!!binary YWJj: {kind: server}}", false},
		"a key that says merge":       {"devices: {d: {kind: server, !!merge model: m}}", false},
		"a key with a tag of its own": {"devices: {!x d: {kind: server}}", false},
		"a key by alias":              {"sources: {s: {type: &n abc}}\ndevices: {*n : {kind: server}}", false},
		"a merge":                     {"devices: {d: {<<: {kind: server}}}", false},
		"a merge with a tag":          {"devices: {d: {!!merge <<: {kind: server}}}", false},
		"a value with a tag":          {"devices: {d: {kind: server, model: !!str 10}}", false},
		"a value in base64":           {"devices: {d: {kind: server, model: !!binary YWJj}}", false},
		"a value of nothing":          {"devices: {d: {kind: server, model: }}", false},
		"an item of nothing":          {"sources: {blackbox: }", false},
		"a section of nothing":        {"devices:", false},
		"a VLAN in hex":               {"vlans: {0xA: {name: a}}", false},
		"a VLAN with a zero":          {"vlans: {010: {name: a}}", false},
		"a number with a zero":        {"links: [{a: plant, b: plant, kind: wire, rate: 010}]", false},
		"a number with an exponent":   {"links: [{a: plant, b: plant, kind: wire, rate: 1e1}]", false},
		"a VLAN with an exponent":     {"vlans: {1e1: {name: a}}", false},
		"a number in a base":          {"links: [{a: plant, b: plant, kind: wire, vlan: 0x10}]", false},
		"no number":                   {"links: [{a: plant, b: plant, kind: wire, rate: .nan}]", false},
	} {
		if got := errorsOf(t, "reef: 1\n"+places+c.y+"\n"); !strings.Contains(got, "load: ") || !strings.Contains(got, "line ") {
			t.Errorf("reef, %s: %q", name, got)
		}
		got := errorsOf(t, "argonaut: 1\n"+places+c.y+"\n")
		if lost := strings.Contains(got, "load: ") && strings.Contains(got, "line "); lost != c.argonaut {
			t.Errorf("argonaut, %s: %q", name, got)
		}
	}
	// Keys that the decoder tells apart are two keys.
	for _, y := range []string{"bindings: {a: {1: x, 1.0: y}}", "bindings: {10: x, 0xA: y}"} {
		if got := errorsOf(t, "argonaut: 1\n"+places+y+"\n"); got != "" {
			t.Errorf("%s: %q", y, got)
		}
	}
	// The sections that only `reef: 1` has.
	for _, y := range []string{
		"units: {null: {role: nonsense}}", "instances: {Null: {on: nowhere}}", "networks: {~: {cidr: x}}", "equipment: {NULL: {type: x}}", "flows: [~]", "flows:\n  -", "tweaks: [null]",
		"units: {u: {role: control, in: y, redundancy: none, may-stop-for: }}", "networks: {n: {cidr: 10.0.0.0/8, vlan: 1.5}}", "instances: {i: }",
		"equipment: {P1: {type: T, in: y, about: {type: {from: import, others: [{value: ~, from: import}]}}}}",
	} {
		if got := errorsOf(t, "reef: 1\n"+places+y+"\n"); !strings.Contains(got, "load: ") || !strings.Contains(got, "line ") {
			t.Errorf("%s: %q", y, got)
		}
	}
	// A word that only looks like one of these is as good as any other.
	if got := errorsOf(t, "reef: 1\n"+places+`units: {"null": {role: scada, in: y, redundancy: none}}`+"\n"); got != "" {
		t.Error(got)
	}
}

// A key that is tagged as a merge is one only if it is also written `<<`, for the decoder and for the checks.
func TestATagHidesNoKey(t *testing.T) {
	const p = "site: {id: x}\n"
	for _, tag := range []string{"!!merge ", "!<tag:yaml.org,2002:merge> ", "!<!!merge> ", "! ", "!!str ", "!m "} {
		for y, want := range map[string]string{
			"argonaut: 1\n" + p + "places: {y: {kind: site}}\n%sunits: {u1: {role: control, in: y, redundancy: none}}\n":            "`reef: 1` can have: units",
			"argonaut: 1\n" + p + "%sinstances: {box-1: {}}\n":                                                                      "`reef: 1` can have: instances",
			"argonaut: 1\n" + p + "places: {y: {kind: site, %sstatus: planned}}\n":                                                  "places.y.status",
			"argonaut: 1\n" + p + "places: {y: {kind: site, %sabout: {kind: {from: agent}}}}\n":                                     "places.y.about",
			"argonaut: 1\n" + p + "places: {y: {kind: site, <<: {%sstatus: planned}}}\n":                                            "places.y.status",
			"argonaut: 1\n" + p + "places: {y: {kind: site, %s<<: {status: planned}}}\n":                                            "",
			"argonaut: 1\n" + p + "%sreef: 1\n":                                                                                     "one format line",
			"reef: 1\n" + p + "%sargonaut: 1\n":                                                                                     "one format line",
			"reef: 1\n" + p + "places: {y: {kind: site, %sstatus: confirmed}}\n":                                                    "",
			"reef: 1\n" + p + "%slinks: [{}]\n":                                                                                     "",
			"reef: 1\n" + p + "%slinks: []\n%sflows: [{from: a, to: b}]\n":                                                          "",
			"reef: 1\n" + p + "%sunits: {u: {}}\n%stweaks: [{}]\n%snetworks: {n: {}}\n%sequipment: {e: {}}\n%sinstances: {I: {}}\n": "",
		} {
			y = strings.ReplaceAll(y, "%s", tag)
			if got := errorsOf(t, y); got == "" || !strings.Contains(got, want) {
				t.Errorf("%q: %q, want %q", y, got, want)
			}
		}
	}
}

// The work for an address doesn't grow with the number of networks.
func TestManyNetworks(t *testing.T) {
	allocs := func(n int) float64 {
		m := &Manifest{Reef: 1, Networks: map[string]Network{}, Devices: map[string]Device{}}
		for i := range n {
			id := fmt.Sprintf("n%d", i)
			m.Networks[id] = Network{CIDR: fmt.Sprintf("10.%d.%d.0/24", i/256, i%256)}
			m.Devices["d"+id] = Device{Addr: map[string]string{id: "@" + id + "+5"}}
		}
		got := testing.AllocsPerRun(1, m.resolveAddresses)
		if len(m.early) > 0 {
			t.Fatal(m.early[0])
		}
		return got
	}
	if small, large := allocs(200), allocs(2000); large > 15*small {
		t.Errorf("%.0f allocations for 200 networks, and %.0f for 2000", small, large)
	}
}
