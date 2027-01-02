package remote

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/pin"
	"github.com/joyautomation/reef/internal/pin/pintest"
)

// gitOver answers for the bare repo dir as a git server that can only be read, to those with the token.
func gitOver(t *testing.T, dir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, pass, _ := r.BasicAuth(); pass != secret {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		args, kind := []string{"upload-pack", "--stateless-rpc"}, "result"
		switch r.URL.Path {
		case "/plant.git/info/refs":
			args, kind = append(args, "--http-backend-info-refs"), "advertisement"
		case "/plant.git/git-upload-pack":
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			z, err := gzip.NewReader(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			body = z
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-"+kind)
		if kind == "advertisement" {
			io.WriteString(w, "001e# service=git-upload-pack\n0000")
		}
		c := exec.Command("git", append(args, dir)...)
		c.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
		c.Stdin, c.Stdout = body, w
		c.Run()
	}
}

// pinned is a follower's repo and a server with a go-ahead.
type pinned struct {
	*goFixture
	dir, scratch string // the follower's
	argv         [][]string
}

func newPinnedFixture(t *testing.T) *pinned {
	t.Helper()
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.PushMain(ctx, g.main))
	p := &pinned{goFixture: g, dir: filepath.Join(t.TempDir(), "follow.git"), scratch: t.TempDir()}
	if err := gitws.Init(ctx, p.dir); err != nil {
		t.Fatal(err)
	}
	return p
}

// open is a pinned reader of the server at url, whose git calls are noted.
func (p *pinned) open(url string, key pin.Pin) *Reader {
	p.t.Helper()
	d, err := NewPinnedReader(ctx, url+"/plant.git", key, p.token, p.dir, p.scratch)
	if err != nil {
		p.t.Fatal(err)
	}
	// In place of this test program.
	writeScript(p.t, d.r.ask, `case "$1" in Username*) echo x-access-token;; *) cat "$REEF_ASKPASS_FILE";; esac`+"\n")
	d.r.trace = func(argv, env []string) {
		p.argv = append(p.argv, argv)
		if slices.ContainsFunc(append(slices.Clone(argv), env...), func(s string) bool { return strings.Contains(s, secret) }) {
			p.t.Errorf("the token is in a git call: %q", argv)
		}
	}
	return d
}

// reads has d do all that a follower asks of the server, and says whether all of it went well, or nothing did.
func (p *pinned) reads(d *Reader) bool {
	p.t.Helper()
	// As after a restart with nothing fetched.
	git(p.t, p.dir, "update-ref", "-d", gitws.Incoming)
	os.RemoveAll(gitws.IncomingObjects(p.dir))
	if err := os.MkdirAll(gitws.IncomingObjects(p.dir), 0o700); err != nil {
		p.t.Fatal(err)
	}
	want := p.at(goRef)
	tip, terr := d.Tip(ctx)
	at, rec, sig, lerr := d.Look(ctx)
	ferr := d.Fetch(ctx)
	for _, err := range []error{terr, lerr, ferr} {
		if err != nil && strings.Contains(err.Error(), secret) {
			p.t.Error("the error has the token")
		}
	}
	if terr != nil && lerr != nil && ferr != nil && tip == "" && at == "" {
		if got := git(p.t, p.dir, "for-each-ref", gitws.Incoming); got != "" {
			p.t.Errorf("fetched all the same: %s", got)
		}
		return false
	}
	if terr != nil || lerr != nil || ferr != nil || tip != want || at != want || len(rec) == 0 || len(sig) == 0 {
		p.t.Errorf("tip %s %v, look %s %v, fetch %v; want %s", tip, terr, at, lerr, ferr, want)
	}
	if got := git(p.t, p.dir, "rev-parse", gitws.Incoming); got != want {
		p.t.Errorf("fetched %s, want %s", got, want)
	}
	return true
}

func TestPinnedReader(t *testing.T) {
	p := newPinnedFixture(t)
	// A proxy of the environment would get the call.
	proxy := pintest.Serve(t, nil, 0, nil)
	for _, v := range []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(v, proxy.URL)
	}
	ca, key, other := pintest.NewCA(t), pintest.NewKey(t), pintest.NewKey(t)
	for _, c := range []struct {
		name string
		cert tls.Certificate
		most uint16
		ok   bool
	}{
		{"self-signed", key.Cert(t, nil, nil), 0, true},
		{"another name", key.Cert(t, nil, func(c *x509.Certificate) { c.IPAddresses, c.DNSNames = nil, []string{"x.example"} }), 0, true},
		{"expired", key.Cert(t, ca, func(c *x509.Certificate) { c.NotAfter = time.Now().Add(-time.Minute) }), 0, true},
		{"another key", other.Cert(t, nil, nil), 0, false},
		{"another key, of a good CA", other.Cert(t, ca, nil), 0, false},
		{"TLS 1.2", key.Cert(t, nil, nil), tls.VersionTLS12, false},
	} {
		s := pintest.Serve(t, &c.cert, c.most, gitOver(t, p.remote))
		if got := p.reads(p.open(s.URL, key.Pin(t))); got != c.ok {
			t.Errorf("%s: read %v", c.name, got)
		}
		if n := s.Requests.Load(); c.ok != (n > 0) || c.ok != (s.Tokens.Load() > 0) {
			t.Errorf("%s: %d requests arrived, %d with the token", c.name, n, s.Tokens.Load())
		}
		if s.Conns.Load() == 0 {
			t.Errorf("%s: it was never asked: that proves nothing", c.name)
		}
	}
	if proxy.Conns.Load() != 0 {
		t.Error("the proxy was asked")
	}

	// The two settings come together in every call.
	for _, a := range p.argv {
		var pins, off int
		for _, s := range a {
			if strings.HasPrefix(s, "http.pinnedPubkey=") {
				pins++
			}
			if s == "http.sslVerify=false" {
				off++
			}
		}
		if pins != 1 || off != 1 {
			t.Errorf("%d pins, and the check is off %d times: %q", pins, off, a)
		}
	}
	// And without a pin there is neither, nor anything else that is new.
	d, err := NewReader("https://git.example.com/plant.git", p.token, p.dir, p.scratch)
	if err != nil {
		t.Fatal(err)
	}
	if a := strings.Join(d.r.args("ls-remote"), " "); strings.Contains(a, "http.pinned") || strings.Contains(a, "http.ssl") || strings.Contains(a, "http.proxy") {
		t.Errorf("without a pin: %s", a)
	}
	if at, _, err := d.r.apart(ctx); at != nil || err != nil {
		t.Errorf("without a pin: %q %v", at, err)
	}
	if left, _ := filepath.Glob(filepath.Join(p.scratch, "look-*")); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
}

