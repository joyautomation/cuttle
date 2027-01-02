package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
)

// Two real serves on two hosts, and one browser: what a person types on b's pages, with its
// file, is a request on the builder, its row leads to the card there, and b's pages can do
// nothing else there, also with a good session. With the builder gone the page keeps the text.
// It needs overlay/ built and Playwright; without them it skips, unless REEF_TEST_BROWSER=1.
func TestRequestsFromAnInstancesPageInBrowser(t *testing.T) {
	need := func(format string, a ...any) {
		t.Helper()
		if os.Getenv("REEF_TEST_BROWSER") == "1" {
			t.Fatalf(format, a...)
		}
		t.Skipf(format, a...)
	}
	root, _ := filepath.Abs("../../overlay")
	if _, err := os.Stat(filepath.Join(root, "node_modules", "@playwright")); err != nil {
		need("overlay/node_modules has no Playwright")
	}
	if b, err := os.ReadFile(filepath.Join(root, "dist", "overlay.js")); err != nil || len(b) < 10_000 {
		need("the overlay is not built: run npm run build in overlay/")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		need("no node")
	}

	// A browser takes any name below localhost to this machine, so the builder has a host of
	// its own, with its own cookies, and an address that Reef gives to others.
	runners, addr := fmt.Sprintf("127.0.0.1:%d", freePort(t)), fmt.Sprintf("127.0.0.1:%d", freePort(t))
	p := newPair(t, "--runner-addr", runners, "--addr", addr, "--front-origin", "http://builder.localhost:"+addr[strings.LastIndex(addr, ":")+1:])
	p.origin = "http://builder.localhost:" + addr[strings.LastIndex(addr, ":")+1:]
	jar, _ := cookiejar.New(nil)
	b := &client{t: t, origin: p.origin, hc: &http.Client{Jar: jar, Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}}}}
	if st, out := b.do("POST", "/_reef/login", "application/json", strings.NewReader(`{"token":"`+p.frontToken+`"}`)); st != http.StatusNoContent {
		t.Fatalf("login: %d %s", st, out)
	}
	waitFor(t, "the first go-ahead", 30*time.Second, func() bool { return gitOut(t, p.server, "for-each-ref", "refs/reef/go") != "" })
	p.add(true, "b", "b.join")
	p.join()
	token := filepath.Join(p.tmp, "b.token")
	p.run(true, "instance-token", "add", "--state", p.e2e.state, "--name", "b", "--requests", "--out", token)
	p.tell = []string{"--report", "http://" + runners, "--report-token-file", token}
	_, c := p.follow()
	unit := ""
	waitFor(t, "well to run", 60*time.Second, func() bool {
		for _, u := range p.status(c).Units {
			unit = strings.TrimSuffix(u.URL, "/")
		}
		return unit != "" && p.edits(c) == 0 // it has no address before it runs
	})

	browse := func(phase string) (ids []string) {
		t.Helper()
		at, _ := json.Marshal(map[string]string{"builder": p.origin, "instance": p.bOrigin, "unit": unit,
			"builderToken": p.frontToken, "instanceToken": p.token, "profile": filepath.Join(p.tmp, "profile")})
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, node, filepath.Join(root, "e2e", "two-hosts.mjs"), phase, string(at))
		cmd.Dir = root
		var errs strings.Builder
		cmd.Stderr = &errs
		out, err := cmd.Output()
		if err != nil || json.Unmarshal(out, &ids) != nil {
			t.Fatalf("the browser, %s: %v\n%s%s", phase, err, out, errs.String())
		}
		return ids
	}
	ids := browse("file")
	if len(ids) != 2 || ids[0] == "" || ids[1] == "" || ids[0] == ids[1] {
		t.Fatalf("the requests: %q", ids)
	}
	for i, want := range []struct{ unit, page, text string }{{"", "/", "Edit well from the front"}, {"well", "/test/page", "Edit well from its page"}} {
		d := b.detail(ids[i])
		if d.Text != want.text || d.By != "admin on b" || d.FromInstance != "b" || d.Where.Instance != "b" || d.Where.Unit != want.unit || d.Where.Page != want.page {
			t.Errorf("request %d: %+v", i, d.Request)
		}
		if d.State == "rejected" || len(d.Attachments) != 1 || d.Attachments[0].Name != "hours.csv" {
			t.Errorf("request %d is %s with %+v", i, d.State, d.Attachments)
			continue
		}
		if st, out := b.do("GET", d.Attachments[0].URL, "", nil); st != http.StatusOK || string(out) != "pump,hours\n1,20\n" {
			t.Errorf("its file: %d %q", st, out)
		}
	}

	syscall.Kill(-p.builder.cmd.Process.Pid, syscall.SIGKILL)
	<-p.builder.done
	browse("gone")
	if st, out := c.do("GET", "/_reef/api/requests", "", nil); st != http.StatusServiceUnavailable || !strings.Contains(string(out), api.CodeNoBuilder) {
		t.Errorf("the list without the builder: %d %s", st, out)
	}
}
