package builder

// Takes whose answer the runner never got, uploads that go silent, and two
// programs on one token.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	httpfront "github.com/joyautomation/cuttle/internal/front"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

// A runner that only takes, never makes a call and takes again: three takes
// are undone and leave no trace, then each is an uncounted cut, and the
// request fails as it did before takes were undone. It can't hold the queue.
func TestTakeOnlyLoopEnds(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	var last *runnerapi.Lease
	takes := 0
	for ; takes < 50; takes++ {
		l, err := e.run.take(e.ctx) // ends the lease before it
		if err != nil {
			t.Fatal(err)
		}
		if l == nil {
			break // nothing left to take
		}
		r := e.get(id)
		undone := min(takes, runnerapi.UndoneTakesMax)
		if r.UndoneTakes != undone || r.UncountedCuts != takes-undone || r.Interrupted != 0 || len(r.Rounds) != 1 {
			t.Fatalf("take %d: undone %d uncounted %d interrupted %d rounds %d", takes+1, r.UndoneTakes, r.UncountedCuts, r.Interrupted, len(r.Rounds))
		}
		last = l
	}
	if want := runnerapi.UndoneTakesMax + runnerapi.UncountedCutsMax; takes != want || last == nil {
		t.Errorf("%d takes before the request failed, want %d", takes, want)
	}
	if r := e.want(id, store.Failed); !strings.Contains(r.FailedReason, "never started") {
		t.Errorf("reason %q", r.FailedReason)
	}
}

// The count is the request's, whichever process or token takes, and only an
// accepted upload starts it again.
func TestUndoneTakesReset(t *testing.T) {
	e := setup(t, editLift)
	id, _ := e.lease()
	e.run.take(e.ctx)
	l, err := e.run.take(e.ctx)
	if err != nil || l == nil {
		t.Fatal(err)
	}
	if r := e.get(id); r.UndoneTakes != 2 || r.LastCut != nil || r.Base == "" {
		t.Fatalf("undone %d last cut %+v", r.UndoneTakes, r.LastCut)
	}
	e.fetch(l)
	if r := e.get(id); r.UndoneTakes != 2 {
		t.Errorf("a fetch reset the count: %d", r.UndoneTakes)
	}
	if _, err := e.upload1(l, upBody(t, liftFiles, runnerapi.Result{})); err != nil {
		t.Fatal(err)
	}
	if r := e.get(id); r.UndoneTakes != 0 {
		t.Errorf("after an accepted upload: %d", r.UndoneTakes)
	}
}

// One call on the lease and the runner has it: a take after that is a cut,
// counted or not as ever.
func TestRetakeAfterACallIsACut(t *testing.T) {
	calls := map[string]func(e *env, l *runnerapi.Lease){
		"heartbeat": func(e *env, l *runnerapi.Lease) {
			e.b.Heartbeat(e.ctx, e.run.c, l.Lease, runnerapi.HeartbeatBody{Round: 1})
		},
		"events": func(e *env, l *runnerapi.Lease) { e.b.Events(e.ctx, e.run.c, l.Lease, 1, nil) },
		"upload": func(e *env, l *runnerapi.Lease) {
			e.b.Upload(e.ctx, e.run.c, l.Lease, 1, runnerapi.UploadBody{R: strings.NewReader("")})
		},
		"context": func(e *env, l *runnerapi.Lease) { e.fetch(l) },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			e := setup(t, editLift)
			id, l := e.lease()
			call(e, l)
			if l2, err := e.run.take(e.ctx); err != nil || l2 == nil {
				t.Fatalf("retake: %v %v", l2, err)
			}
			counted, uncounted := 0, 1
			if name == "context" {
				counted, uncounted = 1, 0
			}
			if r := e.get(id); r.UndoneTakes != 0 || r.UncountedCuts != uncounted || r.Interrupted != counted {
				t.Errorf("undone %d uncounted %d interrupted %d", r.UndoneTakes, r.UncountedCuts, r.Interrupted)
			}
		})
	}
	// Another token's call on the lease is not the runner's.
	e := setup(t, editLift)
	id, l := e.lease()
	other := e.run.c
	other.TokenID = "rt-other"
	e.b.Heartbeat(e.ctx, other, l.Lease, runnerapi.HeartbeatBody{Round: 1})
	e.run.take(e.ctx)
	if r := e.get(id); r.UndoneTakes != 1 || r.UncountedCuts != 0 {
		t.Errorf("another token's call: undone %d uncounted %d", r.UndoneTakes, r.UncountedCuts)
	}
}

