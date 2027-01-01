package builder

import (
	"context"
	"errors"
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
	e.ws.commits[head].files["system.yaml"] = "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n"
	e.ws.commits[head].files["units/overview/nautilus.yaml"] = "name: overview\n"
	var all []system.Finding
	e.gate.says = func(s GateSpec) []store.GateStep {
		if s.Revert || s.Unkept == nil {
			t.Errorf("%+v", s)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(s.Dir), "base")); !os.IsNotExist(err) {
			t.Errorf("the export of main is left: %v", err)
		}
		fs, err := system.CheckChange(s.Dir, system.Change{Unkept: s.Unkept})
		if err != nil {
			t.Error(err)
		}
		st := store.GateStep{Step: store.StepCuttleCheck, OK: true, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}
		for _, f := range fs {
			if f.ID == system.IDSchema || f.ID == system.IDManifest {
				t.Errorf("the check didn't get that far: %v", f)
			}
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
	if len(all) != 1 || !strings.HasSuffix(all[0].Message, `: "Mode"`) {
		t.Errorf("refused: %v", all)
	}
	if len(e.gate.runs) != 2 || !reflect.DeepEqual(e.gate.runs[0].Unkept, map[string]system.Marks{"lift": {Names: []string{"Old"}}}) || len(e.gate.runs[1].Unkept) != 0 {
		t.Errorf("the gate was told: %+v", e.gate.runs)
	}
	if flagged(r.Flags, store.FlagGateFailed) {
		t.Errorf("%+v", r.Flags)
	}
}

// The brief says what keeps a value, and what to say of a lost signal.
func TestBriefSaysWhatKeepsAValue(t *testing.T) {
	r := store.Request{ID: "r-20261229-0001", Text: "do it", Rounds: []store.Round{{N: 1, Kind: store.RoundFirst}}}
	b := Brief(r, r.Rounds[0], "", "", false, false, false, true)
	for _, want := range []string{"nautilus.yaml has the line `" + system.RetainLines + "` at its top level", "a line for each input that can stop something", "whether it opens or closes on a fault", "in a VAR RETAIN block of the PROGRAM itself", "a VAR_GLOBAL RETAIN block of a file without a PROGRAM"} {
		if !strings.Contains(b, want) {
			t.Errorf("the brief doesn't say %q", want)
		}
	}
}

// Setpoints alone are reason enough to look at what was before: those of main aren't told as brought by the change.
func TestTheSetpointsOfMainAreNotTheChanges(t *testing.T) {
	const old = "name: lift\ntags:\n  - { name: Old, role: setpoint, init: 1 }\n"
	e := setup(t, "echo '  - { name: New, role: setpoint, init: 1 }' >> units/lift/nautilus.yaml\n")
	head, _ := e.ws.Head(e.ctx)
	e.ws.commits[head].files["units/lift/nautilus.yaml"] = old
	id := e.create("x", "lift")
	e.step()
	e.want(id, store.Review)
	if len(e.gate.runs) != 1 || !reflect.DeepEqual(e.gate.runs[0].Unkept, map[string]system.Marks{"lift": {Setpoints: []string{"Old"}}}) {
		t.Errorf("the gate was told: %+v", e.gate.runs)
	}
}

// After a rebase it is the new main that a change is compared with.
func TestWhatNothingKeepsAfterARebase(t *testing.T) {
	const old, since = "name: lift\ntags:\n  - { name: Old, role: state, init: 1, retain: true }\n", "  - { name: Since, role: state, init: 1, retain: true }\n"
	e := setup(t, editLift)
	head, _ := e.ws.Head(e.ctx)
	e.ws.commits[head].files["units/lift/nautilus.yaml"] = old
	id := e.create("x", "lift")
	e.step()
	e.want(id, store.Review)
	e.ws.commitOnMain(map[string]string{"units/lift/nautilus.yaml": old + since})
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(id, store.Applied)
	var got [][]string
	for _, g := range e.gate.runs {
		got = append(got, g.Unkept["lift"].Names)
	}
	if want := [][]string{{"Old"}, {"Old", "Since"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the gate was told %v, want %v", got, want)
	}
}

// baseFails is a workspace whose export of what a change started from goes wrong.
type baseFails struct {
	*memWS
	how func() error
}

func (w baseFails) Export(ctx context.Context, commit, dst string) error {
	if filepath.Base(dst) == "base" {
		return w.how()
	}
	return w.memWS.Export(ctx, commit, dst)
}

// A panic means that what was before isn't known, and not that there was nothing.
func TestAPanicOverWhatWasBeforeBlocksNothing(t *testing.T) {
	e := setup(t, "")
	head, _ := e.ws.Head(e.ctx)
	e.ws.commits[head].files["units/lift/nautilus.yaml"] = "name: lift\ntags: [{ name: Old, role: state, init: 1, retain: true }]\n"
	look := func(how func() error) (map[string]system.Marks, error) {
		t.Helper()
		after := t.TempDir()
		if err := e.ws.Export(e.ctx, head, after); err != nil {
			t.Fatal(err)
		}
		e.b.WS = baseFails{e.ws, how}
		return e.b.unkeptBefore(e.ctx, head, after, filepath.Join(t.TempDir(), "base"))
	}
	if was, err := look(func() error { panic("boom") }); was != nil || err != nil {
		t.Errorf("a panic: %v %v", was, err)
	}
	broken := errors.New("no disk")
	if _, err := look(func() error { return broken }); !errors.Is(err, broken) {
		t.Errorf("an error: %v", err)
	}
}

// A unit that begins to keep its values is said in a line that warns of nothing; any other key
// that is protected has its red flag beside it.
func TestAUnitThatStartsToKeepIsSaid(t *testing.T) {
	const p = "units/lift/nautilus.yaml"
	r := store.Request{Where: store.Where{Unit: "lift"}}
	keeps := KeyChange{Path: p, Keeps: "it keeps Mode"}
	fl := Flags(r, []string{p}, Ingested{}, store.Round{}, []KeyChange{keeps})
	if len(fl) != 1 || fl[0].Kind != store.FlagKeepsValues || fl[0].Severity != store.Info || fl[0].Detail != keeps.Keeps || !reflect.DeepEqual(fl[0].Paths, []string{p}) || warningFlags(fl) != 0 {
		t.Errorf("alone: %+v", fl)
	}
	fl = Flags(r, []string{p}, Ingested{}, store.Round{}, []KeyChange{keeps, {Path: p, Why: "changed: tls"}})
	if len(fl) != 2 || !flagged(fl, store.FlagKeepsValues) || !flagged(fl, store.FlagProtected) || warningFlags(fl) != 1 {
		t.Errorf("with another key: %+v", fl)
	}
}

// The list of requests counts what warns, and not the line of a unit that begins to keep values.
func TestTheListCountsWhatWarns(t *testing.T) {
	for want, keys := range [][]KeyChange{{{Path: "units/lift/nautilus.yaml", Keeps: "it keeps Mode"}}, {{Path: "units/lift/nautilus.yaml", Keeps: "it keeps Mode"}, {Path: "units/lift/nautilus.yaml", Why: "changed: tls"}}} {
		e, _ := svcSetup(t, editLift)
		e.ws.keys = keys
		id := e.create("x", "lift")
		e.step()
		r := e.want(id, store.Review)
		if got := summary(r).FlagsCount; got != want || !flagged(r.Flags, store.FlagKeepsValues) {
			t.Errorf("%d flags, want %d: %+v", got, want, r.Flags)
		}
	}
}

// Other tags than the reviewer saw after a rebase: look again.
func TestARebaseThatKeepsOtherTagsIsLookedAtAgain(t *testing.T) {
	const p = "units/lift/nautilus.yaml"
	round := store.Round{Kind: store.RoundRebase}
	x := store.Request{Where: store.Where{Unit: "lift"}, Rounds: []store.Round{round}, Flags: []store.Flag{{Kind: store.FlagKeepsValues, Severity: store.Info, Detail: "it keeps Mode", Paths: []string{p}}}}
	for line, moved := range map[string]bool{"it keeps Mode": false, "it keeps Mode, Pump": true} {
		fl := rebaseFlags(x, []string{p}, nil, []KeyChange{{Path: p, Keeps: line}}, nil, nil, "", nil, round, []string{p})
		if flagged(fl, store.FlagRebaseMoved) != moved {
			t.Errorf("%s: %+v", line, fl)
		}
	}
}
