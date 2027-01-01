package links

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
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

const boundGood = `# Made by cuttle links
group: cuttle
types:
  - name: Pump
    fields: [{ name: Run, type: Boolean }, { name: Hz, type: Double }]
nodes:
  - { edgenode: well-1, prefix: A, onlinetag: A__Online }
  - { edgenode: well-2, prefix: B, onlinetag: B__Online }
tags:
  - { node: well-1, metric: Level, type: Double }
  - { node: well-2, metric: P, type: Pump }
  - { node: well-1, metric: Count, type: Int16 }
`

func TestReadBound(t *testing.T) {
	f, err := ReadBound([]byte(boundGood))
	want := &File{Reads: []Read{{From: "well-1", Prefix: "A", Tags: []Tag{{Tag: "Level", Type: "LREAL"}, {Tag: "Count", Type: "INT"}}}, {From: "well-2", Prefix: "B", Tags: []Tag{{Tag: "P", Type: "Pump"}}}},
		Types: []Type{{Name: "Pump", Fields: []Field{{"Run", "BOOL"}, {"Hz", "LREAL"}}}}}
	if err != nil || !reflect.DeepEqual(f, want) {
		t.Fatalf("%+v, %v", f, err)
	}
	if f.Type("Pump") == nil || f.Type("LREAL") != nil {
		t.Error("its types")
	}
	for name, by := range map[string][2]string{
		"another group":           {"group: cuttle", "group: plant"},
		"no node":                 {boundGood[strings.Index(boundGood, "nodes:"):], "nodes: []\ntags: []\n"},
		"a node twice":            {"edgenode: well-2", "edgenode: well-1"},
		"a node that is no unit":  {"edgenode: well-2", "edgenode: cuttle_cut_well-2"},
		"another online tag":      {"onlinetag: B__Online", "onlinetag: B_Up"},
		"a tag of no node":        {"node: well-2, metric", "node: well-3, metric"},
		"a type that isn't there": {"type: Pump }", "type: Pumps }"},
		"a tag to write":          {"metric: Level,", "metric: Level, writable: true,"},
		"a device's":              {"metric: Level,", "metric: Level, device: d,"},
		"an array":                {"metric: Level,", "metric: Level, arraylen: 3,"},
		"an array in a type":      {"{ name: Run,", "{ name: Run, arraylen: 3,"},
		"a structure in a type":   {"{ name: Run, type: Boolean", "{ name: Run, type: Pump"},
		"a key twice":             {"group: cuttle", "group: cuttle\ngroup: cuttle"},
		"no YAML":                 {boundGood, "\t"},
	} {
		if bad := strings.Replace(boundGood, by[0], by[1], 1); bad == boundGood {
			t.Error(name, "changes nothing")
		} else if f, err := ReadBound([]byte(bad)); err == nil {
			t.Errorf("%s: %+v", name, f)
		}
	}
}

// What a run gets is made from the files as they were, each time.
func TestASourceIsPutAgain(t *testing.T) {
	dir := t.TempDir()
	put := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	has := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	put(manifestName, "name: scada\n")
	put(Name, good)
	put(ManifestFile, boundGood)
	s, err := Take(dir, "scada")
	if err != nil || !s.Reads() || s.Bound == nil || s.BoundErr != nil {
		t.Fatalf("%+v %v", s, err)
	}
	nodes := func() (out []string) {
		for _, l := range strings.Split(has(ManifestFile), "\n") {
			for _, k := range []string{"edgenode: ", "node: "} {
				if _, v, ok := strings.Cut(l, k); ok {
					v, _, _ = strings.Cut(strings.TrimSpace(v), ",")
					out = append(out, v)
					break
				}
			}
		}
		return out
	}
	for _, c := range []struct {
		cut  []string
		want string
	}{
		{nil, "well-1 well-2 well-1 well-2 well-1"},
		{[]string{"well-1"}, "cuttle_cut_well-1 well-2 cuttle_cut_well-1 well-2 cuttle_cut_well-1"},
		{[]string{"well-2"}, "well-1 cuttle_cut_well-2 well-1 cuttle_cut_well-2 well-1"},
		{[]string{"well-1", "well-2"}, "cuttle_cut_well-1 cuttle_cut_well-2 cuttle_cut_well-1 cuttle_cut_well-2 cuttle_cut_well-1"},
		{[]string{"other"}, "well-1 well-2 well-1 well-2 well-1"},
	} {
		if err := s.Put(broker, c.cut); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(nodes(), " "); got != c.want {
			t.Errorf("%v: %s, want %s", c.cut, got, c.want)
		}
		if !strings.Contains(has(manifestName), broker) || strings.Contains(has(manifestName), CutOff) {
			t.Error(has(manifestName))
		}
	}
	if err := s.Put(broker, nil); err != nil || has(ManifestFile) != boundGood {
		t.Errorf("it isn't as it was: %v %s", err, has(ManifestFile))
	}
	if err := s.Put("", nil); err != nil || !strings.Contains(has(manifestName), CutOff) {
		t.Errorf("no broker: %v %s", err, has(manifestName))
	}
	// One that naut would read otherwise than Cuttle does: all is cut off, and the unit still publishes.
	put(manifestName, "name: scada\n")
	put(ManifestFile, "group: other\n")
	if s, err = Take(dir, "scada"); err != nil || s.BoundErr == nil {
		t.Fatal(s, err)
	}
	if err := s.Put(broker, nil); err != nil || !strings.Contains(has(manifestName), CutOff) || !strings.Contains(has(manifestName), "edge-node: scada") || has(ManifestFile) != "group: other\n" {
		t.Errorf("%v %s", err, has(manifestName))
	}
	// A unit that reads nothing has its own manifest back once there is no broker.
	if err := os.Remove(filepath.Join(dir, Name)); err != nil {
		t.Fatal(err)
	}
	put(manifestName, "name: scada\n")
	if s, err = Take(dir, "scada"); err != nil || s.Reads() {
		t.Fatal(s, err)
	}
	for _, b := range []string{broker, ""} {
		if err := s.Put(b, nil); err != nil || (has(manifestName) == "name: scada\n") != (b == "") {
			t.Errorf("%q: %v %s", b, err, has(manifestName))
		}
	}
}