// deadLease checks that every call on l is refused as lost and changes nothing.
func (e *env) deadLease(id string, l *runnerapi.Lease) {
	e.t.Helper()
	state := func() string { b, _ := json.Marshal(e.get(id)); return string(b) }
	before := state()
	_, herr := e.b.Heartbeat(e.ctx, e.run.c, l.Lease, runnerapi.HeartbeatBody{Round: l.Round})
	_, cerr := e.b.Context(e.ctx, e.run.c, l.Lease, l.Round)
	verr := e.b.Events(e.ctx, e.run.c, l.Lease, l.Round, []runnerapi.Event{{At: time.Now(), Kind: runnerapi.EventCost, Text: "5"}})
	_, uerr := e.upload1(l, upBody(e.t, liftFiles, runnerapi.Result{}))
	for name, err := range map[string]error{"heartbeat": herr, "context": cerr, "events": verr, "upload": uerr} {
		if codeOf(err) != runnerapi.CodeLeaseLost || reasonOf(err) != runnerapi.ReasonReleased {
			e.t.Errorf("%s on the undone lease: %v", name, err)
		}
	}
	if err := e.b.Release(e.ctx, e.run.c, l.Lease, runnerapi.ReleaseBody{Round: l.Round, Reason: "late"}); err != nil {
		e.t.Errorf("release on the undone lease: %v", err) // already over: no error, as ever
	}
	if after := state(); after != before {
		e.t.Errorf("a call on the undone lease changed the request:\n%s\n%s", before, after)
	}
}

// An undone lease stays dead, while the request waits and once it is leased
// again for the same round.
func TestUndoneLeaseStaysDead(t *testing.T) {
	e := setup(t, editLift)
	id, l1 := e.lease()
	if err := e.b.undoLostTake(id, l1.Lease); err != nil {
		t.Fatal(err)
	}
	if r := e.want(id, store.Queued); r.Lease != nil || len(r.Rounds) != 0 || r.UndoneTakes != 1 || r.UncountedCuts != 0 || r.LastCut != nil || r.Base != "" {
		t.Fatalf("not undone: %+v", r)
	}
	e.deadLease(id, l1)
	l2, err := e.run.take(e.ctx)
	if err != nil || l2 == nil || l2.Lease == l1.Lease || l2.Round != l1.Round {
		t.Fatalf("take: %+v %v", l2, err)
	}
	e.deadLease(id, l1)
	// Undoing the old one again takes nothing from the new one.
	if err := e.b.undoLostTake(id, l1.Lease); err != nil {
		t.Fatal(err)
	}
	if r := e.want(id, store.Working); r.Lease.ID != l2.Lease || r.UndoneTakes != 1 {
		t.Errorf("lease %+v undone %d", r.Lease, r.UndoneTakes)
	}
	e.fetch(l2)
	if _, err := e.upload1(l2, upBody(t, liftFiles, runnerapi.Result{})); err != nil {
		t.Errorf("the new lease: %v", err)
	}
}

// After a restart Cuttle can't know that no call was made: it counts.
func TestRetakeAfterRestartIsACut(t *testing.T) {
	e := setup(t, editLift)
	id, l := e.lease()
	b2 := &Builder{Store: e.st, WS: e.ws, Gate: e.gate, Twins: e.twins, Applier: e.ap, State: e.b.State, NautVersion: testNaut, Logf: e.b.Logf}
	if err := b2.recoverLeases(); err != nil {
		t.Fatal(err)
	}
	if err := b2.undoLostTake(id, l.Lease); err != nil {
		t.Fatal(err)
	}
	if r := e.want(id, store.Queued); r.UndoneTakes != 0 || r.UncountedCuts != 1 {
		t.Errorf("undone %d uncounted %d", r.UndoneTakes, r.UncountedCuts)
	}
}

type takeRes struct {
	l   *runnerapi.Lease
	err error
}

// poll starts a take of process and waits until it is among n waiting.
func (e *env) poll(ctx context.Context, process string, waitS, n int) chan takeRes {
	e.t.Helper()
	ch := make(chan takeRes, 1)
	go func() {
		l, err := e.b.Take(ctx, e.run.c, runnerapi.TakeBody{WaitS: &waitS, Process: process, Runner: e.run.info()})
		ch <- takeRes{l, err}
	}()
	e.waiting(n)
	return ch
}

