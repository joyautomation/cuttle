package gap

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
)

const swSite = `argonaut: 1
site: {id: t, max-age: {running-config: 24h}}
devices:
  sw1:
    kind: switch
    switch:
      os: fsos
      mgmt: 10.99.10.2
      firmware: "2.2.0F"
      vlans: {10: mgmt, 20: data}
      ports:
        GigaEthernet0/1: {mode: access, vlan: 20}
        Port-aggregator1: {mode: trunk, vlans: [10, 20]}
      config: switches/sw1.tmpl
  sw2:
    kind: switch
    unverified: "assumed"
    switch: {os: fsos, mgmt: 10.99.10.3}
`

const swTmpl = `!
hostname {{.Hostname}}
!
{{range .VLANs}}vlan {{.ID}}
 name {{.Name}}
!
{{end}}{{range .Ports}}interface {{.Name}}
{{- if eq .Mode "access"}}
 switchport mode access
 switchport access vlan {{.VLAN}}
{{- else}}
 switchport mode trunk
 switchport trunk allowed vlan {{.Allowed}}
{{- end}}
!
{{end}}end
`

func swDesign() fstest.MapFS {
	return designFS(swSite, "tests:\n - {id: net-01, mode: auto, covers: [sw1]}\n", map[string]string{"switches/sw1.tmpl": swTmpl})
}

type swCap struct {
	config, version, source, outcome, errText string
}

func goodSw() swCap {
	return swCap{version: "FSOS Software, Version 2.2.0F\n", source: "10.99.10.2", config: `!
hostname sw1
!
vlan 10
 name mgmt
!
vlan 20
 name data
!
interface GigaEthernet0/1
 switchport mode access
 switchport access vlan 20
!
interface Port-aggregator1
 switchport mode trunk
 switchport trunk allowed vlan 10,20
!
end
`}
}

func putSw(m fstest.MapFS, target, stamp string, c swCap) {
	dir := "running-config/fsos/v1/" + target + "/" + stamp + "/"
	outcome := c.outcome
	if outcome == "" {
		outcome = "ok"
	}
	taken := fmt.Sprintf("%s-%s-%sT%s:%s:%sZ", stamp[0:4], stamp[5:7], stamp[8:10], stamp[11:13], stamp[13:15], stamp[15:17])
	files := "[]"
	if outcome == "ok" {
		m[dir+"running-config.txt"] = &fstest.MapFile{Data: []byte(c.config)}
		m[dir+"version.txt"] = &fstest.MapFile{Data: []byte(c.version)}
		files = `["running-config.txt","version.txt"]`
	}
	m[dir+"capture.json"] = &fstest.MapFile{Data: []byte(fmt.Sprintf(
		`{"kind":"running-config/fsos/v1","version":"1","collector":"t","target":%q,"source":%q,"taken_at":%q,"outcome":%q,"error":%q,"files":%s}`,
		target, c.source, taken, outcome, c.errText, files))}
}

