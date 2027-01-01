package builder

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// pushPending is a request merged on local main whose push of main keeps
// failing with a blip.
func pushPending(t *testing.T) (*env, *fakeRemote, *clock, string) {
	t.Helper()
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	fr.pushMain = errors.New("dial tcp: i/o timeout")
	id := toWaiting(t, e)
	ck.add(11 * time.Second)
	e.step()
	r := e.want(id, store.Applying)
	if r.Remote.MainPushed || !strings.Contains(r.Remote.Detail, "push pending") {
		t.Fatalf("remote %+v", r.Remote)
	}
	return e, fr, ck, id
}

// a request whose push of main is pending still holds main: the next
// approval is neither staged nor landed until the push goes through.
func TestRemotePushPendingKeepsHoldingMain(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	fr.pushMain = errors.New("dial tcp: i/o timeout")
	a := toWaiting(t, e)
	b := e.create("second", "lift") // in review before A merges
	e.step()
	e.want(b, store.Review)
	ck.add(11 * time.Second)
	e.step()
	if r := e.want(a, store.Applying); r.Remote.MainPushed {
		t.Fatal("pushed")
	}
	if err := e.approve(b); err != nil {
		t.Fatal(err)
	}
	stages, merges := e.ws.stages, e.ws.merges
	for i := 0; i < 12; i++ {
		ck.add(11 * time.Second)
		e.step()
	}
	if r := e.get(b); r.State != store.Approved || (r.Remote != nil && r.Remote.Phase != store.RemoteFailed) || e.ws.stages != stages || e.ws.merges != merges {
		t.Fatalf("the second approval moved while the first's push is pending: %s %+v stages %d→%d", r.State, r.Remote, stages, e.ws.stages)
	}
	if len(e.ap.calls) != 0 {
		t.Fatal("applied while a push is pending")
	}
	fr.pushMain = nil
	for i := 0; i < 40 && e.get(b).State != store.Applied; i++ {
		ck.add(time.Minute)
		e.step()
	}
	e.want(a, store.Applied)
	rb := e.want(b, store.Applied)
	if fr.remoteMain != rb.Merge {
		t.Errorf("remote main %s, B merged %s", fr.remoteMain, rb.Merge)
	}
}

