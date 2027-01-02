package gap

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/joyautomation/reef/internal/manifest"
)

// openFS notes each file that is opened in it. It has Open alone, so that no read goes round it.
type openFS struct {
	fsys   fs.FS
	opened map[string]bool
}

func (o openFS) Open(name string) (fs.File, error) {
	f, err := o.fsys.Open(name)
	if err == nil {
		if i, serr := f.Stat(); serr == nil && !i.IsDir() {
			o.opened[name] = true
		}
	}
	return f, err
}

// fullDesign is a design whose every key that names a file names one, each at a place where it could be missed.
func fullDesign(t *testing.T) fstest.MapFS {
	t.Helper()
	d := fstest.MapFS{}
	from := filepath.Join("..", "manifest", "testdata", "full", "process")
	for name, as := range map[string]string{"site.yaml": "site.yaml", "symbols.json": "symbols.md", "station.scene.json": ".reef/station.scene.json",
		"station.mimic.json": "AGENTS.md", "sparkplug.yaml": "sparkplug.md"} {
		b, err := os.ReadFile(filepath.Join(from, name))
		if err != nil {
			t.Fatal(err)
		}
		d[as] = &fstest.MapFile{Data: b}
	}
	site := string(d["site.yaml"].Data)
	for _, c := range [][2]string{{"symbols.json", "./symbols.md"}, {"station.scene.json", ".reef/station.scene.json"}, {"station.mimic.json", "AGENTS.md"}, {"sparkplug.yaml", "sparkplug.md"},
		{"\ndevices:\n", `
devices:
  sw-x: {kind: switch, in: PLACE, switch: {os: fsos, config: sw-x.md}}
  node-x: {kind: server, in: PLACE, bmc: {addr: 192.0.2.9, serial: S, tls: {ca: ca.md}}}
  plc-x: {kind: plc, in: PLACE, plc: {addr: 192.0.2.8, cuttle: {instance: lab-1, unit: unit-a}}}
`}} {
		if !strings.Contains(site, c[0]) {
			t.Fatalf("no %q in the site", c[0])
		}
		site = strings.ReplaceAll(site, c[0], c[1])
	}
	m, err := manifest.Load(strings.NewReader(site))
	if err != nil {
		t.Fatal(err)
	}
	d["site.yaml"] = &fstest.MapFile{Data: []byte(strings.ReplaceAll(site, "PLACE", slices.Sorted(maps.Keys(m.Places))[0]))}
	for name, text := range map[string]string{"tests.yaml": "tests: []\n", "sw-x.md": "hostname x\n", "ca.md": "x", "cuttle/system.yaml": "instances: [{name: lab-1}]\nassign: [{unit: unit-a, on: lab-1}]\n",
		"cuttle/units/unit-a/nautilus.yaml": "name: a\n"} {
		d[name] = &fstest.MapFile{Data: []byte(text)}
	}
	return d
}

// readFiles are the files of d that loading it opens, other than for the hash.
func readFiles(t *testing.T, d fstest.MapFS) []string {
	t.Helper()
	rec := openFS{d, map[string]bool{}}
	if _, err := readDesign(rec); err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(rec.opened))
}

// with is d with one more file, or with another text in one.
func with(d fstest.MapFS, name, text string) fstest.MapFS {
	c := maps.Clone(d)
	c[name] = &fstest.MapFile{Data: []byte(text)}
	return c
}

// Whatever the loader reads, or the design names, changes the hash, also where such a file would be left out.
func TestEveryFileThatIsReadIsInTheHash(t *testing.T) {
	d := fullDesign(t)
	first, err := LoadDesign(d)
	if err != nil {
		t.Fatal(err)
	}
	read := readFiles(t, d)
	if want := []string{".reef/station.scene.json", "AGENTS.md", "cuttle/system.yaml", "site.yaml", "sw-x.md", "symbols.md", "tests.yaml"}; !slices.Equal(read, want) {
		t.Errorf("read %v, want %v", read, want)
	}
	for _, name := range append(read, "sparkplug.md", "ca.md", "cuttle/units/unit-a/nautilus.yaml") {
		changed, err := LoadDesign(with(d, name, string(d[name].Data)+"\n"))
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if changed.Hash == first.Hash {
			t.Errorf("another %s has the same hash", name)
		}
	}
}

