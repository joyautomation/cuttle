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
	if r := e.want(rv, store.Review); !hasFlag(r, store.FlagCIFailed) {
		t.Errorf("CI had its time: %+v", r.Flags)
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

// A bad token or a red CI ends the approval, for a revert as for any other. And any
// other request still ends when the remote is down or moved.
func TestWhatDoesNotWaitForTheRemote(t *testing.T) {
	e, fr, _, rv := approvedRevert(t)
	fr.mainErr = &RefusedError{Why: "bad credential"}
	e.one()
	if r := e.want(rv, store.Review); r.Remote.Trouble != "" || !hasFlag(r, store.FlagRemoteRefused) {
		t.Errorf("refused: %+v %+v", r.Remote, r.Flags)
	}
	e, fr, ck, rv := approvedRevert(t)
	fr.ci = []CIResult{{State: CIFail, Seen: true}}
	e.one()
	e.one()
	ck.add(11 * time.Second)
	e.one()
	if r := e.want(rv, store.Review); !hasFlag(r, store.FlagCIFailed) {
		t.Errorf("red CI: %+v", r.Flags)
	}

	e, fr, _, _ = remoteOrder(t)
	x := e.inReview(over("x"))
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
