package boxserve

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/boxserve/vouch"
	"github.com/joyautomation/reef/internal/olddata"
	"github.com/joyautomation/reef/internal/pin"
	"github.com/joyautomation/reef/internal/report"
	"github.com/joyautomation/reef/internal/runnertoken"
)

// box is a box-serve that runs, with a git copy and a stand-in for serve.
type box struct {
	t        *testing.T
	dir      string
	s        Settings
	file     string // the settings
	secret   vouch.Secret
	main     string // the commit of main
	hidden   string // that of a branch that isn't shown
	url      string
	hc       *http.Client
	b1, b2   string // the tokens of box-1 and box-2
	srv      *Server
	mu       sync.Mutex
	log      strings.Builder
	came     []*http.Request // at serve
	bodies   []string
	answer   int // serve's
	location string
}

// folder is a folder that nobody but this user can change, whatever the umask is.
func folder(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err == nil {
		err = os.Chmod(d, 0o755)
	}
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitTry(dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(out)
}

func gitTry(dir string, args ...string) (string, error) {
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@b", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@b"}
	out, err := c.CombinedOutput()
	return string(out), err
}

// newBox starts one. Before that, edit changes what it is given.
func newBox(t *testing.T, edit func(b *box, o *Options)) *box {
	t.Helper()
	b := &box{t: t, dir: folder(t), answer: http.StatusNoContent}
	at := func(n string) string { return filepath.Join(b.dir, n) }
	serve := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		defer b.mu.Unlock()
		b.came, b.bodies = append(b.came, r), append(b.bodies, string(body))
		if b.location != "" {
			w.Header().Set("Location", b.location)
		}
		w.WriteHeader(b.answer)
	}))
	t.Cleanup(serve.Close)

	git(t, b.dir, "init", "-q", "--bare", "-b", "main", "--shared=0644", "copy.git")
	git(t, b.dir, "init", "-q", "-b", "main", "src")
	for i := range 3 {
		git(t, at("src"), "commit", "-q", "--allow-empty", "-m", fmt.Sprint(i))
	}
	b.main = git(t, at("src"), "rev-parse", "HEAD")
	git(t, at("src"), "checkout", "-q", "-b", "private")
	git(t, at("src"), "commit", "-q", "--allow-empty", "-m", "hidden")
	b.hidden = git(t, at("src"), "rev-parse", "HEAD")
	git(t, at("src"), "push", "-q", at("copy.git"), "main", "main~1:refs/reef/go", "main~2:"+olddata.Refs+"go", "private", "private:refs/tags/t",
		"private:refs/heads/reef/r-1", "private:refs/reef/pending", "private:refs/reef/gone")

	p, err := NewKey(at("key"))
	if err != nil {
		t.Fatal(err)
	}
	b.write("secret", strings.Repeat("s", 44), 0o600)
	if b.secret, err = vouch.Read(at("secret")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(at("tokens"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, to := range map[string]*string{"box-1": &b.b1, "box-2": &b.b2} {
		if *to, _, err = runnertoken.AddGit(at("tokens"), name, "", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	b.s = Settings{Listen: "127.0.0.1:0", Pin: p.String(), Key: at("key"), Repo: at("copy.git"), GitTokens: at("tokens"),
		RunnerAddr: serve.Listener.Addr().String(), Secret: at("secret")}
	o := Options{Owner: os.Getuid(), Logf: func(f string, a ...any) {
		b.mu.Lock()
		defer b.mu.Unlock()
		fmt.Fprintf(&b.log, f+"\n", a...)
	}, limits: usual}
	if edit != nil {
		edit(b, &o)
	}
	js, _ := json.Marshal(b.s)
	b.file = b.write("settings.json", string(js), 0o644)
	s, err := ReadSettings(b.file, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	if b.srv, err = New(ctx, s, o); err != nil {
		stop()
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", s.Listen)
	if err != nil {
		stop()
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- b.srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		stop()
		if err := <-ended; err != nil {
			t.Error("box-serve ended with", err)
		}
		b.hc.CloseIdleConnections()
		if t.Failed() {
			t.Log(b.said())
		}
	})
	b.url = "https://" + ln.Addr().String()
	b.hc = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: p.TLS("")},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return b
}

func (b *box) write(name, text string, mode os.FileMode) string {
	b.t.Helper()
	p := filepath.Join(b.dir, name)
	os.Remove(p)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		b.t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		b.t.Fatal(err)
	}
	return p
}

func (b *box) said() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.log.String()
}

func basic(user, token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+token))
}

