// Package claude is the Claude Code adapter: it runs the claude
// CLI in the agent sandbox, with the model proxy as its only way out.
//
// The CLI gets a dummy key and ANTHROPIC_BASE_URL pointing at a forward
// inside the sandbox; the forward reaches a modelproxy.Session opened for
// this run, which swaps in the real key and meters spend. The
// brief goes in on stdin, never in argv. The CLI runs with --restricted
// (no user, project or local settings files, so no hooks from the tree),
// --strict-mcp-config (no MCP servers), --no-session-persistence, and only
// the tools the adapter allows. Not --bare: it cuts the tool set to Bash, Edit
// and Read whatever --tools says (CLI 2.1.346), and its other effects
// (plugins, keychain, auto-memory) find nothing in the sandbox's empty
// tmpfs $HOME anyway.
//
// Subscription mode is the same command with the
// owner's setup-token instead: Token hands each round a pipe holding it,
// which the CLI gets as fd 4 (CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR), and
// the CLI reaches the API through the blind relay (internal/relay) at
// https://api.anthropic.com:18443, TLS end to end. There is no proxy, no
// dummy key and no ledger; the cost is the CLI's own figure.
package claude

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter"
	"github.com/joyautomation/cuttle/internal/budget"
	"github.com/joyautomation/cuttle/internal/modelproxy"
	"github.com/joyautomation/cuttle/internal/relay"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// Paths and ports inside the sandbox.
const (
	TreeDir     = "/work"
	ContextDir  = "/cuttle"
	DefaultCLI  = sandbox.ToolsDir + "/claude"
	DefaultPort = 18443
	// DummyKey is the only key the sandbox holds.
	DummyKey = "sk-ant-cuttle-dummy-key-the-proxy-replaces"
	// APIHost is the model API's name; in subscription mode the sandbox's
	// /etc/hosts maps it to the relay's forward.
	APIHost = "api.anthropic.com"
	// SubscriptionBaseURL is the CLI's base URL in subscription mode: the
	// real name, so TLS is verified against it, on the forward's port.
	SubscriptionBaseURL = "https://api.anthropic.com:18443"
	// TokenFD is the CLI's fd for the setup-token's pipe.
	TokenFD = 4
)

// SubscriptionVersions are the CLI versions on which the token handling was
// checked: the CLI drains the token's pipe, keeps fd 4 close-on-exec, and
// puts the token in no environment. That is undocumented behaviour, so
// subscription mode refuses any other version; adding one means running
// (f) and the live test on it first.
var SubscriptionVersions = []string{"2.1.346"}

// Tools is the CLI's tool set; AllowedTools are the permissions. Bash runs
// only naut check, naut test, `cuttle check` and `cuttle links` as they stand there, without an argument, and
// `cuttle remove`, which itself refuses all but a file that the round made and a whole unit.
var (
	Tools        = []string{"Bash", "Read", "Edit", "Write", "Glob", "Grep"}
	AllowedTools = []string{"Bash(naut check:*)", "Bash(naut test:*)", "Bash(cuttle check)", "Bash(cuttle links)", "Bash(cuttle remove:*)", "Read", "Edit", "Write", "Glob", "Grep"}
)

// Claude runs the claude CLI as the agent.
type Claude struct {
	Runner sandbox.Runner
	Proxy  *modelproxy.Proxy
	// CLI is the claude binary's path inside the sandbox: the Runner binds
	// it as the tool "claude". Default DefaultCLI.
	CLI   string
	Port  int           // the proxy forward's port inside; default DefaultPort
	Grace time.Duration // between SIGTERM and SIGKILL; default sandbox.DefaultGrace
	Now   func() time.Time
	// Ledger is the instance's daily ledger, shared with every round.
	// Required in API-key mode.
	Ledger *budget.Ledger

	// Token is subscription mode: it returns, each round, the
	// read end of a pipe holding the owner's setup-token (runner.TokenPipe).
	// With Token set, Proxy and Ledger are unused.
	Token func() (*os.File, error)
	// relayUpstream and baseURL replace the relay's upstream and the CLI's
	// base URL. Tests only (unexported): the base URL is the runner's
	// alone, and nothing outside this package can redirect the bearer.
	relayUpstream string
	baseURL       string
	// stopLimit replaces sandbox.StopLimit (tests only).
	stopLimit time.Duration
}

var _ adapter.Adapter = (*Claude)(nil)

// New returns the adapter. The Runner must bind the claude binary as the
// tool "claude".
func New(r sandbox.Runner, p *modelproxy.Proxy) *Claude {
	return &Claude{Runner: r, Proxy: p}
}

