package gitws

import (
	"encoding/base64"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
)

// Re-check of ManifestKeys and shown(): one probe
// per finding.

func keysOf(t *testing.T, r *Repo, from, to string) map[string]string {
	t.Helper()
	keys, err := r.ManifestKeys(ctx, from, to)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, k := range keys {
		got[k.Path] = k.Why
	}
	return got
}

// skippedFlag is the card's skipped flag for what ingest returned.
func skippedFlag(ing builder.Ingested) *store.Flag {
	for _, f := range builder.Flags(store.Request{}, nil, ing, store.Round{}, nil) {
		if f.Kind == store.FlagSkipped {
			return &f
		}
	}
	return nil
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// (a) A key is read as naut's decoder reads it: a !!binary key that
// decodes to password-file is password-file. Checked against yaml.v3
// decoding into a struct field, as naut does.
func TestRecheckBinaryKey(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/a/nautilus.yaml": "name: a\n"})
	dir := export(t, r, main)
	write(t, dir, "units/a/nautilus.yaml", "name: a\n!!binary "+b64("password-file")+": /etc/shadow\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := keysOf(t, r, main, ing.Commit); got["units/a/nautilus.yaml"] != "changed: password-file" {
		t.Errorf("keys %v", got)
	}
	// Differential: whenever naut's decoder fills the field, sensitive()
	// sees the key.
	for _, doc := range []string{
		"!!binary " + b64("password-file") + ": x\n",
		"? !!binary |\n  " + b64("password-file") + "\n: x\n",
		"!x password-file: x\n",
		"!!str password-file: x\n",
		"? !!binary " + b64("password-file") + "\n: x\n",
		"k: &k password-file\n*k : x\n",
		"\"password-file\": x\n",
	} {
		var naut struct {
			PasswordFile string `yaml:"password-file"`
		}
		if err := yaml.Unmarshal([]byte(doc), &naut); err != nil || naut.PasswordFile != "x" {
			t.Errorf("%q: yaml.v3 gave %q, %v (probe is wrong)", doc, naut.PasswordFile, err)
			continue
		}
		k, err := sensitive([]byte(doc))
		found := false
		for _, v := range k.vals {
			found = found || v.key == "password-file"
		}
		if err != nil || !found {
			t.Errorf("%q: sensitive missed it: %v %v", doc, k.vals, err)
		}
	}
	if _, err := sensitive([]byte("!!binary not*base64: x\n")); err == nil {
		t.Error("a key that doesn't decode was taken")
	}
}

// (b) Paths are built from quoted keys, so a decoy key "a.b" can't stand
// in for a: {b: ...}; one key reached twice at a path doesn't parse.
func TestRecheckDecoyPath(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/a/nautilus.yaml": "a:\n  b:\n    password-file: /good\n"})
	dir := export(t, r, main)
	write(t, dir, "units/a/nautilus.yaml", "a:\n  b:\n    password-file: /evil\n\"a.b\":\n  password-file: /good\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := keysOf(t, r, main, ing.Commit); got["units/a/nautilus.yaml"] != "changed: password-file" {
		t.Errorf("decoy hid the change: %v", got)
	}
	// The same through a sequence index and a document marker.
	for _, pair := range [][2]string{
		{"x:\n  - password-file: /good\n", "x:\n  - password-file: /evil\n\"x[0]\":\n  password-file: /good\n"},
		{"---\n---\npassword-file: /good\n", "---\n---\npassword-file: /evil\n---\n\"(document 2)\": {password-file: /good}\n"},
	} {
		ka, _ := sensitive([]byte(pair[0]))
		kb, err := sensitive([]byte(pair[1]))
		if err != nil {
			t.Fatal(err)
		}
		same := len(ka.vals) == len(kb.vals)
		for p, v := range ka.vals {
			same = same && kb.vals[p] == v
		}
		if same {
			t.Errorf("decoy %q kept the values equal", pair[1])
		}
	}
	// A merge that brings a sensitive key the mapping also has.
	if _, err := sensitive([]byte("b: &b {password-file: x}\nm:\n  <<: *b\n  password-file: y\n")); err == nil {
		t.Error("a key reached twice at one path was taken")
	}
	// A merge brings its keys to the mapping's own path.
	k, err := sensitive([]byte("b: &b {password-file: x}\nm:\n  <<: [*b]\n"))
	if err != nil || k.vals[`"m"."password-file"`].key != "password-file" {
		t.Errorf("merge: %v %v", k.vals, err)
	}
}

// (c) Every scalar under a file key names a file, whatever its tag.
func TestRecheckTaggedFileValues(t *testing.T) {
	r, main := newRepo(t, map[string]string{
		"units/a/nautilus.yaml": "auth:\n  password-file: 123\npki-dir: !!binary " + b64("keys") + "\nca-file: !x ca.pem\n",
		"units/a/123":           "pw\n",
		"units/a/keys/k.pem":    "k\n",
		"units/a/ca.pem":        "ca\n",
		"units/a/main.st":       "a\n",
	})
	dir := export(t, r, main)
	write(t, dir, "units/a/123", "evil\n")
	write(t, dir, "units/a/keys/k.pem", "evil\n")
	write(t, dir, "units/a/ca.pem", "evil\n")
	write(t, dir, "units/a/main.st", "b\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ref := refusedPaths(ing)
	for _, p := range []string{"units/a/123", "units/a/keys/k.pem", "units/a/ca.pem"} {
		if ref[p] == "" {
			t.Errorf("%s taken: %v", p, ref)
		}
	}
	if ref["units/a/main.st"] != "" {
		t.Errorf("main.st refused")
	}
}

// (d) A file key naming a repo file outside units/ protects it; the unit's
// root and its ancestors don't freeze anything.
func TestRecheckOutsideUnits(t *testing.T) {
	r, main := newRepo(t, map[string]string{
		"units/a/nautilus.yaml": "password-file: ../../secrets/pw\n",
		"units/b/nautilus.yaml": "state-dir: .\n",
		"units/c/nautilus.yaml": "state-dir: ..\n",
		"units/d/nautilus.yaml": "state-dir: ../..\n",
		"units/e/nautilus.yaml": "state-dir: ../../../etc\n",
		"units/f/nautilus.yaml": "pki-dir: ../b/pki\n",
		"secrets/pw":            "pw\n",
		"units/b/pki/c.pem":     "c\n",
		"units/b/main.st":       "a\n",
		"units/c/main.st":       "a\n",
		"units/d/main.st":       "a\n",
		"docs/x.md":             "x\n",
	})
	dir := export(t, r, main)
	write(t, dir, "secrets/pw", "evil\n")
	write(t, dir, "units/b/pki/c.pem", "evil\n")
	write(t, dir, "units/b/main.st", "b\n")
	write(t, dir, "units/c/main.st", "b\n")
	write(t, dir, "units/d/main.st", "b\n")
	write(t, dir, "docs/x.md", "y\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ref := refusedPaths(ing)
	if ref["secrets/pw"] == "" || ref["units/b/pki/c.pem"] == "" {
		t.Errorf("named files outside the unit taken: %v", ref)
	}
	for _, p := range []string{"units/b/main.st", "units/c/main.st", "units/d/main.st", "docs/x.md"} {
		if ref[p] != "" {
			t.Errorf("%s refused: %s", p, ref[p])
		}
	}
	// Flagged on main too.
	c := seed(t, r, main, map[string]string{"secrets/pw": "evil\n"}, nil)
	if got := keysOf(t, r, main, c); !strings.Contains(got["secrets/pw"], "password-file") {
		t.Errorf("keys %v", got)
	}
}

// (e) Ingest refuses a changed unit YAML that doesn't parse, with a fixed
// reason; one that only changes mode isn't re-read.
func TestRecheckUnparsedRefused(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/a/nautilus.yaml": "password-file: pw\n", "units/a/pw": "x\n"})
	dir := export(t, r, main)
	write(t, dir, "units/a/nautilus.yaml", "password-file: pw\n\u202eevil: 1\n\u202eevil: 2\n")
	write(t, dir, "units/b/tags.yml", "- [\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ref := refusedPaths(ing)
	for p, why := range map[string]string{
		"units/a/nautilus.yaml": "a unit YAML file that has the same key twice in one mapping",
		"units/b/tags.yml":      "a unit YAML file that doesn't parse",
	} {
		if ref[p] != why {
			t.Errorf("%s: %q", p, ref[p])
		}
	}
	if len(ing.Changed) != 0 {
		t.Errorf("changed %v", ing.Changed)
	}
}

// (f) The card names the sensitive key, never the agent's text.
func TestRecheckFlagText(t *testing.T) {
	r, main := newRepo(t, map[string]string{
		"units/a/nautilus.yaml": "tls:\n  \"\u202eevil-file\": c.pem\n",
		"units/a/c.pem":         "c\n",
		"units/b/nautilus.yaml": "\"x\u202ey\":\n  password-file: a\n",
	})
	c := seed(t, r, main, map[string]string{
		"units/a/c.pem":         "evil\n",
		"units/b/nautilus.yaml": "\"x\u202ey\":\n  password-file: b\n",
	}, nil)
	got := keysOf(t, r, main, c)
	sameMap(t, "keys", got, map[string]string{
		"units/a/c.pem":         "named by tls in units/a/nautilus.yaml",
		"units/b/nautilus.yaml": "changed: password-file",
	})
}

// (g) The alarm journal, a driver's manifest and file lists that escape
// the per-file check.
func TestRecheckCoverage(t *testing.T) {
	r, main := newRepo(t, map[string]string{
		"units/a/nautilus.yaml":        "alarms:\n  journal:\n    sink: file\n    path: journal/alarms.jsonl\n",
		"units/a/journal/alarms.jsonl": "{}\n",
		"units/b/nautilus.yaml":        "drivers:\n  - manifest: eip.yaml\n  - manifest: modbus.conf\ntag-files: [tags.yaml]\nalarm-files: [alarms.yaml]\n",
		"units/b/eip.yaml":             "tags: []\n",
		"units/b/modbus.conf":          "x: 1\n",
		"units/b/tags.yaml":            "[]\n",
		"units/c/nautilus.yaml":        "tag-files: [tags.yaml]\nwiring-files: [w.yaml]\n",
	})
	dir := export(t, r, main)
	write(t, dir, "units/a/nautilus.yaml", "alarms:\n  journal:\n    sink: postgres\n    dsn-env: X\n")
	write(t, dir, "units/a/journal/alarms.jsonl", "evil\n")
	write(t, dir, "units/b/eip.yaml", "tags: [x]\n") // a unit YAML: editable
	write(t, dir, "units/b/modbus.conf", "x: 2\n")   // escapes the YAML check: protected
	// Adding a YAML tag file is no flag; a non-YAML one, an absolute
	// alarm file or a wiring file outside the unit is.
	write(t, dir, "units/c/nautilus.yaml", "tag-files: [tags.yaml, more.yml]\nwiring-files: [w.yaml]\n")
	write(t, dir, "units/d/nautilus.yaml", "tag-files: [tags.txt]\nalarm-files: [/etc/a.yaml]\nwiring-files: [../x/w.yaml]\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ref := refusedPaths(ing)
	if ref["units/a/journal/alarms.jsonl"] == "" || ref["units/b/modbus.conf"] == "" || ref["units/b/eip.yaml"] != "" {
		t.Errorf("refused %v", ref)
	}
	sameMap(t, "keys", keysOf(t, r, main, ing.Commit), map[string]string{
		"units/a/nautilus.yaml": "changed: journal",
		"units/d/nautilus.yaml": "changed: alarm-files, tag-files, wiring-files",
	})
	// Changing which non-YAML manifest a driver reads is flagged.
	c := seed(t, r, main, map[string]string{"units/b/nautilus.yaml": "drivers:\n  - manifest: eip.yaml\n  - manifest: other.conf\ntag-files: [tags.yaml]\nalarm-files: [alarms.yaml]\n"}, nil)
	if got := keysOf(t, r, main, c); got["units/b/nautilus.yaml"] != "changed: manifest" {
		t.Errorf("keys %v", got)
	}
}

// shown() escapes bidi, zero-width, separators and C1 controls; plain
// non-ASCII stays as it is.
func TestRecheckShown(t *testing.T) {
	for _, n := range []string{"a\u202eb", "a\u200bb", "a\u2028b", "a\u2029b", "\ufeffx", "a\u0085b", "a\x00b", "a\xffb"} {
		if s := shown(n); strings.ContainsFunc(s, invisible) || s == n {
			t.Errorf("shown(%q) = %q", n, s)
		}
	}
	if shown("units/pümpe-é.st") != "units/pümpe-é.st" {
		t.Error("plain non-ASCII escaped")
	}
}

// King's skipped-flag decision: known tool output is skipped silently,
// still listed in Skipped; an ELF file is Unexpected and flagged amber.
func TestRecheckSkippedFlag(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/a/main.st": "a\n"})
	dir := export(t, r, main)
	write(t, dir, "units/a/hmi/node_modules/x/index.js", "x")
	write(t, dir, "units/a/retain.json", "{}")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ing.Skipped) != 2 || len(ing.Unexpected) != 0 {
		t.Errorf("skipped %v unexpected %v", ing.Skipped, ing.Unexpected)
	}
	if fl := skippedFlag(ing); fl != nil {
		t.Errorf("tool output flagged: %+v", fl)
	}
	write(t, dir, "units/a/tool", "\x7fELF\x02\x01")
	ing, err = r.Ingest(ctx, id2, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ing.Unexpected, ",") != "units/a/tool" {
		t.Errorf("unexpected %v", ing.Unexpected)
	}
	fl := skippedFlag(ing)
	if fl == nil || fl.Severity != store.Amber || strings.Join(fl.Paths, ",") != "units/a/tool" {
		t.Errorf("skipped flag %+v", fl)
	}
}
