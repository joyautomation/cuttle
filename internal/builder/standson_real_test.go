package builder

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// The list of a change's values against the real naut at the pin (CUTTLE_TEST_NAUT, CUTTLE_TEST_NAUT_SRC): when the pin
// moves and naut reads a manifest another way, these fail, and the list isn't wrong unnoticed.

func standsNaut(t *testing.T) (naut, src string) {
	t.Helper()
	naut, src = os.Getenv("CUTTLE_TEST_NAUT"), os.Getenv("CUTTLE_TEST_NAUT_SRC")
	if naut == "" || src == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT and CUTTLE_TEST_NAUT_SRC are not set")
		}
		t.Skip("set CUTTLE_TEST_NAUT and CUTTLE_TEST_NAUT_SRC to hold the list against a real naut")
	}
	return naut, src
}

// tankUnit has a program that writes no tag, so that each keeps the value it starts with.
var tankUnit = map[string]string{
	"main.st": "PROGRAM Main\nVAR x : BOOL; END_VAR\nx := TRUE;\nEND_PROGRAM\n",
	"types.st": "TYPE Pump : STRUCT\n  Run : BOOL;\n  Fault : BOOL;\n  Hz : REAL;\nEND_STRUCT END_TYPE\n" +
		"TYPE Valve : STRUCT\n  Open : BOOL;\nEND_STRUCT END_TYPE\n",
	"nautilus.yaml": `name: tank
tasks: [{ program: main.st, scan: 100ms }]
tag-files: [tags/a.yaml, ./tags/b.yaml]
driver: { type: memory }
tags:
  - &sp { name: HighSP, role: setpoint, init: &high 4.50, unit: m, desc: "High level", min: 0, max: 5 }
  - { <<: *sp, name: HighHighSP, init: 4.8 }
  - { name: AlsoHigh, role: setpoint, init: *high, min: 1 }
  - { name: Hex, role: setpoint, init: 0x10 }
  - { name: Many, role: setpoint, init: 1_000 }
  - { name: Small, role: setpoint, init: 1e-3 }
  - { name: Auto, role: setpoint, init: true }
  - { name: Note, role: state, init: "62" }
  - { name: Level, role: state, init: 2.0, unit: m, desc: "Level of the tank" }
  - { name: Valve1, role: output, init: false }
  - { name: P1, role: state, type: Pump, init: { Run: true, Hz: 12.5 } }
  - { name: Bank, role: state, type: "ARRAY[1..2] OF REAL", init: [1.5, 2.5] }
  - { name: TooHigh, role: state, init: false }
  - { name: TooLow, role: state, init: false }
alarm-files: [al.yaml]
alarms:
  defaults: { priority: low, on-delay: 7s, shelve: false }
  defs:
    - { tag: TooHigh, name: "Too high", priority: high }
    - { id: LOW, tag: TooLow, on-delay: 90s, off-delay: 1m, ack-required: false }
`,
	"tags/a.yaml": "- { name: FromA, role: setpoint, init: -3, unit: \"%\" }\n- { name: Sensor, role: input, init: 1.25 }\n",
	"tags/b.yaml": "- name: FromB\n  role: setpoint\n  init: 0.1\n",
	"al.yaml":     "- { match: { type: Pump, member: Fault }, on-delay: 3s }\n- { id: AUTO, tag: Valve1, priority: medium }\n",
}

// setIn is the value of one key of d as naut's own YAML library reads the text on the card.
func setIn(d declared, key string) any {
	var v any
	if yaml.Unmarshal([]byte(d.sets[key]), &v) != nil { // "%", which the card shows as it is
		return d.sets[key]
	}
	return sameNumbers(v)
}

