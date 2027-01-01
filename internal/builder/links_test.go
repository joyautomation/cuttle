package builder

import (
	"fmt"
	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/system"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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

// cutGate is a check that passes and says which links the revert breaks.
func cutGate(links ...string) []store.GateStep { return linkGate(system.IDLinksCut, links...) }

func linkGate(id string, links ...string) []store.GateStep {
	s := store.GateStep{Step: store.StepCuttleCheck, OK: true, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}
	for _, l := range links {
		s.Diagnostics = append(s.Diagnostics, store.Diagnostic{Severity: store.SevWarning, ID: id, Message: l})
	}
	return []store.GateStep{s}
}

// A revert that leaves a link broken isn't held up, and isn't approved without a word about it.
func TestARevertWithABrokenLinkIsAccepted(t *testing.T) {
	if store.LinksCut != system.IDLinksCut || store.LinksBroken != system.IDLinksBroken {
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

// A link that was broken before the revert is on its card, and asks for no second step.
func TestARevertDoesNotAskAboutAnOldFault(t *testing.T) {
	const a, b = "units/scada: it reads Level of well-1", "units/scada: it reads Flow of well-1"
	e, s, _, rv := overrideEnv(t, linkGate(system.IDLinksBroken, a))
	if d := e.detail(s, rv); d.Override != nil {
		t.Errorf("the card asks: %+v", d.Override)
	}
	look := func(when string) {
		t.Helper()
		r := e.get(rv)
		if hasFlag(r, store.FlagLinksCut) || !hasFlag(r, store.FlagLinksBroken) || !strings.Contains(fmt.Sprint(r.Flags), a) {
			t.Errorf("%s, flags: %+v", when, r.Flags)
		}
	}
	look("in review")
	_, err := s.Approve(e.ctx, front, rv, approveBody(e.detail(s, rv)))
	e.ok(err)
	// Main moved, and something else broke a link there too: not this revert's either.
	e.ws.commitOnMain(map[string]string{"units/overview/hmi/src/page.svelte": "<div>new</div>\n"})
	e.says(linkGate(system.IDLinksBroken, a, b))
	e.one()
	e.want(rv, store.Applied)
	look("applied")

	// What was old is mended on main meanwhile, so that the revert would break it: that asks.
	e, s, _, rv = overrideEnv(t, linkGate(system.IDLinksBroken, a))
	_, err = s.Approve(e.ctx, front, rv, approveBody(e.detail(s, rv)))
	e.ok(err)
	e.ws.commitOnMain(map[string]string{"units/overview/hmi/src/page.svelte": "<div>new</div>\n"})
	e.says(cutGate(a))
	e.one()
	if r := e.want(rv, store.Review); r.Decision != nil || !hasFlag(r, store.FlagLinksCut) || hasFlag(r, store.FlagLinksBroken) {
		t.Errorf("%+v %+v", r.Decision, r.Flags)
	}
}

// A revert that breaks a link ends the rollout of what it takes out as any other, once it is accepted.
func TestABrokenLinkAndARollout(t *testing.T) {
	const a, b = "units/scada: it reads Level of well-1", "units/scada: it reads Flow of well-1"
	reviewed := func(w *world, rv string) *store.Round {
		w.t.Helper()
		for range 5 {
			if w.get(rv).State == store.Review {
				break
			}
			w.one()
		}
		return last(w.want(rv, store.Review))
	}
	accept := func(w *world, rv string) {
		w.t.Helper()
		l := reviewed(w, rv)
		if _, err := w.st.Transition(rv, store.Approved, store.Approval("ana", w.ck.now(), l.N, l.Commit, l.Tree, "")); err == nil {
			w.t.Error("approved without a word about the link")
		}
		_, err := w.st.Transition(rv, store.Approved, store.Approval("ana", w.ck.now(), l.N, l.Commit, l.Tree, l.GateHash()))
		w.ok(err)
	}
	for name, fleet := range map[string]bool{"one after the other": true, "no fleet": false} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			if !fleet {
				w.b.Fleet = nil
			}
			h := w.approved(map[string]string{every: "h"})
			w.refuses("b", func() string { return w.get(h).Merge })
			w.turns(20 * time.Minute)
			if fleet {
				w.stopped(h, "b", rollout.Refused)
			} else if r := w.want(h, store.Applied); r.Rollout != nil {
				t.Errorf("a rollout: %+v", r.Rollout)
			}
			delete(w.off, "b")
			w.says(cutGate(a))
			rv := w.revert(h)
			accept(w, rv)
			w.turns(5 * time.Minute)
			w.want(rv, store.Applied)
			w.allAt(rv)
			if r := w.get(rv); fleet && (r.Rollout.End != store.RolloutDone || w.get(h).Rollout.End != store.RolloutReverted) || !fleet && r.Rollout != nil {
				t.Errorf("%+v, and %+v", r.Rollout, w.get(h).Rollout)
			}
		})
	}
	// One of an earlier change waits for the rollout. What was accepted holds after it; another link asks.
	for name, now := range map[string][]string{"as accepted": {a}, "another link": {a, b}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			old := w.approved(map[string]string{"units/lift/programs/main.st": "old"})
			w.turns(20 * time.Minute)
			w.allAt(old)
			w.says(cutGate(a))
			rv := w.revert(old)
			reviewed(w, rv)
			h := w.approved(map[string]string{"units/well/programs/main.st": "h"})
			w.turn()
			accept(w, rv) // on the main before h
			w.ok(w.b.bringOn(w.ctx))
			w.want(rv, store.Approved)
			w.says(cutGate(now...))
			w.turns(20 * time.Minute)
			if o := w.get(h).Rollout; o.End != store.RolloutDone {
				t.Errorf("%s: %+v", h, o)
			}
			if len(now) > 1 {
				if r := w.want(rv, store.Review); !strings.Contains(fmt.Sprint(r.Flags), b) || rolling(mustList(w)) != nil {
					t.Errorf("%+v", r.Flags)
				}
				accept(w, rv)
				w.turns(20 * time.Minute)
			}
			if r := w.want(rv, store.Applied); last(r).Kind != store.RoundRebase {
				t.Errorf("main didn't move under it: %+v", last(r))
			}
			w.allAt(rv)
		})
	}
}

