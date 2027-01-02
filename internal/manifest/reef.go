package manifest

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/reef/internal/yamlfile"
)

// This file holds reef's additions to the base `argonaut: 1` format: what a gap check compares.
// Every name a check compares on (a firmware component, a BIOS setting, a switch port)
// is a design-side name and becomes part of a gap ID, so keep these keys stable.

// BMC is what a `redfish-inventory/v1` capture of a server is held to.
//
//	bmc:
//	  addr: 10.99.99.11            # where the collector reaches the BMC (never the target name)
//	  serial: SIM-N1-0001
//	  firmware: { bios: "1.9a", bmc: "01.06.07" }   # component name -> version
//	  bios: { SecureBoot: Enabled }                  # BIOS attribute -> value
//	  power-restore: AlwaysOn                        # AlwaysOn | AlwaysOff | LastState
//	  ntp: [10.99.10.1]                              # servers the BMC must have set, as a set
//	  tls: { pin: "sha256:<64 hex>" }                # or { ca: trust/site-ca.pem }: how reef apply knows the BMC
type BMC struct {
	Addr         string            `yaml:"addr"`
	Serial       string            `yaml:"serial"`
	Firmware     map[string]string `yaml:"firmware,omitempty"`
	BIOS         map[string]string `yaml:"bios,omitempty"`
	PowerRestore string            `yaml:"power-restore,omitempty"`
	NTP          []string          `yaml:"ntp,omitempty"`
	// TLS is how reef apply trusts the BMC's certificate: exactly one of Pin (the SHA-256
	// of the certificate's DER, "sha256:" and 64 lower-case hex digits) or CA (a PEM file
	// in the design folder). No gap check reads it.
	TLS *BMCTLS `yaml:"tls,omitempty"`
}

// BMCTLS is a BMC's certificate trust (BMC.TLS).
type BMCTLS struct {
	Pin string `yaml:"pin,omitempty"`
	CA  string `yaml:"ca,omitempty"`
}

// ValidPin reports whether s is "sha256:" and 64 lower-case hex digits.
func ValidPin(s string) bool {
	h, ok := strings.CutPrefix(s, "sha256:")
	if !ok || len(h) != 64 {
		return false
	}
	for i := 0; i < len(h); i++ {
		if !(h[i] >= '0' && h[i] <= '9' || h[i] >= 'a' && h[i] <= 'f') {
			return false
		}
	}
	return true
}

// Switch is what a `running-config/<os>/v1` capture of a switch is held to.
//
//	switch:
//	  os: fsos
//	  mgmt: 10.99.10.2
//	  firmware: "2.2.0F"
//	  vlans: { 10: mgmt, 20: data }
//	  ports:
//	    GigaEthernet0/1: { mode: access, vlan: 20 }
//	    Port-aggregator1: { mode: trunk, vlans: [10, 20] }
//	  config: switches/sw1.conf.tmpl   # hand-written template, relative to the design folder
//	  hostkey: "ssh-ed25519 AAAAC3..."   # the switch's SSH host key: how reef apply knows the switch
//	  scope: declared          # optional; "full" (default) or "declared"
//
// scope says what the gap check does with a running-config block the template does not
// produce. full: it is `differs` (drift on a declared switch, an open gap). declared: it is
// `unexpected` (listed, not open, no exit effect), for a real switch whose config carries
// dozens of blocks the design never declares. A declared block that the running config lacks
// is `missing` and one that differs is `differs` in both scopes, and an absent or stale
// capture behaves the same in both: scope never turns missing evidence into a pass.
type Switch struct {
	OS   string `yaml:"os"`
	Mgmt string `yaml:"mgmt,omitempty"`
	// HostKey is the switch's SSH host key, "<type> <base64>" (ParseHostKey): the only key
	// reef apply accepts from it, and the key `reef collect switch` pins (os lantronix-webstax). No gap check reads it.
	HostKey  string                `yaml:"hostkey,omitempty"`
	Firmware string                `yaml:"firmware,omitempty"`
	Vlans    map[int]string        `yaml:"vlans,omitempty"`
	Ports    map[string]SwitchPort `yaml:"ports,omitempty"`
	Config   string                `yaml:"config,omitempty"`
	Scope    string                `yaml:"scope,omitempty"`
}

