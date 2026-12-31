package gitws

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// SensitiveKeys are the manifest keys that a request must not
// change unseen: paths, auth and secrets. Matched in normKey's form (lower
// case, _ as -). From naut's loader at nautilus main d8046fc64: every
// yaml tag naming a file, a dir, a secret, a login or auth, and the alarm
// journal (alarms.journal: its path, sink and dsn-env; internal/project/
// alarms.go:106-114, alarm/def.go:792-803).
var SensitiveKeys = map[string]bool{
	"password-file": true, "password-env": true, "tls": true, "state-dir": true, "audit": true,
	"retain": true, "store-forward-file": true, "bdseq-file": true, "pki": true, "pki-dir": true,
	"ca-file": true, "cert-sha256": true, "auth": true, "auth-env": true, "auth-file": true,
	"community-file": true, "community-env": true, "priv": true, "priv-env": true, "priv-file": true,
	"users": true, "user": true, "username": true, "journal": true,
}

// fileListKeys name YAML files naut reads as part of the unit: tag-files,
// alarm-files and wiring-files (project.go:96,105,188) and a driver's
// manifest (drivers[].manifest, project.go:1352). An entry that is a unit
// YAML is checked as one (isUnitYAML); any other (another extension, an
// absolute path) escapes that check, so it counts as a sensitive key, and
// the file it names, if in the repo, is protected.
var fileListKeys = map[string]bool{"tag-files": true, "alarm-files": true, "wiring-files": true, "manifest": true}

// listedYAML reports whether a file-list entry is a file naut resolves
// inside the unit (projectPath: relative, no ..) with a YAML extension:
// then it is under units/ and isUnitYAML sweeps it.
func listedYAML(v string) bool {
	ext := strings.ToLower(path.Ext(v))
	return v != "" && fs.ValidPath(path.Clean(v)) && (ext == ".yaml" || ext == ".yml")
}

// normKey is the form keys are matched in: naut's names are lower case
// with -, so Password_File is the same key.
func normKey(k string) string { return strings.ToLower(strings.ReplaceAll(k, "_", "-")) }

// pathKey reports whether a key inside a sensitive value names a file or
// directory (password-file, pki-dir, retain.path, tls.cert, ...): its
// value, if relative, is a file in the tree that is protected too.
func pathKey(k string) bool {
	switch k {
	case "file", "dir", "path", "cert", "key", "ca", "pki":
		return true
	}
	return strings.HasSuffix(k, "-file") || strings.HasSuffix(k, "-dir") || strings.HasSuffix(k, "-path")
}

// isUnitYAML reports whether p is YAML under units/: naut reads manifests,
// tag files and alarm files by any name, so every one is checked.
func isUnitYAML(p string) bool {
	parts := strings.Split(p, "/")
	ext := strings.ToLower(path.Ext(p))
	return len(parts) >= 3 && parts[0] == "units" && (ext == ".yaml" || ext == ".yml")
}