// Name implements adapter.Adapter.
func (c *Claude) Name() string { return "claude" }

// Argv is the command line for a job, without the brief (it goes on stdin).
func (c *Claude) Argv(job adapter.Job, budget float64) []string {
	cli := c.CLI
	if cli == "" {
		cli = DefaultCLI
	}
	a := []string{cli, "-p",
		"--output-format", "stream-json", "--verbose",
		"--restricted", "--strict-mcp-config", "--no-session-persistence",
		"--permission-mode", "dontAsk",
		"--max-budget-usd", strconv.FormatFloat(budget, 'f', 4, 64),
		"--tools", strings.Join(Tools, ","),
	}
	if job.Model != "" {
		a = append(a, "--model", job.Model)
	}
	if job.Context != "" {
		// --restricted confines the file tools to the working directory;
		// the context is read-only by its mount.
		a = append(a, "--add-dir", ContextDir)
	}
	a = append(a, "--allowedTools")
	a = append(a, AllowedTools...)
	return a
}

// Env is the CLI's environment inside the sandbox, on top of the agent
// profile's base.
func (c *Claude) Env() map[string]string {
	port := c.Port
	if port == 0 {
		port = DefaultPort
	}
	return map[string]string{
		"ANTHROPIC_BASE_URL":                        fmt.Sprintf("http://127.0.0.1:%d", port),
		"ANTHROPIC_API_KEY":                         DummyKey,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":  "1",
		"DISABLE_AUTOUPDATER":                       "1",
		"DISABLE_TELEMETRY":                         "1",
		"DISABLE_ERROR_REPORTING":                   "1",
		"CLAUDE_CODE_DISABLE_TERMINAL_TITLE":        "1",
		"CLAUDE_CODE_MAX_OUTPUT_TOKENS":             "32000",
		"CLAUDE_CODE_DISABLE_NONSTREAMING_FALLBACK": "1",
		runnerapi.CheckEnv:                          ContextDir + "/" + runnerapi.CheckFile,
	}
}

// SubscriptionEnv is the CLI's environment in subscription mode: Env
// without the dummy key, the relay's base URL, and the token's fd.
func (c *Claude) SubscriptionEnv() map[string]string {
	e := c.Env()
	delete(e, "ANTHROPIC_API_KEY")
	e["ANTHROPIC_BASE_URL"] = SubscriptionBaseURL
	if c.baseURL != "" {
		e["ANTHROPIC_BASE_URL"] = c.baseURL
	}
	e["CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR"] = strconv.Itoa(TokenFD)
	return e
}

// checkNoDebug refuses a debug or log option in subscription mode: the CLI could write the request, bearer and all, somewhere the
// agent reads. --verbose stays: stream-json needs it, and it adds the
// stream's events to stdout, not the requests.
func checkNoDebug(argv []string, env map[string]string) error {
	for _, a := range argv {
		if strings.HasPrefix(a, "--debug") || strings.HasPrefix(a, "--mcp-debug") || a == "-d" {
			return fmt.Errorf("claude: %s in subscription mode", a)
		}
	}
	for k := range env {
		u := strings.ToUpper(k)
		if strings.Contains(u, "DEBUG") || strings.HasSuffix(u, "_LOG") || strings.Contains(u, "LOG_LEVEL") || u == "NODE_OPTIONS" {
			return fmt.Errorf("claude: %s in subscription mode", k)
		}
	}
	return nil
}

