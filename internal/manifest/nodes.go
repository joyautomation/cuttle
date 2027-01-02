package manifest

import (
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// What the structs can't tell is read from the YAML nodes: whether a key is there at all, also when its value is
// empty, and what lies at a path that the design itself writes. Aliases are followed and merges (`<<`) read as the
// decoder reads them, so that no key can hide behind one.

// field is one key of a mapping. shared says that its value is written elsewhere too: it comes from an alias or a
// merge, or has an anchor.
type field struct {
	key    string
	val    *yaml.Node
	shared bool
}

// fields are the keys of a mapping and what each holds, for every mapping that is asked for.
type fields struct {
	lists map[*yaml.Node][]field
	maps  map[*yaml.Node]map[string]field
}

func newFields() *fields {
	return &fields{map[*yaml.Node][]field{}, map[*yaml.Node]map[string]field{}}
}

// real follows aliases.
func real(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n != nil && n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
		return real(n.Content[0])
	}
	return n
}

// keyText is a key as the decoder reads it: one can be written in base64.
func keyText(n *yaml.Node) string {
	n = real(n)
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!binary" {
		var s string
		if n.Decode(&s) == nil {
			return s
		}
	}
	return n.Value
}

// isMerge is the decoder's own rule: a tag alone makes no merge of another key.
func isMerge(k *yaml.Node) bool {
	return k.Kind == yaml.ScalarNode && k.Value == "<<" && (k.Tag == "" || k.Tag == "!" || k.ShortTag() == "!!merge")
}

// of lists the keys of n in the order that they are written, a mapping's own before those that it merges. Of one
// that is there twice the first counts.
func (x *fields) of(n *yaml.Node) []field {
	n = real(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	if fs, ok := x.lists[n]; ok {
		return fs
	}
	var own, merged []field
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if !isMerge(k) {
			own = append(own, field{keyText(k), real(v), v.Kind == yaml.AliasNode || v.Anchor != ""})
			continue
		}
		from := []*yaml.Node{v}
		if r := real(v); r.Kind == yaml.SequenceNode {
			from = r.Content
		}
		for _, m := range from {
			merged = append(merged, x.of(m)...)
		}
	}
	seen := map[string]field{}
	var out []field
	for i, f := range append(own, merged...) {
		if _, ok := seen[f.key]; ok {
			continue
		}
		f.shared = f.shared || i >= len(own)
		seen[f.key] = f
		out = append(out, f)
	}
	x.lists[n], x.maps[n] = out, seen
	return out
}

func (x *fields) get(n *yaml.Node, key string) (field, bool) {
	x.of(n)
	f, ok := x.maps[real(n)][key]
	return f, ok
}

// maxPath is how long a path that a design writes may be.
const maxPath = 500

// maxLooks is how many values one path may lead past. Only a file that is made for it has more.
const maxLooks = 1000

// found is what lies at a path.
type found struct {
	node   *yaml.Node
	steps  []string // the keys, and [n] for a place in a list
	shared bool
}

// at finds every value that path can mean below n: keys with a dot between them, and [n] for a place in a list. A
// key can have dots of its own, so there can be more than one.
func (x *fields) at(n *yaml.Node, path string) []found {
	if path == "" || len(path) > maxPath {
		return nil
	}
	type state struct {
		node *yaml.Node
		pos  int
	}
	var out []found
	ways := map[state]int{} // the same value reached by two ways is one that can't be told
	todo := []struct {
		found
		pos int
	}{{found{node: real(n)}, 0}}
	step := func(from found, v *yaml.Node, name string, shared bool, end int) {
		f := found{v, append(from.steps[:len(from.steps):len(from.steps)], name), from.shared || shared}
		if end == len(path) {
			out = append(out, f)
			return
		}
		if path[end] == '.' {
			end++
		}
		if s := (state{v, end}); ways[s] < 2 {
			ways[s]++
			todo = append(todo, struct {
				found
				pos int
			}{f, end})
		}
	}
	for looked := 0; len(todo) > 0; looked++ {
		if looked > maxLooks {
			return nil
		}
		at := todo[0]
		todo = todo[1:]
		if at.pos >= len(path) || at.node == nil {
			continue
		}
		switch rest := path[at.pos:]; at.node.Kind {
		case yaml.SequenceNode:
			num, _, ok := strings.Cut(strings.TrimPrefix(rest, "["), "]")
			i, err := strconv.Atoi(num)
			end := at.pos + len(num) + 2
			if !ok || rest[0] != '[' || err != nil || strconv.Itoa(i) != num || i < 0 || i >= len(at.node.Content) ||
				end < len(path) && path[end] != '.' && path[end] != '[' {
				continue
			}
			v := at.node.Content[i]
			step(at.found, real(v), "["+num+"]", v.Kind == yaml.AliasNode || v.Anchor != "", end)
		case yaml.MappingNode:
			if at.pos > 0 && path[at.pos-1] != '.' {
				continue // a place in a list, and this is none
			}
			for end := at.pos + 1; end <= len(path); end++ {
				if end < len(path) && path[end] != '.' && path[end] != '[' {
					continue
				}
				if f, ok := x.get(at.node, path[at.pos:end]); ok {
					step(at.found, f.val, f.key, f.shared, end)
				}
			}
		}
	}
	return out
}

// isNull says that there is no value.
func isNull(n *yaml.Node) bool {
	return n == nil || n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null"
}

// isValue says that n is one value: a word or a number, or a list of them.
func isValue(n *yaml.Node) bool {
	if n.Kind == yaml.SequenceNode {
		for _, c := range n.Content {
			if c = real(c); c.Kind != yaml.ScalarNode || isNull(c) {
				return false
			}
		}
		return len(n.Content) > 0
	}
	return n.Kind == yaml.ScalarNode && !isNull(n)
}
