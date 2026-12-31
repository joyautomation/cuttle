package builder

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/store"
)

// fakeRemote is a scripted remote and CI.
type fakeRemote struct {
	noCI        bool
	mu          sync.Mutex
	log         []string // every call, in order
	mainErr     error    // CheckMain
	pushErr     error    // PushBranch
	ci          []CIResult
	ciErr       error
	pushMain    error
	holdsErr    error             // MainHolds
	deleteErr   error             // DeleteBranch
	deleteIn    time.Duration     // the time that the last DeleteBranch had, zero for no limit
	onCI        func()            // runs inside CI, outside the lock
	branches    map[string]string // id → commit pushed
	remoteMain  string
	ciAsked     []string
	keepLimited bool   // the last KeepBranch had a time limit
	onKeep      func() // runs inside KeepBranch, outside the lock
	onCheckMain func() // runs inside CheckMain/HeldHead, outside the lock

	onPush      func(ctx context.Context, c string) error // runs inside PushMain, outside the lock
	unannounced bool                                      // main is there without its go-ahead
	reached     Reached
	reachedErr  error
	signs       bool
	canSign     error
	askedServer []bool // each CanSign
}

func newFakeRemote() *fakeRemote { return &fakeRemote{branches: map[string]string{}} }

func (f *fakeRemote) note(s string) { f.log = append(f.log, s) }

