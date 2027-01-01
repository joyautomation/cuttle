package system

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/reef/internal/links"
	"github.com/joyautomation/reef/internal/yamlfile"
)

// This file is `reef check`: the rules across a system repo that
// naut check, which sees one unit, cannot. The input is the agent's tree, so
// every read goes through an os.Root on the export, refuses links, and is
// capped; a file that does not parse the strict way is a finding, never a
// skip.

// Finding is one problem. File is relative to the repo root; Unit is "" for
// system.yaml.
type Finding struct {
	// Warning marks advice: it does not fail the check.
	Warning bool
	// Note marks a warning that asks for no look: it was so before the change.
	Note    bool
	Unit    string
	File    string
	ID      string
	Message string
	// Reader and Owner are the units of a link whose owner lacks what is read, or has it as another type: where
	// links are on, such a link is cut. "" for any other finding.
	Reader, Owner string
}

func (f Finding) String() string {
	w := f.File
	if w == "" {
		w = f.Unit
	}
	if f.Note {
		return fmt.Sprintf("note: %s: %s: %s", w, f.ID, f.Message)
	}
	if f.Warning {
		return fmt.Sprintf("warning: %s: %s: %s", w, f.ID, f.Message)
	}
	return fmt.Sprintf("%s: %s: %s", w, f.ID, f.Message)
}

// Errors counts the findings that are not warnings.
func Errors(fs []Finding) int {
	n := 0
	for _, f := range fs {
		if !f.Warning {
			n++
		}
	}
	return n
}

// Finding IDs.
const (
	IDSchema      = "reef/system-schema"
	IDLabels      = "reef/runner-labels"
	IDUnitMissing = "reef/unit-missing"
	IDManifest    = "reef/unit-manifest"
	// IDUnassigned is a unit that the change adds and system.yaml gives to no instance.
	IDUnassigned = "reef/unit-unassigned"
	// IDRetain is a value that is marked to be kept in a unit that keeps nothing.
	IDRetain = "reef/retain-unkept"
	// IDSetpoints is a warning: the change brings a setpoint that nothing keeps, so what somebody
	// enters for it is gone at the next restart. No mark says that it was to be kept, so it can be
	// meant. Those that were so before are counted in one note.
	IDSetpoints   = "reef/setpoints-unkept"
	IDSimPath     = "reef/sim-absolute-path"
	IDSimDriver   = "reef/sim-driver"
	IDRemote      = "reef/remote-unresolved"
	IDRemoteMany  = "reef/remote-ambiguous"
	IDRemoteOther = "reef/remote-unsupported"
	// IDImport is an import that can't be looked at: it names no group or no file
	// inside the unit, or its file can't be read or used.
	IDImport = "reef/import-manifest"
	// IDUnownedInput is a warning: a tag declared role: input in a unit
	// whose nautilus.yaml has only the memory driver. Nothing owns the tag,
	// so naut check and naut test pass but naut run faults "undefined tag".
	IDUnownedInput = "reef/unowned-input"
)

const (
	maxFile     = 1 << 20 // per YAML file
	maxFindings = 100
	MaxTagFiles = 50
)

// simDrivers are the driver types a sim manifest (nautilus.yaml) may name:
// the in-memory loopback, and the runtime's own status driver. Anything that
// reaches outside the process is a field driver. An absent
// type is the memory loopback.
var simDrivers = map[string]bool{"": true, "memory": true, "runtime": true}

// pathKeys name manifest keys whose values are file paths or locations. A
// twin runs the sim manifest on the host's side of nothing: an absolute path
// there reads or writes outside the unit.
var pathKeys = map[string]bool{
	"password-file": true, "tls": true, "state-dir": true, "audit": true, "retain": true,
	"store-forward-file": true, "bdseq-file": true, "manifest": true, "tag-files": true,
	"alarm-files": true, "hmi": true, "pki-dir": true, "cert": true, "key": true, "ca": true,
	"journal": true, "path": true, "sink": true, "dsn": true, "file": true, "files": true,
	"dir": true, "socket": true, "pki": true, "program": true, "configmap": true, "wiring-files": true, "peer-tls": true, "requirements": true, "hardware": true, "static": true, "cert-file": true, "key-file": true,
	// alarms.channels: email, sms, voice and webhook each take one. It is the only file a channel names.
	"ca-file": true,
}

