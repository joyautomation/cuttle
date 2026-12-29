package yamlfile

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestUnmarshalIsBounded(t *testing.T) {
	long := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("n", 90000)))
	for name, c := range map[string]struct {
		file string
		n    int // entries, -1: too large
	}{
		"a long value many times":  {"n: &n !!binary " + long + "\nl: [" + strings.Repeat("*n,", 5000) + "]\n", -1},
		"a long key many times":    {"n: &n " + long + "\nm: [" + strings.Repeat("{ *n : 1 },", 5000) + "]\n", -1},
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
				if !errors.Is(err, ErrTooLarge) || v.L != nil {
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

// Every other package decodes through this one. The files in own read nodes, or call Check first.
func TestNoUnboundedUnmarshal(t *testing.T) {
	own := map[string]bool{
		"gitws/keys.go": true, "gitws/listitems.go": true, "gitws/outputs.go": true,
		"system/check.go": true, "system/labels.go": true, "system/system.go": true,
	}
	n := 0
	for _, dir := range []string{"..", "../../cmd"} {
		root := os.DirFS(dir)
		err := fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || p == "yamlfile/yamlfile.go" {
				return err
			}
			b, err := fs.ReadFile(root, p)
			if bytes.Contains(b, []byte("yaml.Unmarshal(")) {
				t.Errorf("%s/%s calls yaml.Unmarshal: use yamlfile.Unmarshal", dir, p)
			}
			if bytes.Contains(b, []byte("yaml.NewDecoder(")) && (dir != ".." || !own[p]) {
				t.Errorf("%s/%s has a yaml.Decoder of its own: use yamlfile, or say here why it is bounded", dir, p)
			}
			n++
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if n < 100 {
		t.Errorf("looked at only %d files", n)
	}
}