// Switch scopes (Switch.Scope; empty means ScopeFull).
const (
	ScopeFull     = "full"
	ScopeDeclared = "declared"
)

// SwitchPort is one port's intent. Access: Vlan. Trunk: Vlans, and Vlan as the native VLAN.
type SwitchPort struct {
	Mode  string `yaml:"mode"`
	Vlan  int    `yaml:"vlan,omitempty"`
	Vlans []int  `yaml:"vlans,omitempty"`
}

// hostKeyTypes are the SSH host key types a design may pin.
var hostKeyTypes = map[string]bool{
	"ssh-ed25519":         true,
	"ecdsa-sha2-nistp256": true,
	"ecdsa-sha2-nistp384": true,
	"ecdsa-sha2-nistp521": true,
	"ssh-rsa":             true,
}

// ParseHostKey checks a pinned SSH host key: exactly "<type> <base64>", one key, no host
// name and no comment, of a type in hostKeyTypes, whose blob decodes and names the same
// type. It returns the type and the decoded blob (the SSH wire form of the key).
func ParseHostKey(s string) (string, []byte, error) {
	f := strings.Fields(s)
	if len(f) != 2 || strings.Join(f, " ") != s {
		return "", nil, errors.New(`want exactly "<type> <base64>": one key, no host name, no comment`)
	}
	if !hostKeyTypes[f[0]] {
		return "", nil, fmt.Errorf("key type %q is not taken (ssh-ed25519, ecdsa-sha2-nistp256/384/521 or ssh-rsa)", f[0])
	}
	blob, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return "", nil, fmt.Errorf("the key is not base64: %v", err)
	}
	if len(blob) < 4 {
		return "", nil, errors.New("the key is too short")
	}
	n := binary.BigEndian.Uint32(blob)
	if uint64(n) > uint64(len(blob)-4) || string(blob[4:4+n]) != f[0] {
		return "", nil, errors.New("the key's blob is not a " + f[0] + " key")
	}
	return f[0], blob, nil
}

// PLC is what a nautilus PLC is held to: its address, and the cuttle unit that holds its
// project (internal/gap/plc.go). The project, its
// tags and its tests live only in the unit folder, never here.
//
//	plc:
//	  addr: 10.99.30.2        # where the tag API is
//	  cuttle: { instance: lab-1, unit: plc1 }   # set, the unit is held to naut check and to the instance's applied tree
//	  logix: true             # optional: the unit is also held to naut logix diff (a Logix round trip)
type PLC struct {
	Addr   string     `yaml:"addr"`
	Cuttle *PLCCuttle `yaml:"cuttle,omitempty"`
	Logix  bool       `yaml:"logix,omitempty"`
}

// PLCCuttle names the cuttle instance that runs a PLC and the unit (a folder of the design's
// cuttle/units/) that holds its nautilus project. Both must be declared in cuttle/system.yaml.
type PLCCuttle struct {
	Instance string `yaml:"instance"`
	Unit     string `yaml:"unit"`
}

// CuttleDir is where a design folder holds cuttle's system repo, and CuttleUnitDir where it
// holds one unit.
const CuttleDir = "cuttle"

func CuttleUnitDir(unit string) string { return CuttleDir + "/units/" + unit }

var cuttleName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// ValidCuttleName reports whether s is an instance or unit name: lower-case letters, digits
// and dashes, not starting with a dash, at most 63 characters.
func ValidCuttleName(s string) bool { return len(s) <= 63 && cuttleName.MatchString(s) }

// System is what reef reads of cuttle's system.yaml: the instance names and the assigned unit
// names. reef never reads anything else of it and never writes it.
type System struct {
	Instances []string
	Units     []string
}

// ReadSystem reads cuttle/system.yaml from a design folder.
func ReadSystem(fsys fs.FS) (*System, error) {
	raw, err := fs.ReadFile(fsys, CuttleDir+"/system.yaml")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Instances []struct {
			Name string `yaml:"name"`
		} `yaml:"instances"`
		Assign []struct {
			Unit string `yaml:"unit"`
		} `yaml:"assign"`
	}
	if err := CheckYAML(raw); err != nil {
		return nil, fmt.Errorf("%s/system.yaml: %w", CuttleDir, err)
	}
	if err := yamlfile.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s/system.yaml: %w", CuttleDir, err)
	}
	s := &System{}
	for _, i := range doc.Instances {
		s.Instances = append(s.Instances, i.Name)
	}
	for _, a := range doc.Assign {
		s.Units = append(s.Units, a.Unit)
	}
	return s, nil
}

