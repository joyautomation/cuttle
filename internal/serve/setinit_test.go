package serve

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

// checks is what the card of a change to commit knows of staysHost's unit.
func checks(t *testing.T, s *savedHost, dir func(string) string, commit string) Stays {
	t.Helper()
	s.h.SaveRetain()
	a := loadOf(t, spOld, spNew)
	s.h.AddStays(s.h.Ctx, &a, "u", dir(commit), func(string) DryAnswer { return loadOf(t, spOld, spOld) })
	if len(a.StayValues) != 1 || a.Folder == "" {
		t.Fatalf("%+v", a)
	}
	return Stays{Folder: a.Folder, Values: a.StayValues}
}

// sets is a person who approves r-1 with a tick for each new initial value that has one.
func (s *savedHost) sets(st Stays) error {
	s.t.Helper()
	var ticks []string
	for _, v := range s.h.StaysNow("u", st).Values {
		if v.Tick != "" {
			ticks = append(ticks, v.Tick)
		}
	}
	if len(ticks) == 0 {
		s.t.Fatal("nothing can be ticked")
	}
	return s.h.KeepPutBack(s.h.Ctx, "u", "r-1", approvedAt, nil, st, ticks)
}

func (s *savedHost) wantsSet(has, became string) {
	s.t.Helper()
	if got := s.has(); got != has {
		s.t.Errorf("it started on %s, want %s", got, has)
	}
	back, inits, ok := s.h.PutBackDone("u", "r-1", approvedAt)
	if got := kindsOf(&contract.Lost{Lines: PutBackLines(inits)}); !ok || len(back) != 0 || !reflect.DeepEqual(got, map[string]string{became: "SP"}) {
		s.t.Errorf("became %v, and of old values %v, want %s", got, back, became)
	}
}

func TestWhatCanBeSetToItsNewInitialValue(t *testing.T) {
	s, _ := staysHost(t)
	member := LostValue{Kind: contract.StaysValue, What: "member", Name: "P1.SP", Was: raw("4"), Started: raw("6"), Place: []string{"members", "P1", "SP"}, Type: "REAL"}
	tag := func(kind, name, was, init string) LostValue {
		return LostValue{Kind: kind, What: "tag", Name: name, Was: raw(was), Started: raw(init), Place: []string{"tags", name}}
	}
	st := Stays{Folder: "f", Values: []LostValue{member, tag(contract.StaysInit, "SP", "70", "75"),
		tag(contract.StaysUnsure, "U", "1", "2"), {Kind: contract.StaysOther, What: "tag", Name: "Dur"}}}
	const rest = `,"U":1,"Dur":5000},"members":{"P1":{"SP":{"type":"REAL","value":4}}}}`
	look := func(st Stays, file string) (lines map[string]string, ticks map[string]string) {
		t.Helper()
		s.keeps(file)
		ticks = map[string]string{}
		now := s.h.StaysNow("u", st)
		for _, v := range now.Values {
			if v.Tick != "" {
				ticks[v.Name] = v.Tick + " " + string(v.Was)
			}
		}
		return kindsOf(&contract.Lost{Lines: now.Lines()}), ticks
	}
	all := map[string]string{contract.StaysInit: "SP", contract.StaysValue: "P1.SP", contract.StaysUnsure: "U", contract.StaysOther: "Dur"}
	lines, first := look(st, `{"tags":{"SP":70`+rest)
	if !reflect.DeepEqual(lines, all) || len(first) != 2 || first["SP"] == "" || first["P1.SP"] == "" {
		t.Fatalf("%v, ticks %v", lines, first)
	}
	if _, again := look(st, `{"tags": {"SP": 70`+rest); !reflect.DeepEqual(first, again) {
		t.Error("the same values have other ticks")
	}
	lines, now := look(st, `{"tags":{"SP":61.5`+rest)
	if !reflect.DeepEqual(lines, map[string]string{contract.StaysValue: "P1.SP SP", contract.StaysUnsure: "U", contract.StaysOther: "Dur"}) || !strings.HasSuffix(now["SP"], " 61.5") ||
		strings.Fields(now["SP"])[0] == strings.Fields(first["SP"])[0] || now["P1.SP"] != first["P1.SP"] {
		t.Errorf("a person wrote it: %v, ticks %v", lines, now)
	}
	other := Stays{Folder: "f", Values: []LostValue{tag(contract.StaysInit, "SP", "70", "76")}}
	if _, now := look(other, `{"tags":{"SP":70`+rest); now["SP"] == "" || now["SP"] == first["SP"] {
		t.Error("a tick doesn't stand for the new initial value")
	}
	for what, file := range map[string]string{"has the new one": `{"tags":{"SP":75.0` + rest, "has nothing": `{"tags":{"SP":null` + rest} {
		if lines, now := look(st, file); lines[contract.StaysInit] != "" || lines[contract.StaysValue] != "P1.SP" || now["SP"] != "" {
			t.Errorf("it %s: %v, ticks %v", what, lines, now)
		}
	}
	if lines, now := look(st, strings.Replace(`{"tags":{"SP":70`+rest, "REAL", "DINT", 1)); lines[contract.StaysValue] != "P1.SP" || now["P1.SP"] != "" {
		t.Errorf("a member of another type: %v, ticks %v", lines, now)
	}
	if lines, now := look(Stays{Values: st.Values}, `{"tags":{"SP":70`+rest); !reflect.DeepEqual(lines, all) || len(now) != 0 {
		t.Errorf("a version without a name: %v, ticks %v", lines, now)
	}
	if lines, now := look(st, `{"tags":`); !reflect.DeepEqual(lines, all) || len(now) != 0 {
		t.Errorf("a file that can't be read: %v, ticks %v", lines, now)
	}
}