// a rejection's record commit moves main too, so it waits for the
// request that holds main, a CI wait or a pending push alike.
func TestRemoteHoldsRejectionRecords(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPending, Seen: true}}
	a := toWaiting(t, e)
	b := e.create("second", "lift")
	e.step()
	e.want(b, store.Review)
	if _, err := e.st.Transition(b, store.Rejected, store.From(store.Review, func(r *store.Request) error {
		r.Decision = &store.Decision{Kind: store.Reject, By: "admin", Round: 1, Reason: "no"}
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	head, _ := e.ws.Head(e.ctx)
	for i := 0; i < 4; i++ {
		e.step() // the holder's next CI read isn't due: this is when a record would slip in
		ck.add(time.Second)
	}
	if h, _ := e.ws.Head(e.ctx); h != head || e.get(b).Record != "" {
		t.Fatalf("a record commit moved main during the CI wait: record %q", e.get(b).Record)
	}
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	for i := 0; i < 6 && e.get(b).Record == ""; i++ {
		ck.add(11 * time.Second)
		e.step()
	}
	e.want(a, store.Applied)
	if e.get(b).Record == "" {
		t.Fatal("the rejection was never recorded after the holder finished")
	}
}

// a git-side blip at the CheckMain right after green is not a verdict:
// the request keeps waiting, says why, and lands when the remote answers.
func TestRemoteCheckMainBlipAtGreenRetries(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	id := toWaiting(t, e)
	fr.mu.Lock()
	fr.mainErr = errors.New("dial tcp: i/o timeout")
	fr.mu.Unlock()
	for i := 0; i < 3*MaxErrors; i++ {
		ck.add(11 * time.Second)
		e.step()
	}
	r := e.want(id, store.Approved)
	if !strings.Contains(r.Remote.Detail, "can't be read") || e.ws.merges != 0 {
		t.Fatalf("remote %+v merges %d", r.Remote, e.ws.merges)
	}
	fr.mu.Lock()
	fr.mainErr = nil
	fr.mu.Unlock()
	ck.add(11 * time.Second)
	e.step()
	e.want(id, store.Applied)
	// Under the overall timeout, as a CI read error is.
	e2, fr2, ck2 := remoteEnv(t)
	fr2.ci = []CIResult{{State: CIPass, Seen: true}}
	id2 := toWaiting(t, e2)
	fr2.mu.Lock()
	fr2.mainErr = errors.New("dial tcp: i/o timeout")
	fr2.mu.Unlock()
	ck2.add(11 * time.Minute)
	e2.step()
	e2.want(id2, store.Review)
}

// the retry of a push of main backs off, capped, so a permanent
// failure doesn't hammer the remote.
func TestRemotePushMainBacksOff(t *testing.T) {
	e, fr, ck, id := pushPending(t)
	var gaps []time.Duration
	prev := fr.count("pushmain")
	for len(gaps) < 8 {
		e.b.mu.Lock()
		due := e.b.ciDue[id]
		e.b.mu.Unlock()
		gaps = append(gaps, due.Sub(ck.now()))
		ck.add(due.Sub(ck.now()) + time.Millisecond)
		e.step()
		if fr.count("pushmain") != prev+1 {
			t.Fatalf("pushmain %d, want %d", fr.count("pushmain"), prev+1)
		}
		prev++
	}
	poll := e.b.RemoteTimes.Poll
	if gaps[0] != poll || gaps[1] != 2*poll || gaps[2] != 4*poll {
		t.Errorf("gaps %v do not double from the Poll %v", gaps, poll)
	}
	for _, g := range gaps {
		if g > 30*poll {
			t.Errorf("gap %v is over the cap %v", g, 30*poll)
		}
	}
	if gaps[7] <= gaps[2] {
		t.Errorf("no growth: %v", gaps)
	}
}

// a person can stop the retry; it ends as apply-failed with the
// last reason, main keeps the commit, nothing is applied.
func TestStopEndsAPendingPush(t *testing.T) {
	e, fr, ck, id := pushPending(t)
	s, err := NewService(e.st, e.b, "dev-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Logf = func(string, ...any) {}
	d, err := s.Stop(e.ctx, front, id, api.StopBody{Phase: "push"})
	if err != nil {
		t.Fatal(err)
	}
	r := e.want(id, store.ApplyFailed)
	if d.State != store.ApplyFailed || !strings.Contains(r.Remote.Detail, "stopped by admin") || !strings.Contains(r.Remote.Detail, "i/o timeout") {
		t.Errorf("detail %+v", r.Remote)
	}
	if h, _ := e.ws.Head(e.ctx); h != r.Merge || len(e.ap.calls) != 0 {
		t.Error("main lost the merge, or something was applied")
	}
	n := fr.count("pushmain")
	ck.add(time.Hour)
	e.step()
	if fr.count("pushmain") != n {
		t.Error("a stopped request pushed main")
	}
	if len(e.ws.drops) == 0 {
		t.Error("the staged ref was left behind")
	}
}

// a person stops a CI wait: it goes back to review (decision cleared,
// remote branch and staged ref gone), and a green CI after that lands nothing.
func TestStopSendsACIWaitBackToReview(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	id := toWaiting(t, e)
	s, err := NewService(e.st, e.b, "dev-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Logf = func(string, ...any) {}
	head, _ := e.ws.Head(e.ctx)
	if _, err := s.Stop(e.ctx, front, id, api.StopBody{Phase: "ci"}); err != nil {
		t.Fatal(err)
	}
	r := e.want(id, store.Review)
	if r.Decision != nil || !hasFlag(r, store.FlagCIFailed) || r.Remote.Phase != store.RemoteFailed || !strings.Contains(r.Remote.Detail, "stopped by admin") {
		t.Fatalf("decision %+v flags %+v remote %+v", r.Decision, r.Flags, r.Remote)
	}
	if _, ok := fr.branches[id]; ok || len(e.ws.drops) == 0 {
		t.Error("the remote branch or the staged ref is still there")
	}
	for i := 0; i < 3; i++ {
		ck.add(time.Minute)
		e.step()
	}
	if h, _ := e.ws.Head(e.ctx); h != head || e.ws.merges != 0 || len(e.ap.calls) != 0 {
		t.Fatal("a stopped wait landed")
	}
	// A person can approve it again, as after a failed CI.
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
}

// Stop is a decision: the front's session and a person, never a unit
// page, a twin, a service or no one; and only a request that holds main.
func TestStopRights(t *testing.T) {
	e, fr, _ := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPending, Seen: true}}
	id := toWaiting(t, e)
	s, err := NewService(e.st, e.b, "dev-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Logf = func(string, ...any) {}
	ci := api.StopBody{Phase: "ci"}
	for name, c := range map[string]api.Caller{
		"unit": unitPage, "unit-no-name": {User: "admin", From: "unit"}, "twin": {User: "admin", From: "twin"},
		"service": {User: "reef", From: "service"}, "nobody": {From: "front"}, "empty": {},
	} {
		if _, err := s.Stop(e.ctx, c, id, ci); err == nil {
			t.Errorf("%s stopped a CI wait", name)
		}
	}
	e.want(id, store.Approved)
	if _, err := s.Stop(e.ctx, front, "r-20990101-0001", ci); code(err) != api.CodeNotFound {
		t.Errorf("unknown id: %v", err)
	}
	if _, err := s.Stop(e.ctx, front, "../x", ci); code(err) != api.CodeNotFound {
		t.Errorf("bad id: %v", err)
	}
	other := e.create("review one", "lift")
	e.step()
	e.want(other, store.Review)
	if _, err := s.Stop(e.ctx, front, other, ci); code(err) != api.CodeWrongState {
		t.Errorf("a request in review: %v", err)
	}
	if _, err := s.Stop(e.ctx, front, id, ci); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stop(e.ctx, front, id, ci); code(err) != api.CodeWrongState {
		t.Errorf("a second stop: %v", err)
	}
}

// R5b: the staged ref goes when main moved under the wait (the record is
// dropped), and when a request ends with no record.
func TestRemoteStagedRefIsDroppedOnBothPaths(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPending, Seen: true}}
	id := toWaiting(t, e)
	e.ws.commitOnMain(map[string]string{"units/lift/tests/main.test.st": "TEST 2\n"})
	n := len(e.ws.drops)
	ck.add(11 * time.Second)
	e.step()
	if r := e.get(id); r.Remote != nil && r.Remote.Phase == store.RemoteWaiting && len(e.ws.drops) == n {
		t.Fatalf("main moved and the staged ref stayed: %+v", r.Remote)
	}
	if len(e.ws.drops) == n {
		t.Fatal("dropStaged left the staged ref")
	}
	n = len(e.ws.drops)
	e.b.endRemote(e.ctx, store.Request{ID: "r-20990101-0002", State: store.Failed})
	if len(e.ws.drops) != n+1 {
		t.Error("a request that ended with no remote record kept its staged ref")
	}
}

// S1: a refused protected path (the CI config) shows the red protected-path
// flag, as the setup text says, besides the refused one.
func TestFlagsRefusedProtectedPath(t *testing.T) {
	r := store.Request{Where: store.Where{Unit: "lift"}}
	ing := Ingested{Refused: []Refusal{{Path: ".github/workflows/cuttle-gate.yml", Why: "protected"}, {Path: ".gitlab-ci.yml", Why: "protected"}}}
	var prot, refused *store.Flag
	for _, f := range Flags(r, nil, ing, store.Round{Kind: store.RoundRebase}, nil) {
		f := f
		switch f.Kind {
		case store.FlagProtected:
			prot = &f
		case store.FlagRefusedChange:
			refused = &f
		}
	}
	if prot == nil || prot.Severity != store.Red || len(prot.Paths) != 2 || refused == nil {
		t.Fatalf("protected %+v refused %+v", prot, refused)
	}
	for _, f := range Flags(r, nil, Ingested{Refused: []Refusal{{Path: "x", Why: "symlink"}}}, store.Round{Kind: store.RoundRebase}, nil) {
		if f.Kind == store.FlagProtected {
			t.Errorf("a plain refusal raised protected-path: %+v", f)
		}
	}
}

func stopSvc(t *testing.T, e *env) *Service {
	t.Helper()
	s, err := NewService(e.st, e.b, "dev-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Logf = func(string, ...any) {}
	return s
}

// a stop names the wait it means. Aimed at one that has moved on, it is
// wrong_state and changes nothing; a bad phase is a validation error.
func TestStopNamesTheWait(t *testing.T) {
	e, fr, ck, pend := pushPending(t)
	s := stopSvc(t, e)
	if _, err := s.Stop(e.ctx, front, pend, api.StopBody{Phase: "ci"}); code(err) != api.CodeWrongState {
		t.Errorf("a CI stop on a merged request: %v", err)
	}
	e.want(pend, store.Applying)
	for _, ph := range []string{"", "now", "CI"} {
		if _, err := s.Stop(e.ctx, front, pend, api.StopBody{Phase: ph}); code(err) != api.CodeValidation {
			t.Errorf("phase %q: %v", ph, err)
		}
	}
	// And a push stop on a CI wait.
	e2, fr2, _ := remoteEnv(t)
	fr2.ci = []CIResult{{State: CIPending, Seen: true}}
	id := toWaiting(t, e2)
	s2 := stopSvc(t, e2)
	if _, err := s2.Stop(e2.ctx, front, id, api.StopBody{Phase: "push"}); code(err) != api.CodeWrongState {
		t.Errorf("a push stop on a CI wait: %v", err)
	}
	e2.want(id, store.Approved)
	_, _ = fr, ck
}

// a request still approved/waiting whose commit is already on main (a
// crash between Land and the store write) is not a CI wait: stop refuses.
func TestStopRefusesALandedCommit(t *testing.T) {
	e, fr, _ := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPending, Seen: true}}
	id := toWaiting(t, e)
	staged := e.get(id).Remote.Staged
	e.ws.mu.Lock()
	e.ws.main = staged
	e.ws.mu.Unlock()
	s := stopSvc(t, e)
	if _, err := s.Stop(e.ctx, front, id, api.StopBody{Phase: "ci"}); code(err) != api.CodeWrongState {
		t.Fatalf("stop: %v", err)
	}
	if r := e.want(id, store.Approved); r.Decision == nil {
		t.Error("the decision was cleared")
	}
}

