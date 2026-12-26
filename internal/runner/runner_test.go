package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter"
	"github.com/joyautomation/cuttle/internal/adapter/fake"
	"github.com/joyautomation/cuttle/internal/budget"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/treetar"
)

const testToken = "cuttle_rt_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// funcAdapter is an agent written in Go, for tests.
type funcAdapter struct {
	run func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error)
}

func (f *funcAdapter) Name() string { return "fake" }
func (f *funcAdapter) Run(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
	return f.run(ctx, job, ev)
}

// writes is an agent that writes files and reports a cost.
func writes(files map[string]string) *funcAdapter {
	return &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		for p, d := range files {
			os.MkdirAll(filepath.Dir(filepath.Join(job.Dir, p)), 0o755)
			if err := os.WriteFile(filepath.Join(job.Dir, p), []byte(d), 0o644); err != nil {
				return adapter.Result{}, err
			}
		}
		ev <- adapter.Event{At: time.Now(), Kind: adapter.EventText, Text: "did it with " + testToken}
		ev <- adapter.Event{At: time.Now(), Kind: adapter.EventCost, Text: "120000"}
		return adapter.Result{CostUSD: 0.12, Turns: 2, Final: "## Summary\ndone"}, nil
	}}
}

type upload struct {
	n    int
	body []byte
	gz   bool
}

// fakeServer plays Cuttle's runner routes. Each hook may be nil.
type fakeServer struct {
	t  *testing.T
	mu sync.Mutex

	take      func(i int, b runnerapi.TakeBody) (int, any)
	heartbeat func(b runnerapi.HeartbeatBody) (int, any)
	context   func(n int) (int, []byte)
	upload    func(i int, u upload) (int, any)

	takes      []runnerapi.TakeBody
	heartbeats []runnerapi.HeartbeatBody
	events     []runnerapi.Event
	uploads    []upload
	releases   []runnerapi.ReleaseBody
	onRelease  func() // called as a release is taken, under the lock
	fetched    []int
	bad        []string // calls that broke the runner's rules

	// frozen is set (under mu) once the runner has stopped: a request still in
	// flight from before then is refused without being recorded, so the
	// recorded slices stop changing and a test may read them without mu.
	frozen bool
}

// freeze stops recording: call it once the runner has stopped.
func (s *fakeServer) freeze() {
	s.mu.Lock()
	s.frozen = true
	s.mu.Unlock()
}

func (s *fakeServer) fail(format string, args ...any) {
	s.bad = append(s.bad, fmt.Sprintf(format, args...))
}

func writeJSON(w http.ResponseWriter, st int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(st)
	if v != nil {
		json.NewEncoder(w).Encode(v)
	}
}

func apiErr(code string, extra func(*runnerapi.Error)) (int, any) {
	e := runnerapi.Error{Code: code, Message: code}
	if extra != nil {
		extra(&e)
	}
	return runnerapi.StatusOf(code), runnerapi.ErrorBody{Error: e}
}

func (s *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.frozen {
		http.Error(w, "the test has stopped the runner", http.StatusServiceUnavailable)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		s.fail("%s: authorization %q", r.URL.Path, r.Header.Get("Authorization"))
	}
	if r.Header.Get("Origin") != "" {
		s.fail("%s: an Origin header", r.URL.Path)
	}
	for k := range r.Header {
		if strings.HasPrefix(k, "Sec-Fetch") {
			s.fail("%s: %s", r.URL.Path, k)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc(runnerapi.PatternTake, func(w http.ResponseWriter, r *http.Request) {
		var b runnerapi.TakeBody
		if err := runnerapi.DecodeStrict(r.Body, runnerapi.BodyMax, &b); err != nil {
			s.fail("take: %v", err)
		}
		if err := b.Validate(); err != nil {
			s.fail("take: %v", err)
		}
		s.takes = append(s.takes, b)
		st, v := http.StatusNoContent, any(nil)
		if s.take != nil {
			st, v = s.take(len(s.takes)-1, b)
		}
		if st == http.StatusNoContent {
			// A short long poll, so tests stay quick.
			s.mu.Unlock()
			time.Sleep(20 * time.Millisecond)
			s.mu.Lock()
		}
		writeJSON(w, st, v)
	})
	mux.HandleFunc(runnerapi.PatternHeartbeat, func(w http.ResponseWriter, r *http.Request) {
		var b runnerapi.HeartbeatBody
		if err := runnerapi.DecodeStrict(r.Body, runnerapi.BodyMax, &b); err != nil {
			s.fail("heartbeat: %v", err)
		}
		s.heartbeats = append(s.heartbeats, b)
		st, v := http.StatusOK, any(runnerapi.HeartbeatAnswer{Round: b.Round, Status: runnerapi.StatusWorking, Deadline: time.Now().Add(time.Hour)})
		if s.heartbeat != nil {
			st, v = s.heartbeat(b)
		}
		writeJSON(w, st, v)
	})
	mux.HandleFunc(runnerapi.PatternRelease, func(w http.ResponseWriter, r *http.Request) {
		var b runnerapi.ReleaseBody
		if err := runnerapi.DecodeStrict(r.Body, runnerapi.BodyMax, &b); err != nil {
			s.fail("release: %v", err)
		}
		if err := b.Validate(); err != nil {
			s.fail("release: %v", err)
		}
		s.releases = append(s.releases, b)
		if s.onRelease != nil {
			s.onRelease()
		}
		writeJSON(w, http.StatusNoContent, nil)
	})
	mux.HandleFunc(runnerapi.PatternContext, func(w http.ResponseWriter, r *http.Request) {
		var n int
		fmt.Sscan(r.PathValue("n"), &n)
		s.fetched = append(s.fetched, n)
		st, b := s.context(n)
		if st != http.StatusOK {
			w.WriteHeader(st)
			return
		}
		w.Header().Set("Content-Type", runnerapi.ContentTar)
		w.Write(b)
	})
	mux.HandleFunc(runnerapi.PatternEvents, func(w http.ResponseWriter, r *http.Request) {
		var evs []runnerapi.Event
		if err := json.NewDecoder(r.Body).Decode(&evs); err != nil {
			s.fail("events: %v", err)
		}
		if err := runnerapi.ValidateEvents(evs); err != nil {
			s.fail("events: %v", err)
		}
		s.events = append(s.events, evs...)
		writeJSON(w, http.StatusNoContent, nil)
	})
	mux.HandleFunc(runnerapi.PatternUpload, func(w http.ResponseWriter, r *http.Request) {
		var n int
		fmt.Sscan(r.PathValue("n"), &n)
		b, _ := io.ReadAll(r.Body)
		u := upload{n: n, body: b, gz: r.Header.Get("Content-Encoding") == runnerapi.EncodingGzip}
		s.uploads = append(s.uploads, u)
		st, v := http.StatusOK, any(runnerapi.UploadAnswer{Status: runnerapi.UploadAccepted})
		if s.upload != nil {
			st, v = s.upload(len(s.uploads)-1, u)
		}
		writeJSON(w, st, v)
	})
	mux.ServeHTTP(w, r)
}

// contextTar builds a round's context archive as Cuttle does.
func contextTar(t *testing.T, l runnerapi.Lease, brief string, files map[string]string) []byte {
	t.Helper()
	sum := sha256.Sum256([]byte(brief))
	job, _ := json.Marshal(runnerapi.Job{Lease: l, BriefSHA256: hex.EncodeToString(sum[:])})
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(name, data string) {
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: int64(len(data)), Mode: 0o644})
		tw.Write([]byte(data))
	}
	add("job.json", string(job))
	add("brief.md", brief)
	add("cuttle/context.md", "live values")
	for p, d := range files {
		add("tree/"+p, d)
	}
	tw.Close()
	return buf.Bytes()
}

func testLease(n int) runnerapi.Lease {
	return runnerapi.Lease{
		Lease: "l-abcdefghijklmnopqrstuvwxyz", Request: "r-20261213-0001", Round: n, Kind: runnerapi.KindFirst,
		TimeoutS: 60, ExpiresAt: time.Now().Add(time.Minute), Deadline: time.Now().Add(time.Hour),
		HeartbeatS: 15, BudgetLeftUSD: 10, NautVersion: "0.23.1-dev+abc", Limits: runnerapi.DefaultLimits(),
	}
}

