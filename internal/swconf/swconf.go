// Package swconf renders a switch's desired running-config from the design: the hand-written
// template plus the intent in site.yaml. Both the gap check (what is expected) and the lab
// stand-in (what a healthy switch shows) use it, so there is one renderer and no copy that can
// drift. It is pure: text in, text out.
package swconf

import (
	"bytes"
	"sort"
	"strconv"
	"strings"
	"text/template"

	"github.com/joyautomation/reef/internal/manifest"
)

// VLAN is one VLAN as the template sees it.
type VLAN struct {
	ID   int
	Name string
}

// Port is one port as the template sees it. Allowed is the trunk's VLAN list, "10,20,99".
type Port struct {
	Name, Mode, Allowed string
	VLAN                int
}

// Data is what a switch template is executed with.
type Data struct {
	Hostname string
	VLANs    []VLAN
	Ports    []Port
	Mgmt     string
}

// FromIntent builds the template data from a design's switch block: VLANs and ports sorted
// by ID and name, so the output is deterministic.
func FromIntent(name string, sw *manifest.Switch) Data {
	d := Data{Hostname: name, Mgmt: sw.Mgmt}
	for id, n := range sw.Vlans {
		d.VLANs = append(d.VLANs, VLAN{id, n})
	}
	sort.Slice(d.VLANs, func(i, j int) bool { return d.VLANs[i].ID < d.VLANs[j].ID })
	for n, p := range sw.Ports {
		ids := make([]string, len(p.Vlans))
		for i, v := range p.Vlans {
			ids[i] = strconv.Itoa(v)
		}
		d.Ports = append(d.Ports, Port{Name: n, Mode: p.Mode, Allowed: strings.Join(ids, ","), VLAN: p.Vlan})
	}
	sort.Slice(d.Ports, func(i, j int) bool { return d.Ports[i].Name < d.Ports[j].Name })
	return d
}

// Render executes a template. An unknown field is an error, never an empty string.
func Render(tmpl string, d Data) (string, error) {
	tm, err := template.New("switch").Option("missingkey=error").Parse(tmpl)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	if err := tm.Execute(&b, d); err != nil {
		return "", err
	}
	return b.String(), nil
}

// Block is one top-level section of a running-config: its header line and the set of lines
// under it (trimmed, secrets redacted).
type Block struct {
	Header string
	Lines  []string // sorted, de-duplicated
}

// Parse splits a running-config into blocks. Comment lines ("!"), the "Building configuration..." line WebStaX prints first, the closing "end" and a
// top-level "exit" (which only closes a block, as in an ERPS section) are dropped, a block ends at the next top-level line, and a line that carries a secret has its
// value replaced. A top-level line with nothing under it is a block with no lines.
func Parse(text string) []Block {
	var blocks []Block
	var cur *Block
	set := map[string]bool{}
	flush := func() {
		if cur == nil {
			return
		}
		for l := range set {
			cur.Lines = append(cur.Lines, l)
		}
		sort.Strings(cur.Lines)
		blocks = append(blocks, *cur)
		cur, set = nil, map[string]bool{}
	}
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimRight(raw, " \t")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "!") {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' {
			flush()
			if trimmed == "end" || trimmed == "exit" || strings.HasPrefix(trimmed, "Building configuration") {
				continue
			}
			cur = &Block{Header: Redact(trimmed)}
			continue
		}
		if cur == nil {
			continue // an indented line before any header belongs to nothing
		}
		set[Redact(trimmed)] = true
	}
	flush()
	return blocks
}

// RedactConfig redacts a whole running-config line by line with Redact, keeping each line's
// indentation, comments and blank lines. Parse redacts again on both sides of a comparison;
// Redact is idempotent, so a redacted capture compares exactly as a raw one does.
func RedactConfig(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "!") {
			continue
		}
		cr := ""
		if strings.HasSuffix(l, "\r") {
			cr = "\r"
		}
		lines[i] = l[:len(l)-len(strings.TrimLeft(l, " \t"))] + Redact(t) + cr
	}
	return strings.Join(lines, "\n")
}

