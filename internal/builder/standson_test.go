package builder

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/example"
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
	return (&Builder{WS: w}).standsOn(context.Background(), from, to, diff)
}

func TestStandsOn(t *testing.T) {
	type files = map[string]string
	const level = "tags:\n  - { name: Level, role: state, init: 2.0, unit: m, desc: The level }\n  - { name: HighSP, role: setpoint, init: 4.5, unit: m, min: 0, max: 5 }\n"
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
			[]string{`+state A init="62"`, "+state B init={Hz: 1.50, Run: false} type=Pump", "+state C init=[1, 2]", "+state D init=null", "+state E init=on it"}, nil},
		"numbers as naut takes them": {nil, files{"nautilus.yaml": "tags: [{ name: A, role: state, init: [0x10, 010, 1_000, 1e-3, -4.50, 0.0, .5] }]"}, []string{"+state A init=[16, 8, 1000, 0.001, -4.50, 0.0, 0.5]"}, nil},
		"alarms": {files{"nautilus.yaml": "alarms: { defs: [{ tag: High, priority: high, on-delay: 5s }] }"},
			files{"nautilus.yaml": "alarm-files: [al.yaml]\nalarms: { defaults: { on-delay: 1s }, defs: [{ tag: High, name: Too high, priority: high, on-delay: 9s }] }", "al.yaml": "[{ match: { type: Pump, member: Fault }, priority: low }, { id: LOW, tag: Low }]"},
			[]string{"+alarm LOW tag=Low", "~alarm High on-delay=9s<5s", "+rule  match={member: Fault, type: Pump} priority=low", "+defaults  on-delay=1s"}, []string{"The unit has alarm rules."}},
		"parts that bring values": {files{"nautilus.yaml": "plant: a.yaml\nwirings: [1]"}, files{"nautilus.yaml": "plant: a.yaml\nwirings: [2]\nlater: 1\ntasks: [1]\nalarms: { tuning: t.yaml }"}, nil,
			[]string{"New or changed in the manifest, and not read for this list: alarms.tuning, later, wirings."}},
		"files that nobody reads": {files{"nautilus.yaml": "name: a", "gone.yaml": "1"},
			files{"nautilus.yaml": "name: a\nrequirements: requirements.yaml", "requirements.yaml": "1", "tank_test.yaml": "1", "field.yaml": "1", "x/plant.YML": "1", "a.st": "1", "io.csv": "1", "a.mimic.json": "1", "hmi/a.json": "1", "README.md": "1"}, nil,
			[]string{byHand + "field.yaml, io.csv, x/plant.YML."}},
		"a file that isn't there": {files{"nautilus.yaml": "tag-files: [a.yaml]", "a.yaml": "- { name: SP, role: setpoint, init: 1 }"}, files{"nautilus.yaml": "tag-files: [a.yaml, ../b.yaml, /c.yaml]\n" + level},
			[]string{"+setpoint HighSP (m) init=4.5 min=0 max=5", "+state Level (m) init=2.0"}, // SP isn't called gone
			[]string{"Not read: a.yaml isn't there.", `Not read: "../b.yaml", under tag-files, is no file of the unit.`, `Not read: "/c.yaml", under`}},
		"a manifest that doesn't parse": {files{"nautilus.yaml": level}, files{"nautilus.yaml": "tags: ["}, nil, []string{"Not read: nautilus.yaml couldn't be read as YAML"}},
		"it didn't before":              {files{"nautilus.yaml": "tags: ["}, files{"nautilus.yaml": "tags: [{ name: SP, role: setpoint, init: 1 }]"}, []string{"+setpoint SP init=1"}, []string{"Not all that the unit had before could be read"}},
		"parts of another form":         {nil, files{"nautilus.yaml": "tag-files: 1\ntags: 1\nalarms: { defs: 1, defaults: 1, rules: [1] }\nalarm-files: [a.yaml]", "a.yaml": "{ defs: [] }"}, nil, nil},
		"alarms of another form":        {nil, files{"nautilus.yaml": "alarms: 1"}, nil, []string{"Not read: alarms in nautilus.yaml isn't"}},
		"two documents":                 {nil, files{"nautilus.yaml": "tags: [{ name: SP, role: setpoint, init: 1 }]\n---\ntags: [{ name: X, role: setpoint }]"}, []string{"+setpoint SP init=1"}, []string{"Only the first YAML document of nautilus.yaml is read."}},
		"a name twice":                  {files{"nautilus.yaml": "tags: [{ name: A, role: state, init: 1 }]"}, files{"nautilus.yaml": "tags: [{ name: A, role: state, init: 2 }, { name: a, role: state, init: 1 }]"}, []string{"+state A init=2"}, nil},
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
	if all := fmt.Sprintf("%+v", stands(t, nil, secret)); strings.Contains(all, "AAAAAAAAAA") || strings.Contains(all, "MIIE") || !strings.Contains(all, "pem.yaml holds what looks like a private key") {
		t.Error(all)
	}
	names, files := []string{}, map[string]string{}
	for i := range maxStandsFiles + 9 {
		n := fmt.Sprintf("t%02d.yaml", i)
		names, files[n] = append(names, n), fmt.Sprintf("- { name: T%d, role: state, init: 1 }", i)
	}
	files["nautilus.yaml"] = "tag-files: [" + strings.Join(names, ", ") + "]"
	got = stands(t, nil, files)[0]
	if len(got.Values) != maxStandsFiles || len(got.Unread) != 2 || !strings.HasPrefix(got.Unread[0], "Not read: all that tag-files names after the first 50 files") || !strings.HasSuffix(got.Unread[1], "t58.yaml.") {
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
	got := (&Builder{WS: w}).standsOn(context.Background(), w.main, to, diff)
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
