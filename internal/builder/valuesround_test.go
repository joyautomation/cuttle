package builder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/runnerapi"
	"github.com/joyautomation/reef/internal/store"
)

// putIn clicks "Put in the change" for what the list shows now.
func putIn(t *testing.T, e *env, s *Service, id string) api.Detail {
	t.Helper()
	l := list(t, e, s, id)
	d, err := s.ValuesRound(e.ctx, front, id, api.ValuesRoundBody{Commit: l.Commit, Version: l.Version})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// puts does that and has the round run.
func puts(t *testing.T, e *env, s *Service, id string) store.Request {
	t.Helper()
	putIn(t, e, s, id)
	e.step()
	return e.want(id, store.Review)
}

func (e *env) manifest(id string) string {
	return e.ws.file(lastCommit(e.get(id)), "units/tank/nautilus.yaml")
}

func approves(e *env, s *Service, id string) error {
	r := e.get(id)
	l := r.Latest()
	_, err := s.Approve(e.ctx, front, id, api.ApproveBody{Round: l.N, Commit: l.Commit, Tree: l.Tree})
	return err
}

func in(vals ...string) string { return strings.NewReplacer(vals...).Replace(tankYAML) }

func TestValuesGoIntoTheChange(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	before := e.get(id)
	mustSet(t, e, s, id, levelSP, "62.5", high, "1m30s")
	if d, err := s.Get(e.ctx, front, id); err != nil || d.ValuesState == nil || d.ValuesState.Open != 2 || len(d.ValuesState.Aside) != 0 {
		t.Errorf("the card: %+v, %v", d.ValuesState, err)
	}
	if err := approves(e, s, id); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "2 values that a person set aren't in the change yet") ||
		!strings.Contains(err.Error(), `"setpoint/LEVELSP/init" of tank`) {
		t.Errorf("an approval past them: %v", err)
	}
	if d := putIn(t, e, s, id); d.State != store.Queued || d.NextRound != store.RoundValues {
		t.Errorf("%s %s", d.State, d.NextRound)
	}
	if e.takes() {
		t.Error("a runner took the round")
	}
	r := e.want(id, store.Review)
	l := r.Latest()
	if len(r.Rounds) != 2 || l.Kind != store.RoundValues || l.Agent != ReefAgent || l.N != 2 || l.CostUSD != 0 || l.Lease != "" || l.EndedAt == nil ||
		len(l.Gate) == 0 || r.Lease != nil || r.NextRound != "" || spent(r) != spent(before) || r.Interrupted != 0 {
		t.Fatalf("%+v", l)
	}
	if got, want := e.manifest(id), in("init: 50.0", "init: 62.5", "on-delay: 5s", "on-delay: 1m30s"); got != want {
		t.Errorf("the manifest:\n%s", got)
	}
	if c := e.ws.commits[l.Commit]; c.parent != before.Latest().Commit || len(diffPaths(e.ws.commits[c.parent].files, c.files)) != 1 {
		t.Error("the commit has more than the values")
	}
	d, err := s.Get(e.ctx, front, id)
	if err != nil || d.ValuesState == nil || d.ValuesState.Open != 0 {
		t.Errorf("the card: %+v, %v", d.ValuesState, err)
	}
	if v := valueOf(list(t, e, s, id), levelSP); v.Set == nil || v.Set.Open || v.Set.Was != "50.0" || v.Proposed {
		t.Errorf("%+v %+v", v, v.Set)
	}
	// Nothing is left to put in.
	if _, err := s.ValuesRound(e.ctx, front, id, api.ValuesRoundBody{Commit: l.Commit, Version: r.ValuesVersion}); code(err) != api.CodeWrongState {
		t.Errorf("once more: %v", err)
	}
	if err := approves(e, s, id); err != nil {
		t.Fatal(err)
	}
	r = e.get(id)
	if vs := r.Decision.Values; len(vs) != 2 || vs[1].Value != "62.5" || vs[1].Was.Value != "50.0" || vs[0].By != "admin" || vs[0].At.IsZero() {
		t.Errorf("the decision: %+v", vs)
	}
	if rec := string(Record(r)); !strings.Contains(rec, `"value": "62.5"`) || !strings.Contains(rec, `"value": "50.0"`) {
		t.Error("the record lacks the values")
	}
	// Only the front's own readers get them.
	if d, err := s.Get(e.ctx, front, id); err != nil || d.Decision == nil || len(d.Decision.Values) != 2 {
		t.Errorf("a person: %+v, %v", d.Decision, err)
	}
	if d, err := s.Get(e.ctx, api.Caller{User: "admin", From: authz.Agent, Token: "laptop"}, id); err != nil || d.Decision == nil || d.Decision.Values != nil {
		t.Errorf("an agent: %+v, %v", d.Decision, err)
	}
}

