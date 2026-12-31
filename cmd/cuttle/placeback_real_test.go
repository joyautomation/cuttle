package main

// A unit that loses its place to save values in, and gets it back by a later change, starts from its
// initial values: what Cuttle still has from then is out of date, and the card says so. One that was
// deleted and comes back as it was goes on with its values, and one that is made again with other files
// starts from its own.
// Through a whole cuttle serve, with the real naut and with main as Cuttle makes it.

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

const (
	placeManifest = "name: lift\nretain: {}\nserver:\n  addr: \"localhost:8080\"\ntasks:\n  - program: main.st\n    scan: 100ms\ntags:\n" +
		"  - { name: Setpoint, role: setpoint, type: REAL, init: 50.0 }\n  - { name: Cmd, role: setpoint, type: INT, init: 1 }\n" +
		"  - { name: Mode, role: state, type: INT, init: 1, retain: true }\ndriver:\n  type: memory\n"
	placeProgram = "PROGRAM PSt\nMode := Cmd;\nEND_PROGRAM\n"
	// The test that a new unit must have. It holds for a program that faults in its first scan too.
	newLiftTest = "echo 'tests: [{ name: before the first scan, scans: 0 }]' > units/lift/lift_test.yaml\n"
)

// retainFlags are the flags of the card that are about kept values.
func retainFlags(d api.Detail) (line, red string) {
	for _, f := range d.Flags {
		switch {
		case f.Kind == store.FlagKeepsValues:
			line = f.Detail
		case f.Kind == store.FlagProtected && strings.Contains(f.Detail, "retain"):
			red = f.Detail
		}
	}
	return line, red
}

func TestAUnitThatGetsItsPlaceBackHasTheRedFlag(t *testing.T) {
	const sayOld = "This unit kept values before. If Cuttle set those aside while the unit had no place for them, it starts from its initial values."
	marks := "sed -i '/^retain: {}$/d; s/, retain: true//' units/lift/nautilus.yaml\n"
	back := "sed -i 's/^name: lift$/name: lift\\nretain: {}/; s/\\(name: Mode, .*init: 1\\) }/\\1, retain: true }/' units/lift/nautilus.yaml\n"
	other := "sed -i 's/^retain: {}$/retain: {file: other.json}/; s/, retain: true//' units/lift/nautilus.yaml\n"
	gone := "rm -r units/lift\nsed -i 's/{unit: lift, on: a}//' system.yaml\n"
	remake := "mkdir -p units/lift\ncat > units/lift/nautilus.yaml <<'X'\n" + placeManifest + "X\n" +
		"cat > units/lift/main.st <<'X'\n" + placeProgram + "X\n" + newLiftTest + "sed -i 's/assign: \\[\\]/assign: [{unit: lift, on: a}]/' system.yaml\n"
	for _, c := range []struct{ name, away, again string }{
		{"the section", marks, back},
		{"the file", other, "sed -i 's/^retain: .*$/retain: {}/' units/lift/nautilus.yaml\n"},
		{"the unit", gone, remake},
		{"another unit", gone, strings.Replace(remake, "init: 50.0", "init: 55.0", 1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			another := c.name == "another unit"
			deleted := another || c.name == "the unit"
			agent := "#!/bin/sh\nif [ -f units/lift/nautilus.yaml ] && grep -q '^retain: {}' units/lift/nautilus.yaml; then\n" + c.away + "else\n" + c.again + "fi\necho '@cost 0.01'\n"
			l := realLiftToStart(t, agent, placeManifest, placeProgram)
			l.up()
			defer func() { l.down() }()
			tags := func() (sp, mode float64) {
				t.Helper()
				resp, err := http.Get("http://" + nautAddr(t, l.one()) + "/api/state")
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				var s struct{ Tags map[string]any }
				if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
					t.Fatal(err)
				}
				sp, _ = s.Tags["Setpoint"].(float64)
				mode, _ = s.Tags["Mode"].(float64)
				return sp, mode
			}
			enter := func(sp, cmd string, mode float64) {
				t.Helper()
				l.write(`{"name":"Setpoint","value":` + sp + `}`)
				l.write(`{"name":"Cmd","value":` + cmd + `}`)
				waitFor(t, "the program to take it over", 10*time.Second, func() bool { _, m := tags(); return m == mode })
			}
			enter("61.5", "7", 7)
			waitFor(t, "the saved values", 30*time.Second, func() bool {
				b, _ := os.ReadFile(filepath.Join(l.state, "retain", "lift.json"))
				return strings.Contains(string(b), "61.5") && strings.Contains(string(b), "7")
			})
			var id string
			l.c, id = l.fileRequestText("take it away")
			d := l.until(id, store.Review)
			if line, red := retainFlags(d); line != "" || !deleted && red == "" {
				t.Fatalf("taken away: line %q, flag %q", line, red)
			}
			l.approve(id)
			l.until(id, store.Applied)
			if !deleted {
				enter("70", "9", 9)
			}
			if c.away == marks { // a start of the same version again keeps nothing either
				l.srv.cmd.Process.Kill()
				<-l.srv.done
				l.up()
				enter("70", "9", 9)
			}
			l.c, id = l.fileRequestText("bring it back")
			d = l.until(id, store.Review)
			line, red := retainFlags(d)
			t.Logf("flags: %+v", d.Flags)
			if line != "" || !strings.Contains(red, sayOld) {
				t.Fatalf("back: line %q, flag %q", line, red)
			}
			if deleted {
				l.saysDown(id, another)
			} else {
				l.saysFresh(id)
			}
			l.approve(id)
			l.until(id, store.Applied)
			sp, mode := tags()
			want := map[string][2]float64{"the unit": {61.5, 7}, "another unit": {55, 1}}[c.name]
			if !deleted {
				want = [2]float64{50, 1}
			}
			if lost := l.c.detail(id).Apply.Units[0].Lost; another != (lost != nil && lost.Lines[len(lost.Lines)-1].Kind == contract.LostRemade) {
				t.Errorf("the result says %+v", lost)
			}
			if want != [2]float64{sp, mode} {
				t.Fatalf("after it: Setpoint %v, Mode %v, want %v", sp, mode, want)
			}
		})
	}
}