func (e *env) waiting(n int) {
	e.t.Helper()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		e.b.l.mu.Lock()
		have := 0
		for _, w := range e.b.l.waiters {
			if !w.gone {
				have++
			}
		}
		e.b.l.mu.Unlock()
		if have == n {
			return
		}
		if time.Now().After(end) {
			e.t.Fatalf("%d polls waiting, want %d", have, n)
		}
	}
}

func soon(t *testing.T, what string, ch chan takeRes) takeRes {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(10 * time.Second):
		t.Fatalf("%s didn't answer", what)
	}
	return takeRes{}
}

// A new take ends its own process's older poll at once, with no lease, and
// gets the next one itself. Another process's poll stays.
func TestNewTakeRetiresTheOlderPoll(t *testing.T) {
	e := setup(t, editLift)
	old := e.poll(e.ctx, e.run.process, 50, 1)
	other := e.poll(e.ctx, strings.Repeat("cd", 16), 50, 2)
	now := e.poll(e.ctx, e.run.process, 50, 2)
	if r := soon(t, "the older poll", old); r.l != nil || r.err != nil {
		t.Fatalf("the older poll got %+v %v", r.l, r.err)
	}
	select {
	case r := <-other:
		t.Fatalf("the other process's poll ended: %+v", r)
	default:
	}
	e.waiting(2)
	id := e.create("x", "lift")
	if _, err := e.b.Step(e.ctx); err != nil {
		t.Fatal(err)
	}
	// The one waiting longest: the other process.
	r := soon(t, "the other process", other)
	if r.l == nil || r.l.Request != id {
		t.Fatalf("take: %+v %v", r.l, r.err)
	}
	_ = now
}

// The process takes again while the loop makes a round for its older poll:
// that lease reaches nobody and the new poll gets one of its own. It uses up
// the same three, or a runner could go on like that for ever.
func TestRetakeWhileTheRoundStarts(t *testing.T) {
	for _, tc := range []struct{ before, undone, uncounted int }{{0, 1, 0}, {runnerapi.UndoneTakesMax, runnerapi.UndoneTakesMax, 1}} {
		t.Run(fmt.Sprint(tc.before), func(t *testing.T) {
			e := setup(t, editLift)
			ws := &blockWS{memWS: e.ws, entered: make(chan struct{}), let: make(chan struct{})}
			e.b.WS = ws
			id := e.create("x", "lift")
			e.st.Update(id, func(x *store.Request) error { x.UndoneTakes = tc.before; return nil })
			old := e.poll(e.ctx, e.run.process, 50, 1)
			stepped := make(chan error, 1)
			go func() { _, err := e.b.Step(e.ctx); stepped <- err }()
			<-ws.entered
			l1 := *e.get(id).Lease
			now := e.poll(e.ctx, e.run.process, 50, 1)
			if r := soon(t, "the older poll", old); r.l != nil || r.err != nil {
				t.Fatalf("the older poll got %+v %v", r.l, r.err)
			}
			e.waiting(1) // the new one
			close(ws.let)
			if err := <-stepped; err != nil {
				t.Fatal(err)
			}
			if r := e.want(id, store.Queued); r.Lease != nil || len(r.Rounds) != 0 || r.UndoneTakes != tc.undone || r.UncountedCuts != tc.uncounted {
				t.Fatalf("lease %+v rounds %d undone %d uncounted %d", r.Lease, len(r.Rounds), r.UndoneTakes, r.UncountedCuts)
			}
			e.b.WS = e.ws
			if _, err := e.b.Step(e.ctx); err != nil {
				t.Fatal(err)
			}
			r := soon(t, "the new poll", now)
			if r.l == nil || r.l.Lease == l1.ID {
				t.Fatalf("the new poll: %+v %v", r.l, r.err)
			}
			e.deadLease(id, &runnerapi.Lease{Lease: l1.ID, Round: l1.Round})
		})
	}
}

// claimedWS stops the loop once, after it chose a poll for a round and before
// the round's lease is saved.
type claimedWS struct {
	*memWS
	b       *Builder
	once    sync.Once
	entered chan struct{}
	let     chan struct{}
}

