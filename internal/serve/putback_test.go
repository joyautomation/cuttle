package serve

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

func raw(s string) json.RawMessage {
	if s == "" {
		return nil
	}
	return json.RawMessage(s)
}

func tagPut(name, was, seen string) PutValue {
	return PutValue{Name: name, Place: []string{"tags", name}, Was: raw(was), Seen: raw(seen)}
}

func TestPutBackChangesOnlyWhatWasChosen(t *testing.T) {
	const saved = `{"version":3,"tags":{"SP":62,"Other":9007199254740993,"Wide":1.10,"S":"a<b","N":null},` +
		`"members":{"P1":{"SP":{"type":"DINT","value":5},"[1].K":{"type":"REAL","value":1.0}},"P2":{"SP":{"type":"REAL","value":2}}},` +
		`"locals":{"Main":{"N":7},"Slow":{"N":8}},` +
		`"paramBases":{"SP":62,"N":5,"Other":1,"P1.SP":5,"P1[1].K":0.5,"P2.SP":3},` +
		`"paramEdits":{"SP":{"by":"a","atMs":9007199254740993,"val":62},"Other":{"by":"b"},"P1.SP":{"by":"a"}},` +
		`"paramCommitted":{"SP":62,"P1.SP":5},"programs":{"Main":{"x":1.50}}}`
	for _, c := range []struct {
		name          string
		v             []PutValue
		want          map[string]string // what differs then: by path, "" for gone
		done, changed string
	}{
		{"a tag", []PutValue{tagPut("SP", "71.50", "62")}, map[string]string{"tags.SP": "71.50", "paramBases.SP": "", "paramEdits.SP": ""}, "SP", ""},
		{"a removed tag", []PutValue{tagPut("Old", `{"A":[1,2.0]}`, "")}, map[string]string{"tags.Old": `{"A":[1,2.0]}`}, "Old", ""},
		{"a null counts as nothing", []PutValue{tagPut("N", "9007199254740995", "")}, map[string]string{"tags.N": "9007199254740995", "paramBases.N": ""}, "N", ""},
		{"seen as null", []PutValue{tagPut("N", "5", "null")}, map[string]string{"tags.N": "5", "paramBases.N": ""}, "N", ""},
		{"there already, of another type", []PutValue{{Name: "P1.SP", Place: []string{"members", "P1", "SP"}, Type: "REAL", Was: raw("5"), Seen: raw("4")}}, nil, "", "P1.SP"},
		{"a member there already", []PutValue{{Name: "P2.SP", Place: []string{"members", "P2", "SP"}, Type: "REAL", Was: raw("2"), Seen: raw("4")}}, nil, "P2.SP", ""},
		{"a member, with its type", []PutValue{{Name: "P1.SP", Place: []string{"members", "P1", "SP"}, Type: "REAL", Was: raw("4.5"), Seen: raw("5")}},
			map[string]string{"members.P1.SP": `{"type":"REAL","value":4.5}`, "paramBases.P1.SP": "", "paramEdits.P1.SP": ""}, "P1.SP", ""},
		{"a member of an array of instances", []PutValue{{Name: "P1[1].K", Place: []string{"members", "P1", "[1].K"}, Type: "REAL", Was: raw("4"), Seen: raw("1.0")}},
			map[string]string{"members.P1.[1].K": `{"type":"REAL","value":4}`, "paramBases.P1[1].K": ""}, "P1[1].K", ""},
		{"a member of an instance that is gone", []PutValue{{Name: "P9.SP", Place: []string{"members", "P9", "SP"}, Type: "REAL", Was: raw("4")}},
			map[string]string{"members.P9.SP": `{"type":"REAL","value":4}`}, "P9.SP", ""},
		{"a variable", []PutValue{{Name: "Main.N", Place: []string{"locals", "Main", "N"}, Was: raw("3"), Seen: raw("7")}}, map[string]string{"locals.Main.N": "3"}, "Main.N", ""},
		{"changed since", []PutValue{tagPut("SP", "71.5", "61"), tagPut("Other", "2", "9007199254740992"), tagPut("Old", "1", "4")}, nil, "", "SP Other Old"},
		{"there already", []PutValue{tagPut("SP", "62", "61")}, nil, "SP", ""},
		{"one of two", []PutValue{tagPut("SP", "1", "62"), tagPut("Wide", "2", "3")}, map[string]string{"tags.SP": "1", "paramBases.SP": "", "paramEdits.SP": ""}, "SP", "Wide"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, lines, notes, err := putBack([]byte(saved), c.v, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, l := range lines {
				got[l.Kind] = strings.Join(l.Names, " ")
			}
			if got[contract.PutDone] != c.done || got[contract.PutChanged] != c.changed {
				t.Errorf("says %v", got)
			}
			before, after := leaves(t, saved), leaves(t, string(out))
			for k, v := range c.want {
				if after[k] != v {
					t.Errorf("%s is %q, want %q", k, after[k], v)
				}
				delete(before, k)
				delete(after, k)
			}
			if !reflect.DeepEqual(before, after) {
				t.Errorf("something else changed:\n%v\n%v", before, after)
			}
			back, gone, _, err := takeOut(out, putFile{Values: c.v, Notes: notes})
			if before, after := leaves(t, saved), leaves(t, string(back)); err != nil || len(gone) != len(notes) || !reflect.DeepEqual(before, after) {
				t.Errorf("taken out again: %v %v\n%v\n%v", gone, err, before, after)
			}
		})
	}
	if out, _, _, err := putBack(nil, []PutValue{tagPut("SP", "1", "")}, nil); err != nil || !reflect.DeepEqual(leaves(t, string(out)), leaves(t, `{"tags":{"SP":1}}`)) {
		t.Errorf("into a unit that has nothing saved: %s %v", out, err)
	}
	for _, bad := range []string{`null`, `[]`, `{"tags":[]}`, `{"tags":{"SP":62}`, `{"tags":{"SP":62},"members":{"P1":3}}`} {
		if _, _, _, err := putBack([]byte(bad), []PutValue{tagPut("SP", "1", "62")}, nil); err == nil {
			t.Errorf("%q is taken", bad)
		}
	}
}

