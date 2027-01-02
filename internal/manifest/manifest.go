// Package manifest loads and checks a reef site design (site.yaml): what is supposed
// to exist at one site, and where. Loading is strict: an unknown key is an error, because
// a misspelt key that silently became documentation would be exactly the kind of absence
// reef exists to refuse.
//
// The format line is `argonaut: 1` or `reef: 1` (format.go); what only `reef: 1` has is in site.go. The
// format has more blocks than a gap check reads
// (Prometheus, sources, process screens, ...): they load strictly and none is required. No
// file or network is read except through an io/fs.FS the caller passes. Chassis profiles are
// accepted as names but not checked in v0 (no profiles are passed). reef's own keys are in
// reef.go.
package manifest

import (
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/reef/internal/yamlfile"
)

// Version is the version of either format that this package reads.
const Version = 1

// Meta is what every entry may carry: a note, where a fact came from, and
// what was assumed. An `unverified` entry renders translucent and never
// healthy.
type Meta struct {
	Note       string `yaml:"note,omitempty"`
	Evidence   string `yaml:"evidence,omitempty"`
	Unverified string `yaml:"unverified,omitempty"`
}

// Manifest is one site.
type Manifest struct {
	// Exactly one of the two format lines is there.
	Argonaut int                `yaml:"argonaut"`
	Reef     int                `yaml:"reef"`
	Site     Site               `yaml:"site"`
	Sources  map[string]Source  `yaml:"sources"`
	Vantages map[string]Vantage `yaml:"vantages,omitempty"`
	Places   map[string]Place   `yaml:"places"`
	Devices  map[string]Device  `yaml:"devices"`
	Links    []Link             `yaml:"links,omitempty"`
	// Vlans names the VLANs the site plans for, by id. Optional: a link
	// declares what it carries on its own; the catalogue gives each VLAN
	// its name and note for the VLAN view, and once it exists every VLAN a
	// link or ring names must be in it (absence is not a value).
	Vlans        map[int]Vlan       `yaml:"vlans,omitempty"`
	Rings        map[string]Ring    `yaml:"rings,omitempty"`
	Clusters     map[string]Cluster `yaml:"clusters,omitempty"`
	Guests       map[string]Guest   `yaml:"guests,omitempty"`
	Services     map[string]Service `yaml:"services,omitempty"`
	Expectations []Expectation      `yaml:"expectations,omitempty"`
	// Bindings is the site's escape hatch over a viewer's shipped bindings.
	// Shape is the bindings package's; loose here.
	Bindings map[string]any `yaml:"bindings,omitempty"`
	// Process is the site's process vocabulary: its PLC data types as
	// kinds a viewer draws (process.go).
	Process *Process `yaml:"process,omitempty"`

	// Only in `reef: 1` (site.go).
	Networks  map[string]Network   `yaml:"networks,omitempty"`
	Instances map[string]Instance  `yaml:"instances,omitempty"`
	Units     map[string]Unit      `yaml:"units,omitempty"`
	Equipment map[string]PlantItem `yaml:"equipment,omitempty"`
	Flows     []Flow               `yaml:"flows,omitempty"`
	Tweaks    []Tweak              `yaml:"tweaks,omitempty"`

	doc   *yaml.Node // the file, for what the structs can't tell (nodes.go)
	early Findings   // what Load found; Check lists it
}

type Site struct {
	ID         string `yaml:"id"`
	Name       string `yaml:"name,omitempty"`
	Prometheus struct {
		URL      string `yaml:"url"`
		External string `yaml:"external,omitempty"`
	} `yaml:"prometheus"`
	// Alertmanager, when set, is mirrored: a viewer's own alarms are posted
	// to it, and a shelve is a silence both ways.
	Alertmanager struct {
		URL      string `yaml:"url"`
		External string `yaml:"external,omitempty"`
		// Post sends a viewer's own alarms to Alertmanager as alerts, so the
		// site's routes and receivers carry them. Off until the site says so:
		// it is a notification side effect.
		Post bool `yaml:"post,omitempty"`
	} `yaml:"alertmanager,omitempty"`
	// MaxAge is how old evidence may be before it is stale, per kind (reef.go).
	MaxAge      map[string]string `yaml:"max-age,omitempty"`
	Heartbeat   string            `yaml:"heartbeat,omitempty"`
	GuestLayout string            `yaml:"guest-layout,omitempty"`
	// Auth is sign-in and roles. Absent: no sign-in,
	// and writes are same-origin or token, as before.
	Auth *Auth `yaml:"auth,omitempty"`
	// Root is the device every path is measured from: the hub a wide-area
	// site's traffic converges on. With it, every device has a chain of
	// links back to the root, and a fault on one link explains everything
	// behind it.
	Root string `yaml:"root,omitempty"`
	Meta `yaml:",inline"`
}

