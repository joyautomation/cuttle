package gap

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"gopkg.in/yaml.v3"
)

// filesOf is a folder in memory.
func filesOf(t *testing.T, dir string) fstest.MapFS {
	t.Helper()
	out := fstest.MapFS{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(filepath.Join(dir, p))
		out[p] = &fstest.MapFile{Data: b}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Whatever stands in the place of a key or a value of a design, `reef gap` gives a report or a design error, and no
// panic. An entry that the decoder would leave out is always an error.
func TestABrokenDesignIsAnError(t *testing.T) {
	type design struct {
		files, captures, results fstest.MapFS
		every                    int // the design is long: one change of so many is tried, 0 for all
	}
	designs := map[string]design{"reef, all files": {files: reefDesign()}, "argonaut, all files": {files: fullDesign(t), every: 5}}
	for _, name := range []string{"mixed", "cuttle-held", "reef-water", "reef-results"} {
		d := design{files: filesOf(t, "testdata/"+name+"/design"), captures: filesOf(t, "testdata/"+name+"/captures"), results: filesOf(t, "testdata/"+name+"/results")}
		designs[name] = d
	}
	scalar := func(tag, value string, style yaml.Style) *yaml.Node {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value, Style: style}
	}
	null := scalar("!!null", "null", 0)
	values := map[string]*yaml.Node{
		"null": null, "an empty text": scalar("!!str", "", yaml.DoubleQuotedStyle), "a text": scalar("!!str", "@x+1", yaml.DoubleQuotedStyle), "a number": scalar("!!int", "-7", 0),
		"an empty map": {Kind: yaml.MappingNode, Tag: "!!map"}, "an empty list": {Kind: yaml.SequenceNode, Tag: "!!seq"},
		"a null in a list": {Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{null}}, "a list of a map": {Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}},
		"a null key": {Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{null, scalar("!!str", "x", 0)}}, "a map of a map": {Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{scalar("!!str", "x", 0), {Kind: yaml.MappingNode, Tag: "!!map"}}},
	}
	keys := map[string]func(k *yaml.Node) *yaml.Node{
		"a null key":       func(*yaml.Node) *yaml.Node { return null },
		"an empty key":     func(*yaml.Node) *yaml.Node { return scalar("!!str", "", yaml.DoubleQuotedStyle) },
		"another key":      func(*yaml.Node) *yaml.Node { return scalar("!!str", "x", 0) },
		"a merge":          func(*yaml.Node) *yaml.Node { return scalar("!!merge", "<<", 0) },
		"a key as a merge": func(k *yaml.Node) *yaml.Node { return scalar("!!merge", k.Value, yaml.TaggedStyle) },
	}
	lost := map[string]bool{"a null in a list": true, "a null key": true} // in either format
	var runs atomic.Int32
	one := func(t *testing.T, name string, d design) {
		n := 0
		for file, f := range d.files {
			if filepath.Ext(file) != ".yaml" && filepath.Ext(file) != ".json" || strings.Contains(file, "units/") {
				continue
			}
			var doc yaml.Node
			if err := yaml.Unmarshal(f.Data, &doc); err != nil {
				t.Fatal(name, file, err)
			}
			try := func(what, where string, strict bool) {
				if n++; d.every > 0 && n%d.every != 0 {
					return
				}
				var b bytes.Buffer
				enc := yaml.NewEncoder(&b)
				if enc.Encode(&doc) != nil {
					return // no YAML
				}
				files := maps.Clone(d.files)
				files[file] = &fstest.MapFile{Data: b.Bytes()}
				runs.Add(1)
				defer func() {
					if p := recover(); p != nil {
						t.Errorf("%s, %s in %s at %s: panic: %v", name, what, file, where, p)
					}
				}()
				rep, err := Run(files, d.captures, d.results, mustTime(t, atBMC), MaxAges{})
				var de *DesignError
				if err != nil && !errors.As(err, &de) {
					t.Errorf("%s, %s in %s at %s: %v", name, what, file, where, err)
				}
				if strict && rep != nil && err == nil {
					t.Errorf("%s, %s in %s at %s: taken without a word", name, what, file, where)
				}
			}
			strict := filepath.Ext(file) == ".yaml" && (file == "site.yaml" || file == "tests.yaml")
			var walk func(n *yaml.Node, where string)
			walk = func(n *yaml.Node, where string) {
				for i, c := range n.Content {
					at := fmt.Sprintf("%s/%d", where, i)
					if n.Kind == yaml.MappingNode && i%2 == 0 {
						for _, what := range slices.Sorted(maps.Keys(keys)) {
							n.Content[i] = keys[what](c)
							try(what, where+"/"+c.Value, strict && lost[what])
						}
						n.Content[i] = c
						continue
					}
					if n.Kind == yaml.MappingNode {
						at = where + "/" + n.Content[i-1].Value
					}
					for _, what := range slices.Sorted(maps.Keys(values)) {
						n.Content[i] = values[what]
						try(what, at, strict && (lost[what] || what == "null" && n.Kind == yaml.SequenceNode))
					}
					n.Content[i] = c
					walk(c, at)
				}
			}
			walk(&doc, "")
		}
	}
	t.Run("all", func(t *testing.T) {
		for name, d := range designs {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				one(t, name, d)
			})
		}
	})
	if runs.Load() < 3000 {
		t.Errorf("%d designs tried", runs.Load())
	}
}

// What a null key hid.
func TestAnItemUnderANullKeyIsNoPass(t *testing.T) {
	test := Test{ID: "T-1", Title: "t", Mode: "auto"}
	results := fstest.MapFS{"2026-12-12T090000Z/results.json": {Data: []byte(`{"run":"r","site":"x","results":[{"id":"T-1","status":"PASS","at":"2026-12-12T09:00:00Z","definition":"` + test.Definition() + `"}]}`)}}
	d := fstest.MapFS{"site.yaml": {Data: []byte("reef: 1\nsite: {id: x}\nplaces: {y: {kind: site}}\nunits: {null: {role: nonsense}}\ninstances: {Null: {on: nowhere}}\n")},
		"tests.yaml": {Data: []byte("tests: [{id: T-1, title: t, covers: [], mode: auto}]\n")}}
	if rep, err := Run(d, fstest.MapFS{}, results, mustTime(t, "2026-12-12T12:00:00Z"), MaxAges{}); err == nil {
		t.Errorf("exit %d: %s", rep.ExitCode(), rep.Text())
	}
	for _, tests := range []string{"tests: [~]", "tests: [{id: a, title: t, covers: [~], mode: auto}]", "tests: [{id: a, title: t, covers: [], mode: auto, ~: manual}]", "~: 1"} {
		for _, format := range []string{"reef", "argonaut"} {
			_, err := LoadDesign(fstest.MapFS{"site.yaml": {Data: []byte(format + ": 1\nsite: {id: x}\n")}, "tests.yaml": {Data: []byte(tests + "\n")}})
			if err == nil || !strings.Contains(err.Error(), "tests.yaml: line 1") {
				t.Errorf("%s, %s: %v", format, tests, err)
			}
		}
	}
}
