package yamlfile

import (
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Exact says what of a file yaml.v3 leaves out, or takes for another value, without an error when it decodes the
// file into the type of into: an entry whose key is null, an empty entry of a list, a key that is there twice in two
// ways of writing, a number that is cut to fit. Each is an error here. It is for a file that Check and the
// decoder have taken.
//
// With plain the file may also not use what makes one thing look like another: a tag (`!!str`), an alias as a key, a
// merge (`<<`), an empty key, a key with no value, or a number in another way than with plain digits.
func Exact(data []byte, into any, plain bool) error {
	dec, err := Decoder(data)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := dec.Decode(&doc); err == io.EOF {
		return nil
	} else if err != nil {
		return err
	}
	x := exact{plain: plain, seen: map[place]bool{}}
	for _, n := range doc.Content {
		x.walk(n, reflect.TypeOf(into))
	}
	if len(x.bad) == 0 {
		return nil
	}
	return errors.New(strings.Join(x.bad, "; "))
}

// maxBad is how many of its problems a file's error names.
const maxBad = 10

// place is a node as it is decoded into a type. An alias can lead to one very many times.
type place struct {
	n *yaml.Node
	t reflect.Type
}

type exact struct {
	plain bool
	seen  map[place]bool
	bad   []string
}

func (x *exact) say(n *yaml.Node, format string, args ...any) {
	if len(x.bad) < maxBad {
		x.bad = append(x.bad, fmt.Sprintf("line %d: ", n.Line)+fmt.Sprintf(format, args...))
	}
}

var (
	unmarshaler = reflect.TypeFor[yaml.Unmarshaler]()
	nodeType    = reflect.TypeFor[yaml.Node]()
	plainNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?$`)
)

// target is t without pointers, or nil when the type doesn't say what the decoder makes of a node.
func target(t reflect.Type) reflect.Type {
	for t != nil {
		switch {
		case t == nodeType, t.Kind() == reflect.Interface, reflect.PointerTo(t).Implements(unmarshaler):
			return nil
		case t.Kind() != reflect.Pointer:
			return t
		}
		t = t.Elem()
	}
	return nil
}

func followed(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

func null(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null"
}

// merge is yaml.v3's own rule.
func merge(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Value == "<<" && (n.Tag == "" || n.Tag == "!" || n.ShortTag() == "!!merge")
}

// walk looks at n, which is decoded into t.
func (x *exact) walk(n *yaml.Node, t reflect.Type) {
	n, t = followed(n), target(t)
	if x.seen[place{n, t}] {
		return
	}
	x.seen[place{n, t}] = true
	if x.plain && n.Style&yaml.TaggedStyle != 0 {
		x.say(n, "a tag (%s): write the value as it is", n.Tag)
	}
	switch n.Kind {
	case yaml.MappingNode:
		x.mapping(n, t)
	case yaml.SequenceNode:
		var elem reflect.Type
		if t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
			elem = t.Elem()
		}
		for _, c := range n.Content {
			if null(followed(c)) {
				x.say(c, "there is nothing in this entry of a list")
				continue
			}
			x.walk(c, elem)
		}
	case yaml.ScalarNode:
		x.number(n, t)
	}
}

func (x *exact) number(n *yaml.Node, t reflect.Type) {
	if t == nil || null(n) {
		return
	}
	whole := t.Kind() >= reflect.Int && t.Kind() <= reflect.Uintptr
	if !whole && t.Kind() != reflect.Float64 && t.Kind() != reflect.Float32 {
		return
	}
	if x.plain && !plainNumber.MatchString(n.Value) {
		x.say(n, "%q: write the number with plain digits", n.Value)
		return
	}
	var f float64
	if whole && n.ShortTag() == "!!float" && (n.Decode(&f) != nil || f != math.Trunc(f) || math.Abs(f) > 1<<53) {
		x.say(n, "%q is not a whole number", n.Value)
	}
}

func (x *exact) mapping(n *yaml.Node, t reflect.Type) {
	var known map[string]reflect.Type
	var elem reflect.Type
	whole := false // the keys are numbers
	if t != nil && t.Kind() == reflect.Struct {
		known = map[string]reflect.Type{}
		fieldsOf(t, known)
	} else if t != nil && t.Kind() == reflect.Map {
		elem = t.Elem()
		whole = t.Key().Kind() == reflect.Int
	}
	seen := map[string]bool{}
	var odd []string // the item's own keys that the decoder doesn't know again in a merge: it takes the merge's
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if merge(k) {
			if x.plain {
				x.say(k, "a merge (<<): write the keys out")
			}
			continue
		}
		if k.Kind == yaml.AliasNode && x.plain {
			x.say(k, "an alias as a key: write the key out")
		}
		k = followed(k)
		if null(k) {
			x.say(k, "an entry without a key")
			continue
		}
		text, ok := keyOf(k, whole)
		if !ok {
			continue // the decoder has refused it, or what decodes it itself says so
		}
		if whole && !x.plain {
			x.number(k, t.Key())
		}
		if x.plain {
			switch {
			case k.Style&yaml.TaggedStyle != 0:
				x.say(k, "a key with a tag (%s): write the key as it is", k.Tag)
			case text == "":
				x.say(k, "an empty key")
			case whole && text != k.Value:
				x.say(k, "%q: write the number with plain digits", k.Value)
			case null(followed(v)):
				x.say(k, "%q has no value: leave the key out, or write {} for an item with nothing to say", text)
			}
		}
		same := text
		if t == nil { // free form: the decoder takes 10 and 0xA for one key, and 10.0 for another
			var v any
			if k.Decode(&v) == nil {
				same = fmt.Sprintf("%T %v", v, v)
			}
		}
		if seen[same] {
			x.say(k, "%q is there twice, written in two ways", text)
		}
		seen[same] = true
		if !whole && known == nil && k.ShortTag() != "!!str" && k.ShortTag() != "!!binary" {
			odd = append(odd, text)
		}
		in := elem
		if known != nil {
			in = known[text]
		}
		x.walk(v, in)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if !merge(n.Content[i]) {
			continue
		}
		from := []*yaml.Node{n.Content[i+1]}
		if from[0].Kind == yaml.SequenceNode {
			from = from[0].Content
		}
		for _, m := range from {
			x.walk(m, t)
			m = followed(m)
			for _, text := range odd {
				for j := 0; j+1 < len(m.Content); j += 2 {
					if got, ok := keyOf(followed(m.Content[j]), whole); ok && got == text {
						x.say(n.Content[i], "%q is in the merge too, and would be taken from there: write the key in quotes", text)
					}
				}
			}
		}
	}
}

// keyOf is a key as the decoder reads it. ok is false when it is none that it takes.
func keyOf(k *yaml.Node, whole bool) (text string, ok bool) {
	if k.Kind != yaml.ScalarNode {
		return "", false
	}
	if whole {
		var i int
		if k.Decode(&i) != nil {
			return "", false
		}
		return fmt.Sprint(i), true
	}
	return text, k.Decode(&text) == nil
}

// fieldsOf adds the keys of a struct and their types to known, those of its inline structs too.
func fieldsOf(t reflect.Type, known map[string]reflect.Type) {
	for i := range t.NumField() {
		f := t.Field(i)
		name, rest, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		switch {
		case f.PkgPath != "" && !f.Anonymous, name == "-":
		case strings.Contains(rest, "inline"):
			fieldsOf(f.Type, known)
		case name == "":
			known[strings.ToLower(f.Name)] = f.Type
		default:
			known[name] = f.Type
		}
	}
}
