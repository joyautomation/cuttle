package main

// A change that really fails, through a whole cuttle serve with the real naut: its program
// faults at every scan. What the unit had saved is there afterwards, and after a restart.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/twin"
)

const (
	savedManifest = "name: lift\nserver:\n  addr: \"localhost:8080\"\nretain:\n  file: retain.json\n" +
		"tasks:\n  - program: main.st\n    scan: 100ms\ntags:\n  - { name: Setpoint, role: setpoint, type: REAL, init: 50.0 }\n  - { name: Out, role: output, type: REAL }\ndriver:\n  type: memory\n"
	// The change makes Setpoint a DINT, which 61.5 doesn't fit, and reads past an array's end.
	agentBreaks = "#!/bin/sh\ncd units/lift || exit 1\n" +
		"sed -i 's/type: REAL, init: 50.0/type: DINT, init: 50/' nautilus.yaml\n" +
		"printf 'PROGRAM PSt\\nVAR Few : ARRAY[0..3] OF REAL; Nth : INT := 99; END_VAR\\nOut := Few[Nth];\\nEND_PROGRAM\\n' > main.st\n" +
		"echo '@cost 0.01'\n"
	// It retypes the setpoint, and runs well.
	agentRetypes = "#!/bin/sh\ncd units/lift || exit 1\n" +
		"sed -i 's/type: REAL, init: 50.0/type: DINT, init: 50/; s/name: Out, role: output, type: REAL/name: Out, role: output, type: DINT/' nautilus.yaml\n" +
		"echo '@cost 0.01'\n"
)

// realLift is a cuttle serve with the real naut, whose lift an operator gave the setpoint 61.5.
type realLift struct {
	*e2e
	t   *testing.T
	srv *proc
	c   *client

	agent string
	env   []string // of serve, beside its own
}

func newRealLift(t *testing.T) *realLift { return realLiftWith(t, agentBreaks) }

func realLiftWith(t *testing.T, agent string) *realLift { return realLiftOn(t, agent, savedManifest) }

func realLiftOn(t *testing.T, agent, manifest string) *realLift {
	return realLiftWithProgram(t, agent, manifest, "PROGRAM PSt\nOut := Setpoint;\nEND_PROGRAM\n")
}

// more are other files of its folder: a name, its text, and so on.
func realLiftWithProgram(t *testing.T, agent, manifest, program string, more ...string) *realLift {
	l := realLiftToStart(t, agent, manifest, program, more...)
	l.begin()
	return l
}

// realLiftToStart is realLiftWithProgram before Cuttle runs.
func realLiftToStart(t *testing.T, agent, manifest, program string, more ...string) *realLift {
	naut := realNaut(t)
	const system = "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n"
	e := newE2ESystem(t, system)
	files := map[string]string{"system.yaml": system, "AGENTS.md": "# agents\n",
		"units/lift/nautilus.yaml": manifest, "units/lift/main.st": program}
	for i := 0; i+1 < len(more); i += 2 {
		files["units/lift/"+more[i]] = more[i+1]
	}
	seedRepo(t, e.repo, files)
	e.naut = naut
	noneLeft(t, e.state)
	return &realLift{e2e: e, t: t, agent: agent}
}

func (l *realLift) begin() {
	l.up()
	l.write(`{"name":"Setpoint","value":61.5}`)
}

// write is an operator who enters a value.
func (l *realLift) write(tag string) {
	l.t.Helper()
	if st := l.tryWrite(tag); st/100 != 2 {
		l.t.Fatalf("writing %s: %d", tag, st)
	}
}

