package claude

import (
	"context"
	"crypto/x509"
	"errors"
	"github.com/joyautomation/cuttle/internal/budget"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter"
	"github.com/joyautomation/cuttle/internal/modelproxy"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// fakeRunner records the Spec and plays a script: it may call the model
// proxy through the Out forward's socket, then writes canned stdout.
type fakeRunner struct {
	mu     sync.Mutex
	spec   sandbox.Spec
	stdout string
	calls  int   // model calls to make through the forward first
	block  bool  // don't exit until stopped
	code   int   // exit code
	err    error // Wait's error
	dial   bool  // write "hello" through the forward first (no HTTP)
}

type fakeHandle struct {
	done    chan struct{}
	once    sync.Once
	code    int
	err     error
	stopped bool
}

func (h *fakeHandle) Wait() (int, error) { <-h.done; return h.code, h.err }
func (h *fakeHandle) Stop(time.Duration) error {
	h.once.Do(func() { h.stopped = true; h.code = 143; close(h.done) })
	return nil
}

func (f *fakeRunner) Start(ctx context.Context, spec sandbox.Spec) (sandbox.Handle, error) {
	f.mu.Lock()
	f.spec = spec
	f.mu.Unlock()
	h := &fakeHandle{done: make(chan struct{}), code: f.code, err: f.err}
	go func() {
		io.ReadAll(spec.Stdin)
		sock := spec.Forwards[0].Socket
		if f.dial {
			if c, err := net.Dial("unix", sock); err == nil {
				c.Write([]byte("hello"))
				time.Sleep(50 * time.Millisecond)
				c.Close()
			}
		}
		c := http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return net.Dial("unix", sock)
		}}}
		for i := 0; i < f.calls; i++ {
			resp, err := c.Post("http://127.0.0.1/v1/messages", "application/json", strings.NewReader(`{"model":"claude-opus-5-5","stream":true,"max_tokens":50000}`))
			if err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}
		io.WriteString(spec.Stdout, f.stdout)
		if f.block {
			<-h.done
			return
		}
		h.once.Do(func() { close(h.done) })
	}()
	return h, nil
}

// proxyFor returns a proxy whose stub upstream charges $1 a call (50K
// output tokens of Opus 5.5).
func proxyFor(t *testing.T) *modelproxy.Proxy {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-opus-5-5\",\"usage\":{\"input_tokens\":0,\"output_tokens\":0}}}\n\n")
		io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":50000}}\n\n")
		io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	t.Cleanup(up.Close)
	pool := x509.NewCertPool()
	pool.AddCert(up.Certificate())
	p, err := modelproxy.NewForTest("sk-ant-api03-k", up.URL, pool)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const stream = `{"type":"system","subtype":"init","tools":["Read"]}
{"type":"assistant","message":{"content":[{"type":"text","text":"Looking at sk-ant-api03-abcdefghijk now."},{"type":"tool_use","name":"Edit","input":{"file_path":"/work/units/a/main.st","old_string":"x"}}]}}
not json at all
{"type":"user","message":{"content":[{"type":"tool_result","content":"ok"}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"## Summary\nDone."}]}}
{"type":"result","subtype":"success","is_error":false,"result":"## Summary\nDone.","num_turns":3,"total_cost_usd":0.5}
`

func run(t *testing.T, f *fakeRunner, job adapter.Job) (adapter.Result, error, []adapter.Event) {
	t.Helper()
	c := New(f, proxyFor(t))
	c.Ledger = testLedger(t)
	c.Grace = 10 * time.Millisecond
	events := make(chan adapter.Event, 100)
	var got []adapter.Event
	done := make(chan struct{})
	go func() {
		for e := range events {
			got = append(got, e)
		}
		close(done)
	}()
	if job.Dir == "" {
		job.Dir = t.TempDir()
	}
	res, err := c.Run(context.Background(), job, events)
	close(events)
	<-done
	return res, err, got
}

