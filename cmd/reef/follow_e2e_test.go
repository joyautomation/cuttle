package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
)

const followedSystem = "version: 1\ninstances: [{name: a}, {name: b}]\n" +
	"assign: [{unit: lift, on: a}, {unit: well, on: b}]\nroles: [{role: builder, on: a}]\n"

// pair is two built Reefs, the builder a and b, which follows it over a file:// git server.
type pair struct {
	*e2e
	name, unit         string // of the one that follows, and of what it runs: b and well, unless a test has a third
	server, key, state string
	tokenFile          string // for the git server
	token              string // b's own, for its page
	gitLog             string // what each git of b's was asked for
	builder            *proc
	bOrigin            string // b's address, once it has started
	jar                http.CookieJar
	build, tell        []string // the builder's flags, and more of b's
	env                []string // more of the builder's environment
	on                 string   // the IP that b listens on, "" for 127.0.0.1
	goesOn             bool     // what signsFor signs names the go-ahead before it, as b needs once it obeys one
}

// newPair has a run and its agent edit well, which is b's. b hasn't joined yet. more are
// flags of the builder's.
func newPair(t *testing.T, more ...string) *pair {
	t.Helper()
	return newPairOf(t, followedSystem, []string{"well"}, more...)
}

// newPairOf is newPair with that system, whose agent edits all of these units.
func newPairOf(t *testing.T, system string, units []string, more ...string) *pair {
	t.Helper()
	return newPairWith(t, system, units, nil, more...)
}