// ManifestKeys implements builder.Workspace. It reports:
//
//   - each YAML file under units/ changed from one commit to another whose
//     sensitive keys changed (anywhere in it, by path and value), or that
//     doesn't parse on either side (a duplicate key, a non-scalar key or a
//     YAML bomb counts as not parsing);
//   - each changed path that a sensitive key names, on either side.
//
// It fails closed: a file it can't read is reported, never skipped.
func (r *Repo) ManifestKeys(ctx context.Context, from, to string) ([]builder.KeyChange, error) {
	if err := checkOID("from", from); err != nil {
		return nil, err
	}
	if err := checkOID("to", to); err != nil {
		return nil, err
	}
	out := []builder.KeyChange{}
	if from == to {
		return out, nil
	}
	names, err := r.changedPaths(ctx, from, to)
	if err != nil {
		return nil, err
	}
	changed := map[string]bool{}
	added := map[string]bool{}
	for _, c := range names {
		changed[c.path] = true
		added[c.path] = c.change == api.Added
	}
	a, err := r.unitYAML(ctx, from)
	if err != nil {
		return nil, err
	}
	ents, err := r.lsTree(ctx, to)
	if err != nil {
		return nil, err
	}
	b, err := r.yamlOf(ctx, ents)
	if err != nil {
		return nil, err
	}
	var paths []string
	for p := range changed {
		if isUnitYAML(p) {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	units, err := r.keeping(ctx, from, paths, a, b, changed, ents)
	if err != nil {
		return nil, err
	}
	// The pointers in each content that was read, by its blob: a large tree is read once, not
	// once for each of the two sides and once more here. Only the pointers are read from these:
	// the loop below takes entries out of vals.
	type result struct {
		k   keys
		err error
	}
	done := map[string]result{}
	keep := func(data []byte, k keys, err error) { done[r.blobID(data)] = result{k, err} }
	said := map[string]bool{} // units whose line is out
	for _, p := range paths {
		ka, ea := sensitive(a[p])
		kb, eb := sensitive(b[p])
		keep(a[p], ka, ea)
		keep(b[p], kb, eb)
		// Ingest refuses a changed unit YAML that doesn't parse, so this
		// is one seeded on main, or a rebase.
		if ea != nil || eb != nil {
			why := "the manifest doesn't parse"
			if errors.Is(ea, errYAML) || errors.Is(eb, errYAML) {
				why = "the manifest is too large or too deep to check, counting what its aliases repeat"
			}
			out = append(out, builder.KeyChange{Path: p, Why: why})
			continue
		}
		unit := unitDir(p)
		k := units[unit]
		if k.line != "" && !said[unit] {
			said[unit] = true
			at := unit + "/nautilus.yaml"
			if !changed[at] {
				at = p
			}
			out = append(out, builder.KeyChange{Path: at, Keeps: k.line})
		}
		if k.only[p] {
			for _, v := range []keys{ka, kb} {
				maps.DeleteFunc(v.vals, func(at string, _ val) bool {
					return tagRetain.MatchString(at) || k.top && at == topRetain && path.Base(p) == "nautilus.yaml" && path.Dir(p) == unit
				})
			}
		}
		seen := map[string]bool{}
		// Only the sensitive key's own name reaches the card: the path to
		// it is the agent's text.
		for k, v := range ka.vals {
			if w, ok := kb.vals[k]; !ok || w.text != v.text {
				seen[v.key] = true
			}
		}
		for k, w := range kb.vals {
			if _, ok := ka.vals[k]; !ok {
				seen[w.key] = true
			}
		}
		if !k.only[p] && marksDiffer(a[p], b[p], ka, kb) {
			seen["retain"] = true
		}
		why := ""
		if p == unit+"/nautilus.yaml" && k.why != "" {
			why = k.why
			seen["retain"] = true // Retain: that becomes retain: reads the same above, and isn't for naut
		}
		var keys []string
		for k := range seen {
			keys = append(keys, k)
		}
		if len(keys) > 0 {
			sort.Strings(keys)
			if added[p] && added[unit+"/nautilus.yaml"] { // a file that was there was changed
				for i, k := range keys {
					if means := keyMeans[k]; means != "" {
						keys[i] += " (" + means + ")"
					}
				}
				out = append(out, builder.KeyChange{Path: p, Why: "sets: " + strings.Join(keys, ", ") + why, New: true})
				continue
			}
			out = append(out, builder.KeyChange{Path: p, Why: "changed: " + strings.Join(keys, ", ") + why})
		}
	}
	// Files a sensitive key names, on either side: changing one is
	// changing the key's meaning.
	newUnit := func(p string) bool { return strings.HasPrefix(p, "units/") && added[unitDir(p)+"/nautilus.yaml"] }
	named, before := map[string]string{}, map[string]string{} // before: also by a unit that was there
	for _, side := range []map[string][]byte{a, b} {
		for m, data := range side {
			x, ok := done[r.blobID(data)]
			if !ok {
				x.k, x.err = sensitive(data)
				keep(data, x.k, x.err)
			}
			for p, why := range pointedBy(m, x.k, x.err) {
				named[p] = why
				if !newUnit(m) {
					before[p] = why
				}
			}
		}
	}
	hits := map[string]string{}
	for c := range changed {
		if why, ok := under(named, c); ok {
			hits[c] = why
		}
	}
	for _, c := range sortedKeys(hits) {
		_, old := under(before, c)
		out = append(out, builder.KeyChange{Path: c, Why: hits[c], New: added[c] && newUnit(c) && !old})
	}
	return out, nil
}

// keyMeans says what a key that a new unit sets is for, where that is one thing.
var keyMeans = map[string]string{
	"journal": "where naut writes the history of alarms",
	"retain":  "which values naut keeps over a restart",
}

// topRetain is the path in keys.vals of a manifest's retain: section.
var topRetain = component("", "retain")

// tagRetain matches the paths in keys.vals of the retain: directly on a tag, in a manifest or
// in a tag file.
var tagRetain = regexp.MustCompile(`^("tags")?\[[0-9]+\]\."retain"$`)

// tagName is what a tag may be called to be named on the card.
var tagName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

const maxNamedTags = 12 // on the card's line

// keepsNow is what keepsMore says of a unit.
type keepsNow struct {
	line string          // for the card; "" when nothing more is kept
	why  string          // for the red flag of the manifest: what it means beside "changed"
	top  bool            // the manifest's own retain: is new
	only map[string]bool // files whose retain: on tags, and the manifest's own, changed in this way alone
}

// keeping is what the change does to the values that each unit with a changed file in paths
// keeps. ents is what the tree of b holds.
func (r *Repo) keeping(ctx context.Context, from string, paths []string, a, b map[string][]byte, changed map[string]bool, ents map[string]entry) (map[string]keepsNow, error) {
	valued := map[string]bool{} // units whose saved values are in the repo
	for p := range ents {
		if savedValues(p) {
			valued[fold(path.Dir(p))] = true
		}
	}
	out := map[string]keepsNow{}
	var gain []string
	for _, p := range paths {
		unit := unitDir(p)
		if _, ok := out[unit]; ok {
			continue
		}
		k := keepsNow{}
		if !valued[fold(unit)] { // else naut would start with values that are in the repo
			k = keepsMore(unit, a, b, changed)
		}
		out[unit] = k
		if mf := unit + "/nautilus.yaml"; k.top || changed[mf] && gainsPlace(a[mf], b[mf]) {
			gain = append(gain, unit)
		}
	}
	was, err := r.placesBefore(ctx, from, gain)
	if err != nil {
		return nil, err
	}
	for _, unit := range gain {
		if p := was[unit]; p != placeNever {
			out[unit] = keepsNow{why: p.words()}
		}
	}
	return out, nil
}

// noPlace reports whether a manifest gives naut no place to save values in: there is no retain:
// at its top, however it is spelled or brought there, or nothing after the key. known is false
// when that can't be told.
func noPlace(data []byte) (none, known bool) {
	if data == nil {
		return true, true
	}
	k, err := sensitive(data)
	if err != nil || oneDocument(data) == nil {
		return false, false
	}
	if _, had := k.vals[topRetain]; !had {
		return true, true
	}
	n := topLevel(data, "retain")
	if v := deref(n); v == nil || v.Kind == yaml.ScalarNode && v.ShortTag() == "!!null" {
		// In another spelling, by a merge, or a null that isn't just left out.
		none = n != nil && isPlain(n) && n.Kind == yaml.ScalarNode && n.Value == ""
		return none, none
	}
	return false, true
}

// gainsPlace reports whether the change of a manifest from a to b gives a unit a place that
// Cuttle takes from one run to the next, or may do so.
func gainsPlace(a, b []byte) bool {
	if none, known := noPlace(b); none && known {
		return false
	}
	none, known := noPlace(a)
	return none || !known || !savesHere(topLevel(a, "retain")) && savesHere(topLevel(b, "retain"))
}

// keepsMore looks at what the change from a to b does to the values that the unit in the folder
// dir keeps over a restart. When all it does is keep more, nothing is lost, and the card names
// the tags in place of the red flag. That is so only for:
//
//   - an empty retain: in nautilus.yaml, where there was none, or nothing after the key. The
//     caller asks the history too: a unit that kept values before may start with those;
//   - retain: true on a tag, under tags: or in a tag file that the manifest names, where the
//     tag is new or had no such key, and where the unit has a place to save it in.
//
// It goes for the unit as a whole. One mark that is anything else, or something that can't be
// told, and there is no exemption: the zero keepsNow. Only what is written out plainly counts,
// so that the line never stands for anything else: no anchor, alias, tag, merge or quotes.
func keepsMore(dir string, a, b map[string][]byte, changed map[string]bool) keepsNow {
	none := keepsNow{}
	mf := dir + "/nautilus.yaml"
	was, is := topLevel(a[mf], "retain"), topLevel(b[mf], "retain")
	if !savesHere(is) {
		return none
	}
	top, known := noPlace(a[mf])
	if !known {
		return none
	}
	if top && len(is.Content) > 0 || !top && !(savesHere(was) && len(was.Content) == len(is.Content)) {
		return none
	}
	before, ok := unitTags(dir, a)
	if !ok {
		return none
	}
	after, ok := unitTags(dir, b)
	if !ok {
		return none
	}
	where := func(files map[string]map[string]mark, name string) (in []string) {
		for f, ts := range files {
			for n := range ts {
				if strings.EqualFold(n, name) {
					in = append(in, f)
				}
			}
		}
		return in
	}
	k := keepsNow{top: top, only: map[string]bool{mf: true}}
	for f, now := range after {
		k.only[f] = true
		if !changed[f] {
			continue
		}
		old, ok := before[f]
		if !ok { // new, or the manifest didn't name it
			if old, ok = tagsOf(a[f]); !ok {
				return none
			}
		}
		for name, m := range old {
			if m.text != "" && now[name].text != m.text {
				return none // taken away, or another value
			}
		}
		for name, m := range now {
			if m.text == "" || m.text == old[name].text {
				continue
			}
			in := where(before, name)
			if m.text != plainTrue || len(in) > 1 || len(in) == 1 && in[0] != f {
				return none
			}
		}
	}
	kept := map[string]bool{}
	for _, ts := range before {
		for name, m := range ts {
			if m.on && !top {
				kept[name] = true
			}
		}
	}
	var names []string
	seen := map[string]bool{}
	for _, ts := range after {
		for name, m := range ts {
			if low := strings.ToLower(name); seen[low] {
				return none // two tags of one name: naut's business which one counts
			} else {
				seen[low] = true
			}
			if !m.on {
				continue
			}
			if !kept[name] {
				if !tagName.MatchString(m.name) {
					return none
				}
				names = append(names, m.name)
			}
			delete(kept, name)
		}
	}
	if len(kept) > 0 {
		return none // a file that the manifest doesn't name any more, say
	}
	sort.Strings(names)
	list := ""
	if n := len(names); n > maxNamedTags {
		list = strings.Join(names[:maxNamedTags], ", ") + " and " + strconv.Itoa(n-maxNamedTags) + " more"
	} else {
		list = strings.Join(names, ", ")
	}
	switch {
	case top && list == "":
		k.line = "from this change on, the unit keeps over a restart its setpoints and what its programs mark RETAIN; no tag is marked"
	case top:
		k.line = "from this change on, the unit keeps over a restart its setpoints, what its programs mark RETAIN, and these tags: " + list
	case list != "":
		k.line = "from this change on, the unit also keeps these tags over a restart: " + list
	}
	return k
}

func isPlain(n *yaml.Node) bool { return n.Anchor == "" && n.Style&yaml.TaggedStyle == 0 }

// savesHere reports whether n, a manifest's retain:, plainly has naut save in retain.json, the
// file that Cuttle takes from one run to the next.
func savesHere(n *yaml.Node) bool {
	if n == nil || !isPlain(n) || n.Kind != yaml.MappingNode {
		return false
	}
	if len(n.Content) == 0 {
		return true
	}
	k, v := n.Content[0], n.Content[1]
	return len(n.Content) == 2 && isPlain(k) && k.Value == "file" && isPlain(v) && v.Kind == yaml.ScalarNode && path.Clean(v.Value) == "retain.json"
}

// mark is the retain: of one tag.
type mark struct {
	name string // as it is spelled
	text string // as it is written, "" without the key
	on   bool
}

const plainTrue = `"true"`

// unitTags gives the tags of the unit in the folder dir by the file they are in and by their
// name, as exactly as naut takes it: those of its manifest and of the tag files that it names. False: that
// can't be told for sure.
func unitTags(dir string, files map[string][]byte) (map[string]map[string]mark, bool) {
	mf := dir + "/nautilus.yaml"
	out := map[string]map[string]mark{}
	list := []string{mf}
	if n := topLevel(files[mf], "tag-files"); n != nil {
		if !isPlain(n) || n.Kind != yaml.SequenceNode {
			return nil, false
		}
		for _, e := range n.Content {
			f := path.Join(dir, e.Value)
			if !isPlain(e) || e.Kind != yaml.ScalarNode || !listedYAML(e.Value) || files[f] == nil {
				return nil, false
			}
			list = append(list, f)
		}
	}
	for _, f := range list {
		if out[f] != nil {
			return nil, false
		}
		ts, ok := tagsOf(files[f])
		if !ok {
			return nil, false
		}
		out[f] = ts
	}
	return out, true
}

// tagsOf gives the tags of a manifest or a tag file. False: they can't be told for sure, since
// it doesn't parse, has more documents, or has a tag that isn't written out plainly.
func tagsOf(data []byte) (map[string]mark, bool) {
	out, lower := map[string]mark{}, map[string]bool{}
	if data == nil {
		return out, true
	}
	list := oneDocument(data)
	if list == nil {
		return nil, false
	}
	if list.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(list.Content); i += 2 {
			if k := list.Content[i]; isMerge(k) || normKey(k.Value) == "tags" && k.Value != "tags" {
				return nil, false
			}
		}
		if list = topLevel(data, "tags"); list == nil {
			return out, true
		}
	}
	if list.Kind == yaml.ScalarNode && list.ShortTag() == "!!null" && isPlain(list) {
		return out, true
	}
	if list.Kind != yaml.SequenceNode || !isPlain(list) {
		return nil, false
	}
	for _, t := range list.Content {
		if t.Kind != yaml.MappingNode || !isPlain(t) {
			return nil, false
		}
		var m mark
		for i := 0; i+1 < len(t.Content); i += 2 {
			k, v := t.Content[i], t.Content[i+1]
			if k.Kind != yaml.ScalarNode || !isPlain(k) || isMerge(k) {
				return nil, false
			}
			switch normKey(k.Value) {
			case "name":
				if k.Value != "name" || v.Kind != yaml.ScalarNode || !isPlain(v) {
					return nil, false
				}
				m.name = v.Value
			case "retain":
				if k.Value != "retain" || v.Kind != yaml.ScalarNode || !isPlain(v) || v.Decode(&m.on) != nil {
					return nil, false
				}
				m.text = strconv.Quote(v.Value) // a text in quotes that is "true" is no bool
			}
		}
		low := strings.ToLower(m.name)
		if lower[low] {
			return nil, false // twice, or in two spellings
		}
		lower[low] = true
		out[m.name] = m
	}
	return out, true
}

// marksDiffer reports whether the tags of a file have other marks in b than in a, by name: by
// their place in the list, as ka and kb have them, a marked tag that gives way to another one
// is no change. When the tags can't be told, any mark at all counts as one.
func marksDiffer(a, b []byte, ka, kb keys) bool {
	was, ok := tagsOf(a)
	is, ok2 := tagsOf(b)
	if ok && ok2 {
		written := func(ts map[string]mark) map[string]string {
			out := map[string]string{}
			for name, m := range ts {
				if m.text != "" {
					out[name] = m.text
				}
			}
			return out
		}
		return !maps.Equal(written(was), written(is))
	}
	for _, k := range []keys{ka, kb} {
		for at := range k.vals {
			if tagRetain.MatchString(at) {
				return true
			}
		}
	}
	return false
}

// unitDir is the folder of the unit that the path p under units/ is in.
func unitDir(p string) string { return strings.Join(strings.Split(p, "/")[:2], "/") }

// oneDocument is the content of a YAML file, nil unless it parses and is one document.
func oneDocument(data []byte) *yaml.Node {
	dec, err := yamlfile.Decoder(data)
	if err != nil {
		return nil
	}
	var doc, more yaml.Node
	if dec.Decode(&doc) != nil || dec.Decode(&more) != io.EOF || len(doc.Content) != 1 {
		return nil
	}
	return doc.Content[0]
}

// topLevel is the value that is written after the key at the top of a YAML file of one document,
// nil when there is none.
func topLevel(data []byte, key string) *yaml.Node {
	m := oneDocument(data)
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k := m.Content[i]; k.Kind == yaml.ScalarNode && k.Value == key && isPlain(k) {
			return m.Content[i+1]
		}
	}
	return nil
}

