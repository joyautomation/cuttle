package builder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

// clock is a test clock for the builder: now plus whatever was added.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.at }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

func (c *clock) set(at time.Time) {
	c.mu.Lock()
	c.at = at
	c.mu.Unlock()
}

func (e *env) clock() *clock {
	c := &clock{at: time.Now()}
	e.b.Now = c.now
	return c
}

// lease takes a lease for a new request, with no round run.
func (e *env) lease() (string, *runnerapi.Lease) {
	e.t.Helper()
	id := e.create("trip the pump", "lift")
	l, err := e.run.take(e.ctx)
	if err != nil || l == nil {
		e.t.Fatalf("take: %v %v", l, err)
	}
	return id, l
}

func (e *env) fetch(l *runnerapi.Lease) {
	e.t.Helper()
	cf, err := e.b.Context(e.ctx, e.run.c, l.Lease, l.Round)
	if err != nil {
		e.t.Fatalf("context: %v", err)
	}
	cf.Close()
}

func codeOf(err error) string {
	var e *runnerapi.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func reasonOf(err error) runnerapi.Reason {
	var e *runnerapi.Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}

// upBody packs files and a result as a runner would.
func upBody(t *testing.T, files map[string]string, res runnerapi.Result) []byte {
	t.Helper()
	dir := t.TempDir()
	for p, v := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o700)
		os.WriteFile(filepath.Join(dir, p), []byte(v), 0o600)
	}
	if res.Auth == "" {
		res.Auth = runnerapi.AuthAPIKey
	}
	if res.Agent == "" {
		res.Agent, res.AgentVersion, res.Model = "fake", "1", "test-model"
	}
	b, err := packTree(dir, &res)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var liftFiles = map[string]string{"units/lift/programs/main.st": "PROGRAM main (* trip *) END_PROGRAM\n",
	"units/lift/nautilus.yaml": "name: lift\n"}

func (e *env) upload1(l *runnerapi.Lease, body []byte) (runnerapi.UploadAnswer, error) {
	return e.b.Upload(e.ctx, e.run.c, l.Lease, l.Round, runnerapi.UploadBody{R: bytes.NewReader(body)})
}

// steps runs the loop until it has nothing to do.
func (e *env) steps() {
	e.t.Helper()
	for i := 0; i < 20; i++ {
		did, err := e.b.Step(e.ctx)
		if err != nil {
			e.t.Fatalf("step: %v", err)
		}
		if !did {
			return
		}
	}
}

// The lease cut table: which cuts count, what the round and the request keep.
func TestEndLeaseCuts(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		name    string
		fetched bool
		reason  runnerapi.Reason
		started *bool
		counted bool
		cut     store.Cut
	}{
		{"lapsed before context", false, runnerapi.ReasonLapsed, nil, false, store.CutLeaseLost},
		{"lapsed", true, runnerapi.ReasonLapsed, nil, true, store.CutLeaseLost},
		{"deadline", true, runnerapi.ReasonDeadline, nil, true, store.CutLeaseLost},
		{"released, not started", true, runnerapi.ReasonReleased, &no, false, store.CutReleased},
		{"released, started", true, runnerapi.ReasonReleased, &yes, true, store.CutReleased},
		{"released, no word", true, runnerapi.ReasonReleased, nil, true, store.CutReleased},
		{"superseded", true, runnerapi.ReasonSuperseded, nil, true, store.CutReleased},
		{"revoked", true, runnerapi.ReasonRevoked, nil, true, store.CutRevoked},
		{"revoked before context", false, runnerapi.ReasonRevoked, nil, false, store.CutRevoked},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t, editLift)
			id, l := e.lease()
			if c.fetched {
				e.fetch(l)
			}
			if err := e.b.endLease(id, l.Lease, c.reason, c.started); err != nil {
				t.Fatal(err)
			}
			r := e.want(id, store.Queued)
			if r.Lease != nil || r.LastCut == nil || r.LastCut.Counted != c.counted || r.LastCut.Cut != c.cut ||
				r.LastCut.Runner != "dev-box" || r.LastCut.Round != 1 {
				t.Fatalf("lease %+v last cut %+v", r.Lease, r.LastCut)
			}
			if c.counted {
				if len(r.Rounds) != 1 || r.Rounds[0].Cut != c.cut || r.Interrupted != 1 || r.UncountedCuts != 0 || r.NextRound != store.RoundRestart {
					t.Fatalf("rounds %+v interrupted %d uncounted %d next %q", r.Rounds, r.Interrupted, r.UncountedCuts, r.NextRound)
				}
			} else if len(r.Rounds) != 0 || r.Interrupted != 0 || r.UncountedCuts != 1 || r.NextRound != "" {
				t.Fatalf("rounds %+v interrupted %d uncounted %d next %q", r.Rounds, r.Interrupted, r.UncountedCuts, r.NextRound)
			}
			// The runner hears why.
			_, err := e.b.Heartbeat(e.ctx, e.run.c, l.Lease, runnerapi.HeartbeatBody{Round: 1})
			if codeOf(err) != runnerapi.CodeLeaseLost || reasonOf(err) != c.reason {
				t.Errorf("heartbeat after the cut: %v", err)
			}
		})
	}
}

// Three counted cuts fail the request; five uncounted ones too, naming the
// runner. An accepted upload resets both.
func TestCutLimits(t *testing.T) {
	e := setup(t, editLift)
	id, l := e.lease()
	e.fetch(l)
	e.st.Update(id, func(x *store.Request) error { x.Interrupted = runnerapi.CountedCutsMax - 1; return nil })
	e.b.endLease(id, l.Lease, runnerapi.ReasonLapsed, nil)
	if r := e.want(id, store.Failed); !strings.Contains(r.FailedReason, "3 times") {
		t.Errorf("reason %q", r.FailedReason)
	}

	e = setup(t, editLift)
	id, l = e.lease()
	e.st.Update(id, func(x *store.Request) error { x.UncountedCuts = runnerapi.UncountedCutsMax - 1; return nil })
	e.b.endLease(id, l.Lease, runnerapi.ReasonLapsed, nil)
	if r := e.want(id, store.Failed); !strings.Contains(r.FailedReason, "dev-box") || !strings.Contains(r.FailedReason, "never started") {
		t.Errorf("reason %q", r.FailedReason)
	}

	e = setup(t, editLift)
	id, l = e.lease()
	e.st.Update(id, func(x *store.Request) error {
		x.Interrupted, x.UncountedCuts = 2, 4
		x.LastCut = &store.LastCut{Runner: "x"}
		return nil
	})
	e.fetch(l)
	if _, err := e.upload1(l, upBody(t, liftFiles, runnerapi.Result{})); err != nil {
		t.Fatal(err)
	}
	if r := e.get(id); r.Interrupted != 0 || r.UncountedCuts != 0 || r.LastCut != nil {
		t.Errorf("after an accepted upload: %d %d %+v", r.Interrupted, r.UncountedCuts, r.LastCut)
	}
}