func swReport(t *testing.T, caps fstest.MapFS) map[string]Finding {
	t.Helper()
	rep, err := Run(swDesign(), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Finding{}
	for _, f := range rep.Findings {
		out[f.ID] = f
	}
	return out
}

var sw1IDs = []string{"switch/sw1/present", "switch/sw1/firmware", "switch/sw1/config/hostname_20sw1", "switch/sw1/config/vlan_2010",
	"switch/sw1/config/vlan_2020", "switch/sw1/config/interface_20gigaethernet0_2f1", "switch/sw1/config/interface_20port-aggregator1"}

func TestSwitchAllOK(t *testing.T) {
	caps := fstest.MapFS{}
	putSw(caps, "sw1", "2026-12-12T110000Z", goodSw())
	got := swReport(t, caps)
	for _, id := range sw1IDs {
		f := want(t, got, id, StatusOK, Fresh)
		if f.Open || len(f.Tests) != 1 || f.Tests[0] != "net-01" || len(f.Evidence) == 0 {
			t.Errorf("%s: %+v", id, f)
		}
	}
	for _, id := range []string{"switch/sw2/present"} {
		want(t, got, id, StatusUnverified, None)
	}
}

func TestSwitchMissingDiffersAndExtraBlocks(t *testing.T) {
	c := goodSw()
	c.config = strings.Replace(c.config, "interface Port-aggregator1\n switchport mode trunk\n switchport trunk allowed vlan 10,20\n!\n", "", 1)
	c.config = strings.Replace(c.config, "switchport access vlan 20", "switchport access vlan 10", 1)
	c.config = strings.Replace(c.config, "end\n", "vlan 30\n name drift\n!\nsnmp-server community topsecret RO\nend\n", 1)
	caps := fstest.MapFS{}
	putSw(caps, "sw1", "2026-12-12T110000Z", c)
	got := swReport(t, caps)
	want(t, got, "switch/sw1/config/interface_20port-aggregator1", StatusMissing, Fresh)
	f := want(t, got, "switch/sw1/config/interface_20gigaethernet0_2f1", StatusDiffers, Fresh)
	if !strings.Contains(f.Expected, "access vlan 20") || !strings.Contains(f.Observed, "access vlan 10") {
		t.Errorf("%+v", f)
	}
	f = want(t, got, "switch/sw1/config/vlan_2030", StatusDiffers, Fresh) // a block the design lacks: differs, not unexpected
	if f.Expected != "" || !f.Open {
		t.Errorf("%+v", f)
	}
	want(t, got, "switch/sw1/config/vlan_2010", StatusOK, Fresh) // each block closes on its own
	// the secret never reaches a finding
	for id, f := range got {
		if strings.Contains(f.Observed+f.Expected+id, "topsecret") {
			t.Errorf("secret leaked in %s: %+v", id, f)
		}
	}
	want(t, got, "switch/sw1/config/snmp-server_20community_20_3credacted_3e", StatusDiffers, Fresh)
}

func TestSwitchFirmwareAndSource(t *testing.T) {
	c := goodSw()
	c.version, c.source = "FSOS Software, Version 2.1.0\n", "10.99.10.9"
	caps := fstest.MapFS{}
	putSw(caps, "sw1", "2026-12-12T110000Z", c)
	got := swReport(t, caps)
	if f := want(t, got, "switch/sw1/firmware", StatusDiffers, Fresh); f.Expected != "2.2.0F" || f.Observed != "2.1.0" {
		t.Errorf("%+v", f)
	}
	if f := want(t, got, "switch/sw1/present", StatusDiffers, Fresh); f.Expected != "10.99.10.2" || f.Observed != "10.99.10.9" {
		t.Errorf("%+v", f)
	}
	c.version, c.source = "nothing", ""
	caps = fstest.MapFS{}
	putSw(caps, "sw1", "2026-12-12T110000Z", c)
	got = swReport(t, caps)
	want(t, got, "switch/sw1/firmware", StatusMissing, Fresh)
	want(t, got, "switch/sw1/present", StatusUnreadable, Fresh)
}

func TestSwitchUnreachableUnreadableStaleNoCapture(t *testing.T) {
	// unreachable: every sw1 finding, outcome only, older ok must not win
	caps := fstest.MapFS{}
	putSw(caps, "sw1", "2026-12-05T110000Z", goodSw())
	putSw(caps, "sw1", "2026-12-12T110000Z", swCap{outcome: "unreachable", errText: "dial tcp user:pw@10.99.10.2: refused"})
	got := swReport(t, caps)
	for _, id := range sw1IDs {
		if f := want(t, got, id, StatusUnreachable, Fresh); f.Observed != "unreachable" {
			t.Errorf("%s observed %q", id, f.Observed)
		}
	}
	// unreadable newest capture
	caps = fstest.MapFS{}
	putSw(caps, "sw1", "2026-12-05T110000Z", goodSw())
	putSw(caps, "sw1", "2026-12-12T110000Z", goodSw())
	caps["running-config/fsos/v1/sw1/2026-12-12T110000Z/capture.json"] = &fstest.MapFile{Data: []byte("{x")}
	for _, id := range sw1IDs {
		want(t, swReport(t, caps), id, StatusUnreadable, Fresh)
	}
	// stale: 25h old, 24h limit
	caps = fstest.MapFS{}
	putSw(caps, "sw1", "2026-12-11T110000Z", goodSw())
	for _, id := range sw1IDs {
		if f := want(t, swReport(t, caps), id, StatusOK, Stale); !f.Open {
			t.Errorf("%s: stale ok must be open", id)
		}
	}
	// no capture
	for _, id := range []string{"switch/sw1/present", "switch/sw1/firmware", "switch/sw1/config/vlan_2010"} {
		want(t, swReport(t, fstest.MapFS{}), id, StatusUnobserved, None)
	}
}

func TestSwitchLookupCaseFoldAndUnexpected(t *testing.T) {
	caps := fstest.MapFS{}
	putSw(caps, "sw1", "2026-12-11T110000Z", goodSw())
	putSw(caps, "SW1", "2026-12-12T110000Z", swCap{outcome: "error"})
	want(t, swReport(t, caps), "switch/sw1/present", StatusUnreachable, Fresh)
	caps = fstest.MapFS{}
	putSw(caps, "Ghost", "2026-12-12T110000Z", goodSw())
	putSw(caps, "ghost", "2026-12-12T100000Z", goodSw())
	rep, _ := Run(swDesign(), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{})
	n := 0
	for _, f := range rep.Findings {
		if f.ID == "switch/ghost/present" {
			n++
			if f.Status != StatusUnexpected || f.Open {
				t.Errorf("%+v", f)
			}
		}
	}
	if n != 1 {
		t.Errorf("want one unexpected finding, got %d", n)
	}
}

func TestSwitchTemplateThatDoesNotRenderIsADesignProblem(t *testing.T) {
	d := designFS(swSite, "tests: []\n", map[string]string{"switches/sw1.tmpl": "{{.NoSuchField}}"})
	_, err := LoadDesign(d)
	if _, ok := err.(*DesignError); !ok || !strings.Contains(err.Error(), "does not render") {
		t.Errorf("got %v", err)
	}
}

func TestSwitchSecretsNeverReachAFinding(t *testing.T) {
	secrets := []string{"SEKRIT", "PUBCOMM", "AUTHPASS", "PRIVPASS", "hunter2", "$9$abcdef"}
	c := goodSw()
	c.config = strings.Replace(c.config, "end\n", `ntp authentication-key 1 md5 SEKRIT
ip ospf message-digest-key 1 md5 SEKRIT
snmp-server host 1.2.3.4 version 2c PUBCOMM
snmp-server host 5.6.7.8 traps PUBCOMM
snmp-server user u g v3 auth sha AUTHPASS priv aes 128 PRIVPASS
pre-shared-key SEKRIT
wpa-psk ascii SEKRIT
password=SEKRIT
username admin password 0 hunter2
enable secret 9 $9$abcdef
key chain KC1
 key 1
  key-string SEKRIT
end
`, 1)
	caps := fstest.MapFS{}
	putSw(caps, "sw1", "2026-12-12T110000Z", c)
	got := swReport(t, caps)
	n := 0
	for id, f := range got {
		n++
		text := id + "|" + f.Expected + "|" + f.Observed
		for _, s := range secrets {
			if strings.Contains(text, s) {
				t.Errorf("%s leaks %q: %+v", id, s, f)
			}
		}
	}
	if _, ok := got["switch/sw1/config/key_20chain_20kc1"]; !ok {
		t.Error("key chain KC1 should be its own block")
	}
	hosts := 0
	for id := range got {
		if strings.Contains(id, "snmp-server_20host") {
			hosts++
		}
	}
	if hosts < 2 {
		t.Errorf("each SNMP host should be its own finding, got %d", hosts)
	}
	if n < 10 {
		t.Errorf("expected the secret blocks to appear as findings, got %d", n)
	}
}

func swScopedReport(t *testing.T, caps fstest.MapFS) *Report {
	t.Helper()
	site := strings.Replace(swSite, "os: fsos\n      mgmt: 10.99.10.2", "os: fsos\n      scope: declared\n      mgmt: 10.99.10.2", 1)
	d := designFS(site, "tests:\n - {id: net-01, mode: auto, covers: [sw1]}\n", map[string]string{"switches/sw1.tmpl": swTmpl})
	rep, err := Run(d, caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// scope: declared lists an extra block as unexpected (not open) and changes nothing else.
func TestSwitchScopeDeclared(t *testing.T) {
	c := goodSw()
	c.config = strings.Replace(c.config, "end\n", "spanning-tree mode rstp\n!\nend\n", 1)
	caps := fstest.MapFS{}
	putSw(caps, "sw1", "2026-12-12T110000Z", c)
	rep := swScopedReport(t, caps)
	got := map[string]Finding{}
	for _, f := range rep.Findings {
		got[f.ID] = f
	}
	f := want(t, got, "switch/sw1/config/spanning-tree_20mode_20rstp", StatusUnexpected, Fresh)
	if f.Open {
		t.Errorf("an unheld extra block must not be open: %+v", f)
	}
	for _, id := range sw1IDs {
		want(t, got, id, StatusOK, Fresh)
	}
	for _, f := range rep.Findings {
		if f.Layer == "switch" && f.Open {
			t.Errorf("open switch finding with only an unheld extra: %+v", f)
		}
	}

	// a declared block that differs or is missing stays open
	c.config = strings.Replace(c.config, "switchport access vlan 20", "switchport access vlan 10", 1)
	c.config = strings.Replace(c.config, "vlan 10\n name mgmt\n!\n", "", 1)
	caps = fstest.MapFS{}
	putSw(caps, "sw1", "2026-12-12T110000Z", c)
	rep = swScopedReport(t, caps)
	if n := openSwitch(rep); n < 2 {
		t.Errorf("open switch findings = %d, want >= 2", n)
	}

	// no capture, or a stale one: never a pass
	rep = swScopedReport(t, fstest.MapFS{})
	if n := openSwitch(rep); n == 0 {
		t.Error("no capture: nothing open")
	}
	caps = fstest.MapFS{}
	putSw(caps, "sw1", "2026-12-01T110000Z", goodSw())
	rep = swScopedReport(t, caps)
	if n := openSwitch(rep); n == 0 {
		t.Error("stale capture: nothing open")
	}
}

func openSwitch(rep *Report) int {
	n := 0
	for _, f := range rep.Findings {
		if f.Layer == "switch" && f.Open && f.Status != StatusUnverified {
			n++
		}
	}
	return n
}
