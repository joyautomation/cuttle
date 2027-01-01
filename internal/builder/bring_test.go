package builder

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/rollout"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/system"
)

// killed is Reef's end at one of its steps.
type killed struct{}

// world is the builder a with b and c, which do what the go-ahead says at once, but for what a test changes. What
// it holds outlives a start of Reef.
type world struct {
	*orderEnv
	fr     *fakeRemote
	ck     *clock
	landed rollout.Landed
	runs   map[string]map[string]string   // by instance and unit
	off    map[string]func(*rollout.Seen) // what is wrong with one
	named  []string                       // "b h", each time that an instance is brought to a version
	at     map[string]time.Time           // when
	letter map[string]string              // versions by a short name
	failed bool                           // the units here take nothing
	unread func() bool                    // the last go-ahead can't be read now, nil: it can
	steps  int                            // done so far: each write and each push is two
	die    int                            // the one that Reef ends at, 0: none
}

const every = "shared/limits.yaml" // a file that each unit reads

func newWorld(t *testing.T) *world {
	e, fr, ck := remoteEnv(t)
	_, m := fleetOf(t, e, fr)
	fr.noCI = true
	w := &world{orderEnv: withOrderGate(e), fr: fr, ck: ck, off: map[string]func(*rollout.Seen){}, at: map[string]time.Time{}, letter: map[string]string{m: "old"},
		landed: rollout.Landed{Term: 1, Number: 7, Hash: "h7", Commits: map[string]string{"a": m, "b": m, "c": m}},
		runs:   map[string]map[string]string{"a": {"lift": m}, "b": {"well": m, "tank": m}, "c": {"booster": m}}}
	fr.remoteMain = m
	fr.onPush = w.push
	w.wire()
	return w
}

// wire gives the builder its plant.
func (w *world) wire() {
	b := w.b
	b.Store, b.Remote, b.Fleet, b.Applier, b.Instance, b.Now = dying{w.st, w}, w.fr, w, w, "a", w.ck.now
	b.RemoteTimes = RemoteTimes{Poll: 10 * time.Second, Start: time.Minute, Timeout: 10 * time.Minute}
	b.RolloutTimes = RolloutTimes{Look: 15 * time.Second}
	b.Runs = func(string) (map[string]string, error) { return maps.Clone(w.runs["a"]), nil }
	b.System = func(c string) (*system.System, error) {
		x := w.ws.commits[c]
		if x == nil {
			return nil, errors.New("no such commit")
		}
		return system.Parse([]byte(x.files["system.yaml"]))
	}
	b.init()
}

func (w *world) step1() {
	w.steps++
	if w.steps == w.die {
		panic(killed{})
	}
}

// dying is the store of a Reef that can end before and after each write.
type dying struct {
	store.Store
	w *world
}

func (d dying) Update(id string, fn func(*store.Request) error) (store.Request, error) {
	d.w.step1()
	r, err := d.Store.Update(id, fn)
	d.w.step1()
	return r, err
}

func (d dying) Transition(id string, to store.State, fn func(*store.Request) error) (store.Request, error) {
	d.w.step1()
	r, err := d.Store.Transition(id, to, fn)
	d.w.step1()
	return r, err
}

// push is what the remote does with PushMain: it asks who, and names those in a go-ahead (remote.targets).
func (w *world) push(ctx context.Context, commit string) error {
	w.step1()
	to, err := w.b.MayHave(ctx, commit, w.landed)
	if err != nil {
		return err
	}
	next, some := maps.Clone(w.landed.Commits), false
	for _, n := range []string{"a", "b", "c"} {
		if next[n] == commit {
			some = true
		} else if to(n) {
			some = true
			next[n] = commit
			w.named = append(w.named, n+" "+w.name(commit))
			w.at[n+" "+w.name(commit)] = w.ck.now()
		}
	}
	if !some {
		return &RefusedError{Here: true, Why: "no instance may have this version yet, so main doesn't go to the git server"}
	}
	if !maps.Equal(next, w.landed.Commits) {
		w.landed.Commits = next
		w.landed.Number++
		w.landed.Hash = fmt.Sprint("h", w.landed.Number)
	}
	w.step1()
	return nil
}

