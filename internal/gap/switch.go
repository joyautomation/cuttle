package gap

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/joyautomation/reef/internal/manifest"
	"github.com/joyautomation/reef/internal/swconf"
)

type switchCheck struct{}

func (switchCheck) Layer() string       { return "switch" }
func (switchCheck) CaptureKind() string { return "running-config/<os>/v1" }

func switchKind(os string) string { return "running-config/" + os + "/v1" }

func switchFreshness(in *Input, cp Capture) string {
	if cp.TakenAt.IsZero() {
		return None
	}
	return freshness(in.At, cp.TakenAt, in.MaxAge.runningConfig())
}

func (switchCheck) Run(in *Input) []Finding {
	m := in.Design.Site
	var out []Finding
	declared := map[string]string{} // the kind that is read, by escaped target
	kinds := map[string]int{}       // by target: how many findings are called present
	for _, id := range sortedDeviceIDs(m) {
		d := m.Devices[id]
		if d.Switch == nil {
			continue
		}
		declared[EscapeSegment(id)] = switchKind(d.Switch.OS)
		kinds[EscapeSegment(id)]++
		out = append(out, switchDevice(in, id, d)...)
	}
	strays := unexpectedTargets(in, func(k string) bool { return strings.HasPrefix(k, "running-config/") },
		func(k, t string) bool {
			read := declared[EscapeSegment(t)]
			return read != "" && (k == read || otherVersion(k, read)) // another version is the switch's own evidence
		})
	for _, cp := range strays {
		kinds[EscapeSegment(cp.FolderTarget)]++
	}
	for _, cp := range strays {
		key := ""
		if kinds[EscapeSegment(cp.FolderTarget)] > 1 {
			key = cp.FolderKind // one target under two kinds: each has an ID of its own
		}
		out = append(out, mk("switch", cp.FolderTarget, "present", key, StatusUnexpected, switchFreshness(in, cp),
			"", "capture of a target the design does not declare", nil,
			[]Evidence{{File: cp.Envelope(), TakenAt: ts(cp.TakenAt)}}, nil, CloserPerson))
	}
	return out
}

// ConfigBlocks parses a running-config and indexes its blocks as the switch check does: by
// escaped header (the last segment of a config finding's ID), a header that appears twice
// merged. The switch provider reads blocks through it, so it and the gap report never
// disagree about what a block holds.
func ConfigBlocks(text string) map[string]swconf.Block { return blockMap(swconf.Parse(text)) }

// blockMap indexes blocks by escaped header. A header that appears twice (or two that escape
// alike) is merged, lines united.
func blockMap(bs []swconf.Block) map[string]swconf.Block {
	out := map[string]swconf.Block{}
	lines := map[string]map[string]bool{} // of the headers that came more than once
	for _, b := range bs {
		k := EscapeSegment(b.Header)
		prev, ok := out[k]
		if !ok {
			out[k] = b
			continue
		}
		if lines[k] == nil {
			lines[k] = map[string]bool{}
			for _, l := range prev.Lines {
				lines[k][l] = true
			}
		}
		for _, l := range b.Lines {
			lines[k][l] = true
		}
	}
	for k, set := range lines {
		b := out[k]
		b.Lines = sortedMapKeys(set)
		out[k] = b
	}
	return out
}

func joinLines(ls []string) string { return strings.Join(ls, "; ") }

