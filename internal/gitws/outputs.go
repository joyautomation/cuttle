package gitws

import (
	"context"
	"io"
	"path"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// Declared implements builder.Workspace. It looks for outputs in every YAML file of a unit but
// its suites, and in each file that a YAML file of the unit names under tag-files, whatever
// its name: for a tag with the role output, and for a digital or analog output of an I/O
// list. A unit is unclear when a YAML file at its root, or a file named under tag-files, isn't
// there as a plain file or doesn't parse, and when its files take more than declBudget to read.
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
	budgets, whole := map[string]*int{}, map[string]bool{} // by unit, by file
	read := func(p string, data []byte) decl {
		u := builder.UnitOf(p)
		if budgets[u] == nil {
			n := declBudget
			budgets[u] = &n
		}
		x := readDecl(data, budgets[u])
		outs[u], whole[p] = outs[u] || x.output, x.whole
		if *budgets[u] < 0 {
			unclear[u] = true
		}
		return x
	}
	for p, e := range ents { // a link: unitYAML leaves it out
		if u := builder.UnitOf(p); isUnitYAML(p) && path.Dir(p) == "units/"+u && !builder.IsSuite(p) && e.mode != modeFile && e.mode != modeExec {
			unclear[u] = true
		}
	}
	for _, p := range sortedKeys(files) {
		if builder.IsSuite(p) {
			continue
		}
		u := builder.UnitOf(p)
		x := read(p, files[p])
		if !x.whole && path.Dir(p) == "units/"+u {
			unclear[u] = true
		}
		for v := range x.tagFiles {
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
		} else if !whole[p] {
			unclear[builder.UnitOf(p)] = true
		}
	}
	err = r.catBlobs(ctx, rest, ents, func(p string, _ entry, data []byte) error {
		if !read(p, data).whole {
			unclear[builder.UnitOf(p)] = true
		}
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

const (
	// declBudget bounds what is read of one unit's files: every node, key and name counts each
	// time that it is reached, also through an alias, and a long one for more.
	declBudget = 2000000
	// maxTagFiles is the most names that are taken from one file.
	maxTagFiles = 1000
)

// decl is what one YAML file declares.
type decl struct {
	output   bool
	tagFiles map[string]bool // as written
	whole    bool            // all of it could be read
	budget   *int
}

func readDecl(data []byte, budget *int) decl {
	d := decl{tagFiles: map[string]bool{}, whole: true, budget: budget}
	dec, err := yamlfile.Decoder(data)
	if err != nil {
		d.whole = false
		return d
	}
	for d.spend(nil) {
		var doc yaml.Node
		if err := dec.Decode(&doc); err == io.EOF {
			return d
		} else if err != nil {
			d.whole = false
			return d
		}
		d.read(&doc, 0)
	}
	return d
}

// spend takes what it costs to look at n from the budget. False: it is used up, and what is
// left of the file isn't read.
func (d *decl) spend(n *yaml.Node) bool {
	*d.budget--
	if n != nil {
		*d.budget -= len(n.Value) / 64
	}
	if *d.budget < 0 {
		d.whole = false
	}
	return *d.budget >= 0
}

func (d *decl) read(n *yaml.Node, depth int) {
	if n = deref(n); n == nil {
		return
	}
	if depth > 100 {
		d.whole = false
		return
	}
	if !d.spend(n) {
		return
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if !d.spend(deref(n.Content[i])) {
				return
			}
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
				if !d.spend(x) {
					return
				}
				v = strings.ToLower(x.Value)
			}
			// kind: DO is a row of an I/O list, and DO: {...} a group of a module's channels.
			if k == "role" && v == "output" || k == "kind" && (v == "do" || v == "ao") || (k == "do" || k == "ao") && v == "" {
				d.output = true
			}
		}
	}
	for _, c := range n.Content {
		if d.read(c, depth+1); *d.budget < 0 {
			return
		}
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
		if !d.spend(c) {
			return
		}
		if c == nil || c.Kind != yaml.ScalarNode {
			d.whole = false
			continue
		}
		v, err := scalar(c)
		if err != nil {
			d.whole = false
			continue
		}
		if !d.tagFiles[v] && len(d.tagFiles) == maxTagFiles {
			d.whole = false
			return
		}
		d.tagFiles[v] = true
	}
}
