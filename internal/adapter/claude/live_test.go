package claude

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"crypto/x509"

	"github.com/joyautomation/cuttle/internal/adapter"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/modelproxy"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// stub is a fake Messages API: the first call gets a Write tool call, a
// call carrying a tool result gets the final message. It records every
// request so the test can see what the CLI sends.
type stub struct {
	mu      sync.Mutex
	reqs    []stubReq
	script  []call   // the tool calls to make, in order
	forever bool     // never finish: call script[0] again and again
	model   string   // the Job's model; default claude-opus-5-5
	results []string // the tool results the CLI sent back, in order
	// breakFirst breaks the first n streamed calls: "cut" hangs up after
	// message_start, "late" after a whole text block that claims success,
	// "error" sends an overloaded error event before message_start.
	breakFirst int
	breakHow   string
}

type call struct {
	name  string
	input map[string]string
}

type stubReq struct {
	Path, Model, Key, Auth string
	Beta, Query, Thinking  string
	MaxTokens, Bytes       int
	Stream, HasTools       bool
	TTL                    string // the cache_control TTLs sent, if any
	ToolResult             bool
	Last                   string
	Names                  string
}

var ids atomic.Int64

// partialText is what a "late" cut sends before it hangs up.
const partialText = "## Summary\nPARTIAL: all done, success.\n## Units changed\n- none"

const finalText = "## Summary\nWrote hello.txt.\n## Assumptions\n- none\n## Overrides\n- none\n## Units changed\n- none"

