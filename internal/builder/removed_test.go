package builder

import (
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

// removedEnv has a request in review that takes away the units well and fan, and touches cons,
// which reads well.
func removedEnv(t *testing.T, more map[string]string) (*env, string, *GateSpec) {
	t.Helper()
	e, _ := svcSetup(t, "rm -r units/well units/fan\necho x >> units/cons/note.txt\necho 'version: 1 # changed' > system.yaml\necho '@cost 0.10'\n")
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

// Each unit that goes has a red flag of its own that says where it stops, who reads it, what becomes
// of its values and what else the change touches.
func TestAUnitThatGoesHasItsRedFlag(t *testing.T) {
	e, id, spec := removedEnv(t, nil)
	fl := removedOf(e.get(id))
	if len(fl) != 2 || !slices.Equal(spec.Removed, []string{"fan", "well"}) || len(spec.Added) != 0 {
		t.Fatalf("flags %+v, the gate got %v", fl, spec.Removed)
	}
	fan, well := fl[0], fl[1]
	for _, f := range fl {
		if f.Severity != store.Red || len(f.Paths) != 1 || !strings.Contains(f.Detail, "This also changes cons.") || strings.Contains(f.Detail, "couldn't") {
			t.Errorf("%+v", f)
		}
	}
	if !strings.Contains(fan.Detail, "takes the unit fan away. No instance runs it.") || strings.Contains(fan.Detail, "read by") {
		t.Errorf("fan: %s", fan.Detail)
	}
	for _, s := range []string{"takes the unit well away. It runs on b, and stops there once this is approved.", "unless another unit named well has run since", "Its tags are read by cons."} {
		if !strings.Contains(well.Detail, s) {
			t.Errorf("well: no %q in %s", s, well.Detail)
		}
	}
	if !flagged(e.get(id).Flags, store.FlagTestsChanged) {
		t.Error("the flag for changed tests is gone")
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
		if fl := removedOf(r); len(fl) != 2 || strings.Contains(fl[1].Detail, "read by cons, late.") != reads {
			t.Errorf("reads %v: %+v", reads, fl)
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
