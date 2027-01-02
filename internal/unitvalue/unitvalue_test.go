package unitvalue

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/reef/internal/yamlfile"
)

const tank = `# the tank
name: tank
tag-files: [tags/level.yaml]
tags:
  - {name: LevelSP, role: setpoint, init: 50.0, min: 0, max: 100, unit: "%", desc: "Start – level"} # ° keep
  - name: Pumps
    role: Setpoint
    init: 2   # of 3
  - { name: Auto, role: setpoint, init: true }
  - { name: Level, role: input, init: 1 }
alarms:
  defaults: { on-delay: 5s }
  defs:
    - id: high
      tag: LevelHigh
      name: Level high
      on-delay: 1m30s
      off-delay: 0s
    - { tag: LevelLow, off-delay: 2s }
  rules:
    - { match: { type: AnalogInput }, on-delay: 7s }
`

const level = "- name: Lag\r\n  role: setpoint\r\n  init: -1.5\r\n  max: 3\r\n"

func unit(files map[string]string) Get {
	return func(name string, most int64) ([]byte, error) {
		s, ok := files[name]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return []byte(s), nil
	}
}

func of(manifest string) Get { return unit(map[string]string{Manifest: manifest}) }

func TestReadListsWhatCanBeSet(t *testing.T) {
	l := Read(unit(map[string]string{Manifest: tank, "tags/level.yaml": level}))
	var got []string
	for _, v := range l.Values {
		s := fmt.Sprintf("%s %s %s %s", v.File, v.ID, v.Type, v.Now)
		if v.Min != nil {
			s += fmt.Sprint(" from ", *v.Min)
		}
		if v.Max != nil {
			s += fmt.Sprint(" to ", *v.Max)
		}
		got = append(got, s)
	}
	want := []string{
		"tags/level.yaml setpoint/LAG/init number -1.5 to 3",
		"tags/level.yaml setpoint/LAG/max number 3",
		"nautilus.yaml setpoint/LEVELSP/init number 50.0 from 0 to 100",
		"nautilus.yaml setpoint/LEVELSP/min number 0",
		"nautilus.yaml setpoint/LEVELSP/max number 100",
		"nautilus.yaml setpoint/PUMPS/init integer 2",
		"nautilus.yaml setpoint/AUTO/init switch true",
		"nautilus.yaml defaults//on-delay time 5s",
		"nautilus.yaml alarm/high/on-delay time 1m30s",
		"nautilus.yaml alarm/high/off-delay time 0s",
		"nautilus.yaml alarm/LevelLow/off-delay time 2s",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(l.Skips) != 0 {
		t.Errorf("skipped: %v", l.Skips)
	}
	if v, _ := l.Find("setpoint/LEVELSP/init"); v.Unit != "%" || v.Desc != "Start – level" || v.Name != "LevelSP" {
		t.Errorf("%+v", v)
	}
}

func TestSetChangesThoseBytesAndNoOther(t *testing.T) {
	l := Read(unit(map[string]string{Manifest: tank, "tags/level.yaml": level}))
	got, err := l.Set(map[string]string{
		"setpoint/LEVELSP/init": "62.5", "setpoint/LEVELSP/min": "0.5", "setpoint/PUMPS/init": "13", "setpoint/AUTO/init": "false",
		"alarm/high/on-delay": "45s", "alarm/high/off-delay": "1s", "defaults//on-delay": "0s", "setpoint/LAG/init": "3", "alarm/LevelLow/off-delay": "2s",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := tank
	for _, r := range [][2]string{{"init: 50.0, min: 0,", "init: 62.5, min: 0.5,"}, {"init: 2 ", "init: 13 "}, {"init: true", "init: false"},
		{"1m30s", "45s"}, {"off-delay: 0s", "off-delay: 1s"}, {"on-delay: 5s", "on-delay: 0s"}} {
		if strings.Count(want, r[0]) != 1 {
			t.Fatal(r)
		}
		want = strings.Replace(want, r[0], r[1], 1)
	}
	if string(got[Manifest]) != want {
		t.Errorf("got\n%s", got[Manifest])
	}
	if s := strings.Replace(level, "-1.5", "3.0", 1); string(got["tags/level.yaml"]) != s { // it stays a number with decimals
		t.Errorf("got %q, want %q", got["tags/level.yaml"], s)
	}
	if got, err := l.Set(map[string]string{"setpoint/PUMPS/init": "2"}); err != nil || len(got) != 0 {
		t.Errorf("the value that it has: %v %v", got, err)
	}
}

func TestSetRefuses(t *testing.T) {
	l := Read(unit(map[string]string{Manifest: tank, "tags/level.yaml": level}))
	for _, c := range []struct {
		to   map[string]string
		want string
	}{
		{map[string]string{"setpoint/LEVELSP/init": "100.1"}, `100.1 is above the max of "LevelSP", 100`},
		{map[string]string{"setpoint/LEVELSP/init": "-1"}, `-1.0 is below the min of "LevelSP", 0`},
		{map[string]string{"setpoint/LEVELSP/max": "49"}, `50.0 is above the max of "LevelSP", 49`},
		{map[string]string{"setpoint/LEVELSP/min": "101"}, `the min of "LevelSP" would be above its max`},
		{map[string]string{"setpoint/PUMPS/init": "2.5"}, "takes a whole number"},
		{map[string]string{"setpoint/PUMPS/init": "010"}, "takes a whole number"},
		{map[string]string{"setpoint/PUMPS/init": "9223372036854775808"}, "takes a whole number"},
		{map[string]string{"setpoint/AUTO/init": "yes"}, "takes true or false"},
		{map[string]string{"alarm/high/on-delay": "-5s"}, "takes a time"},
		{map[string]string{"alarm/high/on-delay": "5"}, "takes a time"},
		{map[string]string{"setpoint/LEVEL/init": "1"}, "no such value"},
		{map[string]string{"setpoint/LEVELSP/role": "state"}, "no such value"},
		{map[string]string{"setpoint/PUMPS/init": "3", "setpoint/AUTO/init": "x"}, "takes true or false"},
	} {
		if got, err := l.Set(c.to); err == nil || !strings.Contains(err.Error(), c.want) || got != nil {
			t.Errorf("%v: %v, %v; want %q", c.to, got, err, c.want)
		}
	}
	for _, bad := range []string{"", " 1", "1 ", "1\n", "1e3", "0x10", "NaN", ".inf", "1_0", "+1", "1.", ".5", "1, max: 9", "1 # x", "1.5\n- {}", strings.Repeat("9", 400), "&a 1", "!!str 1"} {
		if got, err := l.Set(map[string]string{"setpoint/LEVELSP/init": bad}); err == nil {
			t.Errorf("%q: %s", bad, got)
		}
	}
	// Both at once: what counts is how they are after it.
	if _, err := l.Set(map[string]string{"setpoint/LEVELSP/init": "150", "setpoint/LEVELSP/max": "200"}); err != nil {
		t.Error(err)
	}
	if _, err := l.Set(map[string]string{"setpoint/LEVEL/init": "1"}); !errors.Is(err, ErrNoValue) {
		t.Error(err)
	}
}

// What it can't be sure of isn't offered, and the reason is told.
func TestReadLeavesOut(t *testing.T) {
	sp := func(rest string) string { return "tags:\n- {name: A, role: setpoint, " + rest + "}\n" }
	for name, c := range map[string]struct{ manifest, why string }{
		"an anchor":          {"x: &a 1\n" + sp("init: 1"), "anchors"},
		"an alias":           {"x: &a 1\n" + sp("init: *a"), "anchors"},
		"a merge":            {"x: {<<: {a: 1}}\n" + sp("init: 1"), "anchors"},
		"a second document":  {sp("init: 1") + "---\nx: 1\n", "more than one YAML document"},
		"a key twice":        {sp("init: 1, init: 2"), "the same key twice"},
		"tags twice":         {sp("init: 1") + sp("init: 2"), "the same key twice"},
		"a name twice":       {sp("init: 1") + "- {name: a, role: state, init: 2}\n", "more than once"},
		"quotes":             {sp(`init: "1"`), "a text"},
		"a tag of YAML's":    {sp("init: !!float 1"), "a tag of YAML's"},
		"another base":       {sp("init: 0x10"), "no plain number"},
		"an octal":           {sp("init: 010"), "no plain number"},
		"an exponent":        {sp("init: 1e3"), "no plain number"},
		"a word":             {sp("init: abc"), "no plain number"},
		"parts":              {sp("init: {a: 1}"), "it has parts"},
		"a limit that isn't": {sp("init: 1, max: 1e3"), "its max: it is no plain number"},
		"a limit of a word":  {sp("init: 1, max: true"), "its max: it is no number"},
		"init with limits":   {sp("init: 1e1, max: 30"), "its init"},
		"not UTF-8":          {sp("init: 1") + "# \xff\n", "UTF-8"},
		"nothing":            {"", "it is empty"},
		"a list":             {"- 1\n", "no manifest"},
		"tags that are none": {"tags: 3\n", "tags is no list"},
		"a tuning file":      {"alarms: {tuning: t.yaml, defs: [{id: a, on-delay: 5s}]}\n", "can replace it"},
		"a delay in quotes":  {"alarms: {defs: [{id: a, on-delay: '5s'}]}\n", "plain time"},
		"a file outside":     {"tag-files: [../x.yaml]\n", "no file of the unit"},
		"a file that isn't":  {"tag-files: [x.yaml]\n", "it isn't there"},
		"a name in quotes":   {"tags: [{name: 'A', role: setpoint, init: 1}]\n", "its name is in quotes"},
		"a binary name":      {"tags: [{name: !!binary QQ==, role: setpoint, init: 1}]\n", "its name is in quotes or has a tag"},
		"a hidden character": {"tags: [{name: A\u202e, role: setpoint, init: 1}]\n", "can't be seen"},
		"an odd space":       {"alarms: {defs: [{tag: a\u00a0, on-delay: 1s}]}\n", "can't be seen"},
		"a long name":        {"tags: [{name: " + strings.Repeat("é", 61) + ", role: setpoint, init: 1}]\n", "too long"},
		"a binary key":       {"tags: [{name: A, role: setpoint, init: 1, !!binary aW5pdA==: 5}]\n", "no plain word"},
		"a row that is none": {sp("init: 1") + "- 5\n", "no tag and no alarm"},
		"True":               {sp("init: True"), "no plain number"},
		"minus zero":         {sp("init: -0"), "no plain number"},
		"a long number":      {sp("init: 0." + strings.Repeat("1", 40)), "too long"},
		"a delay of a word":  {"alarms: {defs: [{id: a, on-delay: soon}]}\n", "plain time"},
		"itself":             {"tag-files: [./nautilus.yaml]\n", "named more than once"},
	} {
		l := Read(of(c.manifest))
		if len(l.Values) != 0 {
			t.Errorf("%s: offered %+v", name, l.Values)
		}
		if len(l.Skips) == 0 || !strings.Contains(l.Skips[0].Why, c.why) {
			t.Errorf("%s: %v, want %q", name, l.Skips, c.why)
		}
	}
	utf16 := "\xff\xfe" // which YAML reads too
	for _, c := range sp("init: 1") {
		utf16 += string([]byte{byte(c), 0})
	}
	if l := Read(of(utf16)); len(l.Values) != 0 || len(l.Skips) != 1 || l.Skips[0].Why != "it isn't UTF-8" {
		t.Errorf("UTF-16: %+v", l)
	}
	if l := Read(unit(nil)); len(l.Values) != 0 || len(l.Skips) != 1 {
		t.Errorf("no manifest: %+v", l)
	}
}

func TestReadHasBounds(t *testing.T) {
	many := strings.Repeat("- {name: A, role: state, init: 1}\n", maxRows)
	// A file that isn't read to its end offers nothing: what follows could say otherwise.
	l := Read(of("alarms: {defaults: {on-delay: 5s}}\ntags:\n- {name: B, role: setpoint, init: 1}\n" + many + "- {name: b, role: setpoint, init: 1}\n"))
	if len(l.Values) != 0 || len(l.Skips) != 1 || !strings.Contains(l.Skips[0].Why, "more than 20000") {
		t.Errorf("rows: %d values, %v", len(l.Values), l.Skips)
	}
	files := map[string]string{Manifest: "tag-files:\n"}
	for i := range 70 {
		files[Manifest] += fmt.Sprintf("- f%d.yaml\n", i)
		if i < 60 {
			files[fmt.Sprintf("f%d.yaml", i)] = fmt.Sprintf("- {name: T%d, role: setpoint, init: 1}\n", i)
		}
	}
	if l = Read(unit(files)); len(l.Values) != maxFiles {
		t.Errorf("files: %d values, %v", len(l.Values), l.Skips)
	}
	big := map[string]string{Manifest: "tag-files: [a.yaml, b.yaml]\n", "a.yaml": "# " + strings.Repeat("x", maxBytes-10) + "\n[]\n", "b.yaml": "- {name: B, role: setpoint, init: 1}\n"}
	if l = Read(unit(big)); len(l.Values) != 0 || len(l.Skips) == 0 {
		t.Errorf("bytes: %+v %v", l.Values, l.Skips)
	}
	var skips strings.Builder
	for i := range 80 {
		fmt.Fprintf(&skips, "- {name: T%d, role: setpoint, init: x}\n", i)
	}
	if l = Read(of("tags:\n" + skips.String())); len(l.Skips) != maxSkips || l.More != 80-maxSkips {
		t.Errorf("skips: %d and %d more", len(l.Skips), l.More)
	}
	// A look for each value from the start of the file took hundreds of times as long as it takes to parse it.
	rows := func(sep string) string {
		var b strings.Builder
		for i := range 1000 {
			fmt.Fprintf(&b, "%s{name: A%d, role: setpoint, init: 1, min: 0, max: 2}", sep, i)
		}
		return b.String()
	}
	for name, data := range map[string]string{
		"one line":    "{x: \"" + strings.Repeat("x", 5<<19) + "\", tags: [" + rows(",")[1:] + "]}\n",
		"empty lines": "tags:\n" + strings.Repeat("\n", 600000) + rows("\n- ")[1:] + "\n",
	} {
		begin := time.Now()
		if err := yamlfile.Check([]byte(data)); err != nil {
			t.Fatal(err)
		}
		parse := time.Since(begin)
		begin = time.Now()
		l := Read(of(data))
		to := map[string]string{}
		for _, v := range l.Values {
			if v.Key == "init" {
				to[v.ID] = "2"
			}
		}
		if out, err := l.Set(to); err != nil || len(to) != 1000 || strings.Count(string(out[Manifest]), "init: 2") != 1000 {
			t.Errorf("%s: %d values, %d set, %v", name, len(l.Values), len(to), err)
		}
		d := time.Since(begin)
		t.Logf("%s: %s, and %s to parse it", name, d, parse)
		if d > 40*parse+time.Second {
			t.Errorf("%s took %s, and %s to parse it", name, d, parse)
		}
	}
	begin := time.Now()
	Read(of("tags: " + strings.Repeat("[", 100000)))
	Read(of(strings.Repeat("a: {", 50000)))
	if d := time.Since(begin); d > 20*time.Second {
		t.Errorf("deep files took %s", d)
	}
}

// differ counts the places where two decoded files aren't the same.
func differ(a, b any) int {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return 1000
		}
		n := 0
		for _, k := range slices.Sorted(maps.Keys(x)) {
			if _, ok := y[k]; !ok {
				return 1000
			}
			n += differ(x[k], y[k])
		}
		return n
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return 1000
		}
		n := 0
		for i := range x {
			n += differ(x[i], y[i])
		}
		return n
	case float64:
		if y, ok := b.(float64); ok && math.IsNaN(x) && math.IsNaN(y) {
			return 0
		}
	}
	if reflect.DeepEqual(a, b) {
		return 0
	}
	return 1
}

