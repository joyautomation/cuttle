package gap

import (
	"fmt"
	"sort"
	"strings"

	"github.com/joyautomation/reef/internal/manifest"
)

// IncusKind is the capture kind the incus layer reads: `incus cluster list`, `incus list` and
// `incus profile list` of the cluster's project, as the --format json output, byte for byte.
// The target is the cluster's design ID; the source is the Incus project the instances came from.
const (
	IncusKind          = "incus-inventory/v1"
	IncusClusterFile   = "cluster.json"
	IncusInstancesFile = "instances.json"
	IncusProfilesFile  = "profiles.json"
)

type incusCheck struct{}

func (incusCheck) Layer() string       { return "incus" }
func (incusCheck) CaptureKind() string { return IncusKind }

func (incusCheck) Run(in *Input) []Finding {
	m := in.Design.Site
	var out []Finding
	declared := map[string]bool{}
	for _, id := range sortedKeys(m.Clusters) {
		cl := m.Clusters[id]
		if cl.Kind != "incus-cluster" || cl.Incus == nil {
			continue
		}
		declared[EscapeSegment(id)] = true
		out = append(out, incusCluster(in, id, cl)...)
	}
	for _, id := range sortedKeys(m.Devices) {
		dev := m.Devices[id]
		if dev.Incus == nil || declared[EscapeSegment(id)] {
			continue // a host that is also a checked cluster is refused by the design check
		}
		declared[EscapeSegment(id)] = true
		out = append(out, incusHost(in, id, dev)...)
	}
	for _, cp := range unexpectedTargets(in, func(k string) bool { return k == IncusKind },
		func(_, t string) bool { return declared[EscapeSegment(t)] }) {
		out = append(out, mk("incus", cp.FolderTarget, "present", "", StatusUnexpected, incusFreshness(in, cp),
			"", "capture of a target the design does not declare", nil,
			[]Evidence{{File: cp.Envelope(), TakenAt: ts(cp.TakenAt)}}, nil, CloserPerson))
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string { return sortedMapKeys(m) }

func incusFreshness(in *Input, cp Capture) string {
	if cp.TakenAt.IsZero() {
		return None
	}
	return freshness(in.At, cp.TakenAt, in.MaxAge.incus())
}

// incusGuest is a guest of the cluster: its design ID and the instance name that stands for it.
type incusGuest struct {
	id, instance, expect, typ string
	unverified                bool
	autostart, memory         *string // incus.autostart and incus.memory as declared; nil is not checked
}

func incusGuests(m *manifest.Manifest, cluster string, cl manifest.Cluster) []incusGuest {
	var out []incusGuest
	for _, gid := range sortedKeys(m.Guests) {
		g := m.Guests[gid]
		if g.In != cluster || cl.GuestPlacement == nil {
			continue
		}
		out = append(out, incusGuest{gid, g.Match[cl.GuestPlacement.GuestLabel], g.Expect.State, manifest.IncusType(g.Kind), g.Unverified != "", incusAutostart(g), incusMemory(g)})
	}
	return out
}

func incusAutostart(g manifest.Guest) *string {
	if g.Incus == nil {
		return nil
	}
	return g.Incus.Autostart
}

func incusMemory(g manifest.Guest) *string {
	if g.Incus == nil {
		return nil
	}
	return g.Incus.Memory
}

func incusCluster(in *Input, id string, cl manifest.Cluster) []Finding {
	m := in.Design.Site
	base := "clusters." + id
	cp, have := lookupCapture(in, IncusKind, id)
	guests := incusGuests(m, id, cl)
	var xs []invExpect

	xs = append(xs, invExpect{check: "present", expected: cl.Incus.Project, path: base + ".incus.project", closer: CloserPerson,
		files: []string{IncusInstancesFile},
		judge: func(d *invDocs) (string, string, error) {
			if _, err := d.entries(IncusInstancesFile, "name", false); err != nil {
				return "", "", err
			}
			if d.cp.Source == "" {
				return "", "", fmt.Errorf("capture.json has no source")
			}
			if d.cp.Source != cl.Incus.Project {
				return StatusDiffers, d.cp.Source, nil
			}
			return StatusOK, cl.Incus.Project, nil
		}})

	// Members: each declared member is in the cluster and online; any other member is differs.
	members := map[string]bool{}
	for _, mem := range cl.Members {
		mem := mem
		if members[mem] {
			continue // a member listed twice is one member
		}
		members[mem] = true
		xs = append(xs, invExpect{check: "member", key: mem, expected: "online", path: base + ".members", closer: CloserPerson,
			files: []string{IncusClusterFile},
			judge: func(d *invDocs) (string, string, error) {
				ms, err := incusMembers(d)
				if err != nil {
					return "", "", err
				}
				st, ok := ms[mem]
				switch {
				case !ok:
					return StatusMissing, "absent", nil
				case st != "online":
					return StatusDiffers, st, nil
				}
				return StatusOK, st, nil
			}})
	}
	xs = append(xs, dynamicExtras(in, cp, have, IncusClusterFile, "member", base+".members", cl.Members, StatusDiffers,
		func(d *invDocs) ([]string, map[string]string, error) {
			ms, err := incusMembers(d)
			if err != nil {
				return nil, nil, err
			}
			var extra []string
			for n := range ms {
				if !members[n] {
					extra = append(extra, n)
				}
			}
			return extra, ms, nil
		})...)

	gxs, known := incusGuestExpects(in, "", guests, false)
	xs = append(xs, gxs...)
	xs = append(xs, dynamicExtras(in, cp, have, IncusInstancesFile, "instance", base, nil, StatusDiffers,
		func(d *invDocs) ([]string, map[string]string, error) {
			ins, err := d.entries(IncusInstancesFile, "name", false)
			if err != nil {
				return nil, nil, err
			}
			var extra []string
			obs := map[string]string{}
			for n, inst := range ins {
				st, _ := inst["status"].(string)
				obs[n] = lower(st)
				if !known[n] {
					extra = append(extra, n)
				}
			}
			return extra, obs, nil
		})...)

	xs = append(xs, incusSpreads(m, id, cl, guests)...)
	return runInventory(in, "incus", id, cl.Unverified != "", cp, have, incusFreshness(in, cp), xs)
}

func incusMembers(d *invDocs) (map[string]string, error) {
	ms, err := d.entries(IncusClusterFile, "server_name", false)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, n := range sortedMapKeys(ms) { // sorted: the first one without a status is named
		st, _ := ms[n]["status"].(string)
		if st == "" {
			return nil, fmt.Errorf("%s: member %q has no status", IncusClusterFile, n)
		}
		out[n] = lower(st)
	}
	return out, nil
}

// dynamicExtras makes one differs finding per name the capture shows and the design does not
// declare (GAP-REPORT section 5: anything extra on a declared cluster is differs). The names
// are only known after the file is read, so this reads it here, when the capture is readable.
// An unreadable file yields no extras: the declared findings already say unreadable.
func dynamicExtras(in *Input, cp Capture, have bool, file, check, path string, declared []string, status string,
	list func(d *invDocs) (extra []string, observed map[string]string, err error)) []invExpect {
	if !have || cp.Err != nil || cp.Outcome != "ok" {
		return nil
	}
	d := newInvDocs(in, cp)
	extra, obs, err := list(d)
	if err != nil {
		return nil
	}
	sort.Strings(extra)
	// An undeclared name that escapes like a declared one (or like another extra) must not take
	// its ID: it gets a marker, so two findings never share an ID.
	taken := map[string]bool{}
	for _, n := range declared {
		taken[EscapeSegment(n)] = true
	}
	var xs []invExpect
	for _, n := range extra {
		o := obs[n]
		key := n
		for taken[EscapeSegment(key)] {
			key += "~"
		}
		taken[EscapeSegment(key)] = true
		xs = append(xs, invExpect{check: check, key: key, path: path, closer: CloserPerson, files: []string{file},
			judge: func(*invDocs) (string, string, error) { return status, o, nil }})
	}
	return xs
}

// incusSpreads: each expectation that spreads guests of this cluster across hosts holds when
// every one of them sits on a different member. A guest that is absent, or has no location
// (empty, or "none": a host that is not clustered), cannot be placed, so the spread is not
// judged, never passed.
func incusSpreads(m *manifest.Manifest, id string, cl manifest.Cluster, guests []incusGuest) []invExpect {
	byID := map[string]incusGuest{}
	for _, g := range guests {
		byID[g.id] = g
	}
	var xs []invExpect
	seen := map[string]bool{}
	for i, e := range m.Expectations {
		if e.Spread != "hosts" || len(e.Members) < 2 {
			continue
		}
		var gs []incusGuest
		for _, mem := range e.Members {
			g, ok := byID[mem]
			if !ok {
				gs = nil
				break
			}
			gs = append(gs, g)
		}
		if gs == nil {
			continue // names something that is not a guest of this cluster: not read yet
		}
		sort.Slice(gs, func(a, b int) bool { return gs[a].id < gs[b].id })
		names := make([]string, len(gs))
		for j, g := range gs {
			names[j] = g.id
		}
		key := strings.Join(names, "+")
		if seen[key] {
			continue
		}
		seen[key] = true
		xs = append(xs, invExpect{check: "spread", key: key, expected: "different members", path: fmt.Sprintf("expectations[%d]", i),
			closer: CloserAgent, files: []string{IncusInstancesFile},
			judge: func(d *invDocs) (string, string, error) {
				ins, err := d.entries(IncusInstancesFile, "name", false)
				if err != nil {
					return "", "", err
				}
				var obs []string
				at := map[string][]string{}
				unplaced := false
				for _, g := range gs {
					inst, ok := ins[g.instance]
					loc, _ := inst["location"].(string)
					if !ok || loc == "" || loc == "none" {
						unplaced = true
						obs = append(obs, g.id+"@?")
						continue
					}
					obs = append(obs, g.id+"@"+loc)
					at[loc] = append(at[loc], g.id)
				}
				text := strings.Join(obs, ", ")
				for _, l := range at {
					if len(l) > 1 {
						return StatusDiffers, text, nil
					}
				}
				if unplaced {
					return StatusUnobserved, text, nil
				}
				return StatusOK, text, nil
			}})
	}
	return xs
}

// incusGuestExpects is the state and type expectation of each guest, from instances.json.
// host is "" for a cluster member's guests; for a standalone host it is the host's ID, and a
// guest that its own host does not list but another declared host's usable capture does is
// `differs` (on the wrong host), not `missing`. The default expectation of a standalone host's
// guest is running: the design holds that it is running unless it says stopped or any.
func incusGuestExpects(in *Input, host string, guests []incusGuest, defaultRunning bool) ([]invExpect, map[string]bool) {
	var xs []invExpect
	known := map[string]bool{}
	for _, g := range guests {
		g := g
		known[g.instance] = true
		gpath := "guests." + g.id
		exp := g.expect
		if exp == "" {
			exp = "any"
			if defaultRunning {
				exp = "running"
			}
		}
		absent := func(d *invDocs) (string, string) {
			if host != "" {
				if other := incusElsewhere(in, host, g.instance); other != "" {
					return StatusDiffers, "on " + other
				}
			}
			return StatusMissing, "absent"
		}
		xs = append(xs, invExpect{check: "state", key: g.id, unverified: g.unverified, expected: exp, path: gpath + ".expect", closer: CloserAgent,
			files: []string{IncusInstancesFile},
			judge: func(d *invDocs) (string, string, error) {
				ins, err := d.entries(IncusInstancesFile, "name", false)
				if err != nil {
					return "", "", err
				}
				inst, ok := ins[g.instance]
				if !ok {
					st, o := absent(d)
					return st, o, nil
				}
				st, _ := inst["status"].(string)
				if st == "" {
					return "", "", fmt.Errorf("%s: instance %q has no status", IncusInstancesFile, g.instance)
				}
				st = lower(st)
				if exp != "any" && st != exp {
					return StatusDiffers, st, nil
				}
				return StatusOK, st, nil
			}})
		xs = append(xs, invExpect{check: "type", key: g.id, unverified: g.unverified, expected: g.typ, path: gpath + ".kind", closer: CloserPerson,
			files: []string{IncusInstancesFile},
			judge: func(d *invDocs) (string, string, error) {
				ins, err := d.entries(IncusInstancesFile, "name", false)
				if err != nil {
					return "", "", err
				}
				inst, ok := ins[g.instance]
				if !ok {
					st, o := absent(d)
					return st, o, nil
				}
				t, _ := inst["type"].(string)
				if t == "" {
					return "", "", fmt.Errorf("%s: instance %q has no type", IncusInstancesFile, g.instance)
				}
				if t != g.typ {
					return StatusDiffers, t, nil
				}
				return StatusOK, t, nil
			}})
		if g.autostart != nil {
			want := *g.autostart
			xs = append(xs, invExpect{check: "autostart", key: g.id, unverified: g.unverified, expected: want, path: gpath + ".incus.autostart", closer: CloserAgent,
				files: []string{IncusInstancesFile},
				judge: func(d *invDocs) (string, string, error) {
					got, has, st, o, err := incusConfigValue(d, g, "boot.autostart", absent)
					if err != nil || st != "" {
						return st, o, err
					}
					if want == manifest.IncusUnset || !has {
						return incusUnsetJudge(want, got, has)
					}
					gb, ok := incusBool(got)
					if !ok {
						return "", "", fmt.Errorf("%s: instance %q boot.autostart %q is not an Incus boolean", IncusInstancesFile, g.instance, got)
					}
					wb, _ := incusBool(want)
					if gb != wb {
						return StatusDiffers, got, nil
					}
					return StatusOK, got, nil
				}})
		}
		if g.memory != nil {
			want := *g.memory
			xs = append(xs, invExpect{check: "memory", key: g.id, unverified: g.unverified, expected: want, path: gpath + ".incus.memory", closer: CloserAgent,
				files: []string{IncusInstancesFile},
				judge: func(d *invDocs) (string, string, error) {
					got, has, st, o, err := incusConfigValue(d, g, "limits.memory", absent)
					if err != nil || st != "" {
						return st, o, err
					}
					if want == manifest.IncusUnset || !has {
						return incusUnsetJudge(want, got, has)
					}
					gn, gpct, err := manifest.ParseIncusMemory(got)
					if err != nil {
						return "", "", fmt.Errorf("%s: instance %q limits.memory %q is not an Incus size", IncusInstancesFile, g.instance, got)
					}
					wn, wpct, err := manifest.ParseIncusMemory(want)
					if err != nil {
						return "", "", fmt.Errorf("design memory %q is not an Incus size", want)
					}
					if gn == wn && gpct == wpct {
						return StatusOK, got, nil
					}
					return StatusDiffers, got, nil
				}})
		}
	}
	return xs, known
}

// incusUnsetJudge: the design says unset, or the instance does not have the key while the
// design wants a value. A key that is set shows as written; one that is not shows as unset.
func incusUnsetJudge(want, got string, has bool) (string, string, error) {
	switch {
	case !has && want == manifest.IncusUnset:
		return StatusOK, "unset", nil
	case !has:
		return StatusDiffers, "unset", nil
	}
	return StatusDiffers, got, nil
}

// incusConfigValue reads one key of the instance's expanded_config (profiles included). A
// non-empty status is the finding already (the instance is absent). expanded_config missing,
// null or not an object is an error (unreadable): it is never read as "the key is unset". An
// empty object is readable and holds no key. A key whose value is not a string is unreadable.
func incusConfigValue(d *invDocs, g incusGuest, key string, absent func(*invDocs) (string, string)) (value string, has bool, status, observed string, err error) {
	ins, err := d.entries(IncusInstancesFile, "name", false)
	if err != nil {
		return "", false, "", "", err
	}
	inst, ok := ins[g.instance]
	if !ok {
		st, o := absent(d)
		return "", false, st, o, nil
	}
	cfg, ok := inst["expanded_config"].(map[string]any)
	if !ok {
		return "", false, "", "", fmt.Errorf("%s: instance %q has no expanded_config object", IncusInstancesFile, g.instance)
	}
	v, has := cfg[key]
	if !has {
		return "", false, "", "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", false, "", "", fmt.Errorf("%s: instance %q %s is not a string", IncusInstancesFile, g.instance, key)
	}
	return s, true, "", "", nil
}

// incusBool reads an Incus boolean: true, false, 1, 0, yes, no, on, off, any case.
func incusBool(s string) (val, ok bool) {
	switch strings.ToLower(s) {
	case "true", "1", "yes", "on":
		return true, true
	case "false", "0", "no", "off":
		return false, true
	}
	return false, false
}

// incusElsewhere names the declared standalone host, other than host, whose fresh, readable
// capture lists the instance. A missing, stale, partial or unreadable capture of another host
// proves nothing, so it names none.
func incusElsewhere(in *Input, host, instance string) string {
	for _, id := range sortedKeys(in.Design.Site.Devices) {
		other := in.Design.Site.Devices[id].Incus
		if id == host || other == nil {
			continue
		}
		cp, have := lookupCapture(in, IncusKind, id)
		if _, _, fr, _, ok := captureGate(in, cp, have, incusFreshness(in, cp)); !ok || fr != Fresh {
			continue
		}
		if cp.Source != other.Project {
			continue // a capture of another project says nothing about this host's project
		}
		ins, err := newInvDocs(in, cp).entries(IncusInstancesFile, "name", false)
		if err != nil {
			continue
		}
		if _, ok := ins[instance]; ok {
			return id
		}
	}
	return ""
}

// incusHost: a standalone Incus host (a device with an incus block, not in a cluster). It has no
// members, no spread and no `cluster list`: the capture is `incus list` of the project. Its
// guests are the instances it should list, by the `instance` match.
func incusHost(in *Input, id string, dev manifest.Device) []Finding {
	m := in.Design.Site
	base := "devices." + id
	cp, have := lookupCapture(in, IncusKind, id)
	var guests []incusGuest
	for _, gid := range sortedKeys(m.Guests) {
		g := m.Guests[gid]
		if g.In != id {
			continue
		}
		guests = append(guests, incusGuest{gid, g.Match[manifest.HostGuestLabel], g.Expect.State, manifest.IncusType(g.Kind), g.Unverified != "", incusAutostart(g), incusMemory(g)})
	}
	xs := []invExpect{{check: "present", expected: dev.Incus.Project, path: base + ".incus.project", closer: CloserPerson,
		files: []string{IncusInstancesFile},
		judge: func(d *invDocs) (string, string, error) {
			if _, err := d.entries(IncusInstancesFile, "name", false); err != nil {
				return "", "", err
			}
			if d.cp.Source == "" {
				return "", "", fmt.Errorf("capture.json has no source")
			}
			if d.cp.Source != dev.Incus.Project {
				return StatusDiffers, d.cp.Source, nil
			}
			return StatusOK, dev.Incus.Project, nil
		}}}
	gxs, known := incusGuestExpects(in, id, guests, true)
	xs = append(xs, gxs...)
	// An instance the design lacks is drift (differs) on a full host, listed only (unexpected)
	// on a scope: declared host. Only a readable capture gets to the extras, so scope never
	// turns missing or stale evidence into a pass.
	extraStatus := StatusDiffers
	if dev.Incus.Scope == manifest.ScopeDeclared {
		extraStatus = StatusUnexpected
	}
	xs = append(xs, dynamicExtras(in, cp, have, IncusInstancesFile, "instance", base, nil, extraStatus,
		func(d *invDocs) ([]string, map[string]string, error) {
			ins, err := d.entries(IncusInstancesFile, "name", false)
			if err != nil {
				return nil, nil, err
			}
			var extra []string
			obs := map[string]string{}
			for n, inst := range ins {
				st, _ := inst["status"].(string)
				obs[n] = lower(st)
				if !known[n] {
					extra = append(extra, n)
				}
			}
			return extra, obs, nil
		})...)
	return runInventory(in, "incus", id, dev.Unverified != "", cp, have, incusFreshness(in, cp), xs)
}