// readUpload checks and reads an upload archive.
func readUpload(t *testing.T, u upload) (runnerapi.Result, map[string]string) {
	t.Helper()
	var r io.Reader = bytes.NewReader(u.body)
	if u.gz {
		zr, err := gzip.NewReader(r)
		if err != nil {
			t.Fatal(err)
		}
		r = zr
	}
	tr := tar.NewReader(r)
	var res runnerapi.Result
	files := map[string]string{}
	for i := 0; ; i++ {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		if i == 0 {
			if h.Name != "result.json" {
				t.Fatalf("first entry %q", h.Name)
			}
			if err := runnerapi.DecodeStrict(bytes.NewReader(b), runnerapi.ResultMax, &res); err != nil {
				t.Fatal(err)
			}
			if err := res.Validate(); err != nil {
				t.Fatal(err)
			}
			continue
		}
		files[strings.TrimPrefix(h.Name, "tree/")] = string(b)
	}
	return res, files
}

type harness struct {
	srv    *fakeServer
	runner *Runner
	state  string
	logs   *bytes.Buffer
	logw   *syncWriter
}

func newHarness(t *testing.T, a adapter.Adapter) *harness {
	t.Helper()
	srv := &fakeServer{t: t}
	hs := httptest.NewServer(srv)
	t.Cleanup(hs.Close)
	u, _ := url.Parse(hs.URL)
	state := t.TempDir()
	led, err := budget.Open(filepath.Join(state, "ledger.json"), 50, nil)
	if err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	logw := &syncWriter{w: logs}
	r := &Runner{
		Client: NewClient(u, testToken, nil), Adapter: a, Ledger: led, State: state,
		Info: runnerapi.Runner{Version: "dev", Agent: "fake", AgentVersion: "1", Auth: runnerapi.AuthAPIKey,
			Model: "claude-opus-5-5", NautVersion: "0.23.1-dev+abc"},
		Times: Times{Heartbeat: 30 * time.Millisecond, BackoffLo: 10 * time.Millisecond, BackoffHi: 40 * time.Millisecond,
			EventsEvery: 10 * time.Millisecond, WaitS: 1},
		Log: log.New(logw, "", 0),
	}
	return &harness{srv: srv, runner: r, state: state, logs: logs, logw: logw}
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// logged reports whether the runner's log holds sub so far; safe while the
// runner runs.
func (h *harness) logged(sub string) bool {
	h.logw.mu.Lock()
	defer h.logw.mu.Unlock()
	return strings.Contains(h.logs.String(), sub)
}

// run runs the runner until until() holds (checked under the server's
// lock), then stops it and returns Run's error.
func (h *harness) run(t *testing.T, until func() bool) error {
	t.Helper()
	h.srv.mu.Lock()
	h.srv.frozen = false
	h.srv.mu.Unlock()
	// Freeze once Run has returned, so that no handler still in flight writes
	// to the recorded slices while the test reads them.
	defer h.srv.freeze()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.runner.Run(ctx) }()
	deadline := time.After(10 * time.Second)
	for {
		h.srv.mu.Lock()
		ok := until()
		h.srv.mu.Unlock()
		if ok {
			cancel()
			select {
			case err := <-done:
				return err
			case <-time.After(5 * time.Second):
				t.Fatal("the runner didn't stop")
			}
		}
		select {
		case err := <-done:
			return err
		case <-deadline:
			t.Fatalf("timed out; logs:\n%s", h.logs)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (h *harness) check(t *testing.T) {
	t.Helper()
	if len(h.srv.bad) > 0 {
		t.Errorf("the runner broke the protocol:\n%s", strings.Join(h.srv.bad, "\n"))
	}
	ents, _ := os.ReadDir(RoundsDir(h.state))
	if len(ents) != 0 {
		t.Errorf("round dirs left behind: %v", ents)
	}
	if strings.Contains(h.logs.String(), testToken) {
		t.Error("the token is in the log")
	}
	for _, e := range h.srv.events {
		if strings.Contains(e.Text, testToken) {
			t.Error("the token is in an event")
		}
	}
}

// oneLease hands out round 1 on the first take only.
func oneLease(t *testing.T, srv *fakeServer, tree map[string]string) {
	l := testLease(1)
	srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		if i == 0 {
			return 200, l
		}
		return 204, nil
	}
	srv.context = func(n int) (int, []byte) {
		ln := l
		ln.Round = n
		return 200, contextTar(t, ln, "do the thing", tree)
	}
}

func TestRoundHappyPath(t *testing.T) {
	// The agent holds the round open until the server has seen a running
	// heartbeat. Without that wait a fast agent can finish before the heartbeat
	// goroutine reads the phase (the poke coalesces), and the round then only
	// ever reports waiting: legal, but not what this test asserts.
	inner := writes(map[string]string{"units/a/new.st": "new"})
	var h *harness
	h = newHarness(t, &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		deadline := time.After(10 * time.Second)
		for {
			h.srv.mu.Lock()
			seen := false
			for _, b := range h.srv.heartbeats {
				seen = seen || b.Phase == runnerapi.PhaseRunning
			}
			h.srv.mu.Unlock()
			if seen {
				break
			}
			select {
			case <-ctx.Done():
				return adapter.Result{}, ctx.Err()
			case <-deadline:
				return adapter.Result{}, errors.New("no running heartbeat while the agent ran")
			case <-time.After(time.Millisecond):
			}
		}
		return inner.run(ctx, job, ev)
	}})
	oneLease(t, h.srv, map[string]string{"units/a/main.st": "old", "units/a/retain.json": "{}"})
	ended := false
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		st := runnerapi.StatusWorking
		if b.Phase == runnerapi.PhaseWaiting {
			st, ended = runnerapi.StatusEnded, true
		}
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: st, Deadline: time.Now().Add(time.Hour)}
	}
	if err := h.run(t, func() bool { return ended && len(h.srv.takes) >= 2 }); err != nil {
		t.Fatal(err)
	}
	h.check(t)
	if len(h.srv.uploads) != 1 || !h.srv.uploads[0].gz {
		t.Fatalf("uploads: %d", len(h.srv.uploads))
	}
	res, files := readUpload(t, h.srv.uploads[0])
	want := map[string]string{"units/a/main.st": "old", "units/a/new.st": "new"}
	if fmt.Sprint(files) != fmt.Sprint(want) {
		t.Errorf("tree: %v", files)
	}
	if res.Files != 2 || res.Bytes != 6 || res.Turns != 2 || res.CostUSD != 0.12 || res.Final != "## Summary\ndone" ||
		res.Auth != runnerapi.AuthAPIKey || res.Agent != "fake" || res.Error != "" {
		t.Errorf("result: %+v", res)
	}
	tk := h.srv.takes[0]
	if len(tk.Process) != 32 || tk.Runner.Budget == nil || tk.Runner.Budget.Exhausted || tk.Runner.NautVersion != "0.23.1-dev+abc" {
		t.Errorf("take: %+v", tk)
	}
	if len(h.srv.events) < 2 || !strings.Contains(h.srv.events[0].Text, "[redacted]") {
		t.Errorf("events: %+v", h.srv.events)
	}
	if len(h.srv.releases) != 0 {
		t.Errorf("releases: %+v", h.srv.releases)
	}
	phases := map[runnerapi.Phase]bool{}
	for _, b := range h.srv.heartbeats {
		phases[b.Phase] = true
	}
	if !phases[runnerapi.PhaseRunning] || !phases[runnerapi.PhaseWaiting] {
		t.Errorf("heartbeat phases: %v", phases)
	}
}