func (w *claimedWS) Head(ctx context.Context) (string, error) {
	w.b.l.mu.Lock()
	claimed := false
	for _, x := range w.b.l.waiters {
		claimed = claimed || x.claimed
	}
	w.b.l.mu.Unlock()
	if claimed {
		w.once.Do(func() {
			close(w.entered)
			<-w.let
		})
	}
	return w.memWS.Head(ctx)
}

// The same a moment earlier: the new take finds no lease to undo, since none
// is saved yet. The one then made for the older poll must count all the same.
func TestRetakeBeforeTheLeaseIsSaved(t *testing.T) {
	for _, tc := range []struct{ before, undone, uncounted int }{{0, 1, 0}, {runnerapi.UndoneTakesMax, runnerapi.UndoneTakesMax, 1}} {
		t.Run(fmt.Sprint(tc.before), func(t *testing.T) {
			e := setup(t, editLift)
			ws := &claimedWS{memWS: e.ws, b: e.b, entered: make(chan struct{}), let: make(chan struct{})}
			e.b.WS = ws
			id := e.create("x", "lift")
			e.st.Update(id, func(x *store.Request) error { x.UndoneTakes = tc.before; return nil })
			old := e.poll(e.ctx, e.run.process, 50, 1)
			stepped := make(chan error, 1)
			go func() { _, err := e.b.Step(e.ctx); stepped <- err }()
			<-ws.entered
			if r := e.want(id, store.Queued); r.Lease != nil {
				t.Fatalf("a lease already: %+v", r.Lease)
			}
			now := e.poll(e.ctx, e.run.process, 50, 1)
			if r := soon(t, "the older poll", old); r.l != nil || r.err != nil {
				t.Fatalf("the older poll got %+v %v", r.l, r.err)
			}
			e.waiting(1) // the new one
			close(ws.let)
			if err := <-stepped; err != nil {
				t.Fatal(err)
			}
			if r := e.want(id, store.Queued); r.Lease != nil || len(r.Rounds) != 0 || r.UndoneTakes != tc.undone || r.UncountedCuts != tc.uncounted {
				t.Fatalf("lease %+v rounds %d undone %d uncounted %d", r.Lease, len(r.Rounds), r.UndoneTakes, r.UncountedCuts)
			}
			if _, err := e.b.Step(e.ctx); err != nil {
				t.Fatal(err)
			}
			if r := soon(t, "the new poll", now); r.l == nil || r.l.Request != id {
				t.Fatalf("the new poll: %+v %v", r.l, r.err)
			}
		})
	}
}

// A runner that hangs up while its round starts uses up the same three; a
// poll that ends because Cuttle was slow doesn't.
func TestHangingUpIsLimited(t *testing.T) {
	for _, hangUp := range []bool{true, false} {
		t.Run(fmt.Sprint(hangUp), func(t *testing.T) {
			e := setup(t, editLift)
			e.b.Times.Answer = 50 * time.Millisecond
			ws := &blockWS{memWS: e.ws, entered: make(chan struct{}), let: make(chan struct{})}
			e.b.WS = ws
			id := e.create("x", "lift")
			e.st.Update(id, func(x *store.Request) error { x.UndoneTakes = runnerapi.UndoneTakesMax; return nil })
			ctx, cancel := context.WithCancel(e.ctx)
			defer cancel()
			took := e.poll(ctx, e.run.process, 1, 1)
			stepped := make(chan error, 1)
			go func() { _, err := e.b.Step(e.ctx); stepped <- err }()
			<-ws.entered
			if hangUp {
				cancel()
			}
			soon(t, "the poll", took)
			close(ws.let)
			if err := <-stepped; err != nil {
				t.Fatal(err)
			}
			want := 0
			if hangUp {
				want = 1
			}
			if r := e.want(id, store.Queued); r.UncountedCuts != want {
				t.Errorf("uncounted %d, want %d", r.UncountedCuts, want)
			}
		})
	}
}

// hookStore runs list or update once, just before the store's own.
type hookStore struct {
	store.Store
	mu           sync.Mutex
	list, update func()
}

func (h *hookStore) once(f *func()) {
	h.mu.Lock()
	g := *f
	*f = nil
	h.mu.Unlock()
	if g != nil {
		g()
	}
}

func (h *hookStore) List() ([]store.Request, error) {
	h.once(&h.list)
	return h.Store.List()
}

func (h *hookStore) Update(id string, f func(*store.Request) error) (store.Request, error) {
	h.once(&h.update)
	return h.Store.Update(id, f)
}

