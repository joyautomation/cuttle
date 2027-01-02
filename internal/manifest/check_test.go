package manifest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, path string) *Manifest {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m, err := Load(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	m.ReadScreens(os.DirFS(filepath.Dir(path)))
	return m
}

func TestCleanManifestHasNoErrors(t *testing.T) {
	m := load(t, "testdata/full/two-site.yaml")
	fs := Check(m, nil)
	for _, f := range fs {
		t.Log(f)
	}
	if n := fs.Errors(); n != 0 {
		t.Fatalf("%d errors in a manifest meant to be clean", n)
	}
	if !hasInfo(fs, "devices.ups-sw2", "unverified") {
		t.Error("the unverified UPS should be listed")
	}
	if TagPrefix("a-sw1", "") != "A_SW1" || TagPrefix("x", "Y") != "Y" {
		t.Error("TagPrefix")
	}
}

func TestStrictLoad(t *testing.T) {
	src, _ := os.ReadFile("testdata/full/two-site.yaml")
	bad := strings.Replace(string(src), "expect: running, prefer: node1", "expct: running, prefer: node1", 1)
	if _, err := Load(strings.NewReader(bad)); err == nil || !strings.Contains(err.Error(), "expct") {
		t.Fatalf("a misspelt key must be refused, got %v", err)
	}
	if _, err := Load(strings.NewReader("argonaut: 2\nsite: {id: x}\n")); err == nil {
		t.Fatal("a future schema version must be refused")
	}
}

func TestFindings(t *testing.T) {
	cases := []struct {
		name, from, to, path, want string
	}{
		{"rack U collision", "ups1: { kind: ups, at: { rack: rack-a, u: 1 }", "ups1: { kind: ups, at: { rack: rack-a, u: 2 }", "devices.ups1.at.u", "also node1"},
		{"U past the rack", "at: { rack: rack-a, u: 4 }", "at: { rack: rack-a, u: 9 }", "devices.sw1.at.u", "outside"},
		{"guest in a cluster with no placement", "in: hv, match: { vm: gold }", "in: ghost, match: { vm: gold }", "guests.gold.in", "not a cluster"},
		{"prefer outside the domain", "prefer: node1 }", "prefer: node9 }", "guests.vm1.prefer", "not a member"},
		{"spread across sites", "spread: hosts }\n", "spread: sites }\n", "clusters.hv.daemons.mon.spread", "quorum"},
		{"ring owner not on the RPL", "owner: sw1, neighbour: sw2", "owner: sw2, neighbour: sw2", "rings.ring1", "two ends"},
		{"rpl flag disagrees", "rpl: L2, owner", "rpl: L1, owner", "rings.ring1.rpl", "disagree"},
		{"service on nothing", "runs-on: vm1", "runs-on: nowhere", "services.web.runs-on", "not a cluster"},
		{"count beyond hosts", "mon: { count: 2,", "mon: { count: 3,", "clusters.hv.daemons.mon", "cannot fit"},
	}
	src, _ := os.ReadFile("testdata/full/two-site.yaml")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := strings.Replace(string(src), tc.from, tc.to, 1)
			if s == string(src) {
				t.Fatalf("edit did not apply: %q", tc.from)
			}
			m, err := Load(strings.NewReader(s))
			if err != nil {
				t.Fatal(err)
			}
			fs := Check(m, nil)
			for _, f := range fs {
				if f.Level == Error && f.Path == tc.path && strings.Contains(f.Msg, tc.want) {
					return
				}
			}
			t.Errorf("no error at %s containing %q; got:\n%s", tc.path, tc.want, join(fs))
		})
	}
}

func hasInfo(fs Findings, path, substr string) bool {
	for _, f := range fs {
		if f.Path == path && strings.Contains(f.Msg, substr) {
			return true
		}
	}
	return false
}

func join(fs Findings) string {
	var b strings.Builder
	for _, f := range fs {
		b.WriteString(f.String())
		b.WriteString("\n")
	}
	return b.String()
}

