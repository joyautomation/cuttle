package modelproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Reservation tests: reservations, the drain, the clamp.

func sse(w http.ResponseWriter, ev string) {
	io.WriteString(w, ev)
	w.(http.Flusher).Flush()
}

const startEv = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-opus-5-5\",\"usage\":{\"input_tokens\":%d,\"output_tokens\":1}}}\n\n"
const deltaEv = "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":%d}}\n\n"

// cut sends a streamed request and hangs up after the first event.
func cut(t *testing.T, sock, body string) {
	req, _ := http.NewRequest("POST", "http://x/v1/messages", strings.NewReader(body))
	resp, err := client(sock).Do(req)
	if err != nil {
		t.Error(err)
		return
	}
	buf := make([]byte, 16)
	resp.Body.Read(buf)
	resp.Body.Close()
}

// Twenty streams the agent cuts off before the final event are still
// charged their real output: the proxy drains them. No more than
// MaxInFlight are upstream at once.
func TestCutStreamsDrained(t *testing.T) {
	var cur, peak atomic.Int64
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		n := cur.Add(1)
		defer cur.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		w.Header().Set("Content-Type", "text/event-stream")
		sse(w, fmt.Sprintf(startEv, 1000))
		time.Sleep(100 * time.Millisecond) // the agent hangs up meanwhile
		sse(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"x\"}}\n\n")
		sse(w, fmt.Sprintf(deltaEv, 3000))
		sse(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	})
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 100})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cut(t, s.Socket, `{"model":"claude-opus-5-5","max_tokens":64000,"stream":true}`)
		}()
	}
	wg.Wait()
	s.Close()
	// Each: 1000 input ($0.004) and 3000 output ($0.06).
	if want := 20 * 0.064; !near(s.Spent(), want) || u.hits.Load() != 20 {
		t.Errorf("spent %v, want %v (hits %d)", s.Spent(), want, u.hits.Load())
	}
	if p := peak.Load(); p > MaxInFlight {
		t.Errorf("peak upstream %d, over %d", p, MaxInFlight)
	}
}

// A cut stream whose upstream never finishes is charged its input and
// max_tokens of output once DrainTimeout passes.
func TestCutStreamDrainTimeout(t *testing.T) {
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		sse(w, fmt.Sprintf(startEv, 1000))
		<-r.Context().Done()
	})
	s, _ := shortDrain(u.proxy(t), 200*time.Millisecond).Open(Options{BudgetUSD: 100})
	cut(t, s.Socket, `{"model":"claude-opus-5-5","max_tokens":64000,"stream":true}`)
	start := time.Now()
	s.Close()
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Close took %v: the drain timeout didn't end it", d)
	}
	if want := 0.004 + 64000*20/1e6; !near(s.Spent(), want) {
		t.Errorf("spent %v, want %v", s.Spent(), want)
	}
}

// A stream the agent stopped waiting for before its first event is still
// read and charged.
func TestDroppedStreamCharged(t *testing.T) {
	ctx, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	gone := make(chan struct{})
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		hangUp()
		<-gone
		time.Sleep(100 * time.Millisecond) // the proxy sees it meanwhile
		jsonReply(`{"input_tokens":0,"output_tokens":50000}`)(w, r)
	})
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 100})
	req, _ := http.NewRequestWithContext(ctx, "POST", "http://x/v1/messages", strings.NewReader(`{"model":"claude-opus-5-5","stream":true,"max_tokens":64000}`))
	_, err := client(s.Socket).Do(req)
	close(gone)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the client didn't give up: %v", err)
	}
	s.Close()
	if !near(s.Spent(), 1) {
		t.Errorf("spent %v, want 1", s.Spent())
	}
}