// setSeveral sets those of the first 16 values that pick has, in one call, and holds the result to one change
// after the other from the file's end.
func setSeveral(t *testing.T, l *List, data []byte, pick uint16) {
	to := map[string]string{}
	var vs []Value
	for i, v := range l.Values {
		if i == 16 || pick&(1<<i) == 0 {
			continue
		}
		new := map[Type]string{Switch: "false", Time: "1h2m3s", Integer: "5", Number: "5.25"}[v.Type]
		switch v.Key {
		case "min":
			new = "-99.5"
		case "max":
			new = "1234567.0"
		}
		to[v.ID], vs = new, append(vs, v)
	}
	out, err := l.Set(to)
	if err != nil || len(out) == 0 { // a limit that wasn't picked can refuse them
		return
	}
	slices.SortFunc(vs, func(a, b Value) int { return cmp.Compare(b.off, a.off) })
	want := string(data)
	for _, v := range vs {
		want = want[:v.off] + to[v.ID] + want[v.off+len(v.Now):]
	}
	if got := string(out[Manifest]); got != want {
		t.Fatalf("%v:\n%s\nwant\n%s", to, got, want)
	}
}

// Whatever the file: each value that is offered can be set, one place of the file changes and
// that one is the value.
func FuzzSet(f *testing.F) {
	for _, s := range []string{tank, level, "tags: [{name: A, role: setpoint, init: 1}]", "tags:\n- name: A\n  role: setpoint\n  init: 1 # 1\n  min: 1\n  max: 1\n",
		"\uFEFFtags: [{name: A, role: setpoint, init: 1}]\n", "tags:\r- {name: é, role: setpoint, init: 1}\r", "a: |\n  init: 1\ntags: [{\"name\": \"A\", \"role\": \"setpoint\", \"init\": 1}]",
		"a: \"\u2028\"\ntags: [{name: A, role: setpoint, init: 1}]", "a: \u0085\ntags: [{name: A, role: setpoint, init: 1.5}]", "tags:\n- ? init\n  : 1\n  name: A\n  role: setpoint\n"} {
		f.Add([]byte(s), "7", uint16(0xffff))
		f.Add([]byte(s), "1, x: 2", uint16(0x5555))
		f.Add([]byte(s), "9223372036854775808", uint16(0xaaaa))
		f.Add([]byte(s), strings.Repeat("9", 32), uint16(0xfff6))
	}
	f.Fuzz(func(t *testing.T, data []byte, to string, pick uint16) {
		l := Read(func(name string, most int64) ([]byte, error) {
			if name != Manifest {
				return nil, fs.ErrNotExist
			}
			return data, nil
		})
		setSeveral(t, l, data, pick)
		for i, v := range l.Values {
			if i == 20 {
				return
			}
			tos := []string{to}
			switch v.Type {
			case Switch:
				tos = append(tos, map[string]string{"true": "false", "false": "true"}[v.Now])
			case Time:
				tos = append(tos, v.Now+"1ms")
			default:
				tos = append(tos, v.Now+"1")
			}
			for _, to := range tos {
				out, err := l.Set(map[string]string{v.ID: to})
				if err != nil || len(out) == 0 {
					if len(out) != 0 {
						t.Fatal("an error and files")
					}
					continue
				}
				got := out[Manifest]
				now := Read(func(string, int64) ([]byte, error) { return got, nil })
				w, ok := now.Find(v.ID)
				if !ok || w.Now != to && w.Now != to+".0" || len(now.Values) != len(l.Values) {
					t.Fatalf("%s set to %q reads %q of\n%s", v.ID, to, w.Now, got)
				}
				// The bytes before and after that one text are the old ones.
				if len(got) != len(data)-len(v.Now)+len(w.Now) {
					t.Fatalf("%s : %d bytes became %d", v.ID, len(data), len(got))
				}
				at := v.off
				if string(got[:at]) != string(data[:at]) || string(got[at+len(w.Now):]) != string(data[at+len(v.Now):]) {
					t.Fatalf("%s: other bytes changed:\n%s", v.ID, got)
				}
				var any1, any2 map[string]any
				if yaml.Unmarshal(data, &any1) == nil && yaml.Unmarshal(got, &any2) == nil {
					if n := differ(any1, any2); n > 1 {
						t.Fatalf("%s: %d values changed:\n%s", v.ID, n, got)
					}
				} else if yaml.Unmarshal(data, &any1) == nil {
					t.Fatalf("the file no longer reads:\n%s", got)
				}
			}
		}
	})
}