func TestTakeRefusals(t *testing.T) {
	e := setup(t, editLift)
	e.create("x", "lift")
	zero := 0
	body := runnerapi.TakeBody{WaitS: &zero, Process: e.run.process, Runner: e.run.info()}
	body.Runner.Auth = runnerapi.AuthSubscription
	if _, err := e.b.Take(e.ctx, e.run.c, body); codeOf(err) != runnerapi.CodeValidation {
		t.Errorf("auth mismatch: %v", err)
	}
	sub := e.run.c
	sub.Auth = runnerapi.AuthSubscription
	body.Runner.Budget = &runnerapi.Budget{Day: "2026-12-13", CapUSD: 5, ResetsAt: "2026-12-14T00:00:00Z"}
	if _, err := e.b.Take(e.ctx, sub, body); codeOf(err) != runnerapi.CodeValidation || !strings.Contains(err.Error(), "no budget") {
		t.Errorf("a subscription runner that sends a budget: %v", err)
	}
	body = runnerapi.TakeBody{WaitS: &zero, Process: e.run.process, Runner: e.run.info()}
	body.Runner.NautVersion = "0.1.0"
	_, err := e.b.Take(e.ctx, e.run.c, body)
	var re *runnerapi.Error
	if !errors.As(err, &re) || re.Code != runnerapi.CodeVersionMismatch || re.Want != testNaut {
		t.Errorf("naut mismatch: %v", err)
	}
	if rs := e.b.Runners(); len(rs) != 1 || !strings.Contains(rs[0].Blocked, "0.1.0") || rs[0].Name != "dev-box" {
		t.Errorf("runners %+v", rs)
	}
	if rs := e.b.Runners(); rs[0].Kernel != "" {
		t.Errorf("a kernel nobody named: %+v", rs)
	}
	// An exhausted runner keeps polling and gets no lease.
	body = runnerapi.TakeBody{WaitS: &zero, Process: e.run.process, Runner: e.run.info()}
	body.Runner.Kernel = "6.8.0-49-generic"
	body.Runner.Budget = &runnerapi.Budget{Day: "2026-12-13", CapUSD: 5, SpentUSD: 5, ResetsAt: "2026-12-14T00:00:00Z", Exhausted: true}
	if l, err := e.b.Take(e.ctx, e.run.c, body); l != nil || err != nil {
		t.Errorf("exhausted: %v %v", l, err)
	}
	if rs := e.b.Runners(); !strings.Contains(rs[0].Blocked, "budget") || rs[0].Budget == nil || !rs[0].Budget.Exhausted || rs[0].Kernel != "6.8.0-49-generic" {
		t.Errorf("runners %+v", rs)
	}
	// Not before Recover's first pass.
	b2 := &Builder{Store: e.st, WS: e.ws, State: e.b.State, NautVersion: testNaut}
	if _, err := b2.Take(e.ctx, e.run.c, runnerapi.TakeBody{WaitS: &zero, Process: e.run.process, Runner: e.run.info()}); codeOf(err) != runnerapi.CodeInternal {
		t.Errorf("before recover: %v", err)
	}
}

// a subscription token is a personal runner. It is leased
// only its owner's own requests, and the lease says whose (by, owner).
func TestTakeSubscription(t *testing.T) {
	e := setup(t, editLift)
	mk := func(by string) string {
		r, err := e.st.CreateNew(store.Request{Title: "x", Text: "x", By: by, State: store.Queued,
			Where: store.Where{Instance: "dev-1", Unit: "lift", Page: "/"}})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	mk("bob") // queued first, so an API-key runner would take it first
	ck := e.clock()
	ck.add(time.Second)
	own := mk("admin")
	e.run.c.Auth = runnerapi.AuthSubscription
	e.run.c.TokenID, e.run.c.Name = "rt-sub", "dana-desk"
	l, err := e.run.take(e.ctx)
	if err != nil || l == nil {
		t.Fatalf("take: %v %v", l, err)
	}
	if l.Request != own || l.By != "admin" || l.Owner != "admin" {
		t.Errorf("the subscription runner got %s (by %q, owner %q), want its owner's %s", l.Request, l.By, l.Owner, own)
	}
	// A runner that sent no leases gets the old shape: no scope, no
	// picked_by.
	if l.Scope != "" || l.PickedBy != "" {
		t.Errorf("a leases-0 take got scope %q picked_by %q", l.Scope, l.PickedBy)
	}
	r, _ := e.st.Get(own)
	if r.Lease == nil || r.Lease.Owner != "admin" || r.Lease.Auth != string(runnerapi.AuthSubscription) {
		t.Errorf("stored lease %+v", r.Lease)
	}
	// The job carries them too, for the runner's own check.
	var job runnerapi.Job
	jb, err := os.ReadFile(filepath.Join(e.b.roundDir(own, l.Round), "job.json"))
	if err != nil || json.Unmarshal(jb, &job) != nil || job.By != "admin" || job.Owner != "admin" {
		t.Errorf("job.json: %s %v", jb, err)
	}
	// With only bob's request queued, nothing for this runner.
	e2 := setup(t, editLift)
	r2, err := e2.st.CreateNew(store.Request{Title: "x", Text: "x", By: "bob", State: store.Queued,
		Where: store.Where{Instance: "dev-1", Unit: "lift", Page: "/"}})
	if err != nil {
		t.Fatal(err)
	}
	e2.run.c = e.run.c
	if l, err := e2.run.take(e2.ctx); l != nil || err != nil {
		t.Errorf("the subscription runner was leased %+v (%v), not its owner's", l, err)
	}
	if r, _ := e2.st.Get(r2.ID); r.State != store.Queued || r.Lease != nil {
		t.Errorf("bob's request: %s %+v", r.State, r.Lease)
	}
	// An API-key runner takes bob's. Its lease has no by or owner, so a
	// runner from before them, which reads job.json strictly, still can take it.
	e2.run.c = runnerapi.Caller{TokenID: "rt-test", Name: "dev-box", Owner: "admin", Auth: runnerapi.AuthAPIKey}
	l, err = e2.run.take(e2.ctx)
	if err != nil || l == nil || l.Request != r2.ID || l.By != "" || l.Owner != "" {
		t.Fatalf("api-key take: %+v %v", l, err)
	}
	jb, err = os.ReadFile(filepath.Join(e2.b.roundDir(r2.ID, l.Round), "job.json"))
	if err != nil {
		t.Fatal(err)
	}
	type oldLease struct {
		Lease         string           `json:"lease"`
		Request       string           `json:"request"`
		Round         int              `json:"round"`
		Kind          string           `json:"kind"`
		TimeoutS      int              `json:"timeout_s"`
		ExpiresAt     time.Time        `json:"expires_at"`
		Deadline      time.Time        `json:"deadline"`
		HeartbeatS    int              `json:"heartbeat_s"`
		BudgetLeftUSD float64          `json:"budget_left_usd"`
		NautVersion   string           `json:"naut_version"`
		Limits        runnerapi.Limits `json:"limits"`
	}
	var old struct {
		oldLease
		BriefSHA256 string `json:"brief_sha256"`
	}
	if err := runnerapi.DecodeStrict(bytes.NewReader(jb), 64<<10, &old); err != nil {
		t.Errorf("an API-key job.json doesn't decode as main's Job did: %v\n%s", err, jb)
	}
}

// leaseAnswer, which every round's answer and job.json come from (the
// first round's and a gate-fix round's on the same lease), carries by and
// owner on a subscription lease only.
func TestLeaseAnswerByOwner(t *testing.T) {
	b := &Builder{}
	// by and owner differ here (never on a real subscription lease), so
	// an answer that took one for the other shows.
	r := store.Request{ID: "r-1", By: "bob"}
	sub := &store.Lease{ID: "l-x", Owner: "admin", Auth: string(runnerapi.AuthSubscription)}
	if a := b.leaseAnswer(r, sub, store.RoundGate); a.By != "bob" || a.Owner != "admin" {
		t.Errorf("subscription: %+v", a)
	}
	for _, l := range []*store.Lease{{ID: "l-y", Owner: "admin", Auth: string(runnerapi.AuthAPIKey)}, {ID: "l-z"}} {
		if a := b.leaseAnswer(r, l, store.RoundFirst); a.By != "" || a.Owner != "" {
			t.Errorf("%+v: %+v", l, a)
		}
	}
}

// A subscription round's key-shaped files (left out by the runner's
// packer) reach the card under the red refused flag, named as key-shaped.
// Its heartbeat's budget is ignored.
func TestUploadKeyShaped(t *testing.T) {
	e := setup(t, editLift)
	e.run.c = runnerapi.Caller{TokenID: "rt-sub", Name: "dana-desk", Owner: "admin", Auth: runnerapi.AuthSubscription}
	id, l := e.lease()
	e.fetch(l)
	if _, err := e.b.Heartbeat(e.ctx, e.run.c, l.Lease, runnerapi.HeartbeatBody{Round: 1,
		Budget: &runnerapi.Budget{Day: "2026-12-13", CapUSD: 5, ResetsAt: "2026-12-14T00:00:00Z"}}); err != nil {
		t.Fatalf("a subscription heartbeat with a budget: %v", err)
	}
	if rs := e.b.Runners(); len(rs) != 1 || rs[0].Budget != nil {
		t.Errorf("the budget was kept: %+v", rs)
	}
	body := upBody(t, liftFiles, runnerapi.Result{Auth: runnerapi.AuthSubscription,
		Unsent: []runnerapi.Unsent{{Path: "units/lift/notes.txt", Why: runnerapi.WhyKeyShaped}, {Path: "units/lift/l.st", Why: runnerapi.WhySymlink}}})
	if _, err := e.upload1(l, body); err != nil {
		t.Fatal(err)
	}
	e.steps()
	r := e.want(id, store.Review)
	var f *store.Flag
	for i := range r.Flags {
		if r.Flags[i].Kind == store.FlagRefusedChange {
			f = &r.Flags[i]
		}
	}
	if f == nil || f.Severity != store.Red || !slices.Contains(f.Paths, "units/lift/notes.txt") ||
		!strings.Contains(f.Detail, "KEY-SHAPED") || !strings.Contains(f.Detail, "units/lift/notes.txt") || strings.Contains(f.Detail, "l.st") {
		t.Errorf("refused flag %+v", f)
	}
}

// A token revoked while its take waited gets no lease.
func TestStartRoundRevokedDuringPoll(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	r := e.get(id)
	e.b.Tokens = &fakeTokens{revoked: map[string]bool{"rt-test": true}}
	w := &waiter{c: e.run.c, body: runnerapi.TakeBody{Process: e.run.process, Runner: e.run.info()}, done: make(chan *runnerapi.Lease, 1)}
	if l, err := e.b.startRound(e.ctx, r, w); l != nil || err != nil {
		t.Errorf("startRound: %+v %v", l, err)
	}
	if x := e.get(id); x.State != store.Queued || x.Lease != nil {
		t.Errorf("request: %s %+v", x.State, x.Lease)
	}
}

func TestMayTake(t *testing.T) {
	r := store.Request{ID: "r-1", By: "admin"}
	for _, c := range []struct {
		c  runnerapi.Caller
		ok bool
	}{
		{runnerapi.Caller{Owner: "admin", Auth: runnerapi.AuthSubscription}, true},
		{runnerapi.Caller{Owner: "bob", Auth: runnerapi.AuthSubscription}, false},
		{runnerapi.Caller{Owner: "", Auth: runnerapi.AuthSubscription}, false},
		{runnerapi.Caller{Owner: "bob", Auth: runnerapi.AuthAPIKey}, true},
		{runnerapi.Caller{Owner: "admin", Auth: "other"}, false},
	} {
		if err := mayTake(c.c, 0, r, labelMap{}); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.c, err)
		}
	}
	if mayTake(runnerapi.Caller{Owner: "", Auth: runnerapi.AuthSubscription}, 0, store.Request{By: ""}, labelMap{}) == nil {
		t.Errorf("an empty owner matched an empty by")
	}
	// A service's request goes to api-key runners only:
	// no subscription owner is "service:<name>", not even one named so.
	svc := store.Request{ID: "r-2", By: ServiceBy("reef"), Service: "reef"}
	for _, owner := range []string{"admin", "reef", "", ServiceBy("reef"), "service:x"} {
		if mayTake(runnerapi.Caller{Owner: owner, Auth: runnerapi.AuthSubscription}, 0, svc, labelMap{}) == nil {
			t.Errorf("a subscription runner of %q may take a service's request", owner)
		}
	}
	// The rule rests on Service, not on By: an owner named "service:x"
	// does not get service x's request, by By or otherwise.
	if mayTake(runnerapi.Caller{Owner: "service:x", Auth: runnerapi.AuthSubscription}, 0, store.Request{ID: "r-3", By: "service:x", Service: "x"}, labelMap{}) == nil {
		t.Errorf("an owner named service:x may take service x's request")
	}
	if err := mayTake(runnerapi.Caller{Owner: "admin", Auth: runnerapi.AuthAPIKey}, 0, svc, labelMap{}); err != nil {
		t.Errorf("an api-key runner may not take a service's request: %v", err)
	}
}

