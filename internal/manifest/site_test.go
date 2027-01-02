package manifest

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

// smallWater has every section and key that only `reef: 1` has.
const smallWater = `reef: 1
site: { id: example-water, name: "Small water system" }
places:
  well-site: { kind: site, name: "Well", status: existing, about: { ".": { from: talk, ref: r-1, by: operator } } }
  booster-site: { kind: site }
vlans: { 10: { name: control } }
networks:
  control: { cidr: 10.20.0.0/24, gateway: "@control+1", vlan: 10, about: { cidr: { from: agent, assumed: "a private range" } } }
  six: { cidr: "2001:db8::/64" }
devices:
  box1:
    kind: host
    in: booster-site
    addr: { control: "@control+10", six: "@six+10" }
    hwaddr: [ { mac: "02:00:5e:10:00:03", source: label } ]
    about: { addr.control: { from: talk, ref: r-1, by: operator }, "hwaddr[0].mac": { from: network, ref: c-1 } }
  sw1:
    kind: switch
    in: booster-site
    switch: { os: fsos, mgmt: "@control+2", vlans: { 10: control }, ports: { "Gi0/1.5": { mode: trunk, vlans: [10] } } }
    about:
      switch.ports.Gi0/1.5.vlans: { from: standard, ref: "joy: 4.2" }
      switch.mgmt: { from: document, ref: "list.xlsx 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef B4", others: [ { value: 10.20.0.3, from: import } ] }
links:
  - { a: box1/eth0, b: sw1/Gi0/1.5, kind: wire, status: planned, rate: 1, about: { rate: { from: import } } }
instances:
  box-1: { on: box1, status: planned }
  box-2: {}
units:
  well-1: { title: "Well 1", role: control, in: well-site, on: box-1, redundancy: none, may-stop-for: 30m, status: planned }
  booster-1: { role: control, in: booster-site, on: box-1, redundancy: standby }
  scada: { role: scada, in: booster-site, redundancy: none }
equipment:
  P101: { type: Pump, class: CentrifugalPump, in: well-site, unit: well-1, label: "Well pump", status: planned }
  TK_301: { type: Tank, in: booster-site, unit: booster-1, unverified: "not asked", about: { ".": { from: agent } } }
  P301: { type: Pump, in: booster-site }
flows:
  - { from: P101, to: TK_301, medium: water, status: planned, about: { medium: { from: talk, ref: r-1 } } }
  - { from: TK_301, to: P301 }
tweaks:
  - { id: address-plan, label: Network, group: Site, set: networks.control.cidr, value: network, affects: "every address", by: agent }
  - { id: well-stop, label: Stop, group: Site, set: units.well-1.may-stop-for, value: duration, min: 1m, max: 24h, step: 1m, affects: "standby", by: agent }
  - { id: rate, label: Rate, group: Site, set: "links[0].rate", value: number, min: 0.1, max: 10, step: 0.1, unit: Gb, affects: "speed", by: person }
  - { id: spare, label: Spare, group: Site, set: units.booster-1.redundancy, value: choice, choices: [none, standby], affects: "a standby", by: person }
  - { id: title, label: Title, group: Site, set: site.name, value: text, affects: "the title", by: person }
`

// edit is smallWater with each pair's first text replaced by its second. The first has to be there.
func edit(t *testing.T, pairs ...string) string {
	t.Helper()
	s := smallWater
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(s, pairs[i]) {
			t.Fatalf("no %q in the design", pairs[i])
		}
		s = strings.Replace(s, pairs[i], pairs[i+1], 1)
	}
	return s
}

func TestReefDesignLoads(t *testing.T) {
	if e := errorsOf(t, smallWater); e != "" {
		t.Fatal(e)
	}
	m, err := Load(strings.NewReader(smallWater))
	if err != nil {
		t.Fatal(err)
	}
	for what, c := range map[string][2]string{
		"gateway": {m.Networks["control"].Gateway, "10.20.0.1"}, "device": {m.Devices["box1"].Addr["control"], "10.20.0.10"},
		"IPv6": {m.Devices["box1"].Addr["six"], "2001:db8::a"}, "switch": {m.Devices["sw1"].Switch.Mgmt, "10.20.0.2"},
	} {
		if c[0] != c[1] {
			t.Errorf("%s: %s, want %s", what, c[0], c[1])
		}
	}
}