// More tags have a person's value than the card shows of a unit, as the change got more units since.
func TestMoreValuesThanTheCardShows(t *testing.T) {
	src := t.TempDir()
	unit := func(name, manifest string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(src, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, name, "nautilus.yaml"), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const units = 5
	most := cardRows(units)
	var b strings.Builder
	b.WriteString("tags:\n")
	for i := range most + 1 {
		fmt.Fprintf(&b, "- {name: A%d, role: setpoint, init: 1, max: 9}\n", i)
	}
	unit("tank", b.String())
	e, s := svcSetup(t, `mkdir -p units && cp -r "`+src+`/." units/
echo "@cost 0.10"; echo "## Summary"; echo "Done."
`)
	id := e.create("a tank", "")
	e.step()
	e.want(id, store.Review)
	for at := 0; at <= most; at += maxValuesCall {
		var kv []string
		for i := at; i < min(at+maxValuesCall, most+1); i++ {
			kv = append(kv, fmt.Sprintf("setpoint/A%d/init", i), "2")
		}
		mustSet(t, e, s, id, kv...)
	}
	for i := range units - 1 {
		unit(fmt.Sprintf("more%d", i), "name: more\n")
	}
	e.comment(id, "more units")
	e.step()
	e.want(id, store.Review)
	puts(t, e, s, id)
	if err := approves(e, s, id); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), fmt.Sprintf("values of %d tags and alarms in the unit tank, and the card shows %d", most+1, most)) {
		t.Errorf("an approval of what the card doesn't show: %v", err)
	}
	// The way out that it names.
	mustSet(t, e, s, id, "setpoint/A0/init", "null")
	puts(t, e, s, id)
	if err := approves(e, s, id); err != nil {
		t.Error(err)
	}
}

// A runner whose poll matched the request before the click gets no lease for Reef's round.
func TestNoRunnerStartsAValuesRound(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	putIn(t, e, s, id)
	w := &waiter{c: e.run.c, body: runnerapi.TakeBody{Process: e.run.process, Runner: e.run.info()}, done: make(chan *runnerapi.Lease, 1)}
	if l, err := e.b.startRound(e.ctx, e.get(id), w); l != nil || err != nil {
		t.Errorf("%+v %v", l, err)
	}
	if r := e.want(id, store.Queued); r.Lease != nil || r.NextRound != store.RoundValues || len(r.Rounds) != 1 {
		t.Errorf("%+v", r)
	}
}

