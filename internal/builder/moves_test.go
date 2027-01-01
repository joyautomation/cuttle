package builder

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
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
	for line, why := range map[string]string{"nothing moves: only a comment": "only a comment", "Nothing moves — a comment": "a comment", "nothing moves – a, b": "a, b",
		"nothing moves - a comment": "a comment", "**Nothing moves:** a | b": "a | b", "**Nothing moves** | a comment.": "a comment.", "Nothing moves. Only a comment.": "Only a comment.",
		"nothing moves": "", "Nothing moves.": "", "nothing moves |": "", "nothing moves: -": "", "nothing moves | <why>": "", "nothing moves | \u200b": ""} {
		if f := ParseFinal("## What moves\n- " + line + "\n"); f.NothingMoves != why || f.NothingNoWhy != (why == "") || f.MovesOther != nil || f.Moves != nil {
			t.Errorf("%q: %+v", line, f)
		}
	}
	for _, line := range []string{"nothing moves except the valve", "nothing moves, but the valve does", "nothing moves-ish"} {
		if f := ParseFinal("## What moves\n- " + line + "\n"); f.NothingMoves != "" || f.NothingNoWhy || !slices.Equal(f.MovesOther, []string{line}) {
			t.Errorf("%q: %+v", line, f)
		}
	}
	if f := ParseFinal("## What moves\n- nothing moves\n- nothing moves | a comment\n"); f.NothingMoves != "a comment" || f.NothingNoWhy {
		t.Errorf("a reason after none: %+v", f)
	}
	for _, blank := range []string{"<what happens when a signal that it goes by is lost or bad>", "\u200b", "\u3164", "\u2060\u00ad", "-", "..."} {
		if f := ParseFinal("## What moves\n- signal lost | assumed | " + blank + "\n"); f.Moves != nil || len(f.MovesOther) != 1 {
			t.Errorf("%q is an answer: %+v", blank, f)
		}
	}
	if f := ParseFinal("## What moves\n- signal lost | assumed | <10 bar: it stops\n- power back | assumed | 停止\n"); len(f.Moves) != 2 {
		t.Errorf("%+v", f)
	}
	if f := ParseFinal("## What moves\n" + strings.Repeat("- x\n", 200)); len(f.MovesOther) != maxQuestions {
		t.Errorf("%d lines kept", len(f.MovesOther))
	}
}

