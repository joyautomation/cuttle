package manifest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/yamlfile"
)

// errorsOf loads a manifest from text and returns its Error findings as one string.
func errorsOf(t *testing.T, y string) string {
	t.Helper()
	m, err := Load(strings.NewReader(y))
	if err != nil {
		return "load: " + err.Error()
	}
	var out []string
	for _, f := range Check(m, nil) {
		if f.Level == Error {
			out = append(out, f.Path+": "+f.Msg)
		}
	}
	return strings.Join(out, "\n")
}

// TestFullDesignsLoadClean: designs with every block of the format (sources, Prometheus, process
// screens, ...) still load strictly and raise no errors, since reef accepts them.
// The files are invented.
func TestFullDesignsLoadClean(t *testing.T) {
	files, _ := filepath.Glob("testdata/full/*.yaml")
	files = append(files, "testdata/full/process/site.yaml")
	if len(files) < 4 {
		t.Fatalf("fixtures missing: %v", files)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		m, err := Load(strings.NewReader(string(raw)))
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		m.ReadScreens(os.DirFS(filepath.Dir(f)))
		for _, fd := range Check(m, nil) {
			if fd.Level == Error {
				t.Errorf("%s: %s", f, fd)
			}
		}
	}
}

func TestStrictLoader(t *testing.T) {
	for name, y := range map[string]string{
		"unknown top key":     "argonaut: 1\nsite: {id: x}\nbogus: 1\n",
		"unknown device key":  "argonaut: 1\nsite: {id: x}\nplaces: {s: {kind: site}}\ndevices: {a: {kind: server, in: s, bogus: 1}}\n",
		"unknown bmc key":     "argonaut: 1\nsite: {id: x}\ndevices: {a: {kind: server, bmc: {addr: 10.99.0.1, serial: S, firmware2: {}}}}\n",
		"cluster incus scope": "argonaut: 1\nsite: {id: x}\nplaces: {s: {kind: site}}\ndevices: {n: {kind: server, in: s}}\nclusters: {c: {kind: incus-cluster, members: [n], incus: {project: p, scope: declared}}}\n",
		"wrong version":       "argonaut: 2\nsite: {id: x}\n",
	} {
		if _, err := Load(strings.NewReader(y)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

// No Prometheus URL and no sources: a reef design needs neither.
func TestNoPrometheusNeeded(t *testing.T) {
	if e := errorsOf(t, "argonaut: 1\nsite: {id: x}\n"); e != "" {
		t.Errorf("errors: %s", e)
	}
}

// edKey is a synthetic ed25519 public key blob (bytes 0..31), base64.
const edKey = "AAAAC3NzaC1lZDI1NTE5AAAAIAABAgMEBQYHCAkKCwwNDg8QERITFBUWFxgZGhscHR4f"

const siteHead = "argonaut: 1\nsite: {id: x}\nplaces: {s: {kind: site}}\n"

func guestIncus(block string) string {
	return siteHead + "devices: {h: {kind: server, in: s, incus: {project: p}}}\n" +
		"guests: {g: {kind: container, in: h, match: {instance: x}, sources: [], incus: " + block + "}}\n"
}

func TestRulesFail(t *testing.T) {
	bmc := func(body string) string {
		return siteHead + "devices: {n: {kind: server, in: s, bmc: {" + body + "}}}\n"
	}
	sw := func(body string) string {
		return siteHead + "devices: {s1: {kind: switch, in: s, switch: {" + body + "}}}\n"
	}
	ok := "addr: 10.99.0.1, serial: SIM-1"
	cl := func(kind, body string) string {
		return siteHead + "devices: {n: {kind: server, in: s}}\nclusters: {c: {kind: " + kind + ", " + body + "}}\n"
	}
	cases := map[string]struct{ y, want string }{
		"site id":         {"argonaut: 1\nsite: {}\n", "site.id"},
		"max-age kind":    {"argonaut: 1\nsite: {id: x, max-age: {bogus: 1d}}\n", "site.max-age.bogus"},
		"max-age value":   {"argonaut: 1\nsite: {id: x, max-age: {results: soon}}\n", "site.max-age.results"},
		"max-age zero":    {"argonaut: 1\nsite: {id: x, max-age: {results: 0d}}\n", "site.max-age.results"},
		"bmc on switch":   {siteHead + "devices: {n: {kind: switch, in: s, bmc: {" + ok + "}}}\n", "only a server has a bmc"},
		"bmc addr":        {bmc("addr: bmc1, serial: S"), "not an IP address"},
		"bmc serial":      {bmc("addr: 10.99.0.1"), "devices.n.bmc.serial"},
		"bmc firmware":    {bmc(ok + ", firmware: {bios: ''}"), "devices.n.bmc.firmware"},
		"bmc bios":        {bmc(ok + ", bios: {SecureBoot: ''}"), "devices.n.bmc.bios"},
		"bmc power":       {bmc(ok + ", power-restore: Sometimes"), "power-restore"},
		"bmc ntp dup":     {bmc(ok + ", ntp: [10.99.0.2, 10.99.0.2]"), "listed twice"},
		"bmc ntp empty":   {bmc(ok + ", ntp: ['']"), "empty server"},
		"bmc tls both":    {bmc(ok + ", tls: {pin: 'sha256:" + strings.Repeat("a", 64) + "', ca: ca.pem}"), "exactly one of pin or ca"},
		"bmc tls none":    {bmc(ok + ", tls: {}"), "exactly one of pin or ca"},
		"bmc tls pin":     {bmc(ok + ", tls: {pin: 'sha256:" + strings.Repeat("A", 64) + "'}"), "devices.n.bmc.tls.pin"},
		"bmc tls pin len": {bmc(ok + ", tls: {pin: 'sha256:abcd'}"), "devices.n.bmc.tls.pin"},
		"bmc tls ca":      {bmc(ok + ", tls: {ca: ../ca.pem}"), "devices.n.bmc.tls.ca"},
		"switch on srv":   {siteHead + "devices: {n: {kind: server, in: s, switch: {os: fsos}}}\n", "only a switch has a switch block"},
		"switch os":       {sw("mgmt: 10.99.0.2"), "devices.s1.switch.os"},
		"switch mgmt":     {sw("os: fsos, mgmt: nope"), "switch.mgmt"},
		"scope":           {sw("os: fsos, scope: some"), "devices.s1.switch.scope"},
		"hostkey type":    {sw("os: fsos, hostkey: 'ssh-dss AAAAB3NzaC1kc3M='"), "devices.s1.switch.hostkey"},
		"hostkey comment": {sw("os: fsos, hostkey: 'ssh-ed25519 " + edKey + " me@host'"), "one key, no host name"},
		"hostkey host":    {sw("os: fsos, hostkey: '10.0.0.1 ssh-ed25519 " + edKey + "'"), "one key, no host name"},
		"hostkey blob":    {sw("os: fsos, hostkey: 'ecdsa-sha2-nistp256 " + edKey + "'"), "not a ecdsa-sha2-nistp256 key"},
		"hostkey base64":  {sw("os: fsos, hostkey: 'ssh-ed25519 not*base64'"), "not base64"},
		"vlan id":         {sw("os: fsos, vlans: {5000: x}"), "not a VLAN id"},
		"vlan name":       {sw("os: fsos, vlans: {10: ''}"), "has a name"},
		"port mode":       {sw("os: fsos, ports: {p1: {mode: hybrid}}"), "access or trunk"},
		"access no vlan":  {sw("os: fsos, ports: {p1: {mode: access}}"), "names its vlan"},
		"access undecl":   {sw("os: fsos, vlans: {10: a}, ports: {p1: {mode: access, vlan: 20}}"), "VLAN 20 is not declared"},
		"access list":     {sw("os: fsos, vlans: {10: a}, ports: {p1: {mode: access, vlan: 10, vlans: [10]}}"), "one vlan"},
		"trunk empty":     {sw("os: fsos, ports: {p1: {mode: trunk}}"), "names the vlans"},
		"trunk undecl":    {sw("os: fsos, vlans: {10: a}, ports: {p1: {mode: trunk, vlans: [10, 99]}}"), "VLAN 99 is not declared"},
		"trunk native":    {sw("os: fsos, vlans: {10: a}, ports: {p1: {mode: trunk, vlans: [10], vlan: 7}}"), "VLAN 7 is not declared"},
		"link empty port": {siteHead + "devices: {a: {kind: switch, in: s, switch: {os: fsos, vlans: {10: m}, ports: {p1: {mode: access, vlan: 10}}}}, b: {kind: switch, in: s}}\n" +
			"links: [{a: a/, b: b/x, kind: wire}]\n", "names no port"},
		"bmc ntp case": {bmc(ok + ", ntp: [NTP.lab.invalid, ntp.lab.invalid]"), "listed twice"},
		"link empty port unverified undeclared": {siteHead + "devices: {a: {kind: switch, in: s, switch: {os: fsos, vlans: {10: m}, ports: {p1: {mode: access, vlan: 10}}}}, b: {kind: switch, in: s}}\n" +
			"links: [{a: a/p2, b: b/x, kind: wire, unverified: port not read}]\n", "a has no declared port"},
		"link to port": {siteHead + "devices: {a: {kind: switch, in: s, switch: {os: fsos, vlans: {10: m}, ports: {p1: {mode: access, vlan: 10}}}}, b: {kind: switch, in: s}}\n" +
			"links: [{a: a/p2, b: b/x, kind: wire}]\n", "a has no declared port"},
		"incus block kind":              {cl("kubernetes", "incus: {project: p}, nodes: {c: [n]}"), "only an incus-cluster has an incus block"},
		"incus project":                 {cl("incus-cluster", "members: [n], incus: {}"), "clusters.c.incus.project"},
		"incus project bad":             {cl("incus-cluster", "members: [n], incus: {project: '-x'}"), "clusters.c.incus.project"},
		"incus members":                 {cl("incus-cluster", "incus: {project: p}"), "names its members"},
		"host project":                  {siteHead + "devices: {h: {kind: server, in: s, incus: {}}}\n", "devices.h.incus.project"},
		"host scope":                    {siteHead + "devices: {h: {kind: server, in: s, incus: {project: p, scope: some}}}\n", "devices.h.incus.scope"},
		"host project bad":              {siteHead + "devices: {h: {kind: server, in: s, incus: {project: '-x'}}}\n", "devices.h.incus.project"},
		"host guest name":               {siteHead + "devices: {h: {kind: server, in: s, incus: {project: p}}}\nguests: {g: {kind: container, in: h, sources: []}}\n", "guests.g.match"},
		"host guest dup":                {siteHead + "devices: {h: {kind: server, in: s, incus: {project: p}}}\nguests: {a: {kind: vm, in: h, match: {instance: x}, sources: []}, b: {kind: container, in: h, match: {instance: x}, sources: []}}\n", "is also guest a"},
		"host guest prefer":             {siteHead + "devices: {h: {kind: server, in: s, incus: {project: p}}}\nguests: {g: {kind: vm, in: h, match: {instance: x}, prefer: h, sources: []}}\n", "no member to prefer"},
		"host guest expect":             {siteHead + "devices: {h: {kind: server, in: s, incus: {project: p}}}\nguests: {g: {kind: vm, in: h, match: {instance: x}, expect: idle, sources: []}}\n", "running, stopped or any"},
		"guest kind":                    {siteHead + "devices: {h: {kind: server, in: s, incus: {project: p}}}\nguests: {g: {kind: jail, in: h, match: {instance: x}, sources: []}}\n", "vm and container are the guest kinds"},
		"guest on plain dev":            {siteHead + "devices: {h: {kind: server, in: s}}\nguests: {g: {kind: vm, in: h, match: {instance: x}, sources: []}}\n", "or a device with an incus block"},
		"host in cluster":               {siteHead + "devices: {h: {kind: server, in: s, incus: {project: p}}}\nclusters: {c: {kind: ceph-cluster, members: [h]}}\n", "is a member of cluster c"},
		"host is cluster":               {siteHead + "devices: {h: {kind: server, in: s, incus: {project: p}}}\nclusters: {h: {kind: incus-cluster, members: [h], incus: {project: p}}}\n", "also an incus cluster"},
		"guest autostart":               {guestIncus("{autostart: maybe}"), "guests.g.incus.autostart"},
		"guest autostart yes":           {guestIncus("{autostart: 'yes'}"), "guests.g.incus.autostart"},
		"guest autostart null":          {guestIncus("{autostart: }"), "guests.g.incus.autostart"},
		"guest memory word":             {guestIncus("{memory: lots}"), "guests.g.incus.memory"},
		"guest memory suffix":           {guestIncus("{memory: 2gb}"), "guests.g.incus.memory"},
		"guest memory none":             {guestIncus("{memory: GiB}"), "guests.g.incus.memory"},
		"guest memory decimal":          {guestIncus("{memory: 1.5GiB}"), "guests.g.incus.memory"},
		"guest memory pct":              {guestIncus("{memory: 5.5%}"), "guests.g.incus.memory"},
		"guest memory list":             {guestIncus("{memory: [1GiB]}"), "guests.g.incus.memory"},
		"guest incus empty":             {guestIncus("{}"), "declares nothing"},
		"guest incus null":              {guestIncus("null"), "declares nothing"},
		"guest incus tilde":             {guestIncus("~"), "declares nothing"},
		"guest incus bare":              {guestIncus(""), "declares nothing"},
		"guest incus dup":               {guestIncus("{autostart: 'true', autostart: 'false'}"), "the same key twice in one mapping"},
		"guest memory space":            {guestIncus("{memory: ' 2GiB'}"), "guests.g.incus.memory"},
		"guest incus key":               {guestIncus("{autostart: 'true', priority: 5}"), "guests.g.incus.priority"},
		"guest incus on plain":          {siteHead + "devices: {h: {kind: server, in: s}}\nguests: {g: {kind: container, in: h, match: {instance: x}, sources: [], incus: {memory: 1GiB}}}\n", "guests.g.incus"},
		"guest incus on kube":           {cl("kubernetes", "nodes: {c: [n]}") + "guests: {g: {kind: vm, in: c, match: {vm: x}, sources: [], incus: {memory: 1GiB}}}\n", "guests.g.incus"},
		"guest incus unchecked cluster": {cl("incus-cluster", "members: [n], guest-placement: {metric: m, host-label: node, guest-label: vm, running: '== 1'}") + "guests: {g: {kind: vm, in: c, match: {vm: x}, sources: [], incus: {memory: 1GiB}}}\n", "guests.g.incus"},
		"kube block kind":               {cl("incus-cluster", "members: [n], kube: {}"), "only a kubernetes cluster has a kube block"},
		"kube nodes":                    {cl("kubernetes", "kube: {}, api: {vip: 10.99.0.9}"), "names its nodes"},
		"kube api":                      {cl("kubernetes", "kube: {}, nodes: {c: [n]}"), "clusters.c.api"},
		"kube api vip":                  {cl("kubernetes", "kube: {}, nodes: {c: [n]}, api: {vip: nope}"), "clusters.c.api"},
		"kube api port":                 {cl("kubernetes", "kube: {}, nodes: {c: [n]}, api: {vip: 10.99.0.9, port: 70000}"), "not a port"},
		"kube version":                  {cl("kubernetes", "kube: {version: '1.31'}, nodes: {c: [n]}, api: {vip: 10.99.0.9}"), "clusters.c.kube.version"},
		"kube version tail":             {cl("kubernetes", "kube: {version: 'v1.31.x'}, nodes: {c: [n]}, api: {vip: 10.99.0.9}"), "clusters.c.kube.version"},
		"kube context":                  {cl("kubernetes", "kube: {context: '--insecure'}, nodes: {c: [n]}, api: {vip: 10.99.0.9}"), "clusters.c.kube.context"},
		"max-age incus":                 {"argonaut: 1\nsite: {id: x, max-age: {incus-inventory: soon}}\n", "site.max-age.incus-inventory"},
		// base rules that stay
		"place kind":  {"argonaut: 1\nsite: {id: x}\nplaces: {s: {kind: room}}\n", "places.s"},
		"device kind": {siteHead + "devices: {n: {kind: toaster, in: s}}\n", "devices.n"},
		"root":        {"argonaut: 1\nsite: {id: x, root: s}\nplaces: {s: {kind: site}}\n", "site.root"},
		"link kind":   {siteHead + "devices: {a: {kind: server, in: s}, b: {kind: server, in: s}}\nlinks: [{a: a/1, b: b/1}]\n", "not a link kind"},
		"rack in":     {"argonaut: 1\nsite: {id: x}\nplaces: {r: {kind: rack, units: 4}}\n", "places.r"},
	}
	for name, c := range cases {
		if got := errorsOf(t, c.y); !strings.Contains(got, c.want) {
			t.Errorf("%s: want error containing %q, got %q", name, c.want, got)
		}
	}
}

func TestValidReefDesign(t *testing.T) {
	y := siteHead + `
devices:
  n:
    kind: server
    in: s
    bmc:
      addr: 10.99.99.11
      serial: SIM-N-1
      firmware: {bios: "1.9a", bmc: "01.06.07"}
      bios: {SecureBoot: Enabled}
      power-restore: AlwaysOn
      ntp: [10.99.10.1]
  n2: {kind: server, in: s, incus: {project: reef-lab}}
  s1:
    kind: switch
    in: s
    switch:
      os: fsos
      mgmt: 10.99.10.2
      hostkey: "ssh-ed25519 ` + edKey + `"
      firmware: "2.2.0F"
      vlans: {10: mgmt, 20: data}
      ports:
        GigaEthernet0/1: {mode: access, vlan: 20}
        Port-aggregator1: {mode: trunk, vlans: [10, 20]}
links:
  - {a: n/lan1, b: s1/GigaEthernet0/1, kind: uplink}
clusters:
  hv: {kind: incus-cluster, members: [n], incus: {project: reef-lab}}
  k8s: {kind: kubernetes, nodes: {control: [n]}, api: {vip: 10.99.40.10, port: 6443}, kube: {context: reef-lab-k8s, version: "v1.31"}}
guests:
  web: {kind: container, in: n2, match: {instance: web}, sources: []}
  box: {kind: vm, in: n2, match: {instance: box}, sources: [], expect: stopped}
`
	if e := errorsOf(t, y); e != "" {
		t.Errorf("errors: %s", e)
	}
}

// An unverified link may leave the port of a switch with declared ports out; nothing else
// about the rule loosens.
func TestUnverifiedLinkMayOmitSwitchPort(t *testing.T) {
	head := siteHead + `
devices:
  n: {kind: server, in: s}
  n2: {kind: server, in: s}
  s1: {kind: switch, in: s, switch: {os: fsos, vlans: {10: m}, ports: {p1: {mode: access, vlan: 10}}}}
  s2: {kind: switch, in: s}
links:
`
	for _, tc := range []struct{ name, link, want string }{
		{"unverified no port", "  - {a: n/lan1, b: s1, kind: uplink, unverified: port not read}\n", ""},
		{"unverified trailing slash", "  - {a: n/lan1, b: s1/, kind: wire, unverified: port not read}\n", ""},
		{"no port, not unverified", "  - {a: n/lan1, b: s1, kind: uplink}\n", "names no port"},
		{"no port wire, not unverified", "  - {a: n/lan1, b: s1/, kind: wire}\n", "names no port of s1"},
		{"unverified server to server", "  - {a: n, b: n2, kind: mesh, unverified: port not read}\n", "names no port"},
		{"unverified to switch without ports", "  - {a: n/lan1, b: s2, kind: uplink, unverified: port not read}\n", "names no port"},
		{"unverified undeclared port", "  - {a: n/lan1, b: s1/p9, kind: uplink, unverified: port not read}\n", "s1 has no declared port"},
	} {
		e := errorsOf(t, head+tc.link)
		if tc.want == "" && e != "" {
			t.Errorf("%s: errors: %s", tc.name, e)
		}
		if tc.want != "" && !strings.Contains(e, tc.want) {
			t.Errorf("%s: want %q, got %q", tc.name, tc.want, e)
		}
	}
}

func TestParseAge(t *testing.T) {
	for in, want := range map[string]string{"7d": "168h0m0s", "24h": "24h0m0s", "90m": "1h30m0s", "45s": "45s"} {
		d, err := ParseAge(in)
		if err != nil || d.String() != want {
			t.Errorf("%s = %v %v", in, d, err)
		}
	}
	for _, in := range []string{"", "d", "7", "0d", "-1d", "+1d", "07d", "1.5d", "7w", "d7", "9223372036854775807d", "106752d", "99999999999999999999h"} {
		if _, err := ParseAge(in); err == nil {
			t.Errorf("%q parsed", in)
		}
	}
}

func TestReadScreensIsPure(t *testing.T) {
	// A mimic path that leaves the design folder is not read.
	m, _ := Load(strings.NewReader("argonaut: 1\nsite: {id: x}\nprocess: {screens: {s: {mimic: ../x.json}}}\n"))
	m.ReadScreens(os.DirFS(t.TempDir()))
	if m.Process.Screens["s"].Doc != nil {
		t.Error("read outside the folder")
	}
}

// A guest's incus block: both keys independent, unset is a word, an unquoted true is the word
// "true", memory takes an Incus size or a percentage. None of these is a design error.
func TestGuestIncusAccepted(t *testing.T) {
	for _, b := range []string{"{autostart: true}", "{autostart: false}", "{autostart: 'true'}", "{autostart: unset}",
		"{memory: unset}", "{memory: 2GiB}", "{memory: 1536MiB}", "{memory: 4096}", "{memory: 512kB}", "{memory: 1TB}",
		"{memory: 50%}", "{autostart: 'false', memory: 100%}"} {
		if e := errorsOf(t, guestIncus(b)); e != "" {
			t.Errorf("%s: %s", b, e)
		}
	}
	m, err := Load(strings.NewReader(guestIncus("{autostart: false, memory: unset}")))
	if err != nil {
		t.Fatal(err)
	}
	g := m.Guests["g"].Incus
	if g == nil || g.Autostart == nil || *g.Autostart != "false" || g.Memory == nil || *g.Memory != IncusUnset {
		t.Errorf("incus block: %+v", g)
	}
	m, _ = Load(strings.NewReader(guestIncus("{memory: 1GiB}")))
	if g := m.Guests["g"].Incus; g.Autostart != nil {
		t.Errorf("a key left out is not checked: %+v", g)
	}
	// a guest of a checked cluster is accepted too
	cluster := siteHead + "devices: {n: {kind: server, in: s}}\nclusters: {c: {kind: incus-cluster, members: [n], incus: {project: p}, " +
		"guest-placement: {metric: m, host-label: node, guest-label: vm, running: '== 1'}}}\n" +
		"guests: {g: {kind: vm, in: c, match: {vm: x}, sources: [], incus: {autostart: true, memory: 2GiB}}}\n"
	if e := errorsOf(t, cluster); e != "" {
		t.Errorf("cluster guest: %s", e)
	}
}

func TestParseIncusMemory(t *testing.T) {
	size := func(s string) string {
		n, pct, err := ParseIncusMemory(s)
		if err != nil || pct {
			return "err"
		}
		return strconv.FormatUint(n, 10)
	}
	for in, want := range map[string]string{"1536MiB": "1610612736", "1610612736": "1610612736", "1610612736B": "1610612736",
		"1GB": "1000000000", "1GiB": "1073741824", "1kB": "1000", "1KiB": "1024", "1EiB": "1152921504606846976",
		"16EiB": "err", "2gb": "err", "1.5GiB": "err", "-1GiB": "err", "": "err", "GiB": "err", "50%": "err"} {
		if got := size(in); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
	if n, p, err := ParseIncusMemory("50%"); err != nil || !p || n != 50 {
		t.Errorf("50%%: %v %v %v", n, p, err)
	}
	for _, bad := range []string{"%", "5.5%", "-5%", "+5%", "5 %%"} {
		if _, _, err := ParseIncusMemory(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

// Hardware addresses: the design's record of where a device's address was read.
func TestHWAddr(t *testing.T) {
	dev := func(h string) string {
		return siteHead + "devices: {a: {kind: host, in: s, hwaddr: [" + h + "]}, b: {kind: host, in: s, hwaddr: [{mac: '02:00:5e:10:00:09', source: label}]}}\n"
	}
	for name, tc := range map[string]struct{ h, want string }{
		"colons":       {"{mac: '02:00:5E:10:00:03', source: label}", ""},
		"dashes":       {"{mac: '02-00-5e-10-00-03', source: label, port: enp2s0}", ""},
		"no source":    {"{mac: '02:00:5e:10:00:03'}", "devices.a.hwaddr[0].source"},
		"blank source": {"{mac: '02:00:5e:10:00:03', source: '  '}", "devices.a.hwaddr[0].source"},
		"short":        {"{mac: '02:00:5e:10:00', source: label}", "not a hardware address"},
		"mixed sep":    {"{mac: '02:00-5e:10:00:03', source: label}", "not a hardware address"},
		"not hex":      {"{mac: '02:00:5e:10:00:0g', source: label}", "not a hardware address"},
		"multicast":    {"{mac: '01:00:5e:10:00:03', source: label}", "multicast"},
		"broadcast":    {"{mac: 'ff:ff:ff:ff:ff:ff', source: label}", "multicast or broadcast"},
		"zero":         {"{mac: '00:00:00:00:00:00', source: label}", "all-zero"},
		"other device": {"{mac: '02-00-5E-10-00-09', source: label}", "is also the address of a"},
	} {
		e := errorsOf(t, dev(tc.h))
		if tc.want == "" && e != "" || tc.want != "" && !strings.Contains(e, tc.want) {
			t.Errorf("%s: want %q, got %q", name, tc.want, e)
		}
	}
}

// A host port a cable uses needs no new field: a link end `host/port` is enough, and the
// port-look key is a max-age key.
func TestHostPortLinkEndNeedsNoField(t *testing.T) {
	e := errorsOf(t, "argonaut: 1\nsite: {id: x, max-age: {port-look: 3d}}\nplaces: {s: {kind: site}}\n"+
		"devices: {host1: {kind: host, in: s}, sw1: {kind: switch, in: s, switch: {os: lantronix-webstax}}}\n"+
		"links: [{a: host1/enp2s0, b: sw1/GigabitEthernet 1/3, kind: wire}]\n")
	if e != "" {
		t.Errorf("errors: %s", e)
	}
}

// A design whose aliases say too much is refused before it is decoded.
func TestAliasBombIsRefused(t *testing.T) {
	doc := "argonaut: 1\nsite: {id: x}\nbindings:\n  a0: &a0 [x, x, x, x, x, x, x, x, x, x]\n"
	for i := 1; i < 9; i++ {
		doc += fmt.Sprintf("  a%d: &a%d [%s*a%d]\n", i, i, strings.Repeat(fmt.Sprintf("*a%d, ", i-1), 9), i-1)
	}
	if _, err := Load(strings.NewReader(doc)); !errors.Is(err, yamlfile.ErrTooLarge) {
		t.Fatalf("got %v", err)
	}
}
