package manifest

import (
	"fmt"
	"path"
	"strings"
)

// Format is the format of a design, by the name of its format line.
type Format string

const (
	// FormatArgonaut is `argonaut: 1`: templates and the cuttle/ folder lie where the design likes.
	FormatArgonaut Format = "argonaut"
	// FormatReef is `reef: 1`: every file of the design has its place at the root of the folder.
	FormatReef Format = "reef"
)

// NamedFile is a file that the site manifest names, and where it does.
type NamedFile struct {
	At   string // the path in the manifest
	File string // as written
}

// NamedFiles lists every file that the site manifest names, whether a check reads it or not.
func (m *Manifest) NamedFiles() []NamedFile {
	var out []NamedFile
	add := func(file, at string, args ...any) {
		if file != "" {
			out = append(out, NamedFile{At: fmt.Sprintf(at, args...), File: file})
		}
	}
	if a := m.Site.Auth; a != nil {
		if a.LDAP != nil {
			add(a.LDAP.CA, "site.auth.ldap.ca")
		}
		if a.Local != nil {
			add(a.Local.Accounts, "site.auth.local.accounts")
		}
	}
	for _, id := range sortedKeys(m.Sources) {
		add(m.Sources[id].Manifest, "sources.%s.manifest", id)
	}
	for _, id := range sortedKeys(m.Devices) {
		d := m.Devices[id]
		if d.BMC != nil && d.BMC.TLS != nil {
			add(d.BMC.TLS.CA, "devices.%s.bmc.tls.ca", id)
		}
		if d.Switch != nil {
			add(d.Switch.Config, "devices.%s.switch.config", id)
		}
	}
	if p := m.Process; p != nil {
		add(p.Symbols, "process.symbols")
		for _, name := range sortedKeys(p.Screens) {
			add(p.Screens[name].Mimic, "process.screens.%s.mimic", name)
			add(p.Screens[name].Scene, "process.screens.%s.scene", name)
		}
	}
	return out
}

// InDesign says whether the file or folder p, at any depth of the design folder, is part of the design, so that
// the design's hash covers it. named are the files that the design names.
//
// `reef: 1` has a list of what is in. `argonaut: 1` has one of what is out, all of it at the root: results and
// logs (.reef), the runners' labels and texts for people and agents. A file that the design names is in.
func (f Format) InDesign(p string, dir bool, named []string) bool {
	root, _, below := strings.Cut(p, "/")
	if f == FormatReef {
		_, in := reefRoot[root]
		return in
	}
	if root != ".reef" && (below || dir || p != "runner-labels.yaml" && !strings.HasSuffix(p, ".md")) {
		return true
	}
	for _, n := range named {
		if n = path.Clean(n); n == p || strings.HasPrefix(n, p+"/") {
			return true
		}
	}
	return false
}

// reefRoot is what a `reef: 1` design has at its root, and whether that is a folder.
var reefRoot = map[string]bool{"site.yaml": false, "tests.yaml": false, "approvers.yaml": false, "system.yaml": false, "site": true, "units": true}

// RightKind says whether what lies at p can be what the format has there: a file where it has a file, and a
// folder where it has a folder.
func (f Format) RightKind(p string, dir bool) bool {
	want, known := reefRoot[p]
	return f != FormatReef || !known || want == dir
}
