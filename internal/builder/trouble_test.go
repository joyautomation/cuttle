package builder

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

var errDown = errors.New("dial tcp: i/o timeout")

// quiet: there is nothing to do.
func (e *orderEnv) quiet(what string) {
	e.t.Helper()
	if did, err := e.b.Step(e.ctx); did || err != nil {
		e.t.Fatalf("%s: %v %v", what, did, err)
	}
}

// approvedRevert is a plant with a remote, and a revert that was just approved.
func approvedRevert(t *testing.T) (*orderEnv, *fakeRemote, *clock, string) {
	t.Helper()
	e, fr, ck, target := remoteOrder(t)
	rv := e.revert(target)
	e.one()
	e.want(rv, store.Review)
	e.ok(e.approve(rv))
	return e, fr, ck, rv
}

// Wherever the remote stops to answer, a revert waits there, says so, is tried less and
// less often, and goes on from there when the remote is back.
func TestARevertWaitsForARemoteThatIsDown(t *testing.T) {
	green := []CIResult{{State: CIPass, Seen: true}}
	for _, c := range []struct {
		at    string
		steps int // that go well before
		state store.State
		phase store.RemotePhase
		set   func(*fakeRemote, error)
	}{
		{"checkmain", 0, store.Approved, store.RemoteFailed, func(f *fakeRemote, err error) { f.mainErr = err }},
		{"pushbranch", 1, store.Approved, store.RemoteStaged, func(f *fakeRemote, err error) { f.pushErr = err }},
		{"ci", 2, store.Approved, store.RemoteWaiting, func(f *fakeRemote, err error) { f.ciErr = err }},
		{"checkmain", 2, store.Approved, store.RemoteWaiting, func(f *fakeRemote, err error) { f.mainErr = err }}, // green, right before it lands
		{"pushmain", 2, store.Applying, store.RemoteWaiting, func(f *fakeRemote, err error) { f.pushMain = err }},
	} {
		e, fr, ck, rv := approvedRevert(t)
		fr.ci = green
		for range c.steps {
			e.one()
		}
		ck.add(11 * time.Second)
		c.set(fr, errDown)
		before := fr.count(c.at)
		wait := 10 * time.Second
		for i := range 7 {
			e.one()
			r := e.want(rv, c.state)
			if r.Remote == nil || r.Remote.Phase != c.phase || r.Remote.Trouble != store.TroubleDown || !strings.Contains(r.Remote.Detail, errDown.Error()) || r.Decision == nil {
				t.Fatalf("%s, try %d: %+v", c.at, i+1, r.Remote)
			}
			if n := fr.count(c.at) - before; n != i+1 {
				t.Fatalf("%s: asked %d times in %d tries", c.at, n, i+1)
			}
			if e.b.errs[rv] != 0 {
				t.Fatalf("%s: it counts as an error", c.at)
			}
			ck.add(wait - time.Second)
			e.quiet(c.at + ": not due yet")
			ck.add(time.Second)
			wait = min(2*wait, 5*time.Minute)
		}
		ck.add(time.Hour) // longer than CI may take
		c.set(fr, nil)
		for range 4 {
			if e.get(rv).State == store.Applied {
				break
			}
			e.one()
			if r := e.get(rv); r.Remote.Trouble != "" {
				t.Errorf("%s: the remote is back, and the trouble stays: %+v", c.at, r.Remote)
			}
			ck.add(11 * time.Second)
		}
		e.want(rv, store.Applied)
		if e.b.pushTries[rv] != 0 {
			t.Errorf("%s: the tries stay counted", c.at)
		}
	}
}

// CI still runs when the remote is back after an outage longer than CI may take: it gets
// its whole time again, and no more than that.
func TestAnOutageIsNotCITime(t *testing.T) {
	e, fr, ck, rv := approvedRevert(t)
	e.one()
	e.one() // the branch is up
	fr.ciErr = errDown
	ck.add(11 * time.Second)
	e.one()
	if r := e.want(rv, store.Approved); r.Remote.Trouble != store.TroubleDown {
		t.Fatalf("%+v", r.Remote)
	}
	fr.ciErr = nil
	fr.ci = []CIResult{{State: CIPending, Seen: true}}
	ck.add(2 * e.b.RemoteTimes.Timeout)
	e.one()
	if r := e.want(rv, store.Approved); r.Remote.Phase != store.RemoteWaiting || r.Remote.Trouble != "" {
		t.Fatalf("the remote is back: %+v", r.Remote)
	}
	ck.add(e.b.RemoteTimes.Timeout - time.Second)
	e.one()
	e.want(rv, store.Approved)
	ck.add(e.b.RemoteTimes.Poll)
	e.one()
	if r := e.want(rv, store.Approved); r.Remote.Trouble != store.TroubleCIRunning {
		t.Errorf("CI had its time: %+v", r.Remote)
	}
}

