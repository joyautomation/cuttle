package builder

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

// The hold: a person's queued request waits a moment for
// their own runner that just came off a round, before a pool runner that
// polls already gets it.

const holdMax = runnerapi.HeartbeatEvery + HoldSlack

// holdEnv is an env where admin's desk just worked a round to review, and
// a pool runner (poolA) may poll. It returns the desk's old lease too.
func holdEnv(t *testing.T) (*env, *clock, *fakeTokens, runnerapi.Caller, string) {
	e, _, tok := labelEnv(t, editLift)
	ck := e.clock()
	desk := deskOf("admin")
	tok.callers = []runnerapi.Caller{poolA, desk}
	e.run.c, e.run.leases = desk, runnerapi.LeaseVersion
	id := e.create("the desk's", "lift")
	e.step()
	r := e.want(id, store.Review)
	return e, ck, tok, desk, r.Latest().Lease
}

func TestHoldIsBoundedAndOnce(t *testing.T) {
	e, ck, _, _, _ := holdEnv(t)
	second, third := e.create("second", "lift"), e.create("third", "lift")
	for _, d := range []time.Duration{0, holdMax / 2, holdMax/2 - time.Millisecond} {
		ck.add(d)
		if got := e.polls(poolA); got != "" {
			t.Fatalf("the pool got it during the hold: %q", got)
		}
	}
	// The desk polls: it gets the second, and the third is held in turn.
	e.step()
	e.want(second, store.Review)
	if got := e.polls(poolA); got != "" {
		t.Fatalf("the pool got the third: %q", got)
	}
	ck.add(holdMax - time.Millisecond)
	if got := e.polls(poolA); got != "" {
		t.Fatalf("the pool got it 1 ms early: %q", got)
	}
	ck.add(time.Millisecond)
	if got := e.polls(poolA); got != "rt-a" {
		t.Fatalf("the hold's end: %q, want the pool", got)
	}
	// The desk comes off another round: the third had its hold.
	e.want(third, store.Queued)
	e.b.l.mu.Lock()
	s := e.b.l.runners["rt-admin"]
	s.freed, s.seen = ck.now(), ck.now()
	e.b.l.mu.Unlock()
	if got := e.polls(poolA); got != "rt-a" {
		t.Errorf("held a second time: %q", got)
	}
	fourth := e.create("fourth", "lift")
	if _, err := e.st.Transition(third, store.Rejected, nil); err != nil {
		t.Fatal(err)
	}
	e.steps() // the rejection's record
	if got := e.polls(poolA); got != "" {
		t.Errorf("control: the fourth has had none: %q", got)
	}
	e.want(fourth, store.Queued)
}

