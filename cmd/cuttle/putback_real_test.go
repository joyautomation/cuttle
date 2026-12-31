package main

// Old values that a person ticks on the card of a revert, through a whole cuttle serve with the
// real naut: what the unit has after the revert, and after one that fails.

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

const (
	putManifest = "name: lift\nserver:\n  addr: \"localhost:8080\"\nretain:\n  file: retain.json\n" +
		"tasks:\n  - program: main.st\n    scan: 100ms\ntags:\n" +
		"  - { name: Setpoint, role: setpoint, type: REAL, init: 50.0 }\n" +
		"  - { name: Lim, role: setpoint, type: Limits, init: { Hi: 30.0, On: false } }\n" +
		"  - { name: Old, role: setpoint, type: REAL, init: 5.0 }\n" +
		"  - { name: Other, role: setpoint, type: REAL, init: 9.0 }\n" +
		"  - { name: Kick, role: setpoint, type: BOOL, init: false }\n" +
		"  - { name: Trip, role: setpoint, type: REAL, init: 1.0 }\n" +
		"  - { name: Out, role: state, type: REAL, init: 0.0 }\n" +
		"wirings:\n  - type: Pump\n    members: {}\ninstances:\n  - { name: P101, type: Pump }\n"
	// Trip at 99 makes it read past an array's end.
	putProgram = "TYPE Limits : STRUCT Hi : REAL; On : BOOL; END_STRUCT END_TYPE\n" +
		"TYPE Pump : STRUCT Running : BOOL; SpeedSP : REAL := 50.0; END_STRUCT END_TYPE\n" +
		"PROGRAM PSt\nVAR RETAIN Kept : DINT; END_VAR\nVAR Few : ARRAY[0..3] OF REAL; END_VAR\n" +
		"IF Kick THEN Kept := 7; END_IF\nOut := Few[REAL_TO_INT(Trip)];\nEND_PROGRAM\n"
	retypeKept = "sed -i 's/Kept : DINT/Kept : BOOL/; s/Kept := 7/Kept := FALSE/; s/^Out := .*/Out := Trip;/' main.st\n"
	// It loses one of each kind that has a name of its own.
	agentLosesAll = "#!/bin/sh\ncd units/lift || exit 1\n" + retypeKept +
		"sed -i 's/On : BOOL/On : DINT/; s/SpeedSP : REAL := 50.0/SpeedSP : DINT := 50/' main.st\n" +
		"sed -i 's/type: REAL, init: 50.0/type: DINT, init: 50/; s/On: false/On: 0/; /name: Old,/d' nautilus.yaml\n" +
		"echo '@cost 0.01'\n"
	// Its first change loses Old, its second one the setpoint.
	agentLosesOneAtATime = "#!/bin/sh\ncd units/lift || exit 1\n" +
		"if grep -q 'name: Old,' nautilus.yaml; then sed -i '/name: Old,/d' nautilus.yaml\n" +
		"else sed -i 's/type: REAL, init: 50.0/type: DINT, init: 50/' nautilus.yaml; fi\necho '@cost 0.01'\n"
	// Its first change makes the setpoint a whole number, its second one takes it out.
	agentRetypesThenRemoves = "#!/bin/sh\ncd units/lift || exit 1\n" +
		"if grep -q 'name: Setpoint, role: setpoint, type: REAL' nautilus.yaml; then sed -i 's/type: REAL, init: 50.0/type: DINT, init: 50/' nautilus.yaml\n" +
		"else sed -i '/name: Setpoint,/d' nautilus.yaml; fi\necho '@cost 0.01'\n"
	// It takes Old out, puts it in again, and takes it out again.
	agentOutInOut = "#!/bin/sh\ncd units/lift || exit 1\n" +
		"if ! grep -q '# s1' nautilus.yaml; then sed -i '/name: Old,/d' nautilus.yaml; echo '# s1' >> nautilus.yaml\n" +
		"elif ! grep -q '# s2' nautilus.yaml; then sed -i 's/^  - { name: Other,/  - { name: Old, role: setpoint, type: REAL, init: 5.0 }\\n&/' nautilus.yaml; echo '# s2' >> nautilus.yaml\n" +
		"else sed -i '/name: Old,/d' nautilus.yaml; echo '# s3' >> nautilus.yaml; fi\necho '@cost 0.01'\n"
	agentLosesInItsProgram = "#!/bin/sh\ncd units/lift || exit 1\n" + retypeKept + "echo '@cost 0.01'\n"
	agentLosesSetpoint     = "#!/bin/sh\ncd units/lift || exit 1\n" +
		"sed -i 's/^Out := .*/Out := Trip;/' main.st\nsed -i 's/type: REAL, init: 50.0/type: DINT, init: 50/' nautilus.yaml\necho '@cost 0.01'\n"
)

