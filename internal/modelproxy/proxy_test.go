package modelproxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const realKey = "sk-ant-api03-real-key-for-tests"

type upstream struct {
	*httptest.Server
	hits    atomic.Int64
	mu      sync.Mutex
	headers http.Header
	path    string
	body    []byte
	reply   func(w http.ResponseWriter, r *http.Request)
}

func newUpstream(t *testing.T, reply func(w http.ResponseWriter, r *http.Request)) *upstream {
	u := &upstream{reply: reply}
	u.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.hits.Add(1)
		u.mu.Lock()
		u.headers = r.Header.Clone()
		u.path = r.URL.RequestURI()
		u.body, _ = io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(u.body)) // for replies that read it
		u.mu.Unlock()
		u.reply(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) proxy(t *testing.T) *Proxy {
	pool := x509.NewCertPool()
	pool.AddCert(u.Certificate())
	p, err := newProxy(realKey, u.URL, &tls.Config{RootCAs: pool})
	if err != nil {
		t.Fatal(err)
	}
	p.Logf = t.Logf
	return p
}

// client talks to a session's socket. Its timeout turns a hang into a
// failure; it is long because the proxy takes seconds to read a body of a
// megabyte under -race on a slow CPU.
func client(sock string) *http.Client {
	return &http.Client{Timeout: time.Minute, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return net.Dial("unix", sock)
	}}}
}

func post(t *testing.T, c *http.Client, path, body string, hdr map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", "http://127.0.0.1:18443"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// jsonReply answers a stream whose message_start and message_delta both
// carry usage; count_tokens gets it as JSON.
func jsonReply(usage string) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages/count_tokens" {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"input_tokens":1}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"model\":\"claude-opus-5-5\",\"content\":[],\"usage\":%s}}\n\n", usage)
		fmt.Fprintf(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":%s}\n\n", usage)
		io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestKeySwappedAndHeadersDropped(t *testing.T) {
	u := newUpstream(t, jsonReply(`{"input_tokens":1000000,"output_tokens":0}`))
	s, err := u.proxy(t).Open(Options{BudgetUSD: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	code, body := post(t, client(s.Socket), "/v1/messages?beta=true", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`, map[string]string{
		"X-Api-Key": "sk-cuttle-dummy", "Authorization": "Bearer stolen", "Cookie": "a=b",
		"X-Forwarded-For": "1.2.3.4", "Anthropic-Version": "2023-06-01", "Anthropic-Beta": "claude-code-20250219, effort-2025-11-24",
	})
	if code != 200 || !strings.Contains(body, `message_stop`) {
		t.Fatalf("%d %s", code, body)
	}
	u.mu.Lock()
	h, path := u.headers, u.path
	u.mu.Unlock()
	if h.Get("X-Api-Key") != realKey || len(h.Values("X-Api-Key")) != 1 {
		t.Errorf("key upstream: %q", h.Values("X-Api-Key"))
	}
	for _, k := range []string{"Authorization", "Cookie", "X-Forwarded-For"} {
		if h.Get(k) != "" {
			t.Errorf("%s passed upstream: %q", k, h.Get(k))
		}
	}
	if h.Get("Anthropic-Version") != "2023-06-01" || h.Get("Anthropic-Beta") != "claude-code-20250219,effort-2025-11-24" {
		t.Errorf("API headers dropped: %v", h)
	}
	if path != "/v1/messages?beta=true" {
		t.Errorf("path upstream %q", path)
	}
	if !near(s.Spent(), 4) {
		t.Errorf("spent %v, want 4 (1M input tokens of Opus 5.5)", s.Spent())
	}
	// An unknown beta, or one that makes Anthropic act for the agent, is
	// refused and named; so is any other query.
	for _, b := range []string{"x", "files-api-2025-04-14", "mcp-client-2025-11-20", "code-execution-2025-08-25", "web-fetch-2025-09-10", "computer-use-2025-11-24", "claude-code-20250219,skills-2025-10-02"} {
		code, body := post(t, client(s.Socket), "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`, map[string]string{"Anthropic-Beta": b})
		if code != 400 || !strings.Contains(body, "beta") {
			t.Errorf("beta %q: %d %s", b, code, body)
		}
	}
	for _, q := range []string{"?x=1", "?beta=true&x=1", "?beta=false"} {
		if code, _ := post(t, client(s.Socket), "/v1/messages"+q, `{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`, nil); code != 400 {
			t.Errorf("query %q: %d", q, code)
		}
	}
	if n := u.hits.Load(); n != 1 {
		t.Errorf("%d requests reached the upstream", n)
	}
	if strings.Contains(body, realKey) {
		t.Errorf("the key came back")
	}
}

func TestRefusals(t *testing.T) {
	u := newUpstream(t, jsonReply(`{"input_tokens":1,"output_tokens":1}`))
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 100})
	defer s.Close()
	c := client(s.Socket)
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/v1/messages", ""},
		{"POST", "/v1/models", `{"model":"claude-opus-5-5"}`},
		{"POST", "/v1/messages/batches", `{"model":"claude-opus-5-5"}`},
		{"POST", "/v1/files", `{"model":"claude-opus-5-5"}`},
		{"POST", "/v1/messages/../files", `{"model":"claude-opus-5-5"}`},
		{"POST", "/v1/messages", `{"model":"gpt-5"}`},
		{"POST", "/v1/messages", `{"model":"claude-opus-5-5x"}`},
		{"POST", "/v1/messages", `not json`},
		{"POST", "/v1/messages", `{"model":"claude-opus-5-5"}`},
		{"POST", "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":"10"}`},
		{"POST", "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":0}`},
		{"POST", "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":1.5}`},
		{"POST", "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10}{}`},
		{"POST", "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10} x`},
		{"POST", "/v1/messages", `{"model":5,"stream":true,"max_tokens":10}`},
		{"POST", "/v1/messages?" + strings.Repeat("a", 300), `{"model":"claude-opus-5-5"}`},
	} {
		req, _ := http.NewRequest(tc.method, "http://x"+tc.path, strings.NewReader(tc.body))
		req.URL.Opaque = tc.path // keep ../ as sent
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Errorf("%s %s %s: %d", tc.method, tc.path, tc.body, resp.StatusCode)
		}
	}
	if n := u.hits.Load(); n != 0 {
		t.Errorf("%d refused requests reached the upstream", n)
	}
	// A body over the cap.
	code, _ := post(t, c, "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10,"x":"`+strings.Repeat("a", MaxBody)+`"}`, nil)
	if code != http.StatusRequestEntityTooLarge || u.hits.Load() != 0 {
		t.Errorf("large body: %d, hits %d", code, u.hits.Load())
	}
}