// the network fails on every route a few times; the round still lands.
func TestWorksThroughNetworkErrors(t *testing.T) {
	h := newHarness(t, writes(map[string]string{"a.st": "a"}))
	oneLease(t, h.srv, map[string]string{"b.st": "b"})
	ctxFetch := h.srv.context
	fails := map[string]int{"context": 2, "heartbeat": 3, "upload": 2}
	h.srv.context = func(n int) (int, []byte) {
		if fails["context"] > 0 {
			fails["context"]--
			return http.StatusBadGateway, nil
		}
		return ctxFetch(n)
	}
	ended := false
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		if fails["heartbeat"] > 0 {
			fails["heartbeat"]--
			return http.StatusBadGateway, "proxy error"
		}
		st := runnerapi.StatusWorking
		if b.Phase == runnerapi.PhaseWaiting {
			st, ended = runnerapi.StatusEnded, true
		}
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: st, Deadline: time.Now().Add(time.Hour)}
	}
	h.srv.upload = func(i int, u upload) (int, any) {
		switch i {
		case 0:
			return apiErr(runnerapi.CodeIncomplete, nil)
		case 1:
			return apiErr(runnerapi.CodeNoSpace, nil)
		}
		return 200, runnerapi.UploadAnswer{Status: runnerapi.UploadAccepted}
	}
	// Stop only once the runner has read `ended`, or its shutdown would send a
	// release the test doesn't expect.
	if err := h.run(t, func() bool { return ended && h.logged("ended") }); err != nil {
		t.Fatal(err)
	}
	h.check(t)
	if len(h.srv.uploads) != 3 {
		t.Fatalf("uploads: %d", len(h.srv.uploads))
	}
	for _, u := range h.srv.uploads[1:] {
		if !bytes.Equal(u.body, h.srv.uploads[0].body) {
			t.Error("a retry sent other bytes")
		}
	}
	if len(h.srv.releases) != 0 {
		t.Errorf("released: %+v", h.srv.releases)
	}
}

// A 409 lease_lost mid-run stops the agent; nothing is uploaded; the runner
// takes again.
func TestLeaseLostStopsTheAgent(t *testing.T) {
	stopped := make(chan struct{})
	a := &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		<-ctx.Done()
		close(stopped)
		return adapter.Result{}, ctx.Err()
	}}
	h := newHarness(t, a)
	oneLease(t, h.srv, map[string]string{"b.st": "b"})
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		if b.Phase == runnerapi.PhaseRunning {
			return apiErr(runnerapi.CodeLeaseLost, func(e *runnerapi.Error) { e.Reason = runnerapi.ReasonLapsed })
		}
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: runnerapi.StatusWorking, Deadline: time.Now().Add(time.Hour)}
	}
	if err := h.run(t, func() bool { return len(h.srv.takes) >= 3 }); err != nil {
		t.Fatal(err)
	}
	h.check(t)
	select {
	case <-stopped:
	default:
		t.Error("the agent wasn't stopped")
	}
	if len(h.srv.uploads) != 0 || len(h.srv.releases) != 0 {
		t.Errorf("uploads %d releases %+v", len(h.srv.uploads), h.srv.releases)
	}
	if !strings.Contains(h.logs.String(), "lapsed") {
		t.Errorf("logs: %s", h.logs)
	}
}

// next-round: the gate failed and round 2 is on the same lease.
func TestNextRound(t *testing.T) {
	var rounds []int
	var mu sync.Mutex
	a := &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		mu.Lock()
		rounds = append(rounds, len(rounds)+1)
		mu.Unlock()
		os.WriteFile(filepath.Join(job.Dir, "x.st"), []byte(job.Brief), 0o644)
		return adapter.Result{Final: "ok"}, nil
	}}
	h := newHarness(t, a)
	oneLease(t, h.srv, map[string]string{"b.st": "b"})
	ended := false
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		ans := runnerapi.HeartbeatAnswer{Round: b.Round, Status: runnerapi.StatusWorking, Deadline: time.Now().Add(time.Hour)}
		if b.Phase == runnerapi.PhaseWaiting {
			if b.Round == 1 {
				ans.Round, ans.Status = 2, runnerapi.StatusNextRound
			} else {
				ans.Status, ended = runnerapi.StatusEnded, true
			}
		}
		return 200, ans
	}
	if err := h.run(t, func() bool { return ended }); err != nil {
		t.Fatal(err)
	}
	h.check(t)
	if fmt.Sprint(h.srv.fetched) != "[1 2]" || len(h.srv.uploads) != 2 || h.srv.uploads[1].n != 2 {
		t.Fatalf("fetched %v, uploads %d", h.srv.fetched, len(h.srv.uploads))
	}
}

func TestVersionMismatchStopsTaking(t *testing.T) {
	h := newHarness(t, writes(nil))
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		return apiErr(runnerapi.CodeVersionMismatch, func(e *runnerapi.Error) { e.Want = "0.24.0" })
	}
	err := h.run(t, func() bool { return false })
	var vm *ErrVersionMismatch
	if !errors.As(err, &vm) || vm.Want != "0.24.0" {
		t.Fatalf("got %v", err)
	}
	if len(h.srv.takes) != 1 || len(h.srv.releases) != 0 {
		t.Errorf("takes %d, releases %d", len(h.srv.takes), len(h.srv.releases))
	}
}

// Ready is asked before each take, and while it says no nothing is taken.
func TestNotReadyTakesNothing(t *testing.T) {
	h := newHarness(t, writes(nil))
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) { return http.StatusNoContent, nil }
	asked, why := 0, errors.New("a folder of the host is mounted")
	h.runner.Ready = func(context.Context) error {
		if asked++; asked < 3 {
			return nil
		}
		return why
	}
	err := h.run(t, func() bool { return false })
	var nr *ErrNotReady
	if !errors.As(err, &nr) || !errors.Is(err, why) || !strings.Contains(err.Error(), why.Error()) {
		t.Fatalf("got %v", err)
	}
	if asked != 3 || len(h.srv.takes) != 2 {
		t.Errorf("asked %d times, %d takes", asked, len(h.srv.takes))
	}
	// A check that was cut short by the runner's own end is no refusal.
	h.runner.Ready = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	n := 0
	if err := h.run(t, func() bool { n++; return n > 5 }); err != nil {
		t.Errorf("stopped while it checked: %v", err)
	}
}

func TestTokenInUseWaits(t *testing.T) {
	h := newHarness(t, writes(nil))
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		if i < 2 {
			return apiErr(runnerapi.CodeTokenInUse, nil)
		}
		return 204, nil
	}
	if err := h.run(t, func() bool { return len(h.srv.takes) >= 4 }); err != nil {
		t.Fatal(err)
	}
	for _, tk := range h.srv.takes {
		if tk.Process != h.srv.takes[0].Process {
			t.Error("the process changed between takes")
		}
	}
}

// a used-up day keeps polling, saying so; a lease that comes anyway is
// released as not started.
func TestExhaustedDayKeepsPolling(t *testing.T) {
	h := newHarness(t, writes(nil))
	h.runner.Ledger.Charge(0, 49_600_000) // $0.40 left: under the floor
	oneLease(t, h.srv, nil)
	if err := h.run(t, func() bool { return len(h.srv.takes) >= 3 }); err != nil {
		t.Fatal(err)
	}
	h.check(t)
	for _, tk := range h.srv.takes {
		if tk.Runner.Budget == nil || !tk.Runner.Budget.Exhausted {
			t.Fatalf("take budget: %+v", tk.Runner.Budget)
		}
	}
	if len(h.srv.releases) != 1 || h.srv.releases[0].Started {
		t.Fatalf("releases: %+v", h.srv.releases)
	}
}

// the round budget is the least of the ceiling, the request's cap and
// the day.
func TestRoundBudget(t *testing.T) {
	h := newHarness(t, writes(nil))
	r := h.runner
	if b, err := r.roundBudget(7.5); err != nil || b != 7.5 {
		t.Errorf("request cap: %v %v", b, err)
	}
	r.RoundBudgetUSD = 2
	if b, _ := r.roundBudget(7.5); b != 2 {
		t.Errorf("ceiling: %v", b)
	}
	if _, err := r.roundBudget(0.49); err == nil {
		t.Error("under the floor was accepted")
	}
	r.RoundBudgetUSD = 0
	r.Ledger.Charge(0, 49_000_000)
	if b, _ := r.roundBudget(7.5); b != 1 {
		t.Errorf("day: %v", b)
	}
}