// Two takes of one process at once: each finds no older poll as it comes in,
// and still only one of them ends up waiting.
func TestTwoTakesAtOnceLeaveOnePoll(t *testing.T) {
	e := setup(t, editLift)
	entered, let := make(chan struct{}), make(chan struct{})
	e.b.Store = &hookStore{Store: e.st, list: func() { close(entered); <-let }}
	wait := 50
	first := make(chan takeRes, 1)
	go func() {
		l, err := e.b.Take(e.ctx, e.run.c, runnerapi.TakeBody{WaitS: &wait, Process: e.run.process, Runner: e.run.info()})
		first <- takeRes{l, err}
	}()
	<-entered // past its look for older polls, not waiting yet
	second := e.poll(e.ctx, e.run.process, 50, 1)
	close(let)
	if r := soon(t, "the poll that was waiting", second); r.l != nil || r.err != nil {
		t.Fatalf("it got %+v %v", r.l, r.err)
	}
	e.waiting(1)
	id := e.create("x", "lift")
	if _, err := e.b.Step(e.ctx); err != nil {
		t.Fatal(err)
	}
	if r := soon(t, "the poll left", first); r.l == nil || r.l.Request != id {
		t.Fatalf("it got %+v %v", r.l, r.err)
	}
}

// A lease that comes for a poll whose process has taken again is undone, and
// the poll's answer carries none.
func TestRetiredPollGetsNoLease(t *testing.T) {
	e := setup(t, editLift)
	id, l := e.lease()
	got, err := e.b.give(e.ctx, &waiter{c: e.run.c, retired: true}, l)
	if got != nil || err != nil {
		t.Fatalf("the answer: %+v %v", got, err)
	}
	if r := e.want(id, store.Queued); r.Lease != nil || r.UndoneTakes != 1 {
		t.Errorf("lease %+v undone %d", r.Lease, r.UndoneTakes)
	}
	e.deadLease(id, l)
}

// The lease ends after the context call found it live and before it notes the
// fetch: the caller gets no files.
func TestContextOfALeaseThatJustEnded(t *testing.T) {
	e := setup(t, editLift)
	id, l := e.lease()
	e.b.Store = &hookStore{Store: e.st, update: func() {
		if err := e.b.endLease(id, l.Lease, runnerapi.ReasonReleased, nil); err != nil {
			t.Error(err)
		}
	}}
	cf, err := e.b.Context(e.ctx, e.run.c, l.Lease, l.Round)
	if err == nil {
		cf.Close()
	}
	if codeOf(err) != runnerapi.CodeLeaseLost {
		t.Fatalf("got %v, want lease_lost", err)
	}
	if r := e.want(id, store.Queued); r.Lease != nil {
		t.Errorf("lease %+v", r.Lease)
	}
}

// Two programs on one token, or a restart: one line a minute at most, and
// /instance says so for ten.
func TestTwoProgramsTold(t *testing.T) {
	e := setup(t, editLift)
	ck := e.clock()
	var mu sync.Mutex
	var lines []string
	e.b.Logf = func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		if s := fmt.Sprintf(f, a...); strings.Contains(s, "two programs") {
			lines = append(lines, s)
		}
	}
	zero := 0
	take := func(p string) {
		e.b.Take(e.ctx, e.run.c, runnerapi.TakeBody{WaitS: &zero, Process: strings.Repeat(p, 16), Runner: e.run.info()})
	}
	told := func(n int, shown bool) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if rs := e.b.Runners(); len(lines) != n || len(rs) != 1 || rs[0].TwoPrograms != shown {
			t.Fatalf("lines %q runners %+v", lines, rs)
		}
	}
	take("ab")
	take("ab")
	told(0, false)
	ck.add(runnerapi.TwoProgramsWithin)
	take("cd") // the old one was silent for a minute
	told(0, false)
	ck.add(runnerapi.TwoProgramsWithin - time.Second)
	take("ab")
	told(1, true)
	if !strings.Contains(lines[0], "dev-box") || strings.Contains(lines[0], strings.Repeat("ab", 4)) {
		t.Errorf("line %q", lines[0])
	}
	take("cd")
	take("ab")
	told(1, true)
	ck.add(59 * time.Second)
	take("cd")
	told(1, true)
	ck.add(time.Second)
	take("ab")
	told(2, true)
	ck.add(twoProgramsShown)
	told(2, false)
}

// deadlines is a body that notes the deadline each read had.
type deadlines struct {
	r   io.Reader
	at  time.Time
	all []time.Time
}