// the stopped card says the change stays on main; when a later push of
// main carries it, A's detail says so.
func TestStoppedPushIsNotedWhenALaterPushCarriesIt(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	fr.pushMain = errors.New("dial tcp: i/o timeout")
	a := toWaiting(t, e)
	b := e.create("second", "lift")
	e.step()
	e.want(b, store.Review)
	ck.add(11 * time.Second)
	e.step()
	e.want(a, store.Applying)
	s := stopSvc(t, e)
	if _, err := s.Stop(e.ctx, front, a, api.StopBody{Phase: "push"}); err != nil {
		t.Fatal(err)
	}
	ra := e.want(a, store.ApplyFailed)
	if !strings.Contains(ra.Remote.Detail, "stays on main") || !strings.Contains(ra.Remote.Detail, "unless it is reverted") {
		t.Fatalf("detail %q", ra.Remote.Detail)
	}
	fr.pushMain = nil
	if err := e.approve(b); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12 && e.get(b).State != store.Applied; i++ {
		ck.add(11 * time.Second)
		e.step()
	}
	e.want(b, store.Applied)
	ra = e.want(a, store.ApplyFailed)
	if !ra.Remote.MainPushed || !strings.Contains(ra.Remote.Detail, "pushed to the remote with "+b) {
		t.Errorf("A's remote after B's push: %+v", ra.Remote)
	}
}