// Run implements adapter.Adapter.
func (c *Claude) Run(ctx context.Context, job adapter.Job, events chan<- adapter.Event) (adapter.Result, error) {
	now := c.Now
	if now == nil {
		now = time.Now
	}
	grace := c.Grace
	if grace == 0 {
		grace = sandbox.DefaultGrace
	}
	timeout := job.Timeout
	if timeout == 0 {
		timeout = adapter.DefaultTimeout
	}
	budget := job.BudgetUSD
	if !(budget > 0) {
		return adapter.Result{}, adapter.NotStarted(errors.New("claude: the job has no budget"))
	}
	sub := c.Token != nil
	if !sub && c.Ledger == nil {
		return adapter.Result{}, adapter.NotStarted(errors.New("claude: no daily ledger: every round draws from the day's budget"))
	}
	port := c.Port
	if port == 0 {
		port = DefaultPort
	}

	// Every event goes through send, which is never used after Run
	// returns. A cost event is never dropped, even on shutdown: the builder
	// saves it, and drains events until Run returns. Others give up when
	// ctx is done.
	var sendMu sync.Mutex
	closed := false
	send := func(e adapter.Event) {
		sendMu.Lock()
		defer sendMu.Unlock()
		if closed {
			return
		}
		e.Text = Redact(e.Text)
		if e.Kind == adapter.EventCost {
			events <- e
			return
		}
		select {
		case events <- e:
		case <-ctx.Done():
		}
	}
	defer func() {
		sendMu.Lock()
		closed = true
		sendMu.Unlock()
	}()

	overBudget := make(chan struct{}, 1)
	ro := []sandbox.Bind{}
	if job.Context != "" {
		ro = append(ro, sandbox.Bind{Src: job.Context, Dst: ContextDir})
	}
	stdout, w := io.Pipe()
	var stderr tail
	spec := sandbox.Spec{
		Profile:   sandbox.Agent,
		Argv:      c.Argv(job, budget),
		ReadOnly:  ro,
		ReadWrite: []sandbox.Bind{{Src: job.Dir, Dst: TreeDir}},
		Dir:       TreeDir,
		Stdin:     strings.NewReader(job.Brief),
		Stdout:    w,
		Stderr:    &stderr,
	}
	// meter is the session's: the proxy's (API-key mode) or none
	// (subscription mode, where the CLI's own figure is the cost).
	var sess *modelproxy.Session
	var rel *relay.Session
	var pipe *os.File
	if !sub {
		var err error
		sess, err = c.Proxy.Open(modelproxy.Options{BudgetUSD: budget, Ledger: c.Ledger, OnSpend: func(total int64) {
			send(adapter.Event{At: now(), Kind: adapter.EventCost, Text: strconv.FormatInt(total, 10)})
			if float64(total)/1e6 >= budget {
				select {
				case overBudget <- struct{}{}:
				default:
				}
			}
		}})
		if err != nil {
			w.Close()
			return adapter.Result{}, adapter.NotStarted(fmt.Errorf("claude: model proxy: %w", err))
		}
		defer sess.Close()
		spec.Env = c.Env()
		spec.Forwards = []sandbox.Forward{{Dir: sandbox.Out, Port: port, Socket: sess.Socket}}
	} else {
		spec.Env = c.SubscriptionEnv()
		if err := checkNoDebug(spec.Argv, spec.Env); err != nil {
			w.Close()
			return adapter.Result{}, adapter.NotStarted(err)
		}
		var err error
		if rel, err = relay.Open(c.relayUpstream); err != nil {
			w.Close()
			return adapter.Result{}, adapter.NotStarted(fmt.Errorf("claude: relay: %w", err))
		}
		defer rel.Close()
		if pipe, err = c.Token(); err != nil {
			w.Close()
			return adapter.Result{}, adapter.NotStarted(fmt.Errorf("claude: the setup-token: %w", err))
		}
		defer pipe.Close()
		spec.Hosts = []string{APIHost}
		spec.Forwards = []sandbox.Forward{{Dir: sandbox.Out, Port: port, Socket: rel.Socket}}
		spec.TokenPipe = pipe
	}
	h, err := c.Runner.Start(ctx, spec)
	if pipe != nil {
		pipe.Close() // the sandbox has its own copy now
	}
	if err != nil {
		w.Close()
		return adapter.Result{}, adapter.NotStarted(fmt.Errorf("claude: start: %w", err))
	}

	var res adapter.Result
	var p parser
	read := make(chan struct{})
	go func() {
		defer close(read)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64<<10), 16<<20)
		for sc.Scan() {
			for _, e := range p.line(sc.Bytes()) {
				e.At = now()
				send(e)
			}
		}
		io.Copy(io.Discard, stdout)
	}()

	exited := make(chan int, 1)
	var waitErr error
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		code, err := sandbox.WaitOrEnd(rctx, h, grace, cmp.Or(c.stopLimit, sandbox.StopLimit))
		waitErr = err
		w.Close()
		exited <- code
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res.ExitCode = <-exited:
	case <-timer.C:
		res.TimedOut = true
		stop()
		res.ExitCode = <-exited
	case <-overBudget:
		res.OverBudget = true
		stop()
		res.ExitCode = <-exited
	case <-ctx.Done():
		stop()
		res.ExitCode = <-exited
		<-read
		if sess != nil {
			sess.Close() // waits for the handlers to meter what's in flight
			res.CostUSD = sess.Spent()
		} else {
			res.CostUSD = p.cost
		}
		return res, ctx.Err()
	}
	<-read
	if sess != nil {
		sess.Close()
		for _, line := range sess.Refused() {
			send(adapter.Event{At: now(), Kind: adapter.EventText, Text: "cuttle: the model proxy refused " + line})
			res.Notes = append(res.Notes, Redact("the model proxy refused "+line))
		}
		// The proxy's meter is the authority; the CLI's own figure can
		// only raise it.
		res.CostUSD = sess.Spent()
	} else {
		rel.Close()
		res.Notes = append(res.Notes, rel.Summary())
		if p.cost > 0 {
			send(adapter.Event{At: now(), Kind: adapter.EventCost, Text: strconv.FormatInt(int64(p.cost*1e6), 10)})
		}
	}
	if p.cost > res.CostUSD {
		res.CostUSD = p.cost
	}
	if errors.Is(waitErr, sandbox.ErrLeft) {
		// Not timed out or over budget: such a round's tree counts, and this one may still
		// be written to.
		res.TimedOut, res.OverBudget = false, false
		return res, fmt.Errorf("claude: %w", waitErr)
	}
	if res.ExitCode == sandbox.PrecheckFailed {
		return res, fmt.Errorf("claude: the sandbox ended the run: the token check failed (the CLI didn't drain its pipe, kept fd %d inheritable or changed its core limit): %s", TokenFD, Redact(stderr.String()))
	}
	res.Turns = p.turns
	res.Final = Redact(p.final())
	if (sess != nil && sess.OverBudget()) || p.budgetStop || res.CostUSD >= budget {
		res.OverBudget = true
	}
	if res.TimedOut || res.OverBudget {
		return res, nil
	}
	switch {
	case waitErr != nil:
		return res, fmt.Errorf("claude: %w (exit %d): %s", waitErr, res.ExitCode, Redact(stderr.String()))
	case res.ExitCode != 0 || !p.gotResult || p.isError:
		return res, fmt.Errorf("claude: the CLI failed (exit %d, %s): %s", res.ExitCode, p.subtype, Redact(stderr.String()))
	}
	return res, nil
}

