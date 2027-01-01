// Package yamlfile decodes YAML that an agent may have written.
package yamlfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
)

// ErrTooLarge is the error for a file that says too much, or is too deep.
var ErrTooLarge = errors.New("too large or too deep, counting what its aliases repeat")

// ErrSameKey is the error for a mapping that has one key twice. Where yaml.v3
// decodes one, it refuses it too, but it makes a text for every pair of the keys first.
var ErrSameKey = errors.New("the same key twice in one mapping")

// ErrTooManyKeys is the error for a mapping with more than MaxKeys keys, or mappings that are as
// much work together: yaml.v3 compares every two keys of a mapping that it decodes.
var ErrTooManyKeys = errors.New("too many keys: more than 10,000 in one mapping, or in several large ones as much work")

// ErrTagLines is the error for %TAG lines past their bounds. It is also ErrTooLarge.
var ErrTagLines = fmt.Errorf("more than 100 %%TAG lines, or one over 100 bytes: %w", ErrTooLarge)

// ErrTooMuch is the error for a file past what an Allowance has left.
var ErrTooMuch = errors.New("too much to read in one go, with the files read before it")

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
	// failedNodes is the least that a file which doesn't read takes of an Allowance.
	failedNodes = 1000000

	// MaxKeys is how many keys one mapping may have: naut keys some by tag name. MaxPairs bounds
	// them over a file: the square of the number of keys of each mapping, also each time that an
	// alias reaches it, all added. It is room for three mappings of MaxKeys.
	MaxKeys  = 10000
	MaxPairs = 3 * MaxKeys * MaxKeys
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
				return nil, ErrTagLines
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
	_, _, err := check(data)
	return err
}

// ErrSecond is the error for a file with more than one document, of which only the first would be read.
var ErrSecond = errors.New("more than one YAML document (a line with --- begins another), and only the first would be read")

// Single is Check, for who reads all that a file says: a second document in it is an error, also an empty one.
func Single(data []byte) error {
	if err := Check(data); err != nil {
		return err
	}
	dec, err := Decoder(data)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if err == io.EOF {
			return nil
		}
		return err
	}
	if err := dec.Decode(&doc); err != io.EOF {
		return ErrSecond
	}
	return nil
}

// check is Check, and says what of the two bounds the file used.
func check(data []byte) (nodes, pairs int, err error) {
	dec, err := Decoder(data)
	if err != nil {
		return 0, 0, err
	}
	var doc yaml.Node
	if err := dec.Decode(&doc); err == io.EOF {
		return 0, 0, nil // an empty file, as yaml.Unmarshal takes it
	} else if err != nil {
		return 0, 0, err
	}
	left, room := budget, MaxPairs
	err = within(&doc, &left, &room, 0)
	return budget - left, MaxPairs - room, err
}

// Allowance bounds all the files of one reading together, whatever they are called: each file is
// within Check's bounds, and many of them would still hold their reader for minutes.
type Allowance struct{ nodes, pairs int }

// NewAllowance is room for a large site: some millions of nodes, a billion pairs of keys.
func NewAllowance() *Allowance { return &Allowance{nodes: 8000000, pairs: 1000000000} }

// Unmarshal is the package's Unmarshal, out of a. A file past what is left is ErrTooMuch, and so
// is each one after it.
func (a *Allowance) Unmarshal(data []byte, into any) error {
	if a.nodes < 0 || a.pairs < 0 {
		return ErrTooMuch
	}
	nodes, pairs, err := check(data)
	if err != nil {
		// It may have been read nearly to its end.
		nodes = max(nodes, failedNodes)
	}
	a.nodes -= nodes + len(data)/16
	a.pairs -= pairs
	if err != nil {
		return err
	}
	if a.nodes < 0 || a.pairs < 0 {
		return ErrTooMuch
	}
	return yaml.Unmarshal(data, into)
}

// Spent says that nothing more fits.
func (a *Allowance) Spent() bool { return a.nodes < 0 || a.pairs < 0 }

// Parsed takes from a the cost of a file that was parsed into doc and not decoded, which costs
// no pairs of keys, or of one that didn't parse, with a nil doc. Past what is left is ErrTooMuch.
func (a *Allowance) Parsed(data []byte, doc *yaml.Node) error {
	nodes := failedNodes
	if doc != nil {
		nodes = count(doc)
	}
	a.nodes -= nodes + len(data)/16
	if a.Spent() {
		return ErrTooMuch
	}
	return nil
}

// count is what within takes for n: a node for each but a mapping's scalar keys, and more for long
// texts. What an alias names counts where it is written.
func count(n *yaml.Node) int {
	nodes := 1 + len(n.Value)/64 + len(n.Tag)/64
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 && c.Kind == yaml.ScalarNode {
			nodes += len(c.Value)/64 + len(c.Tag)/64
			continue
		}
		nodes += count(c)
	}
	return nodes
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
			if keys > MaxKeys || keys*keys > *pairs {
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