func (w *world) name(commit string) string {
	if n := w.letter[commit]; n != "" {
		return n
	}
	for _, r := range w.all() {
		if r.Merge == commit {
			return r.ID
		}
	}
	return commit
}

func (w *world) Landed(context.Context) (rollout.Landed, error) {
	if w.unread != nil && w.unread() {
		return rollout.Landed{}, errors.New("a disk")
	}
	return w.landed, nil
}

func (w *world) Own(context.Context) map[string]rollout.Unit {
	out := map[string]rollout.Unit{}
	for u, c := range w.runs["a"] {
		out[u] = rollout.Unit{Commit: c, Healthy: true}
	}
	return out
}

func (w *world) Seen(name string) rollout.Seen {
	s := rollout.Seen{CanReport: true, Heard: true, OK: true, Boot: "1", Term: w.landed.Term, Number: w.landed.Number, Hash: w.landed.Hash, Units: map[string]rollout.Unit{}}
	if w.off[name] == nil {
		for u := range w.runs[name] {
			w.runs[name][u] = w.landed.Commits[name]
		}
	}
	for u, c := range w.runs[name] {
		s.Units[u] = rollout.Unit{Commit: c, Healthy: true}
	}
	if f := w.off[name]; f != nil {
		f(&s)
	}
	return s
}

func (w *world) Apply(ctx context.Context, req contract.ApplyRequest) (contract.ApplyResult, error) {
	w.ap.fail = w.failed
	if !w.failed {
		w.runs["a"]["lift"] = req.Commit
	}
	res, err := w.ap.Apply(ctx, req)
	return res, err
}

// refuses has an instance go back from a version.
func (w *world) refuses(name string, commit func() string) {
	w.off[name] = func(s *rollout.Seen) {
		for u, x := range s.Units {
			x.Refused = commit()
			s.Units[u] = x
		}
	}
}

func silent(s *rollout.Seen) { s.Heard = false }

// turn is what Reef does in one look: the loop's steps, and the look at the instances.
func (w *world) turn() {
	w.t.Helper()
	for range 20 {
		did, err := w.b.Step(w.ctx)
		if err != nil {
			w.t.Fatal(err)
		}
		if !did {
			break
		}
	}
	if err := w.b.bringOn(w.ctx); err != nil {
		w.t.Fatal(err)
	}
	w.wayOn()
	w.ck.add(15 * time.Second)
}

func (w *world) turns(d time.Duration) {
	w.t.Helper()
	for end := w.ck.now().Add(d); w.ck.now().Before(end); {
		w.turn()
	}
}

// again is a new start of Reef, on what the last one saved.
func (w *world) again() {
	w.t.Helper()
	old := w.b
	w.b = &Builder{Store: w.st, WS: w.ws, Gate: w.g, Twins: w.twins, Sink: w.sink, ContextBuilder: ctxWriter{}, State: old.State, Attachments: old.Attachments,
		NautVersion: testNaut, Timeout: old.Timeout, Logf: old.Logf}
	w.wire()
	w.ok(w.b.Recover(w.ctx))
}

func (w *world) approved(change map[string]string) string {
	w.t.Helper()
	id := w.inReview(change)
	w.ok(w.approve(id))
	return id
}

func (w *world) approvedRevert(target string) string {
	w.t.Helper()
	id := w.revert(target)
	for range 5 {
		if w.get(id).State == store.Review {
			break
		}
		w.one()
	}
	w.want(id, store.Review)
	w.ok(w.approve(id))
	return id
}

func (w *world) brought(want ...string) {
	w.t.Helper()
	if !slices.Equal(w.named, want) {
		w.t.Errorf("brought %v, want %v", w.named, want)
	}
}

func (w *world) stopped(id, box string, why rollout.Why) {
	w.t.Helper()
	if o := w.get(id).Rollout; !o.Stopped() || o.Stop.Box != box || o.Stop.Why != why || o.Stop.At.IsZero() {
		w.t.Fatalf("%s: %+v, the stop %+v, want %s at %s", id, o, o.Stop, why, box)
	}
}