// parser reads the CLI's stream-json output: one JSON object a line.
type parser struct {
	texts      []string // the assistant's text blocks, in order
	result     string
	gotResult  bool
	isError    bool
	subtype    string
	cost       float64
	turns      int
	budgetStop bool
}

func (p *parser) final() string {
	if p.gotResult && p.result != "" {
		return p.result
	}
	if n := len(p.texts); n > 0 {
		return p.texts[n-1]
	}
	return ""
}

// line turns one output line into events. A line that isn't JSON (the CLI
// printing something else) is shown as text.
func (p *parser) line(b []byte) []adapter.Event {
	var m struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		Message *struct {
			Content []struct {
				Type  string          `json:"type"`
				Text  string          `json:"text"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
		} `json:"message"`
		Result       string   `json:"result"`
		IsError      bool     `json:"is_error"`
		TotalCostUSD *float64 `json:"total_cost_usd"`
		NumTurns     int      `json:"num_turns"`
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return []adapter.Event{{Kind: adapter.EventText, Text: clip(string(b), 2000)}}
	}
	var out []adapter.Event
	switch m.Type {
	case "assistant":
		if m.Message == nil {
			return nil
		}
		for _, c := range m.Message.Content {
			switch c.Type {
			case "text":
				if strings.TrimSpace(c.Text) != "" {
					p.texts = append(p.texts, c.Text)
					out = append(out, adapter.Event{Kind: adapter.EventText, Text: c.Text})
				}
			case "tool_use":
				out = append(out, adapter.Event{Kind: adapter.EventTool, Text: toolLine(c.Name, c.Input)})
			}
		}
	case "result":
		p.gotResult = true
		p.result = m.Result
		p.isError = m.IsError
		p.subtype = m.Subtype
		p.turns = m.NumTurns
		if m.TotalCostUSD != nil {
			p.cost = *m.TotalCostUSD
		}
		if strings.Contains(m.Subtype, "budget") {
			p.budgetStop = true
		}
	}
	return out
}

// toolLine is a one-line summary of a tool call: its name and the input
// field that says most (a path, a command, a pattern).
func toolLine(name string, input json.RawMessage) string {
	var in map[string]any
	json.Unmarshal(input, &in)
	for _, k := range []string{"command", "file_path", "path", "pattern", "notebook_path"} {
		if v, ok := in[k].(string); ok && v != "" {
			return clip(name+" "+v, 300)
		}
	}
	return name
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

var keyRE = regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]{8,}`)

// Redact replaces anything shaped like an Anthropic key. The real key
// never enters the sandbox, so this guards against a key the agent found
// some other way, and against the dummy confusing a reader.
func Redact(s string) string {
	return keyRE.ReplaceAllString(s, "sk-ant-[redacted]")
}

// tail keeps the last 8 KiB written to it: the CLI's stderr, for errors.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, b...)
	if len(t.buf) > 8<<10 {
		t.buf = t.buf[len(t.buf)-8<<10:]
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}