// tryWrite is the same, and gives naut's answer.
func (l *realLift) tryWrite(tag string) int {
	l.t.Helper()
	resp, err := http.Post("http://"+nautAddr(l.t, l.one())+"/api/tags", "application/json", strings.NewReader(tag))
	if err != nil {
		l.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func (l *realLift) approve(id string) {
	l.t.Helper()
	d := l.c.detail(id)
	if st, b := l.c.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json",
		strings.NewReader(fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q}`, d.Round, d.Commit, d.Tree))); st != http.StatusOK {
		l.t.Fatalf("approve: %d %s", st, b)
	}
}

// up starts cuttle serve, also once more after it ended.
func (l *realLift) up() {
	l.session = nil
	l.srv = l.serve(append([]string{"CUTTLE_DEV_UNSAFE=1"}, l.env...), "--fake-agent", l.script("agent", l.agent))
}

// down ends it. Defer it: the harness's own cleanup kills serve, which leaves its controller.
func (l *realLift) down() { endServe(l.t, l.srv) }

func (l *realLift) one() int {
	l.t.Helper()
	ps := controllers(l.t, l.state)
	if len(ps) != 1 {
		l.t.Fatalf("controllers %v, want one", ps)
	}
	return ps[0]
}

func (l *realLift) until(id string, s store.State) (d api.Detail) {
	l.t.Helper()
	// The checks of a unit with a page of many setpoints take three minutes on a slow CI machine.
	waitFor(l.t, id+" "+string(s), 5*time.Minute, func() bool { d = l.c.detail(id); return d.State == s })
	return d
}

// approved files the change that breaks the lift, and approves it.
func (l *realLift) approved() (id string) {
	l.t.Helper()
	l.c, id = l.fileRequestText("make the lift faster")
	d := l.until(id, store.Review)
	for _, g := range d.Rounds[len(d.Rounds)-1].Gate {
		if !g.OK {
			l.t.Errorf("the checks fail: %+v", g)
		}
	}
	if st, b := l.c.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json",
		strings.NewReader(fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q}`, d.Round, d.Commit, d.Tree))); st != http.StatusOK {
		l.t.Fatalf("approve: %d %s", st, b)
	}
	return id
}

// Cuttle is told to stop while the new version runs well and has yet to save. The next start
// keeps that version, puts nothing back, and its result names what the version didn't take over.
func TestAStopBeforeTheFirstSaveKeepsTheVersionAndTheList(t *testing.T) {
	l := realLiftWith(t, agentRetypes)
	defer func() { l.down() }()
	saved := func() string {
		b, _ := os.ReadFile(filepath.Join("/proc", fmt.Sprint(l.one()), "cwd", "retain.json"))
		return string(b)
	}
	waitFor(t, "the saved setpoint", 30*time.Second, func() bool { return strings.Contains(saved(), "61.5") })
	id := l.approved()
	waitFor(t, "the new version, healthy", 90*time.Second, func() bool {
		ps := controllers(t, l.state)
		if len(ps) != 1 {
			return false
		}
		m, _ := os.ReadFile(filepath.Join("/proc", fmt.Sprint(ps[0]), "cwd", "nautilus.yaml"))
		return strings.Contains(string(m), "DINT")
	})
	time.Sleep(1200 * time.Millisecond) // healthy, and before the save 2 s after the start
	late := !strings.Contains(saved(), "61.5") || l.c.detail(id).State != store.Applying
	endServe(t, l.srv)
	if late { // a slow machine: what follows holds then too, but shows nothing of the wait
		t.Log("Cuttle ended after the first save")
	}
	l.up()
	l.c, _ = l.fileRequestText("another")
	d := l.until(id, store.Applied)
	if d.Apply == nil || !late && !d.Apply.AtStart || len(d.Apply.Units) != 1 {
		t.Fatalf("the result: %+v", d.Apply)
	}
	ua := d.Apply.Units[0]
	if ua.RolledBack || ua.Undone != nil || ua.Lost == nil || len(ua.Lost.Lines) != 1 ||
		ua.Lost.Lines[0].Kind != contract.LostType || strings.Join(ua.Lost.Lines[0].Names, " ") != "Setpoint" {
		t.Fatalf("%+v, lost %+v", ua, ua.Lost)
	}
	if v := setpoint(t, l.one()); v != 50 {
		t.Errorf("the setpoint is %v, want the new version's 50", v)
	}
}