func (w *world) allAt(id string) {
	w.t.Helper()
	m := w.get(id).Merge
	if !maps.Equal(w.landed.Commits, map[string]string{"a": m, "b": m, "c": m}) {
		w.t.Errorf("not all are at %s (%s): %v", id, m, w.landed.Commits)
	}
}

// A change goes to the builder's own units, then to b, then to c, each after the one before was well for its window.
func TestAChangeGoesFromOneInstanceToTheNext(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	w.brought("a " + h)
	if r := w.want(h, store.Applied); r.Shown() != store.RollingOut || !slices.Equal(r.Rollout.Has, []string{"a"}) {
		t.Errorf("%s %+v", r.Shown(), r.Rollout)
	}
	next := w.approved(map[string]string{every: "next"})
	w.turns(29 * time.Minute)
	if want := []string{"a " + h, "b " + h, "c " + h, "a " + next, "b " + next, "c " + next}; !slices.Equal(w.named, want) {
		t.Fatalf("%v", w.named)
	}
	for _, id := range []string{h, next} {
		if d := w.at["b "+id].Sub(w.at["a "+id]); d < 5*time.Minute || d > 6*time.Minute {
			t.Errorf("b after %v", d)
		}
		if d := w.at["c "+id].Sub(w.at["b "+id]); d < 5*time.Minute || d > 6*time.Minute {
			t.Errorf("c after %v", d)
		}
	}
	w.turns(6 * time.Minute)
	// The word of b and c lets the next one have it, and makes nothing "applied" (rollout's own rule).
	if r := w.get(next); r.Shown() != store.AppliedHere || r.Rollout.End != store.RolloutDone || len(r.Rollout.Has) != 3 {
		t.Errorf("%s %+v", r.Shown(), r.Rollout)
	}
	w.allAt(next)
	if len(w.ap.calls) != 2 {
		t.Errorf("the units here were applied %d times", len(w.ap.calls))
	}
}

// Reef ends before or after any write and any push of a change, and starts again. Nobody gets it before its turn, and
// all get it, and what is on its way touches no unit here once those have it.
func TestAKillAtEachStepOfARollout(t *testing.T) {
	run := func(t *testing.T, die int) (steps int) {
		w := newWorld(t)
		h := w.approved(map[string]string{every: "h"})
		w.steps, w.die = 0, die
		dead := false
		for range 100 {
			func() {
				defer func() {
					if x := recover(); x != nil {
						if x != (killed{}) {
							panic(x)
						}
						dead = true
					}
				}()
				w.turn()
			}()
			if dead && w.die > 0 {
				w.die = 0
				before := slices.Clone(w.named)
				applied, calls := w.get(h).State == store.Applied, len(w.ap.calls)
				w.again()
				if applied && len(w.ap.calls) != calls {
					t.Error("the start touched the units here")
				}
				if len(w.named) > len(before) && len(before) > 0 {
					t.Errorf("the start brought it on: %v, then %v", before, w.named)
				}
			}
			if r := w.get(h); r.Shown() == store.Applied {
				break
			}
		}
		if die > 0 && !dead {
			t.Fatal("it never ended")
		}
		w.brought("a "+h, "b "+h, "c "+h)
		if w.get(h).Rollout.End != store.RolloutDone {
			t.Fatalf("%+v", w.get(h).Rollout)
		}
		if w.at["b "+h].Sub(w.at["a "+h]) < 5*time.Minute || w.at["c "+h].Sub(w.at["b "+h]) < 5*time.Minute {
			t.Errorf("too early: %v", w.at)
		}
		w.allAt(h)
		return w.steps
	}
	n := run(t, 0)
	if n < 16 {
		t.Fatalf("only %d steps", n)
	}
	for i := 1; i <= n; i++ {
		t.Run(fmt.Sprint(i), func(t *testing.T) { run(t, i) })
	}
}