// Has reports whether the system declares the instance and the unit.
func (s *System) Has(instance, unit string) (inst, un bool) {
	for _, i := range s.Instances {
		inst = inst || i == instance
	}
	for _, u := range s.Units {
		un = un || u == unit
	}
	return
}

// IncusCluster is what an `incus-inventory/v1` capture of an incus-cluster is held to
// (internal/gap/incus.go).
//
//	clusters:
//	  hv:
//	    kind: incus-cluster
//	    members: [node1, node2, node3]   # Incus member names are these IDs
//	    incus: { project: reef-lab }     # the Incus project the instances are listed from
//
// A guest of the cluster is the instance named by its `match` value for the cluster's
// guest-placement guest-label (here vm: historian). The capture's source must be the project.
type IncusCluster struct {
	Project string `yaml:"project"`
}

// ValidGuestIncus is the design check of a guest's incus block: the messages, at the path p.
func ValidGuestIncus(g *GuestIncus, p string) (errs []struct{ Path, Msg string }) {
	add := func(path, f string, a ...any) {
		errs = append(errs, struct{ Path, Msg string }{path, fmt.Sprintf(f, a...)})
	}
	if g.Autostart == nil && g.Memory == nil && len(g.Unknown) == 0 && len(g.Dup) == 0 {
		add(p, "incus block declares nothing to check (autostart, memory)")
	}
	for _, k := range g.Dup {
		add(p+"."+k, "key given twice")
	}
	for _, k := range g.Unknown {
		add(p+"."+k, "unknown key (autostart and memory are the keys of a guest's incus block)")
	}
	if a := g.Autostart; a != nil {
		switch *a {
		case "true", "false", IncusUnset:
		default:
			add(p+".autostart", "%q is not an autostart (\"true\", \"false\" or unset)", *a)
		}
	}
	if m := g.Memory; m != nil && *m != IncusUnset {
		if _, _, err := ParseIncusMemory(*m); err != nil {
			add(p+".memory", "%q: an integer with a byte suffix (kB, MB, GB, ..., KiB, MiB, GiB, ...), a percentage such as 50%%, or unset", *m)
		}
	}
	return errs
}

// IncusHost is what an `incus-inventory/v1` capture of a standalone Incus host (one that is not
// in a cluster) is held to (internal/gap/incus.go). The device is the host; the capture's target
// is the device ID.
//
//	devices:
//	  host1:
//	    kind: server
//	    incus: { project: default, scope: declared }  # scope optional: full (default) or declared
//	guests:
//	  web: { kind: container, in: host1, match: { instance: web }, expect: running }
//
// A guest of the host is the instance named by its `match.instance`, of the type its kind says
// (`container` or `vm`). Which host a guest is on is which host's capture lists it: a host that
// is not clustered reports no location.
//
// scope says what the gap check does with an instance the design lacks. full: it is `differs`
// (drift on a declared host, an open gap). declared: it is `unexpected` (listed, not open, no
// exit effect), for a host that runs instances the design does not declare. A declared guest
// keeps `missing` and `differs` in both scopes (including `on <other host>`), finding IDs are the
// same, and an absent, stale, unreachable or unreadable capture gives the same findings in both:
// scope never turns missing evidence into a pass. Standalone hosts only: a cluster's incus
// block has no scope.
type IncusHost struct {
	Project string `yaml:"project"`
	Scope   string `yaml:"scope,omitempty"`
}

// HostGuestLabel is the match key that names the Incus instance of a guest of a standalone host.
const HostGuestLabel = "instance"

// IncusType is the Incus instance type a guest kind stands for ("" for a kind that is not an
// Incus guest).
func IncusType(kind string) string {
	switch kind {
	case "vm":
		return "virtual-machine"
	case "container":
		return "container"
	}
	return ""
}

