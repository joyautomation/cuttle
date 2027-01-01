package runner

// A bad link between the runner and Cuttle: clocks that are apart, transfers
// that go silent, connections that die, and a proxy's own answers.

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter"
	"github.com/joyautomation/cuttle/internal/budget"
	"github.com/joyautomation/cuttle/internal/runnerapi"
)

const day = 24 * time.Hour

func TestClockLocal(t *testing.T) {
	now := time.Now()
	span := time.Hour + runnerapi.DeadlineSlack
	date := func(d time.Duration) string { return now.Add(d).UTC().Format(http.TimeFormat) }
	for _, c := range []struct {
		name     string
		had      time.Duration // the difference seen before
		deadline time.Duration // Cuttle's, from this machine's now
		date     string
		want     time.Duration // from now
	}{
		{"the same clock", 0, time.Hour, date(0), time.Hour},
		{"near enough", 0, time.Hour, date(-3 * time.Second), time.Hour},
		{"Cuttle a day behind", 0, time.Hour - day, date(-day), time.Hour},
		{"Cuttle a day ahead", 0, time.Hour + day, date(day), time.Hour},
		{"Cuttle decades ahead", 0, time.Hour + 20000*day, date(20000 * day), time.Hour},
		{"put right since", day, time.Hour, date(0), time.Hour},
		{"just passed", 0, -30*time.Second + day, date(day), -30 * time.Second},
		{"no Date", 0, time.Hour - day, "", time.Hour - day},
		{"no Date, a difference seen before", -day, time.Hour - day, "", time.Hour},
		{"no date at all", 0, time.Hour - day, "yesterday", time.Hour - day},
		{"a Date of another clock, far before the deadline", 0, time.Hour, date(-day), time.Hour},
		{"a Date of another clock, far after it", 0, time.Hour, date(day), time.Hour},
		{"one of another clock after a good one", -day, time.Hour - day, date(5 * day), time.Hour},
	} {
		k := &clock{off: c.had, span: span}
		got := k.local(now.Add(c.deadline).Round(0), c.date, now).Sub(now)
		if (got - c.want).Abs() > 2*time.Second {
			t.Errorf("%s: %v from now, want %v", c.name, got, c.want)
		}
	}
	k := &clock{span: span}
	if d := k.local(time.Time{}, date(day), now); !d.IsZero() {
		t.Errorf("no deadline became %v", d)
	}
	// A clock that is off is put right during the round: the time left stays.
	d := (&clock{span: span}).local(now.Add(time.Hour-day).Round(0), date(-day), now)
	if d.String() == d.Round(0).String() {
		t.Error("the deadline hangs on this machine's wall clock")
	}
	k = &clock{}
	for _, off := range []time.Duration{-day, time.Hour + 30*time.Second} { // the second fits a round of no length
		if d := now.Add(time.Hour).Round(0); !k.local(d, date(off), now).Equal(d) {
			t.Errorf("a lease without a timeout: a Date %v off was believed", off)
		}
	}
}

// The owner is told of a clock that is off once, not at every take, and again
// when the difference changes or comes back.
func TestClockToldOnce(t *testing.T) {
	h := newHarness(t, writes(nil))
	k := &h.runner.Client.clock
	for i, c := range []struct {
		off  time.Duration
		want int // lines so far
	}{{30 * time.Second, 0}, {day, 1}, {day, 1}, {day + 2*time.Second, 1}, {2 * day, 2}, {0, 2}, {2 * day, 3}} {
		k.off = c.off
		h.runner.tellClock()
		if n := strings.Count(h.logs.String(), "this machine's clock is"); n != c.want {
			t.Fatalf("step %d (%v): told %d times, want %d", i, c.off, n, c.want)
		}
	}
}

// serveTest serves f until the test ends. Its requests' contexts end then too:
// a handler that leaves a body unread isn't told when the client goes.
func serveTest(t *testing.T, f http.HandlerFunc) *httptest.Server {
	t.Helper()
	over, end := context.WithCancel(context.Background())
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer context.AfterFunc(over, cancel)()
		f(w, r.WithContext(ctx))
	}))
	t.Cleanup(func() { end(); hs.Close() })
	return hs
}

// through puts wrap in front of h's server.
func (h *harness) through(t *testing.T, wrap http.HandlerFunc) {
	t.Helper()
	hs := serveTest(t, wrap)
	u, _ := url.Parse(hs.URL)
	h.runner.Client.Server = u
}

// apart gives h's server a clock that is off by off, in its Date headers and
// its deadlines, and one lease.
func (h *harness) apart(t *testing.T, off, left time.Duration, withDate bool) {
	t.Helper()
	oneLease(t, h.srv, map[string]string{"b.st": "b"})
	take := h.srv.take
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		st, v := take(i, b)
		if l, ok := v.(runnerapi.Lease); ok {
			l.Deadline = time.Now().Add(off + left)
			v = l
		}
		return st, v
	}
	end := time.Now().Add(off + left)
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		a := runnerapi.HeartbeatAnswer{Round: b.Round, Status: runnerapi.StatusWorking, Deadline: end}
		if b.Phase == runnerapi.PhaseWaiting {
			a.Status, a.Deadline = runnerapi.StatusEnded, time.Time{}
		}
		return 200, a
	}
	h.through(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Date"] = nil
		if withDate {
			w.Header().Set("Date", time.Now().Add(off).UTC().Format(http.TimeFormat))
		}
		h.srv.ServeHTTP(w, r)
	})
}

// The clocks are a day and more apart, either way: the round runs to its end,
// the owner is told once, and the day's budget still goes by this machine's day.
func TestClocksFarApart(t *testing.T) {
	t.Parallel()
	for name, off := range map[string]time.Duration{"ahead of": -26 * time.Hour, "behind": 26 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, writes(map[string]string{"a.st": "a"}))
			h.apart(t, off, 55*time.Second, true)
			if err := h.run(t, func() bool { return h.logged("ended") }); err != nil {
				t.Fatal(err)
			}
			h.check(t)
			if len(h.srv.uploads) != 1 || len(h.srv.releases) != 0 {
				t.Fatalf("uploads %d releases %+v; log:\n%s", len(h.srv.uploads), h.srv.releases, h.logs)
			}
			if n := strings.Count(h.logs.String(), "clock is 26h0m"); n != 1 || !strings.Contains(h.logs.String(), name+" Cuttle's") {
				t.Errorf("told %d times:\n%s", n, h.logs)
			}
			// newHarness's ledger has the real clock.
			today, yesterday := time.Now().UTC().Format(time.DateOnly), time.Now().UTC().Add(-time.Minute).Format(time.DateOnly)
			for _, b := range h.srv.heartbeats {
				if b.Budget == nil || b.Budget.Day != today && b.Budget.Day != yesterday {
					t.Fatalf("the budget's day: %+v", b.Budget)
				}
			}
		})
	}
}

