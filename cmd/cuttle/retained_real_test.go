package main

// What the real naut keeps of a unit over a stop of serve and over a power cut, by how the unit
// says that a value is to be kept and by its retain: section. The rule cuttle/retain-unkept
// (internal/system) goes by this. Needs CUTTLE_TEST_NAUT; CI builds naut at the pin.

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/system"
)

// keptUnit takes over what a person writes to Cmd, in every form that naut has for a value that
// is to be kept, and in one (Plain) that is not. Cmd is cleared, so nothing is made from it again.
func keptUnit(retain string) map[string]string {
	return map[string]string{
		"system.yaml": "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n",
		"units/lift/nautilus.yaml": "name: lift\n" + retain + `tasks:
  - program: main.st
    scan: 100ms
driver: { type: memory }
tag-files: [tags/more.yaml]
tags:
  - { name: Cmd, role: setpoint, type: INT, init: 0 }
  - { name: Level, role: setpoint, type: INT, init: 1 }
  - { name: InTags, role: state, type: INT, init: 1, retain: true }
  - { name: InStruct, role: state, type: T_Stats, retain: true }
  - { name: Plain, role: state, type: INT, init: 1 }
  - { name: LocalSeen, role: state, type: INT, init: 0 }
`,
		"units/lift/tags/more.yaml": "- { name: InTagFile, role: state, type: INT, init: 1, retain: true }\n",
		"units/lift/lib/types.st":   "TYPE T_Stats :\nSTRUCT\n  Mode : INT;\nEND_STRUCT;\nEND_TYPE\n",
		"units/lift/lib/gvl.st":     "VAR_GLOBAL RETAIN\n  InGlobal : INT;\nEND_VAR\n",
		"units/lift/main.st": `PROGRAM PMain
VAR_EXTERNAL Cmd : INT; InTags : INT; InTagFile : INT; InStruct : T_Stats; InGlobal : INT; Plain : INT; LocalSeen : INT; END_VAR
VAR RETAIN Local : INT := 1; END_VAR
IF Cmd <> 0 THEN
  InTags := Cmd; InTagFile := Cmd; InStruct.Mode := Cmd; InGlobal := Cmd; Plain := Cmd; Local := Cmd;
  Cmd := 0;
END_IF;
LocalSeen := Local;
END_PROGRAM
`,
	}
}

func TestWhatARealNautKeepsOverAStopAndAPowerCut(t *testing.T) {
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		skipUnlessLocal(t, "CUTTLE_TEST_NAUT is not set")
	}
	forms := []string{"Level", "InTags", "InTagFile", "InStruct", "InGlobal", "LocalSeen"}
	for _, c := range []struct {
		name, retain string
		kept         bool
	}{
		{"no section", "", false},
		{"an empty key", "retain:\n", false},
		{"the lines of the check", system.RetainLines + "\n", true},
		{"a file of its own", "retain: { file: other.json }\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
			seedRepo(t, e.repo, keptUnit(c.retain))
			e.naut = naut
			t.Cleanup(func() {
				for _, pid := range controllers(t, e.state) {
					syscall.Kill(pid, syscall.SIGKILL)
				}
			})
			one := func() string {
				t.Helper()
				pids := controllers(t, e.state)
				if len(pids) != 1 {
					t.Fatalf("controllers %v, want one", pids)
				}
				return "http://" + nautAddr(t, pids[0])
			}
			read := func() map[string]float64 {
				t.Helper()
				resp, err := http.Get(one() + "/api/state")
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				var s struct{ Tags map[string]any }
				if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
					t.Fatal(err)
				}
				out := map[string]float64{}
				for k, v := range s.Tags {
					if m, ok := v.(map[string]any); ok {
						v = m["Mode"]
					}
					out[k], _ = v.(float64)
				}
				return out
			}
			enter := func(v string) {
				t.Helper()
				for _, name := range []string{"Cmd", "Level"} {
					resp, err := http.Post(one()+"/api/tags", "application/json", strings.NewReader(`{"name":"`+name+`","value":`+v+`}`))
					if err != nil {
						t.Fatal(err)
					}
					resp.Body.Close()
					if resp.StatusCode/100 != 2 {
						t.Fatalf("writing %s: %s", name, resp.Status)
					}
				}
				waitFor(t, "the program to take it over", 10*time.Second, func() bool { return read()["LocalSeen"] != 1 })
				time.Sleep(3 * time.Second) // naut saves every 2 s
			}
			after := func(what string, v float64) {
				t.Helper()
				got := read()
				t.Logf("%s: %v", what, got)
				want := 1.0
				if c.kept {
					want = v
				}
				for _, f := range forms {
					first := want
					if (f == "InStruct" || f == "InGlobal") && !c.kept {
						first = 0 // they have no init
					}
					if got[f] != first {
						t.Errorf("after %s, %s is %v, want %v", what, f, got[f], first)
					}
				}
				if got["Plain"] != 1 {
					t.Errorf("after %s, Plain is %v: this test shows nothing", what, got["Plain"])
				}
			}

			srv := e.serve(nil)
			enter("2")
			srv.cmd.Process.Signal(syscall.SIGTERM)
			<-srv.done
			if left := controllers(t, e.state); len(left) != 0 {
				t.Fatalf("controllers %v after the stop", left)
			}
			srv = e.serve(nil)
			after("a stop", 2)

			enter("3")
			srv.cmd.Process.Kill() // first, or it would start the controller again
			<-srv.done
			for _, pid := range controllers(t, e.state) {
				syscall.Kill(pid, syscall.SIGKILL)
			}
			waitFor(t, "the controller to be gone", 10*time.Second, func() bool { return len(controllers(t, e.state)) == 0 })
			e.serve(nil)
			after("a power cut", 3)
		})
	}
}

// With an empty retain:, naut starts with the values of a retain.json that is in the repo. That
// is why no change can bring one (gitws), and why the red flag stays when the repo has one.
func TestARealNautStartsWithTheValuesInTheRepo(t *testing.T) {
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		skipUnlessLocal(t, "CUTTLE_TEST_NAUT is not set")
	}
	for file, want := range map[string]float64{"retain.json": 42, "Retain.json": 1} { // this disk tells the two apart
		t.Run(file, func(t *testing.T) {
			e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
			files := keptUnit(system.RetainLines + "\n")
			files["units/lift/"+file] = `{"tags":{"Level":42}}`
			seedRepo(t, e.repo, files)
			e.naut = naut
			t.Cleanup(func() {
				for _, pid := range controllers(t, e.state) {
					syscall.Kill(pid, syscall.SIGKILL)
				}
			})
			e.serve(nil)
			pids := controllers(t, e.state)
			if len(pids) != 1 {
				t.Fatalf("controllers %v, want one", pids)
			}
			resp, err := http.Get("http://" + nautAddr(t, pids[0]) + "/api/state")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var s struct{ Tags map[string]any }
			if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
				t.Fatal(err)
			}
			if s.Tags["Level"] != want {
				t.Errorf("Level is %v, want %v", s.Tags["Level"], want)
			}
		})
	}
}
