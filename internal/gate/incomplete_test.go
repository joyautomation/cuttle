package gate

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
)

// A complete of false passes, and lets a revert be approved, for one reason only: a
// second project in a folder of the unit, said by the pinned naut with no error but
// rules', of a unit with its own manifest.
func TestASecondProjectIsTheOneReasonLetThrough(t *testing.T) {
	passes := strings.Replace(clean, `"schema":1`, `"schema":1,"complete":false`, 1)
	rule := strings.Replace(fails1("no-hmi", aRule), `"complete":true`, `"complete":false`, 1)
	blocks := strings.Replace(fails1("no-hmi", aRule, "st/compile"), `"complete":true`, `"complete":false`, 1)
	for _, c := range []struct {
		what, json, exit string
		sub              string // the folder of the second manifest, "" none
		own, pinned      bool
		ok, finished     bool
		notice           bool
		say              string // a part of cuttle/not-clean
	}{
		{"a second project", passes, "0", "sub", true, true, true, false, true, ""},
		{"a second project, deeper", passes, "0", "a/b", true, true, true, false, true, ""},
		{"a second project, another naut", passes, "0", "sub", true, false, false, false, false, "with this naut"},
		{"no manifest of its own", passes, "0", "sub", false, true, false, false, false, "no nautilus.yaml of its own"},
		{"no second project", passes, "0", "", true, true, false, false, false, "doesn't say what it left out"},
		{"one that naut doesn't walk", passes, "0", "vendor/x", true, true, false, false, false, "doesn't say what it left out"},
		{"nothing incomplete", strings.Replace(clean, `"schema":1`, `"schema":1,"complete":true`, 1), "0", "sub", true, true, true, false, false, ""},
		{"no word on complete", clean, "0", "sub", true, true, true, false, false, ""},
		{"a rule failed beside it", rule, "1", "sub", true, true, false, true, true, ""},
		{"a rule failed, another naut", rule, "1", "sub", true, false, false, false, false, ""},
		{"a rule failed, no second project", rule, "1", "", true, true, false, false, false, ""},
		{"a rule failed, no manifest of its own", rule, "1", "sub", false, true, false, false, false, ""},
		{"and another error", blocks, "1", "sub", true, true, false, false, true, ""},
		{"a crash beside it", rule, "2", "sub", true, true, false, false, true, ""},
	} {
		files := map[string]string{"check.json": c.json, "check.exit": c.exit}
		if c.sub != "" {
			files[c.sub+"/nautilus.yaml"] = "name: sub\n"
		}
		g, exp := setup(t, map[string]map[string]string{"u": files})
		if !c.own {
			os.Remove(filepath.Join(exp, "units", "u", "nautilus.yaml"))
		}
		st, err := g.run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{"u"}, Changed: []string{"units/u/x"}, Revert: true}, c.pinned)
		if err != nil {
			t.Fatal(err)
		}
		s := steps(st, store.StepCheck, "u")
		if s.OK != c.ok || s.Finished != c.finished {
			t.Errorf("%s: ok %v, finished %v: %+v", c.what, s.OK, s.Finished, s.Diagnostics)
		}
		d := findDiag(*s, projectNotChecked)
		if (d != nil) != c.notice || d != nil && (d.Severity != store.SevWarning || !strings.Contains(d.Message, `"`+c.sub+`"`)) {
			t.Errorf("%s: the notice: %+v", c.what, d)
		}
		if c.say != "" && !slices.ContainsFunc(s.Diagnostics, func(d store.Diagnostic) bool {
			return d.ID == "cuttle/not-clean" && strings.Contains(d.Message, c.say)
		}) {
			t.Errorf("%s: no error says %q: %+v", c.what, c.say, s.Diagnostics)
		}
	}
}