// putLift is a lift whose operator has given values, and then change has lost some of them.
func putLift(t *testing.T, agent string) (l *realLift, change string) {
	l = realLiftWithProgram(t, agent, putManifest, putProgram)
	defer func() {
		if t.Failed() { // the caller doesn't get to its own
			l.down()
		}
	}()
	for _, v := range []string{`{"name":"Lim","value":{"Hi":83.5,"On":true}}`, `{"name":"Old","value":8.5}`, `{"name":"Other","value":9.25}`,
		`{"name":"P101.SpeedSP","value":71.5}`, `{"name":"Kick","value":true}`} {
		l.write(v)
	}
	l.saved("61.5", "83.5", "8.5", "9.25", "71.5", `"Kept": 7`)
	l.write(`{"name":"Kick","value":false}`)
	change = l.approved()
	if d := l.until(change, store.Applied); d.Apply.Units[0].Lost == nil {
		t.Fatalf("the change lost nothing: %+v", d.Apply)
	}
	return l, change
}

// saved waits until Cuttle's own file of the lift has them all.
func (l *realLift) saved(all ...string) {
	l.t.Helper()
	has := func() bool {
		b, _ := os.ReadFile(filepath.Join(l.state, "retain", "lift.json"))
		for _, s := range all {
			if !strings.Contains(string(b), s) && !strings.Contains(string(b), strings.ReplaceAll(s, ": ", ":")) {
				return false
			}
		}
		return true
	}
	waitFor(l.t, "the saved "+strings.Join(all, " "), 40*time.Second, has)
}

// older makes the copies of the lift's saved values that much older.
func (l *realLift) older(age time.Duration) {
	l.t.Helper()
	if age == 0 {
		return
	}
	cs, _ := filepath.Glob(filepath.Join(l.state, "retain", "lift.before", "*.start.json"))
	at := time.Now().Add(-age)
	for _, c := range cs {
		if err := os.Chtimes(c, at, at); err != nil {
			l.t.Fatal(err)
		}
	}
}

func (l *realLift) login() {
	l.t.Helper()
	if l.session == nil {
		jar, _ := cookiejar.New(nil)
		l.session = &client{t: l.t, origin: l.origin, hc: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
		if st, b := l.session.do(http.MethodPost, "/_cuttle/login", "application/json", strings.NewReader(`{"token":"`+l.frontToken+`"}`)); st != http.StatusNoContent {
			l.t.Fatalf("login: %d %s", st, b)
		}
	}
	l.c = l.session
}

// reverts files the revert of id, and gives it once its card says what can be put back.
func (l *realLift) reverts(id string) string {
	l.t.Helper()
	made := l.revert(id)
	waitFor(l.t, "the check of the saved values", 60*time.Second, func() bool {
		u := l.lost(made)
		return len(u.Values) > 0 && u.PutWhy != api.PutChecking
	})
	return made
}

// revert files the revert of id and waits for its card.
func (l *realLift) revert(id string) string {
	l.t.Helper()
	l.login()
	st, b := l.c.do("POST", "/_cuttle/api/requests/"+id+"/revert", "application/json", nil)
	var made api.CreateResponse
	if st != http.StatusCreated || json.Unmarshal(b, &made) != nil {
		l.t.Fatalf("revert: %d %s", st, b)
	}
	l.until(made.ID, store.Review)
	return made.ID
}

func (l *realLift) lost(id string) api.RevertedUnit {
	l.t.Helper()
	st, b := l.c.do("GET", "/_cuttle/api/requests/"+id+"/lost", "", nil)
	var r api.LostResponse
	if st != http.StatusOK || json.Unmarshal(b, &r) != nil {
		l.t.Fatalf("lost: %d %s", st, b)
	}
	return r.Reverted["lift"]
}

// ticks approves id with a tick for each of names, and gives the answer.
func (l *realLift) ticks(id string, u api.RevertedUnit, names ...string) (int, string) {
	l.t.Helper()
	var ts []string
	for _, v := range u.Values {
		if slices.Contains(names, v.Name) && v.Tick != "" {
			ts = append(ts, v.Tick)
		}
	}
	if len(ts) != len(names) {
		l.t.Fatalf("not all of %v can be ticked: %+v", names, u)
	}
	d := l.c.detail(id)
	b, _ := json.Marshal(api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree, PutBack: ts})
	st, out := l.c.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json", strings.NewReader(string(b)))
	return st, string(out)
}

