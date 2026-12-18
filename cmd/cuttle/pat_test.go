package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/front"
	"github.com/joyautomation/cuttle/internal/runnertoken"
	"github.com/joyautomation/cuttle/internal/unitread"
)

// Where the MCP server is served: loopback and the tailnet's ranges, to
// their edges, and nowhere else.
func TestMCPAddr(t *testing.T) {
	for ip, want := range map[string]bool{
		"127.0.0.1": true, "127.9.9.9": true, "::1": true, "::ffff:127.0.0.1": true,
		"100.64.0.0": true, "100.101.102.103": true, "100.127.255.255": true, "::ffff:100.64.0.1": true,
		"fd7a:115c:a1e0::1": true, "fd7a:115c:a1e0:ab12::9": true,
		"100.63.255.255": false, "100.128.0.0": false, "192.168.1.5": false, "10.0.0.1": false, "172.16.0.1": false,
		"8.8.8.8": false, "0.0.0.0": false, "::": false, "fd7a:115c:a1e1::1": false, "fd00::1": false, "fe80::1": false, "169.254.1.1": false,
	} {
		ok, why := mcpAddr(net.ParseIP(ip))
		if ok != want || (why == "") != ok {
			t.Errorf("%s: %v %q, want %v", ip, ok, why, want)
		}
	}
	if ok, _ := mcpAddr(nil); ok {
		t.Error("no address allowed")
	}
}

type noCuttle struct{ api.Service }

func (noCuttle) Instance(context.Context, api.Caller) (api.InstanceStatus, error) {
	return api.InstanceStatus{}, nil
}

// On another network there is no route at all, and serve's log says why.
func TestAgentHandlerOffTheTailnet(t *testing.T) {
	reg := runnertoken.OpenPATRegistry(t.TempDir())
	for ip, on := range map[string]bool{"192.168.1.5": false, "127.0.0.1": true, "100.100.1.2": true} {
		var log []string
		h := agentHandler(net.ParseIP(ip), reg, noCuttle{}, &unitread.Reader{}, func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) })
		if (h != nil) != on {
			t.Errorf("%s: served %v", ip, h != nil)
		}
		if l := strings.Join(log, "\n"); on && l != "" || !on && (!strings.Contains(l, "(/_cuttle/mcp) is off: --addr 192.168.1.5") || !strings.Contains(l, "unencrypted")) {
			t.Errorf("%s: log %q", ip, l)
		}
	}
}

func TestPATCLI(t *testing.T) {
	state, dir := t.TempDir(), t.TempDir()
	var o, e bytes.Buffer
	run := func(args ...string) int {
		o.Reset()
		e.Reset()
		return pat(args, &o, &e)
	}
	f := func(n string) string { return filepath.Join(dir, n) }
	if code := run("add", "--state", state, "--name", "laptop", "--out", f("a")); code != 0 || !strings.Contains(o.String(), "acts as admin, until ") {
		t.Fatalf("add: %d %q %q", code, o.String(), e.String())
	}
	raw, err := os.ReadFile(f("a"))
	tok := strings.TrimSpace(string(raw))
	if err != nil || !strings.HasPrefix(tok, "cuttle_pat_") {
		t.Fatalf("the token file: %v", err)
	}
	if fi, _ := os.Stat(f("a")); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	printed := o.String() + e.String()
	ts, err := runnertoken.ListPATs(state)
	if err != nil || len(ts) != 1 || ts[0].ExpiresAt.Sub(ts[0].CreatedAt).Round(24*time.Hour) != 90*24*time.Hour {
		t.Errorf("entry %+v %v", ts, err)
	}
	for name, args := range map[string][]string{
		"a second live one": {"add", "--state", state, "--name", "laptop", "--out", f("b")},
		"over a year":       {"add", "--state", state, "--name", "x", "--out", f("b"), "--days", "366"},
		"never expires":     {"add", "--state", state, "--name", "x", "--out", f("b"), "--days", "0"},
		"unknown owner":     {"add", "--state", state, "--name", "x", "--out", f("b"), "--owner", "mallory"},
		"file exists":       {"add", "--state", state, "--name", "x", "--out", f("a")},
		"no out":            {"add", "--state", state, "--name", "x"},
		"no name":           {"add", "--state", state, "--out", f("b")},
		"no state":          {"list"},
		"bad state":         {"list", "--state", f("none")},
		"revoke nothing":    {"revoke", "--state", state, "--name", "desk"},
		"no command":        {},
		"unknown command":   {"show", "--state", state},
	} {
		if code := run(args...); code == 0 {
			t.Errorf("%s: allowed", name)
		}
		printed += o.String() + e.String()
		if _, err := os.Stat(f("b")); err == nil {
			t.Errorf("%s: a token file left", name)
			os.Remove(f("b"))
		}
	}
	if code := run("list", "--state", state); code != 0 || !strings.Contains(o.String(), "laptop") || !strings.Contains(o.String(), "live") {
		t.Errorf("list: %d %q", code, o.String())
	}
	printed += o.String()
	if code := run("revoke", "--state", state, "--name", "laptop"); code != 0 {
		t.Errorf("revoke: %d %q", code, e.String())
	}
	if code := run("list", "--state", state); code != 0 || !strings.Contains(o.String(), "revoked 2") {
		t.Errorf("list after: %d %q", code, o.String())
	}
	if code := run("add", "--state", state, "--name", "laptop", "--days", "1", "--out", f("c")); code != 0 {
		t.Errorf("the name again: %d %q", code, e.String())
	}
	if printed += o.String(); strings.Contains(printed, "cuttle_pat_") {
		t.Error("a token was printed")
	}
}

