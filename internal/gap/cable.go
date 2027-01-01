package gap

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/joyautomation/reef/internal/manifest"
)

// The cable check (GAP-REPORT.md 3c): one finding per link that has an end on a Lantronix
// WebStaX switch, judged from that switch's port look. Layer `link`; the entity is the link's
// switch port, never a device, so a link finding cannot change a device's colour.

const webstaxOS = WebstaxOS

// WebstaxOS is the `switch.os` of the one make that has a cable check.
const WebstaxOS = "lantronix-webstax"

// ObsSeenOnPort is the `observed` text of an ok cable finding proved by an address on the declared
// port (not by LLDP). The page reads it to add the "another switch could sit in between" note; it
// never decides a colour.
const ObsSeenOnPort = "seen on this port"

type cableCheck struct{}

func (cableCheck) Layer() string       { return "link" }
func (cableCheck) CaptureKind() string { return PortLookKind }

type cEnd struct {
	dev, port string
	pseudo    bool
}

func splitEnd(s string) cEnd {
	switch s {
	case "plant", "oob", "site":
		return cEnd{dev: s, pseudo: true}
	}
	if i := strings.Index(s, "/"); i >= 0 {
		return cEnd{dev: s[:i], port: s[i+1:]}
	}
	return cEnd{dev: s}
}

func isWebstax(m *manifest.Manifest, e cEnd) bool {
	if e.pseudo {
		return false
	}
	d, ok := m.Devices[e.dev]
	return ok && d.Switch != nil && d.Switch.OS == webstaxOS
}

// linkPlan is how one link is judged: the ends on a webstax switch, in the fixed order, and the
// entity and key of its finding.
type linkPlan struct {
	idx         int
	link        manifest.Link
	ends        []cEnd // webstax ends, primary first
	far         []cEnd // the far end of each of ends
	entity, key string
	path        string
}

func linkPath(i int, l manifest.Link) string {
	if l.ID != "" {
		return "links." + l.ID
	}
	return fmt.Sprintf("links[%d]", i)
}

// planLinks gives every link with a webstax end its plan. A link whose entity cannot be built
// (no port, no id) has entity "" and is reported by cableDesignProblems.
func planLinks(m *manifest.Manifest) []linkPlan {
	var out []linkPlan
	for i, l := range m.Links {
		a, b := splitEnd(l.A), splitEnd(l.B)
		var ends, far []cEnd
		if isWebstax(m, a) {
			ends, far = append(ends, a), append(far, b)
		}
		if isWebstax(m, b) {
			ends, far = append(ends, b), append(far, a)
		}
		if len(ends) == 0 {
			continue
		}
		if len(ends) == 2 {
			// A fixed rule, whichever way round the link is written: an end with a port first,
			// then the smaller name.
			ka, kb := endKey(ends[0]), endKey(ends[1])
			noPort0, noPort1 := ends[0].port == "", ends[1].port == ""
			if noPort0 != noPort1 && noPort0 || noPort0 == noPort1 && kb < ka {
				ends[0], ends[1] = ends[1], ends[0]
				far[0], far[1] = far[1], far[0]
			}
		}
		p := linkPlan{idx: i, link: l, ends: ends, far: far, path: linkPath(i, l), key: far[0].dev}
		switch {
		case ends[0].port != "":
			p.entity = ends[0].dev + "/" + strings.Join(strings.Fields(ends[0].port), " ")
		case l.ID != "":
			p.entity = "id:" + l.ID
		default:
			p.entity = "noport:" + ends[0].dev
		}
		out = append(out, p)
	}
	return out
}

func endKey(e cEnd) string { return strings.ToLower(e.dev + "/" + normPort(e.port)) }

// cableDesignProblems: two links whose findings would have one ID. A link with no port and no
// id loads: its finding is `noport:<switch>` and the far device.
func cableDesignProblems(m *manifest.Manifest) []string {
	var probs []string
	byID := map[string]string{}
	for _, p := range planLinks(m) {
		id := BuildID("link", p.entity, "cable", p.key)
		if prev, dup := byID[id]; dup {
			probs = append(probs, fmt.Sprintf("site.yaml: %s and %s would both be finding %s: give one a port or an id", prev, p.path, id))
			continue
		}
		byID[id] = p.path
	}
	return probs
}

// ---- the port look of one switch

