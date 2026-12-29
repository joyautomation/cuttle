package gitws

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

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
	for _, c := range names {
		changed[c.path] = true
	}
	a, err := r.unitYAML(ctx, from)
	if err != nil {
		return nil, err
	}
	b, err := r.unitYAML(ctx, to)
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
	for _, p := range paths {
		ka, ea := sensitive(a[p])
		kb, eb := sensitive(b[p])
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
		keeps := startsToKeep(p, a[p], b[p], ka, kb)
		if keeps {
			// Unless the repo has values there that the unit would start with.
			has, err := r.hasSavedValues(ctx, to, path.Dir(p))
			if err != nil {
				return nil, err
			}
			keeps = !has
		}
		if keeps {
			delete(kb.vals, topRetain)
			delete(ka.vals, topRetain)
			out = append(out, builder.KeyChange{Path: p, Keeps: true})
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
		var keys []string
		for k := range seen {
			keys = append(keys, k)
		}
		if len(keys) > 0 {
			sort.Strings(keys)
			out = append(out, builder.KeyChange{Path: p, Why: "changed: " + strings.Join(keys, ", ")})
		}
	}
	// Files a sensitive key names, on either side: changing one is
	// changing the key's meaning.
	named := map[string]string{}
	for _, side := range []map[string][]byte{a, b} {
		for m, data := range side {
			for p, why := range pointedFiles(m, data) {
				named[p] = why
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
		out = append(out, builder.KeyChange{Path: c, Why: hits[c]})
	}
	return out, nil
}

// topRetain is the path in keys.vals of a manifest's retain: section.
var topRetain = component("", "retain")

// startsToKeep reports whether the change of the file p from a to b, with the sensitive keys ka
// and kb, only makes the unit keep values: its nautilus.yaml had no retain: section, or nothing
// after the key, and has an empty one now. Only what is written out plainly counts, so that the
// card's short line for it never stands for anything else: no anchor, alias, tag or merge.
func startsToKeep(p string, a, b []byte, ka, kb keys) bool {
	if len(strings.Split(p, "/")) != 3 || path.Base(p) != "nautilus.yaml" {
		return false
	}
	plain := func(n *yaml.Node) bool { return n.Anchor == "" && n.Style&yaml.TaggedStyle == 0 }
	if _, had := ka.vals[topRetain]; had {
		n := topLevel(a, "retain")
		if n == nil || !plain(n) || n.Kind != yaml.ScalarNode || n.ShortTag() != "!!null" || n.Value != "" {
			return false
		}
	}
	n := topLevel(b, "retain")
	return n != nil && plain(n) && n.Kind == yaml.MappingNode && len(n.Content) == 0
}

// topLevel is the value that is written after the key at the top of a YAML file of one document,
// nil when there is none.
func topLevel(data []byte, key string) *yaml.Node {
	dec, err := yamlfile.Decoder(data)
	if err != nil {
		return nil
	}
	var doc, more yaml.Node
	if dec.Decode(&doc) != nil || dec.Decode(&more) != io.EOF || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	m := doc.Content[0]
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k := m.Content[i]; k.Kind == yaml.ScalarNode && k.Value == key && k.Anchor == "" && k.Style&yaml.TaggedStyle == 0 {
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

// hasSavedValues reports whether commit has saved values for the unit at dir.
func (r *Repo) hasSavedValues(ctx context.Context, commit, dir string) (bool, error) {
	ents, err := r.lsTree(ctx, commit)
	if err != nil {
		return false, err
	}
	for p := range ents {
		if savedValues(p) && fold(path.Dir(p)) == fold(dir) {
			return true, nil
		}
	}
	return false, nil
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
	var keys []string
	for p, e := range ents {
		if isUnitYAML(p) && (e.mode == modeFile || e.mode == modeExec) {
			keys = append(keys, p)
		}
	}
	sort.Strings(keys)
	out := map[string][]byte{}
	err = r.catBlobs(ctx, keys, ents, func(p string, e entry, data []byte) error {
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
	out := map[string]string{}
	k, err := sensitive(data)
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

// keys is what sensitive finds in one YAML file.
type keys struct {
	vals map[string]val // each sensitive key's path in the file → its value
	ptrs []pointer      // the file and dir names inside sensitive values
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
				return errors.New("a duplicate key")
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