// naut itself has the new values: its controller starts with them, its alarms wait as long, and it
// holds an init to the new limit.
func TestRealNautHasWhatSetWrote(t *testing.T) {
	naut, example := os.Getenv("REEF_TEST_NAUT"), os.Getenv("REEF_TEST_HMI_UNIT")
	if naut == "" || example == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: REEF_TEST_NAUT or REEF_TEST_HMI_UNIT is not set")
		}
		t.Skip("REEF_TEST_NAUT or REEF_TEST_HMI_UNIT is not set")
	}
	dir := t.TempDir()
	put := func(name string, data []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) (string, error) {
		b, err := exec.Command(naut, args...).CombinedOutput()
		return string(b), err
	}
	files := map[string]string{"tags/level.yaml": level, Manifest: `name: tank
tasks:
  - { name: main, program: main.st, scan: 100ms }
tag-files: [tags/level.yaml]
tags:
  - { name: LevelSP, role: setpoint, init: 50.0, min: 0, max: 100, desc: "Start – level" }
  - { name: Pumps, role: setpoint, init: 2 }
  - { name: Auto, role: setpoint, init: true }
  - { name: LevelHigh, role: state, init: false }
  - { name: LevelLow, role: state, init: false }
alarms:
  defaults: { priority: high, on-delay: 5s }
  defs:
    - { id: high, tag: LevelHigh, name: Level high, on-delay: 1m30s }
    - { tag: LevelLow, name: Level low, off-delay: 2s }
`}
	put("main.st", []byte("PROGRAM main\nVAR_EXTERNAL\n  LevelSP : REAL;\n  LevelHigh : BOOL;\nEND_VAR\nLevelHigh := LevelSP > 1000.0;\nEND_PROGRAM\n"))
	for name, s := range files {
		put(name, []byte(s))
	}
	put("tank_test.yaml", []byte("tests:\n  - name: starts with them\n    steps:\n      - advance: 100ms\n        expect: { LevelSP: 62.0, Pumps: 13, Auto: false, Lag: -0.25 }\n"))
	if out, err := run("check", dir); err != nil {
		t.Fatalf("before the change: %v\n%s", err, out)
	}
	out, err := run("test", dir)
	for _, name := range []string{"LevelSP", "Pumps", "Auto", "Lag"} {
		if err == nil || !strings.Contains(out, name) {
			t.Errorf("before the change naut test says nothing of %s: %v\n%s", name, err, out)
		}
	}
	set, err := Read(unit(files)).Set(map[string]string{
		"setpoint/LEVELSP/init": "62", "setpoint/LEVELSP/max": "62.5", "setpoint/PUMPS/init": "13", "setpoint/AUTO/init": "false", "setpoint/LAG/init": "-0.25",
		"defaults//on-delay": "7s", "alarm/high/on-delay": "45s", "alarm/LevelLow/off-delay": "3s",
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range set {
		put(name, data)
	}
	if out, err := run("check", dir); err != nil {
		t.Errorf("naut check: %v\n%s", err, out)
	}
	if out, err := run("test", dir); err != nil || !strings.Contains(out, "starts with them") {
		t.Errorf("naut test: %v\n%s", err, out)
	}
	out, err = run("alarms", "list", "-o", "yaml", dir)
	t.Logf("%s", out)
	for _, want := range []string{"on-delay: 45s", "on-delay: 7s", "off-delay: 3s"} {
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("naut alarms list has no %q: %v\n%s", want, err, out)
		}
	}
	put(Manifest, []byte(strings.Replace(string(set[Manifest]), "init: 62.0", "init: 62.6", 1)))
	if out, err := run("check", dir); err == nil || !strings.Contains(out, "62.5") {
		t.Errorf("naut doesn't hold the init to the new max: %v\n%s", err, out)
	}

	// Each value of a whole unit can be set by itself.
	l := Read(func(name string, _ int64) ([]byte, error) {
		return os.ReadFile(filepath.Join(example, filepath.FromSlash(name)))
	})
	if len(l.Values) < 20 || len(l.Skips) != 0 {
		t.Errorf("the example has %d values, and left out: %v", len(l.Values), l.Skips)
	}
	for _, v := range l.Values {
		to := v.Now
		switch {
		case v.Type == Switch:
			to = map[string]string{"true": "false", "false": "true"}[v.Now]
		case v.Type == Time:
			to = "42s"
		case v.Key == "min":
			to = "-1"
		case v.Key == "max":
			to = "1" + v.Now
		case v.Max != nil && v.Type == Integer:
			to = fmt.Sprint(int(*v.Max))
		case v.Max != nil:
			to = fmt.Sprintf("%.1f", *v.Max)
		}
		if out, err := l.Set(map[string]string{v.ID: to}); err != nil || len(out) != 1 && to != v.Now {
			t.Errorf("%s from %s to %s: %d files, %v", v.ID, v.Now, to, len(out), err)
		}
	}
}

