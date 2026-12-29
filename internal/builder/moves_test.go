package builder

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/store"
)

// What the agent writes under What moves: a line in the shape answers its case, and any
// other is kept and answers nothing.
func TestParseMoves(t *testing.T) {
	f := ParseFinal(`## Summary
Did X.
## What moves
- signal lost | assumed | the pump stops
- **Power back** | Said | stays off | until started
- signal lost | asked | the second pump too
- limit by hand | maybe | it stops
- more demand | assumed |
- two at once: never
| nothing at all
## Units changed
- lift`)
	want := []store.MoveAnswer{{Case: "signal lost", How: "assumed", Answer: "the pump stops"}, {Case: "power back", How: "said", Answer: "stays off | until started"},
		{Case: "signal lost", How: "asked", Answer: "the second pump too"}}
	if !reflect.DeepEqual(f.Moves, want) {
		t.Errorf("answers %+v", f.Moves)
	}
	if len(f.MovesOther) != 4 || f.MovesOther[0] != "limit by hand | maybe | it stops" || f.NothingMoves != "" || !slices.Equal(f.UnitsChanged, []string{"lift"}) {
		t.Errorf("%+v", f)
	}
	if f := ParseFinal("## What moves\n- Nothing moves | only a screen\n"); f.NothingMoves != "only a screen" || f.Moves != nil || f.MovesOther != nil {
		t.Errorf("%+v", f)
	}
	if f := ParseFinal("## What moves\n- nothing moves |\n- nothing moves\n"); f.NothingMoves != "" || len(f.MovesOther) != 2 {
		t.Errorf("without a reason: %+v", f)
	}
	if f := ParseFinal("## What moves\n" + strings.Repeat("- x\n", 200)); len(f.MovesOther) != maxQuestions {
		t.Errorf("%d lines kept", len(f.MovesOther))
	}
}

// The brief names each case and each word as parseMove takes them.
func TestBriefAsksWhatMoves(t *testing.T) {
	r := store.Request{ID: "r-20261209-0001", Text: "do it", Rounds: []store.Round{{N: 1, Kind: store.RoundFirst}}}
	b := Brief(r, r.Rounds[0], "", "", false)
	for _, c := range moveCases {
		if !strings.Contains(b, "\n- "+c+" | <from> | <") {
			t.Errorf("the brief doesn't name %q", c)
		}
	}
	for _, h := range []string{store.MoveAsked, store.MoveSaid, store.MoveAssumed} {
		if !strings.Contains(b, h+" (") {
			t.Errorf("the brief doesn't name %q", h)
		}
	}
	if !strings.Contains(b, "- "+nothingMoves+" | <why>") {
		t.Error("the brief doesn't name the line for nothing")
	}
}

func TestNoControl(t *testing.T) {
	for _, p := range []string{"units/a/tank.mimic.json", "units/a/x/plant.scene.json", "units/a/hmi/src/routes/+page.svelte", "units/a/hmi/static/p.PNG", "units/a/a_test.yaml",
		"units/a/deep/b_test.yaml", "units/a/requirements.yaml", "units/a/README.md", "README.md", "runner-labels.yaml"} {
		if !noControl(p) {
			t.Errorf("%s counts as control", p)
		}
	}
	for _, p := range []string{"units/a/main.st", "units/a/hmi/main.ST", "units/a/hmi/tags.yaml", "units/a/hmi/x.json", "units/a/tests/x.yaml", "units/a/nautilus.yaml", "units/a/tags/t.yaml", "units/a/io.yaml",
		"units/a/lib/pump.fbd", "units/a/x.ld", "units/a/x.sfc", "units/a/sub/requirements.yaml", "units/a/what.xyz", "units/a/noext", "units/a/m.wasm", "system.yaml", "lib/shared.st", "x_test.yaml", "a.mimic.json"} {
		if noControl(p) {
			t.Errorf("%s counts as nothing", p)
		}
	}
}