// The deadline still stops an agent when the clocks are apart.
func TestDeadlineHoldsWithClocksApart(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		<-ctx.Done()
		return adapter.Result{}, ctx.Err()
	}})
	h.apart(t, 26*time.Hour, 2*time.Second, true)
	if err := h.run(t, func() bool { return len(h.srv.releases) == 1 }); err != nil {
		t.Fatal(err)
	}
	if !h.srv.releases[0].Started || len(h.srv.uploads) != 0 {
		t.Errorf("releases %+v uploads %d", h.srv.releases, len(h.srv.uploads))
	}
}

// Without a Date there is nothing to correct by: a runner whose clock is far
// ahead finds each deadline passed before it starts, and stops after three
// such rounds rather than go through the queue.
func TestDeadlinePassedBeforeTheAgent(t *testing.T) {
	ran := false
	h := newHarness(t, &funcAdapter{run: func(context.Context, adapter.Job, chan<- adapter.Event) (adapter.Result, error) {
		ran = true
		return adapter.Result{}, nil
	}})
	h.apart(t, -26*time.Hour, 55*time.Second, false)
	take := h.srv.take
	h.srv.take = func(_ int, b runnerapi.TakeBody) (int, any) { return take(0, b) }
	var stop *ErrStopTaking
	if err := h.run(t, func() bool { return false }); !errors.As(err, &stop) || !strings.Contains(stop.Why, "deadline passed before the agent started") {
		t.Fatalf("got %v", err)
	}
	h.check(t)
	if ran || len(h.srv.releases) != unstartedMax || h.srv.releases[0].Started {
		t.Errorf("ran %v, releases %+v", ran, h.srv.releases)
	}
}

// A deadline that has passed ends the round's context before roundCtx returns,
// and not when its goroutine gets a turn: the agent could have started by then.
func TestDeadlinePassedEndsTheRoundAtOnce(t *testing.T) {
	for range 100 {
		l := &lease{ctx: t.Context(), deadline: time.Now().Add(-time.Second), changed: make(chan struct{})}
		ctx, done := l.roundCtx()
		err := context.Cause(ctx)
		done()
		if !errors.Is(err, errDeadline) {
			t.Fatalf("got %v", err)
		}
	}
}

// The deadline passes after the fetch and before the agent: it isn't started.
func TestDeadlinePassesDuringTheUnpack(t *testing.T) {
	t.Parallel()
	var ran, fetched atomic.Bool
	h := newHarness(t, &funcAdapter{run: func(context.Context, adapter.Job, chan<- adapter.Event) (adapter.Result, error) {
		ran.Store(true)
		return adapter.Result{}, nil
	}})
	l := testLease(1)
	l.Deadline = time.Now().Add(time.Second)
	led, err := budget.Open(filepath.Join(t.TempDir(), "ledger.json"), 50, func() time.Time {
		if fetched.Load() {
			time.Sleep(time.Until(l.Deadline) + 200*time.Millisecond)
		}
		return time.Now()
	})
	if err != nil {
		t.Fatal(err)
	}
	h.runner.Ledger = led
	h.srv.take = func(i int, b runnerapi.TakeBody) (int, any) {
		if i == 0 {
			return 200, l
		}
		return 204, nil
	}
	h.srv.context = func(n int) (int, []byte) {
		fetched.Store(true)
		return 200, contextTar(t, l, "b", map[string]string{"x": "y"})
	}
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) { return http.StatusBadGateway, nil }
	if err := h.run(t, func() bool { return len(h.srv.releases) == 1 }); err != nil {
		t.Fatal(err)
	}
	if ran.Load() || h.srv.releases[0].Started {
		t.Errorf("ran %v, releases %+v", ran.Load(), h.srv.releases)
	}
}

// silentClient is a client with a short patience for a server that runs f.
func silentClient(t *testing.T, idle time.Duration, f http.HandlerFunc) *Client {
	t.Helper()
	hs := serveTest(t, f)
	u, _ := url.Parse(hs.URL)
	c := NewClient(u, testToken, nil)
	c.Idle = idle
	return c
}

func bigFile(t *testing.T, mb int) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "upload")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := io.CopyN(f, rand.Reader, int64(mb)<<20); err != nil {
		t.Fatal(err)
	}
	return p
}

// inTime runs a call that must give up long before the test would.
func inTime(t *testing.T, call func(ctx context.Context) error) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := call(ctx)
	if ctx.Err() != nil {
		t.Fatalf("it didn't give up: %v", err)
	}
	return err
}

const testLeaseID = "l-abcdefghijklmnopqrstuvwxyz"

// A transfer that goes silent, wherever it does, is a network error: it is
// tried again.
func TestSilentTransferGivenUp(t *testing.T) {
	big := bigFile(t, 24) // more than the systems on both ends hold
	for name, f := range map[string]http.HandlerFunc{
		"no answer": func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
		"context half way": func(w http.ResponseWriter, r *http.Request) {
			w.Write(make([]byte, 64<<10))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		},
		"upload half way": func(w http.ResponseWriter, r *http.Request) {
			io.ReadFull(r.Body, make([]byte, 64<<10))
			<-r.Context().Done()
		},
		"upload's answer": func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		},
		"upload's answer half way": func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, `{"status":`)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := silentClient(t, 500*time.Millisecond, f)
			if !strings.HasPrefix(name, "upload") {
				err := inTime(t, func(ctx context.Context) error {
					return c.Context(ctx, testLeaseID, 1, filepath.Join(t.TempDir(), "context.tar"))
				})
				if !IsNet(err) || !strings.Contains(err.Error(), "nothing moved") {
					t.Errorf("context: %v", err)
				}
			}
			if !strings.HasPrefix(name, "context") {
				err := inTime(t, func(ctx context.Context) error { return c.Upload(ctx, testLeaseID, 1, big, true) })
				if !IsNet(err) {
					t.Errorf("upload: %v", err)
				}
			}
		})
	}
}

