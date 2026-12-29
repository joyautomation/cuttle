package serve

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/contract"
)

// The manifests of the two versions that testdata/stays.json is from: what the real unit had
// saved under each, and the first save of a load of the other one on that.
const staysV1 = "retain: { file: retain.json }\ntags:\n" +
	"  - { name: Setpoint, role: setpoint, type: REAL, init: 50.0 }\n  - { name: Still, role: setpoint, type: REAL, init: 70.0 }\n" +
	"  - { name: Same, role: setpoint, type: REAL, init: 33.0 }\n  - { name: Whole, role: setpoint, type: DINT, init: 4 }\n" +
	"  - { name: NoType, role: setpoint, init: 21.0 }\n  - { name: Flag, role: setpoint, type: BOOL, init: false }\n" +
	"  - { name: Prog, role: setpoint, type: REAL, init: 5.0 }\n  - { name: Rng, role: setpoint, type: REAL, init: 10.0, min: 0, max: 100 }\n" +
	"  - { name: Dur, role: setpoint, type: TIME, init: T#5s }\n  - { name: Txt, role: setpoint, type: STRING, init: \"one\" }\n" +
	"  - { name: Lim, role: setpoint, type: Limits, init: { Hi: 30.0, On: false } }\n  - { name: Kick, role: setpoint, type: BOOL, init: false }\n"

var staysV2 = strings.NewReplacer("50.0", "55.0", "70.0", "75.0", "init: 4 ", "init: 9 ", "21.0", "22.0", "name: Flag, role: setpoint, type: BOOL, init: false", "name: Flag, role: setpoint, type: BOOL, init: true",
	"init: 5.0", "init: 8.0", "init: 10.0", "init: 11.0", "max: 100", "max: 40", "T#5s", "T#7s", "one", "two", "Hi: 30.0", "Hi: 35.0").Replace(staysV1)

func staysFixture(t *testing.T) map[string]savedState {
	t.Helper()
	b, err := os.ReadFile("testdata/stays.json")
	var f map[string]savedState
	if err != nil || json.Unmarshal(b, &f) != nil || len(f) != 4 {
		t.Fatal(err, len(f))
	}
	return f
}

func unitDir(t *testing.T, manifest string) string {
	t.Helper()
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "nautilus.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	return d
}

func stayKinds(vs []LostValue) map[string]string {
	return kindsOf(&contract.Lost{Lines: stayLines(vs)})
}

func TestStaysOfARealUnit(t *testing.T) {
	f := staysFixture(t)
	one, two := unitDir(t, staysV1), unitDir(t, staysV2)
	in1, in2 := inits(f["load2"].ParamBases), inits(f["load1"].ParamBases)
	knows := func(in inits) func() (inits, bool) { return func() (inits, bool) { return in, true } }

	vs, known := staying{before: f["plant1"], after: f["load1"], inits: in2}.stays(two, one, knows(in1))
	want := map[string]string{contract.StaysInit: "Flag NoType P102.SpeedSP Still Whole",
		contract.StaysValue: "P101.SpeedSP Prog Rng Setpoint", contract.StaysOther: "Dur Lim Txt"}
	if got := stayKinds(vs); !known || !reflect.DeepEqual(got, want) {
		t.Errorf("the change: %v", got)
	}
	for _, v := range vs {
		switch v.Name {
		case "Setpoint":
			if string(v.Was) != "61.5" || string(v.Started) != "55" {
				t.Errorf("%s: %s, new %s", v.Name, v.Was, v.Started)
			}
		case "Dur":
			if v.Was != nil || v.Started != nil {
				t.Errorf("more than the name of %s: %+v", v.Name, v)
			}
		}
	}
	vs, known = staying{before: f["plant2"], after: f["load2"], inits: in1}.stays(one, two, func() (inits, bool) {
		t.Error("the revert asks for what isn't needed")
		return nil, false
	})
	if len(vs) != 0 || !known {
		t.Errorf("the revert: %v", stayKinds(vs))
	}
	// The next change leaves the values alone: that they stay is an earlier one's doing.
	vs, _ = staying{before: f["plant2"], after: f["load1"], inits: in2}.stays(two, two, knows(in2))
	if len(vs) != 0 {
		t.Errorf("the change after it: %v", stayKinds(vs))
	}
}

