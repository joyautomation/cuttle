package gitws

import (
	"bytes"
	"context"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/cuttle/internal/builder"
)

// Outputs implements builder.Workspace: the units that have an output at commit, sorted. It
// looks in every YAML file of a unit but its suites, as naut reads tags from files of any
// name: for a tag with the role output, and for a digital or analog output of an I/O list.
// A file that doesn't parse shows none.
func (r *Repo) Outputs(ctx context.Context, commit string) ([]string, error) {
	if err := checkOID("commit", commit); err != nil {
		return nil, err
	}
	files, err := r.unitYAML(ctx, commit)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range sortedKeys(files) {
		if u := builder.UnitOf(p); !slices.Contains(out, u) && !builder.IsSuite(p) && hasOutput(files[p]) {
			out = append(out, u)
		}
	}
	slices.Sort(out)
	return out, nil
}

func hasOutput(data []byte) bool {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	budget := 2000000 // as in sensitive
	for {
		var doc yaml.Node
		if dec.Decode(&doc) != nil {
			return false
		}
		if outputIn(&doc, &budget, 0) {
			return true
		}
	}
}

func outputIn(n *yaml.Node, budget *int, depth int) bool {
	if n = deref(n); n == nil || depth > 100 {
		return false
	}
	if *budget--; *budget < 0 {
		return false
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, err := key(n.Content[i])
			if err != nil {
				continue
			}
			v := ""
			if x := deref(n.Content[i+1]); x != nil && x.Kind == yaml.ScalarNode {
				v = strings.ToLower(x.Value)
			}
			// kind: DO is a row of an I/O list, and DO: {...} a group of a module's channels.
			if k == "role" && v == "output" || k == "kind" && (v == "do" || v == "ao") || (k == "do" || k == "ao") && v == "" {
				return true
			}
		}
	}
	for _, c := range n.Content {
		if outputIn(c, budget, depth+1) {
			return true
		}
	}
	return false
}