// Auth is a site's sign-in. Secrets come from the environment:
// a session key (every replica the same) and, for ldap,
// the bind password.
type Auth struct {
	// Provider is "ldap", "local" (accounts the viewer keeps), or "" for no
	// sign-in (anonymous and the token only).
	Provider string `yaml:"provider,omitempty"`
	// Anonymous is "viewer" (the default: read without signing in) or
	// "none" (sign in to see anything).
	Anonymous string `yaml:"anonymous,omitempty"`
	// Session is how long a sign-in lasts (Go duration; default 12h).
	Session string `yaml:"session,omitempty"`
	// TLSProxy: a proxy in front terminates TLS (X-Forwarded-Proto: https).
	TLSProxy bool       `yaml:"tls-proxy,omitempty"`
	LDAP     *AuthLDAP  `yaml:"ldap,omitempty"`
	Local    *AuthLocal `yaml:"local,omitempty"`
	// Roles maps a role (viewer, operator, admin) to groups: a DN, or a
	// bare group name.
	Roles map[string][]string `yaml:"roles,omitempty"`
}

// AuthLocal is the local provider: the accounts file.
type AuthLocal struct {
	Accounts string `yaml:"accounts"`
}

type AuthLDAP struct {
	URLs []string `yaml:"urls"`
	Base string   `yaml:"base"`
	Bind string   `yaml:"bind"`
	// User is the search filter, {{user}} the typed name; default
	// sAMAccountName or userPrincipalName.
	User string `yaml:"user,omitempty"`
	// CA is a PEM file of roots; empty uses the system store.
	CA string `yaml:"ca,omitempty"`
}

// Source says how this Prometheus labels one exporter: the job, and the
// label that carries identity. Presence is the query a checker and
// the driver use to ask "has this entity been seen", with {{match}} for the
// entity's selector; default `up{job=~"<job>", {{match}}}`.
type Source struct {
	// Type names the shipped binding set (ipmi, smartctl, nut, snmp, erps,
	// host-node, host-facts, incus, windows, node-vm, ceph, blackbox, cnpg,
	// kube); default: the source's own id.
	Type         string `yaml:"type,omitempty"`
	Job          string `yaml:"job,omitempty"`
	Key          string `yaml:"key,omitempty"`
	Vantage      string `yaml:"vantage,omitempty"`
	MetricPrefix string `yaml:"metric-prefix,omitempty"`
	Presence     string `yaml:"presence,omitempty"`
	// Identity is where this source reports the machine's own name (rename.go);
	// shipped for windows, node-vm and host-node, so most sites never set it.
	Identity *SourceIdentity `yaml:"identity,omitempty"`
	// A sparkplug source (Type "sparkplug") consumes a Sparkplug B group as a
	// host application instead of querying Prometheus: Broker, the MQTT
	// Username (the password is never here: it comes from the environment), HostID
	// (its STATE topic; Primary publishes STATE, so edge nodes naming it as
	// primary host defer births to it and buffer while it is away), and
	// Manifest, the committed host manifest `naut sparkplug import` wrote
	// (relative to this file). Key names the match label whose value is the
	// entity's Sparkplug device id.
	Broker   string `yaml:"broker,omitempty"`
	Username string `yaml:"username,omitempty"`
	HostID   string `yaml:"host-id,omitempty"`
	Primary  bool   `yaml:"primary,omitempty"`
	Manifest string `yaml:"manifest,omitempty"`
	// Within lists identity labels this source's series also carry that
	// name a coarser entity: a remote radio's series carry the AP it is on.
	// On this source's entities they never make an alert "more specific".
	Within []string `yaml:"within,omitempty"`
	Meta   `yaml:",inline"`
}

type Vantage struct {
	RunsOn  string            `yaml:"runs-on"`
	Reaches map[string]string `yaml:"reaches,omitempty"`
	Meta    `yaml:",inline"`
}

// Geo is a position on the earth, in decimal degrees.
type Geo struct {
	Lat float64 `yaml:"lat" json:"lat"`
	Lng float64 `yaml:"lng" json:"lng"`
}

