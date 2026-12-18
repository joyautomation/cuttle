package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A program in a subfolder of a unit is composed AND drawn from a view of the unit (its libraries,
// manifest, profiles), as the controller sees it, against a real naut and the real sandbox:
//   - a subfolder program that calls a library block is drawn with the block's own pins and
//     fbTypes, the same model as the same file at the unit's root (LD, FBD and SFC);
//   - a unit with dialect: composes with the dialect's libraries ahead, so the hash is equal;
//   - a root file named like the view's program file does not break the view;
//   - the review card draws a programs/ file with each side's own commit's library pins.
const viewTags = `tags:
  - { name: Sensor,   role: input,    type: REAL, init: 0.0 }
  - { name: Setpoint, role: setpoint, type: REAL, init: 50.0 }
  - { name: Actuator, role: output,   type: REAL }
  - { name: Alarm,    role: output,   type: BOOL }
driver:
  type: memory
`

const (
	blkLD = `PROGRAM PBlkLd
LD
  RUNG start
    m:MotorStarter(Mode := 1, AutoReq := TRUE, Permissive := TRUE, RunFb := FALSE, Reset := FALSE, Run => Alarm)
END_LD
END_PROGRAM
`
	blkFBD = `PROGRAM PBlkFbd
FBD
  m : MotorStarter(Mode := 1, AutoReq := TRUE, Permissive := TRUE, RunFb := FALSE, Reset := FALSE)
  Alarm := m.Run
END_FBD
END_PROGRAM
`
	blkSFC = `PROGRAM PBlkSfc
VAR
  m : MotorStarter;
END_VAR
SFC
  INITIAL_STEP Idle:
    N  Go;
  END_STEP
  ACTION Go:
    m(Mode := 1, AutoReq := TRUE, Permissive := TRUE, RunFb := FALSE, Reset := FALSE);
  END_ACTION
END_SFC
END_PROGRAM
`
)

func manifestOf(extra, ld, fbd, sfc string) string {
	return "name: view\n" + extra + "tasks:\n  - program: " + ld + "\n    scan: 100ms\n  - name: fb\n    program: " + fbd + "\n    scan: 100ms\n  - name: sq\n    program: " + sfc + "\n    scan: 100ms\n" + viewTags
}

func (e *realEnv) model(unit, commit, task string) (string, string) {
	e.t.Helper()
	r, err := e.svc.Logic.Logic(e.ctx, commit, unit, task)
	if err != nil || r.Diagram.Fallback != "" || r.Diagram.Model == nil {
		e.t.Fatalf("%s/%s: %+v %v (log %v)", unit, task, r, err, e.logged)
	}
	return string(r.Diagram.Model), r.SourceSHA256
}

func TestLogicSubfolderViewAgainstRealNaut(t *testing.T) {
	e := newRealEnv(t)
	motor := filepath.Join("testdata", "logic", "lib", "motor.ld")
	for _, f := range []struct{ name, ld, fbd, sfc string }{{"r1", "programs/blk.ld", "programs/blk.fbd", "programs/blk.sfc"}, {"r1root", "blk.ld", "blk.fbd", "blk.sfc"}} {
		e.write(f.name, "nautilus.yaml", manifestOf("", f.ld, f.fbd, f.sfc))
		e.write(f.name, f.ld, blkLD)
		e.write(f.name, f.fbd, blkFBD)
		e.write(f.name, f.sfc, blkSFC)
		e.copyFile(motor, filepath.Join(e.work, "units", f.name, "lib", "motor.ld"))
	}
	// a dialect (its libraries go ahead of the unit's) and a program in a subfolder
	e.write("dia", "nautilus.yaml", "name: dia\ndialect: logix\ntasks:\n  - program: lad.ld\n    scan: 100ms\n  - name: sub\n    program: programs/sub.ld\n    scan: 100ms\n"+viewTags)
	e.copyFile(filepath.Join("testdata", "logic", "lad.ld"), filepath.Join(e.work, "units", "dia", "lad.ld"))
	e.copyFile(filepath.Join("testdata", "logic", "programs", "sub.ld"), filepath.Join(e.work, "units", "dia", "programs", "sub.ld"))
	// a root file named like the view's program file, and a program in a subfolder
	e.write("clash", "nautilus.yaml", manifestOf("", "programs/blk.ld", "programs/blk.fbd", "programs/blk.sfc"))
	e.write("clash", "programs/blk.ld", blkLD)
	e.write("clash", "programs/blk.fbd", blkFBD)
	e.write("clash", "programs/blk.sfc", blkSFC)
	e.copyFile(motor, filepath.Join(e.work, "units", "clash", "cuttle-program.ld")) // a library, named like the view's program file
	// the card: a programs/ file calls a lib block, and the lib's pins change between base and head
	e.write("card", "nautilus.yaml", manifestOf("", "programs/blk.ld", "programs/blk.fbd", "programs/blk.sfc"))
	e.write("card", "programs/blk.ld", blkLD)
	e.write("card", "programs/blk.fbd", blkFBD)
	e.write("card", "programs/blk.sfc", blkSFC)
	e.write("card", "programs/bad.ld", "PROGRAM PBad\nLD\n  RUNG x\n    ( ( (\nEND_PROGRAM\n")
	e.copyFile(motor, filepath.Join(e.work, "units", "card", "lib", "motor.ld"))
	base := e.commit("base")
	lib, err := readFileString(filepath.Join(e.work, "units", "card", "lib", "motor.ld"))
	if err != nil {
		t.Fatal(err)
	}
	e.write("card", "lib/motor.ld", strings.Replace(lib, "    LockedOut : BOOL;", "    ExtraPinHere : BOOL;\n    LockedOut : BOOL;", 1))
	head := e.commit("head")
	if base == head {
		t.Fatal("the lib did not change")
	}

	// R1 (+ hash): the subfolder model is the root one, and holds the block's pins
	for _, c := range []struct{ task, lang string }{{"main", "ld"}, {"fb", "fbd"}, {"sq", "sfc"}} {
		root, _ := e.model("r1root", base, c.task)
		sub, _ := e.model("r1", base, c.task)
		if root != sub {
			t.Errorf("%s: the subfolder model is not the root one:\n sub  %.300s\n root %.300s", c.lang, sub, root)
		}
		if c.lang == "ld" && (!strings.Contains(sub, `"fbTypes"`) || !strings.Contains(sub, `"powerOut":"Run"`) || strings.Contains(sub, `"powerOut":"Q"`)) {
			t.Errorf("LD: the block must be drawn with its own pins and fbTypes: %.400s", sub)
		}
		if c.lang == "fbd" && !strings.Contains(sub, "MotorStarter") {
			t.Errorf("FBD: %.300s", sub)
		}
	}
	for _, unit := range []string{"r1", "r1root", "clash"} {
		progs := e.controller(unit, []string{"main", "fb", "sq"})
		file := map[string]string{"main": "programs/blk.ld", "fb": "programs/blk.fbd", "sq": "programs/blk.sfc"}
		if unit == "r1root" {
			file = map[string]string{"main": "blk.ld", "fb": "blk.fbd", "sq": "blk.sfc"}
		}
		for task, lang := range map[string]string{"main": "ld", "fb": "fbd", "sq": "sfc"} {
			e.checkTask(unit, base, task, file[task], lang, progs, unit)
		}
	}
	// the clash unit draws the same LD as the plain one, and the answer is final (a second read is cached)
	if m, _ := e.model("clash", base, "main"); m != mustModel(e, "r1", base, "main") {
		t.Errorf("clash: the block's pins are not in view")
	}
	// the dialect's libraries are ahead, in the hash of the subfolder program
	progs := e.controller("dia", []string{"main", "sub"})
	e.checkTask("dia", base, "main", "lad.ld", "ld", progs, "dialect")
	e.checkTask("dia", base, "sub", "programs/sub.ld", "ld", progs, "dialect, subfolder")

	// the card: each side is drawn with its own commit's library pins, under the path the card knows
	resp := e.svc.Diagrams.Diagram(e.ctx, base, head, "units/card/programs/blk.ld")
	if resp.Path != "units/card/programs/blk.ld" || resp.Lang != "ld" || resp.Base.Fallback != "" || resp.Head.Fallback != "" {
		t.Fatalf("card: %+v (log %v)", resp, e.logged)
	}
	bj, hj := string(resp.Base.Model), string(resp.Head.Model)
	if strings.Contains(bj, "ExtraPinHere") || !strings.Contains(hj, "ExtraPinHere") {
		t.Errorf("card: each side must see its own lib: base has the pin %v, head has it %v", strings.Contains(bj, "ExtraPinHere"), strings.Contains(hj, "ExtraPinHere"))
	}
	if !strings.Contains(bj, `"powerOut":"Run"`) {
		t.Errorf("card: the base block is not drawn with its pins: %.300s", bj)
	}
	// a file naut cannot draw: the reason names the file as the card knows it, never the view's name
	bad := e.svc.Diagrams.Diagram(e.ctx, base, head, "units/card/programs/bad.ld")
	if bad.Head.Fallback == "" || strings.Contains(bad.Head.Fallback, "cuttle-program") {
		t.Errorf("card: reason %q", bad.Head.Fallback)
	}
	var probe map[string]any
	if json.Unmarshal(resp.Head.Model, &probe) != nil {
		t.Error("card: not JSON")
	}
}

func mustModel(e *realEnv, unit, commit, task string) string {
	m, _ := e.model(unit, commit, task)
	return m
}

func readFileString(p string) (string, error) {
	b, err := os.ReadFile(p)
	return string(b), err
}