// A slow transfer that keeps moving is left alone, though it takes much
// longer than a silent one may.
func TestSlowTransferLeftAlone(t *testing.T) {
	t.Parallel()
	const idle = 1500 * time.Millisecond
	big := bigFile(t, 32)
	c := silentClient(t, idle, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			for range 30 {
				w.Write(make([]byte, 1<<10))
				w.(http.Flusher).Flush()
				time.Sleep(100 * time.Millisecond)
			}
			return
		}
		for {
			if _, err := io.CopyN(io.Discard, r.Body, 1<<20); err != nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		writeJSON(w, 200, runnerapi.UploadAnswer{Status: runnerapi.UploadAccepted})
	})
	for name, call := range map[string]func(ctx context.Context) error{
		"upload": func(ctx context.Context) error { return c.Upload(ctx, testLeaseID, 1, big, true) },
		"context": func(ctx context.Context) error {
			return c.Context(ctx, testLeaseID, 1, filepath.Join(t.TempDir(), "c"))
		},
	} {
		start := time.Now()
		if err := inTime(t, call); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if took := time.Since(start); took < 3*idle/2 {
			t.Errorf("%s took only %v: the test shows nothing", name, took)
		}
	}
}

// The last of an upload leaves the system's buffer long after the runner has
// handed it over. On a slow link that is no silence either.
func TestSlowEndOfAnUpload(t *testing.T) {
	t.Parallel()
	const idle = 1500 * time.Millisecond
	hs := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for {
			if _, err := io.CopyN(io.Discard, r.Body, 32<<10); err != nil {
				break
			}
			time.Sleep(40 * time.Millisecond)
		}
		writeJSON(w, 200, runnerapi.UploadAnswer{Status: runnerapi.UploadAccepted})
	}))
	// What this end holds has left the runner's: it must be little.
	hs.Config.ConnState = func(c net.Conn, s http.ConnState) {
		if s == http.StateNew {
			c.(*net.TCPConn).SetReadBuffer(32 << 10)
		}
	}
	hs.Start()
	t.Cleanup(hs.Close)
	u, _ := url.Parse(hs.URL)
	c := NewClient(u, testToken, nil)
	c.Idle = idle
	big := bigFile(t, 4)
	if err := inTime(t, func(ctx context.Context) error { return c.Upload(ctx, testLeaseID, 1, big, true) }); err != nil {
		t.Error(err)
	}
}

// A disk that is slow to take a context is not a silent link.
func TestSlowDiskIsNotSilence(t *testing.T) {
	t.Parallel()
	const idle = 300 * time.Millisecond
	body := make([]byte, 1<<20) // more than a pipe holds
	c := silentClient(t, idle, func(w http.ResponseWriter, r *http.Request) { w.Write(body) })
	dst := filepath.Join(t.TempDir(), "context.tar")
	if err := syscall.Mkfifo(dst, 0o600); err != nil {
		t.Fatal(err)
	}
	got := make(chan int64, 1)
	go func() {
		time.Sleep(3 * idle) // the open waits for a reader
		f, err := os.Open(dst)
		if err != nil {
			got <- -1
			return
		}
		defer f.Close()
		time.Sleep(3 * idle) // and the write for the pipe to empty
		n, _ := io.Copy(io.Discard, f)
		got <- n
	}()
	if err := inTime(t, func(ctx context.Context) error { return c.Context(ctx, testLeaseID, 1, dst) }); err != nil {
		t.Error(err)
	}
	if n := <-got; n != int64(len(body)) {
		t.Errorf("%d bytes, want %d", n, len(body))
	}
}

// The end of the round's deadline is no silence: it isn't tried again.
func TestDeadlineIsNotSilence(t *testing.T) {
	c := silentClient(t, 10*time.Second, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, cancel := context.WithCancelCause(context.Background())
	time.AfterFunc(100*time.Millisecond, func() { cancel(errDeadline) })
	if err := c.Upload(ctx, testLeaseID, 1, bigFile(t, 1), true); err == nil || IsNet(err) {
		t.Errorf("got %v", err)
	}
}

// A round goes on when its fetch and its upload each go silent once.
func TestRoundThroughSilence(t *testing.T) {
	t.Parallel()
	h := newHarness(t, writes(map[string]string{"a.st": "a"}))
	oneLease(t, h.srv, map[string]string{"b.st": "b"})
	h.runner.Client.Idle = 300 * time.Millisecond
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		st := runnerapi.StatusWorking
		if b.Phase == runnerapi.PhaseWaiting {
			st = runnerapi.StatusEnded
		}
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: st, Deadline: time.Now().Add(time.Hour)}
	}
	var gets, puts atomic.Int32
	h.through(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && gets.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		if r.Method == http.MethodPut && puts.Add(1) == 1 {
			io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			return
		}
		h.srv.ServeHTTP(w, r)
	})
	if err := h.run(t, func() bool { return h.logged("ended") }); err != nil {
		t.Fatal(err)
	}
	h.check(t)
	if len(h.srv.uploads) != 1 || len(h.srv.releases) != 0 || gets.Load() != 2 || puts.Load() != 2 {
		t.Errorf("uploads %d releases %+v gets %d puts %d", len(h.srv.uploads), h.srv.releases, gets.Load(), puts.Load())
	}
}

// relay is a TCP relay whose open connections can go silent while new ones
// work, as after a change of network or a restarted proxy.
type relay struct {
	mu   sync.Mutex
	dead []*atomic.Bool
}

func (r *relay) serve(t *testing.T, target string) *url.URL {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", target)
			if err != nil {
				in.Close()
				continue
			}
			dead := &atomic.Bool{}
			r.mu.Lock()
			r.dead = append(r.dead, dead)
			r.mu.Unlock()
			pass := func(dst, src net.Conn) {
				defer dst.Close()
				defer src.Close()
				buf := make([]byte, 32<<10)
				for {
					n, err := src.Read(buf)
					if err != nil {
						return
					}
					if !dead.Load() {
						dst.Write(buf[:n])
					}
				}
			}
			go pass(out, in)
			go pass(in, out)
		}
	}()
	return &url.URL{Scheme: "http", Host: ln.Addr().String()}
}

// silence ends all traffic on the connections open now, and says how many.
func (r *relay) silence() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.dead {
		d.Store(true)
	}
	return len(r.dead)
}

