package builder

import (
	"fmt"
	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/system"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/store"
)

const readsWell = "reads:\n  - from: well\n    prefix: W\n    tags: [{ tag: Level, type: LREAL }]\n"

// The gate gets what main's units read of each other when either tree has a link, and main's
// files for as long as it runs.
func TestTheGateGetsTheLinksOfMain(t *testing.T) {
	const well = "name: well\ntags:\n  - { name: Level, role: state }\n"
	with := map[string]string{"units/well/nautilus.yaml": well, "units/lift/nautilus.yaml": "name: lift\n", "units/lift/links.yaml": readsWell}
	for name, c := range map[string]struct {
		main  map[string]string
		agent string
		reads int // of main; -1: nobody asked
	}{
		"no link anywhere":     {nil, editLift, -1},
		"main has one":         {with, editLift, 1},
		"the change brings it": {map[string]string{"units/well/nautilus.yaml": well}, "printf 'reads: []\\n' > units/lift/links.yaml", 0},
		"the change takes it":  {with, "rm units/lift/links.yaml", 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t, c.agent)
			head, _ := e.ws.Head(e.ctx)
			maps.Copy(e.ws.commits[head].files, c.main)
			var base string
			e.gate.says = func(s GateSpec) []store.GateStep {
				base = s.Base
				switch {
				case c.reads < 0:
					if s.Links != nil || s.Base != "" {
						t.Errorf("%+v, %q", s.Links, s.Base)
					}
				case s.Links == nil:
					t.Error("nothing of main")
				default:
					if len(s.Links.Files) != c.reads || !slices.Equal(s.Links.Tags["well"], []string{"Level"}) {
						t.Errorf("%+v", s.Links)
					}
					if b, err := os.ReadFile(filepath.Join(s.Base, "units/well/nautilus.yaml")); err != nil || string(b) != well {
						t.Errorf("main's files: %q, %v", b, err)
					}
				}
				return []store.GateStep{{Step: store.StepCuttleCheck, OK: true, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}}
			}
			id := e.create("a link", "lift")
			for i := 0; i < 5 && e.get(id).State != store.Review; i++ {
				e.step()
			}
			e.want(id, store.Review)
			if _, err := os.Stat(base); base != "" && !os.IsNotExist(err) {
				t.Errorf("main's files are left: %v", err)
			}
		})
	}
}

// cutGate is a check that passes and says which links the revert leaves broken.
func cutGate(links ...string) []store.GateStep {
	s := store.GateStep{Step: store.StepCuttleCheck, OK: true, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}
	for _, l := range links {
		s.Diagnostics = append(s.Diagnostics, store.Diagnostic{Severity: store.SevWarning, ID: system.IDLinksCut, Message: l})
	}
	return []store.GateStep{s}
}

// A revert that leaves a link broken isn't held up, and isn't approved without a word about it.
func TestARevertWithABrokenLinkIsAccepted(t *testing.T) {
	if store.LinksCut != system.IDLinksCut {
		t.Fatal("two IDs for one thing")
	}
	const a, b = "units/scada: it reads Level of well-1", "units/scada: it reads Flow of well-1"
	e, s, _, rv := overrideEnv(t, cutGate(a))
	d := e.detail(s, rv)
	if d.Override == nil || d.Override.Hash == "" || d.Override.Blocked != "" || len(d.Override.Failed) > 0 || !slices.Equal(d.Override.CutLinks, []string{a}) {
		t.Fatalf("the card: %+v", d.Override)
	}
	r := e.get(rv)
	if !hasFlag(r, store.FlagLinksCut) || hasFlag(r, store.FlagGateFailed) || !strings.Contains(fmt.Sprint(r.Flags), a) {
		t.Errorf("flags: %+v", r.Flags)
	}
	body := approveBody(d)
	body.Override = ""
	if _, err := s.Approve(e.ctx, front, rv, body); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "links between units") {
		t.Errorf("approved without a word about it: %v", err)
	}
	body.Override = strings.Repeat("0", 64)
	if _, err := s.Approve(e.ctx, front, rv, body); code(err) != api.CodeStaleRound {
		t.Errorf("approved with another result: %v", err)
	}
	_, err := s.Approve(e.ctx, front, rv, approveBody(d))
	e.ok(err)
	// Main moves, and now another link breaks too: the person looks again.
	e.ws.commitOnMain(map[string]string{"units/overview/hmi/src/page.svelte": "<div>new</div>\n"})
	e.says(cutGate(a, b))
	e.one()
	r = e.want(rv, store.Review)
	if r.Decision != nil || !strings.Contains(fmt.Sprint(r.Flags), b) {
		t.Errorf("after main moved: %+v %+v", r.Decision, r.Flags)
	}
	_, err = s.Approve(e.ctx, front, rv, approveBody(e.detail(s, rv)))
	e.ok(err)
	// It moves again, and the same links are broken: that was accepted.
	e.ws.commitOnMain(map[string]string{"units/overview/hmi/src/page.svelte": "<div>newer</div>\n"})
	e.one()
	if r = e.want(rv, store.Applied); r.Decision.Overrode != nil {
		t.Errorf("it says that checks failed: %+v", r.Decision.Overrode)
	}
}