// The brief names each case and each word as parseMove takes them.
func TestBriefAsksWhatMoves(t *testing.T) {
	r := store.Request{ID: "r-20261209-0001", Text: "do it", Rounds: []store.Round{{N: 1, Kind: store.RoundFirst}}}
	b := Brief(r, r.Rounds[0], "", "", false, false, false, true)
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
	if !strings.Contains(b, "can't come up here gets its line too: assumed, and why") {
		t.Error("the brief doesn't name the word for a case that can't come up")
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
		"a tag file by an odd name":    {before: out + "tag-files: [tags.md]\n", do: "echo x > units/lift/tags.md", want: five},
		"no tag file, by that name":    {before: out, do: "echo x > units/lift/tags.md", want: "nil"},
		"it was a tag file":            {before: out + "tag-files: [a.mimic.json]\n", do: man(out) + "echo x > units/lift/a.mimic.json", want: five},
		"a tag file that isn't there":  {before: state + "tag-files: [gone.yaml]\n", do: "echo x > units/lift/a.mimic.json", want: "unknown"},
		"another unit than the output": {before: out, do: "echo x > units/overview/x.st", want: "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			e, s := svcSetup(t, c.do+"\necho '## Summary'; echo Done.; echo '## What moves'; cat <<'E'\n"+c.says+"\nE\n")
			e.ws.commits[e.ws.main].files["units/lift/nautilus.yaml"] = c.before
			for _, f := range []string{"tags.md", "a.mimic.json"} { // it is there already: only its name in tag-files makes it control
				if strings.Contains(c.before, f) {
					e.ws.commits[e.ws.main].files["units/lift/"+f] = "[]\n"
				}
			}
			id := e.create("x", "lift")
			e.step()
			r := e.want(id, store.Review)
			full, err := s.Get(e.ctx, front, id)
			if err != nil {
				t.Fatal(err)
			}
			d := full.Moves
			if d != nil && strings.Contains(c.says, "nothing moves") != (d.Nothing == "a comment") {
				t.Errorf("the reason is %q", d.Nothing)
			}
			if got := unsaid(d); got != c.want {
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

// unsaid is what a card's list lacks: its cases without an answer, "unknown", or "nil" for no list.
func unsaid(m *api.Moves) string {
	if m == nil {
		return "nil"
	}
	if m.Unknown {
		return "unknown"
	}
	var missing []string
	for _, l := range m.Lines {
		if l.How == "" {
			missing = append(missing, l.Case)
		}
	}
	return strings.Join(missing, ",")
}

// After a clean rebase the card has what the agent said before it, against the change as it
// is now: in review again, and once applied. An agent's later round answers anew.
func TestWhatMovesAfterARebase(t *testing.T) {
	const out, state = "tags:\n  - { name: Run, role: output }\n", "tags:\n  - { name: Run, role: state }\n"
	const says = "- signal lost | assumed | stops\n- power back | said | off\n- limit by hand | asked | stops\n- more demand | assumed | alarm"
	const five = "signal lost,power back,limit by hand,more demand,two at once"
	edit := "echo '(* x *)' >> units/lift/programs/main.st"
	for name, c := range map[string]struct {
		before, do, says string
		main             string            // the unit's manifest on main at the approval
		adds             map[string]string // what the rebase puts into the change
		was, want        string
	}{
		"the same change":            {before: out, do: edit, says: says, main: out + "# x\n", was: "two at once", want: "two at once"},
		"main got an output":         {before: state, do: edit, says: "- nothing moves | a comment", main: out, was: "unknown", want: five},
		"it takes in control":        {before: out, do: "echo x > units/lift/a.mimic.json", main: out + "# x\n", adds: map[string]string{"units/lift/x.st": "x"}, was: "nil", want: five},
		"control, and no word of it": {before: out, do: edit, main: out + "# x\n", was: five, want: five},
		"a screen only":              {before: out, do: "echo x > units/lift/a.mimic.json", main: out + "# x\n", was: "nil", want: "nil"},
	} {
		t.Run(name, func(t *testing.T) {
			e, s := svcSetup(t, `if echo "$BRIEF" | grep -q "a second round, please"; then echo "## Summary"; echo Again.; echo x >> units/lift/programs/main.st; else `+
				c.do+"\necho '## Summary'; echo Done.; echo '## What moves'; cat <<'E'\n"+c.says+"\nE\nfi\n")
			e.ws.commits[e.ws.main].files["units/lift/nautilus.yaml"] = c.before
			id := e.create("x", "lift")
			now := func(when, want string) {
				t.Helper()
				d, err := s.Get(e.ctx, front, id)
				if err != nil {
					t.Fatal(err)
				}
				if got := unsaid(d.Moves); got != want {
					t.Errorf("%s: got %q, want %q (%+v)", when, got, want, d.Moves)
				}
			}
			e.step()
			now("before", c.was)
			e.ws.commitOnMain(map[string]string{"units/lift/nautilus.yaml": c.main})
			e.ws.rebaseAdds = map[string]string{"units/overview/hmi/src/page.svelte": "<div>moved</div>\n"}
			maps.Copy(e.ws.rebaseAdds, c.adds)
			if err := e.approve(id); err != nil {
				t.Fatal(err)
			}
			e.step()
			if r := e.want(id, store.Review); r.Latest().Agent != CuttleAgent {
				t.Fatalf("no clean rebase: %+v", r.Latest())
			}
			now("in review again", c.want)
			if name == "the same change" { // an agent works on it once more, and says nothing
				e.comment(id, "a second round, please")
				e.step()
				e.want(id, store.Review)
				now("after another round", five)
				return
			}
			if err := e.approve(id); err != nil {
				t.Fatal(err)
			}
			e.step()
			e.want(id, store.Applied)
			now("applied", c.want)
		})
	}
}

// Cuttle's own revert has no list, also after a rebase.
func TestARevertSaysNothingOfWhatMoves(t *testing.T) {
	e := setup(t, editLift)
	e.ws.commits[e.ws.main].files["units/lift/nautilus.yaml"] = "tags: [{ name: Run, role: output }]\n"
	id := e.create("x", "lift")
	e.step()
	r := e.want(id, store.Review)
	if movesOf(r) == nil {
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
	if m := movesOf(r); m != nil {
		t.Errorf("a revert has %s", fmt.Sprint(m))
	}
	e.ws.commitOnMain(map[string]string{"units/lift/tests/main.test.st": "TEST 2\n"})
	if err := e.approve(rev.ID); err != nil {
		t.Fatal(err)
	}
	e.step()
	r = e.get(rev.ID)
	if r.Latest().Kind != store.RoundRebase {
		t.Fatalf("no rebase: %s, %+v", r.State, r.Latest())
	}
	if m := movesOf(r); m != nil {
		t.Errorf("a rebased revert has %s", fmt.Sprint(m))
	}
}