// Near the end of the budget max_tokens is clamped; below MinOutputTokens
// the turn is refused; a cut stream is charged at most what was left.
func TestClampFloorAndCutStream(t *testing.T) {
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		sse(w, fmt.Sprintf(startEv, 5))
		<-r.Context().Done()
	})
	s, _ := shortDrain(u.proxy(t), 100*time.Millisecond).Open(Options{BudgetUSD: 0.5})
	// A thinking budget that doesn't fit under the clamp is refused.
	code, body := post(t, client(s.Socket), "/v1/messages", `{"model":"claude-opus-5-5","max_tokens":64000,"stream":true,"thinking":{"type":"enabled","budget_tokens":30000}}`, nil)
	if code != 400 || !strings.Contains(body, "budget_tokens") || u.hits.Load() != 0 {
		t.Fatalf("thinking over the clamp: %d %s", code, body)
	}
	cut(t, s.Socket, `{"model":"claude-opus-5-5","max_tokens":64000,"stream":true,"thinking":{"type":"enabled","budget_tokens":10000}}`)
	s.Close()
	u.mu.Lock()
	sent := string(u.body)
	u.mu.Unlock()
	// $0.50 at $20/M is 25,000 output tokens, less the input estimate.
	if !strings.Contains(sent, `"max_tokens":2499`) {
		t.Errorf("not clamped: %s", sent)
	}
	if sp := s.Spent(); sp > 0.5 || sp < 0.49 {
		t.Errorf("a cut stream was charged %v of a $0.50 budget", sp)
	}

	// $0.05 covers fewer than MinOutputTokens of Opus output: refused, and
	// nothing goes upstream.
	u2 := newUpstream(t, jsonReply(`{"input_tokens":1,"output_tokens":1}`))
	s2, _ := u2.proxy(t).Open(Options{BudgetUSD: 0.05})
	defer s2.Close()
	// A turn that asks for less than the floor, and fits, still goes.
	if code, body := post(t, client(s2.Socket), "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":100}`, nil); code != 200 {
		t.Errorf("a small turn: %d %s", code, body)
	}
	code, body = post(t, client(s2.Socket), "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":64000}`, nil)
	if code != 400 || !strings.Contains(body, "budget") || u2.hits.Load() != 1 || !s2.OverBudget() {
		t.Errorf("below the floor: %d %s, hits %d, over %v", code, body, u2.hits.Load(), s2.OverBudget())
	}
}

