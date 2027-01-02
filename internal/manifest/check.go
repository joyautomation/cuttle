package manifest

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Level of a finding.
type Level string

const (
	Error   Level = "error"
	Warning Level = "warning"
	Info    Level = "info"
)

// Finding is one thing the checker has to say, with the path it is about.
type Finding struct {
	Level Level
	Path  string
	Msg   string
}

func (f Finding) String() string { return fmt.Sprintf("%-7s %s: %s", f.Level, f.Path, f.Msg) }

// Findings is a list with the counts a CLI wants.
type Findings []Finding

func (fs Findings) Errors() int {
	n := 0
	for _, f := range fs {
		if f.Level == Error {
			n++
		}
	}
	return n
}

func (fs *Findings) add(l Level, path, format string, args ...any) {
	*fs = append(*fs, Finding{l, path, fmt.Sprintf(format, args...)})
}

var (
	deviceKinds  = set("server", "switch", "ups", "radio", "plc", "host")
	linkKinds    = set("lag", "uplink", "mesh", "mgmt", "bmc", "ring", "site-uplink", "oob-mgmt", "power", "rf", "ptp", "wire", "elan", "tunnel")
	clusterKinds = set("incus-cluster", "ceph-cluster", "kubernetes", "cnpg-cluster",
		"failover-cluster", "storage-spaces-direct", "active-directory")
	// wideKinds are the links of a wide-area site: their ends may name a
	// device without a port (a radio's antenna is not a port in any profile).
	wideKinds    = set("rf", "ptp", "wire", "elan", "tunnel")
	radioRoles   = set("ap", "remote", "ptp")
	pseudoEnds   = set("plant", "oob", "site")
	expectStates = set("", "running", "stopped", "standby", "any", "idle", "up", "blocked")
)