// What is missing while a design is being made is for a list of what is open, and no error.
func TestWhatIsStillMissingIsNoError(t *testing.T) {
	for name, pairs := range map[string][]string{
		"a unit with no instance":       {"on: box-1, redundancy: none", "redundancy: none"},
		"an instance with no machine":   {"{ on: box1, status: planned }", "{ status: planned }"},
		"equipment with no unit":        {"unit: well-1, label", "label"},
		"no time that a unit may stop":  {", may-stop-for: 30m", "", "  - { id: well-stop", "  # - { id: well-stop"},
		"a machine with no address":     {`addr: { control: "@control+10", six: "@six+10" }`, "addr: {}", "addr.control: { from: talk, ref: r-1, by: operator }, ", ""},
		"a standby":                     {"redundancy: none, may-stop-for", "redundancy: standby, may-stop-for"},
		"sources that disagree":         {"cidr: { from: agent, assumed: \"a private range\" }", "cidr: { from: talk, ref: r-1, others: [ { value: 10.9.0.0/24, from: document, ref: \"a " + strings.Repeat("0a", 32) + "\" } ] }"},
		"two units on no known machine": {"on: box1, status", "status"},
	} {
		if e := errorsOf(t, edit(t, pairs...)); e != "" {
			t.Errorf("%s: %s", name, e)
		}
	}
}

func TestFormatLines(t *testing.T) {
	const site = "site: {id: x}\n"
	for y, want := range map[string]string{
		"reef: 1\n" + site:                           "",
		"argonaut: 1\n" + site:                       "",
		site:                                         "no format line",
		"argonaut: 1\nreef: 1\n" + site:              "one format line",
		"argonaut: 0\nreef: 1\n" + site:              "one format line",
		"argonaut: 1\nreef: 0\n" + site:              "one format line",
		"argonaut:\nreef: 1\n" + site:                "one format line",
		"argonaut: 1\nreef:\n" + site:                "one format line",
		"argonaut: 1\n!!binary cmVlZg==: 1\n" + site: "one format line",
		"reef: 2\n" + site:                           "reef: 2 is not",
		"reef: 0\n" + site:                           "reef: 0 is not",
		"reef:\n" + site:                             "reef: 0 is not",
		"reef: one\n" + site:                         "cannot unmarshal",
		"argonaut: 2\n" + site:                       "argonaut: 2 is not",
		"argonaut:\n" + site:                         "argonaut: 0 is not",
		"reef: 1\nreef: 1\n" + site:                  "twice",
		"Reef: 1\n" + site:                           "not found",
	} {
		if got := errorsOf(t, y); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%q: %q, want %q", y, got, want)
		}
	}
}

// Each key that only `reef: 1` has is refused in `argonaut: 1`, whatever it holds and however it got there.
func TestReefKeysNeedTheReefLine(t *testing.T) {
	const base = "argonaut: 1\nsite: {id: x}\n"
	for _, key := range []string{"networks", "instances", "units", "equipment", "flows", "tweaks"} {
		empty := "{}"
		if key == "flows" || key == "tweaks" {
			empty = "[]"
		}
		for _, v := range []string{empty, "", "~"} {
			if got := errorsOf(t, base+key+": "+v+"\n"); !strings.Contains(got, "`reef: 1` can have: "+key) {
				t.Errorf("%s: %q: %q", key, v, got)
			}
		}
	}
	items := map[string]string{
		"places.s":   "places: {s: {kind: site, %s}}\n",
		"devices.d":  "devices: {d: {kind: server, %s}}\n",
		"links[0]":   "devices: {d: {kind: server}}\nlinks: [{a: d/1, b: plant, kind: wire, %s}]\n",
		"devices.d ": "devices: {d: {kind: server, <<: {%s}}}\n",
		"devices.e":  "devices: {c: &c {kind: server, %s}, e: *c}\n",
		"devices.f":  "devices: {c: &c {kind: server, %s}, f: {kind: server, <<: [*c]}}\n",
	}
	for at, y := range items {
		for _, key := range []string{"status: planned", "status: existing", `status: ""`, "status: ", "about: {}", "about: ", `about: {".": {from: import}}`, "!!binary c3RhdHVz: planned"} {
			want := strings.TrimSpace(at) + "." + strings.Split(key, ":")[0]
			if strings.HasPrefix(key, "!!") {
				want = strings.TrimSpace(at) + ".status"
			}
			if got := errorsOf(t, base+fmt.Sprintf(y, key)); !strings.Contains(got, "`reef: 1` can have") || !strings.Contains(got, want) {
				t.Errorf("%s with %s: %q", at, key, got)
			}
		}
	}
	// An address in a network, in every field that holds an address.
	for at, y := range addressFields("@control+1") {
		if got := errorsOf(t, base+y); !strings.Contains(got, "`reef: 1` can have") || !strings.Contains(got, at) {
			t.Errorf("%s: %q", at, got)
		}
	}
}