// YAML counts characters, and breaks lines at more than \n. The value is found or not offered.
func TestThePlaceOfAValue(t *testing.T) {
	const row = "{name: A, desc: \"é–水🌊\", max: 11, role: setpoint, init: 1, min: 0}"
	for name, c := range map[string]struct {
		before string
		found  bool
	}{
		"characters of many bytes": {"tags:\n- ", true},
		"a byte order mark":        {"\uFEFFtags:\n- ", true},
		"lines that end in \\r\\n": {"# é\r\ntags:\r\n- ", true},
		"lines that end in \\r":    {"# 1\rtags:\r- ", false},
		"a line separator":         {"x: \"a\u2028b\"\ntags:\n- ", false},
		"a next line":              {"# a\u0085tags:\n- ", false},
	} {
		// With text after it, so that a wrong place is one in the file too.
		data := c.before + row + "\n" + strings.Repeat("# "+strings.Repeat("1", 80)+"\n", 3)
		l := Read(of(data))
		if !c.found {
			if len(l.Values) != 0 || len(l.Skips) == 0 || !strings.Contains(l.Skips[0].Why, "line breaks") {
				t.Errorf("%s: %+v, %v", name, l.Values, l.Skips)
			}
			continue
		}
		got, err := l.Set(map[string]string{"setpoint/A/init": "2"})
		if want := strings.Replace(data, "init: 1,", "init: 2,", 1); err != nil || string(got[Manifest]) != want {
			t.Errorf("%s: %q, %v, left out: %v", name, got[Manifest], err, l.Skips)
		}
	}
}