type Place struct {
	Kind string    `yaml:"kind"`
	Name string    `yaml:"name,omitempty"`
	In   string    `yaml:"in,omitempty"`
	Pos  []float64 `yaml:"pos,omitempty"`
	// Geo places a site on a map. A site spread over a city has positions
	// that matter; a site in one building does not need them.
	Geo       *Geo   `yaml:"geo,omitempty"`
	Schematic bool   `yaml:"schematic,omitempty"`
	Units     int    `yaml:"units,omitempty"`
	Facing    string `yaml:"facing,omitempty"`
	Meta      `yaml:",inline"`
	Said      `yaml:",inline"`
}

// At places a device in a rack.
type At struct {
	Rack string `yaml:"rack"`
	U    int    `yaml:"u"`
	Face string `yaml:"face,omitempty"`
}

// Part is a population expectation against a profile position.
type Part struct {
	Kind     string   `yaml:"kind,omitempty"`
	Model    string   `yaml:"model,omitempty"`
	Serial   string   `yaml:"serial,omitempty"`
	Role     string   `yaml:"role,omitempty"`
	Device   string   `yaml:"device,omitempty"`
	Count    int      `yaml:"count,omitempty"`
	Locators []string `yaml:"locators,omitempty"`
	Size     string   `yaml:"size,omitempty"`
	Part     string   `yaml:"part,omitempty"`
	Empty    bool     `yaml:"empty,omitempty"`
	Card     string   `yaml:"card,omitempty"`
	Ports    []string `yaml:"ports,omitempty"`
	// Iface is the host OS's name for this port (eno1); Ifaces maps a
	// card's port ids to theirs (nic1-a: ens1f0np0). node_exporter keys
	// on these.
	Iface  string            `yaml:"iface,omitempty"`
	Ifaces map[string]string `yaml:"ifaces,omitempty"`
	Cores  int               `yaml:"cores,omitempty"`
	Meta   `yaml:",inline"`
}

// Radio describes a radio device's part in a radio network.
type Radio struct {
	// Role is ap (serves remotes), remote (associates to an AP) or ptp (one
	// end of a point-to-point link).
	Role string `yaml:"role"`
	// Mac identifies a remote in its AP's tables (the identity label).
	Mac string `yaml:"mac,omitempty"`
	// AP is the AP device a remote is expected on; Alt are APs it may fall
	// back to. Where it actually is comes from the AP tables each poll, so a
	// remote on another AP is displaced, not missing.
	AP  string   `yaml:"ap,omitempty"`
	Alt []string `yaml:"alt,omitempty"`
	// Baseline is the link's reference reading (rssi, snr, measured); History
	// holds older ones (a commissioning survey).
	Baseline map[string]any   `yaml:"baseline,omitempty"`
	History  []map[string]any `yaml:"history,omitempty"`
}

type Device struct {
	Kind    string `yaml:"kind"`
	Model   string `yaml:"model,omitempty"`
	Profile string `yaml:"profile,omitempty"`
	At      *At    `yaml:"at,omitempty"`
	// In places a device at a place without a rack position: a radio on a
	// mast, a PLC in a field cabinet.
	In      string            `yaml:"in,omitempty"`
	Radio   *Radio            `yaml:"radio,omitempty"`
	Tag     string            `yaml:"tag,omitempty"`
	Match   map[string]string `yaml:"match,omitempty"`
	Sources []string          `yaml:"sources,omitempty"`
	Addr    map[string]string `yaml:"addr,omitempty"`
	// HWAddr lists the device's hardware addresses, each with where it was read.
	HWAddr    []HWAddr        `yaml:"hwaddr,omitempty"`
	Serial    Serial          `yaml:"serial,omitempty"`
	Expect    Expect          `yaml:"expect,omitempty"`
	Parts     map[string]Part `yaml:"parts,omitempty"`
	Powers    []string        `yaml:"powers,omitempty"`
	Budget    map[string]any  `yaml:"budget,omitempty"`
	Telemetry string          `yaml:"telemetry,omitempty"`
	Roles     []string        `yaml:"roles,omitempty"`
	// Screen names the process screen (process.screens) this device's
	// points are drawn on.
	Screen string `yaml:"screen,omitempty"`
	// BMC and Switch are reef's expectations of what a check reads (reef.go).
	BMC    *BMC    `yaml:"bmc,omitempty"`
	Switch *Switch `yaml:"switch,omitempty"`
	PLC    *PLC    `yaml:"plc,omitempty"`
	// Incus makes the device a standalone Incus host that is checked (reef.go).
	Incus *IncusHost `yaml:"incus,omitempty"`
	Meta  `yaml:",inline"`
	Said  `yaml:",inline"`
}

