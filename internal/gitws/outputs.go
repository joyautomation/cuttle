package gitws

import (
	"bytes"
	"context"
	"io"
	"path"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/cuttle/internal/builder"
)

// Declared implements builder.Workspace. It looks for outputs in every YAML file of a unit but
// its suites, and in each file that a YAML file of the unit names under tag-files, whatever
// its name: for a tag with the role output, and for a digital or analog output of an I/O
// list. A unit is unclear when a YAML file at its root, or a file named under tag-files, isn't
// there as a plain file or doesn't parse.
func (r *Repo) Declared(ctx context.Context, commit string) (builder.Declared, error) {
	var d builder.Declared
	if err := checkOID("commit", commit); err != nil {
		return d, err
	}
	ents, err := r.lsTree(ctx, commit)
	if err != nil {
		return d, err
	}
	files, err := r.unitYAML(ctx, commit)
	if err != nil {
		return d, err
	}
	outs, unclear, named := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, p := range sortedKeys(files) {
		if builder.IsSuite(p) {
			continue
		}
		u := builder.UnitOf(p)
		x := readDecl(files[p])
		outs[u] = outs[u] || x.output
		if !x.whole && path.Dir(p) == "units/"+u {
			unclear[u] = true
		}
		for _, v := range x.tagFiles {
			// naut takes the name from the unit's root; the file's own folder counts too, in case.
			found := false
			for _, dir := range []string{"units/" + u, path.Dir(p)} {
				q := path.Join(dir, v)
				e, ok := ents[q]
				if v != "" && !path.IsAbs(v) && builder.UnitOf(q) == u && ok && (e.mode == modeFile || e.mode == modeExec) {
					named[q], found = true, true
				}
			}
			unclear[u] = unclear[u] || !found
		}
	}
	var rest []string // those that the loop above didn't read
	for _, p := range sortedKeys(named) {
		if _, ok := files[p]; !ok || builder.IsSuite(p) {
			rest = append(rest, p)
		} else if !readDecl(files[p]).whole {
			unclear[builder.UnitOf(p)] = true
		}
	}
	err = r.catBlobs(ctx, rest, ents, func(p string, _ entry, data []byte) error {
		u, x := builder.UnitOf(p), readDecl(data)
		outs[u], unclear[u] = outs[u] || x.output, unclear[u] || !x.whole
		return nil
	})
	if err != nil {
		return d, err
	}
	return builder.Declared{Outputs: trueKeys(outs), TagFiles: trueKeys(named), Unclear: trueKeys(unclear)}, nil
}

func trueKeys(m map[string]bool) []string {
	var out []string
	for _, k := range sortedKeys(m) {
		if m[k] {
			out = append(out, k)
		}
	}
	return out
}

// decl is what one YAML file declares.
type decl struct {
	output   bool
	tagFiles []string // as written
	whole    bool     // all of it could be read
}

func readDecl(data []byte) decl {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	d, budget := decl{whole: true}, 2000000 // as in sensitive
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err == io.EOF {
			return d
		} else if err != nil {
			d.whole = false
			return d
		}
		d.read(&doc, &budget, 0)
	}
}

func (d *decl) read(n *yaml.Node, budget *int, depth int) {
	if n = deref(n); n == nil {
		return
	}
	if *budget--; *budget < 0 || depth > 100 {
		d.whole = false
		return
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, err := key(n.Content[i])
			if err != nil {
				continue
			}
			x := deref(n.Content[i+1])
			if k == "tag-files" && x != nil {
				d.names(x)
			}
			v := ""
			if x != nil && x.Kind == yaml.ScalarNode {
				v = strings.ToLower(x.Value)
			}
			// kind: DO is a row of an I/O list, and DO: {...} a group of a module's channels.
			if k == "role" && v == "output" || k == "kind" && (v == "do" || v == "ao") || (k == "do" || k == "ao") && v == "" {
				d.output = true
			}
		}
	}
	for _, c := range n.Content {
		d.read(c, budget, depth+1)
	}
}

// names takes the value of tag-files: a list of names.
func (d *decl) names(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" {
		return
	}
	if n.Kind != yaml.SequenceNode {
		d.whole = false
		return
	}
	for _, c := range n.Content {
		c = deref(c)
		if c == nil || c.Kind != yaml.ScalarNode {
			d.whole = false
			continue
		}
		v, err := scalar(c)
		if err != nil {
			d.whole = false
			continue
		}
		d.tagFiles = append(d.tagFiles, v)
	}
}