// The three rows of the rule, on a real round. An output counts that is there before the
// change or after it.
func TestWhatMovesOnTheCard(t *testing.T) {
	const out, state = "tags:\n  - { name: Run, role: output }\n", "tags:\n  - { name: Run, role: state }\n"
	st := "echo '(* x *)' >> units/lift/programs/main.st\n"
	man := func(s string) string { return "cat > units/lift/nautilus.yaml <<'E'\n" + s + "E\n" }
	const five = "signal lost,power back,limit by hand,more demand,two at once"
	const four = "- signal lost | assumed | stops\n- power back | said | off\n- limit by hand | asked | stops\n- more demand | assumed | alarm"
	for name, c := range map[string]struct {
		before string // the unit's manifest on main
		do     string
		says   string
		want   string // the lines without an answer, "unknown" or "nil"
	}{
		"a screen only":                {before: out, do: "echo x > units/lift/a.mimic.json", says: four, want: "nil"},
		"a program, no word":           {before: out, do: st, want: five},
		"one is missing":               {before: out, do: st, says: four, want: "two at once"},
		"all":                          {before: out, do: st, says: four + "\n- two at once | assumed | never", want: ""},
		"nothing, with an output":      {before: out, do: st, says: "- nothing moves | a comment", want: five},
		"the change takes it away":     {before: out, do: man(state), want: five},
		"the change brings it":         {before: state, do: man(out), want: five},
		"no output, no word":           {before: state, do: st, want: "unknown"},
		"no output, nothing moves":     {before: state, do: st, says: "- nothing moves | a comment", want: "unknown"},
		"no output, but answers":       {before: state, do: st, says: four, want: "two at once"},
		"a file nobody knows":          {before: out, do: "echo x > units/lift/what.xyz", want: five},
		"the system file":              {before: out, do: "echo '# x' >> system.yaml", want: five},
		"another unit than the output": {before: out, do: "echo x > units/overview/x.st", want: "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t, c.do+"\necho '## Summary'; echo Done.; echo '## What moves'; cat <<'E'\n"+c.says+"\nE\n")
			e.ws.commits[e.ws.main].files["units/lift/nautilus.yaml"] = c.before
			id := e.create("x", "lift")
			e.step()
			r := e.want(id, store.Review)
			d := movesOf(r.Latest())
			got := "nil"
			if d != nil {
				var missing []string
				for _, l := range d.Lines {
					if l.How == "" {
						missing = append(missing, l.Case)
					}
				}
				if got = strings.Join(missing, ","); d.Unknown {
					got = "unknown"
				}
				if strings.Contains(c.says, "nothing moves") != (d.Nothing == "a comment") {
					t.Errorf("the reason is %q", d.Nothing)
				}
			}
			if got != c.want {
				t.Errorf("got %q, want %q (%+v)", got, c.want, r.Latest())
			}
			// The answers go with the change; a round that gives none leaves no trace of the list.
			rec := string(Record(r))
			if strings.Contains(rec, "signal lost") != strings.Contains(c.says, "signal lost") || c.says == "" && strings.Contains(rec, "moves") {
				t.Errorf("the record:\n%s", rec)
			}
		})
	}
}

// Rounds without an agent have no list.
func TestARevertSaysNothingOfWhatMoves(t *testing.T) {
	e := setup(t, editLift)
	e.ws.commits[e.ws.main].files["units/lift/nautilus.yaml"] = "tags: [{ name: Run, role: output }]\n"
	id := e.create("x", "lift")
	e.step()
	r := e.want(id, store.Review)
	if movesOf(r.Latest()) == nil {
		t.Fatal("the change has no list, so the revert would prove nothing")
	}
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(id, store.Applied)
	rev, err := e.st.CreateNew(store.Request{Title: "Revert", Text: "Revert", By: "admin", State: store.Queued, RevertOf: store.Reverts(id)})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	r = e.want(rev.ID, store.Review)
	if m := movesOf(r.Latest()); m != nil {
		t.Errorf("a revert has %s", fmt.Sprint(m))
	}
}
