package remote

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/goahead"
)

func (g *goFixture) newer() (Newer, error) {
	g.t.Helper()
	d, err := NewReader(g.r.cfg.URL, g.r.cfg.TokenFile, g.sys, filepath.Join(g.t.TempDir(), "look"))
	if err != nil {
		g.t.Fatal(err)
	}
	ks, err := goahead.NewKeys(g.key.Public(), g.other.Public())
	if err != nil {
		g.t.Fatal(err)
	}
	return d.Newer(ctx, g.repo, g.key.Public(), ks, g.main)
}

// What a start and a catch-up say of a repo from a copy, by what the server has.
func TestTheServerIsAheadOfACopy(t *testing.T) {
	t.Parallel()
	for name, sys := range map[string]string{"one": oneInstance, "two": twoInstances} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGoFixture(t, sys)
			g.ok(g.r.CheckMain(ctx, g.main))
			old, oldGo := g.main, g.goRefs()["go"]
			g.change("one")
			on, newGo := g.main, g.at(goRef)
			starts := func(ahead bool) {
				t.Helper()
				g.open()
				warn, err := g.r.StartSigning(ctx, g.main)
				var x *AheadError
				if several := sys == twoInstances; errors.As(err, &x) != (ahead && several) || (warn != "") != (ahead && !several) {
					t.Errorf("%q %v", warn, err)
				}
				if g.at(goRef) != newGo || g.at(mainRef) != on {
					t.Error("the server was changed")
				}
			}
			starts(false)
			if n, err := g.newer(); err != nil || n.Tip != "" || n.Main != "" || n.Over || n.Server != on {
				t.Errorf("%+v %v", n, err)
			}
			// Saved as pending, and killed before or after its push: no copy.
			git(t, g.sys, "update-ref", "refs/reef/pending", newGo)
			git(t, g.sys, "update-ref", "refs/reef/go", oldGo)
			if n, err := g.newer(); err != nil || n.Tip != "" || n.Main != "" || n.Record.Number != 2 {
				t.Errorf("%+v %v", n, err)
			}
			starts(false) // which saves it as landed
			// The whole repo is older.
			git(t, g.sys, "update-ref", "-d", "refs/reef/pending")
			git(t, g.sys, "update-ref", "refs/reef/go", oldGo)
			git(t, g.sys, "update-ref", "refs/heads/main", old)
			g.main = old
			starts(true)
			if n, err := g.newer(); err != nil || n.Tip != newGo || n.Main != on || n.Server != on || n.Known != 1 || n.Record.Number != 2 {
				t.Errorf("%+v %v", n, err)
			}
			// Only main is.
			git(t, g.sys, "update-ref", "refs/reef/go", newGo)
			starts(true)
			if n, err := g.newer(); err != nil || n.Tip != "" || n.Main != on {
				t.Errorf("%+v %v", n, err)
			}
			if !strings.Contains(strings.Join(g.log, "\n"), "reef builder catch-up") {
				t.Errorf("the log: %q", g.log)
			}
		})
	}
}

// A server that isn't simply ahead is for a person.
func TestACatchUpTakesNothingElse(t *testing.T) {
	t.Parallel()
	refuses := func(g *goFixture, want string) {
		t.Helper()
		if n, err := g.newer(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("no %q: %+v %v", want, n, err)
		}
	}
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	first := g.at(goRef)
	g.change("one")
	last := g.at(goRef)
	g.server("update-ref", goRef, first)
	refuses(g, "is behind")
	g.server("update-ref", "-d", goRef)
	refuses(g, "has no go-ahead")
	stranger, err := goahead.NewKey("plc-1", g.key.System)
	if err != nil {
		t.Fatal(err)
	}
	g.put(stranger, 1, 9)
	refuses(g, "isn't signed with a key that was given")
	g.put(g.other, 1, 9)
	refuses(g, "isn't a newer one")
	g.put(g.other, 2, 9)
	if n, err := g.newer(); err != nil || !n.Over || n.Tip != "" || n.Main != "" || n.Server != g.at(mainRef) {
		t.Errorf("%+v %v", n, err)
	}
	g.server("update-ref", goRef, last)
	byHand := strings.TrimSpace(g.server("-c", "user.name=x", "-c", "user.email=x@example.com", "commit-tree", "-p", "main", "-m", "x", "main^{tree}"))
	g.server("update-ref", mainRef, byHand)
	refuses(g, "by hand")
}