// Every connection kept open has gone silent: one call finds out, and the
// next one gets through, or a lease would lapse while each was tried in turn.
func TestOneCallFindsTheLinkDead(t *testing.T) {
	t.Parallel()
	var wait sync.WaitGroup
	wait.Add(2)
	var both atomic.Bool
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !both.Load() {
			wait.Done()
			wait.Wait()
		}
		writeJSON(w, 200, runnerapi.HeartbeatAnswer{Round: 1, Status: runnerapi.StatusWorking})
	}))
	defer hs.Close()
	rl := &relay{}
	c := NewClient(rl.serve(t, strings.TrimPrefix(hs.URL, "http://")), testToken, nil)
	beat := func(d time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		_, err := c.Heartbeat(ctx, testLeaseID, runnerapi.HeartbeatBody{Round: 1, Phase: runnerapi.PhaseRunning})
		return err
	}
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- beat(10 * time.Second) }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	both.Store(true)
	time.Sleep(50 * time.Millisecond) // both are back among the idle ones
	if n := rl.silence(); n != 2 {
		t.Fatalf("%d connections, want 2", n)
	}
	if err := beat(300 * time.Millisecond); !IsNet(err) {
		t.Fatalf("on a dead connection: %v", err)
	}
	if err := beat(3 * time.Second); err != nil {
		t.Errorf("the call after it: %v", err)
	}
}

// A proxy's own 408, 429 or 5xx is tried again, on every call.
func TestProxyAnswersTriedAgain(t *testing.T) {
	t.Parallel()
	for _, st := range []int{408, 429, 502, 503, 504} {
		h := newHarness(t, writes(map[string]string{"a.st": "a"}))
		oneLease(t, h.srv, map[string]string{"b.st": "b"})
		h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
			s := runnerapi.StatusWorking
			if b.Phase == runnerapi.PhaseWaiting {
				s = runnerapi.StatusEnded
			}
			return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: s, Deadline: time.Now().Add(time.Hour)}
		}
		var mu sync.Mutex
		seen := map[string]bool{}
		h.through(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			first := !seen[r.URL.Path]
			seen[r.URL.Path] = true
			mu.Unlock()
			if first && !strings.HasSuffix(r.URL.Path, "/events") {
				http.Error(w, "the proxy's own page", st)
				return
			}
			h.srv.ServeHTTP(w, r)
		})
		if err := h.run(t, func() bool { return h.logged("ended") }); err != nil {
			t.Fatalf("%d: %v", st, err)
		}
		if len(h.srv.uploads) != 1 || len(h.srv.releases) != 0 {
			t.Errorf("%d: uploads %d releases %+v", st, len(h.srv.uploads), h.srv.releases)
		}
	}
}

// refusing puts something in front of h's server that answers the i-th
// upload with status(i), or passes it on for 0. It counts the uploads.
func (h *harness) refusing(t *testing.T, status func(i int) int) *atomic.Int32 {
	t.Helper()
	oneLease(t, h.srv, map[string]string{"b.st": "b"})
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		s := runnerapi.StatusWorking
		if b.Phase == runnerapi.PhaseWaiting {
			s = runnerapi.StatusEnded
		}
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: s, Deadline: time.Now().Add(time.Hour)}
	}
	puts := &atomic.Int32{}
	h.through(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			if st := status(int(puts.Add(1))); st != 0 {
				w.Header().Set("Location", "/sign-in")
				http.Error(w, "the proxy's own page", st)
				return
			}
		}
		h.srv.ServeHTTP(w, r)
	})
	return puts
}

// Something in between refuses the upload once, as while a proxy reloads: the
// round is saved all the same, and the runner goes on.
func TestUploadRefusedOnce(t *testing.T) {
	t.Parallel()
	if d := (Times{}).withDefaults().RefusedFor; d != 2*time.Minute {
		t.Errorf("refusals are waited out for %v", d)
	}
	for _, st := range []int{302, 401, 403, 404, 507} {
		h := newHarness(t, writes(map[string]string{"a.st": "a"}))
		puts := h.refusing(t, func(i int) int {
			if i == 1 {
				return st
			}
			return 0
		})
		if err := h.run(t, func() bool { return h.logged("ended") && len(h.srv.takes) > 1 }); err != nil {
			t.Fatalf("%d: %v", st, err)
		}
		if len(h.srv.uploads) != 1 || len(h.srv.releases) != 0 || puts.Load() != 2 {
			t.Errorf("%d: %d uploads of %d, releases %+v", st, len(h.srv.uploads), puts.Load(), h.srv.releases)
		}
	}
}

// Only refusals on end count toward giving up: a link that fails in between
// says that things are changing.
func TestUploadRefusedNowAndThen(t *testing.T) {
	t.Parallel()
	h := newHarness(t, writes(map[string]string{"a.st": "a"}))
	h.runner.Times.RefusedFor = 30 * time.Millisecond
	h.runner.Times.BackoffLo, h.runner.Times.BackoffHi = 40*time.Millisecond, 40*time.Millisecond
	h.refusing(t, func(i int) int {
		switch {
		case i > 6:
			return 0
		case i%2 == 1:
			return 403
		}
		return 502
	})
	if err := h.run(t, func() bool { return h.logged("ended") }); err != nil {
		t.Fatal(err)
	}
	if len(h.srv.uploads) != 1 || len(h.srv.releases) != 0 {
		t.Errorf("%d uploads, releases %+v", len(h.srv.uploads), h.srv.releases)
	}
}

// The deadline comes before the refusals have lasted long enough: the round is
// given back for what refused it, and the runner stops.
func TestUploadRefusedUntilTheDeadline(t *testing.T) {
	t.Parallel()
	h := newHarness(t, writes(map[string]string{"a.st": "a"}))
	puts := h.refusing(t, func(int) int { return 403 })
	end := time.Now().Add(1500 * time.Millisecond)
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: runnerapi.StatusWorking, Deadline: end}
	}
	var stop *ErrStopTaking
	if err := h.run(t, func() bool { return false }); !errors.As(err, &stop) || !strings.Contains(stop.Why, "403 Forbidden") {
		t.Fatalf("got %v", err)
	}
	if len(h.srv.releases) != 1 || !h.srv.releases[0].Started || puts.Load() < 2 || len(h.srv.takes) != 1 {
		t.Errorf("releases %+v, %d uploads, %d takes", h.srv.releases, puts.Load(), len(h.srv.takes))
	}
}

