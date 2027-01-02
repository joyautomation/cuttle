package gap

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// reefDesign has every file that a `reef: 1` design can have, and names one in every way.
func reefDesign() fstest.MapFS {
	d := fstest.MapFS{}
	for name, text := range map[string]string{
		"site.yaml": `reef: 1
site: {id: x, auth: {ldap: {ca: site/ldap.pem}, local: {accounts: site/accounts.yaml}}}
places: {p: {kind: site}}
networks: {control: {cidr: 10.20.0.0/24}}
sources: {sp: {type: sparkplug, key: device, broker: "tcp://b:1883", host-id: h, manifest: site/sparkplug.yaml}}
devices:
  sw1: {kind: switch, in: p, profile: site/sw1.md, switch: {os: fsos, config: site/deep/sw1.tmpl}}
  node1: {kind: server, in: p, bmc: {addr: "@control+9", serial: S, tls: {ca: site/ca.pem}}}
  plc1: {kind: plc, in: p, plc: {addr: "@control+8", cuttle: {instance: box-1, unit: unit-a}}}
instances: {box-1: {}}
units: {unit-a: {role: control, in: p, redundancy: none}, unit-b: {role: control, in: p, redundancy: none}}
`,
		"tests.yaml": "tests: [{id: t-1, title: T, covers: [unit-b], mode: auto}]\n", "approvers.yaml": "x",
		"system.yaml": "instances: [{name: box-1}]\nassign: [{unit: unit-a, on: box-1}]\n", "units/unit-a/nautilus.yaml": "name: a\n", "units/unit-b/README.md": "x",
		"site/ldap.pem": "x", "site/accounts.yaml": "x", "site/sparkplug.yaml": "x", "site/sw1.md": "x", "site/deep/sw1.tmpl": "hostname x\n", "site/ca.pem": "x",
	} {
		d[name] = &fstest.MapFile{Data: []byte(text)}
	}
	return d
}

