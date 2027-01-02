package builder

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/unitvalue"
)

const tankYAML = `name: tank
tags:
- {name: LevelSP, role: setpoint, init: 50.0, min: 0, max: 100, unit: "%"}
- {name: PumpSP, role: setpoint, init: 3, unit: bar}
alarms:
  defs:
  - {id: high, tag: Level, on-delay: 5s}
`

// valuesEnv is a request in review whose agent writes, in each round, what put was last given as the unit tank.
func valuesEnv(t *testing.T) (e *env, s *Service, id string, put func(manifest string)) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "nautilus.yaml")
	put = func(m string) {
		if err := os.WriteFile(src, []byte(m), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(tankYAML)
	e, s = svcSetup(t, `mkdir -p units/tank && cp "`+src+`" units/tank/nautilus.yaml
echo "@cost 0.10"; echo "## Summary"; echo "Done."
`)
	id = e.create("a tank", "")
	e.step()
	e.want(id, store.Review)
	return e, s, id, put
}

func text(s string) *string { return &s }

func list(t *testing.T, e *env, s *Service, id string) api.ValuesResponse {
	t.Helper()
	l, err := s.ValueList(e.ctx, front, id, "")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// sets is a call for what the list shows now.
func sets(l api.ValuesResponse, kv ...string) api.ValuesBody {
	b := api.ValuesBody{Unit: "tank", Commit: l.Commit, Version: l.Version, Set: map[string]*string{}}
	for i := 0; i < len(kv); i += 2 {
		if b.Set[kv[i]] = text(kv[i+1]); kv[i+1] == "null" {
			b.Set[kv[i]] = nil
		}
	}
	return b
}

func mustSet(t *testing.T, e *env, s *Service, id string, kv ...string) api.ValuesResponse {
	t.Helper()
	l, err := s.SetValues(e.ctx, front, id, sets(list(t, e, s, id), kv...))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func valueOf(l api.ValuesResponse, id string) api.SettableValue {
	for _, v := range l.Values {
		if v.ID == id {
			return v
		}
	}
	return api.SettableValue{}
}

const levelSP, levelMin, levelMax, pump, high = "setpoint/LEVELSP/init", "setpoint/LEVELSP/min", "setpoint/LEVELSP/max", "setpoint/PUMPSP/init", "alarm/high/on-delay"

func TestAPersonSetsValues(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	l := list(t, e, s, id)
	if !slices.Equal(l.Units, []string{"tank"}) || l.Unit != "tank" || l.Version != 0 || len(l.Values) != 5 || len(l.Aside) != 0 || l.Commit != lastCommit(e.get(id)) {
		t.Fatalf("%+v", l)
	}
	if v := valueOf(l, levelSP); v.Now != "50.0" || v.Unit != "%" || *v.Min != 0 || *v.Max != 100 || v.Set != nil || v.Name != "LevelSP" {
		t.Errorf("%+v", v)
	}
	commit := lastCommit(e.get(id))
	l = mustSet(t, e, s, id, levelSP, "62", high, "1m30s")
	v := valueOf(l, levelSP)
	if v.Set == nil || v.Set.Value != "62.0" || v.Set.By != "admin" || v.Set.Was != "50.0" || v.Now != "50.0" || v.Proposed || l.Version != 1 {
		t.Errorf("%+v %+v", v, v.Set)
	}
	r := e.want(id, store.Review) // and no round, no new commit
	if len(r.Values) != 2 || len(r.Rounds) != 1 || r.Latest().Commit != commit {
		t.Errorf("%+v", r)
	}
	// A limit that the person moves counts for their own value, in one call or after it.
	if l = mustSet(t, e, s, id, levelMax, "120", levelSP, "110"); *valueOf(l, levelSP).Max != 120 || valueOf(l, levelSP).Set.Value != "110.0" {
		t.Errorf("%+v", valueOf(l, levelSP))
	}
	// The value can't be left outside by taking the limit back, nor by another one.
	for _, kv := range [][]string{{levelMax, "null"}, {levelMax, "105"}, {levelMin, "115"}} {
		if _, err := s.SetValues(e.ctx, front, id, sets(l, kv...)); code(err) != api.CodeValidation || !strings.Contains(err.Error(), "taken back, together") {
			t.Errorf("%v: %v", kv, err)
		}
	}
	if l = mustSet(t, e, s, id, levelMax, "null", levelSP, "null"); valueOf(l, levelSP).Set != nil || *valueOf(l, levelSP).Max != 100 || len(e.get(id).Values) != 1 {
		t.Errorf("taken back: %+v", l)
	}
}

func TestValuesThatAreRefused(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	l := list(t, e, s, id)
	many := sets(l)
	for i := range maxValuesCall + 1 {
		many.Set[fmt.Sprintf("setpoint/A%d/init", i)] = text("1")
	}
	other := sets(l, levelSP, "60")
	other.Unit = "lift"
	outside := sets(l, levelSP, "60")
	outside.Unit = "../units/tank"
	for name, b := range map[string]api.ValuesBody{
		"above max": sets(l, levelSP, "101"), "no number": sets(l, levelSP, "NaN"), "another type": sets(l, pump, "3.5"), "yaml": sets(l, levelSP, "60 # x"),
		"none there": sets(l, "setpoint/X/init", "1"), "one of two": sets(l, pump, "4", levelSP, "-1"), "nothing": sets(l), "many": many,
		"a unit that it leaves alone": other, "a path": outside, "a limit that isn't there": sets(l, "setpoint/PUMPSP/max", "9"), "a file": sets(l, "programs/main.st", "9"),
	} {
		if _, err := s.SetValues(e.ctx, front, id, b); code(err) != api.CodeValidation {
			t.Errorf("%s: %v", name, err)
		}
	}
	nowhere := sets(l, "nothing", "null")
	nowhere.Unit = "no such unit\n## x"
	if _, err := s.SetValues(e.ctx, front, id, nowhere); code(err) != api.CodeValidation {
		t.Errorf("a null in no unit: %v", err)
	}
	if r := e.get(id); len(r.Values) != 0 || r.ValuesVersion != 0 {
		t.Errorf("something was saved: %+v", r.Values)
	}
	if _, err := s.ValueList(e.ctx, front, id, "lift"); code(err) != api.CodeNotFound {
		t.Errorf("the list of a unit that it leaves alone: %v", err)
	}
	nobody := front
	nobody.User = ""
	if _, err := s.SetValues(e.ctx, nobody, id, sets(l, levelSP, "60")); code(err) != api.CodeUnauthenticated {
		t.Errorf("nobody: %v", err)
	}
	agent := api.Caller{User: "admin", From: authz.Agent, Token: "laptop"}
	if _, err := s.SetValues(e.ctx, agent, id, sets(l, levelSP, "60")); code(err) != api.CodeForbidden {
		t.Errorf("a person's agent: %v", err)
	}
	// One that somebody keeps to themselves takes only theirs.
	if _, err := e.st.Update(id, func(r *store.Request) error { r.Personal, r.By = true, "bob"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetValues(e.ctx, front, id, sets(l, levelSP, "60")); code(err) != api.CodeForbidden {
		t.Errorf("another one's own request: %v", err)
	}
}

// Two tabs, and a slider that is let go just after the agent's round: neither sets a value on what it didn't show.
func TestAStaleListSetsNothing(t *testing.T) {
	e, s, id, put := valuesEnv(t)
	old := list(t, e, s, id)
	mustSet(t, e, s, id, levelSP, "60")
	if _, err := s.SetValues(e.ctx, front, id, sets(old, levelSP, "70")); code(err) != api.CodeStaleValues {
		t.Errorf("another tab was first: %v", err)
	}
	old = list(t, e, s, id)
	put(strings.Replace(tankYAML, `unit: bar`, `unit: mbar`, 1))
	e.comment(id, "in mbar")
	e.step()
	e.want(id, store.Review)
	_, err := s.SetValues(e.ctx, front, id, sets(old, pump, "4"))
	if got := api.AsError(err); got.Code != api.CodeStaleRound || got.Current == nil || got.Current.Commit != lastCommit(e.get(id)) {
		t.Errorf("the change moved on: %v", err)
	}
	if r := e.get(id); len(r.Values) != 1 || r.Values[0].Value != "60.0" {
		t.Errorf("%+v", r.Values)
	}
	// What was read before the lock counts only if it still holds under it.
	now := list(t, e, s, id)
	ws := &duringWS{Workspace: e.b.WS, do: func() { mustSet(t, e, s, id, levelSP, "65") }}
	e.b.WS = ws
	ws.armed = true
	if _, err := s.SetValues(e.ctx, front, id, sets(now, levelSP, "70")); code(err) != api.CodeStaleValues {
		t.Errorf("another one came in between: %v", err)
	}
	if r := e.get(id); r.Values[0].Value != "65.0" {
		t.Errorf("%+v", r.Values)
	}
}

// duringWS runs do once, before the next diff.
type duringWS struct {
	Workspace
	do    func()
	armed bool
}

func (w *duringWS) Diff(ctx context.Context, a, b string) ([]api.FileDiff, error) {
	if w.armed {
		w.armed = false
		w.do()
	}
	return w.Workspace.Diff(ctx, a, b)
}

func TestWhatHoldsAfterTheAgentsRound(t *testing.T) {
	line := `{name: LevelSP, role: setpoint, init: 50.0, min: 0, max: 100, unit: "%"}`
	for _, c := range []struct {
		name, from, to, of string
		why                string // "": it holds
		proposed           bool
	}{
		{"nothing of it", "name: tank", "name: tank2", levelSP, "", false},
		{"its comment and place", line, "{name: New, role: setpoint, init: 1}\n- " + line + " # moved", levelSP, "", false},
		{"another text beside it", `unit: "%"`, `unit: "%", desc: level`, levelSP, "", false},
		{"another start value", "init: 50.0", "init: 55.0", levelSP, "", true},
		{"the person's own", "init: 50.0", "init: 62.5", levelSP, "", false},
		{"its unit", `unit: "%"`, "unit: mm", levelSP, `its unit is "mm" now, and it was "%"`, false},
		{"no unit", `, unit: "%"`, "", levelSP, "its unit is none now", false},
		{"its max", "max: 100", "max: 90", levelSP, "its max is another", false},
		{"no max", ", max: 100", "", levelSP, "its max is another", false},
		{"its min", "min: 0", "min: 10", levelSP, "its min is another", false},
		{"its type", "init: 50.0", "init: 50", levelSP, "another type", false},
		{"its name", "LevelSP", "HeightSP", levelSP, "doesn't have it any more", false},
		{"its role", "role: setpoint, init: 50.0", "role: state, init: 50.0", levelSP, "doesn't have it any more", false},
		{"a second one", "tags:\n", "tags:\n- {name: levelsp, role: state}\n", levelSP, "doesn't have it any more", false},
		{"the alarm's delay", "on-delay: 5s", "on-delay: 9s", high, "", true},
		{"what the alarm watches", "tag: Level,", "tag: Flow,", high, `the alarm watches "Flow" now, and it was "Level"`, false},
		{"no manifest to read", "name: tank", "name: [", levelSP, "doesn't have it any more", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, s, id, put := valuesEnv(t)
			mustSet(t, e, s, id, levelSP, "62.5", high, "7s")
			if strings.Count(tankYAML, c.from) != 1 {
				t.Fatalf("%q isn't in it once", c.from)
			}
			put(strings.Replace(tankYAML, c.from, c.to, 1))
			e.comment(id, "go on")
			e.step()
			e.want(id, store.Review)
			l := list(t, e, s, id)
			at := slices.IndexFunc(l.Aside, func(a api.AsideValue) bool { return a.ID == c.of })
			v := valueOf(l, c.of)
			if c.why == "" {
				if at >= 0 || v.Set == nil || v.Proposed != c.proposed {
					t.Fatalf("aside %+v, value %+v", l.Aside, v)
				}
				return
			}
			if at < 0 || !strings.Contains(l.Aside[at].Why, c.why) || l.Aside[at].Value == "" || l.Aside[at].By != "admin" || v.Set != nil {
				t.Fatalf("aside %+v, value %+v", l.Aside, v)
			}
			// It stops nobody from setting another one, and goes with a null.
			if c.of == levelSP {
				mustSet(t, e, s, id, levelSP, "null")
				if l := list(t, e, s, id); slices.ContainsFunc(l.Aside, func(a api.AsideValue) bool { return a.ID == levelSP }) {
					t.Errorf("still there: %+v", l.Aside)
				}
			}
		})
	}
}

// A limit that the person set themselves is no other limit once it is in the file, whoever wrote it there.
func TestTheirOwnLimitInTheFile(t *testing.T) {
	e, s, id, put := valuesEnv(t)
	mustSet(t, e, s, id, levelMax, "120", levelSP, "110")
	put(strings.NewReplacer("max: 100", "max: 120", "init: 50.0", "init: 110.0").Replace(tankYAML))
	e.comment(id, "write them in")
	e.step()
	if l := list(t, e, s, id); len(l.Aside) != 0 || valueOf(l, levelSP).Set == nil || valueOf(l, levelSP).Proposed {
		t.Errorf("%+v", l)
	}
	// A limit that is neither theirs nor the one of then sets the start value aside, and that alone.
	put(strings.NewReplacer("min: 0", "min: 105", "init: 50.0", "init: 106.0", "max: 100", "max: 107").Replace(tankYAML))
	e.comment(id, "no")
	e.step()
	if l := list(t, e, s, id); len(l.Aside) != 1 || l.Aside[0].ID != levelSP || valueOf(l, levelMax).Set == nil {
		t.Errorf("%+v", l.Aside)
	}
}

func TestTheBriefHasTheValuesThatHold(t *testing.T) {
	e, s, id, put := valuesEnv(t)
	if strings.Contains(e.briefOf(id), "a person set") {
		t.Error("the first round speaks of values")
	}
	mustSet(t, e, s, id, levelSP, "62.5", pump, "4")
	e.comment(id, "go on")
	put(strings.Replace(tankYAML, "unit: bar", "unit: mbar", 1))
	e.step()
	b := e.briefOf(id)
	if !strings.Contains(b, "- unit tank, setpoint \"LevelSP\", init: 62.5\n- unit tank, setpoint \"PumpSP\", init: 4\n") ||
		strings.Index(b, "## Values that a person set") > strings.Index(b, "\n## Rules") {
		t.Errorf("%s", b)
	}
	e.comment(id, "and on")
	e.step()
	if b := e.briefOf(id); !strings.Contains(b, "setpoint \"LevelSP\"") || strings.Contains(b, "PumpSP") {
		t.Errorf("one is aside: %s", b)
	}
	if r := e.get(id); len(r.Values) != 2 {
		t.Errorf("the brief took one off the record: %+v", r.Values)
	}
	e.b.WS = noDiffWS{e.b.WS}
	if _, err := e.b.keptValues(e.ctx, e.get(id)); err == nil {
		t.Error("values that nobody could compare")
	}
}

type noDiffWS struct{ Workspace }

func (noDiffWS) Diff(context.Context, string, string) ([]api.FileDiff, error) {
	return nil, errors.New("git is away")
}

// When values are taken, by state.
func TestWhenValuesCanBeSet(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	l := list(t, e, s, id)
	r := e.get(id)
	takes := map[store.State]bool{store.Queued: true, store.Working: true, store.Questions: true, store.Gating: true, store.Review: true}
	for _, st := range store.States {
		r.State = st
		err := takesValues(front, &r, sets(l, levelSP, "60"))
		if takes[st] != (err == nil) || err != nil && code(err) != api.CodeWrongState {
			t.Errorf("%s: %v", st, err)
		}
	}
	r.State, r.RevertOf = store.Review, "r-20260101-0001"
	if err := takesValues(front, &r, sets(l, levelSP, "60")); code(err) != api.CodeWrongState {
		t.Errorf("a revert: %v", err)
	}
	fresh := e.create("not built", "")
	if _, err := s.ValueList(e.ctx, front, fresh, ""); code(err) != api.CodeWrongState {
		t.Errorf("no commit: %v", err)
	}
	// An approval between the look and the save.
	e.b.WS = &duringWS{Workspace: e.b.WS, armed: true, do: func() {
		if err := e.approve(id); err != nil {
			t.Error(err)
		}
	}}
	if _, err := s.SetValues(e.ctx, front, id, sets(l, levelSP, "60")); code(err) != api.CodeWrongState || len(e.get(id).Values) != 0 {
		t.Errorf("approved meanwhile: %v", err)
	}
}

// While an agent makes the change again on a new main, the values are those of the change that the twin runs, and the
// units are its own, not those that main changed.
func TestValuesWhileARebaseWaits(t *testing.T) {
	e, _, id, _ := valuesEnv(t)
	r := e.get(id)
	base, commit := r.Base, lastCommit(r)
	e.ws.commitOnMain(map[string]string{"units/lift/programs/main.st": "PROGRAM main (* main has it *) END_PROGRAM\n"})
	head, err := e.ws.Head(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.NextRound, r.Conflict, r.ConflictBase = store.RoundRebase, "x", base
	r.Base = head
	r.Rounds = append(r.Rounds, store.Round{N: 2, Kind: store.RoundRebase})
	units, err := e.b.valueUnits(e.ctx, r, commit)
	if got, _ := valuesOn(r); err != nil || got != commit || !slices.Equal(units, []string{"tank"}) {
		t.Errorf("%s %v %v", got, units, err)
	}
}

// What a person sets is approved on the card, so nothing is offered that the card's list doesn't have: these are units
// that the two readers don't refuse alike.
func TestNothingIsOfferedThatTheCardLacks(t *testing.T) {
	const sp, alarm = "- {name: SP, role: setpoint, init: 1, min: 0, max: 2}\n", "- {id: last, tag: T, on-delay: 1s}\n"
	tags := func(line string) string {
		var b strings.Builder
		for i := range maxStandsRead {
			fmt.Fprintf(&b, line, i)
		}
		return b.String()
	}
	plain := tags("- {name: T%d, role: state}\n")
	for name, files := range map[string]map[string]string{
		"a row under tag-files that is no name": {manifestName: "tag-files: [t.yaml, {x: 1}]\n", "t.yaml": sp},
		"the same under alarm-files":            {manifestName: "tag-files: [[x], t.yaml]\nalarm-files: [a.yaml, {}]\n", "t.yaml": sp, "a.yaml": alarm},
		"a tag that is none, and too many":      {manifestName: "alarm-files: [a.yaml]\ntags:\n- 5\n" + plain, "a.yaml": alarm},
		"a second document, and too many":       {manifestName: "tag-files: [t.yaml]\nalarm-files: [a.yaml]\n", "t.yaml": plain + "---\nx: 1\n", "a.yaml": alarm},
		"an anchor, and too many": {manifestName: "tag-files: [t.yaml]\nalarm-files: [a.yaml]\n",
			"t.yaml": "- &a {name: T, role: state}\n" + strings.Repeat("- *a\n", maxStandsRead), "a.yaml": alarm},
	} {
		l := newSettable(func(name string, _ int64) ([]byte, error) {
			if s, ok := files[name]; ok {
				return []byte(s), nil
			}
			return nil, fs.ErrNotExist
		})
		if len(l.list.Values) != 0 || len(l.not) == 0 {
			t.Errorf("%s: %+v, not %+v", name, l.list.Values, l.not)
		}
		if _, ok := l.list.Find("alarm/last/on-delay"); ok {
			t.Errorf("%s: it can still be found", name)
		}
	}
}

// A message that no agent can work on is refused. Queued, it would fail the request, with the change and the values in it.
func TestASpentRequestKeepsWhatItHas(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "60")
	e.b.MaxRequestUSD = 0.55 // 0.10 is spent, and a round needs 0.50
	before := e.get(id)
	_, err := s.Comment(e.ctx, front, id, api.CommentBody{Text: "more"})
	if code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "$0.55 is spent") {
		t.Errorf("%v", err)
	}
	if r := e.want(id, store.Review); len(r.Comments) != 0 || len(r.Values) != 1 || !r.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("%+v", r)
	}
	mustSet(t, e, s, id, levelSP, "61") // that costs nothing
	e.b.MaxRequestUSD = 0.60
	if _, err := s.Comment(e.ctx, front, id, api.CommentBody{Text: "more"}); err != nil {
		t.Errorf("enough for one round: %v", err)
	}
	e, s = svcSetup(t, "echo '1. Which pump?' > QUESTIONS.md\necho '@cost 0.10'\n")
	id = e.create("a pump", "")
	e.step()
	q := e.want(id, store.Questions).Rounds[0].Questions[0]
	e.b.MaxRequestUSD = 0.55
	if _, err := s.Answer(e.ctx, front, id, api.AnswerBody{Answers: []api.QA{{Q: q, A: "the first"}}}); code(err) != api.CodeWrongState {
		t.Errorf("an answer: %v", err)
	}
	e.want(id, store.Questions)
}

// Only the front's own readers get them, and an open card hears of each save.
func TestWhoSeesThatValuesWereSet(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	ch, err := s.Subscribe(ctx, front, "")
	if err != nil {
		t.Fatal(err)
	}
	mustSet(t, e, s, id, levelSP, "60")
	select {
	case ev := <-ch:
		if ev.State == nil || ev.State.ID != id || ev.State.State != store.Review {
			t.Errorf("%+v", ev)
		}
	case <-time.After(10 * time.Second):
		t.Error("an open card hears nothing")
	}
	if d, err := s.Get(e.ctx, front, id); err != nil || len(d.Values) != 1 {
		t.Errorf("%+v %v", d.Values, err)
	}
	if d, err := s.Get(e.ctx, api.Caller{User: "admin", From: authz.Agent, Token: "laptop"}, id); err != nil || d.Values != nil || d.ValuesVersion != 0 {
		t.Errorf("an agent: %+v %v", d.Values, err)
	}
}

func TestHowManyTagsHaveValues(t *testing.T) {
	var b strings.Builder
	b.WriteString("tags:\n")
	for i := range maxValueTags + 2 {
		fmt.Fprintf(&b, "- {name: A%d, role: setpoint, init: 1, max: 9}\n", i)
	}
	e, s, id, put := valuesEnv(t)
	put(b.String())
	e.comment(id, "many")
	e.step()
	l := list(t, e, s, id)
	if len(l.Values) != 2*maxValueTags || l.More != 2 {
		t.Errorf("%d values, %d more", len(l.Values), l.More)
	}
	over := sets(l)
	for i := range maxValuesCall + 1 {
		over.Set[fmt.Sprintf("setpoint/A%d/init", i)] = text("2")
	}
	if _, err := s.SetValues(e.ctx, front, id, over); code(err) != api.CodeValidation {
		t.Errorf("one value too many for a call: %v", err)
	}
	for at := 2; at < maxValueTags+2; at += maxValuesCall {
		var kv []string
		for i := at; i < at+maxValuesCall; i++ {
			kv = append(kv, fmt.Sprintf("setpoint/A%d/init", i), "2")
		}
		l = mustSet(t, e, s, id, kv...)
	}
	// Those with a person's value are all listed, and no more can have one.
	if v := valueOf(l, fmt.Sprintf("setpoint/A%d/init", maxValueTags+1)); v.Set == nil || len(e.get(id).Values) != maxValueTags {
		t.Errorf("%+v", v)
	}
	if _, err := s.SetValues(e.ctx, front, id, sets(l, "setpoint/A0/init", "2")); code(err) != api.CodeValidation {
		t.Errorf("one tag too many: %v", err)
	}
	if _, err := s.SetValues(e.ctx, front, id, sets(l, "setpoint/A5/max", "8")); err != nil {
		t.Errorf("another value of one that has one: %v", err)
	}
}

// A unit that the change takes away has nothing to set. What a person had set there is aside, and can go.
func TestValuesOfAUnitThatIsTakenAway(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "60")
	r := e.get(id)
	e.ws.commitOnMain(map[string]string{"units/tank/nautilus.yaml": tankYAML, "units/lift/nautilus.yaml": tankYAML})
	with, err := e.ws.Head(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	// From a main that has both units to one that has neither.
	r.Base = with
	if units, err := e.b.valueUnits(e.ctx, r, e.get(id).Base); err != nil || len(units) != 0 {
		t.Errorf("%v %v", units, err)
	}
	if _, err := e.st.Update(id, func(x *store.Request) error {
		x.Rounds[len(x.Rounds)-1].Commit = x.Base
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	l := list(t, e, s, id)
	if !slices.Equal(l.Units, []string{"tank"}) || len(l.Values) != 0 || len(l.Aside) != 1 || l.Aside[0].ID != levelSP {
		t.Fatalf("%+v", l)
	}
	if _, err := s.SetValues(e.ctx, front, id, sets(l, levelSP, "61")); code(err) != api.CodeValidation {
		t.Errorf("set in it: %v", err)
	}
	if l = mustSet(t, e, s, id, levelSP, "null"); len(l.Aside) != 0 || len(e.get(id).Values) != 0 {
		t.Errorf("%+v", l)
	}
}

// twoUnits is valuesEnv with a unit lift on main that has the same setpoint, and that the change leaves alone.
func twoUnits(t *testing.T) (e *env, s *Service, id string, put func(tank string)) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "nautilus.yaml")
	put = func(m string) {
		if err := os.WriteFile(src, []byte(m), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(strings.Replace(tankYAML, "init: 50.0", "init: 55.0", 1))
	e, s = svcSetup(t, `mkdir -p units/tank units/pump && cp "`+src+`" units/tank/nautilus.yaml && echo x >> units/pump/notes.txt
echo "@cost 0.10"; echo "## Summary"; echo "Done."
`)
	e.ws.commitOnMain(map[string]string{"units/tank/nautilus.yaml": tankYAML, "units/lift/nautilus.yaml": tankYAML, "units/pump/nautilus.yaml": "name: pump\n"})
	id = e.create("a tank", "")
	e.step()
	e.want(id, store.Review)
	return e, s, id, put
}

func TestNothingIsSetInAUnitOutsideTheChange(t *testing.T) {
	e, s, id, _ := twoUnits(t)
	l, err := s.ValueList(e.ctx, front, id, "tank")
	if err != nil || !slices.Equal(l.Units, []string{"pump", "tank"}) {
		t.Fatalf("%v %v", l.Units, err)
	}
	b := sets(l, levelSP, "60")
	if _, err := s.SetValues(e.ctx, front, id, b); err != nil {
		t.Fatalf("the same in the change's own: %v", err)
	}
	b.Unit, b.Version = "lift", 1
	if _, err := s.SetValues(e.ctx, front, id, b); code(err) != api.CodeValidation || !strings.Contains(err.Error(), noValueUnit) || len(e.get(id).Values) != 1 {
		t.Errorf("%v %+v", err, e.get(id).Values)
	}
	if o, err := e.b.offered(e.ctx, l.Units, l.Commit, "lift"); err != nil || !reflect.DeepEqual(o, &settable{list: unitvalue.Empty()}) {
		t.Errorf("offered without the look at the call's unit: %+v %v", o, err)
	}
}

// A later round puts the unit back as main has it: it is still there, but the change doesn't touch it any more. The
// list, a set and the brief have to say the same of it.
func TestValuesOfAUnitThatTheChangeLeaves(t *testing.T) {
	e, s, id, put := twoUnits(t)
	l, err := s.ValueList(e.ctx, front, id, "tank")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetValues(e.ctx, front, id, sets(l, levelSP, "60")); err != nil {
		t.Fatal(err)
	}
	put(tankYAML)
	e.comment(id, "leave the tank as it was")
	e.step()
	r := e.want(id, store.Review)
	if l, err = s.ValueList(e.ctx, front, id, "tank"); err != nil || !slices.Equal(l.Units, []string{"pump", "tank"}) || len(l.Values) != 0 || len(l.Aside) != 1 || l.Aside[0].ID != levelSP {
		t.Fatalf("%+v %v", l, err)
	}
	if kept, err := e.b.keptValues(e.ctx, r); err != nil || len(kept) != 0 {
		t.Errorf("for the brief: %+v %v", kept, err)
	}
	for _, v := range []string{levelSP, pump} {
		if _, err := s.SetValues(e.ctx, front, id, sets(l, v, "4")); code(err) != api.CodeValidation {
			t.Errorf("a set of %s: %v", v, err)
		}
	}
	if l, err = s.SetValues(e.ctx, front, id, sets(l, levelSP, "null")); err != nil || len(l.Aside) != 0 || len(e.get(id).Values) != 0 {
		t.Errorf("taken back: %+v %v", l, err)
	}
}

// Each line of the brief says which value it is: a name as long as it may be, and the keys of one tag or alarm.
func TestTheBriefNamesEachValueWhole(t *testing.T) {
	name, other := "Level"+strings.Repeat("x", 54)+"A", "Level"+strings.Repeat("x", 54)+"B"
	alarm := strings.Repeat("a", 59) + "1"
	e, s, id, put := valuesEnv(t)
	put("name: tank\ntags:\n- {name: " + name + ", role: setpoint, init: 50, min: 0, max: 100}\n- {name: " + other + ", role: setpoint, init: 50}\n" +
		"alarms:\n  defaults: {on-delay: 1s}\n  defs:\n  - {id: " + alarm + ", tag: Level, on-delay: 5s, off-delay: 5s}\n")
	e.comment(id, "long names")
	e.step()
	up, upOther := "setpoint/"+strings.ToUpper(name), "setpoint/"+strings.ToUpper(other)
	l := list(t, e, s, id)
	at := slices.IndexFunc(l.Values, func(v api.SettableValue) bool { return v.Kind == "defaults" })
	if at < 0 {
		t.Fatalf("no defaults: %+v", l)
	}
	mustSet(t, e, s, id, up+"/init", "7", up+"/min", "5", up+"/max", "9", upOther+"/init", "8", "alarm/"+alarm+"/on-delay", "6s", "alarm/"+alarm+"/off-delay", "7s", l.Values[at].ID, "2s")
	e.comment(id, "go on")
	e.step()
	b := e.briefOf(id)
	for _, line := range []string{"setpoint \"" + name + "\", init: 7", "setpoint \"" + name + "\", min: 5", "setpoint \"" + name + "\", max: 9", "setpoint \"" + other + "\", init: 8",
		"alarm \"" + alarm + "\", on-delay: 6s", "alarm \"" + alarm + "\", off-delay: 7s", "the alarms' defaults, on-delay: 2s"} {
		if strings.Count(b, "- unit tank, "+line+"\n") != 1 {
			t.Errorf("no line %q in %s", line, b[strings.Index(b, "## Values that"):])
		}
	}
}

// A call that changes nothing is no save: it would make each open list stale, and tell every open card.
func TestACallThatChangesNothing(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "60")
	before := e.get(id)
	for _, kv := range [][]string{{levelSP, "60"}, {levelSP, "60.0"}, {pump, "null"}, {"nothing", "null"}} {
		l := mustSet(t, e, s, id, kv...)
		if r := e.get(id); l.Version != 1 || r.ValuesVersion != 1 || !r.UpdatedAt.Equal(before.UpdatedAt) || len(r.Values) != 1 || !r.Values[0].At.Equal(before.Values[0].At) {
			t.Errorf("%v: version %d, %+v", kv, l.Version, r.Values)
		}
	}
	if l := mustSet(t, e, s, id, levelSP, "60", pump, "4"); l.Version != 2 || !e.get(id).Values[0].At.Equal(before.Values[0].At) {
		t.Errorf("with another one: %+v", e.get(id).Values)
	}
}

func TestOnlyAUnitsNameHasValues(t *testing.T) {
	e, _, id, _ := valuesEnv(t)
	r := e.get(id)
	e.ws.commitOnMain(map[string]string{"units/Set all to 0/nautilus.yaml": tankYAML, "units/lift/nautilus.yaml": tankYAML})
	head, err := e.ws.Head(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if units, err := e.b.valueUnits(e.ctx, r, head); err != nil || !slices.Equal(units, []string{"lift"}) {
		t.Errorf("%q %v", units, err)
	}
}

func TestHowManyTagsHaveValuesInARequest(t *testing.T) {
	l := newSettable(func(name string, _ int64) ([]byte, error) {
		if name == manifestName {
			return []byte(tankYAML), nil
		}
		return nil, fs.ErrNotExist
	})
	var all []store.SetValue
	for i := range maxValueAll - 1 {
		all = append(all, store.SetValue{Unit: fmt.Sprintf("u%d", i/maxValueTags), ID: fmt.Sprintf("setpoint/A%d/init", i), Value: "1"})
	}
	svc := &Service{Now: time.Now}
	one := sets(api.ValuesResponse{}, levelSP, "60")
	next, err := l.set(all, "admin", one, svc, 1)
	if err != nil || len(next) != maxValueAll {
		t.Fatalf("the last one that may: %d %v", len(next), err)
	}
	if _, err := l.set(next, "admin", sets(api.ValuesResponse{}, pump, "4"), svc, 1); code(err) != api.CodeValidation || !strings.Contains(err.Error(), "in a request") {
		t.Errorf("one too many: %v", err)
	}
	if _, err := l.set(next, "admin", sets(api.ValuesResponse{}, levelMax, "90"), svc, 1); err != nil {
		t.Errorf("another value of one that has one: %v", err)
	}
}

// What the record would keep of a value has a size.
func TestAUnitOrTagThatIsTooLongIsNotOffered(t *testing.T) {
	for _, n := range []int{maxValueText, maxValueText + 1} {
		long := strings.Repeat("m", n)
		l := newSettable(func(name string, _ int64) ([]byte, error) {
			if name == manifestName {
				return []byte("tags:\n- {name: SP, role: setpoint, init: 1, unit: " + long + "}\nalarms:\n  defs:\n  - {id: a, tag: " + long + ", on-delay: 1s}\n"), nil
			}
			return nil, fs.ErrNotExist
		})
		for _, id := range []string{"setpoint/SP/init", "alarm/a/on-delay"} {
			if _, ok := l.list.Find(id); ok != (n == maxValueText) {
				t.Errorf("%d characters, %s: offered %v, not %+v", n, id, ok, l.not)
			}
		}
	}
}

type noFileWS struct{ Workspace }

func (noFileWS) File(context.Context, string, string, int64) ([]byte, error) {
	return nil, errors.New("git is away")
}

// Files that couldn't be read now say nothing of the values: they don't go aside, and nothing is saved.
func TestValuesThatCantBeRead(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	l := mustSet(t, e, s, id, levelSP, "60")
	e.b.WS = noFileWS{e.b.WS}
	if l, err := s.ValueList(e.ctx, front, id, ""); err == nil {
		t.Errorf("a list: %+v", l)
	}
	if _, err := s.SetValues(e.ctx, front, id, sets(l, levelSP, "null")); err == nil || e.get(id).ValuesVersion != 1 {
		t.Errorf("a set: %v", err)
	}
	if kept, err := e.b.keptValues(e.ctx, e.get(id)); err == nil {
		t.Errorf("for the brief: %+v", kept)
	}
}