// Main at the remote was moved by hand: a revert waits until somebody puts that right.
func TestARevertWaitsWhenTheRemotesMainWasMoved(t *testing.T) {
	for _, steps := range []int{0, 2} {
		e, fr, ck, rv := approvedRevert(t)
		fr.ci = []CIResult{{State: CIPass, Seen: true}}
		for range steps {
			e.one()
		}
		fr.mainErr = &RefusedError{Why: "it holds abc", Diverged: true}
		for range 4 {
			ck.add(6 * time.Minute)
			e.one()
			if r := e.want(rv, store.Approved); r.Remote.Trouble != store.TroubleDiverged || !strings.Contains(r.Remote.Detail, "it holds abc") {
				t.Fatalf("after %d steps: %+v", steps, r.Remote)
			}
		}
		fr.mainErr = nil
		for range 3 {
			if e.get(rv).State != store.Applied {
				ck.add(6 * time.Minute)
				e.one()
			}
		}
		e.want(rv, store.Applied)
	}
}

// Wherever the remote refuses a revert before its merge, the revert waits there and is tried
// again: a person can put the token right, or send it onto the plant.
func TestARevertWaitsForARemoteThatRefuses(t *testing.T) {
	for _, c := range []struct {
		at    string
		steps int
		phase store.RemotePhase
		set   func(*fakeRemote, error)
	}{
		{"checkmain", 0, store.RemoteFailed, func(f *fakeRemote, err error) { f.mainErr = err }},
		{"pushbranch", 1, store.RemoteStaged, func(f *fakeRemote, err error) { f.pushErr = err }},
		{"ci", 2, store.RemoteWaiting, func(f *fakeRemote, err error) { f.ciErr = err }},
		{"checkmain", 2, store.RemoteWaiting, func(f *fakeRemote, err error) { f.mainErr = err }},
	} {
		e, fr, ck, rv := approvedRevert(t)
		fr.ci = []CIResult{{State: CIPass, Seen: true}}
		for range c.steps {
			e.one()
		}
		c.set(fr, &RefusedError{Why: "bad credential"})
		for i := range 5 {
			ck.add(6 * time.Minute)
			e.one()
			r := e.want(rv, store.Approved)
			if r.Remote.Phase != c.phase || r.Remote.Trouble != store.TroubleRefused || !strings.Contains(r.Remote.Detail, "refuses it") ||
				!strings.Contains(r.Remote.Detail, "bad credential") || r.Decision == nil || hasFlag(r, store.FlagRemoteRefused) || e.b.errs[rv] != 0 {
				t.Fatalf("%s, try %d: %+v %+v", c.at, i+1, r.Remote, r.Flags)
			}
		}
		c.set(fr, nil)
		for range 4 {
			if e.get(rv).State != store.Applied {
				ck.add(6 * time.Minute)
				e.one()
			}
		}
		e.want(rv, store.Applied)
	}
}