type checker struct {
	root     *os.Root
	findings []Finding
	warnings int // of findings
	drawn    int // of findings: errors that are faults in drawings
	// alw is for all the manifests and tag files of one check, whatever they are called.
	alw *yamlfile.Allowance
	// revert and broken say which faults of links are warnings: all (IDLinksCut), or those that were
	// there before (IDLinksBroken, LinksBefore.Broken).
	revert bool
	broken []string
	// unparsed is LinksBefore.Unparsed.
	unparsed map[string]string
}

func open(dir string) (*checker, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &checker{root: root, alw: yamlfile.NewAllowance()}, nil
}

func (c *checker) add(unit, file, id, format string, a ...any) {
	c.put(Finding{Unit: unit, File: file, ID: id, Message: clipText(fmt.Sprintf(format, a...), maxFinding)})
}

// warn is add for advice that does not fail the check.
func (c *checker) warn(unit, file, id, format string, a ...any) {
	c.put(Finding{Warning: true, Unit: unit, File: file, ID: id, Message: clipText(fmt.Sprintf(format, a...), maxFinding)})
}

// put keeps the first maxFindings errors and as many warnings, and one of each more to say that
// there were others. So no number of warnings takes the place of an error. Faults in drawings are
// counted apart, and their last line keeps their ID: a follower takes a version with them, and
// however many they are, they must not hide or look like another error.
func (c *checker) put(f Finding) {
	drawing := !f.Warning && (f.ID == IDScreenCanvas || f.ID == IDScreenPort)
	n := len(c.findings) - c.warnings - c.drawn
	switch {
	case f.Warning:
		n = c.warnings
	case drawing:
		n = c.drawn
	}
	if n > maxFindings {
		return
	}
	if n == maxFindings {
		if drawing {
			f = Finding{Unit: f.Unit, ID: f.ID, Message: "more faults in drawings not shown"}
		} else {
			f = Finding{Warning: f.Warning, Unit: f.Unit, ID: "reef/truncated", Message: "more findings not shown"}
		}
	}
	switch {
	case f.Warning:
		c.warnings++
	case drawing:
		c.drawn++
	}
	c.findings = append(c.findings, f)
}

// onlyMemory says whether nautilus.yaml names no driver but the memory
// loopback (none at all is the loopback too). A runtime or any other driver
// may own inputs, so those units are left alone.
func onlyMemory(m *yaml.Node) bool {
	var ds []*yaml.Node
	if d := get(m, "driver"); d != nil {
		ds = append(ds, d)
	}
	if l := get(m, "drivers"); l != nil {
		if l.Kind != yaml.SequenceNode {
			return false
		}
		ds = append(ds, l.Content...)
	}
	for _, d := range ds {
		if d.Kind != yaml.MappingNode {
			return false
		}
		t := get(d, "type")
		if t != nil && t.Kind != yaml.ScalarNode {
			return false
		}
		if v := strings.ToLower(scalar(t)); v != "" && v != "memory" {
			return false
		}
	}
	return true
}

