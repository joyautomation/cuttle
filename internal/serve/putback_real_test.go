package serve

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

// The real naut's file tells a person's entry from Cuttle's put-in: naut saves a value that was put in
// without a note of its own, and notes an entry, also one of the very same value.
func TestARealNautNotesWhatAPersonEntered(t *testing.T) {
	dir := probeTree(t, "", "")
	u := filepath.Join(dir, "units", "probe")
	for name, body := range map[string]string{
		"nautilus.yaml": "name: probe\ntasks:\n  - { program: p.st, scan: 100ms }\nretain: {}\ntags:\n" +
			"  - { name: LevelSP, role: setpoint, type: REAL, init: 60.0 }\n" +
			"  - { name: NoInit, role: setpoint, type: REAL }\n" +
			"  - { name: Counter, role: state, type: DINT, init: 0, retain: true }\n" +
			"wirings:\n  - type: Pump\n    members: {}\ninstances:\n  - { name: P101, type: Pump }\n",
		"p.st": "TYPE Pump : STRUCT Running : BOOL; SpeedSP : REAL := 50.0; END_STRUCT END_TYPE\n" + countProgram,
	} {
		if err := os.WriteFile(filepath.Join(u, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g := newSavedRig(t, map[string]string{"c1": dir})
	start := func() {
		t.Helper()
		if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK {
			t.Fatalf("%+v", ua)
		}
	}
	counter := func() (n int) {
		s, err := openSaved([]byte(g.saved()))
		if err != nil {
			return 0
		}
		json.Unmarshal(s.flat["tags"]["Counter"], &n)
		return n
	}
	// savedAnew waits until Cuttle has what naut saved well after now.
	savedAnew := func() {
		t.Helper()
		from := counter()
		for end := time.Now().Add(60 * time.Second); counter() < from+50; time.Sleep(200 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("naut saved nothing new: %s", g.saved())
			}
			g.h.SaveRetain()
		}
	}
	start()
	vs := []PutValue{
		{Name: "LevelSP", Place: []string{"tags", "LevelSP"}, Was: raw("61.5"), Seen: raw("44")},
		{Name: "P101.SpeedSP", Place: []string{"members", "P101", "SpeedSP"}, Type: "REAL", Was: raw("71.5"), Seen: raw("33")},
		{Name: "NoInit", Place: []string{"tags", "NoInit"}, Was: raw("8.5"), Seen: raw("7")},
	}
	g.write("LevelSP", 44)
	g.write("P101.SpeedSP", 33)
	g.write("NoInit", 7)
	savedAnew()
	if err := g.h.Stop("probe"); err != nil {
		t.Fatal(err)
	}
	before := g.saved()
	out, lines, notes, err := putBack([]byte(before), vs, nil)
	if err != nil || len(notes) != len(vs) {
		t.Fatalf("%+v %v: %s", lines, err, before)
	}
	if n := notes[0].About["paramEdits"]; len(n) == 0 {
		t.Fatalf("naut has no entry of the 44, so this shows nothing: %s", before)
	}
	if err := writeSynced(g.h.retainPath("probe"), out); err != nil {
		t.Fatal(err)
	}
	f := putFile{Values: vs, Notes: notes}
	gone := func() string {
		t.Helper()
		_, places, _, err := takeOut([]byte(g.saved()), f)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, p := range places {
			names = append(names, p[len(p)-1])
		}
		return strings.Join(names, " ")
	}

	start()
	savedAnew()
	if got := gone(); got != "LevelSP SpeedSP NoInit" {
		t.Errorf("naut saved what was put in, and then these go: %q of %s", got, g.saved())
	}
	g.write("LevelSP", 61.5)
	g.write("P101.SpeedSP", 71.5)
	g.write("NoInit", 8.5)
	savedAnew()
	if got := gone(); got != "NoInit" { // naut has no notes on a setpoint without init: a known limit
		t.Errorf("a person entered the same values, and then these go: %q of %s", got, g.saved())
	}
	// The entry is still a person's after another start.
	if err := g.h.Stop("probe"); err != nil {
		t.Fatal(err)
	}
	start()
	savedAnew()
	if got := gone(); got != "NoInit" {
		t.Errorf("after another start these go: %q of %s", got, g.saved())
	}
}
