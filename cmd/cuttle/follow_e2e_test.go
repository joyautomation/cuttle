package main

import (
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
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
)

const followedSystem = "version: 1\ninstances: [{name: a}, {name: b}]\n" +
	"assign: [{unit: lift, on: a}, {unit: well, on: b}]\nroles: [{role: builder, on: a}]\n"

// Two built Cuttles and a file:// git server. A change that is approved on the first runs on
// the second, which only ever reads the server: what its controller runs is asked of the
// controller. Then the server is gone, the second is killed, and comes up without it.
func TestAnInstanceFollowsTheBuilder(t *testing.T) {
	e := newE2ESystem(t, followedSystem, map[string]string{
		"units/well/nautilus.yaml": "name: well\n", "units/well/programs/main.st": "PROGRAM main\nEND_PROGRAM\n"})
	e.script("naut", servingNaut(t))
	server := filepath.Join(e.tmp, "remote.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", server).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	gitOut(t, e.repo, "push", "-q", server, "main:main") // the first one is by hand
	keyDir := filepath.Join(e.tmp, "keys")
	os.Mkdir(keyDir, 0o700)
	key, tokenFile := filepath.Join(keyDir, "a"), filepath.Join(e.tmp, "remote.token")
	if err := os.WriteFile(tokenFile, []byte(e2eToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cuttle := func(ok bool, args ...string) string {
		t.Helper()
		out, err := exec.Command(e.cuttle, args...).CombinedOutput()
		if ok != (err == nil) {
			t.Fatalf("cuttle %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	cuttle(true, "builder-key", "new", "--name", "a", "--out", key)
	agent := e.script("agent", "#!/bin/sh\ncat >/dev/null\necho '(* edited *)' >> units/well/programs/main.st\necho '@cost 0.01'\n")
	builder := e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", agent, "--remote", "file://"+server,
		"--remote-token-file", tokenFile, "--remote-no-ci", "--signing-key", key)

	// The file for b, and who can't have one.
	add := func(ok bool, name, out string) string {
		t.Helper()
		return cuttle(ok, "instance", "add", name, "--repo", e.repo, "--signing-key", key+".pub", "--out", filepath.Join(e.tmp, out))
	}
	add(false, "a", "a.join")
	add(false, "c", "c.join")
	said := add(true, "b", "b.join")
	add(false, "b", "b.join") // it is never written over
	ids := regexp.MustCompile(`key id: +([0-9a-f]{64})`)
	state := filepath.Join(e.tmp, "b-state")
	if out := cuttle(false, "instance", "join", filepath.Join(e.tmp, "b.join"), "--state", e.state); !strings.Contains(out, "in use") && !strings.Contains(out, "something else") {
		t.Errorf("joining on the builder's own state: %s", out)
	}
	joined := cuttle(true, "instance", "join", filepath.Join(e.tmp, "b.join"), "--state", state)
	if a, b := ids.FindStringSubmatch(said), ids.FindStringSubmatch(joined); a == nil || b == nil || a[1] != b[1] {
		t.Errorf("a person can't compare the key ids:\n%s\n%s", said, joined)
	}
	token := regexp.MustCompile(`CUTTLE_TOKEN=(\S+)`).FindStringSubmatch(joined)
	if token == nil || token[1] == e.frontToken {
		t.Fatalf("no sign-in token of its own: %s", joined)
	}

	// Every git of the follower's says what it was asked for.
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	gitDir, gitLog := filepath.Join(e.tmp, "gitbin"), filepath.Join(e.tmp, "git.log")
	os.Mkdir(gitDir, 0o755)
	os.WriteFile(filepath.Join(gitDir, "git"), []byte(fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\nexec %q \"$@\"\n", gitLog, git)), 0o755)
	var origin string
	follow := func(args ...string) *proc {
		t.Helper()
		addr := net.JoinHostPort("127.0.0.1", fmt.Sprint(freePort(t)))
		origin = "http://" + addr
		lo := unitPorts()
		p := start(t, "follower", []string{"CUTTLE_TOKEN=" + token[1], "PATH=" + gitDir + ":" + os.Getenv("PATH")}, e.cuttle, append([]string{"serve",
			"--follow", "file://" + server, "--follow-token-file", tokenFile, "--follow-poll", "200ms", "--state", state, "--addr", addr,
			"--naut", e.naut, "--port-lo", fmt.Sprint(lo), "--port-hi", fmt.Sprint(lo + 20)}, args...)...)
		waitFor(t, "the follower to listen", 30*time.Second, func() bool {
			select {
			case <-p.done:
				t.Fatalf("it ended: %v\n%s", p.cmd.ProcessState, p.out)
			default:
			}
			return strings.Contains(p.out.String(), "cuttle serve: instance b on ")
		})
		return p
	}
	jar, _ := cookiejar.New(nil) // one browser for both, as a person has
	login := func(origin, token string) *client {
		t.Helper()
		c := &client{t: t, origin: origin, hc: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
		if st, b := c.do("POST", "/_cuttle/login", "application/json", strings.NewReader(`{"token":"`+token+`"}`)); st != http.StatusNoContent {
			t.Fatalf("login: %d %s", st, b)
		}
		return c
	}
	status := func(c *client) (s api.InstanceStatus) {
		t.Helper()
		if st, b := c.do("GET", "/_cuttle/api/instance", "", nil); st != http.StatusOK || json.Unmarshal(b, &s) != nil || s.Follows == nil {
			t.Fatalf("instance: %d %s", st, b)
		}
		return s
	}
	// edits is how often the program was edited that well's controller runs, -1 for none.
	edits := func(c *client) int {
		for _, u := range status(c).Units {
			if u.Unit != "well" || u.URL == "" {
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

	f := follow()
	c := login(origin, token[1])
	waitFor(t, "well to run what is signed first", 60*time.Second, func() bool { return edits(c) == 0 })
	b := login(e.origin, e.frontToken)
	if u, _ := url.Parse(origin); len(jar.Cookies(u)) != 2 {
		t.Errorf("the two instances share a session cookie: %v", jar.Cookies(u))
	}

	// Approved on the builder, run on b.
	_, id := e.fileRequest()
	var d api.Detail
	waitFor(t, "the review", 90*time.Second, func() bool { d = b.detail(id); return d.State == "review" })
	body, _ := json.Marshal(map[string]any{"round": d.Round, "commit": d.Commit, "tree": d.Tree})
	if st, out := b.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json", strings.NewReader(string(body))); st != http.StatusOK {
		t.Fatalf("approve: %d %s", st, out)
	}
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
		{"GET", "/_cuttle/api/requests", 409}, {"GET", "/_cuttle/api/requests/" + id, 409}, {"POST", "/_cuttle/api/requests/" + id + "/approve", 409},
		{"POST", "/_cuttle/api/requests/" + id + "/revert", 409}, {"POST", "/_cuttle/api/requests/" + id + "/apply-now", 409},
		{"POST", "/_cuttle/runner/v1/take", 404}, {"GET", "/_cuttle/service/v1/instance", 404}, {"POST", "/_cuttle/mcp", 404},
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
	builder.cmd.Process.Signal(syscall.SIGTERM)
	<-builder.done
	if err := os.Rename(server, server+".away"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the page to say that the server is gone", 30*time.Second, func() bool { return status(c).Follows.Trouble != "" })
	if got := edits(c); got != 1 {
		t.Errorf("without the server well runs a program with %d edits", got)
	}
	f.cmd.Process.Kill()
	<-f.done
	f = follow()
	c = login(origin, token[1])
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
	f.cmd.Process.Signal(syscall.SIGTERM)
	<-f.done
	if out, err := exec.Command("cp", "-a", state, state+".copy").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	os.RemoveAll(state)
	os.Rename(state+".copy", state)
	f = follow()
	c = login(origin, token[1])
	out := cuttle(false, "instance", "confirm", "--state", state) // nobody types the name
	if strings.Contains(out, "is from a copy") {
		waitFor(t, "the page to say that it waits", 30*time.Second, func() bool { return strings.Contains(status(c).Follows.Waiting, "from a copy") })
		if got := runningIn(t, state); got != 0 {
			t.Errorf("%d controllers run from a copy", got)
		}
		cuttle(true, "instance", "confirm", "--state", state, "--yes")
	} else {
		t.Logf("this file system shows no copy: %s", out)
	}
	waitFor(t, "well to run", 60*time.Second, func() bool { return edits(c) == 1 })

	log, err := os.ReadFile(gitLog)
	if err != nil || !strings.Contains(string(log), "ls-remote") {
		t.Fatalf("what git was asked for: %v %s", err, log)
	}
	if regexp.MustCompile(`(?m)(^| )(push|send-pack)( |$)`).Match(log) {
		t.Errorf("a follower pushed:\n%s", log)
	}
	if refs := gitOut(t, server, "for-each-ref", "--format=%(refname)"); refs != "refs/cuttle/go\nrefs/heads/main" {
		t.Errorf("the server's refs: %s", refs)
	}
}

// runningIn counts the fake nauts that run in state.
func runningIn(t *testing.T, state string) int {
	t.Helper()
	dirs, _ := filepath.Glob("/proc/[0-9]*/cwd")
	n := 0
	for _, d := range dirs {
		cwd, err := os.Readlink(d)
		cmd, _ := os.ReadFile(filepath.Join(filepath.Dir(d), "cmdline"))
		if err == nil && strings.HasPrefix(cwd, state+"/") && strings.Contains(string(cmd), "TestFakeNautProcess") {
			n++
		}
	}
	return n
}

func TestFollowFlags(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "cuttle")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	state := t.TempDir()
	token := filepath.Join(t.TempDir(), "token")
	os.WriteFile(token, []byte(e2eToken+"\n"), 0o600)
	for _, c := range []struct {
		args []string
		say  string
	}{
		{[]string{"--follow-poll", "1s", "--repo", "x", "--state", state}, "--follow-poll set without --follow"},
		{[]string{"--follow", "file:///x", "--state", state, "--repo", "x"}, "--repo: for a builder"},
		{[]string{"--follow", "file:///x", "--state", state, "--remote", "file:///x", "--signing-key", "k", "--fake-agent", "x", "--runner-addr", "x"},
			"--fake-agent, --remote, --runner-addr, --signing-key: for a builder"},
		{[]string{"--follow", "file:///x"}, "--state is required"},
		{[]string{"--follow", "file:///x", "--state", state, "--follow-poll", "1ms"}, "--follow-poll must be"},
		{[]string{"--follow", "file:///x", "--state", state, "--follow-token-file", token}, "hasn't joined yet"},
		{[]string{"--follow", "file:///x", "--state", filepath.Join(state, "none")}, "cuttle instance join makes it"},
	} {
		cmd := exec.Command(bin, append([]string{"serve"}, c.args...)...)
		cmd.Env = append(os.Environ(), "CUTTLE_TOKEN="+strings.Repeat("t", 40))
		out, err := cmd.CombinedOutput()
		if x, ok := err.(*exec.ExitError); !ok || x.ExitCode() != 2 || !strings.Contains(string(out), c.say) {
			t.Errorf("%v: %v %s", c.args, err, out)
		}
	}
}