// savedValues reports whether p is where naut looks for a unit's saved values, on any disk. A
// change can't bring one: naut would start with values, and even programs, that nobody approved.
func savedValues(p string) bool {
	parts := strings.Split(p, "/")
	return len(parts) == 3 && fold(parts[0]) == "units" && fold(parts[2]) == "retain.json"
}

// under reports whether p is one of named's paths or inside one (a
// pki-dir names a directory).
func under(named map[string]string, p string) (string, bool) {
	for q := p; ; q = path.Dir(q) {
		if why, ok := named[q]; ok {
			return why, true
		}
		if q == "." || q == "/" {
			return "", false
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// unitYAML reads every YAML file under units/ in commit.
func (r *Repo) unitYAML(ctx context.Context, commit string) (map[string][]byte, error) {
	ents, err := r.lsTree(ctx, commit)
	if err != nil {
		return nil, err
	}
	return r.yamlOf(ctx, ents)
}

// yamlOf is unitYAML of a tree that is listed already.
func (r *Repo) yamlOf(ctx context.Context, ents map[string]entry) (map[string][]byte, error) {
	var keys []string
	for p, e := range ents {
		if isUnitYAML(p) && (e.mode == modeFile || e.mode == modeExec) {
			keys = append(keys, p)
		}
	}
	sort.Strings(keys)
	out := map[string][]byte{}
	err := r.catBlobs(ctx, keys, ents, func(p string, e entry, data []byte) error {
		out[p] = data
		return nil
	})
	return out, err
}

// pointedFiles maps the repo paths that manifest m's sensitive keys name
// (relative values only) to why they are protected. naut resolves a
// relative path from its working directory, the unit's root; m's own
// directory is taken too, in case. Every path inside the repo counts but
// the unit's root and its ancestors (units/ and the repo root): "state-dir:
// ." must not freeze the whole unit. The key's change itself is flagged.
func pointedFiles(m string, data []byte) map[string]string {
	k, err := sensitive(data)
	return pointedBy(m, k, err)
}

// pointedBy is pointedFiles for who has read the file.
func pointedBy(m string, k keys, err error) map[string]string {
	out := map[string]string{}
	if err != nil {
		return out
	}
	parts := strings.SplitN(m, "/", 3)
	unit := parts[0] + "/" + parts[1]
	roots := []string{unit, path.Dir(m)}
	for _, ptr := range k.ptrs {
		v := ptr.value
		if v == "" || strings.HasPrefix(v, "/") || strings.HasPrefix(v, "~") || strings.Contains(v, "://") || strings.ContainsAny(v, "$\x00") {
			continue
		}
		for _, root := range roots {
			p := path.Clean(path.Join(root, v))
			if p == ".." || strings.HasPrefix(p, "../") {
				continue // outside the repo
			}
			if p == "." || p == "units" || p == unit {
				continue
			}
			out[p] = "named by " + ptr.key + " in " + m
		}
	}
	return out
}

var errYAML = errors.New("manifest too large or too deep")

var errKeyTwice = errors.New("a duplicate key")

// keys is what sensitive finds in one YAML file.
type keys struct {
	vals  map[string]val // each sensitive key's path in the file → its value
	ptrs  []pointer      // the file and dir names inside sensitive values
	spent int            // of the budget: the work of reading the file
	// The keys of the largest mapping, and the squares of all mappings' key counts, added: what
	// decoding the file costs, which yamlfile bounds.
	largest, pairs int
}

// val is one sensitive key's value, as text, and the key's name: one of
// SensitiveKeys or fileListKeys, never the agent's own text.
type val struct{ key, text string }

// pointer is a file or dir name found under key (the enclosing sensitive
// key, as in val).
type pointer struct{ key, value string }

// sensitive reads one YAML file's sensitive keys. Aliases and merge keys
// are resolved, with a budget so a YAML bomb is an error (errYAML), not a hang.
// These are errors, since naut would read the file one way and this check
// another: a duplicate key (in normKey's form), a key that isn't a scalar,
// a key or a file name that doesn't decode (!!binary that isn't base64),
// one sensitive key reached twice at the same path (by a merge).
func sensitive(data []byte) (keys, error) {
	out := keys{vals: map[string]val{}}
	if data == nil {
		return out, nil
	}
	dec, err := yamlfile.Decoder(data)
	if err != nil {
		return keys{}, errYAML
	}
	budget := 2000000 // see spend: a big tag file passes, a bomb doesn't
	for i := 0; ; i++ {
		var doc yaml.Node
		if err := dec.Decode(&doc); err == io.EOF {
			out.spent = 2000000 - budget
			return out, nil
		} else if err != nil {
			return keys{}, err
		}
		at := ""
		if i > 0 {
			at = "(document " + strconv.Itoa(i+1) + ")"
		}
		if err := collect(&doc, at, &out, &budget, 0); err != nil {
			return keys{}, err
		}
	}
}

// spend takes n and what it costs to copy each of texts from the budget. It is called each time
// that a node, a key or a path is reached, also through an alias: a long text that a small file
// repeats costs as much as one that is written out. False: the budget is used up.
func spend(budget *int, n int, texts ...string) bool {
	*budget -= n
	for _, t := range texts {
		*budget -= len(t) / 64
	}
	return *budget >= 0
}

// keyText is a mapping key's text as it is written, through an alias.
func keyText(k *yaml.Node) string {
	if k = deref(k); k == nil {
		return ""
	}
	return k.Value
}

// deref resolves an alias to its anchor.
func deref(n *yaml.Node) *yaml.Node {
	for i := 0; n != nil && n.Kind == yaml.AliasNode && i < 100; i++ {
		n = n.Alias
	}
	return n
}

// isMerge reports whether a mapping key is the merge key, as yaml.v3
// reads it: a plain << (a quoted "<<" is a string).
func isMerge(k *yaml.Node) bool {
	return k.Kind == yaml.ScalarNode && k.Value == "<<" && k.ShortTag() == "!!merge"
}

// key resolves a mapping key as naut's decoder (yaml.v3) reads it into a
// struct field name: an alias to its anchor, then any scalar's text,
// !!binary decoded. A key that isn't a scalar is an error.
func key(k *yaml.Node) (string, error) {
	k = deref(k)
	if k == nil || k.Kind != yaml.ScalarNode {
		return "", errors.New("a mapping key that isn't a scalar")
	}
	if isMerge(k) {
		return "<<", nil
	}
	var s string
	if err := k.Decode(&s); err != nil {
		return "", errors.New("a mapping key that doesn't decode")
	}
	return normKey(s), nil
}

// scalar is a scalar's text as naut's decoder reads it into a string:
// !!binary decoded, a null empty.
func scalar(n *yaml.Node) (string, error) {
	var s string
	if err := n.Decode(&s); err != nil {
		return "", errors.New("a value that doesn't decode")
	}
	return s, nil
}

// component is one mapping key in a value's path: quoted, so a key can't
// hold a dot, a [0] or a "(document 2)" and read as another path.
func component(at, name string) string {
	if at == "" {
		return strconv.Quote(name)
	}
	return at + "." + strconv.Quote(name)
}

func (out *keys) put(p string, v val) error {
	if _, ok := out.vals[p]; ok {
		return errors.New("a sensitive key reached twice at one path")
	}
	out.vals[p] = v
	return nil
}

func collect(n *yaml.Node, at string, out *keys, budget *int, depth int) error {
	// at has the keys above n, so this pays for them too.
	if !spend(budget, 1, n.Value, at) || depth > 200 {
		return errYAML
	}
	switch n.Kind {
	case yaml.AliasNode:
		return collect(n.Alias, at, out, budget, depth+1)
	case yaml.DocumentNode:
		for _, c := range n.Content {
			if err := collect(c, at, out, budget, depth+1); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for i, c := range n.Content {
			if err := collect(c, at+"["+strconv.Itoa(i)+"]", out, budget, depth+1); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		keys := len(n.Content) / 2
		out.largest = max(out.largest, keys)
		if keys > 1 {
			out.pairs += keys * keys
		}
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			name, err := key(n.Content[i])
			if err != nil {
				return err
			}
			v := n.Content[i+1]
			if name == "<<" {
				// A merge brings the anchor's keys here, at this path, as
				// naut reads them: one mapping or a list of them.
				if m := deref(v); m != nil && m.Kind == yaml.SequenceNode {
					for _, c := range m.Content {
						if err := collect(c, at, out, budget, depth+1); err != nil {
							return err
						}
					}
					continue
				}
				if err := collect(v, at, out, budget, depth+1); err != nil {
					return err
				}
				continue
			}
			if seen[name] {
				return errKeyTwice
			}
			seen[name] = true
			p := component(at, name)
			if SensitiveKeys[name] {
				var b strings.Builder
				start := len(out.ptrs)
				if err := text(v, name, &b, &out.ptrs, budget, depth+1); err != nil {
					return err
				}
				for j := start; j < len(out.ptrs); j++ {
					out.ptrs[j].key = name
				}
				if err := out.put(p, val{key: name, text: b.String()}); err != nil {
					return err
				}
			} else if fileListKeys[name] {
				if err := fileList(v, name, p, out, budget); err != nil {
					return err
				}
			}
			if err := collect(v, p, out, budget, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// fileList takes a file-list key's entries (one scalar or a list of them)
// that aren't unit YAML: they count as a sensitive key, and name files.
func fileList(v *yaml.Node, name, p string, out *keys, budget *int) error {
	v = deref(v)
	ents := []*yaml.Node{v}
	if v.Kind == yaml.SequenceNode {
		ents = v.Content
	}
	var b strings.Builder
	for _, e := range ents {
		e = deref(e)
		if e == nil || e.Kind != yaml.ScalarNode {
			return errors.New("a file list entry that isn't a scalar")
		}
		if !spend(budget, 1, e.Value) || b.Len() > 1<<20 {
			return errYAML
		}
		s, err := scalar(e)
		if err != nil {
			return err
		}
		if s == "" || listedYAML(s) {
			continue
		}
		b.WriteString(strconv.Quote(s) + ",")
		out.ptrs = append(out.ptrs, pointer{key: name, value: s})
	}
	if b.Len() == 0 {
		return nil
	}
	return out.put(p, val{key: name, text: b.String()})
}

// text writes a node's value as text, aliases resolved, and gathers the
// file names in it: every scalar under a key that names a path, as naut
// would read it (!!binary decoded, whatever the tag).
func text(n *yaml.Node, k string, b *strings.Builder, ptrs *[]pointer, budget *int, depth int) error {
	if !spend(budget, 1, n.Value, n.Tag) || depth > 200 || b.Len() > 1<<20 {
		return errYAML
	}
	switch n.Kind {
	case yaml.AliasNode:
		return text(n.Alias, k, b, ptrs, budget, depth+1)
	case yaml.ScalarNode:
		b.WriteString(strconv.Quote(n.Tag + ":" + n.Value))
		if pathKey(k) {
			s, err := scalar(n)
			if err != nil {
				return err
			}
			if s != "" {
				*ptrs = append(*ptrs, pointer{value: s})
			}
		}
	case yaml.MappingNode:
		b.WriteString("{")
		for i := 0; i+1 < len(n.Content); i += 2 {
			if !spend(budget, 0, keyText(n.Content[i])) {
				return errYAML
			}
			name, err := key(n.Content[i])
			if err != nil {
				return err
			}
			b.WriteString(strconv.Quote(name) + ":")
			if err := text(n.Content[i+1], name, b, ptrs, budget, depth+1); err != nil {
				return err
			}
			b.WriteString(",")
		}
		b.WriteString("}")
	default:
		b.WriteString("[")
		for _, c := range n.Content {
			if err := text(c, k, b, ptrs, budget, depth+1); err != nil {
				return err
			}
			b.WriteString(",")
		}
		b.WriteString("]")
	}
	return nil
}
