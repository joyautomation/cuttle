package swconf

import (
	"reflect"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/manifest"
)

func TestParseBlocks(t *testing.T) {
	text := "!\n! comment\nhostname sw1\n!\nvlan 10\n name mgmt\n!\ninterface Gi0/1\n switchport mode access\n switchport access vlan 10\n switchport mode access\n!\nusername admin password 0 hunter2\nsnmp-server community public RO\nend\n"
	got := Parse(text)
	want := []Block{
		{"hostname sw1", nil},
		{"vlan 10", []string{"name mgmt"}},
		{"interface Gi0/1", []string{"switchport access vlan 10", "switchport mode access"}}, // set: sorted, de-duplicated
		{"username admin password <redacted>", nil},
		{"snmp-server community <redacted>", nil},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}

func TestRedactNeverKeepsTheValue(t *testing.T) {
	for in, want := range map[string]string{
		"enable secret 5 $1$abc":                                          "enable secret <redacted>",
		"snmp-server community s3cret RW":                                 "snmp-server community <redacted>",
		"key-string AAAA":                                                 "key-string <redacted>",
		"description password reset port":                                 "description password <redacted>",
		"switchport mode access":                                          "switchport mode access",
		"  ip   address  10.0.0.1 /24 ":                                   "ip address 10.0.0.1 /24",
		"password":                                                        "password",
		"ntp authentication-key 1 md5 SEKRIT":                             "ntp authentication-key <redacted>",
		"ip ospf message-digest-key 1 md5 SEKRIT":                         "ip ospf message-digest-key <redacted>",
		"snmp-server host 1.2.3.4 version 2c PUBCOMM":                     "snmp-server host 1.2.3.4 <redacted>",
		"snmp-server user u g v3 auth sha AUTHPASS priv aes 128 PRIVPASS": "snmp-server user u g v3 auth <redacted>",
		"pre-shared-key SEKRIT":                                           "pre-shared-key <redacted>",
		"wpa-psk ascii SEKRIT":                                            "wpa-psk <redacted>",
		"password=SEKRIT":                                                 "password=<redacted>",
		"set api-token=SEKRIT x":                                          "set api-token=<redacted> x",
		"enable secret 9 $9$abc-hash":                                     "enable secret <redacted>",
		"key chain KC1":                                                   "key chain KC1",
	} {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestVersion(t *testing.T) {
	if v, ok := Version("FSOS Software, Version 2.2.0F\nHostname: sw1\n"); !ok || v != "2.2.0F" {
		t.Errorf("%q %v", v, ok)
	}
	if _, ok := Version("nothing here"); ok {
		t.Error("found a version in nothing")
	}
}

func TestRenderFromIntent(t *testing.T) {
	sw := &manifest.Switch{OS: "fsos", Mgmt: "10.99.10.2",
		Vlans: map[int]string{20: "data", 10: "mgmt"},
		Ports: map[string]manifest.SwitchPort{"Gi0/2": {Mode: "trunk", Vlans: []int{10, 20}}, "Gi0/1": {Mode: "access", Vlan: 20}}}
	out, err := Render("{{.Hostname}}\n{{range .VLANs}}vlan {{.ID}} {{.Name}}\n{{end}}{{range .Ports}}{{.Name}} {{.Mode}} {{.VLAN}} {{.Allowed}}\n{{end}}{{.Mgmt}}", FromIntent("sw1", sw))
	if err != nil {
		t.Fatal(err)
	}
	if want := "sw1\nvlan 10 mgmt\nvlan 20 data\nGi0/1 access 20 \nGi0/2 trunk 0 10,20\n10.99.10.2"; out != want {
		t.Errorf("got %q", out)
	}
	if _, err := Render("{{.Nope}}", Data{}); err == nil || !strings.Contains(err.Error(), "Nope") {
		t.Errorf("an unknown field must be an error: %v", err)
	}
	if _, err := Render("{{", Data{}); err == nil {
		t.Error("a broken template must be an error")
	}
}

func TestKeyChainsStayDistinctBlocks(t *testing.T) {
	got := Parse("key chain KC1\n key 1\n  key-string AAA\nkey chain KC2\n key 1\n  key-string BBB\n")
	if len(got) != 2 || got[0].Header != "key chain KC1" || got[1].Header != "key chain KC2" {
		t.Errorf("got %+v", got)
	}
	for _, b := range got {
		for _, l := range b.Lines {
			if strings.Contains(l, "AAA") || strings.Contains(l, "BBB") {
				t.Errorf("secret kept: %q", l)
			}
		}
	}
}

func TestSNMPHostsStayDistinct(t *testing.T) {
	text := "snmp-server host 10.0.0.1 version 2c PUBCOMM\nsnmp-server host 10.0.0.2 traps PUBCOMM\nsnmp-server host 10.0.0.3\nsnmp-server user alice grp v3 auth sha AUTHPASS priv aes 128 PRIVPASS\nsnmp-server user bob grp v3 auth sha AUTHPASS\nend\n"
	blocks := Parse(text)
	if len(blocks) != 5 {
		t.Fatalf("want 5 distinct blocks, got %d: %+v", len(blocks), blocks)
	}
	seen := map[string]bool{}
	for _, b := range blocks {
		seen[b.Header] = true
		for _, s := range []string{"PUBCOMM", "AUTHPASS", "PRIVPASS"} {
			if strings.Contains(b.Header, s) {
				t.Errorf("secret %s leaked in %q", s, b.Header)
			}
		}
	}
	for _, h := range []string{"snmp-server host 10.0.0.1 <redacted>", "snmp-server host 10.0.0.3", "snmp-server user alice grp v3 auth <redacted>"} {
		if !seen[h] {
			t.Errorf("missing block %q in %v", h, seen)
		}
	}
}

func TestVersionAnchorsToSoftwareLine(t *testing.T) {
	text := "Hardware Version 1.0\nFSOS Software, Version 2.2.0F\n"
	if v, ok := Version(text); !ok || v != "2.2.0F" {
		t.Errorf("got %q %v", v, ok)
	}
	if v, ok := Version("Hardware Version 1.0\n"); !ok || v != "1.0" {
		t.Errorf("fallback got %q %v", v, ok)
	}
}

// A top-level "exit" closes a block; it is not a block of its own.
func TestParseExitClosesBlock(t *testing.T) {
	got := Parse("erps 1\n  control-vlan 4000\nexit\n!\nhostname sw1\nend\n")
	want := []Block{{"erps 1", []string{"control-vlan 4000"}}, {"hostname sw1", nil}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}

// A synthetic WebStaX `show version`: the bootloader's Version comes first, the active image's
// is the switch's firmware.
const webstaxShowVersion = `
MAC Address      : 00-00-00-00-00-01
System Name      : Test Switch 1

Bootloader
----------
Image            : TestBoot
Version          : version V0.01

Primary Image
-------------
Image            : linux
Version          : v9.0.0002

Backup Image
------------
Image            : linux.bk (Active)
Version          : v9.1.0001
`

func TestWebStaXVersionIsTheActiveImages(t *testing.T) {
	if v, ok := Version(webstaxShowVersion); !ok || v != "v9.1.0001" {
		t.Errorf("Version = %q, %v", v, ok)
	}
	// Active listed first, and a version line before the image line.
	if v, ok := Version("Primary Image\n-------------\nImage : linux (Active)\nVersion : v1\nBackup Image\n------------\nImage : linux.bk\nVersion : v0\n"); !ok || v != "v1" {
		t.Errorf("Version = %q, %v", v, ok)
	}
	// FSOS text is unchanged.
	if v, ok := Version("FSOS Software, Version 2.2.0F\n"); !ok || v != "2.2.0F" {
		t.Errorf("fsos Version = %q, %v", v, ok)
	}
}

func TestParseWebStaXConfig(t *testing.T) {
	text := "Building configuration...\nhostname Test Switch 1\nusername admin privilege 15 password encrypted ABCDEF0123\nusername op privilege 5 password unencrypted hunter2\n" +
		"system name Test Switch 1\n!\nvlan 10\n name ops\n!\nvlan 30,40\n!\nsnmp-server community v2c PUBLICSTRING ro\nsnmp-server host 10.0.0.9 informs\nradius-server key SEKRIT\n" +
		"snmp-server user u1 engine-id 800000090300 md5 AUTHSECRET priv des PRIVSECRET\nsnmp-server user u2 engine-id 800000090300 sha encrypted HEXAUTH0 priv aes encrypted HEXPRIV0\n" +
		"snmp-server user u3 engine-id 800000090300 sha AUTHSECRET\nsnmp-server host trapper\n host 10.0.0.9\n version 2 community TRAPCOMM\n!\n" +
		"interface GigabitEthernet 1/1\n switchport trunk allowed vlan 1,10\n switchport mode trunk\n!\nend\n"
	var heads []string
	var lines []string
	for _, b := range Parse(text) {
		heads = append(heads, b.Header)
		lines = append(lines, b.Lines...)
	}
	all := strings.Join(heads, "|") + "|" + strings.Join(lines, "|")
	for _, secret := range []string{"ABCDEF0123", "hunter2", "PUBLICSTRING", "SEKRIT", "AUTHSECRET", "PRIVSECRET", "HEXAUTH0", "HEXPRIV0", "TRAPCOMM"} {
		if strings.Contains(all, secret) {
			t.Errorf("%s leaked: %s", secret, all)
		}
	}
	for _, h := range []string{"hostname Test Switch 1", "username admin privilege 15 password <redacted>", "snmp-server community <redacted>",
		"radius-server key <redacted>", "vlan 30,40", "interface GigabitEthernet 1/1"} {
		if !strings.Contains("|"+strings.Join(heads, "|")+"|", "|"+h+"|") {
			t.Errorf("no block %q in %v", h, heads)
		}
	}
	for _, h := range heads {
		if strings.HasPrefix(h, "Building") {
			t.Errorf("the banner line is a block: %q", h)
		}
	}
}

func TestRedactSnmpUserNamedLikeAKeyword(t *testing.T) {
	for _, l := range []string{"snmp-server user sha engine-id 80 md5 SECRETX", "snmp-server user md5 engine-id 80 sha SECRETX"} {
		if strings.Contains(Redact(l), "SECRETX") {
			t.Errorf("%q -> %q", l, Redact(l))
		}
	}
}

func TestRedactConfigKeepsShapeAndIsIdempotent(t *testing.T) {
	in := "hostname x\n!\nusername a privilege 15 password encrypted HASH1\ninterface y\n description k\n  snmp-server community SECRETC ro\r\nend\n"
	out := RedactConfig(in)
	if strings.Contains(out, "HASH1") || strings.Contains(out, "SECRETC") || strings.Count(out, "\n") != strings.Count(in, "\n") || !strings.Contains(out, "\ninterface y\n description k\n") {
		t.Errorf("%q", out)
	}
	if RedactConfig(out) != out || !reflect.DeepEqual(Parse(in), Parse(out)) {
		t.Errorf("not idempotent / changes the parse: %q", RedactConfig(out))
	}
}