func TestAChosenInitialValueIsWhatTheUnitStartsWith(t *testing.T) {
	s, dir := staysHost(t)
	st := checks(t, s, dir, "c3")
	if err := s.sets(st); err != nil {
		t.Fatal(err)
	}
	if p := s.h.PutBacks(); len(p) != 1 || len(p[0].Names) != 0 || !slices.Equal(p[0].Inits, []string{"SP"}) {
		t.Fatalf("%+v", p)
	}
	s.h.UsePutBack("u", "r-1", "c3", approvedAt)
	if ua := s.reverts("c3", "c1", nil); !ua.OK || ua.Lost != nil || ua.Stays != nil {
		t.Errorf("%+v, lost %+v, stays %+v", ua, ua.Lost, ua.Stays)
	}
	s.wantsSet(`{"paramBases":{},"tags":{"SP":75}}`, contract.PutDone)
}

// Main got another file of the unit after the approval.
func TestAChosenInitialValueIsOnlyForTheVersionThatWasSeen(t *testing.T) {
	s, dir := staysHost(t)
	if err := s.sets(checks(t, s, dir, "c3")); err != nil {
		t.Fatal(err)
	}
	// An old value isn't bound to it.
	f, _ := s.h.readPut("u", "r-1")
	f.Values = append(f.Values, tagPut("Old", "8.5", ""))
	if err := s.h.writePut("u", "r-1", f); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	if ua := s.reverts("c4", "c1", nil); !ua.OK {
		t.Fatalf("%+v", ua)
	}
	if got := s.has(); got != `{"paramBases":{"SP":71.25},"tags":{"Old":8.5,"SP":71.25}}` {
		t.Errorf("it started on %s", got)
	}
	back, inits, _ := s.h.PutBackDone("u", "r-1", approvedAt)
	if !reflect.DeepEqual(back, map[string][]string{contract.PutDone: {"Old"}}) || !reflect.DeepEqual(inits, map[string][]string{contract.PutMoved: {"SP"}}) {
		t.Errorf("old values %v, new initial ones %v", back, inits)
	}
	if got := string(s.h.withPutBack("u", "c4", []byte(spOld))); strings.Contains(got, "75") || !strings.Contains(got, "8.5") {
		t.Errorf("the start is said to have had %s", got)
	}
}

func TestAValueThatChangedAfterItsInitialValueWasChosen(t *testing.T) {
	s, dir := staysHost(t)
	st := checks(t, s, dir, "c3")
	ticks := []string{s.h.StaysNow("u", st).Values[0].Tick}
	if err := s.sets(st); err != nil {
		t.Fatal(err)
	}
	const now = `{"tags":{"SP":44},"paramBases":{"SP":71.25}}`
	s.saves(now)
	s.h.UsePutBack("u", "r-1", "c3", approvedAt)
	ua := s.reverts("c3", "c1", nil)
	if !ua.OK || !reflect.DeepEqual(kindsOf(ua.Stays), map[string]string{contract.StaysValue: "SP"}) {
		t.Errorf("%+v, stays %+v", ua, ua.Stays)
	}
	s.wantsSet(now, contract.PutChanged)
	s.h.DropPutBack("u", "r-1")
	if err := s.h.KeepPutBack(s.h.Ctx, "u", "r-1", approvedAt, nil, st, ticks); !errors.Is(err, ErrPutChanged) || len(s.h.PutBacks()) != 0 {
		t.Errorf("a tick from before: %v, %+v", err, s.h.PutBacks())
	}
}