func clipText(s string, n int) string {
	var b strings.Builder
	k := 0
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			continue
		}
		if k++; k > n {
			b.WriteString("…")
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Check runs the system rules on the repo at dir and returns every finding
// (none means the system is sound). An error means the check could not run
// (dir unreadable), which is a fault, not a verdict.
func Check(dir string) ([]Finding, error) { return CheckChange(dir, Change{}) }

// Change is what CheckChange has to know of a change besides the repo that it leaves.
type Change struct {
	// Added are the units that the change adds: each must be assigned, or it would run nowhere
	// and nothing would say so. Of a unit that was there before, that can be meant.
	Added []string
	// Unkept is what Unkept says of the repo before the change. What is unkept after it and
	// isn't in here fails the check. Nil: not known, and none of it fails.
	Unkept map[string]Marks
	// Links is what LinksOf says of the repo before the change. Nil: not known, and no rule goes
	// by it.
	Links *LinksBefore
	// Revert: the change is one. What is wrong with a link then is a warning (IDLinksCut), and of
	// Links only Broken counts.
	Revert bool
}

// CheckChange is Check on the repo as a change leaves it.
func CheckChange(dir string, ch Change) ([]Finding, error) {
	c, err := open(dir)
	if err != nil {
		return nil, err
	}
	defer c.root.Close()
	c.revert = ch.Revert
	if ch.Links != nil {
		c.broken, c.unparsed = ch.Links.Broken, ch.Links.Unparsed
	}
	c.checkLabels() // first: a bad system.yaml ends the check

	data, err := c.read("system.yaml")
	if err != nil {
		c.add("", "system.yaml", IDSchema, "%v", err)
		return c.findings, nil
	}
	sys, err := Parse(data)
	if err != nil {
		c.add("", "system.yaml", IDSchema, "%v", err)
		return c.findings, nil
	}

	// Every unit directory that exists gets the sim rules; every assigned
	// one must exist. Owners and importers are the assigned units.
	present := map[string]bool{}
	names := c.unitDirs()
	for _, u := range names {
		present[u] = true
	}
	assigned, on := map[string]bool{}, map[string]string{}
	var order []string
	for _, a := range sys.Assign {
		on[a.Unit] = a.On
		if !assigned[a.Unit] {
			assigned[a.Unit] = true
			order = append(order, a.Unit)
		}
	}
	units := map[string]*unitInfo{}
	for _, u := range order {
		if !present[u] {
			c.add(u, "units/"+u, IDUnitMissing, "system.yaml assigns unit %q but units/%s does not exist", u, u)
		}
	}
	for _, u := range ch.Added {
		if present[u] && nameRe.MatchString(u) && !assigned[u] {
			on := make([]string, len(sys.Instances))
			for i, x := range sys.Instances {
				on[i] = x.Name
			}
			c.add(u, "system.yaml", IDUnassigned, "units/%s is new and system.yaml assigns it to no instance, so nothing would run it: add { unit: %s, on: <instance> } under assign (instances: %s)", u, u, strings.Join(on, ", "))
		}
	}
	for _, u := range names {
		if !nameRe.MatchString(u) {
			c.add(u, "units/"+u, IDManifest, "units/%s: the name breaks the unit name rule", u)
			continue
		}
		units[u] = c.loadUnit(u)
		c.unkept(u, units[u], ch.Unkept, false)
	}
	c.resolve(order, units)
	was := ch.Links
	if ch.Revert { // what is taken out can't wait for a request before it
		was = nil
	}
	c.checkLinks(names, units, on, was, ch.Links)
	for _, u := range names {
		if units[u] != nil {
			c.unkept(u, units[u], ch.Unkept, true)
			c.screens(u, units[u].hmi)
		}
	}
	c.oldSetpoints(names, units, ch.Unkept)
	return c.findings, nil
}

// unitDirs lists what is in units/, sorted. A plain file there (.gitkeep, README) is not a
// unit; a link or directory is, and is checked as one.
func (c *checker) unitDirs() []string {
	ents, err := fs.ReadDir(c.root.FS(), "units")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.add("", "units", IDManifest, "units/ cannot be read: %v", err)
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() || e.Type()&fs.ModeSymlink != 0 {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// unitInfo is what the cross-unit rules need from one unit.
type unitInfo struct {
	ok       bool            // nautilus.yaml loaded
	hmi      string          // server.hmi
	tags     map[string]bool // tag names the unit declares
	ownTags  map[string]bool // those of tags that don't come over a link
	links    *links.File     // its links.yaml, nil without one
	badLinks bool            // it has one that can't be read
	// listsLinks: tag-files has the file with the linked tags.
	listsLinks bool
	group      string // sparkplug: group-id
	edge       string // sparkplug: edge-node (default: the manifest name)
	publishes  bool
	pubFile    string // the manifest the sparkplug identity came from
	imports    []importRef
	inputs     []inputTag // tags declared role: input, with where
	marked     []string   // what is marked to be kept over a restart (retain.go), at most maxMarks
	isMarked   map[string]bool
	setpoints  []string // those without a mark of their own, at most maxMarks
	isSet      map[string]bool
	manySet    bool     // there are more setpoints
	tooMany    bool     // more is marked, or there is more source than is read
	place      string   // why nothing of that is kept; "" when it is
	unread     []string // the sources that couldn't be read, with why
	// tagsUnread: a tag file couldn't be read, which is a finding of its own.
	tagsUnread bool
}

type inputTag struct{ name, file string }

type importRef struct {
	file, driver, group, node, device, metric string
}

func (c *checker) read(rel string) ([]byte, error) {
	fi, err := c.root.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s does not exist", rel)
	}
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read", rel)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", rel)
	}
	if fi.Size() > maxFile {
		return nil, fmt.Errorf("%s is larger than %d bytes", rel, maxFile)
	}
	f, err := c.root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxFile {
		return nil, fmt.Errorf("%s is larger than %d bytes", rel, maxFile)
	}
	return b, nil
}

