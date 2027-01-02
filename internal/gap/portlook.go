package gap

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/joyautomation/reef/internal/manifest"
)

// Parsers for the three files of a `port-look/lantronix-webstax/v1` capture. Pure: no net, no os.
// Tolerant of spacing, strict about meaning: a row or block that cannot be read is an error,
// which makes the whole capture unreadable, never a silent skip.

// PortLookKind is the capture kind of a port look.
const PortLookKind = "port-look/lantronix-webstax/v1"

// Files of a port look.
const (
	PortStatusFile = "interface-status.txt"
	PortLLDPFile   = "lldp-neighbors.txt"
)

var portMacFiles = []string{"mac-address-table-1.txt", "mac-address-table-2.txt", "mac-address-table-3.txt"}

// normPort compares port names whole, with spaces and case normalised.
func normPort(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// portState is one row of `show interface * status`: the name as printed and whether it is up.
type portState struct {
	Name string
	Up   bool
}

// parseInterfaceStatus reads `show interface * status`. The link state is the LAST column only
// (a 10G port shows 10Gfdx under Speed/Duplex while it is Down).
func parseInterfaceStatus(text string) (map[string]portState, []string, error) {
	out := map[string]portState{}
	var order []string
	header := false
	cols := 0 // fields in a row: the port's two words, then one per column of the underline
	for _, raw := range strings.Split(text, "\n") {
		l := strings.TrimSpace(raw)
		if l == "" {
			continue
		}
		if strings.Trim(l, "- ") == "" {
			if cols == 0 {
				cols = len(strings.Fields(l)) + 1
			}
			continue
		}
		if !header {
			if !strings.HasPrefix(l, "Interface") || !strings.HasSuffix(l, "Link") {
				return nil, nil, fmt.Errorf("%s: no header with a Link column", PortStatusFile)
			}
			header = true
			continue
		}
		f := strings.Fields(l)
		if cols == 0 {
			cols = 9
		}
		// A row cut short would otherwise read its speed as the link state.
		if len(f) != cols || !isPortNum(f[1]) || !isPortType(f[0]) {
			return nil, nil, fmt.Errorf("%s: a row cannot be read: %q", PortStatusFile, shorten(l, 60))
		}
		link := f[len(f)-1]
		up := false
		switch {
		case strings.EqualFold(link, "down"):
		case isSpeed(link):
			up = true
		default:
			return nil, nil, fmt.Errorf("%s: link state %q is not Down or a speed", PortStatusFile, shorten(link, 20))
		}
		name := f[0] + " " + f[1]
		k := normPort(name)
		if _, dup := out[k]; dup {
			return nil, nil, fmt.Errorf("%s: %s is listed twice", PortStatusFile, name)
		}
		out[k] = portState{Name: name, Up: up}
		order = append(order, k)
	}
	if !header || len(out) == 0 {
		return nil, nil, fmt.Errorf("%s: no ports listed", PortStatusFile)
	}
	return out, order, nil
}

func isPortType(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func isPortNum(s string) bool {
	parts := strings.Split(s, "/")
	if len(parts) < 2 {
		return false
	}
	for _, p := range parts {
		if _, err := strconv.Atoi(p); err != nil || p == "" || p[0] == '+' || p[0] == '-' {
			return false
		}
	}
	return true
}

// isSpeed: 10hdx, 100fdx, 1Gfdx, 2.5Gfdx, 10Gfdx.
func isSpeed(s string) bool {
	l := strings.ToLower(s)
	if !strings.HasSuffix(l, "fdx") && !strings.HasSuffix(l, "hdx") {
		return false
	}
	n := strings.TrimSuffix(strings.TrimSuffix(l, "fdx"), "hdx")
	n = strings.TrimSuffix(strings.TrimSuffix(n, "g"), "m")
	if n == "" {
		return false
	}
	dots := 0
	for _, c := range n {
		if c == '.' {
			dots++
		} else if c < '0' || c > '9' {
			return false
		}
	}
	return dots <= 1 && n[0] != '.' && n[len(n)-1] != '.'
}

// lldpNeighbour is what a neighbour says about itself. Only Chassis ID and Port ID are ever
// matched on; the rest of the block is never read.
type lldpNeighbour struct {
	Local, Chassis, PortID string
}

// parseLLDP reads `show lldp neighbors`. `No LLDP entries found` is a good, empty answer.
func parseLLDP(text string) ([]lldpNeighbour, error) {
	var out []lldpNeighbour
	var cur *lldpNeighbour
	var gotChassis, gotPort bool
	prevBlank := true
	seenAny, none := false, false
	flush := func() error {
		if cur == nil {
			return nil
		}
		if cur.Local == "" {
			return fmt.Errorf("%s: a neighbour block has no Local Interface", PortLLDPFile)
		}
		out = append(out, *cur)
		cur = nil
		return nil
	}
	for _, raw := range strings.Split(text, "\n") {
		l := strings.TrimSpace(raw)
		if l == "" {
			prevBlank = true
			if err := flush(); err != nil {
				return nil, err
			}
			continue
		}
		wasBlank := prevBlank
		prevBlank = false
		seenAny = true
		if strings.HasPrefix(l, "No LLDP entries found") {
			if cur != nil || len(out) > 0 || none {
				return nil, fmt.Errorf("%s: 'No LLDP entries found' among neighbours", PortLLDPFile)
			}
			none = true
			continue
		}
		i := strings.Index(l, ":")
		if i < 0 {
			return nil, fmt.Errorf("%s: a line cannot be read: %q", PortLLDPFile, shorten(l, 60))
		}
		key, val := strings.TrimSpace(l[:i]), strings.TrimSpace(l[i+1:])
		if key == "Local Interface" {
			// A neighbour's own text could carry a forged line: a new block starts only after a
			// blank line (or at the start of the file).
			if !wasBlank {
				return nil, fmt.Errorf("%s: a Local Interface line does not start a block", PortLLDPFile)
			}
			gotChassis, gotPort = false, false
			if none {
				return nil, fmt.Errorf("%s: 'No LLDP entries found' among neighbours", PortLLDPFile)
			}
			if err := flush(); err != nil {
				return nil, err
			}
			cur = &lldpNeighbour{Local: val}
			continue
		}
		if cur == nil {
			return nil, fmt.Errorf("%s: a line outside a neighbour block: %q", PortLLDPFile, shorten(l, 60))
		}
		switch key {
		case "Chassis ID":
			if gotChassis {
				return nil, fmt.Errorf("%s: Chassis ID twice in one block", PortLLDPFile)
			}
			gotChassis, cur.Chassis = true, val
		case "Port ID":
			if gotPort {
				return nil, fmt.Errorf("%s: Port ID twice in one block", PortLLDPFile)
			}
			gotPort, cur.PortID = true, val
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if !seenAny {
		return nil, fmt.Errorf("%s: empty", PortLLDPFile)
	}
	return out, nil
}

// parseMacTable reads one `show mac address-table`: normalised address -> set of normalised
// ports it was learned on. Only Dynamic rows with exactly one port are evidence; the same
// address under two VLANs on one port is one sighting. A header-only table is empty.
func parseMacTable(name, text string) (map[string]map[string]bool, error) {
	out := map[string]map[string]bool{}
	header := false
	for _, raw := range strings.Split(text, "\n") {
		l := strings.TrimSpace(raw)
		if l == "" || strings.Trim(l, "- ") == "" {
			continue
		}
		if !header {
			if !strings.HasPrefix(l, "Type") || !strings.Contains(l, "MAC Address") {
				return nil, fmt.Errorf("%s: no header", name)
			}
			header = true
			continue
		}
		f := strings.Fields(l)
		if len(f) < 4 {
			return nil, fmt.Errorf("%s: a row cannot be read: %q", name, shorten(l, 60))
		}
		typ := strings.ToLower(f[0])
		if typ != "dynamic" && typ != "static" {
			return nil, fmt.Errorf("%s: a row of type %q", name, shorten(f[0], 20))
		}
		if _, err := strconv.Atoi(f[1]); err != nil {
			return nil, fmt.Errorf("%s: VLAN %q is not a number", name, shorten(f[1], 20))
		}
		mac, ok := manifest.NormMAC(f[2])
		if !ok {
			return nil, fmt.Errorf("%s: %q is not an address", name, shorten(f[2], 24))
		}
		ports, err := parsePortGroups(f[3:])
		if err != nil {
			return nil, fmt.Errorf("%s: %v", name, err)
		}
		if typ != "dynamic" || len(ports) != 1 {
			continue
		}
		if out[mac] == nil {
			out[mac] = map[string]bool{}
		}
		out[mac][ports[0]] = true
	}
	if !header {
		return nil, fmt.Errorf("%s: empty", name)
	}
	return out, nil
}

// parsePortGroups expands `GigabitEthernet 1/4,17-19`, `CPU`, or several groups into
// normalised port names. CPU counts as a port name so a row with it is never single-port
// evidence about a front port by accident (CPU alone is one "port" named cpu).
func parsePortGroups(f []string) ([]string, error) {
	var out []string
	for i := 0; i < len(f); {
		if strings.EqualFold(f[i], "CPU") {
			out = append(out, "cpu")
			i++
			continue
		}
		if i+1 >= len(f) || !isPortType(f[i]) {
			return nil, fmt.Errorf("port column cannot be read: %q", shorten(strings.Join(f, " "), 60))
		}
		typ, spec := f[i], f[i+1]
		i += 2
		sl := strings.LastIndex(spec, "/")
		if sl < 0 {
			return nil, fmt.Errorf("port column cannot be read: %q", shorten(spec, 30))
		}
		prefix, list := spec[:sl+1], spec[sl+1:]
		for _, part := range strings.Split(strings.TrimSuffix(prefix, "/"), "/") {
			if !allDigitsPort(part) {
				return nil, fmt.Errorf("port column cannot be read: %q", shorten(spec, 30))
			}
		}
		for _, part := range strings.Split(list, ",") {
			lo, hi := part, part
			if j := strings.Index(part, "-"); j >= 0 {
				lo, hi = part[:j], part[j+1:]
			}
			a, e1 := strconv.Atoi(lo)
			b, e2 := strconv.Atoi(hi)
			if e1 != nil || e2 != nil || a > b || b-a > 256 || lo == "" || lo[0] == '+' {
				return nil, fmt.Errorf("port column cannot be read: %q", shorten(spec, 30))
			}
			for n := a; n <= b && len(out) < 2; n++ { // two are enough to know it is not one port
				out = append(out, normPort(typ+" "+prefix+strconv.Itoa(n)))
			}
		}
	}
	return out, nil
}

func shorten(s string, n int) string {
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "") + "..."
	}
	return clean(s)
}

// switchMAC reads the switch's own address from `show version`: the first non-blank line must be
// `MAC Address : xx-xx-...`. Absent or other is "no known address", never an error.
func switchMAC(text string) (string, bool) {
	for _, raw := range strings.Split(text, "\n") {
		l := strings.TrimSpace(raw)
		if l == "" {
			continue
		}
		i := strings.Index(l, ":")
		if i < 0 || strings.TrimSpace(l[:i]) != "MAC Address" {
			return "", false
		}
		return manifest.NormMAC(strings.TrimSpace(l[i+1:]))
	}
	return "", false
}

func allDigitsPort(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
