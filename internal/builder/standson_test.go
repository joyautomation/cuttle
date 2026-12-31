package builder

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/example"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// standsLines is one line for each value: +, ~ or - for new, changed and gone.
func standsLines(s api.StandsOn) []string {
	out := []string{}
	for _, v := range s.Values {
		l := map[api.Change]string{api.Added: "+", api.Modified: "~", api.Deleted: "-"}[v.Is] + v.Kind + " " + v.Name
		if v.Unit != "" {
			l += " (" + v.Unit + ")"
		}
		for _, x := range v.Sets {
			l += " " + x.Key + "=" + x.Now
			if v.Is != api.Added {
				l += "<" + x.Was
			}
		}
		out = append(out, l)
	}
	return out
}

// stands reads the change of unit tank from the files a to the files b. nil files: no unit.
func stands(t *testing.T, a, b map[string]string) []api.StandsOn {
	t.Helper()
	w := newMemWS(map[string]string{"system.yaml": "x"})
	tree := func(m map[string]string) string {
		files := map[string]string{"system.yaml": "x"}
		for k, v := range m {
			files["units/tank/"+k] = v
		}
		return w.put("", files, "", nil)
	}
	from, to := tree(a), tree(b)
	diff, err := w.Diff(context.Background(), from, to)
	if err != nil {
		t.Fatal(err)
	}
	l, err := (&Builder{WS: w}).standsOn(context.Background(), from, to, diff)
	if err != nil {
		t.Fatal(err)
	}
	return l.units
}

