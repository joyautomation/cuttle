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