func mustList(w *world) []store.Request {
	all, err := w.st.List()
	w.ok(err)
	return all
}

// Only a person on the front is offered to accept a broken link. What was undone doesn't come into it
// as long as the revert is the plain undo of it (TestBrokenLinksAreAcceptedOfAPlainUndoOnly).
func TestWhoAcceptsABrokenLink(t *testing.T) {
	const a = "units/scada: it reads Level of well-1"
	e, s, _, rv := overrideEnv(t, cutGate(a))
	d := e.detail(s, rv)
	for who, c := range map[string]api.Caller{"an agent": agent, "nobody": {From: authz.Front}} {
		if x, err := s.Get(e.ctx, c, rv); err != nil || x.Override != nil {
			t.Errorf("%s is offered it: %v %+v", who, err, x.Override)
		}
		if _, err := s.Approve(e.ctx, c, rv, approveBody(d)); err == nil {
			t.Errorf("%s approved it", who)
		}
	}
	_, err := s.Approve(e.ctx, front, rv, approveBody(d))
	e.ok(err)
	// With failed checks beside it, one step takes both, and names both.
	e, s, _, rv = overrideEnv(t, append(ruleFailed(testFailed), cutGate(a)...))
	d = e.detail(s, rv)
	if d.Override == nil || d.Override.Hash == "" || len(d.Override.Failed) != 1 || !slices.Equal(d.Override.CutLinks, []string{a}) || !hasFlag(e.get(rv), store.FlagLinksCut) {
		t.Errorf("with failed checks: %+v %+v", d.Override, e.get(rv).Flags)
	}
	_, err = s.Approve(e.ctx, front, rv, approveBody(d))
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

// A round that is checked once more has each flag once, as the last checks say it.
func TestTheFlagsOfLinksAreOfTheLastChecks(t *testing.T) {
	r := store.Request{RevertOf: store.Reverts("r-20261209-0001"), Rounds: []store.Round{{N: 1, Gate: append(cutGate("new"), linkGate(system.IDLinksBroken, "old")...)}}}
	two := withCuts(r, withCuts(r, []store.Flag{{Kind: store.FlagUnitRemoved}}))
	if len(two) != 3 || two[0].Kind != store.FlagUnitRemoved || two[1].Severity != store.Amber || two[2].Severity != store.Red {
		t.Errorf("%+v", two)
	}
	r.Rounds[0].Gate = nil
	if left := withCuts(r, two); len(left) != 1 {
		t.Errorf("%+v", left)
	}
}

// Broken links are accepted on the same terms as failed checks: of a plain undo, and as the naut that
// runs says it.
func TestBrokenLinksAreAcceptedOfAPlainUndoOnly(t *testing.T) {
	const a = "units/scada: it reads Level of well-1"
	e, s, target, rv := overrideEnv(t, cutGate(a))
	s.NautMoved, s.NautNow = nautSays(api.NautChanged)
	d := e.detail(s, rv)
	if d.Override == nil || d.Override.Hash != "" || d.Override.Blocked != whyNautMoved {
		t.Errorf("another naut, the card: %+v", d.Override)
	}
	b := approveBody(d)
	b.Override = last(e.get(rv)).GateHash()
	if _, err := s.Approve(e.ctx, front, rv, b); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), whyNautMoved) {
		t.Errorf("another naut, approved: %v", err)
	}
	// What the card says to do is the way on: after the restart the same checks can be accepted.
	if !strings.Contains(whyNautMoved, "Restart cuttle serve") {
		t.Error(whyNautMoved)
	}
	on, son, _, rvn := overrideEnv(t, cutGate(a))
	son.NautMoved, son.NautNow = nautSays(api.NautChanged)
	if d := on.detail(son, rvn); d.Override == nil || d.Override.Blocked == "" {
		t.Errorf("before the restart: %+v", d.Override)
	}
	son.NautMoved, son.NautNow = nautSays("")
	d = on.detail(son, rvn)
	if d.Override == nil || d.Override.Hash == "" || d.Override.Blocked != "" {
		t.Errorf("after the restart: %+v", d.Override)
	}
	_, err := son.Approve(on.ctx, front, rvn, approveBody(d))
	on.ok(err)

	s.NautMoved, s.NautNow = nautSays("")
	_, err = e.st.Update(target, func(x *store.Request) error { x.Merge = e.ws.commits[x.Merge].parent; return nil })
	e.ok(err)
	if d = e.detail(s, rv); d.Override == nil || d.Override.Hash != "" || !strings.Contains(d.Override.Blocked, "no longer a plain undo of "+target) || !strings.Contains(d.Override.Blocked, "file the revert again") {
		t.Errorf("no plain undo, the card: %+v", d.Override)
	}
	if _, err := s.Approve(e.ctx, front, rv, b); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "plain undo") {
		t.Errorf("no plain undo, approved: %v", err)
	}
	e.want(rv, store.Review)
}

