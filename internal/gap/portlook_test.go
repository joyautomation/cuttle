package gap

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestInterfaceStatusLinkIsTheLastColumn(t *testing.T) {
	txt := `Interface               Mode     Speed/Duplex  Media Type  Flow Control  Max Frame  Excessive  Link
----------------------  -------  ------------  ----------  ------------  ---------  ---------  --------
GigabitEthernet 1/1     enabled  Auto          rj45        disabled      10240      Discard    1Gfdx
10GigabitEthernet 1/1   enabled  10Gfdx        sfp         disabled      10240      Discard    Down
GigabitEthernet  1/2    enabled  Auto          rj45   disabled   10240   Discard    down
`
	ps, order, err := parseInterfaceStatus(txt)
	if err != nil || len(order) != 3 {
		t.Fatal(err, order)
	}
	if !ps["gigabitethernet 1/1"].Up || ps["10gigabitethernet 1/1"].Up || ps["gigabitethernet 1/2"].Up {
		t.Errorf("%+v", ps)
	}
	for name, bad := range map[string]string{
		"no header":   "GigabitEthernet 1/1 enabled Auto rj45 disabled 10240 Discard 1Gfdx\n",
		"odd link":    strings.Replace(txt, "1Gfdx", "Sideways", 1),
		"short row":   txt + "GigabitEthernet 1/11\n",
		"dup":         txt + "GigabitEthernet 1/1     enabled  Auto  rj45  disabled  10240  Discard  Down\n",
		"header only": "Interface Mode Link\n------\n",
	} {
		if _, _, err := parseInterfaceStatus(bad); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

func TestMacTableRows(t *testing.T) {
	txt := `Type    VID  MAC Address       Ports
Static  1    02:00:5e:10:00:99  CPU
Static  30   01:00:5e:00:00:fb GigabitEthernet 1/4,17-19
Static  1    ff:ff:ff:ff:ff:ff GigabitEthernet 1/1-28 10GigabitEthernet 1/1-4 CPU
Dynamic 1    02:00:5E:10:00:01 GigabitEthernet 1/17
Dynamic 10   02-00-5e-10-00-01 GigabitEthernet 1/17
Dynamic 1    02:00:5e:10:00:02 GigabitEthernet 1/1
Dynamic 1    02:00:5e:10:00:12 GigabitEthernet 1/12
Dynamic 1    02:00:5e:10:00:03 10GigabitEthernet 1/1
Dynamic 1    02:00:5e:10:00:04 GigabitEthernet 1/4,17-19
Dynamic 1    02:00:5e:10:00:05 CPU
`
	got, err := parseMacTable("t", txt)
	if err != nil {
		t.Fatal(err)
	}
	only := func(mac string, ports ...string) {
		t.Helper()
		g := got[mac]
		if len(g) != len(ports) {
			t.Errorf("%s on %v, want %v", mac, g, ports)
		}
		for _, p := range ports {
			if !g[p] {
				t.Errorf("%s not on %s: %v", mac, p, g)
			}
		}
	}
	only("02:00:5e:10:00:01", "gigabitethernet 1/17") // two VLANs, one sighting
	only("02:00:5e:10:00:02", "gigabitethernet 1/1")  // 1/1 is not 1/12 ...
	only("02:00:5e:10:00:12", "gigabitethernet 1/12")
	only("02:00:5e:10:00:03", "10gigabitethernet 1/1") // ... nor 10GigabitEthernet 1/1
	only("02:00:5e:10:00:04")                          // a list of ports is no evidence
	only("02:00:5e:10:00:99")                          // static rows are no evidence
	only("ff:ff:ff:ff:ff:ff")
	only("02:00:5e:10:00:05", "cpu")
	if _, err := parseMacTable("t", "Type    VID  MAC Address       Ports\n"); err != nil {
		t.Errorf("a header-only table is a good, empty read: %v", err)
	}
	for name, bad := range map[string]string{
		"no ports":   "Type VID MAC Address Ports\nDynamic 1 02:00:5e:10:00:01\n",
		"bad mac":    "Type VID MAC Address Ports\nDynamic 1 02:00:5e:10:0 GigabitEthernet 1/1\n",
		"bad vlan":   "Type VID MAC Address Ports\nDynamic x 02:00:5e:10:00:01 GigabitEthernet 1/1\n",
		"bad prefix": "Type VID MAC Address Ports\nDynamic 1 02:00:5e:10:00:01 GigabitEthernet 1/1,1/3\n",
		"bad range":  "Type VID MAC Address Ports\nDynamic 1 02:00:5e:10:00:01 GigabitEthernet 1/5-2\n",
		"no header":  "Dynamic 1 02:00:5e:10:00:01 GigabitEthernet 1/1\n",
		"empty":      "",
	} {
		if _, err := parseMacTable("t", bad); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

func TestLLDP(t *testing.T) {
	ns, err := parseLLDP("No LLDP entries found\n")
	if err != nil || len(ns) != 0 {
		t.Errorf("%v %v", ns, err)
	}
	txt := `Local Interface     : GigabitEthernet 1/17
Chassis ID          : 02-00-5E-10-00-01
Port ID             : 192.0.2.11
System Name         : 
System Description  : a : b

Local Interface     : GigabitEthernet 1/11
Chassis ID          :
Port ID             :
`
	ns, err = parseLLDP(txt)
	if err != nil || len(ns) != 2 || ns[0].PortID != "192.0.2.11" || ns[1].Chassis != "" || ns[1].Local != "GigabitEthernet 1/11" {
		t.Errorf("%+v %v", ns, err)
	}
	for name, bad := range map[string]string{
		"no local":      "Chassis ID : x\n",
		"junk":          "Local Interface : GigabitEthernet 1/1\nwhat is this\n",
		"empty":         "",
		"chassis twice": "Local Interface : GigabitEthernet 1/3\nChassis ID : a\nSystem Description : x\nChassis ID : 02-00-5E-10-00-03\n",
		"port twice":    "Local Interface : GigabitEthernet 1/3\nPort ID : a\nPort ID : b\n",
		"forged local":  "Local Interface : GigabitEthernet 1/11\nChassis ID : a\nSystem Description : x\nLocal Interface : GigabitEthernet 1/3\nChassis ID : 02-00-5E-10-00-03\n",
		"none+blocks":   "No LLDP entries found\nLocal Interface : GigabitEthernet 1/1\n",
	} {
		if _, err := parseLLDP(bad); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

func TestSwitchOwnAddressIsLineOne(t *testing.T) {
	if m, ok := switchMAC("\nMAC Address      : 02-00-5E-10-00-F0\nSystem Name : x\n"); !ok || m != "02:00:5e:10:00:f0" {
		t.Errorf("%q %v", m, ok)
	}
	for _, s := range []string{"", "System Name : x\nMAC Address : 02-00-5E-10-00-F0\n", "MAC Address : nope\n", "MAC Address : 01-00-5E-10-00-F0\nx"} {
		if m, ok := switchMAC(s); ok && s != "MAC Address : 01-00-5E-10-00-F0\nx" {
			t.Errorf("%q read as %q", s, m)
		}
	}
}

func TestPortNamesCompareWhole(t *testing.T) {
	if normPort("GigabitEthernet  1/1") != normPort("gigabitethernet 1/1") || normPort("GigabitEthernet 1/1") == normPort("10GigabitEthernet 1/1") || normPort("GigabitEthernet 1/1") == normPort("GigabitEthernet 1/12") {
		t.Error("port names")
	}
}

// Link findings that would share an ID, or have nothing to build one from, are design errors
// that say how to fix them.
func TestCableDesignErrors(t *testing.T) {
	site := func(links string) fstest.MapFS {
		return fstest.MapFS{
			"site.yaml":  {Data: []byte("argonaut: 1\nsite: {id: x}\ndevices:\n  sw1: {kind: switch, switch: {os: lantronix-webstax}}\n  h: {kind: host}\n  h2: {kind: host}\nlinks:\n" + links)},
			"tests.yaml": {Data: []byte("tests: []\n")},
		}
	}
	for name, tc := range map[string]struct{ links, want string }{
		"fine":            {"  - {a: sw1/p1, b: h/e0, kind: wire}\n  - {a: sw1/p2, b: h/e1, kind: wire}\n", ""},
		"same port twice": {"  - {a: sw1/p1, b: h/e0, kind: wire}\n  - {a: sw1/P1, b: h/e1, kind: wire}\n", "give one a port or an id"},
		"two portless":    {"  - {a: sw1, b: h/e0, kind: wire, unverified: x, id: a}\n  - {a: sw1, b: h/e1, kind: wire, unverified: x, id: b}\n", ""},
		"portless no id":  {"  - {a: sw1, b: h/e0, kind: wire, unverified: x}\n  - {a: sw1, b: h2/e0, kind: wire, unverified: x}\n", ""},
		"portless same":   {"  - {a: sw1, b: h/e0, kind: wire, unverified: x}\n  - {a: sw1, b: h/e1, kind: wire, unverified: x}\n", "give one a port or an id"},
		"spacing":         {"  - {a: sw1/Gi 1, b: h/e0, kind: wire}\n  - {a: sw1/gi   1, b: h/e1, kind: wire}\n", "give one a port or an id"},
		"ids differ not":  {"  - {id: a, a: sw1/p1, b: h/e0, kind: wire}\n  - {id: b, a: sw1/p1, b: h/e1, kind: wire}\n", "give one a port or an id"},
		"far differs":     {"  - {a: sw1/p1, b: h/e0, kind: wire}\n  - {a: sw1/p1, b: h2/e1, kind: wire}\n", ""},
	} {
		_, err := LoadDesign(site(tc.links))
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The ID is the same whether or not the link has an id, and whichever way round it is written;
// with a switch at both ends one end is picked by a fixed rule.
func TestCableIDIsStable(t *testing.T) {
	id := func(link string) string {
		d, err := LoadDesign(fstest.MapFS{
			"site.yaml":  {Data: []byte("argonaut: 1\nsite: {id: x}\ndevices:\n  sw1: {kind: switch, switch: {os: lantronix-webstax}}\n  sw2: {kind: switch, switch: {os: lantronix-webstax}}\n  h: {kind: host}\nlinks:\n  - " + link + "\n")},
			"tests.yaml": {Data: []byte("tests: []\n")},
		})
		if err != nil {
			t.Fatal(err)
		}
		ps := planLinks(d.Site)
		return BuildID("link", ps[0].entity, "cable", ps[0].key)
	}
	a := id("{a: sw1/p1, b: h/e0, kind: wire}")
	if a != id("{a: h/e0, b: sw1/p1, kind: wire}") || a != id("{id: named, a: sw1/p1, b: h/e0, kind: wire}") {
		t.Error("ID depends on the writing of the link")
	}
	b := id("{a: sw1/p1, b: sw2/p9, kind: wire}")
	if b != id("{a: sw2/p9, b: sw1/p1, kind: wire}") || !strings.Contains(b, "sw1") {
		t.Errorf("two switches: %s", b)
	}
}

func TestManyPortsRowIsCheapAndNotEvidence(t *testing.T) {
	row := "Dynamic 1 02:00:5e:10:00:01 " + strings.Repeat("GigabitEthernet 1/0-256 ", 50) + "\n"
	got, err := parseMacTable("t", "Type VID MAC Address Ports\n"+row)
	if err != nil || len(got) != 0 {
		t.Errorf("%v %v", got, err)
	}
}
