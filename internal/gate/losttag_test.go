package gate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
)

func TestLostTags(t *testing.T) {
	w := func(id, m string) store.Diagnostic {
		return store.Diagnostic{Severity: store.SevWarning, ID: id, Message: m}
	}
	const shown, written = "mimics/warning", "mimics/error"
	gone := w(shown, "p.mimic.json: equipment a's levelPct binds Gone"+unbound[shown]+" (the screen shows nothing for it here)")
	if got := lostTags([]store.Diagnostic{w(shown, "p.mimic.json: x has no examples"), w(written, "p.mimic.json: x has no tag to write"), w("hmi/warning", gone.Message)}); got != nil {
		t.Errorf("no such warning: %+v", got)
	}
	got := lostTags([]store.Diagnostic{gone})
	want := "With this revert, a screen uses a tag that the unit doesn't have: p.mimic.json: equipment a's levelPct binds Gone. Take it off the screen first, with a change of its own."
	if len(got) != 1 || got[0].ID != builder.ScreenLostTag || got[0].Severity != store.SevWarning || got[0].Message != want {
		t.Errorf("one: %+v", got)
	}
	got = lostTags([]store.Diagnostic{gone, w(written, "p.mimic.json: equipment b writes Gone"+unbound[written]+" (did you mean Done?)")})
	if len(got) != 1 || !strings.Contains(got[0].Message, "levelPct binds Gone; p.mimic.json: equipment b writes Gone. Take") {
		t.Errorf("shown and written: %+v", got)
	}
	var many []store.Diagnostic
	for i := range 7 {
		many = append(many, w(shown, fmt.Sprintf("p binds T%d%s", i, unbound[shown])))
	}
	if got := lostTags(many); len(got) != 1 || !strings.Contains(got[0].Message, "p binds T4; and 2 more. Take") || strings.Contains(got[0].Message, "T5") {
		t.Errorf("many: %+v", got)
	}
}

// The words are naut's, so they are asked of the real one: a new naut that says it otherwise fails here.
func TestARevertThatLeavesAScreenWithoutItsTag(t *testing.T) {
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT is not set")
		}
		t.Skip("set CUTTLE_TEST_NAUT to the pinned naut")
	}
	tank := func(tag string) string { return `{"component":"Tank","bind":{"levelPct":"` + tag + `"}` }
	button := func(tag string) string {
		return `{"component":"CommandButton","props":{"tag":"` + tag + `","label":"Go"}`
	}
	toggle := func(tag string) string {
		return `{"component":"WriteToggle","props":{"tag":"` + tag + `","label":"Go"}`
	}
	setpoint := func(tag string) string {
		return `{"component":"SetpointGroup","props":{"items":[{"tag":"` + tag + `","label":"High"}]}`
	}
	for _, c := range []struct {
		equipment    string // without its id and place
		revert, says bool
		builds       bool
		at           string
	}{
		{tank("Gone"), true, true, false, "'s levelPct binds Gone"},
		{tank("Gone"), false, false, false, ""},
		{tank("Level"), true, false, true, ""},
		{button("Gone"), true, true, false, " writes Gone"},
		{button("Gone"), false, false, false, ""},
		{button("Cmd"), true, false, true, ""},
		{toggle("Gone"), true, true, false, " writes Gone"},
		{toggle("cmd"), true, true, false, " writes cmd"}, // naut says more behind it: did you mean Cmd?
		{setpoint("Gone"), true, true, false, "'s item 1 writes Gone"},
	} {
		root := t.TempDir()
		exp := filepath.Join(root, "export")
		for name, body := range map[string]string{
			"units/u/nautilus.yaml": "name: u\ntasks:\n  - { program: main.st, scan: 100ms }\ntags:\n  - { name: Level, role: input, type: REAL, init: 0.0 }\n  - { name: Cmd, role: setpoint, type: BOOL, init: false }\ndriver:\n  type: memory\n",
			"units/u/main.st":       "PROGRAM main\nVAR x : REAL; END_VAR\nx := Level;\nEND_PROGRAM\n",
			"units/u/p.mimic.json": `{"name":"p","canvas":{"width":400,"height":400},"pipes":[],"equipment":[` +
				c.equipment + `,"id":"a","x":50,"y":50,"width":200,"height":200}]}`,
			"system.yaml": "version: 1\ninstances: [{name: a}]\nassign: [{unit: u, on: a}]\n",
		} {
			p := filepath.Join(exp, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		g := &Gate{Naut: naut, Runner: &sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true}, Scratch: filepath.Join(root, "scratch"), Timeout: 3 * time.Minute}
		st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{"u"}, Changed: []string{"units/u/main.st"}, Revert: c.revert})
		if err != nil {
			t.Fatal(err)
		}
		d := findDiag(*steps(st, store.StepCheck, "u"), builder.ScreenLostTag)
		if (d != nil) != c.says || d != nil && !strings.Contains(d.Message, "p.mimic.json: equipment a"+c.at+". ") {
			t.Errorf("%+v: %+v", c, d)
		}
		// Nobody can approve it: the build of the screens refuses the tag.
		if b := steps(st, store.StepHMIBuild, "u"); (b != nil && b.OK) != c.builds || c.revert && b == nil {
			t.Errorf("%+v: the build: %+v", c, b)
		}
	}
}