func (c *checker) loadUnit(u string) *unitInfo {
	info := &unitInfo{tags: map[string]bool{}, ownTags: map[string]bool{}}
	dir := "units/" + u
	fi, err := c.root.Lstat(dir)
	if err != nil || !fi.IsDir() {
		c.add(u, dir, IDManifest, "%s is not a plain directory", dir)
		return info
	}
	mf := dir + "/nautilus.yaml"
	root, err := c.loadYAML(u, mf)
	if err != nil {
		return info
	}
	info.ok = true
	info.hmi = scalar(get(get(root, "server"), "hmi"))
	c.simRules(u, mf, root)
	c.loadLinks(u, dir, info)
	c.collect(u, dir, mf, root, info, true)
	if info.place = noPlace(root); info.place != "" {
		c.sources(u, dir, root, info)
	}
	if onlyMemory(root) {
		for _, t := range info.inputs {
			if info.links != nil && t.file == dir+"/"+links.TagsFile {
				continue // the manifest that the unit runs has a driver for it
			}
			c.warn(u, t.file, IDUnownedInput, "tag %q is role: input but no driver owns it (the unit has only the memory driver), so naut run faults with \"undefined tag\"; declare it role: state here, or own it with a driver; keep the input form in a field config's tag files", clipText(t.name, 80))
		}
	}
	if _, err := c.root.Lstat(dir + "/field.yaml"); err == nil {
		ff := dir + "/field.yaml"
		if fr, err := c.loadYAML(u, ff); err == nil {
			// field.yaml is real I/O: no sim rules, but it may import.
			c.collect(u, dir, ff, fr, info, false)
			// A unit may publish only in the field: its sim manifest then
			// dials no broker. nautilus.yaml's sparkplug: wins when there.
			if get(root, "sparkplug") == nil {
				info.publisher(dir, ff, fr)
			}
		}
	}
	return info
}

// loadYAML reads one manifest into a node tree, refusing what the rules
// below cannot read safely: aliases, merge keys, duplicate keys, keys that
// are not plain strings, and more than one document.
func (c *checker) loadYAML(unit, rel string) (*yaml.Node, error) { return c.loadNode(unit, rel, true) }