// CI that is red, never starts or doesn't end keeps a revert waiting, with a word for each,
// and it is read again, less and less often.
func TestARevertWaitsForItsCI(t *testing.T) {
	red := CIResult{State: CIFail, Seen: true, Detail: "tests of lift", URL: "https://ci.example/1"}
	for _, c := range []struct {
		word store.Trouble
		ci   CIResult
		says string
	}{
		{store.TroubleCIRed, red, "tests of lift"},
		{store.TroubleCINone, CIResult{State: CIPending}, "no required check appeared"},
		{store.TroubleCIRunning, CIResult{State: CIPending, Seen: true, URL: "https://ci.example/1"}, "didn't finish"},
	} {
		e, fr, ck, rv := approvedRevert(t)
		e.one()
		e.one()
		fr.ci = []CIResult{c.ci}
		ck.add(11 * time.Minute) // longer than CI may take
		wait := 10 * time.Second
		for i := range 7 {
			e.one()
			r := e.want(rv, store.Approved)
			if g := r.Remote; g.Trouble != c.word || g.Phase != store.RemoteWaiting || g.Staged == "" || !strings.Contains(g.Detail, c.says) || g.URL != c.ci.URL ||
				g.CheckedAt == nil || !g.CheckedAt.Equal(ck.now().UTC()) || r.Decision == nil || hasFlag(r, store.FlagCIFailed) || e.b.errs[rv] != 0 {
				t.Fatalf("%s, read %d: %+v %+v", c.word, i+1, g, r.Flags)
			}
			if fr.branches[rv] == "" {
				t.Fatalf("%s: its branch is gone, so CI can't run again", c.word)
			}
			ck.add(wait - time.Second)
			e.quiet(string(c.word) + ": not due yet")
			ck.add(time.Second)
			wait = min(2*wait, 5*time.Minute)
		}
		// Somebody runs it again: it has its whole time, and a green one lands.
		fr.ci = []CIResult{{State: CIPending, Seen: true}}
		if c.word != store.TroubleCIRunning {
			e.one()
			if r := e.want(rv, store.Approved); r.Remote.Trouble != "" || e.b.pushTries[rv] != 0 {
				t.Errorf("%s: CI runs again: %+v, %d tries", c.word, r.Remote, e.b.pushTries[rv])
			}
			ck.add(e.b.RemoteTimes.Timeout - time.Second)
			e.one()
			if r := e.want(rv, store.Approved); r.Remote.Trouble != "" {
				t.Errorf("%s: CI has time left: %+v", c.word, r.Remote)
			}
		}
		fr.ci = []CIResult{{State: CIPass, Seen: true}}
		ck.add(6 * time.Minute)
		e.one()
		if r := e.want(rv, store.Applied); r.Remote.Trouble != "" {
			t.Errorf("%s: %+v", c.word, r.Remote)
		}
	}
}

// While a revert waits for a red CI, a person can still take it back.
func TestAPersonStopsARevertWithARedCI(t *testing.T) {
	e, fr, ck, rv := approvedRevert(t)
	fr.ci = []CIResult{{State: CIFail, Seen: true}}
	e.one()
	e.one()
	ck.add(11 * time.Second)
	e.one()
	if r := e.want(rv, store.Approved); e.b.remoteWait(r) != api.StopCI {
		t.Fatalf("it offers no stop: %+v", r.Remote)
	}
	if _, err := e.b.Stop(e.ctx, rv, "ana", api.StopBody{Phase: api.StopCI}); err != nil {
		t.Fatal(err)
	}
	if r := e.want(rv, store.Review); r.Remote.Trouble != "" || r.Decision != nil {
		t.Errorf("%+v", r.Remote)
	}
}

// Any other request ends: its approval when the remote refuses it, when its CI is red,
// never starts or doesn't end, or when main was moved; and all of it when the remote is down.
func TestWhatDoesNotWaitForTheRemote(t *testing.T) {
	e, fr, ck, _ := remoteOrder(t)
	x := e.inReview(over("x"))
	e.ok(e.approve(x))
	fr.mainErr = &RefusedError{Why: "bad credential"}
	e.one()
	if r := e.want(x, store.Review); r.Remote.Trouble != "" || !hasFlag(r, store.FlagRemoteRefused) {
		t.Errorf("refused: %+v %+v", r.Remote, r.Flags)
	}
	for _, res := range []CIResult{{State: CIFail, Seen: true}, {State: CIPending}, {State: CIPending, Seen: true}} {
		e, fr, ck, _ = remoteOrder(t)
		x = e.inReview(over("x"))
		e.ok(e.approve(x))
		e.one()
		e.one()
		fr.ci = []CIResult{res}
		ck.add(11 * time.Minute)
		e.one()
		if r := e.want(x, store.Review); r.Remote.Trouble != "" || !hasFlag(r, store.FlagCIFailed) {
			t.Errorf("%+v: %+v %+v", res, r.Remote, r.Flags)
		}
	}
	e, fr, _, _ = remoteOrder(t)
	x = e.inReview(over("x"))
	e.ok(e.approve(x))
	fr.mainErr = errDown
	for range MaxErrors {
		if _, err := e.b.Step(e.ctx); err == nil {
			t.Error("another request's try is no error")
		}
	}
	if r := e.want(x, store.Failed); r.Remote != nil {
		t.Errorf("%+v", r.Remote)
	}
	e, fr, _, _ = remoteOrder(t)
	x = e.inReview(over("x"))
	e.ok(e.approve(x))
	fr.mainErr = &RefusedError{Why: "moved", Diverged: true}
	e.one()
	e.want(x, store.Review)
}