// The check is made again under the request's lock: startRound refuses a
// subscription lease on someone else's request, and the request stays
// queued with no lease.
func TestStartRoundRefusesA12(t *testing.T) {
	e := setup(t, editLift)
	r, err := e.st.CreateNew(store.Request{Title: "x", Text: "x", By: "bob", State: store.Queued,
		Where: store.Where{Instance: "dev-1", Unit: "lift", Page: "/"}})
	if err != nil {
		t.Fatal(err)
	}
	c := runnerapi.Caller{TokenID: "rt-sub", Name: "dana-desk", Owner: "admin", Auth: runnerapi.AuthSubscription}
	w := &waiter{c: c, body: runnerapi.TakeBody{Process: e.run.process, Runner: e.run.info()}, done: make(chan *runnerapi.Lease, 1)}
	l, err := e.b.startRound(e.ctx, r, w)
	if l != nil || err != nil {
		t.Errorf("startRound: %+v %v", l, err)
	}
	if x, _ := e.st.Get(r.ID); x.State != store.Queued || x.Lease != nil || len(x.Rounds) != 0 {
		t.Errorf("request after the refusal: %s %+v %d rounds", x.State, x.Lease, len(x.Rounds))
	}
}

// one lease per token.
func TestOneLeasePerToken(t *testing.T) {
	e := setup(t, editLift)
	ck := e.clock()
	id, l1 := e.lease()
	other := e.run.process
	e.run.process = strings.Repeat("cd", 16)
	zero := 0
	if _, err := e.b.Take(e.ctx, e.run.c, runnerapi.TakeBody{WaitS: &zero, Process: e.run.process, Runner: e.run.info()}); codeOf(err) != runnerapi.CodeTokenInUse {
		t.Fatalf("a second process while the lease is alive: %v", err)
	}
	ck.add(runnerapi.SupersedeAfter + time.Second)
	l2, err := e.run.take(e.ctx)
	if err != nil || l2 == nil || l2.Lease == l1.Lease || l2.Request != id {
		t.Fatalf("supersede: %+v %v", l2, err)
	}
	if _, err := e.b.Heartbeat(e.ctx, e.run.c, l1.Lease, runnerapi.HeartbeatBody{Round: 1}); reasonOf(err) != runnerapi.ReasonSuperseded {
		t.Errorf("the old lease: %v", err)
	}
	// The same process taking again lost track of its lease: released.
	l3, err := e.run.take(e.ctx)
	if err != nil || l3 == nil || l3.Lease == l2.Lease {
		t.Fatalf("retake: %+v %v", l3, err)
	}
	// The supersede counts. The retake doesn't: no call was made on l2, so its
	// answer was lost.
	if r := e.get(id); r.UncountedCuts != 1 || r.UndoneTakes != 1 || r.Interrupted != 0 || r.Lease.ID != l3.Lease {
		t.Errorf("uncounted %d undone %d interrupted %d", r.UncountedCuts, r.UndoneTakes, r.Interrupted)
	}
	_ = other
}

func TestHeartbeatStatuses(t *testing.T) {
	e := setup(t, editLift)
	id, l := e.lease()
	hb := func(lease string, n int) (runnerapi.HeartbeatAnswer, error) {
		return e.b.Heartbeat(e.ctx, e.run.c, lease, runnerapi.HeartbeatBody{Round: n})
	}
	if a, err := hb(l.Lease, 1); err != nil || a.Status != runnerapi.StatusWorking || a.Round != 1 || a.Deadline.IsZero() {
		t.Fatalf("working: %+v %v", a, err)
	}
	if _, err := hb(l.Lease, 3); codeOf(err) != runnerapi.CodeStaleRound {
		t.Errorf("a later round: %v", err)
	}
	if _, err := hb("l-"+strings.Repeat("a", 26), 1); reasonOf(err) != runnerapi.ReasonLapsed {
		t.Errorf("unknown lease: %v", err)
	}
	stranger := e.run.c
	stranger.TokenID = "rt-other"
	if _, err := e.b.Heartbeat(e.ctx, stranger, l.Lease, runnerapi.HeartbeatBody{Round: 1}); reasonOf(err) != runnerapi.ReasonSuperseded {
		t.Errorf("another token: %v", err)
	}
	e.fetch(l)
	if _, err := e.upload1(l, upBody(t, liftFiles, runnerapi.Result{})); err != nil {
		t.Fatal(err)
	}
	a, err := hb(l.Lease, 1)
	if err != nil || a.Status != runnerapi.StatusGating || a.Deadline.IsZero() || a.Deadline.Before(time.Now()) {
		t.Fatalf("after the upload: %+v %v", a, err)
	}
	if b, _ := json.Marshal(a); bytes.Contains(b, []byte("0001-01-01")) {
		t.Errorf("the wire answer: %s", b)
	}
	if r := e.get(id); !r.Lease.Deadline.IsZero() {
		t.Error("the deadline runs on through the gate")
	}
	e.steps()
	e.want(id, store.Review)
	if a, err := hb(l.Lease, 1); err != nil || a.Status != runnerapi.StatusEnded {
		t.Fatalf("in review: %+v %v", a, err)
	}
	if err := e.b.Release(e.ctx, e.run.c, l.Lease, runnerapi.ReleaseBody{Round: 1}); err != nil {
		t.Errorf("releasing an ended lease: %v", err)
	}
}