// isSecretWord reports whether a token names a secret: it contains password, secret,
// community, key, psk or token, or ends in -hash.
func isSecretWord(w string) bool {
	w = strings.ToLower(w)
	for _, s := range []string{"password", "secret", "community", "key", "psk", "token"} {
		if strings.Contains(w, s) {
			return true
		}
	}
	return strings.HasSuffix(w, "-hash")
}

// Redact replaces the value after a secret word with <redacted>, so a password hash, an SNMP
// community or a pre-shared key never reaches a finding or a finding ID. `k=v` tokens are
// redacted in place. `snmp-server host ADDR` keeps the address and redacts the rest; `snmp-server user NAME
// GROUP` keeps both and redacts from `auth`/`priv` on. `key chain NAME` is a name, not a secret, and is kept.
func Redact(line string) string {
	f := strings.Fields(line)
	if len(f) >= 3 && strings.EqualFold(f[0], "snmp-server") {
		switch strings.ToLower(f[1]) {
		case "host":
			// keep the target address (f[2]); what follows can hold the community
			if len(f) == 3 {
				return strings.Join(f, " ")
			}
			return strings.Join(append(f[:3:3], "<redacted>"), " ")
		case "user":
			for i := 3; i < len(f)-1; i++ { // after the user's name, which may itself be `sha`
				// auth/priv (FSOS) and the WebStaX forms `md5 [encrypted] SECRET`, `sha ...`, `priv des|aes ...`.
				if lw := strings.ToLower(f[i]); lw == "auth" || lw == "priv" || lw == "md5" || lw == "sha" {
					return strings.Join(append(f[:i+1:i+1], "<redacted>"), " ")
				}
			}
		}
	}
	for i, w := range f {
		if i == 0 && strings.EqualFold(w, "key") && len(f) > 1 && strings.EqualFold(f[1], "chain") {
			continue
		}
		if j := strings.Index(w, "="); j > 0 && isSecretWord(w[:j]) {
			f[i] = w[:j+1] + "<redacted>"
			continue
		}
		if isSecretWord(w) && i < len(f)-1 {
			return strings.Join(append(f[:i+1:i+1], "<redacted>"), " ")
		}
	}
	return strings.Join(f, " ")
}

// Version reads the software version from a `show version` text. It prefers the line that
// names the software ("... Software, Version X"); only if none does, the first line with a
// "Version" word.
func Version(text string) (string, bool) {
	if v, ok := webstaxVersion(text); ok {
		return v, true
	}
	lines := strings.Split(text, "\n")
	for _, softwareOnly := range []bool{true, false} {
		for _, l := range lines {
			if softwareOnly && !strings.Contains(strings.ToLower(l), "software") {
				continue
			}
			f := strings.Fields(l)
			for i, w := range f {
				if strings.EqualFold(w, "Version") && i+1 < len(f) {
					return strings.TrimRight(f[i+1], ",;"), true
				}
			}
		}
	}
	return "", false
}

// webstaxVersion reads a Lantronix WebStaX `show version`, which lists the bootloader and two
// images, each a section "Name\n----" with "Image : x (Active)" and "Version : vX" lines
// (so the first "Version" word is the bootloader's, and a ":" follows it). The version is the
// active image's.
func webstaxVersion(text string) (string, bool) {
	var active bool
	var ver string
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			if strings.HasPrefix(strings.TrimSpace(l), "----") {
				active, ver = false, ""
			}
			continue
		}
		switch strings.TrimSpace(k) {
		case "Image":
			active = strings.Contains(v, "(Active)")
			if active && ver != "" {
				return ver, true
			}
		case "Version":
			ver = strings.TrimSpace(v)
			if active && ver != "" {
				return ver, true
			}
		}
	}
	return "", false
}