func TestFieldsSay(t *testing.T) {
	pump := Type{Name: "Pump", Fields: []Field{{"Run", "BOOL"}, {"Hz", "LREAL"}}}
	all := []Wanted{{"P1", pump}, {"P2", pump}}
	lines := strings.Split(string(FieldsProgram(1, all[1])), "\n")
	if !strings.Contains(lines[0], "Probe1 ") || !strings.Contains(lines[1], "P2.Run") || !strings.Contains(lines[2], "P2.Hz") {
		t.Fatalf("field i is on line i+2: %q", lines)
	}
	at := func(more ...string) string { // severity, file, line
		var ds []string
		for i := 0; i < len(more); i += 3 {
			ds = append(ds, `{"severity":"`+more[i]+`","file":"`+more[i+1]+`","line":`+more[i+2]+`,"message":"m"}`)
		}
		return `{"diagnostics":[` + strings.Join(ds, ",") + `]}`
	}
	one, two := FieldsFile(0), FieldsFile(1)
	noRun, noHz := Fit{Wrong: "Pump has no field Run that is BOOL (m)"}, Fit{Wrong: "Pump has no field Hz that is LREAL (m)"}
	cant := func(why string) Fit { return Fit{Cant: why} }
	for name, c := range map[string]struct {
		out  string
		code int
		want [2]Fit
	}{
		"both fit":        {out: at()},
		"a warning":       {out: at("warning", one, "2")},
		"the first":       {out: at("error", one, "2"), code: 1, want: [2]Fit{noRun, {}}},
		"the second":      {out: at("error", "./"+two, "3"), code: 1, want: [2]Fit{{}, noHz}},
		"both":            {out: at("error", two, "3", "error", one, "2", "error", one, "3"), code: 1, want: [2]Fit{noRun, noHz}},
		"its own error":   {out: at("error", one, "1"), code: 1, want: [2]Fit{cant("m"), {}}},
		"another file":    {out: at("error", "main.st", "2"), code: 1, want: [2]Fit{cant("naut check fails on own: m"), cant("naut check fails on own: m")}},
		"another and one": {out: at("error", "main.st", "2", "error", two, "2"), code: 1, want: [2]Fit{cant("naut check fails on own: m"), noRun}},
		"it only ends":    {out: at(), code: 3, want: [2]Fit{cant("naut check fails on own: "), cant("naut check fails on own: ")}},
		"nothing":         {out: "", code: 1, want: [2]Fit{cant("naut check gave no result"), cant("naut check gave no result")}},
		"no diagnostics":  {out: "{}", want: [2]Fit{cant("naut check gave no result"), cant("naut check gave no result")}},
	} {
		if got := FieldsSay("own", all, []byte(c.out), c.code); !slices.Equal(got, c.want[:]) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// The names count as naut's own JSON spells them, and only those of structures are there.
func TestTheNamesOfFields(t *testing.T) {
	var tags map[string]json.RawMessage
	if err := json.Unmarshal([]byte(`{"P": {"Run": true, "hz": 1}, "N": 3, "A": [1], "S": "x", "Nil": null}`), &tags); err != nil {
		t.Fatal(err)
	}
	has := FieldNames(tags)
	if len(has) != 1 || len(has["P"]) != 2 {
		t.Fatalf("%v", has)
	}
	for field, want := range map[string]string{"Run": "", "Hz": "Pump has the field Hz as hz: a link tells upper from lower case", "Gone": "Pump has no field Gone"} {
		if got := OtherNames(Type{Name: "Pump", Fields: []Field{{"Run", "BOOL"}, {field, "BOOL"}}}, has["P"]); got != want {
			t.Errorf("%s: %q", field, got)
		}
	}
}

// A link carries no structure in a structure and no array, so the names of one level are all there are.
func TestAFieldIsNoStructure(t *testing.T) {
	const f = "reads: [{ from: own, prefix: W, tags: [{ tag: P, type: Pump }] }]\ntypes: [{ name: Pump, fields: [{ name: M, type: %s }] }%s]\n"
	for typ, ok := range map[string]bool{"BOOL": true, "Motor": false, "ARRAY [0..3] OF BOOL": false} {
		more := ""
		if typ == "Motor" {
			more = ", { name: Motor, fields: [{ name: Run, type: BOOL }] }"
		}
		if _, err := Parse([]byte(fmt.Sprintf(f, strconv.Quote(typ), more))); (err == nil) != ok {
			t.Errorf("%s: %v", typ, err)
		}
	}
}

// The file of a unit without links is its own, also one that is too large to be read for links.
func TestALargeManifestIsLeftAlone(t *testing.T) {
	dir := t.TempDir()
	big := "name: u\n" + strings.Repeat("# x\n", maxMade/4+10)
	p := filepath.Join(dir, manifestName)
	if err := os.WriteFile(p, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Take(dir, "u")
	if err == nil {
		err = s.Put("", nil)
	}
	if b, rerr := os.ReadFile(p); err != nil || rerr != nil || string(b) != big {
		t.Errorf("%v %v: %d bytes of %d", err, rerr, len(b), len(big))
	}
}