// A gate-fix round goes to the same runner on its live lease: next-round
// at its heartbeat, once the round's context.tar is there.
func TestGateFixOnTheLease(t *testing.T) {
	e := setup(t, editLift)
	id, l := e.lease()
	e.fetch(l)
	files := map[string]string{"units/lift/FAIL": "x"}
	for k, v := range liftFiles {
		files[k] = v
	}
	if _, err := e.upload1(l, upBody(t, files, runnerapi.Result{})); err != nil {
		t.Fatal(err)
	}
	e.steps()
	r := e.want(id, store.Working)
	if r.Lease == nil || r.Lease.ID != l.Lease || r.Lease.Round != 2 || len(r.Rounds) != 2 || r.Latest().Kind != store.RoundGate {
		t.Fatalf("lease %+v rounds %d", r.Lease, len(r.Rounds))
	}
	a, err := e.b.Heartbeat(e.ctx, e.run.c, l.Lease, runnerapi.HeartbeatBody{Round: 1})
	if err != nil || a.Status != runnerapi.StatusNextRound || a.Round != 2 {
		t.Fatalf("heartbeat: %+v %v", a, err)
	}
	if _, err := e.b.Context(e.ctx, e.run.c, l.Lease, 1); codeOf(err) != runnerapi.CodeStaleRound {
		t.Errorf("the old round's context: %v", err)
	}
}

func TestUploadClasses(t *testing.T) {
	t.Run("incomplete, then the whole body", func(t *testing.T) {
		e := setup(t, editLift)
		id, l := e.lease()
		e.fetch(l)
		body := upBody(t, liftFiles, runnerapi.Result{})
		if _, err := e.upload1(l, body[:len(body)/2]); codeOf(err) != runnerapi.CodeIncomplete {
			t.Fatalf("cut off: %v", err)
		}
		if r := e.get(id); endSaved(r.Latest()) {
			t.Fatal("an incomplete upload saved the end")
		}
		if a, err := e.upload1(l, body); err != nil || a.Status != runnerapi.UploadAccepted {
			t.Fatalf("again: %+v %v", a, err)
		}
		if m, _ := filepath.Glob(filepath.Join(e.b.roundDir(id, 1), "upload-*")); len(m) != 0 {
			t.Errorf("left %v", m)
		}
	})
	t.Run("no space", func(t *testing.T) {
		e := setup(t, editLift)
		id, l := e.lease()
		e.fetch(l)
		before := e.get(id).Lease.Deadline
		e.b.FreeSpace = func(string) (int64, error) { return 0, nil }
		if _, err := e.upload1(l, upBody(t, liftFiles, runnerapi.Result{})); codeOf(err) != runnerapi.CodeNoSpace {
			t.Fatalf("no space: %v", err)
		}
		if r := e.get(id); r.State != store.Working || endSaved(r.Latest()) || r.Lease.Deadline.Before(before) {
			t.Fatalf("%s %+v", r.State, r.Lease)
		}
	})
	t.Run("bad upload ends the round", func(t *testing.T) {
		e := setup(t, editLift)
		id, l := e.lease()
		e.fetch(l)
		body := upBody(t, liftFiles, runnerapi.Result{})
		body = bytes.Replace(body, []byte(`"auth":"api-key"`), []byte(`"auth":"api-kez"`), 1)
		_, err := e.upload1(l, body)
		var re *runnerapi.Error
		if !errors.As(err, &re) || re.Code != runnerapi.CodeBadUpload || !re.RoundEnded {
			t.Fatalf("bad: %v", err)
		}
		e.steps()
		if r := e.want(id, store.Failed); !strings.Contains(r.FailedReason, "refused") || r.Latest().RunnerFailed == "" {
			t.Errorf("failed %q %+v", r.FailedReason, r.Latest())
		}
	})
	t.Run("the agent failed to run, no tree", func(t *testing.T) {
		e := setup(t, editLift)
		id, l := e.lease()
		e.fetch(l)
		_, err := e.upload1(l, upBody(t, nil, runnerapi.Result{Error: "claude exited with status 1", ExitCode: 1, CostUSD: 0.2}))
		var re *runnerapi.Error
		if !errors.As(err, &re) || re.Code != runnerapi.CodeBadUpload || !re.RoundEnded {
			t.Fatalf("upload: %v", err)
		}
		e.steps()
		r := e.want(id, store.Failed)
		if x := r.Latest(); !strings.Contains(r.FailedReason, "failed to run (runner says: claude exited") || x.ExitCode != 1 || x.CostUSD != 0.2 {
			t.Errorf("failed %q round %+v", r.FailedReason, x)
		}
	})
	t.Run("result auth isn't the token's", func(t *testing.T) {
		e := setup(t, editLift)
		_, l := e.lease()
		e.fetch(l)
		_, err := e.upload1(l, upBody(t, liftFiles, runnerapi.Result{Auth: runnerapi.AuthSubscription}))
		var re *runnerapi.Error
		if !errors.As(err, &re) || re.Code != runnerapi.CodeValidation || !re.RoundEnded {
			t.Fatalf("auth: %v", err)
		}
	})
	t.Run("a failed round after a gated one goes to review on it", func(t *testing.T) {
		e := setup(t, editLift)
		id := e.create("x", "lift")
		e.step()
		rv := e.want(id, store.Review)
		first := rv.Latest().Commit
		e.comment(id, "again")
		l, err := e.run.take(e.ctx)
		if err != nil || l == nil {
			t.Fatal(err)
		}
		e.fetch(l)
		_, err = e.upload1(l, upBody(t, liftFiles, runnerapi.Result{Error: "claude exited with status 1", CostUSD: 0.25}))
		var re *runnerapi.Error
		if !errors.As(err, &re) || !re.RoundEnded {
			t.Fatalf("upload: %v", err)
		}
		e.steps()
		r := e.want(id, store.Review)
		if !hasFlag(r, store.FlagRunnerFailed) || len(r.Rounds) != 1 || r.Latest().Commit != first || r.Latest().CostUSD != 0.35 {
			t.Fatalf("flags %+v rounds %+v", r.Flags, r.Rounds)
		}
	})
}

// The retry rule: with the end saved, the same token's same
// bytes answer accepted, other bytes already_uploaded, another token
// lease_lost; after the lease is gone too.
func TestUploadRetry(t *testing.T) {
	e := setup(t, editLift)
	id, l := e.lease()
	e.fetch(l)
	body := upBody(t, liftFiles, runnerapi.Result{})
	if _, err := e.upload1(l, body); err != nil {
		t.Fatal(err)
	}
	if a, err := e.upload1(l, body); err != nil || a.Status != runnerapi.UploadAccepted {
		t.Errorf("same bytes: %+v %v", a, err)
	}
	if _, err := e.upload1(l, upBody(t, map[string]string{"x": "y"}, runnerapi.Result{})); codeOf(err) != runnerapi.CodeAlreadyUploaded {
		t.Errorf("other bytes: %v", err)
	}
	stranger := e.run.c
	stranger.TokenID = "rt-other"
	if _, err := e.b.Upload(e.ctx, stranger, l.Lease, 1, runnerapi.UploadBody{R: bytes.NewReader(body)}); codeOf(err) != runnerapi.CodeLeaseLost {
		t.Errorf("another token: %v", err)
	}
	e.steps()
	e.want(id, store.Review)
	if a, err := e.upload1(l, body); err != nil || a.Status != runnerapi.UploadAccepted {
		t.Errorf("same bytes after review: %+v %v", a, err)
	}

	// a retry reads under a deadline, one stream at a time.
	m := &readMark{r: bytes.NewReader(body), in: make(chan struct{}), let: make(chan struct{})}
	var dl time.Time
	done := make(chan error, 1)
	go func() {
		_, err := e.b.Upload(e.ctx, e.run.c, l.Lease, 1, runnerapi.UploadBody{R: m, SetDeadline: func(t time.Time) error { dl = t; return nil }})
		done <- err
	}()
	<-m.in
	if _, err := e.upload1(l, body); codeOf(err) != runnerapi.CodeUploadInProgress {
		t.Errorf("a second retry while one streams: %v", err)
	}
	close(m.let)
	if err := <-done; err != nil || dl.IsZero() {
		t.Errorf("retry: %v, deadline %v", err, dl)
	}

	// A round whose upload was refused kept no body: a retry is answered
	// without a byte read.
	e = setup(t, editLift)
	_, l = e.lease()
	e.fetch(l)
	e.upload1(l, upBody(t, map[string]string{"units/lift/big.bin": strings.Repeat("x", 9<<20)}, runnerapi.Result{}))
	m = &readMark{r: bytes.NewReader(body)}
	if _, err := e.b.Upload(e.ctx, e.run.c, l.Lease, 1, runnerapi.UploadBody{R: m}); codeOf(err) != runnerapi.CodeAlreadyUploaded || m.wasRead() {
		t.Errorf("retry of a refused upload: %v, read %v", err, m.wasRead())
	}
}