// The version fails, and Cuttle was away too long for the copy.
func TestALateRollBackTakesTheInitialValueOut(t *testing.T) {
	s, dir := staysHost(t)
	if err := s.sets(checks(t, s, dir, "c2")); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	s.diesAt("copied", func() { s.apply("c2", "c1", nil) })
	if !strings.Contains(s.saved(), "75") {
		t.Fatalf("nothing was put in, so this shows nothing: %s", s.saved())
	}
	s.copiesAge(late)
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	if ua := s.apply("c2", "", map[string]string{"u": "c1"}); ua.OK || !ua.RolledBack || ua.Commit != "c1" {
		t.Fatalf("%+v", ua)
	}
	var is savedState
	if err := json.Unmarshal([]byte(s.has()), &is); err != nil || string(is.Tags["SP"]) != "71.25" || string(is.ParamBases["SP"]) != "71.25" {
		t.Errorf("it started on %s", s.has())
	}
	if _, inits, _ := s.h.PutBackDone("u", "r-1", approvedAt); !reflect.DeepEqual(inits, map[string][]string{contract.PutUndone: {"SP"}}) {
		t.Errorf("became %v", inits)
	}
}

// Only one value fits in a place, whichever list it is from.
func TestAnOldAndANewInitialValueForOnePlace(t *testing.T) {
	s := lostBoth(t)
	l, _, err := s.h.LostAt(s.h.Ctx, "u", by3)
	if err != nil {
		t.Fatal(err)
	}
	st := Stays{Folder: "f", Values: []LostValue{{Kind: contract.StaysValue, What: "tag", Name: "SP", Was: raw("86420"), Started: raw("50"), Place: []string{"tags", "SP"}}}}
	ticks := []string{s.h.StaysNow("u", st).Values[0].Tick, ""}
	for _, v := range l.Values {
		if v.Name == "SP" {
			ticks[1] = v.Tick
		}
	}
	if ticks[0] == "" || ticks[1] == "" || ticks[0] == ticks[1] {
		t.Fatalf("%v", ticks)
	}
	keep := func(ticks ...string) error {
		return s.h.KeepPutBack(s.h.Ctx, "u", "r-1", approvedAt, []func([]contract.LostList) (int, error){by3}, st, ticks)
	}
	if err := keep(ticks...); !errors.Is(err, ErrPutChanged) || len(s.h.PutBacks()) != 0 {
		t.Errorf("both: %v", err)
	}
	for i, set := range []bool{true, false} {
		if err := keep(ticks[i]); err != nil {
			t.Fatal(err)
		}
		if f, ok := s.h.readPut("u", "r-1"); !ok || len(f.Values) != 1 || f.Values[0].Set != set || (f.Folder != "") != set {
			t.Errorf("%+v", f)
		}
	}
	if b, err := os.ReadFile(filepath.Join(s.h.beforeDir("u"), "r-1.back")); err != nil || strings.Contains(string(b), "folder") {
		t.Errorf("%s %v", b, err)
	}
}

// Two values can have one name. What is undone of the one isn't said of the other.
func TestUndoneOfTwoWithOneName(t *testing.T) {
	old := PutValue{Name: "A.B", Place: []string{"locals", "A", "B"}, Was: raw("1")}
	set := PutValue{Set: true, Name: "A.B", Place: []string{"members", "A", "B"}, Type: "REAL", Was: raw("2")}
	f := putFile{Approved: time.Now(), Values: []PutValue{old, set}, Done: linesOf(contract.PutDone, []PutValue{old, set}),
		Notes: []putNote{{Place: old.Place}, {Place: set.Place}}}
	got := f.undoneAs([][]string{set.Place}, [][]string{old.Place})
	want := []putLine{{Kind: contract.PutUndone, Set: true, Names: []string{"A.B"}}, {Kind: contract.PutLeft, Names: []string{"A.B"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	// The old one was there already, so it has no note, and its line comes first.
	f.Notes = f.Notes[1:]
	got = f.undoneAs([][]string{set.Place}, nil)
	want = []putLine{{Kind: contract.PutDone, Names: []string{"A.B"}}, {Kind: contract.PutUndone, Set: true, Names: []string{"A.B"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}

// A file that doesn't say for which version its new initial values are has none to put in.
func TestAChoiceThatNamesNoVersion(t *testing.T) {
	old, set := tagPut("Old", "8.5", ""), tagPut("SP", "75", "71.25")
	set.Set = true
	vs, moved := putFile{Values: []PutValue{old, set}}.values(t.TempDir())
	if !reflect.DeepEqual(vs, []PutValue{old}) || !reflect.DeepEqual(moved, []PutValue{set}) {
		t.Errorf("in %+v, moved %+v", vs, moved)
	}
}