type lookResult struct {
	usable bool
	// when not usable: what every finding of this switch gets
	status, obs string
	fresh       string
	ev          []Evidence
	// when usable
	cp    Capture
	ports map[string]portState
	order []string
	lldp  []lldpNeighbour
	sight map[string]map[string]bool // address -> ports it was seen on, over the three reads
}

func portLookFreshness(in *Input, cp Capture) string {
	if cp.TakenAt.IsZero() {
		return None
	}
	return freshness(in.At, cp.TakenAt, in.MaxAge.portLook())
}

func (lr *lookResult) files() []Evidence {
	var ev []Evidence
	for _, n := range append([]string{PortStatusFile, PortLLDPFile}, portMacFiles...) {
		ev = append(ev, Evidence{File: lr.cp.Dir + "/" + n, TakenAt: ts(lr.cp.TakenAt)})
	}
	return ev
}

func loadLook(in *Input, id string, sw *manifest.Switch) *lookResult {
	cp, have := lookupCapture(in, PortLookKind, id)
	st, obs, fr, ev, ok := captureGate(in, cp, have, portLookFreshness(in, cp))
	if !ok {
		return &lookResult{status: st, obs: obs, fresh: fr, ev: ev}
	}
	capEv := []Evidence{{File: cp.Envelope(), TakenAt: ts(cp.TakenAt)}}
	bad := func(msg string) *lookResult {
		return &lookResult{status: StatusUnreadable, obs: msg, fresh: fr, ev: capEv}
	}
	// The same source check as the running-config `present` check: the capture must be of the
	// switch the design says.
	if sw.Mgmt != "" && cp.Source == "" {
		return bad("capture.json has no source")
	}
	if sw.Mgmt != "" && !sameAddr(cp.Source, sw.Mgmt) {
		return bad("the port look is of another address than the switch's mgmt")
	}
	lr := &lookResult{usable: true, cp: cp, fresh: fr, sight: map[string]map[string]bool{}}
	rd := func(n string) (string, error) {
		raw, err := in.Captures.ReadFile(cp, n)
		return string(raw), err
	}
	txt, err := rd(PortStatusFile)
	if err != nil {
		return bad(err.Error())
	}
	if lr.ports, lr.order, err = parseInterfaceStatus(txt); err != nil {
		return bad(err.Error())
	}
	if txt, err = rd(PortLLDPFile); err != nil {
		return bad(err.Error())
	}
	if lr.lldp, err = parseLLDP(txt); err != nil {
		return bad(err.Error())
	}
	for _, n := range portMacFiles {
		if txt, err = rd(n); err != nil {
			return bad(err.Error())
		}
		t, err := parseMacTable(n, txt)
		if err != nil {
			return bad(err.Error())
		}
		for mac, ps := range t {
			if lr.sight[mac] == nil {
				lr.sight[mac] = map[string]bool{}
			}
			for p := range ps {
				lr.sight[mac][p] = true
			}
		}
	}
	return lr
}

// ---- addresses of a device

// capUse is a capture an address was taken from besides the port look.
type capUse struct {
	cp    Capture
	files []string
	fresh string
}

func (u capUse) evidence() []Evidence {
	var ev []Evidence
	for _, f := range u.files {
		ev = append(ev, Evidence{File: u.cp.Dir + "/" + f, TakenAt: ts(u.cp.TakenAt)})
	}
	return ev
}

type addrCand struct {
	mac   string
	exact bool // the design or the host ties it to this very port
	use   []capUse
}

func (c addrCand) stale() bool {
	for _, u := range c.use {
		if u.fresh != Fresh {
			return true
		}
	}
	return false
}

// best prefers a candidate that needs no stale capture, then the fewest captures.
func bestCand(cs []addrCand) addrCand {
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].stale() != cs[j].stale() {
			return !cs[i].stale()
		}
		return len(cs[i].use) < len(cs[j].use)
	})
	return cs[0]
}