func TestStaysRule(t *testing.T) {
	const val, base, unsure = contract.StaysValue, contract.StaysInit, contract.StaysUnsure
	for _, c := range []struct {
		name, before, after, inits, old string // old "": not known
		gone                            []LostValue
		want                            map[string]string
	}{
		{name: "still the old one", before: `{"tags":{"A":70},"paramBases":{"A":70}}`, after: `{"tags":{"A":70}}`, inits: `{"A":75}`, old: `{"A":70}`, want: map[string]string{base: "A"}},
		{name: "the old one isn't known", before: `{"tags":{"A":70},"paramBases":{"A":70}}`, after: `{"tags":{"A":70}}`, inits: `{"A":75}`, want: map[string]string{unsure: "A"}},
		{name: "the program moved it", before: `{"tags":{"A":70},"paramBases":{"A":70}}`, after: `{"tags":{"A":72}}`, inits: `{"A":75}`, old: `{"A":70}`, want: map[string]string{contract.StaysOther: "A"}},
		{name: "a number is a number", before: `{"tags":{"A":70}}`, after: `{"tags":{"A":70}}`, inits: `{"A":70.0}`, old: `{"A":60}`},
		{name: "the project didn't move past it", before: `{"tags":{"A":71},"paramBases":{"A":70.0}}`, after: `{"tags":{"A":71}}`, inits: `{"A":70}`, old: `{"A":75}`},
		{name: "an earlier change brought it", before: `{"tags":{"A":70},"paramBases":{"A":70}}`, after: `{"tags":{"A":70}}`, inits: `{"A":75}`, old: `{"A":75.0}`},
		{name: "no bases", before: `{"tags":{"A":70}}`, after: `{"tags":{"A":70}}`, inits: `{"A":75}`, old: `{"A":70}`, want: map[string]string{val: "A"}},
		{name: "a parameter that is new", before: `{"tags":{"A":70}}`, after: `{"tags":{"A":70}}`, inits: `{"A":75}`, old: `{}`, want: map[string]string{val: "A"}},
		{name: "nothing saved under the name", before: `{"tags":{"B":70}}`, after: `{"tags":{"A":75,"B":70}}`, inits: `{"A":75}`, old: `{"A":70}`},
		{name: "a null", before: `{"tags":{"A":null}}`, after: `{"tags":{"A":75}}`, inits: `{"A":75}`, old: `{"A":70}`},
		{name: "not saved any more", before: `{"tags":{"A":70}}`, after: `{"tags":{}}`, inits: `{"A":75}`, old: `{"A":70}`},
		{name: "it doesn't fit", before: `{"tags":{"A":70.5}}`, after: `{"tags":{"A":76}}`, inits: `{"A":75}`, old: `{"A":70}`, gone: []LostValue{{What: "tag", Name: "A"}}},
		{name: "the program set the new one", before: `{"tags":{"A":70}}`, after: `{"tags":{"A":75}}`, inits: `{"A":75}`, old: `{"A":70}`},
		{name: "a BOOL", before: `{"tags":{"A":false},"paramBases":{"A":false}}`, after: `{"tags":{"A":false}}`, inits: `{"A":true}`, old: `{"A":false}`, want: map[string]string{base: "A"}},
		{name: "members", before: `{"members":{"P1":{"SP":{"type":"REAL","value":4},"[1].X":{"type":"REAL","value":5}}},"paramBases":{"P1.SP":4,"P1[1].X":4}}`,
			after: `{"members":{"P1":{"SP":{"type":"REAL","value":4},"[1].X":{"type":"REAL","value":5}}}}`, inits: `{"P1.SP":6,"P1[1].X":6}`, old: `{"P1.SP":4,"P1[1].X":4}`,
			want: map[string]string{base: "P1.SP", val: "P1[1].X"}},
		{name: "members that aren't plain", before: `{"members":{"P1":{"T":{"type":"TIME","value":5000},"S":{"type":"STRING","value":"one"},"M":{"type":"Mode","value":1}}},"paramBases":{"P1.T":5000,"P1.S":"one","P1.M":1}}`,
			after: `{"members":{"P1":{"T":{"type":"TIME","value":5000},"S":{"type":"STRING","value":"one"},"M":{"type":"Mode","value":1}}}}`, inits: `{"P1.T":7000,"P1.S":"two","P1.M":1}`, old: `{"P1.T":5000,"P1.S":"one","P1.M":2}`,
			want: map[string]string{contract.StaysOther: "P1.S P1.T"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := staying{before: parsed(t, c.before), after: parsed(t, c.after), gone: c.gone}
			json.Unmarshal([]byte(c.inits), &s.inits)
			var old inits
			json.Unmarshal([]byte(c.old), &old)
			if c.want == nil {
				c.want = map[string]string{}
			}
			vs := s.params(old, old != nil)
			if got := stayKinds(vs); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
			for _, v := range vs {
				if named := v.Kind == contract.StaysOther; named != (v.Was == nil) || named != (v.Started == nil) {
					t.Errorf("the values of %s: %+v", v.Name, v)
				}
			}
		})
	}
}