// A revert that brings a link back says that no value comes over it, as the change that first brought it did.
func TestARevertThatBringsALinkSaysThatTheyAreOff(t *testing.T) {
	base, _ := svcSetup(t, editLift)
	e := withOrderGate(base)
	e.b.LinksOff = "Cuttle runs without --link-broker"
	head, _ := e.ws.Head(e.ctx)
	e.ws.commits[head].files["units/lift/links.yaml"] = readsWell
	id := e.inReview(map[string]string{"units/lift/links.yaml": ""})
	if r := e.get(id); hasFlag(r, store.FlagLinksOff) {
		t.Errorf("it takes one away: %+v", r.Flags)
	}
	e.ok(e.approve(id))
	e.one()
	e.want(id, store.Applied)
	rv := e.revert(id)
	e.one()
	if r := e.want(rv, store.Review); !hasFlag(r, store.FlagLinksOff) {
		t.Errorf("%+v", r.Flags)
	}
}

// What the card says of each link and what the merge tells every instance are the same links.
func TestTheCardAndTheMergeNameTheSameLinks(t *testing.T) {
	link := func(id string, sev store.DiagSeverity, l *store.LinkPair) store.Diagnostic {
		return store.Diagnostic{Severity: sev, ID: id, Message: "units/rd: it reads T of own", Link: l}
	}
	rd, far, was := &store.LinkPair{Reader: "rd", Owner: "own"}, &store.LinkPair{Reader: "far", Owner: "own"}, &store.LinkPair{Reader: "old", Owner: "well-1"}
	r := store.Request{ID: "r-20261209-0001", RevertOf: store.Reverts("r-20261209-0002"), Decision: &store.Decision{Kind: store.Approve, By: "Ann"},
		Rounds: []store.Round{{N: 1, Gate: []store.GateStep{{Step: store.StepCuttleCheck, OK: true, Diagnostics: []store.Diagnostic{
			link(system.IDLinksCut, store.SevWarning, rd), link(system.IDLinksCut, store.SevWarning, rd), link(system.IDLinksCut, store.SevWarning, far),
			link(system.IDLinksCut, store.SevWarning, nil), link(system.IDLinksBroken, store.SevWarning, was), link(system.IDLinksRead, store.SevInfo, nil)}}}}}}
	trailers := func(r store.Request) (out []string) {
		t.Helper()
		ts, err := mergeTrailers(r)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range ts {
			if x[0] == CutsLink {
				out = append(out, x[1])
			}
		}
		return out
	}
	card := ""
	for _, f := range withCuts(r, nil) {
		if f.Kind == store.FlagLinksCut {
			card = f.Detail
		}
	}
	got := trailers(r)
	if want := []string{"far own", "old well-1", "rd own"}; !slices.Equal(got, want) {
		t.Errorf("the merge says %q, want %q", got, want)
	}
	for _, x := range got {
		reader, owner, _ := strings.Cut(x, " ")
		if said := strings.Contains(card, reader+" with its link to "+owner+" cut"); said != (reader != "old") {
			t.Errorf("the card says %s: %v: %s", x, said, card)
		}
	}
	// A change that isn't a revert breaks none, and still says which don't work.
	r.RevertOf = ""
	if got := trailers(r); !slices.Equal(got, []string{"old well-1"}) {
		t.Errorf("no revert: %q", got)
	}
	r.Rounds[0].Gate[0].Diagnostics[4].Link = &store.LinkPair{Reader: "rd own\nCuttle-Cuts-Link: a", Owner: "b"}
	if ts, err := mergeTrailers(r); err == nil {
		t.Errorf("a name that is none: %v", ts)
	}
}