// The deadline passes while an upload is under way, and not in the wait between two:
// the round is given back all the same, at once. After a refusal the runner stops, too.
func TestDeadlinePassesDuringAnUpload(t *testing.T) {
	for _, refusals := range []int{0, 1} {
		t.Run(fmt.Sprintf("%d refused before", refusals), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, writes(map[string]string{"a.st": "a"}))
			oneLease(t, h.srv, map[string]string{"b.st": "b"})
			var end atomic.Int64 // the deadline, once an upload is under way
			h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
				dl := time.Now().Add(time.Hour)
				if e := end.Load(); e != 0 {
					dl = time.Unix(0, e)
				}
				return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: runnerapi.StatusWorking, Deadline: dl}
			}
			var puts atomic.Int32
			h.through(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut {
					h.srv.ServeHTTP(w, r)
					return
				}
				if int(puts.Add(1)) <= refusals {
					http.Error(w, "the proxy's own page", http.StatusForbidden)
					return
				}
				io.Copy(io.Discard, r.Body)
				end.CompareAndSwap(0, time.Now().Add(200*time.Millisecond).UnixNano())
				<-r.Context().Done()
			})
			err := h.run(t, func() bool { return refusals == 0 && len(h.srv.releases) > 0 })
			var stop *ErrStopTaking
			if errors.As(err, &stop) != (refusals > 0) || stop != nil && !strings.Contains(stop.Why, "403 Forbidden") {
				t.Errorf("got %v", err)
			}
			if len(h.srv.releases) != 1 || !h.srv.releases[0].Started || int(puts.Load()) != refusals+1 {
				t.Errorf("releases %+v, %d uploads", h.srv.releases, puts.Load())
			}
		})
	}
}

// answered runs hook on the at-th upload's (or method's) error answer: it has arrived, and
// the runner has not acted on it yet. The answer is the runner's once hook
// returns, which is after hook's round has ended.
type answered struct {
	next   http.RoundTripper
	method string // of the calls counted; PUT when empty
	at     int32
	n      atomic.Int32
	hook   func()
}

func (a *answered) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := a.next.RoundTrip(r)
	if err == nil && r.Method == cmp.Or(a.method, http.MethodPut) && a.n.Add(1) == a.at {
		resp.Body = &heldBody{resp.Body, func() { a.hook(); <-r.Context().Done() }}
	}
	return resp, err
}

type heldBody struct {
	io.ReadCloser
	hold func()
}

func (b *heldBody) Close() error { b.hold(); return b.ReadCloser.Close() }

// The round ends between the answer to an upload and the runner's look at it.
// A proxy's refusal then says nothing: the round ends for what ended it, and
// the runner stops only for a refusal from before. Cuttle's own answer stands.
func TestRoundEndsAsTheUploadIsAnswered(t *testing.T) {
	for _, c := range []struct {
		name   string
		at     int              // the upload whose answer the round ends on
		by     string           // what ends it
		own    string           // the code of Cuttle's own answer; a proxy's 403 when empty
		ownAt  int              // the first upload Cuttle answers; 0: all of them
		reason runnerapi.Reason // of the lease_lost; expired when empty
		stop   bool             // the runner stops
		why    string           // the release's reason; none when empty
		log    string
	}{
		{name: "a refusal, then the deadline", at: 2, by: "deadline", stop: true, why: "403 Forbidden"},
		{name: "the first refusal", at: 1, by: "deadline", why: errDeadline.Error(), log: "passed its deadline"},
		{name: "Cuttle's own answer", at: 1, by: "deadline", own: runnerapi.CodeAlreadyUploaded, log: "refused for good"},
		{name: "Cuttle ends the round, after a refusal", at: 2, by: "deadline", own: runnerapi.CodeBadUpload, ownAt: 2, log: "refused for good"},
		{name: "Cuttle takes the upload, after a refusal", at: 2, by: "deadline", own: "ok", ownAt: 2, log: "uploaded"},
		{name: "the lease is lost", at: 2, by: "lost", log: "lost (expired); the round is discarded"},
		// Cuttle's clock can be ahead: it says that the deadline passed
		// before the runner's own timer does.
		{name: "a refusal, then Cuttle says the deadline passed", at: 2, by: "lost", reason: runnerapi.ReasonDeadline, stop: true},
		{name: "the first refusal, and Cuttle says the deadline passed", at: 1, by: "lost", reason: runnerapi.ReasonDeadline, log: "lost (deadline); the round is discarded"},
		{name: "a refusal, then Cuttle's own lease_lost", at: 2, by: "lost", own: runnerapi.CodeLeaseLost, ownAt: 2, reason: runnerapi.ReasonDeadline, log: "lost (deadline); the round is discarded"},
		{name: "the runner is stopped", at: 2, by: "shutdown", why: errShutdown.Error()},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, writes(map[string]string{"a.st": "a"}))
			oneLease(t, h.srv, map[string]string{"b.st": "b"})
			var end atomic.Int64 // the deadline, once it is near
			var lost, stopped atomic.Bool
			h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
				if lost.Load() {
					return apiErr(runnerapi.CodeLeaseLost, func(e *runnerapi.Error) { e.Reason = cmp.Or(c.reason, "expired") })
				}
				a := runnerapi.HeartbeatAnswer{Round: b.Round, Status: runnerapi.StatusWorking, Deadline: time.Now().Add(time.Hour)}
				if e := end.Load(); e != 0 {
					a.Deadline = time.Unix(0, e)
				}
				if b.Phase == runnerapi.PhaseWaiting {
					a.Status = runnerapi.StatusEnded
				}
				return 200, a
			}
			var puts atomic.Int32
			h.through(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method != http.MethodPut:
					h.srv.ServeHTTP(w, r)
				case c.own != "" && int(puts.Add(1)) >= c.ownAt:
					if c.own == "ok" {
						h.srv.ServeHTTP(w, r)
						return
					}
					st, v := apiErr(c.own, func(e *runnerapi.Error) {
						switch c.own {
						case runnerapi.CodeBadUpload:
							e.RoundEnded = true
						case runnerapi.CodeLeaseLost:
							e.Reason = c.reason
						}
					})
					writeJSON(w, st, v)
				default:
					http.Error(w, "the proxy's own page", http.StatusForbidden)
				}
			})
			up := &answered{next: h.runner.Client.HTTP.Transport, at: int32(c.at), hook: func() {
				switch c.by {
				case "deadline":
					end.Store(time.Now().Add(100 * time.Millisecond).UnixNano())
				case "lost":
					lost.Store(true)
				case "shutdown":
					stopped.Store(true)
				}
			}}
			h.runner.Client.HTTP.Transport = up
			err := h.run(t, func() bool {
				return stopped.Load() || len(h.srv.takes) > 1 && (c.log == "" || h.logged(c.log))
			})
			var stop *ErrStopTaking
			if errors.As(err, &stop) != c.stop || !c.stop && err != nil {
				t.Errorf("got %v", err)
			}
			switch {
			case c.why == "":
				if len(h.srv.releases) != 0 {
					t.Errorf("releases %+v", h.srv.releases)
				}
			case len(h.srv.releases) != 1 || !h.srv.releases[0].Started || !strings.Contains(h.srv.releases[0].Reason, c.why):
				t.Errorf("releases %+v, want one for %q", h.srv.releases, c.why)
			}
			if int(up.n.Load()) != c.at || c.log != "" && !h.logged(c.log) {
				t.Errorf("%d uploads; log:\n%s", up.n.Load(), h.logs.String())
			}
		})
	}
}