// KubeCluster is what a `kube-inventory/v1` capture of a kubernetes cluster is held to
// (internal/gap/kube.go).
//
//	clusters:
//	  k8s:
//	    kind: kubernetes
//	    nodes: { control: [kc1], worker: [kw1, kw2] }   # Kubernetes node names are these IDs
//	    api: { vip: 10.99.40.10, port: 6443 }           # the capture's source must be this host:port
//	    kube: { context: reef-lab-k8s, version: "v1.31" }
//
// Version is optional: the server's version must equal it or start with it and a dot.
// Context is the kubeconfig context a kube-inventory collector uses when --context is
// not given; there is no default context.
type KubeCluster struct {
	Context string `yaml:"context,omitempty"`
	Version string `yaml:"version,omitempty"`
}

// MaxAgeKinds are the keys site.max-age accepts, and the capture kind (or results) each
// governs. One mapping, here, so the gap package and the loader agree.
var MaxAgeKinds = map[string]string{
	"redfish-inventory": "redfish-inventory/v1",
	"running-config":    "running-config/",
	"incus-inventory":   "incus-inventory/v1",
	"kube-inventory":    "kube-inventory/v1",
	"naut-check":        "naut-check/v1",
	"cuttle-instance":   "cuttle-instance/v1",
	"logix-diff":        "logix-diff/v1",
	"port-look":         "port-look/",
	"results":           "results",
}

// ParseAge reads "7d", "24h", "90m" or "45s": a positive whole number in plain digits (no
// sign, no leading zero) and one unit. Go durations have no days. A value too large for a
// duration is refused.
func ParseAge(s string) (time.Duration, error) {
	bad := fmt.Errorf("%q is not an age (7d, 24h, 90m)", s)
	if len(s) < 2 || s[0] < '1' || s[0] > '9' {
		return 0, bad
	}
	unit := map[byte]time.Duration{'d': 24 * time.Hour, 'h': time.Hour, 'm': time.Minute, 's': time.Second}[s[len(s)-1]]
	if unit == 0 {
		return 0, bad
	}
	for _, c := range s[:len(s)-1] {
		if c < '0' || c > '9' {
			return 0, bad
		}
	}
	n, err := strconv.ParseInt(s[:len(s)-1], 10, 64)
	if err != nil || n > math.MaxInt64/int64(unit) {
		return 0, fmt.Errorf("%q is too long an age", s)
	}
	return time.Duration(n) * unit, nil
}

var powerRestore = set("AlwaysOn", "AlwaysOff", "LastState")

func validAddr(s string) bool {
	_, err := netip.ParseAddr(s)
	return err == nil
}

func (c *checker) reef() {
	for _, k := range sortedKeys(c.m.Site.MaxAge) {
		path := "site.max-age." + k
		if _, ok := MaxAgeKinds[k]; !ok {
			c.fs.add(Error, path, "not a kind with a maximum age (%s)", strings.Join(sortedKeys(MaxAgeKinds), ", "))
			continue
		}
		if _, err := ParseAge(c.m.Site.MaxAge[k]); err != nil {
			c.fs.add(Error, path, "%v", err)
		}
	}
	for _, id := range sortedKeys(c.m.Devices) {
		d := c.m.Devices[id]
		if d.BMC != nil {
			c.bmc("devices."+id+".bmc", d)
		}
		if d.Switch != nil {
			c.switchIntent("devices."+id+".switch", d)
		}
		if d.PLC != nil {
			c.plc("devices."+id+".plc", d)
		}
		if d.Incus != nil {
			c.incusHost(id, d)
		}
	}
	c.hwaddrs()
	c.plcUnits()
	for _, id := range sortedKeys(c.m.Clusters) {
		c.clusterIntent(id, c.m.Clusters[id])
	}
	c.switchPortLinks()
}

