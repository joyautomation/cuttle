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
	// Approved again, it goes, and the stop's flag is gone.
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	for i := 0; e.get(id).State != store.Applied; i++ {
		if i > 9 {
			t.Fatalf("%+v", e.get(id))
		}
		e.step()
	}
	if f := e.get(id).Flags; flagged(f, store.FlagRemoteStopped) {
		t.Errorf("%+v", f)
	}
}

// A stop's flag says nothing about the change, so a rebase doesn't take it for one.
func TestAStopFlagIsNotAMovedVerdict(t *testing.T) {
	x := store.Request{Flags: []store.Flag{{Kind: store.FlagRemoteStopped, Severity: store.Red}}}
	if fl := rebaseFlags(x, nil, nil, nil, nil, nil, "", nil, store.Round{}, nil); flagged(fl, store.FlagRebaseMoved) {
		t.Errorf("%+v", fl)
	}
}

// notes are the activity's lines about going on without the check.
func notes(e *env) (out []string) {
	for _, ev := range e.sink.events {
		if strings.HasPrefix(ev.Text, "Goes on without") {
			out = append(out, ev.Text)
		}
	}
	return out
}

const goesOn = "Goes on without the git server's check: serve now runs with --remote-no-ci. Last known: "

// What the check had said is on the activity, once, and no longer on the card.
func TestARestartWithoutCISaysSoOnce(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		ci         []CIResult
	}{
		{"never read", "no answer from the check had been read.", nil},
		{"running", "build: in_progress.", []CIResult{{State: CIPending, Seen: true, Detail: "build: in_progress", URL: "https://ci.example/1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, fr, ck := remoteEnv(t)
			fr.ci = tc.ci
			id := toWaiting(t, e)
			if tc.ci != nil {
				ck.add(11 * time.Second)
				e.step()
			}
			noServerCI(t, fr)
			fr.mainErr = errors.New("no network") // it stays on its way over more steps
			for range 3 {
				ck.add(11 * time.Second)
				e.step()
			}
			if got := notes(e); len(got) != 1 || got[0] != goesOn+tc.want {
				t.Errorf("%q", got)
			}
			if r := e.want(id, store.Approved); !r.Remote.WithoutCI || r.Remote.URL != "" {
				t.Errorf("%+v", r.Remote)
			}
			want := strings.TrimRight("g"+goesOn[1:]+tc.want, ".")
			if got := unchecked(e.get(id)); got != want {
				t.Errorf("flag %q, want %q", got, want)
			}
		})
	}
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
	e.sink.events = nil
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
	if got := notes(e.env); len(got) != 1 || !strings.HasPrefix(got[0], goesOn+"the check had FAILED: ") || strings.Contains(got[0], "asks again") {
		t.Errorf("%q", got)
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
	if r.Remote == nil || !r.Remote.WithoutCI || !strings.HasPrefix(r.Remote.Detail, "the git server gives no answer, ") {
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

// Before its first step after the restart, the card already drops what CI said of one
// that is on its way. One that CI sent back keeps it: it happened.
func TestWithoutCITheCardDropsOldCIWords(t *testing.T) {
	e, s := svcSetup(t, editLift)
	fr := newFakeRemote()
	ck := e.clock()
	e.b.Remote = fr
	e.b.RemoteTimes = RemoteTimes{Poll: 10 * time.Second, Start: time.Minute, Timeout: 10 * time.Minute}
	fr.ci = []CIResult{{State: CIPending, Seen: true, Detail: "build: in_progress", URL: "https://ci.example/1"}}
	id := toWaiting(t, e)
	ck.add(11 * time.Second)
	e.step()
	noServerCI(t, fr)
	d, err := s.Get(e.ctx, front, id)
	if err != nil || !d.Remote.NoCI || d.Remote.URL != "" || d.Remote.Detail != "" {
		t.Errorf("%v %+v", err, d.Remote)
	}
	if _, err := e.b.Store.Update(id, func(x *store.Request) error {
		x.Remote.Phase = store.RemoteFailed
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d, err = s.Get(e.ctx, front, id)
	if err != nil || d.Remote.NoCI || d.Remote.URL == "" || d.Remote.Detail == "" {
		t.Errorf("%v %+v", err, d.Remote)
	}
}

func unchecked(r store.Request) string {
	for _, f := range r.Flags {
		if f.Kind == store.FlagUnchecked {
			return f.Detail
		}
	}
	return ""
}

// The flag is what stays: the activity is gone with the next restart.
func TestTheUncheckedFlagStays(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPending, Seen: true}}
	id := toWaiting(t, e)
	noServerCI(t, fr)
	ck.add(11 * time.Second)
	e.step()
	if r := e.want(id, store.Applied); unchecked(r) == "" {
		t.Errorf("%+v", r.Flags)
	}
	x := store.Request{Flags: []store.Flag{{Kind: store.FlagUnchecked, Severity: store.Amber}}}
	fl := rebaseFlags(x, nil, nil, nil, nil, nil, "", nil, store.Round{}, nil)
	if !flagged(fl, store.FlagUnchecked) || flagged(fl, store.FlagRebaseMoved) {
		t.Errorf("a rebase: %+v", fl)
	}
}

// CI back on takes the line away, and the next restart without it says it anew.
func TestCIBackOnAndOffAgain(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPending, Seen: true}}
	id := toWaiting(t, e)
	step := func() {
		ck.add(11 * time.Second)
		e.step()
	}
	fr.noCI, fr.mainErr = true, errors.New("no network")
	step()
	fr.noCI, fr.mainErr = false, nil
	step()
	if r := e.want(id, store.Approved); r.Remote.WithoutCI || unchecked(r) != "" {
		t.Errorf("%+v %+v", r.Remote, r.Flags)
	}
	noServerCI(t, fr)
	step()
	if got := notes(e); len(got) != 2 || unchecked(e.get(id)) == "" {
		t.Errorf("%q", got)
	}
}

// A revert goes past one that waited for CI, before or after the restart: the wait that
// it had is still said, once.
func TestWithoutCIOnePutBackIsSaidToGoUnchecked(t *testing.T) {
	for _, before := range []bool{true, false} {
		t.Run(fmt.Sprint("put back before the restart: ", before), func(t *testing.T) {
			e := waySetup(t)
			rv := e.reviewed()
			e.out(store.RemoteWaiting)
			e.approveBy(rv, "bea")
			if before {
				e.one()
			}
			noServerCI(t, e.fr)
			e.sink.events = nil
			for i := 0; e.get(e.h).State != store.Applied; i++ {
				if i > 20 {
					t.Fatalf("%+v", e.get(e.h))
				}
				e.ck.add(time.Hour)
				e.one()
			}
			// The flag's words are h's line. The revert, staged with CI or not, has its own.
			flag, n := unchecked(e.get(e.h)), 0
			for _, got := range notes(e.env) {
				if flag != "" && got == "G"+flag[1:]+"." {
					n++
				}
			}
			if n != 1 {
				t.Errorf("said %d times: %q %q", n, flag, notes(e.env))
			}
		})
	}
}

// What ends without CI is marked so, and the card doesn't give its words to CI.
func TestWithoutCIWhatEndedIsMarkedSo(t *testing.T) {
	for name, end := range map[string]func(e *env, fr *fakeRemote, ck *clock, id string){
		"stopped": func(e *env, fr *fakeRemote, ck *clock, id string) {
			if _, err := e.b.Stop(e.ctx, id, "admin", api.StopBody{Phase: api.StopCI}); err != nil {
				t.Fatal(err)
			}
		},
		"main unread": func(e *env, fr *fakeRemote, ck *clock, id string) {
			fr.mainErr = errors.New("no network")
			ck.add(time.Hour)
			e.step()
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, fr, ck := remoteEnv(t)
			noServerCI(t, fr)
			id := toWaiting(t, e)
			end(e, fr, ck, id)
			if r := e.want(id, store.Review); !r.Remote.WithoutCI {
				t.Errorf("%+v", r.Remote)
			}
		})
	}
}