// devAddrs lists the hardware addresses known for a device. With filtered, only those that
// count for the device port endPort: addresses with that port or none, the switch's own
// address, and guests of an Incus host on that port. Without it (identifying a neighbour),
// every declared address and a switch's own.
func devAddrs(in *Input, devID, endPort string, filtered, guests bool) []addrCand {
	d, ok := in.Design.Site.Devices[devID]
	if !ok {
		return nil
	}
	var out []addrCand
	for _, h := range d.HWAddr {
		mac, ok := manifest.NormMAC(h.MAC)
		if !ok {
			continue
		}
		if filtered && endPort != "" && h.Port != "" && normPort(h.Port) != normPort(endPort) {
			continue
		}
		out = append(out, addrCand{mac: mac, exact: filtered && endPort != "" && h.Port != ""})
	}
	if d.Switch != nil && d.Switch.OS == webstaxOS {
		cp, have := lookupCapture(in, switchKind(webstaxOS), devID)
		// The capture must be of this switch: the same source check as the config `present` check.
		if _, _, fr, _, ok := captureGate(in, cp, have, switchFreshness(in, cp)); ok && (d.Switch.Mgmt == "" || cp.Source != "" && sameAddr(cp.Source, d.Switch.Mgmt)) {
			if raw, err := in.Captures.ReadFile(cp, "version.txt"); err == nil {
				if mac, ok := switchMAC(string(raw)); ok {
					out = append(out, addrCand{mac: mac, use: []capUse{{cp, []string{"version.txt"}, fr}}})
				}
			}
		}
	}
	if filtered && guests && d.Incus != nil && endPort != "" {
		cp, have := lookupCapture(in, IncusKind, devID)
		// ... and the Incus capture must be of the host's declared project, as the incus check holds it.
		if _, _, fr, _, ok := captureGate(in, cp, have, incusFreshness(in, cp)); ok && cp.Source != "" && cp.Source == d.Incus.Project {
			if raw, err := in.Captures.ReadFile(cp, IncusInstancesFile); err == nil {
				for _, mac := range macvlanGuests(raw, endPort) {
					out = append(out, addrCand{mac: mac, exact: true, use: []capUse{{cp, []string{IncusInstancesFile}, fr}}})
				}
			}
		}
	}
	return out
}

// macvlanGuests: the addresses of running instances with a macvlan nic whose parent is port,
// from volatile.<nic>.hwaddr in the instance's config. Any other nic type gives nothing, and a
// stopped guest gives nothing. An unreadable document gives nothing (never a proof).
func macvlanGuests(raw []byte, port string) []string {
	var ins []struct {
		Status string                       `json:"status"`
		Config map[string]string            `json:"config"`
		Exp    map[string]string            `json:"expanded_config"`
		Dev    map[string]map[string]string `json:"expanded_devices"`
	}
	if json.Unmarshal(raw, &ins) != nil {
		return nil
	}
	var out []string
	for _, i := range ins {
		if !strings.EqualFold(i.Status, "running") {
			continue
		}
		var names []string
		for n := range i.Dev {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			dv := i.Dev[n]
			if dv["type"] != "nic" || dv["nictype"] != "macvlan" || normPort(dv["parent"]) != normPort(port) {
				continue
			}
			v := i.Config["volatile."+n+".hwaddr"]
			if v == "" {
				v = i.Exp["volatile."+n+".hwaddr"]
			}
			if mac, ok := manifest.NormMAC(v); ok {
				out = append(out, mac)
			}
		}
	}
	return out
}

// nbMatch: does the neighbour name this device? Its Port ID is one of the device's `addr`
// values, or its Chassis ID or Port ID is one of the device's hardware addresses. Never the
// system name or description.
func nbMatch(in *Input, nb lldpNeighbour, devID, endPort string, filtered bool) (bool, []capUse) {
	d, ok := in.Design.Site.Devices[devID]
	if !ok {
		return false, nil
	}
	if nb.PortID != "" {
		for _, a := range d.Addr {
			if a != "" && sameAddr(a, nb.PortID) && !addrShared(in, devID, a) {
				return true, nil
			}
		}
	}
	cm, ok1 := manifest.NormMAC(nb.Chassis)
	pm, ok2 := manifest.NormMAC(nb.PortID)
	var hits []addrCand
	for _, c := range devAddrs(in, devID, endPort, filtered, false) {
		if ok1 && c.mac == cm || ok2 && c.mac == pm {
			hits = append(hits, c)
		}
	}
	if len(hits) == 0 {
		return false, nil
	}
	return true, bestCand(hits).use
}

// addrShared: another device of the design holds the same `addr` value (an HA pair's virtual
// address, say). Such a value proves nothing and contradicts nothing.
func addrShared(in *Input, devID, a string) bool {
	for id, d := range in.Design.Site.Devices {
		if id == devID {
			continue
		}
		for _, b := range d.Addr {
			if b != "" && sameAddr(a, b) {
				return true
			}
		}
	}
	return false
}