// Neither what naut is now nor what became of the undone change stands against accepting a broken
// link, as for any approval of passed checks. Only a person on the front is offered it.
func TestNothingElseHoldsUpABrokenLink(t *testing.T) {
	const a = "units/scada: it reads Level of well-1"
	for what, twist := range map[string]func(e *orderEnv, s *Service, target string){
		"another naut": func(_ *orderEnv, s *Service, _ string) { s.NautMoved, s.NautNow = nautSays(api.NautChanged) },
		"no plain undo": func(e *orderEnv, _ *Service, target string) {
			_, err := e.st.Update(target, func(x *store.Request) error { x.Merge = e.ws.commits[x.Merge].parent; return nil })
			e.ok(err)
		},
	} {
		e, s, target, rv := overrideEnv(t, cutGate(a))
		twist(e, s, target)
		d := e.detail(s, rv)
		if d.Override == nil || d.Override.Hash == "" || d.Override.Blocked != "" {
			t.Fatalf("%s, the card: %+v", what, d.Override)
		}
		for who, c := range map[string]api.Caller{"an agent": agent, "nobody": {From: authz.Front}} {
			if x, err := s.Get(e.ctx, c, rv); err != nil || x.Override != nil {
				t.Errorf("%s is offered it: %v %+v", who, err, x.Override)
			}
			if _, err := s.Approve(e.ctx, c, rv, approveBody(d)); err == nil {
				t.Errorf("%s approved it", who)
			}
		}
		_, err := s.Approve(e.ctx, front, rv, approveBody(d))
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	// With failed checks beside it, one step takes both, and names both.
	e, s, _, rv := overrideEnv(t, append(ruleFailed(testFailed), cutGate(a)...))
	d := e.detail(s, rv)
	if d.Override == nil || d.Override.Hash == "" || len(d.Override.Failed) != 1 || !slices.Equal(d.Override.CutLinks, []string{a}) || !hasFlag(e.get(rv), store.FlagLinksCut) {
		t.Errorf("with failed checks: %+v %+v", d.Override, e.get(rv).Flags)
	}
	_, err := s.Approve(e.ctx, front, rv, approveBody(d))
	e.ok(err)
}

// While no link gives a value, the card of a change that brings one says so and agents aren't told of links.
func TestLinksThatAreOff(t *testing.T) {
	const brings = "printf 'reads: []\\n' > units/lift/links.yaml"
	for name, c := range map[string]struct {
		agent, off string
		flag       bool
	}{
		"off, a link":     {brings, "Cuttle runs without --link-broker", true},
		"off, none":       {editLift, "Cuttle runs without --link-broker", false},
		"they do, a link": {brings, "", false},
		"off, one goes":   {"rm units/lift/links.yaml", "Cuttle runs without --link-broker", false},
	} {
		e := setup(t, c.agent)
		e.b.LinksOff, e.b.Version = c.off, "test" // the version of the runner, which offers cuttle check and with it cuttle links
		if strings.HasPrefix(c.agent, "rm ") {
			head, _ := e.ws.Head(e.ctx)
			e.ws.commits[head].files["units/lift/links.yaml"] = readsWell
		}
		id := e.create("a link", "lift")
		for i := 0; i < 5 && e.get(id).State != store.Review; i++ {
			e.step()
		}
		r := e.want(id, store.Review)
		if told := strings.Contains(e.briefOf(id), "over a link"); told != (c.off == "") {
			t.Errorf("%s: the agent was told of links: %v", name, told)
		}
		if hasFlag(r, store.FlagLinksOff) != c.flag || c.flag && !strings.Contains(fmt.Sprint(r.Flags), c.off+". What lift reads") {
			t.Errorf("%s: %+v", name, r.Flags)
		}
		// Main moves in another place: what was approved is the same, and goes on.
		if err := e.approve(id); err != nil {
			t.Fatal(err)
		}
		e.ws.commitOnMain(map[string]string{"units/overview/hmi/src/page.svelte": "<div>new</div>\n"})
		e.step()
		if r = e.get(id); r.State == store.Review || hasFlag(r, store.FlagLinksOff) != c.flag {
			t.Errorf("%s, main moved: %s %+v", name, r.State, r.Flags)
		}
	}
	r := store.Request{ID: "r-20261209-0001", Text: "do it", Rounds: []store.Round{{N: 1, Kind: store.RoundFirst}}}
	if b := Brief(r, r.Rounds[0], "", "", false, true, false, false); strings.Contains(b, LinksCommand) || strings.Contains(b, "over a link") || !strings.Contains(b, RemoveCommand+" <file>") {
		t.Errorf("the brief:\n%s", b)
	}
}
