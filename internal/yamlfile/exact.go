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
// ways of writing, a number that is cut to fit, and a key that a type which decodes itself doesn't know. Each is an
// error here. It is for a file that Check and the decoder, with KnownFields, have taken.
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
	x := newExact(plain)
	for _, n := range doc.Content {
		x.walk(n, reflect.TypeOf(into))
	}
	if len(x.bad) == 0 {
		return nil
	}
	return errors.New(strings.Join(x.bad, "; "))
}

// Shaped is a type with an UnmarshalYAML of its own that says what it makes of a node: Shape gives a value of the type
// that n is decoded into, or nil when that is for the type alone to know. An inline map in a struct takes the keys
// that the struct doesn't name.
type Shaped interface{ Shape(n *yaml.Node) any }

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
	own   map[*yaml.Node]map[string]bool // ownKeys
	keys  int                            // how many keys were read, which is what the work goes by
	bad   []string
}

func newExact(plain bool) *exact {
	return &exact{plain: plain, seen: map[place]bool{}, own: map[*yaml.Node]map[string]bool{}}
}

func (x *exact) say(n *yaml.Node, format string, args ...any) {
	if len(x.bad) < maxBad {
		x.bad = append(x.bad, fmt.Sprintf("line %d: ", n.Line)+fmt.Sprintf(format, args...))
	}
}

var (
	unmarshaler = reflect.TypeFor[yaml.Unmarshaler]()
	shaped      = reflect.TypeFor[Shaped]()
	nodeType    = reflect.TypeFor[yaml.Node]()
	plainNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?$`)
)

// target is t without pointers, or nil when the type doesn't say what the decoder makes of n.
func target(t reflect.Type, n *yaml.Node) reflect.Type {
	for t != nil {
		switch {
		case t.Kind() != reflect.Pointer && reflect.PointerTo(t).Implements(shaped):
			t = reflect.TypeOf(reflect.New(t).Interface().(Shaped).Shape(n))
			continue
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
	n = followed(n)
	t = target(t, n)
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
	var elem reflect.Type // of a map, and of a struct's inline map
	whole := false        // the keys are numbers
	if t != nil && t.Kind() == reflect.Struct {
		known = map[string]reflect.Type{}
		elem = fieldsOf(t, known)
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
		text, ok := x.keyOf(k, whole)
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
		if f, ok := known[text]; ok {
			in = f
		} else if known != nil && elem == nil {
			x.say(k, "%q is no key that can be here", text)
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
		}
	}
	if len(odd) > 0 {
		merged := x.merged(n)
		for _, text := range odd {
			if merged[text] {
				x.say(n, "%q is in a merge too, and would be taken from there: write the key in quotes", text)
			}
		}
	}
}

// merged are the keys that the mapping n merges, also through the merges of what it merges.
func (x *exact) merged(n *yaml.Node) map[string]bool {
	out := map[string]bool{}
	seen := map[*yaml.Node]bool{n: true}
	for todo := []*yaml.Node{n}; len(todo) > 0; {
		at := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for i := 0; i+1 < len(at.Content); i += 2 {
			if !merge(at.Content[i]) {
				continue
			}
			from := []*yaml.Node{at.Content[i+1]}
			if from[0].Kind == yaml.SequenceNode {
				from = from[0].Content
			}
			for _, m := range from {
				if m = followed(m); m.Kind != yaml.MappingNode || seen[m] {
					continue
				}
				seen[m] = true
				todo = append(todo, m)
				for text := range x.ownKeys(m) {
					out[text] = true
				}
			}
		}
	}
	return out
}

// ownKeys are the keys that are written in the mapping m, as words. It reads them once.
func (x *exact) ownKeys(m *yaml.Node) map[string]bool {
	out, ok := x.own[m]
	if !ok {
		out = map[string]bool{}
		for i := 0; i+1 < len(m.Content); i += 2 {
			if k := followed(m.Content[i]); !merge(m.Content[i]) && !null(k) {
				if text, ok := x.keyOf(k, false); ok {
					out[text] = true
				}
			}
		}
		x.own[m] = out
	}
	return out
}

// keyOf is a key as the decoder reads it. ok is false when it is none that it takes.
func (x *exact) keyOf(k *yaml.Node, whole bool) (text string, ok bool) {
	x.keys++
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

// fieldsOf adds the keys of a struct and their types to known, those of its inline structs too. rest is the type of
// every other key, when the struct has an inline map.
func fieldsOf(t reflect.Type, known map[string]reflect.Type) (rest reflect.Type) {
	for i := range t.NumField() {
		f := t.Field(i)
		name, opts, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		switch {
		case f.PkgPath != "" && !f.Anonymous, name == "-":
		case strings.Contains(opts, "inline") && f.Type.Kind() == reflect.Map:
			rest = f.Type.Elem()
		case strings.Contains(opts, "inline"):
			if r := fieldsOf(f.Type, known); r != nil {
				rest = r
			}
		case name == "":
			known[strings.ToLower(f.Name)] = f.Type
		default:
			known[name] = f.Type
		}
	}
	return rest
}