// linkedElsewhere: the design links the far device to a device other than this switch (any kind
// but a tunnel). Its address without a `port` may then legitimately show up on another port.
func linkedElsewhere(m *manifest.Manifest, far, sw string) bool {
	for _, l := range m.Links {
		if l.Kind == "tunnel" {
			continue
		}
		a, b := splitEnd(l.A), splitEnd(l.B)
		for _, pr := range [][2]cEnd{{a, b}, {b, a}} {
			if !pr[0].pseudo && !pr[1].pseudo && pr[0].dev == far && pr[1].dev != sw && pr[1].dev != far {
				return true
			}
		}
	}
	return false
}

// ---- one end of a link

type verdict struct {
	status, obs, fresh string
	ev                 []Evidence
	usable             bool
	label              string // "sw1/GigabitEthernet 1/3"
}

func joinFresh(fs ...string) string {
	for _, f := range fs {
		if f != Fresh {
			return Stale
		}
	}
	return Fresh
}

func useFresh(lr *lookResult, us []capUse) (string, []Evidence) {
	fr := []string{lr.fresh}
	ev := lr.files()
	for _, u := range us {
		fr = append(fr, u.fresh)
		ev = append(ev, u.evidence()...)
	}
	return joinFresh(fr...), ev
}

const notSeen = "not seen in this read"

func neighTok(s string) string {
	if s == "" {
		return "-"
	}
	var b strings.Builder
	for i := 0; i < len(s) && i < 40; i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(":.-_/ ", c) >= 0 {
			b.WriteByte(c)
		} else {
			b.WriteByte('?')
		}
	}
	return b.String()
}

func portList(ps map[string]bool, names map[string]portState) string {
	var l []string
	for p := range ps {
		n := p
		if s, ok := names[p]; ok {
			n = s.Name
		}
		l = append(l, n)
	}
	sort.Strings(l)
	return strings.Join(l, ", ")
}

