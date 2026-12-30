package builder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter/fake"
	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

// cutWS stops the builder in its next Ingest, as a shutdown would: it
// cancels the step's context and fails with its error.
type cutWS struct {
	*memWS
	cut func()
}

func (w *cutWS) Ingest(ctx context.Context, id, parent, dir string, refused []Refusal) (Ingested, error) {
	if w.cut != nil {
		w.cut()
		w.cut = nil
		return Ingested{}, ctx.Err()
	}
	return w.memWS.Ingest(ctx, id, parent, dir, refused)
}

type slowWS struct{ *memWS }

func (w slowWS) Ingest(context.Context, string, string, string, []Refusal) (Ingested, error) {
	return Ingested{}, fmt.Errorf("%w (context deadline exceeded)", ErrSlowIngest)
}

// A tree that takes too long fails its request, which says why.
func TestASlowIngestIsSaid(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("trip the pump", "lift")
	e.upload()
	e.b.WS = slowWS{e.ws}
	if _, err := e.b.Step(e.ctx); !errors.Is(err, ErrSlowIngest) {
		t.Fatalf("step: %v", err)
	}
	if r := e.want(id, store.Failed); r.FailedReason != ErrSlowIngest.Error() {
		t.Errorf("reason %q", r.FailedReason)
	}
}

// counted is a script that also adds a line to a file per agent run.
func counted(t *testing.T, script string) (string, func() int) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "runs")
	return "echo run >> " + f + "\n" + script, func() int {
		b, _ := os.ReadFile(f)
		return strings.Count(string(b), "run")
	}
}

// cutIngest runs one step of id with its ingest cut off, and checks the
// round's end was saved first.
func (e *env) cutIngest(id string) store.Request {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.upload()
	ws := &cutWS{memWS: e.ws, cut: cancel}
	e.b.WS = ws
	if _, err := e.b.Step(ctx); !errors.Is(err, context.Canceled) {
		e.t.Fatalf("step: %v", err)
	}
	e.b.WS = e.ws
	r := e.want(id, store.Working)
	if r.Latest().EndedAt == nil {
		e.t.Fatalf("the round's end wasn't saved before ingest: %+v", r.Latest())
	}
	return r
}

// A restart after the agent finished, before its tree was ingested: the
// tree is ingested again; the agent isn't run (or paid) twice.
func TestRestartBeforeIngestReingests(t *testing.T) {
	script, runs := counted(t, editLift)
	e := setup(t, script)
	id := e.create("trip the pump", "lift")
	e.cutIngest(id)
	if err := e.b.Recover(e.ctx); err != nil {
		t.Fatal(err)
	}
	r := e.want(id, store.Review)
	l := r.Latest()
	if runs() != 1 || len(r.Rounds) != 1 || l.CostUSD != 0.10 || l.Commit == "" || len(l.Gate) == 0 || r.Interrupted != 1 {
		t.Fatalf("runs %d rounds %d round %+v interrupted %d", runs(), len(r.Rounds), l, r.Interrupted)
	}
	if !strings.Contains(e.ws.file(l.Commit, "units/lift/programs/main.st"), "trip") {
		t.Error("the re-ingested commit lost the round's change")
	}
	if l.Final == nil || l.Final.Summary != "Added a trip." {
		t.Errorf("final %+v", l.Final)
	}
}

// The same on an agent rebase round: the tree is ingested onto the new
// base, as the round started from.
func TestRestartBeforeIngestOfARebaseRound(t *testing.T) {
	script, runs := counted(t, `if echo "$BRIEF" | grep -q "CONFLICT"; then echo "PROGRAM main (* both *) END_PROGRAM" > units/lift/programs/main.st; else `+strings.ReplaceAll(editLift, "\n", "; ")+` fi
`)
	e := setup(t, script)
	id := e.create("x", "lift")
	e.step()
	e.ws.commitOnMain(map[string]string{"units/lift/programs/main.st": "PROGRAM main (* other *) END_PROGRAM\n"})
	e.approve(id)
	e.step()
	e.want(id, store.Queued)
	e.cutIngest(id)
	e.b.Recover(e.ctx)
	r := e.want(id, store.Review)
	l := r.Latest()
	head, _ := e.ws.Head(e.ctx)
	if runs() != 2 || l.Kind != store.RoundRebase || r.Base != head || e.ws.commits[l.Commit].parent != head {
		t.Fatalf("runs %d round %+v base %q head %q", runs(), l, r.Base, head)
	}
	if !strings.Contains(e.ws.file(l.Commit, "units/lift/programs/main.st"), "both") {
		t.Error("the resolution was lost")
	}
}