func set(xs ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// Check runs the offline design rules. profiles may be nil (reef v0 passes nil), in
// which case link-end port names are not checked against a chassis.
func Check(m *Manifest, profiles map[string]*Profile) Findings {
	var fs Findings
	c := &checker{m: m, profiles: profiles, fs: &fs}
	c.site()
	c.sources()
	c.places()
	c.devices()
	c.auth()
	c.links()
	c.aggregates()
	c.radios()
	c.paths()
	c.vlans()
	c.rings()
	c.clusters()
	c.guests()
	c.services()
	c.expectations()
	c.unverified()
	c.process()
	c.screens()
	c.reef()
	if m.Format() == FormatReef {
		c.reefFormat()
	}
	sort.SliceStable(fs, func(i, j int) bool { return rank(fs[i].Level) < rank(fs[j].Level) })
	return fs
}

func rank(l Level) int {
	switch l {
	case Error:
		return 0
	case Warning:
		return 1
	}
	return 2
}

type checker struct {
	m          *Manifest
	profiles   map[string]*Profile
	fs         *Findings
	portUsed   map[string]string // "dev/portid" → link description
	unprofiled map[string]bool   // devices already reported as having no profile
}

func (c *checker) site() {
	if c.m.Site.ID == "" {
		c.fs.add(Error, "site.id", "required")
	}
	if l := c.m.Site.GuestLayout; l != "" && l != "above-host" {
		c.fs.add(Error, "site.guest-layout", "%q: only above-host exists", l)
	}
}

func (c *checker) sources() {
	for _, id := range sortedKeys(c.m.Sources) {
		s := c.m.Sources[id]
		if s.Type == "sparkplug" {
			// A Sparkplug group, not a Prometheus job: the broker, the
			// committed host manifest, and the label naming the device.
			if s.Broker == "" || s.Manifest == "" {
				c.fs.add(Error, "sources."+id, "a sparkplug source needs broker: and manifest: (the file `naut sparkplug import` writes)")
			}
			if s.Key == "" {
				c.fs.add(Error, "sources."+id, "a sparkplug source needs key: (the match label carrying the Sparkplug device id)")
			}
			continue
		}
	}
}

func (c *checker) places() {
	for _, id := range sortedKeys(c.m.Places) {
		p := c.m.Places[id]
		path := "places." + id
		switch p.Kind {
		case "site":
			if p.In != "" {
				c.fs.add(Error, path, "a site is not inside anything")
			}
		case "rack":
			if p.In == "" {
				c.fs.add(Error, path, "a rack needs `in:` (a site)")
			} else if q, ok := c.m.Places[p.In]; !ok || q.Kind != "site" {
				c.fs.add(Error, path, "`in: %s` is not a declared site", p.In)
			}
			if p.Units <= 0 {
				c.fs.add(Error, path, "a rack needs `units`")
			}
		default:
			c.fs.add(Error, path, "kind %q: site or rack", p.Kind)
		}
		if len(p.Pos) != 0 && len(p.Pos) != 3 {
			c.fs.add(Error, path+".pos", "[x, y, z] in metres")
		}
		if p.Geo != nil {
			if p.Geo.Lat < -90 || p.Geo.Lat > 90 || p.Geo.Lng < -180 || p.Geo.Lng > 180 || (p.Geo.Lat == 0 && p.Geo.Lng == 0) {
				c.fs.add(Error, path+".geo", "lat %g, lng %g is not a position", p.Geo.Lat, p.Geo.Lng)
			}
		}
	}
}

func (c *checker) devices() {
	slots := map[string]string{} // rack/u → device
	for _, id := range sortedKeys(c.m.Devices) {
		d := c.m.Devices[id]
		path := "devices." + id
		if !deviceKinds[d.Kind] {
			c.fs.add(Error, path, "kind %q: server, switch, ups, radio, plc or host", d.Kind)
		}
		if d.Profile != "" && c.profiles != nil {
			if _, ok := c.profiles[d.Profile]; !ok {
				c.fs.add(Error, path+".profile", "%q is not in the profiles directory", d.Profile)
			}
		}
		if d.At != nil {
			r, ok := c.m.Places[d.At.Rack]
			if !ok || r.Kind != "rack" {
				c.fs.add(Error, path+".at.rack", "%q is not a declared rack", d.At.Rack)
			} else {
				if d.At.U < 1 || d.At.U > r.Units {
					c.fs.add(Error, path+".at.u", "%d is outside %s (1..%d)", d.At.U, d.At.Rack, r.Units)
				}
				key := fmt.Sprintf("%s/%d", d.At.Rack, d.At.U)
				if other, taken := slots[key]; taken {
					c.fs.add(Error, path+".at.u", "%s U%d is also %s", d.At.Rack, d.At.U, other)
				}
				slots[key] = id
			}
			if d.At.Face != "" && d.At.Face != "front" && d.At.Face != "rear" {
				c.fs.add(Error, path+".at.face", "%q: front or rear", d.At.Face)
			}
		} else if d.In != "" {
			if _, ok := c.m.Places[d.In]; !ok {
				c.fs.add(Error, path+".in", "%q is not a declared place", d.In)
			}
		} else if d.Kind != "ups" {
			c.fs.add(Warning, path, "no `at:` or `in:`: has no place")
		}
		if d.At != nil && d.In != "" {
			c.fs.add(Error, path, "both `at:` (a rack position) and `in:` (a place); say one")
		}
		if (d.Kind == "radio") != (d.Radio != nil) {
			c.fs.add(Error, path, "a radio device needs a `radio:` block, and only a radio has one")
		}
		c.matchAndSources(path, d.Match, d.Sources, d.Telemetry == "none")
		if !expectStates[d.Expect.State] {
			c.fs.add(Error, path+".expect", "%q is not an expectation", d.Expect.State)
		}
		for _, p := range d.Powers {
			if _, ok := c.m.Devices[p]; !ok {
				c.fs.add(Error, path+".powers", "%q is not a device", p)
			}
		}
		if d.Profile != "" && c.profiles != nil {
			if prof := c.profiles[d.Profile]; prof != nil {
				for _, part := range sortedKeys(d.Parts) {
					if _, ok := prof.Port(part); !ok && !isGroup(part) {
						c.fs.add(Error, path+".parts."+part, "%s has no position %q", d.Profile, part)
					}
				}
			}
		}
	}
}

// isGroup: `dimm: {count: 4}`, `psu: {count: 2}`, `fan: {count: 6}` count a
// kind rather than name a position.
func isGroup(part string) bool { return set("dimm", "psu", "fan", "cpu")[part] }

func (c *checker) matchAndSources(path string, match map[string]string, sources []string, unwatched bool) {
	if unwatched {
		if len(sources) > 0 {
			c.fs.add(Error, path, "telemetry: none, yet sources are listed")
		}
		return
	}
	for _, s := range sources {
		if _, ok := c.m.Sources[s]; !ok {
			c.fs.add(Error, path+".sources", "%q is not a declared source", s)
		}
	}
}

type end struct {
	dev, port string
	pseudo    bool
}

func parseEnd(s string) end {
	if pseudoEnds[s] {
		return end{dev: s, pseudo: true}
	}
	i := strings.Index(s, "/")
	if i < 0 {
		return end{dev: s}
	}
	return end{dev: s[:i], port: s[i+1:]}
}

func (c *checker) links() {
	c.portUsed = map[string]string{}
	c.unprofiled = map[string]bool{}
	ids := map[string]bool{}
	for i, l := range c.m.Links {
		path := fmt.Sprintf("links[%d]", i)
		if l.ID != "" {
			path = "links." + l.ID
			if ids[l.ID] {
				c.fs.add(Error, path, "id used twice")
			}
			ids[l.ID] = true
		}
		if !linkKinds[l.Kind] {
			c.fs.add(Error, path+".kind", "%q is not a link kind", l.Kind)
		}
		if l.RPL && l.Kind != "ring" {
			c.fs.add(Error, path, "rpl on a %s link; only a ring link can be the RPL", l.Kind)
		}
		if l.Team != "" && l.Kind != "uplink" {
			c.fs.add(Error, path+".team", "a team is host-side and switch-independent: only an uplink is in one (a switch-side aggregate is a lag)")
		}
		if l.Kind == "mesh" || l.Kind == "uplink" {
			c.endKinds(path, l)
		}
		switch l.Expect {
		case "", "up":
		case "down":
			if l.RPL || l.Kind == "ring" {
				c.fs.add(Error, path+".expect", "a ring link is never declared down; an RPL is blocked, not down")
			}
		default:
			c.fs.add(Error, path+".expect", "%q: a link expects up or down", l.Expect)
		}
		if l.Vlan != 0 {
			c.vlanKnown(path+".vlan", l.Vlan)
		}
		for _, v := range l.Vlans {
			c.vlanKnown(path+".vlans", v)
			if v == l.Vlan {
				c.fs.add(Error, path, "VLAN %d both native and tagged", v)
			}
		}
		a, b := parseEnd(l.A), parseEnd(l.B)
		if a.pseudo && b.pseudo {
			c.fs.add(Error, path, "both ends outside the model")
		}
		if l.A == l.B {
			c.fs.add(Error, path, "a link from a port to itself")
		}
		for _, e := range []struct {
			which string
			e     end
		}{{"a", a}, {"b", b}} {
			if e.e.pseudo {
				continue
			}
			d, ok := c.m.Devices[e.e.dev]
			if !ok {
				c.fs.add(Error, path+"."+e.which, "%q is not a device", e.e.dev)
				continue
			}
			if e.e.port == "" {
				if !wideKinds[l.Kind] && !(l.Unverified != "" && d.Switch != nil && len(d.Switch.Ports) > 0) {
					c.fs.add(Error, path+"."+e.which, "%q names no port (device/port)", l.A)
				}
				continue
			}
			if d.Profile == "" || c.profiles == nil {
				continue // v0 passes no chassis profiles: port names are not checked against one
			}
			prof := c.profiles[d.Profile]
			if prof == nil {
				continue // reported on the device
			}
			part, ok := prof.Port(e.e.port)
			if !ok {
				c.fs.add(Error, path+"."+e.which, "%s (%s) has no port %q", e.e.dev, d.Profile, e.e.port)
				continue
			}
			if part.Kind != "port" {
				c.fs.add(Error, path+"."+e.which, "%s/%s is a %s, not a port", e.e.dev, e.e.port, part.Kind)
			}
			key := e.e.dev + "/" + part.ID
			if prev, taken := c.portUsed[key]; taken {
				c.fs.add(Error, path+"."+e.which, "%s is already cabled (%s)", key, prev)
			}
			c.portUsed[key] = l.A + " ↔ " + l.B
		}
	}
}

// endKinds: a mesh link joins two servers with no switch between (a
// storage mesh of DACs); an uplink joins a server to a switch.
func (c *checker) endKinds(path string, l Link) {
	kind := func(s string) string {
		e := parseEnd(s)
		if e.pseudo {
			return e.dev
		}
		return c.m.Devices[e.dev].Kind
	}
	a, b := kind(l.A), kind(l.B)
	switch l.Kind {
	case "mesh":
		if a != "server" || b != "server" {
			c.fs.add(Error, path, "a mesh link joins two servers, no switch between; this one joins a %s and a %s", a, b)
		}
	case "uplink":
		if !(a == "server" && b == "switch" || a == "switch" && b == "server") {
			c.fs.add(Error, path, "an uplink joins a server to a switch; this one joins a %s and a %s", a, b)
		}
	}
}

// aggregates: a team needs two members to be one; a lag whose members land
// on different switches is a team unless the switches are stacked.
func (c *checker) aggregates() {
	// keyed "<host device>.<team or lag name>"
	teams, lags := map[string][]string{}, map[string]map[string]bool{}
	for _, l := range c.m.Links {
		a, b := parseEnd(l.A), parseEnd(l.B)
		host, far := a, b
		if d, ok := c.m.Devices[a.dev]; ok && d.Kind == "switch" {
			host, far = b, a
		}
		if l.Team != "" {
			k := host.dev + ".team." + l.Team
			teams[k] = append(teams[k], far.dev)
		}
		if l.Lag != "" && l.Kind == "lag" {
			k := host.dev + ".lag." + l.Lag
			if lags[k] == nil {
				lags[k] = map[string]bool{}
			}
			lags[k][far.dev] = true
		}
	}
	for _, k := range sortedKeys(teams) {
		if len(teams[k]) < 2 {
			c.fs.add(Warning, "devices."+k, "a team of one uplink: no second path")
		}
	}
	for _, k := range sortedKeys(lags) {
		if n := len(lags[k]); n > 1 {
			c.fs.add(Warning, "devices."+k, "a lag across %d switches is one LACP aggregate only if they are stacked; a switch-independent team is `kind: uplink, team:`", n)
		}
	}
}

// vlanKnown: with a catalogue, a VLAN a link or ring names must be in it.
func (c *checker) vlanKnown(path string, id int) {
	if id <= 0 || id > 4094 {
		c.fs.add(Error, path, "VLAN %d is not a VLAN id (1-4094)", id)
		return
	}
	if len(c.m.Vlans) == 0 {
		return
	}
	if _, ok := c.m.Vlans[id]; !ok {
		c.fs.add(Error, path, "VLAN %d is not in the vlans catalogue", id)
	}
}

// vlans: the catalogue itself. A VLAN nothing carries is told, not failed:
// a reserved id (a second ring instance) is a plan, not a mistake.
func (c *checker) vlans() {
	carried := map[int]bool{}
	for _, l := range c.m.Links {
		carried[l.Vlan] = true
		for _, v := range l.Vlans {
			carried[v] = true
		}
	}
	for _, r := range c.m.Rings {
		carried[r.RapsVlan] = true
	}
	ids := make([]int, 0, len(c.m.Vlans))
	for id := range c.m.Vlans {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	for _, id := range ids {
		path := fmt.Sprintf("vlans.%d", id)
		if id <= 0 || id > 4094 {
			c.fs.add(Error, path, "not a VLAN id (1-4094)")
		}
		if c.m.Vlans[id].Name == "" {
			c.fs.add(Error, path, "a VLAN in the catalogue has a name")
		}
		if !carried[id] {
			c.fs.add(Info, path, "no link or ring carries VLAN %d", id)
		}
	}
}

func (c *checker) rings() {
	linkByID := map[string]Link{}
	for _, l := range c.m.Links {
		if l.ID != "" {
			linkByID[l.ID] = l
		}
	}
	for _, id := range sortedKeys(c.m.Rings) {
		r := c.m.Rings[id]
		path := "rings." + id
		if r.RapsVlan != 0 {
			c.vlanKnown(path+".raps-vlan", r.RapsVlan)
		}
		if r.Kind != "erps-ring" {
			c.fs.add(Error, path, "kind %q: erps-ring is the only ring", r.Kind)
		}
		members := set(r.Members...)
		for _, m := range r.Members {
			if d, ok := c.m.Devices[m]; !ok || d.Kind != "switch" {
				c.fs.add(Error, path+".members", "%q is not a switch", m)
			}
		}
		for _, lid := range r.Links {
			l, ok := linkByID[lid]
			if !ok {
				c.fs.add(Error, path+".links", "%q is not a link id", lid)
				continue
			}
			if l.Kind != "ring" {
				c.fs.add(Error, path+".links", "%s is a %s link, not ring", lid, l.Kind)
			}
			for _, e := range []end{parseEnd(l.A), parseEnd(l.B)} {
				if !members[e.dev] {
					c.fs.add(Error, path+".links", "%s touches %s, which is not a member", lid, e.dev)
				}
			}
			if l.RPL != (lid == r.RPL) {
				c.fs.add(Error, path+".rpl", "%s: the link's rpl flag and the ring's `rpl:` disagree", lid)
			}
		}
		if rpl, ok := linkByID[r.RPL]; !ok {
			c.fs.add(Error, path+".rpl", "%q is not a link id", r.RPL)
		} else {
			ends := set(parseEnd(rpl.A).dev, parseEnd(rpl.B).dev)
			if !ends[r.Owner] || !ends[r.Neighbour] || r.Owner == r.Neighbour {
				c.fs.add(Error, path, "owner %s and neighbour %s must be the two ends of the RPL (%s)", r.Owner, r.Neighbour, r.RPL)
			}
		}
		if len(r.Links) != len(r.Members) && len(r.Members) > 0 {
			c.fs.add(Error, path, "%d members but %d links: a ring has as many links as members", len(r.Members), len(r.Links))
		}
		c.matchAndSources(path, nil, nil, true)
		for _, s := range r.Sources {
			if _, ok := c.m.Sources[s]; !ok {
				c.fs.add(Error, path+".sources", "%q is not a declared source", s)
			}
		}
		if r.Expect.State != "" && r.Expect.State != "idle" {
			c.fs.add(Error, path+".expect", "a ring expects idle")
		}
	}
}

// clusterStorage: a storage cluster's pool and volumes, and a failover
// cluster's witness.
func (c *checker) clusterStorage(id, path string, cl Cluster, members map[string]bool) {
	if p := cl.Pool; p != nil {
		if p.Drives <= 0 {
			c.fs.add(Error, path+".pool.drives", "a pool declares how many drives it has")
		}
		if p.PerHost > 0 && len(cl.Members) > 0 && p.PerHost*len(cl.Members) != p.Drives {
			c.fs.add(Error, path+".pool", "per-host %d × %d members ≠ %d drives", p.PerHost, len(cl.Members), p.Drives)
		}
	}
	for _, v := range sortedKeys(cl.Volumes) {
		if o := cl.Volumes[v].Owner; o != "" && !members[o] {
			c.fs.add(Error, path+".volumes."+v+".owner", "%q is not a member of %s", o, id)
		}
	}
	if (cl.Pool != nil || len(cl.Volumes) > 0) && cl.Kind != "storage-spaces-direct" && cl.Kind != "ceph-cluster" {
		c.fs.add(Error, path, "a %s has no pool or volumes; only a storage cluster does", cl.Kind)
	}
	if cl.Kind == "storage-spaces-direct" {
		if in, ok := c.m.Clusters[cl.In]; !ok || in.Kind != "failover-cluster" {
			c.fs.add(Error, path+".in", "Storage Spaces Direct runs in a failover-cluster")
		}
	}
	if cl.Witness != "" && cl.Kind != "failover-cluster" {
		c.fs.add(Error, path+".witness", "only a failover-cluster has a quorum witness")
	}
	if cl.Kind == "failover-cluster" {
		switch {
		case cl.Witness == "":
			c.fs.add(Warning, path+".witness", "undeclared: say `none` or what it is, so no witness reads as a decision")
		case cl.Witness == "none" && len(cl.Members)%2 == 0:
			c.fs.add(Warning, path+".witness", "%d members and no witness: half of them down loses quorum", len(cl.Members))
		}
	}
}

func (c *checker) clusters() {
	for _, id := range sortedKeys(c.m.Clusters) {
		cl := c.m.Clusters[id]
		path := "clusters." + id
		members := set(cl.Members...)
		if !clusterKinds[cl.Kind] {
			c.fs.add(Error, path+".kind", "%q is not a cluster kind", cl.Kind)
		}
		c.clusterStorage(id, path, cl, members)
		for _, m := range cl.Members {
			if _, ok := c.m.Devices[m]; !ok {
				if _, ok := c.m.Guests[m]; !ok {
					c.fs.add(Error, path+".members", "%q is neither a device nor a guest", m)
				}
			}
		}
		for _, s := range cl.Sources {
			if _, ok := c.m.Sources[s]; !ok {
				c.fs.add(Error, path+".sources", "%q is not a declared source", s)
			}
		}
		if gp := cl.GuestPlacement; gp != nil {
			if gp.Metric == "" || gp.HostLabel == "" || gp.GuestLabel == "" {
				c.fs.add(Error, path+".guest-placement", "needs metric, host-label and guest-label")
			}
			if len(cl.Members) == 0 {
				c.fs.add(Error, path, "places guests but lists no members to place them on")
			}
		}
		for _, role := range sortedKeys(cl.Nodes) {
			for _, n := range cl.Nodes[role] {
				if _, ok := c.m.Guests[n]; !ok {
					if _, ok := c.m.Devices[n]; !ok {
						c.fs.add(Error, path+".nodes", "%q is neither a guest nor a device", n)
					}
				}
			}
		}
		if cl.In != "" {
			if _, ok := c.m.Clusters[cl.In]; !ok {
				c.fs.add(Error, path+".in", "%q is not a cluster", cl.In)
			}
		}
		for _, dn := range sortedKeys(cl.Daemons) {
			d := cl.Daemons[dn]
			dpath := path + ".daemons." + dn
			for _, h := range d.Hosts {
				if !members[h] {
					c.fs.add(Error, dpath+".hosts", "%q is not a member of %s", h, id)
				}
			}
			if d.Count > 0 && len(d.Hosts) > 0 && d.Count > len(d.Hosts) {
				c.fs.add(Error, dpath, "count %d cannot fit on %d hosts", d.Count, len(d.Hosts))
			}
			if d.PerHost > 0 && len(cl.Members) > 0 && d.Count > 0 && d.PerHost*len(cl.Members) != d.Count {
				c.fs.add(Error, dpath, "per-host %d × %d members ≠ count %d", d.PerHost, len(cl.Members), d.Count)
			}
			if d.Spread == "sites" {
				c.fs.add(Error, dpath+".spread", "sites: two sites cannot hold a quorum evenly; only `hosts` exists")
			} else if d.Spread != "" && d.Spread != "hosts" {
				c.fs.add(Error, dpath+".spread", "%q: only hosts", d.Spread)
			}
			if d.Spread == "hosts" && d.Count > 0 && len(d.Hosts) > 0 && d.Count > len(d.Hosts) {
				c.fs.add(Error, dpath, "spread across hosts needs at least %d hosts", d.Count)
			}
			total := 0
			for _, h := range sortedKeys(d.ExpectOn) {
				ds := d.ExpectOn[h]
				if !members[h] {
					c.fs.add(Error, dpath+".expect-on", "%q is not a member", h)
				}
				total += len(ds)
			}
			if d.ExpectOn != nil && d.Count > 0 && total != d.Count {
				c.fs.add(Error, dpath+".expect-on", "lists %d daemons, count says %d", total, d.Count)
			}
		}
	}
}

func (c *checker) guests() {
	for _, id := range sortedKeys(c.m.Guests) {
		g := c.m.Guests[id]
		path := "guests." + id
		if IncusType(g.Kind) == "" {
			c.fs.add(Error, path, "kind %q: vm and container are the guest kinds", g.Kind)
		}
		cl, ok := c.m.Clusters[g.In]
		host, isHost := c.m.Devices[g.In]
		switch {
		case !ok && isHost && host.Incus != nil:
			// a guest of a standalone incus host: checked in incusHost
		case !ok:
			c.fs.add(Error, path+".in", "%q is not a cluster (or a device with an incus block)", g.In)
		case cl.GuestPlacement == nil:
			c.fs.add(Error, path+".in", "%s has no guest-placement, so this guest can never be found", g.In)
		default:
			if _, has := g.Match[cl.GuestPlacement.GuestLabel]; !has {
				c.fs.add(Error, path+".match", "%s places guests by %q, which the match does not carry", g.In, cl.GuestPlacement.GuestLabel)
			}
			if g.Prefer != "" && !set(cl.Members...)[g.Prefer] {
				c.fs.add(Error, path+".prefer", "%q is not a member of %s", g.Prefer, g.In)
			}
		}
		if g.Incus != nil {
			checked := (ok && cl.Kind == "incus-cluster" && cl.Incus != nil) || (!ok && isHost && host.Incus != nil)
			if !checked {
				c.fs.add(Error, path+".incus", "%q is not a checked incus cluster or a device with an incus block: nothing would check this", g.In)
			}
			for _, e := range ValidGuestIncus(g.Incus, path+".incus") {
				c.fs.add(Error, e.Path, "%s", e.Msg)
			}
		}
		if g.MemberOf != "" {
			if _, ok := c.m.Clusters[g.MemberOf]; !ok {
				c.fs.add(Error, path+".member-of", "%q is not a cluster", g.MemberOf)
			}
		}
		for _, s := range g.Sources {
			if _, ok := c.m.Sources[s]; !ok {
				c.fs.add(Error, path+".sources", "%q is not a declared source", s)
			}
		}
		if !expectStates[g.Expect.State] {
			c.fs.add(Error, path+".expect", "%q is not an expectation", g.Expect.State)
		}
		if g.Expect.State == "stopped" && len(g.Sources) > 0 {
			c.fs.add(Warning, path, "expected stopped yet has sources; they will read absent while it behaves")
		}
	}
}

// auth: the site's sign-in, checked offline (the directory is checked by
// signing in).
func (c *checker) auth() {
	a := c.m.Site.Auth
	if a == nil {
		return
	}
	path := "site.auth"
	switch a.Provider {
	case "", "ldap", "local":
	default:
		c.fs.add(Error, path+".provider", "%q: ldap, local, or empty for no sign-in", a.Provider)
	}
	switch a.Anonymous {
	case "", "viewer", "none":
	default:
		c.fs.add(Error, path+".anonymous", "%q: viewer or none", a.Anonymous)
	}
	if a.Anonymous == "none" && a.Provider == "" {
		c.fs.add(Error, path, "anonymous: none with no provider: nobody could see the site")
	}
	if a.Session != "" {
		if d, err := time.ParseDuration(a.Session); err != nil || d <= 0 {
			c.fs.add(Error, path+".session", "%q is not a duration (12h)", a.Session)
		}
	}
	known := set("viewer", "operator", "admin")
	for _, role := range sortedKeys(a.Roles) {
		if !known[role] {
			c.fs.add(Error, path+".roles."+role, "not a role: viewer, operator or admin")
		}
		// A DN in a YAML flow list ([CN=x,OU=y]) is split at its commas into
		// fragments that match nothing. A bare group name has no "=".
		for _, e := range a.Roles[role] {
			if strings.Contains(e, "=") && !strings.Contains(e, ",") {
				c.fs.add(Error, path+".roles."+role, "%q is a piece of a DN: YAML splits [CN=...,OU=...] at the commas; quote the DN (\"CN=...,OU=...\") or list it on its own line", e)
				break
			}
		}
	}
	if a.Provider != "" && len(a.Roles["operator"]) == 0 && len(a.Roles["admin"]) == 0 {
		c.fs.add(Warning, path+".roles", "no group is mapped to operator: nobody can acknowledge")
	}
	if a.Provider == "local" && (a.Local == nil || a.Local.Accounts == "") {
		c.fs.add(Error, path+".local", "provider local needs local.accounts: the accounts file")
	}
	if a.Provider == "ldap" {
		l := a.LDAP
		if l == nil {
			c.fs.add(Error, path+".ldap", "provider ldap needs an ldap block")
			return
		}
		if len(l.URLs) == 0 || l.Base == "" || l.Bind == "" {
			c.fs.add(Error, path+".ldap", "needs urls, base and bind")
		}
		for _, u := range l.URLs {
			if !strings.HasPrefix(u, "ldaps://") {
				c.fs.add(Error, path+".ldap.urls", "%q: ldaps:// only, the password crosses it", u)
			}
		}
		if l.User != "" && !strings.Contains(l.User, "{{user}}") {
			c.fs.add(Error, path+".ldap.user", "the filter must contain {{user}}")
		}
	}
}

func (c *checker) services() {
	for _, id := range sortedKeys(c.m.Services) {
		s := c.m.Services[id]
		path := "services." + id
		if s.URL == "" && s.Addr == "" {
			c.fs.add(Error, path, "needs a url or an addr")
		}
		if s.RunsOn == "" {
			c.fs.add(Error, path+".runs-on", "required: a cluster, guest or device the service is placed on")
		} else if !c.exists(s.RunsOn) {
			c.fs.add(Error, path+".runs-on", "%q is not a cluster, guest or device", s.RunsOn)
		}
		src := s.Source
		if src == "" {
			src = "blackbox"
		}
		if _, ok := c.m.Sources[src]; !ok {
			c.fs.add(Error, path+".source", "%q is not a declared source", src)
		}
	}
}

func (c *checker) exists(id string) bool {
	_, d := c.m.Devices[id]
	_, g := c.m.Guests[id]
	_, cl := c.m.Clusters[id]
	return d || g || cl
}

func (c *checker) expectations() {
	for i, e := range c.m.Expectations {
		path := fmt.Sprintf("expectations[%d]", i)
		if e.Spread == "sites" {
			c.fs.add(Error, path+".spread", "sites: two sites cannot hold a quorum evenly; only `hosts` exists")
		} else if e.Spread != "hosts" {
			c.fs.add(Error, path+".spread", "%q: only hosts", e.Spread)
		}
		for _, m := range e.Members {
			if !c.exists(m) {
				c.fs.add(Error, path+".members", "%q is not an entity", m)
			}
		}
	}
}

func (c *checker) unverified() {
	note := func(path string, meta Meta) {
		if meta.Unverified != "" {
			c.fs.add(Info, path, "unverified: %s", meta.Unverified)
		}
	}
	for _, id := range sortedKeys(c.m.Places) {
		note("places."+id, c.m.Places[id].Meta)
	}
	for _, id := range sortedKeys(c.m.Devices) {
		d := c.m.Devices[id]
		note("devices."+id, d.Meta)
		for _, p := range sortedKeys(d.Parts) {
			note("devices."+id+".parts."+p, d.Parts[p].Meta)
		}
	}
	for i, l := range c.m.Links {
		note(fmt.Sprintf("links[%d]", i), l.Meta)
	}
	for _, id := range sortedKeys(c.m.Guests) {
		note("guests."+id, c.m.Guests[id].Meta)
	}
	for _, id := range sortedKeys(c.m.Services) {
		note("services."+id, c.m.Services[id].Meta)
	}
}

// radios checks the radio network: roles, a remote's AP, and that rf and ptp
// links join what they say they join.
func (c *checker) radios() {
	role := func(id string) string {
		if d, ok := c.m.Devices[id]; ok && d.Radio != nil {
			return d.Radio.Role
		}
		return ""
	}
	macs := map[string]string{}
	for _, id := range sortedKeys(c.m.Devices) {
		d := c.m.Devices[id]
		if d.Radio == nil {
			continue
		}
		path := "devices." + id + ".radio"
		r := d.Radio
		if !radioRoles[r.Role] {
			c.fs.add(Error, path+".role", "%q: ap, remote or ptp", r.Role)
		}
		if r.Role == "remote" {
			if r.AP == "" {
				c.fs.add(Error, path+".ap", "a remote names the AP it is expected on")
			} else if role(r.AP) != "ap" {
				c.fs.add(Error, path+".ap", "%q is not a radio with role ap", r.AP)
			}
			for _, a := range r.Alt {
				if role(a) != "ap" {
					c.fs.add(Error, path+".alt", "%q is not a radio with role ap", a)
				}
			}
			if r.Mac == "" {
				c.fs.add(Warning, path, "no mac: the AP tables cannot be joined to this remote")
			}
		}
		if r.Mac != "" {
			if prev, dup := macs[strings.ToUpper(r.Mac)]; dup {
				c.fs.add(Error, path+".mac", "%s is also %s", r.Mac, prev)
			}
			macs[strings.ToUpper(r.Mac)] = id
		}
	}
	for i, l := range c.m.Links {
		path := fmt.Sprintf("links[%d]", i)
		if l.ID != "" {
			path = "links." + l.ID
		}
		a, b := parseEnd(l.A).dev, parseEnd(l.B).dev
		switch l.Kind {
		case "rf":
			ra, rb := role(a), role(b)
			if !((ra == "remote" && rb == "ap") || (ra == "ap" && rb == "remote")) {
				c.fs.add(Error, path, "an rf link joins a remote to an AP (%s is %q, %s is %q)", a, ra, b, rb)
			}
		case "ptp":
			if role(a) != "ptp" || role(b) != "ptp" {
				c.fs.add(Error, path, "a ptp link joins two ptp radios")
			}
		case "tunnel":
			if l.Via == "" {
				c.fs.add(Info, path, "a tunnel without `via:`: what carries it is undocumented")
			}
		}
	}
}

// paths checks the root and lists what no path reaches: with a root, every
// device should have a way back to it, or "everything behind this link"
// silently leaves it out.
func (c *checker) paths() {
	if c.m.Site.Root == "" {
		return
	}
	if _, ok := c.m.Devices[c.m.Site.Root]; !ok {
		c.fs.add(Error, "site.root", "%q is not a device", c.m.Site.Root)
		return
	}
	_, unreachable := c.m.Paths()
	var watched []string
	for _, id := range unreachable {
		d := c.m.Devices[id]
		if d.Expect.State == "any" || d.Telemetry == "none" {
			continue
		}
		watched = append(watched, id)
	}
	if len(watched) > 0 {
		c.fs.add(Warning, "links", "no path from %s reaches %d device(s): %s", c.m.Site.Root, len(watched), strings.Join(watched, ", "))
	}
	if n := len(unreachable) - len(watched); n > 0 {
		c.fs.add(Info, "links", "%d device(s) expected idle or unwatched have no path (fine)", n)
	}
}
