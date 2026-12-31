package main

// A unit with tests that a request takes away. Through a whole cuttle serve, with the real naut.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/store"
)

// The card says that the unit goes and what becomes of its values. This holds it to that: a revert starts
// it with them again, but not once another unit of its name has run, which starts from its own.
func TestARequestTakesAUnitAway(t *testing.T) {
	const suite = "tests: [{ name: before the first scan, scans: 0 }]\n"
	other := "mkdir -p units/lift\ncat > units/lift/nautilus.yaml <<'X'\n" + strings.Replace(placeManifest, "init: 50.0", "init: 55.0", 1) + "X\n" +
		"cat > units/lift/main.st <<'X'\n" + placeProgram + "X\n" + newLiftTest + "sed -i 's/assign: \\[\\]/assign: [{unit: lift, on: a}]/' system.yaml\n"
	agent := "#!/bin/sh\nif [ -d units/lift ]; then\nrm -r units/lift\nsed -i 's/{unit: lift, on: a}//' system.yaml\nelse\n" + other + "fi\necho '@cost 0.01'\n"
	for _, another := range []bool{false, true} {
		t.Run(map[bool]string{false: "the same comes back", true: "another ran since"}[another], func(t *testing.T) {
			t.Parallel()
			l := realLiftToStart(t, agent, placeManifest, placeProgram, "lift_test.yaml", suite)
			l.up()
			defer func() { l.down() }()
			enter := func(v string) {
				t.Helper()
				l.write(`{"name":"Setpoint","value":` + v + `}`)
				waitFor(t, "the saved value", 30*time.Second, func() bool {
					b, _ := os.ReadFile(filepath.Join(l.state, "retain", "lift.json"))
					return strings.Contains(string(b), v)
				})
			}
			ask := func(text string) string {
				t.Helper()
				var id string
				l.c, id = l.fileRequestText(text)
				if d := l.until(id, store.Review); len(d.Rounds) != 1 {
					t.Fatalf("%s: the checks sent it back: %+v", text, d.Rounds[0].Gate)
				}
				return id
			}
			take := func() string {
				t.Helper()
				id := ask("take it away")
				d, said := l.c.detail(id), false
				for _, f := range d.Flags {
					said = said || f.Kind == store.FlagUnitRemoved && f.Severity == store.Red && strings.Contains(f.Detail, "takes the unit \"lift\" away. system.yaml has it on a until now")
				}
				if !said {
					t.Fatalf("the card: %+v", d.Flags)
				}
				// The flag says it all: no line about values that a change can lose.
				waitFor(t, "the card to say nothing more of saved values", 60*time.Second, func() bool { return len(l.c.detail(id).Saved) == 0 })
				l.approve(id)
				l.until(id, store.Applied)
				if ps := controllers(t, l.state); len(ps) != 0 {
					t.Fatalf("it still runs: %v", ps)
				}
				return id
			}
			enter("61.5")
			first, want := take(), "61.5"
			if another {
				id := ask("make another")
				l.saysDown(id, true)
				l.approve(id)
				l.until(id, store.Applied)
				if got := l.tag("tags", "Setpoint"); got != "55" {
					t.Fatalf("the other one starts with %s", got)
				}
				enter("58.5")
				take()
				want = "50"
			}
			back := l.revert(first)
			l.saysDown(back, another)
			l.approve(back)
			l.until(back, store.Applied)
			if got := l.tag("tags", "Setpoint"); got != want {
				t.Errorf("after the revert Setpoint is %s, want %s", got, want)
			}
		})
	}
}