// staysHost is a host whose unit u runs c1, with SP at its initial value 71.25; c3 makes that 75.
func staysHost(t *testing.T) (*savedHost, func(commit string) string) {
	s := newSavedHost(t)
	export := s.h.Export
	s.h.Export = func(ctx context.Context, commit, dir string) error {
		if err := export(ctx, commit, dir); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, "units", "u", "version"), []byte(commit), 0o644)
	}
	if ua := s.apply("c1", "", nil); !ua.OK {
		t.Fatalf("%+v", ua)
	}
	s.saves(`{"tags":{"SP":71.25},"paramBases":{"SP":71.25}}`)
	return s, func(commit string) string {
		dir, err := s.h.export(s.h.Ctx, commit)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		return dir
	}
}

// loadOf is the answer of a load whose naut saved first.
func loadOf(t *testing.T, saved, first string) DryAnswer {
	t.Helper()
	a := DryAfter([]byte(saved), []byte(first), []byte("sim-only: started from the project's retain.json: 1 tag, 0 instances with retained members, 0 tasks with retained locals\n"))
	if a.Why != "" {
		t.Fatalf("%+v", a)
	}
	return *a
}

const (
	spOld = `{"tags":{"SP":71.25},"paramBases":{"SP":71.25}}`
	spNew = `{"tags":{"SP":71.25},"paramBases":{"SP":75}}` // what a load of c3 saves first
)

