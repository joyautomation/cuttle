package yamlfile

import (
	"encoding/base64"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// keys is a mapping of n keys, under name.
func keys(name string, n int) string {
	var b strings.Builder
	b.WriteString(name + ":\n")
	for i := range n {
		fmt.Fprintf(&b, "  k%d: 1\n", i)
	}
	return b.String()
}

// tagLines is a file with n %TAG lines.
func tagLines(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%%TAG !h%d! x:\n", i)
	}
	return b.String() + "---\nl: [a]\n"
}

func TestUnmarshalIsBounded(t *testing.T) {
	long := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("n", 90000)))
	// The parser copies the whole prefix into each node.
	longTag := "%TAG !e! tag:" + strings.Repeat("t", 500000) + "\n---\nl: [" + strings.Repeat("!e!x a,", 2000) + "]\n"
	utf16 := func(s string) string { return "\xff\xfe" + strings.Join(strings.Split(s, ""), "\x00") + "\x00" }
	for name, c := range map[string]struct {
		file string
		n    int // entries, -1: too large, -2: a key twice, -3: too many keys
	}{
		"a long value many times":  {"n: &n !!binary " + long + "\nl: [" + strings.Repeat("*n,", 5000) + "]\n", -1},
		"a long key many times":    {"n: &n " + long + "\nm: [" + strings.Repeat("{ *n : 1 },", 5000) + "]\n", -1},
		"a long tag many times":    {"n: &n !<" + strings.Repeat("t", 100000) + "> x\nl: [" + strings.Repeat("*n,", 5000) + "]\n", -1},
		"a key's long alias name":  {"a: &" + strings.Repeat("t", 100000) + " x\nm: &m { ? *" + strings.Repeat("t", 100000) + " : 1 }\nn: [" + strings.Repeat("*m,", 5000) + "]\n", -1},
		"a long tag on a key":      {"n: &n !<" + strings.Repeat("t", 100000) + "> x\nm: [" + strings.Repeat("{ *n : 1 },", 5000) + "]\n", -1},
		"a long tag in short":      {longTag, -1},
		"the same in UTF-16":       {utf16(longTag), -1},
		"a short tag in short":     {"%TAG !e! tag:yaml.org,2002:\n---\nl: [!e!str a, b]\n", 2},
		"no line for tags":         {"# %TAG" + strings.Repeat("x", 200) + "\nl: [a]\n", 1},
		"100 lines for tags":       {tagLines(100), 1},
		"101 lines for tags":       {tagLines(101), -1},
		"101 in UTF-16":            {utf16(tagLines(101)), -1},
		"the most keys":            {"l: [a]\n" + keys("m", 10000), 1},
		"one key more":             {"l: [a]\n" + keys("m", 10001), -3},
		"large ones, under":        {"a: &a\n" + keys(" m", 10000) + "m: [*a]\nl: [a]\n", 1},
		"a large one, many times":  {"a: &a\n" + keys(" m", 10000) + "m: [*a, *a, *a]\nl: [a]\n", -3},
		"many small mappings":      {"l: [a]\nm:\n" + strings.Repeat("  - { a: 1, b: 2, c: 3 }\n", 100000), 1},
		"many merges of nothing":   {strings.Repeat("<<: {}\n", 5000) + "l: [a]\n", -2},
		"a key twice, far down":    {"l: [a]\nm: [{ a: 1, b: 2, a: 3 }]\n", -2},
		"one merge of a list":      {"a: &a { l: [a, b] }\nb: &b { c: 1 }\n<<: [*a, *b]\n", 2},
		"it holds itself":          {"l: &l [*l]\n", -1},
		"too deep":                 {"l: " + strings.Repeat("[", 300) + strings.Repeat("]", 300) + "\n", -1},
		"a big file, and no bomb":  {"l:\n" + strings.Repeat("  - a_tag_with_a_name\n", 150000), 150000},
		"a few aliases":            {"a: &a x\nl: [*a, *a]\n", 2},
		"empty":                    {"", 0},
		"only the first is looked": {"l: [a]\n---\nn: &n [*n]\n", 1},
	} {
		t.Run(name, func(t *testing.T) {
			var v struct{ L []string }
			var a, b runtime.MemStats
			runtime.ReadMemStats(&a)
			err := Unmarshal([]byte(c.file), &v)
			runtime.ReadMemStats(&b)
			if mb := (b.TotalAlloc - a.TotalAlloc) >> 20; mb > 512 {
				t.Errorf("%d MB allocated for a file of %d KB", mb, len(c.file)>>10)
			}
			if c.n < 0 {
				want := map[int]error{-1: ErrTooLarge, -2: ErrSameKey, -3: ErrTooManyKeys}[c.n]
				if !errors.Is(err, want) || v.L != nil {
					t.Errorf("%v, %d entries", err, len(v.L))
				}
			} else if err != nil || len(v.L) != c.n {
				t.Errorf("%v, %d entries, want %d", err, len(v.L), c.n)
			}
		})
	}
	var v any
	if err := Unmarshal([]byte("a: ["), &v); err == nil || errors.Is(err, ErrTooLarge) {
		t.Errorf("a broken file: %v", err)
	}
}