// While a revert waits, other requests are checked, and a run isn't stopped for a try,
// also one that takes longer than any wait. After it the revert is first again.
func TestChecksGoOnWhileARevertWaits(t *testing.T) {
	for _, steps := range []int{0, 1, 2} { // the last: merged, and its push of main fails
		e, fr, ck, rv := approvedRevert(t)
		fr.ci = []CIResult{{State: CIPass, Seen: true}}
		if steps == 2 {
			e.one()
			e.one()
		}
		for range steps % 2 {
			e.one()
		}
		fr.mainErr, fr.pushErr, fr.pushMain = errDown, errDown, errDown
		if steps == 2 {
			fr.mainErr = nil
		}
		ck.add(11 * time.Second)
		e.one()
		if r := e.get(rv); r.Remote.Trouble != store.TroubleDown || holdsMain(r) != (steps > 0) {
			t.Fatalf("%d: %+v", steps, r.Remote)
		}
		x, y := e.checked(over("x")), e.checked(over("y"))
		end := make(chan struct{})
		e.g.held.Store(x, func(ctx context.Context) ([]store.GateStep, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-end:
				return pass(ctx)
			}
		})
		if did, err := e.during(x, func() {
			ck.add(time.Hour) // due, and still no reason to stop
			e.b.Wake()
			time.Sleep(100 * time.Millisecond)
			close(end)
		}); !did || err != nil {
			t.Fatalf("%d: %v %v", steps, did, err)
		}
		e.want(x, store.Review)
		n := len(fr.log)
		e.one()
		if len(fr.log) == n || e.get(y).State != store.Gating {
			t.Errorf("%d: the revert is due, and y came first", steps)
		}
		e.one()
		e.want(y, store.Review)
	}
}

// While the push of a merged revert waits, checks go on, and nothing else does: no other
// approval, a revert's neither, is staged, merged or applied before it is through.
func TestNothingLandsBeforeAMergedRevertThatWaits(t *testing.T) {
	e, fr, ck, target := remoteOrder(t)
	e.b.Remote = nil
	other := e.onPlant(over("other"))
	e.b.Remote = fr
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	rv := e.revert(target)
	e.one()
	e.ok(e.approve(rv))
	e.one()
	e.one()
	fr.pushMain = errDown
	ck.add(11 * time.Second)
	e.one()
	if r := e.want(rv, store.Applying); !holdsMain(r) || r.Remote.Trouble != store.TroubleDown {
		t.Fatalf("not merged, or its push doesn't wait: %+v", r.Remote)
	}
	x := e.inReview(over("x"))
	second := e.revert(other)
	e.one()
	e.want(second, store.Review)
	e.ok(e.approve(x))
	e.ok(e.approve(second))
	head, _ := e.ws.Head(e.ctx)
	stages, merges, applies := e.ws.stages, e.ws.merges, len(e.ap.calls)
	wait := 10 * time.Second
	for i := range 4 {
		e.quiet("between two tries")
		ck.add(wait)
		wait *= 2
		n := fr.count("pushmain")
		e.one()
		if fr.count("pushmain") != n+1 {
			t.Errorf("try %d: the step wasn't the push", i+1)
		}
		e.want(rv, store.Applying)
		e.want(x, store.Approved)
		e.want(second, store.Approved)
		if h, _ := e.ws.Head(e.ctx); h != head || e.ws.stages != stages || e.ws.merges != merges || len(e.ap.calls) != applies {
			t.Fatalf("try %d: something went before the revert", i+1)
		}
	}
	fr.pushMain = nil
	ck.add(wait)
	e.one()
	e.want(rv, store.Applied)
	if len(e.ap.calls) != applies+1 {
		t.Errorf("%d applies", len(e.ap.calls)-applies)
	}
}