func TestTheCardSaysThatAPersonSetIt(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	source := func() (out []api.StandsSource) {
		d, err := s.Get(e.ctx, front, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range d.StandsOn {
			for _, v := range u.Values {
				for _, x := range v.Sources {
					if v.Name == "LevelSP" && slices.Contains(x.Keys, "init") {
						out = append(out, x)
					} else if x.From == api.FromSet {
						t.Errorf("%s: %+v", v.Name, x)
					}
				}
			}
		}
		return out
	}
	if x := source(); slices.ContainsFunc(x, func(x api.StandsSource) bool { return x.From == api.FromSet }) {
		t.Errorf("before it is in: %+v", x)
	}
	puts(t, e, s, id)
	if _, err := e.st.Update(id, func(x *store.Request) error { x.Rounds[0].Final.Sources = nil; return nil }); err != nil { // from before agents were asked
		t.Fatal(err)
	}
	for range 2 { // what is kept for the next card isn't written to
		if x := source(); len(x) != 1 || x[0].From != api.FromSet || x[0].By != "admin" || x[0].Was != "50.0" || x[0].At == nil {
			t.Errorf("%+v", x)
		}
	}
	// A person's agent doesn't get to see it, also after the person looked.
	d, err := s.Get(e.ctx, api.Caller{User: "admin", From: authz.Agent, Token: "laptop"}, id)
	if err != nil || len(d.StandsOn) != 1 || d.ValuesState != nil {
		t.Fatalf("%+v, %v", d.StandsOn, err)
	}
	for _, v := range d.StandsOn[0].Values {
		if slices.ContainsFunc(v.Sources, func(x api.StandsSource) bool { return x.From == api.FromSet }) {
			t.Errorf("%+v", v)
		}
	}
	// What the agent said of its work is still what there is to say.
	if r := e.get(id); changedRound(r).N != 1 || workedRound(r).N != 1 {
		t.Error("Reef's round counts as the agent's")
	}
}

// The agent itself wrote their limit, and then they set another one: the start value that goes by it still holds.
func TestAnotherLimitAfterTheAgentTookTheirs(t *testing.T) {
	e, s, id, put := valuesEnv(t)
	mustSet(t, e, s, id, levelMax, "120", levelSP, "110")
	put(in("max: 100", "max: 120"))
	e.comment(id, "as I set it")
	e.step()
	if l := mustSet(t, e, s, id, levelMax, "130"); len(l.Aside) != 0 || valueOf(l, levelSP).Set == nil {
		t.Errorf("%+v", l.Aside)
	}
	puts(t, e, s, id)
	if e.manifest(id) != in("max: 100", "max: 130", "50.0", "110.0") {
		t.Error(e.manifest(id))
	}
}

// B2: a round that is cut stays the person's. No agent is asked, nothing is paid, and the request doesn't fail.
func TestAValuesRoundThatIsCut(t *testing.T) {
	for name, cut := range map[string]func(e *env, id string){
		"before its commit is saved": func(e *env, id string) {
			ctx, cancel := context.WithCancel(e.ctx)
			e.b.WS = &afterReplace{Workspace: e.ws, do: cancel}
			if _, err := e.b.Step(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("step: %v", err)
			}
			e.b.WS = e.ws
			e.want(id, store.Working)
		},
		"in its checks": func(e *env, id string) {
			e.gate.err = errors.New("cut")
			if _, err := e.b.Step(e.ctx); err == nil {
				t.Fatal("no cut")
			}
			e.want(id, store.Gating)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, s, id, _ := valuesEnv(t)
			mustSet(t, e, s, id, levelSP, "62.5")
			paid := spent(e.get(id))
			e.b.MaxRequestUSD = paid // and nothing is left of the budget
			putIn(t, e, s, id)
			cut(e, id)
			e.restarted()
			e.b.MaxRequestUSD = paid
			r := e.want(id, store.Review)
			if len(r.Rounds) != 2 || r.Latest().Kind != store.RoundValues || spent(r) != paid || e.manifest(id) != in("50.0", "62.5") || r.FailedReason != "" {
				t.Errorf("%+v", r.Rounds)
			}
		})
	}
}

// afterReplace runs do once the commit of a round for values is made.
type afterReplace struct {
	Workspace
	do    func()
	err   error
	calls int
}

func (w *afterReplace) Replace(ctx context.Context, id, parent string, files map[string][]byte) (Ingested, error) {
	w.calls++
	if w.err != nil {
		return Ingested{}, w.err
	}
	ing, err := w.Workspace.Replace(ctx, id, parent, files)
	w.do()
	if ctx.Err() != nil {
		return Ingested{}, ctx.Err()
	}
	return ing, err
}