func (f *fakeRemote) CheckMain(ctx context.Context, head string) error {
	if f.onCheckMain != nil {
		f.onCheckMain()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("checkmain")
	return f.mainErr
}
func (f *fakeRemote) HeldHead(ctx context.Context, head string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("heldhead")
	if f.mainErr != nil {
		return "", f.mainErr
	}
	if f.remoteMain != "" {
		return f.remoteMain, nil
	}
	return head, nil
}
func (f *fakeRemote) MainHolds(ctx context.Context, c string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("mainholds")
	return f.remoteMain == c, f.holdsErr
}
func (f *fakeRemote) PushBranch(ctx context.Context, id, c string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("pushbranch")
	if f.pushErr != nil {
		return f.pushErr
	}
	f.branches[id] = c
	return nil
}
func (f *fakeRemote) KeepBranch(ctx context.Context, id, c string) error {
	if f.onKeep != nil {
		f.onKeep()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("keepbranch")
	if ctx.Err() != nil {
		return ctx.Err()
	}
	_, f.keepLimited = ctx.Deadline()
	if f.pushErr != nil {
		return f.pushErr
	}
	if at := f.branches[id]; at != "" && at != c {
		return &RefusedError{Why: "rejected: " + at + " is there"}
	}
	f.branches[id] = c
	return nil
}
func (f *fakeRemote) HasCI() bool { return !f.noCI }
func (f *fakeRemote) Signs() bool { return f.signs }
func (f *fakeRemote) Announced(context.Context, string) (bool, error) {
	return !f.unannounced, nil
}
func (f *fakeRemote) Reached(ctx context.Context, c string) (Reached, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("reached")
	return f.reached, f.reachedErr
}
func (f *fakeRemote) CanSign(ctx context.Context, c string, ask bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.askedServer = append(f.askedServer, ask)
	return f.canSign
}

func (f *fakeRemote) CI(ctx context.Context, c string) (CIResult, error) {
	if f.onCI != nil {
		f.onCI()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("ci")
	f.ciAsked = append(f.ciAsked, c)
	if f.ciErr != nil {
		return CIResult{}, f.ciErr
	}
	if len(f.ci) == 0 {
		return CIResult{State: CIPending}, nil
	}
	r := f.ci[0]
	if len(f.ci) > 1 {
		f.ci = f.ci[1:]
	}
	return r, nil
}
func (f *fakeRemote) PushMain(ctx context.Context, c string) error {
	if f.onPush != nil {
		if err := f.onPush(ctx, c); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("pushmain")
	if f.pushMain != nil {
		return f.pushMain
	}
	f.remoteMain = c
	return nil
}
func (f *fakeRemote) DeleteBranch(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("deletebranch")
	if d, ok := ctx.Deadline(); ok {
		f.deleteIn = time.Until(d)
	}
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.branches, id)
	return nil
}

func (f *fakeRemote) count(s string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, x := range f.log {
		if x == s {
			n++
		}
	}
	return n
}

// remoteEnv is an env with CI/CD mode on and a clock the test moves.
func remoteEnv(t *testing.T) (*env, *fakeRemote, *clock) {
	e := setup(t, editLift)
	fr := newFakeRemote()
	ck := e.clock()
	e.b.Remote = fr
	e.b.RemoteTimes = RemoteTimes{Poll: 10 * time.Second, Start: time.Minute, Timeout: 10 * time.Minute}
	return e, fr, ck
}

// toWaiting files a request, approves it, and steps until its branch is up.
func toWaiting(t *testing.T, e *env) string {
	t.Helper()
	id := e.create("trip", "lift")
	e.step()
	e.want(id, store.Review)
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step() // staged
	if r := e.want(id, store.Approved); r.Remote == nil || r.Remote.Phase != store.RemoteStaged {
		t.Fatalf("remote %+v", r.Remote)
	}
	if h, _ := e.ws.Head(e.ctx); h != e.get(id).Base {
		t.Fatal("staging moved main")
	}
	e.step() // pushed
	if r := e.want(id, store.Approved); r.Remote.Phase != store.RemoteWaiting || r.Remote.PushedAt == nil {
		t.Fatalf("remote %+v", r.Remote)
	}
	return id
}

func TestRemotePassLandsTheStagedCommit(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPending, Seen: true}, {State: CIPass, Seen: true}}
	id := toWaiting(t, e)
	staged := e.get(id).Remote.Staged
	if fr.branches[id] != staged {
		t.Fatalf("pushed %q, staged %q", fr.branches[id], staged)
	}
	// Not due: nothing is read, nothing else is picked.
	if e.step() || fr.count("ci") != 0 {
		t.Fatal("polled before it was due")
	}
	ck.add(11 * time.Second)
	e.step()
	r := e.want(id, store.Approved)
	if r.Remote.CheckedAt == nil || e.ws.merges != 0 {
		t.Fatalf("pending: %+v merges %d", r.Remote, e.ws.merges)
	}
	ck.add(11 * time.Second)
	e.step()
	r = e.want(id, store.Applied)
	if r.Merge != staged {
		t.Fatalf("merged %s, CI saw %s", r.Merge, staged)
	}
	for _, c := range fr.ciAsked {
		if c != staged {
			t.Errorf("CI asked about %s", c)
		}
	}
	if fr.remoteMain != staged || !r.Remote.MainPushed {
		t.Errorf("remote main %q pushed %v", fr.remoteMain, r.Remote.MainPushed)
	}
	// The remote holds the merge before anything is applied.
	if i, j := idx(fr.log, "pushmain"), len(fr.log); i < 0 || len(e.ap.calls) != 1 || j == 0 {
		t.Errorf("log %v applies %d", fr.log, len(e.ap.calls))
	}
	if h, _ := e.ws.Head(e.ctx); h != staged {
		t.Error("main isn't the staged commit")
	}
}

func idx(l []string, s string) int {
	for i, x := range l {
		if x == s {
			return i
		}
	}
	return -1
}

func TestRemoteCIFailureGoesBackToReview(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIFail, Seen: true, Detail: "cuttle-gate: a TODO file", URL: "https://ci.example/run/1"}}
	id := toWaiting(t, e)
	base, _ := e.ws.Head(e.ctx)
	ck.add(11 * time.Second)
	e.step()
	r := e.want(id, store.Review)
	if r.Decision != nil || !hasFlag(r, store.FlagCIFailed) || r.Remote.Phase != store.RemoteFailed ||
		!strings.Contains(r.Remote.Detail, "TODO") || r.Remote.URL != "https://ci.example/run/1" {
		t.Fatalf("flags %+v remote %+v decision %+v", r.Flags, r.Remote, r.Decision)
	}
	if h, _ := e.ws.Head(e.ctx); h != base || e.ws.merges != 0 || len(e.ap.calls) != 0 || fr.remoteMain != "" {
		t.Error("a failed CI moved something")
	}
	if len(fr.branches) != 0 {
		t.Error("the branch was left on the remote")
	}
	// Approved again, with CI green this time: staged again, CI'd again.
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step()
	e.step()
	ck.add(11 * time.Second)
	e.step()
	r = e.want(id, store.Applied)
	if hasFlag(r, store.FlagCIFailed) {
		t.Error("a stale ci-failed flag")
	}
}