// HWAddr is one hardware address of a device. Source says where it was read and is required:
// it must come from somewhere other than the switch port it is meant to prove. Port, when set,
// names the device's own port the address belongs to.
type HWAddr struct {
	MAC    string `yaml:"mac"`
	Port   string `yaml:"port,omitempty"`
	Source string `yaml:"source"`
}

// NormMAC reads a hardware address written with colons or dashes in any case and returns it as
// lower-case colon form. By hand: this package may not import net.
func NormMAC(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if len(s) != 17 {
		return "", false
	}
	sep := s[2]
	if sep != ':' && sep != '-' {
		return "", false
	}
	var b strings.Builder
	for i := 0; i < 17; i++ {
		c := s[i]
		if i%3 == 2 {
			if c != sep {
				return "", false
			}
			b.WriteByte(':')
			continue
		}
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
			b.WriteByte(c)
		case c >= 'A' && c <= 'F':
			b.WriteByte(c + 'a' - 'A')
		default:
			return "", false
		}
	}
	return b.String(), true
}

type Link struct {
	ID   string `yaml:"id,omitempty"`
	A    string `yaml:"a"`
	B    string `yaml:"b"`
	Kind string `yaml:"kind"`
	Lag  string `yaml:"lag,omitempty"`
	Bond string `yaml:"bond,omitempty"`
	// Team names a host-side, switch-independent team (Hyper-V SET, a
	// Linux bond in balance-alb) an `uplink` belongs to: its members may
	// land on different switches, and the switches see plain ports, no
	// LACP. A `lag` is the switch-side aggregate.
	Team      string  `yaml:"team,omitempty"`
	Role      string  `yaml:"role,omitempty"`
	Rate      float64 `yaml:"rate,omitempty"`
	Vlan      int     `yaml:"vlan,omitempty"`
	Vlans     []int   `yaml:"vlans,omitempty"`
	Medium    string  `yaml:"medium,omitempty"`
	InterSite bool    `yaml:"inter-site,omitempty"`
	RPL       bool    `yaml:"rpl,omitempty"`
	// Expect is the link state the plan expects: "down" for a port left
	// open on purpose (a service port for a visitor's laptop); "" is up.
	Expect string `yaml:"expect,omitempty"`
	// Carrier and Circuit identify a leased service (an E-LAN); Via names
	// what carries a tunnel (the proxy that terminates it).
	Carrier string `yaml:"carrier,omitempty"`
	Circuit string `yaml:"circuit,omitempty"`
	Via     string `yaml:"via,omitempty"`
	Meta    `yaml:",inline"`
	Said    `yaml:",inline"`
}

// Vlan is one entry of the site's VLAN catalogue.
type Vlan struct {
	Name string `yaml:"name"`
	Note string `yaml:"note,omitempty"`
}

type Ring struct {
	Kind      string   `yaml:"kind"`
	Members   []string `yaml:"members"`
	Links     []string `yaml:"links"`
	RPL       string   `yaml:"rpl"`
	Owner     string   `yaml:"owner"`
	Neighbour string   `yaml:"neighbour"`
	RapsVlan  int      `yaml:"raps-vlan,omitempty"`
	Sources   []string `yaml:"sources,omitempty"`
	Expect    Expect   `yaml:"expect,omitempty"`
	Tag       string   `yaml:"tag,omitempty"`
	Meta      `yaml:",inline"`
}

// GuestPlacement is the query a hypervisor cluster owns: which host
// reports which guest, and what "running" reads as.
type GuestPlacement struct {
	Metric     string `yaml:"metric"`
	HostLabel  string `yaml:"host-label"`
	GuestLabel string `yaml:"guest-label"`
	Running    string `yaml:"running,omitempty"`
}

type Role struct {
	Metric string `yaml:"metric,omitempty"`
	Holder string `yaml:"holder,omitempty"`
	By     string `yaml:"by,omitempty"`
	Expect int    `yaml:"expect,omitempty"`
}