// What a person may call gone: a server that says nothing, or has nothing. One that refuses may have a newer go-ahead.
func TestAServerThatIsGone(t *testing.T) {
	t.Parallel()
	answers := func(code int) string {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		t.Cleanup(srv.Close)
		return srv.URL + "/o/r"
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusProxyAuthRequired) }))
	t.Cleanup(proxy.Close)
	closed := httptest.NewTLSServer(http.NotFoundHandler())
	closed.Close()
	empty, full := filepath.Join(t.TempDir(), "r.git"), filepath.Join(t.TempDir(), "r.git")
	for _, d := range []string{empty, full} {
		if out, err := exec.Command("git", "init", "-q", "--bare", d).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	tree := strings.TrimSpace(git(t, full, "hash-object", "-w", "-t", "tree", "/dev/null"))
	git(t, full, "update-ref", "refs/heads/main", strings.TrimSpace(git(t, full, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit-tree", "-m", "x", tree)))
	for name, c := range map[string]struct {
		url, gone, err, proxy      string
		trusts, noGit, doubt, line bool
	}{
		"no such path":        {url: "file://" + empty + ".not", gone: "does not appear to be a git repository"},
		"an empty repo":       {url: "file://" + empty, gone: "neither a main nor a go-ahead"},
		"a main alone":        {url: "file://" + full, err: "without --server-gone"},
		"nobody listens":      {url: closed.URL + "/o/r", gone: "127.0.0.1", line: true},
		"no such repo":        {url: answers(404), trusts: true, gone: "not found", doubt: true},
		"a broken server":     {url: answers(500), trusts: true, gone: "500", line: true},
		"too many":            {url: answers(429), trusts: true, err: "and refuses"},
		"a teapot":            {url: answers(418), trusts: true, err: "and refuses"},
		"no such host":        {url: "https://plant.invalid/o/r", gone: "plant.invalid", line: true},
		"a proxy refuses":     {url: "https://plant.invalid/o/r", proxy: proxy.URL, err: "and refuses"},
		"the token is old":    {url: answers(401), trusts: true, err: "refuses what it was asked with"},
		"no right":            {url: answers(403), trusts: true, err: "refuses what it was asked with"},
		"another certificate": {url: answers(200), err: "its certificate isn't trusted here"},
		"no git here":         {url: "file://" + full, noGit: true, err: "couldn't be asked"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, func(x *Config) { x.URL = c.url; x.NoCI, x.Checks, x.APIBase, x.Repo = true, nil, "", "" })
			if c.trusts {
				wrap := filepath.Join(t.TempDir(), "git")
				writeScript(t, wrap, "exec "+f.r.git+" -c http.sslVerify=false \"$@\"\n")
				f.r.git = wrap
			}
			if c.proxy != "" {
				wrap := filepath.Join(t.TempDir(), "git")
				writeScript(t, wrap, "exec "+f.r.git+" -c http.proxy="+c.proxy+" \"$@\"\n")
				f.r.git = wrap
			}
			if c.noGit {
				f.r.git = filepath.Join(t.TempDir(), "git")
			}
			why, doubt, err := (&Reader{f.r}).Gone(ctx)
			if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) || !strings.Contains(why, c.gone) || strings.Contains(doubt, "CHECK THE TOKEN") != c.doubt ||
				strings.Contains(doubt, "THIS machine's network") != c.line {
				t.Errorf("%q, %q, %v", why, doubt, err)
			}
		})
	}
	for text, want := range map[string]bool{"The requested URL returned error: 404": false, "The requested URL returned error: 405": true, "returned error: 410": true,
		"returned error: 500": false, "CONNECT tunnel failed, response 404": true, "Received HTTP code 407 from proxy after CONNECT": true, "port 4430: refused": false} {
		if refusedWith.MatchString(text) != want {
			t.Errorf("%q refuses: %v", text, !want)
		}
	}
	f := newFixture(t, func(x *Config) { x.URL = "file://" + empty })
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if why, _, err := (&Reader{f.r}).Gone(ended); err == nil {
		t.Errorf("told to stop: %q", why)
	}
}