// newPairWith is newPairOf with files of its own in the repo, before the builder's first start.
func newPairWith(t *testing.T, system string, units []string, own map[string]string, more ...string) *pair {
	t.Helper()
	files, edit := map[string]string{}, "#!/bin/sh\ncat >/dev/null\n"
	for _, u := range units {
		files["units/"+u+"/nautilus.yaml"] = "name: " + u + "\n"
		files["units/"+u+"/programs/main.st"] = "PROGRAM main\nEND_PROGRAM\n"
		edit += "echo '(* edited *)' >> units/" + u + "/programs/main.st\n"
	}
	e := newE2ESystem(t, system, files, own)
	e.script("naut", servingNaut(t))
	p := &pair{e2e: e, name: "b", unit: "well", server: filepath.Join(e.tmp, "remote.git"), state: filepath.Join(e.tmp, "b-state"),
		tokenFile: filepath.Join(e.tmp, "remote.token"), gitLog: filepath.Join(e.tmp, "git.log")}
	gitServer(t, p.server, "init", "-b", "main")
	gitOut(t, e.repo, "push", "-q", p.server, "main:main") // the first one is by hand
	keyDir := filepath.Join(e.tmp, "keys")
	os.Mkdir(keyDir, 0o700)
	p.key = filepath.Join(keyDir, "a")
	if err := os.WriteFile(p.tokenFile, []byte(e2eToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.run(true, "builder-key", "new", "--name", "a", "--out", p.key)
	agent := e.script("agent", edit+"echo '@cost 0.01'\n")
	p.build = append([]string{"--fake-agent", agent, "--remote", "file://" + p.server,
		"--remote-token-file", p.tokenFile, "--remote-no-ci", "--signing-key", p.key}, more...)
	p.startBuilder()

	// Every git of b's says what it was asked for.
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	os.Mkdir(filepath.Join(e.tmp, "gitbin"), 0o755)
	os.WriteFile(filepath.Join(e.tmp, "gitbin", "git"), []byte(fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\nexec %q \"$@\"\n", p.gitLog, git)), 0o755)
	p.jar, _ = cookiejar.New(nil) // one browser for both, as a person has
	return p
}

func (p *pair) startBuilder() {
	p.builder = p.serve(append([]string{"REEF_DEV_UNSAFE=1", "REEF_TEST_ROLLOUT_TIMES=window=2s,least=1s,grace=40s,look=200ms"}, p.env...), p.build...)
}

// run is a reef command that must end well, or must not.
func (p *pair) run(ok bool, args ...string) string {
	p.t.Helper()
	out, err := exec.Command(p.reef, args...).CombinedOutput()
	if ok != (err == nil) {
		p.t.Fatalf("reef %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// add makes the file for an instance, on the builder.
func (p *pair) add(ok bool, name, out string) string {
	p.t.Helper()
	return p.run(ok, "instance", "add", name, "--repo", p.repo, "--signing-key", p.key+".pub", "--out", filepath.Join(p.tmp, out))
}

// join has b take its file.
func (p *pair) join() string {
	p.t.Helper()
	joined := p.run(true, "instance", "join", filepath.Join(p.tmp, p.name+".join"), "--state", p.state)
	token := regexp.MustCompile(`REEF_TOKEN=(\S+)`).FindStringSubmatch(joined)
	if token == nil || token[1] == p.frontToken {
		p.t.Fatalf("no sign-in token of its own: %s", joined)
	}
	p.token = token[1]
	return joined
}

// reports has b report to the builder's --runner-addr from its start on: without that no change goes past b.
func (p *pair) reports(addr string) (token string) {
	p.t.Helper()
	token = filepath.Join(p.tmp, p.name+".token")
	p.run(true, "instance-token", "add", "--state", p.e2e.state, "--name", p.name, "--out", token)
	p.tell = []string{"--report", "http://" + addr, "--report-token-file", token}
	return token
}

// staysWell has b run a naut that is well with any number of edits, for a test with more than one
// change: the usual one refuses the second, and the change stops there. Call it before follow.
func (p *pair) staysWell() {
	p.t.Helper()
	const run = "REEF_TEST_FAKE_NAUT=1 exec"
	naut := servingNaut(p.t)
	if strings.Count(naut, run) != 1 {
		p.t.Fatalf("the fake naut has no %q", run)
	}
	p.naut = p.script("naut-well-"+p.name, strings.Replace(naut, run, "REEF_TEST_FAKE_NAUT_WELL=1 "+run, 1))
}

// again is a person's click on a change that stopped on its way.
func (p *pair) again(c *client, id string) {
	p.t.Helper()
	o := c.detail(id).RolloutOffer
	if o == nil || !slices.Contains(o.Can, api.RolloutAgain) {
		p.t.Fatalf("it can't be tried again: %+v", o)
	}
	body, _ := json.Marshal(api.RolloutBody{Do: api.RolloutAgain, Seen: o.Seen})
	if st, out := c.do("POST", "/_reef/api/requests/"+id+"/rollout", "application/json", strings.NewReader(string(body))); st != http.StatusOK {
		p.t.Fatalf("again: %d %s", st, out)
	}
}

// follow starts b, and signs in on its page.
func (p *pair) follow() (*proc, *client) {
	p.t.Helper()
	addr := net.JoinHostPort(cmp.Or(p.on, "127.0.0.1"), fmt.Sprint(freePort(p.t)))
	p.bOrigin = "http://" + addr
	lo := unitPorts()
	f := start(p.t, "follower", []string{"REEF_TOKEN=" + p.token, "PATH=" + filepath.Join(p.tmp, "gitbin") + ":" + os.Getenv("PATH")}, p.reef, append([]string{"serve",
		"--follow", "file://" + p.server, "--follow-token-file", p.tokenFile, "--follow-poll", "200ms", "--state", p.state, "--addr", addr,
		"--naut", p.naut, "--port-lo", fmt.Sprint(lo), "--port-hi", fmt.Sprint(lo + 20)}, p.tell...)...)
	waitFor(p.t, "the follower to listen", 30*time.Second, func() bool {
		select {
		case <-f.done:
			p.t.Fatalf("it ended: %v\n%s", f.cmd.ProcessState, f.out)
		default:
		}
		return strings.Contains(f.out.String(), "reef serve: instance "+p.name+" on ")
	})
	return f, p.login(p.bOrigin, p.token)
}

func (p *pair) login(origin, token string) *client {
	p.t.Helper()
	c := &client{t: p.t, origin: origin, hc: &http.Client{Jar: p.jar, Timeout: 10 * time.Second}}
	if st, b := c.do("POST", "/_reef/login", "application/json", strings.NewReader(`{"token":"`+token+`"}`)); st != http.StatusNoContent {
		p.t.Fatalf("login: %d %s", st, b)
	}
	return c
}

// approve files a request, and approves it once its checks are through.
func (p *pair) approve(c *client) (string, api.Detail) {
	p.t.Helper()
	_, id := p.fileRequest()
	return id, p.approveID(c, id)
}

// approveID approves the request id once it is in review.
func (p *pair) approveID(c *client, id string) (d api.Detail) {
	p.t.Helper()
	waitFor(p.t, "the review", 90*time.Second, func() bool { d = c.detail(id); return d.State == "review" })
	body, _ := json.Marshal(map[string]any{"round": d.Round, "commit": d.Commit, "tree": d.Tree})
	if st, out := c.do("POST", "/_reef/api/requests/"+id+"/approve", "application/json", strings.NewReader(string(body))); st != http.StatusOK {
		p.t.Fatalf("approve: %d %s", st, out)
	}
	return d
}

func (p *pair) status(c *client) (s api.InstanceStatus) {
	p.t.Helper()
	if st, b := c.do("GET", "/_reef/api/instance", "", nil); st != http.StatusOK || json.Unmarshal(b, &s) != nil || s.Follows == nil {
		p.t.Fatalf("instance: %d %s", st, b)
	}
	return s
}

// edits is how often the program was edited that its unit's controller runs, -1 for none.
func (p *pair) edits(c *client) int {
	for _, u := range p.status(c).Units {
		if u.Unit != p.unit || u.URL == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(u.URL, "/")+"/test/program", nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			defer resp.Body.Close()
			if b, err := io.ReadAll(resp.Body); err == nil && strings.HasPrefix(string(b), "PROGRAM main") {
				return strings.Count(string(b), "(* edited *)")
			}
		}
	}
	return -1
}

// A git server that takes the go-ahead and refuses main: b runs the change, the builder keeps
// trying and says so, and all is well once main is let in. When a person stops the push
// instead, the card says that b can run the change, and it goes on when it is tried again.
func TestAnInstanceFollowsPastARefusedMain(t *testing.T) {
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	p := newPair(t, "--runner-addr", addr)
	p.staysWell()
	p.reports(addr)
	p.add(true, "b", "b.join")
	p.join()
	f, c := p.follow()
	waitFor(t, "well to run what is signed first", 60*time.Second, func() bool { return p.edits(c) == 0 })
	b := p.login(p.origin, p.frontToken)
	main := func() string { return gitOut(t, p.server, "rev-parse", "refs/heads/main") }
	tip := func() string { return gitOut(t, p.server, "rev-parse", "refs/reef/go") }
	obeyed := func() int { return strings.Count(f.out.String(), "obeying the go-ahead number") }
	refuse := func() string { gitOut(t, p.server, "config", "receive.hideRefs", "refs/heads/main"); return main() }
	allow := func() { gitOut(t, p.server, "config", "--unset", "receive.hideRefs") }
	tries := func() int { return strings.Count(p.builder.out.String(), "took the go-ahead and not main") }

	was := refuse()
	id, _ := p.approve(b)
	waitFor(t, "well to run the change without main", 90*time.Second, func() bool { return p.edits(c) == 1 })
	landed, obeys, runs := tip(), obeyed(), pidsIn(t, p.state)
	waitFor(t, "the builder to try once more", 60*time.Second, func() bool { return tries() >= 2 })
	if d := b.detail(id); d.State != "applying" || !d.Remote.Announced || d.Remote.MainPushed || !strings.Contains(d.Remote.Detail, "push pending") {
		t.Errorf("the card while main is refused: %s %+v", d.State, d.Remote)
	}
	if main() != was {
		t.Fatal("main moved: this isn't the case that it is for")
	}
	allow()
	waitFor(t, "main to reach the server by itself", 2*time.Minute, func() bool { return b.detail(id).State == "unconfirmed" })
	if d := b.detail(id); main() != d.Merge || !d.Remote.MainPushed || d.Remote.Announced {
		t.Errorf("the server's main is %s, the merge %s, %+v", main(), d.Merge, d.Remote)
	}
	if got := p.edits(c); got != 1 {
		t.Errorf("well runs a program with %d edits", got)
	}
	// The tries were with the go-ahead that b obeyed, so b had nothing to do. It has looked at
	// the server since main got there.
	heard := p.status(c).Follows.HeardAt
	waitFor(t, "b to look again", 30*time.Second, func() bool { h := p.status(c).Follows.HeardAt; return h != nil && heard != nil && h.After(*heard) })
	if tip() != landed || obeyed() != obeys || !slices.Equal(pidsIn(t, p.state), runs) || len(runs) == 0 {
		t.Errorf("after the tries: go-ahead %s, was %s; obeyed %d times, was %d; b runs %v, was %v", tip(), landed, obeyed(), obeys, pidsIn(t, p.state), runs)
	}

	was = refuse()
	id, _ = p.approve(b)
	waitFor(t, "well to run the second change without main", 90*time.Second, func() bool { return p.edits(c) == 2 })
	waitFor(t, "the card to offer the stop", 30*time.Second, func() bool { d := b.detail(id); return d.Remote.Announced && slices.Contains(d.Can, "stop-push") })
	if st, out := b.do("POST", "/_reef/api/requests/"+id+"/stop", "application/json", strings.NewReader(`{"phase":"push"}`)); st != http.StatusOK {
		t.Fatalf("stop: %d %s", st, out)
	}
	if d := b.detail(id); d.State != "unconfirmed" || !strings.HasPrefix(d.Remote.Detail, "Other instances can run this change already (well on b not confirmed)") || main() != was {
		t.Errorf("the card after the stop: %s %+v", d.State, d.Remote)
	}
	allow()
	p.again(b, id)
	waitFor(t, "its push to get through", 2*time.Minute, func() bool { d := b.detail(id); return d.Remote.MainPushed && d.State == "unconfirmed" })
	if main() != b.detail(id).Merge {
		t.Errorf("tried again: main %s", main())
	}
	next, _ := p.approve(b)
	waitFor(t, "the next approval", 2*time.Minute, func() bool { return b.detail(next).State == "unconfirmed" })
	if main() != b.detail(next).Merge {
		t.Errorf("after the next approval: main %s", main())
	}
	waitFor(t, "well to run all three", 60*time.Second, func() bool { return p.edits(c) == 3 })
}

// The push arrives, its answer doesn't, and the server is gone for the builder, which is killed
// then. A stop after its start doesn't say what nobody knows. With the server back, a stop of a
// push that had arrived is refused.
func TestAStopAfterAnAnswerThatNeverCame(t *testing.T) {
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	p := newPair(t, "--runner-addr", addr)
	p.staysWell()
	p.reports(addr)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	// With "lose" there, the builder's next push loses its answer, and "gone" is there from then on.
	dir := filepath.Join(p.tmp, "losing")
	os.Mkdir(dir, 0o755)
	lose, gone := filepath.Join(dir, "lose"), filepath.Join(dir, "gone")
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(fmt.Sprintf(`#!/bin/sh
case "$*" in *" file://"*) [ -e %[1]q ] && { echo "no route to host" >&2; exit 128; };; esac
if [ -e %[2]q ]; then case "$*" in *--dry-run*) ;; *" push "*refs/heads/main*)
	%[3]q "$@" >/dev/null 2>&1; : > %[1]q; rm -f %[2]q; echo "the remote end hung up" >&2; exit 128;;
esac; fi
exec %[3]q "$@"
`, gone, lose, git)), 0o755); err != nil {
		t.Fatal(err)
	}
	restart := func() *client {
		t.Helper()
		syscall.Kill(-p.builder.cmd.Process.Pid, syscall.SIGKILL)
		<-p.builder.done
		p.session = nil
		p.startBuilder()
		return p.login(p.origin, p.frontToken)
	}
	p.env = []string{"PATH=" + dir + ":" + os.Getenv("PATH")}
	b := restart()
	p.add(true, "b", "b.join")
	p.join()
	_, c := p.follow()
	waitFor(t, "well to run what is signed first", 60*time.Second, func() bool { return p.edits(c) == 0 })
	lost := func(edits int) string {
		t.Helper()
		if err := os.WriteFile(lose, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		id, _ := p.approve(b)
		waitFor(t, "well to run the change", 90*time.Second, func() bool { return p.edits(c) == edits })
		waitFor(t, "the push to end", 30*time.Second, func() bool { _, err := os.Stat(gone); return err == nil })
		b = restart()
		return id
	}
	stop := func(id string) (int, string) {
		t.Helper()
		st, out := b.do("POST", "/_reef/api/requests/"+id+"/stop", "application/json", strings.NewReader(`{"phase":"push"}`))
		return st, string(out)
	}

	id := lost(1)
	if st, out := stop(id); st != http.StatusOK {
		t.Fatalf("stop: %d %s", st, out)
	}
	d := b.detail(id)
	if d.State != "unconfirmed" || !d.Remote.NotKnown || d.Remote.MainPushed || !strings.HasPrefix(d.Remote.Detail, "It isn't known whether the git server has this change") ||
		!strings.Contains(d.Remote.Detail, "well on b") || strings.Contains(d.Remote.Detail, "not pushed") {
		t.Errorf("the card after the stop: %s %+v", d.State, d.Remote)
	}
	os.Remove(gone)
	p.again(b, id)
	waitFor(t, "another push to settle it", 2*time.Minute, func() bool { d := b.detail(id); return d.Remote.MainPushed && d.State == "unconfirmed" })
	next, _ := p.approve(b)
	waitFor(t, "the next approval", 2*time.Minute, func() bool { return b.detail(next).State == "unconfirmed" })
	waitFor(t, "well to run both", 60*time.Second, func() bool { return p.edits(c) == 2 })

	id = lost(3)
	tip := gitOut(t, p.server, "rev-parse", "refs/reef/go")
	os.Remove(gone)
	if st, out := stop(id); st != http.StatusConflict {
		t.Errorf("a stop of a push that has arrived: %d %s", st, out)
	}
	waitFor(t, "the change to go on", 2*time.Minute, func() bool { return b.detail(id).State == "unconfirmed" })
	if d := b.detail(id); !d.Remote.MainPushed || gitOut(t, p.server, "rev-parse", "refs/reef/go") != tip {
		t.Errorf("after it went on: %+v", d.Remote)
	}
}

// A change that is approved on the builder runs on b, which only ever reads the server: what
// its controller runs is asked of the controller. Then the server is gone, b is killed, and
// comes up without it.
func TestAnInstanceFollowsTheBuilder(t *testing.T) {
	p := newPair(t)
	e, server, state, jar := p.e2e, p.server, p.state, p.jar
	reef, add, login, status, edits := p.run, p.add, p.login, p.status, p.edits

	// The file for b, and who can't have one.
	add(false, "a", "a.join")
	add(false, "c", "c.join")
	said := add(true, "b", "b.join")
	add(false, "b", "b.join") // it is never written over
	ids := regexp.MustCompile(`key id: +([0-9a-f]{64})`)
	if out := reef(false, "instance", "join", filepath.Join(e.tmp, "b.join"), "--state", e.state); !strings.Contains(out, "in use") && !strings.Contains(out, "something else") {
		t.Errorf("joining on the builder's own state: %s", out)
	}
	joined := p.join()
	if a, b := ids.FindStringSubmatch(said), ids.FindStringSubmatch(joined); a == nil || b == nil || a[1] != b[1] {
		t.Errorf("a person can't compare the key ids:\n%s\n%s", said, joined)
	}

	f, c := p.follow()
	waitFor(t, "well to run what is signed first", 60*time.Second, func() bool { return edits(c) == 0 })
	b := login(e.origin, e.frontToken)
	if u, _ := url.Parse(p.bOrigin); len(jar.Cookies(u)) != 2 {
		t.Errorf("the two instances share a session cookie: %v", jar.Cookies(u))
	}

	// Approved on the builder, run on b.
	id, d := p.approve(b)
	waitFor(t, "well to run the approved change", 90*time.Second, func() bool { return edits(c) == 1 })
	n := status(c).Follows
	if n.Builder != "a" || n.Number != 2 || n.HeardAt == nil || n.WithoutServer || n.Refused+n.Trouble+n.Waiting != "" {
		t.Errorf("the page: %+v", n)
	}

	// What a follower doesn't have.
	for _, r := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/_reef/api/requests", 409}, {"GET", "/_reef/api/requests/" + id, 409}, {"POST", "/_reef/api/requests/" + id + "/approve", 409},
		{"POST", "/_reef/api/requests/" + id + "/revert", 409}, {"POST", "/_reef/api/requests/" + id + "/apply-now", 409},
		{"POST", "/_reef/runner/v1/take", 404}, {"GET", "/_reef/service/v1/instance", 404}, {"POST", "/_reef/mcp", 404},
	} {
		body := ""
		if strings.HasSuffix(r.path, "approve") {
			body = `{"round":1,"commit":"` + d.Commit + `","tree":"` + d.Tree + `"}`
		} else if strings.HasSuffix(r.path, "apply-now") {
			body = "{}"
		}
		if st, out := c.do(r.method, r.path, "application/json", strings.NewReader(body)); st != r.want {
			t.Errorf("%s %s: %d %s", r.method, r.path, st, out)
		}
	}

	// The server and the builder are gone, and b dies on the spot.
	p.builder.stop(t, syscall.SIGTERM, false)
	if err := os.Rename(server, server+".away"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the page to say that the server is gone", 30*time.Second, func() bool { return status(c).Follows.Trouble != "" })
	if got := edits(c); got != 1 {
		t.Errorf("without the server well runs a program with %d edits", got)
	}
	f.cmd.Process.Kill()
	<-f.done
	f, c = p.follow()
	waitFor(t, "well to run without the server", 60*time.Second, func() bool { return edits(c) == 1 })
	if n := status(c).Follows; !n.WithoutServer || n.Number != 2 {
		t.Errorf("the page after a start without the server: %+v", n)
	}
	if got := runningIn(t, state); got != 1 {
		t.Errorf("%d controllers of b run", got)
	}
	if err := os.Rename(server+".away", server); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the server to be heard again", 60*time.Second, func() bool { n := status(c).Follows; return !n.WithoutServer && n.Trouble == "" })

	// A copy of the state, put back, starts nothing before a person says so.
	f.stop(t, syscall.SIGTERM, false)
	if out, err := exec.Command("cp", "-a", state, state+".copy").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	os.RemoveAll(state)
	os.Rename(state+".copy", state)
	f, c = p.follow()
	out := reef(false, "instance", "confirm", "--state", state) // nobody types the name
	if strings.Contains(out, "is from a copy") {
		waitFor(t, "the page to say that it waits", 30*time.Second, func() bool { return strings.Contains(status(c).Follows.Waiting, "from a copy") })
		if got := runningIn(t, state); got != 0 {
			t.Errorf("%d controllers run from a copy", got)
		}
		reef(true, "instance", "confirm", "--state", state, "--yes")
	} else {
		t.Logf("this file system shows no copy: %s", out)
	}
	waitFor(t, "well to run", 60*time.Second, func() bool { return edits(c) == 1 })

	log, err := os.ReadFile(p.gitLog)
	if err != nil || !strings.Contains(string(log), "ls-remote") {
		t.Fatalf("what git was asked for: %v %s", err, log)
	}
	if regexp.MustCompile(`(?m)(^| )(push|send-pack)( |$)`).Match(log) {
		t.Errorf("a follower pushed:\n%s", log)
	}
	if refs := gitOut(t, server, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/main\nrefs/reef/go" {
		t.Errorf("the server's refs: %s", refs)
	}
}

// runningIn counts the fake nauts that run in state.
func runningIn(t *testing.T, state string) int { t.Helper(); return len(pidsIn(t, state)) }

// pidsIn are the processes of the fake nauts that run in state.
func pidsIn(t *testing.T, state string) (pids []string) {
	t.Helper()
	dirs, _ := filepath.Glob("/proc/[0-9]*/cwd")
	for _, d := range dirs {
		cwd, err := os.Readlink(d)
		cmd, _ := os.ReadFile(filepath.Join(filepath.Dir(d), "cmdline"))
		if err == nil && strings.HasPrefix(cwd, state+"/") && strings.Contains(string(cmd), "TestFakeNautProcess") {
			pids = append(pids, filepath.Base(filepath.Dir(d)))
		}
	}
	return pids
}

func TestFollowFlags(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "reef")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	state := t.TempDir()
	token := filepath.Join(t.TempDir(), "token")
	os.WriteFile(token, []byte(e2eToken+"\n"), 0o600)
	good := "sha256//" + strings.Repeat("A", 43) + "="
	pinned := func(more ...string) []string {
		return append([]string{"--follow", "https://127.0.0.1:1/x", "--state", state, "--follow-token-file", token}, more...)
	}
	reports := func(more ...string) []string {
		return append([]string{"--follow", "file:///x", "--state", state, "--report-token-file", token}, more...)
	}
	for _, c := range []struct {
		args []string
		say  string
	}{
		{[]string{"--follow-poll", "1s", "--repo", "x", "--state", state}, "--follow-poll set without --follow"},
		{[]string{"--follow", "file:///x", "--state", state, "--repo", "x"}, "--repo: for a builder"},
		{[]string{"--follow", "file:///x", "--state", state, "--remote", "file:///x", "--signing-key", "k", "--fake-agent", "x", "--runner-addr", "x"},
			"--fake-agent, --remote, --runner-addr, --signing-key: for a builder"},
		{[]string{"--follow", "file:///x"}, "--state is required"},
		{[]string{"--report", "https://b", "--repo", "x", "--state", state}, "--report set without --follow"},
		{[]string{"--follow", "file:///x", "--state", state, "--report", "https://b"}, "--report needs --report-token-file"},
		{[]string{"--follow", "file:///x", "--state", state, "--report-token-file", token}, "need --report"},
		{[]string{"--follow", "file:///x", "--state", state, "--report", "http://10.0.0.5", "--report-token-file", token}, "--report: plain http is only for this machine"},
		{[]string{"--follow", "file:///x", "--state", state, "--report", "http://127.0.0.1:1", "--report-token-file", token, "--report-ca", token}, "--report-ca is for an https --report only"},
		{[]string{"--follow", "file:///x", "--state", state, "--report", "", "--report-token-file", token}, "--report must be https://"},
		{[]string{"--follow", "file:///x", "--state", state, "--follow-poll", "1ms"}, "--follow-poll must be"},
		{[]string{"--follow", "file:///x", "--state", state, "--follow-token-file", token}, "hasn't joined yet"},
		{[]string{"--follow", "file:///x", "--state", filepath.Join(state, "none")}, "reef instance join makes it"},

		{[]string{"--follow-pin", good, "--repo", "x", "--state", state}, "--follow-pin set without --follow"},
		{[]string{"--follow", "file:///x", "--state", state, "--follow-pin", good}, "--follow-pin is for an https:// --follow only"},
		{[]string{"--follow", "http://127.0.0.1:1/x", "--state", state, "--follow-pin", good}, "--follow-pin is for an https:// --follow only"},
		{pinned("--follow-pin", ""), "--follow-pin must be one pin"}, // as from a variable that isn't set
		{pinned("--follow-pin", good+";"+good), "--follow-pin must be one pin"},
		{pinned("--follow-pin", good, "--follow-pin", good), "--follow-pin is given twice"},
		{pinned("--follow-pin", good), "hasn't joined yet"},
		{[]string{"--follow", "file:///x", "--state", state, "--report-pin", good}, "--report-pin need --report"},
		{reports("--report", "http://127.0.0.1:1", "--report-pin", good), "--report-pin is for an https:// --report only"},
		{reports("--report", "https://127.0.0.1:1", "--report-pin", ""), "--report-pin must be one pin"},
		{reports("--report", "https://127.0.0.1:1", "--report-pin", good, "--report-pin", good), "--report-pin is given twice"},
		{reports("--report", "https://127.0.0.1:1", "--report-pin", good, "--report-ca", token), "give it or --report-ca, not both"},
		{reports("--report", "https://127.0.0.1:1", "--report-pin", good), "hasn't joined yet"},
	} {
		cmd := exec.Command(bin, append([]string{"serve"}, c.args...)...)
		cmd.Env = append(os.Environ(), "REEF_TOKEN="+strings.Repeat("t", 40))
		out, err := cmd.CombinedOutput()
		if x, ok := err.(*exec.ExitError); !ok || x.ExitCode() != 2 || !strings.Contains(string(out), c.say) {
			t.Errorf("%v: %v %s", c.args, err, out)
		}
	}
	// A token in the wrong place isn't shown.
	for _, args := range [][]string{pinned("--follow-pin", e2eToken), reports("--report", "https://127.0.0.1:1", "--report-pin", e2eToken)} {
		cmd := exec.Command(bin, append([]string{"serve"}, args...)...)
		cmd.Env = append(os.Environ(), "REEF_TOKEN="+strings.Repeat("t", 40))
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "must be one pin") || strings.Contains(string(out), e2eToken) {
			t.Errorf("a token as the pin: %v %s", err, out)
		}
	}
}