// Only Cuttle's own word that it doesn't take the token wants a person. The same
// from a proxy, or another refusal, ends the runner as before.
func TestTokenThatCuttleRefusesStopsTheRunner(t *testing.T) {
	for _, c := range []struct {
		what   string
		answer func(w http.ResponseWriter)
		stops  bool
	}{
		{"Cuttle", func(w http.ResponseWriter) { st, b := apiErr(runnerapi.CodeUnauthenticated, nil); writeJSON(w, st, b) }, true},
		{"Cuttle, forbidden", func(w http.ResponseWriter) { st, b := apiErr(runnerapi.CodeForbidden, nil); writeJSON(w, st, b) }, false},
		{"a proxy's page", func(w http.ResponseWriter) { w.WriteHeader(401); io.WriteString(w, "<html>sign in") }, false},
		{"a proxy's JSON", func(w http.ResponseWriter) { writeJSON(w, 401, map[string]string{"error": "unauthenticated"}) }, false},
		{"a proxy, nothing", func(w http.ResponseWriter) { w.WriteHeader(401) }, false},
	} {
		t.Run(c.what, func(t *testing.T) {
			h := newHarness(t, &funcAdapter{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { c.answer(w) }))
			defer srv.Close()
			u, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			h.runner.Client = NewClient(u, testToken, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err = h.runner.Run(ctx)
			var stop *ErrStopTaking
			if err == nil || errors.As(err, &stop) != c.stops {
				t.Fatalf("got %v, want a stop: %v", err, c.stops)
			}
			if c.stops && !strings.Contains(err.Error(), "unauthenticated") {
				t.Errorf("it doesn't say why: %v", err)
			}
		})
	}
}

// "internal" is Cuttle's own trouble, such as a token file that it can't read
// now: a good runner tries again until it is over.
func TestInternalIsTriedAgain(t *testing.T) {
	h := newHarness(t, writes(nil))
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		if i < 2 {
			return apiErr(runnerapi.CodeInternal, nil)
		}
		return http.StatusNoContent, nil
	}
	if err := h.run(t, func() bool { return len(h.srv.takes) >= 4 }); err != nil {
		t.Fatalf("the runner ended: %v", err)
	}
}

func TestAgentThatCantStartStopsTheRunner(t *testing.T) {
	a := &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		return adapter.Result{}, adapter.NotStarted(errors.New("claude: start: no such file"))
	}}
	h := newHarness(t, a)
	oneLease(t, h.srv, map[string]string{"b.st": "b"})
	err := h.run(t, func() bool { return false })
	var st *ErrStopTaking
	if !errors.As(err, &st) {
		t.Fatalf("got %v", err)
	}
	if len(h.srv.releases) != 1 || h.srv.releases[0].Started || len(h.srv.uploads) != 0 {
		t.Fatalf("releases %+v uploads %d", h.srv.releases, len(h.srv.uploads))
	}
	h.check(t)
}

// An agent error is reported in result.json; the tree still goes.
func TestAgentErrorIsReported(t *testing.T) {
	a := &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		return adapter.Result{ExitCode: 3}, errors.New("the CLI failed, key sk-ant-api03-secretsecret")
	}}
	h := newHarness(t, a)
	oneLease(t, h.srv, map[string]string{"b.st": "b"})
	h.srv.upload = func(i int, u upload) (int, any) {
		return apiErr(runnerapi.CodeBadUpload, func(e *runnerapi.Error) { e.Detail = "error set"; e.RoundEnded = true })
	}
	ended := false
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		st := runnerapi.StatusWorking
		if b.Phase == runnerapi.PhaseWaiting {
			st, ended = runnerapi.StatusEnded, true
		}
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: st, Deadline: time.Now().Add(time.Hour)}
	}
	if err := h.run(t, func() bool { return ended }); err != nil {
		t.Fatal(err)
	}
	h.check(t)
	if len(h.srv.uploads) != 1 {
		t.Fatalf("uploads: %d", len(h.srv.uploads))
	}
	res, files := readUpload(t, h.srv.uploads[0])
	if res.ExitCode != 3 || !strings.Contains(res.Error, "the CLI failed") || strings.Contains(res.Error, "secretsecret") {
		t.Errorf("result: %+v", res)
	}
	// error set: the result goes alone (the round ends without a tree).
	if len(files) != 0 || res.Files != 0 || res.Bytes != 0 || len(res.Unsent) != 0 {
		t.Errorf("sent a tree with error set: %v %+v", files, res)
	}
}

// The round's deadline stops the agent, even with the network down.
func TestDeadlineStopsTheAgent(t *testing.T) {
	a := &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		<-ctx.Done()
		return adapter.Result{}, ctx.Err()
	}}
	h := newHarness(t, a)
	l := testLease(1)
	l.Deadline = time.Now().Add(300 * time.Millisecond)
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		if i == 0 {
			return 200, l
		}
		return 204, nil
	}
	h.srv.context = func(n int) (int, []byte) { return 200, contextTar(t, l, "b", map[string]string{"x": "y"}) }
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) { return http.StatusBadGateway, nil }
	if err := h.run(t, func() bool { return len(h.srv.releases) == 1 }); err != nil {
		t.Fatal(err)
	}
	h.check(t)
	if !h.srv.releases[0].Started || len(h.srv.uploads) != 0 {
		t.Errorf("releases %+v uploads %d", h.srv.releases, len(h.srv.uploads))
	}
}

// A hostile context archive writes nothing outside the round dir and the
// round is released as not started.
func TestHostileContext(t *testing.T) {
	for name, build := range map[string]func(tw *tar.Writer){
		"dotdot": func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "../../escape", Size: 1, Mode: 0o644})
			tw.Write([]byte("x"))
		},
		"symlink": func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: "tree/link", Linkname: "/etc/passwd"})
		},
		"absolute": func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "/tmp/escape", Size: 1, Mode: 0o644})
			tw.Write([]byte("x"))
		},
		"twice": func(tw *tar.Writer) {
			for range 2 {
				tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "tree/a", Size: 1, Mode: 0o644})
				tw.Write([]byte("x"))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, writes(nil))
			oneLease(t, h.srv, nil)
			h.srv.context = func(n int) (int, []byte) {
				var buf bytes.Buffer
				tw := tar.NewWriter(&buf)
				build(tw)
				tw.Close()
				return 200, buf.Bytes()
			}
			if err := h.run(t, func() bool { return len(h.srv.releases) == 1 && len(h.srv.takes) >= 2 }); err != nil {
				t.Fatal(err)
			}
			h.check(t)
			if h.srv.releases[0].Started {
				t.Error("released as started")
			}
			if _, err := os.Stat(filepath.Join(h.state, "escape")); err == nil {
				t.Error("escaped")
			}
		})
	}
}

// A brief that doesn't match job.json is refused.
func TestBriefMustMatch(t *testing.T) {
	h := newHarness(t, writes(nil))
	l := testLease(1)
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		if i == 0 {
			return 200, l
		}
		return 204, nil
	}
	h.srv.context = func(n int) (int, []byte) {
		b := contextTar(t, l, "the real brief", nil)
		return 200, bytes.Replace(b, []byte("the real brief"), []byte("a fake  brief!"), 1)
	}
	if err := h.run(t, func() bool { return len(h.srv.releases) == 1 }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.srv.releases[0].Reason, "brief_sha256") {
		t.Errorf("reason: %q", h.srv.releases[0].Reason)
	}
}

// Shutting down mid-round stops the agent and releases the lease.
func TestShutdownReleases(t *testing.T) {
	started := make(chan struct{})
	a := &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		close(started)
		<-ctx.Done()
		return adapter.Result{}, ctx.Err()
	}}
	h := newHarness(t, a)
	oneLease(t, h.srv, map[string]string{"b.st": "b"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.runner.Run(ctx) }()
	<-started
	cancel()
	err := <-done
	h.srv.freeze() // a request in flight at the cancel must not record while we read
	if err != nil {
		t.Fatal(err)
	}
	if len(h.srv.releases) != 1 || !h.srv.releases[0].Started {
		t.Fatalf("releases: %+v", h.srv.releases)
	}
	h.check(t)
}

func TestSecondRunnerRefused(t *testing.T) {
	h := newHarness(t, writes(nil))
	f, err := LockState(h.state)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// A timeout, so a runner that ignores the lock fails here, not after
	// the test binary's 10 minutes.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.runner.Run(ctx); !errors.Is(err, ErrLocked) {
		t.Fatalf("got %v", err)
	}
	if len(h.srv.takes) != 0 {
		t.Errorf("a refused runner took: %d", len(h.srv.takes))
	}
}

// no redirect is followed and no environment proxy is used.
func TestHTTPClientRules(t *testing.T) {
	var hit bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer other.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer redir.Close()
	t.Setenv("HTTP_PROXY", other.URL)
	t.Setenv("http_proxy", other.URL)
	u, _ := url.Parse(redir.URL)
	c := NewClient(u, testToken, nil)
	_, err := c.Take(context.Background(), goodTake)
	if err == nil || hit {
		t.Fatalf("err %v, the other server was hit: %v", err, hit)
	}
	if IsNet(err) {
		t.Errorf("a redirect reads as a network error (it would be retried): %v", err)
	}
}