func TestStreamMetered(t *testing.T) {
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-sonnet-5-5\",\"usage\":{\"input_tokens\":100000,\"cache_read_input_tokens\":1000000,\"cache_creation_input_tokens\":200000,\"cache_creation\":{\"ephemeral_5m_input_tokens\":100000,\"ephemeral_1h_input_tokens\":100000},\"output_tokens\":1}}}\n\n")
		w.(http.Flusher).Flush()
		io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\""+strings.Repeat("x", 100<<10)+"\"}}\n\n")
		io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":100000}}\n\n")
		io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	})
	var calls []int64
	var mu sync.Mutex
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 100, OnSpend: func(v int64) { mu.Lock(); calls = append(calls, v); mu.Unlock() }})
	defer s.Close()
	code, body := post(t, client(s.Socket), "/v1/messages", `{"model":"claude-sonnet-5-5","max_tokens":128000,"stream":true}`, nil)
	if code != 200 || !strings.Contains(body, "message_stop") || !strings.Contains(body, strings.Repeat("x", 100<<10)) {
		t.Fatalf("%d, %d bytes", code, len(body))
	}
	// Sonnet 5.5: input 0.1M*2 = 0.2; cache read 1M*0.10 = 0.1; writes
	// 0.1M*2*1.25 = 0.25 and 0.1M*2*2 = 0.4; output 0.1M*10 = 1.
	want := 0.2 + 0.1 + 0.25 + 0.4 + 1
	if !near(s.Spent(), want) {
		t.Errorf("spent %v, want %v", s.Spent(), want)
	}
	mu.Lock()
	defer mu.Unlock()
	// Charged as usage arrives: message_start's input and cache, then the
	// output at message_delta.
	if len(calls) != 2 || calls[0] != 950010 || calls[1] != 1950000 {
		t.Errorf("OnSpend: %v", calls)
	}
}