// The items that the format doesn't list can't say who says what, in either format.
func TestOnlyItemsSayWhoSaysWhat(t *testing.T) {
	for name, y := range map[string]string{
		"site": "site: {id: x, %s}\n", "sources": "site: {id: x}\nsources: {s: {%s}}\n", "guests": "site: {id: x}\nguests: {g: {kind: vm, in: c, %s}}\n",
		"clusters": "site: {id: x}\nclusters: {c: {kind: kubernetes, %s}}\n", "services": "site: {id: x}\nservices: {c: {kind: w, %s}}\n",
		"parts": "site: {id: x}\ndevices: {d: {kind: server, parts: {p: {%s}}}}\n", "tweaks": "site: {id: x}\ntweaks: [{id: a, %s}]\n",
	} {
		for _, key := range []string{"status: planned", "about: {}"} {
			if got := errorsOf(t, "reef: 1\n"+fmt.Sprintf(y, key)); !strings.Contains(got, "not found in type") {
				t.Errorf("%s with %s: %q", name, key, got)
			}
		}
	}
}

// addressFields is a design for each field that holds an address, by the field's path.
func addressFields(a string) map[string]string {
	a = `"` + a + `"`
	return map[string]string{
		"devices.d.addr.control":   "devices: {d: {kind: server, addr: {control: " + a + "}}}\n",
		"devices.d.bmc.addr":       "devices: {d: {kind: server, bmc: {serial: S, addr: " + a + "}}}\n",
		"devices.d.bmc.ntp[0]":     "devices: {d: {kind: server, bmc: {serial: S, addr: 10.9.0.1, ntp: [" + a + "]}}}\n",
		"devices.d.switch.mgmt":    "devices: {d: {kind: switch, switch: {os: fsos, mgmt: " + a + "}}}\n",
		"devices.d.plc.addr":       "devices: {d: {kind: plc, plc: {addr: " + a + "}}}\n",
		"clusters.c.addr.control":  "clusters: {c: {kind: active-directory, addr: {control: " + a + "}}}\n",
		"clusters.c.api.vip":       "clusters: {c: {kind: kubernetes, api: {vip: " + a + "}}}\n",
		"clusters.c.vip":           "clusters: {c: {kind: kubernetes, vip: " + a + "}}\n",
		"clusters.c.daemons.x.vip": "clusters: {c: {kind: kubernetes, daemons: {x: {vip: " + a + "}}}}\n",
		"guests.g.addr.control":    "devices: {h: {kind: server, incus: {project: p}}}\nguests: {g: {kind: vm, in: h, match: {instance: g}, addr: {control: " + a + "}}}\n",
		"services.s.addr":          "sources: {blackbox: {}}\ndevices: {h: {kind: server}}\nservices: {s: {kind: web, runs-on: h, addr: " + a + "}}\n",
	}
}

func TestAddressesInEveryField(t *testing.T) {
	const base = "reef: 1\nsite: {id: x}\nnetworks: {control: {cidr: 10.20.0.0/24}}\n"
	for at, y := range addressFields("@control+11") {
		if got := errorsOf(t, base+y); got != "" {
			t.Errorf("%s: %s", at, got)
		}
		m, err := Load(strings.NewReader(base + y))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, a := range m.addresses() {
			found = found || a.at == at && a.text == "10.20.0.11"
		}
		if !found {
			t.Errorf("%s is not resolved: %+v", at, m.addresses())
		}
	}
	for at, y := range addressFields("@nope+11") {
		if got := errorsOf(t, base+y); !strings.Contains(got, at+`: "@nope+11": "nope" is not in networks`) {
			t.Errorf("%s: %q", at, got)
		}
	}
}