// A revert that waits and is due goes past a request that is out for CI. One that isn't
// due doesn't, nor does it go past another revert that waits.
func TestWhoGoesPastWhileARevertWaits(t *testing.T) {
	e, fr, ck, target := remoteOrder(t)
	x := e.inReview(over("x"))
	rv := e.revert(target)
	e.one()
	e.ok(e.approve(rv))
	fr.mainErr = errDown
	e.one()
	fr.mainErr = nil
	e.ok(e.approve(x))
	e.one()
	e.one()
	if r := e.get(x); !holdsMain(r) {
		t.Fatalf("x isn't out for CI: %+v", r.Remote)
	}
	ck.add(time.Hour)
	e.one()
	if r := e.get(x); holdsMain(r) || !wasPutBack(r) || !holdsMain(e.get(rv)) {
		t.Errorf("the revert is due, and x keeps main: %+v", r.Remote)
	}

	// The second revert waits behind the first, whose commit is out.
	fr.pushErr = errDown
	e.one()
	second := e.revert(target)
	e.one()
	e.want(second, store.Review)
	e.ok(e.approve(second))
	e.quiet("the first holds main")
	if r := e.get(rv); !holdsMain(r) || r.Remote.Trouble != store.TroubleDown {
		t.Errorf("the first revert was put back: %+v", r.Remote)
	}
	y := e.checked(over("y"))
	e.one()
	e.want(y, store.Review) // the second is no reason to hold up checks either
}

// A clock that is set back doesn't put off the next try: it is on the clock that only
// goes forward. And a try that something else holds up doesn't make the loop spin.
func TestTheNextTry(t *testing.T) {
	e, fr, _, rv := approvedRevert(t)
	e.b.Now = time.Now
	fr.mainErr = errDown
	e.one()
	if due := e.b.ciDue[rv]; !strings.Contains(due.String(), " m=+") {
		t.Errorf("due by the clock on the wall: %v", due)
	}
	e, fr, _, rv = approvedRevert(t)
	e.one()
	e.b.Now = time.Now
	e.one() // pushed, and the wait for CI begins
	if due := e.b.ciDue[rv]; !strings.Contains(due.String(), " m=+") {
		t.Errorf("CI is due by the clock on the wall: %v", due)
	}
	fr.ci = []CIResult{{State: CIPending, Seen: true}}
	e.b.ciDue[rv] = time.Now()
	e.one()
	if due := e.b.ciDue[rv]; !strings.Contains(due.String(), " m=+") {
		t.Errorf("CI is due again by the clock on the wall: %v", due)
	}
	e.b.ciDue[rv] = time.Now().Add(-time.Hour)
	if d, ok := e.b.ciWait(); !ok || d < 500*time.Millisecond || d > time.Second {
		t.Errorf("the loop waits %v", d)
	}
}

// deadlined says how long the revert's question may take.
type deadlined struct {
	*fakeRemote
	in time.Duration
}

func (d *deadlined) CheckMain(ctx context.Context, head string) error {
	d.in = 0
	if t, ok := ctx.Deadline(); ok {
		d.in = time.Until(t)
	}
	return d.fakeRemote.CheckMain(ctx, head)
}

func TestARevertAsksTheRemoteBriefly(t *testing.T) {
	e, fr, _, _ := approvedRevert(t)
	d := &deadlined{fakeRemote: fr}
	e.b.Remote = d
	e.one()
	if d.in <= 0 || d.in > 15*time.Second {
		t.Errorf("it may take %v", d.in)
	}
	e, fr, _, _ = remoteOrder(t)
	d = &deadlined{fakeRemote: fr}
	e.b.Remote = d
	e.ok(e.approve(e.inReview(over("x"))))
	e.one()
	if d.in != 0 {
		t.Errorf("another request's: %v", d.in)
	}
}

// Cuttle started again without the remote: a revert that was on its way there merges.
func TestARevertWithoutTheRemoteItWaitedFor(t *testing.T) {
	for steps := range 3 {
		e, fr, _, rv := approvedRevert(t)
		for range steps {
			e.one()
		}
		if steps == 0 {
			fr.mainErr = errDown
			e.one()
		}
		e.b.Remote, e.b.ciDue = nil, map[string]time.Time{}
		x := e.checked(over("x"))
		e.one()
		if r := e.want(rv, store.Applied); r.Remote != nil || e.b.errs[rv] != 0 {
			t.Errorf("after %d steps: %+v", steps, r.Remote)
		}
		e.want(x, store.Gating)
	}
}

