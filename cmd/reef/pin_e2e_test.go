package main

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/pin/pintest"
)

// b knows the git server and the builder's address by their keys alone: no CA signed either certificate. Then each of the
// two gets another key while b runs, and the first one back.
func TestAnInstanceWithPins(t *testing.T) {
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	p := newPair(t, "--runner-addr", addr)
	b := p.login(p.origin, p.frontToken)
	waitFor(t, "the first go-ahead", 30*time.Second, func() bool { return gitOut(t, p.server, "for-each-ref", "refs/reef/go") != "" })
	p.add(true, "b", "b.join")
	p.join()
	tokenFile := p.reports(addr)

	gitKey, toKey := pintest.NewKey(t), pintest.NewKey(t)
	gitCert, toCert := gitKey.Cert(t, nil, nil), toKey.Cert(t, nil, nil)
	gits := pintest.Serve(t, &gitCert, 0, func(w http.ResponseWriter, r *http.Request) {
		if _, pass, _ := r.BasicAuth(); pass != e2eToken {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		args := []string{"upload-pack", "--stateless-rpc", p.server}
		if r.Method == http.MethodGet {
			args = []string{"upload-pack", "--stateless-rpc", "--http-backend-info-refs", p.server}
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			io.WriteString(w, "001e# service=git-upload-pack\n0000")
		} else {
			w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		}
		c := exec.Command("git", args...)
		c.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
		c.Stdin, c.Stdout = r.Body, w
		if r.Header.Get("Content-Encoding") == "gzip" {
			if z, err := gzip.NewReader(r.Body); err == nil {
				c.Stdin = z
			}
		}
		c.Run()
	})
	to := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(&url.URL{Scheme: "http", Host: addr})
		r.Out.Host = addr
	}}
	runners := pintest.Serve(t, &toCert, 0, to.ServeHTTP)
	// The last of two --follow counts, and follow gives its own first.
	p.tell = []string{"--follow", gits.URL + "/plant.git", "--follow-pin", gitKey.Pin(t).String(),
		"--report", runners.URL, "--report-token-file", tokenFile, "--report-pin", toKey.Pin(t).String()}
	f, c := p.follow()

	seen := func() (s api.ReportedInstance) {
		t.Helper()
		var st api.InstanceStatus
		if code, out := b.do("GET", "/_reef/api/instance", "", nil); code != http.StatusOK || json.Unmarshal(out, &st) != nil || len(st.Instances) != 1 {
			t.Fatalf("instance: %d %s", code, out)
		}
		return st.Instances[0]
	}
	runs := func(number uint64) func() bool {
		return func() bool {
			s := seen()
			return s.Heard == api.HeardNow && s.Number == number && len(s.Units) == 1 && s.Units[0].State == api.ReportedRuns
		}
	}
	follows := func() api.Follows {
		t.Helper()
		var st api.InstanceStatus
		if code, out := c.do("GET", "/_reef/api/instance", "", nil); code != http.StatusOK || json.Unmarshal(out, &st) != nil || st.Follows == nil || st.Follows.Reports == nil {
			t.Fatalf("b's page: %d %s", code, out)
		}
		return *st.Follows
	}
	waitFor(t, "the builder to hear of the first version", 2*time.Minute, runs(1))
	p.approve(b)
	waitFor(t, "the change to reach b", 2*time.Minute, runs(2))

	// Another key, one after the other: nothing more arrives, the page says why, and the unit runs on.
	gits.Change(pintest.NewKey(t).Cert(t, nil, nil))
	runners.Change(pintest.NewKey(t).Cert(t, nil, nil))
	time.Sleep(time.Second) // what was on its way
	asked, told := gits.Requests.Load(), runners.Requests.Load()
	waitFor(t, "b to say that its report goes to another key", time.Minute, func() bool { return strings.Contains(follows().Reports.Trouble, "--report-pin") })
	tried := gits.Conns.Load()
	waitFor(t, "b to ask the git server again", time.Minute, func() bool { return gits.Conns.Load() > tried+1 })
	if a, b := gits.Requests.Load(), runners.Requests.Load(); a != asked || b != told {
		t.Errorf("with another key %d requests arrived at the git server, and %d reports", a-asked, b-told)
	}
	if n := p.edits(c); n != 1 {
		t.Errorf("the unit runs %d edits", n)
	}
	gits.Change(gitKey.Cert(t, nil, nil))
	runners.Change(toKey.Cert(t, nil, nil))
	heard := runners.Requests.Load()
	waitFor(t, "the reports to go on", time.Minute, func() bool { return runners.Requests.Load() > heard && follows().Reports.Trouble == "" })

	// The tokens are in no log and no git call.
	own, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(p.gitLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{e2eToken, strings.TrimSpace(string(own))} {
		if strings.Contains(f.out.String(), secret) || strings.Contains(string(log), secret) {
			t.Error("a token is in a log or in a git call")
		}
	}
	if !strings.Contains(string(log), "http.pinnedPubkey="+gitKey.Pin(t).String()) {
		t.Error("git wasn't told the pin")
	}
}