// call gives the status, all of the answer but its date, and its body.
func (b *box) call(method, path, auth string, body io.Reader, head ...string) (status int, all, text string) {
	b.t.Helper()
	r, err := http.NewRequest(method, b.url+path, body)
	if err != nil {
		b.t.Fatal(err)
	}
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	for i := 0; i < len(head); i += 2 {
		r.Header.Add(head[i], head[i+1])
	}
	resp, err := b.hc.Do(r)
	if err != nil {
		return 0, err.Error(), ""
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	resp.Header.Del("Date")
	return resp.StatusCode, fmt.Sprintf("%s %v %s", resp.Status, resp.Header, out), string(out)
}

// git runs git as the instance on box-1 does, but for where the token comes from.
func (b *box) git(version string, args ...string) (string, error) {
	return gitTry(filepath.Join(b.dir, "src"), append([]string{"-c", "http.pinnedPubkey=" + b.s.Pin, "-c", "http.sslVerify=false", "-c", "http.sslVersion=tlsv1.3",
		"-c", "protocol.version=" + version, "-c", "http.extraHeader=Authorization: " + basic(gitUser, b.b1)}, args...)...)
}

const (
	refsPath  = "/git/box-1/info/refs?service=git-upload-pack"
	fetchPath = "/git/box-1/git-upload-pack"
)

func TestGitShowsOnlyWhatAnInstanceNeeds(t *testing.T) {
	b := newBox(t, nil)
	copy := filepath.Join(b.dir, "copy.git")
	// What the copy's own config says doesn't count, and HEAD can point to what isn't shown.
	for _, c := range [][]string{{"uploadpack.allowAnySHA1InWant", "true"}, {"uploadpack.allowTipSHA1InWant", "true"}, {"uploadpack.allowReachableSHA1InWant", "true"},
		{"uploadpack.hideRefs", "!refs/heads/private"}, {"transfer.hideRefs", "!refs/reef/pending"}, {"uploadpack.hideRefs", "refs/heads/main"}} {
		git(t, copy, "config", "--add", c[0], c[1])
	}
	git(t, copy, "symbolic-ref", "HEAD", "refs/heads/private")
	u := b.url + "/git/box-1"
	for _, v := range []string{"0", "1", "2"} {
		out, err := b.git(v, "ls-remote", u)
		var names []string
		for l := range strings.Lines(out) {
			_, n, _ := strings.Cut(strings.TrimSpace(l), "\t")
			names = append(names, n)
		}
		slices.Sort(names)
		if want := []string{olddata.Refs + "go", "refs/heads/main", "refs/reef/go"}; err != nil || !slices.Equal(names, want) {
			t.Errorf("protocol %s: %v %v", v, err, out)
		}
		into := "into" + v
		git(t, b.dir, "init", "-q", "--bare", into)
		dir := "--git-dir=" + filepath.Join(b.dir, into)
		if out, err := b.git(v, dir, "fetch", "-q", "--depth=1", u, "+refs/reef/go:refs/look"); err != nil {
			t.Errorf("protocol %s, a look at the go-ahead: %v %s", v, err, out)
		}
		for what, ref := range map[string]string{"a hidden branch": "private", "a hidden tag": "refs/tags/t", "a branch of a change": "refs/heads/reef/r-1",
			"another ref of Reef's": "refs/reef/pending", "a hidden commit": b.hidden} {
			out, err := b.git(v, dir, "fetch", "-q", u, ref)
			if err == nil {
				t.Errorf("protocol %s: %s is handed out: %s", v, what, out)
			}
			if out, err := gitTry(b.dir, dir, "cat-file", "-e", b.hidden); err == nil {
				t.Fatalf("protocol %s, %s: the hidden commit is here: %s", v, what, out)
			}
		}
		if out, err := b.git(v, dir, "fetch", "-q", "--unshallow", u, "+refs/reef/go:refs/go", "+refs/heads/main:refs/main"); err != nil || git(t, b.dir, dir, "rev-parse", "refs/main") != b.main {
			t.Errorf("protocol %s, all of it: %v %s", v, err, out)
		}
	}
	for _, x := range []string{b.b1, b.hidden, "/git/", "Basic"} {
		if strings.Contains(b.said(), x) {
			t.Errorf("the log has %q:\n%s", x, b.said())
		}
	}
}

func pkt(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

// A caller who writes the calls by hand gets no newer protocol, which hands out any commit by its id.
func TestNoNewerProtocol(t *testing.T) {
	b := newBox(t, nil)
	auth := basic(gitUser, b.b1)
	const kind = "application/x-git-upload-pack-request"
	if st, _, text := b.call("GET", refsPath, auth, nil, "Git-Protocol", "version=2"); st != 200 || strings.Contains(text, "version 2") || !strings.Contains(text, b.main) {
		t.Errorf("the refs: %d %q", st, text)
	}
	old := pkt("want "+b.hidden+" side-band-64k\n") + "0000" + pkt("done\n")
	st, _, text := b.call("POST", fetchPath, auth, strings.NewReader(old), "Content-Type", kind)
	if strings.Contains(text, "PACK") || !strings.Contains(text, "not our ref") {
		t.Errorf("a hidden commit by its id: %d %q", st, text)
	}
	v2 := pkt("command=fetch") + pkt("object-format=sha1") + "0001" + pkt("want "+b.hidden+"\n") + pkt("done\n") + "0000"
	if st, _, text := b.call("POST", fetchPath, auth, strings.NewReader(v2), "Content-Type", kind, "Git-Protocol", "version=2"); strings.Contains(text, "PACK") || strings.Contains(text, "packfile") {
		t.Errorf("the same in the newer protocol: %d %q", st, text)
	}
	// What is shown is handed out the same way, so the calls above are right in their form. Packed too, as git does it.
	good := strings.Replace(old, b.hidden, b.main, 1)
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	io.WriteString(w, good)
	w.Close()
	for what, c := range map[string][]string{"plain": {good}, "gzip": {z.String(), "Content-Encoding", "gzip"}} {
		if st, _, text := b.call("POST", fetchPath, auth, strings.NewReader(c[0]), append([]string{"Content-Type", kind}, c[1:]...)...); st != 200 || !strings.Contains(text, "PACK") {
			t.Errorf("main, %s: %d %q", what, st, text)
		}
	}
	if strings.Contains(b.said(), b.hidden) {
		t.Errorf("the log has what a caller sent: %s", b.said())
	}
}

func TestNobodyPushes(t *testing.T) {
	b := newBox(t, nil)
	git(t, filepath.Join(b.dir, "copy.git"), "config", "http.receivepack", "true")
	refs := func() string { return git(t, filepath.Join(b.dir, "copy.git"), "for-each-ref") }
	was := refs()
	for _, v := range []string{"0", "2"} {
		for _, to := range []string{"refs/heads/main", "refs/heads/new", "refs/reef/go"} {
			if out, err := b.git(v, "push", "--force", b.url+"/git/box-1", "private:"+to); err == nil || strings.Contains(out, b.b1) {
				t.Errorf("a push of %s: %v %s", to, err, out)
			}
		}
	}
	push := pkt(b.main+" "+b.hidden+" refs/heads/main\x00report-status\n") + "0000"
	for _, p := range []string{"/git/box-1/git-receive-pack", fetchPath + "?service=git-receive-pack"} {
		if st, _, text := b.call("POST", p, basic(gitUser, b.b1), strings.NewReader(push), "Content-Type", "application/x-git-receive-pack-request"); st != 404 {
			t.Errorf("%s: %d %s", p, st, text)
		}
	}
	if got := refs(); got != was {
		t.Errorf("the copy has changed:\n%s\nwas\n%s", got, was)
	}
}

func TestGitTokensAtTheDoor(t *testing.T) {
	b := newBox(t, nil)
	tokens := filepath.Join(b.dir, "tokens")
	old, _, err := runnertoken.AddGit(tokens, "box-3", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if st, _, _ := b.call("GET", "/git/box-3/info/refs?service=git-upload-pack", basic(gitUser, old), nil); st != 200 {
		t.Errorf("before it is revoked: %d", st)
	}
	if err := runnertoken.RevokeGit(tokens, "box-3", time.Now()); err != nil {
		t.Fatal(err)
	}
	refused := ""
	for what, c := range map[string][2]string{
		"none":                      {"box-1", ""},
		"a wrong one":               {"box-1", basic(gitUser, runnertoken.GitPrefix+strings.Repeat("x", 43))},
		"an empty one":              {"box-1", basic(gitUser, "")},
		"a revoked one":             {"box-3", basic(gitUser, old)},
		"another box's":             {"box-1", basic(gitUser, b.b2)},
		"one's own at another box":  {"box-2", basic(gitUser, b.b1)},
		"a box that isn't there":    {"box-9", basic(gitUser, b.b1)},
		"another user name":         {"box-1", basic("box-1", b.b1)},
		"as a bearer":               {"box-1", "Bearer " + b.b1},
		"a report's token":          {"box-1", basic(gitUser, runnertoken.InstancePrefix+strings.Repeat("x", 43))},
		"its hash, as the file has": {"box-1", basic(gitUser, runnertoken.Hash(b.b1))},
	} {
		for _, m := range [][2]string{{"GET", "/info/refs?service=git-upload-pack"}, {"POST", "/git-upload-pack"}} {
			st, all, _ := b.call(m[0], "/git/"+c[0]+m[1], c[1], nil)
			if refused == "" {
				refused = all
			}
			if st != 401 || all != refused || !strings.Contains(all, `Basic realm="reef"`) {
				t.Errorf("%s, %s: %s", what, m[0], all)
			}
		}
	}
	if st, _, _ := b.call("GET", "/git/box-2/info/refs?service=git-upload-pack", basic(gitUser, b.b2), nil); st != 200 {
		t.Errorf("box-2's own: %d", st)
	}
	if err := os.WriteFile(filepath.Join(tokens, runnertoken.GitFileName), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if st, all, _ := b.call("GET", refsPath, basic(gitUser, b.b1), nil); st != 503 || !strings.Contains(b.said(), "every git call is refused") {
		t.Errorf("with a damaged file: %s, log %q", all, b.said())
	}
}

// Everything that isn't a route has one answer, also with a good token.
func TestEverythingElseIsNotFound(t *testing.T) {
	b := newBox(t, nil)
	one := ""
	for _, c := range []string{
		"GET /", "GET /git", "GET /git/", "GET /git/box-1", "GET /git/box-1/", "GET /git/box-1/info/refs", "GET /git/box-1/info/refs?service=git-receive-pack",
		"GET /git/box-1/info/refs?service=git-upload-pack&x=1", "POST /git/box-1/info/refs?service=git-upload-pack", "GET /git/box-1/git-upload-pack",
		"POST /git/box-1/git-receive-pack", "GET /git/box-1/HEAD", "GET /git/box-1/objects/info/packs", "GET /git//box-1/info/refs?service=git-upload-pack",
		"GET /git/../git/box-1/info/refs?service=git-upload-pack", "GET /git/BOX/info/refs?service=git-upload-pack", "GET /git/box%2D1/info/refs?service=git-upload-pack",
		"GET /git/info/refs?service=git-upload-pack", "GET " + report.Path, "PUT " + report.Path, "POST " + report.Path + "/", "POST " + report.Path + "?x=1", "POST " + report.FiledPath,
		"GET " + report.FiledPath, "GET /_reef/api/instance", "POST /_reef/login", "POST /_reef/runner/v1/take", "GET /box/", "GET /box/x", "POST /box/enrol", "DELETE /", "OPTIONS " + refsPath, "TRACE /",
	} {
		m, p, _ := strings.Cut(c, " ")
		for _, auth := range []string{"", basic(gitUser, b.b1), "Bearer " + runnertoken.InstancePrefix + "x"} {
			st, all, _ := b.call(m, p, auth, nil)
			if one == "" {
				one = all
			}
			if st != 404 || all != one {
				t.Errorf("%s: %s", c, all)
			}
		}
	}
	// As no client of Go's sends it.
	for _, line := range []string{"OPTIONS * HTTP/1.1", "GET //git/box-1/info/refs?service=git-upload-pack HTTP/1.1", "CONNECT " + b.s.RunnerAddr + " HTTP/1.1"} {
		c := b.dial()
		fmt.Fprintf(c, "%s\r\nHost: x\r\n\r\n", line)
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil || resp.StatusCode != 404 {
			t.Errorf("%s: %v %v", line, resp, err)
		}
		c.Close()
	}
	if len(b.came) != 0 || b.said() != "" {
		t.Errorf("%d calls came to serve, the log has %q", len(b.came), b.said())
	}
}

func (b *box) dial() *tls.Conn {
	b.t.Helper()
	p, err := pin.Parse(b.s.Pin)
	if err != nil {
		b.t.Fatal(err)
	}
	c, err := tls.Dial("tcp", strings.TrimPrefix(b.url, "https://"), p.TLS(""))
	if err != nil {
		b.t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(30 * time.Second))
	return c
}

func TestOnlyTLS13AndHTTP1(t *testing.T) {
	b := newBox(t, nil)
	at := strings.TrimPrefix(b.url, "https://")
	if c, err := tls.Dial("tcp", at, &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12}); err == nil {
		c.Close()
		t.Error("TLS 1.2 is taken")
	}
	c, err := tls.Dial("tcp", at, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if s := c.ConnectionState(); s.NegotiatedProtocol != "http/1.1" || pin.Of(s.PeerCertificates[0]).String() != b.s.Pin {
		t.Errorf("%q, %v", s.NegotiatedProtocol, pin.Of(s.PeerCertificates[0]))
	}
}

const aToken = runnertoken.InstancePrefix + "0123456789"

func TestAReportGoesOn(t *testing.T) {
	b := newBox(t, nil)
	st, all, text := b.call("POST", report.Path, "Bearer "+aToken, strings.NewReader(`{"v":1}`), "Origin", "https://x", "X-Forwarded-For", "192.0.2.9", "Cookie", "a=b",
		"Reef-Sender-Address", "192.0.2.9", "Reef-Sender-Code", "00", "Git-Protocol", "x", "Sec-Fetch-Site", "same-origin")
	if st != 204 || text != "" {
		t.Fatal(all)
	}
	if len(b.came) != 1 {
		t.Fatalf("%d calls came", len(b.came))
	}
	r := b.came[0]
	if r.Host != b.s.RunnerAddr || r.URL.Path != report.Path || b.bodies[0] != `{"v":1}` || r.Header.Get("Authorization") != "Bearer "+aToken {
		t.Errorf("came: %+v %q", r, b.bodies)
	}
	for name := range r.Header {
		if !slices.Contains([]string{"Authorization", "Content-Type", "Content-Length", "User-Agent", "Accept-Encoding", "Reef-Sender-Address", "Reef-Sender-Code"}, name) {
			t.Errorf("the caller's %s goes along: %q", name, r.Header[name])
		}
	}
	if got := b.secret.Sender(r, []byte(b.bodies[0])); got != netip.MustParseAddr("127.0.0.1") {
		t.Errorf("the sender is %v", got)
	}

	// Serve's answer comes back as a status alone.
	for _, c := range [][2]int{{401, 401}, {403, 403}, {409, 409}, {429, 429}, {500, 500}, {200, 502}, {302, 502}} {
		b.mu.Lock()
		b.answer, b.location = c[0], b.url+"/"
		b.mu.Unlock()
		if st, all, _ := b.call("POST", report.Path, "Bearer "+aToken, strings.NewReader("{}")); st != c[1] || strings.Contains(all, "Location") {
			t.Errorf("serve says %d: %s", c[0], all)
		}
	}
	came := len(b.came)
	if came != 8 { // no redirect was followed
		t.Errorf("%d calls came", came)
	}

	// What isn't passed on.
	for what, auth := range map[string]string{"no token": "", "a git token": basic(gitUser, b.b1), "a git token as a bearer": "Bearer " + b.b1,
		"a runner's": "Bearer reef_rt_x", "a long one": "Bearer " + runnertoken.InstancePrefix + strings.Repeat("x", 300)} {
		if st, all, _ := b.call("POST", report.Path, auth, strings.NewReader("{}")); st != 401 {
			t.Errorf("%s: %s", what, all)
		}
	}
	big := strings.Repeat("x", report.MaxBody+1)
	for what, body := range map[string]io.Reader{"with its length": strings.NewReader(big), "without": io.MultiReader(strings.NewReader(big))} {
		if st, all, _ := b.call("POST", report.Path, "Bearer "+aToken, body); st != 413 {
			t.Errorf("too large, %s: %s", what, all)
		}
	}
	if len(b.came) != came || b.said() != "" {
		t.Errorf("%d more calls came, the log has %q", len(b.came)-came, b.said())
	}
}

func TestServeIsStopped(t *testing.T) {
	b := newBox(t, func(b *box, _ *Options) {
		ln, err := net.Listen("tcp", "127.0.0.1:0") // nobody has this port any more
		if err != nil {
			b.t.Fatal(err)
		}
		b.s.RunnerAddr = ln.Addr().String()
		ln.Close()
	})
	for range 3 {
		if st, all, _ := b.call("POST", report.Path, "Bearer "+aToken, strings.NewReader("{}")); st != 502 || strings.Contains(all, "127.0.0.1") {
			t.Error(all)
		}
	}
	if l := b.said(); strings.Count(l, "\n") != 1 || !strings.Contains(l, "reef serve doesn't answer on "+b.s.RunnerAddr) || strings.Contains(l, aToken) || strings.Contains(l, report.Path) {
		t.Errorf("the log: %q", l)
	}
	if st, _, _ := b.call("GET", refsPath, basic(gitUser, b.b1), nil); st != 200 {
		t.Errorf("git meanwhile: %d", st)
	}
}

// slowGit has the box's git be a script: it lists the refs as git does, and runs do for a fetch.
func slowGit(t *testing.T, b *box, do string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	d := folder(t)
	if err := os.WriteFile(filepath.Join(d, "git"), fmt.Appendf(nil, "#!/bin/sh\ncase \"$*\" in *info-refs*) exec %q \"$@\";; esac\n%s\n", real, do), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", d+":"+os.Getenv("PATH"))
}

func (b *box) fetch() (int, string) {
	st, all, _ := b.call("POST", fetchPath, basic(gitUser, b.b1), strings.NewReader("0000"), "Content-Type", "application/x-git-upload-pack-request")
	return st, all
}

// free waits until a fetch gets its turn again, so no place is lost.
func (b *box) free() {
	b.t.Helper()
	for range 200 {
		b.srv.gits.mu.Lock()
		n := b.srv.gits.n
		b.srv.gits.mu.Unlock()
		if n == 0 && len(b.srv.turn) == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	b.t.Error("a place isn't given back")
}

func TestGitTakesTooLong(t *testing.T) {
	pids := filepath.Join(folder(t), "pids")
	b := newBox(t, func(b *box, o *Options) {
		slowGit(t, b, "sleep 300 & echo $! $$ >>"+pids+"; wait")
		o.limits.git = time.Second
	})
	began := time.Now()
	st, all := b.fetch()
	if took := time.Since(began); st == 200 || took > 20*time.Second {
		t.Errorf("after %v: %s", took, all)
	}
	b.free()
	if !strings.Contains(b.said(), "git for box-1 was ended: it took longer than 1s") {
		t.Errorf("the log: %q", b.said())
	}
	gone(t, pids)
}

// gone checks that none of the processes that a script noted is left.
func gone(t *testing.T, file string) {
	t.Helper()
	out, err := os.ReadFile(file)
	if err != nil || len(strings.Fields(string(out))) < 2 {
		t.Fatalf("no process was noted: %q %v", out, err)
	}
	for _, pid := range strings.Fields(string(out)) {
		left := true
		for range 100 {
			stat, err := os.ReadFile("/proc/" + pid + "/stat")
			if left = err == nil && !strings.Contains(string(stat), ") Z "); !left {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if left {
			t.Errorf("process %s is left", pid)
		}
	}
}

// A caller who leaves takes the git of the call along, and one who doesn't read is given up.
func TestACallerWhoLeavesOrDoesntRead(t *testing.T) {
	pids := filepath.Join(folder(t), "pids")
	b := newBox(t, func(b *box, o *Options) {
		slowGit(t, b, "sleep 300 & echo $! $$ >>"+pids+"; cat /dev/zero")
		o.limits.git = 3 * time.Second
	})
	call := "POST " + fetchPath + " HTTP/1.1\r\nHost: x\r\nAuthorization: " + basic(gitUser, b.b1) + "\r\nContent-Type: application/x-git-upload-pack-request\r\nContent-Length: 4\r\n\r\n0000"
	for what, leaves := range map[string]bool{"leaves": true, "doesn't read": false} {
		c := b.dial()
		io.WriteString(c, call)
		if _, err := io.ReadFull(c, make([]byte, 1000)); err != nil {
			t.Errorf("%s: %v", what, err)
		}
		if leaves {
			c.Close()
		}
		b.free()
		gone(t, pids)
		c.Close()
	}
}

func TestAnAnswerHasAnEnd(t *testing.T) {
	b := newBox(t, func(b *box, o *Options) {
		slowGit(t, b, "cat /dev/zero")
		o.limits.answer = 1 << 20
	})
	if _, all := b.fetch(); len(all) > 1<<20+1000 {
		t.Errorf("%d bytes came", len(all))
	}
	b.free()
}

func TestManyGitCallsAtOnce(t *testing.T) {
	gate := filepath.Join(folder(t), "open")
	b := newBox(t, func(b *box, o *Options) {
		slowGit(t, b, "while [ ! -e "+gate+" ]; do sleep 0.05; done; echo done")
		o.limits.gits, o.limits.gitsEach, o.limits.queue = 2, 2, 200*time.Millisecond
	})
	got := make(chan int, 2)
	for range 2 {
		go func() { st, _ := b.fetch(); got <- st }()
	}
	for range 200 {
		if len(b.srv.turn) == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st, all := b.fetch(); st != 503 || !strings.Contains(all, "Retry-After") {
		t.Errorf("a third call of the box: %s", all)
	}
	if st, _, _ := b.call("GET", "/git/box-2/info/refs?service=git-upload-pack", basic(gitUser, b.b2), nil); st != 503 {
		t.Errorf("another box, with no git free: %d", st)
	}
	if st, _, _ := b.call("GET", refsPath, "", nil); st != 401 { // it doesn't wait for a turn
		t.Errorf("without a token: %d", st)
	}
	os.WriteFile(gate, nil, 0o600)
	for range 2 {
		if st := <-got; st != 200 {
			t.Errorf("one that ran: %d", st)
		}
	}
	if st, all := b.fetch(); st != 200 {
		t.Errorf("after them: %s", all)
	}
}

// One box can't take every place.
func TestABoxLeavesRoomForOthers(t *testing.T) {
	gate := filepath.Join(folder(t), "open")
	b := newBox(t, func(b *box, o *Options) {
		slowGit(t, b, "while [ ! -e "+gate+" ]; do sleep 0.05; done; echo done")
		o.limits.gits, o.limits.gitsEach = 3, 1
	})
	got := make(chan int, 1)
	go func() { st, _ := b.fetch(); got <- st }()
	for range 200 {
		if len(b.srv.turn) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st, _, _ := b.call("GET", refsPath, basic(gitUser, b.b1), nil); st != 503 {
		t.Errorf("a second call of the box: %d", st)
	}
	if st, _, _ := b.call("GET", "/git/box-2/info/refs?service=git-upload-pack", basic(gitUser, b.b2), nil); st != 200 {
		t.Errorf("another box meanwhile: %d", st)
	}
	os.WriteFile(gate, nil, 0o600)
	if st := <-got; st != 200 {
		t.Errorf("the first: %d", st)
	}
}

// A serve that doesn't answer holds a report for a while only, and one address has so many on their way at most.
func TestSlowReports(t *testing.T) {
	held, let := make(chan struct{}, 10), make(chan struct{})
	b := newBox(t, func(b *box, o *Options) {
		slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			held <- struct{}{}
			select {
			case <-let:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(slow.Close)
		b.s.RunnerAddr = slow.Listener.Addr().String()
		o.limits.reportsEach, o.limits.pass, o.limits.read = 2, 3*time.Second, 2*time.Second
	})
	send := func() int {
		st, _, _ := b.call("POST", report.Path, "Bearer "+aToken, strings.NewReader("{}"))
		return st
	}
	got := make(chan int, 2)
	for range 2 {
		go func() { got <- send() }()
	}
	<-held
	<-held
	if st := send(); st != 503 {
		t.Errorf("a third at once: %d", st)
	}
	for range 2 {
		if st := <-got; st != 502 {
			t.Errorf("one that got no answer: %d", st)
		}
	}
	close(let)
	if st := send(); st != 204 {
		t.Errorf("once serve answers: %d", st)
	}
	<-held

	// A report that doesn't come whole never reaches serve.
	c := b.dial()
	defer c.Close()
	began := time.Now()
	fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: 100\r\n\r\n{", report.Path, aToken)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err == nil && resp.StatusCode != 400 || time.Since(began) > 15*time.Second || len(held) != 0 {
		t.Errorf("after %v: %v %v, %d reached serve", time.Since(began), resp, err, len(held))
	}
}

// Calls that come too slowly, are too large, or aren't git's.
func TestBadGitCalls(t *testing.T) {
	b := newBox(t, func(_ *box, o *Options) { o.limits.read = time.Second })
	auth := basic(gitUser, b.b1)
	c := b.dial()
	defer c.Close()
	began := time.Now()
	fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: x\r\nAuthorization: %s\r\nContent-Type: application/x-git-upload-pack-request\r\nContent-Length: 100\r\n\r\n0000", fetchPath, auth)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err == nil && resp.StatusCode != 400 || time.Since(began) > 15*time.Second {
		t.Errorf("a body that doesn't come: %v %v after %v", resp, err, time.Since(began))
	}
	b.free()

	var bomb bytes.Buffer
	z := gzip.NewWriter(&bomb)
	z.Write(make([]byte, maxAsked+1))
	z.Close()
	const kind = "application/x-git-upload-pack-request"
	for what, c := range map[string]struct {
		body []byte
		head []string
		want int
	}{
		"too large":             {make([]byte, maxAsked+1), []string{"Content-Type", kind}, 413},
		"too large once opened": {bomb.Bytes(), []string{"Content-Type", kind, "Content-Encoding", "gzip"}, 413},
		"no gzip":               {[]byte("0000"), []string{"Content-Type", kind, "Content-Encoding", "gzip"}, 400},
		"another encoding":      {[]byte("0000"), []string{"Content-Type", kind, "Content-Encoding", "br"}, 400},
		"another type":          {[]byte("0000"), []string{"Content-Type", "text/plain"}, 415},
	} {
		if st, all, _ := b.call("POST", fetchPath, auth, bytes.NewReader(c.body), c.head...); st != c.want && st != 0 { // 0: cut off while it was sent
			t.Errorf("%s: %s", what, all)
		}
	}
}

func TestManyConnections(t *testing.T) {
	b := newBox(t, func(_ *box, o *Options) { o.limits.connsEach = 3 })
	at := strings.TrimPrefix(b.url, "https://")
	var open []net.Conn
	for range 3 {
		c, err := net.Dial("tcp", at)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		open = append(open, c)
	}
	waits := func(n int) {
		t.Helper()
		for range 100 {
			d := b.conns()
			if d == n {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%d connections are in, want %d", b.conns(), n)
	}
	waits(3)
	if st, all, _ := b.call("GET", "/", "", nil); st != 0 {
		t.Errorf("a fourth: %s", all)
	}
	open[0].Close()
	waits(2)
	if st, all, _ := b.call("GET", "/", "", nil); st != 404 {
		t.Errorf("once one has left: %s", all)
	}
}

func (b *box) conns() int {
	b.srv.conns.mu.Lock()
	defer b.srv.conns.mu.Unlock()
	return b.srv.conns.n
}

// runAs runs g's git with other arguments.
func runAs(g *gitCopy, args []string) (string, error) {
	c := exec.Command(g.sh, args...)
	c.Env, c.Dir = g.env(), "/"
	out, err := c.CombinedOutput()
	return string(out), err
}
