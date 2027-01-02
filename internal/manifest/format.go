package manifest

import (
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/reef/internal/yamlfile"
)

// Format is the format of a design, by the name of its format line.
type Format string

const (
	// FormatArgonaut is `argonaut: 1`: templates and the cuttle/ folder lie where the design likes.
	FormatArgonaut Format = "argonaut"
	// FormatReef is `reef: 1`: every file of the design has its place at the root of the folder.
	FormatReef Format = "reef"
)

// Format says which format the design is in. Load has seen to it that it is one of the two.
func (m *Manifest) Format() Format {
	if m.Reef == Version {
		return FormatReef
	}
	return FormatArgonaut
}

// SystemFile is where a design folder holds system.yaml: at its root, or in the folder cuttle/.
func (f Format) SystemFile() string {
	if f == FormatReef {
		return "system.yaml"
	}
	return "cuttle/system.yaml"
}

// UnitDir is where a design folder holds a unit: beside system.yaml.
func (f Format) UnitDir(unit string) string {
	return path.Join(path.Dir(f.SystemFile()), "units", unit)
}

// SiteDir is the folder of a `reef: 1` design that holds every file which the site manifest names, and nothing else.
const SiteDir = "site"

// docOf is the file as nodes.
func docOf(b []byte) (*yaml.Node, error) {
	dec, err := yamlfile.Decoder(b)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	return &doc, nil
}

// checkFormat holds the design to one format line, and one in `argonaut: 1` to the keys of that format. The structs
// are the same for both, so the decoder takes the others. What counts is that a key is there, whatever it says.
func (m *Manifest) checkFormat() error {
	x := newFields()
	_, argonaut := x.get(m.doc, "argonaut")
	_, reef := x.get(m.doc, "reef")
	switch {
	case argonaut && reef:
		return errors.New("both `argonaut:` and `reef:` are there, and a design has one format line")
	case !argonaut && !reef:
		return errors.New("no format line (`reef: 1` or `argonaut: 1`)")
	case reef && m.Reef != Version:
		return fmt.Errorf("reef: %d is not schema version %d", m.Reef, Version)
	case reef:
		return nil
	case m.Argonaut != Version:
		return fmt.Errorf("argonaut: %d is not schema version %d", m.Argonaut, Version)
	}
	var bad []string
	refuse := func(at string) { bad = append(bad, at) }
	for _, k := range []string{"networks", "instances", "units", "equipment", "flows", "tweaks"} {
		if _, ok := x.get(m.doc, k); ok {
			refuse(k)
		}
	}
	item := func(at string, n *yaml.Node) {
		for _, k := range []string{"status", "about"} {
			if _, ok := x.get(n, k); ok {
				refuse(at + "." + k)
			}
		}
	}
	for _, section := range []string{"places", "devices"} {
		s, _ := x.get(m.doc, section)
		for _, f := range x.of(s.val) {
			item(section+"."+f.key, f.val)
		}
	}
	if s, ok := x.get(m.doc, "links"); ok && s.val.Kind == yaml.SequenceNode {
		for i, n := range s.val.Content {
			item(fmt.Sprintf("links[%d]", i), n)
		}
	}
	for _, a := range m.addresses() {
		if strings.HasPrefix(a.text, "@") {
			refuse(a.at + " (an address in a network, " + strconv.Quote(a.text) + ")")
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("only a design with the format line `reef: 1` can have: %s", strings.Join(bad, ", "))
	}
	return nil
}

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
		if m.Format() == FormatReef { // in `argonaut: 1` it is a name, and no file of the design
			add(d.Profile, "devices.%s.profile", id)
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
// `reef: 1` has a list of what is in. `argonaut: 1` has one of what is out: at the root, results and
// logs (.reef), the runners' labels and texts for people and agents, and the .reef of the folder cuttle/. A file that
// the design names is in.
func (f Format) InDesign(p string, dir bool, named []string) bool {
	root, _, below := strings.Cut(p, "/")
	if f == FormatReef {
		_, in := reefRoot[root]
		return in
	}
	reefs := root == ".reef" || p == "cuttle/.reef" || strings.HasPrefix(p, "cuttle/.reef/")
	if !reefs && (below || dir || p != "runner-labels.yaml" && !strings.HasSuffix(p, ".md")) {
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
