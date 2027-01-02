package unitvalue

import (
	"io/fs"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// What naut decodes a file into, as far as it concerns values: another way to read it than this package's.
type nautTag struct {
	Name string   `yaml:"name"`
	Role string   `yaml:"role"`
	Init any      `yaml:"init"`
	Min  *float64 `yaml:"min"`
	Max  *float64 `yaml:"max"`
}
type nautDelays struct {
	ID  string  `yaml:"id"`
	Tag string  `yaml:"tag"`
	On  *string `yaml:"on-delay"`
	Off *string `yaml:"off-delay"`
}
type nautManifest struct {
	Tags   []nautTag `yaml:"tags"`
	Alarms struct {
		Defaults nautDelays   `yaml:"defaults"`
		Defs     []nautDelays `yaml:"defs"`
	} `yaml:"alarms"`
}

func nautNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

// nautRefuses is why naut refuses a setpoint, "" if it doesn't.
func nautRefuses(t nautTag) string {
	if t.Min != nil && t.Max != nil && *t.Min > *t.Max {
		return "min above max"
	}
	if f, ok := nautNumber(t.Init); ok && ((t.Min != nil && f < *t.Min) || (t.Max != nil && f > *t.Max)) {
		return "init outside"
	}
	return ""
}

// Whatever the file: for naut one thing changes, it is the one that was asked for and of the same kind, and naut
// takes the limits.
func FuzzSetAsNautReadsIt(f *testing.F) {
	for _, s := range []string{tank, "tags: [{name: A, role: setpoint, init: 1, min: 0, max: 5}]", "tags:\n- name: A\n  role: setpoint\n  init: 1 # 1\n  min: 1\n  max: 1\n",
		"\uFEFFtags: [{name: A, role: setpoint, init: 1.5, min: 1, max: 2}]\n", "tags:\n- min: 1.0\n  name: é\n  role: setpoint\n  init: 1.5\n  max: 3\nalarms: {defaults: {on-delay: 0}, defs: [{tag: x, off-delay: 1.5h}]}\n",
		"a: |\n  init: 1\ntags: [{\"name\": \"A\", \"role\": \"setpoint\", \"init\": 1, 'min': 0}]", "tags:\n- ? init\n  : 1\n  name: A\n  role: setpoint\n  ? max\n  : 4\n",
		"\uFEFFtags: [{name: A, role: setpoint, min: 5,\n init: 7, max: 9}]\n", "tags: [{name: A, role: setpoint, init: 7, min: ! 5}]\n"} {
		for _, to := range []string{"7", "0", "-3", "2.5", "0s", "true", "99999999999"} {
			f.Add([]byte(s), to)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte, to string) {
		var before nautManifest
		if yaml.Unmarshal(data, &before) != nil {
			return
		}
		l := Read(func(name string, most int64) ([]byte, error) {
			if name != Manifest {
				return nil, fs.ErrNotExist
			}
			return data, nil
		})
		for i, v := range l.Values {
			if i == 12 {
				return
			}
			out, err := l.Set(map[string]string{v.ID: to})
			if err != nil || len(out) == 0 {
				continue
			}
			var after nautManifest
			if err := yaml.Unmarshal(out[Manifest], &after); err != nil {
				t.Fatalf("naut's shape no longer decodes: %v\n%s", err, out[Manifest])
			}
			if len(after.Tags) != len(before.Tags) || len(after.Alarms.Defs) != len(before.Alarms.Defs) {
				t.Fatalf("rows changed\n%s", out[Manifest])
			}
			changed := 0
			for j, a := range after.Tags {
				b := before.Tags[j]
				if a.Name != b.Name || a.Role != b.Role {
					t.Fatalf("name/role changed\n%s", out[Manifest])
				}
				same := func(x, y *float64) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
				bi, bok := nautNumber(b.Init)
				ai, aok := nautNumber(a.Init)
				initSame := a.Init == b.Init || bok && aok && bi == ai
				if !initSame {
					changed++
					// the Go type that naut gets stays
					if _, ok := a.Init.(bool); ok != (v.Type == Switch) {
						t.Fatalf("init kind: %T -> %T\n%s", b.Init, a.Init, out[Manifest])
					}
					_, bf := b.Init.(float64)
					_, af := a.Init.(float64)
					if bf != af {
						t.Fatalf("init type changed: %T -> %T\n%s", b.Init, a.Init, out[Manifest])
					}
					if v.Kind != "setpoint" || v.Key != "init" || !strings.EqualFold(a.Name, v.Name) {
						t.Fatalf("another init changed (%s)\n%s", v.ID, out[Manifest])
					}
				}
				if !same(a.Min, b.Min) || !same(a.Max, b.Max) {
					changed++
					if v.Kind != "setpoint" || v.Key == "init" || !strings.EqualFold(a.Name, v.Name) {
						t.Fatalf("another limit changed (%s)\n%s", v.ID, out[Manifest])
					}
				}
				if !initSame || !same(a.Min, b.Min) || !same(a.Max, b.Max) {
					if why := nautRefuses(a); why != "" && strings.EqualFold(a.Role, "setpoint") {
						t.Fatalf("naut would refuse %q: %s (set %s to %q)\nbefore:\n%s\nafter:\n%s", a.Name, why, v.ID, to, data, out[Manifest])
					}
				}
			}
			dur := func(x, y *string, id string) {
				if (x == nil) != (y == nil) {
					t.Fatalf("delay came or went\n%s", out[Manifest])
				}
				if x == nil || *x == *y {
					return
				}
				changed++
				d, err := time.ParseDuration(*x)
				want, err2 := time.ParseDuration(to)
				if err != nil || err2 != nil || d != want || d < 0 || v.Type != Time || v.Name != id {
					t.Fatalf("delay of %q: %q after set %s to %q\n%s", id, *x, v.ID, to, out[Manifest])
				}
			}
			dur(after.Alarms.Defaults.On, before.Alarms.Defaults.On, "")
			dur(after.Alarms.Defaults.Off, before.Alarms.Defaults.Off, "")
			for j, a := range after.Alarms.Defs {
				id := a.ID
				if id == "" {
					id = a.Tag
				}
				dur(a.On, before.Alarms.Defs[j].On, id)
				dur(a.Off, before.Alarms.Defs[j].Off, id)
			}
			if changed > 1 {
				t.Fatalf("%d things changed for naut (set %s to %q)\n%s", changed, v.ID, to, out[Manifest])
			}
		}
	})
}