func (c *checker) clusterIntent(id string, cl Cluster) {
	path := "clusters." + id
	if cl.Incus != nil {
		p := path + ".incus"
		switch {
		case cl.Kind != "incus-cluster":
			c.fs.add(Error, p, "only an incus-cluster has an incus block (this is a %s)", cl.Kind)
		case cl.Incus.Project == "":
			c.fs.add(Error, p+".project", "required: the collector lists this project, and the capture's source must be it")
		case !ValidIncusName(cl.Incus.Project):
			c.fs.add(Error, p+".project", "%q: letters, digits, dots, dashes and underscores, starting with a letter", cl.Incus.Project)
		}
		if len(cl.Members) == 0 {
			c.fs.add(Error, path+".members", "an incus cluster that is checked names its members")
		}
		names := map[string]string{}
		for _, gid := range sortedKeys(c.m.Guests) {
			g := c.m.Guests[gid]
			if g.In != id {
				continue
			}
			gp := "guests." + gid
			switch g.Expect.State {
			case "", "running", "stopped", "any":
			default:
				c.fs.add(Error, gp+".expect", "%q: a guest of a checked incus cluster is running, stopped or any", g.Expect.State)
			}
			if cl.GuestPlacement == nil {
				continue
			}
			n := g.Match[cl.GuestPlacement.GuestLabel]
			if !ValidIncusName(n) {
				c.fs.add(Error, gp+".match", "%q is not an Incus instance name (letters, digits, dots, dashes, underscores)", n)
			} else if other, dup := names[n]; dup {
				c.fs.add(Error, gp+".match", "instance %q is also guest %s's", n, other)
			}
			names[n] = gid
		}
	}
	if k := cl.Kube; k != nil {
		p := path + ".kube"
		if cl.Kind != "kubernetes" {
			c.fs.add(Error, p, "only a kubernetes cluster has a kube block (this is a %s)", cl.Kind)
		}
		n := 0
		for _, ns := range cl.Nodes {
			n += len(ns)
		}
		if n == 0 {
			c.fs.add(Error, path+".nodes", "a kubernetes cluster that is checked names its nodes (role: [names])")
		}
		if cl.API == nil || !validAddr(cl.API.VIP) {
			c.fs.add(Error, path+".api", "required, with a vip that is an IP address: the capture's source must be it")
		} else if cl.API.Port < 0 || cl.API.Port > 65535 {
			c.fs.add(Error, path+".api.port", "%d is not a port", cl.API.Port)
		}
		if k.Context != "" && !ValidIncusName(k.Context) {
			c.fs.add(Error, p+".context", "%q: letters, digits, dots, dashes and underscores, starting with a letter", k.Context)
		}
		if k.Version != "" && !validKubeVersion(k.Version) {
			c.fs.add(Error, p+".version", "%q: v, then major.minor or major.minor.patch (v1.31 or v1.31.4)", k.Version)
		}
	}
}

// ValidIncusName accepts a project or context name that is safe as a command argument.
func ValidIncusName(s string) bool {
	if s == "" || !(s[0] >= 'a' && s[0] <= 'z' || s[0] >= 'A' && s[0] <= 'Z') {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_') {
			return false
		}
	}
	return true
}

func validKubeVersion(s string) bool {
	rest, ok := strings.CutPrefix(s, "v")
	if !ok {
		return false
	}
	parts := strings.Split(rest, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return false
	}
	for _, p := range parts {
		if p == "" || len(p) > 4 {
			return false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return false
			}
		}
	}
	return true
}

func (c *checker) plc(path string, d Device) {
	p := d.PLC
	if d.Kind != "plc" {
		c.fs.add(Error, path, "only a plc has a plc block (this is a %s)", d.Kind)
	}
	if !validAddr(p.Addr) {
		c.fs.add(Error, path+".addr", "%q is not an IP address", p.Addr)
	}
	if p.Logix && p.Cuttle == nil {
		c.fs.add(Error, path+".logix", "needs plc.cuttle: the Logix round trip runs on the unit's project")
	}
	if cc := p.Cuttle; cc != nil {
		if !ValidCuttleName(cc.Instance) {
			c.fs.add(Error, path+".cuttle.instance", "%q is not a name (%s, at most 63 characters)", cc.Instance, cuttleName)
		}
		if !ValidCuttleName(cc.Unit) {
			c.fs.add(Error, path+".cuttle.unit", "%q is not a name (%s, at most 63 characters)", cc.Unit, cuttleName)
		}
	}
}

// plcUnits refuses a unit that two PLCs name: one unit is one project, and the gap IDs of its
// naut check would collide.
func (c *checker) plcUnits() {
	by := map[string]string{}
	for _, id := range sortedKeys(c.m.Devices) {
		d := c.m.Devices[id]
		if d.PLC == nil || d.PLC.Cuttle == nil {
			continue
		}
		u := d.PLC.Cuttle.Unit
		if prev, ok := by[u]; ok {
			c.fs.add(Error, "devices."+id+".plc.cuttle.unit", "unit %q is already the unit of %s", u, prev)
			continue
		}
		by[u] = id
	}
}