// Each file of a `reef: 1` design is in the hash, and all that loading it reads is among them. Nothing else is.
func TestTheHashOfALoadedReefDesign(t *testing.T) {
	d := reefDesign()
	first, err := LoadDesign(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range readFiles(t, d) {
		if d[name] == nil {
			t.Errorf("read %s", name)
		}
	}
	for name := range d {
		changed, err := LoadDesign(with(d, name, string(d[name].Data)+"\n"))
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if changed.Hash == first.Hash {
			t.Errorf("another %s has the same hash", name)
		}
	}
	for _, name := range []string{".reef/results/x", "AGENTS.md", "README.md", "runner-labels.yaml", "notes.txt", "captures/x", "cuttle/system.yaml"} {
		if got, err := LoadDesign(with(d, name, "x")); err != nil || got.Hash != first.Hash {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := readFiles(t, d); !slices.Contains(got, "system.yaml") || slices.Contains(got, "cuttle/system.yaml") {
		t.Errorf("read %v", got)
	}
}

func TestReefDesignFiles(t *testing.T) {
	without := func(name string) fstest.MapFS {
		d := maps.Clone(reefDesign())
		delete(d, name)
		return d
	}
	named := func(old, new string) fstest.MapFS {
		d := reefDesign()
		text := string(d["site.yaml"].Data)
		if !strings.Contains(text, old) {
			t.Fatalf("no %q", old)
		}
		return with(d, "site.yaml", strings.Replace(text, old, new, 1))
	}
	link := reefDesign()
	link["site/ca.pem"] = &fstest.MapFile{Mode: fs.ModeSymlink, Data: []byte("x")}
	for name, c := range map[string]struct {
		d    fstest.MapFS
		want string
	}{
		"a file that nothing names": {with(reefDesign(), "site/old.tmpl", "x"), "site/old.tmpl: nothing in site.yaml names this file"},
		"a text in site":            {with(reefDesign(), "site/README.md", "x"), "site/README.md: nothing in site.yaml names this file"},
		"a dot file in site":        {with(reefDesign(), "site/.keep", "x"), "site/.keep: nothing in site.yaml names this file"},
		"a file outside site":       {named("site/ca.pem", "ca.pem"), "is not a path in the folder site/"},
		"a path out of site":        {named("site/ca.pem", "site/../units/unit-a/nautilus.yaml"), "is not a path in the folder site/"},
		"a path with a dot":         {named("site/ca.pem", "./site/ca.pem"), "is not a path in the folder site/"},
		"a folder":                  {named("site/ca.pem", "site/deep"), "is not a file"},
		"a link":                    {link, "site/ca.pem"},
		"no template":               {without("site/deep/sw1.tmpl"), "devices.sw1.switch.config"},
		"no profile":                {without("site/sw1.md"), "devices.sw1.profile"},
		"no CA of a BMC":            {without("site/ca.pem"), "devices.node1.bmc.tls.ca"},
		"no CA of the directory":    {without("site/ldap.pem"), "site.auth.ldap.ca"},
		"no accounts":               {without("site/accounts.yaml"), "site.auth.local.accounts"},
		"no Sparkplug manifest":     {without("site/sparkplug.yaml"), "sources.sp.manifest"},
		"no system.yaml":            {without("system.yaml"), "system.yaml"},
		"a unit that is not there":  {without("units/unit-a/nautilus.yaml"), "units/unit-a is not a folder of the design"},
		"an unassigned unit":        {with(reefDesign(), "system.yaml", "instances: [{name: box-1}]\nassign: []\n"), "is not an assigned unit in system.yaml"},
		"a test of nothing":         {with(reefDesign(), "tests.yaml", "tests: [{id: a, title: a, covers: [nope], mode: auto}]\n"), "nope"},
	} {
		_, err := LoadDesign(c.d)
		var de *DesignError
		if !errors.As(err, &de) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// Not there yet: no error, and the plan is open.
	d := without("tests.yaml")
	if _, err := LoadDesign(d); err != nil {
		t.Error(err)
	}
	if f := reefFindings(t, d, fstest.MapFS{})["baseline/plan/tests"]; !f.Open {
		t.Errorf("%+v", f)
	}
	if _, err := LoadDesign(with(d, "tests.yaml/x", "x")); err == nil {
		t.Error("a folder tests.yaml is taken")
	}
}

// reefFindings are the findings about a design with these results and no capture, by id.
func reefFindings(t *testing.T, design, results fs.FS) map[string]Finding {
	t.Helper()
	rep, err := Run(design, fstest.MapFS{}, results, time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Finding{}
	for _, f := range rep.Findings {
		out[f.ID] = f
	}
	return out
}

// Ids that are as long as they can be, and differ only where an id is cut, still give a finding each.
func TestEveryNewItemHasItsFinding(t *testing.T) {
	a, b, c := "P"+strings.Repeat("_", 61)+"a", "P"+strings.Repeat("_", 61)+"b", "P"+strings.Repeat("_", 61)+"c"
	d := fstest.MapFS{"site.yaml": {Data: []byte("reef: 1\nsite: {id: x}\nplaces: {p: {kind: site}}\nnetworks: {n_" + strings.Repeat("_", 60) + ": {cidr: 10.0.0.0/8}, N-" + strings.Repeat("_", 60) + ": {cidr: 10.0.0.0/8}}\n" +
		"equipment: {" + a + ": {type: T, in: p}, " + b + ": {type: T, in: p}, " + c + ": {type: T, in: p}}\n" +
		"flows: [{from: " + a + ", to: " + b + "}, {from: " + b + ", to: " + a + "}, {from: " + a + ", to: " + c + "}, {from: " + c + ", to: " + a + "}]\n")}}
	n := 0
	for id, f := range reefFindings(t, d, fstest.MapFS{}) {
		if f.Layer == "site" {
			n++
			if !ValidID(id) || !f.Open || f.Status != StatusUnobserved || f.Freshness != None || !strings.Contains(f.Observed, "no check that proves") {
				t.Errorf("%+v", f)
			}
		}
	}
	if n != 9 {
		t.Errorf("%d findings, want 9", n)
	}
}

// What a stranger's design says is printed as an escape, in errors and in findings.
func TestReefTextIsPrintable(t *testing.T) {
	const evil = `"x\u202ey\u001b"`
	for name, y := range map[string]string{
		"argonaut, a device's id": "argonaut: 1\nsite: {id: x}\ndevices: {" + evil + ": {kind: server, status: planned}}\n",
		"argonaut, an address":    "argonaut: 1\nsite: {id: x}\ndevices: {d: {kind: server, addr: {" + evil + ": \"@a\\u202e+1\"}}}\n",
		"an id":                   "reef: 1\nsite: {id: x}\nequipment: {" + evil + ": {type: T}}\n",
		"a network":               "reef: 1\nsite: {id: x}\nnetworks: {n: {cidr: " + evil + "}}\n",
		"a path":                  "reef: 1\nsite: {id: x}\nnetworks: {n: {cidr: 10.0.0.0/8, about: {" + evil + ": {from: " + evil + "}}}}\n",
		"a tweak":                 "reef: 1\nsite: {id: x}\ntweaks: [{id: a, set: " + evil + "}]\n",
		"a file":                  "reef: 1\nsite: {id: x, auth: {ldap: {ca: " + evil + "}}}\n",
	} {
		_, err := LoadDesign(fstest.MapFS{"site.yaml": {Data: []byte(y)}, "tests.yaml": {Data: []byte("tests: []\n")}})
		if err == nil || strings.ContainsAny(err.Error(), "\u202e\x1b") || !strings.Contains(err.Error(), `u202e`) {
			t.Errorf("%s: %q", name, err)
		}
	}
	d := fstest.MapFS{"site.yaml": {Data: []byte("reef: 1\nsite: {id: x}\nplaces: {p: {kind: site}}\nequipment: {P1: {type: " + evil + ", in: p}, P2: {type: T, in: p}}\nflows: [{from: P1, to: P2, medium: " + evil + "}]\n")}}
	rep, err := Run(d, fstest.MapFS{}, fstest.MapFS{}, time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	j, err := rep.JSON()
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{rep.Text(), string(j)} {
		if strings.ContainsAny(out, "\u202e\x1b") || !strings.Contains(out, "u202e") {
			t.Errorf("%s", out)
		}
	}
}

// The canonical form of a definition, as the document gives it.
func TestDefinitionOfATest(t *testing.T) {
	// A new field of a test has to go into its definition.
	var fields []string
	for i := range reflect.TypeFor[Test]().NumField() {
		fields = append(fields, reflect.TypeFor[Test]().Field(i).Name)
	}
	if want := []string{"ID", "Title", "Covers", "Mode"}; !slices.Equal(fields, want) {
		t.Errorf("a test has %v, and its definition %v", fields, want)
	}
	base := Test{ID: "T-1", Title: "The pump starts", Covers: []string{"P101", "P102"}, Mode: "auto"}
	// printf '12:reef.test/v1,3:T-1,15:The pump starts,4:auto,1:2,4:P101,4:P102,' | sha256sum
	if got, want := base.Definition(), "sha256:694483eedf65685271f0700a2522c411a449dd99bf41a0522c2bcaa5a3bc7e16"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
	seen := map[string]bool{base.Definition(): true}
	for _, c := range []Test{
		{"T-2", base.Title, base.Covers, "auto"}, {"t-1", base.Title, base.Covers, "auto"}, {"T-1", "The pump stops", base.Covers, "auto"}, {"T-1", base.Title, base.Covers, "manual"},
		{"T-1", base.Title, []string{"P102", "P101"}, "auto"}, {"T-1", base.Title, []string{"P101"}, "auto"}, {"T-1", base.Title, []string{"P101P102"}, "auto"},
		{"T-1", base.Title, []string{"P101,4:P102"}, "auto"}, {"T-1", base.Title, nil, "auto"},
	} {
		if h := c.Definition(); seen[h] {
			t.Errorf("%+v has the definition of another", c)
		} else {
			seen[h] = true
		}
	}
}

// A result without the definition of its test, or with another value there, is no pass in `reef: 1`.
// In `argonaut: 1` the field says nothing.
func TestAResultNeedsTheDefinition(t *testing.T) {
	test := Test{ID: "t-1", Title: "T", Covers: []string{"d"}, Mode: "auto"}
	design := func(format string) fstest.MapFS {
		return fstest.MapFS{"site.yaml": {Data: []byte(format + ": 1\nsite: {id: x}\ndevices: {d: {kind: server}}\n")},
			"tests.yaml": {Data: []byte("tests:\n  - mode: auto # written in another order\n    title: \"T\"\n    covers: [d]\n    id: t-1\n")}}
	}
	quote := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	for def, ok := range map[string]bool{
		quote(test.Definition()): true, "": false, "null": false, `""`: false, "1": false, "[]": false, "{}": false, `"x"`: false,
		quote(strings.ToUpper(test.Definition())): false, quote(strings.TrimPrefix(test.Definition(), "sha256:")): false, quote(" " + test.Definition()): false,
		"[" + quote(test.Definition()) + "]": false,
	} {
		for _, status := range []string{"PASS", "FAIL"} {
			field := ""
			if def != "" {
				field = `,"definition":` + def
			}
			results := fstest.MapFS{"2026-12-12T090000Z/results.json": {Data: []byte(`{"run":"r","site":"x","results":[{"id":"t-1","status":"` + status + `","at":"2026-12-12T09:00:00Z"` + field + `}]}`)}}
			if f := reefFindings(t, design("argonaut"), results)["baseline/t-1/result"]; f.Status != map[string]string{"PASS": StatusOK, "FAIL": StatusFailed}[status] {
				t.Errorf("argonaut, %s: %+v", def, f)
			}
			f := reefFindings(t, design("reef"), results)["baseline/t-1/result"]
			switch {
			case ok && f.Open != (status == "FAIL"):
				t.Errorf("%s %s: %+v", def, status, f)
			case !ok && (!f.Open || f.Status != StatusUnobserved || f.Freshness != None || !strings.Contains(f.Observed, "does not count")):
				t.Errorf("%s %s: %+v", def, status, f)
			}
		}
	}
}
