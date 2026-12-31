package builder

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

func TestFound(t *testing.T) {
	const text = "A tank, 5 m high.\n\tIt drains 25  L/s, from 4.5 m to 0-3 m; at -7 °C, 1,200 l, 80 m³, 9 m/s, level_2 and .6 bar."
	for words, want := range map[string]bool{
		"5 m high": true, "5 M\u00a0HIGH.": true, "It drains 25 L/s": true, "25 L/s": true, "4.5 m": true, "3 m": true, "-7 °C": true, "1,200 l": true, "80 m³": true, "a tank": true, "high. It": true,
		"": false, "5 m to": false, ".5 m to": false, "7 °C": false, "200 l": false, "1": false, "80 m": false, "9 m": false, "tan": false, "ank": false, "level": false, "6 bar": false, "6 m high": false, "m high it": false,
	} {
		if got := found(squeezed(text), squeezed(words)); got != want {
			t.Errorf("%q: %v", words, got)
		}
	}
	if !found(squeezed("15 m or 5 m"), "5 m") {
		t.Error("only the first place was looked at")
	}
}

// sourceLines is one line for each source of each value.
func sourceLines(units []api.StandsOn) (out []string) {
	for _, u := range units {
		for _, v := range u.Values {
			for _, s := range v.Sources {
				l := u.Unit + " " + v.Kind + " " + v.Name
				if len(s.Keys) > 0 {
					l += "[" + strings.Join(s.Keys, ",") + "]"
				}
				out = append(out, strings.TrimRight(l+" "+strings.Join([]string{s.From, s.Place, s.Plan, s.Why, s.Words}, "/"), "/ "))
			}
		}
	}
	return out
}