func switchDevice(in *Input, id string, d manifest.Device) []Finding {
	sw := d.Switch
	kind := switchKind(sw.OS)
	tests := testsCovering(in.Design, id)
	cp, have := lookupCapture(in, kind, id)
	base := "devices." + id + ".switch"
	status0, obs0, fr0, ev0, readable := captureGate(in, cp, have, switchFreshness(in, cp))
	var out []Finding
	add := func(check, key, status, fr, exp, obs, path string, ev []Evidence, closer string) {
		if d.Unverified != "" {
			status = StatusUnverified
		}
		out = append(out, mk("switch", id, check, key, status, fr, exp, obs, &DesignRef{File: "site.yaml", Path: path}, ev, tests, closer))
	}
	fileEv := func(names ...string) []Evidence {
		var ev []Evidence
		for _, n := range names {
			ev = append(ev, Evidence{File: cp.Dir + "/" + n, TakenAt: ts(cp.TakenAt)})
		}
		return ev
	}
	read := func(name string) (string, error) {
		raw, err := in.Captures.ReadFile(cp, name)
		return string(raw), err
	}

	// present
	if !readable {
		add("present", "", status0, fr0, sw.Mgmt, obs0, base, ev0, CloserPerson)
	} else if _, err := read("running-config.txt"); err != nil {
		add("present", "", StatusUnreadable, fr0, "answers", err.Error(), base, fileEv("running-config.txt"), CloserPerson)
	} else if sw.Mgmt != "" && cp.Source == "" {
		add("present", "", StatusUnreadable, fr0, sw.Mgmt, "capture.json has no source", base+".mgmt", fileEv("running-config.txt"), CloserPerson)
	} else if sw.Mgmt != "" && !sameAddr(cp.Source, sw.Mgmt) {
		add("present", "", StatusDiffers, fr0, sw.Mgmt, cp.Source, base+".mgmt", fileEv("running-config.txt"), CloserPerson)
	} else {
		exp := "answers"
		if sw.Mgmt != "" {
			exp = sw.Mgmt
		}
		add("present", "", StatusOK, fr0, exp, exp, base, fileEv("running-config.txt"), CloserPerson)
	}
	// firmware
	if sw.Firmware != "" {
		p := base + ".firmware"
		switch {
		case !readable:
			add("firmware", "", status0, fr0, sw.Firmware, obs0, p, ev0, CloserTool)
		default:
			txt, err := read("version.txt")
			v, found := swconf.Version(txt)
			switch {
			case err != nil:
				add("firmware", "", StatusUnreadable, fr0, sw.Firmware, err.Error(), p, fileEv("version.txt"), CloserTool)
			case !found:
				add("firmware", "", StatusMissing, fr0, sw.Firmware, "absent", p, fileEv("version.txt"), CloserTool)
			case v != sw.Firmware:
				add("firmware", "", StatusDiffers, fr0, sw.Firmware, v, p, fileEv("version.txt"), CloserTool)
			default:
				add("firmware", "", StatusOK, fr0, sw.Firmware, v, p, fileEv("version.txt"), CloserTool)
			}
		}
	}
	// config blocks
	want, hasTemplate := in.Design.SwitchConfig[id]
	if !hasTemplate {
		return out
	}
	p := base + ".config"
	wantBlocks := swconf.Parse(want)
	if sw.OS == "lantronix-webstax" {
		// The template may write the vendor's own list form: expand it as the running side is.
		wantBlocks, _ = expandVlanLists(wantBlocks) // an invalid list was refused at load (invalidVlanLists)
	}
	desired := blockMap(wantBlocks)
	keys := sortedBlockKeys(desired)
	if !readable {
		for _, k := range keys {
			add("config", desired[k].Header, status0, fr0, joinLines(desired[k].Lines), obs0, p, ev0, CloserTool)
		}
		return out
	}
	txt, err := read("running-config.txt")
	if err != nil {
		for _, k := range keys {
			add("config", desired[k].Header, StatusUnreadable, fr0, joinLines(desired[k].Lines), err.Error(), p, fileEv("running-config.txt"), CloserTool)
		}
		return out
	}
	runBlocks := swconf.Parse(txt)
	via := map[string]string{}
	if sw.OS == "lantronix-webstax" {
		runBlocks, via = expandVlanLists(runBlocks)
	}
	running := blockMap(runBlocks)
	for _, k := range keys {
		w := desired[k]
		r, ok := running[k]
		switch {
		case !ok:
			add("config", w.Header, StatusMissing, fr0, joinLines(w.Lines), "absent", p, fileEv("running-config.txt"), CloserTool)
		case joinLines(r.Lines) != joinLines(w.Lines):
			obs := joinLines(r.Lines)
			if l, listed := via[k]; listed {
				// The VLAN is there, but only through a list line that carries no name.
				if obs == "" {
					obs = "absent"
				}
				obs += fmt.Sprintf(" (VLAN is present via %q)", shorten(l, maxFieldLen))
			}
			add("config", w.Header, StatusDiffers, fr0, joinLines(w.Lines), obs, p, fileEv("running-config.txt"), CloserTool)
		default:
			add("config", w.Header, StatusOK, fr0, joinLines(w.Lines), joinLines(r.Lines), p, fileEv("running-config.txt"), CloserTool)
		}
	}
	// A block the design lacks on a declared switch is drift (`differs`), unless the switch is
	// scope: declared, where it is listed as `unexpected` (not open). Only a readable, parsed
	// capture gets here: absent, unreachable or unreadable evidence returned above.
	for _, k := range sortedBlockKeys(running) {
		if _, ok := desired[k]; ok {
			continue
		}
		extra := StatusDiffers
		if sw.Scope == manifest.ScopeDeclared {
			extra = StatusUnexpected
		}
		add("config", running[k].Header, extra, fr0, "", fmt.Sprintf("%s: %s", running[k].Header, joinLines(running[k].Lines)), p, fileEv("running-config.txt"), CloserTool)
	}
	return out
}