// The last check sees any other change, should the writer ever make one.
func TestSameButSeesEveryOtherChange(t *testing.T) {
	read := func(s string) *yaml.Node {
		var n yaml.Node
		if err := yaml.Unmarshal([]byte(s), &n); err != nil {
			t.Fatal(err)
		}
		return &n
	}
	a := read("a: 1 # x\nb: [1, k]\n")
	want := map[*yaml.Node]string{a.Content[0].Content[1]: "2"}
	if !sameBut(a, read("a: 2 # x\nb: [1, k]\n"), want) {
		t.Error("the change that was asked for")
	}
	for _, s := range []string{"a: 1 # x\nb: [1, k]\n", "a: 3 # x\nb: [1, k]\n", "a: 2 # y\nb: [1, k]\n", "a: 2 # x\nb: [2, k]\n", "a: 2 # x\nb: [1, k, 1]\n",
		"a: 2 # x\nc: [1, k]\n", "a: 2 # x\nb: [1, \"k\"]\n", "a: 2 # x\nb: [1, k]\nc: 1\n", "a: \"2\" # x\nb: [1, k]\n"} {
		if sameBut(a, read(s), want) {
			t.Errorf("not seen: %q", s)
		}
	}
}

// A value whose place isn't found takes its tag's others with it. Else the limit that it is would count for
// nobody, and Set would write what naut refuses.
func TestNoValueOfASetpointWithoutTheOthers(t *testing.T) {
	for _, data := range []string{
		"\uFEFFtags: [{name: A, role: setpoint, min: 5,\n init: 7, max: 9}]\n",
		"\uFEFFtags: [{name: A, role: setpoint, init: 7,\n min: 5, max: 9}]\n",
		"tags: [{name: A, role: setpoint, init: 7, min: ! 5}]\n",
		"tags: [{name: A, role: setpoint, init: ! 7, min: 5, max: 9}]\n",
	} {
		if l := Read(of(data)); len(l.Values) != 0 || len(l.Skips) != 1 || l.Skips[0] != (Skip{Manifest, "A", "one of its values can't be found in the text"}) {
			t.Errorf("%q: %+v, %v", data, l.Values, l.Skips)
		}
	}
	files := map[string]string{Manifest: "tag-files: [t.yaml]\n", "t.yaml": "\uFEFF- min: 5\n  name: A\n  role: setpoint\n  init: 7\n- {name: B, role: setpoint, init: 1}\n"}
	if l := Read(unit(files)); len(l.Values) != 1 || l.Values[0].Name != "B" || len(l.Skips) != 1 {
		t.Errorf("a tag file: %+v, %v", l.Values, l.Skips)
	}
}