// leaves are the entries of a saved file by path, down to where a value begins, with its own bytes.
func leaves(t *testing.T, s string) map[string]string {
	t.Helper()
	out := map[string]string{}
	var walk func(path string, depth int, v json.RawMessage)
	walk = func(path string, depth int, v json.RawMessage) {
		var m map[string]json.RawMessage
		if depth == 0 || json.Unmarshal(v, &m) != nil || m == nil {
			var x string
			if json.Unmarshal(v, &x) == nil && string(v) != "null" {
				out[path] = "text " + x // < can be written another way
				return
			}
			out[path] = string(compact(v))
			return
		}
		for k, v := range m {
			walk(path+"."+k, depth-1, v)
		}
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &top); err != nil {
		t.Fatal(err)
	}
	depth := map[string]int{"members": 2, "locals": 2, "tags": 1, "paramBases": 1, "paramEdits": 1, "paramCommitted": 1}
	for k, v := range top {
		walk(k, depth[k], v)
	}
	return out
}

func TestWhichLostValuesCanBePutBack(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	if err := writeSynced(s.h.lostPath("u", 9), []byte(`{"commit":"c3","from":"c1","open":true,"lost":{"n":9,"at":"2026-12-20T14:02:00Z","lines":[]},"values":[`+
		`{"kind":"lost-type","what":"tag","name":"SP","was":71.5},`+ // from before the list had a place
		`{"kind":"lost-type","what":"tag","name":"Cfg.SP","was":1},`+
		`{"kind":"lost-type","what":"member","name":"P1.SP","was":4},`+
		`{"kind":"lost-type","what":"member","name":"P2.SP","was":4,"place":["members","P2","SP"]},`+
		`{"kind":"lost-type","what":"member","name":"P3.SP","was":4,"place":["members","P3","SP"],"type":"REAL"},`+
		`{"kind":"lost-type","what":"variable","name":"Main.N","was":3},`+
		`{"kind":"lost-type","what":"variable","name":"Main.M","was":3,"place":["locals","Main","M"]},`+
		`{"kind":"lost-type","name":"Old","was":3}]}`)); err != nil {
		t.Fatal(err)
	}
	// The picked list is of a start on c3, which this unit doesn't run: its port answers all the same.
	offered := func(saved string) (names string, ticks map[string]string) {
		s.keeps(saved)
		l, _, err := s.h.LostAt(s.h.Ctx, "u", by3)
		if err != nil {
			t.Fatal(err)
		}
		ticks = map[string]string{}
		for _, v := range l.Values {
			if (v.Tick == "") != (v.Fit == "") {
				t.Errorf("%s: %+v", v.Name, v)
			}
			if v.Tick != "" {
				names += v.Name + " "
				ticks[v.Name] = v.Tick
			}
		}
		return names, ticks
	}
	names, first := offered(`{"tags":{"SP":62}}`)
	if names != "SP P3.SP Main.M " {
		t.Errorf("offered: %s", names)
	}
	if _, again := offered(`{"tags": {"SP": 62}, "locals":{"Main":{"Else":1}}}`); !reflect.DeepEqual(first, again) {
		t.Error("the same values have other ticks")
	}
	names, _ = offered(`{"tags":{"SP":71.5}}`)
	if vs, err := s.h.LostToPut(s.h.Ctx, "u", by3); err != nil || names != "P3.SP Main.M " || len(vs) != 3 || vs[0].Name != "SP" {
		t.Errorf("SP is as it was: offered %s, checked %+v %v", names, vs, err)
	}
	if _, now := offered(`{"tags":{"SP":63}}`); now["SP"] == first["SP"] || now["P3.SP"] != first["P3.SP"] {
		t.Error("a tick doesn't stand for the present value, or for another's")
	}
	s.h.mu.Lock()
	answer := filepath.Join(s.h.roots["u"], "answer")
	s.h.mu.Unlock()
	os.WriteFile(answer, []byte("401"), 0o600)
	if names, _ := offered(`{"tags":{"SP":62}}`); names != "" {
		t.Errorf("offered although the unit asks for a sign-in: %s", names)
	}
}

