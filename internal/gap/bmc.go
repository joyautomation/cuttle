package gap

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/joyautomation/reef/internal/manifest"
)

// BMCKind is the capture kind the bmc layer reads.
const BMCKind = "redfish-inventory/v1"

type bmcCheck struct{}

func (bmcCheck) Layer() string       { return "bmc" }
func (bmcCheck) CaptureKind() string { return BMCKind }

// bmcExpect is one thing the design says about a node's BMC.
type bmcExpect struct {
	check, key, expected, path string
	closer                     string
	// read judges the capture: observed value, and whether it is absent (missing).
	read func(r *redfish) (observed string, absent bool, err error)
}

// redfish reads and caches the raw files of one capture. A file that cannot be read or
// parsed is an error for the findings that need it, and only those.
type redfish struct {
	in   *Input
	cp   Capture
	docs map[string]any
	errs map[string]error
}

func (r *redfish) doc(name string) (map[string]any, error) {
	if e, bad := r.errs[name]; bad {
		return nil, e
	}
	if d, ok := r.docs[name]; ok {
		return d.(map[string]any), nil
	}
	raw, err := r.in.Captures.ReadFile(r.cp, name)
	var m map[string]any
	if err == nil {
		if jerr := json.Unmarshal(raw, &m); jerr != nil || m == nil {
			err = fmt.Errorf("%s: not a JSON object", name)
		}
	}
	if err != nil {
		r.errs[name] = err
		return nil, err
	}
	r.docs[name] = m
	return m, nil
}

func str(m map[string]any, k string) (string, bool) {
	s, ok := m[k].(string)
	return s, ok
}

func (bmcCheck) Run(in *Input) []Finding {
	m := in.Design.Site
	var out []Finding
	declared := map[string]bool{}
	for _, id := range sortedDeviceIDs(m) {
		d := m.Devices[id]
		if d.BMC == nil {
			continue
		}
		declared[EscapeSegment(id)] = true
		out = append(out, bmcDevice(in, id, d)...)
	}
	// A capture of this kind for a target the design does not declare: told, never failed.
	for _, cp := range unexpectedTargets(in, func(k string) bool { return k == BMCKind },
		func(_, t string) bool { return declared[EscapeSegment(t)] }) {
		out = append(out, mk("bmc", cp.FolderTarget, "present", "", StatusUnexpected, bmcFreshness(in, cp),
			"", "capture of a target the design does not declare", nil,
			[]Evidence{{File: cp.Dir + "/capture.json", TakenAt: ts(cp.TakenAt)}}, nil, CloserPerson))
	}
	return out
}