// Should a place ever be wrong, the second reading refuses what was written there.
func TestAWrongPlaceIsNotWritten(t *testing.T) {
	l := Read(of("tags:\n- {name: A, role: setpoint, init: 1}\n- {name: B, role: setpoint, init: 1}\n# 1\n"))
	a, b := l.byID["setpoint/A/init"], l.byID["setpoint/B/init"]
	right := l.Values[a].off
	for _, off := range []int{l.Values[b].off, len(l.files[Manifest].data) - 2} {
		l.Values[a].off = off
		if out, err := l.Set(map[string]string{"setpoint/A/init": "2"}); err == nil || out != nil {
			t.Errorf("at %d: %s", off, out)
		}
	}
	l.Values[a].off = right
	if _, err := l.Set(map[string]string{"setpoint/A/init": "2"}); err != nil {
		t.Error(err)
	}
}

func TestRulesAreNotOffered(t *testing.T) {
	l := Read(unit(map[string]string{Manifest: "alarm-files: [a.yaml]\nalarms: {defs: [{id: d, match: {type: X}, on-delay: 1s}], rules: [{id: r, on-delay: 1s}]}\n",
		"a.yaml": "- {tag: T, match: {type: X}, on-delay: 1s}\n- {tag: U, on-delay: 1s}\n"}))
	if len(l.Values) != 1 || l.Values[0].Name != "U" {
		t.Errorf("%+v", l.Values)
	}
}

