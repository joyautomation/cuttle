package builder

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// A round that marks a mode to be kept in a unit that keeps nothing goes back to the agent with
// the line to add, and the next one, with that line, reaches a person. What main had is told to
// the gate as such.
func TestAValueThatNothingKeepsGoesBack(t *testing.T) {
	const old = "  - { name: Old, role: state, init: 1, retain: true }\n"
	e := setup(t, `f=units/lift/nautilus.yaml
case "$BRIEF" in
*"needs this line at its top level: `+system.RetainLines+` ("*) echo '`+system.RetainLines+`' >> $f;;
*) echo '  - { name: Mode, role: state, init: 1, retain: true }' >> $f;;
esac
`)
	head, _ := e.ws.Head(e.ctx)
	e.ws.commits[head].files["units/lift/nautilus.yaml"] = "name: lift\ntags:\n" + old
	var all []system.Finding
	e.gate.says = func(s GateSpec) []store.GateStep {
		if s.Revert || s.Unkept == nil {
			t.Errorf("%+v", s)
		}
		fs, err := system.CheckChange(s.Dir, system.Change{Unkept: s.Unkept})
		if err != nil {
			t.Error(err)
		}
		st := store.GateStep{Step: store.StepCuttleCheck, OK: true, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}
		for _, f := range fs {
			if f.ID == system.IDRetain && !f.Warning {
				all = append(all, f)
				st.OK = false
				st.Diagnostics = append(st.Diagnostics, store.Diagnostic{Severity: store.SevError, ID: f.ID, File: f.File, Message: f.Message})
			}
		}
		return []store.GateStep{st}
	}
	id := e.create("keep the mode", "lift")
	for i := 0; i < 5 && e.get(id).State != store.Review; i++ {
		e.step()
	}
	r := e.want(id, store.Review)
	if len(all) != 1 || !strings.HasSuffix(all[0].Message, ": Mode") {
		t.Errorf("refused: %v", all)
	}
	if len(e.gate.runs) != 2 || !reflect.DeepEqual(e.gate.runs[0].Unkept, map[string][]string{"lift": {"Old"}}) || len(e.gate.runs[1].Unkept) != 0 {
		t.Errorf("the gate was told: %+v", e.gate.runs)
	}
	if flagged(r.Flags, store.FlagGateFailed) {
		t.Errorf("%+v", r.Flags)
	}
	if _, err := os.Stat(filepath.Join(e.b.State, "export", id, "base")); !os.IsNotExist(err) {
		t.Errorf("the export of main is left: %v", err)
	}
}

// The brief says what keeps a value, and what to say of a lost signal.
func TestBriefSaysWhatKeepsAValue(t *testing.T) {
	r := store.Request{ID: "r-20261229-0001", Text: "do it", Rounds: []store.Round{{N: 1, Kind: store.RoundFirst}}}
	b := Brief(r, r.Rounds[0], "", "", false)
	for _, want := range []string{"nautilus.yaml has the line `" + system.RetainLines + "` at its top level", "a line for each input that can stop something", "whether it opens or closes on a fault"} {
		if !strings.Contains(b, want) {
			t.Errorf("the brief doesn't say %q", want)
		}
	}
}