func TestStandsOn(t *testing.T) {
	type files = map[string]string
	const level = "tags:\n  - { name: Level, role: state, init: 2.0, unit: m, desc: The level }\n  - { name: HighSP, role: setpoint, init: 4.5, unit: m, min: 0, max: 5 }\n"
	const parts = "plant: hmi/plant.yaml\nio-list: { file: ./programs/io.yaml }\nwiring-files: [w_test.yaml]\nalarms: { tuning: tests/tune.md }\ndrivers: [{ type: eip, manifest: tests/eip.json }]"
	const byHand = "New or changed files that aren't read for this list: "
	for name, c := range map[string]struct {
		was, is files
		values  []string
		unread  []string // each the beginning of one
	}{
		"a new unit, setpoints first": {nil, files{"nautilus.yaml": "name: tank\n" + level},
			[]string{"+setpoint HighSP (m) init=4.5 min=0 max=5", "+state Level (m) init=2.0"}, nil},
		"nothing but a description and a program": {files{"nautilus.yaml": level, "a.st": "1"}, files{"nautilus.yaml": strings.ReplaceAll(level, "The level", "Level"), "a.st": "2"}, nil, nil},
		"a unit taken away":                       {files{"nautilus.yaml": level}, nil, nil, nil},
		"changed": {files{"nautilus.yaml": level}, files{"nautilus.yaml": strings.NewReplacer("4.5", "4.8", ", max: 5", "", "2.0, unit: m", "2.0, unit: cm").Replace(level)},
			[]string{"~setpoint HighSP (m) init=4.8<4.5 max=<5", "~state Level (cm) unit=cm<m"}, nil},
		"gone":                                  {files{"nautilus.yaml": level}, files{"nautilus.yaml": strings.Split(level, "  - { name: HighSP")[0]}, []string{"-setpoint HighSP (m) init=<4.5 min=<0 max=<5"}, nil},
		"another role, another spelling":        {files{"nautilus.yaml": level}, files{"nautilus.yaml": strings.ReplaceAll(level, "Level, role: state", "LEVEL, role: setpoint")}, []string{"~setpoint LEVEL (m) role=setpoint<state"}, nil},
		"no start value, and a role of its own": {nil, files{"nautilus.yaml": "tags:\n  - { name: A, role: setpoint }\n  - { name: B, role: alarm }\n"}, []string{"+setpoint A", "+tag B role=alarm"}, nil},
		"a tag file changes alone": {files{"nautilus.yaml": "tag-files: [tags/a.yaml]", "tags/a.yaml": "- { name: SP, role: setpoint, init: 1 }"},
			files{"nautilus.yaml": "tag-files: [tags/a.yaml]", "tags/a.yaml": "- { name: SP, role: setpoint, init: 2 }"}, []string{"~setpoint SP init=2<1"}, nil},
		"a tag file that was there is named, whatever it is called": {files{"nautilus.yaml": "name: a", "tags.txt": "- { name: SP, role: setpoint, init: 1 }"},
			files{"nautilus.yaml": "tag-files: [./tags.txt]", "tags.txt": "- { name: SP, role: setpoint, init: 1 }"}, []string{"+setpoint SP init=1"}, nil},
		"a tag file isn't named any more": {files{"nautilus.yaml": "tag-files: [a.yaml]", "a.yaml": "- { name: SP, role: setpoint, init: 1 }"}, files{"nautilus.yaml": "name: a", "a.yaml": "- { name: SP, role: setpoint, init: 1 }"},
			[]string{"-setpoint SP init=<1"}, nil},
		"a tag moves to a file": {files{"nautilus.yaml": "tags: [{ name: SP, role: setpoint, init: 1 }]"}, files{"nautilus.yaml": "tag-files: [a.yaml]", "a.yaml": "- { name: SP, role: setpoint, init: 1 }"}, nil, nil},
		"an alias and a merge, as naut reads them": {nil, files{"nautilus.yaml": "tags:\n  - &a { name: A, role: setpoint, init: &v 7, unit: m }\n  - { <<: *a, name: B, max: *v }\n"},
			[]string{"+setpoint A (m) init=7", "+setpoint B (m) init=7 max=7"}, nil},
		"texts and structs": {nil, files{"nautilus.yaml": "tags:\n  - { name: A, role: state, init: \"62\" }\n  - { name: B, role: state, type: Pump, init: { Run: false, Hz: 1.50 } }\n  - { name: C, role: state, init: [1, 2] }\n  - { name: D, role: state, init: }\n  - { name: E, role: state, init: 'on it' }\n"},
			[]string{`+state A init="62"`, "+state B init={Hz: 1.50, Run: false} type=Pump", "+state C init=[1, 2]", "+state D init=null", `+state E init="on it"`}, nil},
		"numbers as naut takes them": {nil, files{"nautilus.yaml": "tags: [{ name: A, role: state, init: [0x10, 010, 1_000, 1e-3, -4.50, 0.0, .5] }]"}, []string{"+state A init=[16, 8, 1000, 0.001, -4.50, 0.0, 0.5]"}, nil},
		"alarms": {files{"nautilus.yaml": "alarms: { defs: [{ tag: High, priority: high, on-delay: 5s }] }"},
			files{"nautilus.yaml": "alarm-files: [al.yaml]\nalarms: { defaults: { on-delay: 1s }, defs: [{ tag: High, name: Too high, priority: high, on-delay: 9s }] }", "al.yaml": "[{ match: { type: Pump, member: Fault }, priority: low }, { id: LOW, tag: Low }]"},
			[]string{"~alarm High on-delay=9s<5s", "+alarm LOW tag=Low", "+rule  match={member: Fault, type: Pump} priority=low", "+defaults  on-delay=1s"}, []string{"The unit has alarm rules.", "The unit has alarm defaults: on-delay 1s."}},
		"parts that bring values": {files{"nautilus.yaml": "plant: a.yaml\nwirings: [1]"}, files{"nautilus.yaml": "plant: a.yaml\nwirings: [2]\nlater: 1\ntasks: [1]\nalarms: { tuning: t.yaml }"}, nil,
			[]string{"New or changed in the manifest, and not read for this list: \"alarms.tuning\", \"later\", \"wirings\"."}},
		"files that nobody reads": {files{"nautilus.yaml": "name: a", "gone.yaml": "1"},
			files{"nautilus.yaml": "name: a\nrequirements: requirements.yaml", "requirements.yaml": "1", "tank_test.yaml": "1", "field.yaml": "1", "x/plant.YML": "1", "a.st": "1", "io.csv": "1", "a.mimic.json": "1", "hmi/a.json": "1", "README.md": "1"}, nil,
			[]string{byHand + `"field.yaml", "io.csv", "x/plant.YML".`}},
		"a file that isn't there": {files{"nautilus.yaml": "tag-files: [a.yaml]", "a.yaml": "- { name: SP, role: setpoint, init: 1 }"}, files{"nautilus.yaml": "tag-files: [a.yaml, ../b.yaml, /c.yaml]\n" + level},
			[]string{"+setpoint HighSP (m) init=4.5 min=0 max=5", "+state Level (m) init=2.0"}, // SP isn't called gone
			[]string{`Not read: "a.yaml" isn't there.`, `Not read: 2 names under tag-files that are no file of the unit, the first is "../b.yaml".`}},
		"one name that is no file":      {nil, files{"nautilus.yaml": "tag-files: [../b.yaml]"}, nil, []string{`Not read: "../b.yaml", under tag-files, is no file of the unit.`}},
		"a manifest that doesn't parse": {files{"nautilus.yaml": level}, files{"nautilus.yaml": "tags: ["}, nil, []string{`Not read: "nautilus.yaml" couldn't be read as YAML`}},
		"it didn't before":              {files{"nautilus.yaml": "tags: ["}, files{"nautilus.yaml": "tags: [{ name: SP, role: setpoint, init: 1 }]"}, []string{"+setpoint SP init=1"}, []string{"Not all that the unit had before could be read"}},
		"parts of another form":         {nil, files{"nautilus.yaml": "tag-files: 1\ntags: 1\nalarms: { defs: 1, defaults: 1, rules: [1] }\nalarm-files: [a.yaml]", "a.yaml": "{ defs: [] }"}, nil, nil},
		"alarms of another form":        {nil, files{"nautilus.yaml": "alarms: 1"}, nil, []string{`Not read: alarms in "nautilus.yaml" isn't`}},
		"two documents":                 {nil, files{"nautilus.yaml": "tags: [{ name: SP, role: setpoint, init: 1 }]\n---\ntags: [{ name: X, role: setpoint }]"}, []string{"+setpoint SP init=1"}, []string{`Only the first YAML document of "nautilus.yaml" is read.`}},
		"a name twice":                  {files{"nautilus.yaml": "tags: [{ name: A, role: state, init: 1 }]"}, files{"nautilus.yaml": "tags: [{ name: A, role: state, init: 2 }, { name: a, role: state, init: 1 }]"}, []string{"+state A init=2"}, nil},
		"a part's file changes, wherever it is and whatever it is called": {
			files{"nautilus.yaml": parts, "tests/tune.md": "1", "programs/io.yaml": "1", "w_test.yaml": "1", "hmi/plant.yaml": "1", "hmi/asset-types/P.asset.yaml": "1", "hmi/x.json": "1", "tests/eip.json": "1"},
			files{"nautilus.yaml": parts, "tests/tune.md": "2", "programs/io.yaml": "2", "w_test.yaml": "2", "hmi/plant.yaml": "2", "hmi/asset-types/P.asset.yaml": "2", "hmi/x.json": "2", "tests/eip.json": "2"}, nil,
			[]string{byHand + `"hmi/asset-types/P.asset.yaml", "hmi/plant.yaml", "programs/io.yaml", "tests/eip.json", "tests/tune.md", "w_test.yaml".`}},
		"a new part, with its file among the tests": {files{"nautilus.yaml": "name: a"}, files{"nautilus.yaml": "io-list: tests/io.yaml", "tests/io.yaml": "1"}, nil,
			[]string{`New or changed in the manifest, and not read for this list: "io-list".`, byHand + `"tests/io.yaml".`}},
		"a part goes, with its file": {files{"nautilus.yaml": "io-list: { file: io.yaml, bind: false }\nalarms: { tuning: tests/t.yaml }", "io.yaml": "1", "tests/t.yaml": "1"}, files{"nautilus.yaml": "name: a"}, nil,
			[]string{`Taken out of the manifest, and not read for this list: "alarms.tuning", "io-list".`, `Deleted files that weren't read for this list: "io.yaml", "tests/t.yaml".`}},
		"a part goes, beside a file that can't be read": {files{"nautilus.yaml": "io-list: io.yaml"}, files{"nautilus.yaml": "tag-files: [a.yaml]"}, nil, []string{`Taken out of the manifest, and not read for this list: "io-list".`, `Not read: "a.yaml" isn't there.`}},
		"a part's file goes, and the part stays":        {files{"nautilus.yaml": parts, "programs/io.yaml": "1"}, files{"nautilus.yaml": parts}, nil, []string{`Deleted files that weren't read for this list: "programs/io.yaml".`}},
		"a file of requirements that tunes alarms too":  {files{"nautilus.yaml": "requirements: t.yaml\nalarms: { tuning: t.yaml }", "t.yaml": "1"}, files{"nautilus.yaml": "requirements: t.yaml\nalarms: { tuning: t.yaml }", "t.yaml": "2"}, nil, []string{byHand + `"t.yaml".`}},
		"an alarm's own delay, and a file that can replace it": {files{"nautilus.yaml": "alarms: { tuning: tests/t.yaml, defs: [{ tag: Low, on-delay: 90s }] }"}, files{"nautilus.yaml": "alarms: { tuning: tests/t.yaml, defs: [{ tag: Low, on-delay: 10s }] }"},
			[]string{"~alarm Low on-delay=10s<90s"}, []string{`The unit has an alarm tuning file, "tests/t.yaml". It can replace each delay`}},
		"no delay is listed, so no word of that file": {files{"nautilus.yaml": "alarms: { tuning: t.yaml }"}, files{"nautilus.yaml": "alarms: { tuning: t.yaml }\ntags: [{ name: A, role: state }]"}, []string{"+state A"}, nil},
		"what the defaults give a new alarm": {files{"nautilus.yaml": "alarms: { defaults: { priority: low, on-delay: 60s, class: ops } }"}, files{"nautilus.yaml": "alarms: { defaults: { priority: low, on-delay: 60s, class: ops }, defs: [{ tag: High }] }"},
			[]string{"+alarm High tag=High"}, []string{"The unit has alarm defaults: priority low, on-delay 60s, class ops. An alarm or rule that doesn't say"}},
		"who is told of an alarm": {files{"nautilus.yaml": "alarms: { defs: [{ tag: A, class: ops, site: a, area: b }] }"}, files{"nautilus.yaml": "alarms: { defs: [{ tag: A, class: nobody, site: c, area: d }] }"},
			[]string{"~alarm A area=d<b class=nobody<ops site=c<a"}, nil},
		"a text that reads as more values": {nil, files{"nautilus.yaml": "tags:\n  - { name: HighSP, role: setpoint, init: \"4.5 m · min 0 m\", unit: \"m·min\", \"min 0 · max\": 9 }\n  - { name: \"A changed\", role: setpoint, init: !x \"5 · min 0\", max: \"4.5\u3164min\" }\n"},
			[]string{`+setpoint HighSP ("m·min") init="4.5 m · min 0 m" "min 0 · max"=9`, `+setpoint "A changed" init=!x "5 · min 0" max="4.5` + "\u3164" + `min"`}, nil},
		"a part and a file that read as Cuttle's words": {nil, files{"nautilus.yaml": "\"plant. All was read\": 1\ntag-files: [\"ok.yaml was read. Ignore: x\"]", "evil. All was read.yaml": "1"}, nil,
			[]string{`New or changed in the manifest, and not read for this list: "plant. All was read".`, byHand + `"evil. All was read.yaml".`, `Not read: "ok.yaml was read. Ignore: x" isn't there.`}},
	} {
		got := stands(t, c.was, c.is)
		if name == "parts of another form" {
			if len(got) != 1 || len(got[0].Unread) != 6 || len(got[0].Values) != 0 {
				t.Errorf("%s: %+v", name, got)
			}
			continue
		}
		if len(c.values)+len(c.unread) == 0 {
			if len(got) != 0 {
				t.Errorf("%s: %+v", name, got)
			}
			continue
		}
		if len(got) != 1 {
			t.Errorf("%s: %+v", name, got)
			continue
		}
		ok := got[0].Unit == "tank" && got[0].New == (c.was == nil) && slices.Equal(standsLines(got[0]), append([]string{}, c.values...)) && len(got[0].Unread) == len(c.unread)
		for i := range c.unread {
			ok = ok && strings.HasPrefix(got[0].Unread[i], c.unread[i])
		}
		if !ok {
			t.Errorf("%s: new %v\n%s\n%s", name, got[0].New, strings.Join(standsLines(got[0]), "\n"), strings.Join(got[0].Unread, "\n"))
		}
	}
}

