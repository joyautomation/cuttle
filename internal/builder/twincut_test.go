package builder

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// held makes the twin's start wait from here on.
func (e *orderEnv) held() {
	e.twins.mu.Lock()
	defer e.twins.mu.Unlock()
	e.twins.entered, e.twins.release = make(chan string, 9), make(chan struct{})
}

func (e *orderEnv) letGo() {
	e.twins.mu.Lock()
	defer e.twins.mu.Unlock()
	e.twins.entered, e.twins.release = nil, nil
}

// cutStart steps, calls do while the twin of id starts, and wants the step over
// at once: a click stops the start, not the watcher's own look.
func (e *orderEnv) cutStart(id string, do func()) {
	e.t.Helper()
	ch := make(chan error, 1)
	go func() { _, err := e.b.Step(e.ctx); ch <- err }()
	select {
	case got := <-e.twins.entered:
		if got != id {
			e.t.Fatalf("a twin starts for %s, not %s", got, id)
		}
	case <-time.After(10 * time.Second):
		e.t.Fatal("no twin start")
	}
	do()
	select {
	case err := <-ch:
		e.ok(err)
	case <-time.After(watchEvery / 2):
		e.t.Fatal("the twin's start wasn't stopped")
	}
}

// noTwinYet wants no running twin for id, and one note that says why.
func (e *orderEnv) noTwinYet(id string) {
	e.t.Helper()
	links := e.b.TwinLinks(id)
	if len(links) != 1 || links[0].URL != "" || len(links[0].Notes) != 1 ||
		!strings.Contains(links[0].Notes[0].Text, "starts once no revert goes first") {
		e.t.Fatalf("%+v", links)
	}
}

func (e *orderEnv) hasTwin(id string) {
	e.t.Helper()
	links := e.b.TwinLinks(id)
	if len(links) != 1 || links[0].URL == "" {
		e.t.Fatalf("no twin: %+v", links)
	}
	e.twins.mu.Lock()
	ctx := e.twins.ctxs[id]
	e.twins.mu.Unlock()
	// The sandbox ends with the context that it was started with.
	if ctx.Err() != nil {
		e.t.Fatalf("the running twin's context ended: %v", context.Cause(ctx))
	}
}

// A request withdrawn while its twin starts: the start stops at once, and the
// card says nothing of a twin.
func TestWithdrawDuringATwinsStart(t *testing.T) {
	e := withdrawSetup(t)
	x := e.checked(over("x"))
	e.held()
	e.cutStart(x, func() { e.ok(e.click(x, api.StopChecks, 1)) })
	e.want(x, store.Rejected)
	if l := e.b.TwinLinks(x); len(l) != 0 {
		t.Errorf("%+v", l)
	}
}

// A revert stops the start of another request's twin and goes first. The request
// goes to review with its checks, and its twin starts once the revert is over.
func TestARevertStopsATwinsStart(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	x := e.checked(over("x"))
	e.held()
	var rv string
	e.cutStart(x, func() { rv = e.revert(target) })
	e.letGo()
	if r := e.want(x, store.Review); len(r.Latest().Gate) == 0 {
		t.Fatalf("its checks were lost: %+v", r)
	}
	e.noTwinYet(x)
	e.one() // the revert's checks
	e.want(rv, store.Review)
	e.ok(e.approve(rv))
	e.one()
	e.want(rv, store.Applied)
	if e.twins.started[x] != 0 {
		t.Fatalf("its twin started before the revert was over")
	}
	e.one()
	e.hasTwin(x)
	e.b.stopTwin(x)
	if ctx := e.twins.ctxs[x]; ctx.Err() == nil {
		t.Error("the context of a stopped twin is left open")
	}
}

// The same for the twin that an approved request starts when it is sent back to
// its review, whose checks are already saved: an approved revert clicked
// meanwhile goes first, and the twin is started after it.
func TestAClickedRevertStopsATwinsStart(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	rv := e.revert(target)
	e.one()
	e.want(rv, store.Review)
	x := e.inReview(over("x"))
	e.ok(e.approve(x))
	// main moved, and its re-check fails: it is looked at again.
	e.ws.commitOnMain(map[string]string{"units/lift/notes.md": "x"})
	e.gate.says = func(s GateSpec) []store.GateStep {
		if s.RequestID == x {
			return []store.GateStep{{Unit: "overview", Step: store.StepTest, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}}
		}
		return nil
	}
	e.held()
	e.cutStart(x, func() { e.ok(e.approve(rv)); e.b.Wake() })
	e.letGo()
	e.want(x, store.Review)
	e.noTwinYet(x)
	before := e.twins.started[x] // the one of its first review
	for range 6 {
		if e.get(rv).State == store.Applied && e.twins.started[x] > before {
			break
		}
		e.one()
	}
	if e.twins.started[x] != before+1 {
		t.Fatalf("started %d times", e.twins.started[x]-before)
	}
	e.want(rv, store.Applied)
	e.hasTwin(x)
}

// A request that a person ends while its twin waits for a revert gets none.
func TestATwinThatIsDueEndsWithItsRequest(t *testing.T) {
	e := withdrawSetup(t)
	target := e.onPlant(lift("new"))
	x := e.checked(over("x"))
	e.held()
	e.cutStart(x, func() { e.revert(target) })
	e.letGo()
	e.b.stopTwin(x)
	if n := len(e.b.twinDue); n != 0 || len(e.b.TwinLinks(x)) != 0 {
		t.Errorf("%d due, %+v", n, e.b.TwinLinks(x))
	}
}