func TestRemoteNoCheckAppearingNeverPasses(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPending, Seen: false}}
	id := toWaiting(t, e)
	ck.add(30 * time.Second)
	e.step()
	e.want(id, store.Approved)
	ck.add(31 * time.Second)
	e.step()
	r := e.want(id, store.Review)
	if !hasFlag(r, store.FlagCIFailed) || !strings.Contains(r.Remote.Detail, "no required check appeared") {
		t.Errorf("%+v", r.Remote)
	}
}

func TestRemoteCITimeout(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPending, Seen: true}}
	id := toWaiting(t, e)
	ck.add(9 * time.Minute)
	e.step()
	e.want(id, store.Approved)
	ck.add(2 * time.Minute)
	e.step()
	r := e.want(id, store.Review)
	if !hasFlag(r, store.FlagCIFailed) || !strings.Contains(r.Remote.Detail, "didn't finish") {
		t.Errorf("%+v", r.Remote)
	}
}

func TestRemoteCIAPIDownIsNotAVerdict(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ciErr = errors.New("503")
	id := toWaiting(t, e)
	for i := 0; i < 5; i++ { // more than MaxErrors
		ck.add(11 * time.Second)
		e.step()
	}
	r := e.want(id, store.Approved)
	if !strings.Contains(r.Remote.Detail, "unavailable") {
		t.Errorf("%+v", r.Remote)
	}
	fr.ciErr = nil
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	ck.add(11 * time.Second)
	e.step()
	e.want(id, store.Applied)
}

// A CI API that is down for longer than --remote-ci-start says nothing about
// whether a check appeared.
func TestRemoteCIAPIDownPastStartIsNotNoCheck(t *testing.T) {
	e, fr, ck := remoteEnv(t) // Start = 1 min
	fr.ciErr = errors.New("503")
	id := toWaiting(t, e)
	for i := 0; i < 8; i++ { // 88 s
		ck.add(11 * time.Second)
		e.step()
	}
	r := e.want(id, store.Approved)
	if !strings.Contains(r.Remote.Detail, "unavailable") {
		t.Errorf("%+v", r.Remote)
	}
	// The overall timeout still ends it.
	ck.add(11 * time.Minute)
	e.step()
	r = e.want(id, store.Review)
	if !strings.Contains(r.Remote.Detail, "didn't finish") {
		t.Errorf("%+v", r.Remote)
	}
}

// The remote's main moves during the CI wait: found just before Land, while
// local main is untouched.
func TestRemoteMainMovedOnTheRemoteDuringCIIsCaughtBeforeLand(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	id := toWaiting(t, e)
	before, _ := e.ws.Head(e.ctx)
	fr.mu.Lock()
	fr.mainErr = &RefusedError{Why: "the remote's main moved", Diverged: true}
	fr.mu.Unlock()
	ck.add(11 * time.Second)
	e.step()
	r := e.want(id, store.Review)
	if h, _ := e.ws.Head(e.ctx); h != before {
		t.Error("main moved")
	}
	if len(r.Flags) == 0 || r.Flags[len(r.Flags)-1].Kind != store.FlagRemoteDiverged || fr.count("pushmain") != 0 {
		t.Errorf("flags %+v", r.Flags)
	}
}

func TestRemoteRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*fakeRemote)
		flag store.FlagKind
	}{
		{"diverged", func(f *fakeRemote) {
			f.mainErr = &RefusedError{Why: "remote main holds commits Cuttle doesn't", Diverged: true}
		}, store.FlagRemoteDiverged},
		{"push refused", func(f *fakeRemote) { f.pushErr = &RefusedError{Why: "401 bad credential"} }, store.FlagRemoteRefused},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, fr, _ := remoteEnv(t)
			c.set(fr)
			id := e.create("trip", "lift")
			e.step()
			e.approve(id)
			e.step()
			if fr.mainErr == nil {
				e.step()
			}
			r := e.want(id, store.Review)
			if !hasFlag(r, c.flag) || r.Decision != nil || e.ws.merges != 0 || len(e.ap.calls) != 0 {
				t.Errorf("flags %+v", r.Flags)
			}
			if fr.mainErr != nil && fr.count("pushbranch") != 0 {
				t.Error("pushed to a diverged remote")
			}
		})
	}
}