// sameNumbers has every number as a float64, as JSON has them.
func sameNumbers(v any) any {
	switch x := v.(type) {
	case int:
		return float64(x)
	case []any:
		for i := range x {
			x[i] = sameNumbers(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = sameNumbers(x[k])
		}
	}
	return v
}

func nearly(a, b any) bool {
	x, ok := a.(float64)
	y, ok2 := b.(float64)
	if ok && ok2 {
		return math.Abs(x-y) <= 1e-6*math.Max(1, math.Abs(x))
	}
	if l, ok := a.([]any); ok {
		m, ok := b.([]any)
		return ok && slices.EqualFunc(l, m, nearly)
	}
	return reflect.DeepEqual(a, b)
}

func readDir(dir string) unitValues {
	return readValues(func(name string, _ int64) ([]byte, error) { return os.ReadFile(filepath.Join(dir, name)) })
}

// asRun starts the unit in dir and gives what naut answers at path, once it does.
func asRun(t *testing.T, naut, dir string) func(path string, into any) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command(naut, "run", "-m", "nautilus.yaml")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "NAUTILUS_ADDR="+addr)
	var log strings.Builder
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() { cmd.Process.Kill(); cmd.Wait() }
	t.Cleanup(stop)
	return func(path string, into any) {
		t.Helper()
		var err error
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			var resp *http.Response
			if resp, err = http.Get("http://" + addr + path); err != nil {
				continue
			}
			var b []byte
			b, err = io.ReadAll(resp.Body)
			resp.Body.Close()
			if err == nil && resp.StatusCode == http.StatusOK {
				if err = json.Unmarshal(b, into); err == nil {
					return
				}
			}
			err = fmt.Errorf("%d %s %v", resp.StatusCode, b, err)
		}
		stop()
		t.Fatalf("%s: %v\n%s", path, err, log.String())
	}
}

// parametersMatch holds the setpoints of u against naut's own list of them.
func parametersMatch(t *testing.T, u unitValues, get func(string, any)) int {
	t.Helper()
	var ans struct {
		Parameters []struct {
			Name, Unit, Desc string
			Init             any
			Min, Max         *float64
		}
	}
	get("/api/parameters", &ans)
	mine := map[string]declared{}
	for _, d := range u.rows {
		if d.kind == "setpoint" {
			mine[d.name] = d
		}
	}
	for _, p := range ans.Parameters {
		d, ok := mine[p.Name]
		if !ok {
			t.Errorf("naut has a setpoint %s that the list lacks", p.Name)
			continue
		}
		delete(mine, p.Name)
		bound := func(key string, v *float64) bool {
			return v == nil && d.sets[key] == "" || v != nil && nearly(*v, setIn(d, key))
		}
		unit, _ := setIn(d, "unit").(string)
		if !nearly(p.Init, setIn(d, "init")) || !bound("min", p.Min) || !bound("max", p.Max) || p.Unit != unit || p.Desc != d.desc {
			t.Errorf("naut has %+v, the list %+v", p, d)
		}
	}
	for n, d := range mine {
		if _, whole := setIn(d, "init").(map[string]any); !whole && d.sets["init"] != "" && d.sets["type"] == "" {
			t.Errorf("the list has a setpoint %s that naut lacks", n)
		}
	}
	return len(ans.Parameters)
}

// alarmsMatch holds the alarms of u, with the defaults, against those that naut makes.
func alarmsMatch(t *testing.T, u unitValues, naut, dir string) (listed, made int) {
	t.Helper()
	cmd := exec.Command(naut, "alarms", "list", "-o", "yaml", ".")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("naut alarms list: %v %s", err, out)
	}
	var defs []map[string]any
	if err := yaml.Unmarshal(out, &defs); err != nil {
		t.Fatal(err)
	}
	defaults, ids := declared{}, map[string]map[string]any{}
	for _, d := range defs {
		ids[d["id"].(string)] = d
	}
	for _, d := range u.rows {
		if d.kind == "defaults" {
			defaults = d
		}
	}
	rules := slices.ContainsFunc(u.rows, func(d declared) bool { return d.kind == "rule" })
	for _, d := range u.rows {
		if d.kind != "alarm" {
			continue
		}
		listed++
		is := ids[d.name]
		if is == nil || is["tag"] != setIn(d, "tag") {
			t.Errorf("naut has %v for the alarm %s", is, d.name)
			continue
		}
		delete(ids, d.name)
		for _, k := range []string{"priority", "on-delay", "off-delay", "ack-required", "auto-clear", "shelve", "enable", "suppress-when"} {
			from := d
			if d.sets[k] == "" {
				from = defaults
			}
			want := setIn(from, k)
			if from.sets[k] == "" { // naut's own, which the list doesn't have
				continue
			}
			got := fmt.Sprint(is[k])
			a, err1 := time.ParseDuration(got)
			b, err2 := time.ParseDuration(fmt.Sprint(want))
			if got != fmt.Sprint(want) && (err1 != nil || err2 != nil || a != b) {
				t.Errorf("alarm %s: %s is %s for naut and %v in the list", d.name, k, got, want)
			}
		}
	}
	if len(ids) > 0 && !rules {
		t.Errorf("naut makes alarms that nothing on the list stands for: %v", slices.Sorted(maps.Keys(ids)))
	}
	return listed, len(ids)
}