// A tick stands for the values and not for how the file is laid out. A value that says why it has
// no present one has none, and an empty tick chooses nothing.
func TestWhatATickStandsForInAPutBack(t *testing.T) {
	tick := func(seen, why string) string {
		v := WasLost{NowWhy: why, put: tagPut("Lim", `{"Hi":1}`, seen)}
		v.offer("u")
		return v.Tick
	}
	if x := tick(`{"Hi":2}`, ""); x == "" || x != tick(`{ "Hi": 2 }`, "") || x == tick(`{"Hi":3}`, "") {
		t.Error("the tick isn't that of the values")
	}
	if tick("", LostNoWord) != "" {
		t.Error("one without a word on the present value has a tick")
	}
	s := newSavedHost(t)
	s.runsA()
	if err := writeSynced(s.h.lostPath("u", 9), []byte(`{"commit":"c3","from":"c1","open":true,"lost":{"n":9,"at":"2026-12-20T14:02:00Z","lines":[]},"values":[`+
		`{"kind":"lost-type","what":"member","name":"P1.SP","was":4}]}`)); err != nil {
		t.Fatal(err)
	}
	if l, _, err := s.h.LostAt(s.h.Ctx, "u", by3); err != nil || len(l.Values) != 1 || l.Values[0].Tick != "" {
		t.Fatalf("this shows nothing: %+v %v", l, err)
	}
	if err := s.h.KeepPutBack(s.h.Ctx, "u", "r-1", approvedAt, []func([]contract.LostList) (int, error){by3}, Stays{}, []string{""}); err != ErrPutChanged {
		t.Errorf("an empty tick: %v", err)
	}
}

var approvedAt = time.Date(2026, 12, 25, 9, 0, 0, 123456789, time.UTC)

// lostBoth has u run c3, which lost both of its values.
func lostBoth(t *testing.T) *savedHost {
	t.Helper()
	s := newSavedHost(t)
	s.runsA()
	if ua := s.apply3(`{"tags":{"SP":86420}}`, refusedLine(spRefused)); !ua.OK || ua.Lost == nil {
		t.Fatalf("%+v", ua)
	}
	s.h.SaveRetain()
	return s
}

// chooses is a person who approves request r-1 with the ticks for names.
func (s *savedHost) chooses(names ...string) error {
	s.t.Helper()
	l, _, err := s.h.LostAt(s.h.Ctx, "u", by3)
	if err != nil {
		s.t.Fatal(err)
	}
	var ticks []string
	for _, v := range l.Values {
		for _, n := range names {
			if v.Name == n {
				ticks = append(ticks, v.Tick)
			}
		}
	}
	if len(ticks) != len(names) {
		s.t.Fatalf("not all of %v can be ticked: %+v", names, l.Values)
	}
	return s.h.KeepPutBack(s.h.Ctx, "u", "r-1", approvedAt, []func([]contract.LostList) (int, error){by3}, Stays{}, ticks)
}