func (c *checker) bmc(path string, d Device) {
	b := d.BMC
	if d.Kind != "server" {
		c.fs.add(Error, path, "only a server has a bmc (this is a %s)", d.Kind)
	}
	if !validAddr(b.Addr) {
		c.fs.add(Error, path+".addr", "%q is not an IP address", b.Addr)
	}
	if b.Serial == "" {
		c.fs.add(Error, path+".serial", "required: the check compares it")
	}
	for _, k := range sortedKeys(b.Firmware) {
		if k == "" || b.Firmware[k] == "" {
			c.fs.add(Error, path+".firmware", "a component and its version are both required (%q: %q)", k, b.Firmware[k])
		}
	}
	for _, k := range sortedKeys(b.BIOS) {
		if k == "" || b.BIOS[k] == "" {
			c.fs.add(Error, path+".bios", "an attribute and its value are both required (%q: %q)", k, b.BIOS[k])
		}
	}
	if t := b.TLS; t != nil {
		switch {
		case (t.Pin == "") == (t.CA == ""):
			c.fs.add(Error, path+".tls", "exactly one of pin or ca")
		case t.Pin != "" && !ValidPin(t.Pin):
			c.fs.add(Error, path+".tls.pin", "%q: \"sha256:\" and the certificate's 64 lower-case hex digits", t.Pin)
		case t.CA != "" && (!fs.ValidPath(t.CA) || t.CA == "."):
			c.fs.add(Error, path+".tls.ca", "%q must be a file inside the design folder", t.CA)
		}
	}
	if b.PowerRestore != "" && !powerRestore[b.PowerRestore] {
		c.fs.add(Error, path+".power-restore", "%q: AlwaysOn, AlwaysOff or LastState", b.PowerRestore)
	}
	seen := map[string]bool{}
	for _, n := range b.NTP {
		switch {
		case n == "":
			c.fs.add(Error, path+".ntp", "an empty server")
		case seen[strings.ToLower(n)]:
			c.fs.add(Error, path+".ntp", "%q listed twice", n)
		}
		seen[strings.ToLower(n)] = true
	}
}

func (c *checker) switchIntent(path string, d Device) {
	sw := d.Switch
	if d.Kind != "switch" {
		c.fs.add(Error, path, "only a switch has a switch block (this is a %s)", d.Kind)
	}
	if sw.OS == "" {
		c.fs.add(Error, path+".os", "required: it picks the capture kind (running-config/<os>/v1)")
	}
	if sw.Mgmt != "" && !validAddr(sw.Mgmt) {
		c.fs.add(Error, path+".mgmt", "%q is not an IP address", sw.Mgmt)
	}
	if sw.Scope != "" && sw.Scope != ScopeFull && sw.Scope != ScopeDeclared {
		c.fs.add(Error, path+".scope", "%q is not a scope (full or declared)", sw.Scope)
	}
	if sw.HostKey != "" {
		if _, _, err := ParseHostKey(sw.HostKey); err != nil {
			c.fs.add(Error, path+".hostkey", "%v", err)
		}
	}
	ids := make([]int, 0, len(sw.Vlans))
	for v := range sw.Vlans {
		ids = append(ids, v)
	}
	sort.Ints(ids)
	for _, v := range ids {
		if v < 1 || v > 4094 {
			c.fs.add(Error, fmt.Sprintf("%s.vlans.%d", path, v), "not a VLAN id (1-4094)")
		}
		if sw.Vlans[v] == "" {
			c.fs.add(Error, fmt.Sprintf("%s.vlans.%d", path, v), "a VLAN has a name")
		}
	}
	declared := func(p string, v int) {
		if _, ok := sw.Vlans[v]; !ok {
			c.fs.add(Error, p, "VLAN %d is not declared in this switch's vlans", v)
		}
	}
	for _, name := range sortedKeys(sw.Ports) {
		p := sw.Ports[name]
		pp := path + ".ports." + name
		if name == "" {
			c.fs.add(Error, path+".ports", "a port with no name")
		}
		switch p.Mode {
		case "access":
			if p.Vlan == 0 {
				c.fs.add(Error, pp, "an access port names its vlan")
			} else {
				declared(pp+".vlan", p.Vlan)
			}
			if len(p.Vlans) > 0 {
				c.fs.add(Error, pp+".vlans", "an access port carries one vlan, not a list")
			}
		case "trunk":
			if len(p.Vlans) == 0 {
				c.fs.add(Error, pp+".vlans", "a trunk names the vlans it carries")
			}
			for _, v := range p.Vlans {
				declared(pp+".vlans", v)
			}
			if p.Vlan != 0 {
				declared(pp+".vlan", p.Vlan) // native VLAN
			}
		default:
			c.fs.add(Error, pp+".mode", "%q: access or trunk", p.Mode)
		}
	}
}

