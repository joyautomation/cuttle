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
	gone := w(unboundID, "p.mimic.json: equipment a's levelPct binds Gone"+unbound+" (the screen shows nothing for it here)")
	if got := lostTags([]store.Diagnostic{w(unboundID, "p.mimic.json: x has no examples"), w("hmi/warning", gone.Message)}); got != nil {
		t.Errorf("no such warning: %+v", got)
	}
	got := lostTags([]store.Diagnostic{gone})
	want := "With this revert, a screen shows a tag that the unit doesn't have: p.mimic.json: equipment a's levelPct binds Gone. Take it off the screen first, with a change of its own."
	if len(got) != 1 || got[0].ID != builder.ScreenLostTag || got[0].Severity != store.SevWarning || got[0].Message != want {
		t.Errorf("one: %+v", got)
	}
	var many []store.Diagnostic
	for i := range 7 {
		many = append(many, w(unboundID, fmt.Sprintf("p binds T%d%s", i, unbound)))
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
	for _, c := range []struct {
		tag          string
		revert, says bool
	}{{"Gone", true, true}, {"Gone", false, false}, {"Level", true, false}} {
		root := t.TempDir()
		exp := filepath.Join(root, "export")
		for name, body := range map[string]string{
			"units/u/nautilus.yaml": "name: u\ntasks:\n  - { program: main.st, scan: 100ms }\ntags:\n  - { name: Level, role: input, type: REAL, init: 0.0 }\ndriver:\n  type: memory\n",
			"units/u/main.st":       "PROGRAM main\nVAR x : REAL; END_VAR\nx := Level;\nEND_PROGRAM\n",
			"units/u/p.mimic.json": `{"name":"p","canvas":{"width":400,"height":400},"pipes":[],"equipment":[{"id":"a","component":"Tank","x":50,"y":50,` +
				`"width":200,"height":200,"bind":{"levelPct":"` + c.tag + `"}}]}`,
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
		if (d != nil) != c.says || d != nil && !strings.Contains(d.Message, "p.mimic.json: equipment a's levelPct binds "+c.tag+". ") {
			t.Errorf("%+v: %+v", c, d)
		}
		// Nobody can approve it: the build of the screens refuses the tag.
		if b := steps(st, store.StepHMIBuild, "u"); b == nil || b.OK != (c.tag == "Level") {
			t.Errorf("%+v: the build: %+v", c, b)
		}
	}
}