func TestSources(t *testing.T) {
	const manifest = "alarms: { defaults: { priority: low }, rules: [{ match: { type: P }, priority: low }], defs: [{ id: High, tag: High, on-delay: 5s }, { id: 'a:b', tag: B }] }\n" +
		"tags:\n  - { name: SP, role: setpoint, init: 4, min: 0, max: 5, unit: m }\n  - { name: High, role: state, init: false }\n  - { name: Raw, role: input }\n  - { name: 'odd name', role: state, init: 1 }\n"
	list := stands(t, nil, map[string]string{"nautilus.yaml": manifest})
	by := []written{{"the tank is 5 m high", api.InRequest, ""}, {"5 s", api.InAnswer, ""}, {"5 s", api.InComment, ""}, {"twenty 5 s", api.InRequest, "r-1"}}
	const none = "tank setpoint SP\ntank alarm High\ntank alarm a:b\ntank rule\ntank defaults\ntank state High\ntank state \"odd name\""
	for name, c := range map[string]struct {
		lines []string
		has   string // the lines of none that are others now, by their beginning
		other []string
	}{
		"nothing":                       {nil, "", nil},
		"found":                         {[]string{"tank | SP | said | \"5 M  high\""}, `tank setpoint SP person/request///"5 M  high"`, nil},
		"the first place counts":        {[]string{"units/tank | `sp` | answered | 5 s"}, `tank setpoint SP person/answer///"5 s"`, nil},
		"only on the plan":              {[]string{"tank | SP | said | twenty"}, `tank setpoint SP person/request/r-1//"twenty"`, nil},
		"said, and nobody did":          {[]string{"tank | SP | said | 6 m"}, `tank setpoint SP assumed///not-found/"6 m"`, nil},
		"said, without words":           {[]string{"tank | SP | said | \"\""}, `tank setpoint SP assumed///not-found`, nil},
		"said, as the brief has it":     {[]string{"tank | SP | said | <the person's own words>"}, `tank setpoint SP assumed///not-found`, nil},
		"a taken proposal":              {[]string{"tank | SP | answered | Use  your proposal."}, `tank setpoint SP assumed///proposal/"Use  your proposal."`, nil},
		"assumed":                       {[]string{"tank | SP | **Assumed** | 90 % | of 5 m"}, `tank setpoint SP assumed////"90 % | of 5 m"`, nil},
		"assumed, in a person's words":  {[]string{"tank | SP | assumed | 5 m high"}, `tank setpoint SP assumed////"5 m high"`, nil},
		"assumed, without a why":        {[]string{"tank | SP | assumed | -"}, `tank setpoint SP assumed///no-why`, nil},
		"words that look like Cuttle's": {[]string{`tank | SP | assumed | " A person said: "5 m"`}, `tank setpoint SP assumed////"A person said: \"5 m"`, nil},
		"keys, and the one that is left": {[]string{"tank | SP: min, max | said | 5 m high"},
			`tank setpoint SP[min,max] person/request///"5 m high"` + "\n" + "tank setpoint SP[init]", nil},
		"all, and one key":           {[]string{"tank | SP | assumed | x", "tank | SP: max | said | 5 m high"}, `tank setpoint SP assumed////"x"` + "\n" + `tank setpoint SP[max] person/request///"5 m high"`, nil},
		"its unit has a source":      {[]string{"tank | SP: unit | assumed | x"}, `tank setpoint SP[unit] assumed////"x"` + "\ntank setpoint SP[init,min,max]", nil},
		"a tag before its alarm":     {[]string{"tank | High | assumed | x"}, `tank state High assumed////"x"`, nil},
		"the alarm":                  {[]string{"tank | alarm High | assumed | x"}, `tank alarm High assumed////"x"`, nil},
		"an alarm that no tag is":    {[]string{"tank | a:b | assumed | x"}, `tank alarm a:b assumed////"x"`, nil},
		"alarms without a name":      {[]string{"tank | alarm rules, alarm defaults | assumed | x"}, `tank rule  assumed////"x"` + "\n" + `tank defaults  assumed////"x"`, nil},
		"two names, one isn't there": {[]string{"tank | SP, Gone | assumed | x"}, `tank setpoint SP assumed////"x"`, []string{`"tank | Gone | assumed | x"`}},
		"a key that isn't there":     {[]string{"tank | SP: desc | assumed | x"}, "", []string{`"tank | SP: desc | assumed | x"`}},
		"lines that fit nothing": {[]string{"pump | SP | assumed | x", "tank | SP | guessed | x", "SP is assumed", "tank | | assumed | x"}, "",
			[]string{`"pump | SP | assumed | x"`, `"tank | SP | guessed | x"`, `"SP is assumed"`, `"tank |  | assumed | x"`}},
	} {
		// by is of this one list; its names are made as a card's are.
		l := standsList{units: list, names: namesFor(t, manifest)}
		was, _ := json.Marshal(l.units) //nolint:errcheck // plain
		got, other := l.withSources(c.lines, by)
		want := strings.Split(none, "\n")
		if c.has != "" {
			for _, h := range strings.Split(c.has, "\n") {
				head, _, _ := strings.Cut(h, "[")
				for _, n := range []string{"tank setpoint SP", "tank alarm High", "tank alarm a:b", "tank rule", "tank defaults", "tank state High"} {
					if strings.HasPrefix(head, n) {
						want = slices.DeleteFunc(want, func(s string) bool { return s == n })
					}
				}
			}
			want = append(want, strings.Split(c.has, "\n")...)
		}
		lines := sourceLines(got)
		slices.Sort(lines)
		slices.Sort(want)
		if !slices.Equal(lines, want) || !slices.Equal(other, c.other) {
			t.Errorf("%s:\n%s\nwant\n%s\nother %q", name, strings.Join(lines, "\n"), strings.Join(want, "\n"), other)
		}
		if now, _ := json.Marshal(l.units); string(now) != string(was) { //nolint:errcheck // plain
			t.Errorf("%s: the list that is kept has changed", name)
		}
	}
	// A value that is gone needs none, and the agent can't fill the card.
	l := standsList{units: list, names: namesFor(t, manifest)}
	l.units[0].Values[0].Is = api.Deleted
	var lines []string
	for i := range 40 {
		lines = append(lines, fmt.Sprintf("tank | High | assumed | w%d", i), fmt.Sprintf("x%d %s", i, strings.Repeat("y", 900)))
	}
	got, other := l.withSources(lines, nil)
	if s := got[0].Values[0]; s.Sources != nil {
		t.Errorf("a value that is gone: %+v", s)
	}
	i := slices.IndexFunc(got[0].Values, func(v api.StandsValue) bool { return v.Name == "High" && v.Kind == "state" })
	if n := len(got[0].Values[i].Sources); n != maxRowSources || len(other) != maxSourceOther+1 || other[maxSourceOther] != fmt.Sprintf("and %d more", 80-maxRowSources-maxSourceOther) || len(other[0]) > 250 {
		t.Errorf("%d sources, %d others: %q", n, len(other), other)
	}
}