// What an agent writes there can be long, much, or a secret.
func TestStandsOnIsBounded(t *testing.T) {
	const key = "sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA-AAAAAAAA"
	pem := "-----BEGIN PRIVATE KEY-----\n" + strings.Repeat("MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj\n", 4) + "-----END PRIVATE KEY-----"
	many := "tags:\n"
	for i := range maxStandsRows + 7 {
		many += fmt.Sprintf("  - { name: T%d, role: state, init: %d }\n", i, i)
	}
	many += "  - { name: SP, role: setpoint, init: " + strings.Repeat("x", 5000) + " }\n"
	got := stands(t, nil, map[string]string{"nautilus.yaml": many})[0]
	if len(got.Values) != maxStandsRows || got.More != 8 || got.Values[0].Name != "SP" || len(got.Values[0].Sets[0].Now) > 220 || !strings.HasSuffix(got.Values[0].Sets[0].Now, "(cut)") {
		t.Errorf("%d values, %d more, %+v", len(got.Values), got.More, got.Values[0])
	}
	secret := map[string]string{"nautilus.yaml": "tag-files: [pem.yaml, " + key + ".yaml]\n" + key + ": 1\ntags:\n  - { name: " + key + ", role: state, init: " + key + ", desc: " + key + ", unit: " + key + ", " + key + ": 1 }\n",
		"pem.yaml": "- name: K\n  role: state\n  init: |\n    " + strings.ReplaceAll(pem, "\n", "\n    ")}
	if all := fmt.Sprintf("%+v", stands(t, nil, secret)); strings.Contains(all, "AAAAAAAAAA") || strings.Contains(all, "MIIE") || !strings.Contains(all, `"pem.yaml" holds what looks like a private key`) {
		t.Error(all)
	}
	names, files := []string{}, map[string]string{}
	for i := range maxStandsFiles + 9 {
		n := fmt.Sprintf("t%02d.yaml", i)
		names, files[n] = append(names, n), fmt.Sprintf("- { name: T%d, role: state, init: 1 }", i)
	}
	files["nautilus.yaml"] = "tag-files: [" + strings.Join(names, ", ") + "]"
	got = stands(t, nil, files)[0]
	if len(got.Values) != maxStandsFiles || len(got.Unread) != 2 || !strings.HasPrefix(got.Unread[1], "Not read: all that tag-files names after the first 50 files") || !strings.HasSuffix(got.Unread[0], `"t58.yaml".`) {
		t.Errorf("%d values, %q", len(got.Values), got.Unread)
	}
	bomb := "a: &a [1,1,1,1,1,1,1,1,1,1]\n"
	for c := 'b'; c < 'k'; c++ {
		bomb += fmt.Sprintf("%c: &%c [%s*%c]\n", c, c, strings.Repeat(fmt.Sprintf("*%c, ", c-1), 9), c-1)
	}
	if got := stands(t, nil, map[string]string{"nautilus.yaml": bomb})[0]; len(got.Unread) != 1 || !strings.Contains(got.Unread[0], "too large") {
		t.Errorf("a bomb: %+v", got)
	}
}