// A lease that is somehow left on the request keeps nobody from the round.
func TestALeaseThatIsLeftIsNoValuesRounds(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	putIn(t, e, s, id)
	now := e.b.now()
	if _, err := e.st.Update(id, func(x *store.Request) error {
		x.Lease = &store.Lease{ID: "l1", Runner: "r", Round: 1, TakenAt: now, SeenAt: now, ExpiresAt: now.Add(1e12), Deadline: now.Add(1e12)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Its first try fails. The next one comes only if the round isn't taken for that runner's.
	e.b.WS = &afterReplace{Workspace: e.ws, err: errors.New("disk full")}
	if _, err := e.b.Step(e.ctx); err == nil {
		t.Fatal("no failure")
	}
	e.b.WS = e.ws
	e.step()
	if r := e.want(id, store.Review); r.Latest().Kind != store.RoundValues || r.Lease != nil {
		t.Errorf("%+v", r.Latest())
	}
}

// What can't be made, or is cut each time, leaves the change as it was, with the values still open.
func TestAValuesRoundThatCantBeMade(t *testing.T) {
	check := func(t *testing.T, e *env, s *Service, id, commit, why string) {
		t.Helper()
		r := e.want(id, store.Review)
		if len(r.Rounds) != 1 || lastCommit(r) != commit || len(r.Values) != 1 || !flagged(r.Flags, store.FlagValuesOut) || spent(r) != 0.10 {
			t.Fatalf("%+v %+v", r.Rounds, r.Flags)
		}
		if i := slices.IndexFunc(r.Flags, func(f store.Flag) bool { return f.Kind == store.FlagValuesOut }); r.Flags[i].Detail != why {
			t.Errorf("%q", r.Flags[i].Detail)
		}
		if err := approves(e, s, id); code(err) != api.CodeWrongState {
			t.Errorf("an approval past the open value: %v", err)
		}
		puts(t, e, s, id) // and it can be tried again
		if r := e.get(id); flagged(r.Flags, store.FlagValuesOut) || e.manifest(id) != in("50.0", "62.5") {
			t.Errorf("%+v", r.Flags)
		}
	}
	t.Run("git fails", func(t *testing.T) {
		e, s, id, _ := valuesEnv(t)
		commit := lastCommit(e.get(id))
		mustSet(t, e, s, id, levelSP, "62.5")
		putIn(t, e, s, id)
		ws := &afterReplace{Workspace: e.ws, err: errors.New("disk full")}
		e.b.WS = ws
		for range MaxErrors {
			e.b.Step(e.ctx) //nolint:errcheck // it says what failed
		}
		e.b.WS = e.ws
		if ws.calls != MaxErrors {
			t.Errorf("%d tries", ws.calls)
		}
		e.step()
		check(t, e, s, id, commit, whyValuesFailed)
	})
	t.Run("cut each time", func(t *testing.T) {
		e, s, id, _ := valuesEnv(t)
		commit := lastCommit(e.get(id))
		mustSet(t, e, s, id, levelSP, "62.5")
		putIn(t, e, s, id)
		if _, err := e.st.Transition(id, store.Working, func(x *store.Request) error {
			x.NextRound, x.Interrupted = "", MaxInterruptions-1
			x.Rounds = append(x.Rounds, store.Round{N: 2, Kind: store.RoundValues, Agent: ReefAgent})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		e.restarted()
		check(t, e, s, id, commit, whyValuesCut)
	})
}

// It waits for the agent of another request, and the person takes the value back meanwhile.
func TestAValuesRoundWithNothingLeft(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	commit := lastCommit(e.get(id))
	mustSet(t, e, s, id, levelSP, "62.5")
	putIn(t, e, s, id)
	mustSet(t, e, s, id, levelSP, "null")
	// The checks of the change as it was fail this time: no agent starts for that either.
	e.gate.says = func(GateSpec) []store.GateStep { return []store.GateStep{{Unit: "tank", Step: store.StepTest}} }
	e.step()
	r := e.want(id, store.Review)
	if len(r.Rounds) != 1 || lastCommit(r) != commit || !flagged(r.Flags, store.FlagValuesOut) || spent(r) != 0.10 {
		t.Errorf("%+v %+v", r.Rounds, r.Flags)
	}
}

func TestAValuesRoundWhoseChecksFail(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	e.gate.says = func(g GateSpec) []store.GateStep {
		return []store.GateStep{{Unit: "tank", Step: store.StepTest, OK: g.Round == 1}}
	}
	r := puts(t, e, s, id)
	if len(r.Rounds) != 2 || !flagged(r.Flags, store.FlagGateFailed) || spent(r) != 0.10 || r.NextRound != "" {
		t.Errorf("an agent was asked: %+v", r.Rounds)
	}
	// A comment after it is the agent's.
	e.gate.says = nil
	e.comment(id, "mend the test")
	if e.step(); !needsAgent(store.Request{NextRound: store.RoundComment}) {
		t.Error("a comment is Reef's")
	}
	r = e.want(id, store.Review)
	if l := r.Latest(); l.Kind != store.RoundComment || l.Agent == ReefAgent {
		t.Errorf("%+v", l)
	}
}

// What the agent's round was flagged for stays on the card after Reef's own.
func TestFlagsOfTheAgentsRoundStay(t *testing.T) {
	stay := []store.FlagKind{store.FlagRefusedChange, store.FlagSkipped, store.FlagTimedOut, store.FlagOverBudget, store.FlagUnchecked, store.FlagRunnerFailed, store.FlagRebaseMoved}
	e, s, id, _ := valuesEnv(t)
	if _, err := e.st.Update(id, func(x *store.Request) error {
		for _, k := range append(slices.Clone(stay), store.FlagCIFailed, store.FlagGateFailed) {
			x.Flags = append(x.Flags, store.Flag{Kind: k, Severity: store.Red, Detail: "before"})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mustSet(t, e, s, id, levelSP, "62.5")
	r := puts(t, e, s, id)
	for _, k := range stay {
		if !flagged(r.Flags, k) {
			t.Errorf("%s is gone", k)
		}
	}
	if flagged(r.Flags, store.FlagCIFailed) || flagged(r.Flags, store.FlagGateFailed) {
		t.Errorf("of another commit: %+v", r.Flags)
	}
}

// B3: what is set while Reef writes is open, and isn't taken for what was written.
func TestAValueSetWhileReefWrites(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	putIn(t, e, s, id)
	e.b.WS = &afterReplace{Workspace: e.ws, do: func() { mustSet(t, e, s, id, levelSP, "70") }}
	e.step()
	e.b.WS = e.ws
	e.want(id, store.Review)
	if e.manifest(id) != in("50.0", "62.5") {
		t.Fatal(e.manifest(id))
	}
	if v := valueOf(list(t, e, s, id), levelSP); v.Set.Value != "70.0" || !v.Set.Open || v.Proposed || v.Set.Was != "50.0" {
		t.Errorf("%+v %+v", v, v.Set)
	}
	if err := approves(e, s, id); code(err) != api.CodeWrongState {
		t.Errorf("an approval past it: %v", err)
	}
	mustSet(t, e, s, id, levelSP, "null") // the 62.5 in the commit is theirs too
	puts(t, e, s, id)
	if e.manifest(id) != tankYAML || len(e.get(id).Values) != 0 {
		t.Errorf("%s %+v", e.manifest(id), e.get(id).Values)
	}
}

// B3: between the approval's look and its write.
func TestAValueSetDuringTheApproval(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	puts(t, e, s, id)
	ws := &duringWS{Workspace: e.ws}
	ws.do = func() { ws.armed = false; mustSet(t, e, s, id, levelSP, "70") }
	e.b.WS, ws.armed = ws, true
	if err := approves(e, s, id); code(err) != api.CodeStaleValues {
		t.Errorf("%v", err)
	}
	e.want(id, store.Review)
}

// B3: after a clean rebase, and after a later round was dropped, the newest commit has the values and they aren't open.
func TestValuesAfterTheCommitMoved(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	puts(t, e, s, id)
	e.ws.commitOnMain(map[string]string{"units/lift/programs/main.st": "PROGRAM other END_PROGRAM\n"})
	e.ws.rebaseAdds = map[string]string{"units/lift/x.st": "x"} // the reviewer didn't see it
	if err := approves(e, s, id); err != nil {
		t.Fatal(err)
	}
	e.step()
	r := e.want(id, store.Review)
	if l := r.Latest(); l.Kind != store.RoundRebase || l.Agent != ReefAgent || r.Decision != nil {
		t.Fatalf("%+v", l)
	}
	if d, err := s.Get(e.ctx, front, id); err != nil || d.ValuesState.Open != 0 {
		t.Errorf("%+v, %v", d.ValuesState, err)
	}
	// A round that gives nothing goes, and with it nothing of theirs.
	e.comment(id, "once more")
	e.run.adapter = nil
	if _, err := e.st.Transition(id, store.Working, func(x *store.Request) error {
		x.NextRound = ""
		x.Rounds = append(x.Rounds, store.Round{N: x.NextN(), Kind: store.RoundComment, Agent: "claude", RunnerFailed: "it broke"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for e.get(id).State != store.Review {
		if did, err := e.b.Step(e.ctx); err != nil || !did {
			t.Fatalf("%v %v", did, err)
		}
	}
	if err := approves(e, s, id); err != nil {
		t.Errorf("%v", err)
	}
}

func TestOneThatIsAsideDoesntBlock(t *testing.T) {
	e, s, id, put := valuesEnv(t)
	mustSet(t, e, s, id, pump, "4", levelSP, "62.5")
	put(strings.Replace(tankYAML, "unit: bar", "unit: mbar", 1))
	e.comment(id, "in mbar")
	e.step()
	e.want(id, store.Review)
	puts(t, e, s, id)
	d, err := s.Get(e.ctx, front, id)
	if err != nil || d.ValuesState.Open != 0 || len(d.ValuesState.Aside) != 1 || d.ValuesState.Aside[0].ID != pump || !strings.Contains(d.ValuesState.Aside[0].Why, "its unit is") {
		t.Fatalf("%+v, %v", d.ValuesState, err)
	}
	r := e.get(id)
	l := r.Latest()
	d, err = s.Approve(e.ctx, front, id, api.ApproveBody{Round: l.N, Commit: l.Commit, Tree: l.Tree})
	if err != nil || d.ValuesState == nil || len(d.ValuesState.Aside) != 1 {
		t.Errorf("the answer names it: %+v, %v", d.ValuesState, err)
	}
	if vs := e.get(id).Decision.Values; len(vs) != 1 || vs[0].ID != levelSP {
		t.Errorf("%+v", vs)
	}
}

func TestTakingBackWhatTheChangeHas(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	mustSet(t, e, s, id, levelMax, "120", levelSP, "110", high, "9s")
	puts(t, e, s, id)
	if e.manifest(id) != in("max: 100", "max: 120", "50.0", "110.0", "5s", "9s") {
		t.Fatal(e.manifest(id))
	}
	// The limit alone can't go back: the start value would be outside.
	if _, err := s.SetValues(e.ctx, front, id, sets(list(t, e, s, id), levelMax, "null")); code(err) != api.CodeValidation || !strings.Contains(err.Error(), "110.0 is above the max") {
		t.Errorf("%v", err)
	}
	l := mustSet(t, e, s, id, levelSP, "80")
	if v := valueOf(l, levelSP); v.Set.Was != "50.0" || !v.Set.Open || v.Proposed {
		t.Errorf("%+v %+v", v, v.Set)
	}
	l = mustSet(t, e, s, id, levelMax, "null")
	if v := valueOf(l, levelMax); v.Set == nil || !v.Set.Back || !v.Set.Open || v.Set.Value != "100" || v.Now != "120" {
		t.Errorf("%+v %+v", v, v.Set)
	}
	if again := mustSet(t, e, s, id, levelMax, "null"); again.Version != l.Version {
		t.Error("a second click on it is a change")
	}
	if err := approves(e, s, id); code(err) != api.CodeWrongState {
		t.Errorf("with one on its way back: %v", err)
	}
	r := puts(t, e, s, id)
	if e.manifest(id) != in("50.0", "80.0", "5s", "9s") {
		t.Fatal(e.manifest(id))
	}
	if len(r.Values) != 2 {
		t.Errorf("%+v", r.Values)
	}
	// The start value holds with the limit that is back.
	if l = list(t, e, s, id); len(l.Aside) != 0 || valueOf(l, levelSP).Set == nil || valueOf(l, levelSP).Set.Open || valueOf(l, levelMax).Set != nil {
		t.Errorf("%+v", l)
	}
	mustSet(t, e, s, id, levelSP, "null", high, "null")
	if r = puts(t, e, s, id); e.manifest(id) != tankYAML || len(r.Values) != 0 {
		t.Errorf("%s %+v", e.manifest(id), r.Values)
	}
	if err := approves(e, s, id); err != nil {
		t.Error(err)
	}
}

// The agent's own number is nobody's to take back, and an old one that no longer fits is never written.
func TestWhatIsntTakenBack(t *testing.T) {
	e, s, id, put := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	puts(t, e, s, id)
	put(in("50.0", "55.0"))
	e.comment(id, "55 is better")
	e.step()
	if v := valueOf(list(t, e, s, id), levelSP); !v.Proposed || !v.Set.Open || v.Now != "55.0" {
		t.Errorf("%+v %+v", v, v.Set)
	}
	if l := mustSet(t, e, s, id, levelSP, "null"); valueOf(l, levelSP).Set != nil || len(e.get(id).Values) != 0 {
		t.Errorf("%+v", valueOf(l, levelSP))
	}

	mustSet(t, e, s, id, levelSP, "62.5")
	puts(t, e, s, id)
	commit, had := lastCommit(e.get(id)), e.get(id).Values
	put(in("50.0", "62.5", "min: 0", "min: 60"))
	e.comment(id, "never below 60")
	e.step()
	if _, err := s.SetValues(e.ctx, front, id, sets(list(t, e, s, id), levelSP, "null")); code(err) != api.CodeValidation || !strings.Contains(err.Error(), "its min is another one now") {
		t.Errorf("%v", err)
	}
	if r := e.get(id); lastCommit(r) == commit || len(r.Values) != len(had) || r.Values[0].Back {
		t.Errorf("%+v", r.Values)
	}
}

func TestWhenValuesCanBePutIn(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	old := list(t, e, s, id)
	now := mustSet(t, e, s, id, levelSP, "62.5")
	call := func(c api.Caller, l api.ValuesResponse) error {
		_, err := s.ValuesRound(e.ctx, c, id, api.ValuesRoundBody{Commit: l.Commit, Version: l.Version})
		return err
	}
	if err := call(front, old); code(err) != api.CodeStaleValues {
		t.Errorf("an older version: %v", err)
	}
	other := now
	other.Commit = "c0"
	if err := call(front, other); code(err) != api.CodeStaleRound {
		t.Errorf("another commit: %v", err)
	}
	nobody := front
	nobody.User = ""
	if err := call(nobody, now); code(err) != api.CodeUnauthenticated {
		t.Errorf("nobody: %v", err)
	}
	if _, err := e.st.Update(id, func(r *store.Request) error { r.Personal, r.By = true, "bob"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := call(front, now); code(err) != api.CodeForbidden {
		t.Errorf("another one's own request: %v", err)
	}
	if _, err := e.st.Update(id, func(r *store.Request) error { r.Personal, r.By = false, "admin"; return nil }); err != nil {
		t.Fatal(err)
	}
	e.want(id, store.Review)
	// One that is set between the look and the write.
	ws := &duringWS{Workspace: e.ws}
	ws.do = func() { ws.armed = false; now = mustSet(t, e, s, id, levelSP, "70") }
	e.b.WS, ws.armed = ws, true
	if err := call(front, now); code(err) != api.CodeStaleValues {
		t.Errorf("set meanwhile: %v", err)
	}
	e.b.WS = e.ws
	e.want(id, store.Review)
	if err := call(front, now); err != nil {
		t.Fatal(err)
	}
	if err := call(front, now); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "a change that is in review") {
		t.Errorf("a second click: %v", err)
	}
	if r := e.get(id); len(r.Rounds) != 1 {
		t.Errorf("%+v", r.Rounds)
	}
}

// While an agent works for another request the round waits, and the card says for what.
func TestAValuesRoundWaitsForTheAgent(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	other := e.create("another", "")
	if l, err := e.run.take(e.ctx); err != nil || l == nil || e.get(other).State != store.Working {
		t.Fatalf("%v %v", l, err)
	}
	d := putIn(t, e, s, id)
	if d.Waiting == nil || d.Waiting.Why != api.WaitRound || !strings.Contains(d.Waiting.Text, other) {
		t.Errorf("%+v", d.Waiting)
	}
	if did, err := e.b.Step(e.ctx); did || err != nil || e.get(id).State != store.Queued {
		t.Errorf("%v %v %s", did, err, e.get(id).State)
	}
}

// Two units and several files: nothing but the values changes.
func TestValuesOfTwoUnits(t *testing.T) {
	src := filepath.Join(t.TempDir(), "nautilus.yaml")
	if err := os.WriteFile(src, []byte(tankYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	e, s := svcSetup(t, `for u in tank pump; do mkdir -p units/$u; cp "`+src+`" units/$u/nautilus.yaml; echo x > units/$u/notes.txt; done
echo "## Summary"; echo "Done."
`)
	id := e.create("two tanks", "")
	e.step()
	e.want(id, store.Review)
	l := list(t, e, s, id)
	if len(l.Units) != 2 {
		t.Fatalf("%+v", l.Units)
	}
	before := clone(e.ws.commits[l.Commit].files)
	n := 0
	for _, u := range l.Units {
		of, err := s.ValueList(e.ctx, front, id, u)
		if err != nil {
			t.Fatal(err)
		}
		b := sets(of, levelSP, "62.5")
		b.Unit = u
		if _, err := s.SetValues(e.ctx, front, id, b); err != nil {
			t.Fatal(err)
		}
	}
	puts(t, e, s, id)
	for p, v := range e.ws.commits[lastCommit(e.get(id))].files {
		if v == before[p] {
			continue
		}
		if n++; strings.Replace(before[p], "init: 50.0", "init: 62.5", 1) != v {
			t.Errorf("%s:\n%s", p, v)
		}
	}
	if n != 2 {
		t.Errorf("%d files changed", n)
	}
}