func TestReadTokenFile(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "tok")
	os.WriteFile(good, []byte(testToken+"\n"), 0o600)
	if tok, err := ReadTokenFile(good); err != nil || tok != testToken {
		t.Fatalf("%q %v", tok, err)
	}
	loose := filepath.Join(dir, "loose")
	os.WriteFile(loose, []byte(testToken), 0o644)
	link := filepath.Join(dir, "link")
	os.Symlink(good, link)
	junk := filepath.Join(dir, "junk")
	os.WriteFile(junk, []byte("sk-ant-x"), 0o600)
	for _, p := range []string{loose, link, junk, dir} {
		if _, err := ReadTokenFile(p); err == nil {
			t.Errorf("%s was accepted", p)
		}
	}
}

// A broken ledger fails closed: no round starts, and the take says why.
func TestBrokenLedgerStartsNoRound(t *testing.T) {
	h := newHarness(t, writes(nil))
	path := filepath.Join(h.state, "ledger.json")
	os.WriteFile(path, []byte("not json"), 0o600)
	led, err := budget.Open(path, 50, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.runner.Ledger = led
	oneLease(t, h.srv, nil)
	if err := h.run(t, func() bool { return len(h.srv.takes) >= 2 }); err != nil {
		t.Fatal(err)
	}
	h.check(t)
	b := h.srv.takes[0].Runner.Budget
	if b == nil || !b.Exhausted || !strings.Contains(b.Error, "corrupt") {
		t.Errorf("budget: %+v", b)
	}
	if len(h.srv.releases) != 1 || h.srv.releases[0].Started || !strings.Contains(h.srv.releases[0].Reason, "corrupt") {
		t.Errorf("releases: %+v", h.srv.releases)
	}
	if b, _ := os.ReadFile(path); string(b) != "not json" {
		t.Error("the broken ledger was written over")
	}
}

// The day's spend survives a runner restart, and the day is UTC.
func TestLedgerPersistsAndResetsAtUTCMidnight(t *testing.T) {
	h := newHarness(t, writes(nil))
	// Not the harness's ledger.json: that one is opened with the real clock,
	// and its day (today) would be ahead of this test's fake day.
	path := filepath.Join(h.state, "fake-clock-ledger.json")
	clock := time.Date(2026, 12, 14, 18, 59, 0, 0, time.FixedZone("x", -5*3600)) // 23:59 UTC
	now := func() time.Time { return clock }
	led, _ := budget.Open(path, 50, now)
	led.Charge(0, 49_700_000)
	// A restart: a new ledger over the same file.
	led2, _ := budget.Open(path, 50, now)
	h.runner.Ledger = led2
	h.runner.Times = h.runner.Times.withDefaults()
	if b := h.runner.budgetStatus(); !b.Exhausted || b.SpentUSD != 49.7 || b.ResetsAt != "2026-12-15T00:00:00Z" {
		t.Errorf("after restart: %+v", b)
	}
	if _, err := h.runner.roundBudget(10); err == nil {
		t.Error("a round started with $0.30 left")
	}
	clock = clock.Add(2 * time.Minute) // 19:01 local, still the 14th there, is the 15th in UTC
	if b := h.runner.budgetStatus(); b.Exhausted || b.SpentUSD != 0 || b.Day != "2026-12-15" {
		t.Errorf("next UTC day: %+v", b)
	}
	if b, err := h.runner.roundBudget(10); err != nil || b != 10 {
		t.Errorf("next UTC day: %v %v", b, err)
	}
}

// The real fake adapter, through the unsafe runner, charges the runner's
// ledger from its @cost lines and the heartbeat reports it.
func TestFakeAdapterChargesTheLedger(t *testing.T) {
	t.Setenv(sandbox.UnsafeEnv, "1")
	script := filepath.Join(t.TempDir(), "agent.sh")
	os.WriteFile(script, []byte("#!/bin/sh\ncat > /dev/null\necho '@cost 1.25'\necho '@turn'\nprintf 'x' > \"$PWD/made.st\"\necho '## Summary'\n"), 0o700)
	h := newHarness(t, nil)
	h.runner.Adapter = &fake.Fake{Runner: &sandbox.Unsafe{Allow: []sandbox.Profile{sandbox.Agent}}, Script: script,
		Ledger: h.runner.Ledger, Grace: 100 * time.Millisecond}
	oneLease(t, h.srv, map[string]string{"b.st": "b"})
	ended := false
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		st := runnerapi.StatusWorking
		if b.Phase == runnerapi.PhaseWaiting && len(h.srv.uploads) > 0 {
			st, ended = runnerapi.StatusEnded, true
		}
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: st, Deadline: time.Now().Add(time.Hour)}
	}
	if err := h.run(t, func() bool { return ended }); err != nil {
		t.Fatalf("%v\n%s", err, h.logs)
	}
	h.check(t)
	res, files := readUpload(t, h.srv.uploads[0])
	if res.CostUSD != 1.25 || res.Turns != 1 || res.Agent != "fake" || files["made.st"] != "x" || files["b.st"] != "b" {
		t.Errorf("result %+v files %v", res, files)
	}
	if got := h.runner.Ledger.Status().SpentUSD; got != 1.25 {
		t.Errorf("ledger spent %v", got)
	}
	var cost bool
	for _, e := range h.srv.events {
		cost = cost || e.Kind == runnerapi.EventCost && e.Text == "1250000"
	}
	if !cost {
		t.Errorf("events: %+v", h.srv.events)
	}
	last := h.srv.heartbeats[len(h.srv.heartbeats)-1]
	if last.Budget == nil || last.Budget.SpentUSD != 1.25 {
		t.Errorf("heartbeat budget: %+v", last.Budget)
	}
}

// The packer keeps to the lease's limits, not the runner's own copy: a
// tighter path cap sends a path unsent, and a tighter unsent cap sends the
// result alone with error set. Zero fields take the defaults.
func TestLeaseLimitsRuleThePacker(t *testing.T) {
	long := "long/" + strings.Repeat("x", 40) + ".st"
	for _, tc := range []struct {
		name       string
		limits     runnerapi.Limits
		links      int
		wantUnsent []runnerapi.Unsent
		wantError  bool
	}{
		{"path cap", runnerapi.Limits{PathBytes: 30}, 1,
			[]runnerapi.Unsent{{Path: "l1", Why: runnerapi.Why(treetar.WhySymlink)}, {Path: "long", Why: runnerapi.Why(treetar.WhyOther)}}, false},
		{"unsent cap", runnerapi.Limits{Unsent: 2}, 3, []runnerapi.Unsent{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
				for i := 1; i <= tc.links; i++ {
					if err := os.Symlink("/etc/passwd", filepath.Join(job.Dir, fmt.Sprintf("l%d", i))); err != nil {
						return adapter.Result{}, err
					}
				}
				os.MkdirAll(filepath.Join(job.Dir, "long"), 0o755)
				if err := os.WriteFile(filepath.Join(job.Dir, long), []byte("x"), 0o644); err != nil {
					return adapter.Result{}, err
				}
				return adapter.Result{Final: "done"}, nil
			}})
			l := testLease(1)
			l.Limits = tc.limits
			h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
				if i == 0 {
					return 200, l
				}
				return 204, nil
			}
			h.srv.context = func(n int) (int, []byte) {
				return 200, contextTar(t, l, "do the thing", map[string]string{"a.st": "a"})
			}
			if err := h.run(t, func() bool { return len(h.srv.uploads) == 1 }); err != nil {
				t.Fatal(err)
			}
			res, files := readUpload(t, h.srv.uploads[0])
			if !reflect.DeepEqual(res.Unsent, tc.wantUnsent) {
				t.Errorf("unsent: got %+v, want %+v", res.Unsent, tc.wantUnsent)
			}
			if got := strings.Contains(res.Error, "couldn't send"); got != tc.wantError {
				t.Errorf("error: %q", res.Error)
			}
			want := map[string]string{"a.st": "a"}
			if tc.wantError {
				want = map[string]string{} // the result goes alone
			}
			if !reflect.DeepEqual(files, want) || (res.Files != len(want)) {
				t.Errorf("files: %v (result says %d)", files, res.Files)
			}
		})
	}
}