// switchPortLinks: a link end that names a port of a switch with declared ports must name
// one of them. A link marked `unverified` may leave the port out (the cable's port is not yet
// read); a port it does name must still be declared.
func (c *checker) switchPortLinks() {
	for i, l := range c.m.Links {
		path := fmt.Sprintf("links[%d]", i)
		if l.ID != "" {
			path = "links." + l.ID
		}
		for _, e := range []struct{ which, s string }{{"a", l.A}, {"b", l.B}} {
			end := parseEnd(e.s)
			d, ok := c.m.Devices[end.dev]
			if !ok || d.Switch == nil || len(d.Switch.Ports) == 0 {
				continue
			}
			if end.port == "" {
				if l.Unverified != "" {
					continue
				}
				c.fs.add(Error, path+"."+e.which, "%q names no port of %s", e.s, end.dev)
				continue
			}
			if _, has := d.Switch.Ports[end.port]; !has {
				c.fs.add(Error, path+"."+e.which, "%s has no declared port %q", end.dev, end.port)
			}
		}
	}
}

// incusHost checks a standalone Incus host and its guests. Its ID is the capture's target, so
// it must not also be a checked incus cluster's.
func (c *checker) incusHost(id string, d Device) {
	path := "devices." + id + ".incus"
	switch {
	case d.Incus.Project == "":
		c.fs.add(Error, path+".project", "required: the collector lists this project, and the capture's source must be it")
	case !ValidIncusName(d.Incus.Project):
		c.fs.add(Error, path+".project", "%q: letters, digits, dots, dashes and underscores, starting with a letter", d.Incus.Project)
	}
	if sc := d.Incus.Scope; sc != "" && sc != ScopeFull && sc != ScopeDeclared {
		c.fs.add(Error, path+".scope", "%q is not a scope (full or declared)", sc)
	}
	if cl, ok := c.m.Clusters[id]; ok && cl.Incus != nil {
		c.fs.add(Error, path, "%s is also an incus cluster: a capture's target must name one", id)
	}
	for _, cid := range sortedKeys(c.m.Clusters) {
		for _, mem := range c.m.Clusters[cid].Members {
			if mem == id {
				c.fs.add(Error, path, "%s is a member of cluster %s: a host in a cluster is read as the cluster, not standalone", id, cid)
				break
			}
		}
	}
	names := map[string]string{}
	for _, gid := range sortedKeys(c.m.Guests) {
		g := c.m.Guests[gid]
		if g.In != id {
			continue
		}
		gp := "guests." + gid
		switch g.Expect.State {
		case "", "running", "stopped", "any":
		default:
			c.fs.add(Error, gp+".expect", "%q: a guest of a checked incus host is running, stopped or any", g.Expect.State)
		}
		if g.Prefer != "" {
			c.fs.add(Error, gp+".prefer", "%s is a standalone host: there is no member to prefer", id)
		}
		n := g.Match[HostGuestLabel]
		if !ValidIncusName(n) {
			c.fs.add(Error, gp+".match", "%s: needs an instance name (letters, digits, dots, dashes, underscores), not %q", HostGuestLabel, n)
		} else if other, dup := names[n]; dup {
			c.fs.add(Error, gp+".match", "instance %q is also guest %s's", n, other)
		}
		names[n] = gid
	}
}

