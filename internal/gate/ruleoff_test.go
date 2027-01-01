package gate

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
)

func TestARuleThatIsSwitchedOffFailsTheCheck(t *testing.T) {
	entry := func(id, page string) string { return fmt.Sprintf(`{"id":%q,"page":%q}`, id, page) }
	many := make([]string, 300)
	for i := range many {
		many[i] = entry(fmt.Sprintf("st/%03d", i), "nautilus.yaml")
	}
	for name, c := range map[string]struct {
		silent string
		say    []string // none: it passes
	}{
		"nothing":               {"", nil},
		"the browser run's own": {entry(renderBlock, "/a"), nil},
		"a warning":             {entry("opcua/anonymous-writes", "nautilus.yaml"), []string{`naut would have warned: "opcua/anonymous-writes" in "nautilus.yaml"`}},
		"two, one of them twice": {entry(renderBlock, "/a") + "," + entry("retain/unkept", "main.st") + "," + entry("retain/unkept", "main.st") + "," + entry("tags/declared-unbound", "nautilus.yaml"),
			[]string{`warned: "retain/unkept" in "main.st"; "tags/declared-unbound" in "nautilus.yaml"`}},
		"very many": {strings.Join(many, ","), []string{`"st/000" in "nautilus.yaml"; `, " more"}},
	} {
		t.Run(name, func(t *testing.T) {
			body := strings.Replace(rendered(`"no-hmi"`, ""), `"silenced":[]`, `"silenced":[`+c.silent+`]`, 1)
			g, exp := setup(t, map[string]map[string]string{"u": {"check.json": body}})
			st := only(run(t, g, exp, "u"), store.StepCheck)[0]
			d := findDiag(st, warningsOff)
			if st.OK != (c.say == nil) || (d != nil) != (c.say != nil) {
				t.Fatalf("%+v", st)
			}
			if d == nil {
				return
			}
			if findDiag(st, ruleOff) != nil {
				t.Error("a failing step carries the notice of a pass")
			}
			if d.Severity != store.SevError || st.OnlyRules() || len([]rune(d.Message)) > maxMessage {
				t.Errorf("only rules %v: %+v", st.OnlyRules(), d)
			}
			for _, s := range c.say {
				if !strings.Contains(d.Message, s) {
					t.Errorf("no %q in %s", s, d.Message)
				}
			}
		})
	}
}

// The real naut names what check: disable: keeps back, and the check step fails for it.
func TestRealNautRuleOff(t *testing.T) {
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT is not set")
		}
		t.Skip("CUTTLE_TEST_NAUT is not set")
	}
	const manifest = "name: u\ntasks:\n  - { program: main.st, scan: 50ms }\ntags:\n  - { name: Loose, role: output, type: BOOL }\n  - { name: Out, role: state, init: 0 }\n"
	const program = "FUNCTION_BLOCK Tot\nVAR RETAIN n : INT; END_VAR\nn := n + 1;\nEND_FUNCTION_BLOCK\nPROGRAM Main\nVAR_EXTERNAL Out : INT; END_VAR\nVAR T : Tot; END_VAR\nT();\nOut := T.n;\nEND_PROGRAM\n"
	warnings := []string{"retain/unkept", "tags/declared-unbound"}
	for name, c := range map[string]struct {
		more string
		ok   bool
	}{
		"as it is":                  {"", true},
		"switched off":              {"check: { disable: [Tags/declared-unbound, retain/unkept] }\n", false},
		"one that warns of nothing": {"check: { disable: [opcua/writable] }\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dir := filepath.Join(root, "u")
			writeUnit(t, dir, map[string]string{"nautilus.yaml": manifest + c.more, "main.st": program})
			g := &Gate{Naut: naut, Runner: &sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true}, Scratch: filepath.Join(root, "scratch"), Timeout: time.Minute, Logf: t.Logf}
			for _, revert := range []bool{false, true} {
				st, _, err := g.check(t.Context(), "u", dir, revert, nil, true)
				if err != nil || st.OK != c.ok {
					t.Fatalf("%v: %+v", err, st)
				}
				off := findDiag(st, warningsOff)
				for _, id := range warnings {
					if c.ok && (findDiag(st, id) == nil || off != nil) || !c.ok && (off == nil || !strings.Contains(off.Message, `"`+id+`" in "`)) {
						t.Errorf("revert %v, %s: %+v", revert, id, st.Diagnostics)
					}
				}
			}
		})
	}
}

// naut leaves these out without a word, so nothing here can fail for them. The README says so:
// should naut come to say it, this test fails, and the README has to follow.
func TestRealNautDoesNotSayThatAStructureRuleIsOff(t *testing.T) {
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT is not set")
		}
		t.Skip("CUTTLE_TEST_NAUT is not set")
	}
	for more, warned := range map[string]bool{"": true, "check: { disable: [LD005] }\n": false} {
		root := t.TempDir()
		dir := filepath.Join(root, "u")
		writeUnit(t, dir, map[string]string{
			"nautilus.yaml": "name: u\ntasks:\n  - program: main.ld\ntags:\n  - { name: a, role: input, type: BOOL }\n  - { name: x, role: output, type: BOOL }\n" + more,
			"main.ld":       "PROGRAM Main\nLD\n  RUNG one\n    a ( x )\nEND_LD\nEND_PROGRAM\n",
		})
		g := &Gate{Naut: naut, Runner: &sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true}, Scratch: filepath.Join(root, "scratch"), Timeout: time.Minute, Logf: t.Logf}
		st, _, err := g.check(t.Context(), "u", dir, false, nil, true)
		said := slices.ContainsFunc(st.Diagnostics, func(d store.Diagnostic) bool { return strings.Contains(d.ID+d.Message, "LD005") })
		if err != nil || !st.OK || said != warned || findDiag(st, warningsOff) != nil {
			t.Errorf("%q: %v: %+v", more, err, st)
		}
	}
}