// tag is a value of the lift that runs, as JSON; a member by its instance, a variable by its name.
func (l *realLift) tag(path ...string) string {
	l.t.Helper()
	resp, err := http.Get("http://" + nautAddr(l.t, l.one()) + "/api/state")
	if err != nil {
		l.t.Fatal(err)
	}
	defer resp.Body.Close()
	var v any
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		l.t.Fatal(err)
	}
	for _, p := range path {
		m, _ := v.(map[string]any)
		v = m[p]
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func (l *realLift) noChoiceLeft() {
	l.t.Helper()
	waitFor(l.t, "the choice to go", 20*time.Second, func() bool {
		m, _ := filepath.Glob(filepath.Join(l.state, "retain", "lift.before", "*.back"))
		return len(m) == 0
	})
}

func putKinds(u contract.UnitApply) map[string]string {
	out := map[string]string{}
	for _, l := range u.PutBack {
		out[l.Kind] = strings.Join(l.Names, " ")
	}
	return out
}

func TestTickedValuesComeBackWithTheRevert(t *testing.T) {
	t.Parallel()
	l, change := putLift(t, agentLosesAll)
	defer func() { l.down() }()
	id := l.reverts(change)
	u := l.lost(id)
	names := []string{}
	for _, v := range u.Values {
		names = append(names, v.Name)
	}
	slices.Sort(names)
	want := []string{"Lim", "Old", "P101.SpeedSP", "Setpoint", "main.Kept"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("the card has %v: %+v", names, u)
	}
	// The value changes while the card is open.
	l.write(`{"name":"Setpoint","value":44}`)
	l.saved(`"Setpoint": 44`)
	if st, b := l.ticks(id, u, want...); st != http.StatusConflict || !strings.Contains(b, "has changed since") || strings.Contains(b, "61.5") {
		t.Fatalf("approved over a changed value: %d %s", st, b)
	}
	if d := l.c.detail(id); d.State != store.Review || d.Decision != nil {
		t.Fatalf("after the refusal: %s %+v", d.State, d.Decision)
	}
	l.noChoiceLeft()
	if st, b := l.ticks(id, l.lost(id), want...); st != http.StatusOK {
		t.Fatalf("approve: %d %s", st, b)
	}
	d := l.until(id, store.Applied)
	if got := putKinds(d.Apply.Units[0]); d.Apply.Units[0].Lost != nil || !reflect.DeepEqual(got, map[string]string{contract.PutDone: strings.Join(want, " ")}) {
		t.Errorf("the result says %v, lost %+v", got, d.Apply.Units[0].Lost)
	}
	for _, c := range []struct{ want, got string }{
		{"61.5", l.tag("tags", "Setpoint")}, {`{"Hi":83.5,"On":true}`, l.tag("tags", "Lim")}, {"8.5", l.tag("tags", "Old")},
		{"71.5", l.tag("tags", "P101", "SpeedSP")}, {"7", l.tag("locals", "Kept")}, {"9.25", l.tag("tags", "Other")},
	} {
		if c.got != c.want {
			t.Errorf("the lift has %s, want %s", c.got, c.want)
		}
	}
	l.noChoiceLeft()
	l.saved("61.5", "71.5") // naut's own save has them too

	clean := func(what, s string) {
		t.Helper()
		for _, v := range []string{"61.5", "71.5", "83.5"} {
			if i := strings.Index(s, v); i >= 0 {
				t.Errorf("%s gives %s away: %q", what, v, s[max(0, i-20):min(len(s), i+len(v)+20)])
			}
		}
	}
	for _, p := range []string{"", "/events"} {
		_, b := l.c.do("GET", "/_cuttle/api/requests/"+id+p, "", nil)
		clean("the request"+p, string(b))
	}
	clean("main", gitOut(t, l.repo, "log", "-p", "main"))
	clean("the log", l.srv.out.String())
	for _, p := range []string{"requests", "twin", "gate", "export"} {
		filepath.WalkDir(filepath.Join(l.state, p), func(p string, e fs.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				b, _ := os.ReadFile(p)
				clean(p, string(b))
			}
			return nil
		})
	}
}

