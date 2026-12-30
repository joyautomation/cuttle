package twin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/serve"
)

const (
	dryManifest = `name: lift
tasks:
  - program: p.st
    scan: 100ms
retain: {}
tags:
  - { name: Counter, role: state, type: DINT, init: 0 }
  - { name: LevelSP, role: setpoint, type: REAL, init: 60.0 }
  - { name: OldName, role: setpoint, type: REAL, init: 5.0 }
  - { name: Lim, role: setpoint, type: Limits, init: { Hi: 30.0, On: false } }
  - { name: Tbl, role: setpoint, type: "ARRAY[1..3] OF INT", init: [1, 1, 1] }
`
	dryProgram = `TYPE Limits : STRUCT Hi : REAL; On : BOOL; END_STRUCT END_TYPE
PROGRAM P
VAR_EXTERNAL Counter : DINT; END_VAR
VAR RETAIN Runs : DINT; END_VAR
Counter := Counter + 1; Runs := 1234;
END_PROGRAM
`
	dryValues = `{"tags":{"LevelSP":71.5,"OldName":8.5,"Lim":{"Hi":30.5,"On":true},"Tbl":[7,8,9]},"locals":{"main":{"Runs":1234}}}`
)

// realDry checks a change against a unit that runs with the real naut on dryManifest.
func realDry(t *testing.T, saved, manifest, program string) (serve.DryAnswer, time.Duration) {
	t.Helper()
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT is not set")
		}
		t.Skip("set CUTTLE_TEST_NAUT to run against a real naut")
	}
	naut, _ = filepath.EvalSymlinks(naut)
	write := func(manifest, program string) string {
		d := dryExport(t, manifest)
		os.WriteFile(filepath.Join(d, "units", "lift", "p.st"), []byte(program), 0o644)
		return d
	}
	h := runningUnit(t, "", saved, write(dryManifest, dryProgram))
	state, _ := filepath.EvalSymlinks(t.TempDir())
	m := &Manager{Runner: &sandbox.Bwrap{Roots: []string{state}, UnscopedForTests: true, Tools: map[string]string{"naut": naut}},
		Naut: naut, StateDir: state}
	begun := time.Now()
	a := m.CheckSaved(context.Background(), h, "r-1", "lift", write(manifest, program))
	took := time.Since(begun)
	if ents, _ := os.ReadDir(filepath.Join(state, SavedDir)); len(ents) != 0 {
		t.Errorf("left behind: %v", ents)
	}
	return a, took
}

func TestRealCheckOfSavedValues(t *testing.T) {
	list := func(a serve.DryAnswer) string {
		var out []string
		for _, l := range a.Lines {
			out = append(out, l.Kind+" "+strings.Join(l.Names, " "))
		}
		return strings.Join(out, "; ")
	}
	retyped := strings.NewReplacer("LevelSP, role: setpoint, type: REAL, init: 60.0", "LevelSP, role: setpoint, type: DINT, init: 62",
		"name: OldName", "name: NewName", `"ARRAY[1..3] OF INT", init: [1, 1, 1]`, `"ARRAY[1..2] OF INT", init: [1, 1]`, "Hi: 30.0", "Hi: false").Replace(dryManifest)
	for name, c := range map[string]struct {
		saved, manifest, program, lines, why string
	}{
		"fits": {dryValues, dryManifest, dryProgram, "", ""},
		"doesn't fit": {dryValues, retyped, strings.NewReplacer("Hi : REAL", "Hi : BOOL", "Runs : DINT", "Runs : BOOL", "Runs := 1234", "Runs := FALSE").Replace(dryProgram),
			"lost-type LevelSP Lim Tbl main.Runs; lost-gone OldName", ""},
		"an endless loop":      {dryValues, strings.Replace(dryManifest, "name: OldName", "name: NewName", 1), strings.Replace(dryProgram, "Runs := 1234;", "Runs := 1234; WHILE TRUE DO Counter := Counter + 1; END_WHILE;", 1), "lost-gone OldName", ""},
		"doesn't compile":      {dryValues, dryManifest, "PROGRAM P\nthis is no program\nEND_PROGRAM\n", "", contract.SavedEnded},
		"no retain":            {dryValues, strings.Replace(dryManifest, "retain: {}\n", "", 1), dryProgram, "lost-gone LevelSP Lim OldName Tbl main.Runs; lost-no-store ", ""},
		"in a file of its own": {dryValues, strings.Replace(dryManifest, "retain: {}", "retain: { file: other.json }", 1), dryProgram, "lost-gone LevelSP Lim OldName Tbl main.Runs; lost-no-store ", ""},
	} {
		t.Run(name, func(t *testing.T) {
			a, took := realDry(t, c.saved, c.manifest, c.program)
			t.Logf("took %s: %+v", took.Round(10*time.Millisecond), a.Lines)
			if a.Quiet || a.Why != c.why || list(a) != c.lines {
				t.Errorf("%+v", a)
			}
			if took > 15*time.Second {
				t.Errorf("it took %s", took)
			}
			for _, v := range a.Values {
				if v.Name == "LevelSP" && c.why == "" && v.Kind == contract.LostType && (string(v.Was) != "71.5" || string(v.Started) != "62") {
					t.Errorf("%+v", v)
				}
			}
		})
	}
}

// Nearly as much as Cuttle carries from one run to the next (4 MiB). naut's own save of it is about
// three times as long: it gives each element of an array a line.
func TestRealCheckOfManySavedValues(t *testing.T) {
	var vals, tags []string
	for i := range 39 {
		vals = append(vals, fmt.Sprintf(`"T%d":[%s1000]`, i, strings.Repeat("1000,", 19999)))
		tags = append(tags, fmt.Sprintf("  - { name: T%d, role: setpoint, type: \"ARRAY[1..20000] OF INT\" }\n", i))
	}
	saved := `{"tags":{"OldName":8.5,` + strings.Join(vals, ",") + `}}`
	a, took := realDry(t, saved, strings.Replace(dryManifest, "name: OldName", "name: NewName", 1)+strings.Join(tags, ""), dryProgram)
	t.Logf("%d bytes took %s: %+v", len(saved), took.Round(10*time.Millisecond), a.Lines)
	if a.Why != "" || len(a.Lines) != 1 || strings.Join(a.Lines[0].Names, " ") != "OldName" {
		t.Errorf("why %q, %+v", a.Why, a.Lines)
	}
}
