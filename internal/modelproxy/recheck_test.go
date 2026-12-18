package modelproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Re-check tests: the input estimate, streamed
// requests only, the failure cap, clipped refusal lines.

// Only a request whose stream is JSON true goes upstream; count_tokens
// has no stream and still goes.
func TestNonStreamedRefused(t *testing.T) {
	u := newUpstream(t, jsonReply(`{"input_tokens":1,"output_tokens":1}`))
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 100})
	defer s.Close()
	c := client(s.Socket)
	for _, st := range []string{``, `"stream":false,`, `"stream":"true",`, `"stream":1,`, `"stream":null,`, `"stream":{},`} {
		code, body := post(t, c, "/v1/messages", `{`+st+`"model":"claude-opus-5-5","max_tokens":10}`, nil)
		if code != 400 || !strings.Contains(body, "stream") {
			t.Errorf("%s: %d %s", st, code, body)
		}
	}
	if n := u.hits.Load(); n != 0 {
		t.Errorf("%d non-streamed requests reached the upstream", n)
	}
	if code, body := post(t, c, "/v1/messages/count_tokens", `{"model":"claude-opus-5-5"}`, nil); code != 200 || u.hits.Load() != 1 {
		t.Errorf("count_tokens: %d %s", code, body)
	}
	if code, body := post(t, c, "/v1/messages", `{"stream":true,"model":"claude-opus-5-5","max_tokens":10}`, nil); code != 200 || u.hits.Load() != 2 {
		t.Errorf("streamed: %d %s", code, body)
	}
}

// A request that never starts (no message_start, the agent gone, the
// drain timed out) is charged its reservation: a token per 3 bytes of the
// body sent, at the cache-write price (1.25x input, or 2x for any TTL but
// 5 minutes), and max_tokens of output. Whatever the body holds: a
// probe was 2 MB of true in a tool's input_schema, estimated at 30 tokens.
func TestNeverStartedChargedBodyEstimate(t *testing.T) {
	big := func(v string, n int) string { return strings.TrimSuffix(strings.Repeat(v+",", n), ",") }
	tool := func(schema string) string {
		return `"tools":[{"name":"x","input_schema":` + schema + `}]`
	}
	cases := []struct {
		name, fields string
		perToken     float64 // micro-dollars per input token, fable-5 at $10/M
	}{
		{"400K true (a probe)", tool(`{"type":"object","enum":[` + big("true", 400000) + `]}`), 12.5},
		{"null", tool(`{"enum":[` + big("null", 300000) + `]}`), 12.5},
		{"numbers", tool(`{"enum":[` + big("1", 500000) + `]}`), 12.5},
		{"empty containers", tool(`{"enum":[` + big("{}", 300000) + `,` + big("[]", 300000) + `]}`), 12.5},
		{"long keys", tool(`{"properties":{"` + strings.Repeat("k", 1<<20) + `":{}}}`), 12.5},
		{"base64 image", `"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + strings.Repeat("A", 1<<20) + `"}}]}]`, 12.5},
		{"ttl 5m", `"system":[{"type":"text","text":"x","cache_control":{"type":"ephemeral","ttl":"5m"}}]`, 12.5},
		{"ttl 1h", `"messages":[{"role":"user","content":[{"type":"text","text":"x","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]`, 20},
		{"ttl unknown", `"system":[{"type":"text","text":"x","cache_control":{"type":"ephemeral","ttl":"10m"}}]`, 20},
		{"cache_control not an object", `"system":[{"type":"text","text":"x","cache_control":"1h"}]`, 20},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, hangUp := context.WithCancel(context.Background())
			defer hangUp()
			u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.(http.Flusher).Flush()
				time.Sleep(50 * time.Millisecond) // headers passed on would reach the agent
				hangUp()                          // the whole body is here
				<-r.Context().Done()              // never starts
			})
			s, _ := shortDrain(u.proxy(t), 100*time.Millisecond).Open(Options{BudgetUSD: 100})
			// No event ever comes, so the agent gets no headers: it gives up
			// once the upstream has the body, however long the proxy took to
			// read it (seconds for 500,000 numbers under -race on a slow CPU).
			req, _ := http.NewRequestWithContext(ctx, "POST", "http://x/v1/messages", strings.NewReader(`{"model":"claude-fable-5","stream":true,"max_tokens":4096,`+tc.fields+`}`))
			if _, err := client(s.Socket).Do(req); !errors.Is(err, context.Canceled) {
				t.Fatalf("the agent didn't hang up on a silent upstream: %v", err)
			}
			s.Close()
			u.mu.Lock()
			sent := len(u.body)
			u.mu.Unlock()
			if sent == 0 {
				t.Fatal("nothing went upstream")
			}
			tokens := int64(math.Ceil(float64(sent) / 3))
			want := int64(math.Ceil(float64(tokens)*tc.perToken)) + 4096*50
			if got := s.SpentMicro(); got != want {
				t.Errorf("charged %d micro-dollars for %d bytes sent, want %d", got, sent, want)
			}
		})
	}
}

