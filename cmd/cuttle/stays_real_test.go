package main

// New initial values that a unit doesn't use, because it has saved ones: through a whole cuttle
// serve with the real naut, there and back.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

const staysManifest = "name: lift\nserver:\n  addr: \"localhost:8080\"\nretain:\n  file: retain.json\n" +
	"tasks:\n  - program: main.st\n    scan: 100ms\ntags:\n" +
	"  - { name: Setpoint, role: setpoint, type: REAL, init: 50.0 }\n" +
	"  - { name: Still, role: setpoint, type: REAL, init: 70.0 }\n" +
	"  - { name: Same, role: setpoint, type: REAL, init: 33.0 }\n" +
	"  - { name: Whole, role: setpoint, type: DINT, init: 4 }\n" +
	"  - { name: NoType, role: setpoint, init: 21.0 }\n" +
	"  - { name: Flag, role: setpoint, type: BOOL, init: false }\n" +
	"  - { name: Prog, role: setpoint, type: REAL, init: 5.0 }\n" +
	"  - { name: Rng, role: setpoint, type: REAL, init: 10.0, min: 0, max: 100 }\n" +
	"  - { name: Dur, role: setpoint, type: TIME, init: T#5s }\n" +
	"  - { name: Txt, role: setpoint, type: STRING, init: \"one\" }\n" +
	"  - { name: Lim, role: setpoint, type: Limits, init: { Hi: 30.0, On: false } }\n" +
	"  - { name: Kick, role: setpoint, type: BOOL, init: false }\n" +
	"  - { name: Out, role: state, type: REAL, init: 0.0 }\n" +
	"wirings:\n  - type: Pump\n    members: {}\ninstances:\n  - { name: P101, type: Pump }\n  - { name: P102, type: Pump }\n"

const staysProgram = "TYPE Limits : STRUCT Hi : REAL; On : BOOL; END_STRUCT END_TYPE\n" +
	"TYPE Pump : STRUCT Running : BOOL; SpeedSP : REAL := 50.0; Delay : TIME := T#5s; Note : STRING := 'one'; END_STRUCT END_TYPE\n" +
	"PROGRAM PSt\nVAR RETAIN Kept : DINT := 3; END_VAR\n" +
	"IF Kick THEN Prog := 6.0; END_IF\nOut := Still;\nEND_PROGRAM\n"

const agentMovesInits = "#!/bin/sh\ncd units/lift || exit 1\n" +
	"sed -i 's/init: 50.0/init: 55.0/; s/init: 70.0/init: 75.0/; s/init: 4 /init: 9 /; s/init: 21.0/init: 22.0/; s/name: Flag, role: setpoint, type: BOOL, init: false/name: Flag, role: setpoint, type: BOOL, init: true/; s/init: 5.0/init: 8.0/; s/init: 10.0, min: 0, max: 100/init: 11.0, min: 0, max: 40/; s/T#5s/T#7s/; s/\"one\"/\"two\"/; s/Hi: 30.0/Hi: 35.0/' nautilus.yaml\n" +
	"sed -i 's/REAL := 50.0/REAL := 58.0/; s/DINT := 3/DINT := 4/; s/T#5s/T#7s/; s/STRING := .one./STRING := \\x27two\\x27/' main.st\necho '@cost 0.01'\n"

// staysIn are the lines as "kind: names".
func staysIn(ls []contract.UndoneLine) string {
	var out []string
	for _, l := range ls {
		out = append(out, l.Kind+": "+strings.Join(l.Names, " "))
	}
	return strings.Join(out, "; ")
}

