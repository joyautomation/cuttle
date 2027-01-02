package manifest

import (
	"net/netip"
	"strings"
)

// The virtual site's marks. One definition here, so internal/gap (which
// must stay pure and cannot import the lab's code) and the lab agree on what the virtual site is.
var labSubnet = netip.MustParsePrefix("10.99.0.0/16")

// InLabSubnet reports whether a is inside the virtual site's 10.99.0.0/16.
func InLabSubnet(a netip.Addr) bool { return labSubnet.Contains(a) }

// LabSerialPrefix starts every serial of the virtual site's BMCs.
const LabSerialPrefix = "SIM-"

// IsLabSerial reports whether a BMC serial is one of the virtual site's: LabSerialPrefix, then
// one or more upper-case letters, digits and dashes, starting with a letter or digit.
func IsLabSerial(s string) bool {
	rest, ok := strings.CutPrefix(s, LabSerialPrefix)
	if !ok || rest == "" || rest[0] == '-' {
		return false
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// IsLabSite reports whether the whole design is the virtual site's. It follows the guards of
// reef apply (IsLabTarget, IsLabSwitch): a BMC is the lab's when its
// address is inside 10.99.0.0/16 AND its serial is a lab serial; a switch when its mgmt address
// is inside it AND its pinned host key is the lab's key for that switch. 10.99.0.0/16 alone is
// ordinary private space a real site may use. A PLC has no second mark, so its address must be
// inside the subnet, and a design counts only if it also holds at least one BMC or switch with
// both marks: a PLC-only design is never the virtual site. Every device must pass, so one real
// device makes the whole design not the lab's.
func IsLabSite(m *Manifest) bool {
	if m == nil || len(m.Devices) == 0 {
		return false
	}
	in := func(s string) bool {
		a, err := netip.ParseAddr(s)
		return err == nil && a.Is4() && labSubnet.Contains(a) && a.String() == s
	}
	marked := false
	for id, d := range m.Devices {
		if d.BMC != nil {
			if !in(d.BMC.Addr) || !IsLabSerial(d.BMC.Serial) {
				return false
			}
			marked = true
		}
		if d.Switch != nil {
			if !in(d.Switch.Mgmt) || d.Switch.HostKey != LabSwitchHostKey(id) {
				return false
			}
			marked = true
		}
		if d.PLC != nil && !in(d.PLC.Addr) {
			return false
		}
	}
	return marked
}