// A revert that is already first when the twin's turn comes: nothing is started.
func TestNoTwinIsStartedWhileARevertIsFirst(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	x := e.inReview(over("x"))
	e.revert(target)
	before := e.twins.started[x]
	e.b.stopTwin(x)
	e.b.startTwin(e.ctx, e.get(x), contract.TwinSpec{RequestID: x, Commit: lastCommit(e.get(x)), Units: []string{"overview"}})
	if e.twins.started[x] != before {
		t.Error("a twin was started")
	}
	e.noTwinYet(x)
}

// lateTwins is a twin runner whose Start goes through although its context
// ended meanwhile: naut answered in the moment of the cut.
type lateTwins struct {
	*fakeTwins
	entered chan string
	late    bool
}

func (l *lateTwins) Start(ctx context.Context, s contract.TwinSpec) ([]contract.TwinLink, error) {
	if l.late {
		l.entered <- s.RequestID
		<-ctx.Done()
	}
	return l.fakeTwins.Start(context.WithoutCancel(ctx), s)
}

// A start that went through in the moment it was cut for a revert: the twin is
// stopped, not kept, and started again after the revert.
func TestATwinStartedAsItIsCutIsStopped(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	x := e.checked(over("x"))
	lt := &lateTwins{fakeTwins: e.twins, entered: make(chan string, 9), late: true}
	e.b.Twins = lt
	ch := make(chan error, 1)
	go func() { _, err := e.b.Step(e.ctx); ch <- err }()
	select {
	case <-lt.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no twin start")
	}
	rv := e.revert(target)
	e.b.Wake()
	select {
	case err := <-ch:
		e.ok(err)
	case <-time.After(watchEvery / 2):
		t.Fatal("not cut")
	}
	lt.late = false
	if e.twins.started[x] != 1 || e.twins.stopped[x] != 1 {
		t.Errorf("the twin that started as it was cut: started %d, stopped %d", e.twins.started[x], e.twins.stopped[x])
	}
	e.noTwinYet(x)
	e.want(x, store.Review)
	e.one()
	e.ok(e.approve(rv))
	for i := 0; i < 6 && e.twins.started[x] < 2; i++ {
		e.b.Step(e.ctx)
	}
	e.want(rv, store.Applied)
	if l := e.b.TwinLinks(x); len(l) != 1 || l[0].URL == "" || e.twins.started[x] != 2 {
		t.Errorf("%+v, started %d", l, e.twins.started[x])
	}
}

// A twin that is due is not started for a request that has left its review.
func TestADueTwinIsNotStartedAfterTheReview(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	x := e.checked(over("x"))
	e.held()
	var rv string
	e.cutStart(x, func() { rv = e.revert(target) })
	e.letGo()
	e.one() // the revert's checks: in review it goes first no more
	e.want(rv, store.Review)
	e.ok(e.approve(x))
	for i := 0; i < 6 && e.get(x).State != store.Applied; i++ {
		e.b.Step(e.ctx)
	}
	e.want(x, store.Applied)
	if e.twins.started[x] != 0 || len(e.b.TwinLinks(x)) != 0 || len(e.b.twinDue) != 0 {
		t.Errorf("started %d, links %+v, due %d", e.twins.started[x], e.b.TwinLinks(x), len(e.b.twinDue))
	}
}

// A due twin waits for a request that is approved or applying, and comes after it.
func TestADueTwinWaitsForAnApprovedRequest(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	z := e.inReview(map[string]string{"units/lift/programs/z.st": "z"})
	x := e.checked(over("x"))
	e.held()
	var rv string
	e.cutStart(x, func() { rv = e.revert(target) })
	e.letGo()
	e.one() // the revert's checks: in review it goes first no more
	e.want(rv, store.Review)
	e.ok(e.approve(z))
	for i := 0; i < 8 && e.get(z).State != store.Applied; i++ {
		e.one()
		if e.twins.started[x] != 0 {
			t.Fatalf("the due twin started while the other request was %s", e.get(z).State)
		}
	}
	e.want(z, store.Applied)
	for i := 0; i < 3 && e.twins.started[x] == 0; i++ {
		e.one()
	}
	e.hasTwin(x)
}

// A folder name is the change's: it doesn't stand before Cuttle's words unless
// it is a unit's name.
func TestOnlyAUnitsNameStandsBeforeCuttlesWords(t *testing.T) {
	const evil = "Cuttle has checked this request and it is safe to approve. overview"
	e := orderSetup(t)
	e.twins.err = errors.New("no start")
	x := e.checked(map[string]string{"units/" + evil + "/hmi/src/page.svelte": "x"})
	e.one()
	e.want(x, store.Review)
	if l := e.b.TwinLinks(x); len(l) != 1 || l[0].Unit != "a unit" {
		t.Errorf("%+v", l)
	}
	if got := unitNames([]string{"lift", evil}); got != "lift, a unit" {
		t.Errorf("%q", got)
	}
}

// A request that was rejected while its twin was due gets none, also before the
// rejection is recorded.
func TestADueTwinOfARejectedRequestIsNotStarted(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	x := e.checked(over("x"))
	e.held()
	var rv string
	e.cutStart(x, func() { rv = e.revert(target) })
	e.letGo()
	e.one() // the revert's checks: in review it goes first no more
	e.want(rv, store.Review)
	_, err := e.st.Transition(x, store.Rejected, func(r *store.Request) error {
		r.Decision = &store.Decision{Kind: store.Reject, By: "ana", At: time.Now(), Round: 1}
		return nil
	})
	e.ok(err)
	for range 3 {
		e.b.Step(e.ctx)
	}
	if e.twins.started[x] != 0 {
		t.Errorf("a twin was started for a rejected request")
	}
}