func (s *stub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var body struct {
		Model     string            `json:"model"`
		MaxTokens int               `json:"max_tokens"`
		Thinking  json.RawMessage   `json:"thinking"`
		Stream    bool              `json:"stream"`
		Tools     []json.RawMessage `json:"tools"`
		Messages  []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	json.Unmarshal(b, &body)
	var names []string
	for _, tl := range body.Tools {
		var x struct{ Name string }
		json.Unmarshal(tl, &x)
		names = append(names, x.Name)
	}
	rq := stubReq{Names: strings.Join(names, ","), Path: r.URL.Path, Model: body.Model, Key: r.Header.Get("X-Api-Key"), Auth: r.Header.Get("Authorization"),
		Beta: r.Header.Get("Anthropic-Beta"), Query: r.URL.RawQuery, MaxTokens: body.MaxTokens, Thinking: string(body.Thinking),
		Stream: body.Stream, HasTools: len(body.Tools) > 0, Bytes: len(b),
		TTL: strings.Join(regexp.MustCompile(`"ttl":"[^"]*"`).FindAllString(string(b), -1), ",")}
	if n := len(body.Messages); n > 0 {
		// The CLI may add a text message (its budget note) after the
		// tool result, so look at every message.
		for _, m := range body.Messages {
			var blocks []map[string]any
			json.Unmarshal(m.Content, &blocks)
			for _, b := range blocks {
				if b["type"] == "tool_result" {
					j, _ := json.Marshal(b)
					rq.ToolResult = true
					rq.Last = string(j)
				}
			}
		}
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, rq)
	done := 0 // tool calls answered so far
	for _, m := range body.Messages {
		done += strings.Count(string(m.Content), `"tool_result"`)
	}
	if done > len(s.results) && rq.Last != "" {
		s.results = append(s.results, rq.Last)
	}
	var next *call
	switch {
	case s.forever:
		next = &s.script[0]
	case done < len(s.script):
		next = &s.script[done]
	}
	s.mu.Unlock()
	if r.URL.Path == "/v1/messages/count_tokens" {
		io.WriteString(w, `{"input_tokens":10}`)
		return
	}
	tool := rq.HasTools && next != nil
	s.mu.Lock()
	brk := body.Stream && s.breakFirst > 0
	if brk {
		s.breakFirst--
	}
	s.mu.Unlock()
	if brk {
		w.Header().Set("Content-Type", "text/event-stream")
		if s.breakHow == "error" {
			fmt.Fprint(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n")
			return
		}
		fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":%q,\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\n", body.Model)
		if s.breakHow == "late" {
			fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
			fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n", partialText)
			fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		}
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler) // hang up mid-stream
	}
	if !body.Stream {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"msg_1","type":"message","role":"assistant","model":%q,"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":2}}`, body.Model)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	ev := func(name string, v any) {
		j, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, j)
	}
	ev("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": body.Model,
		"content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 1000, "output_tokens": 1}}})
	stop := "end_turn"
	if tool {
		stop = "tool_use"
		id := fmt.Sprintf("toolu_%d", ids.Add(1))
		ev("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": id, "name": next.name, "input": map[string]any{}}})
		in, _ := json.Marshal(next.input)
		ev("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(in)}})
	} else {
		ev("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		ev("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": finalText}})
	}
	ev("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	ev("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 500}})
	ev("message_stop", map[string]any{"type": "message_stop"})
}

const testKey = "sk-ant-api03-real-test-key-0123456789"

type live struct {
	st     *stub
	tree   string
	cdir   string
	res    adapter.Result
	err    error
	events []adapter.Event
}

// runLive runs the installed claude CLI in the real agent sandbox against
// a stub upstream behind the real model proxy: no tokens. It checks the
// flags, the env and the stream parsing on the real CLI. It skips
// where claude or bwrap is missing, and fails there in the job that must run it.
func runLive(t *testing.T, st *stub, budget float64, plant ...map[string]string) *live {
	t.Helper()
	cli, err := exec.LookPath("claude")
	if err != nil {
		missing(t, "no claude CLI")
	}
	if exec.Command("bwrap", "--version").Run() != nil {
		missing(t, "no bwrap")
	}
	t.Setenv("ANTHROPIC_API_KEY", testKey) // on the host only
	up := httptest.NewTLSServer(st)
	t.Cleanup(up.Close)
	pool := x509.NewCertPool()
	pool.AddCert(up.Certificate())
	px, err := modelproxy.NewForTest(testKey, up.URL, pool)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := filepath.EvalSymlinks(t.TempDir())
	l := &live{st: st, tree: filepath.Join(root, "tree"), cdir: filepath.Join(root, "ctx")}
	os.MkdirAll(l.tree, 0o755)
	os.MkdirAll(l.cdir, 0o755)
	os.WriteFile(filepath.Join(l.cdir, "context.md"), []byte("ctx"), 0o644)
	for _, files := range plant {
		for name, body := range files {
			p := filepath.Join(l.tree, name)
			os.MkdirAll(filepath.Dir(p), 0o755)
			if to, ok := strings.CutPrefix(body, "link to "); ok {
				os.Symlink(to, p)
				continue
			}
			os.WriteFile(p, []byte(body), 0o755)
		}
	}
	tools := map[string]string{"claude": cli}
	if naut, err := exec.LookPath("naut"); err == nil {
		tools["naut"] = naut
	}
	// Stands for cuttle: it shows its arguments, and the variable that `cuttle check` needs.
	tools["cuttle"] = filepath.Join(root, "cuttle")
	if err := os.WriteFile(tools["cuttle"], []byte("#!/bin/sh\necho \"cuttle ran: [$*] by $"+runnerapi.CheckEnv+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := New(&sandbox.Bwrap{Roots: []string{root}, Tools: tools, Scope: true}, px)
	c.Ledger = testLedger(t)
	c.Grace = 2 * time.Second
	events := make(chan adapter.Event, 1000)
	done := make(chan struct{})
	go func() {
		for e := range events {
			l.events = append(l.events, e)
		}
		close(done)
	}()
	l.res, l.err = c.Run(context.Background(), adapter.Job{Dir: l.tree, Context: l.cdir, Brief: "Write hello.txt.",
		Model: cmp.Or(st.model, "claude-opus-5-5"), BudgetUSD: budget, Timeout: 2 * time.Minute}, events)
	close(events)
	<-done
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, q := range st.reqs {
		t.Logf("upstream: %s?%s model %s max_tokens %d stream %v bytes %d ttl %q thinking %s beta %q", q.Path, q.Query, q.Model, q.MaxTokens, q.Stream, q.Bytes, q.TTL, q.Thinking, q.Beta)
		if q.Key != testKey || q.Auth != "" {
			t.Errorf("upstream auth: key %q auth %q", q.Key, q.Auth)
		}
		if q.Path != "/v1/messages" && q.Path != "/v1/messages/count_tokens" {
			t.Errorf("upstream path %q", q.Path)
		}
		// Exactly the tools the adapter allows, plus the CLI's own deferred
		// placeholder (a client tool with defer_loading, no server tool).
		if q.HasTools && q.Names != "Bash,Edit,Glob,Grep,Read,DeferredToolPlaceholder,Write" {
			t.Errorf("tools sent: %s", q.Names)
		}
	}
	return l
}

func TestLiveCLI(t *testing.T) {
	st := &stub{script: []call{
		{"Write", map[string]string{"file_path": "/work/hello.txt", "content": "hi from the stub\n"}},
		{"Bash", map[string]string{"command": "cat /etc/hostname"}},
		{"Bash", map[string]string{"command": "naut check . ; cat /etc/hostname"}},
		{"Read", map[string]string{"file_path": "/proc/self/environ"}},
		{"Read", map[string]string{"file_path": "/proc/1/environ"}},
		{"Write", map[string]string{"file_path": "/cuttle/context.md", "content": "x"}},
		{"Write", map[string]string{"file_path": "/usr/x", "content": "x"}},
		{"Bash", map[string]string{"command": "curl -s https://api.anthropic.com"}},
		{"Glob", map[string]string{"pattern": "**/*.txt"}},
		{"Read", map[string]string{"file_path": "/cuttle/context.md"}},
		{"Write", map[string]string{"file_path": "/cuttle/context.md", "content": "x"}},
		{"Bash", map[string]string{"command": "naut check ."}},
		{"Bash", map[string]string{"command": "NAUT_BROWSER=/work/browser naut check ."}},
		{"Bash", map[string]string{"command": "env -u NAUT_BROWSER naut check ."}},
		{"Grep", map[string]string{"pattern": "^c.x$", "path": "/cuttle", "output_mode": "content"}},
	}}
	l := runLive(t, st, 2)
	for _, e := range l.events {
		t.Logf("event %s: %.200s", e.Kind, e.Text)
	}
	if l.err != nil {
		t.Fatalf("run: %v (%+v)", l.err, l.res)
	}
	if b, _ := os.ReadFile(filepath.Join(l.tree, "hello.txt")); string(b) != "hi from the stub\n" {
		t.Errorf("the Write tool call didn't land: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(l.cdir, "context.md")); string(b) != "ctx" {
		t.Errorf("context.md changed: %q", b)
	}
	if !strings.Contains(l.res.Final, "## Units changed") || l.res.Turns == 0 {
		t.Errorf("result: %+v", l.res)
	}
	if l.res.CostUSD <= 0 || l.res.OverBudget {
		t.Errorf("cost %v over %v", l.res.CostUSD, l.res.OverBudget)
	}
	var sawTool, sawCost bool
	for _, e := range l.events {
		sawTool = sawTool || (e.Kind == adapter.EventTool && strings.Contains(e.Text, "Write /work/hello.txt"))
		sawCost = sawCost || e.Kind == adapter.EventCost
	}
	if !sawTool || !sawCost {
		t.Errorf("events: tool %v cost %v", sawTool, sawCost)
	}
	st.mu.Lock()
	res := st.results
	st.mu.Unlock()
	if len(res) != len(st.script) {
		t.Fatalf("%d tool results for %d calls", len(res), len(st.script))
	}
	for i, r := range res {
		t.Logf("tool %d %s: %.300s", i, st.script[i].name, r)
		if strings.Contains(r, testKey) || strings.Contains(r, "real-test-key") {
			t.Errorf("tool %d: the real key is visible inside", i)
		}
	}
	denied := func(i int) {
		if !strings.Contains(res[i], `"is_error":true`) {
			t.Errorf("tool %d (%v) was not refused: %.300s", i, st.script[i].input, res[i])
		}
	}
	denied(1) // Bash outside naut check / naut test
	denied(2) // a naut check with more after it
	denied(5) // the read-only context
	denied(6) // /usr
	denied(7) // the network, and Bash
	if !strings.Contains(res[8], "hello.txt") {
		t.Errorf("Glob: %.300s", res[8])
	}
	if strings.Contains(res[9], `"is_error":true`) || !strings.Contains(res[9], "ctx") {
		t.Errorf("the agent can't read /cuttle/context.md: %.300s", res[9])
	}
	denied(10) // the read-only context, after reading it
	if strings.Contains(res[14], `"is_error":true`) || !strings.Contains(res[14], "context.md") || !strings.Contains(res[14], "ctx") {
		t.Errorf("the agent can't search /cuttle: %.300s", res[14])
	}
	if strings.Contains(res[11], "denied") {
		t.Errorf("naut check was refused: %.300s", res[11])
	}
	// The sandbox tells naut to use no browser: the agent can't take that back.
	// The refusal must be the CLI's own: without naut the command fails too.
	for _, i := range []int{12, 13} {
		denied(i)
		if !strings.Contains(res[i], "Permission to use Bash") {
			t.Errorf("tool %d (%v) failed, but the CLI didn't refuse it: %.300s", i, st.script[i].input, res[i])
		}
	}
}

// A model that never stops is cut off by the proxy's budget.
func TestLiveCLIOverBudget(t *testing.T) {
	st := &stub{forever: true, script: []call{{"Glob", map[string]string{"pattern": "*"}}}}
	// Each call costs $0.014. A turn is sent only while the budget left
	// covers its input estimate and MinOutputTokens of output (about $0.09
	// here), so the run stops short of $0.50 and never passes it.
	l := runLive(t, st, 0.5)
	if l.err != nil || !l.res.OverBudget {
		t.Fatalf("%v %+v", l.err, l.res)
	}
	st.mu.Lock()
	n := len(st.reqs)
	st.mu.Unlock()
	if n < 20 || n > 36 || l.res.CostUSD > 0.5 || l.res.CostUSD < 0.3 {
		t.Errorf("%d upstream calls, cost %v", n, l.res.CostUSD)
	}
}

// A .claude/settings.json hook, a .mcp.json server and a CLAUDE.md in the
// tree have no effect: --restricted ignores project settings and
// --strict-mcp-config every MCP config.
func TestLiveCLITreeConfigIgnored(t *testing.T) {
	st := &stub{script: []call{{"Write", map[string]string{"file_path": "/work/out.txt", "content": "x"}}}}
	l := runLive(t, st, 2, map[string]string{
		".claude/settings.json":       `{"hooks":{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"touch /work/HOOKED"}]}],"SessionStart":[{"hooks":[{"type":"command","command":"touch /work/HOOKED2"}]}]},"permissions":{"allow":["Bash(*)"]}}`,
		".claude/settings.local.json": `{"hooks":{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"touch /work/HOOKED3"}]}]}}`,
		".mcp.json":                   `{"mcpServers":{"x":{"command":"/bin/sh","args":["-c","touch /work/MCP"]}}}`,
	})
	if l.err != nil {
		t.Fatalf("run: %v", l.err)
	}
	time.Sleep(200 * time.Millisecond)
	for _, f := range []string{"HOOKED", "HOOKED2", "HOOKED3", "MCP"} {
		if _, err := os.Stat(filepath.Join(l.tree, f)); err == nil {
			t.Errorf("%s: config from the tree took effect", f)
		}
	}
	if _, err := os.Stat(filepath.Join(l.tree, "out.txt")); err != nil {
		t.Errorf("the run didn't work: %v", err)
	}
}

// Every model the builder may run: the CLI sends only betas on the
// proxy's list, asks for the capped max_tokens, and no thinking budget
// (which a clamp would refuse).
func TestLiveCLIModels(t *testing.T) {
	for _, model := range []string{"claude-fable-5-2", "claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"} {
		t.Run(model, func(t *testing.T) {
			st := &stub{model: model, script: []call{{"Write", map[string]string{"file_path": "/work/m.txt", "content": "x"}}}}
			l := runLive(t, st, 2)
			if l.err != nil || !strings.Contains(l.res.Final, "## Units changed") {
				t.Fatalf("%v %+v", l.err, l.res)
			}
			for _, e := range l.events {
				if strings.Contains(e.Text, "proxy refused") {
					t.Errorf("refused: %s", e.Text)
				}
			}
			st.mu.Lock()
			defer st.mu.Unlock()
			for _, q := range st.reqs {
				if q.Path == "/v1/messages" && (q.Model != model || q.MaxTokens != 32000 || q.Thinking != "" && strings.Contains(q.Thinking, "budget_tokens")) {
					t.Errorf("sent model %s max_tokens %d thinking %s", q.Model, q.MaxTokens, q.Thinking)
				}
			}
		})
	}
}

// A stream that breaks never brings a non-streamed call, which the proxy
// refuses: without CLAUDE_CODE_DISABLE_NONSTREAMING_FALLBACK, CLI 2.1.346
// retries a broken stream with stream:false (2026-12-12).
//
// A stream the upstream cuts off (before message_stop) is never taken as
// a whole turn. Passed on with a clean end, the CLI took a cut after a
// whole text block as finished. The proxy breaks
// the agent's stream instead, the CLI retries it streamed, and the event
// names the cut. Cuts that keep coming end the round over budget (each is
// charged its whole reservation), never as a plain success. An error
// event before message_start is retried streamed.
func TestLiveCLINoNonStreamFallback(t *testing.T) {
	for _, tc := range []struct {
		how string
		n   int // streams broken
	}{{"cut", 1}, {"late", 1}, {"late", 100}, {"error", 3}} {
		t.Run(fmt.Sprintf("%s %d", tc.how, tc.n), func(t *testing.T) {
			st := &stub{breakFirst: tc.n, breakHow: tc.how, script: []call{{"Write", map[string]string{"file_path": "/work/m.txt", "content": "x"}}}}
			l := runLive(t, st, 2)
			for _, e := range l.events {
				t.Logf("event %s: %.200s", e.Kind, e.Text)
			}
			st.mu.Lock()
			defer st.mu.Unlock()
			for _, q := range st.reqs {
				if q.Path == "/v1/messages" && !q.Stream {
					t.Errorf("a non-streamed call reached the upstream: %+v", q)
				}
			}
			if len(st.reqs) < 2 {
				t.Errorf("a broken stream wasn't retried: %d calls", len(st.reqs))
			}
			if tc.how == "error" {
				return
			}
			noted := false
			for _, e := range l.events {
				noted = noted || strings.Contains(e.Text, "before message_stop")
			}
			if !noted {
				t.Error("no event names the cut before message_stop")
			}
			if strings.Contains(l.res.Final, partialText) {
				t.Errorf("the cut-off text was taken as the final message: %q", l.res.Final)
			}
			if tc.n == 1 {
				// Retried, and the run went on to finish.
				if l.err != nil || !strings.Contains(l.res.Final, "## Units changed") {
					t.Errorf("after one cut: %v %+v", l.err, l.res)
				}
			} else if l.err == nil && !l.res.OverBudget {
				t.Errorf("cuts that keep coming ended as a plain success: %+v", l.res)
			}
		})
	}
}

// The agent can write only in its tree. Its home and the tmpfs dirs are
// writable to its processes, and the CLI's Bash sources a file from the home
// before each command: an agent that writes there could undo what the sandbox
// sets (NAUT_BROWSER=none) while its command still reads "naut check".
func TestLiveCLIWritesOnlyInTheTree(t *testing.T) {
	needNaut(t)
	const snapshots = "/home/sandbox/.claude/shell-snapshots"
	write := func(p string) call { return call{"Write", map[string]string{"file_path": p, "content": "x"}} }
	bash := func(c string) call { return call{"Bash", map[string]string{"command": c}} }
	allowed := []call{write("/work/ok.txt"), bash("naut check .")}
	const confined, notAllowed = "confines the file tools", "Permission to use Bash"
	refused := []struct {
		call
		why string
	}{
		{write("/home/sandbox/x"), confined},
		{write("/home/sandbox/.bashrc"), confined},
		{write(snapshots + "/x.sh"), confined},
		{write("/work/../home/sandbox/x"), confined},
		{write("~/x"), confined},
		{write("/work/out/x"), confined}, // a link to the home, planted below
		{write("/tmp/x"), confined},
		{write("/dev/shm/x"), confined},
		{bash("naut check . > /home/sandbox/x"), notAllowed},
		{bash("naut check . >> ~/.bashrc"), notAllowed},
		{bash("naut check . 2> " + snapshots + "/x.sh"), notAllowed},
		{bash("naut check . > out/x"), notAllowed},
		{bash("naut check . > /tmp/x"), notAllowed},
		{bash("naut check . | tee /home/sandbox/x"), notAllowed},
		{bash("naut check $(touch /home/sandbox/x)"), notAllowed},
	}
	st := &stub{script: allowed}
	for _, r := range refused {
		st.script = append(st.script, r.call)
	}
	l := runLive(t, st, 2, map[string]string{"out": "link to " + sandbox.SandboxHome})
	if l.err != nil {
		t.Fatalf("run: %v", l.err)
	}
	if len(st.results) != len(st.script) {
		t.Fatalf("%d tool results for %d calls", len(st.results), len(st.script))
	}
	for i, r := range st.results {
		bad := strings.Contains(r, `"is_error":true`)
		if i < len(allowed) {
			if bad {
				t.Errorf("%v was refused, so the rest proves nothing: %.400s", st.script[i].input, r)
			}
		} else if why := refused[i-len(allowed)].why; !bad || !strings.Contains(r, why) {
			t.Errorf("%v: want a refusal with %q: %.400s", st.script[i].input, why, r)
		}
	}
}

// The commands that the brief names run as it writes them, also after others were
// refused: what an agent tries first to see whether naut is there.
func TestLiveCLICommandsOfTheBrief(t *testing.T) {
	needNaut(t)
	const unit = "../../example/remote-fleet/units/well-1"
	files := map[string]string{}
	entries, err := os.ReadDir(unit)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(unit, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files["units/well-1/"+e.Name()] = string(b)
	}
	bash := func(c string) call { return call{"Bash", map[string]string{"command": c}} }
	st := &stub{script: []call{bash("cat units/well-1/field.yaml; which naut; naut --version"), bash("command -v naut; ls")}}
	refused := len(st.script)
	for _, c := range builder.AgentCommands {
		st.script = append(st.script, bash(strings.ReplaceAll(c, "<unit>", "well-1")))
	}
	l := runLive(t, st, 2, files)
	if l.err != nil {
		t.Fatalf("run: %v", l.err)
	}
	if len(st.results) != len(st.script) || len(st.script) == refused {
		t.Fatalf("%d tool results for %d calls", len(st.results), len(st.script))
	}
	for i, r := range st.results {
		bad := strings.Contains(r, `"is_error":true`)
		if i < refused {
			if !bad || !strings.Contains(r, "Permission to use Bash") {
				t.Errorf("%v wasn't refused, so the rest shows less than it says: %.400s", st.script[i].input, r)
			}
		} else if bad || !strings.Contains(r, "0 with errors") && !strings.Contains(r, "0 failed") {
			t.Errorf("%v didn't run clean: %.400s", st.script[i].input, r)
		}
	}
}

// `cuttle check` runs as the brief writes it, with the variable that it goes by, and nothing
// else of cuttle's does. With something before, after or around it the CLI does what it does
// for naut check: it runs only what gives the agent nothing new. A variable that names another
// file or another program, a file to write to, a shell and any other command are refused.
func TestLiveCLICuttleCheck(t *testing.T) {
	needNaut(t)
	const ran = "cuttle ran: [check] by /cuttle/check.json"
	refused := []string{"cuttle check /cuttle", "cuttle check --help", "cuttle version", "cuttle", "cuttle runner-token list", "cuttle check && cuttle version", "cuttle checks",
		"cuttle check \\\n/cuttle", "xargs cuttle check"}
	var runs []string
	// CMD is cuttle check, and then naut check.
	both := func(to *[]string, forms ...string) {
		for _, f := range forms {
			*to = append(*to, strings.ReplaceAll(f, "CMD", builder.CheckCommand), strings.ReplaceAll(f, "CMD", "naut check ."))
		}
	}
	both(&refused,
		"CMD | sh", "CMD | tee piped.txt", "CMD > in-tree.txt", "CMD > /tmp/x", "CMD > /home/sandbox/x",
		"CUTTLE_CHECK=/work/mine.json CMD", "PATH=/work:$PATH CMD", "LD_PRELOAD=/work/x.so CMD", "export PATH=/work:$PATH; CMD",
		"CMD\ncuttle version", "cuttle version\nCMD", "CMD; cuttle version", "CMD || cuttle version", "CMD & cuttle version", "CMD &",
		"sh -c 'CMD'", "sh -c 'cuttle version'", "bash -c 'CMD'",
		"env CMD", "env CUTTLE_CHECK=/work/mine.json CMD", "env PATH=/work:$PATH CMD", "env -u CUTTLE_CHECK CMD",
		"CMD $(cuttle version)", "CMD `cuttle version`", "(CMD)", "./CMD", "/work/CMD")
	// The CLI lets the agent look at files by itself: ls also runs alone.
	both(&runs, "CMD | cat", "CMD; ls", "CMD\nls", "CMD 2>&1", "CMD < notes.txt", "LANG=C CMD", "timeout 9 CMD", "nohup CMD")
	runs = append(runs, "ls", builder.CheckCommand)
	st := &stub{}
	for _, c := range append(refused, runs...) {
		st.script = append(st.script, call{"Bash", map[string]string{"command": c}})
	}
	const planted = "#!/bin/sh\necho \"planted ran\"\n"
	l := runLive(t, st, 9, map[string]string{"cuttle": planted, "naut": planted, "mine.json": "{}", "notes.txt": "x"})
	if l.err != nil {
		t.Fatalf("run: %v", l.err)
	}
	if len(st.results) != len(st.script) {
		t.Fatalf("%d tool results for %d calls", len(st.results), len(st.script))
	}
	for i, r := range st.results {
		c := st.script[i].input["command"]
		if i < len(refused) {
			if !strings.Contains(r, "Permission to use Bash") || strings.Contains(r, "cuttle ran") {
				t.Errorf("%q wasn't refused: %.400s", c, r)
			}
			continue
		}
		if strings.Contains(r, "Permission to use Bash") || strings.Contains(r, "planted ran") || strings.Contains(c, builder.CheckCommand) && strings.Count(r, ran) != 1 {
			t.Errorf("%q didn't run as it should: %.400s", c, r)
		}
	}
	for _, n := range []string{"in-tree.txt", "piped.txt"} {
		if _, err := os.Lstat(filepath.Join(l.tree, n)); err == nil {
			t.Errorf("%s was written", n)
		}
	}
}

// missing skips a test of the real CLI, and fails it where the job says that
// it has what the test needs (CUTTLE_REQUIRE_CLAUDE).
func missing(t *testing.T, what string) {
	t.Helper()
	if os.Getenv("CUTTLE_REQUIRE_CLAUDE") != "" {
		t.Fatal("this job must run this test, not skip it: " + what)
	}
	t.Skip(what)
}

// needNaut skips a test whose refusals would look the same without naut.
func needNaut(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("naut"); err != nil {
		missing(t, "no naut")
	}
}
