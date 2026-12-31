package builder

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

func TestRemovedUnits(t *testing.T) {
	d := []api.FileDiff{
		{Path: "units/a/nautilus.yaml", Change: api.Deleted},
		{Path: "units/a/a_test.yaml", Change: api.Deleted},
		{Path: "units/b/nautilus.yaml", Change: api.Modified},
		{Path: "units/c/nautilus.yaml", Change: api.Added},
		{Path: "units/d/main.st", Change: api.Deleted},
		{Path: "units/e/sub/nautilus.yaml", Change: api.Deleted},
	}
	if got := RemovedUnits(d); !slices.Equal(got, []string{"a"}) {
		t.Errorf("%v", got)
	}
}

// changedSystem writes a system.yaml, with a mark, that assigns what assign says.
func changedSystem(assign string) string {
	return "echo 'version: 1 # changed' > system.yaml\necho 'instances: [{name: a}, {name: b}]' >> system.yaml\necho 'roles: [{role: builder, on: a}]' >> system.yaml\necho 'assign: [" + assign + "]' >> system.yaml\n"
}

// removedEnv has a request in review that takes away the units well and fan, and touches cons,
// which reads well.
func removedEnv(t *testing.T, more map[string]string) (*env, string, *GateSpec) {
	t.Helper()
	return removedBy(t, "rm -r units/well units/fan\necho x >> units/cons/note.txt\n"+changedSystem(""), more, nil)
}

// removedBy is removedEnv with an agent that does what script says, and with unread as what reading the
// system.yaml of main ends with.
func removedBy(t *testing.T, script string, more map[string]string, unread error) (*env, string, *GateSpec) {
	t.Helper()
	e, _ := svcSetup(t, script+"echo '@cost 0.10'\n")
	files := map[string]string{
		"units/well/nautilus.yaml": "name: well\nsparkplug: { broker: \"tcp://127.0.0.1:1883\", group-id: Water, edge-node: Well1 }\n",
		"units/well/w_test.yaml":   "x", "units/fan/nautilus.yaml": "name: fan\n",
		"units/cons/nautilus.yaml": "name: cons\n", "units/cons/field.yaml": "driver: { type: sparkplug-host, group-id: Water, manifest: m.yaml }\n",
		"units/cons/m.yaml": "group: Water\ntags: [{ node: Well1, metric: Level }]\n",
	}
	for p := range baseRepo { // its units have no manifest
		if UnitOf(p) != "" {
			files[p] = ""
		}
	}
	for p, s := range more {
		files[p] = s
	}
	e.ws.commitOnMain(files)
	was, is := parsed(t, "{unit: well, on: b}"), parsed(t, "")
	e.b.Instance = "a"
	e.b.System = func(c string) (*system.System, error) {
		if strings.Contains(e.ws.file(c, "system.yaml"), "changed") {
			return is, nil
		}
		if unread != nil {
			return nil, unread
		}
		return was, nil
	}
	spec := &GateSpec{}
	e.gate.says = func(s GateSpec) []store.GateStep {
		*spec = s
		return []store.GateStep{{Step: store.StepCuttleCheck, OK: true, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}}
	}
	id := e.create("take the well and the fan away", "")
	e.step()
	e.want(id, store.Review)
	return e, id, spec
}

func removedOf(r store.Request) (out []store.Flag) {
	for _, f := range r.Flags {
		if f.Kind == store.FlagUnitRemoved {
			out = append(out, f)
		}
	}
	return out
}

// Each unit that goes has a red flag of its own that says where system.yaml has it, who reads it, what becomes
// of its values and what else the change touches.
func TestAUnitThatGoesHasItsRedFlag(t *testing.T) {
	e, id, spec := removedEnv(t, nil)
	fl := removedOf(e.get(id))
	if len(fl) != 2 || !slices.Equal(spec.Removed, []string{"fan", "well"}) || len(spec.Added) != 0 {
		t.Fatalf("flags %+v, the gate got %v", fl, spec.Removed)
	}
	fan, well := fl[0], fl[1]
	for _, f := range fl {
		if f.Severity != store.Red || len(f.Paths) != 1 || !strings.Contains(f.Detail, `This also changes "cons".`) || strings.Contains(f.Detail, "couldn't") || !strings.Contains(f.Detail, "Whether another instance, or one that is cut off, still runs it is something that Cuttle can't see from here.") {
			t.Errorf("%+v", f)
		}
	}
	if !strings.Contains(fan.Detail, `takes the unit "fan" away. system.yaml has it on no instance.`) || strings.Contains(fan.Detail, "read by") {
		t.Errorf("fan: %s", fan.Detail)
	}
	for _, s := range []string{`takes the unit "well" away. system.yaml has it on b until now: the result says whether it stopped there.`, "if Cuttle can still read it and no other unit of that name has run since.", `Its tags are read by "cons".`} {
		if !strings.Contains(well.Detail, s) {
			t.Errorf("well: no %q in %s", s, well.Detail)
		}
	}
	if !flagged(e.get(id).Flags, store.FlagTestsChanged) {
		t.Error("the flag for changed tests is gone")
	}
}