// Heartbeats from a runner that never polls don't move the end on.
func TestHoldIsNotRenewed(t *testing.T) {
	e, ck, _, desk, old := holdEnv(t)
	e.create("next", "lift")
	if got := e.polls(poolA); got != "" {
		t.Fatalf("not held: %q", got)
	}
	for range 3 {
		ck.add(holdMax / 3)
		if _, err := e.b.Heartbeat(e.ctx, desk, old, runnerapi.HeartbeatBody{Round: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.polls(poolA); got != "rt-a" {
		t.Errorf("after the bound: %q, want the pool", got)
	}
}

// A runner that learns its round ended, then disconnects before it polls,
// doesn't end the hold early: it runs to the bound, and no further.
func TestDisconnectDuringTheHold(t *testing.T) {
	e, ck, _, desk, old := holdEnv(t)
	e.create("next", "lift")
	if got := e.polls(poolA); got != "" {
		t.Fatalf("not held: %q", got)
	}
	ck.add(time.Second)
	if _, err := e.b.Heartbeat(e.ctx, desk, old, runnerapi.HeartbeatBody{Round: 1}); err != nil {
		t.Fatal(err)
	}
	ck.add(holdMax - time.Second - time.Millisecond)
	if got := e.polls(poolA); got != "" {
		t.Errorf("1 ms before the bound: %q", got)
	}
	ck.add(time.Millisecond)
	if got := e.polls(poolA); got != "rt-a" {
		t.Errorf("at the bound: %q, want the pool", got)
	}
}

// Who and what gets no hold.
func TestNoHold(t *testing.T) {
	type in struct {
		e    *env
		ck   *clock
		tok  *fakeTokens
		desk runnerapi.Caller
		old  string // the desk's ended lease
		next string // the queued request
	}
	update := func(x in, f func(*store.Request)) {
		if _, err := x.e.st.Update(x.next, func(r *store.Request) error { f(r); return nil }); err != nil {
			x.e.t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		do   func(in)
		held bool
	}{
		"control":                       {func(in) {}, true},
		"control: heard just within it": {func(x in) { x.ck.add(holdMax - time.Millisecond) }, true},
		"off: silent for the bound":     {func(x in) { x.ck.add(holdMax) }, false},
		"off: it said so": {func(x in) {
			if err := x.e.b.Release(x.e.ctx, x.desk, x.old, runnerapi.ReleaseBody{Round: 1}); err != nil {
				x.e.t.Fatal(err)
			}
		}, false},
		"the token file is broken": {func(x in) { x.tok.broken = true }, false},
		"off: revoked":             {func(x in) { x.tok.revoked["rt-admin"] = true }, false},
		"off: it polled, then went": {func(x in) {
			w := 1
			ctx, cancel := context.WithCancel(x.e.ctx)
			cancel()
			x.e.b.Step(x.e.ctx) // sees the round's end first
			x.e.b.Take(ctx, x.desk, runnerapi.TakeBody{WaitS: &w, Process: x.e.run.process, Runner: x.e.run.info(), Leases: runnerapi.LeaseVersion})
		}, false},
		"blocked": {func(x in) {
			info := x.e.run.info()
			info.NautVersion = "0.0.1"
			if _, err := x.e.b.Take(x.e.ctx, x.desk, runnerapi.TakeBody{Process: x.e.run.process, Runner: info}); codeOf(err) != runnerapi.CodeVersionMismatch {
				x.e.t.Fatal(err)
			}
		}, false},
		"its day is used up": {func(x in) {
			if _, err := x.e.b.Heartbeat(x.e.ctx, x.desk, x.old, runnerapi.HeartbeatBody{Round: 1, Budget: &runnerapi.Budget{Exhausted: true}}); err != nil {
				x.e.t.Fatal(err)
			}
		}, false},
		"it lacks a label": {func(x in) {
			x.e.setMap("version: 1\nneeds: {all: [in-plant]}\n")
			x.tok.callers[0].Labels = []string{"in-plant"}
		}, false},
		"control: it has the label": {func(x in) {
			x.e.setMap("version: 1\nneeds: {all: [in-plant]}\n")
			x.tok.callers[0].Labels, x.tok.callers[1].Labels = []string{"in-plant"}, []string{"in-plant"}
		}, true},
		"another person's request":     {func(x in) { update(x, func(r *store.Request) { r.By = "bob" }) }, false},
		"it carries another's comment": {func(x in) { update(x, func(r *store.Request) { r.Comments = []store.Comment{{By: "bob"}} }) }, false},
		"the pool runner had its last round": {func(x in) {
			at := x.ck.now()
			update(x, func(r *store.Request) {
				r.Rounds = []store.Round{{N: 1, Kind: store.RoundFirst, EndedAt: &at, UploadToken: "rt-a"}}
				r.NextRound = store.RoundAnswers
			})
		}, false},
		"the desk is a pool runner": {func(x in) { x.tok.callers[1].Scope = runnerapi.ScopePool }, false},
	} {
		t.Run(name, func(t *testing.T) {
			e, ck, tok, desk, old := holdEnv(t)
			x := in{e, ck, tok, desk, old, e.create("next", "lift")}
			c.do(x)
			want := "rt-a"
			if c.held {
				want = ""
			}
			if got := e.polls(poolA); got != want {
				t.Errorf("the pool runner's poll got %q, want %q", got, want)
			}
		})
	}
}

// A desk on another round holds nothing up. The slot lets nothing be taken
// then, so this asks hold itself.
func TestNoHoldWhileBusy(t *testing.T) {
	e, _, _, _, _ := holdEnv(t)
	e.create("its next round", "lift")
	behind := e.get(e.create("behind it", "lift"))
	box := &waiter{c: poolA}
	e.b.Step(e.ctx)
	if e.b.hold(behind, box, labelMap{}).IsZero() {
		t.Fatal("control: the desk is free, and nothing is held")
	}
	delete(e.b.l.holds, behind.ID)
	if l, err := e.run.take(e.ctx); err != nil || l == nil {
		t.Fatalf("take: %v %v", l, err)
	}
	e.b.Step(e.ctx)
	if until := e.b.hold(behind, box, labelMap{}); !until.IsZero() {
		t.Errorf("held until %v for a busy desk", until)
	}
}

// A restart during the hold ends it: the request goes to who polls first.
func TestRestartDuringTheHold(t *testing.T) {
	e, ck, tok, _, _ := holdEnv(t)
	id := e.create("next", "lift")
	if got := e.polls(poolA); got != "" {
		t.Fatalf("not held: %q", got)
	}
	e.b = &Builder{Store: e.st, WS: e.ws, Gate: e.gate, Twins: e.twins, Applier: e.ap, State: e.b.State, NautVersion: testNaut,
		Logf: e.b.Logf, Now: ck.now, Tokens: tok}
	if err := e.b.Recover(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.want(id, store.Queued)
	if got := e.polls(poolA); got != "rt-a" {
		t.Errorf("after the restart: %q, want the pool", got)
	}
}

// The loop sleeps through the hold and wakes at its end, not at the next
// sweep: here the sweep is an hour off.
func TestTheLoopWakesAtTheHoldsEnd(t *testing.T) {
	e, _, tok := labelEnv(t, editLift)
	desk := deskOf("admin")
	tok.callers = []runnerapi.Caller{poolA, desk}
	e.run.c = desk
	e.create("the desk's", "lift")
	e.step()
	e.b.Step(e.ctx)
	e.create("next", "lift")
	e.b.Times.Sweep = time.Hour
	const left = 500 * time.Millisecond
	end := time.Now().Add(left)
	e.b.l.mu.Lock()
	s := e.b.l.runners["rt-admin"]
	s.freed = end.Add(-holdMax)
	s.seen = end // heard since
	e.b.l.mu.Unlock()
	// A held step did no work: else the loop would spin until the end.
	e.b.l.mu.Lock()
	e.b.l.waiters = []*waiter{{c: poolA, done: make(chan *runnerapi.Lease, 1)}}
	e.b.l.mu.Unlock()
	if did, err := e.b.Step(e.ctx); did || err != nil || e.b.holdEnd.IsZero() {
		t.Fatalf("step: %v %v, hold ends %v", did, err, e.b.holdEnd)
	}
	e.b.l.mu.Lock()
	e.b.l.waiters = nil
	e.b.l.mu.Unlock()
	ctx, cancel := context.WithCancel(e.ctx)
	ran := make(chan struct{})
	go func() { defer close(ran); e.b.Run(ctx) }()
	defer func() { cancel(); <-ran }()
	wait := 10
	l, err := e.b.Take(ctx, poolA, runnerapi.TakeBody{WaitS: &wait, Process: e.run.process, Runner: e.run.info(), Leases: runnerapi.LeaseVersion})
	if err != nil || l == nil {
		t.Fatalf("no lease: %v %v", l, err)
	}
	if now := time.Now(); now.Before(end) {
		t.Errorf("taken %v before the hold's end", end.Sub(now))
	}
}

// lateTokens runs do when the loop reads the tokens: it has its list of
// polls then, and has claimed none.
type lateTokens struct {
	*fakeTokens
	do func()
}

func (l lateTokens) Callers() []runnerapi.Caller {
	l.do()
	return l.fakeTokens.Callers()
}

func (e *env) asks(c runnerapi.Caller) *waiter {
	return &waiter{c: c, body: runnerapi.TakeBody{Process: e.run.process, Runner: e.run.info(), Leases: runnerapi.LeaseVersion},
		done: make(chan *runnerapi.Lease, 1)}
}

func (e *env) setPolls(ws ...*waiter) {
	e.b.l.mu.Lock()
	defer e.b.l.mu.Unlock()
	e.b.l.waiters = ws
}

// register adds w to the polls that wait, once.
func (e *env) register(w *waiter) {
	e.b.l.mu.Lock()
	defer e.b.l.mu.Unlock()
	if !slices.Contains(e.b.l.waiters, w) {
		e.b.l.waiters = append(e.b.l.waiters, w)
	}
}

// The desk's own take arrives while the loop matches the pool's. It is no
// longer freed then, so nothing holds the request: the loop must see the poll.
func TestTheDeskPollsDuringTheMatch(t *testing.T) {
	e, _, tok, desk, _ := holdEnv(t)
	next := e.create("next", "lift")
	ctx, cancel := context.WithCancel(e.ctx)
	got := make(chan *runnerapi.Lease, 1)
	var once sync.Once
	e.b.Tokens = lateTokens{tok, func() {
		once.Do(func() {
			go func() {
				l, _ := e.b.Take(ctx, desk, e.asks(desk).body)
				got <- l
			}()
			for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
				e.b.l.mu.Lock()
				in := slices.ContainsFunc(e.b.l.waiters, func(w *waiter) bool { return w.c.TokenID == desk.TokenID })
				e.b.l.mu.Unlock()
				if in {
					return
				}
			}
			t.Error("the desk's poll never waited")
		})
	}}
	defer cancel()
	pool := e.asks(poolA)
	e.setPolls(pool)
	for range 2 { // the match, and the one made again
		if _, err := e.b.Step(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(pool.done) != 0 {
		t.Fatal("the pool runner got it while the desk was polling")
	}
	select {
	case l := <-got:
		if l == nil || l.Request != next {
			t.Errorf("the desk got %+v, want %s", l, next)
		}
	case <-time.After(10 * time.Second):
		t.Error("the desk got nothing")
	}
}

// What a poll that arrives during the match changes, in one step of the loop:
// only one that may take this request has the loop match again.
func TestWhoPollsDuringTheMatch(t *testing.T) {
	type in struct {
		e    *env
		tok  *fakeTokens
		next string
	}
	after := func(x in, uploaded string) {
		at := time.Now()
		if _, err := x.e.st.Update(x.next, func(r *store.Request) error {
			r.Rounds = []store.Round{{N: 1, Kind: store.RoundFirst, EndedAt: &at, UploadToken: uploaded}}
			r.NextRound = store.RoundAnswers
			return nil
		}); err != nil {
			x.e.t.Fatal(err)
		}
	}
	desk := deskOf("admin")
	for name, c := range map[string]struct {
		do   func(in)
		late runnerapi.Caller
		gone bool // the late poll is over already
		busy bool // the late poll has its round already
		pool bool // the pool's takes it in the same step
	}{
		"control: the owner's":           {late: desk},
		"another person's":               {late: deskOf("bob"), pool: true},
		"another pool runner":            {late: poolB, pool: true},
		"one that is over":               {late: desk, gone: true, pool: true},
		"one that has its round":         {late: desk, busy: true, pool: true},
		"revoked":                        {do: func(x in) { x.tok.revoked["rt-admin"] = true }, late: desk, pool: true},
		"the pool runner had last round": {do: func(x in) { after(x, "rt-a") }, late: desk, pool: true},
		"control: another had it":        {do: func(x in) { after(x, "rt-b") }, late: desk},
		"it lacks a label": {do: func(x in) {
			x.e.setMap("version: 1\nneeds: {all: [in-plant]}\n")
			x.tok.callers[0].Labels = []string{"in-plant"}
		}, late: desk, pool: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, ck, tok, _, _ := holdEnv(t)
			tok.callers = []runnerapi.Caller{poolA, desk, deskOf("bob"), poolB}
			x := in{e, tok, e.create("next", "lift")}
			if c.do != nil {
				c.do(x)
			}
			ck.add(holdMax) // nothing is held: the desk has been silent
			late := e.asks(c.late)
			late.gone, late.claimed = c.gone, c.busy
			e.b.Tokens = lateTokens{tok, func() { e.register(late) }}
			pool := e.asks(poolA)
			e.setPolls(pool)
			if _, err := e.b.Step(e.ctx); err != nil {
				t.Fatal(err)
			}
			if got := len(pool.done) == 1; got != c.pool {
				t.Errorf("the pool runner got it: %v, want %v", got, c.pool)
			}
			if len(late.done) != 0 {
				t.Error("the late poll got it in the same step")
			}
		})
	}
}

// A desk that polls during every match and drops before the next holds the
// pool's poll up once, and the request goes to the pool.
func TestADeskThatPollsAndDrops(t *testing.T) {
	e, ck, tok, desk, _ := holdEnv(t)
	e.create("next", "lift")
	ck.add(holdMax)
	e.b.Tokens = lateTokens{tok, func() { e.register(e.asks(desk)) }}
	pool := e.asks(poolA)
	for i, want := range []int{0, 1} {
		e.setPolls(pool) // the desk's last poll is gone
		if _, err := e.b.Step(e.ctx); err != nil {
			t.Fatal(err)
		}
		if len(pool.done) != want {
			t.Fatalf("match %d: the pool runner has %d leases, want %d", i+1, len(pool.done), want)
		}
	}
}

// One pool poll waits through several requests. That it was matched again for
// one of them says nothing about the next.
func TestTheSamePoolPollAndTheNextRequest(t *testing.T) {
	e, ck, tok, desk, _ := holdEnv(t)
	first, second := e.create("first", "lift"), e.create("second", "lift")
	ck.add(holdMax)
	var late *waiter // the desk's poll that arrives during the next match
	e.b.Tokens = lateTokens{tok, func() {
		if late != nil {
			e.register(late)
		}
	}}
	pool := e.asks(poolA)
	step := func(polls ...*waiter) {
		t.Helper()
		e.setPolls(polls...)
		if _, err := e.b.Step(e.ctx); err != nil {
			t.Fatal(err)
		}
		if len(pool.done) != 0 {
			t.Fatal("the pool runner got a request the desk asked for")
		}
	}
	for _, id := range []string{first, second} {
		late = e.asks(desk)
		step(pool)       // the match
		step(pool, late) // the one made again: the desk takes it
		select {
		case l := <-late.done:
			late = nil
			if l.Request != id {
				t.Fatalf("the desk got %s, want %s", l.Request, id)
			}
			if err := e.b.Release(e.ctx, desk, l.Lease, runnerapi.ReleaseBody{Round: l.Round}); err != nil {
				t.Fatal(err)
			}
			if _, err := e.st.Transition(id, store.Rejected, nil); err != nil {
				t.Fatal(err)
			}
			e.setPolls() // none waits while the record is made
			e.steps()
			ck.add(holdMax)
		default:
			t.Fatalf("the desk didn't get %s", id)
		}
	}
}