// diffErr fails Diff n times.
type diffErr struct {
	*memWS
	n int
}

func (w *diffErr) Diff(ctx context.Context, from, to string) ([]api.FileDiff, error) {
	if w.n > 0 {
		w.n--
		return nil, errors.New("git busy")
	}
	return w.memWS.Diff(ctx, from, to)
}

// A step error inside the move to gating,
// after the agent finished and its tree was ingested. The next step
// ingests the tree again; the agent ran once.
func TestStepErrorAfterIngestReingests(t *testing.T) {
	script, runs := counted(t, editLift)
	e := setup(t, script)
	e.b.WS = &diffErr{memWS: e.ws, n: 1}
	id := e.create("trip the pump", "lift")
	e.upload()
	if _, err := e.b.Step(e.ctx); err == nil {
		t.Fatal("no step error")
	}
	if r := e.want(id, store.Working); r.Latest().EndedAt == nil {
		t.Fatal("the round's end wasn't saved")
	}
	e.step()
	r := e.want(id, store.Review)
	l := r.Latest()
	if runs() != 1 || len(r.Rounds) != 1 || l.CostUSD != 0.10 || l.Commit == "" || len(l.Gate) == 0 {
		t.Fatalf("runs %d rounds %d round %+v", runs(), len(r.Rounds), l)
	}
}

// An over-budget round is still flagged after a restart before ingest.
func TestRestartBeforeIngestKeepsOverBudget(t *testing.T) {
	e := setup(t, `echo x >> units/lift/programs/main.st; touch FAIL; echo "@cost 4"; sleep 30
`)
	e.run.roundBudget, e.b.MaxRequestUSD = 4, 6
	id := e.create("x", "lift")
	r := e.cutIngest(id)
	if !r.Latest().OverBudget {
		t.Fatal("over budget wasn't saved with the round's end")
	}
	e.b.Recover(e.ctx)
	r = e.want(id, store.Review)
	if !hasFlag(r, store.FlagOverBudget) || len(r.Rounds) != 1 {
		t.Fatalf("rounds %d flags %+v", len(r.Rounds), r.Flags)
	}
}

// A finished round whose tree is gone runs again: an empty tree would
// read as deleting everything.
func TestRestartBeforeIngestWithNoTreeRunsAgain(t *testing.T) {
	for _, empty := range []bool{false, true} {
		t.Run(strconv.FormatBool(empty), func(t *testing.T) {
			e := setup(t, editLift)
			id := e.create("x", "lift")
			r := e.cutIngest(id)
			tree := filepath.Join(e.b.State, "agent", id, strconv.Itoa(r.Latest().N), "tree")
			if err := os.RemoveAll(tree); err != nil {
				t.Fatal(err)
			}
			if empty {
				os.MkdirAll(tree, 0o700)
			}
			e.b.Recover(e.ctx)
			r = e.want(id, store.Queued)
			if r.NextRound != store.RoundRestart || r.Interrupted != 1 {
				t.Fatalf("next %q interrupted %d", r.NextRound, r.Interrupted)
			}
		})
	}
}

// A re-ingest counts as an interruption, so a crash in ingest can't loop.
func TestRestartBeforeIngestRespectsTheLimit(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.cutIngest(id)
	e.st.Update(id, func(x *store.Request) error {
		x.Interrupted = MaxInterruptions - 1
		return nil
	})
	e.b.Recover(e.ctx)
	if r := e.want(id, store.Failed); !strings.Contains(r.FailedReason, "restart") {
		t.Errorf("reason %q", r.FailedReason)
	}
}

