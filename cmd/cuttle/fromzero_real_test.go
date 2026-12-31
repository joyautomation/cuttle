package main

// The seven requests that make a small water plant out of nothing, and back to nothing. Through a whole
// cuttle serve with the real naut; a script stands in for the agent.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// pagePart is a file that a file of naut's page loads.
var pagePart = regexp.MustCompile(`["'/]([A-Za-z0-9_-]+\.js)["']`)

// Each request builds on what the one before it left, passes the checks at the first try, and runs. Each
// revert, the newest first, gives back the very files of before, and the last one a plant with no unit.
//
// The drawing is the last: naut builds the pages anew at each check of a unit that has a screen, which
// takes half a minute on a machine of CI.
func TestSevenRequestsFromNothing(t *testing.T) {
	const pump1, pump2 = "P1_Run", "P2_Run"
	naut := realNaut(t)
	script, err := os.ReadFile("testdata/fromzero/agent.sh") // its text: the agent's sandbox doesn't have the file
	if err != nil {
		t.Fatal(err)
	}
	e := newE2E(t)
	e.repo = filepath.Join(e.tmp, "plant.git") // not the harness's own, which has a unit
	if rc := runInit([]string{"--repo", e.repo}); rc != 0 {
		t.Fatalf("init exited %d", rc)
	}
	e.naut = naut
	noneLeft(t, e.state)
	l := &realLift{e2e: e, t: t, env: []string{"CUTTLE_INSTANCE=dev-1"}, agent: string(script)}
	l.up()
	defer func() { l.down() }()

	// files is what main holds, and records are the requests' own records, which a revert leaves.
	files := func() (rest, records []string) {
		for _, f := range strings.Split(strings.TrimSpace(gitOut(t, l.repo, "ls-tree", "-r", "main")), "\n") {
			if _, name, _ := strings.Cut(f, "\t"); strings.HasPrefix(name, ".cuttle/requests/") {
				records = append(records, name)
			} else {
				rest = append(rest, f)
			}
		}
		return rest, records
	}
	is := func(tag, want string) {
		t.Helper()
		waitFor(t, tag+" "+want, 30*time.Second, func() bool { return l.tag("tags", tag) == want })
	}
	set := func(tag, v string) { t.Helper(); l.write(fmt.Sprintf(`{"name":%q,"value":%s}`, tag, v)) }

	get := func(path string) []byte {
		t.Helper()
		resp, err := http.Get("http://" + nautAddr(t, l.one()) + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d %v", path, resp.StatusCode, err)
		}
		return b
	}
	// alarm waits until naut's alarm is there, or is no longer.
	alarm := func(id string, want bool) {
		t.Helper()
		waitFor(t, fmt.Sprintf("alarm %s %v", id, want), 30*time.Second, func() bool {
			var v struct {
				Alarms []struct {
					ID   string
					Cond bool
				}
			}
			if err := json.Unmarshal(get("/api/alarms"), &v); err != nil {
				t.Fatal(err)
			}
			for _, a := range v.Alarms {
				if a.ID == id {
					return a.Cond == want
				}
			}
			return !want
		})
	}
	// page is the program of the unit's page: app.js and all that it loads. The drawing is in it.
	page := func() string {
		t.Helper()
		var all strings.Builder
		todo := []string{"app.js"}
		for i := 0; i < len(todo); i++ {
			js := string(get("/" + todo[i]))
			all.WriteString(js + "\n")
			for _, m := range pagePart.FindAllStringSubmatch(js, -1) {
				if f := "_app/" + m[1]; !slices.Contains(todo, f) {
					todo = append(todo, f)
				}
			}
		}
		return all.String()
	}

	steps := []struct {
		text string
		adds string // a tag that it brings
		runs func() // what the plant does now that it didn't before
	}{
		{"I have a drinking water tank, 5 m high. The town draws from it. Show me the level.", "Level", func() {
			set("Draw", "0")
			set("SimLevel", "2.5")
			is("Level", "2.5")
		}},
		{"Two pumps fill it, 40 litres a second each. Let me start and stop them.", "P1_Hand", func() {
			is(pump2, "false")
			set("P2_Hand", "true")
			is(pump2, "true")
			set("P2_Hand", "false")
			is(pump2, "false")
		}},
		{"Keep it between 3 and 4 metres with one pump, and take turns.", "Auto", func() {
			set("SimLevel", "2")
			is(pump1, "true")
			set("SimLevel", "4.5")
			is(pump1, "false")
			set("SimLevel", "2")
			is(pump2, "true")
			is(pump1, "false")
		}},
		{"If a pump doesn't start, use the other.", "P1_Failed", func() {
			set("SimP1_Stuck", "true")
			set("SimP2_Stuck", "true")
			set("SimLevel", "2")
			is("P1_Failed", "true")
			is("P2_Failed", "true")
			set("SimP1_Stuck", "false")
			set("SimP2_Stuck", "false")
			set("Reset", "true")
			is("P1_Failed", "false")
			is("P2_Failed", "false")
			set("Reset", "false")
		}},
		{"Warn me when it is too low or too high.", "TooLow", func() {
			set("SimLevel", "1")
			is("TooLow", "true")
			alarm("TANK_LOW", true)
			alarm("TANK_HIGH", false)
			set("SimLevel", "4.7")
			is("TooHigh", "true")
			alarm("TANK_HIGH", true)
			alarm("TANK_LOW", false)
		}},
		{"It must never overflow, and don't trust a dead level sensor.", "LevelBad", func() {
			set("Auto", "false")
			set("P1_Hand", "true")
			set("SimLevel", "3")
			is(pump1, "true")
			set("SimLevelDead", "true")
			is(pump1, "false")
			alarm("LEVEL_BAD", true)
			set("SimLevelDead", "false")
			is(pump1, "true")
			alarm("LEVEL_BAD", false)
			// Nobody draws, and both pumps are left on by hand: in five seconds they fill the last bit.
			set("P2_Hand", "true")
			is(pump2, "true")
			set("SimLevel", "4.78125")
			is(pump1, "false")
			is(pump2, "false")
			if v := l.tag("tags", "Level"); !strings.HasPrefix(v, "4.8") {
				t.Errorf("the pumps stopped at %s m", v)
			}
			set("SimLevel", "4.75") // a little lower isn't enough, or they would start and stop all the time
			is("Level", "4.75")
			if v := l.tag("tags", pump1); v != "false" {
				t.Errorf("at 4.75 m again the pump runs: %s", v)
			}
			set("SimLevel", "4.5")
			is(pump1, "true")
			is(pump2, "true")
			set("P1_Hand", "false")
			set("P2_Hand", "false")
		}},
		{"Draw it.", "LevelPct", func() {
			set("SimLevel", "5")
			is("LevelPct", "100")
			js := page()
			for _, want := range []string{`id:"TK1",component:"Tank"`, `levelPct:"LevelPct"`} {
				if !strings.Contains(js, want) {
					t.Errorf("the unit's page, %d bytes, doesn't have %s", len(js), want)
				}
			}
		}},
	}

	// asked files a request and gives it once it is in review: with its first change, which passed.
	asked := func(n int, text string) (d api.Detail) {
		t.Helper()
		var id string
		l.c, id = l.fileRequestText(text)
		first := 1
		if n == 0 { // only the first one has something to ask
			d = l.until(id, store.Questions)
			q := d.Rounds[0].Questions
			if len(q) != 2 || d.Commit != "" {
				t.Fatalf("the first round only asks: %q, commit %q", q, d.Commit)
			}
			if st, b := l.c.do("POST", "/_cuttle/api/requests/"+id+"/answer", "application/json", strings.NewReader(
				fmt.Sprintf(`{"answers":[{"q":%q,"a":"20 m3"},{"q":%q,"a":"30 L/s"}]}`, q[0], q[1]))); st != http.StatusOK {
				t.Fatalf("answer: %d %s", st, b)
			}
			first = 2
		}
		d = l.until(id, store.Review)
		if len(d.Rounds) != first {
			t.Fatalf("%s: the checks sent it back: %+v", text, d.Rounds[first-1].Gate)
		}
		return d
	}
	passed := func(what string, d api.Detail) {
		t.Helper()
		gate := d.Rounds[len(d.Rounds)-1].Gate
		if len(gate) == 0 {
			t.Fatalf("%s: no check ran", what)
		}
		for _, g := range gate {
			if !g.OK {
				t.Errorf("%s: a check fails: %+v", what, g)
			}
		}
	}
	applied := func(what, id string) {
		t.Helper()
		l.approve(id)
		if d := l.until(id, store.Applied); d.Apply == nil || !d.Apply.OK || len(d.Apply.Units) != 1 || d.Apply.Units[0].Unit != "tank" || d.Apply.Units[0].RolledBack {
			t.Fatalf("%s: %+v", what, d.Apply)
		}
	}

	var ids []string
	var before [][]string
	for n, s := range steps {
		was, _ := files()
		before = append(before, was)
		d := asked(n, s.text)
		passed(s.text, d)
		if n > 0 && slices.ContainsFunc(d.Flags, func(f store.Flag) bool { return f.Kind == store.FlagSystem }) {
			t.Errorf("%s: it changes system.yaml", s.text)
		}
		applied(s.text, d.ID)
		ids = append(ids, d.ID)
		s.runs()
	}
	for n := len(steps) - 1; n >= 0; n-- {
		what := "revert of: " + steps[n].text
		if l.tag("tags", steps[n].adds) == "null" {
			t.Errorf("%s: the running unit has no %s before it", what, steps[n].adds)
		}
		id := l.revert(ids[n])
		passed(what, l.c.detail(id))
		applied(what, id)
		got, records := files()
		if !slices.Equal(got, before[n]) {
			t.Fatalf("%s: main has other files than before it:\n%s\nbefore:\n%s", what, strings.Join(got, "\n"), strings.Join(before[n], "\n"))
		}
		for i, id := range ids {
			if !slices.Contains(records, ".cuttle/requests/"+id+".md") {
				t.Errorf("%s: the record of %q is gone: %q", what, steps[i].text, records)
			}
		}
		if n > 0 { // the unit that runs is the one of before too
			is(steps[n].adds, "null")
		}
	}
	if ps := controllers(t, l.state); len(ps) != 0 {
		t.Errorf("the plant is empty, and these still run: %v", ps)
	}
	if us := gitOut(t, l.repo, "ls-tree", "-r", "--name-only", "main", "units/"); us != "" {
		t.Errorf("files of a unit: %s", us)
	}
}