// What a person does ends the wait: a withdrawal, a stop, and a new approval, which is
// tried at once.
func TestAPersonAndARevertThatWaits(t *testing.T) {
	e, fr, _, rv := approvedRevert(t)
	fr.mainErr = errDown
	e.one()
	if w := waitingTurn([]store.Request{e.get(rv)}, e.get(rv), turnView{gating: "x"}); w != nil {
		t.Errorf("the card says two things: %+v", w)
	}
	if _, err := e.b.Stop(e.ctx, rv, "ana", api.StopBody{Phase: api.StopMerge, Round: 1, Reason: "no"}); err != nil {
		t.Fatal(err)
	}
	e.want(rv, store.Rejected)

	e, fr, _, rv = approvedRevert(t)
	e.one()
	fr.pushErr = errDown
	e.one()
	if _, err := e.b.Stop(e.ctx, rv, "ana", api.StopBody{Phase: api.StopCI}); err != nil {
		t.Fatal(err)
	}
	if r := e.want(rv, store.Review); r.Remote.Trouble != "" {
		t.Errorf("stopped: %+v", r.Remote)
	}

	e, fr, _, rv = approvedRevert(t)
	fr.mainErr = errDown
	e.one()
	_, err := e.st.Transition(rv, store.Review, func(x *store.Request) error { x.Decision = nil; return nil })
	e.ok(err)
	e.ok(e.approve(rv))
	n := fr.count("checkmain")
	e.one()
	if fr.count("checkmain") != n+1 {
		t.Error("approved again, and not tried")
	}
	// A shutdown isn't the remote's trouble.
	e, _, _, rv = approvedRevert(t)
	ctx, cancel := context.WithCancel(e.ctx)
	cancel()
	if err := e.b.remoteStop(ctx, e.get(rv), context.Canceled); !errors.Is(err, context.Canceled) || e.get(rv).Remote != nil {
		t.Errorf("shut down: %v %+v", err, e.get(rv).Remote)
	}
	// The card hears of it.
	a := store.Request{Remote: &store.RemoteGate{}}
	b := store.Request{Remote: &store.RemoteGate{Trouble: store.TroubleDown}}
	if remoteStep(a) == remoteStep(b) {
		t.Error("the trouble is no change for the card")
	}
}

// A revert that waited, and goes back to review because main moved and its new checks fail,
// leaves no next try, which would keep the loop awake, and no trouble.
func TestARevertThatStopsWaitingLeavesNothing(t *testing.T) {
	e, fr, ck, target := remoteOrder(t)
	x := e.inReview(over("x"))
	rv := e.revert(target)
	e.one()
	e.ok(e.approve(rv))
	fr.mainErr = errDown
	e.one()
	for _, d := range []time.Duration{11, 21, 41} {
		ck.add(d * time.Second)
		e.one()
	}
	e.want(rv, store.Approved) // next try in 80 s
	fr.mainErr = nil
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	e.ok(e.approve(x))
	e.one()
	e.one()
	ck.add(11 * time.Second)
	e.one()
	e.want(x, store.Applied)
	e.want(rv, store.Approved)
	e.g.held.Store(rv, func(ctx context.Context) ([]store.GateStep, error) {
		return []store.GateStep{{Unit: "lift", Step: store.StepCheck, OK: false}}, nil
	})
	ck.add(80 * time.Second)
	e.one()
	r := e.get(rv)
	if r.State == store.Approved || r.State.Terminal() {
		t.Fatalf("scenario not reached: %s", r.State)
	}
	if d, ok := e.b.ciWait(); ok {
		t.Errorf("a due time is left for a request in %s; the loop wakes every %v", r.State, d)
	}
	if r.Remote != nil && r.Remote.Trouble != "" {
		t.Errorf("trouble %q stays on a request in %s", r.Remote.Trouble, r.State)
	}
}