// a round the runner can't start (here: under the $0.50 floor) is
// released unstarted; the runner waits longer each time and stops after
// unstartedMax in a row, fewer than the uncounted cuts that fail a request.
func TestUnstartedRoundsBackOffAndStop(t *testing.T) {
	if unstartedMax >= runnerapi.UncountedCutsMax {
		t.Fatalf("unstartedMax %d lets one runner fail a request (%d)", unstartedMax, runnerapi.UncountedCutsMax)
	}
	ran := false
	h := newHarness(t, &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		ran = true
		return adapter.Result{}, nil
	}})
	l := testLease(1)
	l.BudgetLeftUSD = 0.25
	var takenAt []time.Time
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		takenAt = append(takenAt, time.Now())
		return 200, l
	}
	h.srv.context = func(n int) (int, []byte) {
		lj := l
		lj.Round = n
		return 200, contextTar(t, lj, "do the thing", map[string]string{"a.st": "a"})
	}
	h.runner.Times.BackoffLo, h.runner.Times.BackoffHi = 50*time.Millisecond, time.Second
	var stop *ErrStopTaking
	if err := h.run(t, func() bool { return false }); !errors.As(err, &stop) || !strings.Contains(stop.Why, "under the $0.50 floor") {
		t.Fatalf("got %v", err)
	}
	h.check(t)
	if ran {
		t.Error("the agent ran")
	}
	if len(h.srv.releases) != unstartedMax || len(takenAt) != unstartedMax {
		t.Fatalf("releases %d takes %d, want %d", len(h.srv.releases), len(takenAt), unstartedMax)
	}
	for _, r := range h.srv.releases {
		if r.Started {
			t.Errorf("released as started: %+v", r)
		}
	}
	// 50 ms, then 100 ms, between the takes.
	for i, min := range []time.Duration{50 * time.Millisecond, 100 * time.Millisecond} {
		if gap := takenAt[i+1].Sub(takenAt[i]); gap < min {
			t.Errorf("take %d came %v after the release, want at least %v", i+2, gap, min)
		}
	}
}

// a ceiling under the floor is refused before anything is taken.
func TestRoundCeilingUnderFloorRefused(t *testing.T) {
	h := newHarness(t, writes(nil))
	h.runner.RoundBudgetUSD = 0.25
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.runner.Run(ctx); err == nil || !strings.Contains(err.Error(), "floor") {
		t.Fatalf("got %v", err)
	}
	if len(h.srv.takes) != 0 {
		t.Errorf("took %d", len(h.srv.takes))
	}
}

// A started round after unstarted ones resets the count.
func TestStartedRoundResetsUnstarted(t *testing.T) {
	h := newHarness(t, writes(map[string]string{"n.st": "n"}))
	l := testLease(1)
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		lt := l
		lt.Lease = "l-abcdefghijklmnopqrstuvwxy" + string(rune('a'+i))
		lt.BudgetLeftUSD = 10
		if i%3 < 2 {
			lt.BudgetLeftUSD = 0.25 // two unstarted, then one that runs
		}
		l = lt
		return 200, lt
	}
	h.srv.context = func(n int) (int, []byte) {
		return 200, contextTar(t, l, "do the thing", map[string]string{"a.st": "a"})
	}
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		st := runnerapi.StatusWorking
		if b.Phase == runnerapi.PhaseWaiting {
			st = runnerapi.StatusEnded
		}
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: st, Deadline: time.Now().Add(time.Hour)}
	}
	h.runner.Times.BackoffLo = 5 * time.Millisecond
	// Takes 0-6: unstarted, unstarted, started, unstarted, unstarted,
	// started, unstarted. Without the reset the runner stops at take 3.
	if err := h.run(t, func() bool { return len(h.srv.takes) >= 7 }); err != nil {
		t.Fatal(err)
	}
	if len(h.srv.uploads) < 2 {
		t.Errorf("uploads %d", len(h.srv.uploads))
	}
}

// A heartbeat that says ended while the agent runs stops it, discards the
// round and goes back to taking (a cut round after a Cuttle restart).
func TestEndedWhileTheAgentRuns(t *testing.T) {
	stopped := make(chan struct{})
	a := &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		<-ctx.Done()
		close(stopped)
		return adapter.Result{}, ctx.Err()
	}}
	h := newHarness(t, a)
	oneLease(t, h.srv, map[string]string{"b.st": "b"})
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		st := runnerapi.StatusWorking
		if b.Phase == runnerapi.PhaseRunning {
			st = runnerapi.StatusEnded
		}
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: st, Deadline: time.Now().Add(time.Hour)}
	}
	if err := h.run(t, func() bool { return len(h.srv.takes) >= 3 }); err != nil {
		t.Fatal(err)
	}
	h.check(t)
	select {
	case <-stopped:
	default:
		t.Error("the agent wasn't stopped")
	}
	if len(h.srv.uploads) != 0 || len(h.srv.releases) != 0 {
		t.Errorf("uploads %d releases %+v", len(h.srv.uploads), h.srv.releases)
	}
}

// The token and the runner's secrets never reach the log, even when the
// server echoes them back.
func TestSecretsNeverLogged(t *testing.T) {
	const key = "sk-test-not-shaped-like-a-key-0123456789"
	h := newHarness(t, writes(nil))
	h.runner.Secrets = []string{key}
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		return apiErr(runnerapi.CodeInternal, func(e *runnerapi.Error) { e.Message = "echo " + testToken + " and " + key })
	}
	if err := h.run(t, func() bool { return len(h.srv.takes) >= 2 }); err != nil {
		t.Fatal(err)
	}
	h.check(t) // the token
	if strings.Contains(h.logs.String(), key) || !strings.Contains(h.logs.String(), "[redacted]") {
		t.Errorf("logs: %s", h.logs)
	}
}

// a tree the runner can't send ends the round once: the result goes
// alone with error set, nothing is released, the agent isn't run again.
func TestUnsendableTreeEndsTheRoundOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limits runnerapi.Limits
		agent  func(dir string) error
		cost   float64
		want   string
	}{
		{"too many files", runnerapi.Limits{Entries: 2}, func(dir string) error {
			for _, n := range []string{"x.st", "y.st", "z.st"} {
				if err := os.WriteFile(filepath.Join(dir, n), []byte(n), 0o644); err != nil {
					return err
				}
			}
			return nil
		}, 0, "over the upload caps"},
		{"too many bytes", runnerapi.Limits{TreeBytes: 10}, func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "big.st"), make([]byte, 11), 0o644)
		}, 0, "over the upload caps"},
		{"a symlink the result can't name", runnerapi.Limits{}, func(dir string) error {
			return os.Symlink("/etc/passwd", filepath.Join(dir, "bad\xff.st"))
		}, 0, "couldn't describe the tree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := 0
			h := newHarness(t, &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
				runs++
				return adapter.Result{Final: "done"}, tc.agent(job.Dir)
			}})
			l := testLease(1)
			l.Limits = tc.limits
			h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
				if i == 0 {
					return 200, l
				}
				return 204, nil
			}
			h.srv.context = func(n int) (int, []byte) {
				return 200, contextTar(t, l, "do the thing", map[string]string{"a.st": "a"})
			}
			if err := h.run(t, func() bool { return len(h.srv.uploads) == 1 }); err != nil {
				t.Fatal(err)
			}
			h.check(t)
			res, files := readUpload(t, h.srv.uploads[0])
			if !strings.Contains(res.Error, tc.want) || len(files) != 0 || res.Files != 0 || len(res.Unsent) != 0 {
				t.Errorf("result: %+v files %v", res, files)
			}
			if runs != 1 {
				t.Errorf("the agent ran %d times", runs)
			}
			for _, r := range h.srv.releases {
				if r.Reason != errShutdown.Error() { // the test stopping the runner
					t.Errorf("released: %+v", r)
				}
			}
		})
	}
}

