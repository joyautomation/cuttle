package links

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const good = `reads:
  - from: well-1
    prefix: Well1
    tags:
      - { tag: WellLevel, type: LREAL, unit: "%", desc: "Level" }
      - { tag: Pump1, type: Pump }
types:
  - name: Pump
    fields: [{ name: Run, type: BOOL }, { name: SpeedHz, type: LREAL }]
`

func TestParse(t *testing.T) {
	f, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	r := f.Reads[0]
	if r.Local("WellLevel") != "Well1_WellLevel" || r.Online() != "Well1__Online" {
		t.Errorf("names: %s, %s", r.Local("WellLevel"), r.Online())
	}
	for _, c := range []struct{ name, from, to, want string }{
		{"empty", good, "", "is empty"},
		{"no reads", good, "reads: []\n", "names no unit"},
		{"unknown key", "from: well-1", "form: well-1", "form"},
		{"two documents", "types:", "---\ntypes:", "more than one"},
		{"a unit's name", "from: well-1", "from: ../well", "no name of a unit"},
		{"a prefix with two _", "prefix: Well1", "prefix: Well__1", "prefix"},
		{"no prefix", "    prefix: Well1\n", "", "prefix"},
		{"a tag of naut's own", "tag: WellLevel", "tag: Well__Online", "no name of a tag"},
		{"a member", "tag: Pump1", "tag: Pump1.Run", "no name of a tag"},
		{"a type nobody has", "type: Pump }", "type: Motor }", "neither one of"},
		{"a time", "type: LREAL, unit", "type: TIME, unit", "neither one of"},
		{"a type in lower case", "type: LREAL, unit", "type: lreal, unit", "neither one of"},
		{"a type ST has", "name: Pump\n", "name: Real\n", "already"},
		{"a field's type", "name: Run, type: BOOL", "name: Run, type: Pump", "can't go over a link"},
		{"a field twice", "name: SpeedHz", "name: RUN", "twice"},
		{"no fields", "[{ name: Run, type: BOOL }, { name: SpeedHz, type: LREAL }]", "[]", "fields"},
		{"a tag twice", "tag: Pump1, type: Pump", "tag: WELLLEVEL, type: Pump", "would be both"},
		{"a type for nothing", "tag: Pump1, type: Pump", "tag: Pump1, type: BOOL", "no tag is a Pump"},
	} {
		in := strings.Replace(good, c.from, c.to, 1)
		if in == good {
			t.Fatalf("%s: changes nothing", c.name)
		}
		if _, err := Parse([]byte(in)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	two := "reads:\n  - { from: a, prefix: A, tags: [{ tag: B_C, type: BOOL }] }\n  - { from: %, prefix: A_B, tags: [{ tag: C, type: BOOL }] }\n"
	if _, err := Parse([]byte(strings.Replace(two, "%", "b", 1))); err == nil || !strings.Contains(err.Error(), "a's B_C and b's C") {
		t.Errorf("one name for two units' tags: %v", err)
	}
	if _, err := Parse([]byte(strings.Replace(two, "%", "a", 1))); err == nil || !strings.Contains(err.Error(), "a is there twice") {
		t.Errorf("a unit twice: %v", err)
	}
}

func TestSites(t *testing.T) {
	f, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.Sites()
	if err != nil {
		t.Fatal(err)
	}
	const want = `group: cuttle
types:
  - name: Pump
    fields:
      - name: Run
        type: Boolean
      - name: SpeedHz
        type: Double
sites:
  - node: well-1
    prefix: Well1
    metrics:
      - name: WellLevel
        type: Double
        unit: '%'
        desc: Level
      - name: Pump1
        type: Pump
`
	if string(got) != want {
		t.Errorf("got\n%s", got)
	}
}

func TestParseBroker(t *testing.T) {
	for _, s := range []string{"tcp://127.0.0.1:1883", "tcp://[::1]:1883"} {
		if got, err := ParseBroker(s); err != nil || got != s {
			t.Errorf("%s: %q, %v", s, got, err)
		}
	}
	for _, s := range []string{"", "127.0.0.1:1883", "tcp://127.0.0.1", CutOff, "tcp://127.0.0.1:99999", "tcp://localhost:1883",
		"tcp://10.0.0.1:1883", "tcp://0.0.0.0:1883", "ssl://127.0.0.1:8883", "tcp://a:b@127.0.0.1:1883", "tcp://127.0.0.1:1883/x", "tcp://127.0.0.1:1883?a=b"} {
		if got, err := ParseBroker(s); err == nil {
			t.Errorf("%q is taken as %q", s, got)
		}
	}
}

type shape struct {
	Driver    any              `yaml:"driver"`
	Drivers   []map[string]any `yaml:"drivers"`
	Sparkplug map[string]any   `yaml:"sparkplug"`
	Tags      []map[string]any `yaml:"tags"`
}

func made(t *testing.T, own string, reads bool, broker string) (string, shape) {
	t.Helper()
	b, err := Manifest([]byte(own), "scada", reads, broker)
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		if again, _ := Manifest([]byte(own), "scada", reads, broker); !bytes.Equal(again, b) {
			t.Fatal("the same input gives other bytes")
		}
	}
	var s shape
	if err := yaml.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return string(b), s
}

const broker = "tcp://127.0.0.1:1883"

func TestManifestWithoutLinksIsTheUnitsOwn(t *testing.T) {
	for _, u := range []string{"scada", "well-1", "well-2", "booster-1"} {
		own, err := os.ReadFile("../example/remote-fleet/units/" + u + "/nautilus.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := made(t, string(own), false, ""); got != string(own) {
			t.Errorf("%s: a unit without links on a box without a broker runs another manifest", u)
		}
	}
	// Not even one that Cuttle can't read.
	if got, err := Manifest([]byte("a: [\n"), "scada", false, ""); err != nil || string(got) != "a: [\n" {
		t.Errorf("%q, %v", got, err)
	}
}

func TestManifest(t *testing.T) {
	const own = "name: water\ntags:\n  - { name: A, role: state }\ndriver:\n  type: memory\n"
	_, s := made(t, own, false, broker)
	if s.Sparkplug["broker"] != broker || s.Sparkplug["edge-node"] != "scada" || s.Sparkplug["group-id"] != Group || s.Sparkplug["writable"] != nil || s.Driver == nil || len(s.Tags) != 1 {
		t.Errorf("an owner: %+v", s)
	}
	_, s = made(t, own, true, "")
	if s.Sparkplug != nil || s.Driver != nil || len(s.Drivers) != 1 || s.Drivers[0]["broker"] != CutOff || s.Drivers[0]["primary"] != false {
		t.Errorf("a reader without a broker: %+v", s)
	}
	_, s = made(t, own, true, broker)
	if s.Sparkplug["broker"] != broker || len(s.Drivers) != 1 || s.Drivers[0]["broker"] != broker || s.Drivers[0]["host-id"] != "cuttle-scada" {
		t.Errorf("a reader: %+v", s)
	}
	_, s = made(t, "drivers:\n  - { type: Memory }\n  - { type: runtime, tags: [] }\n  - {}\n", true, broker)
	if len(s.Drivers) != 2 || s.Drivers[0]["type"] != "runtime" || s.Drivers[1]["type"] != "sparkplug-host" {
		t.Errorf("beside a runtime driver: %+v", s.Drivers)
	}
	_, s = made(t, "sparkplug: { broker: \"tcp://127.0.0.1:9\", edge-node: mine }\n", true, broker)
	if s.Sparkplug["edge-node"] != "mine" {
		t.Errorf("a unit's own publishing: %+v", s.Sparkplug)
	}
	for _, none := range []string{"sparkplug:\n", "sparkplug: ~\n", "sparkplug: null\n"} {
		if _, s = made(t, own+none, false, broker); s.Sparkplug["edge-node"] != "scada" {
			t.Errorf("%q: %+v", none, s.Sparkplug)
		}
	}
	for _, bad := range []string{"", "- a\n", "drivers: memory\n", "drivers: [memory]\n", "a: 1\na: 2\n"} {
		if b, err := Manifest([]byte(bad), "scada", true, broker); err == nil {
			t.Errorf("%q gives %q", bad, b)
		}
	}
}

// naut's part of Make: the files that it would leave.
func fakeNaut(t *testing.T, dir string, leave ...string) func() error {
	return func() error {
		if b, err := os.ReadFile(dir + "/" + SitesFile); err != nil || !strings.HasPrefix(string(b), "group: cuttle\n") {
			t.Errorf("naut's site list: %q, %v", b, err)
		}
		os.MkdirAll(dir+"/tags", 0o755)
		for _, n := range leave {
			text := "# re-run the import\n# more\n- a\n# b\n"
			if strings.HasSuffix(n, ".st") {
				text = "(*\n re-run the import\n*)\n\nTYPE (* x *)\n"
			}
			if err := os.WriteFile(dir+"/"+n, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return nil
	}
}

func TestMake(t *testing.T) {
	f, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	made, err := f.Make(dir, fakeNaut(t, dir, "sparkplug_manifest.yaml", "sparkplug_types.st", "tags/links.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(made[TagsFile]); got != "# "+madeBy+"\n- a\n# b\n" {
		t.Errorf("tags: %q", got)
	}
	if got := string(made[TypesFile]); got != "(* "+madeBy+" *)\n\nTYPE (* x *)\n" {
		t.Errorf("types: %q", got)
	}
	unit := t.TempDir()
	if got, err := Write(unit, made); err != nil || len(got) != 3 {
		t.Fatalf("Write: %v, %v", got, err)
	}
	if got, err := Stale(unit, made); err != nil || len(got) != 0 {
		t.Errorf("Stale right after: %v, %v", got, err)
	}
	if err := os.WriteFile(unit+"/"+TypesFile, append(made[TypesFile], ' '), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(unit + "/" + TagsFile); err != nil {
		t.Fatal(err)
	}
	if got, err := Stale(unit, made); err != nil || strings.Join(got, " ") != TypesFile+" "+TagsFile {
		t.Errorf("Stale: %v, %v", got, err)
	}
	// A link that leads out of the unit is not written through.
	out := t.TempDir() + "/x"
	if err := os.Symlink(out, unit+"/"+TagsFile); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(unit, made); err == nil {
		t.Error("wrote through a link that leads out of the unit")
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("a file outside the unit was written")
	}
	dir = t.TempDir()
	if _, err := f.Make(dir, fakeNaut(t, dir, "sparkplug_types.st", "tags/links.yaml")); err == nil || !strings.Contains(err.Error(), "sparkplug_manifest.yaml") {
		t.Errorf("without a file: %v", err)
	}
}

// A manifest that can't be written whole is left as it was.
func TestPrepareLeavesTheOldManifest(t *testing.T) {
	const own = "name: scada\n"
	dir := t.TempDir()
	p := dir + "/" + manifestName
	if err := os.WriteFile(p, []byte(own), 0o644); err != nil {
		t.Fatal(err)
	}
	stuck := p + ".cuttle-new"
	if err := os.MkdirAll(stuck+"/x", 0o755); err != nil { // the new one can't be written there
		t.Fatal(err)
	}
	if err := Prepare(dir, "scada", broker); err == nil {
		t.Error("no error")
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != own {
		t.Errorf("%q, %v", b, err)
	}
	if err := os.RemoveAll(stuck); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir() + "/x"
	if err := os.Symlink(out, stuck); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(dir, "scada", broker); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || !strings.Contains(string(b), "edge-node: scada") {
		t.Errorf("%q, %v", b, err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Errorf("more is left: %v", ents)
	}
	if _, err := os.Lstat(out); err == nil {
		t.Error("written through a link")
	}
}
