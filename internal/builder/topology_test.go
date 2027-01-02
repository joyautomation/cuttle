package builder

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/system"
)

func parsed(t *testing.T, assign string) *system.System {
	t.Helper()
	names := "{name: a}, {name: b}, {name: c}"
	for _, n := range []string{"b", "c"} { // on: b2 is a version in which b has the name b2
		if strings.Contains(assign, "on: "+n+"2") {
			names = strings.Replace(names, "{name: "+n+"}", "{name: "+n+"2}", 1)
		}
	}
	s, err := system.Parse([]byte("version: 1\ninstances: [" + names + "]\nassign: [" + assign + "]\nroles: [{role: builder, on: a}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// topologyEnv has a request in review whose round, a whole one, changed system.yaml from
// before to after. homes are where main ever had the units.
func topologyEnv(t *testing.T, before, after string, signs bool, homes map[string]map[string]bool) (*env, *Service, string) {
	t.Helper()
	return topologyEnvOf(t, before, after, signs, false, true, homes)
}

// topologyEnvOf is topologyEnv with what the repo says of other instances, and with or without a git server.
func topologyEnvOf(t *testing.T, before, after string, signs, others, remote bool, homes map[string]map[string]bool) (*env, *Service, string) {
	t.Helper()
	e, s := svcSetup(t, "echo '# changed' >> system.yaml\necho '@cost 0.10'\n")
	if remote {
		fr := newFakeRemote()
		fr.signs, fr.noCI, e.b.Remote = signs, true, fr
	}
	e.ws.others = others
	was, is, from := parsed(t, before), parsed(t, after), e.ws.main
	e.b.Instance = "a"
	e.b.System = func(c string) (*system.System, error) {
		if c == from {
			return was, nil
		}
		return is, nil
	}
	e.ws.homes = homes
	id := e.create("change who runs what", "")
	e.step()
	e.want(id, store.Review)
	return e, s, id
}

// A change that puts a unit on an instance, while another one ever had it, can't be
// approved, and the card says what a person can do.
func TestAUnitDoesNotMoveBetweenInstances(t *testing.T) {
	for name, c := range map[string]struct {
		before, after string
		homes         map[string]map[string]bool
		signs         bool
		no            bool
	}{
		"moved":                     {"{unit: lift, on: b}", "{unit: lift, on: c}", map[string]map[string]bool{"lift": {"b": true, "c": true}}, true, true},
		"taken out before, now new": {"", "{unit: lift, on: c}", map[string]map[string]bool{"lift": {"b": true, "c": true}}, true, true},
		"back where it was":         {"", "{unit: lift, on: b}", map[string]map[string]bool{"lift": {"b": true}}, true, false},
		"new":                       {"", "{unit: lift, on: b}", map[string]map[string]bool{"lift": {"b": true}}, true, false},
		"moved long ago, stays":     {"{unit: lift, on: c}", "{unit: lift, on: c}, {unit: fan, on: b}", map[string]map[string]bool{"lift": {"b": true, "c": true}, "fan": {"b": true}}, true, false},
		// b2 can be the same machine: Reef can't know that.
		"renamed with its unit":  {"{unit: lift, on: b}", "{unit: lift, on: b2}", map[string]map[string]bool{"lift": {"b": true, "b2": true}}, true, true},
		"renamed without units":  {"{unit: lift, on: b}", "{unit: lift, on: b}, {unit: fan, on: c2}", map[string]map[string]bool{"lift": {"b": true}, "fan": {"c2": true}}, true, false},
		"by mistake, a new name": {"{unit: lift, on: b}", "{unit: lift-2, on: c}", map[string]map[string]bool{"lift": {"b": true}, "lift-2": {"c": true}}, true, false},
		"nobody can follow":      {"{unit: lift, on: b}", "{unit: lift, on: c}", map[string]map[string]bool{"lift": {"b": true, "c": true}}, false, false},
	} {
		moveCase(t, name, c.before, c.after, c.homes, c.signs, false, c.no)
		if c.no { // a builder that doesn't sign, while others may run: with a remote, and without one
			moveCase(t, name+", no key", c.before, c.after, c.homes, false, true, true)
		}
	}
}

func moveCase(t *testing.T, name, before, after string, homes map[string]map[string]bool, signs, others, no bool) {
	t.Helper()
	for _, remote := range []bool{true, false} {
		if signs && !remote {
			continue
		}
		e, s, id := topologyEnvOf(t, before, after, signs, others, remote, homes)
		card := e.get(id).Flags
		d, err := s.Get(e.ctx, front, id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Approve(e.ctx, front, id, approveBody(d))
		if no != (code(err) == api.CodeWrongState && strings.Contains(fmt.Sprint(err), "first take lift out of system.yaml, and only when it has ended on ")) || !no && err != nil {
			t.Errorf("%s, remote %v: approve: %v", name, remote, err)
		}
		if said := strings.Contains(fmt.Sprint(card), "This can't be merged: lift goes to ") && strings.Contains(fmt.Sprint(card), ", and it was on b, "); said != no {
			t.Errorf("%s, remote %v: the card: %+v", name, remote, card)
		}
	}
}

// Whether others may run can't be read: nothing that changes system.yaml merges.
func TestAMoveWaitsWhileOthersCannotBeRead(t *testing.T) {
	e, s, id := topologyEnv(t, "{unit: lift, on: b}", "{unit: lift, on: c}", false, nil)
	e.ws.othersErr = errors.New("git is broken")
	d, err := s.Get(e.ctx, front, id)
	if err == nil {
		_, err = s.Approve(e.ctx, front, id, approveBody(d))
	}
	if err == nil || !strings.Contains(err.Error(), "git is broken") {
		t.Errorf("%v", err)
	}
}

// Without a key nobody can follow, so a newer version of system.yaml waits for no instance: only moves are refused.
func TestANewerSystemDoesNotWaitWithoutAKey(t *testing.T) {
	for _, signs := range []bool{true, false} {
		e, _, _ := topologyEnvOf(t, "{unit: lift, on: b}", "{unit: lift, on: b}", signs, true, true, nil)
		one, two := parsed(t, "{unit: lift, on: b}"), parsed(t, "{unit: lift, on: b}")
		two.Version = one.Version + 1
		e.b.System = func(c string) (*system.System, error) {
			if c == "base" {
				return one, nil
			}
			return two, nil
		}
		if why, err := e.b.cantFollow(e.ctx, "base", "next"); err != nil || strings.Contains(why, "goes to version") != signs {
			t.Errorf("signs %v: %q %v", signs, why, err)
		}
	}
}

// An approval from before the rule, or one that main changed under, doesn't merge it.
func TestAMoveNeverMerges(t *testing.T) {
	e, _, id := topologyEnv(t, "{unit: lift, on: b}", "{unit: lift, on: c}", true, nil)
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.ws.homes = map[string]map[string]bool{"lift": {"b": true, "c": true}}
	e.steps()
	if r := e.want(id, store.Review); r.Merge != "" || r.Decision != nil || !strings.Contains(fmt.Sprint(r.Flags), "not merged: lift goes to c") {
		t.Errorf("merge %q, flags %+v", r.Merge, r.Flags)
	}
}

// Before the approval the card names each unit that stops, and where, in red.
func TestTheCardSaysWhichUnitsStop(t *testing.T) {
	e, _, id := topologyEnv(t, "{unit: fan, on: a}, {unit: lift, on: b}, {unit: pump, on: c}", "{unit: pump, on: c}", true, nil)
	for _, f := range e.get(id).Flags {
		if f.Kind == store.FlagSystem {
			if f.Severity != store.Red || !strings.Contains(f.Detail, "THESE UNITS STOP: fan on a, lift on b") || strings.Contains(f.Detail, "pump") {
				t.Errorf("%+v", f)
			}
			return
		}
	}
	t.Errorf("no flag: %+v", e.get(id).Flags)
}

// What is new in system.yaml is named with its instance, and the flag stays red. A unit that moves isn't new.
func TestTheCardSaysWhatIsNewOnAnInstance(t *testing.T) {
	many := func(n int) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("{unit: u%02d, on: a}", i))
		}
		return strings.Join(out, ", ")
	}
	stops := strings.NewReplacer("{unit: ", "", ", on:", " on", "}", "").Replace(many(20))
	for name, c := range map[string]struct{ before, after, want string }{
		"one":            {"{unit: lift, on: a}", "{unit: lift, on: a}, {unit: tank, on: b}", `system.yaml changed: a topology change. New in it: "tank" on "b"`},
		"one, one stops": {"{unit: lift, on: a}", "{unit: tank, on: b}", `system.yaml changed: a topology change. THESE UNITS STOP: lift on a. New in it: "tank" on "b"`},
		"none":           {"{unit: lift, on: a}", "{unit: lift, on: a}", "system.yaml changed: a topology change"},
		"many":           {"", many(22), `"u19" on "a" and 2 more`},
		"new, many stop": {many(22), "{unit: tank, on: b}", `THESE UNITS STOP: ` + stops + ` and 2 more. New in it: "tank" on "b"`},
	} {
		e, _, id := topologyEnv(t, c.before, c.after, true, nil)
		var fl []store.Flag
		for _, f := range e.get(id).Flags {
			if f.Kind == store.FlagSystem {
				fl = append(fl, f)
			}
		}
		if len(fl) != 1 || fl[0].Severity != store.Red || !strings.HasSuffix(fl[0].Detail, c.want) {
			t.Errorf("%s: %+v", name, fl)
		}
	}
	was, is := parsed(t, "{unit: lift, on: b}"), parsed(t, "{unit: lift, on: c}")
	if got := newlyOn(was, is); len(got) != 0 {
		t.Errorf("a unit that moves is not new: %q", got)
	}
}

// A rebase after which other units stop is one that nobody approved.
func TestARebaseThatStopsOthersIsLookedAtAgain(t *testing.T) {
	x := store.Request{Rounds: []store.Round{{N: 1}, {N: 2}}, Decision: &store.Decision{Round: 1}}
	paths := []string{"system.yaml"}
	x.Flags = withTopology(Flags(x, paths, Ingested{}, store.Round{}, nil), "THESE UNITS STOP: a on b")
	for topo, moved := range map[string]bool{"THESE UNITS STOP: a on b": false, "THESE UNITS STOP: c on b": true, "": true} {
		if got := flagged(rebaseFlags(x, paths, nil, nil, nil, nil, topo, nil, store.Round{}, paths), store.FlagRebaseMoved); got != moved {
			t.Errorf("%q: moved %v", topo, got)
		}
	}
}

// With other instances that follow, a revert goes onto the plant ahead of the push only when
// it is about this instance's units alone.
func TestARevertAheadStaysOnThisInstance(t *testing.T) {
	for name, c := range map[string]struct {
		before, after string
		signs, others bool
		why           string
	}{
		"its own unit":               {"{unit: lift, on: a}", "{unit: lift, on: a}", true, false, ""},
		"another's unit":             {"{unit: lift, on: b}", "{unit: lift, on: b}", true, false, "it changes lift, which b runs"},
		"another's, nobody can hear": {"{unit: lift, on: b}", "{unit: lift, on: b}", false, false, ""},
		"another's, no key":          {"{unit: lift, on: b}", "{unit: lift, on: b}", false, true, "it changes lift, which b runs"},
		"its own, no key":            {"{unit: lift, on: a}", "{unit: lift, on: a}", false, true, ""},
		"who runs what":              {"{unit: lift, on: a}", "{unit: lift, on: a}, {unit: fan, on: b}", true, false, "which instance runs which unit"},
	} {
		e := aheadCase(t, "checkmain")
		e.fr.signs, e.ws.others = c.signs, c.others
		was, is := parsed(t, c.before), parsed(t, c.after)
		base := e.get(e.rv).Base
		e.b.Instance = "a"
		e.b.System = func(commit string) (*system.System, error) {
			if commit == base {
				return was, nil
			}
			return is, nil
		}
		err := e.click(e.rv)
		if c.why == "" && err != nil || c.why != "" && (err == nil || !strings.Contains(err.Error(), c.why)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A revert never moves a unit, and the card says so before anybody approves it. One that only adds or takes off a unit goes on.
func TestARevertDoesNotMoveAUnit(t *testing.T) {
	all := map[string]map[string]bool{"lift": {"b": true, "c": true}}
	for name, c := range map[string]struct {
		before, after string
		homes         map[string]map[string]bool
		others        bool
		want          string
	}{
		"of a move":              {"{unit: lift, on: c}", "{unit: lift, on: b}", all, true, "If it must run on b, do it in two changes: first take lift out of system.yaml, and only when it has ended on c, put it on b with a new name"},
		"whatever the homes say": {"{unit: lift, on: c}", "{unit: lift, on: b}", nil, true, "it puts lift back on b, and c has it now"},
		"of a unit put on":       {"{unit: lift, on: c}", "", nil, true, ""},
		"of a unit taken off":    {"", "{unit: lift, on: c}", map[string]map[string]bool{"lift": {"c": true}}, true, ""},
		"taken off, then moved":  {"", "{unit: lift, on: b}", all, true, "first take lift out of system.yaml, and only when it has ended on c, put it on b with a new name"},
		"one instance, renamed":  {"{unit: lift, on: c}", "{unit: lift, on: b}", all, false, ""},
	} {
		e, _, _ := topologyEnvOf(t, c.before, c.after, c.others, c.others, true, c.homes)
		was, is := parsed(t, c.before), parsed(t, c.after)
		e.b.System = func(v string) (*system.System, error) {
			if v == "base" {
				return was, nil
			}
			return is, nil
		}
		r := store.Request{RevertOf: store.Reverts("20270101-000000-aaaa")}
		why, err := e.b.cantMerge(e.ctx, r, "base", "next")
		if err != nil || c.want == "" && why != "" || !strings.Contains(why, c.want) {
			t.Errorf("%s: %q %v, want %q", name, why, err, c.want)
		}
		card, err := e.b.topology(e.ctx, r, "base", "next", []string{"system.yaml"})
		if err != nil || strings.Contains(card, "can't be merged") != (c.want != "") || !strings.Contains(card, c.want) {
			t.Errorf("%s: the card says %q %v", name, card, err)
		}
	}
}

// The approval and the last look before the merge refuse it too, whatever the card said.
func TestARevertThatMovesAUnitIsNotApprovedOrMerged(t *testing.T) {
	// No homes, so that nothing else refuses it.
	e, s, id := topologyEnvOf(t, "{unit: lift, on: c}", "{unit: lift, on: b}", true, true, true, nil)
	reverts := func(of store.RevertList) {
		t.Helper()
		if _, err := e.st.Update(id, func(r *store.Request) error { r.RevertOf = of; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	approve := func() error {
		d, err := s.Get(e.ctx, front, id)
		if err == nil {
			_, err = s.Approve(e.ctx, front, id, approveBody(d))
		}
		return err
	}
	reverts(store.Reverts("20270101-000000-aaaa"))
	if err := approve(); code(err) != api.CodeWrongState || !strings.Contains(fmt.Sprint(err), "a revert can't move a unit") {
		t.Errorf("approve: %v", err)
	}
	reverts("")
	if err := approve(); err != nil {
		t.Fatal(err)
	}
	if back, err := e.b.notToMerge(e.ctx, e.get(id)); back || err != nil {
		t.Errorf("no revert: back %v, %v", back, err)
	}
	reverts(store.Reverts("20270101-000000-aaaa"))
	if back, err := e.b.notToMerge(e.ctx, e.get(id)); !back || err != nil {
		t.Errorf("before the merge: back %v, %v", back, err)
	}
	e.want(id, store.Review)
}