// a cost that isn't a number goes as 0 with a note; the tree still goes.
func TestNaNCostSentAsZero(t *testing.T) {
	h := newHarness(t, &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		return adapter.Result{CostUSD: math.NaN(), Final: "done"}, nil
	}})
	oneLease(t, h.srv, map[string]string{"a.st": "a"})
	if err := h.run(t, func() bool { return len(h.srv.uploads) == 1 }); err != nil {
		t.Fatal(err)
	}
	res, files := readUpload(t, h.srv.uploads[0])
	if res.CostUSD != 0 || res.Error != "" || files["a.st"] != "a" || len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "isn't a number") {
		t.Errorf("result: %+v files %v", res, files)
	}
}

// an event that isn't sendable is dropped alone, never its batch.
func TestBadEventDroppedAlone(t *testing.T) {
	h := newHarness(t, &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		ev <- adapter.Event{At: time.Now(), Kind: adapter.EventText, Text: "before"}
		ev <- adapter.Event{At: time.Now(), Kind: "bogus", Text: "bad"}
		ev <- adapter.Event{At: time.Now(), Kind: adapter.EventText, Text: "after"}
		return adapter.Result{Final: "done"}, nil
	}})
	oneLease(t, h.srv, map[string]string{"a.st": "a"})
	if err := h.run(t, func() bool { return len(h.srv.uploads) == 1 }); err != nil {
		t.Fatal(err)
	}
	h.check(t)
	var texts []string
	for _, e := range h.srv.events {
		texts = append(texts, e.Text)
	}
	if strings.Join(texts, ",") != "before,after" {
		t.Errorf("events: %q", texts)
	}
}

// a body the runner got wrong is refused before it goes.
func TestBodiesValidatedBeforeSending(t *testing.T) {
	h := newHarness(t, writes(nil))
	c := h.runner.Client
	ctx := context.Background()
	wait := 1
	var be *BodyError
	if _, err := c.Take(ctx, runnerapi.TakeBody{WaitS: &wait, Process: "not-hex", Runner: h.runner.Info}); !errors.As(err, &be) {
		t.Errorf("take: %v", err)
	}
	if _, err := c.Heartbeat(ctx, "l-abcdefghijklmnopqrstuvwxyz", runnerapi.HeartbeatBody{Round: 1, Phase: "dancing"}); !errors.As(err, &be) {
		t.Errorf("heartbeat: %v", err)
	}
	if err := c.Release(ctx, "l-abcdefghijklmnopqrstuvwxyz", runnerapi.ReleaseBody{Round: 0}); !errors.As(err, &be) {
		t.Errorf("release: %v", err)
	}
	if err := c.Events(ctx, "l-abcdefghijklmnopqrstuvwxyz", 1, []runnerapi.Event{{At: time.Now(), Kind: "bogus"}}); !errors.As(err, &be) {
		t.Errorf("events: %v", err)
	}
	if len(h.srv.takes)+len(h.srv.heartbeats)+len(h.srv.releases)+len(h.srv.events) != 0 {
		t.Error("an invalid body reached the server")
	}
}

// subHarness is a runner in subscription mode: no ledger.
func subHarness(t *testing.T, a adapter.Adapter) *harness {
	h := newHarness(t, a)
	h.runner.Ledger = nil
	h.runner.Info.Auth = runnerapi.AuthSubscription
	// The host's own pattern doesn't decide these tests.
	setCorePattern(t, "core\n")
	return h
}

func setCorePattern(t *testing.T, text string) {
	p := filepath.Join(t.TempDir(), "core_pattern")
	os.WriteFile(p, []byte(text), 0o600)
	old := corePatternFile
	corePatternFile = p
	t.Cleanup(func() { corePatternFile = old })
}

// A socket core_pattern set while the runner runs: the round is released
// unstarted, before any agent starts, and the runner stops
// taking at once, not after unstartedMax rounds: the pattern is
// the host's.
func TestSubscriptionRefusesSocketCorePattern(t *testing.T) {
	ran := false
	h := subHarness(t, &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		ran = true
		return adapter.Result{}, nil
	}})
	setCorePattern(t, "@@/run/systemd/coredump\n")
	l := testLease(1)
	l.By, l.Owner = "admin", "admin"
	l.Scope = runnerapi.ScopePersonal
	takes := 0
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		takes++
		return 200, l
	}
	h.srv.context = func(n int) (int, []byte) { return 200, contextTar(t, l, "b", nil) }
	h.runner.Times.BackoffLo, h.runner.Times.BackoffHi = 10*time.Millisecond, 50*time.Millisecond
	var stop *ErrStopTaking
	if err := h.run(t, func() bool { return false }); !errors.As(err, &stop) || !strings.Contains(stop.Why, "socket core_pattern") {
		t.Fatalf("got %v", err)
	}
	if ran || takes != 1 || len(h.srv.releases) != 1 || h.srv.releases[0].Started || !strings.Contains(h.srv.releases[0].Reason, "socket core_pattern") {
		t.Errorf("ran %v takes %d releases %+v", ran, takes, h.srv.releases)
	}
}

// A subscription round: no budget in the take or the heartbeats, the
// request's cap as the round's budget, and a file holding a setup-token's
// prefix left out as key-shaped before anything is sent.
func TestSubscriptionRound(t *testing.T) {
	var got adapter.Job
	a := writes(map[string]string{"units/a/new.st": "new", "units/a/leak.txt": "x " + SetupTokenPrefix + "abc"})
	inner := a.run
	a.run = func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		got = job
		return inner(ctx, job, ev)
	}
	h := subHarness(t, a)
	l := testLease(1)
	l.By, l.Owner, l.BudgetLeftUSD = "admin", "admin", 7.5
	l.Scope = runnerapi.ScopePersonal
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		if i == 0 {
			return 200, l
		}
		return 204, nil
	}
	h.srv.context = func(n int) (int, []byte) {
		return 200, contextTar(t, l, "do the thing", map[string]string{"units/a/main.st": "old"})
	}
	ended := false
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		st := runnerapi.StatusWorking
		if b.Phase == runnerapi.PhaseWaiting {
			st, ended = runnerapi.StatusEnded, true
		}
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: st, Deadline: time.Now().Add(time.Hour)}
	}
	if err := h.run(t, func() bool { return ended }); err != nil {
		t.Fatal(err)
	}
	h.check(t)
	if got.BudgetUSD != 7.5 {
		t.Errorf("the round's budget is %v, want the request's 7.5", got.BudgetUSD)
	}
	for _, tk := range h.srv.takes {
		if tk.Runner.Budget != nil || tk.Runner.Auth != runnerapi.AuthSubscription {
			t.Errorf("take: %+v", tk.Runner)
		}
	}
	for _, b := range h.srv.heartbeats {
		if b.Budget != nil {
			t.Errorf("heartbeat with a budget: %+v", b)
		}
	}
	if len(h.srv.uploads) != 1 {
		t.Fatalf("uploads: %d", len(h.srv.uploads))
	}
	res, files := readUpload(t, h.srv.uploads[0])
	if _, ok := files["units/a/leak.txt"]; ok {
		t.Error("the key-shaped file was sent")
	}
	if files["units/a/new.st"] != "new" || res.Auth != runnerapi.AuthSubscription ||
		len(res.Unsent) != 1 || res.Unsent[0] != (runnerapi.Unsent{Path: "units/a/leak.txt", Why: runnerapi.WhyKeyShaped}) {
		t.Errorf("result %+v files %v", res, files)
	}
}

// The consistency check: a subscription runner refuses, before its agent
// starts, a lease that isn't its owner's own request, or that names no
// owner.
func TestSubscriptionRefusesOthersRequests(t *testing.T) {
	personal := runnerapi.ScopePersonal
	for _, c := range []struct {
		by, owner, picked string
		scope             runnerapi.Scope
		why               string
	}{
		{"bob", "admin", "", personal, "owner's own requests"},
		{"admin", "", "", personal, "owner's own requests"},
		{"", "", "", personal, "owner's own requests"},
		// A picked-up request is the picker's: someone else's pick isn't.
		{"bob", "admin", "carol", personal, "owner's own requests"},
		{"bob", "admin", "bob", personal, "owner's own requests"},
		{"bob", "", "", personal, "owner's own requests"},
		// Never a pool's lease, whatever else it says.
		{"admin", "admin", "", runnerapi.ScopePool, "never a pool's"},
		{"admin", "admin", "", "", "never a pool's"},
		{"bob", "admin", "admin", runnerapi.ScopePool, "never a pool's"},
	} {
		ran := false
		h := subHarness(t, &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
			ran = true
			return adapter.Result{}, nil
		}})
		l := testLease(1)
		l.By, l.Owner, l.PickedBy, l.Scope = c.by, c.owner, c.picked, c.scope
		h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
			if i == 0 {
				return 200, l
			}
			return 204, nil
		}
		h.srv.context = func(n int) (int, []byte) { return 200, contextTar(t, l, "b", nil) }
		h.run(t, func() bool { return len(h.srv.releases) > 0 })
		if ran || len(h.srv.releases) != 1 || h.srv.releases[0].Started || !strings.Contains(h.srv.releases[0].Reason, c.why) {
			t.Errorf("%+v: ran %v releases %+v", c, ran, h.srv.releases)
		}
	}
}