// A probe under a real round's budget: its estimate doesn't fit in
// $2, so it never goes upstream.
func TestBloatedBodyOverBudget(t *testing.T) {
	u := newUpstream(t, jsonReply(`{"input_tokens":1,"output_tokens":1}`))
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 2})
	defer s.Close()
	body := `{"model":"claude-fable-5","stream":true,"max_tokens":4096,"tools":[{"name":"x","input_schema":{"enum":[` +
		strings.TrimSuffix(strings.Repeat("true,", 400000), ",") + `]}}]}`
	code, resp := post(t, client(s.Socket), "/v1/messages", body, nil)
	if code != 400 || !strings.Contains(resp, "budget") || u.hits.Load() != 0 {
		t.Errorf("%d %s, %d upstream", code, resp, u.hits.Load())
	}
}

// After MaxFailStreak upstream failures in a row, or MaxFailures in all,
// the session refuses everything, and notes it once. A failure is a
// non-2xx (count_tokens too) or an error event before message_start;
// message_start ends a streak.
func TestFailureCap(t *testing.T) {
	const (
		ok       = "ok"
		tooMany  = "429"
		errEvent = "error"
	)
	run := func(t *testing.T, path string, pattern func(i int) string) (*Session, *upstream, func() int) {
		var n atomic.Int64
		u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			switch pattern(int(n.Add(1)) - 1) {
			case tooMany:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
			case errEvent:
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n")
			default:
				jsonReply(`{"input_tokens":1,"output_tokens":1}`)(w, r)
			}
		})
		s, _ := u.proxy(t).Open(Options{BudgetUSD: 100})
		t.Cleanup(func() { s.Close() })
		body := `{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`
		if path == "/v1/messages/count_tokens" {
			body = `{"model":"claude-opus-5-5"}`
		}
		// One at a time, on one client: the count is exact.
		c := client(s.Socket)
		send := func() int {
			code, _ := post(t, c, path, body, nil)
			return code
		}
		return s, u, send
	}
	tripped := func(t *testing.T, s *Session, u *upstream, send func() int, hits int64) {
		t.Helper()
		if code := send(); code != 400 || u.hits.Load() != hits || !s.Failed() {
			t.Errorf("after the cap: %d, %d upstream (want %d), failed %v", code, u.hits.Load(), hits, s.Failed())
		}
		send()
		notes := 0
		for _, l := range s.Refused() {
			if strings.Contains(l, "the upstream failed") && strings.Contains(l, "in a row") {
				notes++
			}
		}
		if notes != 1 {
			t.Errorf("%d notes of the cap: %q", notes, s.Refused())
		}
	}
	for _, tc := range []struct{ name, path, how string }{
		{"429 in a row", "/v1/messages", tooMany},
		{"error events in a row", "/v1/messages", errEvent},
		{"count_tokens 429s", "/v1/messages/count_tokens", tooMany},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, u, send := run(t, tc.path, func(int) string { return tc.how })
			for i := 0; i < MaxFailStreak; i++ {
				if s.Failed() {
					t.Fatalf("failed after %d", i)
				}
				send()
			}
			tripped(t, s, u, send, MaxFailStreak)
		})
	}
	t.Run("noted once", func(t *testing.T) {
		// Requests in flight when the cap is reached may fail after it.
		s, _, _ := run(t, "/v1/messages", func(int) string { return tooMany })
		for i := 0; i < MaxFailures+MaxInFlight; i++ {
			s.upstreamFailed()
		}
		want := fmt.Sprintf("failed %d times in a row (%d in all)", MaxFailStreak, MaxFailStreak)
		if got := s.Refused(); len(got) != 1 || !strings.Contains(got[0], want) {
			t.Errorf("%q, want one line with %q", got, want)
		}
	})
	t.Run("noted past the bound of refusals", func(t *testing.T) {
		s, _, send := run(t, "/v1/messages", func(int) string { return tooMany })
		c := client(s.Socket)
		for i := 0; i < maxRefused+5; i++ {
			post(t, c, "/v1/junk", `{}`, nil)
		}
		for i := 0; i < MaxFailStreak; i++ {
			send()
		}
		if got := s.Refused(); !s.Failed() || !strings.Contains(got[0], "the upstream failed") {
			t.Errorf("failed %v, first line %q", s.Failed(), got[0])
		}
	})
	t.Run("an unreachable upstream", func(t *testing.T) {
		gone := newUpstream(t, jsonReply(`{}`))
		p := gone.proxy(t)
		gone.Close()
		s, _ := p.Open(Options{BudgetUSD: 100})
		defer s.Close()
		c := client(s.Socket)
		for i := 0; i < MaxFailStreak; i++ {
			if code, _ := post(t, c, "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`, nil); code != http.StatusBadGateway {
				t.Fatalf("%d: %d", i, code)
			}
		}
		if code, body := post(t, c, "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`, nil); code != 400 || !strings.Contains(body, "failed too often") {
			t.Errorf("after %d unreachable: %d %s", MaxFailStreak, code, body)
		}
	})
	t.Run("message_start ends a streak", func(t *testing.T) {
		s, u, send := run(t, "/v1/messages", func(i int) string {
			if i == MaxFailStreak-1 {
				return ok
			}
			return tooMany
		})
		for i := 0; i < 2*MaxFailStreak-2; i++ {
			send()
		}
		if s.Failed() || u.hits.Load() != 2*MaxFailStreak-2 {
			t.Errorf("failed %v after %d upstream", s.Failed(), u.hits.Load())
		}
	})
	t.Run("in all", func(t *testing.T) {
		// MaxFailStreak-1 failures, then one success, again and again.
		s, u, send := run(t, "/v1/messages", func(i int) string {
			if i%MaxFailStreak == MaxFailStreak-1 {
				return ok
			}
			return tooMany
		})
		sent := int64(0)
		for fails := 0; fails < MaxFailures; sent++ {
			if s.Failed() {
				t.Fatalf("failed after %d failures", fails)
			}
			if send() == http.StatusTooManyRequests {
				fails++
			}
		}
		tripped(t, s, u, send, sent)
	})
}