func namesFor(t *testing.T, manifest string) [][]standsName {
	t.Helper()
	w := newMemWS(map[string]string{"system.yaml": "x"})
	to := w.put("", map[string]string{"units/tank/nautilus.yaml": manifest}, "", nil)
	diff, err := w.Diff(t.Context(), w.main, to)
	if err != nil {
		t.Fatal(err)
	}
	l, err := (&Builder{WS: w}).standsOn(t.Context(), w.main, to, diff)
	if err != nil {
		t.Fatal(err)
	}
	return l.names
}

// Only what a person wrote, before the round, is looked at.
func TestPersonWrote(t *testing.T) {
	full := store.Request{Text: "the text", Answers: []store.Answer{{Round: 1, Q: "a question", A: "Use your proposal. But one pump"}, {Round: 1, A: "by an agent", Via: "laptop"}, {Round: 3, A: "a late answer"}},
		Comments: []store.Comment{{Round: 2, Text: "a comment"}, {Round: 2, Text: "an agent's", Via: "laptop"}, {Round: 3, Text: "a late one"}}}
	const rest = "answer:|answer:. but one pump|comment:a comment"
	for name, c := range map[string]struct {
		do   func(*store.Request)
		not  bool
		want string
	}{
		"a person's":             {func(*store.Request) {}, false, "request:the text|" + rest},
		"a step's text":          {func(*store.Request) {}, true, rest},
		"filed by an agent":      {func(r *store.Request) { r.Via = "laptop" }, false, rest},
		"filed by a service":     {func(r *store.Request) { r.Service = "reef" }, false, rest},
		"a revert":               {func(r *store.Request) { r.RevertOf = "r-1" }, false, rest},
		"picked up by a person":  {func(r *store.Request) { r.Service, r.PickedBy, r.PickupText = "reef", "ann", "My words" }, false, "request:my words|" + rest},
		"the button of the card": {func(r *store.Request) { r.Answers[0].A = "Use your proposal." }, false, "request:the text|answer:|answer:.|comment:a comment"},
	} {
		r := full
		r.Answers = slices.Clone(full.Answers)
		c.do(&r)
		var got []string
		for _, w := range personWrote(r, 3, c.not, "") {
			got = append(got, w.place+":"+strings.TrimSpace(w.text))
		}
		if strings.Join(got, "|") != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestPlanOf(t *testing.T) {
	wish := store.Request{ID: "r-1", Plan: &store.Plan{By: "ann", Steps: []store.PlanStep{{Text: "one", Request: "r-2"}, {Text: "two", Request: "r-4", Earlier: []string{"r-3"}}}}}
	all := []store.Request{{ID: "r-0"}, wish}
	mark := func(w string, n int) *store.OfPlan { return &store.OfPlan{Wish: w, Step: n, Of: 2} }
	for name, c := range map[string]struct {
		r          store.Request
		wish, step bool
	}{
		"a step":                            {store.Request{ID: "r-2", OfPlan: mark("r-1", 1)}, true, true},
		"one that ended before":             {store.Request{ID: "r-3", OfPlan: mark("r-1", 2)}, true, true},
		"a step that lost its mark":         {store.Request{ID: "r-2", Text: "one", By: "ann"}, true, true},
		"the plan has it, and it differs":   {store.Request{ID: "r-2", Text: "else", By: "ann"}, false, true},
		"it says so, and the plan doesn't":  {store.Request{ID: "r-9", OfPlan: mark("r-1", 1)}, false, true},
		"it names another plan than has it": {store.Request{ID: "r-2", OfPlan: mark("r-0", 1)}, false, true},
		"no step":                           {store.Request{ID: "r-9", Text: "one", By: "ann"}, false, false},
	} {
		w, step := planOf(all, c.r)
		if (w != nil) != c.wish || step != c.step || w != nil && w.ID != "r-1" {
			t.Errorf("%s: %v, %v", name, w, step)
		}
	}
}

func TestParseSources(t *testing.T) {
	f := ParseFinal("## Summary\nx\n## Where values come from\n- tank | SP | assumed | why\n\n* b\n")
	if !slices.Equal(f.Sources, []string{"tank | SP | assumed | why", "b"}) || f.SourcesCut {
		t.Errorf("%+v", f)
	}
	if f := ParseFinal("done"); f.Sources == nil || len(f.Sources) != 0 {
		t.Errorf("an agent that says nothing: %#v", f.Sources)
	}
	if f := ParseFinal("## Where values come from\n" + strings.Repeat("- x\n", maxSourceLines+1)); len(f.Sources) != maxSourceLines || !f.SourcesCut {
		t.Errorf("%d lines, cut %v", len(f.Sources), f.SourcesCut)
	}
	if f := ParseFinal("## Where values come from\n- x\n" + strings.Repeat("y", maxFinal)); !f.SourcesCut {
		t.Error("a message that is too long")
	}
	// A record from before has the same bytes, and one that says nothing isn't one from before.
	for want, f := range map[bool]store.FinalMessage{false: {}, true: *ParseFinal("done")} {
		b, err := json.Marshal(f)
		if err != nil || strings.Contains(string(b), `"sources"`) != want {
			t.Errorf("%s, %v", b, err)
		}
	}
	r := store.Request{ID: "r-20261209-0001", Text: "do it", Rounds: []store.Round{{N: 1, Kind: store.RoundFirst}}}
	b := Brief(r, r.Rounds[0], "", "", false, false, false)
	for _, how := range []string{store.MoveSaid, sourceAnswered, store.MoveAssumed} {
		if !strings.Contains(b, "\n- <unit> | <name> | "+how+" | <") {
			t.Errorf("the brief doesn't name %q", how)
		}
	}
	if !strings.Contains(b, "## What moves, ## Where values come from.") {
		t.Error("the brief doesn't have it last")
	}
}

// From the agent's message to the card, also after a clean rebase; it changes nothing of what is approved.
func TestSourcesOnTheCard(t *testing.T) {
	const manifest = "units/lift/nautilus.yaml"
	e := setup(t, "printf 'tags:\\n  - { name: SP, role: setpoint, init: 5 }\\n  - { name: B, role: state, init: 1 }\\n' > "+manifest+
		"\necho '## Summary'; echo done; echo '## Where values come from'; echo '- lift | SP | said | five metres'; echo '- lift | Gain | assumed | x'\n")
	e.ws.commitOnMain(map[string]string{manifest: "name: lift\n"})
	id := e.create("Make it five metres.", "lift")
	e.step()
	e.want(id, store.Review)
	s := &Service{Store: e.st, Builder: e.b, Logf: t.Logf}
	look := func(when string, want ...string) {
		t.Helper()
		d, err := s.Get(e.ctx, front, id)
		if err != nil || !slices.Equal(sourceLines(d.StandsOn), want) {
			t.Fatalf("%s: %q, %v", when, sourceLines(d.StandsOn), err)
		}
		if other := len(d.SourcesOther) == 1; other != (len(want) > 0) || d.SourcesCut {
			t.Errorf("%s: other %q", when, d.SourcesOther)
		}
	}
	all := []string{`lift setpoint SP person/request///"five metres"`, "lift state B"}
	look("in review", all...)
	look("once more", all...)
	set := func(f func(*store.Request)) {
		t.Helper()
		if _, err := e.st.Update(id, func(x *store.Request) error { f(x); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	var final *store.FinalMessage
	set(func(x *store.Request) { final = x.Latest().Final; x.Latest().Final = nil })
	d, err := s.Get(e.ctx, front, id)
	if got := sourceLines(d.StandsOn); err != nil || !slices.Equal(got, []string{"lift setpoint SP", "lift state B"}) {
		t.Errorf("a round without a message: %q, %v", got, err)
	}
	set(func(x *store.Request) { old := *final; old.Sources = nil; x.Latest().Final = &old })
	look("from before agents were asked")
	set(func(x *store.Request) { x.Latest().Final, x.Latest().Kind = final, store.RoundRevert })
	look("a revert")
	set(func(x *store.Request) { x.Latest().Kind = store.RoundFirst; x.Via = "laptop" })
	look("filed by an agent", `lift setpoint SP assumed///not-found/"five metres"`, "lift state B")
	set(func(x *store.Request) { x.Via = "" })
	// A round after it that brought no change: the card still shows this one's, and what it could quote.
	set(func(x *store.Request) {
		x.Comments = append(x.Comments, store.Comment{Round: 1, By: "ann", Text: "and B is one"})
		x.Rounds = append(x.Rounds, store.Round{N: 2, Kind: store.RoundComment, Final: &store.FinalMessage{Sources: []string{"lift | B | said | B is one"}}})
	})
	look("after a round of questions", all...)
	set(func(x *store.Request) { x.Comments, x.Rounds = x.Comments[:len(x.Comments)-1], x.Rounds[:1] })
	e.ws.commitOnMain(map[string]string{"units/lift/x.st": "1"})
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step()
	if r := e.want(id, store.Applied); r.Latest().Kind != store.RoundRebase {
		t.Fatalf("%+v", r.Latest())
	}
	look("after a clean rebase", all...)
}

// A step's own text is an agent's. What a person wrote on the plan's request counts, and the card says where it is;
// words on the step itself come first.
func TestSourcesOfAPlansStep(t *testing.T) {
	st, err := store.OpenState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := &Service{Store: st, Logf: t.Logf}
	const step = "r-20261230-0002"
	wish := store.Request{ID: "r-20261230-0001", Title: "x", Text: "a tank of 80 m³", By: "ann", State: store.Queued, Answers: []store.Answer{{Round: 1, A: "5 m high"}, {Round: 1, A: "Use your proposal."}},
		Comments: []store.Comment{{Round: 2, Text: "blue"}, {Round: 3, Text: "too late"}}, Plan: &store.Plan{By: "ann", Round: 3, Steps: []store.PlanStep{{Text: "Build 80 m³, 5 m high, 25 L/s", Request: step}}}}
	other := store.Request{ID: "r-20261230-0003", Title: "y", Text: "25 L/s", By: "ann", State: store.Queued}
	r := store.Request{ID: step, Title: "z", Text: wish.Plan.Steps[0].Text, By: "ann", State: store.Queued, OfPlan: &store.OfPlan{Wish: wish.ID, Step: 1, Of: 1}}
	for _, x := range []*store.Request{&wish, &other, &r} {
		x.Normalize()
		if err := st.Create(*x); err != nil {
			t.Fatal(err)
		}
	}
	const manifest = "tags: [{ name: SP, role: setpoint, init: 1 }]"
	l := standsList{units: stands(t, nil, map[string]string{"nautilus.yaml": manifest}), names: namesFor(t, manifest)}
	look := func(words, want string) {
		t.Helper()
		r.Rounds = []store.Round{{N: 2, Kind: store.RoundAnswers, Commit: "c", Final: &store.FinalMessage{Sources: []string{"tank | SP | said | " + words}}}}
		units, _, _ := s.sources(r, l)
		if got := sourceLines(units); !slices.Equal(got, []string{"tank setpoint SP " + want + `"` + words + `"`}) {
			t.Errorf("%s: %q", words, got)
		}
	}
	look("80 m³", "person/request/"+wish.ID+"//")
	look("5 m high", "person/answer/"+wish.ID+"//")
	look("blue", "person/comment/"+wish.ID+"//")
	look("too late", "assumed///not-found/")
	look("25 L/s", "assumed///not-found/") // of the step's text, and of a request that has nothing to do with it
	look("use your proposal", "assumed///proposal/")
	r.Answers = []store.Answer{{Round: 1, A: "yes, 80 m³"}}
	look("80 m³", "person/answer///")
}
