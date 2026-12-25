package serve

// naut's own words at a load, and its first save, are what the list of lost values is made
// from. This holds the pinned naut to them.

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
)

const lostOld = `  - { name: LevelSP, role: setpoint, type: REAL, init: 60.0 }
  - { name: OldName, role: setpoint, type: REAL, init: 5.0 }
  - { name: Same, role: setpoint, type: REAL, init: 9.0 }
  - { name: Lim, role: setpoint, type: Limits, init: { Hi: 30.0, On: false } }
  - { name: Tbl, role: setpoint, type: "ARRAY[1..3] OF INT", init: [1, 1, 1] }
  - { name: Big, role: setpoint, type: LINT, init: 0 }
  - { name: Txt, role: setpoint, type: STRING, init: "a" }
`
const lostOldProgram = `TYPE Limits : STRUCT Hi : REAL; On : BOOL; END_STRUCT END_TYPE
PROGRAM P
VAR_EXTERNAL Counter : DINT; END_VAR
VAR RETAIN Runs : DINT; Kept : DINT; END_VAR
Counter := Counter + 1; Runs := 1234; Kept := 7;
END_PROGRAM
`

func lostRig(t *testing.T, tags, program string) *savedRig {
	g := newSavedRig(t, map[string]string{"c1": probeTree(t, lostOld, lostOldProgram), "c2": probeTree(t, tags, program)})
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK || ua.Lost != nil {
		t.Fatalf("first apply: %+v", ua)
	}
	g.write("LevelSP", 71.5)
	g.write("OldName", 8.5)
	g.write("Big", 9007199254740993)
	g.write("Txt", strings.Repeat("ä<&", 40))
	time.Sleep(3 * time.Second) // naut saves
	return g
}

func (g *savedRig) change() contract.UnitApply {
	return g.apply(contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"probe": {"nautilus.yaml", "p.st"}}})
}

func TestWhatARealNautDoesNotTakeOver(t *testing.T) {
	tags := strings.NewReplacer(
		"LevelSP, role: setpoint, type: REAL, init: 60.0", "LevelSP, role: setpoint, type: DINT, init: 62",
		"name: OldName", "name: NewName", `"ARRAY[1..3] OF INT", init: [1, 1, 1]`, `"ARRAY[1..2] OF INT", init: [1, 1]`,
		`Big, role: setpoint, type: LINT, init: 0`, `Big, role: setpoint, type: BOOL, init: false`,
		`Txt, role: setpoint, type: STRING, init: "a"`, `Txt, role: setpoint, type: DINT, init: 3`).Replace(lostOld)
	program := strings.NewReplacer("Hi : REAL", "Hi : BOOL", "Runs : DINT", "Runs : BOOL", "Runs := 1234", "Runs := FALSE", "; Kept : DINT", "", " Kept := 7;", "").Replace(lostOldProgram)
	tags = strings.Replace(tags, "Hi: 30.0", "Hi: false", 1)
	g := lostRig(t, tags, program)
	begun := time.Now()
	ua := g.change()
	t.Logf("the apply took %s: %+v", time.Since(begun), ua.Lost)
	want := map[string]string{contract.LostType: "Big LevelSP Lim Tbl Txt main.Runs", contract.LostGone: "OldName main.Kept"}
	if !ua.OK || !reflect.DeepEqual(kindsOf(ua.Lost), want) {
		t.Fatalf("%+v, lost %v, want %v", ua, kindsOf(ua.Lost), want)
	}
	vs, why := g.h.LostValues(g.ctx, "probe", "c2", *ua.Lost)
	got := map[string][2]string{}
	for _, v := range vs {
		got[v.Name] = [2]string{strings.Join(strings.Fields(string(v.Was)), ""), string(v.Started)}
	}
	if why != "" || got["LevelSP"] != [2]string{"71.5", "62"} || got["OldName"] != [2]string{"8.5", ""} ||
		got["Tbl"] != [2]string{"[1,1,1]", "[1,1]"} || got["main.Runs"] != [2]string{"1234", "false"} || got["Big"][1] != "false" || got["Txt"][1] != "3" {
		t.Fatalf("%q %v", why, got)
	}
}