// loadNode is loadYAML for a file whose top level may also be a list (a tag
// file) when wantMap is false.
func (c *checker) loadNode(unit, rel string, wantMap bool) (*yaml.Node, error) {
	if c.alw.Spent() {
		return nil, yamlfile.ErrTooMuch // said at the file that used it up
	}
	data, err := c.read(rel)
	if err != nil {
		c.add(unit, rel, IDManifest, "%v", err)
		return nil, err
	}
	var doc yaml.Node
	dec, err := yamlfile.Decoder(data)
	if err == nil {
		err = dec.Decode(&doc)
	}
	parsed := &doc
	if err != nil && !errors.Is(err, io.EOF) {
		parsed = nil
	}
	if over := c.alw.Parsed(data, parsed); over != nil {
		c.add(unit, rel, IDManifest, "the manifests and tag files of the units are too much to check in one go: %s and what comes after it weren't checked. Make them smaller, or take some out", rel)
		return nil, over
	}
	if err != nil {
		e := fmt.Errorf("does not parse: %v", err)
		if errors.Is(err, io.EOF) {
			e = errors.New("is empty")
		}
		c.add(unit, rel, IDManifest, "%s %v", rel, e)
		return nil, e
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		c.add(unit, rel, IDManifest, "%s holds more than one YAML document", rel)
		return nil, errors.New("multi")
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 ||
		!(doc.Content[0].Kind == yaml.MappingNode || (!wantMap && doc.Content[0].Kind == yaml.SequenceNode)) {
		c.add(unit, rel, IDManifest, "%s is not a YAML mapping", rel)
		return nil, errors.New("not a mapping")
	}
	if msg := strict(doc.Content[0], 0); msg != "" {
		c.add(unit, rel, IDManifest, "%s: %s", rel, msg)
		return nil, errors.New(msg)
	}
	return doc.Content[0], nil
}

func strict(n *yaml.Node, depth int) string {
	if depth > 64 {
		return "nested too deeply"
	}
	// An explicit tag (!!binary, !!str, a custom one) changes what a scalar
	// decodes to: !!binary hides an absolute path from a text check while
	// naut decodes it to the path. No manifest needs one.
	if n.Style&yaml.TaggedStyle != 0 {
		return "explicit YAML tags (!!binary, !!str, ...) are not allowed in a manifest"
	}
	switch n.Kind {
	case yaml.AliasNode:
		return "aliases are not allowed in a manifest"
	case yaml.MappingNode:
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.ShortTag() != "!!str" {
				return "a mapping key is not a plain string"
			}
			if k.Style&yaml.TaggedStyle != 0 {
				return "explicit YAML tags (!!binary, !!str, ...) are not allowed in a manifest"
			}
			nk := normKey(k.Value)
			if k.Value == "<<" {
				return "merge keys are not allowed in a manifest"
			}
			if seen[nk] {
				return fmt.Sprintf("the key %q appears twice", clipText(k.Value, 60))
			}
			seen[nk] = true
			if m := strict(n.Content[i+1], depth+1); m != "" {
				return m
			}
		}
	case yaml.SequenceNode:
		for _, ch := range n.Content {
			if m := strict(ch, depth+1); m != "" {
				return m
			}
		}
	}
	return ""
}

func normKey(k string) string { return strings.ToLower(strings.ReplaceAll(k, "_", "-")) }