type Daemon struct {
	Count     int             `yaml:"count,omitempty"`
	Hosts     []string        `yaml:"hosts,omitempty"`
	PerHost   int             `yaml:"per-host,omitempty"`
	Spread    string          `yaml:"spread,omitempty"`
	Roles     map[string]Role `yaml:"roles,omitempty"`
	Placement *struct {
		Metric    string `yaml:"metric"`
		HostLabel string `yaml:"host-label"`
	} `yaml:"placement,omitempty"`
	Backs    string              `yaml:"backs,omitempty"`
	ExpectOn map[string][]string `yaml:"expect-on,omitempty"`
	Crush    map[string]any      `yaml:"crush,omitempty"`
	VIP      string              `yaml:"vip,omitempty"`
}

type Cluster struct {
	Kind              string              `yaml:"kind"`
	Members           []string            `yaml:"members,omitempty"`
	Sources           []string            `yaml:"sources,omitempty"`
	Expect            Expect              `yaml:"expect,omitempty"`
	GuestPlacement    *GuestPlacement     `yaml:"guest-placement,omitempty"`
	GuestReachability string              `yaml:"guest-reachability,omitempty"`
	Daemons           map[string]Daemon   `yaml:"daemons,omitempty"`
	Pools             []string            `yaml:"pools,omitempty"`
	Nodes             map[string][]string `yaml:"nodes,omitempty"`
	API               *struct {
		VIP  string `yaml:"vip"`
		Port int    `yaml:"port,omitempty"`
	} `yaml:"api,omitempty"`
	In        string            `yaml:"in,omitempty"`
	Instances int               `yaml:"instances,omitempty"`
	Match     map[string]string `yaml:"match,omitempty"`
	Roles     map[string]Role   `yaml:"roles,omitempty"`
	VIP       string            `yaml:"vip,omitempty"`
	Tag       string            `yaml:"tag,omitempty"`
	// Addr names the cluster's own addresses (a failover cluster's name
	// object), as a device's addr does.
	Addr map[string]string `yaml:"addr,omitempty"`
	// Witness is a failover cluster's quorum witness: "none", or what it is
	// (disk, a file share, cloud). Declared so "no witness" is a decision,
	// not an omission.
	Witness string `yaml:"witness,omitempty"`
	// Pool and Volumes are a storage cluster's: the drives it pools, and
	// the volumes carved from them with the member that owns each.
	Pool    *Pool             `yaml:"pool,omitempty"`
	Volumes map[string]Volume `yaml:"volumes,omitempty"`
	// Incus and Kube are reef's: what an `incus-inventory/v1` or `kube-inventory/v1` capture of
	// the cluster is held to (reef.go). A cluster without its block is declared only.
	Incus *IncusCluster `yaml:"incus,omitempty"`
	Kube  *KubeCluster  `yaml:"kube,omitempty"`
	Meta  `yaml:",inline"`
}

// Pool is what a storage cluster pools: how many drives, how many on each
// member, and of what media.
type Pool struct {
	Drives  int    `yaml:"drives"`
	PerHost int    `yaml:"per-host,omitempty"`
	Media   string `yaml:"media,omitempty"`
}

// Volume is one volume of a storage cluster: the member that owns it
// (Storage Spaces Direct's CSV owner, for I/O locality) and its size.
type Volume struct {
	Owner string `yaml:"owner,omitempty"`
	Size  string `yaml:"size,omitempty"`
	Tag   string `yaml:"tag,omitempty"`
	Meta  `yaml:",inline"`
}

type Guest struct {
	Kind     string              `yaml:"kind"`
	OS       string              `yaml:"os,omitempty"`
	In       string              `yaml:"in"`
	Tag      string              `yaml:"tag,omitempty"`
	Match    map[string]string   `yaml:"match,omitempty"`
	Sources  []string            `yaml:"sources"`
	Addr     map[string]string   `yaml:"addr,omitempty"`
	Expect   Expect              `yaml:"expect,omitempty"`
	Services map[string][]string `yaml:"services,omitempty"`
	Prefer   string              `yaml:"prefer,omitempty"`
	Role     string              `yaml:"role,omitempty"`
	MemberOf string              `yaml:"member-of,omitempty"`
	// IncusNode is the raw incus key, kept so that a null or empty block is seen (yaml.v3 does
	// not call an unmarshaler for null). Load turns it into Incus.
	IncusNode yaml.Node `yaml:"incus,omitempty"`
	// Incus is what a guest of a checked incus cluster or standalone Incus host is held to beyond
	// its state and type (reef.go). Nil: no incus key, nothing more is checked.
	Incus *GuestIncus `yaml:"-"`
	Meta  `yaml:",inline"`
}