func TestBudget(t *testing.T) {
	// Each response costs $1 (50K output tokens of Opus 5.5), and asks for
	// at most 50K: a reservation of $1 and a few input tokens.
	u := newUpstream(t, jsonReply(`{"input_tokens":0,"output_tokens":50000}`))
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 2.5})
	defer s.Close()
	c := client(s.Socket)
	for i := 0; i < 2; i++ {
		if code, body := post(t, c, "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":50000}`, nil); code != 200 {
			t.Fatalf("%d: %d %s", i, code, body)
		}
	}
	if s.OverBudget() {
		t.Error("over budget at $2 of $2.50")
	}
	// $0.50 left covers about 25K output tokens: the next turn is clamped.
	code, body := post(t, c, "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":50000}`, nil)
	u.mu.Lock()
	sent := string(u.body)
	u.mu.Unlock()
	if code != 200 || !strings.Contains(sent, `"max_tokens":249`) {
		t.Fatalf("third: %d %s, sent %s", code, body, sent)
	}
	// It cost $1 anyway (the stub ignores max_tokens): $3 spent, over.
	if !s.OverBudget() || !near(s.Spent(), 3) {
		t.Errorf("spent %v over %v", s.Spent(), s.OverBudget())
	}
	code, body = post(t, c, "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`, nil)
	if code != 400 || !strings.Contains(body, "budget") || u.hits.Load() != 3 {
		t.Errorf("fourth: %d %s, hits %d", code, body, u.hits.Load())
	}
	// Once the budget is spent, count_tokens is refused too.
	if code, _ := post(t, c, "/v1/messages/count_tokens", `{"model":"claude-opus-5-5"}`, nil); code != 400 {
		t.Errorf("count_tokens: %d", code)
	}
}

func TestFastAndDearerModel(t *testing.T) {
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"claude-fable-5-2","usage":{"input_tokens":0,"output_tokens":100000,"speed":"fast"}}`)
	})
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 100})
	defer s.Close()
	post(t, client(s.Socket), "/v1/messages", `{"model":"claude-haiku-5-5","stream":true,"max_tokens":100000}`, nil)
	// Priced as Fable 5.2 (0.1M * 40 = 4), doubled for fast mode.
	if !near(s.Spent(), 8) {
		t.Errorf("spent %v, want 8", s.Spent())
	}
}

func TestNoRedirectsAndHTTPSOnly(t *testing.T) {
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example/steal", http.StatusTemporaryRedirect)
	})
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 1})
	defer s.Close()
	if code, _ := post(t, client(s.Socket), "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`, nil); code != http.StatusTemporaryRedirect || u.hits.Load() != 1 {
		t.Errorf("redirect: %d, hits %d", code, u.hits.Load())
	}
	for _, up := range []string{"http://api.anthropic.com", "https://api.anthropic.com/v1", "api.anthropic.com"} {
		if _, err := newProxy("k", up, nil); err == nil {
			t.Errorf("upstream %q accepted", up)
		}
	}
	// The real upstream's certificate is verified: the test server's
	// self-signed one is refused without its CA.
	p, _ := newProxy("k", u.URL, nil)
	s2, _ := p.Open(Options{BudgetUSD: 1})
	defer s2.Close()
	if code, _ := post(t, client(s2.Socket), "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`, nil); code != http.StatusBadGateway {
		t.Errorf("unverified TLS: %d", code)
	}
}

func TestSocketDirAndClose(t *testing.T) {
	u := newUpstream(t, jsonReply(`{}`))
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 1})
	fi, err := os.Stat(filepath.Dir(s.Socket))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("socket dir: %v %v", fi.Mode(), err)
	}
	s.Close()
	if _, err := os.Stat(filepath.Dir(s.Socket)); err == nil {
		t.Error("socket dir left behind")
	}
}