// A version without retain: takes nothing over and saves nothing. The file from before stays, so
// its revert has the values again, also when another change without retain: came and went. That
// one lost nothing, and nobody promises that its revert brings something back.
func TestARealNautThatSavesNothing(t *testing.T) {
	old := probeTree(t, lostOld, lostOldProgram)
	bare := func(tags string) string {
		dir := probeTree(t, tags, lostOldProgram)
		p := filepath.Join(dir, "units", "probe", "nautilus.yaml")
		b, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(b), "retain: {}\n") {
			t.Fatalf("no retain: to take out: %v", err)
		}
		os.WriteFile(p, []byte(strings.Replace(string(b), "retain: {}\n", "", 1)), 0o600)
		return dir
	}
	a, b := bare(lostOld), bare(lostOld+"  - { name: More, role: setpoint, type: REAL, init: 1.0 }\n")
	g := newSavedRig(t, map[string]string{"c1": old, "a": a, "b": b, "b-back": a, "a-back": old})
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK {
		t.Fatalf("first apply: %+v", ua)
	}
	g.write("LevelSP", 71.5)
	time.Sleep(3 * time.Second) // naut saves
	prev := "c1"
	step := func(commit string, level float64) map[string]string {
		t.Helper()
		ua := g.apply(contract.ApplyRequest{Commit: commit, Prev: prev, Changed: map[string][]string{"probe": {"nautilus.yaml"}}})
		if v := g.tags()["LevelSP"]; !ua.OK || v != level {
			t.Fatalf("%s: %+v, LevelSP is %v, want %v", commit, ua, v, level)
		}
		time.Sleep(2500 * time.Millisecond) // it would save now
		g.h.SaveRetain()
		prev = commit
		return kindsOf(ua.Lost)
	}
	got := step("a", 60)
	if _, ok := got[contract.LostNoStore]; !ok || !strings.Contains(got[contract.LostGone], "LevelSP") || len(got) != 2 {
		t.Fatalf("lost %v", got)
	}
	for _, c := range []string{"b", "b-back"} {
		if got := step(c, 60); len(got) != 0 {
			t.Errorf("%s: lost %v", c, got)
		}
	}
	if got := step("a-back", 71.5); len(got) != 0 {
		t.Errorf("a-back: lost %v", got)
	}
}

func TestARealNautThatTakesAllOverSaysNothing(t *testing.T) {
	g := lostRig(t, lostOld+"  - { name: More, role: setpoint, type: REAL, init: 1.0 }\n", lostOldProgram)
	if ua := g.change(); !ua.OK || ua.Lost != nil {
		t.Fatalf("%+v, lost %+v", ua, ua.Lost)
	}
}