// b goes back from the change. It stops there, also over a start, and c never hears of it. Then the revert goes to those
// that have it, quickly, and c has nothing to do for it.
func TestAStopAndTheRevert(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.refuses("b", func() string { return w.get(h).Merge })
	w.turn()
	next := w.approved(map[string]string{every: "next"})
	w.turns(20 * time.Minute)
	w.stopped(h, "b", rollout.Refused)
	w.again()
	w.turns(20 * time.Minute)
	w.brought("a "+h, "b "+h)
	w.want(next, store.Approved)
	if to, err := w.b.MayHave(w.ctx, w.get(h).Merge, w.landed); err != nil || to("a") || to("c") {
		t.Errorf("a stopped one may go on: %v", err)
	}

	delete(w.off, "b")
	rv := w.approvedRevert(h)
	w.st.Transition(next, store.Review, nil) //nolint:errcheck // it isn't in this
	w.named = nil
	w.turns(5 * time.Minute)
	w.brought("a "+rv, "b "+rv, "c "+rv)
	if d := w.at["b "+rv].Sub(w.at["a "+rv]); d < time.Minute || d > 2*time.Minute {
		t.Errorf("b waited %v for its revert", d)
	}
	if o := w.get(rv).Rollout; o.End != store.RolloutDone || w.get(h).Rollout.End != store.RolloutReverted {
		t.Errorf("%+v", o)
	}
	w.allAt(rv)
}

// While the revert waits for its turn the change goes to nobody else.
func TestAnApprovedRevertStopsTheSpread(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	w.approvedRevert(h)
	for range 60 {
		w.ok(w.b.bringOn(w.ctx))
		w.ck.add(15 * time.Second)
	}
	w.brought("a " + h)
}

// c has the change, the last one, and is silent; b doesn't take the revert. The revert reaches all that have the change,
// and then it stops: it is never shown as applied.
func TestARevertThatOneDoesNotTake(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	for !slices.Contains(w.named, "c "+h) {
		w.turn()
	}
	rv := w.approvedRevert(h)
	w.refuses("b", func() string { return w.get(rv).Merge })
	w.named = nil
	w.turns(4 * time.Minute)
	w.brought("a "+rv, "b "+rv, "c "+rv)
	w.stopped(rv, "b", rollout.Refused)
	if s := w.get(rv).Shown(); s != store.Stopped {
		t.Errorf("shown as %s", s)
	}
}

// The units here don't take the revert. The others that have the change get it all the same.
func TestARevertThatTheUnitsHereDoNotTake(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	for !slices.Contains(w.named, "c "+h) {
		w.turn()
	}
	rv := w.approvedRevert(h)
	w.failed, w.named = true, nil
	w.turns(3 * time.Minute)
	w.want(rv, store.ApplyFailed)
	w.brought("a "+rv, "b "+rv, "c "+rv)
	w.stopped(rv, "a", rollout.OwnFailed)

	// Any other change that they don't take goes to nobody else.
	w = newWorld(t)
	w.failed = true
	h = w.approved(map[string]string{every: "h"})
	w.turns(20 * time.Minute)
	w.brought("a " + h)
	w.stopped(h, "a", rollout.OwnFailed)
}

// The change is on one of three, its revert is on main and its push was stopped. The next change takes all of them along.
func TestARevertWhosePushWasStopped(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	rv := w.approvedRevert(h)
	push := w.fr.onPush
	w.fr.onPush = func(context.Context, string) error { return errors.New("no answer") }
	w.turn()
	w.want(rv, store.Applying)
	if _, err := w.b.Stop(w.ctx, rv, "ana", api.StopBody{Phase: api.StopPush}); err != nil {
		t.Fatal(err)
	}
	w.fr.onPush = push
	w.turn()
	if o := w.get(h).Rollout; o.End != store.RolloutReverted {
		t.Fatalf("%+v", o)
	}
	next := w.approved(map[string]string{"units/well/programs/main.st": "next"})
	w.turns(20 * time.Minute)
	if r := w.get(next); r.Rollout == nil || r.Rollout.End != store.RolloutDone {
		t.Fatalf("%s %+v", r.State, r.Rollout)
	}
	w.allAt(next)
}