func TestVlanCatalogue(t *testing.T) {
	// Without a catalogue a link's VLANs stand on their own; with one, every
	// VLAN named must be in it, and a VLAN nothing carries is only noted.
	base := "argonaut: 1\nsite: {id: s, prometheus: {url: http://p}}\nsources: {}\nplaces: {}\ndevices: {}\n" +
		"links:\n  - { a: plant, b: oob, kind: site-uplink, vlans: [110, 140], vlan: 150 }\n"
	m, err := Load(strings.NewReader(base))
	if err != nil {
		t.Fatal(err)
	}
	if fs := Check(m, nil); findingWith(fs, "catalogue") != "" {
		t.Fatalf("no catalogue, yet: %s", findingWith(fs, "catalogue"))
	}
	m, err = Load(strings.NewReader(base + "vlans:\n  110: {name: node-mgmt}\n  150: {name: switch-mgmt}\n  152: {name: raps-2, note: reserved}\n"))
	if err != nil {
		t.Fatal(err)
	}
	fs := Check(m, nil)
	if f := findingWith(fs, "VLAN 140 is not in the vlans catalogue"); f == "" {
		t.Fatalf("140 not caught: %v", fs)
	}
	if f := findingWith(fs, "no link or ring carries VLAN 152"); f == "" || !strings.HasPrefix(f, "info") {
		t.Fatalf("152 should be an info finding: %q in %v", f, fs)
	}
	m, err = Load(strings.NewReader(base + "vlans:\n  110: {name: node-mgmt}\n  140: {name: data}\n  150: {name: switch-mgmt}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if fs := Check(m, nil); findingWith(fs, "catalogue") != "" {
		t.Fatalf("complete catalogue, yet: %s", findingWith(fs, "catalogue"))
	}
}

func findingWith(fs Findings, text string) string {
	for _, f := range fs {
		if strings.Contains(f.Msg, text) {
			return f.String()
		}
	}
	return ""
}

// The Windows-side schema: mesh and uplink links, a switch-independent
// team, a failover cluster with a declared witness, Storage Spaces Direct's
// pool and volumes, Active Directory.
func TestFailoverCluster(t *testing.T) {
	src, _ := os.ReadFile("testdata/full/failover-cluster.yaml")
	m, err := Load(strings.NewReader(string(src)))
	if err != nil {
		t.Fatal(err)
	}
	if fs := Check(m, nil); fs.Errors() != 0 || findingWith(fs, "team") != "" {
		t.Fatalf("meant to be clean:\n%s", join(fs))
	}
	cases := []struct {
		name, from, to, level, path, want string
	}{
		{"mesh through a switch", "b: hv2/cx-b, kind: mesh", "b: tor2/eth1/30, kind: mesh", "error", "links.ring12", "two servers"},
		{"uplink between servers", "a: hv1/ocp-a, b: tor1/eth1/11, kind: uplink", "a: hv1/ocp-a, b: hv2/ocp-a, kind: uplink", "error", "links[0]", "server to a switch"},
		{"team on a lag", "b: tor1/eth1/11, kind: uplink, team: vm-team", "b: tor1/eth1/11, kind: lag, team: vm-team", "error", "links[0].team", "only an uplink"},
		{"team of one", "b: tor2/eth1/11, kind: uplink, team: vm-team", "b: tor2/eth1/11, kind: uplink, team: spare-team", "warning", "devices.hv1.team.vm-team", "team of one"},
		{"lag across switches", "kind: uplink, team: vm-team, rate: 25 }\n  - { a: hv1/ocp-b, b: tor2/eth1/11, kind: uplink, team: vm-team",
			"kind: lag, lag: po7, rate: 25 }\n  - { a: hv1/ocp-b, b: tor2/eth1/11, kind: lag, lag: po7", "warning", "devices.hv1.lag.po7", "stacked"},
		{"unknown cluster kind", "kind: active-directory", "kind: ldap", "error", "clusters.directory.kind", "not a cluster kind"},
		{"pool arithmetic", "drives: 30, per-host: 6", "drives: 28, per-host: 6", "error", "clusters.s2d.pool", "≠ 28 drives"},
		{"volume owner outside", "vol-sql: { owner: hv4", "vol-sql: { owner: hv9", "error", "clusters.s2d.volumes.vol-sql.owner", "not a member"},
		{"S2D outside a failover cluster", "in: compute\n    members: [hv1, hv2, hv3, hv4, hv5]\n    sources: [host-facts]",
			"in: directory\n    members: [hv1, hv2, hv3, hv4, hv5]\n    sources: [host-facts]", "error", "clusters.s2d.in", "failover-cluster"},
		{"witness undeclared", "    witness: none\n", "", "warning", "clusters.compute.witness", "undeclared"},
		{"even members, no witness", "members: [hv1, hv2, hv3, hv4, hv5]\n    sources: [mscluster]", "members: [hv1, hv2, hv3, hv4]\n    sources: [mscluster]", "warning", "clusters.compute.witness", "loses quorum"},
		{"witness on AD", "    members: [ad-a, ad-b]\n", "    members: [ad-a, ad-b]\n    witness: none\n", "error", "clusters.directory.witness", "only a failover-cluster"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := strings.Replace(string(src), tc.from, tc.to, 1)
			if s == string(src) {
				t.Fatalf("edit did not apply: %q", tc.from)
			}
			m, err := Load(strings.NewReader(s))
			if err != nil {
				t.Fatal(err)
			}
			fs := Check(m, nil)
			for _, f := range fs {
				if string(f.Level) == tc.level && f.Path == tc.path && strings.Contains(f.Msg, tc.want) {
					return
				}
			}
			t.Errorf("no %s at %s containing %q; got:\n%s", tc.level, tc.path, tc.want, join(fs))
		})
	}
}