// Something in between refuses the upload for good: the round is given back
// as started, once, and the runner stops before it pays for another. A 413
// is for good at once.
func TestUploadRefusedOnTheWay(t *testing.T) {
	for st, want := range map[int]string{413: "refuses uploads of this size", 302: "302 Found", 401: "401 Unauthorized",
		403: "403 Forbidden", 404: "404 Not Found", 507: "507 Insufficient Storage"} {
		h := newHarness(t, writes(map[string]string{"a.st": "a"}))
		h.runner.Times.RefusedFor = 100 * time.Millisecond
		oneLease(t, h.srv, map[string]string{"b.st": "b"})
		var puts atomic.Int32
		h.through(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut {
				puts.Add(1)
				http.Error(w, "the proxy's own page", st)
				return
			}
			h.srv.ServeHTTP(w, r)
		})
		var stop *ErrStopTaking
		if err := h.run(t, func() bool { return false }); !errors.As(err, &stop) || !strings.Contains(stop.Why, want) {
			t.Fatalf("%d: %v", st, err)
		}
		h.check(t)
		if len(h.srv.releases) != 1 || !h.srv.releases[0].Started || !strings.Contains(h.srv.releases[0].Reason, want) {
			t.Errorf("%d: releases %+v", st, h.srv.releases)
		}
		if (puts.Load() == 1) != (st == 413) || len(h.srv.takes) != 1 {
			t.Errorf("%d: %d uploads, %d takes", st, puts.Load(), len(h.srv.takes))
		}
	}
}

// untilStopped is an agent that runs until it is stopped, and says when.
func untilStopped(at *atomic.Int64) *funcAdapter {
	return &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
		<-ctx.Done()
		at.Store(time.Now().UnixNano())
		return adapter.Result{}, ctx.Err()
	}}
}

// beats puts something in front of h's server that answers the i-th heartbeat
// with answer(i), or passes it on for 0.
func (h *harness) beats(t *testing.T, answer func(i int) int) *atomic.Int32 {
	t.Helper()
	oneLease(t, h.srv, map[string]string{"b.st": "b"})
	n := &atomic.Int32{}
	h.through(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/heartbeat") {
			if st := answer(int(n.Add(1))); st != 0 {
				http.Error(w, "the proxy's own page", st)
				return
			}
		}
		h.srv.ServeHTTP(w, r)
	})
	return n
}

// Something in between refuses a few heartbeats, as while a proxy reloads: the
// agent works on and the round is saved.
func TestHeartbeatRefusedOnTheWay(t *testing.T) {
	t.Parallel()
	for _, st := range []int{302, 401, 403, 404, 413, 507} {
		var h *harness
		var n *atomic.Int32
		h = newHarness(t, &funcAdapter{run: func(ctx context.Context, job adapter.Job, ev chan<- adapter.Event) (adapter.Result, error) {
			for n.Load() < 5 && ctx.Err() == nil {
				time.Sleep(time.Millisecond)
			}
			return adapter.Result{Final: "ok"}, ctx.Err()
		}})
		n = h.beats(t, func(i int) int {
			if i <= 3 {
				return st
			}
			return 0
		})
		h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
			s := runnerapi.StatusWorking
			if b.Phase == runnerapi.PhaseWaiting {
				s = runnerapi.StatusEnded
			}
			return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: s, Deadline: time.Now().Add(time.Hour)}
		}
		if err := h.run(t, func() bool { return h.logged("ended") }); err != nil {
			t.Fatalf("%d: %v", st, err)
		}
		if len(h.srv.uploads) != 1 || len(h.srv.releases) != 0 || h.logged(" lost (") {
			t.Errorf("%d: %d uploads, releases %+v; log:\n%s", st, len(h.srv.uploads), h.srv.releases, h.logs)
		}
	}
}

// Every heartbeat after a good one is refused in between: Cuttle lets the
// lease lapse then, and the agent is stopped by that time, not at the round's
// deadline. A refusal is no good heartbeat.
func TestHeartbeatsRefusedUntilTheLeaseLapses(t *testing.T) {
	t.Parallel()
	if d := (Times{}).withDefaults().LeaseTTL; d != runnerapi.LeaseTTL {
		t.Errorf("a lease is taken to last %v", d)
	}
	var stopped, good atomic.Int64
	h := newHarness(t, untilStopped(&stopped))
	const ttl = 500 * time.Millisecond
	h.runner.Times.LeaseTTL = ttl
	// Tries come 30 and 330 ms after the last good one; the next would come at
	// 930 ms, but the wait for it is cut at the lapse.
	h.runner.Times.BackoffLo, h.runner.Times.BackoffHi = 300*time.Millisecond, 10*time.Second
	h.beats(t, func(i int) int {
		if i <= 12 { // past one ttl after the take
			time.Sleep(50 * time.Millisecond)
			good.Store(time.Now().UnixNano())
			return 0
		}
		return 403
	})
	if err := h.run(t, func() bool { return h.logged(" lost (") }); err != nil {
		t.Fatal(err)
	}
	if after := time.Duration(stopped.Load() - good.Load()); after < ttl-100*time.Millisecond || after > ttl+250*time.Millisecond {
		t.Errorf("the agent stopped %v after the last good heartbeat; the lease lasts %v", after, ttl)
	}
	if len(h.srv.uploads) != 0 || !h.logged("refused the heartbeats until the lease lapsed; the last: 403 Forbidden") {
		t.Errorf("%d uploads; log:\n%s", len(h.srv.uploads), h.logs)
	}
}

// Cuttle ended the lease while something in between refused the heartbeats:
// the first one that gets through stops the agent.
func TestLeaseEndedBehindRefusedHeartbeats(t *testing.T) {
	t.Parallel()
	var stopped atomic.Int64
	h := newHarness(t, untilStopped(&stopped))
	// No heartbeat before the one the agent's start asks for: refused earlier, there is no agent to stop.
	h.runner.Times.Heartbeat = time.Hour
	n := h.beats(t, func(i int) int {
		if i <= 3 {
			return 404
		}
		return 0
	})
	h.srv.heartbeat = func(runnerapi.HeartbeatBody) (int, any) {
		return apiErr(runnerapi.CodeLeaseLost, func(e *runnerapi.Error) { e.Reason = runnerapi.ReasonLapsed })
	}
	if err := h.run(t, func() bool { return h.logged(" lost (") }); err != nil {
		t.Fatal(err)
	}
	if stopped.Load() == 0 || n.Load() != 4 || len(h.srv.uploads) != 0 {
		t.Errorf("stopped %v after %d heartbeats, %d uploads", stopped.Load() != 0, n.Load(), len(h.srv.uploads))
	}
}