// A merged revert whose push waits ends when Cuttle runs without the remote. It waits for
// nothing then, and doesn't say so.
func TestAMergedRevertThatEndsHasNoTrouble(t *testing.T) {
	e, fr, ck, rv := approvedRevert(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	e.one()
	e.one()
	fr.pushMain = errDown
	ck.add(11 * time.Second)
	e.one()
	e.want(rv, store.Applying)
	e.b.Remote, e.b.ciDue = nil, map[string]time.Time{}
	for range MaxErrors {
		e.b.Step(e.ctx)
	}
	r := e.want(rv, store.ApplyFailed)
	if r.Remote == nil || r.Remote.Trouble != "" {
		t.Errorf("trouble %+v stays on a request that ended as %s", r.Remote, r.State)
	}
}

// A person ends the wait while a try is under way: the click wins, and the try writes nothing.
func TestAPersonDuringATry(t *testing.T) {
	for _, down := range []bool{true, false} {
		e, fr, _, rv := approvedRevert(t)
		if down {
			fr.mainErr = errDown
		}
		fr.onCheckMain = func() {
			fr.onCheckMain = nil
			if _, err := e.b.Stop(e.ctx, rv, "ana", api.StopBody{Phase: api.StopMerge, Round: 1, Reason: "no"}); err != nil {
				t.Errorf("withdraw: %v", err)
			}
		}
		did, err := e.b.Step(e.ctx)
		r := e.want(rv, store.Rejected)
		if err != nil || !did || e.b.errs[rv] != 0 {
			t.Errorf("down=%v: %v %v errs %d", down, did, err, e.b.errs[rv])
		}
		if r.Remote != nil && r.Remote.Trouble != "" {
			t.Errorf("down=%v: the try wrote on a withdrawn request: %+v", down, r.Remote)
		}
		head, _ := e.ws.Head(e.ctx)
		for range 3 {
			e.b.Step(e.ctx)
		}
		if h, _ := e.ws.Head(e.ctx); e.ws.merges != 1 || len(e.b.ciDue) != 0 {
			t.Errorf("down=%v: merges %d, head moved %v, due %v", down, e.ws.merges, h != head, e.b.ciDue)
		}
	}
	// Stop waiting for CI while a read of CI fails.
	e, fr, ck, rv := approvedRevert(t)
	e.one()
	e.one()
	fr.ciErr = errDown
	fr.onCI = func() {
		fr.onCI = nil
		if _, err := e.b.Stop(e.ctx, rv, "ana", api.StopBody{Phase: api.StopCI}); err != nil {
			t.Errorf("stop: %v", err)
		}
	}
	ck.add(11 * time.Second)
	did, err := e.b.Step(e.ctx)
	r := e.want(rv, store.Review)
	if err != nil || !did || e.b.errs[rv] != 0 || r.Remote.Trouble != "" || r.Decision != nil {
		t.Errorf("%v %v %+v", did, err, r.Remote)
	}
	if _, ok := e.b.ciDue[rv]; ok {
		t.Errorf("a due time is left: the loop wakes for nothing")
	}
}

// While a revert waits, another request goes out for CI: the card still says what the
// revert waits for.
func TestAWaitingRevertKeepsItsWords(t *testing.T) {
	e, fr, _, target := remoteOrder(t)
	x := e.inReview(over("x"))
	rv := e.revert(target)
	e.one()
	e.ok(e.approve(rv))
	fr.mainErr = errDown
	e.one()
	fr.mainErr = nil
	e.ok(e.approve(x))
	e.one()
	e.one()
	if !holdsMain(e.get(x)) {
		t.Fatal("x isn't out")
	}
	e.b.Step(e.ctx)
	r := e.get(rv)
	if r.Remote.Trouble != store.TroubleDown || r.Remote.Detail == "waits for "+x+" to reach the remote" {
		t.Errorf("the note was written over: %+v", r.Remote)
	}
}

// Whatever refuses the push of a merged revert, it waits, says what it is, and nothing is
// applied until the push is through. A person can stop it meanwhile, and that leaves no trouble.
func TestAMergedRevertWaitsWhenItsPushIsRefused(t *testing.T) {
	for _, stop := range []bool{false, true} {
		for _, moved := range []bool{false, true} {
			e, fr, ck, rv := approvedRevert(t)
			applies := len(e.ap.calls)
			fr.ci = []CIResult{{State: CIPass, Seen: true}}
			e.one()
			e.one()
			ck.add(11 * time.Second)
			want, says := store.TroubleRefused, "protected"
			fr.pushMain = &RefusedError{Why: "protected"}
			if moved {
				// Moved after the last look before the merge.
				want, says = store.TroubleDiverged, "it holds abc"
				e.b.Remote = &midPush{fakeRemote: fr, err: fr.pushMain, do: func() { fr.mainErr = &RefusedError{Why: "it holds abc", Diverged: true} }}
			}
			wait := 10 * time.Second
			for i := range 5 {
				e.one()
				r := e.want(rv, store.Applying)
				if r.Remote.Trouble != want || !strings.HasPrefix(r.Remote.Detail, "merged, push pending: ") || !strings.Contains(r.Remote.Detail, says) ||
					r.Apply != nil || len(e.ap.calls) != applies || !holdsMain(r) || e.b.errs[rv] != 0 {
					t.Fatalf("moved %v, try %d: %+v, %d applies", moved, i+1, r.Remote, len(e.ap.calls)-applies)
				}
				ck.add(wait - time.Second)
				e.quiet("not due yet")
				ck.add(time.Second)
				wait *= 2
			}
			if stop {
				if _, err := e.b.Stop(e.ctx, rv, "ana", api.StopBody{Phase: api.StopPush}); err != nil {
					t.Fatal(err)
				}
				if r := e.want(rv, store.ApplyFailed); r.Remote.Trouble != "" || !strings.Contains(r.Remote.Detail, says) {
					t.Errorf("moved %v: %+v", moved, r.Remote)
				}
				continue
			}
			e.b.Remote, fr.pushMain, fr.mainErr = fr, nil, nil
			e.one()
			if r := e.want(rv, store.Applied); r.Remote.Trouble != "" || !r.Remote.MainPushed || len(e.ap.calls) != applies+1 {
				t.Errorf("moved %v: %+v, %d applies", moved, r.Remote, len(e.ap.calls)-applies)
			}
		}
	}
}

// A merged revert whose push a person stops while the remote is down waits for nothing any more.
func TestAPushThatEndsLeavesNoTrouble(t *testing.T) {
	e, fr, ck, rv := approvedRevert(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	e.one()
	e.one()
	fr.pushMain = errDown
	ck.add(11 * time.Second)
	e.one()
	if r := e.want(rv, store.Applying); r.Remote.Trouble != store.TroubleDown {
		t.Fatalf("%+v", r.Remote)
	}
	if _, err := e.b.Stop(e.ctx, rv, "ana", api.StopBody{Phase: api.StopPush}); err != nil {
		t.Fatal(err)
	}
	if r := e.want(rv, store.ApplyFailed); r.Remote.Trouble != "" {
		t.Errorf("trouble stays: %+v", r.Remote)
	}
}

// Without the remote, another request that is out for CI doesn't merge, and a revert's
// staged ref is dropped.
func TestWithoutTheRemoteOnlyARevertGoesOn(t *testing.T) {
	e, _, _, _ := remoteOrder(t)
	x := e.inReview(over("x"))
	e.ok(e.approve(x))
	e.one()
	e.one()
	if !holdsMain(e.get(x)) {
		t.Fatal("x isn't out")
	}
	e.b.Remote, e.b.ciDue = nil, map[string]time.Time{}
	merges := e.ws.merges
	e.b.Step(e.ctx)
	if e.ws.merges != merges || e.get(x).State == store.Applied {
		t.Errorf("another request merged without the CI it was out for")
	}
	e, _, _, rv := approvedRevert(t)
	e.one()
	e.one()
	e.b.Remote, e.b.ciDue = nil, map[string]time.Time{}
	drops := len(e.ws.drops)
	e.one()
	e.want(rv, store.Applied)
	if len(e.ws.drops) == drops {
		t.Errorf("the staged ref stays")
	}
}

// A push of main that fails isn't trouble for another request.
func TestOnlyARevertHasTrouble(t *testing.T) {
	e, fr, ck, _ := remoteOrder(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	x := e.inReview(over("x"))
	e.ok(e.approve(x))
	e.one()
	e.one()
	fr.pushMain = errDown
	ck.add(11 * time.Second)
	e.one()
	if r := e.want(x, store.Applying); r.Remote.Trouble != "" {
		t.Errorf("%+v", r.Remote)
	}
}