// reverts applies commit, whose controller saves once what it was started with, as naut does.
func (s *savedHost) reverts(commit, prev string, back map[string]string) contract.UnitApply {
	s.t.Helper()
	h := s.h
	go func() {
		for range 2000 {
			if h.Running()["u"] == commit {
				s.saves(s.has())
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	return s.apply(commit, prev, back)
}

func (s *savedHost) became() string {
	by, _, ok := s.h.PutBackDone("u", "r-1", approvedAt)
	if !ok {
		return "no choice"
	}
	var out []string
	for _, l := range PutBackLines(by) {
		out = append(out, l.Kind+" "+strings.Join(l.Names, " "))
	}
	return strings.Join(out, ", ")
}

func TestAChosenValueIsInWhatTheRevertStartsOn(t *testing.T) {
	s := lostBoth(t)
	if err := s.chooses("SP", "Pulses"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(s.h.putPath("u", "r-1")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the file: %v %v", fi, err)
	}
	if p := s.h.PutBacks(); len(p) != 1 || p[0].Request != "r-1" || p[0].Unit != "u" || !p[0].Approved.Equal(approvedAt) || len(p[0].Names) != 2 {
		t.Fatalf("%+v", p)
	}
	if got := s.became(); got != contract.PutNoStart+" Pulses SP" {
		t.Errorf("before the start: %s", got)
	}
	s.saves(`{"tags":{"SP":86420},"paramBases":{"SP":50}}`)
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	if ua := s.reverts("c4", "c3", nil); !ua.OK || ua.Lost != nil {
		t.Fatalf("%+v, lost %+v", ua, ua.Lost)
	}
	if got := s.has(); got != `{"paramBases":{},"tags":{"Pulses":9007199254740993,"SP":71.5}}` {
		t.Errorf("it started on %s", got)
	}
	if got := s.became(); got != contract.PutDone+" Pulses SP" {
		t.Errorf("became: %s", got)
	}
	if _, _, ok := s.h.PutBackDone("u", "r-1", approvedAt.Add(time.Nanosecond)); ok {
		t.Error("another approval has a choice")
	}
	if err := s.h.DropPutBack("u", "r-1"); err != nil || s.h.hasPutIn("u", "c4") || len(s.h.PutBacks()) != 0 || s.became() != "no choice" {
		t.Errorf("after it: %v, %s", err, s.became())
	}
	if err := s.h.DropPutBack("u", "r-1"); err != nil {
		t.Errorf("once more: %v", err)
	}
}

func TestAValueThatChangedAfterTheApprovalStays(t *testing.T) {
	s := lostBoth(t)
	if err := s.chooses("SP", "Pulses"); err != nil {
		t.Fatal(err)
	}
	s.saves(`{"tags":{"SP":44}}`) // Cuttle finds it at the stop
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	s.reverts("c4", "c3", nil)
	if got := s.has(); got != `{"tags":{"Pulses":9007199254740993,"SP":44}}` {
		t.Errorf("it started on %s", got)
	}
	if got := s.became(); got != contract.PutDone+" Pulses, "+contract.PutChanged+" SP" {
		t.Errorf("became: %s", got)
	}
}

func TestATickThatNoLongerHoldsKeepsNothing(t *testing.T) {
	s := lostBoth(t)
	l, _, _ := s.h.LostAt(s.h.Ctx, "u", by3)
	ticks := []string{l.Values[0].Tick, l.Values[1].Tick}
	s.keeps(`{"tags":{"SP":44}}`)
	if err := s.h.KeepPutBack(s.h.Ctx, "u", "r-1", approvedAt, []func([]contract.LostList) (int, error){by3}, Stays{}, ticks); !errors.Is(err, ErrPutChanged) || len(s.h.PutBacks()) != 0 {
		t.Errorf("%v, %+v", err, s.h.PutBacks())
	}
	if err := s.h.KeepPutBack(s.h.Ctx, "u", "r-1", approvedAt, []func([]contract.LostList) (int, error){by3}, Stays{}, []string{""}); !errors.Is(err, ErrPutChanged) {
		t.Errorf("an empty tick: %v", err)
	}
	testHookWrite = func(p string) error {
		if strings.HasSuffix(p, ".back") {
			return fmt.Errorf("open %s: %w", p, syscall.ENOSPC)
		}
		return nil
	}
	defer func() { testHookWrite = func(string) error { return nil } }()
	if err := s.chooses("SP"); err == nil || strings.Contains(err.Error(), s.h.StateDir) || len(s.h.PutBacks()) != 0 {
		t.Errorf("a full disk: %v", err)
	}
}

// Only the start on the tied commit, for that approval, follows it.
func TestOnlyTheRevertsOwnStartPutsBack(t *testing.T) {
	for name, tie := range map[string]func(h *NautHost){
		"nobody tied it":   func(h *NautHost) {},
		"another commit":   func(h *NautHost) { h.UsePutBack("u", "r-1", "c5", approvedAt) },
		"another approval": func(h *NautHost) { h.UsePutBack("u", "r-1", "c4", approvedAt.Add(time.Nanosecond)) },
		"another request":  func(h *NautHost) { h.UsePutBack("u", "r-2", "c4", approvedAt) },
		"another unit":     func(h *NautHost) { h.UsePutBack("v", "r-1", "c4", approvedAt) },
		"it was dropped": func(h *NautHost) {
			h.UsePutBack("u", "r-1", "c4", approvedAt)
			h.DropPutBack("u", "r-1")
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := lostBoth(t)
			if err := s.chooses("SP"); err != nil {
				t.Fatal(err)
			}
			tie(s.h)
			s.reverts("c4", "c3", nil)
			if got := s.has(); got != `{"tags":{"SP":86420}}` {
				t.Errorf("it started on %s", got)
			}
		})
	}
}

// A revert that fails takes its put-back with it, whether it ran or never started.
func TestAFailedRevertUndoesThePutBack(t *testing.T) {
	for _, starts := range []bool{true, false} {
		t.Run(fmt.Sprint(starts), func(t *testing.T) {
			s := lostBoth(t)
			if err := s.chooses("SP"); err != nil {
				t.Fatal(err)
			}
			s.h.UsePutBack("u", "r-1", "c2", approvedAt)
			had, inTheWay := "", s.h.recordPath("u")+".tmp" // with it no start gets further than the put-back
			old := testHookStep
			defer func() { testHookStep = old }()
			testHookStep = func(step string) {
				switch step {
				case "put in":
					b, _ := os.ReadFile(s.h.retainPath("u"))
					had = string(b)
					if !starts {
						os.MkdirAll(inTheWay, 0o700)
					}
				case "noted":
					os.RemoveAll(inTheWay)
				}
			}
			ua := s.apply("c2", "c3", nil)
			if !strings.Contains(had, "71.5") {
				t.Fatalf("nothing was put in, so this shows nothing: %s", had)
			}
			if ua.OK || !ua.RolledBack || ua.Commit != "c3" {
				t.Fatalf("%+v", ua)
			}
			if got := s.has(); got != `{"tags":{"SP":86420}}` {
				t.Errorf("after the roll-back it has %s", got)
			}
		})
	}
}

// Cuttle dies on either side of the note that the values are in. The next start finishes it.
func TestAKillAroundThePutBack(t *testing.T) {
	for _, step := range []string{"put in", "copied"} {
		for _, then := range []string{"c4", "c2"} {
			t.Run(step+" "+then, func(t *testing.T) {
				s := lostBoth(t)
				if err := s.chooses("SP"); err != nil {
					t.Fatal(err)
				}
				s.h.UsePutBack("u", "r-1", then, approvedAt)
				func() {
					defer func() { recover() }()
					onStep(t, step, func() { panic("died") })
					s.apply(then, "c3", nil)
				}()
				if len(s.h.Running()) != 0 {
					t.Fatal("it runs, so nothing died")
				}
				s.again()
				s.h.UsePutBack("u", "r-1", then, approvedAt)
				ua := s.reverts(then, "", map[string]string{"u": "c3"})
				want, commit := `{"tags":{"SP":71.5}}`, then
				if then == "c2" { // it fails: the copy is from before the put-back
					want, commit = `{"tags":{"SP":86420}}`, "c3"
				}
				if got := s.has(); got != want || ua.Commit != commit {
					t.Errorf("it has %s on %s, want %s; %+v", got, ua.Commit, want, ua)
				}
				if got := s.became(); got != contract.PutDone+" SP" {
					t.Errorf("became: %s", got)
				}
			})
		}
	}
}

// Cuttle dies while a revert that failed is undone. The next start tries the revert once more, from
// the file of before, so what the first try put in counts no more.
func TestAPutBackAfterAKillInTheRollBack(t *testing.T) {
	for _, step := range []string{"noted", "set aside", "put back", "copied"} { // the last: before the old version runs again
		for _, well := range []bool{true, false} {
			t.Run(fmt.Sprint(step, " ", well), func(t *testing.T) {
				s := lostBoth(t)
				if err := s.chooses("SP"); err != nil {
					t.Fatal(err)
				}
				s.h.UsePutBack("u", "r-1", "c2", approvedAt)
				old, back, put := testHookStep, false, ""
				defer func() { testHookStep = old }()
				testHookStep = func(at string) {
					if at == "put in" {
						put = s.saved()
					}
					back = back || at == "noted"
					if back && at == step {
						panic("died")
					}
				}
				func() {
					defer func() { recover() }()
					s.apply("c2", "c3", nil)
				}()
				testHookStep = old
				if !back || !strings.Contains(put, "71.5") || len(s.h.Running()) != 0 {
					t.Fatalf("it didn't die in the roll-back of a put-back: %v %s", back, put)
				}
				s.again()
				s.h.UsePutBack("u", "r-1", "c2", approvedAt)
				want, commit := `{"tags":{"SP":86420}}`, "c3"
				if well {
					s.r.Host = s.h // c2 isn't sick any more
					want, commit = `{"tags":{"SP":71.5}}`, "c2"
				}
				ua := s.reverts("c2", "", map[string]string{"u": "c3"})
				if got := s.has(); got != want || ua.Commit != commit || ua.RolledBack == well {
					t.Errorf("it has %s, want %s; %+v", got, want, ua)
				}
				if got := s.became(); got != contract.PutDone+" SP" { // the builder makes it undone, by the roll-back
					t.Errorf("became %s", got)
				}
			})
		}
	}
}

// saved is Cuttle's own file of the unit.
func (s *savedHost) saved() string {
	b, _ := os.ReadFile(s.h.retainPath("u"))
	return string(b)
}

// A kill in the middle of a write leaves half a file, with values. It goes, and a whole one of the
// same request doesn't go for it.
func TestAHalfWrittenPutBackIsFound(t *testing.T) {
	s := lostBoth(t)
	if err := s.chooses("SP"); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{"r-1", "r-2"} {
		if err := os.WriteFile(s.h.putPath("u", r)+".tmp", []byte(`{"approved":`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := s.h.PutBacks()
	if len(got) != 2 || got[0].Request != "r-1" || !got[0].Approved.Equal(approvedAt) || got[1].Request != "r-2" || got[1].Unit != "u" || !got[1].Approved.IsZero() {
		t.Fatalf("%+v", got)
	}
	for _, r := range []string{"r-1", "r-2"} {
		if err := s.h.DropPutBack("u", r); err != nil {
			t.Fatal(err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(s.h.beforeDir("u"), "*.back*")); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}

func TestWhatWasPutBackIsNotPutBackAgain(t *testing.T) {
	s := lostBoth(t)
	if err := s.chooses("SP"); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	s.reverts("c4", "c3", nil)
	s.saves(`{"tags":{"SP":86420}}`) // a person enters the very value that it had before
	s.h.SaveRetain()
	s.again()
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	s.reverts("c4", "", nil)
	if got := s.has(); got != `{"tags":{"SP":86420}}` {
		t.Errorf("it started on %s", got)
	}
}

func TestNoPutBackWithoutACopyOrAWrite(t *testing.T) {
	for name, c := range map[string]struct {
		fails func(h *NautHost, p string) bool
		want  string
	}{
		"no word on that either": {func(h *NautHost, p string) bool {
			return filepath.Dir(p) == h.beforeDir("u") && !strings.HasSuffix(p, ".back")
		}, contract.PutNoCopy + " SP"},
		"no copy": {func(h *NautHost, p string) bool {
			return strings.HasSuffix(p, ".start.json") || strings.HasSuffix(p, trialFile)
		}, contract.PutNoCopy + " SP"},
		"no write": {func(h *NautHost, p string) bool { return p == h.retainPath("u") }, contract.PutFailed + " SP"},
	} {
		t.Run(name, func(t *testing.T) {
			s := lostBoth(t)
			if err := s.chooses("SP"); err != nil {
				t.Fatal(err)
			}
			s.h.UsePutBack("u", "r-1", "c4", approvedAt)
			s.h.Stop("u")
			testHookWrite = func(p string) error {
				if c.fails(s.h, p) {
					return syscall.EIO
				}
				return nil
			}
			defer func() { testHookWrite = func(string) error { return nil } }()
			if _, err := s.h.StartKeep(s.h.Ctx, "u", "c4", false); err != nil {
				t.Fatal(err)
			}
			if got := s.has(); got != `{"tags":{"SP":86420}}` {
				t.Errorf("it started on %s", got)
			}
			if got := s.became(); got != c.want {
				t.Errorf("became %q, want %q", got, c.want)
			}
		})
	}
}

// Without the note on what a value replaces it isn't put in. What the start did with them after
// that holds also when it can't be noted.
func TestAPutBackThatCannotBeNoted(t *testing.T) {
	for which, want := range map[int][2]string{
		1: {`{"tags":{"SP":86420}}`, contract.PutFailed + " SP"},
		2: {`{"tags":{"SP":71.5}}`, contract.PutDone + " SP"},
	} {
		t.Run(fmt.Sprint(which), func(t *testing.T) {
			s := lostBoth(t)
			if err := s.chooses("SP"); err != nil {
				t.Fatal(err)
			}
			s.h.UsePutBack("u", "r-1", "c4", approvedAt)
			n := 0
			testHookWrite = func(p string) error {
				if strings.HasSuffix(p, ".back") {
					if n++; n >= which {
						return syscall.EIO
					}
				}
				return nil
			}
			defer func() { testHookWrite = func(string) error { return nil } }()
			s.reverts("c4", "c3", nil)
			if got, was := s.has(), s.became(); got != want[0] || was != want[1] {
				t.Errorf("it started on %s, and became %s", got, was)
			}
			s.saves(`{"tags":{"SP":86420}}`)
			s.h.Stop("u")
			if _, err := s.h.StartKeep(s.h.Ctx, "u", "c4", false); err != nil {
				t.Fatal(err)
			}
			if got := s.has(); got != `{"tags":{"SP":86420}}` {
				t.Errorf("put back once more: %s", got)
			}
		})
	}
}

func TestAPutBackWithNothingSaved(t *testing.T) {
	s := lostBoth(t)
	if err := s.chooses("SP"); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	s.h.Stop("u")
	if err := os.Remove(s.h.retainPath("u")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.h.StartKeep(s.h.Ctx, "u", "c4", false); err != nil {
		t.Fatal(err)
	}
	if got := s.became(); got != contract.PutChanged+" SP" { // the card showed one that was saved
		t.Errorf("became %s", got)
	}
}

// The list says where a value is in the file, and of what type a member was.
func TestTheListSaysWhereAValueWas(t *testing.T) {
	var before, after savedState
	if parseSaved([]byte(`{"tags":{"Old":8.5},"locals":{"main":{"Runs":3}},"members":{"P1":{"SP":{"type":"REAL","value":4}}}}`), &before) != nil ||
		parseSaved([]byte(`{"tags":{}}`), &after) != nil {
		t.Fatal("the files can't be read")
	}
	_, vs := lost(before, &after, loadSaid{}, "", true, time.Now())
	got := map[string]string{}
	for _, v := range vs {
		got[v.Name] = strings.Join(v.Place, "/") + " " + v.Type
	}
	if want := map[string]string{"Old": "tags/Old ", "main.Runs": "locals/main/Runs ", "P1.SP": "members/P1/SP REAL"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}

// naut says at the real start that it doesn't take the value after all: the list names it.
func TestAPutBackThatNautRefuses(t *testing.T) {
	s := lostBoth(t)
	if err := s.chooses("SP"); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	h := s.h
	go func() {
		for range 2000 {
			if h.Running()["u"] == "c4" {
				if f, err := os.OpenFile(h.logPath("u"), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600); err == nil {
					f.WriteString(refusedLine(spRefused))
					f.Close()
				}
				s.saves(`{"tags":{"SP":50}}`)
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	ua := s.apply("c4", "c3", nil)
	if !ua.OK || ua.Lost == nil || !reflect.DeepEqual(kindsOf(ua.Lost), map[string]string{contract.LostType: "SP"}) {
		t.Errorf("%+v, lost %+v", ua, ua.Lost)
	}
}

func TestWhatFitsByTheDryLoad(t *testing.T) {
	vs := []PutValue{tagPut("SP", "71.5", "62"), tagPut("Cfg", `{"A":1}`, ""), tagPut("Gone", "1", ""), tagPut("Moved", "1", "2"),
		{Name: "SP2.x", Place: []string{"members", "SP2", "x"}, Type: "REAL", Was: raw("1")}}
	b, fits, err := DryPutBack([]byte(`{"tags":{"SP":62,"Moved":3}}`), vs, rangeDir(t, "  - { name: sp, max: 71 }\n  - { name: Gone, max: 0 }\n"))
	if err != nil || !strings.Contains(string(b), "71.5") {
		t.Fatalf("%s %v", b, err)
	}
	got := fits(DryAnswer{Lines: []contract.UndoneLine{{Kind: contract.LostType}, {Kind: contract.LostGone}},
		Values: []LostValue{{What: "tag", Name: "Cfg.A"}, {What: "tag", Name: "Gone"}, {What: "tag", Name: "SP2.x"}, {What: "tag", Name: "SPx"}}})
	most := 71.0
	want := map[string]contract.PutFit{vs[0].fit(): {Range: &contract.Range{Max: &most}}, vs[1].fit(): {}, vs[2].fit(): {}, vs[3].fit(): {}, vs[4].fit(): {Takes: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if _, _, err := DryPutBack([]byte(`{}`), vs, t.TempDir()); err == nil {
		t.Error("without a manifest it says what fits")
	}
	for _, a := range []DryAnswer{{Why: contract.SavedNoSave}, {Quiet: true}, {Lines: []contract.UndoneLine{{Kind: contract.LostSome}}}} {
		if fits(a) != nil {
			t.Errorf("%+v says something", a)
		}
	}
}

// Values go in at a start only. If a unit's programs can be swapped while it runs one day, a revert
// of programs alone has no start, and a choice made at its approval would do nothing: this fails then.
func TestARevertAlwaysStartsTheUnitAnew(t *testing.T) {
	s := lostBoth(t)
	if err := s.h.Activate(s.h.Ctx, "u", "c4"); err == nil {
		t.Error("a running unit took another version without a start: what a person chose to be put back must go in some other way, or the unit must restart")
	}
}

// What the page says of a start is how old the values are that it loaded, not when a value was put
// back into them.
func TestAPutBackDoesNotMakeTheCopyNewer(t *testing.T) {
	s := lostBoth(t)
	if err := s.chooses("SP"); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	s.h.Stop("u")
	old := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(s.h.retainPath("u"), old, old); err != nil {
		t.Fatal(err)
	}
	_, on, err := s.h.carry("u", "c4", kindStart, false, rangeDir(t, "retain: {}\n"))
	if err != nil || !strings.Contains(s.saved(), "71.5") {
		t.Fatalf("nothing was put back, so this shows nothing: %s %v", s.saved(), err)
	}
	if on.copy == nil || !on.copy.Equal(old) {
		t.Errorf("it says %v, want %v", on.copy, old)
	}
}

// Ticks from the lists of two starts go into one choice, but no two for one place.
func TestTicksFromTwoListsAreKeptTogether(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	list := func(n int, from, to, values string) func([]contract.LostList) (int, error) {
		t.Helper()
		if err := writeSynced(s.h.lostPath("u", n), []byte(`{"commit":"`+to+`","from":"`+from+`","open":true,"lost":{"n":9,"at":"2026-12-20T14:02:00Z","lines":[]},"values":[`+values+`]}`)); err != nil {
			t.Fatal(err)
		}
		return func(all []contract.LostList) (int, error) {
			return slices.IndexFunc(all, func(l contract.LostList) bool { return l.To == to }), nil
		}
	}
	older := list(8, "c1", "c3", `{"kind":"lost-type","what":"tag","name":"SP","was":71.5},{"kind":"lost-gone","what":"tag","name":"Old","was":8.5}`)
	newer := list(9, "c3", "c4", `{"kind":"lost-type","what":"tag","name":"SP","was":66}`)
	s.keeps(`{"tags":{"SP":1}}`)
	ticks := map[string]string{}
	for _, pick := range []func([]contract.LostList) (int, error){newer, older} {
		l, _, err := s.h.LostAt(s.h.Ctx, "u", pick)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range l.Values {
			ticks[v.Name+" "+string(v.Was)] = v.Tick
		}
	}
	keep := func(names ...string) error {
		var ts []string
		for _, n := range names {
			if ticks[n] == "" {
				t.Fatalf("%s has no tick: %v", n, ticks)
			}
			ts = append(ts, ticks[n])
		}
		return s.h.KeepPutBack(s.h.Ctx, "u", "r-1", approvedAt, []func([]contract.LostList) (int, error){newer, older}, Stays{}, ts)
	}
	if err := keep("SP 66", "SP 71.5"); !errors.Is(err, ErrPutChanged) || len(s.h.PutBacks()) != 0 {
		t.Errorf("two for one place: %v %+v", err, s.h.PutBacks())
	}
	if err := keep("SP 66", "Old 8.5"); err != nil {
		t.Fatal(err)
	}
	if f, ok := s.h.readPut("u", "r-1"); !ok || len(f.Values) != 2 || string(f.Values[0].Was) != "66" || string(f.Values[1].Was) != "8.5" {
		t.Errorf("%+v", f)
	}
}