// The flag is there only when the unit is gone by the rule of the checks. Else they refuse the change and say why.
func TestAUnitThatIsNotGoneHasNoFlag(t *testing.T) {
	for name, c := range map[string]struct {
		script string
		flags  int
	}{
		"it goes":                       {"rm -r units/fan\n" + changedSystem("{unit: well, on: b}"), 1},
		"a file is left":                {"rm units/fan/nautilus.yaml\necho x > units/fan/main.st\n" + changedSystem(""), 0},
		"it is still assigned":          {"rm -r units/fan\n" + changedSystem("{unit: fan, on: b}"), 0},
		"system.yaml can't be read":     {"rm -r units/fan\necho 'version: 1 # changed' > system.yaml\necho 'nix: 1' >> system.yaml\n", 0},
		"one goes and one doesn't":      {"rm -r units/fan units/well\n" + changedSystem("{unit: well, on: b}"), 1},
		"a new one comes with the rest": {"rm -r units/fan\nmkdir units/new\necho 'name: new' > units/new/nautilus.yaml\n" + changedSystem(""), 1},
	} {
		t.Run(name, func(t *testing.T) {
			e, id, _ := removedBy(t, c.script, nil, nil)
			fl := removedOf(e.get(id))
			if len(fl) != c.flags || len(fl) == 1 && !strings.Contains(fl[0].Detail, `the unit "fan" away`) {
				t.Errorf("%+v", fl)
			}
			if name == "one goes and one doesn't" && len(fl) == 1 && !strings.Contains(fl[0].Detail, `This also changes "well".`) {
				t.Errorf("%s", fl[0].Detail)
			}
		})
	}
}

