package yamlfile

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type exactDoc struct {
	Words map[string]string `yaml:"words"`
	Items map[string]struct {
		Name string `yaml:"name"`
	} `yaml:"items"`
	Any map[string]any `yaml:"any"`
}

// An item's own key that is no text loses to the same key of a merge, however deep the merge has it.
func TestAMergeThroughAMerge(t *testing.T) {
	for y, bad := range map[string]bool{
		"items:\n  <<: &m\n    <<: {10: {name: BASE}}\n  10: {name: OWN}\n":                       true,
		"any: {d: &d {10: base}, m: &m {<<: *d}}\nwords:\n  <<: *m\n  10: own\n":                  true,
		"any: {d: &d {10: base}, m: &m {<<: [{a: b}, *d]}}\nwords: {<<: [{c: d}, *m], 10: own}\n": true,
		"words: {<<: {<<: {<<: {<<: {true: base}}}}, true: own}\n":                                true,
		"words: {<<: {<<: {10: base}}, \"10\": own}\n":                                            false,
		"words: {<<: {<<: {10: base}}, 11: own}\n":                                                false,
		"words: {<<: {<<: {a: base}}, a: own}\n":                                                  false,
	} {
		var into exactDoc
		dec := yaml.NewDecoder(strings.NewReader(y))
		dec.KnownFields(true)
		if err := dec.Decode(&into); err != nil {
			t.Fatalf("%s: %v", y, err)
		}
		// What the decoder made of it says whether there is something to refuse.
		if lost := strings.Contains(strings.ToLower(fmt.Sprint(into.Words, into.Items)), "base") && !strings.Contains(strings.ToLower(fmt.Sprint(into.Words, into.Items)), "own"); lost != bad {
			t.Fatalf("%s: the decoder gives %+v", y, into)
		}
		if err := Exact([]byte(y), &into, false); (err != nil) != bad {
			t.Errorf("%s: %v", y, err)
		}
	}
}

// However often a map merges the same keys, and however many of its own it has, each key is read once or twice.
func TestTheWorkForAMerge(t *testing.T) {
	file := func(aliases int) []byte {
		var b strings.Builder
		b.WriteString("any: {s: &s {")
		for i := range 200 {
			fmt.Fprintf(&b, "k%d: 1, ", i)
		}
		b.WriteString("}}\nwords: {<<: [" + strings.TrimSuffix(strings.Repeat("*s, ", aliases), ", ") + "]")
		for i := range 9999 {
			fmt.Fprintf(&b, ", %d: 1", i)
		}
		b.WriteString("}\n")
		return []byte(b.String())
	}
	for _, aliases := range []int{1, 25, 100} {
		y := file(aliases)
		if err := Check(y); err != nil {
			t.Fatal(err)
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(y, &doc); err != nil {
			t.Fatal(err)
		}
		x := newExact(false)
		x.walk(doc.Content[0], reflect.TypeFor[exactDoc]())
		if len(x.bad) > 0 || x.keys > 11000 {
			t.Errorf("%d aliases: %d keys read, %v", aliases, x.keys, x.bad)
		}
	}
}