// judgeEnd judges one end of a link on one switch.
func judgeEnd(in *Input, lr *lookResult, p linkPlan, k int) verdict {
	e, far := p.ends[k], p.far[k]
	v := verdict{label: e.dev + "/" + e.port, usable: true}
	np := normPort(e.port)
	st, listed := lr.ports[np]
	finish := func(status, obs string, us []capUse) verdict {
		v.status, v.obs = status, obs
		v.fresh, v.ev = useFresh(lr, us)
		return v
	}
	if !listed {
		return finish(StatusUnobserved, notSeen+": the switch lists no port named "+clean(e.port), nil)
	}
	if p.link.Expect == "down" {
		if st.Up {
			return finish(StatusDiffers, "link is up on a port the design expects down", nil)
		}
		return finish(StatusOK, "link is down, as the design expects", nil)
	}
	if !st.Up {
		return finish(StatusDiffers, "no link on this port", nil)
	}
	var onPort []lldpNeighbour
	for _, nb := range lr.lldp {
		if normPort(nb.Local) == np {
			onPort = append(onPort, nb)
		}
	}
	if far.pseudo {
		return finish(StatusUnobserved, notSeen+": the far end is outside the model, so there is no address to look for", nil)
	}
	// d: LLDP names another device of the design.
	var devIDs []string
	for id := range in.Design.Site.Devices {
		devIDs = append(devIDs, id)
	}
	sort.Strings(devIDs)
	var farNames bool
	var farUse []capUse
	var unknownNb []string
	farElsewhere := false
	for _, nb := range onPort {
		if ok, us := nbMatch(in, nb, far.dev, far.port, true); ok {
			if !farNames {
				farNames, farUse = true, us
			}
			continue
		}
		if ok, _ := nbMatch(in, nb, far.dev, "", false); ok {
			farElsewhere = true // the far device, by an address that belongs to another of its ports
			continue
		}
		for _, id := range devIDs {
			if id == far.dev {
				continue
			}
			if ok, us := nbMatch(in, nb, id, "", false); ok {
				return finish(StatusDiffers, id+" is here instead", us)
			}
		}
		unknownNb = append(unknownNb, neighTok(nb.Chassis)+"/"+neighTok(nb.PortID))
	}
	// sightings of the far device's addresses
	cands := devAddrs(in, far.dev, far.port, true, true)
	seen := map[string]bool{}
	var onDecl, both, otherOnly []addrCand
	otherPorts := map[string]bool{}
	for _, c := range cands {
		if seen[c.mac] {
			continue
		}
		seen[c.mac] = true
		ps := lr.sight[c.mac]
		others := map[string]bool{}
		for q := range ps {
			if q != np && q != "cpu" {
				others[q] = true
				otherPorts[q] = true
			}
		}
		switch {
		case ps[np] && len(others) > 0:
			both = append(both, c)
		case ps[np]:
			onDecl = append(onDecl, c)
		case len(others) > 0:
			otherOnly = append(otherOnly, c)
		}
	}
	elsewhere := ""
	if len(otherPorts) > 0 {
		elsewhere = "; also seen on " + portList(otherPorts, lr.ports)
	}
	if farNames {
		return finish(StatusOK, "neighbour confirms it"+elsewhere, farUse)
	}
	// e: the far address is on another port of this switch and not on the declared one.
	if len(onDecl) == 0 && len(both) == 0 && len(otherOnly) > 0 && p.link.Kind != "ring" {
		sibs := siblingPorts(in.Design.Site, p, e, far.dev)
		var hard []addrCand
		for _, c := range otherOnly {
			benign := !c.exact
			if benign && linkedElsewhere(in.Design.Site, far.dev, e.dev) {
				continue
			}
			for q := range lr.sight[c.mac] {
				if q != np && q != "cpu" && !sibs[q] {
					benign = false
				}
			}
			if !benign {
				hard = append(hard, c)
			}
		}
		if len(hard) > 0 {
			c := bestCand(hard)
			var ps = map[string]bool{}
			for q := range lr.sight[c.mac] {
				if q != np && q != "cpu" {
					ps[q] = true
				}
			}
			return finish(StatusDiffers, "seen on "+portList(ps, lr.ports)+" instead", c.use)
		}
	}
	if len(both) > 0 {
		c := bestCand(both)
		ps := map[string]bool{np: true}
		for q := range lr.sight[c.mac] {
			ps[q] = true
		}
		return finish(StatusUnobserved, notSeen+": an address of "+clean(far.dev)+" is on both "+portList(ps, lr.ports), c.use)
	}
	if len(onDecl) > 0 {
		return finish(StatusOK, ObsSeenOnPort, bestCand(onDecl).use)
	}
	var why string
	switch {
	case len(cands) == 0:
		why = "no hardware address is known for " + clean(far.dev)
	case len(otherOnly) > 0:
		why = "an address of " + clean(far.dev) + " is on " + portList(otherPorts, lr.ports) + ", not on this port"
	default:
		n := 0
		for _, ps := range lr.sight {
			if ps[np] {
				n++
			}
		}
		switch n {
		case 0:
			why = "nothing on this port"
		case 1:
			why = "1 address on this port, none declared for " + clean(far.dev)
		default:
			why = fmt.Sprintf("%d addresses on this port, none declared for %s", n, clean(far.dev))
		}
	}
	obs := notSeen + ": " + why
	if len(unknownNb) > 0 {
		obs += "; LLDP names " + strings.Join(unknownNb, ", ") + ", which the design does not know"
	}
	if farElsewhere {
		obs += "; LLDP names " + clean(far.dev) + ", but by an address that belongs to another of its ports"
	}
	return finish(StatusUnobserved, obs, nil)
}

// siblingPorts: ports of switch e.dev that the design links to the same far device on another link.
func siblingPorts(m *manifest.Manifest, p linkPlan, e cEnd, farDev string) map[string]bool {
	out := map[string]bool{}
	for i, l := range m.Links {
		if i == p.idx {
			continue
		}
		a, b := splitEnd(l.A), splitEnd(l.B)
		for _, pr := range [][2]cEnd{{a, b}, {b, a}} {
			if pr[0].dev == e.dev && pr[0].port != "" && pr[1].dev == farDev {
				out[normPort(pr[0].port)] = true
			}
		}
	}
	return out
}

// ---- Run

func (cableCheck) Run(in *Input) []Finding {
	m := in.Design.Site
	looks := map[string]*lookResult{}
	look := func(id string) *lookResult {
		if lr, ok := looks[id]; ok {
			return lr
		}
		lr := loadLook(in, id, m.Devices[id].Switch)
		looks[id] = lr
		return lr
	}
	var out []Finding
	for _, p := range planLinks(m) {
		out = append(out, cableFinding(in, p, look))
	}
	// Live ports with no link in the design.
	claimed := map[string]bool{}
	for _, l := range m.Links {
		for _, s := range []string{l.A, l.B} {
			if e := splitEnd(s); e.port != "" {
				claimed[e.dev+"\x00"+normPort(e.port)] = true
			}
		}
	}
	for _, id := range sortedDeviceIDs(m) {
		if !isWebstax(m, cEnd{dev: id}) {
			continue
		}
		lr := look(id)
		if !lr.usable {
			continue
		}
		for _, k := range lr.order {
			ps := lr.ports[k]
			if !ps.Up || claimed[id+"\x00"+k] {
				continue
			}
			out = append(out, mk("link", id+"/"+ps.Name, "port", "", StatusUnexpected, lr.fresh, "",
				"the port is up, and the design has no link on it", &DesignRef{File: "site.yaml", Path: "devices." + id},
				[]Evidence{{File: lr.cp.Dir + "/" + PortStatusFile, TakenAt: ts(lr.cp.TakenAt)}}, nil, CloserPerson))
		}
	}
	return out
}