// saysDown waits until the card of id says of the unit, which is down, what it starts from, and from
// when what it has saved is.
func (l *realLift) saysDown(id string, remade bool) {
	l.t.Helper()
	why := map[bool]string{true: contract.SavedRemade, false: contract.SavedDown}[remade]
	waitFor(l.t, "the card to say "+why, 60*time.Second, func() bool {
		for _, s := range l.c.detail(id).Saved {
			if s.Unit == "lift" && s.Why == why && time.Since(s.Written) < time.Hour {
				return true
			}
		}
		return false
	})
}

// saysFresh waits until the card of id says that the unit starts from its initial values.
func (l *realLift) saysFresh(id string) {
	l.t.Helper()
	waitFor(l.t, "the card to say what the unit starts from", 60*time.Second, func() bool {
		for _, s := range l.c.detail(id).Saved {
			if s.Unit == "lift" && s.Fresh && s.Why == "" {
				return true
			}
		}
		return false
	})
}

// The revert of a change that took the place away brings nothing back by itself. What a person ticks
// goes into a file with nothing else in it, and naut takes each kind of value from that.
func TestARevertThatGivesThePlaceBackAsks(t *testing.T) {
	away := "#!/bin/sh\nsed -i '/^retain:$/d; /^  file: retain.json$/d' units/lift/nautilus.yaml\nsed -i 's/VAR RETAIN Kept/VAR Kept/' units/lift/main.st\necho '@cost 0.01'\n"
	for _, tick := range []bool{false, true} {
		t.Run(map[bool]string{false: "no tick", true: "ticks"}[tick], func(t *testing.T) {
			t.Parallel()
			l, change := putLift(t, away)
			defer func() { l.down() }()
			l.write(`{"name":"Setpoint","value":70}`)
			r := l.reverts(change)
			l.saysFresh(r)
			u := l.lost(r)
			if !u.Fresh || u.PutWhy != "" || u.At.IsZero() {
				t.Fatalf("the card: %+v", u)
			}
			var names []string
			want := map[string]string{"Setpoint": "50", "Old": "5", "Other": "9"}
			if tick {
				names = []string{"Setpoint", "Lim", "Old", "P101.SpeedSP", "main.Kept"}
				want = map[string]string{"Setpoint": "61.5", "Old": "8.5", "Other": "9"} // Other has no tick
			}
			if st, b := l.ticks(r, u, names...); st != http.StatusOK {
				t.Fatalf("approve: %d %s", st, b)
			}
			d := l.until(r, store.Applied)
			if x := d.Apply.Units[0]; x.Lost != nil || tick != (len(x.PutBack) == 1) {
				t.Fatalf("result: %+v", x)
			}
			for n, v := range want {
				if got := l.tag("tags", n); got != v {
					t.Errorf("%s is %s, want %s", n, got, v)
				}
			}
			if tick {
				l.saved("61.5", "83.5", "8.5", "71.5", `"Kept": 7`)
			}
		})
	}
}