// The look for %TAG lines takes time by the size of the file, however often the word is in it. The
// measure is a comment of the same size without the word: a look to the line's end each time took
// thousands of times as long.
func TestDecoderIsLinear(t *testing.T) {
	file := func(word string, size int) []byte {
		return []byte("name: lift\n# " + strings.Repeat(word, size/len(word)) + "\n")
	}
	best := func(data []byte) time.Duration {
		b := time.Hour
		for range 3 {
			start := time.Now()
			if err := Check(data); err != nil {
				t.Fatal(err)
			}
			if b = min(b, time.Since(start)); b > 5*time.Second {
				break
			}
		}
		return b
	}
	for _, word := range []string{"%TAG", "%TAGx"} {
		if with, without := best(file(word, 1<<20)), best(file("%TUGx", 1<<20)); with > 100*without {
			t.Fatalf("%s: %v, and %v without the word", word, with, without)
		}
		if err := Check(file(word, 8<<20)); err != nil {
			t.Error(err)
		}
	}
}

func TestSingleTakesOneDocument(t *testing.T) {
	for file, want := range map[string]error{
		"":                                nil,
		"a: 1\n":                          nil,
		"---\na: 1\n":                     nil,
		"---\na: 1\n...\n":                nil,
		"a: 1\n---\nb: 1\n":               ErrSecond,
		"a: 1\n---\n":                     ErrSecond,
		"a: 1\n...\n---\nb: 1\n":          ErrSecond,
		"a: 1\na: 2\n":                    ErrSameKey,
		"a: |\n  ---\n  text\nb: '---'\n": nil,
	} {
		if err := Single([]byte(file)); !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", file, err, want)
		}
	}
	if Single([]byte("a: 1\n---\n\tnot yaml: [\n")) == nil {
		t.Error("a second document that can't be read is no error")
	}
}