// Cuttle is killed while the broken version runs, which has saved the retyped setpoint at its
// default by then. The next start tries that version once more, on its own file, and the lift
// goes back to the operator's value if that start follows soon.
func TestAKillInAFailedApplyKeepsTheSetpoint(t *testing.T) {
	for _, tc := range []struct {
		age  time.Duration
		want float64
	}{{0, 61.5}, {11 * time.Minute, 50}} {
		t.Run(tc.age.String(), func(t *testing.T) {
			l := newRealLift(t)
			defer l.down()
			waitFor(t, "the saved setpoint", 30*time.Second, func() bool {
				b, _ := os.ReadFile(filepath.Join("/proc", fmt.Sprint(l.one()), "cwd", "retain.json"))
				return strings.Contains(string(b), "61.5")
			})
			id := l.approved()
			var pid int
			waitFor(t, "the broken version's own save", 60*time.Second, func() bool {
				ps := controllers(t, l.state)
				if len(ps) != 1 {
					return false
				}
				pid = ps[0]
				dir := filepath.Join("/proc", fmt.Sprint(pid), "cwd")
				m, _ := os.ReadFile(filepath.Join(dir, "nautilus.yaml"))
				b, _ := os.ReadFile(filepath.Join(dir, "retain.json"))
				return strings.Contains(string(m), "DINT") && len(b) > 0 && !strings.Contains(string(b), "61.5")
			})
			l.srv.cmd.Process.Kill()
			<-l.srv.done
			if tc.age > 0 {
				cs, _ := filepath.Glob(filepath.Join(l.state, "retain", "lift.before", "*.start.json"))
				at := time.Now().Add(-tc.age)
				for _, c := range cs {
					if err := os.Chtimes(c, at, at); err != nil {
						t.Fatal(err)
					}
				}
			}
			l.up()
			l.c, _ = l.fileRequestText("another")
			d := l.until(id, store.ApplyFailed)
			if a := d.Apply; a == nil || !a.AtStart || !a.Units[0].RolledBack || a.Units[0].Undone == nil || a.Units[0].Undone.Back != (tc.age == 0) {
				t.Errorf("the result: %+v", d.Apply)
			}
			if v := setpoint(t, l.one()); v != tc.want {
				t.Errorf("the setpoint is %v, want %v", v, tc.want)
			}
		})
	}
}

func TestAChangeThatFailsLosesNoSavedValue(t *testing.T) {
	l := newRealLift(t)
	defer l.down()
	id := l.approved()
	d := l.until(id, store.ApplyFailed)
	c := l.c
	ua := d.Apply.Units[0]
	if !ua.RolledBack || !strings.Contains(ua.Error, "out of bounds") || ua.Undone == nil || !ua.Undone.Back {
		t.Fatalf("the change should fail by its own fault and be put back: %+v", ua)
	}
	if l := ua.Undone.Lines; len(l) != 1 || l[0].Kind != contract.UndoneRest || len(l[0].Names) != 1 || l[0].Names[0] != "Setpoint" {
		t.Errorf("undone: %+v", l)
	}
	if v := setpoint(t, l.one()); v != 61.5 {
		t.Fatalf("after the roll-back the setpoint is %v, want 61.5", v)
	}

	// No value in what other programs read, in the log, or on main.
	clean := func(what string, b []byte) {
		t.Helper()
		if strings.Contains(string(b), "61.5") {
			t.Errorf("%s gives the value away", what)
		}
	}
	_, b := c.do("GET", "/_cuttle/api/requests/"+id, "", nil)
	clean("the request", b)
	_, b = c.do("GET", "/_cuttle/api/requests/"+id+"/events", "", nil)
	clean("its activity", b)
	_, b = c.do("GET", "/_cuttle/api/instance", "", nil)
	clean("the instance", b)
	clean("main", []byte(gitOut(t, l.repo, "log", "-p", "main")))
	clean("the log", []byte(l.srv.out.String()))

	// Main keeps the change, and the next start doesn't try it again.
	endServe(t, l.srv)
	l.up()
	if v := setpoint(t, l.one()); v != 61.5 {
		t.Fatalf("after a restart of Cuttle the setpoint is %v, want 61.5", v)
	}
	c, _ = l.fileRequestText("make the lift faster")
	var st api.InstanceStatus
	if code, b := c.do("GET", "/_cuttle/api/instance", "", nil); code != http.StatusOK || json.Unmarshal(b, &st) != nil {
		t.Fatalf("instance: %d %s", code, b)
	}
	if len(st.StartFailed) != 1 || st.StartFailed[0].Request != id || !st.StartFailed[0].NotTried || st.Units[0].LastApply == nil || !st.Units[0].LastApply.NotTried || st.Units[0].LastApply.Undone != nil {
		t.Errorf("the start says %+v, %+v", st.StartFailed, st.Units)
	}
	if fi, err := os.Stat(filepath.Join(l.state, "retain", "lift.before")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("the copies' folder: %v %v", fi, err)
	}
}