func (d *deadlines) Read(p []byte) (int, error) { d.all = append(d.all, d.at); return d.r.Read(p) }

// Every read of an upload has a minute, or what is left of the round.
func TestUploadIdleDeadline(t *testing.T) {
	e := setup(t, editLift)
	ck := e.clock()
	_, l := e.lease()
	e.fetch(l)
	up := func() ([]time.Time, time.Time, error) {
		d := &deadlines{r: bytes.NewReader(upBody(t, liftFiles, runnerapi.Result{}))}
		_, err := e.b.Upload(e.ctx, e.run.c, l.Lease, 1, runnerapi.UploadBody{R: d,
			SetDeadline: func(at time.Time) error { d.at = at; return nil }})
		return d.all, d.at, err
	}
	first := func(want time.Time, last time.Time) {
		t.Helper()
		all, end, err := up()
		if err != nil || len(all) == 0 || !all[0].Equal(want) || !end.Equal(last) {
			t.Fatalf("%v; deadlines %v, want %v, then %v (have %v)", err, all, want, last, end)
		}
	}
	first(ck.now().Add(runnerapi.UploadIdle), l.Deadline)
	first(ck.now().Add(runnerapi.UploadIdle), ck.now().Add(RetryReadMax)) // the retry of a saved one

	e = setup(t, editLift)
	ck = e.clock()
	_, l = e.lease()
	e.fetch(l)
	for left := l.Deadline.Sub(ck.now()) - 20*time.Second; left > 0; left -= 30 * time.Second {
		ck.add(min(left, 30*time.Second))
		e.b.Heartbeat(e.ctx, e.run.c, l.Lease, runnerapi.HeartbeatBody{Round: 1})
	}
	first(l.Deadline, l.Deadline)
}

// Over a real connection: an upload goes silent half way, with the
// connection open. Cuttle gives it up, and the same bytes are then taken.
func TestSilentUploadEnds(t *testing.T) {
	e := setup(t, editLift)
	e.b.Times.UploadIdle = 300 * time.Millisecond
	id, l := e.lease()
	e.fetch(l)
	bearer := "cuttle_rt_" + strings.Repeat("A", 43)
	srv := httptest.NewServer((&httpfront.Runner{Server: e.b, Logf: t.Logf, Lookup: func(b string) (runnerapi.Caller, error) {
		if b != bearer {
			return runnerapi.Caller{}, errors.New("unknown")
		}
		return e.run.c, nil
	}}).Handler())
	defer srv.Close()
	body := upBody(t, liftFiles, runnerapi.Result{})
	put := func(r io.Reader) (int, string, error) {
		req, _ := http.NewRequest(http.MethodPut, srv.URL+runnerapi.UploadPath(l.Lease, 1), r)
		req.ContentLength = int64(len(body))
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", runnerapi.ContentTar)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b), nil
	}
	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "PUT %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n",
		runnerapi.UploadPath(l.Lease, 1), bearer, runnerapi.ContentTar, len(body))
	c.Write(body[:len(body)/2])
	busy := func() bool { e.b.l.mu.Lock(); defer e.b.l.mu.Unlock(); return e.b.l.uploading[l.Lease] }
	for end := time.Now().Add(5 * time.Second); !busy(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the upload never started")
		}
	}
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	ans, _ := io.ReadAll(c) // the answer, and the connection is closed
	if !bytes.Contains(ans, []byte(runnerapi.CodeIncomplete)) {
		t.Fatalf("the silent upload was answered %q", ans)
	}
	if r := e.want(id, store.Working); endSaved(r.Latest()) {
		t.Fatalf("the round ended: %+v", r.Latest())
	}
	if st, b, err := put(bytes.NewReader(body)); err != nil || st != http.StatusOK {
		t.Fatalf("the same bytes again: %d %s %v", st, b, err)
	}
	// And a slow one that never stops for that long goes through (as a retry
	// of the saved upload here, which is read under the same rule).
	pr, pw := io.Pipe()
	go func() {
		for i := 0; i < 5; i++ {
			pw.Write(body[i*len(body)/5 : (i+1)*len(body)/5])
			time.Sleep(100 * time.Millisecond)
		}
		pw.Close()
	}()
	if st, b, err := put(pr); err != nil || st != http.StatusOK {
		t.Fatalf("a slow upload: %d %s %v", st, b, err)
	}
}