func TestRunSpecAndStream(t *testing.T) {
	f := &fakeRunner{stdout: stream, calls: 1}
	cdir := t.TempDir()
	res, err, events := run(t, f, adapter.Job{Context: cdir, Brief: "the brief", Model: "claude-opus-5-5", BudgetUSD: 5})
	if err != nil {
		t.Fatal(err)
	}
	s := f.spec
	if s.Profile != sandbox.Agent || s.Dir != TreeDir || len(s.ReadWrite) != 1 || s.ReadWrite[0].Dst != TreeDir ||
		len(s.ReadOnly) != 1 || s.ReadOnly[0] != (sandbox.Bind{Src: cdir, Dst: ContextDir}) {
		t.Errorf("spec: %+v", s)
	}
	if len(s.Forwards) != 1 || s.Forwards[0].Dir != sandbox.Out || s.Forwards[0].Port != DefaultPort {
		t.Errorf("forwards: %+v", s.Forwards)
	}
	for _, a := range s.Argv {
		if strings.Contains(a, "the brief") {
			t.Errorf("the brief is in argv")
		}
	}
	for _, want := range []string{"--restricted", "--strict-mcp-config", "--no-session-persistence", "dontAsk", "stream-json", "claude-opus-5-5", "5.0000", "Bash(naut check:*)", ContextDir} {
		if !slices.Contains(s.Argv, want) {
			t.Errorf("argv has no %q: %v", want, s.Argv)
		}
	}
	if slices.Contains(s.Argv, "--bare") || slices.Contains(s.Argv, "--dangerously-skip-permissions") {
		t.Errorf("argv: %v", s.Argv)
	}
	if s.Env["ANTHROPIC_API_KEY"] != DummyKey || s.Env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:18443" || s.Env["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] != "1" ||
		// The proxy refuses non-streamed calls; the CLI's fallback to one
		// is off (TestLiveCLINoNonStreamFallback).
		s.Env["CLAUDE_CODE_DISABLE_NONSTREAMING_FALLBACK"] != "1" {
		t.Errorf("env: %v", s.Env)
	}
	// One $1 call through the proxy; the CLI's own $0.50 doesn't lower it.
	if res.CostUSD != 1 || res.Turns != 3 || res.Final != "## Summary\nDone." || res.OverBudget || res.TimedOut {
		t.Errorf("result: %+v", res)
	}
	var kinds []string
	for _, e := range events {
		kinds = append(kinds, e.Kind+":"+e.Text)
		if strings.Contains(e.Text, "abcdefghijk") {
			t.Errorf("a key-shaped string wasn't redacted: %q", e.Text)
		}
	}
	want := []string{"cost:1000000", "text:Looking at sk-ant-[redacted] now.", "tool:Edit /work/units/a/main.st", "text:not json at all", "text:## Summary\nDone."}
	if !slices.Equal(kinds, want) {
		t.Errorf("events:\n%q\nwant\n%q", kinds, want)
	}
}