// The card says before the approval what the change would lose, with the unit's own values. They
// are nowhere else, and the unit goes on as it was. After a kill of Cuttle in the middle of it,
// nothing of it is left, and the answer is made again.
func TestTheCardSaysBeforeApproveWhatWouldBeLost(t *testing.T) {
	l := realLiftWith(t, agentRetypes)
	defer func() { l.down() }()
	waitFor(t, "the saved setpoint", 30*time.Second, func() bool {
		b, _ := os.ReadFile(filepath.Join(l.state, "retain", "lift.json"))
		return strings.Contains(string(b), "61.5")
	})
	dir := filepath.Join(l.state, twin.SavedDir)
	var id string
	l.c, id = l.fileRequestText("make the lift faster")
	// Killed while the values are in the check's folder.
	waitFor(t, "the check", 3*time.Minute, func() bool {
		m, _ := filepath.Glob(filepath.Join(dir, id, "lift", "state", "retain.json"))
		return len(m) == 1
	})
	l.srv.cmd.Process.Kill()
	<-l.srv.done
	if ents, _ := os.ReadDir(dir); len(ents) != 1 { // a slow machine
		t.Logf("the kill came after the check: %v", ents)
	}
	// Of a request that is gone, so no later check takes its place.
	gone := filepath.Join(dir, "r-gone", "lift", "state")
	if err := os.MkdirAll(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(gone, "retain.json"), []byte(`{"tags":{"Setpoint":61.5}}`), 0o600)
	l.up()
	pid := l.one() // the new Cuttle has ended the one that the killed one left
	l.c, _ = l.fileRequestText("another")
	var d api.Detail
	waitFor(t, "the answer", 3*time.Minute, func() bool {
		d = l.c.detail(id)
		return len(d.Saved) == 1 && d.Saved[0].Why != contract.SavedChecking
	})
	c := d.Saved[0]
	if c.Unit != "lift" || c.Why != "" || c.At.IsZero() || len(c.Lines) != 1 || c.Lines[0].Kind != contract.LostType || strings.Join(c.Lines[0].Names, " ") != "Setpoint" {
		t.Fatalf("%+v", c)
	}
	st, b := l.c.do("GET", "/_cuttle/api/requests/"+id+"/lost", "", nil)
	if st != http.StatusOK || !strings.Contains(string(b), `"was":"61.5"`) || !strings.Contains(string(b), `"started":"50"`) {
		t.Fatalf("the values: %d %s", st, b)
	}
	waitFor(t, "its folder to go", 10*time.Second, func() bool { ents, _ := os.ReadDir(dir); return len(ents) == 0 })
	if now := l.one(); now != pid {
		t.Errorf("the unit was started anew: %d, then %d", pid, now)
	}
	// Not agent/: an agent's context has the live tags, as it always had.
	for _, p := range []string{"requests", "twin", "gate", "export"} {
		filepath.WalkDir(filepath.Join(l.state, p), func(p string, e os.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				if b, _ := os.ReadFile(p); strings.Contains(string(b), "61.5") {
					t.Errorf("a value is in %s", p)
				}
			}
			return nil
		})
	}
	if strings.Contains(l.srv.out.String(), "61.5") {
		t.Error("a value is in the log of serve")
	}
}