// Review nit (c): the round records Result.Cost(), clamped, never the raw
// figure.
func TestUploadRecordsCost(t *testing.T) {
	e := setup(t, editLift)
	id, l := e.lease()
	e.fetch(l)
	if _, err := e.upload1(l, upBody(t, liftFiles, runnerapi.Result{CostUSD: 5000})); err != nil {
		t.Fatal(err)
	}
	r := e.get(id)
	if c := r.Latest().CostUSD; c != runnerapi.CostUSDMax {
		t.Errorf("cost %v", c)
	}
	// The same cap when the round ends without a tree.
	e = setup(t, editLift)
	id, l = e.lease()
	e.fetch(l)
	e.upload1(l, upBody(t, nil, runnerapi.Result{CostUSD: 5000, Error: "claude exited with status 1"}))
	r = e.get(id)
	if c := r.Rounds[0].CostUSD; c != runnerapi.CostUSDMax {
		t.Errorf("an error result's cost %v", c)
	}
}

// fakeTokens is a token registry with revocations.
type fakeTokens struct {
	revoked map[string]bool
	broken  bool
	callers []runnerapi.Caller
}

func (f *fakeTokens) Check() error {
	if f.broken {
		return errors.New("runners.json is unreadable")
	}
	return nil
}
func (f *fakeTokens) Live(id string) bool { return !f.revoked[id] }
func (f *fakeTokens) Callers() []runnerapi.Caller {
	var out []runnerapi.Caller
	for _, c := range f.callers {
		if !f.broken && !f.revoked[c.TokenID] {
			out = append(out, c)
		}
	}
	return out
}

func TestSweep(t *testing.T) {
	e := setup(t, editLift)
	ck := e.clock()
	id, l := e.lease()
	e.fetch(l)
	ck.add(runnerapi.LeaseTTL - time.Second)
	e.b.Heartbeat(e.ctx, e.run.c, l.Lease, runnerapi.HeartbeatBody{Round: 1})
	ck.add(runnerapi.LeaseTTL - time.Second)
	e.b.Step(e.ctx)
	e.want(id, store.Working) // the heartbeat kept it
	ck.add(2 * time.Second)
	e.b.Step(e.ctx)
	if r := e.want(id, store.Queued); r.Latest().Cut != store.CutLeaseLost {
		t.Errorf("round %+v", r.Latest())
	}

	// A revoked token's lease ends at the next sweep; not while the
	// registry can't be read.
	e = setup(t, editLift)
	tok := &fakeTokens{revoked: map[string]bool{}, broken: true}
	e.b.Tokens = tok
	id, l = e.lease()
	e.fetch(l)
	tok.revoked[e.run.c.TokenID] = true
	e.b.Step(e.ctx)
	e.want(id, store.Working)
	tok.broken = false
	e.b.Step(e.ctx)
	if r := e.want(id, store.Queued); r.Latest().Cut != store.CutRevoked {
		t.Errorf("round %+v", r.Latest())
	}

	// The deadline, heartbeats or not.
	e = setup(t, editLift)
	ck = e.clock()
	id, l = e.lease()
	e.fetch(l)
	for d := time.Duration(0); d <= e.b.Timeout+runnerapi.DeadlineSlack; d += 30 * time.Second {
		ck.add(30 * time.Second)
		e.b.Heartbeat(e.ctx, e.run.c, l.Lease, runnerapi.HeartbeatBody{Round: 1})
	}
	e.b.Step(e.ctx)
	if r := e.want(id, store.Queued); r.LastCut == nil || r.LastCut.Cut != store.CutLeaseLost {
		t.Errorf("last cut %+v", r.LastCut)
	}
}

