package main

// A unit that loses its place to save values in, and gets it back by a later change, starts with
// what Cuttle still has from then, over the values that it runs with: the card's red flag has to
// say so. Through a whole cuttle serve, with the real naut and with main as Cuttle makes it.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

const (
	placeManifest = "name: lift\nretain: {}\nserver:\n  addr: \"localhost:8080\"\ntasks:\n  - program: main.st\n    scan: 100ms\ntags:\n" +
		"  - { name: Setpoint, role: setpoint, type: REAL, init: 50.0 }\n  - { name: Cmd, role: setpoint, type: INT, init: 1 }\n" +
		"  - { name: Mode, role: state, type: INT, init: 1, retain: true }\ndriver:\n  type: memory\n"
	placeProgram = "PROGRAM PSt\nMode := Cmd;\nEND_PROGRAM\n"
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
	const sayOld = "This unit kept values before. If they are still there, it starts with those old ones, over what runs now"
	marks := "sed -i '/^retain: {}$/d; s/, retain: true//' units/lift/nautilus.yaml\n"
	back := "sed -i 's/^name: lift$/name: lift\\nretain: {}/; s/\\(name: Mode, .*init: 1\\) }/\\1, retain: true }/' units/lift/nautilus.yaml\n"
	for _, c := range []struct{ name, away, again string }{
		{"the section", marks, back},
		{"the unit", "rm -r units/lift\nsed -i 's/{unit: lift, on: a}//' system.yaml\n", "mkdir -p units/lift\ncat > units/lift/nautilus.yaml <<'X'\n" + placeManifest + "X\n" +
			"cat > units/lift/main.st <<'X'\n" + placeProgram + "X\nsed -i 's/assign: \\[\\]/assign: [{unit: lift, on: a}]/' system.yaml\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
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
			if line, red := retainFlags(d); line != "" || c.away == marks && red == "" {
				t.Fatalf("taken away: line %q, flag %q", line, red)
			}
			l.approve(id)
			l.until(id, store.Applied)
			if c.away == marks {
				enter("70", "9", 9)
			}
			l.c, id = l.fileRequestText("bring it back")
			d = l.until(id, store.Review)
			line, red := retainFlags(d)
			t.Logf("flags: %+v", d.Flags)
			if line != "" || !strings.Contains(red, sayOld) {
				t.Fatalf("back: line %q, flag %q", line, red)
			}
			l.approve(id)
			l.until(id, store.Applied)
			sp, mode := tags()
			t.Logf("after it: Setpoint %v, Mode %v", sp, mode) // what it starts with is p3-stale-saved-values
		})
	}
}