// A list is stale when any file that it was read from has changed, also one that offers nothing.
func TestSum(t *testing.T) {
	files := map[string]string{Manifest: "tag-files: [t.yaml, u.yaml, gone.yaml]\nalarm-files: [a.yaml]\n",
		"t.yaml": "- {name: A, role: setpoint, init: 1}\n", "u.yaml": "- {name: B, role: state, init: 1}\n", "a.yaml": "- {tag: T, on-delay: 1s}\n"}
	l := Read(unit(files))
	if len(l.Values) != 2 || len(l.files) != 2 {
		t.Fatalf("%+v, %d files kept", l.Values, len(l.files))
	}
	if again := Read(unit(files)); again.Sum() != l.Sum() || len(l.Sum()) != 64 {
		t.Errorf("the same files: %q, then %q", l.Sum(), again.Sum())
	}
	for what, c := range map[string]struct {
		file, text string
		left       int // values
	}{
		"a tuning file":        {Manifest, files[Manifest] + "alarms: {tuning: x.yaml}\n", 1},
		"the same tag again":   {"u.yaml", files["u.yaml"] + "- {name: a, role: state, init: 1}\n", 1},
		"a file that is there": {"gone.yaml", "- {name: A, role: setpoint, init: 2}\n", 1},
		"an empty one":         {"gone.yaml", "", 2},
		"another value":        {"t.yaml", "- {name: A, role: setpoint, init: 3}\n", 2},
	} {
		now := maps.Clone(files)
		now[c.file] = c.text
		if m := Read(unit(now)); m.Sum() == l.Sum() || len(m.Values) != c.left {
			t.Errorf("%s: %d values, and the sum is the same: %t", what, len(m.Values), m.Sum() == l.Sum())
		}
	}
}

// Of a tag all values go or none: without its max in the list, an init above it would be taken.
func TestKeepTakesAllOfATag(t *testing.T) {
	l := Read(func(name string, _ int64) ([]byte, error) {
		if name != Manifest {
			return nil, fs.ErrNotExist
		}
		return []byte("tags:\n- {name: A, role: setpoint, init: 1, max: 2}\n- {name: B, role: setpoint, init: 1, max: 2}\n"), nil
	})
	l.Keep(func(v Value) bool { return v.ID != "setpoint/A/max" })
	if _, ok := l.Find("setpoint/A/init"); ok || len(l.Values) != 2 {
		t.Errorf("%+v", l.Values)
	}
	if v, ok := l.Find("setpoint/B/max"); !ok || v.Name != "B" || v.Key != "max" {
		t.Errorf("%+v", v)
	}
	if out, err := l.Set(map[string]string{"setpoint/A/init": "5"}); err == nil {
		t.Errorf("set: %q", out)
	}
	if _, err := Empty().Set(map[string]string{"setpoint/A/init": "5"}); err == nil {
		t.Error("set in the list of no unit")
	}
}