// A change that failed was put back: main keeps it, and the unit doesn't run it. Approving
// another change, made before it, applies both. The card of that one doesn't say that all fits.
func TestTheCardOfAChangeMadeBeforeAFailedOne(t *testing.T) {
	agent := "#!/bin/sh\ncd units/lift || exit 1\n" +
		"brief=$(cat; cat \"$CUTTLE_CONTEXT/context.md\" 2>/dev/null)\n" +
		"case \"$brief\" in *'retype the setpoint'*) n=1 ;; *) n=0 ;; esac\n" +
		"if [ \"$n\" = 0 ]; then\n" + // z: another program, nothing about the setpoint
		"sed -i 's/program: main.st/program: other.st/' nautilus.yaml\n" +
		"printf 'PROGRAM PO\\nOut := Setpoint;\\nEND_PROGRAM\\n' > other.st\n" +
		"else\n" + // x: the setpoint becomes a DINT, and main.st faults
		"sed -i 's/type: REAL, init: 50.0/type: DINT, init: 50/; s/name: Out, role: output, type: REAL/name: Out, role: output, type: DINT/' nautilus.yaml\n" +
		"printf 'PROGRAM PSt\\nVAR Few : ARRAY[0..3] OF DINT; Nth : INT := 99; END_VAR\\nOut := Few[Nth];\\nEND_PROGRAM\\n' > main.st\n" +
		"fi\necho '@cost 0.01'\n"
	l := realLiftWith(t, agent)
	defer func() { l.down() }()
	waitFor(t, "the saved setpoint", 30*time.Second, func() bool {
		b, _ := os.ReadFile(filepath.Join(l.state, "retain", "lift.json"))
		return strings.Contains(string(b), "61.5")
	})
	says := func(id string) string {
		d := l.c.detail(id)
		if d.State != store.Review || len(d.Saved) != 1 {
			return fmt.Sprintf("%s %+v", d.State, d.Saved)
		}
		s := d.Saved[0].Unit + ":" + d.Saved[0].Why
		for _, x := range d.Saved[0].Lines {
			s += " " + x.Kind + " " + strings.Join(x.Names, " ")
		}
		return s
	}
	wants := func(id, what string) {
		t.Helper()
		for end := time.Now().Add(time.Minute); says(id) != what; time.Sleep(200 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("the card says %q, want %q", says(id), what)
			}
		}
	}
	var z, x string
	l.c, z = l.fileRequestText("another program")
	wants(z, "lift:") // all fits
	_, x = l.fileRequestText("retype the setpoint")
	wants(x, "lift: "+contract.LostType+" Setpoint")
	l.approve(x)
	d := l.until(x, store.ApplyFailed)
	if !d.Apply.Units[0].RolledBack || setpoint(t, l.one()) != 61.5 {
		t.Fatalf("%+v", d.Apply.Units)
	}
	if s := says(z); s == "lift:" {
		t.Fatal("right after it, the card still says that all fits")
	}
	wants(z, "lift:"+contract.SavedMoved)
	// It would have been wrong to say so.
	l.approve(z)
	d = l.until(z, store.Applied)
	if u := d.Apply.Units[0]; u.Lost == nil || len(u.Lost.Lines) != 1 || u.Lost.Lines[0].Kind != contract.LostType {
		t.Fatalf("nothing was lost, so this test shows nothing: %+v", u)
	}

	// The revert of x says what x lost, though that was at z's apply. An agent's view has none.
	l.write(`{"name":"Setpoint","value":44}`)
	st, b := l.c.do("POST", "/_cuttle/api/requests/"+x+"/revert", "application/json", nil)
	var made api.CreateResponse
	if st != http.StatusCreated || json.Unmarshal(b, &made) != nil {
		t.Fatalf("revert: %d %s", st, b)
	}
	l.until(made.ID, store.Review)
	var res api.LostResponse
	waitFor(t, "the present value", 30*time.Second, func() bool {
		st, b = l.c.do("GET", "/_cuttle/api/requests/"+made.ID+"/lost", "", nil)
		res = api.LostResponse{}
		return st == http.StatusOK && json.Unmarshal(b, &res) == nil && len(res.Reverted["lift"].Values) == 1 && res.Reverted["lift"].Values[0].Now == "44"
	})
	got := res.Reverted["lift"]
	if v := got.Values[0]; v.Kind != contract.LostType || v.What != "tag" || v.Name != "Setpoint" || v.Was != "61.5" || got.Why != "" || got.At.IsZero() {
		t.Fatalf("%+v", got)
	}
	if _, b := l.c.do("GET", "/_cuttle/api/requests/"+made.ID, "", nil); strings.Contains(string(b), "61.5") {
		t.Error("the request itself has the value")
	}
}