// mergedErr fails Merged n times.
type mergedErr struct {
	*memWS
	n int
}

func (w *mergedErr) Merged(ctx context.Context, id string) (string, bool, error) {
	if w.n > 0 {
		w.n--
		return "", false, errors.New("git busy")
	}
	return w.memWS.Merged(ctx, id)
}

// giveUp asks main again when Merged fails once: a request whose merge is
// on main is apply-failed with Merge set, never failed. If it fails twice,
// the request waits for a restart.
func TestGiveUpRetriesMerged(t *testing.T) {
	for _, n := range []int{1, 2} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			e := setup(t, editLift)
			id := e.create("trip the pump", "lift")
			e.step()
			if err := e.approve(id); err != nil {
				t.Fatal(err)
			}
			e.b.Store = &failApplying{Store: e.st, n: 1}
			if _, err := e.b.Step(e.ctx); err == nil {
				t.Fatal("no error")
			}
			e.want(id, store.Approved) // merged, not yet applying
			e.b.Store = e.st
			e.b.WS = &mergedErr{memWS: e.ws, n: n}
			e.b.giveUp(e.get(id), errors.New("disk full"))
			if n == 1 {
				m, _, _ := e.ws.Merged(e.ctx, id)
				if r := e.want(id, store.ApplyFailed); r.Merge != m || m == "" {
					t.Errorf("merge %q, main %q", r.Merge, m)
				}
			} else {
				// Still unknown: it waits, skipped, for a restart; a new
				// builder finds the merge on main.
				e.want(id, store.Approved)
				if did := e.step(); did {
					t.Fatal("a skipped request was stepped")
				}
				e.b = &Builder{Store: e.st, WS: e.ws, Gate: e.gate, Twins: e.twins, Applier: e.ap, NautVersion: testNaut,
					State: e.b.State, Attachments: e.b.Attachments, Logf: e.b.Logf}
				e.run.b = e.b
				e.b.recoverLeases()
				e.step()
				m, _, _ := e.ws.Merged(e.ctx, id)
				if r := e.want(id, store.Applied); r.Merge != m || e.ws.merges != 1 {
					t.Errorf("merge %q, main %q, merges %d", r.Merge, m, e.ws.merges)
				}
			}
		})
	}
}