// The whole way: a token from `cuttle pat add`, a real `cuttle serve`, an
// MCP client, the log line; then revoked while serve runs.
func TestMCPEndToEnd(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
	e.script("naut", servingNaut(t))
	cli := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(e.cuttle, append([]string{"pat"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("cuttle pat %v: %v %s", args, err, out)
		}
	}
	out := filepath.Join(e.tmp, "pat")
	cli("add", "--state", e.state, "--name", "laptop", "--out", out)
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	tok := strings.TrimSpace(string(raw))
	srv := e.serve(nil)

	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := c.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: e.origin + front.AgentPath, DisableStandaloneSSE: true,
		HTTPClient: &http.Client{Transport: withBearer(tok)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_system"})
	if err != nil || res.IsError {
		t.Fatalf("get_system: %v %+v", err, res)
	}
	var v struct {
		Instance string
		Units    []api.UnitV1
	}
	if b, _ := json.Marshal(res.StructuredContent); json.Unmarshal(b, &v) != nil || v.Instance != "a" || len(v.Units) != 1 ||
		v.Units[0].Unit != "lift" || v.Units[0].Health != api.OK || v.Units[0].Commit == "" {
		t.Errorf("get_system: %s", b)
	}
	// The other tools reach the store and the units: serve wires them.
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
		bad  bool
	}{
		{"list_requests", nil, `"requests":[]`, false},
		{"get_request", map[string]any{"id": "r-20261215-0001"}, "no such request", true},
		{"read_program", map[string]any{"unit": "lift"}, `"total_lines":1`, false},
		{"read_tags", map[string]any{"unit": "other", "tags": []string{"*"}}, "no such unit is running", true},
	} {
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
		if err != nil {
			t.Fatalf("%s: %v", c.tool, err)
		}
		if s := res.Content[0].(*mcp.TextContent).Text; res.IsError != c.bad || !strings.Contains(s, c.want) {
			t.Errorf("%s %v: %s, want %s", c.tool, c.args, s, c.want)
		}
	}
	// A request filed, seen and refused a comment while it waits.
	file := func(unit string) (string, bool) {
		t.Helper()
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "file_request", Arguments: map[string]any{"text": "Trip on high level", "unit": unit}})
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}
	if s, bad := file("other"); !bad || !strings.Contains(s, "no such unit is running") {
		t.Errorf("a unit that isn't there: %s", s)
	}
	s, bad := file("lift")
	var filed struct{ ID, Unit string }
	if bad || json.Unmarshal([]byte(s), &filed) != nil || filed.Unit != "lift" {
		t.Fatalf("file_request: %s", s)
	}
	for tool, want := range map[string]string{"get_request": `"via_agent":"laptop"`, "comment": "request is queued"} {
		args := map[string]any{"id": filed.ID}
		if tool == "comment" {
			args["text"] = "x"
		}
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, want) {
			t.Errorf("%s: %v %+v", tool, err, res)
		}
	}
	waitFor(t, "the write's log line", 5*time.Second, func() bool {
		return strings.Contains(srv.out.String(), "admin via agent (laptop): file_request "+filed.ID+": ok")
	})
	waitFor(t, "the log line", 5*time.Second, func() bool {
		return strings.Contains(srv.out.String(), "admin via agent (laptop): get_system: ok")
	})
	stdio := viaHelper(t, e, out, filed.ID)
	cli("revoke", "--state", e.state, "--name", "laptop")
	if _, err := stdio.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_system"}); err == nil || !strings.Contains(err.Error(), "Cuttle refused the token") {
		t.Errorf("a revoked token through cuttle-mcp: %v", err)
	}
	if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_system"}); err == nil {
		t.Error("a revoked token still works")
	}
	if strings.Contains(srv.out.String(), tok) {
		t.Error("the token is in serve's log")
	}
}