// Every other package decodes through this one. Who needs the library too says here why, and takes
// its decoder from Decoder.
func TestWhoImportsTheLibrary(t *testing.T) {
	why := map[string]string{
		"../builder/standson.go":    "yaml.Node as the type of a field",
		"../gap/print.go":           "the type of an error",
		"../gitws/keys.go":          "counts the nodes itself, with the paths to them",
		"../gitws/listitems.go":     "nodes only, and refuses aliases",
		"../gitws/outputs.go":       "counts the nodes itself, over all files of a unit",
		"../links/bound.go":         "yaml.Node as the type of a field",
		"../links/links.go":         "refuses unknown fields, after Check",
		"../links/manifest.go":      "yaml.Node, after Check",
		"../manifest/format.go":     "yaml.Node, after Check",
		"../manifest/manifest.go":   "yaml.Node, after Check",
		"../manifest/nodes.go":      "parses nothing: looks at the nodes that format.go read",
		"../manifest/process.go":    "yaml.Node, after Check",
		"../manifest/reef.go":       "yaml.Node, after Check",
		"../manifest/screen.go":     "yaml.Node, after Check",
		"../manifest/site.go":       "parses nothing: looks at the nodes that format.go read",
		"../serve/lost.go":          "yaml.Node as the type of a field",
		"../system/check.go":        "nodes only, and refuses aliases",
		"../system/labels.go":       "refuses unknown fields, after Check",
		"../system/retain.go":       "parses nothing: looks at the nodes that check.go read",
		"../system/system.go":       "refuses unknown fields, after Check",
		"../twin/values.go":         "yaml.Node as the type of values that it doesn't read, decoded by yamlfile",
		"../unitvalue/unitvalue.go": "nodes only, decoded by yamlfile, and refuses aliases",
		"../unitvalue/write.go":     "parses nothing: looks at the nodes that unitvalue.go read",
		"../yamlfile/exact.go":      "takes its decoder from Decoder, after Check",
	}
	n := 0
	for _, dir := range []string{"..", "../../cmd"} {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || p == "../yamlfile/yamlfile.go" {
				return err
			}
			n++
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
			if err != nil {
				return err
			}
			for _, im := range f.Imports {
				if !strings.Contains(strings.ToLower(im.Path.Value), "yaml") || strings.HasSuffix(im.Path.Value, "/internal/yamlfile\"") {
					continue
				}
				if why[p] == "" || im.Name != nil {
					t.Errorf("%s imports %s: use yamlfile, or say here why it is bounded", p, im.Path.Value)
				}
				delete(why, p)
				ast.Inspect(f, func(x ast.Node) bool {
					if s, ok := x.(*ast.SelectorExpr); ok {
						if id, ok := s.X.(*ast.Ident); ok && id.Name == "yaml" && (s.Sel.Name == "Unmarshal" || s.Sel.Name == "NewDecoder") {
							t.Errorf("%s uses yaml.%s: use yamlfile's", p, s.Sel.Name)
						}
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for p := range why {
		t.Errorf("%s doesn't import the library any more: take it out here", p)
	}
	if n < 100 {
		t.Errorf("looked at only %d files", n)
	}
}

// Files that are each within the bounds use one allowance up together.
func TestAllowance(t *testing.T) {
	file := []byte("a: &a\n" + keys(" m", 10000) + "m: [*a]\n")
	a := NewAllowance()
	var v any
	n := 0
	for ; n < 100; n++ {
		if err := a.Unmarshal(file, &v); err != nil {
			if !errors.Is(err, ErrTooMuch) {
				t.Fatal(err)
			}
			break
		}
	}
	if n != 4 { // each file has 200 million pairs, and a few, of the billion
		t.Errorf("%d files read", n)
	}
	if err := a.Unmarshal([]byte("a: 1\n"), &v); !errors.Is(err, ErrTooMuch) {
		t.Errorf("after it is used up: %v", err)
	}
	// Nodes count too, where no mapping is large.
	list := []byte("[" + strings.Repeat("a,", 1500000) + "]\n")
	a = NewAllowance()
	for n = 0; n < 100; n++ {
		if a.Unmarshal(list, &v) != nil {
			break
		}
	}
	if n != 4 {
		t.Errorf("%d lists read", n)
	}
	// One that doesn't read may have been read to its end.
	a = NewAllowance()
	for n = 0; n < 100; n++ {
		if errors.Is(a.Unmarshal([]byte("x: ["), &v), ErrTooMuch) {
			break
		}
	}
	if n != 9 { // eight of a million nodes each, and the one that goes past
		t.Errorf("%d broken files read", n)
	}
	err := Check([]byte(tagLines(101)))
	if !errors.Is(err, ErrTagLines) || !errors.Is(err, ErrTooLarge) {
		t.Errorf("%%TAG lines: %v", err)
	}
}

// A file that didn't parse may have been read to its end, and counts.
func TestAFileThatDidNotParseCounts(t *testing.T) {
	a := NewAllowance()
	n := 0
	for ; n < 1_000_000 && a.Parsed([]byte("x"), nil) == nil; n++ {
	}
	if n != 8000000/failedNodes {
		t.Errorf("%d files of nothing", n)
	}
}
