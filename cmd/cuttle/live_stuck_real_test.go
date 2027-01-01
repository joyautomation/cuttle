package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/mcpserver"
	"github.com/joyautomation/cuttle/internal/unitread"
)

// A task that hangs: the context and the tag tool both say its values are old.
// The controller gives up on one loop after a million passes, not on two. It hangs only after some
// scans: naut waits at its start for the first one of each task.
func TestAStuckTaskIsSaid(t *testing.T) {
	var tool string
	s := liveSectionFromUnit(t, func(dir, man string) string {
		src := "PROGRAM Slow\nVAR i : DINT; n : DINT; END_VAR\nn := n + 1;\nWHILE n > 5 DO\n  i := 0;\n  WHILE i < 900000 DO i := i + 1; END_WHILE;\nEND_WHILE;\nLow := Level < 1.0;\nEND_PROGRAM\n"
		if err := os.WriteFile(filepath.Join(dir, "slow.st"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		return man
	}, func(addr string) {
		waitFor(t, "a stuck task", 20*time.Second, func() bool {
			var st unitread.State
			json.Unmarshal([]byte(apiAnswer(addr, "/api/state")), &st)
			return slices.ContainsFunc(st.Stuck, func(x unitread.StuckTask) bool { return x.Task == "slow" })
		})
		tool = readTags(t, addr, "Level")
	})
	want := regexp.MustCompile("Task `slow` has not scanned since `20[0-9-]+T[0-9:]+Z`: what it writes is old, not live\\.\n")
	if !want.MatchString(s) {
		t.Errorf("no %s in:\n%s", want, s)
	}
	for _, w := range []string{`"not_scanning":[{`, `"task":"slow"`, `"since":"20`} {
		if !strings.Contains(tool, w) {
			t.Errorf("no %s in %s", w, tool)
		}
	}
}

// readTags is read_tags' answer about the controller on addr.
func readTags(t *testing.T, addr, pattern string) string {
	t.Helper()
	_, p, _ := net.SplitHostPort(addr)
	port, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	s := mcpserver.New(noCuttle{}, &unitread.Reader{Port: func(string) int { return port }}, t.Logf)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeAgent(w, r, api.Caller{User: "admin", From: authz.Agent, Token: "laptop"})
	}))
	defer srv.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: srv.URL, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "read_tags", Arguments: map[string]any{"unit": "lift", "tags": []string{pattern}}})
	if err != nil || res.IsError {
		t.Fatal(err, res)
	}
	b, _ := json.Marshal(res.StructuredContent)
	return string(b)
}