// What only looks lost: a member that is read from a device, a substitute that waits for its
// input's first read, and a number that was none (NaN is saved as null). The device doesn't answer.
func TestARealNautWithADeadDeviceLosesNothing(t *testing.T) {
	const rule = "substitutes:\n  rules:\n    - { match: PT, substitute: 5, max: 30m }\n"
	tree := func(note, more string) string {
		dir := probeTree(t, "", "")
		u := filepath.Join(dir, "units", "probe")
		for name, body := range map[string]string{
			"modbus.yaml": "sources:\n  - { id: D1, host: 127.0.0.1, port: 503, unitid: 2 }\ntags:\n  - { name: PT, source: D1, table: holding, address: 0, format: int16 }\n",
			"nautilus.yaml": `name: members
drivers:
  - { type: modbus, manifest: modbus.yaml, scan-rate: 100ms }
tasks:
  - { program: p.st, scan: 100ms }
retain: {}
tags:
  - { name: Bad, role: state, type: REAL, init: 0.0, retain: true }
  - { name: PT, role: input, type: INT }
wirings:
  - type: Pump
    params: { endpoint: null }
    sources:
      drive: { driver: modbus, endpoint: "{endpoint}", unit-id: 1 }
    members:
      Running: { from: drive, table: coil, address: 0 }
instances:
  - { name: P101, type: Pump, params: { endpoint: 127.0.0.1 } }
` + more,
			"p.st": "TYPE Pump : STRUCT Running : BOOL; SpeedSP : DINT := 50; Keep : REAL := 1.0; END_STRUCT END_TYPE\nPROGRAM P\n" +
				"VAR_EXTERNAL Bad : REAL; END_VAR\nVAR RETAIN Kept : DINT; END_VAR\nKept := Kept + P101.SpeedSP; Bad := SQRT(-1.0);\nEND_PROGRAM\n" + note,
		} {
			if err := os.WriteFile(filepath.Join(u, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	g := newSavedRig(t, map[string]string{"c1": tree("", rule), "c2": tree("(* c2 *)\n", rule), "c3": tree("(* c2 *)\n", "")})
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK {
		b, _ := os.ReadFile(g.h.logPath("probe"))
		t.Fatalf("first apply: %+v\n%s", ua, b)
	}
	g.write("P101.SpeedSP", 75)
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/api/substitutes", g.h.Port("probe")), "application/json", strings.NewReader(`{"name":"PT","seconds":600}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		t.Fatalf("substitute: %s %s", resp.Status, b)
	}
	t.Logf("substitute: %s %s", resp.Status, b)
	time.Sleep(6 * time.Second)
	t.Logf("saved: %s", g.live())
	fi, _ := os.Stat(g.h.logPath("probe"))
	log, _ := os.ReadFile(g.h.logPath("probe"))
	t.Logf("the log after 6 s: %d bytes\n%s", fi.Size(), log)
	if ua := g.apply(contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"probe": {"p.st"}}}); !ua.OK || ua.Lost != nil {
		t.Fatalf("%+v, lost %+v", ua, ua.Lost)
	}
	time.Sleep(3 * time.Second)
	// And one that naut ends, because the version doesn't allow it any more.
	ua := g.apply(contract.ApplyRequest{Commit: "c3", Prev: "c2", Changed: map[string][]string{"probe": {"nautilus.yaml"}}})
	if want := map[string]string{contract.LostSubstitute: "PT"}; !ua.OK || !reflect.DeepEqual(kindsOf(ua.Lost), want) {
		t.Fatalf("%+v, lost %+v", ua, ua.Lost)
	}
}

// live is the file that the running controller saves to.
func (g *savedRig) live() string {
	g.h.mu.Lock()
	root := g.h.roots["probe"]
	g.h.mu.Unlock()
	b, _ := os.ReadFile(filepath.Join(root, retainFile))
	return strings.Join(strings.Fields(string(b)), "")
}

// A unit that saves setpoints only and whose values don't change: naut saves once at its start
// all the same, so nothing waits and nothing is in doubt.
func TestARealNautWithNothingNewSavesOnce(t *testing.T) {
	quiet := func(note string) string {
		dir := probeTree(t, "", "")
		u := filepath.Join(dir, "units", "probe")
		os.WriteFile(filepath.Join(u, "nautilus.yaml"), []byte("name: probe\ntasks:\n  - program: p.st\n    scan: 100ms\nretain: {}\ntags:\n  - { name: SP, role: setpoint, type: REAL, init: 6.0 }\n"), 0o644)
		os.WriteFile(filepath.Join(u, "p.st"), []byte("PROGRAM P\nVAR X : DINT; END_VAR\nX := X + 1;\nEND_PROGRAM\n"+note), 0o644)
		return dir
	}
	g := newSavedRig(t, map[string]string{"c1": quiet(""), "c2": quiet("(* c2 *)\n")})
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK {
		t.Fatalf("first apply: %+v", ua)
	}
	time.Sleep(3 * time.Second)
	begun := time.Now()
	ua := g.change()
	if took := time.Since(begun); !ua.OK || ua.Lost != nil || took > 4500*time.Millisecond {
		t.Fatalf("%+v, lost %+v after %s", ua, ua.Lost, took)
	}
}

func memberTree(t *testing.T, typ string) string {
	dir := probeTree(t, "", "")
	u := filepath.Join(dir, "units", "probe")
	os.WriteFile(filepath.Join(u, "nautilus.yaml"), []byte(`name: members
tasks:
  - { program: p.st, scan: 100ms }
retain: {}
wirings:
  - type: Pump
    params: { endpoint: null }
    sources:
      drive: { driver: modbus, endpoint: "{endpoint}", unit-id: 1 }
    members:
      Running: { from: drive, table: coil, address: 0 }
instances:
  - { name: P101, type: Pump, params: { endpoint: 127.0.0.1 } }
`), 0o644)
	os.WriteFile(filepath.Join(u, "p.st"), []byte("TYPE Pump : STRUCT Running : BOOL; SpeedSP : "+typ+" := 50; Keep : REAL := 1.0; END_STRUCT END_TYPE\nPROGRAM P\nVAR X : BOOL; END_VAR\nX := P101.Running;\nEND_PROGRAM\n"), 0o644)
	return dir
}

func TestARealNautNamesARetypedMember(t *testing.T) {
	g := newSavedRig(t, map[string]string{"c1": memberTree(t, "DINT"), "c2": memberTree(t, "WORD")})
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK {
		t.Fatalf("first apply: %+v", ua)
	}
	g.write("P101.SpeedSP", 75)
	time.Sleep(3 * time.Second)
	ua := g.change()
	if want := map[string]string{contract.LostType: "P101.SpeedSP"}; !ua.OK || !reflect.DeepEqual(kindsOf(ua.Lost), want) {
		b, _ := os.ReadFile(g.h.logPath("probe"))
		t.Fatalf("%+v, lost %v\n%s", ua, kindsOf(ua.Lost), b)
	}
	if vs, _ := g.h.LostValues(g.ctx, "probe", "c2", *ua.Lost); len(vs) != 1 || string(vs[0].Was) != "75" {
		t.Fatalf("%+v", vs)
	}
}

func TestARealNautThatCantReadTheFile(t *testing.T) {
	g := lostRig(t, lostOld, lostOldProgram)
	if err := g.h.Stop("probe"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(g.h.retainPath("probe"), []byte(`{"tags":{"LevelSP":7`), 0o600)
	ua := g.apply(contract.ApplyRequest{Commit: "c2"})
	last, _ := g.h.retainError(g.ctx, "probe")
	if said := readLoad(g.h.logPath("probe")); !ua.OK || said.unread == "" || said.unread != last ||
		!reflect.DeepEqual(kindsOf(ua.Lost), map[string]string{contract.LostAll: ""}) {
		t.Fatalf("%+v, lost %v; the log says %q, the state %q", ua, kindsOf(ua.Lost), said.unread, last)
	}
}

// Cuttle dies between the start of the new version and its first save. The next start's list is
// made from what the first load left in the log.
func TestARealNautAfterADeathBeforeTheFirstSave(t *testing.T) {
	tags := strings.Replace(lostOld, "LevelSP, role: setpoint, type: REAL, init: 60.0", "LevelSP, role: setpoint, type: DINT, init: 62", 1)
	g := lostRig(t, tags, lostOldProgram)
	if err := g.h.Stop("probe"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.h.StartKeep(g.ctx, "probe", "c2", false); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if g.h.Health(g.ctx, "probe") == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	old := g.h
	old.Sup.StopAll()
	sup := NewSupervisor(old.Sup.Pool)
	t.Cleanup(sup.StopAll)
	g.h = &NautHost{Naut: old.Naut, StateDir: old.StateDir, Export: old.Export, Sup: sup, Ctx: g.ctx}
	g.r = &reconcile.Reconciler{Host: g.h, Instance: "dev-1", HealthWait: 8 * time.Second}
	ua := g.apply(contract.ApplyRequest{Commit: "c2"})
	if !ua.OK || !reflect.DeepEqual(kindsOf(ua.Lost), map[string]string{contract.LostType: "LevelSP"}) {
		t.Fatalf("%+v, lost %v", ua, kindsOf(ua.Lost))
	}
}
