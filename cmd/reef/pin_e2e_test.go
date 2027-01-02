package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/front"
	"github.com/joyautomation/reef/internal/pin/pintest"
)

// pinnedPair is a builder a and b, which has joined and knows the git server and the builder's address by their keys alone: no
// CA signed either certificate.
type pinnedPair struct {
	*pair
	a             *client // at the builder's page
	gits, runners *pintest.Server
	gitKey, toKey pintest.Key
	filed         atomic.Int32 // the requests from b's pages that arrived at runners
	tokenFile     string       // for reports and requests
}

func newPinnedPair(t *testing.T) *pinnedPair {
	t.Helper()
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	p := newPair(t, "--runner-addr", addr)
	q := &pinnedPair{pair: p, a: p.login(p.origin, p.frontToken)}
	waitFor(t, "the first go-ahead", 30*time.Second, func() bool { return gitOut(t, p.server, "for-each-ref", "refs/reef/go") != "" })
	p.add(true, "b", "b.join")
	p.join()
	q.tokenFile = filepath.Join(p.tmp, "b.token")
	p.run(true, "instance-token", "add", "--state", p.e2e.state, "--name", "b", "--out", q.tokenFile, "--requests")

	q.gitKey, q.toKey = pintest.NewKey(t), pintest.NewKey(t)
	gitCert, toCert := q.gitKey.Cert(t, nil, nil), q.toKey.Cert(t, nil, nil)
	q.gits = pintest.Serve(t, &gitCert, 0, func(w http.ResponseWriter, r *http.Request) {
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
	q.runners = pintest.Serve(t, &toCert, 0, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == front.FiledPath {
			q.filed.Add(1)
		}
		to.ServeHTTP(w, r)
	})
	// The last of two --follow counts, and follow gives its own first.
	p.tell = []string{"--follow", q.gits.URL + "/plant.git", "--follow-pin", q.gitKey.Pin(t).String(),
		"--report", q.runners.URL, "--report-token-file", q.tokenFile, "--report-pin", q.toKey.Pin(t).String()}
	return q
}

// runs says whether the builder hears that b runs the go-ahead with that number.
func (p *pinnedPair) runs(number uint64) func() bool {
	return func() bool {
		p.t.Helper()
		var st api.InstanceStatus
		if code, out := p.a.do("GET", "/_reef/api/instance", "", nil); code != http.StatusOK || json.Unmarshal(out, &st) != nil || len(st.Instances) != 1 {
			p.t.Fatalf("instance: %d %s", code, out)
		}
		s := st.Instances[0]
		return s.Heard == api.HeardNow && s.Number == number && len(s.Units) == 1 && s.Units[0].State == api.ReportedRuns
	}
}

// follows is what b's page says of the two servers.
func (p *pinnedPair) follows(c *client) api.Follows {
	p.t.Helper()
	var st api.InstanceStatus
	if code, out := c.do("GET", "/_reef/api/instance", "", nil); code != http.StatusOK || json.Unmarshal(out, &st) != nil || st.Follows == nil || st.Follows.Reports == nil {
		p.t.Fatalf("b's page: %d %s", code, out)
	}
	return *st.Follows
}

// file has a person write a request on b's page, and gives the answer's status.
func (p *pinnedPair) file(c *client, text string) int {
	p.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("text", text)
	mw.WriteField("where", `{"page":"/"}`)
	mw.Close()
	code, out := c.do("POST", "/_reef/api/requests", mw.FormDataContentType(), &body)
	p.t.Logf("filed %q: %d %s", text, code, out)
	return code
}

// Each of the two servers gets another key while b runs, and then the first one back.
func TestAnInstanceWithPins(t *testing.T) {
	p := newPinnedPair(t)
	gits, runners := p.gits, p.runners
	f, c := p.follow()
	waitFor(t, "the builder to hear of the first version", 2*time.Minute, p.runs(1))
	p.approve(p.a)
	waitFor(t, "the change to reach b", 2*time.Minute, p.runs(2))

	if code := p.file(c, "with the right key"); code != http.StatusCreated || p.filed.Load() != 1 {
		t.Errorf("a request from b: %d, and %d arrived", code, p.filed.Load())
	}

	// Another key, one after the other: nothing more arrives, the page says why, and the unit runs on.
	gits.Change(pintest.NewKey(t).Cert(t, nil, nil))
	runners.Change(pintest.NewKey(t).Cert(t, nil, nil))
	time.Sleep(time.Second) // what was on its way
	asked, told := gits.Requests.Load(), runners.Requests.Load()
	waitFor(t, "b to say that its report goes to another key", time.Minute, func() bool { return strings.Contains(p.follows(c).Reports.Trouble, "--report-pin") })
	tried := gits.Conns.Load()
	waitFor(t, "b to ask the git server again", time.Minute, func() bool { return gits.Conns.Load() > tried+1 })
	if a, b := gits.Requests.Load(), runners.Requests.Load(); a != asked || b != told {
		t.Errorf("with another key %d requests arrived at the git server, and %d reports", a-asked, b-told)
	}
	if code := p.file(c, "with another key"); code < 400 || p.filed.Load() != 1 || runners.Requests.Load() != told {
		t.Errorf("a request with another key: %d, and %d arrived", code, p.filed.Load()-1)
	}
	if n := p.edits(c); n != 1 {
		t.Errorf("the unit runs %d edits", n)
	}
	gits.Change(p.gitKey.Cert(t, nil, nil))
	runners.Change(p.toKey.Cert(t, nil, nil))
	heard := runners.Requests.Load()
	waitFor(t, "the reports to go on", time.Minute, func() bool { return runners.Requests.Load() > heard && p.follows(c).Reports.Trouble == "" })

	// The tokens are in no log and no git call.
	own, err := os.ReadFile(p.tokenFile)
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
	if !strings.Contains(string(log), "http.pinnedPubkey="+p.gitKey.Pin(t).String()) {
		t.Error("git wasn't told the pin")
	}
}

// A git that passes over the pin: b starts all the same, on the version that it has, and asks the git server nothing. Its reports and
// requests go on. Once git is put right it follows again, without a restart.
func TestAnInstanceWhoseGitKeepsToNoPin(t *testing.T) {
	p := newPinnedPair(t)
	p.staysWell()
	f, c := p.follow()
	waitFor(t, "the builder to hear of the first version", 2*time.Minute, p.runs(1))
	f.stop(t, syscall.SIGTERM, false)
	waitFor(t, "the last connection to the git server to be done", 10*time.Second, func() bool { n := p.gits.Conns.Load(); time.Sleep(time.Second); return n == p.gits.Conns.Load() })

	bin := filepath.Join(p.tmp, "gitbin", "git")
	good, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	put := func(text string) { // in one step: b starts git meanwhile
		t.Helper()
		if err := os.Rename(p.script("git.new", text), bin); err != nil {
			t.Fatal(err)
		}
	}
	put(strings.Replace(string(good), "\nexec ", "\nfor a do shift; case \"$a\" in http.pinnedPubkey=*) a=x.y=z;; esac; set -- \"$@\" \"$a\"; done\nexec ", 1))
	asked, told := p.gits.Conns.Load(), p.runners.Requests.Load()
	const why = "can't be held to a pin"
	f, c = p.follow()
	waitFor(t, "b's page to say why it doesn't follow", time.Minute, func() bool { return strings.Contains(p.follows(c).Trouble, why) })
	waitFor(t, "its unit to run", time.Minute, func() bool { return p.edits(c) == 0 && p.follows(c).WithoutServer })
	waitFor(t, "its reports to arrive", time.Minute, func() bool { return p.runners.Requests.Load() > told+1 && p.runs(1)() })
	if code := p.file(c, "without git"); code != http.StatusCreated {
		t.Errorf("a request: %d", code)
	}
	time.Sleep(7 * time.Second) // for one more try
	if n := p.gits.Conns.Load() - asked; n != 0 {
		t.Errorf("the git server got %d connections", n)
	}
	if n := strings.Count(f.out.String(), why); n != 1 {
		t.Errorf("the log says why %d times: %s", n, f.out)
	}

	put(string(good))
	waitFor(t, "b to follow again", time.Minute, func() bool { n := p.follows(c); return n.Trouble == "" && n.HeardAt != nil && !n.WithoutServer })
	p.approve(p.a)
	waitFor(t, "a change to reach b", 2*time.Minute, p.runs(2))
}