func TestWhatTheHashCovers(t *testing.T) {
	d := designFS("argonaut: 1\nsite: {id: t}\n", "tests: []\n", nil)
	first, err := LoadDesign(d)
	if err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]bool{
		".reef/results/2026-12-10T000000Z/results.json": false, ".reef/log": false, "runner-labels.yaml": false, "AGENTS.md": false, "README.md": false, ".md": false,
		"notes.txt": true, ".gitignore": true, "approvers.yaml": true, "cuttle/README.md": true, "switches/AGENTS.md": true, "cuttle/runner-labels.yaml": true,
		"cuttle/.reef/x": false, "cuttle/.reef/results/a/results.json": false, "cuttle/units/.reef/x": true, "cuttle/units/u/.reef/x": true, "cuttle/.reefs": true, "sub/cuttle/.reef/x": true, "docs.md/x": true, ".reefs/x": true, "README.MD": true,
	} {
		got, err := LoadDesign(with(d, name, "x"))
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if (got.Hash != first.Hash) != in {
			t.Errorf("%s: in the hash %v, want %v", name, !in, in)
		}
	}
}

// A file in cuttle/.reef/ that the design names is in the hash, and the others beside it are not.
func TestANamedFileInCuttlesReefFolder(t *testing.T) {
	d := with(designFS("argonaut: 1\nsite: {id: t}\ndevices: {d: {kind: server, bmc: {addr: 192.0.2.1, serial: S, tls: {ca: cuttle/.reef/ca/x.pem}}}}\n", "tests: []\n", nil), "cuttle/.reef/ca/x.pem", "x")
	hash := func(d fstest.MapFS) string {
		got, err := LoadDesign(d)
		if err != nil {
			t.Fatal(err)
		}
		return got.Hash
	}
	if hash(d) == hash(with(d, "cuttle/.reef/ca/x.pem", "y")) {
		t.Error("another file, and the same hash")
	}
	if hash(d) != hash(with(with(d, "cuttle/.reef/ca/y.pem", "y"), "cuttle/.reef/log", "y")) {
		t.Error("a file that nothing names changes the hash")
	}
}

// The list of a `reef: 1` design.
func TestWhatTheHashOfAReefDesignCovers(t *testing.T) {
	d := fstest.MapFS{"site.yaml": {Data: []byte("x")}}
	hash := func(d fstest.MapFS) string {
		h, err := hashDesign(d, manifest.FormatReef, nil)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	for name, in := range map[string]bool{
		"site.yaml": true, "tests.yaml": true, "approvers.yaml": true, "system.yaml": true, "site/a.tmpl": true, "site/README.md": true, "site/deep/.x": true,
		"units/u/nautilus.yaml": true, "units/u/README.md": true, "units/.reef/x": true,
		".reef/results/2026-12-10T000000Z/results.json": false, "runner-labels.yaml": false, "AGENTS.md": false, "README.md": false, "notes.txt": false,
		".gitignore": false, "cuttle/system.yaml": false, "captures/x": false, "sub/site.yaml": false, "sites/x": false, "site.yml": false,
	} {
		if got := hash(with(d, name, "y")) != hash(d); got != in {
			t.Errorf("%s: in the hash %v, want %v", name, got, in)
		}
	}
	for _, name := range []string{"site", "units", "site.yaml/x", "tests.yaml/x", "approvers.yaml/x", "system.yaml/x"} {
		bad := with(d, name, "y")
		if strings.HasPrefix(name, "site.yaml") {
			delete(bad, "site.yaml")
		}
		if _, err := hashDesign(bad, manifest.FormatReef, nil); err == nil || !strings.Contains(err.Error(), "belongs there") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