func sortedBlockKeys(m map[string]swconf.Block) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// expandVlanLists turns a WebStaX list or range line (`vlan 1,20,30`, `vlan 1-3,10`) into
// one empty `vlan N` block per VLAN it names, merged into any block the running config also
// has for that VLAN, so a declared VLAN carried by a list counts as present. The list line
// carries no names: a declared name that no `vlan N` block supplies still differs. via maps
// the escaped header of a VLAN known only through a list to that list line. A list that does
// not parse (a bad id, a reversed range) stays one block and is never read as membership.
//
// Only so many lines are made of a whole config, as a short list can name every VLAN many times. A list past
// that isn't read either.
func expandVlanLists(bs []swconf.Block) ([]swconf.Block, map[string]string) {
	via := map[string]string{}
	var out []swconf.Block
	own := map[string]bool{} // escaped headers with their own `vlan N` block
	for _, b := range bs {
		if f := strings.Fields(b.Header); len(f) == 2 && f[0] == "vlan" && !isVlanList(f[1]) {
			own[EscapeSegment(b.Header)] = true
		}
	}
	left := maxVlanLines
	for _, b := range bs {
		ids, isList := vlanList(b, &left)
		if !isList || ids == nil {
			out = append(out, b)
			continue
		}
		for _, id := range ids {
			h := fmt.Sprintf("vlan %d", id)
			out = append(out, swconf.Block{Header: h, Lines: append([]string(nil), b.Lines...)})
			if !own[EscapeSegment(h)] {
				via[EscapeSegment(h)] = b.Header
			}
		}
	}
	return out, via
}

// maxVlanLines is how many lines expandVlanLists makes: a block of its own, with some lines, for every VLAN
// that there is, and that many times over.
const maxVlanLines = 64 * 4094

// vlanList says whether b is a list of VLANs, and gives its ids, or nil when it can't be read or takes more than
// is left.
func vlanList(b swconf.Block, left *int) (ids []int, isList bool) {
	f := strings.Fields(b.Header)
	if len(f) != 2 || f[0] != "vlan" || !isVlanList(f[1]) {
		return nil, false
	}
	ids, ok := parseVlanList(f[1])
	if n := len(ids) * (1 + len(b.Lines)); !ok || n > *left {
		return nil, true
	} else {
		*left -= n
	}
	return ids, true
}

func isVlanList(s string) bool { return strings.ContainsAny(s, ",-") }

// parseVlanList gives each id once, in the order of the list.
func parseVlanList(s string) ([]int, bool) {
	var ids []int
	var seen [4095]bool
	for _, part := range strings.Split(s, ",") {
		lo, hi := part, part
		if i := strings.Index(part, "-"); i >= 0 {
			lo, hi = part[:i], part[i+1:]
		}
		if !allDigits(lo) || !allDigits(hi) {
			return nil, false
		}
		a, errA := strconv.Atoi(lo)
		b, errB := strconv.Atoi(hi)
		if errA != nil || errB != nil || a < 1 || b > 4094 || a > b {
			return nil, false
		}
		for v := a; v <= b; v++ {
			if !seen[v] {
				seen[v] = true
				ids = append(ids, v)
			}
		}
	}
	return ids, len(ids) > 0
}

// allDigits: ASCII digits only, so "+5" and "007" never parse as ids (Atoi takes both).
func allDigits(s string) bool {
	if s == "" || (len(s) > 1 && s[0] == '0') { // no leading zeros: the switch never prints them
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// invalidVlanLists names the `vlan` list-like headers that expandVlanLists doesn't read. In
// a rendered template they are a design error: the same literal line on the switch would
// otherwise match and pass.
func invalidVlanLists(bs []swconf.Block) []string {
	var bad []string
	left := maxVlanLines
	for _, b := range bs {
		if ids, isList := vlanList(b, &left); isList && ids == nil {
			bad = append(bad, b.Header)
		}
	}
	return bad
}