// an approval that waits behind the holder says what for.
func TestWaitingApprovalSaysWhatItWaitsFor(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPending, Seen: true}}
	a := toWaiting(t, e)
	b := e.create("second", "lift")
	e.step()
	e.want(b, store.Review)
	e.approve(b)
	ck.add(11 * time.Second)
	e.step()
	r := e.want(b, store.Approved)
	if r.Remote == nil || r.Remote.Detail != "waits for "+a+" to reach the remote" {
		t.Fatalf("remote %+v", r.Remote)
	}
}

// a stop that ends the request tidies it like every other ending: the
// remote branch, the staged ref, the agent dir.
func TestStopTidiesAnEndedRequest(t *testing.T) {
	e, fr, _, id := pushPending(t)
	dir := filepath.Join(e.b.State, "agent", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	n := fr.count("deletebranch")
	if _, err := stopSvc(t, e).Stop(e.ctx, front, id, api.StopBody{Phase: "push"}); err != nil {
		t.Fatal(err)
	}
	if fr.count("deletebranch") != n+1 {
		t.Error("cuttle/<id> is still on the remote")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the agent dir stayed: %v", err)
	}
}

// landHook is a Workspace whose Land runs a hook first.
type landHook struct {
	*memWS
	hook func()
}

func (l landHook) Land(ctx context.Context, m MergeSpec, staged string) (string, error) {
	if l.hook != nil {
		l.hook()
	}
	return l.memWS.Land(ctx, m, staged)
}

// Stop and Land are one at a time: a stop that arrives while Land runs waits
// for the move to finish, and then finds a request that has moved on. (Without
// the lock it saw `approved`, sent it back to review, and the move to applying
// failed with main already changed.)
func TestStopWaitsForLand(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	id := toWaiting(t, e)
	s := stopSvc(t, e)
	var stopErr error
	done := make(chan struct{})
	e.b.WS = landHook{memWS: e.ws, hook: func() {
		go func() {
			_, stopErr = s.Stop(e.ctx, front, id, api.StopBody{Phase: "ci"})
			close(done)
		}()
		time.Sleep(50 * time.Millisecond) // the stop is at the lock, Land hasn't returned
	}}
	ck.add(11 * time.Second)
	e.step()
	<-done
	if code(stopErr) != api.CodeWrongState {
		t.Fatalf("stop during Land: %v", stopErr)
	}
	e.want(id, store.Applied)
}

// The wait re-reads the request under the lock: a stop that completed after
// the CI read but before the lock means nothing lands.
func TestWaitCINothingLandsAfterAStop(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	id := toWaiting(t, e)
	s := stopSvc(t, e)
	fr.onCheckMain = func() {
		if _, err := s.Stop(e.ctx, front, id, api.StopBody{Phase: "ci"}); err != nil {
			t.Error(err)
		}
	}
	ck.add(11 * time.Second)
	e.step()
	e.want(id, store.Review)
	if e.ws.merges != 0 || len(e.ap.calls) != 0 {
		t.Fatalf("a stopped request landed: merges %d", e.ws.merges)
	}
}

// The push of main re-reads the request under the lock too: a stale copy of
// a request that was stopped pushes nothing.
func TestPushMainRechecksUnderTheLock(t *testing.T) {
	e, fr, _, id := pushPending(t)
	stale := e.get(id)
	if _, err := stopSvc(t, e).Stop(e.ctx, front, id, api.StopBody{Phase: "push"}); err != nil {
		t.Fatal(err)
	}
	fr.pushMain = nil
	n := fr.count("pushmain")
	if stopped, err := e.b.pushMain(e.ctx, stale); !stopped || err != nil || fr.count("pushmain") != n {
		t.Fatalf("stopped %v err %v pushes %d→%d", stopped, err, n, fr.count("pushmain"))
	}
}

// Stop releases main, which everyone shares: on a request someone picked
// up, its requester may stop the wait too.
func TestStopByRequesterOfPickedUp(t *testing.T) {
	e, fr, _ := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPending, Seen: true}}
	id := toWaiting(t, e)
	if _, err := e.st.Update(id, func(r *store.Request) error {
		now := time.Now()
		r.By, r.PickedBy, r.PickedAt, r.PickupText = "bob", "admin", &now, "admin's words"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, err := NewService(e.st, e.b, "dev-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Logf = func(string, ...any) {}
	ci := api.StopBody{Phase: "ci"}
	if _, err := s.Stop(e.ctx, asUser("bob"), id, ci); err != nil {
		t.Errorf("bob stops admin's pick: %v", err)
	}
	if r := e.want(id, store.Review); r.PickedBy != "admin" {
		t.Errorf("picked by %q after the stop", r.PickedBy)
	}
}

// An approval that only waited for another at the remote never went there itself. When
// Cuttle is started again without the remote, it merges and applies as any other.
func TestAWaitingNoteWithoutTheRemote(t *testing.T) {
	e, fr, _ := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPending, Seen: true}}
	a := toWaiting(t, e)
	b := e.create("second", "lift")
	e.step()
	e.want(b, store.Review)
	if err := e.approve(b); err != nil {
		t.Fatal(err)
	}
	e.step()
	if r := e.want(b, store.Approved); r.Remote == nil || r.Remote.Detail != "waits for "+a+" to reach the remote" {
		t.Fatalf("no note: %+v", r.Remote)
	}
	// With the remote, the record stays: main is pushed before anything is applied.
	kept := e.create("third", "lift")
	e.step()
	e.want(kept, store.Review)
	if err := e.approve(kept); err != nil {
		t.Fatal(err)
	}
	e.step()
	if err := e.b.markApplying(kept, "m", nil); err != nil || e.get(kept).Remote == nil {
		t.Errorf("with the remote: %v %+v", err, e.get(kept).Remote)
	}
	if _, err := e.st.Transition(kept, store.ApplyFailed, func(*store.Request) error { return nil }); err != nil {
		t.Fatal(err)
	}

	e.b.Remote, e.b.ciDue = nil, map[string]time.Time{}
	for range 10 {
		e.b.Step(e.ctx) // the first request's own steps give errors
	}
	if r := e.want(b, store.Applied); r.Remote != nil || e.b.errs[b] != 0 {
		t.Errorf("%+v, %d errors", r.Remote, e.b.errs[b])
	}
	e.want(a, store.Failed) // its commit was out for CI

	// The same after a red CI, approved again.
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIFail, Seen: true}}
	a = toWaiting(t, e)
	ck.add(11 * time.Second)
	e.step()
	e.want(a, store.Review)
	e.b.Remote, e.b.ciDue = nil, map[string]time.Time{}
	if err := e.approve(a); err != nil {
		t.Fatal(err)
	}
	if r := e.get(a); r.Remote == nil || r.Remote.Phase != store.RemoteFailed {
		t.Fatalf("no record of the red CI: %+v", r.Remote)
	}
	e.step()
	e.want(a, store.Applied)

	// One that landed after its CI, right before Cuttle was stopped: main was never pushed,
	// and that isn't forgotten.
	e, _, _ = remoteEnv(t)
	a = toWaiting(t, e)
	e.b.Remote = nil
	if err := e.b.markApplying(a, "m", nil); err != nil || e.get(a).Remote == nil {
		t.Errorf("landed, not pushed: %v %+v", err, e.get(a).Remote)
	}
}