// The git server doesn't answer: it is asked again, less and less often, and the log has it once. The window goes on.
func TestAGoAheadThatDoesNotGetThrough(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	push, tries, said := w.fr.onPush, 0, 0
	w.fr.onPush = func(context.Context, string) error { tries++; return errors.New("no answer") }
	w.b.Logf = func(f string, a ...any) {
		if strings.Contains(fmt.Sprintf(f, a...), "no answer") {
			said++
		}
	}
	look := func(d time.Duration) {
		for end := w.ck.now().Add(d); w.ck.now().Before(end); w.ck.add(15 * time.Second) {
			if err := w.b.bringOn(w.ctx); err != nil {
				w.b.roundTrouble(err)
			}
		}
	}
	look(35 * time.Minute)
	if tries < 8 || tries > 12 || said != 1 {
		t.Errorf("%d tries in half an hour, %d lines", tries, said)
	}
	if o := w.get(h).Rollout; !o.Open() || o.Stopped() {
		t.Fatalf("%+v", o)
	}
	w.fr.onPush = push
	for range 20 {
		if len(w.named) < 2 {
			look(15 * time.Second)
		}
	}
	w.brought("a "+h, "b "+h)
}

// Another go-ahead of ours turns out to have landed as the first one is pushed: that ends no request, it is asked again.
func TestAnotherGoAheadLandedMeanwhile(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	push := w.fr.onPush
	w.fr.onPush = func(ctx context.Context, c string) error {
		w.landed.Number, w.landed.Hash = w.landed.Number+1, "taken up"
		w.fr.onPush = push
		return push(ctx, c)
	}
	w.turn()
	w.want(h, store.Applying)
	w.brought()
	w.turns(time.Minute)
	w.want(h, store.Applied)
	w.brought("a " + h)
}

func TestWhoMayHave(t *testing.T) {
	try := func(commit string) *store.Rollout {
		return &store.Rollout{Tries: []store.RolloutTry{{Commit: "older"}, {Commit: commit, Boxes: []rollout.Box{{Name: "a"}, {Name: "b"}}}}}
	}
	stopped, done := try("m"), try("m")
	stopped.Stop, done.End = &store.RolloutStop{}, store.RolloutDone
	last := rollout.Landed{Term: 1, Number: 4, Hash: "h"}
	give := func(commit string, l rollout.Landed) *grant { return &grant{commit, l, []string{"b"}} }
	for name, c := range map[string]struct {
		on     *store.Rollout
		revert string // the merge of its revert, which has no rollout
		g      *grant
		commit string
		want   string // of a and b
		err    bool
	}{
		"nothing is on its way":    {nil, "", nil, "m", "ab", false},
		"it is done":               {done, "", nil, "m", "ab", false},
		"no push is made":          {try("m"), "", nil, "m", "", false},
		"a push":                   {try("m"), "", give("m", last), "m", "b", false},
		"a push of another one":    {try("m"), "", give("x", last), "m", "", false},
		"a push of the try before": {try("m"), "", give("older", last), "older", "", false},
		"above it":                 {try("m"), "", give("m", last), "above", "", false},
		"stopped meanwhile":        {stopped, "", give("m", last), "m", "", false},
		"another number":           {try("m"), "", give("m", rollout.Landed{Term: 1, Number: 3, Hash: "h"}), "m", "", true},
		"another hash":             {try("m"), "", give("m", rollout.Landed{Term: 1, Number: 4, Hash: "x"}), "m", "", true},
		"another term":             {try("m"), "", give("m", rollout.Landed{Term: 2, Number: 4, Hash: "h"}), "m", "", true},
		"its revert has no other":  {try("m"), "rv", nil, "rv", "ab", false},
		"beside its revert":        {try("m"), "rv", nil, "m", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t, editLift)
			h := e.create("h", "lift")
			e.ends(h, store.Applied, func(r *store.Request) { r.Merge, r.Rollout = "m", c.on })
			if c.revert != "" {
				e.ends(e.create("rv", "lift"), store.Applying, func(r *store.Request) { r.RevertOf, r.Merge = store.Reverts(h), c.revert })
			}
			e.b.setGrant(c.g)
			to, err := e.b.MayHave(e.ctx, c.commit, last)
			got := ""
			for _, n := range []string{"a", "b"} {
				if to != nil && to(n) {
					got += n
				}
			}
			if (err != nil) != c.err || (to == nil) != c.err || got != c.want {
				t.Errorf("%q, %v", got, err)
			}
			if c.g == nil { // and at a start, before there is a Builder
				if to, err := WhoAtStart(e.st, e.ws)(e.ctx, c.commit, last); err != nil || to("a") != (c.want == "ab") {
					t.Errorf("at the start: %v", err)
				}
			}
		})
	}
}