// Recover's first pass: a lease whose context.tar never got written is
// dropped as Cuttle's own failure; others get a fresh TTL and their
// deadline moves on by the downtime.
func TestRecoverLeases(t *testing.T) {
	e := setup(t, editLift)
	id, l := e.lease()
	os.Remove(filepath.Join(e.b.roundDir(id, 1), "context.tar"))
	os.MkdirAll(filepath.Join(e.b.roundDir(id, 1), "upload-abc"), 0o700)
	b2 := &Builder{Store: e.st, WS: e.ws, Gate: e.gate, Twins: e.twins, Applier: e.ap, State: e.b.State, NautVersion: testNaut, Logf: e.b.Logf}
	if err := b2.recoverLeases(); err != nil {
		t.Fatal(err)
	}
	if r := e.want(id, store.Queued); len(r.Rounds) != 0 || r.Interrupted != 0 || r.UncountedCuts != 0 || r.LastCut != nil || r.Lease != nil {
		t.Errorf("dropped: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(e.b.roundDir(id, 1), "upload-abc")); err == nil {
		t.Error("a crash's upload dir was left")
	}

	e = setup(t, editLift)
	id, l = e.lease()
	before := e.get(id).Lease
	ck := &clock{at: time.Now().Add(10 * time.Minute)}
	b2 = &Builder{Store: e.st, WS: e.ws, Gate: e.gate, Twins: e.twins, Applier: e.ap, State: e.b.State, NautVersion: testNaut, Logf: e.b.Logf, Now: ck.now}
	if err := b2.recoverLeases(); err != nil {
		t.Fatal(err)
	}
	r := e.want(id, store.Working)
	if !r.Lease.ExpiresAt.After(ck.now()) || r.Lease.Deadline.Sub(before.Deadline) < 9*time.Minute {
		t.Errorf("lease %+v, was %+v", r.Lease, before)
	}
	if _, err := b2.Heartbeat(e.ctx, e.run.c, l.Lease, runnerapi.HeartbeatBody{Round: 1}); err != nil {
		t.Errorf("heartbeat after recover: %v", err)
	}
}

// While a runner holds the slot, approvals wait, as they waited for the
// in-process agent.
func TestApprovalWaitsForTheSlot(t *testing.T) {
	e := setup(t, editLift)
	a := e.create("a", "lift")
	e.step()
	e.want(a, store.Review)
	_, l := e.lease()
	e.approve(a)
	e.b.Step(e.ctx)
	e.want(a, store.Approved)
	e.fetch(l)
	e.upload1(l, upBody(t, liftFiles, runnerapi.Result{}))
	e.steps()
	e.want(a, store.Applied)
}

// TimedOut is Cuttle's own word when its clock says so: the context was
// fetched more than the timeout plus a minute ago.
func TestTimedOutByCuttle(t *testing.T) {
	e := setup(t, editLift)
	e.b.Times.TTL = time.Hour
	ck := e.clock()
	id, l := e.lease()
	e.fetch(l)
	ck.add(e.b.Timeout + runnerapi.TimedOutSlack + time.Second)
	if _, err := e.upload1(l, upBody(t, liftFiles, runnerapi.Result{})); err != nil {
		t.Fatal(err)
	}
	got := e.get(id)
	if x := got.Latest(); !x.TimedOut || x.TimedOutBy != "cuttle" {
		t.Errorf("round %+v", x)
	}
	e.steps()
	r := e.want(id, store.Review)
	for _, f := range r.Flags {
		if f.Kind == store.FlagTimedOut && f.Source != "" {
			t.Errorf("flag %+v", f)
		}
	}
}

// The card's request never carries the lease id, the token id or the
// process.
func TestDetailScrubsTheLease(t *testing.T) {
	e, s := svcSetup(t, editLift)
	id, l := e.lease()
	d, err := s.Get(e.ctx, front, id)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(d)
	for _, secret := range []string{l.Lease, e.run.c.TokenID, e.run.process} {
		if bytes.Contains(b, []byte(secret)) {
			t.Errorf("the detail shows %q", secret)
		}
	}
	if d.Lease == nil || d.Lease.Runner != "dev-box" || d.Lease.Round != 1 {
		t.Errorf("lease view %+v", d.Lease)
	}
}

// rebaseQueued makes a request whose approval hit a rebase conflict: it is
// queued for a rebase round, and main has moved on.
func rebaseQueued(t *testing.T) (*env, string, store.Request) {
	e := setup(t, `if echo "$BRIEF" | grep -q "CONFLICT"; then echo "PROGRAM main (* both *) END_PROGRAM" > units/lift/programs/main.st; else `+strings.ReplaceAll(editLift, "\n", "; ")+` fi
`)
	id := e.create("x", "lift")
	e.step()
	e.want(id, store.Review)
	e.ws.commitOnMain(map[string]string{"units/lift/programs/main.st": "PROGRAM main (* other *) END_PROGRAM\n"})
	e.approve(id)
	e.steps()
	r := e.want(id, store.Queued)
	if r.NextRound != store.RoundRebase || r.Conflict == "" || r.ConflictBase != r.Base {
		t.Fatalf("next %q conflict %q base %q/%q", r.NextRound, r.Conflict, r.ConflictBase, r.Base)
	}
	return e, id, r
}

// briefOf reads the brief of request id's latest round.
func (e *env) briefOf(id string) string {
	r := e.get(id)
	b, err := os.ReadFile(filepath.Join(e.b.roundDir(id, r.Latest().N), "brief.md"))
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

// A rebase round moves the base at the take. Dropped uncounted, the base
// comes back; cut and counted, it stays, and either way the next brief's
// earlier diff is against the base the conflicting commit was built on,
// never main's change inverted. What comes before the rules is the request's own;
// the rules are the same in every brief.
func TestRebaseRoundCut(t *testing.T) {
	t.Run("dropped", func(t *testing.T) {
		e, id, before := rebaseQueued(t)
		l, _ := e.run.take(e.ctx)
		if r := e.get(id); r.Base == before.Base {
			t.Fatal("the rebase round didn't move the base")
		}
		e.b.endLease(id, l.Lease, runnerapi.ReasonLapsed, nil)
		r := e.want(id, store.Queued)
		if r.Base != before.Base || r.NextRound != store.RoundRebase || r.Conflict == "" || len(r.Rounds) != len(before.Rounds) {
			t.Fatalf("base %q next %q conflict %q rounds %d", r.Base, r.NextRound, r.Conflict, len(r.Rounds))
		}
		e.run.take(e.ctx)
		if b, _, ok := strings.Cut(e.briefOf(id), "\n## Rules\n"); !ok || strings.Contains(b, "(* other *)") || !strings.Contains(b, "CONFLICT") {
			t.Errorf("brief:\n%s", b)
		}
	})
	t.Run("counted", func(t *testing.T) {
		e, id, _ := rebaseQueued(t)
		l, _ := e.run.take(e.ctx)
		e.fetch(l)
		e.b.endLease(id, l.Lease, runnerapi.ReasonLapsed, nil)
		r := e.want(id, store.Queued)
		if r.NextRound != store.RoundRestart || r.Conflict == "" {
			t.Fatalf("next %q conflict %q", r.NextRound, r.Conflict)
		}
		e.run.take(e.ctx)
		if b, _, ok := strings.Cut(e.briefOf(id), "\n## Rules\n"); !ok || strings.Contains(b, "(* other *)") || !strings.Contains(b, "CONFLICT") {
			t.Errorf("brief:\n%s", b)
		}
		e.steps()
		e.step()
		r = e.want(id, store.Review)
		head, _ := e.ws.Head(e.ctx)
		if r.Base != head || !strings.Contains(e.ws.file(r.Latest().Commit, "units/lift/programs/main.st"), "both") {
			t.Errorf("base %q head %q", r.Base, head)
		}
	})
	t.Run("runner failed", func(t *testing.T) {
		e, id, before := rebaseQueued(t)
		l, _ := e.run.take(e.ctx)
		e.fetch(l)
		e.upload1(l, upBody(t, liftFiles, runnerapi.Result{Error: "claude exited with status 1"}))
		e.steps()
		r := e.want(id, store.Review)
		if !hasFlag(r, store.FlagRunnerFailed) || r.Base != before.Base || r.Latest().Commit != before.Latest().Commit || r.Conflict != "" || r.ConflictBase != "" {
			t.Errorf("flags %+v base %q (was %q)", r.Flags, r.Base, before.Base)
		}
	})
}

// blockWS holds Export until let is closed, so a take can be caught while
// the loop is starting its round.
type blockWS struct {
	*memWS
	entered chan struct{}
	let     chan struct{}
}

func (w *blockWS) Export(ctx context.Context, commit, dst string) error {
	close(w.entered)
	<-w.let
	return w.memWS.Export(ctx, commit, dst)
}

// Take's rollback: a poll that ends while the loop is starting its round
// leaves the request as if never taken; an answer within the slack is
// still given.
func TestTakeRollback(t *testing.T) {
	for _, c := range []string{"poll ends", "client gone", "answer in the slack"} {
		t.Run(c, func(t *testing.T) {
			e := setup(t, editLift)
			e.b.Times.Answer = 300 * time.Millisecond
			inSlack := make(chan struct{})
			if c == "answer in the slack" {
				// The answer is let go by an event (the take is in its
				// slack), not a sleep; the slack is wide so a slow -race
				// run does not outlast it.
				e.b.Times.Answer = 5 * time.Second
				e.b.inSlack = func() { close(inSlack) }
			}
			ws := &blockWS{memWS: e.ws, entered: make(chan struct{}), let: make(chan struct{})}
			e.b.WS = ws
			id := e.create("x", "lift")
			ctx, cancel := context.WithCancel(e.ctx)
			defer cancel()
			wait := 1
			type res struct {
				l   *runnerapi.Lease
				err error
			}
			took := make(chan res, 1)
			go func() {
				l, err := e.b.Take(ctx, e.run.c, runnerapi.TakeBody{WaitS: &wait, Process: e.run.process, Runner: e.run.info()})
				took <- res{l, err}
			}()
			for {
				e.b.l.mu.Lock()
				n := len(e.b.l.waiters)
				e.b.l.mu.Unlock()
				if n > 0 {
					break
				}
				time.Sleep(time.Millisecond)
			}
			stepped := make(chan error, 1)
			go func() { _, err := e.b.Step(e.ctx); stepped <- err }()
			<-ws.entered
			var got res
			switch c {
			case "poll ends":
				got = <-took // after the poll and the slack
				close(ws.let)
			case "client gone":
				cancel()
				got = <-took
				close(ws.let)
			case "answer in the slack":
				select {
				case <-inSlack:
				case got = <-took:
					t.Fatalf("take answered before the slack: %+v %v", got.l, got.err)
				}
				close(ws.let)
				got = <-took
			}
			if err := <-stepped; err != nil {
				t.Fatalf("step: %v", err)
			}
			r := e.get(id)
			if c == "answer in the slack" {
				if got.l == nil || got.err != nil || r.State != store.Working || r.Lease == nil || r.Lease.ID != got.l.Lease {
					t.Fatalf("take %+v %v, %s", got.l, got.err, r.State)
				}
				return
			}
			if got.l != nil || got.err != nil {
				t.Fatalf("take %+v %v", got.l, got.err)
			}
			if r.State != store.Queued || len(r.Rounds) != 0 || r.Lease != nil || r.Interrupted != 0 || r.UncountedCuts != 0 || r.LastCut != nil || r.Base != "" {
				t.Fatalf("not rolled back: %s rounds %d lease %+v cuts %d/%d base %q", r.State, len(r.Rounds), r.Lease, r.Interrupted, r.UncountedCuts, r.Base)
			}
		})
	}
}

// Runner text reaches the panel with keys redacted: events and the
// result's notes.
func TestRunnerTextRedacted(t *testing.T) {
	e, s := svcSetup(t, editLift)
	id, l := e.lease()
	e.fetch(l)
	key := "sk-ant-api03-" + strings.Repeat("x", 40)
	if err := e.b.Events(e.ctx, e.run.c, l.Lease, 1, []runnerapi.Event{{At: time.Now(), Kind: runnerapi.EventText, Text: "using " + key}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.upload1(l, upBody(t, liftFiles, runnerapi.Result{Notes: []string{"stderr: api_key=" + strings.Repeat("y", 20)}})); err != nil {
		t.Fatal(err)
	}
	ev, err := s.Events(e.ctx, front, id)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(ev)
	if bytes.Contains(b, []byte(key)) || bytes.Contains(b, []byte(strings.Repeat("y", 20))) || !bytes.Contains(b, []byte("[redacted]")) {
		t.Errorf("events: %s", b)
	}
}

// readMark is an upload body that notes whether it was read, and can hold
// the reader until let is closed.
type readMark struct {
	mu   sync.Mutex
	read bool
	r    io.Reader
	in   chan struct{} // closed at the first read, if set
	let  chan struct{} // the first read waits for it, if set
}

func (m *readMark) Read(p []byte) (int, error) {
	m.mu.Lock()
	first := !m.read
	m.read = true
	m.mu.Unlock()
	if first && m.in != nil {
		close(m.in)
	}
	if first && m.let != nil {
		<-m.let
	}
	return m.r.Read(p)
}

func (m *readMark) wasRead() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.read }

// The upload resources: refused before a byte is read when there is no
// lease; one upload per lease; the read deadline is the lease's.
func TestUploadResources(t *testing.T) {
	e := setup(t, editLift)
	_, l := e.lease()
	e.fetch(l)
	body := upBody(t, liftFiles, runnerapi.Result{})

	m := &readMark{r: bytes.NewReader(body)}
	_, err := e.b.Upload(e.ctx, e.run.c, "l-"+strings.Repeat("b", 26), 1, runnerapi.UploadBody{R: m})
	if codeOf(err) != runnerapi.CodeLeaseLost || m.wasRead() {
		t.Errorf("no lease: %v, read %v", err, m.wasRead())
	}
	stranger := e.run.c
	stranger.TokenID = "rt-other"
	m = &readMark{r: bytes.NewReader(body)}
	if _, err := e.b.Upload(e.ctx, stranger, l.Lease, 1, runnerapi.UploadBody{R: m}); codeOf(err) != runnerapi.CodeLeaseLost || m.wasRead() {
		t.Errorf("another token: %v, read %v", err, m.wasRead())
	}

	first := &readMark{r: bytes.NewReader(body), in: make(chan struct{}), let: make(chan struct{})}
	var deadline time.Time
	done := make(chan error, 1)
	go func() {
		_, err := e.b.Upload(e.ctx, e.run.c, l.Lease, 1, runnerapi.UploadBody{R: first,
			SetDeadline: func(t time.Time) error { deadline = t; return nil }})
		done <- err
	}()
	<-first.in
	if _, err := e.upload1(l, body); codeOf(err) != runnerapi.CodeUploadInProgress {
		t.Errorf("a second upload while the first streams: %v", err)
	}
	close(first.let)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if want := e.get(l.Request).Lease; deadline.IsZero() || (want.Deadline.IsZero() && deadline.Before(want.TakenAt)) {
		t.Errorf("read deadline %v", deadline)
	}
}

// The leases: a late upload from the same runner after its lease lapsed
// and it took another; an upload or events for an older round; events
// after the upload; a token revoked between the checks and the
// compare-and-set.
func TestLeaseEdges(t *testing.T) {
	t.Run("late upload under an old lease", func(t *testing.T) {
		e := setup(t, editLift)
		id, l1 := e.lease()
		e.fetch(l1)
		e.b.endLease(id, l1.Lease, runnerapi.ReasonLapsed, nil)
		l2, err := e.run.take(e.ctx)
		if err != nil || l2 == nil {
			t.Fatal(err)
		}
		if _, err := e.upload1(l1, upBody(t, liftFiles, runnerapi.Result{})); reasonOf(err) != runnerapi.ReasonLapsed {
			t.Errorf("late upload: %v", err)
		}
		if r := e.get(id); endSaved(r.Latest()) || r.Lease.ID != l2.Lease {
			t.Errorf("the late upload landed: %+v", r.Latest())
		}
	})
	t.Run("older round, events after upload", func(t *testing.T) {
		e := setup(t, editLift)
		_, l := e.lease()
		e.fetch(l)
		ev := []runnerapi.Event{{At: time.Now(), Kind: runnerapi.EventText, Text: "x"}}
		if err := e.b.Events(e.ctx, e.run.c, l.Lease, 2, ev); codeOf(err) != runnerapi.CodeStaleRound {
			t.Errorf("events for another round: %v", err)
		}
		if _, err := e.b.Upload(e.ctx, e.run.c, l.Lease, 2, runnerapi.UploadBody{R: bytes.NewReader(nil)}); codeOf(err) != runnerapi.CodeStaleRound {
			t.Errorf("upload for another round: %v", err)
		}
		e.upload1(l, upBody(t, liftFiles, runnerapi.Result{}))
		if err := e.b.Events(e.ctx, e.run.c, l.Lease, 1, ev); codeOf(err) != runnerapi.CodeStaleRound {
			t.Errorf("events after the upload: %v", err)
		}
	})
	t.Run("revoked inside the compare-and-set", func(t *testing.T) {
		e := setup(t, editLift)
		tok := &fakeTokens{revoked: map[string]bool{}}
		e.b.Tokens = tok
		id, l := e.lease()
		e.fetch(l)
		body := upBody(t, liftFiles, runnerapi.Result{})
		m := &readMark{r: bytes.NewReader(body), in: make(chan struct{}), let: make(chan struct{})}
		done := make(chan error, 1)
		go func() { _, err := e.b.Upload(e.ctx, e.run.c, l.Lease, 1, runnerapi.UploadBody{R: m}); done <- err }()
		<-m.in
		tok.revoked[e.run.c.TokenID] = true // after the first checks, before the save
		close(m.let)
		if err := <-done; reasonOf(err) != runnerapi.ReasonRevoked {
			t.Errorf("upload: %v", err)
		}
		if r := e.get(id); endSaved(r.Latest()) {
			t.Error("a revoked token's upload was saved")
		}
		if m, _ := filepath.Glob(filepath.Join(e.b.roundDir(id, 1), "upload-*")); len(m) != 0 {
			t.Errorf("left %v", m)
		}
	})
}

// The cuts: a version mismatch leases nothing and cuts nothing; five
// takes never fetched fail the request with no round record; a queued
// request with no runner blocks neither an approval nor a revert.
func TestCutEdges(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	zero := 0
	body := runnerapi.TakeBody{WaitS: &zero, Process: e.run.process, Runner: e.run.info()}
	body.Runner.NautVersion = "0.0.1"
	e.b.Take(e.ctx, e.run.c, body)
	if r := e.get(id); r.State != store.Queued || len(r.Rounds) != 0 || r.UncountedCuts != 0 || r.Interrupted != 0 {
		t.Errorf("after a version mismatch: %+v", r)
	}
	for i := 0; i < runnerapi.UncountedCutsMax; i++ {
		l, err := e.run.take(e.ctx)
		if err != nil || l == nil {
			t.Fatalf("take %d: %v", i, err)
		}
		e.b.endLease(id, l.Lease, runnerapi.ReasonLapsed, nil)
	}
	if r := e.want(id, store.Failed); len(r.Rounds) != 0 || r.UncountedCuts != runnerapi.UncountedCutsMax {
		t.Errorf("rounds %d uncounted %d", len(r.Rounds), r.UncountedCuts)
	}
	if _, err := os.Stat(filepath.Join(e.b.State, "agent", id)); err == nil {
		t.Error("a failed request's round dir was kept")
	}

	e = setup(t, editLift)
	a := e.create("a", "lift")
	e.step()
	e.want(a, store.Review)
	e.create("b, with no runner", "lift")
	e.approve(a)
	e.steps() // no runner waits: b stays queued and a is applied
	e.want(a, store.Applied)
	rv, _ := e.st.CreateNew(store.Request{Title: "Revert", Text: "Revert", By: "admin", State: store.Queued, RevertOf: store.Reverts(a)})
	e.steps()
	e.want(rv.ID, store.Review)
}

// a rebase round that commits nothing (it asks questions),
// then a round that ends in an error. The request goes to review on the
// commit built before the rebase, so its base must be the one that commit
// was built on: with main's head as base the diff inverts main's change,
// and approving it would revert main.
func TestRebaseQuestionsThenRunnerFailed(t *testing.T) {
	e := setup(t, `if echo "$BRIEF" | grep -q "CONFLICT"; then printf -- '- Which one?\n' > QUESTIONS.md; else `+strings.ReplaceAll(editLift, "\n", "; ")+` fi
`)
	id := e.create("x", "lift")
	e.step()
	e.want(id, store.Review)
	e.ws.commitOnMain(map[string]string{"units/lift/programs/main.st": "PROGRAM main (* other *) END_PROGRAM\n"})
	e.approve(id)
	e.steps()
	before := e.want(id, store.Queued)
	e.step()
	if r := e.want(id, store.Questions); r.ConflictBase != before.Base || r.Conflict == "" {
		t.Fatalf("a round without a commit cleared the conflict: base %q conflict %q", r.ConflictBase, r.Conflict)
	}
	if _, err := e.st.Transition(id, store.Queued, store.From(store.Questions, func(r *store.Request) error {
		r.Answers = append(r.Answers, store.Answer{Round: 2, Q: "Which one?", A: "both"})
		r.NextRound = store.RoundAnswers
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	l, err := e.run.take(e.ctx)
	if err != nil || l == nil {
		t.Fatal(err)
	}
	e.fetch(l)
	e.upload1(l, upBody(t, nil, runnerapi.Result{Error: "claude exited with status 1"}))
	e.steps()
	r := e.want(id, store.Review)
	if r.Base != before.Base || r.Latest().Commit != before.Latest().Commit || r.Conflict != "" || r.ConflictBase != "" {
		t.Fatalf("review: base %q (want %q), commit %q (want %q), conflict %q/%q",
			r.Base, before.Base, r.Latest().Commit, before.Latest().Commit, r.Conflict, r.ConflictBase)
	}
	// Approving it finds the conflict again; main keeps its change.
	e.approve(id)
	e.steps()
	head, _ := e.ws.Head(e.ctx)
	if got := e.ws.file(head, "units/lift/programs/main.st"); !strings.Contains(got, "other") {
		t.Errorf("main lost its change: %q", got)
	}
}

// an upload whose every file is refused writes no tree. It
// is refused as bad_upload (the round ends without a tree; with no earlier
// commit the request fails), never accepted and requeued for ever.
func TestAllRefusedTree(t *testing.T) {
	e := setup(t, editLift)
	id, l := e.lease()
	e.fetch(l)
	big := strings.Repeat("x", 9<<20)
	if _, err := e.upload1(l, upBody(t, map[string]string{"units/lift/big.bin": big}, runnerapi.Result{})); codeOf(err) != runnerapi.CodeBadUpload {
		t.Fatalf("upload: %v", err)
	}
	e.steps()
	if r := e.want(id, store.Failed); len(r.Rounds) != 1 || !strings.Contains(r.FailedReason, "refused") {
		t.Errorf("rounds %d, reason %q", len(r.Rounds), r.FailedReason)
	}
}

// A saved end with no tree (a damaged round dir) requeues, at most
// MaxInterruptions times.
func TestNoTreeRequeueIsBounded(t *testing.T) {
	e := setup(t, editLift)
	id := e.create("x", "lift")
	for i := 0; i < 10; i++ {
		l, err := e.run.take(e.ctx)
		if err != nil || l == nil {
			break
		}
		e.fetch(l)
		e.upload1(l, upBody(t, liftFiles, runnerapi.Result{}))
		os.RemoveAll(filepath.Join(e.b.roundDir(id, l.Round), "tree"))
		e.steps()
		if e.get(id).State != store.Queued {
			break
		}
	}
	if r := e.want(id, store.Failed); len(r.Rounds) != MaxInterruptions || !strings.Contains(r.FailedReason, "no tree") {
		t.Errorf("rounds %d, reason %q", len(r.Rounds), r.FailedReason)
	}
}

// The guards (from the old daily_test): nothing is gated,
// or sent to review, without a commit.
func TestGateRefusesARoundWithNoCommit(t *testing.T) {
	e := orderSetup(t)
	id := e.checked(lift("x"))
	if _, err := e.st.Update(id, func(x *store.Request) error { x.Latest().Commit = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := e.b.gate(e.ctx, id); err == nil || !strings.Contains(err.Error(), "no commit") {
		t.Errorf("gate ran on an empty commit: %v", err)
	}
}

func TestToReviewOnNeedsATree(t *testing.T) {
	e := setup(t, editLift)
	id, l := e.lease()
	e.fetch(l)
	err := e.b.toReviewOn(e.ctx, id, store.Flag{Kind: store.FlagRunnerFailed, Severity: store.Red, Detail: "x"})
	if err == nil || !strings.Contains(err.Error(), "no gated tree") {
		t.Fatalf("sent a request with no tree to review: %v", err)
	}
	if r := e.get(id); r.State != store.Working || hasFlag(r, store.FlagRunnerFailed) {
		t.Errorf("state %s, flags %+v", r.State, r.Flags)
	}
}

// only the token that held a lease learns it ended; another
// token, even one that knows the id, gets 410 lease_lost, and its budget
// isn't recorded.
func TestEndedOnlyToItsHolder(t *testing.T) {
	e := setup(t, editLift)
	id, l := e.lease()
	e.fetch(l)
	e.upload1(l, upBody(t, liftFiles, runnerapi.Result{}))
	e.steps()
	e.want(id, store.Review)
	other := e.run.c
	other.TokenID, other.Name = "rt-other", "other"
	if _, err := e.b.Heartbeat(e.ctx, other, l.Lease, runnerapi.HeartbeatBody{Round: 1}); codeOf(err) != runnerapi.CodeLeaseLost {
		t.Errorf("another token: %v", err)
	}
	for _, s := range e.b.Runners() {
		if s.Name == "other" {
			t.Errorf("another token's heartbeat was recorded: %+v", s)
		}
	}
	if a, err := e.b.Heartbeat(e.ctx, e.run.c, l.Lease, runnerapi.HeartbeatBody{Round: 1}); err != nil || a.Status != runnerapi.StatusEnded {
		t.Errorf("its own token: %+v %v", a, err)
	}
}

// a runner's budget error reaches /instance cleaned.
func TestBudgetErrorCleaned(t *testing.T) {
	e := setup(t, editLift)
	zero := 0
	body := runnerapi.TakeBody{WaitS: &zero, Process: e.run.process, Runner: e.run.info()}
	body.Runner.Budget = &runnerapi.Budget{Day: "2026-12-13", CapUSD: 50, Error: "ledger\x1b[31m broken\nsecond line‮"}
	e.b.Take(e.ctx, e.run.c, body)
	rs := e.b.Runners()
	if len(rs) != 1 || rs[0].Budget == nil || !strings.Contains(rs[0].Budget.Error, "broken") {
		t.Fatalf("runners %+v", rs)
	}
	for _, s := range rs {
		if s.Budget == nil || strings.ContainsAny(s.Budget.Error, "\x1b\n‮") {
			t.Errorf("budget error %+v", s.Budget)
		}
	}
}

// A late second release from an old lease must not release the lease that
// took the requeued round: it is a no-op for the old lease id (p1-flake-sub-refuses).
func TestLateReleaseDoesNotReleaseTheNewHolder(t *testing.T) {
	e := setup(t, editLift)
	id, old := e.lease()
	if err := e.b.Release(e.ctx, e.run.c, old.Lease, runnerapi.ReleaseBody{Round: 1, Reason: "first"}); err != nil {
		t.Fatal(err)
	}
	nl, err := e.run.take(e.ctx)
	if err != nil || nl == nil {
		t.Fatalf("retake: %v %v", nl, err)
	}
	if nl.Lease == old.Lease {
		t.Fatalf("the requeued round has the old lease id")
	}
	// The same token, then another's: both late, both for the old lease id.
	other := e.run.c
	other.TokenID = "rt-other"
	for _, c := range []runnerapi.Caller{e.run.c, other} {
		if err := e.b.Release(e.ctx, c, old.Lease, runnerapi.ReleaseBody{Round: 1, Reason: "the runner is shutting down"}); err != nil && codeOf(err) != runnerapi.CodeLeaseLost {
			t.Errorf("late release: %v", err)
		}
	}
	r := e.get(id)
	if r.Lease == nil || r.Lease.ID != nl.Lease {
		t.Fatalf("the new holder lost its lease: %+v", r.Lease)
	}
	if _, err := e.b.Heartbeat(e.ctx, e.run.c, nl.Lease, runnerapi.HeartbeatBody{Round: nl.Round}); err != nil {
		t.Errorf("the new holder's heartbeat: %v", err)
	}
}