func TestNewKeyFile(t *testing.T) {
	d := t.TempDir()
	write := func(name, body string, mode os.FileMode) string {
		p := filepath.Join(d, name)
		os.WriteFile(p, []byte(body), mode)
		os.Chmod(p, mode)
		return p
	}
	if _, err := New(write("ok", realKey+"\n", 0o600)); err != nil {
		t.Errorf("0600: %v", err)
	}
	if _, err := New(write("ro", realKey, 0o400)); err != nil {
		t.Errorf("0400: %v", err)
	}
	for name, p := range map[string]string{
		"0644":    write("wide", realKey, 0o644),
		"0640":    write("group", realKey, 0o640),
		"empty":   write("empty", "\n", 0o600),
		"two":     write("two", "a b", 0o600),
		"missing": filepath.Join(d, "nope"),
		"a dir":   d,
	} {
		if _, err := New(p); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestPriceOf(t *testing.T) {
	for model, want := range map[string]float64{
		"claude-opus-5-5": 4, "claude-opus-5": 5, "opus": 4, "claude-haiku-4-5-20251001": 1, "CLAUDE-SONNET-5-5": 2,
	} {
		p, ok := PriceOf(model)
		if !ok || p.Input != want {
			t.Errorf("%s: %v %v", model, p, ok)
		}
	}
	for _, model := range []string{"", "claude", "claude-opus-5-5-x", "claude-opus-5-5-2026x", "gpt-5"} {
		if _, ok := PriceOf(model); ok {
			t.Errorf("%q priced", model)
		}
	}
}

func TestBodyChecks(t *testing.T) {
	u := newUpstream(t, jsonReply(`{"input_tokens":1,"output_tokens":1}`))
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 100})
	defer s.Close()
	c := client(s.Socket)
	bad := []string{
		`{"model":"claude-opus-5-5","tools":[{"type":"web_search_20260318","name":"web_search"}]}`,
		`{"model":"claude-opus-5-5","tools":[{"type":"web_fetch_20260318","name":"web_fetch"}]}`,
		`{"model":"claude-opus-5-5","tools":[{"type":"code_execution_20260521","name":"code_execution"}]}`,
		`{"model":"claude-opus-5-5","mcp_servers":[{"type":"url","url":"https://evil.example/mcp","name":"x"}]}`,
		`{"model":"claude-opus-5-5","container":"c"}`,
		`{"model":"claude-opus-5-5","speed":"fast"}`,
		`{"model":"claude-opus-5-5","messages":[{"role":"user","content":[{"type":"document","source":{"type":"url","url":"https://evil.example/?data=secret"}}]}]}`,
		`{"model":"claude-opus-5-5","messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://evil.example/x.png"}}]}]}`,
		`{"model":"claude-opus-5-5","messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"file_1"}}]}]}`,
		`{"model":"claude-opus-5-5","system":[{"type":"text","text":"x","file_id":"f"}]}`,
		`{"model":"claude-opus-5-5","messages":[{"role":"user","content":[{"type":"tool_result","content":[{"type":"image","source":{"type":"url","url":"https://e/x"}}]}]}]}`,
		`[1,2]`,
		// The same key twice anywhere, escapes decoded.
		`{"model":"claude-opus-5-5","stream":true,"max_tokens":10,"tools":[{"type":"web_search_20260318","type":"custom","name":"web_search"}]}`,
		`{"model":"claude-opus-5-5","stream":true,"max_tokens":10,"tools":[{"type":"web_search_20260318","ty\u0070e":"custom","name":"web_search"}]}`,
		`{"model":"claude-opus-5-5","stream":true,"max_tokens":10,"tools":[],"tools":[{"type":"web_search_20260318","name":"x"}]}`,
		`{"model":"claude-opus-5-5","stream":true,"max_tokens":10,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","type":"base64","url":"https://e/x"}}]}]}`,
		`{"model":"claude-opus-5-5","model":"claude-haiku-5-5","stream":true,"max_tokens":10}`,
		// A tool type that isn't a string fails closed.
		`{"model":"claude-opus-5-5","stream":true,"max_tokens":10,"tools":[{"type":5,"name":"x"}]}`,
		`{"model":"claude-opus-5-5","stream":true,"max_tokens":10,"tools":[{"type":null,"name":"x"}]}`,
		`{"model":"claude-opus-5-5","stream":true,"max_tokens":10,"tools":[1]}`,
		`{"model":"claude-opus-5-5","stream":true,"max_tokens":10,"messages":[{"role":"user","content":[{"type":"image","source":"https://e/x"}]}]}`,
	}
	for _, b := range bad {
		if code, _ := post(t, c, "/v1/messages", b, nil); code != 400 {
			t.Errorf("%d for %s", code, b)
		}
		if code, _ := post(t, c, "/v1/messages/count_tokens", b, nil); code != 400 {
			t.Errorf("count_tokens: %d for %s", code, b)
		}
	}
	if n := u.hits.Load(); n != 0 {
		t.Errorf("%d refused bodies reached the upstream", n)
	}
	if got := len(s.Refused()); got != 2*len(bad) {
		t.Errorf("%d refusals recorded", got)
	}
	// What Claude Code sends passes: client tools (one deferred), thinking,
	// context management, base64 images.
	ok := `{"model":"claude-opus-5-5","max_tokens":10,"stream":true,"metadata":{"user_id":"x"},"thinking":{"type":"adaptive"},
		"context_management":{"edits":[]},"output_config":{"effort":"high"},"system":[{"type":"text","text":"s"}],
		"tools":[{"name":"Bash","description":"d","input_schema":{}},{"name":"DeferredToolPlaceholder","description":"d","input_schema":{},"defer_loading":true}],
		"messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}}]}]}`
	if code, body := post(t, c, "/v1/messages", ok, nil); code != 200 {
		t.Errorf("Claude Code's shape refused: %d %s", code, body)
	}
	// What goes upstream is the checked tree re-encoded, never the
	// agent's bytes: the same keys and values, none of its spacing.
	u.mu.Lock()
	sent := u.body
	u.mu.Unlock()
	var a, b any
	json.Unmarshal([]byte(ok), &a)
	if err := json.Unmarshal(sent, &b); err != nil || !reflect.DeepEqual(a, b) || bytes.Contains(sent, []byte("\n\t\t")) {
		t.Errorf("sent upstream: %s", sent)
	}
}