// Without the git server or the key nobody can say who has what: it holds main, the log says so, and nothing is asked.
func TestAStartThatCanNotGoOn(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	said := ""
	w.b.Logf = func(f string, a ...any) { said += fmt.Sprintf(f, a...) }
	w.fr.signs = false
	w.b.goRound(w.ctx)
	if !strings.Contains(said, h) || w.get(h).Rollout.End != "" {
		t.Errorf("%q", said)
	}
}

// Run looks by itself, and ends with its context.
func TestTheLoopGoesRound(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	w.b.RolloutTimes = RolloutTimes{Window: time.Nanosecond, Least: time.Nanosecond, Look: time.Millisecond}
	w.b.Now = time.Now
	ctx, end := context.WithCancel(w.ctx)
	ended := make(chan error, 1)
	go func() { ended <- w.b.Run(ctx) }()
	for range 500 {
		if w.get(h).Rollout.End == store.RolloutDone {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	end()
	<-ended
	w.allAt(h)
}

// Those that have the bad change come right after the builder's own, whatever system.yaml says.
func TestFreezeOfARevert(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	m := w.get(h).Merge
	w.landed.Commits["c"], w.runs["c"]["booster"] = m, m // c has it, b doesn't
	back := w.env.onMain(map[string]string{every: "older"})
	r := w.get(h)
	r.ID, r.RevertOf = "rv", store.Reverts(h)
	got, err := w.b.freezeFor(w.ctx, r, back)
	got = withoutRan(got)
	want := []rollout.Box{{Name: "a", Runs: []string{"lift"}, Back: true}, {Name: "c", Runs: []string{"booster"}, Back: true}, {Name: "b", Runs: []string{"tank", "well"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%v %+v", err, got)
	}
	r.RevertOf = ""
	if got, err = w.b.freezeFor(w.ctx, r, back); err != nil || slices.ContainsFunc(got, func(b rollout.Box) bool { return b.Back }) || got[1].Name != "b" {
		t.Errorf("no revert: %v %+v", err, got)
	}
}

// The first push of a revert arrived and its answer didn't. Made again, it brings the revert to nobody else: b has to
// wait until the units here were well with it.
func TestARevertsFirstPushMadeAgain(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	for !slices.Contains(w.named, "c "+h) {
		w.turn()
	}
	rv := w.approvedRevert(h)
	push, tries := w.fr.onPush, 0
	w.fr.onPush = func(ctx context.Context, c string) error {
		tries++
		if err := push(ctx, c); err != nil || tries > 2 {
			return err
		}
		return errors.New("no answer")
	}
	w.named = nil
	for range 40 {
		if w.get(rv).State == store.Applied {
			break
		}
		if tries > 0 {
			w.brought("a " + rv)
		}
		w.turn()
	}
	if w.want(rv, store.Applied); tries < 3 {
		t.Fatalf("%d tries", tries)
	}
	if d := w.at["b "+rv].Sub(w.at["a "+rv]); len(w.named) > 1 && d < time.Minute {
		t.Errorf("b had it after %v", d)
	}
}

// What is on its way is the revert from its approval on, and nothing goes on that has stopped, that the units here are
// at, or of which nobody knows who comes first.
func TestWhatIsOnTheWay(t *testing.T) {
	open := func() *store.Rollout {
		return &store.Rollout{Tries: []store.RolloutTry{{Commit: "m", Boxes: []rollout.Box{{Name: "a"}, {Name: "b"}}}}}
	}
	h := store.Request{ID: "h", State: store.Applied, Merge: "m", Rollout: open()}
	for name, c := range map[string]struct {
		rv   store.Request
		want string
	}{
		"in review":  {store.Request{State: store.Review}, "h"},
		"approved":   {store.Request{State: store.Approved}, ""},
		"merged":     {store.Request{State: store.Applying, Merge: "r"}, ""},
		"on its way": {store.Request{State: store.Applying, Merge: "r", Rollout: open()}, "rv"},
	} {
		c.rv.ID, c.rv.RevertOf = "rv", store.Reverts("h")
		got := ""
		if r := onTheWay([]store.Request{h, c.rv}); r != nil {
			got = r.ID
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if !canBring(h) {
		t.Error("h can't go on")
	}
	h.Rollout.Tries[0].Boxes = nil
	if canBring(h) {
		t.Error("without instances it would go to everybody")
	}
}

// A stop that is saved between the look and the push: no push is made.
func TestAStopJustBeforeThePush(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.turn()
	r := w.get(h)
	w.st.Update(h, func(x *store.Request) error { //nolint:errcheck // seen below
		x.Rollout.Stop = &store.RolloutStop{Stop: rollout.Stop{Why: rollout.ByHand}}
		return nil
	})
	w.fr.onPush = func(context.Context, string) error { t.Error("a push"); return nil }
	if err := w.b.bringTo(w.ctx, r, w.landed, []string{"b"}); err != nil || !w.get(h).Rollout.Stopped() {
		t.Error(err)
	}
}

// Only what is on its way is gone back from, and only by an instance that has something to do for it.
func TestWhoGoesBack(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{"units/well/programs/main.st": "h"})
	w.turn()
	m := w.get(h).Merge
	w.landed.Commits = map[string]string{"a": m, "b": m, "c": w.landed.Commits["c"]}
	w.runs["b"]["well"] = m
	to := w.env.onMain(map[string]string{"units/well/programs/main.st": "older"})
	back := func(of string) (out []string) {
		t.Helper()
		r := w.get(h)
		r.ID, r.RevertOf = "rv", store.Reverts(of)
		got, err := w.b.freezeFor(w.ctx, r, to)
		w.ok(err)
		for _, x := range got {
			if x.Back {
				out = append(out, x.Name)
			}
		}
		return out
	}
	if got := back(h); !slices.Equal(got, []string{"b"}) {
		t.Errorf("its revert: %v", got)
	}
	if got := back("another"); got != nil {
		t.Errorf("a revert of another change: %v", got)
	}
	w.st.Update(h, func(x *store.Request) error { x.Rollout.End = store.RolloutDone; return nil }) //nolint:errcheck // seen below
	if got := back(h); got != nil || w.get(h).Rollout.Open() {
		t.Errorf("a revert of a change that is out: %v", got)
	}
}

// The last go-ahead can't be read as the first push is due. No push is made, and the request isn't ended by it.
func TestALastGoAheadThatCannotBeRead(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{every: "h"})
	w.unread = func() bool { return w.get(h).Merge != "" }
	for range 4 {
		w.b.Step(w.ctx) //nolint:errcheck // what it leaves is looked at
		w.ck.add(time.Minute)
	}
	w.want(h, store.Applying)
	w.brought()
	w.unread = nil
	w.turns(time.Minute)
	w.want(h, store.Applied)
	w.brought("a " + h)
}

// The state folder is from a copy made while h was on its way: a had it, and b came next. Since then h reached all, and n, for b's
// tank alone, is on its way and at b. The card in the copy is still open, and it takes b back for nobody, also when a person lets
// it go on.
func TestAnOlderCardTakesNobodyBack(t *testing.T) {
	w := newWorld(t)
	h := w.approved(map[string]string{"units/lift/programs/main.st": "h", "units/well/programs/main.st": "h"})
	w.turn()
	w.brought("a " + h)
	hm := w.get(h).Merge
	n := w.env.onMain(map[string]string{"units/tank/programs/main.st": "n"})
	w.letter[n] = "n"
	w.landed = rollout.Landed{Term: 1, Number: w.landed.Number + 3, Hash: "live", Commits: map[string]string{"a": hm, "b": n, "c": hm}}
	w.fr.remoteMain, w.named = n, nil
	w.again()
	w.turn()
	w.stopped(h, "b", rollout.NotSigned)
	if s := w.get(h).Rollout.Stop; !strings.Contains(s.Said, "b may run "+n) {
		t.Errorf("%+v", s)
	}
	_, err := w.b.Store.Update(h, func(r *store.Request) error { r.Rollout.Stop = nil; return nil })
	w.ok(err)
	w.turns(30 * time.Minute)
	w.stopped(h, "b", rollout.NotSigned)
	w.brought()
}