type Service struct {
	Kind   string `yaml:"kind"`
	URL    string `yaml:"url,omitempty"`
	Addr   string `yaml:"addr,omitempty"`
	RunsOn string `yaml:"runs-on"`
	Source string `yaml:"source,omitempty"` // the probing source; default "blackbox"
	Expect Expect `yaml:"expect,omitempty"`
	Tag    string `yaml:"tag,omitempty"`
	Meta   `yaml:",inline"`
}

type Expectation struct {
	Members []string `yaml:"members"`
	Spread  string   `yaml:"spread"`
	Meta    `yaml:",inline"`
}

// Expect is `running` | `stopped` | ... as a scalar, or a map of named
// expectations on a cluster (`{ streaming-replicas: 2 }`).
type Expect struct {
	State  string
	Fields map[string]any
}

func (e *Expect) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		return n.Decode(&e.State)
	case yaml.MappingNode:
		return n.Decode(&e.Fields)
	}
	return fmt.Errorf("line %d: expect is a word or a map", n.Line)
}

func (*Expect) Shape(n *yaml.Node) any {
	if n.Kind != yaml.MappingNode {
		return ""
	}
	return map[string]any{}
}

func (e Expect) IsZero() bool { return e.State == "" && len(e.Fields) == 0 }

// Serial is one string or a map of named serials ({chassis, board}).
type Serial map[string]string

func (s *Serial) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag == "!!null" {
			return nil
		}
		var v string
		if err := n.Decode(&v); err != nil {
			return err
		}
		*s = Serial{"": v}
		return nil
	case yaml.MappingNode:
		m := map[string]string{}
		if err := n.Decode(&m); err != nil {
			return err
		}
		*s = m
		return nil
	}
	return fmt.Errorf("line %d: serial is a string or a map", n.Line)
}

func (*Serial) Shape(n *yaml.Node) any {
	if n.Kind != yaml.MappingNode {
		return ""
	}
	return map[string]string{}
}

// Load reads and strictly decodes a manifest.
func Load(r io.Reader) (*Manifest, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	// The design may be an agent's: bounded before it is decoded (yamlfile).
	if err := CheckYAML(b); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	dec, err := yamlfile.Decoder(b)
	if err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	dec.KnownFields(true)
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if m.doc, err = docOf(b); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if err := m.checkFormat(); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	// After the format line, which says how strict to be.
	if err := yamlfile.Exact(b, &m, m.Format() == FormatReef); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	for _, id := range sortedKeys(m.Guests) { // sorted: the first bad one is named
		g := m.Guests[id]
		n := g.IncusNode
		switch {
		case n.Kind == 0:
			continue
		case n.Kind == yaml.ScalarNode && n.Tag == "!!null":
			g.Incus = &GuestIncus{}
		default:
			g.Incus = &GuestIncus{}
			if err := g.Incus.UnmarshalYAML(&n); err != nil {
				return nil, fmt.Errorf("manifest: guests.%s.incus: %w", id, err)
			}
		}
		m.Guests[id] = g
	}
	if m.Format() == FormatReef {
		m.resolveAddresses()
	}
	return &m, nil
}

// maxYAML is how large a YAML file of a design may be. Those of a large site are some hundred kilobytes, and
// reading one takes a hundred times its size in memory.
const maxYAML = 4 << 20

// CheckYAML says whether a YAML file of a design can be read: it isn't too large, is one document, and is
// within the bounds of yamlfile.
func CheckYAML(b []byte) error {
	if len(b) > maxYAML {
		return fmt.Errorf("larger than %d MiB", maxYAML>>20)
	}
	return yamlfile.Single(b)
}

var nonIdent = regexp.MustCompile(`[^A-Za-z0-9_]`)

// TagPrefix is the tag-tree prefix of an entity: `tag:` if given, else the
// id upper-cased with every non-identifier character as `_` (a-sw1 →
// A_SW1), because ST identifiers cannot carry hyphens.
func TagPrefix(id, tag string) string {
	if tag != "" {
		return tag
	}
	return nonIdent.ReplaceAllString(strings.ToUpper(id), "_")
}