// The same, and what made the change fail is gone since. The other request only adds a note, so
// it restarts nothing by itself. Its approval puts the retyped setpoint on the unit all the same,
// and its card has said that Cuttle couldn't check.
func TestTheCardOfANoteAfterAFailedChange(t *testing.T) {
	agent := "#!/bin/sh\ncd units/lift || exit 1\n" +
		"brief=$(cat; cat \"$CUTTLE_CONTEXT/context.md\" 2>/dev/null)\n" +
		"case \"$brief\" in *'retype the setpoint'*) n=1 ;; *) n=0 ;; esac\n" +
		"if [ \"$n\" = 0 ]; then\n" +
		"printf 'a note\\n' >> NOTES.md\n" +
		"else\n" + // the setpoint becomes a DINT, and main.st faults while Idx is 9
		"sed -i 's/type: REAL, init: 50.0/type: DINT, init: 50/; s/name: Out, role: output, type: REAL/name: Out, role: output, type: DINT/' nautilus.yaml\n" +
		"printf 'PROGRAM PSt\\nVAR Few : ARRAY[0..3] OF DINT; END_VAR\\nOut := Few[Idx];\\nEND_PROGRAM\\n' > main.st\n" +
		"fi\necho '@cost 0.01'\n"
	l := realLiftOn(t, agent, strings.Replace(savedManifest, "  - { name: Out,", "  - { name: Idx, role: setpoint, type: INT, init: 9 }\n  - { name: Out,", 1))
	defer func() { l.down() }()
	waitFor(t, "the saved setpoint", 30*time.Second, func() bool {
		b, _ := os.ReadFile(filepath.Join(l.state, "retain", "lift.json"))
		return strings.Contains(string(b), "61.5")
	})
	saved := func(id string) []contract.SavedCheck { return l.c.detail(id).Saved }
	var x, w string
	l.c, x = l.fileRequestText("retype the setpoint")
	waitFor(t, "what it would lose", 2*time.Minute, func() bool { s := saved(x); return len(s) == 1 && len(s[0].Lines) == 1 })
	l.approve(x)
	d := l.until(x, store.ApplyFailed)
	if !d.Apply.Units[0].RolledBack || setpoint(t, l.one()) != 61.5 {
		t.Fatalf("%+v", d.Apply.Units)
	}
	l.write(`{"name":"Idx","value":1}`)
	_, w = l.fileRequestText("a note")
	l.until(w, store.Review)
	waitFor(t, "the note's line", time.Minute, func() bool {
		s := saved(w)
		return len(s) == 1 && s[0].Unit == "lift" && s[0].Why == contract.SavedAlong
	})
	l.approve(w)
	d = l.until(w, store.Applied)
	if u := d.Apply.Units[0]; u.Lost == nil || len(u.Lost.Lines) != 1 || u.Lost.Lines[0].Kind != contract.LostType || setpoint(t, l.one()) != 50 {
		t.Fatalf("nothing was lost, so this test shows nothing: %+v", u)
	}
}

