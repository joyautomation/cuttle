package gap

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"
)

// captureGate decides whether a capture can be compared at all. ok is true when it can (the
// outcome is "ok" and the capture is readable); otherwise status, observed, fresh and evidence
// are what every finding of that entity gets: no capture is unobserved; an unreadable capture
// is unreadable, never the older ok; an unreachable, partial or error outcome is unreachable.
// A stand-in's answer is the design's own state, so it counts only on the virtual lab site, for every
// layer: anywhere else it is unobserved, whatever it shows.
// fr is the freshness the caller computed from the capture's time and its maximum age.
func captureGate(in *Input, cp Capture, have bool, fr string) (status, observed, fresh string, ev []Evidence, ok bool) {
	capEv := []Evidence{{File: cp.Envelope(), TakenAt: ts(cp.TakenAt)}}
	switch {
	case !have:
		return StatusUnobserved, "no capture", None, nil, false
	case cp.Err != nil:
		return StatusUnreadable, cp.Err.Error(), fr, capEv, false
	case cp.Outcome == "ok" && cp.StandIn && !isLabSite(in):
		return StatusUnobserved, "capture is from a stand-in, which counts only on the virtual lab site", fr, capEv, false
	case cp.Outcome == "ok":
		return "", "", fr, nil, true
	case cp.Outcome == "unreachable" || cp.Outcome == "partial" || cp.Outcome == "error":
		// The outcome only: the collector's error text can carry URLs or credentials.
		return StatusUnreachable, cp.Outcome, fr, capEv, false
	}
	return StatusUnreadable, fmt.Sprintf("unknown outcome %q", cp.Outcome), fr, capEv, false
}

// kindFamily is a kind without its version, in lower case: redfish-inventory for redfish-inventory/v1.
func kindFamily(kind string) string {
	if parts := strings.Split(kind, "/"); versionAt(parts) == len(parts)-1 {
		kind = strings.Join(parts[:len(parts)-1], "/")
	}
	return strings.ToLower(kind)
}

// otherVersion says whether kind is read, a kind that a check reads, in another version or spelling, or with
// something else in the version's place, or nothing.
func otherVersion(kind, read string) bool {
	family := kindFamily(read)
	rest, ok := strings.CutPrefix(strings.ToLower(kind), family)
	return ok && kind != read && (rest == "" || rest[0] == '/' && !strings.Contains(rest[1:], "/"))
}

// lookupCapture finds the newest capture of a kind for a design entity. Folder names are
// matched case-insensitively and every match competes, so newer bad evidence under node1/ or
// NODE1/ wins over an older good capture under the other spelling. So does a capture in another version of the
// kind: what it holds can't be read here, so it is unreadable. Of two of one time, one that is
// unreadable counts before one that isn't.
func lookupCapture(in *Input, kind, id string) (Capture, bool) {
	var best Capture
	have := false
	for _, c := range in.Captures.All() {
		other := otherVersion(c.FolderKind, kind)
		if c.FolderKind != kind && !other || !strings.EqualFold(c.FolderTarget, id) {
			continue
		}
		if other {
			c.Err = fmt.Errorf("the newest capture is a %s one, which this version can't read: it reads %s", c.FolderKind, kind)
		}
		newer := newerCapture(c, best)
		if bad := c.Err != nil; c.TakenAt.Equal(best.TakenAt) && bad != (best.Err != nil) {
			newer = bad
		}
		if !have || newer {
			best, have = c, true
		}
	}
	return best, have
}

// unexpectedTargets lists, for captures whose kind matches, one capture per escaped kind and target
// (the newest) for targets the design does not declare.
func unexpectedTargets(in *Input, match func(kind string) bool, declared func(kind, target string) bool) []Capture {
	best := map[string]Capture{}
	for _, c := range in.Captures.All() {
		if !match(c.FolderKind) || declared(c.FolderKind, c.FolderTarget) {
			continue
		}
		k := EscapeSegment(c.FolderKind) + "\x00" + EscapeSegment(c.FolderTarget)
		if prev, ok := best[k]; !ok || newerCapture(c, prev) {
			best[k] = c
		}
	}
	keys := make([]string, 0, len(best))
	for k := range best {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]Capture, 0, len(keys))
	for _, k := range keys {
		out = append(out, best[k])
	}
	return out
}

// sameAddr compares two addresses, as IPs when both parse, else as text.
func sameAddr(a, b string) bool {
	x, e1 := netip.ParseAddr(a)
	y, e2 := netip.ParseAddr(b)
	if e1 == nil && e2 == nil {
		return x == y
	}
	return a == b
}
