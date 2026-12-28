package builder

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// noServerCI says that the git server has no CI from here on, as a restart with
// --remote-no-ci does. The fake fails the test if CI is asked after that.
func noServerCI(t *testing.T, fr *fakeRemote) {
	t.Helper()
	fr.noCI = true
	fr.onCI = func() { t.Error("CI asked of a git server that has none") }
}

func saidCI(t *testing.T, r store.Request) {
	t.Helper()
	if got := fmt.Sprintf("%+v %s", r.Flags, r.Remote.Detail); strings.Contains(got, "CI") || strings.Contains(got, string(store.FlagCIFailed)) {
		t.Errorf("speaks of CI: %s", got)
	}
}

func TestWithoutCIAnApprovalLandsAtOnce(t *testing.T) {
	e, fr, _ := remoteEnv(t)
	noServerCI(t, fr)
	id := toWaiting(t, e)
	e.step() // the clock hasn't moved
	e.want(id, store.Applied)
}

// One that waited for CI when serve was restarted without it goes on: the wait is
// all that falls away.
func TestARestartWithoutCIEndsTheWait(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPending, Seen: true}}
	id := toWaiting(t, e)
	ck.add(11 * time.Second)
	e.step()
	e.want(id, store.Approved)
	noServerCI(t, fr)
	ck.add(11 * time.Second)
	e.step()
	e.want(id, store.Applied)
}

func TestWithoutCIAMainThatCannotBeReadIsNotSaidToBeCI(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	noServerCI(t, fr)
	id := toWaiting(t, e)
	fr.mainErr = errors.New("no network")
	ck.add(time.Second)
	e.step()
	r := e.want(id, store.Approved)
	if !strings.HasPrefix(r.Remote.Detail, "the remote's main can't be read") {
		t.Errorf("%+v", r.Remote)
	}
	saidCI(t, r)
	ck.add(11 * time.Minute)
	e.step()
	r = e.want(id, store.Review)
	if len(r.Flags) != 1 || r.Flags[0].Kind != store.FlagRemoteStopped {
		t.Errorf("%+v", r.Flags)
	}
	saidCI(t, r)
}

func TestWithoutCIAStopIsNotSaidToBeCI(t *testing.T) {
	e, fr, _ := remoteEnv(t)
	noServerCI(t, fr)
	id := toWaiting(t, e)
	r, err := e.b.Stop(e.ctx, id, "admin", api.StopBody{Phase: api.StopCI})
	if err != nil {
		t.Fatal(err)
	}
	if r.State != store.Review || len(r.Flags) != 1 || r.Flags[0].Kind != store.FlagRemoteStopped {
		t.Errorf("%s %+v", r.State, r.Flags)
	}
	saidCI(t, r)
}

// A revert that CI held back goes on once serve is restarted without CI, and what
// kept it waiting is gone.
func TestARestartWithoutCIEndsTheWaitOfARevert(t *testing.T) {
	e := waySetup(t)
	rv := e.reviewed()
	e.fr.ci = red
	e.approveBy(rv, "bea")
	for i := 0; e.get(rv).Remote == nil || e.get(rv).Remote.Trouble != store.TroubleCIRed; i++ {
		if i > 9 {
			t.Fatalf("not held by CI: %+v", e.get(rv).Remote)
		}
		e.ck.add(11 * time.Second)
		e.b.Step(e.ctx)
	}
	noServerCI(t, e.fr)
	for i := 0; e.get(rv).State != store.Applied; i++ {
		if i > 9 {
			t.Fatalf("still held: %+v", e.get(rv))
		}
		e.ck.add(time.Hour)
		e.one()
	}
	if r := e.get(rv); r.Remote.Trouble != "" {
		t.Errorf("%+v", r.Remote)
	}
}

// A revert whose git server is down waits for the server alone.
func TestWithoutCIARevertWaitsForTheServerOnly(t *testing.T) {
	e := waySetup(t)
	rv := e.reviewed()
	noServerCI(t, e.fr)
	e.approveBy(rv, "bea")
	e.fr.mainErr = errors.New("no network")
	e.one()
	r := e.want(rv, store.Approved)
	if r.Remote == nil || !strings.HasPrefix(r.Remote.Detail, "the git server gives no answer, ") {
		t.Errorf("%+v", r.Remote)
	}
}

// Without CI the wait that a revert ends, and the cards meanwhile, don't speak of it.
func TestWithoutCIARevertGoesFirstInWordsOfTheServer(t *testing.T) {
	e := waySetup(t)
	rv := e.reviewed()
	noServerCI(t, e.fr)
	e.out(store.RemoteStaged)
	e.sink.events = nil
	e.approveBy(rv, "bea")
	if s := e.says(rv); s != "ending the wait at the git server of "+e.h+"; this goes first" {
		t.Errorf("the revert's card: %q", s)
	}
	e.one()
	r := e.want(e.h, store.Approved)
	if r.Remote == nil || r.Remote.Detail != "its wait for the git server was ended for the revert "+rv+", which bea approved" {
		t.Errorf("h: %+v", r.Remote)
	}
	if len(e.sink.events) != 1 || e.sink.events[0].Text != "The wait for the git server was ended: the revert "+rv+", which bea approved, goes first." {
		t.Errorf("the activity: %+v", e.sink.events)
	}
	if s := e.says(e.h); s != "waiting for the revert "+rv+", which goes first; it is checked and pushed again after it" {
		t.Errorf("h's card: %q", s)
	}
}

// The list and the card say that the git server has no CI, and nothing saved does.
func TestWithoutCIListAndCardSaySo(t *testing.T) {
	e, s := svcSetup(t, editLift)
	fr := newFakeRemote()
	noServerCI(t, fr)
	e.b.Remote = fr
	id := toWaiting(t, e)
	l, err := s.List(e.ctx, front, api.ListQuery{})
	if err != nil || len(l.Requests) != 1 || l.Requests[0].RemoteWait != api.StopCI || !l.Requests[0].RemoteNoCI {
		t.Errorf("%v %+v", err, l.Requests)
	}
	d, err := s.Get(e.ctx, front, id)
	if err != nil || d.Remote == nil || !d.Remote.NoCI {
		t.Errorf("%v %+v", err, d.Remote)
	}
	if r := e.get(id); r.Remote.NoCI {
		t.Error("saved")
	}
	up, checks, _ := e.b.offerBranch(e.ctx, e.get(id))
	if !up || checks != ". This git server has no checks of its own" {
		t.Errorf("%v %q", up, checks)
	}
}