// expected is the finding's `expected` text: the far end (with its port), "link down", or both far
// ends when a webstax switch is at each end of the link.
func (p linkPlan) expected() string {
	exp := clean(p.far[0].dev)
	if p.far[0].port != "" {
		exp += "/" + clean(p.far[0].port)
	}
	if p.link.Expect == "down" {
		exp = "link down"
	}
	if len(p.ends) == 2 {
		exp = clean(p.far[0].dev+"/"+p.far[0].port) + " to " + clean(p.far[1].dev+"/"+p.far[1].port)
	}
	return exp
}

// CableIdentity is what a cable finding of the link at one index must say about itself, from the
// design alone: its ID, entity and `expected`. The page checks a report against it, so a report made
// from another design never colours a link.
type CableIdentity struct{ ID, Entity, Expected string }

// CableIdentities gives the identity of the finding of every link that gets one (a link with an end
// on a webstax switch), by link index. A design whose findings would clash gives none.
func CableIdentities(m *manifest.Manifest) map[int]CableIdentity {
	out := map[int]CableIdentity{}
	for _, p := range planLinks(m) {
		out[p.idx] = CableIdentity{ID: BuildID("link", p.entity, "cable", p.key), Entity: p.entity, Expected: p.expected()}
	}
	return out
}

// EndObs is one end's part of `observed` on a link with a webstax switch at both ends.
func EndObs(label, obs string) string { return label + ": " + obs }

const endSep = "; "

// SeenByAddress says whether any end's proof in `observed` is an address on the port (not LLDP).
// It reads only what EndObs and ObsSeenOnPort wrote.
func SeenByAddress(obs string) bool {
	for _, part := range strings.Split(obs, endSep) {
		part = strings.TrimSuffix(part, " (stale)")
		if part == ObsSeenOnPort || strings.HasSuffix(part, ": "+ObsSeenOnPort) {
			return true
		}
	}
	return false
}

func cableFinding(in *Input, p linkPlan, look func(string) *lookResult) Finding {
	exp := p.expected()
	var vs []verdict
	for k, e := range p.ends {
		if e.port == "" {
			vs = append(vs, verdict{label: e.dev + "/", status: StatusUnobserved, obs: "the link names no port, so nothing is looked at", fresh: None})
			continue
		}
		lr := look(e.dev)
		if !lr.usable {
			vs = append(vs, verdict{label: e.dev + "/" + e.port, status: lr.status, obs: lr.obs, fresh: lr.fresh, ev: lr.ev})
			continue
		}
		vs = append(vs, judgeEnd(in, lr, p, k))
	}
	chosen := vs[0]
	pool := []int{}
	for i, v := range vs {
		if v.usable && v.fresh == Fresh {
			pool = append(pool, i)
		}
	}
	if len(pool) == 0 {
		for i, v := range vs {
			if v.usable {
				pool = append(pool, i)
			}
		}
	}
	if len(pool) > 0 {
		chosen = vs[pool[0]]
		for _, want := range []string{StatusDiffers, StatusOK} {
			found := false
			for _, i := range pool {
				if vs[i].status == want {
					chosen, found = vs[i], true
					break
				}
			}
			if found {
				break
			}
		}
	}
	obs := chosen.obs
	if len(vs) == 2 {
		obs = EndObs(chosen.label, chosen.obs)
		for _, v := range vs {
			if v.label != chosen.label {
				obs += endSep + EndObs(v.label, v.obs)
				if v.usable && v.fresh != Fresh {
					obs += " (stale)"
				}
			}
		}
	}
	status := chosen.status
	if p.link.Unverified != "" {
		status = StatusUnverified
	}
	return mk("link", p.entity, "cable", p.key, status, chosen.fresh, exp, obs,
		&DesignRef{File: "site.yaml", Path: p.path}, chosen.ev, nil, CloserPerson)
}
