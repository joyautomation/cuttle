package gate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
)

// A person can approve a failed check only if the pinned naut says that it looked at
// everything (complete). A rule whose finding came without that word could never be
// approved, so each one that a project can bring about is asked of the real naut here.
// Two can't be: IO021, since an I/O list binds only drivers that do nothing on loss,
// and alarms/contact, which needs the contacts file of the controller.
func TestTheRulesComeFromACompleteCheck(t *testing.T) {
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT is not set")
		}
		t.Skip("set CUTTLE_TEST_NAUT to the pinned naut")
	}
	const (
		manifest = "name: u\ntasks:\n  - { program: main.st, scan: 100ms }\ntags:\n  - { name: Level, role: input, type: REAL, init: 0.0 }\ndriver:\n  type: memory\n"
		program  = "PROGRAM main\nVAR x : REAL; END_VAR\nx := Level;\nEND_PROGRAM\n"
	)
	unit := func(extra string, files ...string) map[string]string {
		m := map[string]string{"nautilus.yaml": manifest + extra, "main.st": program}
		for i := 0; i < len(files); i += 2 {
			m[files[i]] = files[i+1]
		}
		return m
	}
	reqs := func(more, test string) map[string]string {
		m := unit("requirements: requirements.yaml\n", "requirements.yaml",
			"requirements:\n  - id: R1\n    title: T\n    text: t\n"+more)
		if test != "" {
			m["main_test.yaml"] = "tests:\n  - name: " + test + "\n    steps:\n      - advance: 1s\n        expect: { Level: 0 }\n"
		}
		return m
	}
	cases := map[string]map[string]string{
		"REQ002":            reqs("    area: Nope\n", ""),
		"REQ003":            reqs("    tags: [Nope]\n", ""),
		"REQ004":            reqs("", `"R9 the level"`),
		"REQ007":            reqs("", `"r1 the level"`),
		"substitutes/error": unit("substitutes:\n  rules:\n    - { match: Level, substitute: true }\n"),
		"cameras/error":     unit("cameras:\n  - { id: c1, asset: P1, kind: snapshot, snapshot-url: \"http://192.0.2.1/s.jpg\" }\n"),
		"checkout/error": unit("checkout: {}\n", "checkout.yaml",
			"points:\n  - { id: a, tag: Nope, kind: DI, method: observe }\n"),
		"mimics/error": unit("", "p.mimic.json", `{"name":"p","canvas":{"width":100,"height":100},"pipes":[],"equipment":[`+
			`{"id":"a","component":"Tank","x":0,"y":0,"width":10,"height":10},{"id":"a","component":"Tank","x":20,"y":0,"width":10,"height":10}]}`),
		"scenes/error": unit("", "p.scene.json", "{"),
		"plant/error": unit("plant: plant.yaml\n", "plant.yaml",
			"areas:\n  - { id: S, label: S }\nequipment:\n  - { id: A, class: Tank, area: Nowhere, label: A }\n"),
		"channels/undeclared": unit("", "main.st",
			"PROGRAM main\nVAR rd : READ; x : REAL; END_VAR\nrd(REQ := FALSE, ID := 'line9', VAR_1 := 'Remote', RD_1 := x);\nEND_PROGRAM\n"),
	}
	gateAs := func(t *testing.T, files map[string]string, spec builder.GateSpec) (*store.GateStep, []store.GateStep) {
		root := t.TempDir()
		exp := filepath.Join(root, "export")
		for name, body := range files {
			path := filepath.Join(exp, "units", "u", name)
			os.MkdirAll(filepath.Dir(path), 0o755)
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\ninstances: [{name: a}]\nassign: [{unit: u, on: a}]\n"), 0o644)
		g := &Gate{Naut: naut, Runner: &sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true}, Scratch: filepath.Join(root, "scratch"), Timeout: 3 * time.Minute}
		spec.Dir, spec.Units, spec.Changed = exp, []string{"u"}, []string{"units/u/main.st"}
		st, err := g.Run(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		return steps(st, store.StepCheck, "u"), st
	}
	gate := func(t *testing.T, files map[string]string) (*store.GateStep, []store.GateStep) {
		return gateAs(t, files, builder.GateSpec{Revert: true})
	}
	for id, files := range cases {
		t.Run(id, func(t *testing.T) {
			s, _ := gate(t, files)
			found := false
			for _, d := range s.Diagnostics {
				found = found || d.ID == id && d.Severity == store.SevError
			}
			if s.OK || !found || !s.Finished {
				t.Errorf("finished %v: %+v", s.Finished, s.Diagnostics)
			}
		})
	}

	// A second project below the unit's: naut checks the unit's and says that it isn't
	// complete. Alone it passes, with a warning that names it. Beside any other reason
	// for that, the unit fails and nobody can approve it.
	second := func(files map[string]string) map[string]string {
		m := map[string]string{"sub/nautilus.yaml": manifest, "sub/main.st": program}
		for k, v := range files {
			m[k] = v
		}
		return m
	}
	logix := "target:\n  logix:\n    processor: 1769-L16ER-BB1B\n    revision: \"38.11\"\n"
	noOwn := second(map[string]string{"main.st": "PROGRAM main\nVAR x : BOOL; END_VAR\nx := TRUE;\nEND_PROGRAM\n"})
	for _, c := range []struct {
		what         string
		files        map[string]string
		ok, finished bool // of the check; finished: a person can approve the revert
		notice       bool
	}{
		{"alone", second(unit("")), true, false, true},
		{"with a rule's finding", second(reqs("    tags: [Nope]\n", "")), false, true, true},
		{"a broken one below", unit("", "sub/nautilus.yaml", "tasks: [", "sub/main.st", program), false, false, false},
		{"a requirements file that is missing", second(unit("requirements: r.yaml\n")), false, false, false},
		{"a requirements file of the wrong shape", second(unit("requirements: r.yaml\n", "r.yaml", "requirements: 3\n")), false, false, false},
		{"a rule's finding and the wrong shape", second(unit("requirements: r.yaml\ncameras:\n  - { id: c1, asset: P1, kind: snapshot, snapshot-url: \"http://192.0.2.1/s.jpg\" }\n", "r.yaml", "requirements: 3\n")), false, false, false},
		{"logix hardware that doesn't read", second(unit(logix + "    hardware: hw.L5X\n")), false, false, false},
		{"logix definitions that don't read", second(unit(logix + "    definitions: { file: d.L5X, sha256: \"00\" }\n")), false, false, false},
		{"virtual devices that don't load", second(unit("", "virtual-devices.yaml", "nope: [")), false, false, false},
		{"alarms that don't load", second(unit("alarms:\n  rules:\n    - { match: { tag: Level }, id: nautilus.input-read }\n")), false, false, false},
		{"a named file that is missing", second(map[string]string{"nautilus.yaml": manifest}), false, false, false},
		{"no manifest of the unit's own", noOwn, false, false, false},
	} {
		t.Run("a second project, "+c.what, func(t *testing.T) {
			s, all := gate(t, c.files)
			approve := s.CanOverride()
			if s.OK != c.ok || approve != c.finished {
				t.Errorf("ok %v, can be approved %v: %+v", s.OK, approve, all)
			}
			if d := findDiag(*s, projectNotChecked); c.notice && (c.ok || c.finished) && (d == nil || !strings.Contains(d.Message, `"sub"`)) {
				t.Errorf("the notice: %+v", s.Diagnostics)
			}
		})
	}

	// What naut takes for a test case is what a unit that the change adds must have one of.
	const one = "tests:\n  - { name: a, scans: 1, expect: { Level: 0 } }\n"
	for _, c := range []struct {
		what  string
		files map[string]string
		id    string // "": it passes
	}{
		{"no suite", unit(""), "cuttle/no-tests"},
		{"a suite where naut doesn't look", unit("", ".t/u_test.yaml", one), "cuttle/no-tests"},
		{"a suite by another name", unit("", "test.yaml", one, "u_test.yml", one), "cuttle/no-tests"},
		{"an empty file", unit("", "u_test.yaml", ""), "cuttle/nothing-tested"},
		{"an empty list", unit("", "u_test.yaml", "tests: []\n"), "cuttle/nothing-tested"},
		{"an empty suite beside a good one", unit("", "a_test.yaml", one, "u_test.yaml", "tests: []\n"), "cuttle/nothing-tested"},
		{"a case without a step", unit("", "u_test.yaml", "tests: [{ name: a }]\n"), "cuttle/nothing-tested"},
		{"a case", unit("", "u_test.yaml", one), ""},
		{"a case, deeper", unit("", "t/deep/u_test.yaml", one), ""},
	} {
		t.Run("a new unit, "+c.what, func(t *testing.T) {
			s, all := gateAs(t, c.files, builder.GateSpec{Added: []string{"u"}})
			ts := steps(all, store.StepTest, "u")
			if s == nil || !s.OK || ts == nil || ts.OK != (c.id == "") {
				t.Fatalf("%+v", all)
			}
			if d := findDiag(*ts, c.id); c.id != "" && (d == nil || d.Severity != store.SevError || !strings.Contains(d.Message, newNeedsTest)) {
				t.Errorf("%+v", ts.Diagnostics)
			}
		})
	}
}