func get(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if normKey(m.Content[i].Value) == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func scalar(n *yaml.Node) string {
	if n != nil && n.Kind == yaml.ScalarNode {
		return n.Value
	}
	return ""
}

// simRules: no absolute paths, no field drivers.
func (c *checker) simRules(u, file string, m *yaml.Node) {
	c.paths(u, file, m, "", false)
	var drivers []*yaml.Node
	if d := get(m, "driver"); d != nil {
		drivers = append(drivers, d)
	}
	if ds := get(m, "drivers"); ds != nil {
		if ds.Kind != yaml.SequenceNode {
			c.add(u, file, IDSimDriver, "drivers is not a list")
		} else {
			drivers = append(drivers, ds.Content...)
		}
	}
	for _, d := range drivers {
		if d.Kind != yaml.MappingNode {
			c.add(u, file, IDSimDriver, "a driver entry is not a mapping")
			continue
		}
		t := get(d, "type")
		if t != nil && t.Kind != yaml.ScalarNode {
			c.add(u, file, IDSimDriver, "a driver type is not a plain string")
			continue
		}
		if tv := strings.ToLower(scalar(t)); !simDrivers[tv] {
			c.add(u, file, IDSimDriver, "driver type %q is not simulated: a unit's nautilus.yaml may use only memory or runtime (real I/O goes in field.yaml)", clipText(scalar(t), 60))
		}
	}
	c.outbound(u, file, m, "", false)
	for _, k := range []string{"devices", "channels"} {
		if n := get(m, k); n != nil && !(n.Kind == yaml.SequenceNode && len(n.Content) == 0) && !(n.Kind == yaml.ScalarNode && n.Tag == "!!null") {
			c.add(u, file, IDSimDriver, "%s: reaches field devices, which a sim manifest must not (use field.yaml)", k)
		}
	}
}

// paths flags every scalar under a path-valued key that is absolute or
// climbs out. inPath is true once a path key is above n.
func (c *checker) paths(u, file string, n *yaml.Node, key string, inPath bool) {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := normKey(n.Content[i].Value)
			c.paths(u, file, n.Content[i+1], k, inPath || pathKeys[k])
		}
	case yaml.SequenceNode:
		for _, ch := range n.Content {
			c.paths(u, file, ch, key, inPath)
		}
	case yaml.ScalarNode:
		if inPath && badPath(n.Value) {
			hint := ""
			if key == "ca-file" {
				hint = ". Put the certificate in the unit's folder, and name it as it is called from there (like ca.pem)"
			}
			c.add(u, file, IDSimPath, "%s: %q is an absolute path or leaves the unit%s", key, clipText(n.Value, 120), hint)
		}
	}
}