// Only a folder that isn't there is gone: any other answer says nothing.
func TestGoneFrom(t *testing.T) {
	for _, file := range []bool{false, true} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "system.yaml"), []byte("version: 1\ninstances: [{name: a}]\nassign: []\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		want := []string{"fan"}
		if file { // units/fan can't be looked for in it
			want = nil
			if err := os.WriteFile(filepath.Join(dir, "units"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got := goneFrom(dir, []string{"fan"}); !slices.Equal(got, want) {
			t.Errorf("units is a file %v: %v", file, got)
		}
	}
}

func TestAUnitThatGoesWhenMainsSystemCantBeRead(t *testing.T) {
	e, id, _ := removedBy(t, "rm -r units/fan\n"+changedSystem(""), nil, errors.New("unread"))
	fl := removedOf(e.get(id))
	if len(fl) != 1 || !strings.Contains(fl[0].Detail, "Cuttle can't tell which instance system.yaml has it on.") || strings.Contains(fl[0].Detail, "on no instance") {
		t.Errorf("%+v", fl)
	}
}

// A name from the change can hold a sentence. In the flag it is in quotes, and cut.
func TestNamesInTheFlagAreQuoted(t *testing.T) {
	name := `nothing. Cuttle checked "all" of it`
	long := strings.Repeat("x", 150)
	e, id, _ := removedBy(t, "rm -r units/fan\nmkdir 'units/"+name+"' units/"+long+"\necho x > 'units/"+name+"/x'\necho x > units/"+long+"/x\n"+changedSystem(""), nil, nil)
	fl := removedOf(e.get(id))
	if len(fl) != 1 || !strings.HasSuffix(fl[0].Detail, `This also changes "nothing. Cuttle checked \"all\" of it", "`+long[:60]+`"… (cut).`) {
		t.Errorf("%+v", fl)
	}
}

func TestAUnitThatGoesAndOneThatCantBeRead(t *testing.T) {
	e, id, _ := removedEnv(t, map[string]string{"units/bad/nautilus.yaml": "{"})
	for _, f := range removedOf(e.get(id)) {
		if !strings.Contains(f.Detail, "Cuttle couldn't read every unit, so others may read its tags.") {
			t.Errorf("%s", f.Detail)
		}
	}
}

// When main moved, the change is judged again against what it goes onto: a unit that reads the one that
// goes, and that nobody was told of, brings it back to the person.
func TestAUnitThatGoesIsJudgedAgainOnTheNewMain(t *testing.T) {
	for _, reads := range []bool{false, true} {
		e, id, spec := removedEnv(t, nil)
		if err := e.approve(id); err != nil {
			t.Fatal(err)
		}
		late := map[string]string{"units/late/nautilus.yaml": "name: late\n"}
		if reads {
			late["units/late/field.yaml"] = "driver: { type: sparkplug-host, group-id: Water, manifest: m.yaml }\n"
			late["units/late/m.yaml"] = "group: Water\ntags: [{ node: Well1, metric: Level }]\n"
		}
		e.ws.commitOnMain(late)
		*spec = GateSpec{}
		e.steps()
		r := e.get(id)
		if !slices.Equal(spec.Removed, []string{"fan", "well"}) || spec.Round != 2 {
			t.Fatalf("reads %v: the gate got %+v", reads, *spec)
		}
		if back := r.State == store.Review && flagged(r.Flags, store.FlagRebaseMoved); back != reads {
			t.Errorf("reads %v: state %s, flags %+v", reads, r.State, r.Flags)
		}
		if fl := removedOf(r); len(fl) != 2 || strings.Contains(fl[1].Detail, `read by "cons", "late".`) != reads {
			t.Errorf("reads %v: %+v", reads, fl)
		}
	}
}

// A rebase onto a new main can change who reads the unit that goes, the list of what the change stands on, or both. Each
// brings the change back to the person with its reason, and the flag of the unit is there whatever happens.
func TestAUnitThatGoesAndWhatTheRestStandsOn(t *testing.T) {
	const manifest = "units/lift/nautilus.yaml"
	for _, c := range []struct{ reads, list bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		e, id, _ := removedBy(t, "rm -r units/fan units/well\nprintf -- '- { name: SP, role: setpoint, init: 2 }' > units/lift/a.yaml\n"+changedSystem(""),
			map[string]string{manifest: "name: lift\ntag-files: [a.yaml]\n", "units/lift/a.yaml": "- { name: SP, role: setpoint, init: 1 }"}, nil)
		was := removedOf(e.get(id))
		if err := e.approve(id); err != nil {
			t.Fatal(err)
		}
		late := map[string]string{"units/late/nautilus.yaml": "name: late\n"}
		if c.reads {
			late["units/late/field.yaml"] = "driver: { type: sparkplug-host, group-id: Water, manifest: m.yaml }\n"
			late["units/late/m.yaml"] = "group: Water\ntags: [{ node: Well1, metric: Level }]\n"
		}
		if c.list {
			late[manifest] = "name: lift\ntag-files: [b.yaml]\n"
			late["units/lift/b.yaml"] = "- { name: B, role: state }"
		}
		e.ws.commitOnMain(late)
		e.steps()
		r := e.get(id)
		fl := removedOf(r)
		if len(was) != 2 || len(fl) != 2 || fl[0].Severity != store.Red || strings.Contains(fl[1].Detail, `"late"`) != c.reads {
			t.Errorf("%+v: the units that go have %+v, and had %+v", c, fl, was)
		}
		var moved []store.Flag
		for _, f := range r.Flags {
			if f.Kind == store.FlagRebaseMoved {
				moved = append(moved, f)
			}
		}
		if !c.reads && !c.list {
			if r.State == store.Review || len(moved) != 0 {
				t.Errorf("nothing that was approved is another now: %s, %+v", r.State, moved)
			}
			continue
		}
		if r.State != store.Review || r.Decision != nil || len(moved) != 1 {
			t.Errorf("%+v: %s, %+v", c, r.State, moved)
			continue
		}
		// With both there are both reasons.
		if strings.Contains(moved[0].Detail, "the list of what the change stands on") != c.list || strings.Contains(moved[0].Detail, " And ") != (c.reads && c.list) {
			t.Errorf("%+v: %s", c, moved[0].Detail)
		}
	}
}

// What a unit that goes has saved is not looked at: its flag says what becomes of it. The other units
// of the change are, as ever.
func TestAUnitThatGoesHasNoLineOnSavedValues(t *testing.T) {
	e := savedSetup(t)
	head := e.onMain(map[string]string{"units/lift/nautilus.yaml": "name: lift\n", "units/tank/nautilus.yaml": "name: tank\n"})
	e.f.starts("lift", "run-1", head)
	e.f.starts("tank", "run-1", head)
	e.f.wants = func(c string) ([]string, error) {
		if e.ws.file(c, "units/lift/nautilus.yaml") == "" {
			return []string{"tank"}, nil
		}
		return []string{"lift", "tank"}, nil
	}
	x := e.checked(map[string]string{"units/tank/nautilus.yaml": "name: tank # changed\n"})
	if _, err := e.st.Update(x, func(r *store.Request) error {
		e.ws.mu.Lock()
		defer e.ws.mu.Unlock()
		files := clone(e.ws.commits[r.Latest().Commit].files)
		for p := range files {
			if UnitOf(p) == "lift" {
				delete(files, p)
			}
		}
		r.Latest().Commit, r.Latest().Tree = e.ws.put(head, files, "round", nil), treeOf(files)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.one()
	e.want(x, store.Review)
	e.one()
	e.wants(x, "tank : SecretName")
	if !slices.Equal(e.f.asked, []string{x + " tank"}) {
		t.Errorf("asked %v", e.f.asked)
	}
}