func TestNth(t *testing.T) {
	for _, c := range []struct {
		net  string
		n    uint64
		want string
	}{
		{"10.20.0.0/24", 0, "10.20.0.0"}, {"10.20.0.0/24", 255, "10.20.0.255"}, {"10.20.0.0/24", 256, ""}, {"10.20.0.0/16", 256, "10.20.1.0"},
		{"255.255.255.0/24", 255, "255.255.255.255"}, {"255.255.255.0/24", 256, ""}, {"0.0.0.0/0", 1<<32 - 1, "255.255.255.255"}, {"0.0.0.0/0", 1 << 32, ""},
		{"10.0.0.0/8", 1<<64 - 1, ""}, {"10.0.0.7/32", 0, "10.0.0.7"}, {"10.0.0.7/32", 1, ""}, {"10.0.0.7/32", 1<<64 - 1, ""},
		{"2001:db8::/64", 1<<64 - 1, "2001:db8::ffff:ffff:ffff:ffff"}, {"2001:db8::/120", 256, ""}, {"2001:db8::/120", 255, "2001:db8::ff"},
		{"2001:db8::6/127", 1, "2001:db8::7"}, {"2001:db8::6/127", 1<<64 - 1, ""}, {"ffff:ffff:ffff:ffff:ffff:ffff:ffff:ff00/120", 256, ""},
		{"2001:db8:0:0:8000::/65", 1<<63 - 1, "2001:db8::ffff:ffff:ffff:ffff"}, {"2001:db8:0:0:8000::/65", 1 << 63, ""}, {"2001:db8:0:0:8000::/65", 1<<64 - 1, ""},
	} {
		a, ok := nth(netip.MustParsePrefix(c.net), c.n)
		if ok != (c.want != "") || ok && a.String() != c.want {
			t.Errorf("address %d of %s: %s %v, want %q", c.n, c.net, a, ok, c.want)
		}
	}
}