func sortedDeviceIDs(m *manifest.Manifest) []string {
	ids := make([]string, 0, len(m.Devices))
	for id := range m.Devices {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func bmcFreshness(in *Input, cp Capture) string {
	if cp.TakenAt.IsZero() {
		return None
	}
	return freshness(in.At, cp.TakenAt, in.MaxAge.redfish())
}

// testsCovering lists the tests whose covers include the entity, in plan order.
func testsCovering(d *Design, entity string) []string {
	var out []string
	for _, t := range d.Tests {
		for _, c := range t.Covers {
			if strings.EqualFold(c, entity) {
				out = append(out, t.ID)
				break
			}
		}
	}
	return out
}

func expectationsOf(id string, b *manifest.BMC) []bmcExpect {
	base := "devices." + id + ".bmc"
	var xs []bmcExpect
	xs = append(xs, bmcExpect{check: "present", expected: b.Addr, path: base + ".addr", closer: CloserPerson,
		read: func(r *redfish) (string, bool, error) {
			if _, err := r.doc("Systems-1.json"); err != nil {
				return "", false, err
			}
			if r.cp.Source == "" {
				return "", false, fmt.Errorf("capture.json has no source")
			}
			if sameAddr(r.cp.Source, b.Addr) {
				return b.Addr, false, nil // equal: report the design's spelling
			}
			return r.cp.Source, false, nil
		}})
	xs = append(xs, bmcExpect{check: "serial", expected: b.Serial, path: base + ".serial", closer: CloserPerson,
		read: func(r *redfish) (string, bool, error) {
			d, err := r.doc("Systems-1.json")
			if err != nil {
				return "", false, err
			}
			v, ok := str(d, "SerialNumber")
			return v, !ok, nil
		}})
	for _, k := range sortedStrKeys(b.Firmware) {
		k := k
		xs = append(xs, bmcExpect{check: "firmware", key: k, expected: b.Firmware[k], path: base + ".firmware." + k, closer: CloserTool,
			read: func(r *redfish) (string, bool, error) {
				d, err := r.doc("FirmwareInventory.json")
				if err != nil {
					return "", false, err
				}
				members, _ := d["Members"].([]any)
				for _, mm := range members {
					mo, _ := mm.(map[string]any)
					id, _ := str(mo, "Id")
					name, _ := str(mo, "Name")
					if strings.EqualFold(id, k) || strings.EqualFold(name, k) {
						v, ok := str(mo, "Version")
						return v, !ok, nil
					}
				}
				return "", true, nil
			}})
	}
	for _, k := range sortedStrKeys(b.BIOS) {
		k := k
		xs = append(xs, bmcExpect{check: "bios", key: k, expected: b.BIOS[k], path: base + ".bios." + k, closer: CloserTool,
			read: biosAttr(k)})
	}
	if b.PowerRestore != "" {
		xs = append(xs, bmcExpect{check: "power-restore", expected: b.PowerRestore, path: base + ".power-restore", closer: CloserTool,
			read: powerRestore})
	}
	if b.NTP != nil {
		exp := joinSet(normNTP(b.NTP))
		xs = append(xs, bmcExpect{check: "ntp", expected: exp, path: base + ".ntp", closer: CloserTool,
			read: func(r *redfish) (string, bool, error) {
				d, err := r.doc("Managers-1.json")
				if err != nil {
					return "", false, err
				}
				n, _ := d["NTP"].(map[string]any)
				list, ok := n["NTPServers"].([]any)
				if !ok {
					return "", true, nil
				}
				var got []string
				for _, v := range list {
					s, ok := v.(string)
					if !ok {
						return "", false, fmt.Errorf("Managers-1.json: NTPServers has an entry that is not a string")
					}
					got = append(got, s)
				}
				return joinSet(normNTP(got)), false, nil
			}})
	}
	return xs
}

// powerRestore reads the Redfish ComputerSystem property PowerRestorePolicy from Systems-1.json.
// A BMC that keeps it as a BIOS attribute of the same name (the virtual site's) is read from
// Bios.json when Systems-1.json lacks the property.
func powerRestore(r *redfish) (string, bool, error) {
	if d, err := r.doc("Systems-1.json"); err == nil {
		if v, ok := str(d, "PowerRestorePolicy"); ok {
			return v, false, nil
		}
	}
	return biosAttr("PowerRestorePolicy")(r)
}

func biosAttr(name string) func(r *redfish) (string, bool, error) {
	return func(r *redfish) (string, bool, error) {
		d, err := r.doc("Bios.json")
		if err != nil {
			return "", false, err
		}
		attrs, _ := d["Attributes"].(map[string]any)
		v, ok := attrs[name]
		if !ok {
			return "", true, nil
		}
		switch t := v.(type) {
		case string:
			return t, false, nil
		case bool:
			return strconv.FormatBool(t), false, nil
		case float64:
			return strconv.FormatFloat(t, 'f', -1, 64), false, nil
		}
		return "", false, fmt.Errorf("Bios.json: attribute %s is not a plain value", name)
	}
}

// normNTP lower-cases and trims names so both sides of the comparison are spelled alike;
// empty entries are dropped.
func normNTP(xs []string) []string {
	var out []string
	for _, x := range xs {
		if x = strings.ToLower(strings.TrimSpace(x)); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// joinSet renders a list as a sorted, de-duplicated, comma-joined set.
func joinSet(xs []string) string {
	seen := map[string]bool{}
	var u []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			u = append(u, x)
		}
	}
	sort.Strings(u)
	return strings.Join(u, ",")
}

func sortedStrKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func bmcDevice(in *Input, id string, d manifest.Device) []Finding {
	tests := testsCovering(in.Design, id)
	cp, have := lookupCapture(in, BMCKind, id)
	var out []Finding
	r := &redfish{in: in, cp: cp, docs: map[string]any{}, errs: map[string]error{}}
	for _, x := range expectationsOf(id, d.BMC) {
		status, observed, fr := StatusOK, "", None
		var ev []Evidence
		gs, gobs, gfr, gev, readable := captureGate(cp, have, bmcFreshness(in, cp))
		switch {
		case !readable:
			status, observed, fr, ev = gs, gobs, gfr, gev
		default:
			fr = gfr
			obs, absent, err := x.read(r)
			files := evidenceFiles(x.check)
			if x.check == "power-restore" {
				if sd, e := r.doc("Systems-1.json"); e == nil {
					if _, ok := str(sd, "PowerRestorePolicy"); ok {
						files = []string{"Systems-1.json"}
					}
				}
			}
			for _, f := range files {
				ev = append(ev, Evidence{File: cp.Dir + "/" + f, TakenAt: ts(cp.TakenAt)})
			}
			switch {
			case err != nil:
				status, observed = StatusUnreadable, err.Error()
			case absent:
				status, observed = StatusMissing, "absent"
			case obs != x.expected:
				status, observed = StatusDiffers, obs
			default:
				observed = obs
			}
		}
		if d.Unverified != "" {
			status = StatusUnverified
		}
		out = append(out, mk("bmc", id, x.check, x.key, status, fr, x.expected, observed,
			&DesignRef{File: "site.yaml", Path: x.path}, ev, tests, x.closer))
	}
	return out
}

// evidenceFiles names the raw files a check reads, for the finding's evidence.
func evidenceFiles(check string) []string {
	switch check {
	case "firmware":
		return []string{"FirmwareInventory.json"}
	case "bios", "power-restore":
		return []string{"Bios.json"}
	case "ntp":
		return []string{"Managers-1.json"}
	}
	return []string{"Systems-1.json"}
}