// Cuttle's own refusal of a heartbeat ends the lease at once.
func TestCuttleRefusesTheHeartbeat(t *testing.T) {
	t.Parallel()
	for _, code := range []string{runnerapi.CodeUnauthenticated, runnerapi.CodeForbidden} {
		var stopped atomic.Int64
		h := newHarness(t, untilStopped(&stopped))
		// No heartbeat before the one the agent's start asks for: refused earlier, there is no agent to stop.
		h.runner.Times.Heartbeat = time.Hour
		n := h.beats(t, func(int) int { return 0 })
		h.srv.heartbeat = func(runnerapi.HeartbeatBody) (int, any) { return apiErr(code, nil) }
		if err := h.run(t, func() bool { return h.logged(" lost (") }); err != nil {
			t.Fatal(err)
		}
		if stopped.Load() == 0 || n.Load() != 1 {
			t.Errorf("%s: stopped %v after %d heartbeats", code, stopped.Load() != 0, n.Load())
		}
	}
}

// A 2xx that says nothing of the lease isn't Cuttle's: it is no good heartbeat.
func TestHeartbeatAnswerWithoutAStatus(t *testing.T) {
	t.Parallel()
	for name, f := range map[string]http.HandlerFunc{
		"an empty object": func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, struct{}{}) },
		"another status":  func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) },
		"no content":      func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) },
		"a page":          func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "<html>sign in") },
	} {
		_, err := silentClient(t, time.Second, f).Heartbeat(context.Background(), testLeaseID, runnerapi.HeartbeatBody{Round: 1, Phase: runnerapi.PhaseRunning})
		if !IsNet(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Round 1's upload arrives and its answer never comes back. Once a heartbeat
// says that Cuttle has it, the runner stops sending it and goes on to round 2,
// even when the last try was refused for good.
func TestUploadSavedAndNotAnswered(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		status   int
		says     runnerapi.Status // what the heartbeat says of round 1 first
		lastTry  bool             // the heartbeat says so during the second try
		wantPuts int32
	}{
		"gating":                         {502, runnerapi.StatusGating, false, 1},
		"the next round":                 {502, runnerapi.StatusNextRound, false, 1},
		"refused":                        {403, runnerapi.StatusGating, false, 1},
		"gating while the last try runs": {403, runnerapi.StatusGating, true, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, writes(map[string]string{"a.st": "a"}))
			oneLease(t, h.srv, map[string]string{"b.st": "b"})
			// A try comes well after a heartbeat; refusals last one try.
			h.runner.Times.BackoffLo, h.runner.Times.BackoffHi = 300*time.Millisecond, 300*time.Millisecond
			h.runner.Times.RefusedFor = 200 * time.Millisecond
			var puts, told atomic.Int32
			var saved atomic.Bool
			h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
				a := runnerapi.HeartbeatAnswer{Round: b.Round, Status: runnerapi.StatusWorking, Deadline: time.Now().Add(time.Hour)}
				switch {
				case b.Round == 1 && saved.Load():
					a.Status = c.says
					if told.Add(1) > 5 {
						a.Status = runnerapi.StatusNextRound
					}
					if a.Status == runnerapi.StatusNextRound {
						a.Round = 2
					}
				case b.Round == 2 && b.Phase == runnerapi.PhaseWaiting:
					a.Status = runnerapi.StatusEnded
				}
				return 200, a
			}
			h.through(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut || !strings.Contains(r.URL.Path, "/rounds/1/") {
					h.srv.ServeHTTP(w, r)
					return
				}
				i := puts.Add(1)
				io.Copy(io.Discard, r.Body)
				if !c.lastTry || i == 2 {
					saved.Store(true)
				}
				if c.lastTry && i == 2 {
					for told.Load() < 2 && r.Context().Err() == nil { // the first of them has arrived then
						time.Sleep(time.Millisecond)
					}
				}
				http.Error(w, "the proxy's own page", c.status)
			})
			if err := h.run(t, func() bool { return h.logged("ended") }); err != nil {
				t.Fatal(err)
			}
			h.check(t)
			if puts.Load() != c.wantPuts || len(h.srv.releases) != 0 {
				t.Errorf("round 1 sent %d times, want %d; releases %+v", puts.Load(), c.wantPuts, h.srv.releases)
			}
			if len(h.srv.uploads) != 1 || h.srv.uploads[0].n != 2 {
				t.Errorf("round 2's upload: %d of them", len(h.srv.uploads))
			}
		})
	}
}

// A heartbeat for round 1 that is answered when the runner is in round 2 says
// nothing of round 2's upload.
func TestLateAnswerIsOfItsOwnRound(t *testing.T) {
	l := &lease{round: 2, changed: make(chan struct{})}
	l.answered(1, &runnerapi.HeartbeatAnswer{Round: 2, Status: runnerapi.StatusNextRound})
	l.answered(1, &runnerapi.HeartbeatAnswer{Round: 1, Status: runnerapi.StatusGating})
	l.answered(2, &runnerapi.HeartbeatAnswer{Round: 2, Status: runnerapi.StatusWorking})
	if !l.has(1) || l.has(2) {
		t.Errorf("round 1 %v, round 2 %v", l.has(1), l.has(2))
	}
	if l.answered(2, &runnerapi.HeartbeatAnswer{Round: 2, Status: runnerapi.StatusGating}); !l.has(2) {
		t.Error("round 2 isn't there")
	}
}

// refusingContext puts something in front of h's server that answers the i-th
// context fetch with status(i), or passes it on for 0. It counts the fetches.
func (h *harness) refusingContext(t *testing.T, status func(i int) int) *atomic.Int32 {
	t.Helper()
	oneLease(t, h.srv, map[string]string{"b.st": "b"})
	h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
		s := runnerapi.StatusWorking
		if b.Phase == runnerapi.PhaseWaiting {
			s = runnerapi.StatusEnded
		}
		return 200, runnerapi.HeartbeatAnswer{Round: b.Round, Status: s, Deadline: time.Now().Add(time.Hour)}
	}
	gets := &atomic.Int32{}
	h.through(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/context") {
			if st := status(int(gets.Add(1))); st != 0 {
				http.Error(w, "the proxy's own page", st)
				return
			}
		}
		h.srv.ServeHTTP(w, r)
	})
	return gets
}