// Every rule of the format that the file alone can decide.
func TestReefDesignRefuses(t *testing.T) {
	const box, plan, stop = `control: "@control+10"`, "set: networks.control.cidr, value: network", "value: duration, min: 1m, max: 24h, step: 1m"
	const agent = `about: { cidr: { from: agent, assumed: "a private range" } }`
	sha := strings.Repeat("0a", 32)
	for name, c := range map[string]struct {
		pairs []string
		want  string
	}{
		// Addresses.
		"overflow of IPv4":              {[]string{box, `control: "@control+4294967296"`}, "outside the network"},
		"too large a number":            {[]string{box, `control: "@control+18446744073709551616"`}, "is not an address in a network"},
		"outside":                       {[]string{box, `control: "@control+256"`}, "outside the network"},
		"outside, IPv6":                 {[]string{`2001:db8::/64`, "2001:db8::/126"}, "outside the network"},
		"the network's own":             {[]string{box, `control: "@control+0"`}, "10.20.0.0 is the network address of control"},
		"broadcast":                     {[]string{box, `control: "@control+255"`}, "10.20.0.255 is the broadcast address of control"},
		"broadcast, plain, another key": {[]string{box, `other: 10.20.0.255`, "addr.control:", "addr.other:"}, "broadcast address of control"},
		"no number":                     {[]string{box, `control: "@control"`}, "is not an address in a network"},
		"an empty number":               {[]string{box, `control: "@control+"`}, "is not an address in a network"},
		"a zero before it":              {[]string{box, `control: "@control+010"`}, "is not an address in a network"},
		"a sign":                        {[]string{box, `control: "@control++10"`}, "is not an address in a network"},
		"hex":                           {[]string{box, `control: "@control+0x10"`}, "is not an address in a network"},
		"no name":                       {[]string{box, `control: "@+10"`}, "is not an address in a network"},
		"another network's":             {[]string{box, `control: "@six+10"`, `six: "@six+10"`, "x: 192.0.2.1"}, "outside the network control"},
		"a plain one outside":           {[]string{box, "control: 10.21.0.10"}, "outside the network control"},
		"no address":                    {[]string{box, "control: dhcp"}, "is not an IP address"},
		"twice":                         {[]string{box, `control: "@control+2"`}, "devices.sw1.switch.mgmt: 10.20.0.2 is also the address at devices.box1.addr.control"},
		"twice, one plain":              {[]string{box, "control: 10.20.0.2"}, "is also the address at"},
		"twice, mapped":                 {[]string{box, `other: "::ffff:10.20.0.2"`, "addr.control:", "addr.other:"}, "is also the address at"},
		"twice in one item":             {[]string{box, box + `, other: 10.20.0.10`}, "is also the address at devices.box1.addr.control"},
		"gateway outside":               {[]string{`"@control+1"`, "10.21.0.1"}, "networks.control.gateway: 10.21.0.1 is outside"},
		"gateway, no address":           {[]string{`"@control+1"`, "router"}, "networks.control.gateway"},
		"gateway, the network's own":    {[]string{`"@control+1"`, "10.20.0.0"}, "network address of control"},

		// Networks.
		"no cidr":              {[]string{`"2001:db8::/64"`, `""`}, "networks.six.cidr: required"},
		"not a network":        {[]string{`"2001:db8::/64"`, "10.1.2.3"}, "is not a network"},
		"an address in one":    {[]string{"10.20.0.0/24", "10.20.0.1/24"}, "the network is 10.20.0.0/24"},
		"a mapped network":     {[]string{`"2001:db8::/64"`, `"::ffff:10.0.0.0/120"`}, "is not a network"},
		"vlan not in vlans":    {[]string{"vlan: 10, about", "vlan: 11, about"}, "networks.control.vlan: VLAN 11 is not in the vlans catalogue"},
		"vlan 0":               {[]string{"vlan: 10, about", "vlan: 0, about"}, "is not a VLAN id"},
		"unknown key, network": {[]string{"vlan: 10, about", "dns: x, about"}, "field dns not found"},

		// Ids.
		"a unit and a device":         {[]string{"  scada: {", "  box1: {"}, "units.box1: the id is also that of devices.box1"},
		"equipment and a unit":        {[]string{"  P301: {", "  SCADA: {", "to: P301", "to: SCADA"}, "equipment.SCADA: the id is also that of units.scada"},
		"equipment twice":             {[]string{"  P301: {", "  p101: {", "to: P301", "to: p101"}, "equipment.p101: the id is also that of equipment.P101"},
		"an instance and a network":   {[]string{"  box-2: {}", "  six: {}"}, "instances.six: the id is also that of networks.six"},
		"a service and equipment":     {[]string{"instances:", "sources: {blackbox: {}}\nservices: {p301: {kind: w, addr: x, runs-on: box1}}\ninstances:"}, "the id is also that of"},
		"a network with a plus":       {[]string{"  six:", "  si+x:", ", six: \"@six+10\"", ""}, "can't be an id here"},
		"an instance with a capital":  {[]string{"  box-2: {}", "  Box-2: {}"}, "can't be an id here"},
		"a unit with a slash":         {[]string{"  scada: {", "  ../scada: {"}, "can't be an id here"},
		"a unit with a long name":     {[]string{"  scada: {", "  " + strings.Repeat("a", 64) + ": {"}, "can't be an id here"},
		"equipment with a dash":       {[]string{"  P301: {", "  P-301: {", "to: P301", "to: P-301"}, "can't be an id here"},
		"an empty id":                 {[]string{"  box-2: {}", `  "": {}`}, "an empty key"},
		"equipment of another script": {[]string{"  P301: {", "  Ñ1: {", "to: P301", "to: Ñ1"}, "can't be an id here"},

		// Instances, units, equipment, flows.
		"an instance on nothing":    {[]string{"on: box1, status", "on: box9, status"}, `instances.box-1.on: "box9" is not a device`},
		"no role":                   {[]string{"role: scada, ", ""}, "units.scada.role"},
		"another role":              {[]string{"role: scada, ", "role: hmi, "}, "units.scada.role"},
		"no redundancy":             {[]string{", redundancy: standby", ""}, "units.booster-1.redundancy"},
		"another redundancy":        {[]string{"redundancy: standby", "redundancy: hot"}, "units.booster-1.redundancy"},
		"a unit in no place":        {[]string{"role: scada, in: booster-site", "role: scada"}, "units.scada.in: required"},
		"a unit in another place":   {[]string{"role: scada, in: booster-site", "role: scada, in: moon"}, `"moon" is not a declared place`},
		"a unit on no instance":     {[]string{"on: box-1, redundancy: standby", "on: box1, redundancy: standby"}, `"box1" is not in instances`},
		"may stop for ever":         {[]string{"may-stop-for: 30m", "may-stop-for: ever"}, "units.well-1.may-stop-for"},
		"equipment with no type":    {[]string{"type: Tank, ", ""}, "equipment.TK_301.type: required"},
		"equipment in no place":     {[]string{"{ type: Pump, in: booster-site }", "{ type: Pump }"}, "equipment.P301.in: required"},
		"equipment in another unit": {[]string{"unit: booster-1", "unit: booster-9"}, `"booster-9" is not in units`},
		"equipment with an address": {[]string{"{ type: Pump, in: booster-site }", "{ type: Pump, in: booster-site, addr: {} }"}, "field addr not found"},
		"equipment with a match":    {[]string{"{ type: Pump, in: booster-site }", "{ type: Pump, in: booster-site, match: {} }"}, "field match not found"},
		"a flow from nothing":       {[]string{"{ from: TK_301, to: P301 }", "{ to: P301 }"}, "flows[1].from: required"},
		"a flow to a device":        {[]string{"{ from: TK_301, to: P301 }", "{ from: TK_301, to: box1 }"}, `flows[1].to: "box1" is not in equipment`},
		"a flow to itself":          {[]string{"{ from: TK_301, to: P301 }", "{ from: TK_301, to: TK_301 }"}, "to itself"},
		"a flow twice":              {[]string{"{ from: TK_301, to: P301 }", "{ from: P101, to: TK_301, medium: air }"}, "is also flows[0]"},

		"a flow of nothing": {[]string{"flows:\n", "flows:\n  -\n"}, "there is nothing in this entry"},
		"a link of nothing": {[]string{"links:\n", "links:\n  - ~\n"}, "there is nothing in this entry"},
		"a tweak of null":   {[]string{"tweaks:\n", "tweaks:\n  - null\n"}, "there is nothing in this entry"},

		// Who says what.
		"confirmed":                 {[]string{"{ on: box1, status: planned }", "{ on: box1, status: confirmed }"}, "never written"},
		"an empty status":           {[]string{"{ on: box1, status: planned }", "{ on: box1, status: \"\" }"}, "instances.box-1.status"},
		"unverified without a why":  {[]string{`unverified: "not asked"`, `unverified: ""`}, "equipment.TK_301.unverified: say why"},
		"no from":                   {[]string{agent, "about: { cidr: { ref: x } }"}, "networks.control.about.cidr.from"},
		"an empty about":            {[]string{agent, "about: { cidr: }"}, "has no value"},
		"another from":              {[]string{agent, "about: { cidr: { from: memory } }"}, `"memory"`},
		"another key in about":      {[]string{agent, "about: { cidr: { from: import, sure: 1 } }"}, "field sure not found"},
		"the agent's, not assumed":  {[]string{agent, "about: { cidr: { from: agent } }"}, "say why in `assumed`"},
		"the agent's, a blank why":  {[]string{agent, `about: { cidr: { from: agent, assumed: " " } }`}, "say why in `assumed`"},
		"an assumed item":           {[]string{`".": { from: talk, ref: r-1, by: operator }`, `".": { from: talk, ref: r-1, assumed: x }`}, "a whole item isn't assumed"},
		"an item of the agent's":    {[]string{`unverified: "not asked", `, ""}, "is `unverified`"},
		"others of an item":         {[]string{`".": { from: talk, ref: r-1, by: operator }`, `".": { from: import, others: [ { value: 1, from: import } ] }`}, "give its path"},
		"talk without a request":    {[]string{"addr.control: { from: talk, ref: r-1, by: operator }", "addr.control: { from: talk }"}, "the id of the request"},
		"network without a capture": {[]string{"{ from: network, ref: c-1 }", "{ from: network }"}, "the id of the capture"},
		"a document without a hash": {[]string{"list.xlsx 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef B4", "list.xlsx B4"}, "its sha256"},
		"a standard of nobody":      {[]string{"joy: 4.2", "4.2"}, "whose standard"},
		"a standard without a rule": {[]string{"joy: 4.2", "joy"}, "whose standard"},
		"another without a value":   {[]string{"{ value: 10.20.0.3, from: import }", "{ from: import }"}, "others[0].value: required"},
		"another without a from":    {[]string{"{ value: 10.20.0.3, from: import }", "{ value: 10.20.0.3 }"}, "others[0].from"},
		"another from the agent":    {[]string{"{ value: 10.20.0.3, from: import }", "{ value: 10.20.0.3, from: agent }"}, "no source that can disagree"},
		"another without its hash":  {[]string{"{ value: 10.20.0.3, from: import }", "{ value: 10.20.0.3, from: document, ref: a }"}, "its sha256"},
		"another with assumed":      {[]string{"{ value: 10.20.0.3, from: import }", "{ value: 1, from: import, assumed: x }"}, "field assumed not found"},
		"about nothing":             {[]string{"addr.control: {", "addr.office: {"}, "no value at this path"},
		"about a null":              {[]string{"kind: host\n", "kind: host\n    model:\n", "addr.control: {", "model: {"}, "has no value"},
		"about a place in no list":  {[]string{"hwaddr[0].mac", "hwaddr[1].mac"}, "no value at this path"},
		"about a word about it":     {[]string{"{ rate: { from: import } }", "{ status: { from: import } }"}, "status is no value of the site"},
		"about itself":              {[]string{"{ rate: { from: import } }", "{ rate: { from: import }, about.rate: { from: import } }"}, "no value of the site"},
		"about several values":      {[]string{"addr.control: {", "addr: {"}, "more than one value"},

		// Tweaks.
		"a tweak with no id":           {[]string{"id: address-plan, ", ""}, "tweaks[0].id"},
		"a tweak's id twice":           {[]string{"id: well-stop", "id: Address-Plan"}, "tweaks[1].id"},
		"a tweak with no label":        {[]string{"label: Network, ", ""}, "tweaks[0].label: required"},
		"a tweak of no group":          {[]string{"label: Network, group: Site, ", "label: Network, "}, "tweaks[0].group: required"},
		"a tweak that affects nothing": {[]string{`affects: "every address", `, ""}, "tweaks[0].affects: required"},
		"a tweak by nobody":            {[]string{`affects: "every address", by: agent`, `affects: "every address"`}, "tweaks[0].by"},
		"a tweak's old key":            {[]string{plan, "set: networks.control.cidr, kind: network"}, "field kind not found"},
		"a tweak of no type":           {[]string{plan, "set: networks.control.cidr"}, "tweaks[0].value"},
		"a tweak of nothing":           {[]string{plan, "value: network"}, "tweaks[0].set: required"},
		"no value there":               {[]string{"set: networks.control.cidr", "set: networks.office.cidr"}, "there is no value at"},
		"a whole item":                 {[]string{"set: networks.control.cidr", "set: networks.control"}, "is more than one value"},
		"a tweak of the format":        {[]string{"set: networks.control.cidr", "set: reef"}, "is no value of the site"},
		"a tweak of a tweak":           {[]string{"set: networks.control.cidr", "set: \"tweaks[1].max\""}, "is no value of the site"},
		"a tweak of who says it":       {[]string{"set: networks.control.cidr", "set: networks.control.about.cidr.from"}, "is no value of the site"},
		"a tweak of a status":          {[]string{"set: networks.control.cidr", "set: units.well-1.status"}, "is no value of the site"},
		"a value moved twice":          {[]string{"set: site.name, value: text", "set: units.well-1.may-stop-for, value: duration"}, "is also what tweaks[1] moves"},
		"a value with an anchor":       {[]string{"may-stop-for: 30m", "may-stop-for: &t 30m"}, "an anchor or an alias"},
		"a value of an alias":          {[]string{"name: \"Well\"", "name: &r 30m", "may-stop-for: 30m", "may-stop-for: *r"}, "an anchor or an alias"},
		"a value in an alias":          {[]string{"  scada: { role: scada, in: booster-site, redundancy: none }", "  scada: &s { role: scada, in: booster-site, redundancy: none }\n  other: *s", "set: units.booster-1.redundancy", "set: units.other.redundancy"}, "an anchor or an alias"},
		"a value of a merge":           {[]string{"  scada: { role: scada, in: booster-site, redundancy: none }", "  scada: { <<: { redundancy: none }, role: scada, in: booster-site }", "set: units.booster-1.redundancy", "set: units.scada.redundancy"}, "a merge (<<)"},
		"not a network now":            {[]string{"set: networks.control.cidr", "set: networks.control.gateway"}, "which isn't a network"},
		"not a duration now":           {[]string{"set: units.well-1.may-stop-for", "set: units.well-1.title"}, "which isn't a duration"},
		"not a number now":             {[]string{`set: "links[0].rate"`, "set: networks.control.gateway"}, "which isn't a number"},
		"a number as a text":           {[]string{`set: site.name`, "set: networks.control.vlan"}, "which isn't a text"},
		"no such choice now":           {[]string{"choices: [none, standby]", "choices: [none, hot]"}, "which isn't a choice"},
		"one choice":                   {[]string{"choices: [none, standby]", "choices: [standby]"}, "at least two"},
		"a choice twice":               {[]string{"choices: [none, standby]", "choices: [standby, standby]"}, "there twice"},
		"choices of a text":            {[]string{"set: site.name, value: text", "set: site.name, value: text, choices: [a, b]"}, "only a choice has them"},
		"a unit of a text":             {[]string{"set: site.name, value: text", "set: site.name, value: text, unit: m"}, "only a number has one"},
		"limits of a text":             {[]string{"set: site.name, value: text", "set: site.name, value: text, min: 1"}, "only a number or a duration has one"},
		"a bad limit":                  {[]string{stop, "value: duration, min: 1"}, "tweaks[1].min"},
		"a limit that is no number":    {[]string{"min: 0.1, max: 10", "min: .nan, max: 10"}, "tweaks[2].min"},
		"a step of nothing":            {[]string{"step: 0.1", "step: 0"}, "tweaks[2].step"},
		"min over max":                 {[]string{stop, "value: duration, min: 2h, max: 1h"}, "is more than max"},
		"now under min":                {[]string{stop, "value: duration, min: 1h"}, "outside min and max"},
		"now over max":                 {[]string{stop, "value: duration, max: 10m"}, "outside min and max"},
		"the file's hash in capitals":  {[]string{"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", strings.ToUpper(sha)}, "its sha256"},
	} {
		if got := errorsOf(t, edit(t, c.pairs...)); !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestAPathThatCanMeanTwoValues(t *testing.T) {
	d := "reef: 1\nsite: {id: x}\nvantages: {a: {runs-on: x, reaches: {b: one}}, a.reaches: {runs-on: x}}\ndevices:\n  d:\n    kind: server\n    parts: {p: {model: one}, p.model: {model: two}}\n    addr: {a: 192.0.2.1}\n" +
		"    budget: {a.b: 1, a: {b: 2}}\n    about: {%s: {from: import}}\n"
	if got := errorsOf(t, fmt.Sprintf(d, "budget.a.b")); !strings.Contains(got, "can mean more than one value") {
		t.Errorf("%q", got)
	}
	if got := errorsOf(t, fmt.Sprintf(d, "parts.p.model.model")); got != "" {
		t.Errorf("%q", got)
	}
}

// The agent's own tweaks are few in a group. A person's don't count, nor do those of other groups.
func TestTweaksOfTheAgent(t *testing.T) {
	d := func(n int, by string) string {
		var b strings.Builder
		b.WriteString("reef: 1\nsite: {id: x}\nplaces: {p: {kind: site}}\nunits:\n")
		for i := range n {
			fmt.Fprintf(&b, "  u%d: {role: scada, in: p, redundancy: none}\n", i)
		}
		b.WriteString("tweaks:\n")
		for i := range n {
			by, group := by, "Site"
			if by == "agent" && i%2 == 0 {
				group = " site"
			}
			fmt.Fprintf(&b, "  - {id: t%d, label: l, group: %q, set: units.u%d.redundancy, value: choice, choices: [none, standby], affects: a, by: %s}\n", i, group, i, by)
		}
		return b.String()
	}
	if got := errorsOf(t, d(MaxAgentTweaks, "agent")); got != "" {
		t.Error(got)
	}
	if got := errorsOf(t, d(MaxAgentTweaks+1, "agent")); !strings.Contains(got, "more than 6 tweaks") {
		t.Errorf("%q", got)
	}
	if got := errorsOf(t, d(20, "person")); got != "" {
		t.Error(got)
	}
}

// A path that is made to be looked up in very many ways ends.
func TestAPathIsBounded(t *testing.T) {
	deep := strings.Repeat("{a: {b: 1}, a.a: ", 60) + "1" + strings.Repeat("}", 60)
	d := "reef: 1\nsite: {id: x}\ndevices: {d: {kind: server, budget: " + deep + ", about: {%s: {from: import}}}}\n"
	for _, p := range []string{"budget." + strings.Repeat("a.", 200) + "a", strings.Repeat("a", maxPath+1)} {
		if got := errorsOf(t, fmt.Sprintf(d, p)); !strings.Contains(got, "no value at this path") {
			t.Errorf("%.40s: %q", p, got)
		}
	}
}