// A change that a unit couldn't run is tried again at a click. The copy of what the unit had saved
// is a new one each time, and what the version that runs at last didn't take over is in its result.
func TestTryAgainWithSavedValues(t *testing.T) {
	agent := "#!/bin/sh\ncd units/lift || exit 1\n" +
		"brief=$(cat; cat \"$CUTTLE_CONTEXT/context.md\" 2>/dev/null)\n" +
		"case \"$brief\" in *'retype the setpoint'*) n=1 ;; *) n=0 ;; esac\n" +
		"if [ \"$n\" = 0 ]; then\n" +
		"printf 'a note\\n' >> NOTES.md\n" +
		"else\n" + // the setpoint becomes a DINT, and main.st faults while Idx is 9
		"sed -i 's/type: REAL, init: 50.0/type: DINT, init: 50/; s/name: Out, role: output, type: REAL/name: Out, role: output, type: DINT/' nautilus.yaml\n" +
		"printf 'PROGRAM PSt\\nVAR Few : ARRAY[0..3] OF DINT; END_VAR\\nOut := Few[Idx];\\nEND_PROGRAM\\n' > main.st\n" +
		"fi\necho '@cost 0.01'\n"
	l := realLiftOn(t, agent, strings.Replace(savedManifest, "  - { name: Out,", "  - { name: Idx, role: setpoint, type: INT, init: 9 }\n  - { name: Out,", 1))
	defer func() { l.down() }()
	waitFor(t, "the saved setpoint", 30*time.Second, func() bool {
		b, _ := os.ReadFile(filepath.Join(l.state, "retain", "lift.json"))
		return strings.Contains(string(b), "61.5")
	})
	saved := func(id string) []contract.SavedCheck { return l.c.detail(id).Saved }
	var x string
	l.c, x = l.fileRequestText("retype the setpoint")
	waitFor(t, "what it would lose", 2*time.Minute, func() bool { s := saved(x); return len(s) == 1 && len(s[0].Lines) == 1 })
	l.approve(x)
	d := l.until(x, store.ApplyFailed)
	if !d.Apply.Units[0].RolledBack || setpoint(t, l.one()) != 61.5 {
		t.Fatalf("%+v", d.Apply.Units)
	}
	if d.ApplyAgain == nil {
		t.Fatalf("no offer: %+v", d.Can)
	}
	again := func() {
		t.Helper()
		o := l.c.detail(x).ApplyAgain
		if st, b := l.c.do("POST", "/_cuttle/api/requests/"+x+"/apply-again", "application/json", strings.NewReader(fmt.Sprintf(`{"result":%d}`, o.Result))); st != http.StatusOK {
			t.Fatalf("try again: %d %s", st, b)
		}
		waitFor(t, "the new result", time.Minute, func() bool { d = l.c.detail(x); return d.State != store.Applying })
	}
	// An operator enters another value, and it still fails: that value is kept.
	l.write(`{"name":"Setpoint","value":44.5}`)
	waitFor(t, "the new setpoint, saved", 30*time.Second, func() bool {
		b, _ := os.ReadFile(filepath.Join(l.state, "retain", "lift.json"))
		return strings.Contains(string(b), "44.5")
	})
	again()
	if d.State != store.ApplyFailed || !d.Apply.Units[0].RolledBack || d.Results != 2 || setpoint(t, l.one()) != 44.5 {
		t.Fatalf("%s, result %d: %+v", d.State, d.Results, d.Apply.Units)
	}
	l.write(`{"name":"Idx","value":1}`)
	again()
	if u := d.Apply.Units[0]; d.State != store.Applied || u.Lost == nil || len(u.Lost.Lines) != 1 || u.Lost.Lines[0].Kind != contract.LostType || setpoint(t, l.one()) != 50 {
		t.Errorf("%s: %+v", d.State, u)
	}
}