func TestAuthChecks(t *testing.T) {
	base := "argonaut: 1\nsite:\n  id: s\n  prometheus: {url: http://p}\n  auth:\n%s\nsources: {}\nplaces: {}\ndevices: {}\n"
	cases := []struct{ name, auth, path, want string }{
		{"plain ldap", "    provider: ldap\n    ldap: {urls: [ldap://dc1], base: b, bind: d}\n    roles: {operator: [ops]}", "site.auth.ldap.urls", "ldaps://"},
		{"unknown role", "    provider: ldap\n    ldap: {urls: [ldaps://dc1], base: b, bind: d}\n    roles: {superuser: [x], operator: [ops]}", "site.auth.roles.superuser", "not a role"},
		{"none with no provider", "    anonymous: none", "site.auth", "nobody could see"},
		{"bad session", "    session: a shift", "site.auth.session", "not a duration"},
		{"a DN split by YAML", "    provider: ldap\n    ldap: {urls: [ldaps://dc1], base: b, bind: d}\n    roles: {operator: [CN=ops,OU=Groups,DC=example,DC=local]}", "site.auth.roles.operator", "piece of a DN"},
		{"ldap without its block", "    provider: ldap\n    roles: {operator: [ops]}", "site.auth.ldap", "needs an ldap block"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := Load(strings.NewReader(fmt.Sprintf(base, tc.auth)))
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range Check(m, nil) {
				if f.Level == Error && f.Path == tc.path && strings.Contains(f.Msg, tc.want) {
					return
				}
			}
			t.Errorf("no error at %s containing %q", tc.path, tc.want)
		})
	}
	m, _ := Load(strings.NewReader(fmt.Sprintf(base, "    provider: ldap\n    anonymous: viewer\n    session: 12h\n    ldap: {urls: [ldaps://dc1:636], base: b, bind: d}\n    roles: {operator: [ops, \"CN=ops2,OU=Groups,DC=example,DC=local\"], viewer: [all]}")))
	for _, f := range Check(m, nil) {
		if strings.HasPrefix(f.Path, "site.auth") {
			t.Errorf("a good auth block: %s", f)
		}
	}
}