// What the repo's config and a user's say of a connection counts for nothing. Each of these lines would change it, as the control shows.
func TestNoConfigChangesAPin(t *testing.T) {
	p := newPinnedFixture(t)
	key, theirs := pintest.NewKey(t), pintest.NewKey(t)
	cert := theirs.Cert(t, nil, nil)
	s := pintest.Serve(t, &cert, 0, gitOver(t, p.remote)) // with another key than the pinned one
	evil := pintest.Serve(t, &cert, 0, gitOver(t, p.remote))
	proxy := pintest.Serve(t, nil, 0, nil)
	url := s.URL + "/plant.git"
	conf := filepath.Join(p.dir, "config")
	own, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	pinLine := "\tpinnedPubkey = " + theirs.Pin(t).String() + "\n\tsslVerify = false\n"
	more := filepath.Join(t.TempDir(), "more")
	if err := os.WriteFile(more, []byte("[http \""+url+"\"]\n"+pinLine), 0o600); err != nil {
		t.Fatal(err)
	}
	wrong := p.open(s.URL, key.Pin(t))
	home := filepath.Join(p.scratch, "home", ".gitconfig")
	for name, lines := range map[string]string{
		"all servers":      "[http]\n" + pinLine,
		"this server":      "[http \"" + s.URL + "\"]\n" + pinLine,
		"this address":     "[http \"" + url + "\"]\n" + pinLine,
		"with a user":      "[http \"" + strings.Replace(url, "https://", "https://x-access-token@", 1) + "\"]\n" + pinLine,
		"another file":     "[include]\n\tpath = " + more + "\n",
		"another address":  "[url \"" + evil.URL + "/\"]\n\tinsteadOf = " + s.URL + "/\n[http \"" + evil.URL + "\"]\n" + pinLine,
		"redirects":        "[http \"" + s.URL + "\"]\n\tfollowRedirects = true\n" + pinLine,
		"a remote's proxy": "[remote \"" + url + "\"]\n\tproxy = " + proxy.URL + "\n",
		"a proxy":          "[http \"" + s.URL + "\"]\n\tproxy = " + proxy.URL + "\n",
	} {
		if err := os.WriteFile(conf, append(slices.Clone(own), lines...), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(home, []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
		if p.reads(wrong) {
			t.Errorf("%s: the config put another key in place of the pinned one", name)
		}
		if a, b, c := s.Requests.Load(), evil.Conns.Load(), proxy.Conns.Load(); a != 0 || b != 0 || c != 0 {
			t.Errorf("%s: %d requests, and %d and %d connections elsewhere", name, a, b, c)
		}
	}
	// With the right pin all of it is still passed over: the config has the proxy and the other address at once.
	if err := os.WriteFile(conf, append(slices.Clone(own), "[remote \""+url+"\"]\n\tproxy = "+proxy.URL+"\n[url \""+evil.URL+"/\"]\n\tinsteadOf = "+s.URL+"/\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if !p.reads(p.open(s.URL, theirs.Pin(t))) || evil.Conns.Load() != 0 || proxy.Conns.Load() != 0 {
		t.Error("the config counts with the right pin")
	}
	// Control: the same call on the real repo, as it is without apart, goes by its config.
	if err := os.WriteFile(conf, append(slices.Clone(own), "[http \""+url+"\"]\n"+pinLine...), 0o600); err != nil {
		t.Fatal(err)
	}
	before := s.Requests.Load()
	wrong.r.run(ctx, "ls-remote", url, mainRef)
	if s.Requests.Load() == before {
		t.Error("the config changes nothing there either: the checks above prove nothing")
	}
}

func TestAPinnedReaderFollowsNoRedirect(t *testing.T) {
	p := newPinnedFixture(t)
	key := pintest.NewKey(t)
	cert := key.Cert(t, nil, nil)
	plain := pintest.Serve(t, nil, 0, gitOver(t, p.remote))
	elsewhere := pintest.Serve(t, &cert, 0, gitOver(t, p.remote))
	for _, to := range []*pintest.Server{plain, elsewhere} {
		s := pintest.Serve(t, &cert, 0, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, to.URL+r.URL.RequestURI(), http.StatusFound)
		})
		if p.reads(p.open(s.URL, key.Pin(t))) {
			t.Error("it followed the redirect")
		}
		if s.Requests.Load() == 0 || to.Conns.Load() != 0 {
			t.Errorf("%d requests, and %d connections to the other server", s.Requests.Load(), to.Conns.Load())
		}
	}
}

func TestTheServersKeyChangesWhileAPinnedReaderRuns(t *testing.T) {
	p := newPinnedFixture(t)
	key := pintest.NewKey(t)
	cert := key.Cert(t, nil, nil)
	s := pintest.Serve(t, &cert, 0, gitOver(t, p.remote))
	d := p.open(s.URL, key.Pin(t))
	if !p.reads(d) {
		t.Fatal("the right key isn't taken")
	}
	s.Change(pintest.NewKey(t).Cert(t, nil, nil))
	before := s.Requests.Load()
	if p.reads(d) || s.Requests.Load() != before {
		t.Errorf("another key: %d more requests", s.Requests.Load()-before)
	}
	s.Change(key.Cert(t, pintest.NewCA(t), nil)) // another certificate for the first key
	git(t, p.dir, "pack-refs", "--all")          // as git may do by itself
	if !p.reads(d) {
		t.Error("the first key isn't taken any more")
	}
}

// A git that passes over the pin, or over the version of TLS, is found out before anything is asked of the real server.
func TestAGitThatKeepsToNoPin(t *testing.T) {
	p := newPinnedFixture(t)
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	without := func(setting string) string {
		return `for a do shift; case "$a" in ` + setting + `=*) a=x.y=z;; esac; set -- "$@" "$a"; done; exec ` + real + ` "$@"` + "\n"
	}
	key := pintest.NewKey(t)
	cert := key.Cert(t, nil, nil)
	s := pintest.Serve(t, &cert, 0, nil)
	try := func(script string) error {
		t.Helper()
		k := key.Pin(t)
		cfg := Config{URL: s.URL + "/plant.git", TokenFile: p.token, GitDir: p.dir, Scratch: p.scratch, NoCI: true, Pin: &k}
		cfg.Git = filepath.Join(t.TempDir(), "git")
		writeScript(t, cfg.Git, script)
		d, err := newReader(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return d.r.keepsPins(ctx)
	}
	for name, c := range map[string]struct{ script, say string }{
		"as it is":     {"exec " + real + " \"$@\"\n", ""},
		"no pins":      {without("http.pinnedPubkey"), "talks to a server with another key"},
		"any TLS":      {without("http.sslVersion"), "takes TLS 1.2"},
		"only with CA": {without("http.sslVerify"), "doesn't reach a server that has the pinned key"},
		"no https": {`case "$*" in *ls-remote*) echo "fatal: unable to find remote helper for 'https'" >&2; exit 128;; esac; exec ` + real + " \"$@\"\n",
			"didn't reach Reef's own server"},
	} {
		if err := try(c.script); (err == nil) != (c.say == "") || err != nil && !strings.Contains(err.Error(), c.say) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if s.Conns.Load() != 0 {
		t.Error("the real server was asked")
	}
	over, cancel := context.WithCancel(ctx)
	cancel()
	if d, err := NewPinnedReader(over, s.URL+"/plant.git", key.Pin(t), p.token, p.dir, p.scratch); d != nil || err == nil {
		t.Error("a try that was cut short passes")
	}
	for _, url := range []string{"file://" + p.remote, "http://127.0.0.1:1/plant.git"} {
		if d, err := NewPinnedReader(ctx, url, key.Pin(t), p.token, p.dir, p.scratch); d != nil || err == nil {
			t.Errorf("%s is taken with a pin", url)
		}
	}
}