// A refusal line names what was refused and never carries more than about
// clipLen bytes of any value the agent sent, quoted whole.
func TestRefusedLinesClipped(t *testing.T) {
	u := newUpstream(t, jsonReply(`{}`))
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 1})
	defer s.Close()
	c := client(s.Socket)
	long := "x" + strings.Repeat("é", 50000) // clipLen falls mid-rune
	post(t, c, "/v1/"+strings.Repeat("p", 20000), `{}`, nil)
	post(t, c, "/v1/"+strings.Repeat("%01", 20000), `{}`, nil) // %q quotes each byte as 4
	post(t, c, "/v1/messages?"+strings.Repeat("q", 20000), `{}`, nil)
	post(t, c, "/v1/messages", `{"model":"`+long+`","stream":true,"max_tokens":10}`, nil)
	post(t, c, "/v1/messages", `{"`+long+`":1}`, nil)
	post(t, c, "/v1/messages", `{"`+long+`":1,"`+long+`":2}`, nil)
	post(t, c, "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10,"tools":[{"type":{"x":"`+long+`"}}]}`, nil)
	post(t, c, "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10,"messages":[{"content":[{"source":{"type":"`+long+`"}}]}]}`, nil)
	post(t, c, "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`, map[string]string{"Anthropic-Beta": strings.Repeat("b", 20000)})
	post(t, c, "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`, map[string]string{"Anthropic-Beta": "web-search-" + strings.Repeat("b", 20000)})
	got := s.Refused()
	if len(got) != 10 {
		t.Fatalf("%d lines: %q", len(got), got)
	}
	for _, l := range got {
		// Each value is clipped on its own, so the line keeps its end
		// (what was wrong); only a path of bytes %q quotes as four
		// reaches the whole line's cap.
		if strings.HasSuffix(l, "…") && !strings.Contains(l, `\x01`) {
			t.Errorf("the line was cut, not its value: %.120q…", l)
		}
		if len(l) > maxLine {
			t.Errorf("a %d-byte line: %.120q…", len(l), l)
		}
		if !strings.Contains(l, "…") {
			t.Errorf("not clipped: %.200q", l)
		}
		if regexp.MustCompile(`\\x[89a-f]`).MatchString(l) { // %q of a cut rune
			t.Errorf("clipped mid-rune: %q", l)
		}
	}
}

// A stream that started and ends without message_stop was cut off
// upstream: the proxy breaks the agent's stream rather than end it
// cleanly, so the CLI can't take the part that came as a whole turn.
// A whole stream ends cleanly.
func TestCutUpstreamBreaksAgentStream(t *testing.T) {
	const block = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"all done\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
	const stop = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	for _, tc := range []struct {
		name, tail string
		broken     bool
		spent      float64 // opus-5-5: input 1000 at $4/M, output at $20/M
	}{
		{"cut after the content", "", true, 0.004 + 10000*20/1e6},
		{"cut after message_delta", fmt.Sprintf(deltaEv, 7), true, 0.004 + 7*20/1e6},
		{"whole", fmt.Sprintf(deltaEv, 7) + stop, false, 0.004 + 7*20/1e6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, fmt.Sprintf(startEv, 1000)+block+tc.tail)
			})
			s, _ := u.proxy(t).Open(Options{BudgetUSD: 100})
			defer s.Close()
			resp, err := client(s.Socket).Post("http://x/v1/messages", "application/json", strings.NewReader(`{"model":"claude-opus-5-5","stream":true,"max_tokens":10000}`))
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if !strings.Contains(string(b), "all done") {
				t.Errorf("the content didn't pass: %q", b)
			}
			if broken := err != nil; broken != tc.broken {
				t.Errorf("broken %v (%v), want %v", broken, err, tc.broken)
			}
			noted := len(s.Refused()) == 1 && strings.Contains(s.Refused()[0], "message_stop")
			if noted != tc.broken {
				t.Errorf("refused %q", s.Refused())
			}
			s.Close()
			if !near(s.Spent(), tc.spent) {
				t.Errorf("spent %v, want %v", s.Spent(), tc.spent)
			}
		})
	}
}
