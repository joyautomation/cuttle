// Package yamlfile decodes YAML that an agent may have written.
package yamlfile

import (
	"bytes"
	"errors"
	"io"

	"gopkg.in/yaml.v3"
)

// ErrTooLarge is the error for a file that says too much, or is too deep.
var ErrTooLarge = errors.New("too large or too deep, counting what its aliases repeat")

// ErrSameKey is the error for a mapping that has one key twice. Where yaml.v3
// decodes one, it refuses it too, but it makes a text for every pair of the keys first.
var ErrSameKey = errors.New("the same key twice in one mapping")

// ErrTooManyKeys is the error for a mapping with more than 10,000 keys, or mappings that are as
// much work together: yaml.v3 compares every two keys of a mapping that it decodes.
var ErrTooManyKeys = errors.New("too many keys: more than 2,000 in one mapping, or in several large ones as much work")

const (
	// budget bounds one file: every node counts each time that it is reached, also through an
	// alias, and one with a long value or tag for more. A key counts for its length only: a big
	// table of small rows isn't a bomb. yaml.v3 has a bound of its own on aliases, but it doesn't
	// look at how long a value or a tag is, and it can copy them each time.
	budget   = 2000000
	maxDepth = 200

	// maxDirective is how long a %TAG line may be. The parser itself copies what the line stands
	// for into every node that uses it, so no count of the nodes comes in time.
	maxDirective = 100
	// maxDirectives is how many of them a file may have. The parser looks through all of them
	// for each new one, and for each tag that uses one.
	maxDirectives = 100

	// maxKeys is how many keys one mapping may have. maxPairs bounds them over a file: the square
	// of the number of keys of each mapping, also each time that an alias reaches it, all added.
	maxKeys  = 2000
	maxPairs = 200000000
)

// Decoder is yaml.NewDecoder, for who reads nodes and counts them. A file with a long %TAG line,
// or with very many, is ErrTooLarge.
func Decoder(data []byte) (*yaml.Decoder, error) {
	plain := data
	if bytes.IndexByte(data, 0) >= 0 {
		plain = bytes.ReplaceAll(data, []byte{0}, nil) // UTF-16, which yaml.v3 reads too
	}
	lines := 0
	for {
		_, rest, ok := bytes.Cut(plain, []byte("%TAG"))
		if !ok {
			return yaml.NewDecoder(bytes.NewReader(data)), nil
		}
		// No further than the limit: one line can have the word very many times.
		near := rest[:min(len(rest), maxDirective+1)]
		end := bytes.IndexAny(near, "\r\n")
		if end < 0 {
			end = len(near)
		}
		if len(rest) > 0 && (rest[0] == ' ' || rest[0] == '\t') {
			if lines++; lines > maxDirectives || end > maxDirective {
				return nil, ErrTooLarge
			}
		}
		plain = rest
	}
}

// Unmarshal is yaml.Unmarshal, but a file that Check refuses is its error, with nothing decoded.
func Unmarshal(data []byte, into any) error {
	if err := Check(data); err != nil {
		return err
	}
	return yaml.Unmarshal(data, into)
}

// Check says whether data's first document parses, is within the bound and has no key twice.
func Check(data []byte) error {
	dec, err := Decoder(data)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := dec.Decode(&doc); err == io.EOF {
		return nil // an empty file, as yaml.Unmarshal takes it
	} else if err != nil {
		return err
	}
	left, pairs := budget, maxPairs
	return within(&doc, &left, &pairs, 0)
}

// spend takes the cost of n's texts, and n nodes, from left.
func spend(left *int, nodes int, n *yaml.Node) error {
	if *left -= nodes + len(n.Value)/64 + len(n.Tag)/64; *left < 0 {
		return ErrTooLarge
	}
	return nil
}

func within(n *yaml.Node, left, pairs *int, depth int) error {
	if n == nil {
		return nil
	}
	if err := spend(left, 1, n); err != nil {
		return err
	}
	if depth > maxDepth {
		return ErrTooLarge
	}
	if n.Kind == yaml.AliasNode {
		return within(n.Alias, left, pairs, depth+1)
	}
	if n.Kind == yaml.MappingNode {
		if err := sameKey(n); err != nil {
			return err
		}
		keys := len(n.Content) / 2
		if keys > 1 { // one key is compared with none
			if keys > maxKeys || keys*keys > *pairs {
				return ErrTooManyKeys
			}
			*pairs -= keys * keys
		}
	}
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			k := c
			if k.Kind == yaml.AliasNode {
				if err := spend(left, 0, k); err != nil { // its own name, which sameKey reads
					return err
				}
				k = k.Alias
			}
			if k != nil && k.Kind == yaml.ScalarNode {
				if err := spend(left, 0, k); err != nil {
					return err
				}
				continue
			}
		}
		if err := within(c, left, pairs, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// sameKey looks for two keys that yaml.v3 takes for the same.
func sameKey(m *yaml.Node) error {
	if len(m.Content) <= 2 {
		return nil
	}
	type key struct {
		kind  yaml.Kind
		value string
	}
	seen := make(map[key]bool, len(m.Content)/2)
	for i := 0; i < len(m.Content); i += 2 {
		k := key{m.Content[i].Kind, m.Content[i].Value}
		if seen[k] {
			return ErrSameKey
		}
		seen[k] = true
	}
	return nil
}