// Entity is the common view every section's entries share, for checks and
// for the driver: who it is, how to find it, which sources carry it.
type Entity struct {
	Section string // devices | rings | clusters | guests | services, and in `reef: 1` networks | instances | units | equipment
	ID      string
	Kind    string
	Tag     string
	Match   map[string]string
	Sources []string
	Meta    Meta
}

// Entities lists every entity in a stable order.
func (m *Manifest) Entities() []Entity {
	var out []Entity
	for _, id := range sortedKeys(m.Devices) {
		d := m.Devices[id]
		out = append(out, Entity{"devices", id, d.Kind, TagPrefix(id, d.Tag), d.Match, d.Sources, d.Meta})
	}
	for _, id := range sortedKeys(m.Rings) {
		r := m.Rings[id]
		out = append(out, Entity{"rings", id, r.Kind, TagPrefix(id, r.Tag), nil, r.Sources, r.Meta})
	}
	for _, id := range sortedKeys(m.Clusters) {
		c := m.Clusters[id]
		out = append(out, Entity{"clusters", id, c.Kind, TagPrefix(id, c.Tag), c.Match, c.Sources, c.Meta})
	}
	for _, id := range sortedKeys(m.Guests) {
		g := m.Guests[id]
		out = append(out, Entity{"guests", id, g.Kind, TagPrefix(id, g.Tag), g.Match, g.Sources, g.Meta})
	}
	for _, id := range sortedKeys(m.Services) {
		s := m.Services[id]
		src := s.Source
		if src == "" {
			src = "blackbox"
		}
		target := s.URL
		if target == "" {
			target = s.Addr
		}
		out = append(out, Entity{"services", id, s.Kind, TagPrefix(id, s.Tag), map[string]string{"instance": target}, []string{src}, s.Meta})
	}
	for _, id := range sortedKeys(m.Networks) {
		out = append(out, Entity{Section: "networks", ID: id, Tag: TagPrefix(id, ""), Meta: m.Networks[id].Meta})
	}
	for _, id := range sortedKeys(m.Instances) {
		out = append(out, Entity{Section: "instances", ID: id, Tag: TagPrefix(id, ""), Meta: m.Instances[id].Meta})
	}
	for _, id := range sortedKeys(m.Units) {
		out = append(out, Entity{Section: "units", ID: id, Kind: m.Units[id].Role, Tag: TagPrefix(id, ""), Meta: m.Units[id].Meta})
	}
	for _, id := range sortedKeys(m.Equipment) {
		out = append(out, Entity{Section: "equipment", ID: id, Kind: m.Equipment[id].Type, Tag: TagPrefix(id, ""), Meta: m.Equipment[id].Meta})
	}
	return out
}

// Selector renders a match as PromQL label matchers: `node="node1"`.
func Selector(match map[string]string) string {
	parts := make([]string, 0, len(match))
	for _, k := range sortedKeys(match) {
		parts = append(parts, fmt.Sprintf("%s=%q", k, match[k]))
	}
	return strings.Join(parts, ", ")
}

// SelectorFor renders the part of an entity's match that one source can
// see: its own identity label when it has one (kube knows `node`, not `vm`),
// the whole match otherwise.
func (m *Manifest) SelectorFor(src string, match map[string]string) string {
	s, ok := m.Sources[src]
	if ok && s.Key != "" {
		if v, has := match[s.Key]; has {
			return Selector(map[string]string{s.Key: v})
		}
	}
	return Selector(match)
}

// PresenceQuery is the query that says whether an entity has been seen by
// one source: the source's own `presence`, else `up` for its job, else the
// metric prefix. "" when the source gives no way to ask.
func (m *Manifest) PresenceQuery(src string, match map[string]string) string {
	s, ok := m.Sources[src]
	if !ok {
		return ""
	}
	sel := m.SelectorFor(src, match)
	switch {
	case s.Presence != "":
		return strings.ReplaceAll(s.Presence, "{{match}}", sel)
	case s.Job != "":
		return fmt.Sprintf(`up{job=~%q, %s}`, s.Job, sel)
	case s.MetricPrefix != "":
		return fmt.Sprintf(`{__name__=~%q, %s}`, s.MetricPrefix+"_.*", sel)
	}
	return ""
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// SourceIdentity is where a source reports the machine's own name (a computer name, a
// nodename). Part of the format; reef v0 does not use it.
type SourceIdentity struct {
	Metric string `yaml:"metric"`
	Label  string `yaml:"label"`
}
