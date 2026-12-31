package gate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
)

// A unit's tests may go with the whole unit, and in no other way.
func TestTestsGoOnlyWithTheirUnit(t *testing.T) {
	const free, still = "version: 1\ninstances: [{name: x}]\nassign: [{unit: b, on: x}]\n", "version: 1\ninstances: [{name: x}]\nassign: [{unit: b, on: x}, {unit: a, on: x}]\n"
	gone := []string{"system.yaml", "units/a/nautilus.yaml", "units/a/main.st", "units/a/a_test.yaml"}
	for _, c := range []struct {
		what    string
		system  string
		stays   bool // something of a is left
		changed []string
		added   []string
		removed []string
		why     string // "": it passes
	}{
		{"the whole unit", free, false, gone, nil, []string{"a"}, ""},
		{"with another unit edited", free, false, append([]string{"units/b/x"}, gone...), nil, []string{"a"}, ""},
		{"it is assigned still", still, false, gone, nil, []string{"a"}, "system.yaml still assigns the unit a"},
		{"system.yaml can't be read", "version: [", false, gone, nil, []string{"a"}, "system.yaml can't be read"},
		{"it had no manifest", free, false, []string{"system.yaml", "units/a/a_test.yaml"}, nil, nil, "it held no unit"},
		{"a unit comes in its place", free, false, append([]string{"units/b/nautilus.yaml"}, gone...), []string{"b"}, []string{"a"}, "it also adds the unit b"},
		{"a file stays", free, true, gone, nil, []string{"a"}, "the change removes or renames the test suite units/a/a_test.yaml"},
		{"only the tests go", free, true, []string{"units/a/a_test.yaml"}, nil, nil, "the change removes or renames the test suite units/a/a_test.yaml"},
		{"a test of another unit goes too", free, false, append([]string{"units/b/b_test.yaml"}, gone...), nil, []string{"a"}, "the change removes or renames the test suite units/b/b_test.yaml"},
		{"of two units one isn't whole", free, false, append([]string{"units/c/c_test.yaml"}, gone...), nil, []string{"a"}, "units/c/c_test.yaml"},
		{"two whole units", free, false, append([]string{"units/c/c_test.yaml", "units/c/nautilus.yaml"}, gone...), nil, []string{"a", "c"}, ""},
	} {
		units := map[string]map[string]string{"b": unitFiles(nil)}
		if c.stays {
			units["a"] = unitFiles(nil) // what naut finds nothing wrong with
		}
		g, exp := setup(t, units)
		if err := os.WriteFile(filepath.Join(exp, "system.yaml"), []byte(c.system), 0o644); err != nil {
			t.Fatal(err)
		}
		st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: builder.Units(c.changed), Changed: c.changed, Added: c.added, Removed: c.removed})
		if err != nil {
			t.Fatal(err)
		}
		if c.why == "" {
			if !allOK(st) {
				t.Errorf("%s: %+v", c.what, st)
			}
			continue
		}
		said, n := false, 0
		for _, s := range st {
			for _, d := range s.Diagnostics {
				if d.ID == "cuttle/tests-removed" {
					n++
				}
				said = said || !s.OK && s.Step == store.StepTest && d.ID == "cuttle/tests-removed" && strings.Contains(d.Message, c.why)
			}
		}
		if allOK(st) || !said || n != 1 {
			t.Errorf("%s: want %q: %+v", c.what, c.why, st)
		}
	}
}

// Whether a unit is there can be unknown. Then the checks end with an error, wherever they ask it.
func TestAUnitThatCannotBeLookedForEndsTheChecks(t *testing.T) {
	const sys = "version: 1\ninstances: [{name: x}]\nassign: [%s]\n"
	for what, c := range map[string]struct{ assign, changed string }{
		"an assigned unit, as system.yaml changed": {"{unit: a, on: x}", "system.yaml"},
		"a unit whose tests go":                    {"{unit: a, on: x}", "units/a/a_test.yaml"},
		"a unit that may be covered":               {"", "units/a/main.st"},
	} {
		g, exp := setup(t, nil)
		if err := os.WriteFile(filepath.Join(exp, "system.yaml"), fmt.Appendf(nil, sys, c.assign), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(exp, "units")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(exp, "units"), nil, 0o644); err != nil { // units/a can't be looked for in a file
			t.Fatal(err)
		}
		st, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Changed: []string{c.changed}})
		if err == nil || !strings.Contains(err.Error(), "gate: unit a: ") {
			t.Errorf("%s: %v %+v", what, err, st)
		}
	}
}