// Two changes go out in one revert, and what each of them lost can come back with it.
func TestTickedValuesOfTwoChangesRevertedTogether(t *testing.T) {
	t.Parallel()
	l, first := putLift(t, agentLosesOneAtATime)
	defer func() { l.down() }()
	second := l.approved()
	if d := l.until(second, store.Applied); d.Apply.Units[0].Lost == nil {
		t.Fatalf("the second change lost nothing: %+v", d.Apply)
	}
	l.login()
	u := l.c.detail(first).Undo
	if u == nil || len(u.Together) != 2 || u.Together[0].ID != second || u.Together[1].ID != first {
		t.Fatalf("the card offers %+v", u)
	}
	st, b := l.c.do("POST", "/_cuttle/api/requests/"+first+"/revert", "application/json", strings.NewReader(fmt.Sprintf(`{"together":[%q,%q]}`, second, first)))
	var made api.CreateResponse
	if st != http.StatusCreated || json.Unmarshal(b, &made) != nil {
		t.Fatalf("revert: %d %s", st, b)
	}
	id := made.ID
	l.until(id, store.Review)
	waitFor(t, "the check of the saved values", 60*time.Second, func() bool {
		u := l.lost(id)
		return len(u.Values) == 2 && u.PutWhy == "" && u.Values[0].Tick != "" && u.Values[1].Tick != ""
	})
	if st, b := l.ticks(id, l.lost(id), "Setpoint", "Old"); st != http.StatusOK {
		t.Fatalf("approve: %d %s", st, b)
	}
	d := l.until(id, store.Applied)
	if got := putKinds(d.Apply.Units[0]); !reflect.DeepEqual(got, map[string]string{contract.PutDone: "Old Setpoint"}) {
		t.Errorf("the result says %v", got)
	}
	if sp, old := l.tag("tags", "Setpoint"), l.tag("tags", "Old"); sp != "61.5" || old != "8.5" {
		t.Errorf("Setpoint is %s and Old %s, want 61.5 and 8.5", sp, old)
	}
	l.noChoiceLeft()
}

// Two changes lost the same name, each with a value of its own. The card of their revert has both,
// that of the older one first, and one of them can be put back.
func TestANameThatTwoChangesLost(t *testing.T) {
	for what, c := range map[string]struct {
		agent, name, entered string
		between              int // changes that lose nothing
		was                  []string
		put                  int
	}{
		"another type between": {agentRetypesThenRemoves, "Setpoint", "70", 0, []string{"61.5", "70"}, 0},
		"one type":             {agentOutInOut, "Old", "6.5", 1, []string{"8.5", "6.5"}, 1},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			l, first := putLift(t, c.agent)
			defer func() { l.down() }()
			for range c.between {
				l.until(l.approved(), store.Applied)
			}
			l.write(fmt.Sprintf(`{"name":%q,"value":%s}`, c.name, c.entered))
			l.saved(c.entered)
			if d := l.until(l.approved(), store.Applied); d.Apply.Units[0].Lost == nil {
				t.Fatalf("the last change lost nothing: %+v", d.Apply)
			}
			l.login()
			u := l.c.detail(first).Undo
			if u == nil || len(u.Together) != 2+c.between {
				t.Fatalf("the card offers %+v", u)
			}
			var ids []string
			for _, x := range u.Together {
				ids = append(ids, x.ID)
			}
			body, _ := json.Marshal(api.RevertBody{Together: ids})
			st, b := l.c.do("POST", "/_cuttle/api/requests/"+first+"/revert", "application/json", strings.NewReader(string(body)))
			var made api.CreateResponse
			if st != http.StatusCreated || json.Unmarshal(b, &made) != nil {
				t.Fatalf("revert: %d %s", st, b)
			}
			id := made.ID
			l.until(id, store.Review)
			var both api.RevertedUnit
			waitFor(t, "the check of the saved values", 60*time.Second, func() bool {
				both = l.lost(id)
				return len(both.Values) == 2 && both.PutWhy == "" && both.Values[0].Tick != "" && both.Values[1].Tick != ""
			})
			for i, v := range both.Values {
				if v.Name != c.name || v.Was != c.was[i] || v.Before == "" {
					t.Errorf("%d: %+v", i, v)
				}
			}
			if st, b := l.ticks(id, both, c.name, c.name); st != http.StatusConflict || !strings.Contains(b, "can start with only one") {
				t.Errorf("both ticked: %d %s", st, b)
			}
			if st, b := l.ticks(id, api.RevertedUnit{Values: both.Values[c.put : c.put+1]}, c.name); st != http.StatusOK {
				t.Fatalf("approve: %d %s", st, b)
			}
			l.until(id, store.Applied)
			if got := l.tag("tags", c.name); got != c.was[c.put] {
				t.Errorf("%s is %s, want %s", c.name, got, c.was[c.put])
			}
			l.noChoiceLeft()
		})
	}
}

