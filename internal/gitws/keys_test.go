package gitws

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// Aliases make a small manifest long, and a long key is in the path of all that is below it. Past
// the bound the change is refused, with a reason of its own, and what was read until then stays
// small.
func TestIngestIsBounded(t *testing.T) {
	const tooLarge = "a unit YAML file that is too large or too deep to check, counting what its aliases repeat: 2,000,000 nodes and 200 levels are the most, so write it shorter or without aliases"
	long := strings.Repeat("n", 100000)
	nest := "a0: &a0 { x: 1 }\n"
	for i := 1; i < 12; i++ {
		nest += fmt.Sprintf("a%d: &a%d [%s]\n", i, i, strings.Repeat(fmt.Sprintf("*a%d,", i-1), 10))
	}
	nested := "" // each of these keys takes the text of all that is below it
	for i := range 150 {
		nested += strings.Repeat(" ", i) + "user:\n"
	}
	nested += strings.Repeat(" ", 150)
	deep := strings.Repeat("[", 300) + strings.Repeat("]", 300)
	merges := "a0: &a0 { x: 1 }\n" // the ingest's own look doesn't count these lists
	for i := 1; i < 110; i++ {
		merges += fmt.Sprintf("a%d: &a%d { <<: [*a%d] }\n", i, i, i-1)
	}
	onlyHere := map[string]bool{ // the text of a secret and the path of a key are taken here alone
		"a long key above many": true, "a long value in secrets": true, "a long key in secrets": true,
	}
	const twice = "a unit YAML file that has the same key twice in one mapping"
	for name, c := range map[string]struct{ file, why string }{
		"a tag nothing decodes":       {"n: &n !<" + long + "> x\ntags: [" + strings.Repeat("*n,", 5000) + "]\n", tooLarge},
		"a long tag in short":         {"%TAG !e! tag:" + strings.Repeat(long, 5) + "\n---\ntags: [" + strings.Repeat("!e!x a,", 2000) + "]\n", "a unit YAML file with more than 100 %TAG lines, or one over 100 bytes (in a comment or a text too): take them out"},
		"merges in merges":            {merges, tooLarge},
		"many merges of nothing":      {strings.Repeat("<<: {}\n", 5000) + "name: lift\n", twice},
		"a key twice":                 {"name: lift\nname: lift\n", twice},
		"a long file name many times": {"n: &n " + long + "\ntag-files: [" + strings.Repeat("*n,", 5000) + "]\n", tooLarge},
		"a long secret many times":    {"n: &n " + long + "\nm:\n" + strings.Repeat("  - password-file: *n\n", 5000), tooLarge},
		"a long tag many times":       {"n: &n !" + long + " x\nm:\n" + strings.Repeat("  - password-file: *n\n", 5000), tooLarge},
		"a long value many times":     {"n: &n " + long + "\nm: [" + strings.Repeat("*n,", 5000) + "]\n", tooLarge},
		"a long key many times":       {"n: &n " + long + "\nm:\n" + strings.Repeat("  - { *n : 1 }\n", 5000), tooLarge},
		"a long key in a secret":      {"n: &n " + long + "\nauth:\n" + strings.Repeat("  - { *n : 1 }\n", 5000), tooLarge},
		"a long key above many":       {"? " + long + "\n:\n" + strings.Repeat("  - { user: x }\n", 5000), tooLarge},
		"a long value in secrets":     {nested + "\"" + strings.Repeat(long, 20) + "\"\n", tooLarge},
		"a long key in secrets":       {nested + "{ ? \"" + strings.Repeat(long, 9) + "\" : 1 }\n", tooLarge},
		"nested":                      {nest, tooLarge},
		"too deep":                    {"x: " + deep + "\n", tooLarge},
		"broken":                      {"x: [\n", "a unit YAML file that doesn't parse"},
		"a big file, and no bomb":     {"tags:\n" + strings.Repeat("  - { name: P, role: state, type: BOOL }\n", 150000), ""},
		"many small rows":             {"m:\n" + strings.Repeat("  - {a: 1, b: 2, c: 3}\n", 320000), ""},
		"a few aliases": {"p: &p { scan: 1, deadband: 2 }\nl: &l [a.yaml, b.txt]\ntag-files: *l\ntags:\n" +
			strings.Repeat("  - { <<: *p, name: P }\n", 5000), ""},
	} {
		t.Run(name, func(t *testing.T) {
			const p = "units/lift/nautilus.yaml"
			r, main := newRepo(t, map[string]string{p: "name: lift\n"})
			dir := export(t, r, main)
			if err := os.WriteFile(filepath.Join(dir, p), []byte(c.file), 0o644); err != nil {
				t.Fatal(err)
			}
			var a, b runtime.MemStats
			runtime.ReadMemStats(&a)
			got, err := r.Ingest(ctx, id1, main, dir, nil)
			runtime.ReadMemStats(&b)
			if err != nil {
				t.Fatal(err)
			}
			mb := (b.TotalAlloc - a.TotalAlloc) >> 20
			t.Logf("%d MB allocated in all", mb)
			limit := uint64(1024)
			if c.why == "" {
				limit = 2048 // an ordinary file of 7 MB is parsed twice
			}
			if mb > limit {
				t.Errorf("%d MB allocated for a file of %d KB", mb, len(c.file)>>10)
			}
			if c.why == "" {
				// What reads the file later mustn't take it for a broken one.
				if err := yamlfile.Check([]byte(c.file)); err != nil {
					t.Errorf("the other readers: %v", err)
				}
				if len(got.Refused) != 0 || !slices.Equal(got.Changed, []string{p}) {
					t.Errorf("changed %v, refused %v", got.Changed, got.Refused)
				}
				return
			}
			if err := yamlfile.Check([]byte(c.file)); err == nil && !onlyHere[name] {
				t.Error("the other readers take it")
			}
			if want := (builder.Refusal{Path: p, Why: c.why}); !slices.Equal(got.Refused, []builder.Refusal{want}) || got.Commit != main {
				t.Errorf("commit %s (main %s), refused %v, want %v", got.Commit, main, got.Refused, want)
			}
		})
	}
}