// A unit that was only taken off its instance is the same one when it is back: it goes on with its
// values, and the card says from when they are.
func TestAUnitThatIsBackOnItsInstanceGoesOn(t *testing.T) {
	t.Parallel()
	agent := "#!/bin/sh\nif grep -q 'unit: lift' system.yaml; then\nsed -i 's/{unit: lift, on: a}//' system.yaml\n" +
		"else\nsed -i 's/assign: \\[\\]/assign: [{unit: lift, on: a}]/' system.yaml\nfi\necho '@cost 0.01'\n"
	l := realLiftToStart(t, agent, placeManifest, placeProgram)
	l.up()
	defer func() { l.down() }()
	l.write(`{"name":"Setpoint","value":61.5}`)
	waitFor(t, "the saved value", 30*time.Second, func() bool {
		b, _ := os.ReadFile(filepath.Join(l.state, "retain", "lift.json"))
		return strings.Contains(string(b), "61.5")
	})
	for _, text := range []string{"take it off", "put it back"} {
		var id string
		l.c, id = l.fileRequestText(text)
		l.until(id, store.Review)
		if text == "put it back" {
			l.saysDown(id, false)
		}
		l.approve(id)
		l.until(id, store.Applied)
	}
	if got := l.tag("tags", "Setpoint"); got != "61.5" {
		t.Errorf("Setpoint is %s", got)
	}
}

// A unit that is made again as another one, and is sick, leaves the values of the old one where they
// were: that one goes on with them once it is back.
func TestAUnitMadeAgainThatIsSickLosesNoValues(t *testing.T) {
	t.Parallel()
	const sick = "PROGRAM PSt\nVAR Few : ARRAY[0..3] OF REAL; Nth : INT := 99; END_VAR\nMode := REAL_TO_INT(Few[Nth]);\nEND_PROGRAM\n"
	comes := func(manifest, program string) string {
		return "mkdir -p units/lift\ncat > units/lift/nautilus.yaml <<'X'\n" + manifest + "X\ncat > units/lift/main.st <<'X'\n" + program +
			"X\n" + newLiftTest + "sed -i 's/assign: \\[\\]/assign: [{unit: lift, on: a}]/' system.yaml\n"
	}
	agent := "#!/bin/sh\nB=$(cat)\nif [ -d units/lift ]; then\nrm -r units/lift\nsed -i 's/{unit: lift, on: a}//' system.yaml\n" +
		"elif case \"$B\" in *\"the old one again\"*) ;; *) false ;; esac; then\n" + comes(placeManifest, placeProgram) +
		"else\n" + comes(strings.Replace(placeManifest, "init: 50.0", "init: 55.0", 1), sick) + "fi\necho '@cost 0.01'\n"
	l := realLiftToStart(t, agent, placeManifest, placeProgram)
	l.up()
	defer func() { l.down() }()
	saved := func() bool {
		b, _ := os.ReadFile(filepath.Join(l.state, "retain", "lift.json"))
		return strings.Contains(string(b), "61.5")
	}
	l.write(`{"name":"Setpoint","value":61.5}`)
	waitFor(t, "the saved value", 30*time.Second, saved)
	var id string
	for _, step := range []struct {
		text  string // "": revert the last one
		state store.State
		card  string
	}{
		{"delete it", store.Applied, ""},
		{"make another", store.ApplyFailed, contract.SavedRemade},
		{"", store.Applied, ""}, // the revert of that: a request can't take a unit's tests away
		{"the old one again", store.Applied, contract.SavedDown},
	} {
		if step.text == "" {
			id = l.revert(id)
		} else {
			l.c, id = l.fileRequestText(step.text)
		}
		if d := l.until(id, store.Review); len(d.Rounds) != 1 { // a further one has the agent make something else
			t.Fatalf("%s: the checks sent it back: %+v", step.text, d.Rounds[0].Gate)
		}
		if step.card != "" {
			l.saysDown(id, step.card == contract.SavedRemade)
		}
		l.approve(id)
		d := l.until(id, step.state)
		if step.state == store.ApplyFailed && (!strings.Contains(d.Apply.Units[0].Error, "out of bounds") || !saved()) {
			t.Fatalf("%s: %+v, the old values are there: %v", step.text, d.Apply.Units[0], saved())
		}
	}
	if got := l.tag("tags", "Setpoint"); got != "61.5" {
		t.Errorf("Setpoint is %s", got)
	}
}