// The reservations in flight count against the budget: a turn that
// doesn't fit beside them is clamped or waits for one to settle, and none
// is refused while one in flight can still free room.
func TestReservationsInFlight(t *testing.T) {
	var cur, peak atomic.Int64
	release := make(chan struct{})
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		n := cur.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		defer cur.Add(-1)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		jsonReply(`{"input_tokens":1,"output_tokens":10}`)(w, r)
	})
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 2.5})
	defer s.Close()
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	var wg sync.WaitGroup
	codes := make(chan int, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := post(t, client(s.Socket), "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":50000}`, nil)
			codes <- code
		}()
	}
	// $1 + $1 + a clamped third fit beside each other; the fourth waits.
	waitFor(t, func() bool { return cur.Load() == 3 })
	time.Sleep(100 * time.Millisecond)
	if n := cur.Load(); n != 3 {
		t.Errorf("%d upstream before any settled, want 3", n)
	}
	close(release)
	released = true
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != 200 {
			t.Errorf("a turn got %d", c)
		}
	}
	if p := peak.Load(); p != 3 {
		t.Errorf("peak %d", p)
	}
}

// An error response carries no usage: its reservation is released.
func TestErrorReleasesReservation(t *testing.T) {
	var n atomic.Int64
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
			return
		}
		jsonReply(`{"input_tokens":0,"output_tokens":50000}`)(w, r)
	})
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 1.5})
	defer s.Close()
	if code, _ := post(t, client(s.Socket), "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":50000}`, nil); code != 429 {
		t.Fatalf("first: %d", code)
	}
	if s.Spent() != 0 {
		t.Errorf("a 429 cost %v", s.Spent())
	}
	post(t, client(s.Socket), "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":50000}`, nil)
	u.mu.Lock()
	sent := string(u.body)
	u.mu.Unlock()
	if !strings.Contains(sent, `"max_tokens":50000`) || !near(s.Spent(), 1) {
		t.Errorf("after a 429: spent %v, sent %s", s.Spent(), sent)
	}
}

// A session holds at most MaxConns connections.
func TestConnectionCap(t *testing.T) {
	u := newUpstream(t, jsonReply(`{"input_tokens":1,"output_tokens":1}`))
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 1})
	defer s.Close()
	var idle []net.Conn
	for i := 0; i < MaxConns; i++ {
		c, err := net.Dial("unix", s.Socket)
		if err != nil {
			t.Fatal(err)
		}
		idle = append(idle, c)
	}
	time.Sleep(50 * time.Millisecond)
	c := client(s.Socket)
	c.Timeout = 300 * time.Millisecond
	req, _ := http.NewRequest("POST", "http://x/v1/messages", strings.NewReader(`{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`))
	if resp, err := c.Do(req); err == nil {
		resp.Body.Close()
		t.Fatalf("connection %d was served", MaxConns+1)
	}
	idle[0].Close()
	c.Timeout = 5 * time.Second
	req, _ = http.NewRequest("POST", "http://x/v1/messages", strings.NewReader(`{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`))
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("after one closed: %v", err)
	}
	resp.Body.Close()
	for _, c := range idle[1:] {
		c.Close()
	}
}

// Refusals are kept to maxRefused lines, and a path can't forge a line.
func TestRefusedBoundedAndQuoted(t *testing.T) {
	u := newUpstream(t, jsonReply(`{}`))
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 1})
	defer s.Close()
	c := client(s.Socket)
	for i := 0; i < maxRefused+50; i++ {
		req, _ := http.NewRequest("POST", "http://x/v1/x%0acuttle:%20model%20proxy:%20FORGED", strings.NewReader("{}"))
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	got := s.Refused()
	if len(got) != maxRefused+1 || got[maxRefused] != "and 50 more" {
		t.Fatalf("%d lines, last %q", len(got), got[len(got)-1])
	}
	if strings.Contains(got[0], "\n") || !strings.Contains(got[0], `\n`) {
		t.Errorf("unquoted: %q", got[0])
	}
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func shortDrain(p *Proxy, d time.Duration) *Proxy {
	p.drainTimeout = d
	return p
}

// Upstream drops the connection after reading the request: it may have
// run, so the reservation is charged. A dial failure is free.
func TestUpstreamFailures(t *testing.T) {
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		c, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			c.Close()
		}
	})
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 10})
	if code, _ := post(t, client(s.Socket), "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":50000}`, nil); code != http.StatusBadGateway {
		t.Fatalf("dropped: %d", code)
	}
	s.Close()
	if sp := s.Spent(); sp < 1 || sp > 1.001 {
		t.Errorf("a request dropped after it was sent cost %v, want its reservation (~$1)", sp)
	}

	gone := newUpstream(t, jsonReply(`{}`))
	px := gone.proxy(t)
	gone.Close()
	s2, _ := px.Open(Options{BudgetUSD: 10})
	defer s2.Close()
	if code, _ := post(t, client(s2.Socket), "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":50000}`, nil); code != http.StatusBadGateway {
		t.Fatalf("unreachable: %d", code)
	}
	if s2.Spent() != 0 {
		t.Errorf("an unreachable upstream cost %v", s2.Spent())
	}
}

// An error event before message_start (overloaded) is free; one after it
// is charged as a cut-off stream.
func TestStreamErrorEvent(t *testing.T) {
	const errEv = "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"
	var after atomic.Bool
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if after.Load() {
			sse(w, fmt.Sprintf(startEv, 1000))
		}
		sse(w, errEv)
	})
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 10})
	defer s.Close()
	post(t, client(s.Socket), "/v1/messages", `{"model":"claude-opus-5-5","max_tokens":50000,"stream":true}`, nil)
	if s.Spent() != 0 {
		t.Errorf("an overloaded error before message_start cost %v", s.Spent())
	}
	after.Store(true)
	post(t, client(s.Socket), "/v1/messages", `{"model":"claude-opus-5-5","max_tokens":50000,"stream":true}`, nil)
	if want := 0.004 + 1; !near(s.Spent(), want) {
		t.Errorf("an error after message_start cost %v, want %v", s.Spent(), want)
	}
}

// A request past MaxInFlight waits for a slot before its body is read: a
// client that sends Expect: 100-continue gets no 100 until a slot frees.
func TestSlotBeforeBody(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	defer free()
	var cur atomic.Int64
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		cur.Add(1)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		jsonReply(`{"input_tokens":1,"output_tokens":1}`)(w, r)
	})
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 100})
	defer s.Close()
	var wg sync.WaitGroup
	defer wg.Wait()
	defer free()
	for i := 0; i < MaxInFlight; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := client(s.Socket).Post("http://x/v1/messages", "application/json", strings.NewReader(`{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`))
			if err == nil {
				resp.Body.Close()
			}
		}()
	}
	waitFor(t, func() bool { return cur.Load() == MaxInFlight })
	body := `{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`
	c, err := net.Dial("unix", s.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "POST /v1/messages HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: %d\r\nExpect: 100-continue\r\n\r\n", len(body))
	buf := make([]byte, 64)
	c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if n, err := c.Read(buf); err == nil {
		t.Fatalf("the body was asked for while every slot was taken: %q", buf[:n])
	}
	free()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := c.Read(buf)
	if err != nil || !strings.HasPrefix(string(buf[:n]), "HTTP/1.1 100 Continue") {
		t.Fatalf("after a slot freed: %q %v", buf[:n], err)
	}
}