// One that is on main already, or comes with a rebase, is flagged with that reason too.
func TestManifestKeysTooLarge(t *testing.T) {
	const p = "units/lift/nautilus.yaml"
	r, main := newRepo(t, map[string]string{p: "name: lift\n"})
	c := seed(t, r, main, map[string]string{p: "x: " + strings.Repeat("[", 300) + strings.Repeat("]", 300) + "\n"}, nil)
	want := []builder.KeyChange{{Path: p, Why: "the manifest is too large or too deep to check, counting what its aliases repeat"}}
	if got, err := r.ManifestKeys(ctx, main, c); err != nil || !slices.Equal(got, want) {
		t.Errorf("%v %v", got, err)
	}
}

// sensitive reads what is on main too, where no ingest looked first, so it counts for itself.
func TestSensitiveIsBounded(t *testing.T) {
	long := strings.Repeat("n", 100000)
	bin := base64.StdEncoding.EncodeToString([]byte(long[:75000] + ".yaml"))
	nested := ""
	for i := range 150 {
		nested += strings.Repeat(" ", i) + "user:\n"
	}
	nested += strings.Repeat(" ", 150)
	for name, file := range map[string]string{
		"listed files":             "n: &n !!binary " + bin + "\ntag-files: [" + strings.Repeat("*n,", 20000) + "]\n",
		"a secret":                 "n: &n " + long + "\nm:\n" + strings.Repeat("  - password-file: *n\n", 5000),
		"a tag":                    "n: &n !" + long + " x\nm:\n" + strings.Repeat("  - password-file: *n\n", 5000),
		"a value":                  "n: &n " + long + "\nm: [" + strings.Repeat("*n,", 5000) + "]\n",
		"a key in a secret":        "n: &n " + long + "\nauth:\n" + strings.Repeat("  - { *n : 1 }\n", 5000),
		"a key above many":         "? " + long + "\n:\n" + strings.Repeat("  - { user: x }\n", 5000),
		"a value in nested ones":   nested + "\"" + strings.Repeat(long, 20) + "\"\n",
		"a key in nested ones":     nested + "{ ? \"" + strings.Repeat(long, 9) + "\" : 1 }\n",
		"a long tag line, on main": "%TAG !e! tag:" + strings.Repeat(long, 5) + "\n---\nl: [" + strings.Repeat("!e!x a,", 2000) + "]\n",
	} {
		t.Run(name, func(t *testing.T) {
			var a, b runtime.MemStats
			runtime.ReadMemStats(&a)
			_, err := sensitive([]byte(file))
			runtime.ReadMemStats(&b)
			mb := (b.TotalAlloc - a.TotalAlloc) >> 20
			t.Logf("%d MB allocated in all", mb)
			if !errors.Is(err, errYAML) || mb > 700 {
				t.Errorf("%v, %d MB allocated for a file of %d KB", err, mb, len(file)>>10)
			}
		})
	}
}
