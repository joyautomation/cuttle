// Package yamlfile decodes YAML that an agent may have written.
package yamlfile

import (
	"errors"

	"gopkg.in/yaml.v3"
)

// ErrTooLarge is the error for a file that says too much, or is too deep.
var ErrTooLarge = errors.New("too large or too deep, counting what its aliases repeat")

const (
	// budget bounds one file: every node counts each time that it is reached, also through an
	// alias, and a long one for more. A key counts for its length only, as when a change is read
	// in (gitws), so that a file which passed there isn't too large here. yaml.v3 has a bound of its own on aliases, but
	// it doesn't look at how long a value is, and it can copy the value each time.
	budget   = 2000000
	maxDepth = 200
)

// Unmarshal is yaml.Unmarshal, but a file past the bound is ErrTooLarge, with nothing decoded.
func Unmarshal(data []byte, into any) error {
	if err := Check(data); err != nil {
		return err
	}
	return yaml.Unmarshal(data, into)
}

// Check says whether data's first document parses and is within the bound.
func Check(data []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return err
	}
	left := budget
	if !within(&doc, &left, 0) {
		return ErrTooLarge
	}
	return nil
}

func within(n *yaml.Node, left *int, depth int) bool {
	if n == nil {
		return true
	}
	if *left -= 1 + len(n.Value)/64; *left < 0 || depth > maxDepth {
		return false
	}
	if n.Kind == yaml.AliasNode {
		return within(n.Alias, left, depth+1)
	}
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			k := c
			if k.Kind == yaml.AliasNode {
				k = k.Alias
			}
			if k != nil && k.Kind == yaml.ScalarNode {
				if *left -= len(k.Value) / 64; *left < 0 {
					return false
				}
				continue
			}
		}
		if !within(c, left, depth+1) {
			return false
		}
	}
	return true
}
