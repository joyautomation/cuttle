package contextb

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

func readTestFile(t *testing.T, body string) ([]test, []string, bool) {
	t.Helper()
	root := t.TempDir()
	write(t, root, "a_test.yaml", body)
	x := &rd{root: root, alw: yamlfile.NewAllowance()}
	return x.readTests("u/a_test.yaml", root+"/a_test.yaml")
}

// A file with its expectations written as lists of expressions, which naut
// takes.
func TestTheTagsOfExpressionsAreListed(t *testing.T) {
	b, err := os.ReadFile("testdata/tank_test.yaml")
	if err != nil {
		t.Fatal(err)
	}
	root, tests := t.TempDir(), string(b)
	write(t, root, "system.yaml", "version: 1\ninstances:\n  - name: dev-1\nassign:\n  - { unit: tank, on: dev-1 }\n")
	write(t, root, "units/tank/nautilus.yaml", "name: tank\n")
	write(t, root, "units/tank/tank_test.yaml", tests)
	s := build(t, root, store.Request{ID: "r-20261230-0001"})
	for _, want := range []string{
		"- (`tank`) `R1.1 half full reads 2.5 m from 12 mA`: `LT101_Bad`, `LT101_Level`, `LT101_mA`, `SimDemandSP`, `SimLevel`\n",
		// a group of steps: the tags of each
		"`R3 a mended wire clears the bad flag`: `LT101_Bad`, `SimLT101Fail`, `SimLevel`\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	for _, bad := range []string{"could not be read", "isn't read here", "`ABS`", "`FALSE`"} {
		if strings.Contains(s, bad) {
			t.Errorf("%q is in:\n%s", bad, s)
		}
	}
}

func TestEveryFormThatNautTakesIsRead(t *testing.T) {
	tests, unread, ok := readTestFile(t, `tests:
  - name: short
    given: { A: 1 }
    expect: B AND NOT C
    always: [D > 0, { E: true }]
  - name: steps
    steps:
      - { expect: { F: 1 }, force: { G: 2 }, plant: { H_Point: 3 } }
      - { unforce: [I], restore: [O], ack-substitutes: [J], substitute: { tag: K, value: 1 } }
      - repeat: 2
        steps:
          - { scans: 1, always: L }
          - steps: [{ expect: [M], given: { N: 1 } }]
      - { expect: true, always: }
`)
	if !ok || len(unread) != 0 || len(tests) != 2 {
		t.Fatalf("ok %v, unread %q, tests %v", ok, unread, tests)
	}
	for i, want := range [][]string{
		{"A", "B", "C", "D", "E"},
		{"F", "G", "H_Point", "I", "J", "K", "L", "M", "N", "O"},
	} {
		if !slices.Equal(tests[i].Tags, want) {
			t.Errorf("%s: %q, want %q", tests[i].Name, tests[i].Tags, want)
		}
	}
}

func TestAFormThatIsNotKnownCostsOnlyItsStep(t *testing.T) {
	tests, unread, ok := readTestFile(t, `tests:
  - name: odd
    steps:
      - { expect: [[A]], given: [B], always: { C: 1 } }
      - just words
      - { expect: D, unforce: some, substitute: E, steps: 3 }
  - not a test
  - { name: good, expect: F }
`)
	if !ok || len(tests) != 2 {
		t.Fatalf("ok %v, tests %v", ok, tests)
	}
	if !slices.Equal(tests[0].Tags, []string{"C", "D"}) || !slices.Equal(tests[1].Tags, []string{"F"}) {
		t.Errorf("tests %v", tests)
	}
	want := []string{"test odd: step 1 given, step 1 expect, step 2, step 3 unforce, step 3 substitute, step 3 steps", "test 2"}
	if !slices.Equal(unread, want) {
		t.Errorf("unread %q", unread)
	}

	root := t.TempDir()
	write(t, root, "system.yaml", "version: 1\ninstances:\n  - name: dev-1\nassign:\n  - { unit: u, on: dev-1 }\n")
	write(t, root, "units/u/nautilus.yaml", "name: u\n")
	write(t, root, "units/u/a_test.yaml", "tests:\n  - { name: x, given: [A], expect: B }\n")
	s := build(t, root, store.Request{ID: "r-20261230-0002"})
	for _, want := range []string{
		"- (`u`) `x`: `B`\n",
		"have a form that isn't read here",
		": `u/a_test.yaml test x: given`.\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "could not be read") {
		t.Errorf("the file is called unreadable:\n%s", s)
	}
}

func TestExprTags(t *testing.T) {
	for expr, want := range map[string][]string{
		"ABS(LT101_mA - 12.0) < 0.01":                 {"LT101_mA"},
		"a and b Or not c xor d mod e = True":         {"a", "b", "c", "d", "e"},
		"P1.Run AND P1 . Fault = FALSE":               {"P1.Run", "P1.Fault"},
		"Motors[i].Run OR w.%X3 OR w.3":               {"Motors", "i", "w"},
		"F(IN := x, Q => y) > 0":                      {"x", "y"},
		"t > T#1m30s AND m = Mode#Run AND n = INT#-5": {"t", "m", "n"},
		"a = 16#FF OR b < 1.5e-3 OR c = 1_000":        {"a", "b", "c"},
		`s = 'it$'s X' OR s = "Y" OR u = STRING#'Z'`:  {"s", "u"},
		"a (* not (* b *) c *) OR /* d */ e // f":     {"a", "e"},
		"Höhe > 1 AND Höhe < 2":                       {"Höhe"},
		"CASE_1..":                                    {"CASE_1"},
		"'open":                                       nil,
		"(* open":                                     nil,
	} {
		if got := exprTags(expr); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", expr, got, want)
		}
	}
	many := strings.Builder{}
	for i := range 2 * maxExprTags {
		many.WriteString(" v" + strings.Repeat("x", i))
	}
	if got := len(exprTags(many.String())); got != maxExprTags {
		t.Errorf("%d tags from one expression", got)
	}
	// A long path of members is read once through.
	began := time.Now()
	if got := exprTags(strings.Repeat("a.", 1<<19) + "a"); len(got) != 1 || len(got[0]) > maxField+2 {
		t.Errorf("a long path: %d tags", len(got))
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Errorf("a long path took %v", d)
	}
}