func TestRemoteTransientPushIsRetried(t *testing.T) {
	e, fr, _ := remoteEnv(t)
	id := e.create("trip", "lift")
	e.step()
	e.approve(id)
	e.step() // staged
	fr.pushErr = errors.New("connection reset")
	if _, err := e.run.once(e.ctx); err == nil {
		t.Fatal("no error")
	}
	e.want(id, store.Approved)
	fr.pushErr = nil
	e.step()
	if r := e.want(id, store.Approved); r.Remote.Phase != store.RemoteWaiting {
		t.Errorf("%+v", r.Remote)
	}
}

// Main moves while a commit is out for CI: that commit never lands. The
// approval starts again, and CI reads the new commit.
func TestRemoteMainMovedNeverLandsAnUnseenCommit(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	id := toWaiting(t, e)
	old := e.get(id).Remote.Staged
	e.ws.commitOnMain(map[string]string{"units/lift/tests/main.test.st": "TEST 2\n"})
	ck.add(11 * time.Second)
	for i := 0; i < 8 && e.get(id).State == store.Approved; i++ {
		e.step()
		ck.add(11 * time.Second)
	}
	r := e.want(id, store.Applied)
	if r.Merge == old {
		t.Fatal("landed the commit CI saw before main moved")
	}
	if r.Merge != r.Remote.Staged {
		t.Fatalf("merged %s, staged %s", r.Merge, r.Remote.Staged)
	}
	seen := false
	for _, c := range fr.ciAsked {
		seen = seen || c == r.Merge
	}
	if !seen {
		t.Errorf("CI never read the landed commit %s: %v", r.Merge, fr.ciAsked)
	}
	if e.ws.merges != 1 {
		t.Errorf("%d merges", e.ws.merges)
	}
}

func TestRemoteHoldsOtherApprovals(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPending, Seen: true}}
	a := toWaiting(t, e)
	b := e.create("second", "lift")
	e.step()
	e.want(b, store.Review)
	e.approve(b)
	for i := 0; i < 3; i++ {
		ck.add(11 * time.Second)
		e.step()
	}
	if r := e.get(b); r.Remote != nil && r.Remote.Phase != store.RemoteFailed {
		t.Fatalf("the second approval was staged while the first waits: %+v", r.Remote)
	}
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	ck.add(11 * time.Second)
	e.step()
	e.want(a, store.Applied)
}

func TestRemoteMainPushRefusedIsApplyFailed(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	fr.pushMain = &RefusedError{Why: "protected branch"}
	id := toWaiting(t, e)
	ck.add(11 * time.Second)
	e.step()
	r := e.want(id, store.ApplyFailed)
	if len(e.ap.calls) != 0 || !strings.Contains(r.Remote.Detail, "merged here, not pushed") {
		t.Errorf("applies %d remote %+v", len(e.ap.calls), r.Remote)
	}
	if h, _ := e.ws.Head(e.ctx); h != r.Merge {
		t.Error("main lost the merge")
	}
}

// A blip on the push of main after green must not end the request: it
// waits, says why, and applies once the push goes through.
func TestRemoteMainPushBlipWaitsAndRetries(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	fr.pushMain = errors.New("dial tcp: i/o timeout")
	id := toWaiting(t, e)
	ck.add(11 * time.Second)
	e.step()
	for i := 0; i < 3*MaxErrors; i++ { // far more than MaxErrors
		ck.add(11 * time.Second)
		e.step()
	}
	r := e.want(id, store.Applying)
	if len(e.ap.calls) != 0 || !strings.Contains(r.Remote.Detail, "merged, push pending: dial tcp") || r.Remote.MainPushed {
		t.Fatalf("applies %d remote %+v", len(e.ap.calls), r.Remote)
	}
	if fr.count("pushmain") < 3 {
		t.Errorf("pushmain tried %d times", fr.count("pushmain"))
	}
	// Not due: no push is tried.
	n := fr.count("pushmain")
	e.step()
	if fr.count("pushmain") != n {
		t.Error("retried before it was due")
	}
	fr.pushMain = nil
	ck.add(31 * RemoteTimes{}.withDefaults().Poll) // past the backoff's cap
	e.step()
	r = e.want(id, store.Applied)
	if !r.Remote.MainPushed || r.Remote.Detail != "" || len(e.ap.calls) != 1 || fr.remoteMain != r.Merge {
		t.Errorf("remote %+v applies %d remoteMain %s", r.Remote, len(e.ap.calls), fr.remoteMain)
	}
}