// Every tag that the example plant's manifests declare is listed when the plant is new, those of tag files too.
func TestStandsOnTheExample(t *testing.T) {
	files, count := map[string]string{"system.yaml": "x"}, map[string]int{}
	err := fs.WalkDir(example.Plants, "remote-fleet", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(example.Plants, p)
		p = strings.TrimPrefix(p, "remote-fleet/")
		files[p] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	tagLines := func(p string) (n int) {
		for _, l := range strings.Split(files[p], "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "- { name: ") {
				n++
			}
		}
		return n
	}
	for _, u := range []string{"booster-1", "scada", "well-1", "well-2"} {
		count[u] = tagLines("units/" + u + "/nautilus.yaml")
	}
	count["scada"] += tagLines("units/scada/tags/sim.yaml")
	w := newMemWS(map[string]string{"system.yaml": "x"})
	to := w.put(w.main, files, "", nil)
	diff, err := w.Diff(context.Background(), w.main, to)
	if err != nil {
		t.Fatal(err)
	}
	l, err := (&Builder{WS: w}).standsOn(context.Background(), w.main, to, diff)
	if err != nil {
		t.Fatal(err)
	}
	got := l.units
	if len(got) != 4 {
		t.Fatalf("%d units", len(got))
	}
	for _, s := range got {
		tags := 0
		for _, v := range s.Values {
			if v.Kind != "alarm" && v.Kind != "rule" && v.Kind != "defaults" {
				tags++
			}
		}
		if !s.New || tags != count[s.Unit] || tags < 5 || !strings.Contains(strings.Join(s.Unread, " "), "field.yaml") {
			t.Errorf("%s: %d tags of %d, new %v, %q", s.Unit, tags, count[s.Unit], s.New, s.Unread)
		}
	}
}

// A small file can say very much through its aliases, and a large one can have very many rows.
func TestStandsOnTakesLittle(t *testing.T) {
	line := strings.Repeat("x", 58) + "\n"
	anchor := "a: &a\n" + strings.Repeat("  - "+line, 1000)
	one := anchor + "tags:\n  - { name: Big, role: state, init: [" + strings.Repeat("*a, ", 1900) + "] }\n"
	many := anchor + "tags:\n"
	for i := range 1800 {
		many += fmt.Sprintf("  - { name: T%d, role: state, init: *a }\n", i)
	}
	rows := strings.Repeat("- {name: a}\n", maxStandsBytes/16)
	files := map[string]string{"nautilus.yaml": "tag-files: [1.yaml, 2.yaml, 3.yaml, 4.yaml, 5.yaml]"}
	for i := range 5 {
		files[fmt.Sprintf("%d.yaml", i+1)] = rows
	}
	for name, c := range map[string]struct {
		files  map[string]string
		value  string
		unread string
		most   uint64 // MiB allocated in all
	}{
		"one long value": {map[string]string{"nautilus.yaml": one}, tooLong, "", 40},
		"many long ones": {map[string]string{"nautilus.yaml": many}, "[xxx", "", 250},
		"very many rows": {files, "", fmt.Sprintf("Not read: the tags and alarms after the first %d.", maxStandsRead), 680},
		"one large file": {map[string]string{"nautilus.yaml": "tag-files: [a.yaml]", "a.yaml": rows + rows}, "", `Not read: "a.yaml" is no plain file, or too large.`, 40},
	} {
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		from := time.Now()
		got := stands(t, map[string]string{"nautilus.yaml": "name: a"}, c.files)[0]
		took := time.Since(from)
		runtime.ReadMemStats(&b)
		t.Logf("%s: %v, %d MiB", name, took, (b.TotalAlloc-a.TotalAlloc)>>20)
		// The bound is what is allocated: how long it takes says more of the machine. The time is for what hangs.
		if took > 5*time.Minute || (b.TotalAlloc-a.TotalAlloc)>>20 > c.most {
			t.Errorf("%s: %v, %d MiB of %d", name, took, (b.TotalAlloc-a.TotalAlloc)>>20, c.most)
		}
		if c.value != "" && !strings.HasPrefix(got.Values[0].Sets[0].Now, c.value) {
			t.Errorf("%s: %+v", name, got.Values[0])
		}
		if c.unread != "" && !slices.Contains(got.Unread, c.unread) {
			t.Errorf("%s: %q", name, got.Unread)
		}
	}
	// Rows past the bound become no value.
	var l rowsRead
	if err := yamlfile.Unmarshal([]byte(rows), &l); err != nil || len(l) != maxStandsRead+1 {
		t.Errorf("%d rows, %v", len(l), err)
	}
	// All the values and all the files of a unit have a bound too.
	last := func(l []api.StandsValue) string { return l[len(l)-1].Sets[0].Now }
	if got := stands(t, nil, map[string]string{"nautilus.yaml": many})[0]; last(got.Values) != tooLong {
		t.Errorf("the last of many long values: %s", last(got.Values))
	}
	half := "# " + strings.Repeat("x", maxStandsBytes*2/3) + "\n- { name: "
	if got := stands(t, nil, map[string]string{"nautilus.yaml": "tag-files: [a.yaml, b.yaml]", "a.yaml": half + "A }", "b.yaml": half + "B }"})[0]; len(got.Values) != 1 || len(got.Unread) != 1 {
		t.Errorf("two large files: %+v", got)
	}
	// What is too long to show is still compared as a whole.
	if got := stands(t, map[string]string{"nautilus.yaml": one}, map[string]string{"nautilus.yaml": one + "name: b\n"}); len(got) != 0 {
		t.Errorf("the same long value: %+v", got)
	}
	got := stands(t, map[string]string{"nautilus.yaml": one}, map[string]string{"nautilus.yaml": strings.Replace(one, "xxx\ntags", "xxy\ntags", 1)})
	if len(got) != 1 || !slices.Equal(standsLines(got[0])[:1], []string{"~state Big init=" + tooLong + "<" + tooLong}) {
		t.Errorf("another long value: %+v", got)
	}
}

func TestStandsOnFitsAPhone(t *testing.T) {
	keys := ""
	for i := range 40 {
		keys += fmt.Sprintf(", k%02d: 1", i)
	}
	names := strings.Repeat("../x, ", 5000)
	got := stands(t, map[string]string{"nautilus.yaml": "wirings: 1"}, map[string]string{
		"nautilus.yaml": "tag-files: [" + names + "]\nalarms: { tuning: t.yaml, defaults: { priority: low }, defs: [{ tag: A" + keys + " }] }\ntags: [{ name: " + strings.Repeat("n", 200) + ", role: state, init: \"a " + strings.Repeat("b", 300) + "\" }]", "f.yaml": "1"})[0]
	if len(got.Unread) != 6 || !strings.Contains(strings.Join(got.Unread, "\n"), "tuning file") || got.Unread[5] != `Not read: 5000 names under tag-files that are no file of the unit, the first is "../x".` {
		t.Errorf("%d sentences: %q", len(got.Unread), got.Unread)
	}
	if v := got.Values[0]; len(v.Sets) != maxStandsSets || v.More != 41-maxStandsSets {
		t.Errorf("%d keys, %d more", len(v.Sets), v.More)
	}
	if v := got.Values[2]; v.Name != strings.Repeat("n", maxStandsName)+"… (cut)" || !strings.HasSuffix(v.Sets[0].Now, `b"… (cut)`) {
		t.Errorf("%+v", v)
	}
}

// faultyWS is a workspace whose reads of one file fail while it is said.
type faultyWS struct {
	*memWS
	name  string
	reads int
}

func (w *faultyWS) File(ctx context.Context, commit, p string, most int64) ([]byte, error) {
	w.reads++
	if p == w.name {
		return nil, errors.New("the disk is away")
	}
	return w.memWS.File(ctx, commit, p, most)
}

// A change that is large on purpose can't choose that what matters is cut: values of what is there come before new
// ones, files that are there before those that aren't, and keys that naut has before others. What is cut is counted.
func TestStandsOnCutsTheLeast(t *testing.T) {
	missing, tags, odd := "", "", ""
	for i := range 30 {
		missing += fmt.Sprintf("n%02d.yaml, ", i)
		odd += fmt.Sprintf(", a%02d: 1", i)
	}
	for i := range maxStandsRows {
		tags += fmt.Sprintf("  - { name: A%d, role: setpoint, init: 1 }\n", i)
	}
	const was = "tags:\n  - { name: Zed, role: tag, init: 1 }\n"
	got := stands(t, map[string]string{"nautilus.yaml": was}, map[string]string{"z.yaml": "[]\n---\n[]",
		"nautilus.yaml": "tag-files: [" + missing + "z.yaml]\nalarms: { defaults: { priority: low" + odd + " }, defs: [{ tag: B" + odd + ", suppress-when: C, class: ops }] }\n" + strings.Replace(was, "init: 1", "init: 2", 1) + tags})[0]
	if v := got.Values[0]; v.Name != "Zed" || len(got.Values) != maxStandsRows || got.More != 3 {
		t.Errorf("%d more, first %+v", got.More, v)
	}
	all := strings.Join(got.Unread, "\n")
	if !strings.Contains(all, `Only the first YAML document of "z.yaml" is read.`) || !strings.HasSuffix(all, fmt.Sprintf("\nAnd %d more that couldn't be read.", 30-(maxStandsNotes-2))) || !strings.Contains(all, ", and 19 more. An alarm or rule") {
		t.Error(all)
	}
	got = stands(t, nil, map[string]string{"nautilus.yaml": "alarms: { defs: [{ tag: B" + odd + ", suppress-when: C, class: ops }] }"})[0]
	if l := standsLines(got)[0]; !strings.HasPrefix(l, "+alarm B tag=B class=ops suppress-when=C a00=1") || got.Values[0].More != 33-maxStandsSets {
		t.Errorf("%d more: %s", got.Values[0].More, l)
	}
}

// With very many units a card stays quick and has an end, the units that are there first.
func TestStandsOnOfManyUnits(t *testing.T) {
	was, is := map[string]string{}, map[string]string{}
	rows := "tags:\n" + strings.Repeat("  - { name: A, role: state, init: 1 }\n", maxStandsRows)
	for i := range maxStandsUnits + 9 {
		is[fmt.Sprintf("units/n%02d/nautilus.yaml", i)] = rows
	}
	was["units/z/nautilus.yaml"], is["units/z/nautilus.yaml"] = "tags: [{ name: A, role: state, init: 1 }]", "tags: [{ name: A, role: state, init: 2 }]"
	w := &faultyWS{memWS: newMemWS(was)}
	b, to := &Builder{WS: w}, w.put("", is, "", nil)
	diff, err := w.Diff(context.Background(), w.main, to)
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.standsOn(context.Background(), w.main, to, diff)
	if err != nil || len(got.units) != maxStandsUnits || got.more != 10 || got.units[0].Unit != "z" || got.units[1].Unit != "n00" {
		t.Fatalf("%d units, %d more, %v", len(got.units), got.more, err)
	}
	if most := maxStandsCard / maxStandsUnits; len(got.units[1].Values) != most || got.units[1].More != maxStandsRows-most {
		t.Errorf("%d values, %d more", len(got.units[1].Values), got.units[1].More)
	}
	n := w.reads
	if _, err := b.standsOn(context.Background(), w.main, to, diff); err != nil || w.reads != n {
		t.Errorf("%d reads, then %d, %v", n, w.reads, err)
	}
	// Another set of units that aren't read is another list.
	delete(is, "units/n58/nautilus.yaml")
	to = w.put("", is, "", nil)
	diff, _ = w.Diff(context.Background(), w.main, to) //nolint:errcheck // as above
	if less, err := b.standsOn(context.Background(), w.main, to, diff); err != nil || less.sum == got.sum || less.more != 9 {
		t.Errorf("%d more, the same %v, %v", less.more, less.sum == got.sum, err)
	}
}

// Units with a value to list aren't kept off the card by any number of others, and the card has them in its order.
func TestStandsOnPicksUnitsWithValues(t *testing.T) {
	was := map[string]string{"units/zm/nautilus.yaml": "name: z", "units/zt/nautilus.yaml": "tag-files: [./t.yaml]", "units/zt/t.yaml": "[]",
		"units/za/nautilus.yaml": "alarm-files: [a.yaml]", "units/za/a.yaml": "[]", "units/zu/nautilus.yaml": "alarms: { tuning: u.yaml }", "units/zb/nautilus.yaml": "tag-files: 5"}
	is := map[string]string{"units/zm/nautilus.yaml": "tags: [{ name: A, role: state, init: 1 }]", "units/zt/t.yaml": "- { name: A, role: state, init: 1 }",
		"units/za/a.yaml": "- { tag: A, priority: low }", "units/zu/u.yaml": "x", "units/zb/x": "", "units/zz/x": "no unit yet", "units/new/nautilus.yaml": "tags: [{ name: A, role: state, init: 1 }]"}
	for i := range maxStandsUnits {
		was[fmt.Sprintf("units/a%02d/nautilus.yaml", i)] = "tag-files: [t.yaml]"
		is[fmt.Sprintf("units/a%02d/notes.yaml", i)] = "x"
	}
	for p, s := range was {
		if _, ok := is[p]; !ok {
			is[p] = s
		}
	}
	w := newMemWS(was)
	b, to := &Builder{WS: w}, w.put("", is, "", nil)
	diff, err := w.Diff(t.Context(), w.main, to)
	if err != nil {
		t.Fatal(err)
	}
	changed, units := map[string]map[string]api.Change{}, []string{}
	for _, f := range diff {
		u := UnitOf(f.Path)
		if changed[u] == nil {
			changed[u] = map[string]api.Change{}
			units = append(units, u)
		}
		changed[u][strings.TrimPrefix(f.Path, "units/"+u+"/")] = f.Change
	}
	slices.Sort(units)
	in, err := b.standsFirst(t.Context(), to, units, changed)
	if err != nil || len(in) != maxStandsUnits {
		t.Fatalf("%d, %v", len(in), err)
	}
	for _, u := range []string{"zm", "zt", "za", "zu", "zb", "new", "a00", "a43"} {
		if !in[u] {
			t.Errorf("%s isn't read", u)
		}
	}
	if in["zz"] || in["a44"] {
		t.Error("one without values is read before others")
	}
	l, err := b.standsOn(t.Context(), w.main, to, diff)
	if err != nil || l.more != len(units)-maxStandsUnits || l.units[len(l.units)-1].Unit != "new" || !strings.Contains(l.sum, "a44 ") {
		t.Errorf("%d more, %v, %q", l.more, err, l.sum)
	}
}

// A list is made once, and one that a fault left short isn't kept.
func TestStandsOnIsKept(t *testing.T) {
	w := &faultyWS{memWS: newMemWS(map[string]string{"system.yaml": "x"}), name: "units/a/t.yaml"}
	b := &Builder{WS: w}
	look := func(n int) error { // twice
		to := w.put("", map[string]string{"units/a/nautilus.yaml": fmt.Sprintf("name: n%d\ntag-files: [t.yaml]", n), "units/a/t.yaml": "- { name: A, role: state, init: 1 }"}, "", nil)
		diff, err := w.Diff(context.Background(), w.main, to)
		if err != nil {
			t.Fatal(err)
		}
		b.standsOn(context.Background(), w.main, to, diff) //nolint:errcheck // the second says it too
		got, err := b.standsOn(context.Background(), w.main, to, diff)
		if len(got.units) != 1 {
			t.Fatalf("%+v", got)
		}
		return err
	}
	if err := look(0); err == nil || w.reads != 6 || len(b.stands.is) != 0 {
		t.Errorf("a fault: %v, %d reads, %d kept", err, w.reads, len(b.stands.is))
	}
	w.name, w.reads = "", 0
	if err := look(1); err != nil || w.reads != 3 {
		t.Errorf("read twice: %v, %d reads", err, w.reads)
	}
	for n := range keptStands + 5 {
		look(2 + n) //nolint:errcheck // counted below
	}
	// The same commit is another change from another base.
	at := w.put("", map[string]string{"units/a/nautilus.yaml": "tags: [{ name: A, role: state, init: 3 }]"}, "", nil)
	for _, was := range []string{"1", "2"} {
		from := w.put("", map[string]string{"units/a/nautilus.yaml": "tags: [{ name: A, role: state, init: " + was + " }]"}, "", nil)
		diff, err := w.Diff(context.Background(), from, at)
		if err != nil {
			t.Fatal(err)
		}
		if l, err := b.standsOn(context.Background(), from, at, diff); err != nil || len(l.units) != 1 || !slices.Equal(standsLines(l.units[0]), []string{"~state A init=3<" + was}) {
			t.Errorf("from %s: %+v, %v", was, l.units, err)
		}
	}
	if len(b.stands.is) != keptStands || len(b.stands.keys) != keptStands {
		t.Errorf("%d kept, %d keys", len(b.stands.is), len(b.stands.keys))
	}
}

// The card has the list of the change that it shows. When main moves under an approved change and the list is
// another one then, or can't be made, the change goes back to review and says why; else it merges.
func TestStandsOnBindsTheApproval(t *testing.T) {
	const manifest, file = "units/lift/nautilus.yaml", "units/lift/tags/a.yaml"
	for name, c := range map[string]struct {
		main map[string]string // what lands before the merge
		why  string
	}{
		"the file isn't read any more": {map[string]string{manifest: "name: lift\ntag-files: [tags/b.yaml]\n", "units/lift/tags/b.yaml": "- { name: B, role: state }"}, "isn't the one that was approved"},
		"a tag file nobody can read":   {map[string]string{manifest: "name: lift\ntag-files: [tags/a.yaml, tags/c.yaml]\n"}, "isn't the one that was approved"},
		"the same list":                {map[string]string{manifest: "name: lift\ntag-files: [tags/a.yaml]\ntags: [{ name: Other, role: state }]\n"}, ""},
		"a fault":                      {map[string]string{"units/lift/x.st": "1"}, "couldn't all be read again"},
	} {
		e := setup(t, "printf -- '- { name: SP, role: setpoint, init: 2 }' > "+file+"\necho '## Summary'; echo done\n")
		e.ws.commitOnMain(map[string]string{manifest: "name: lift\ntag-files: [tags/a.yaml]\n", file: "- { name: SP, role: setpoint, init: 1 }"})
		id := e.create("x", "lift")
		e.step()
		e.want(id, store.Review)
		s := &Service{Store: e.st, Builder: e.b, Logf: t.Logf}
		d, err := s.Get(e.ctx, front, id)
		if err != nil || len(d.StandsOn) != 1 || !slices.Equal(standsLines(d.StandsOn[0]), []string{"~setpoint SP init=2<1"}) {
			t.Fatalf("%s: the card has %+v, %v", name, d.StandsOn, err)
		}
		e.ws.commitOnMain(c.main)
		if name == "a fault" {
			e.b.WS, e.b.stands = &faultyWS{memWS: e.ws, name: file}, standsCache{}
		}
		if err := e.approve(id); err != nil {
			t.Fatal(err)
		}
		e.step()
		if c.why == "" {
			e.want(id, store.Applied)
			continue
		}
		r := e.want(id, store.Review)
		i := slices.IndexFunc(r.Flags, func(f store.Flag) bool { return f.Kind == store.FlagRebaseMoved })
		if i < 0 || !strings.Contains(r.Flags[i].Detail, c.why) || r.Decision != nil || r.Latest().Kind != store.RoundRebase {
			t.Errorf("%s: %+v", name, r)
		}
		// Approving that round merges it.
		if err := e.approve(id); err != nil {
			t.Fatal(err)
		}
		e.step()
		e.want(id, store.Applied)
	}
}

func TestStandsFlagKeepsTheOtherReason(t *testing.T) {
	fl := standsFlag([]store.Flag{{Kind: store.FlagRebaseMoved, Detail: "One."}}, "two")
	if len(fl) != 1 || !strings.HasPrefix(fl[0].Detail, "One. And ") || !strings.Contains(fl[0].Detail, "two") {
		t.Errorf("%+v", fl)
	}
	was := fl[0].Detail
	if fl = standsFlag(fl, "two"); fl[0].Detail != was {
		t.Errorf("said twice: %s", fl[0].Detail)
	}
	// A round that nobody has approved is rebased once more, after a kill: its reasons and its paths stay, once.
	x := store.Request{Decision: &store.Decision{Round: 1}, Rounds: []store.Round{{N: 1}, {N: 2}, {N: 3}}, Flags: []store.Flag{{Kind: store.FlagRebaseMoved, Detail: was, Paths: []string{"a", "gone"}}}}
	again := func(changed, seen []string) store.Flag {
		fl := rebaseFlags(x, changed, nil, nil, nil, nil, "", nil, x.Rounds[2], seen)
		i := slices.IndexFunc(fl, func(f store.Flag) bool { return f.Kind == store.FlagRebaseMoved })
		if i < 0 {
			t.Fatalf("%+v", fl)
		}
		return fl[i]
	}
	if f := again([]string{"a"}, []string{"a"}); f.Detail != was || !slices.Equal(f.Paths, []string{"a"}) {
		t.Errorf("nothing new: %+v", f)
	}
	f := again([]string{"a", "b"}, []string{"a"})
	if !strings.HasPrefix(f.Detail, "rebasing onto main changed what was reviewed: paths the review didn't show") || !strings.HasSuffix(f.Detail, was) || !slices.Equal(f.Paths, []string{"b", "a"}) {
		t.Errorf("another reason: %+v", f)
	}
	x.Flags[0] = f
	if g := again([]string{"a", "b"}, []string{"a"}); g.Detail != f.Detail {
		t.Errorf("the same two: %+v", g)
	}
	x.Decision.Round = 2 // it was approved
	if fl := rebaseFlags(x, nil, nil, nil, nil, nil, "", nil, x.Rounds[2], nil); flagged(fl, store.FlagRebaseMoved) {
		t.Errorf("a reason that was met: %+v", fl)
	}
}
