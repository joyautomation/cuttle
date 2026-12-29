package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/report"
)

// b tells the builder what it runs: after an approval, one that its unit doesn't take, a stop
// of each of the two, and another token. What the builder shows is held against the program
// that b's controller has loaded.
func TestAnInstanceReports(t *testing.T) {
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	p := newPair(t, "--runner-addr", addr)
	b := p.login(p.origin, p.frontToken)
	// seen is what the builder's page says of b.
	seen := func() api.ReportedInstance {
		t.Helper()
		var st api.InstanceStatus
		if code, out := b.do("GET", "/_cuttle/api/instance", "", nil); code != http.StatusOK || json.Unmarshal(out, &st) != nil {
			t.Fatalf("instance: %d %s", code, out)
		}
		if len(st.Instances) != 1 || st.Instances[0].Name != "b" {
			t.Fatalf("the instances: %+v", st.Instances)
		}
		return st.Instances[0]
	}
	well := func(state string, number uint64) bool {
		s := seen()
		return s.Heard == api.HeardNow && s.Number == number && s.Newest == number && len(s.Units) == 1 && s.Units[0].Unit == "well" && s.Units[0].State == state
	}
	waitFor(t, "the first go-ahead", 30*time.Second, func() bool { return gitOut(t, p.server, "for-each-ref", "refs/cuttle/go") != "" })
	if s := seen(); s.Heard != api.HeardNever || len(s.Units) != 0 {
		t.Errorf("before b runs: %+v", s)
	}

	p.add(true, "b", "b.join")
	p.join()
	token := filepath.Join(p.tmp, "b.token")
	newToken := func() {
		out := token + ".new"
		p.run(true, "instance-token", "add", "--state", p.e2e.state, "--name", "b", "--out", out)
		if err := os.Rename(out, token); err != nil {
			t.Fatal(err)
		}
	}
	newToken()
	p.tell = []string{"--report", "http://" + addr, "--report-token-file", token}
	f, c := p.follow()
	// runs holds what the builder shows against the controller's own program.
	runs := func(state string, number uint64, edits int) {
		t.Helper()
		waitFor(t, "the builder to show well as "+state, 2*time.Minute, func() bool { return well(state, number) })
		src := gitOut(t, p.repo, "show", seen().Units[0].Commit+":units/well/programs/main.st")
		if n, own := strings.Count(src, "(* edited *)"), p.edits(c); n != edits || own != edits {
			t.Errorf("%s: the reported version has %d edits, the controller runs %d, not %d", state, n, own, edits)
		}
	}
	runs(api.ReportedRuns, 1, 0)
	one, _ := p.approve(b)
	runs(api.ReportedRuns, 2, 1)
	// says is what the card of a request has of b, and the list says the same of on.
	says := func(id, state, heard string, on bool) {
		t.Helper()
		d := b.detail(id)
		if len(d.Reported) != 1 || d.Reported[0].On != "b" || d.Reported[0].State != state || d.Reported[0].Heard != heard || (len(d.ReportedOn) == 1) != on || d.State != "unconfirmed" {
			t.Errorf("%s, not %s and %s: %s %+v on %v", id, state, heard, d.State, d.Reported, d.ReportedOn)
		}
		var l api.ListResponse
		if code, out := b.do("GET", "/_cuttle/api/requests", "", nil); code != http.StatusOK || json.Unmarshal(out, &l) != nil {
			t.Fatalf("list: %d %s", code, out)
		}
		for _, r := range l.Requests {
			if r.ID == id && (len(r.ReportedOn) == 1) != on {
				t.Errorf("%s in the list: on %v", id, r.ReportedOn)
			}
		}
	}
	says(one, api.ChangeRuns, api.HeardNow, true)
	two, _ := p.approve(b) // the fake naut never gets well with two edits
	runs(api.ReportedRefused, 3, 1)
	says(one, api.ChangeRuns, api.HeardNow, true)
	says(two, api.ChangeRefused, api.HeardNow, false)
	for _, id := range []string{one, two} {
		if d := b.detail(id); d.State != "unconfirmed" {
			t.Errorf("a report moved %s to %s", id, d.State)
		}
	}

	// With --runner-addr the front takes no report, not even with the right token.
	own, _ := os.ReadFile(token)
	req, err := http.NewRequest("POST", p.origin+report.Path, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(own)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	said, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(said), "--runner-addr") {
		t.Errorf("a report to the front: %d %s", resp.StatusCode, said)
	}

	// The token of another instance, which b has by mistake: b's page says it, and the builder
	// takes nothing from it, for either.
	other := filepath.Join(p.tmp, "c.token")
	p.run(true, "instance-token", "add", "--state", p.e2e.state, "--name", "c", "--out", other)
	if err := os.Rename(other, token); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "b's page to say that the token is another's", time.Minute, func() bool {
		return strings.Contains(p.status(c).Follows.Reports.Trouble, "it was made for another one")
	})
	if err := os.WriteFile(token, own, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "its own token to be taken", 30*time.Second, func() bool { return p.status(c).Follows.Reports.Trouble == "" })
	seen() // still b alone

	// Another token, and neither serve is started again.
	pids := pidsIn(t, p.state)
	p.run(true, "instance-token", "revoke", "--state", p.e2e.state, "--name", "b")
	trouble := func() string { return p.status(c).Follows.Reports.Trouble }
	waitFor(t, "b's page to say that its token is refused", time.Minute, func() bool { return strings.Contains(trouble(), "instance-token add") })
	newToken()
	waitFor(t, "the new token to be used", 30*time.Second, func() bool { return trouble() == "" })

	// The builder is gone: b's page says so, and its controller runs on.
	p.builder.cmd.Process.Signal(syscall.SIGTERM)
	<-p.builder.done
	waitFor(t, "b's page to say that the builder is gone", time.Minute, func() bool { return trouble() != "" })
	if now := pidsIn(t, p.state); len(pids) != 1 || !slices.Equal(now, pids) || p.edits(c) != 1 {
		t.Errorf("b's controllers were %v and are %v", pids, now)
	}

	// b is gone too. The builder comes back and knows what it heard, and that it was then.
	f.cmd.Process.Signal(syscall.SIGTERM)
	<-f.done
	p.startBuilder()
	b = p.login(p.origin, p.frontToken)
	s := seen()
	if s.Heard != api.HeardOnce || s.At == nil || s.Number != 3 || len(s.Units) != 1 {
		t.Errorf("after a restart of the builder: %+v", s)
	}
	says(one, api.ChangeRuns, api.HeardOnce, false)
	f, c = p.follow()
	runs(api.ReportedRefused, 3, 1)
	if s := seen(); s.Twice || s.Back || s.ClockOff != 0 || s.Units[0].Unknown {
		t.Errorf("a warning after plain restarts: %+v", s)
	}

	// The change that well didn't take is reverted. What b runs then comes after it, without it.
	st, out := b.do("POST", "/_cuttle/api/requests/"+two+"/revert", "application/json", strings.NewReader("{}"))
	var rv api.CreateResponse
	if st != http.StatusCreated || json.Unmarshal(out, &rv) != nil {
		t.Fatalf("revert: %d %s", st, out)
	}
	p.approveID(b, rv.ID)
	runs(api.ReportedRuns, 4, 1)
	says(two, api.ChangeRuns, api.HeardNow, false)
	says(rv.ID, api.ChangeRuns, api.HeardNow, true)
	says(one, api.ChangeRuns, api.HeardNow, true)
	f.cmd.Process.Signal(syscall.SIGTERM)
	<-f.done
	was := time.Now()
	waitFor(t, "b to count as silent", 90*time.Second, func() bool { return seen().Heard == api.HeardOnce })
	if s := seen(); s.At == nil || time.Since(was) < 40*time.Second || len(s.Units) != 1 {
		t.Errorf("silent after %s: %+v", time.Since(was), s)
	}
	says(one, api.ChangeRuns, api.HeardOnce, false)
}