// A request that ends takes its staged ref and its remote branch with it.
func TestRemoteEndedRequestIsTidied(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	fr.pushMain = &RefusedError{Why: "protected branch"}
	id := toWaiting(t, e)
	n := fr.count("deletebranch")
	ck.add(11 * time.Second)
	e.step()
	e.want(id, store.ApplyFailed)
	if fr.count("deletebranch") != n+1 {
		t.Errorf("deletebranch %d, was %d", fr.count("deletebranch"), n)
	}
	ws := e.ws
	if len(ws.drops) != 1 || ws.drops[0] != id {
		t.Errorf("drops %v", ws.drops)
	}
}

func TestRemoteRestartResumesWithoutRestaging(t *testing.T) {
	e, fr, ck := remoteEnv(t)
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	id := toWaiting(t, e)
	staged := e.get(id).Remote.Staged
	stages := e.ws.stages
	e.b.mu.Lock()
	e.b.ciDue = map[string]time.Time{} // a restart forgets the timers
	e.b.mu.Unlock()
	ck.add(time.Second)
	e.step()
	r := e.want(id, store.Applied)
	if r.Merge != staged || e.ws.stages != stages || fr.count("pushbranch") != 1 {
		t.Errorf("merge %s staged %s stages %d→%d pushes %d", r.Merge, staged, stages, e.ws.stages, fr.count("pushbranch"))
	}
}

func TestRemoteOffLeavesTheFlowAlone(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	e.step()
	e.approve(id)
	e.step()
	r := e.want(id, store.Applied)
	if r.Remote != nil || e.ws.stages != 0 {
		t.Errorf("remote %+v stages %d", r.Remote, e.ws.stages)
	}
}

// With a key, what can't get a go-ahead goes back to review before it is on main: at the
// staging, and again right before it lands.
func TestWhatCannotBeSignedNeverLands(t *testing.T) {
	no := &RefusedError{Here: true, Why: "units/x is a symlink"}
	for _, when := range []string{"staged", "landing"} {
		e, fr, ck := remoteEnv(t)
		fr.ci = []CIResult{{State: CIPass, Seen: true}}
		var id string
		if when == "staged" {
			fr.canSign = no
			id = e.create("trip", "lift")
			e.step()
			if err := e.approve(id); err != nil {
				t.Fatal(err)
			}
		} else {
			id = toWaiting(t, e)
			fr.canSign = no
			ck.add(11 * time.Second)
		}
		e.step()
		r := e.want(id, store.Review)
		if h, _ := e.ws.Head(e.ctx); h != r.Base || fr.count("pushmain") != 0 || when == "staged" && fr.count("pushbranch") != 0 {
			t.Errorf("%s: main moved, or something was pushed: %v", when, fr.log)
		}
		if !hasFlag(r, store.FlagRemoteRefused) || r.Remote.Detail != no.Why {
			t.Errorf("%s: %+v %+v", when, r.Flags, r.Remote)
		}
		for _, f := range r.Flags {
			if strings.Contains(f.Detail, "the remote refused") {
				t.Errorf("%s: it blames the server: %s", when, f.Detail)
			}
		}
	}
}

// A refusal longer than a commit's subject line arrives whole, on the card and behind it.
func TestALongRefusalArrivesWhole(t *testing.T) {
	why := "remote: Changes are frozen on this server until the audit of the pumps is over. Ask the person on call to lift the freeze, then approve once more."
	e, fr, _ := remoteEnv(t)
	fr.pushErr = &RefusedError{Why: why}
	id := e.create("trip", "lift")
	e.step()
	e.approve(id)
	e.step()
	e.step()
	r := e.want(id, store.Review)
	var said string
	for _, f := range r.Flags {
		if f.Kind == store.FlagRemoteRefused {
			said = f.Detail
		}
	}
	if said != "the remote refused: "+why || r.Remote.Detail != why {
		t.Errorf("flag %q\ndetail %q", said, r.Remote.Detail)
	}
}

func TestShortText(t *testing.T) {
	words := strings.Repeat("abcdefghi ", 40)
	for in, want := range map[string]string{
		"  one\ntwo\r\n\tthree  ": "one two three",
		"a\x00b\x1bc\x7fd\u009be": "a b c d e",
		words:                     strings.TrimRight(words[:290], " ") + "…",
		strings.Repeat("x", 400):  strings.Repeat("x", 297) + "…",
		strings.Repeat("é", 200):  strings.Repeat("é", 148) + "…",
	} {
		if got := shortText(in); got != want {
			t.Errorf("shortText(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}
