package system

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseLabels(t *testing.T) {
	n, err := ParseLabels([]byte("version: 1\nneeds:\n  all: [in-plant, a.b_c]\n  first: [strong-model, in-plant]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := n.For("first"); !slices.Equal(got, []string{"in-plant", "a.b_c", "strong-model"}) {
		t.Errorf("first needs %v", got)
	}
	if got := n.For("answers"); !slices.Equal(got, []string{"in-plant", "a.b_c"}) {
		t.Errorf("answers needs %v", got)
	}
	if got := n.String(); got != "all: in-plant, a.b_c; first: strong-model, in-plant" {
		t.Errorf("shown as %q", got)
	}
	for _, ok := range []string{"version: 1\n", "version: 1\nneeds:\n", "version: 1\nneeds: {}\n"} {
		if n, err := ParseLabels([]byte(ok)); err != nil || n.String() != "none" || len(n.For("first")) != 0 {
			t.Errorf("%q: %v %v", ok, n, err)
		}
	}
	ten := strings.TrimSuffix(strings.Repeat("x,", maxKeyLabels), ",")
	if _, err := ParseLabels([]byte("version: 1\nneeds: {all: [" + ten + "]}\n")); err != nil {
		t.Errorf("ten labels: %v", err)
	}
	head := "version: 1\nneeds: {all: [a]}\n#"
	if _, err := ParseLabels([]byte(head + strings.Repeat("x", MaxLabelsFile-len(head)))); err != nil {
		t.Errorf("a file at the limit: %v", err)
	}
	for name, bad := range map[string]string{
		"empty":             "",
		"no version":        "needs: {all: [a]}\n",
		"version 2":         "version: 2\nneeds: {all: [a]}\n",
		"unknown top key":   "version: 1\nneed: {all: [a]}\n",
		"unknown key":       "version: 1\nneeds: {second: [a]}\n",
		"gate":              "version: 1\nneeds: {gate: [a]}\n",
		"restart":           "version: 1\nneeds: {restart: [a]}\n",
		"a request's kind":  "version: 1\nneeds: {\"request:logic\": [a]}\n",
		"duplicate key":     "version: 1\nneeds:\n  all: [a]\n  all: [b]\n",
		"duplicate needs":   "version: 1\nneeds: {all: [a]}\nneeds: {all: [b]}\n",
		"two documents":     "version: 1\nneeds: {all: [a]}\n---\nversion: 1\n",
		"a key with none":   "version: 1\nneeds: {all: []}\n",
		"a null key":        "version: 1\nneeds:\n  all:\n",
		"a null label":      "version: 1\nneeds: {all: [a, ~]}\n",
		"the word null":     "version: 1\nneeds: {all: [null]}\n",
		"an empty item":     "version: 1\nneeds:\n  all:\n    - a\n    -\n",
		"an alias":          "version: 1\nneeds: {all: [&x a], first: [*x]}\n",
		"a list in a list":  "version: 1\nneeds: {all: [[a]]}\n",
		"upper case":        "version: 1\nneeds: {all: [Strong]}\n",
		"a space":           "version: 1\nneeds: {all: [\"a b\"]}\n",
		"a long label":      "version: 1\nneeds: {all: [" + strings.Repeat("a", 64) + "]}\n",
		"a label, not list": "version: 1\nneeds: {all: a}\n",
		"eleven labels":     "version: 1\nneeds: {all: [" + ten + ",y]}\n",
		"too big":           head + strings.Repeat("x", MaxLabelsFile-len(head)+1),
		"not yaml":          "{{{",
	} {
		if n, err := ParseLabels([]byte(bad)); err == nil {
			t.Errorf("%s: parsed as %v", name, n)
		} else if !strings.HasPrefix(err.Error(), LabelsFile+": ") {
			t.Errorf("%s: the error doesn't name the file: %v", name, err)
		} else if strings.Contains(err.Error(), "struct") {
			t.Errorf("%s: the error, which the card shows, has a Go type: %v", name, err)
		}
	}
	// What the person who wrote the file is told.
	for bad, want := range map[string]string{
		"version: 1\nneeds: {all: [null]}\n": "needs: all: a null item is not a label (put a label that is the word null in quotes)",
		"version: 1\nextra: 1\n":             "line 2: field extra not found",
	} {
		if _, err := ParseLabels([]byte(bad)); err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%q: %v, want %q", bad, err, want)
		}
	}
	if n, err := ParseLabels([]byte("version: 1\nneeds: {all: [\"null\", a, a]}\n")); err != nil || n.String() != "all: null, a" {
		t.Errorf("a quoted null and a label twice: %v %v", n, err)
	}
}

// cuttle check fails a bad map, whatever else is wrong, and passes a repo
// without one.
func TestCheckLabels(t *testing.T) {
	ids := func(files map[string]string) []string {
		dir := t.TempDir()
		for p, v := range files {
			os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
			if v == "LINK" {
				os.Symlink("/etc/hostname", filepath.Join(dir, p))
			} else {
				os.WriteFile(filepath.Join(dir, p), []byte(v), 0o644)
			}
		}
		fs, err := Check(dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, f := range fs {
			if f.ID == IDLabels && (f.File != LabelsFile || f.Warning) {
				t.Errorf("finding %+v", f)
			}
			out = append(out, f.ID)
		}
		return out
	}
	sys := "version: 1\ninstances: [{name: a}]\n"
	if got := ids(map[string]string{"system.yaml": sys}); len(got) != 0 {
		t.Errorf("no map: %v", got)
	}
	if got := ids(map[string]string{"system.yaml": sys, LabelsFile: "version: 1\nneeds: {all: [a]}\n"}); len(got) != 0 {
		t.Errorf("a good map: %v", got)
	}
	for _, bad := range []string{"version: 1\nneeds: {gate: [a]}\n", "", "LINK"} {
		if got := ids(map[string]string{"system.yaml": sys, LabelsFile: bad}); !slices.Contains(got, IDLabels) {
			t.Errorf("map %q: %v", bad, got)
		}
		if got := ids(map[string]string{"system.yaml": "nope", LabelsFile: bad}); !slices.Contains(got, IDLabels) || !slices.Contains(got, IDSchema) {
			t.Errorf("map %q beside a bad system.yaml: %v", bad, got)
		}
	}
	if got := ids(map[string]string{"system.yaml": sys, LabelsFile + "/x": "y"}); !slices.Contains(got, IDLabels) {
		t.Errorf("a directory: %v", got)
	}
}