// A revert re-run after a restart, with main moved meanwhile, is against
// main as it is: its card shows only the revert, and approving it merges
// without a second approval.
func TestRestartedRevertIsAgainstMainNow(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	e.approve(id)
	e.step()
	e.want(id, store.Applied)
	e.setAdapter(&fake.Fake{Runner: failRunner{}, Script: "/nonexistent"})
	rv, err := e.st.CreateNew(store.Request{Title: "Revert " + id, Text: "Revert " + id, By: "admin", State: store.Queued, RevertOf: store.Reverts(id)})
	if err != nil {
		t.Fatal(err)
	}
	old, _ := e.ws.Head(e.ctx)
	// A restart cut the revert round off.
	if _, err := e.st.Transition(rv.ID, store.Working, store.From(store.Queued, func(x *store.Request) error {
		x.Base, x.Branch = old, "req/"+x.ID
		x.Rounds = append(x.Rounds, store.Round{N: 1, Kind: store.RoundRevert, Agent: CuttleAgent, StartedAt: time.Now()})
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	e.ws.commitOnMain(map[string]string{"units/overview/hmi/src/page.svelte": "<p/>\n"})
	e.b.Recover(e.ctx)
	e.step()
	r := e.want(rv.ID, store.Review)
	head, _ := e.ws.Head(e.ctx)
	if r.Base != head {
		t.Fatalf("base %q, main %q", r.Base, head)
	}
	d, _ := e.ws.Diff(e.ctx, r.Base, r.Latest().Commit)
	if got := fmt.Sprint(pathsOf(d)); got != "[units/lift/programs/main.st]" {
		t.Errorf("the card shows %s", got)
	}
	if err := e.approve(rv.ID); err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(rv.ID, store.Applied)
}

// A revert whose gated round fails gets no gate-fix round: no agent ever
// runs for a revert. Every path today gates a revert's own round (kind
// revert); this one, a revert in gating whose round is of another kind,
// is stopped only by the RevertOf guard in gate.
func TestRevertGetsNoGateFix(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	e.approve(id)
	e.step()
	e.want(id, store.Applied)
	e.setAdapter(&fake.Fake{Runner: failRunner{}, Script: "/nonexistent"})
	rv, err := e.st.CreateNew(store.Request{Title: "Revert " + id, Text: "Revert " + id, By: "admin", State: store.Queued, RevertOf: store.Reverts(id)})
	if err != nil {
		t.Fatal(err)
	}
	head, _ := e.ws.Head(e.ctx)
	files := clone(e.ws.commits[head].files)
	files["units/lift/FAIL"] = "x\n"
	c := e.ws.put(head, files, "round", nil)
	if _, err := e.st.Transition(rv.ID, store.Working, store.From(store.Queued, func(x *store.Request) error {
		x.Base, x.Branch = head, "req/"+x.ID
		x.Rounds = append(x.Rounds, store.Round{N: 1, Kind: store.RoundFirst, Agent: CuttleAgent, StartedAt: time.Now()})
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.Transition(rv.ID, store.Gating, store.From(store.Working, func(x *store.Request) error {
		x.Latest().Commit, x.Latest().Tree = c, treeOf(files)
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	e.step()
	r := e.want(rv.ID, store.Review)
	if len(r.Rounds) != 1 || r.Latest().Gate[0].OK || !hasFlag(r, store.FlagGateFailed) {
		t.Fatalf("rounds %d round %+v flags %+v", len(r.Rounds), r.Latest(), r.Flags)
	}
}

// A round a restart cuts off while the agent runs keeps the cost it had
// reported, so spent() counts it and the request's cap holds across
// restarts.
func TestCutOffRoundKeepsItsCost(t *testing.T) {
	e := setup(t, `echo "@cost 0.40"; echo "@cost 0.30"; sleep 30`)
	e.b.MaxRequestUSD = 1
	e.run.roundBudget = 2
	id := e.create("x", "lift")
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	l, err := e.run.take(e.ctx)
	if err != nil || l == nil {
		t.Fatalf("take: %v %v", l, err)
	}
	go func() { errc <- e.run.run(ctx, l.Lease, l.Round) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		r := e.get(id)
		if l := r.Latest(); l != nil && l.CostUSD == 0.40 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("the cost was never saved: %+v", r.Latest())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel() // the runner dies
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("round: %v", err)
	}
	r := e.want(id, store.Working)
	if l := r.Latest(); l.EndedAt != nil || l.CostUSD != 0.40 {
		t.Fatalf("cut-off round: %+v", l)
	}
	// Its lease lapses: a counted cut, the round kept with its cost.
	if err := e.b.endLease(id, l.Lease, runnerapi.ReasonLapsed, nil); err != nil {
		t.Fatal(err)
	}
	r = e.want(id, store.Queued)
	if spent(r) != 0.40 || r.Latest().Cut != store.CutLeaseLost || r.Interrupted != 1 || r.NextRound != store.RoundRestart {
		t.Fatalf("spent %v round %+v interrupted %d", spent(r), r.Latest(), r.Interrupted)
	}
	// The restart round's budget is what's left under the cap.
	e.run.adapter.(*fake.Fake).Script = writeScript(t, `echo "budget=$CUTTLE_BUDGET_USD"; echo "## Summary"`)
	e.step()
	r = e.get(id)
	if l := r.Latest(); l.Kind != store.RoundRestart || l.Final == nil || !strings.Contains(l.Final.Summary+fmt.Sprint(l.Final), "budget=0.60") {
		t.Fatalf("restart round: %+v %+v", l, l.Final)
	}
}

func writeScript(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "agent.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\ncat >/dev/null\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}