func TestStandsOnAsNautReadsIt(t *testing.T) {
	naut, _ := standsNaut(t)
	dir := t.TempDir()
	for n, s := range tankUnit {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, n)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	u := readDir(dir)
	if len(u.notes) != 0 || len(u.parts) != 0 {
		t.Fatalf("not read: %q %v", u.notes, u.parts)
	}
	get := asRun(t, naut, dir)
	if n := parametersMatch(t, u, get); n != 9 {
		t.Errorf("%d setpoints", n)
	}
	var state struct{ Tags map[string]any }
	get("/api/state", &state)
	var meta struct {
		Tags map[string]struct{ Unit, Desc string }
	}
	get("/api/meta", &meta)
	for _, d := range u.rows {
		if !roles[d.kind] {
			continue
		}
		if m := meta.Tags[d.name]; m.Unit != d.sets["unit"] || m.Desc != d.desc {
			t.Errorf("%s: unit and description are %+v for naut, and %q and %q in the list", d.name, m, d.sets["unit"], d.desc)
		}
		now, ok := state.Tags[d.name]
		want := setIn(d, "init")
		if set, whole := want.(map[string]any); whole {
			is, _ := now.(map[string]any)
			for k, v := range set {
				if !nearly(is[k], v) {
					t.Errorf("%s.%s starts at %v, and at %v in the list", d.name, k, is[k], v)
				}
			}
		} else if !ok || !nearly(now, want) {
			t.Errorf("%s starts at %#v, and at %#v in the list", d.name, now, want)
		}
		delete(state.Tags, d.name)
	}
	if len(state.Tags) != 0 {
		t.Errorf("tags that the list lacks: %v", state.Tags)
	}
	if listed, made := alarmsMatch(t, u, naut, dir); listed != 3 || made != 1 {
		t.Errorf("%d alarms listed, %d made by the rule", listed, made)
	}

	// naut has no overriding: a tag that is there twice is refused, so none of the two can hide the other.
	f := filepath.Join(dir, "tags/a.yaml")
	if err := os.WriteFile(f, []byte(tankUnit["tags/a.yaml"]+"- { name: HIGHSP, role: setpoint, init: 1 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(naut, "check", ".")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "HIGHSP") {
		t.Errorf("naut takes a tag that is there twice: %v %s", err, out)
	}
}

// The tuning file wins over the delay of the alarm itself, whatever the file is called and wherever it is; the
// list says that there is one, and names it when it changes.
func TestStandsOnAndTheTuningFile(t *testing.T) {
	naut, _ := standsNaut(t)
	const file = "tests/tune.md"
	unit := func(delay, tuned string) map[string]string {
		u := maps.Clone(tankUnit)
		u["nautilus.yaml"] = strings.Replace(strings.Replace(u["nautilus.yaml"], "on-delay: 90s", "on-delay: "+delay, 1), "alarms:\n", "alarms:\n  tuning: "+file+"\n", 1)
		u[file] = "tuning: [{ id: LOW, on-delay: " + tuned + ", why: it bounces }]\n"
		return u
	}
	was := unit("90s", "30s")
	for name, c := range map[string]struct {
		is        map[string]string
		runs, say string
	}{
		"the alarm changes": {unit("10s", "30s"), "30s", `The unit has an alarm tuning file, "` + file + `".`},
		"the file changes":  {unit("90s", "2m"), "2m0s", `New or changed files that aren't read for this list: "` + file + `".`},
	} {
		dir := t.TempDir()
		for n, s := range c.is {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, n)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(naut, "alarms", "list", "-o", "yaml", ".")
		cmd.Dir = dir
		out, err := cmd.Output()
		var defs []map[string]any
		if err != nil || yaml.Unmarshal(out, &defs) != nil {
			t.Fatalf("%s: %v %s", name, err, out)
		}
		i := slices.IndexFunc(defs, func(d map[string]any) bool { return d["id"] == "LOW" })
		if i < 0 || fmt.Sprint(defs[i]["on-delay"]) != c.runs {
			t.Errorf("%s: naut has %v", name, defs)
		}
		if got := stands(t, was, c.is); len(got) != 1 || !strings.Contains(strings.Join(got[0].Unread, "\n"), c.say) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// naut's own example, with an I/O list whose tags the list doesn't have, and says so.
func TestStandsOnOfNautsExample(t *testing.T) {
	naut, src := standsNaut(t)
	dir := filepath.Join(t.TempDir(), "lift-station")
	if err := os.CopyFS(dir, os.DirFS(filepath.Join(src, "examples", "lift-station"))); err != nil {
		t.Fatal(err)
	}
	u := readDir(dir)
	if len(u.notes) != 0 || u.parts["io-list"] == "" {
		t.Errorf("notes %q, parts %v", u.notes, u.parts)
	}
	if n := parametersMatch(t, u, asRun(t, naut, dir)); n < 10 {
		t.Errorf("%d setpoints", n)
	}
	if listed, _ := alarmsMatch(t, u, naut, dir); listed < 5 {
		t.Errorf("%d alarms", listed)
	}
}

// Every key that naut's manifest has is settled here, or on this list of those that the card names as not
// read. A new one fails this test, so that somebody decides; until then the card names it.
func TestStandsOnKnowsNautsKeys(t *testing.T) {
	_, src := standsNaut(t)
	b, err := os.ReadFile(filepath.Join(src, "tools", "vscode-iec", "schemas", "nautilus.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	type object struct{ Properties map[string]json.RawMessage }
	var s struct {
		object
		Definitions map[string]object
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what  string
		has   map[string]json.RawMessage
		knows map[string]bool
		named string
	}{
		{"manifest", s.Properties, settled, "plant io-list wirings instances wiring-files tag-meta device-commands devices channels parameters substitutes target"},
		{"alarms", s.Definitions["alarms"].Properties, settledAlarms, "tuning"},
		// The list has every key of a tag and an alarm but those that only tell.
		{"tag", s.Definitions["tag"].Properties, told, "role type init unit alias retain logix min max"},
		{"alarm", s.Definitions["alarm"].Properties, told, "tag class site area priority on-delay off-delay ack-required auto-clear shelve enable suppress-when"},
		{"alarm-rule", s.Definitions["alarm-rule"].Properties, told, "match class site area priority on-delay off-delay ack-required auto-clear shelve enable suppress-when"},
		{"alarm-defaults", s.Definitions["alarm-defaults"].Properties, told, "class site area priority on-delay off-delay ack-required auto-clear shelve enable"},
	} {
		if len(c.has) < 5 {
			t.Errorf("%s: the schema has %d keys", c.what, len(c.has))
		}
		var unknown []string
		for _, k := range slices.Sorted(maps.Keys(c.has)) {
			if !c.knows[k] {
				unknown = append(unknown, k)
				if standsRank(k) == len(standsOrder) && c.what != "manifest" && c.what != "alarms" {
					t.Errorf("%s: %q isn't in standsOrder, so a made-up key can push it off the card", c.what, k)
				}
			}
		}
		if want := slices.Sorted(maps.Keys(words(c.named))); !slices.Equal(unknown, want) {
			t.Errorf("%s: naut has %q beside what the list knows, and not %q: does the list of a change's values miss anything?", c.what, unknown, want)
		}
	}
}