// The first load gives naut's own word on the new initial values: a naut that keeps the old bases
// there would make the card silent, and this fail.
func TestNewInitialValuesThatHaveNoEffect(t *testing.T) {
	l := realLiftWithProgram(t, agentMovesInits, staysManifest, staysProgram)
	defer func() { l.down() }()
	for _, v := range []string{`{"name":"P101.SpeedSP","value":71.5}`, `{"name":"Rng","value":90}`, `{"name":"Kick","value":true}`} {
		l.write(v)
	}
	l.saved("61.5", "71.5", `"Rng": 90`, `"Prog": 6`)
	l.write(`{"name":"Kick","value":false}`)
	time.Sleep(4 * time.Second)
	const want = "stays-init: Flag NoType P102.SpeedSP Still Whole; stays: P101.SpeedSP Prog Rng Setpoint; stays-other: Dur Lim P101.Delay P101.Note P102.Delay P102.Note Txt"
	checked := func(id string) contract.SavedCheck {
		t.Helper()
		var d api.Detail
		waitFor(t, "the check of "+id, 3*time.Minute, func() bool {
			d = l.c.detail(id)
			return len(d.Saved) == 1 && d.Saved[0].Why != contract.SavedChecking
		})
		if c := d.Saved[0]; c.Why != "" || len(c.Lines) != 0 {
			t.Fatalf("%+v", c)
		}
		return d.Saved[0]
	}
	values := func(id string) map[string]api.LostValue {
		t.Helper()
		st, b := l.c.do("GET", "/_cuttle/api/requests/"+id+"/lost", "", nil)
		var res api.LostResponse
		if st != http.StatusOK || json.Unmarshal(b, &res) != nil {
			t.Fatalf("the values: %d %s", st, b)
		}
		out := map[string]api.LostValue{}
		for _, v := range res.Units["lift"].Values {
			out[v.Name] = v
		}
		return out
	}
	right := func(when string, vs map[string]api.LostValue) {
		t.Helper()
		for n, w := range map[string][2]string{"Still": {"70", "75"}, "Setpoint": {"61.5", "55"}, "P101.SpeedSP": {"71.5", "58"}, "Prog": {"6", "8"}, "Dur": {}, "P101.Delay": {}, "P102.Note": {}} {
			if v, ok := vs[n]; !ok || v.Was != w[0] || v.Started != w[1] {
				t.Errorf("%s: %s is %+v, want %v", when, n, v, w)
			}
		}
	}

	var change string
	l.c, change = l.fileRequestText("make the lift faster")
	l.until(change, store.Review)
	if got := staysIn(checked(change).Stays); got != want {
		t.Errorf("before the approval: %s", got)
	}
	right("before the approval", values(change))
	l.approve(change)
	d := l.until(change, store.Applied)
	if u := d.Apply.Units[0]; u.Lost != nil || u.Stays == nil || staysIn(u.Stays.Lines) != want {
		t.Errorf("the result: lost %+v, stays %+v", u.Lost, u.Stays)
	}
	if len(d.Stays) != 1 || staysIn(d.Stays[0].Lines) != want {
		t.Errorf("kept from before the approval: %+v", d.Stays)
	}
	right("the result", values(change))
	for _, p := range []string{"requests", "twin", "gate", "export", filepath.Join("retain", "lift.inits")} {
		filepath.WalkDir(filepath.Join(l.state, p), func(p string, e os.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				if b, _ := os.ReadFile(p); strings.Contains(string(b), "61.5") || strings.Contains(string(b), "71.5") {
					t.Errorf("a value is in %s", p)
				}
			}
			return nil
		})
	}
	if ents, err := os.ReadDir(filepath.Join(l.state, "retain", "lift.inits")); err != nil || len(ents) != 2 {
		t.Errorf("the initial values that are kept: %v %v", ents, err)
	}

	l.login()
	st, b := l.c.do("POST", "/_cuttle/api/requests/"+change+"/revert", "application/json", nil)
	var made api.CreateResponse
	if st != http.StatusCreated || json.Unmarshal(b, &made) != nil {
		t.Fatalf("revert: %d %s", st, b)
	}
	l.until(made.ID, store.Review)
	if got := checked(made.ID).Stays; got != nil {
		t.Errorf("the revert's card: %s", staysIn(got))
	}
	l.approve(made.ID)
	d = l.until(made.ID, store.Applied)
	if u := d.Apply.Units[0]; u.Lost != nil || u.Stays != nil {
		t.Errorf("the revert's result: lost %+v, stays %+v", u.Lost, u.Stays)
	}
}