// viaHelper starts cuttle-mcp as Claude Desktop does and asks the same serve
// through it: the SDK's client in today's protocol, and by hand in the one
// before, which starts with initialize. filed is the request that the same
// person's agent filed a moment ago.
func viaHelper(t *testing.T, e *e2e, tokenFile, filed string) *mcp.ClientSession {
	t.Helper()
	bin := filepath.Join(e.tmp, "cuttle-mcp")
	if out, err := exec.Command("go", "build", "-o", bin, "../cuttle-mcp").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v %s", err, out)
	}
	args := []string{"--url", e.origin, "--token-file", tokenFile}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).
		Connect(t.Context(), &mcp.CommandTransport{Command: exec.Command(bin, args...)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	if v := cs.InitializeResult().ProtocolVersion; v != "2026-07-28" {
		t.Errorf("the protocol is %s", v)
	}
	ls, err := cs.ListTools(t.Context(), nil)
	if err != nil || len(ls.Tools) < 9 {
		t.Fatalf("tools: %v %+v", err, ls)
	}
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_system"})
	if err != nil || res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"unit":"lift"`) {
		t.Errorf("get_system: %v %+v", err, res)
	}
	res, err = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_request", Arguments: map[string]any{"id": "r-20261215-9999"}})
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "no such request") {
		t.Errorf("a refusal: %v %+v", err, res)
	}
	// The same words again, as from a client that lost the first answer.
	res, err = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "file_request", Arguments: map[string]any{"text": "Trip on high level", "unit": "lift"}})
	if err != nil || res.IsError {
		t.Fatalf("filing again: %v %+v", err, res)
	}
	if s := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(s, `"already_filed":true`) || !strings.Contains(s, `"id":"`+filed+`"`) {
		t.Errorf("filing again: %s, want %s", s, filed)
	}

	cmd := exec.Command(bin, args...)
	in, _ := cmd.StdinPipe()
	outPipe, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(outPipe)
	lines.Buffer(nil, 1<<20)
	for _, c := range []struct{ send, want string }{
		{`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"old","version":"1"}}}`, `"protocolVersion":"2025-11-25"`},
		{`{"jsonrpc":"2.0","method":"notifications/initialized"}`, ""},
		{`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_system","arguments":{}}}`, `"unit":"lift"`},
	} {
		fmt.Fprintln(in, c.send)
		if c.want != "" && (!lines.Scan() || !strings.Contains(strings.ReplaceAll(lines.Text(), `\"`, `"`), c.want)) {
			t.Errorf("%s: %s", c.send, lines.Text())
		}
	}
	in.Close()
	if lines.Scan() {
		t.Errorf("one line too many: %s", lines.Text())
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("cuttle-mcp ended with %v", err)
	}
	return cs
}

type withBearer string

func (b withBearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}
