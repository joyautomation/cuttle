package claude

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

func TestSubscriptionEnv(t *testing.T) {
	c := New(nil, nil)
	e := c.SubscriptionEnv()
	if _, ok := e["ANTHROPIC_API_KEY"]; ok {
		t.Error("the dummy key is set")
	}
	if e["ANTHROPIC_BASE_URL"] != SubscriptionBaseURL || e["CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR"] != "4" {
		t.Errorf("env %v", e)
	}
	for k, v := range e {
		if strings.Contains(v, "sk-ant-") {
			t.Errorf("%s=%s", k, v)
		}
	}
	for _, k := range []string{"ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN"} {
		if _, ok := e[k]; ok {
			t.Errorf("%s is set", k)
		}
	}
	if err := checkNoDebug(c.Argv(adapter.Job{Model: "m"}, 1), e); err != nil {
		t.Errorf("the mode's own argv and env: %v", err)
	}
	for _, bad := range []struct {
		arg string
		env string
	}{{"--debug", ""}, {"--debug=api", ""}, {"--mcp-debug", ""}, {"-d", ""}, {"", "DEBUG"}, {"", "ANTHROPIC_LOG"},
		{"", "CLAUDE_CODE_DEBUG_LOGS_DIR"}, {"", "NODE_OPTIONS"}, {"", "OTEL_LOG_LEVEL"}} {
		argv, env := []string{"claude", "-p"}, map[string]string{}
		if bad.arg != "" {
			argv = append(argv, bad.arg)
		}
		if bad.env != "" {
			env[bad.env] = "1"
		}
		if checkNoDebug(argv, env) == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

// Subscription mode's spec: the token pipe, the API's name in /etc/hosts,
// the forward to the relay, the relay to the upstream; no ledger, no proxy.
// The adapter's copy of the pipe is closed once the sandbox has started.
func TestRunSubscriptionSpec(t *testing.T) {
	up, _ := net.Listen("tcp", "127.0.0.1:0")
	defer up.Close()
	got := make(chan string, 1)
	go func() {
		c, err := up.Accept()
		if err != nil {
			return
		}
		b := make([]byte, 64)
		n, _ := c.Read(b)
		got <- string(b[:n])
		c.Close()
	}()
	var pipe *os.File
	f := &fakeRunner{stdout: stream}
	c := New(f, nil)
	c.Grace = 10 * time.Millisecond
	c.relayUpstream = up.Addr().String()
	c.Token = func() (*os.File, error) { pipe = tokenPipe(t, dummyToken(t)); return pipe, nil }
	// The fake sandbox's first act: a byte through the forward.
	f.dial = true
	events := make(chan adapter.Event, 100)
	go func() {
		for range events {
		}
	}()
	res, err := c.Run(context.Background(), adapter.Job{Dir: t.TempDir(), Brief: "b", BudgetUSD: 1}, events)
	close(events)
	if err != nil {
		t.Fatal(err)
	}
	s := f.spec
	if s.TokenPipe == nil || s.TokenPipe != pipe || len(s.Hosts) != 1 || s.Hosts[0] != APIHost ||
		len(s.Forwards) != 1 || s.Forwards[0].Dir != sandbox.Out || s.Forwards[0].Port != DefaultPort ||
		s.Env["ANTHROPIC_BASE_URL"] != SubscriptionBaseURL || s.Env["ANTHROPIC_API_KEY"] != "" {
		t.Errorf("spec %+v", s)
	}
	if _, err := pipe.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Errorf("the adapter's pipe is still open: %v", err)
	}
	select {
	case b := <-got:
		if b != "hello" {
			t.Errorf("upstream got %q", b)
		}
	case <-time.After(5 * time.Second):
		t.Error("nothing reached the upstream through the relay")
	}
	if res.CostUSD != 0.5 || !contains(res.Notes, "relay: 1 connections") {
		t.Errorf("result %+v", res)
	}

	// A token that can't be read: the round doesn't start.
	c.Token = func() (*os.File, error) { return nil, errors.New("no file") }
	_, err = c.Run(context.Background(), adapter.Job{Dir: t.TempDir(), Brief: "b", BudgetUSD: 1}, make(chan adapter.Event, 10))
	if !errors.Is(err, adapter.ErrNotStarted) {
		t.Errorf("unreadable token: %v", err)
	}
	// The helper's pre-check failed.
	f.code = sandbox.PrecheckFailed
	c.Token = func() (*os.File, error) { return tokenPipe(t, dummyToken(t)), nil }
	_, err = c.Run(context.Background(), adapter.Job{Dir: t.TempDir(), Brief: "b", BudgetUSD: 1}, make(chan adapter.Event, 10))
	if err == nil || !strings.Contains(err.Error(), "the token check failed") {
		t.Errorf("pre-check failed: %v", err)
	}
}