func TestTheResultSaysWhatStays(t *testing.T) {
	s, dir := staysHost(t)
	a, loads := loadOf(t, spOld, spNew), 0
	s.h.AddStays(s.h.Ctx, &a, "u", dir("c3"), func(string) DryAnswer { loads++; return loadOf(t, spOld, spOld) })
	if got := kindsOf(&contract.Lost{Lines: a.Stays}); !reflect.DeepEqual(got, map[string]string{contract.StaysInit: "SP"}) || loads != 1 {
		t.Fatalf("before the approval: %v after %d loads", got, loads)
	}
	b := loadOf(t, spOld, spNew) // the initial values of what runs are kept now
	s.h.AddStays(s.h.Ctx, &b, "u", dir("c3"), func(string) DryAnswer { loads++; return DryAnswer{} })
	if loads != 1 || len(b.Stays) != 1 {
		t.Errorf("asked again: %d loads, %+v", loads, b.Stays)
	}
	ua := s.apply3(spOld+" ", "")
	if !ua.OK || ua.Lost != nil || !reflect.DeepEqual(kindsOf(ua.Stays), map[string]string{contract.StaysInit: "SP"}) || ua.Stays.At.IsZero() {
		t.Fatalf("%+v, stays %+v", ua, ua.Stays)
	}
	if b, _ := json.Marshal(ua); strings.Contains(string(b), "71.25") {
		t.Errorf("the result has a value: %s", b)
	}
	vs, why := s.h.LostValues(s.h.Ctx, "u", "c3", *ua.Stays)
	if why != "" || len(vs) != 1 || string(vs[0].Was) != "71.25" || string(vs[0].Started) != "75" {
		t.Errorf("the values: %+v %q", vs, why)
	}
	// Nothing was lost, so the card of a revert has nothing to offer.
	l, _, err := s.h.LostAt(s.h.Ctx, "u", func(ls []contract.LostList) (int, error) { return len(ls) - 1, nil })
	if err != nil || len(l.Values) != 0 || l.Some {
		t.Errorf("the revert's list: %+v %v", l, err)
	}
}

// What wasn't found out before the approval isn't guessed after it.
func TestTheResultSaysNothingWithoutTheLoad(t *testing.T) {
	s, dir := staysHost(t)
	a := loadOf(t, spOld, spNew)
	s.h.AddStays(s.h.Ctx, &a, "u", dir("c3"), func(string) DryAnswer { return DryAnswer{Why: contract.SavedNoSave} })
	if got := kindsOf(&contract.Lost{Lines: a.Stays}); !reflect.DeepEqual(got, map[string]string{contract.StaysUnsure: "SP"}) {
		t.Fatalf("without the version that runs: %v", got)
	}
	if ua := s.apply3(spOld+" ", ""); !ua.OK || ua.Lost != nil || ua.Stays != nil {
		t.Errorf("%+v, stays %+v", ua, ua.Stays)
	}
}

func TestInitsAreKeptByWhatIsInTheFolder(t *testing.T) {
	h, _ := fakeHost(t)
	in := inits{"SP": json.RawMessage("70")}
	first := unitDir(t, "a: 1\n")
	h.writeInits("u", first, in)
	if got, ok := h.readInits("u", unitDir(t, "a: 1\n")); !ok || !reflect.DeepEqual(got, in) {
		t.Errorf("the same files elsewhere: %v %v", got, ok)
	}
	if _, ok := h.readInits("u", unitDir(t, "a: 2\n")); ok {
		t.Error("other files")
	}
	for i := range keepInits {
		h.writeInits("u", unitDir(t, "b: "+strings.Repeat("x", i)+"\n"), in)
	}
	if ents, err := os.ReadDir(h.initsDir("u")); err != nil || len(ents) != keepInits {
		t.Errorf("%d are kept: %v", len(ents), err)
	}
	if _, ok := h.readInits("u", first); ok {
		t.Error("the oldest is still there")
	}
}

// A person who had an old value put back knows that it isn't the initial one.
func TestAValuePutBackIsNotSaidToStay(t *testing.T) {
	now := parsed(t, `{"tags":{"A":71.5,"B":3},"members":{"P":{"X":{"type":"REAL","value":9},"Y":{"type":"REAL","value":2}}}}`)
	got := notPutBack([]byte(`{"tags":{"A":5,"B":3},"members":{"P":{"X":{"type":"REAL","value":1},"Y":{"type":"REAL","value":2}}}}`), now)
	if _, a := got.Tags["A"]; a || string(got.Tags["B"]) != "3" || len(got.Members["P"]) != 1 {
		t.Errorf("%+v", got)
	}
	if len(flat(notPutBack([]byte(`{`), now))) != 0 {
		t.Error("what can't be compared is claimed")
	}
}