// Something in between refuses the context once: the round runs all the same.
func TestContextRefusedOnce(t *testing.T) {
	t.Parallel()
	for _, st := range []int{302, 401, 403, 404, 507} {
		h := newHarness(t, writes(map[string]string{"a.st": "a"}))
		gets := h.refusingContext(t, func(i int) int {
			if i == 1 {
				return st
			}
			return 0
		})
		if err := h.run(t, func() bool { return h.logged("ended") && len(h.srv.takes) > 1 }); err != nil {
			t.Fatalf("%d: %v", st, err)
		}
		if len(h.srv.uploads) != 1 || len(h.srv.releases) != 0 || gets.Load() != 2 {
			t.Errorf("%d: %d uploads, %d fetches, releases %+v", st, len(h.srv.uploads), gets.Load(), h.srv.releases)
		}
	}
}

// A link that fails in between the refusals says that things are changing.
func TestContextRefusedNowAndThen(t *testing.T) {
	t.Parallel()
	h := newHarness(t, writes(map[string]string{"a.st": "a"}))
	h.runner.Times.RefusedFor = 30 * time.Millisecond
	h.runner.Times.BackoffLo, h.runner.Times.BackoffHi = 40*time.Millisecond, 40*time.Millisecond
	h.refusingContext(t, func(i int) int {
		switch {
		case i > 6:
			return 0
		case i%2 == 1:
			return 403
		}
		return 502
	})
	if err := h.run(t, func() bool { return h.logged("ended") }); err != nil {
		t.Fatal(err)
	}
	if len(h.srv.uploads) != 1 || len(h.srv.releases) != 0 {
		t.Errorf("%d uploads, releases %+v", len(h.srv.uploads), h.srv.releases)
	}
}

// Refusals that go on give the round back, once, as not started.
func TestContextRefusedOnEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t, writes(map[string]string{"a.st": "a"}))
	h.runner.Times.RefusedFor = 100 * time.Millisecond
	gets := h.refusingContext(t, func(int) int { return 403 })
	if err := h.run(t, func() bool { return len(h.srv.takes) > 1 }); err != nil {
		t.Fatal(err)
	}
	h.check(t)
	if len(h.srv.releases) != 1 || h.srv.releases[0].Started || !strings.Contains(h.srv.releases[0].Reason, "403 Forbidden") || gets.Load() < 2 {
		t.Errorf("releases %+v, %d fetches", h.srv.releases, gets.Load())
	}
}

// The round ends between the answer to a context fetch and the runner's look
// at it. Cuttle's own answer stands; a refusal from before is named.
func TestRoundEndsAsTheContextIsAnswered(t *testing.T) {
	for _, c := range []struct {
		name   string
		at     int    // the fetch whose answer the round ends on
		by     string // what ends it
		stale  bool   // Cuttle answers stale_round; a proxy's 403 otherwise
		reason runnerapi.Reason
		why    string // the release's reason; none when empty
		log    string
	}{
		{name: "Cuttle's stale_round, at the deadline", at: 1, by: "deadline", stale: true, log: "round 1: server: 409 stale_round"},
		{name: "Cuttle's stale_round, the runner is stopped", at: 1, by: "shutdown", stale: true, why: errShutdown.Error()},
		{name: "a refusal, then the deadline", at: 2, by: "deadline", why: "403 Forbidden"},
		{name: "the first refusal, at the deadline", at: 1, by: "deadline", why: errDeadline.Error(), log: "a slow link, or a clock that is off"},
		{name: "a refusal, then the lease is lost", at: 2, by: "lost", log: "lost (expired); the round is discarded"},
		{name: "a refusal, then Cuttle says the deadline passed", at: 2, by: "lost", reason: runnerapi.ReasonDeadline, log: "lost (deadline); the round is discarded"},
		{name: "a refusal, then the runner is stopped", at: 2, by: "shutdown", why: errShutdown.Error()},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, writes(map[string]string{"a.st": "a"}))
			oneLease(t, h.srv, map[string]string{"b.st": "b"})
			var end atomic.Int64 // the deadline, once it is near
			var lost, stopped atomic.Bool
			h.srv.heartbeat = func(b runnerapi.HeartbeatBody) (int, any) {
				if lost.Load() {
					return apiErr(runnerapi.CodeLeaseLost, func(e *runnerapi.Error) { e.Reason = cmp.Or(c.reason, "expired") })
				}
				a := runnerapi.HeartbeatAnswer{Round: b.Round, Status: runnerapi.StatusWorking, Deadline: time.Now().Add(time.Hour)}
				if e := end.Load(); e != 0 {
					a.Deadline = time.Unix(0, e)
				}
				if b.Phase == runnerapi.PhaseWaiting {
					a.Status = runnerapi.StatusEnded
				}
				return 200, a
			}
			h.through(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case !strings.HasSuffix(r.URL.Path, "/context"):
					h.srv.ServeHTTP(w, r)
				case c.stale:
					st, v := apiErr(runnerapi.CodeStaleRound, nil)
					writeJSON(w, st, v)
				default:
					http.Error(w, "the proxy's own page", http.StatusForbidden)
				}
			})
			get := &answered{next: h.runner.Client.HTTP.Transport, method: http.MethodGet, at: int32(c.at), hook: func() {
				switch c.by {
				case "deadline":
					end.Store(time.Now().Add(100 * time.Millisecond).UnixNano())
				case "lost":
					lost.Store(true)
				case "shutdown":
					stopped.Store(true)
				}
			}}
			h.runner.Client.HTTP.Transport = get
			if err := h.run(t, func() bool {
				return stopped.Load() || len(h.srv.takes) > 1 && (c.log == "" || h.logged(c.log))
			}); err != nil {
				t.Errorf("got %v", err)
			}
			switch {
			case c.why == "":
				if len(h.srv.releases) != 0 {
					t.Errorf("releases %+v", h.srv.releases)
				}
			case len(h.srv.releases) != 1 || h.srv.releases[0].Started || !strings.Contains(h.srv.releases[0].Reason, c.why):
				t.Errorf("releases %+v, want one for %q", h.srv.releases, c.why)
			}
			if int(get.n.Load()) != c.at || c.log != "" && !h.logged(c.log) {
				t.Errorf("%d fetches; log:\n%s", get.n.Load(), h.logs.String())
			}
		})
	}
}