func badPath(p string) bool {
	if p == "" {
		return false
	}
	if p[0] == '/' || p[0] == '\\' || p[0] == '~' || strings.Contains(p, "\x00") {
		return true
	}
	if len(p) >= 2 && p[1] == ':' { // C:\ and the like
		return true
	}
	if strings.Contains(p, "://") {
		return true
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

// collect gathers what the unit declares (tags, sparkplug node) and imports.
// Only nautilus.yaml declares tags: field.yaml is ignored at runtime in
// phase 1.
func (c *checker) collect(u, dir, file string, m *yaml.Node, info *unitInfo, declares bool) {
	if declares {
		if ts := get(m, "tags"); ts != nil && ts.Kind == yaml.SequenceNode {
			for _, t := range ts.Content {
				if n := scalar(get(t, "name")); n != "" {
					info.tags[n], info.ownTags[n] = true, true
					info.marks(t)
					if strings.EqualFold(scalar(get(t, "role")), "input") {
						info.inputs = append(info.inputs, inputTag{n, file})
					}
				}
			}
		}
		if tf := get(m, "tag-files"); tf != nil {
			if tf.Kind != yaml.SequenceNode || len(tf.Content) > MaxTagFiles {
				c.add(u, file, IDManifest, "tag-files is not a list of at most %d files", MaxTagFiles)
			} else {
				read := map[string]bool{} // a file that the list names again is read once
				for _, f := range tf.Content {
					if read[path.Clean(f.Value)] {
						continue
					}
					read[path.Clean(f.Value)] = true
					info.listsLinks = info.listsLinks || path.Clean(f.Value) == links.TagsFile
					c.tagFile(u, dir, f.Value, info)
				}
			}
		}
		info.publisher(dir, file, m)
	}
	// What a unit publishes in the links' group comes to its readers as if Reef had sent it, and the
	// node can be another unit's. So nothing may say that group itself, to whatever broker.
	if scalar(get(get(m, "sparkplug"), "group-id")) == links.Group {
		c.addLink(u, file, IDLinks, "its sparkplug: section has the group-id %s, which is the one that units read each other's tags in: other units could take its values for another unit's. Give it another group-id", links.Group)
	}
	var drivers []*yaml.Node
	if d := get(m, "driver"); d != nil {
		drivers = append(drivers, d)
	}
	if ds := get(m, "drivers"); ds != nil && ds.Kind == yaml.SequenceNode {
		drivers = append(drivers, ds.Content...)
	}
	for _, d := range drivers {
		switch strings.ToLower(scalar(get(d, "type"))) {
		case "sparkplug-host":
			c.sparkImport(u, dir, file, d, info)
		case "opcua-client":
			c.add(u, file, IDRemoteOther, "an opcua-client import cannot be resolved to a unit in phase 1")
		}
	}
}

// publisher takes the Sparkplug node m publishes as, if it has one.
func (info *unitInfo) publisher(dir, file string, m *yaml.Node) {
	sp := get(m, "sparkplug")
	if sp == nil || sp.Kind != yaml.MappingNode {
		return
	}
	info.publishes, info.pubFile = true, file
	info.group = scalar(get(sp, "group-id"))
	info.edge = cmp.Or(scalar(get(sp, "edge-node")), scalar(get(m, "name")), path.Base(dir))
}

// tagFile reads a tag file for its tag names. A listed file that cannot be
// read is a finding: a name that hides in it must not make a tag unowned or
// owned twice by accident.
func (c *checker) tagFile(u, dir, rel string, info *unitInfo) {
	if rel == "" || badPath(rel) {
		return // simRules already named a bad path
	}
	p := path.Join(dir, rel)
	if !strings.HasPrefix(p, dir+"/") {
		return
	}
	root, err := c.loadNode(u, p, false)
	if err != nil {
		info.tagsUnread = true
		return // loadNode named the problem
	}
	list := root
	if root.Kind == yaml.MappingNode {
		list = get(root, "tags")
	}
	if list == nil || list.Kind != yaml.SequenceNode {
		info.tagsUnread = true
		c.add(u, p, IDManifest, "tag file: no list of tags")
		return
	}
	for _, t := range list.Content {
		if n := scalar(get(t, "name")); n != "" {
			info.tags[n] = true
			if rel := strings.TrimPrefix(p, dir+"/"); rel != links.TagsFile || info.links == nil {
				info.ownTags[n] = true
			}
			info.marks(t)
			if strings.EqualFold(scalar(get(t, "role")), "input") {
				info.inputs = append(info.inputs, inputTag{n, p})
			}
		}
	}
}

func (c *checker) sparkImport(u, dir, file string, d *yaml.Node, info *unitInfo) {
	var groups []string
	if g := scalar(get(d, "group-id")); g != "" {
		groups = append(groups, g)
	}
	if gs := get(d, "group-ids"); gs != nil && gs.Kind == yaml.SequenceNode {
		for _, g := range gs.Content {
			groups = append(groups, g.Value)
		}
	}
	rel := scalar(get(d, "manifest"))
	if rel == "" || badPath(rel) || len(groups) == 0 {
		c.add(u, file, IDImport, "a sparkplug-host import needs a group and a manifest file inside the unit")
		return
	}
	p := path.Join(dir, rel)
	root, err := c.loadNode(u, p, true)
	if err != nil {
		c.add(u, p, IDImport, "the import manifest cannot be used: %v", clipText(err.Error(), 200))
		return
	}
	var man struct {
		Group string
		Tags  []struct{ Node, Device, Metric string }
	}
	man.Group = scalar(get(root, "group"))
	if ts := get(root, "tags"); ts != nil && ts.Kind == yaml.SequenceNode {
		for _, t := range ts.Content {
			man.Tags = append(man.Tags, struct{ Node, Device, Metric string }{scalar(get(t, "node")), scalar(get(t, "device")), scalar(get(t, "metric"))})
		}
	}
	g := man.Group
	if g == "" && len(groups) == 1 {
		g = groups[0]
	}
	for _, t := range man.Tags {
		info.imports = append(info.imports, importRef{file: p, driver: "sparkplug-host", group: g, node: t.Node, device: t.Device, metric: t.Metric})
	}
}

// resolve checks every import against the assigned units' declarations.
func (c *checker) resolve(order []string, units map[string]*unitInfo) {
	for _, u := range order {
		info := units[u]
		if info == nil {
			continue
		}
		for _, im := range info.imports {
			if im.device != "" {
				c.add(u, im.file, IDRemoteOther, "the import of %s/%s on device %q cannot be resolved to a unit in phase 1", clipText(im.node, 60), clipText(im.metric, 60), clipText(im.device, 60))
				continue
			}
			var owners []string
			for _, o := range order {
				oi := units[o]
				if o == u || oi == nil || !oi.publishes || oi.group != im.group || oi.edge != im.node || !oi.tags[im.metric] {
					continue
				}
				owners = append(owners, o)
			}
			switch len(owners) {
			case 0:
				c.add(u, im.file, IDRemote, "%s/%s/%s is imported but no assigned unit declares it", clipText(im.group, 60), clipText(im.node, 60), clipText(im.metric, 60))
			case 1:
			default:
				c.add(u, im.file, IDRemoteMany, "%s/%s/%s is declared by more than one unit: %s", clipText(im.group, 60), clipText(im.node, 60), clipText(im.metric, 60), strings.Join(owners, ", "))
			}
		}
	}
	// Two units must not publish as the same edge node: a host could not
	// tell their metrics apart.
	owner := map[[2]string]string{}
	for _, o := range order {
		oi := units[o]
		if oi == nil || !oi.publishes {
			continue
		}
		k := [2]string{oi.group, oi.edge}
		if prev, dup := owner[k]; dup && prev != o {
			c.add(o, oi.pubFile, IDRemoteMany, "units %s and %s both publish as Sparkplug node %s/%s", prev, o, clipText(oi.group, 60), clipText(oi.edge, 60))
		}
		owner[k] = o
	}
}

// AssignedUnits returns the units system.yaml assigns, read the way Check
// reads it. An error (missing, malformed) means the caller must not treat any
// unit as unassigned.
func AssignedUnits(dir string) (map[string]bool, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	c := &checker{root: root}
	data, err := c.read("system.yaml")
	if err != nil {
		return nil, err
	}
	s, err := Parse(data)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, a := range s.Assign {
		out[a.Unit] = true
	}
	return out, nil
}

// server.addr is not here on purpose: NAUTILUS_ADDR overrides it in naut run
// (cmd/naut/runcmd.go) and Reef's host and twins set it to 127.0.0.1:<port>
// (serve/host.go, twin/twin.go), so a listener address in a manifest never
// takes effect under Reef. redirect-url is a browser redirect, not a
// connection naut opens; target.* names a compile target, no host.
//
// outboundKeys name manifest keys whose values are hosts or URLs naut would
// connect out to: the sparkplug broker, the historian, redundancy peers and
// witness, alarm webhooks, camera sources. A twin has no network, and a live
// unit runs unsandboxed, so a sim manifest may name only the loopback.
var outboundKeys = map[string]bool{
	"broker": true, "historian": true, "peers": true, "witness": true, "webhook": true,
	"endpoint": true, "host": true, "url": true, "urls": true, "address": true,
	"cameras": true, "camera-snapshots": true, "camera-streams": true, "public-urls": true,
	// issuer: server.auth.oidc.issuer is fetched for discovery. floating-ip is
	// no connection but adds an address to a host interface.
	"issuer": true, "floating-ip": true,
}

func (c *checker) outbound(u, file string, n *yaml.Node, key string, in bool) {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := normKey(n.Content[i].Value)
			c.outbound(u, file, n.Content[i+1], k, in || outboundKeys[k])
		}
	case yaml.SequenceNode:
		for _, ch := range n.Content {
			c.outbound(u, file, ch, key, in)
		}
	case yaml.ScalarNode:
		if in && n.Value != "" && !loopbackHost(n.Value) {
			c.add(u, file, IDSimDriver, "%s: %q names a host other than the loopback, which a sim manifest must not (use field.yaml)", key, clipText(n.Value, 120))
		}
	}
}

// loopbackHost says whether a value (host, host:port, scheme://host:port/..)
// names only the loopback. Anything else, a plain word included, is refused.
func loopbackHost(v string) bool {
	if !strings.Contains(v, "://") {
		v = "tcp://" + v
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		return false
	}
	h := u.Hostname()
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