// A request its owner picked up runs on the owner's subscription runner
// and the take says it reads
// picked_by.
func TestSubscriptionRunsPickedUp(t *testing.T) {
	ran := false
	h := subHarness(t, &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		ran = true
		return adapter.Result{}, nil
	}})
	l := testLease(1)
	l.By, l.Owner, l.PickedBy, l.Scope = "bob", "admin", "admin", runnerapi.ScopePersonal
	var leases []int
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		leases = append(leases, b.Leases)
		if i == 0 {
			return 200, l
		}
		return 204, nil
	}
	h.srv.context = func(n int) (int, []byte) { return 200, contextTar(t, l, "b", nil) }
	h.run(t, func() bool { return len(h.srv.uploads) > 0 })
	if !ran || len(h.srv.uploads) != 1 {
		t.Errorf("ran %v uploads %d", ran, len(h.srv.uploads))
	}
	for _, r := range h.srv.releases {
		if !r.Started {
			t.Errorf("released unstarted: %+v", r)
		}
	}
	if len(leases) == 0 || leases[0] != runnerapi.LeaseVersion {
		t.Errorf("takes said leases %v", leases)
	}
}

// A shutdown that lands the moment a not-started release reaches the server
// (the gap between the release and the lease being marked lost) sends no
// second release for the round (p1-flake-sub-refuses).
func TestShutdownInTheReleaseGapSendsOneRelease(t *testing.T) {
	h := subHarness(t, &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		t.Error("the agent ran")
		return adapter.Result{}, nil
	}})
	l := testLease(1)
	l.By, l.Owner = "bob", "admin"
	l.Scope = runnerapi.ScopePersonal
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		if i == 0 {
			return 200, l
		}
		return 204, nil
	}
	h.srv.context = func(n int) (int, []byte) { return 200, contextTar(t, l, "b", nil) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.srv.onRelease = cancel
	done := make(chan error, 1)
	go func() { done <- h.runner.Run(ctx) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("the runner didn't stop; logs:\n%s", h.logs)
	}
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	if len(h.srv.releases) != 1 || !strings.Contains(h.srv.releases[0].Reason, "owner's own requests") {
		t.Errorf("releases %+v, want exactly the refusal", h.srv.releases)
	}
}

// API-key mode never sends why key-shaped (an older Cuttle would refuse
// the upload): such a file goes up as any other.
func TestAPIKeyModeSendsNoKeyShaped(t *testing.T) {
	h := newHarness(t, writes(map[string]string{"units/a/leak.txt": "x " + SetupTokenPrefix + "abc"}))
	oneLease(t, h.srv, nil)
	ended := false
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		st := runnerapi.StatusWorking
		if b.Phase == runnerapi.PhaseWaiting {
			st, ended = runnerapi.StatusEnded, true
		}
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: st, Deadline: time.Now().Add(time.Hour)}
	}
	if err := h.run(t, func() bool { return ended }); err != nil {
		t.Fatal(err)
	}
	res, files := readUpload(t, h.srv.uploads[0])
	if _, ok := files["units/a/leak.txt"]; !ok || len(res.Unsent) != 0 {
		t.Errorf("result %+v files %v", res, files)
	}
}

// job.json is read tolerantly: a field a newer Cuttle adds doesn't stop
// the runner.
func TestJobJSONTolerant(t *testing.T) {
	in := t.TempDir()
	l := testLease(1)
	sum := sha256.Sum256([]byte("b"))
	j, _ := json.Marshal(runnerapi.Job{Lease: l, BriefSHA256: hex.EncodeToString(sum[:])})
	j = append(j[:len(j)-1], []byte(`,"a_field_from_later":1}`)...)
	os.WriteFile(filepath.Join(in, "job.json"), j, 0o600)
	os.WriteFile(filepath.Join(in, "brief.md"), []byte("b"), 0o600)
	if _, _, err := readJob(in, l.Lease, 1); err != nil {
		t.Errorf("readJob: %v", err)
	}
}

// A file named with a setup-token's prefix: nothing of the tree is sent,
// and the error doesn't name the path.
func TestSubscriptionKeyShapedPath(t *testing.T) {
	h := subHarness(t, writes(map[string]string{"units/a/" + SetupTokenPrefix + "abc.txt": "x"}))
	l := testLease(1)
	l.By, l.Owner = "admin", "admin"
	l.Scope = runnerapi.ScopePersonal
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		if i == 0 {
			return 200, l
		}
		return 204, nil
	}
	h.srv.context = func(n int) (int, []byte) {
		return 200, contextTar(t, l, "b", map[string]string{"units/a/main.st": "old"})
	}
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		st := runnerapi.StatusWorking
		if b.Phase == runnerapi.PhaseWaiting {
			st = runnerapi.StatusEnded
		}
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: st, Deadline: time.Now().Add(time.Hour)}
	}
	h.run(t, func() bool { return len(h.srv.uploads) > 0 })
	res, files := readUpload(t, h.srv.uploads[0])
	if len(files) != 0 || res.Error == "" || strings.Contains(res.Error, SetupTokenPrefix) || strings.Contains(fmt.Sprint(res.Unsent), SetupTokenPrefix) {
		t.Errorf("result %+v files %v", res, files)
	}
}

// The model per kind of round: a round
// whose kind has an entry runs on that model and says so in result.json;
// the take still reports the default.
func TestModelPerKind(t *testing.T) {
	var got string
	h := newHarness(t, &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		got = job.Model
		return adapter.Result{}, nil
	}})
	h.runner.Models = map[string]string{runnerapi.KindFirst: "claude-sonnet-5-5", runnerapi.KindGate: "claude-haiku-5-5"}
	oneLease(t, h.srv, nil)
	var takeModel string
	take := h.srv.take
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		takeModel = b.Runner.Model
		return take(i, b)
	}
	if err := h.run(t, func() bool { return len(h.srv.uploads) > 0 }); err != nil {
		t.Fatal(err)
	}
	res, _ := readUpload(t, h.srv.uploads[0])
	if got != "claude-sonnet-5-5" || res.Model != "claude-sonnet-5-5" || takeModel != h.runner.Info.Model {
		t.Errorf("the agent ran %q, result says %q, take %q (default %q)", got, res.Model, takeModel, h.runner.Info.Model)
	}
	if m := (&Runner{Info: runnerapi.Runner{Model: "d"}, Models: map[string]string{"gate": "g"}}).modelFor(runnerapi.KindComment); m != "d" {
		t.Errorf("a kind with no entry runs %q", m)
	}
}

func TestCheckModels(t *testing.T) {
	priced := func(m string) error {
		if m != "claude-sonnet-5-5" {
			return errors.New("no price")
		}
		return nil
	}
	if err := CheckModels(map[string]string{"first": "claude-sonnet-5-5", "gate": "claude-sonnet-5-5"}, priced); err != nil {
		t.Errorf("good table: %v", err)
	}
	if err := CheckModels(nil, priced); err != nil {
		t.Errorf("no table: %v", err)
	}
	for what, m := range map[string]map[string]string{
		"unknown kind": {"screens": "claude-sonnet-5-5"},
		"revert":       {"revert": "claude-sonnet-5-5"},
		"unpriced":     {"gate": "claude-opus-5-5"},
	} {
		if err := CheckModels(m, priced); err == nil {
			t.Errorf("%s: accepted", what)
		}
	}
	// A name that isn't plain is refused whatever the mode accepts.
	any := func(string) error { return nil }
	for _, m := range []string{"claude sonnet", "", "a\nb", strings.Repeat("m", 65)} {
		if err := CheckModels(map[string]string{"first": m}, any); err == nil {
			t.Errorf("model %q accepted", m)
		}
	}
}