func TestRunOverBudgetStops(t *testing.T) {
	f := &fakeRunner{calls: 3, block: true}
	res, err, _ := run(t, f, adapter.Job{BudgetUSD: 2, Model: "claude-opus-5-5"})
	if err != nil || !res.OverBudget || res.CostUSD != 2 {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestRunTimeout(t *testing.T) {
	f := &fakeRunner{block: true}
	res, err, _ := run(t, f, adapter.Job{BudgetUSD: 2, Timeout: 50 * time.Millisecond})
	if err != nil || !res.TimedOut {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestRunFailures(t *testing.T) {
	// No result line: a failure.
	if _, err, _ := run(t, &fakeRunner{stdout: `{"type":"assistant","message":{"content":[]}}` + "\n"}, adapter.Job{BudgetUSD: 2}); err == nil {
		t.Error("no result line passed")
	}
	// A non-zero exit.
	if _, err, _ := run(t, &fakeRunner{stdout: stream, code: 1}, adapter.Job{BudgetUSD: 2}); err == nil {
		t.Error("exit 1 passed")
	}
	// is_error.
	if _, err, _ := run(t, &fakeRunner{stdout: `{"type":"result","subtype":"error_during_execution","is_error":true}` + "\n"}, adapter.Job{BudgetUSD: 2}); err == nil {
		t.Error("is_error passed")
	}
	// The sandbox was killed (OOM): an error, not a clean round.
	_, err, _ := run(t, &fakeRunner{stdout: stream, code: 137, err: sandbox.ErrOOM}, adapter.Job{BudgetUSD: 2})
	if !errors.Is(err, sandbox.ErrOOM) {
		t.Errorf("OOM: %v", err)
	}
	// The CLI stopping at its own budget is over budget, not a failure.
	res, err, _ := run(t, &fakeRunner{stdout: `{"type":"result","subtype":"error_max_budget_usd","is_error":true,"total_cost_usd":2.1}` + "\n", code: 1}, adapter.Job{BudgetUSD: 2})
	if err != nil || !res.OverBudget || res.CostUSD != 2.1 {
		t.Errorf("CLI budget stop: %v %+v", err, res)
	}
}

func TestContextCancel(t *testing.T) {
	f := &fakeRunner{block: true}
	c := New(f, proxyFor(t))
	c.Ledger = testLedger(t)
	c.Grace = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	if _, err := c.Run(ctx, adapter.Job{Dir: t.TempDir(), BudgetUSD: 2}, make(chan adapter.Event, 10)); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}

func TestRedact(t *testing.T) {
	for in, want := range map[string]string{
		"key sk-ant-api03-AbC_d-123456 end": "key sk-ant-[redacted] end",
		"sk-ant-short":                      "sk-ant-short",
		"no key":                            "no key",
	} {
		if got := Redact(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// A run that times out while a response hangs after message_start is
// charged message_start's input and max_tokens of output: what it might
// have cost.
func TestTimeoutKeepsInFlightCost(t *testing.T) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-opus-5-5\",\"usage\":{\"input_tokens\":250000,\"output_tokens\":0}}}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer up.Close()
	pool := x509.NewCertPool()
	pool.AddCert(up.Certificate())
	px, _ := modelproxy.NewForTest("sk-ant-api03-k", up.URL, pool)
	f := &fakeRunner{calls: 1, block: true}
	c := New(f, px)
	c.Ledger = testLedger(t)
	c.Grace = time.Millisecond
	events := make(chan adapter.Event, 10)
	res, err := c.Run(context.Background(), adapter.Job{Dir: t.TempDir(), Timeout: 300 * time.Millisecond, BudgetUSD: 5}, events)
	close(events)
	// 250K input ($1) and 50K output ($1) of Opus 5.5.
	if err != nil || !res.TimedOut || res.CostUSD != 2 {
		t.Fatalf("%v %+v", err, res)
	}
	var costs []string
	for e := range events {
		if e.Kind == adapter.EventCost {
			costs = append(costs, e.Text)
		}
	}
	if len(costs) == 0 || costs[len(costs)-1] != "2000000" {
		t.Errorf("cost events: %v", costs)
	}
}

// A job without a budget is refused: there is no default.
func TestNoBudgetRefused(t *testing.T) {
	c := New(&fakeRunner{}, nil)
	if _, err := c.Run(context.Background(), adapter.Job{Dir: t.TempDir()}, make(chan adapter.Event, 4)); err == nil || !strings.Contains(err.Error(), "no budget") {
		t.Errorf("got %v", err)
	}
}

func testLedger(t *testing.T) *budget.Ledger {
	t.Helper()
	l, err := budget.Open(filepath.Join(t.TempDir(), "ledger.json"), 1000, nil)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// Without the day's ledger the adapter refuses to run.
func TestNilLedgerRefused(t *testing.T) {
	c := New(&fakeRunner{}, nil)
	if _, err := c.Run(context.Background(), adapter.Job{Dir: t.TempDir(), BudgetUSD: 2}, make(chan adapter.Event, 4)); err == nil || !strings.Contains(err.Error(), "ledger") {
		t.Errorf("got %v", err)
	}
}

// A model call made through the forward is charged to the adapter's
// ledger: the ledger reaches the proxy session.
func TestRunChargesTheLedger(t *testing.T) {
	c := New(&fakeRunner{stdout: stream, calls: 1}, proxyFor(t))
	c.Ledger = testLedger(t)
	c.Grace = 10 * time.Millisecond
	events := make(chan adapter.Event, 100)
	go func() {
		for range events {
		}
	}()
	if _, err := c.Run(context.Background(), adapter.Job{Dir: t.TempDir(), BudgetUSD: 5}, events); err != nil {
		t.Fatal(err)
	}
	if st := c.Ledger.Status(); st.SpentUSD <= 0 || c.Ledger.InFlight() != 0 {
		t.Errorf("the ledger saw nothing of the call: %+v", st)
	}
}

// endless is a Runner whose runs never end, whatever is done to them.
type endless struct{ *fakeRunner }

func (e endless) Start(ctx context.Context, sp sandbox.Spec) (sandbox.Handle, error) {
	e.fakeRunner.Start(ctx, sp)
	return e, nil
}
func (endless) Wait() (int, error)       { select {} }
func (endless) Stop(time.Duration) error { select {} }

// A round ends in time when its sandbox doesn't, and it is one that failed: nobody may take the
// tree, which the sandbox can still write to.
func TestASandboxThatNeverEnds(t *testing.T) {
	for what, c := range map[string]struct {
		calls   int
		timeout time.Duration
		cancel  bool
	}{"told to stop": {0, time.Hour, true}, "out of time": {0, 50 * time.Millisecond, false}, "over budget": {3, time.Hour, false}} {
		t.Run(what, func(t *testing.T) {
			a := New(endless{&fakeRunner{calls: c.calls, block: true}}, proxyFor(t))
			a.Ledger, a.Grace, a.stopLimit = testLedger(t), 10*time.Millisecond, 50*time.Millisecond
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.cancel {
				cancel()
			}
			type end struct {
				res adapter.Result
				err error
			}
			ended := make(chan end, 1)
			dir := t.TempDir()
			go func() {
				res, err := a.Run(ctx, adapter.Job{Dir: dir, BudgetUSD: 2, Timeout: c.timeout, Model: "claude-opus-5-5"}, make(chan adapter.Event, 100))
				ended <- end{res, err}
			}()
			select {
			case e := <-ended:
				if c.cancel && !errors.Is(e.err, context.Canceled) || !c.cancel && !errors.Is(e.err, sandbox.ErrLeft) || e.res.TimedOut || e.res.OverBudget {
					t.Errorf("%+v %v", e.res, e.err)
				}
			case <-time.After(time.Minute):
				t.Fatal("it doesn't end")
			}
		})
	}
}