// A revert of programs alone restarts the unit too, so what was ticked goes in. Cuttle is killed
// just after the approval, and its next start goes on with it.
func TestTickedValuesWithAKillAndAProgramsOnlyRevert(t *testing.T) {
	t.Parallel()
	l, change := putLift(t, agentLosesInItsProgram)
	defer func() { l.down() }()
	id := l.reverts(change)
	if st, b := l.ticks(id, l.lost(id), "main.Kept"); st != http.StatusOK {
		t.Fatalf("approve: %d %s", st, b)
	}
	l.srv.cmd.Process.Kill()
	<-l.srv.done
	l.up()
	l.login()
	d := l.until(id, store.Applied)
	if got := putKinds(d.Apply.Units[0]); !reflect.DeepEqual(got, map[string]string{contract.PutDone: "main.Kept"}) {
		t.Errorf("the result says %v", got)
	}
	if v := l.tag("locals", "Kept"); v != "7" {
		t.Errorf("Kept is %s, want 7", v)
	}
	l.noChoiceLeft()
}

// The revert's version faults, so the lift goes back to the change that was to be reverted, with
// what it had there: not with what was put back. Also when Cuttle is killed while it is tried, and
// is back soon.
func TestARevertThatFailsTakesTheTickedValuesWithIt(t *testing.T) {
	for _, tc := range []struct {
		killed bool
		age    time.Duration // from the kill to the next start
		early  bool          // killed as soon as the values are in the file, so mostly before the version runs
	}{
		{false, 0, false},
		{true, 0, false},
		// So late the lift goes on with what the failed version left, as after any change, but for
		// the old value, which only Cuttle put there.
		{true, 11 * time.Minute, false},
		{true, 11 * time.Minute, true},
	} {
		killed := tc.killed
		t.Run(fmt.Sprint(killed, tc.age, tc.early), func(t *testing.T) {
			t.Parallel()
			l, change := putLift(t, agentLosesSetpoint)
			defer func() { l.down() }()
			l.write(`{"name":"Setpoint","value":44}`)
			l.write(`{"name":"Trip","value":99}`)
			l.saved(`"Setpoint": 44`, `"Trip": 99`)
			id := l.reverts(change)
			if st, b := l.ticks(id, l.lost(id), "Setpoint"); st != http.StatusOK {
				t.Fatalf("approve: %d %s", st, b)
			}
			if tc.early {
				in := regexp.MustCompile(`"Setpoint":\s*61\.5`)
				for end := time.Now().Add(60 * time.Second); ; time.Sleep(time.Millisecond) {
					if b, _ := os.ReadFile(filepath.Join(l.state, "retain", "lift.json")); in.Match(b) {
						break
					}
					if time.Now().After(end) {
						t.Fatal("the old value never went in")
					}
				}
			} else if killed {
				waitFor(t, "the revert's version", 60*time.Second, func() bool {
					ps := controllers(t, l.state)
					if len(ps) != 1 {
						return false
					}
					m, _ := os.ReadFile(filepath.Join("/proc", fmt.Sprint(ps[0]), "cwd", "nautilus.yaml"))
					return strings.Contains(string(m), "init: 50.0")
				})
			}
			if killed {
				l.srv.cmd.Process.Kill()
				<-l.srv.done
				l.older(tc.age)
				l.up()
				l.login()
			}
			d := l.until(id, store.ApplyFailed)
			ua := d.Apply.Units[0]
			if got := putKinds(ua); !ua.RolledBack || !reflect.DeepEqual(got, map[string]string{contract.PutUndone: "Setpoint"}) {
				t.Errorf("the result says %v of %+v", got, ua)
			}
			if v := l.tag("tags", "Setpoint"); v != "44" {
				t.Errorf("the setpoint is %s, want 44", v)
			}
			l.noChoiceLeft()
		})
	}
}