// GuestIncus is the instance settings a guest of a checked incus cluster or a standalone Incus
// host is held to (internal/gap/incus.go). Both keys are optional and independent; a key left
// out is not checked.
//
//	guests:
//	  web: { kind: container, in: host1, match: { instance: web },
//	         incus: { autostart: "true", memory: 2GiB } }
//
// autostart is "true", "false" or "unset"; memory is what Incus's limits.memory takes (an
// integer with a byte suffix, or a percentage) or "unset". unset says the setting must not be
// set on the instance (profiles included): it is not "false" and not a key left out. An unquoted
// YAML true or false is read as the word. The values are kept as written; Check judges them.
type GuestIncus struct {
	Autostart *string `yaml:"autostart,omitempty"`
	Memory    *string `yaml:"memory,omitempty"`
	// Unknown are the keys the block has that reef does not know; Check refuses them.
	Unknown []string `yaml:"-"`
	// Dup are the keys the block has twice; Check refuses them.
	Dup []string `yaml:"-"`
}

// IncusUnset is the declared value that says a setting must not be set on the instance.
const IncusUnset = "unset"

// UnmarshalYAML reads the block leniently (a value of any shape is kept as written, "" for one
// that is not a word) so that the design check, not the loader, gives the messages.
func (g *GuestIncus) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: incus is a map ({ autostart, memory })", n.Line)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i].Value, n.Content[i+1]
		w := ""
		if v.Kind == yaml.ScalarNode && v.Tag != "!!null" {
			w = v.Value
		}
		for _, seen := range n.Content[:i] {
			if seen.Value == k && seen.Kind == yaml.ScalarNode {
				g.Dup = append(g.Dup, k)
				break
			}
		}
		switch k {
		case "autostart":
			g.Autostart = &w
		case "memory":
			g.Memory = &w
		default:
			g.Unknown = append(g.Unknown, k)
		}
	}
	return nil
}

var incusSizeUnits = map[string]uint64{
	"": 1, "B": 1,
	"kB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12, "PB": 1e15, "EB": 1e18,
	"KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40, "PiB": 1 << 50, "EiB": 1 << 60,
}

// ParseIncusMemory reads a limits.memory value: an integer with an Incus byte suffix (or none),
// as a byte count (percent false), or an integer percentage (percent true, n is the number). A
// value that does not fit 64 bits is an error, as is anything else.
func ParseIncusMemory(s string) (n uint64, percent bool, err error) {
	if num, ok := strings.CutSuffix(s, "%"); ok {
		v, ok := digits(num)
		if !ok {
			return 0, false, fmt.Errorf("%q is not a percentage", s)
		}
		return v, true, nil
	}
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	v, ok := digits(s[:i])
	mult, known := incusSizeUnits[s[i:]]
	if !ok || !known || v > math.MaxUint64/mult {
		return 0, false, fmt.Errorf("%q is not an Incus size", s)
	}
	return v * mult, false, nil
}

func digits(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(s, 10, 64)
	return v, err == nil
}

// hwaddrs checks each device's hardware addresses: well formed, a unicast address (not multicast,
// broadcast or all zero), a source that says where it was read, and no address on two devices.
func (c *checker) hwaddrs() {
	owner := map[string]string{}
	for _, id := range sortedKeys(c.m.Devices) {
		for i, h := range c.m.Devices[id].HWAddr {
			path := fmt.Sprintf("devices.%s.hwaddr[%d]", id, i)
			mac, ok := NormMAC(h.MAC)
			switch {
			case !ok:
				c.fs.add(Error, path+".mac", "%q is not a hardware address (six hex pairs, colons or dashes)", h.MAC)
				continue
			case mac == "00:00:00:00:00:00":
				c.fs.add(Error, path+".mac", "%q is the all-zero address", h.MAC)
				continue
			case mac[1] == '1' || mac[1] == '3' || mac[1] == '5' || mac[1] == '7' || mac[1] == '9' || mac[1] == 'b' || mac[1] == 'd' || mac[1] == 'f':
				c.fs.add(Error, path+".mac", "%q is a multicast or broadcast address, not a device's", h.MAC)
				continue
			}
			if strings.TrimSpace(h.Source) == "" {
				c.fs.add(Error, path+".source", "required: where the address was read (not the switch port it is meant to prove)")
			}
			if prev, taken := owner[mac]; taken && prev != id {
				c.fs.add(Error, path+".mac", "%s is also the address of %s", mac, prev)
			}
			if _, taken := owner[mac]; !taken {
				owner[mac] = id
			}
		}
	}
}
