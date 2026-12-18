package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/mcpserver"
	"github.com/joyautomation/cuttle/internal/unitread"
)

// The MCP server's unit tools against a real controller (CUTTLE_TEST_NAUT):
// the field names, the enumerations, the index of an array's element and
// the force table are the controller's, not our reading of its code.
func TestUnitToolsOnARealController(t *testing.T) {
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		skipUnlessLocal(t, "CUTTLE_TEST_NAUT is not set")
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "unitread"))); err != nil {
		t.Fatal(err)
	}
	addr := freeAddr(t)
	cmd := exec.Command(naut, "run", "-m", "nautilus.yaml")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "NAUTILUS_ADDR="+addr)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	tcp, err := net.ResolveTCPAddr("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	s := mcpserver.New(noCuttle{}, &unitread.Reader{Port: func(u string) int {
		if u == "lift" {
			return tcp.Port
		}
		return 0
	}}, t.Logf)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeAgent(w, r, api.Caller{User: "admin", From: authz.Agent, Token: "laptop"})
	}))
	t.Cleanup(srv.Close)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: srv.URL, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	call := func(tool string, args map[string]any) (string, bool) {
		t.Helper()
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			return res.Content[0].(*mcp.TextContent).Text, true
		}
		b, _ := json.Marshal(res.StructuredContent)
		return string(b), false
	}
	waitFor(t, "the alarm", 20*time.Second, func() bool {
		s, bad := call("read_alarms", map[string]any{"unit": "lift"})
		return !bad && strings.Contains(s, `"id":"HH"`)
	})
	resp, err := http.Post("http://"+addr+"/api/forces", "application/json", strings.NewReader(`{"name":"Bank[2]","value":7}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("the force: %v %v", resp, err)
	}
	resp.Body.Close()
	resp, err = http.Post("http://"+addr+"/api/alarms/ack", "application/json", strings.NewReader(`{"ids":["HH"],"by":"bob"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("the ack: %v %v", resp, err)
	}
	resp.Body.Close()

	for _, c := range []struct {
		tool string
		args map[string]any
		want []string
		not  []string
	}{
		{"read_tags", map[string]any{"tags": []string{"Level", "P*", "Note", "High"}}, []string{
			`{"description":{"untrusted_text":"Tank level"},"engineering_unit":"m","name":"Level","type":"REAL","value":4.5}`,
			`{"name":"P101.Mode","text":{"untrusted_text":"Auto"},"type":"PumpMode"}`,
			`{"name":"P101.Speed","value":0}`, `"quality_known":true`, `[key-shaped string hidden]`,
		}, []string{"AAAABBBB", "Bank", "Low", "types_unread"}},
		// The second element is [2] to the program, which counts from 1.
		{"read_tags", map[string]any{"tags": []string{"Bank"}}, []string{`{"forced":true,"name":"Bank[2]","value":7}`, `"name":"Bank[#2]"`}, []string{"Bank[#3]", "Level"}},
		{"read_tags", map[string]any{"tags": []string{"None*"}}, []string{`"values":[]`, `"total_rows":0`}, []string{"Bank"}},
		{"read_alarms", nil, []string{`"active":1`, `"priority":"high"`, `"acknowledged_by":"bob"`, `"condition":true`, `"notes":{"untrusted_text":"Call the operator"}`, `"active_at":"20`}, nil},
		{"read_alarms", map[string]any{"from": time.Now().Add(-time.Hour).Format(time.RFC3339)}, []string{`"events":[{`, `"kind":"active"`, `"id":"HH"`}, []string{"truncated"}},
		{"read_program", map[string]any{"task": "slow"}, []string{`"task":"slow"`, `"program":"Slow"`, `"language":"st"`, `"edited_online":false`, `PumpMode : (Off, Hand, Auto);`, `{"program":"Main","task":"main"}`, `"total_lines":10`}, []string{"truncated"}},
		{"read_program", nil, []string{`"task":"main"`}, nil},
	} {
		args := map[string]any{"unit": "lift"}
		for k, v := range c.args {
			args[k] = v
		}
		s, bad := call(c.tool, args)
		for _, w := range c.want {
			if bad || !strings.Contains(s, w) {
				t.Errorf("%s %v: no %s in %s", c.tool, c.args, w, s)
			}
		}
		for _, n := range c.not {
			if strings.Contains(s, n) {
				t.Errorf("%s %v: %s in %s", c.tool, c.args, n, s)
			}
		}
	}
	// Newest first, as the tool says: a page that doesn't hold them all
	// keeps the newest, and the next is asked for up to its oldest.
	hour := time.Now().Add(-time.Hour).Format(time.RFC3339)
	got, _ := call("read_alarms", map[string]any{"unit": "lift", "from": hour})
	if ack, active := strings.Index(got, `"kind":"ack"`), strings.Index(got, `"kind":"active"`); ack < 0 || active < ack {
		t.Errorf("the journal isn't newest first: %s", got)
	}
	got, _ = call("read_alarms", map[string]any{"unit": "lift", "from": hour, "limit": 1})
	if !strings.Contains(got, `"kind":"ack"`) || strings.Contains(got, `"kind":"active"`) || !strings.Contains(got, `"truncated":true`) {
		t.Errorf("a page of one: %s", got)
	}
	// And on, by its cursor, until there is none: each event once.
	var all []string
	args := map[string]any{"unit": "lift", "from": hour, "limit": 1}
	for range 20 {
		var p struct {
			Events     []struct{ ID, Kind string }
			NextCursor string `json:"next_cursor"`
		}
		got, bad := call("read_alarms", args)
		if bad || json.Unmarshal([]byte(got), &p) != nil || len(p.Events) != 1 {
			t.Fatalf("a page after %v: %s", all, got)
		}
		all = append(all, p.Events[0].ID+" "+p.Events[0].Kind)
		if args["cursor"] = p.NextCursor; p.NextCursor == "" {
			break
		}
	}
	var whole struct{ Events []struct{ ID, Kind string } }
	got, _ = call("read_alarms", map[string]any{"unit": "lift", "from": hour})
	if err := json.Unmarshal([]byte(got), &whole); err != nil || len(whole.Events) < 2 || len(all) != len(whole.Events) {
		t.Errorf("by pages of one: %v, whole: %s", all, got)
	}
	// Anyone at the controller can shelve until any time. It hides no alarm.
	resp, err = http.Post("http://"+addr+"/api/alarms/shelve", "application/json", strings.NewReader(`{"id":"HH","until":"99999999999999999","by":"mallory"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("the shelf: %v %v", resp, err)
	}
	resp.Body.Close()
	if got, bad := call("read_alarms", map[string]any{"unit": "lift"}); bad || !strings.Contains(got, `"id":"HH"`) || !strings.Contains(got, `"shelved_until":"9999-12-31T23:59:59Z"`) {
		t.Errorf("after a shelf without end: %s", got)
	}
	for want, c := range map[string]struct {
		tool string
		args map[string]any
	}{
		"the unit has no such task":    {"read_program", map[string]any{"unit": "lift", "task": "nope"}},
		"the unit refused a tag":       {"read_tags", map[string]any{"unit": "lift", "tags": []string{"[a"}}},
		"can't be blank or hold a com": {"read_tags", map[string]any{"unit": "lift", "tags": []string{","}}},
		"no such unit is running":      {"read_alarms", map[string]any{"unit": "other"}},
		"give 1 to 40 tag patterns":    {"read_tags", map[string]any{"unit": "lift", "tags": []string{}}},
	} {
		if s, bad := call(c.tool, c.args); !bad || !strings.Contains(s, want) {
			t.Errorf("%s %v: %s, want %q", c.tool, c.args, s, want)
		}
	}
}