// Cuttle is killed while a revert that failed is undone, and the next start tries it once more. The
// ticked value is in if that runs well, and the present one if it fails too, as the result says.
func TestTickedValuesAfterAKillInTheRollBack(t *testing.T) {
	for _, well := range []bool{true, false} {
		t.Run(fmt.Sprint(well), func(t *testing.T) {
			t.Parallel()
			l, change := putLift(t, agentLosesSetpoint)
			defer func() { l.down() }()
			l.write(`{"name":"Setpoint","value":44}`)
			l.write(`{"name":"Trip","value":99}`)
			l.saved(`"Setpoint": 44`, `"Trip": 99`)
			id := l.reverts(change)
			if st, b := l.ticks(id, l.lost(id), "Setpoint"); st != http.StatusOK {
				t.Fatalf("approve: %d %s", st, b)
			}
			runs := func(init string) func() bool {
				return func() bool {
					ps := controllers(t, l.state)
					if len(ps) != 1 {
						return false
					}
					m, _ := os.ReadFile(filepath.Join("/proc", fmt.Sprint(ps[0]), "cwd", "nautilus.yaml"))
					return strings.Contains(string(m), init)
				}
			}
			waitFor(t, "the revert's version", 60*time.Second, runs("type: REAL, init: 50.0"))
			waitFor(t, "the version before it", 60*time.Second, runs("type: DINT, init: 50 "))
			l.srv.cmd.Process.Kill()
			<-l.srv.done
			for _, p := range controllers(t, l.state) { // it would save its Trip once more
				syscall.Kill(p, syscall.SIGKILL)
			}
			waitFor(t, "the end of the controller", 10*time.Second, func() bool { return len(controllers(t, l.state)) == 0 })
			// What made the revert's version fault is gone, or not.
			trip, state, kind, want := `"Trip": 1`, store.Applied, contract.PutDone, "61.5"
			if !well {
				trip, state, kind, want = `"Trip": 99`, store.ApplyFailed, contract.PutUndone, "44"
			}
			files, _ := filepath.Glob(filepath.Join(l.state, "exports", "*", "units", "lift", "retain.json"))
			for _, p := range append(files, filepath.Join(l.state, "retain", "lift.json")) {
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, regexp.MustCompile(`"Trip":\s*99`).ReplaceAll(b, []byte(trip)), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			l.up()
			l.login()
			ua := l.until(id, state).Apply.Units[0]
			if got := putKinds(ua); ua.RolledBack == well || !reflect.DeepEqual(got, map[string]string{kind: "Setpoint"}) {
				t.Errorf("the result says %v of %+v", got, ua)
			}
			if v := l.tag("tags", "Setpoint"); v != want {
				t.Errorf("the setpoint is %s, want %s", v, want)
			}
			l.noChoiceLeft()
		})
	}
}

// realList has the change lose the setpoint, and then edits each value in its list.
func realList(t *testing.T, edit func(list, value map[string]any)) (l *realLift, change string) {
	l = realLiftWith(t, agentRetypes)
	defer func() {
		if t.Failed() {
			l.down()
		}
	}()
	l.saved("61.5")
	change = l.approved()
	l.until(change, store.Applied)
	l.down()
	lists, _ := filepath.Glob(filepath.Join(l.state, "retain", "lift.before", "*.lost"))
	if len(lists) == 0 {
		t.Fatal("no list")
	}
	for _, p := range lists {
		var m map[string]any
		b, _ := os.ReadFile(p)
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		vs, _ := m["values"].([]any)
		for _, v := range vs {
			edit(m, v.(map[string]any))
		}
		b, _ = json.Marshal(m)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l.up()
	return l, change
}

// A list that an older Cuttle made has the old value and a word on what it can't say, and no box.
func TestAListOfAnOlderCuttleOnTheCard(t *testing.T) {
	t.Parallel()
	l, change := realList(t, func(list, v map[string]any) {
		delete(list, "from")
		for _, k := range []string{"what", "place", "type"} {
			delete(v, k)
		}
	})
	defer func() { l.down() }()
	u := l.lost(l.reverts(change))
	if len(u.Values) != 1 || u.Values[0].Was != "61.5" || u.Values[0].NowWhy != "old-list" || u.Values[0].Tick != "" {
		t.Errorf("the card gets %+v", u)
	}
}

// naut itself says, in the sandbox, that the revert doesn't take an old value: no box.
func TestAnOldValueThatNautRefusesHasNoBox(t *testing.T) {
	t.Parallel()
	l, change := realList(t, func(_, v map[string]any) { v["was"] = "a text" })
	defer func() { l.down() }()
	u := l.lost(l.reverts(change))
	if len(u.Values) != 1 || !u.Values[0].Unfit || u.Values[0].Tick != "" || u.PutWhy != "" {
		t.Errorf("the card gets %+v", u)
	}
}

// The change retypes lift's setpoint and adds a unit that faults. Cuttle is killed after lift's
// list is written, while the new unit is still tried: the revert's card has the list all the same.
func TestTheRevertsCardAfterAKillInTheChangesApply(t *testing.T) {
	t.Parallel()
	l := realLiftWith(t, "#!/bin/sh\n"+
		"sed -i 's/type: REAL, init: 50.0/type: DINT, init: 50/; s/name: Out, role: output, type: REAL/name: Out, role: output, type: DINT/' units/lift/nautilus.yaml\n"+
		"mkdir -p units/tank && sed 's/name: lift/name: tank/' units/lift/nautilus.yaml > units/tank/nautilus.yaml\n"+
		"printf 'PROGRAM PSt\\nVAR Few : ARRAY[0..3] OF REAL; Nth : INT := 99; END_VAR\\nOut := REAL_TO_DINT(Few[Nth]);\\nEND_PROGRAM\\n' > units/tank/main.st\n"+
		"echo 'tests: [{ name: before the first scan, scans: 0 }]' > units/tank/tank_test.yaml\n"+ // its first scan faults
		"sed -i 's/assign: .*/assign: [{unit: lift, on: a}, {unit: tank, on: a}]/' system.yaml\n"+
		"echo '@cost 0.01'\n")
	defer func() { l.down() }()
	l.saved("61.5")
	id := l.approved()
	waitFor(t, "lift's list", 90*time.Second, func() bool {
		f, _ := filepath.Glob(filepath.Join(l.state, "retain", "lift.before", "*.lost"))
		return len(f) > 0
	})
	l.srv.cmd.Process.Kill()
	<-l.srv.done
	l.up()
	l.login()
	l.until(id, store.ApplyFailed)
	u := l.lost(l.reverts(id))
	if len(u.Values) != 1 || u.Values[0].Was != "61.5" || u.Values[0].Now != "50" || u.Values[0].Tick == "" {
		t.Errorf("the card gets %+v", u)
	}
}

const (
	rangeManifest = "name: lift\nserver:\n  addr: \"localhost:8080\"\nretain:\n  file: retain.json\n" +
		"tasks:\n  - program: main.st\n    scan: 100ms\ntags:\n" +
		"  - { name: Setpoint, role: setpoint, type: REAL, init: 50.0 }\n" +
		"  - { name: Over, role: setpoint, type: REAL, init: 10.0, min: 0, max: 100 }\n" +
		"  - { name: Edge, role: setpoint, type: REAL, init: 10.0, min: 0, max: 100 }\n" +
		"  - { name: Out, role: state, type: REAL, init: 0.0 }\n"
	// Its first change makes the ranges smaller, its second one takes the tags out.
	agentNarrowsThenRemoves = "#!/bin/sh\ncd units/lift || exit 1\n" +
		"if grep -q 'max: 100' nautilus.yaml; then sed -i 's/max: 100/max: 40/' nautilus.yaml\n" +
		"else sed -i '/name: Over,/d; /name: Edge,/d' nautilus.yaml; fi\necho '@cost 0.01'\n"
)

// An old value can be outside the range that the revert's version has: naut keeps a saved value when
// a change makes its range smaller, and would take it at the start without a word. It has no box. A
// revert that takes the smaller range out too has one for it.
func TestAnOldValueOutsideItsRange(t *testing.T) {
	for _, c := range []struct{ both, apart bool }{{false, false}, {true, false}, {false, true}} {
		both := c.both
		t.Run(fmt.Sprintf("both %v, in a tag file %v", c.both, c.apart), func(t *testing.T) {
			t.Parallel()
			agent, manifest, more := agentNarrowsThenRemoves, rangeManifest, []string(nil)
			if c.apart {
				own, tags := "", "- { name: Stay, role: setpoint, type: REAL, init: 1.0 }\n" // the file is never empty
				for line := range strings.Lines(manifest) {
					if strings.Contains(line, "max: 100") {
						tags += strings.TrimPrefix(line, "  ")
					} else {
						own += line
					}
				}
				agent, manifest, more = strings.ReplaceAll(agent, "nautilus.yaml", "tags.yaml"), own+"tag-files: [tags.yaml]\n", []string{"tags.yaml", tags}
			}
			l := realLiftWithProgram(t, agent, manifest, "PROGRAM PSt\nOut := Setpoint;\nEND_PROGRAM\n", more...)
			defer func() { l.down() }()
			l.write(`{"name":"Over","value":90.5}`)
			l.write(`{"name":"Edge","value":40}`)
			l.saved("61.5", "90.5", `"Edge": 40`)
			narrows := l.approved()
			l.until(narrows, store.Applied)
			if v := l.tag("tags", "Over"); v != "90.5" {
				t.Fatalf("after the range changed Over is %s, so this shows nothing", v)
			}
			removes := l.approved()
			if d := l.until(removes, store.Applied); d.Apply.Units[0].Lost == nil {
				t.Fatalf("the change lost nothing: %+v", d.Apply)
			}
			var id string
			if both {
				l.login()
				st, b := l.c.do("POST", "/_cuttle/api/requests/"+narrows+"/revert", "application/json", strings.NewReader(fmt.Sprintf(`{"together":[%q,%q]}`, removes, narrows)))
				var made api.CreateResponse
				if st != http.StatusCreated || json.Unmarshal(b, &made) != nil {
					t.Fatalf("revert: %d %s", st, b)
				}
				id = made.ID
				l.until(id, store.Review)
				waitFor(t, "the check of the saved values", 60*time.Second, func() bool {
					u := l.lost(id)
					return len(u.Values) == 2 && u.PutWhy != api.PutChecking
				})
			} else {
				id = l.reverts(removes)
			}
			u := l.lost(id)
			if len(u.Values) != 2 || u.PutWhy != "" {
				t.Fatalf("the card: %+v", u)
			}
			ticks, over := []string{"Edge"}, "10"
			if both {
				ticks, over = append(ticks, "Over"), "90.5"
			}
			for _, v := range u.Values {
				if boxed := v.Name == "Edge" || both; boxed != (v.Tick != "") || boxed != (v.Range == nil) || v.Unfit || !boxed && v.Range.String() != "0 to 40" {
					t.Errorf("the card has %+v, range %v", v, v.Range)
				}
			}
			if st, b := l.ticks(id, u, ticks...); st != http.StatusOK {
				t.Fatalf("approve: %d %s", st, b)
			}
			d := l.until(id, store.Applied)
			if got := putKinds(d.Apply.Units[0]); !reflect.DeepEqual(got, map[string]string{contract.PutDone: strings.Join(ticks, " ")}) {
				t.Errorf("the result says %v", got)
			}
			if e, o := l.tag("tags", "Edge"), l.tag("tags", "Over"); e != "40" || o != over {
				t.Errorf("Edge is %s and Over %s, want 40 and %s", e, o, over)
			}
			if st := l.tryWrite(`{"name":"Over","value":90.5}`); (st == http.StatusBadRequest) == both || both && st/100 != 2 {
				t.Errorf("entered at the unit 90.5 is answered %d", st)
			}
		})
	}
}