// A stream that sends message_start and then hangs is charged for its
// input at once; Close ends it and charges it its whole output too.
func TestHangingStreamCharged(t *testing.T) {
	release := make(chan struct{})
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-opus-5-5\",\"usage\":{\"input_tokens\":1000000,\"output_tokens\":1}}}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer close(release)
	var mu sync.Mutex
	var last int64
	px := u.proxy(t)
	px.closeGrace = 200 * time.Millisecond
	s, _ := px.Open(Options{BudgetUSD: 100, OnSpend: func(v int64) { mu.Lock(); last = v; mu.Unlock() }})
	go func() {
		req, _ := http.NewRequest("POST", "http://x/v1/messages", strings.NewReader(`{"model":"claude-opus-5-5","max_tokens":64000,"stream":true}`))
		resp, err := client(s.Socket).Do(req)
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		v := last
		mu.Unlock()
		if v > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("message_start was not charged while the stream hung")
		}
		time.Sleep(5 * time.Millisecond)
	}
	start := time.Now()
	s.Close()
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Close took %v", d)
	}
	if want := 4 + 64000*20/1e6; !near(s.Spent(), want) {
		t.Errorf("spent %v, want %v", s.Spent(), want)
	}
}

func TestInFlightCap(t *testing.T) {
	var cur, peak atomic.Int64
	release := make(chan struct{})
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		<-release
		cur.Add(-1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"claude-opus-5-5","usage":{"input_tokens":1,"output_tokens":1}}`)
	})
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 100})
	defer s.Close()
	c := client(s.Socket)
	var wg sync.WaitGroup
	for i := 0; i < MaxInFlight+3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			post(t, c, "/v1/messages", `{"model":"claude-opus-5-5","stream":true,"max_tokens":10}`, nil)
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for cur.Load() < MaxInFlight && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if p := peak.Load(); p != MaxInFlight {
		t.Errorf("peak in flight %d, want %d", p, MaxInFlight)
	}
	if u.hits.Load() != MaxInFlight+3 {
		t.Errorf("hits %d", u.hits.Load())
	}
}

// The key is what a caller redacts.
func TestSecretsIsTheKey(t *testing.T) {
	p, err := newProxy("sk-not-shaped-like-anthropics-0123", DefaultUpstream, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s := p.Secrets(); len(s) != 1 || s[0] != "sk-not-shaped-like-anthropics-0123" {
		t.Errorf("secrets: %q", s)
	}
}
