package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/store"
)

// The git server of a builder from a copy is gone for good: its units start once a person has said of each one that it runs
// nowhere else, and only for this copy.
func TestABuilderWhoseServerIsGone(t *testing.T) {
	p := newPairWith(t, "version: 1\ninstances: [{name: a}, {name: b}]\nassign: [{unit: lift, on: a}, {unit: pump, on: a}, {unit: well, on: b}]\n"+
		"roles: [{role: builder, on: a}]\n", []string{"lift", "pump", "well"}, nil)
	waitFor(t, "a go-ahead", 30*time.Second, func() bool {
		return exec.Command("git", "--git-dir", p.repo, "rev-parse", "-q", "--verify", "refs/reef/go").Run() == nil
	})
	p.ends(p.builder)
	if blindHere(p.repo) {
		t.Skip("this file system shows no copy")
	}
	args := []string{"builder", "catch-up", "--server-gone", "--repo", p.repo, "--state", p.e2e.state, "--remote", "file://" + p.server,
		"--remote-token-file", p.tokenFile, "--signing-key", p.key + ".pub"}
	says := func(ok bool, word, want string) string {
		t.Helper()
		out := p.asked(ok, word, args...)
		if !strings.Contains(out, want) {
			t.Errorf("told %q: no %q in %s", word, want, out)
		}
		return out
	}
	const both = "lift\npump\n"
	away := p.server + ".away"
	move := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	move(p.server, away)
	says(false, both, "nothing here shows that the repo is from a copy")
	p.copyOf()()
	move(away, p.server)
	says(false, both, "without --server-gone")
	move(p.server, away)

	if out := p.asked(false, "a\n", slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--server-gone" })...); !strings.Contains(out, "with --server-gone") {
		t.Errorf("the plain command doesn't name the other one: %s", out)
	}
	refs := gitOut(t, p.repo, "for-each-ref")
	out := says(false, "lift\nwell\n", "no unit here starts, also none whose name you typed")
	for _, w := range []string{"lift, pump\n", "number 1 of 20", "version:  " + gitOut(t, p.repo, "rev-parse", "main") + " of 20", "does not appear to be a git repository", "lift runs nowhere else. Type lift:"} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in %s", w, out)
		}
	}
	says(false, "a\n", "not confirmed")
	says(false, "lift\n", "not confirmed") // stdin ends
	p.endsWith("from a copy")
	p.blindList()
	// Killed before the word is saved.
	ended := make(chan bool)
	go func() {
		defer close(ended)
		err := catchUp(t.Context(), catchUpOpts{repo: p.repo, state: p.e2e.state, remote: "file://" + p.server, tokenFile: p.tokenFile, key: p.key + ".pub", gone: true,
			step: func(s string) {
				if s == "list" {
					runtime.Goexit()
				}
			}}, strings.NewReader(both), &strings.Builder{})
		t.Errorf("it went on: %v", err)
	}()
	<-ended
	p.endsWith("from a copy")
	says(true, both, "Done.")
	if now := gitOut(t, p.repo, "for-each-ref"); now != refs {
		t.Errorf("the refs were changed:\n%s\nwere\n%s", now, refs)
	}
	if said := p.add(true, "b", "b.join"); !strings.Contains(said, "may have joined as b before") {
		t.Errorf("b counts as new: %s", said)
	}
	for range 2 { // the word holds on
		p.startBuilder()
		waitFor(t, "both units to run", 60*time.Second, func() bool { return runningIn(t, p.e2e.state) == 2 })
		p.ends(p.builder)
	}
	p.copyOf()()
	p.endsWith("from a copy") // and not for another copy

	// The server is heard after all, and has something newer.
	says(true, both, "Done.")
	move(away, p.server)
	old := gitOut(t, p.repo, "rev-parse", "main")
	p.signsAt(gitOut(t, p.repo, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit-tree", "-p", old, "-m", "theirs", old+"^{tree}"), 9, "")
	p.endsWith()
}

// Whose units it asks for, on any file system: a marker that can't be read is a sign of a copy on each.
func TestServerGoneIsForThisBuilder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	at := func(n string) string { return filepath.Join(dir, n) }
	key := func(file, name, system string) *goahead.PrivateKey {
		t.Helper()
		k, err := goahead.NewKey(name, system)
		if err != nil {
			t.Fatal(err)
		}
		if err := k.Write(at(file)); err != nil {
			t.Fatal(err)
		}
		return k
	}
	a := key("a", "a", "")
	key("b", "b", a.System)
	key("c", "c", a.System)
	repo := signedRepo(t, a, "version: 1\ninstances: [{name: a}, {name: b}]\nassign: [{unit: well, on: b}]\nroles: [{role: builder, on: a}]\n")
	for name, text := range map[string]string{"token": "x\n", "builder-marker.json": "{"} {
		if err := os.WriteFile(at(name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	says := func(code int, want, word string, keys ...string) {
		t.Helper()
		defer letsGo(t, dir)
		var out bytes.Buffer
		if got := builderCmd(t.Context(), append([]string{"catch-up", "--server-gone", "--repo", repo, "--state", dir, "--remote", "file://" + at("none.git"), "--remote-token-file", at("token"),
			"--signing-key"}, keys...), strings.NewReader(word), &out, &out); got != code || !strings.Contains(out.String(), want) {
			t.Errorf("%v: %d, no %q in %s", keys, got, want, out.String())
		}
	}
	says(2, "usage: reef builder catch-up", "a\n", at("a.pub"), "--name", "a")
	says(1, "doesn't hold with the keys given", "b\n", at("b.pub"))
	says(1, "signed with another key, of a", "well\n", at("b.pub"), "--builder-key", at("a.pub"))
	says(1, "not confirmed", "\n", at("a.pub")) // it has no unit: its own name
	gitOut(t, repo, "update-ref", "-d", "refs/reef/go")
	says(1, "system.yaml has no such instance", "c\n", at("c.pub"))
	says(0, "No other machine runs as a. Type a: ", "a\n", at("a.pub"))
	says(1, "nothing here shows that the repo is from a copy", "a\n", at("a.pub"))
}

// GitHub says 404 also to a token without rights, and then the typed names are all that stands between two controllers and the
// same outputs: so the warning stands right above the first name, and only when the server said so.
func TestNotFoundIsDoubtedAboveTheNames(t *testing.T) {
	dir := t.TempDir()
	at := func(n string) string { return filepath.Join(dir, n) }
	k, err := goahead.NewKey("a", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Write(at("a")); err != nil {
		t.Fatal(err)
	}
	repo := signedRepo(t, k, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}, {unit: pump, on: a}]\nroles: [{role: builder, on: a}]\n")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(at("bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"token": "x\n", "builder-marker.json": "{", "bin/git": "#!/bin/sh\nexec " + git + " -c http.sslVerify=false \"$@\"\n"} {
		if err := os.WriteFile(at(name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(at("bin/git"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", at("bin")+":"+os.Getenv("PATH"))
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	asked := func(remote string) string {
		t.Helper()
		var out bytes.Buffer
		if got := builderCmd(t.Context(), []string{"catch-up", "--server-gone", "--repo", repo, "--state", dir, "--remote", remote, "--remote-token-file", at("token"),
			"--signing-key", at("a.pub")}, strings.NewReader("no\n"), &out, &out); got != 1 || !strings.Contains(out.String(), "not confirmed") {
			t.Fatalf("%d: %s", got, out.String())
		}
		return out.String()
	}
	out := asked(srv.URL + "/o/r")
	above, _, _ := strings.Cut(out, "lift runs nowhere else. Type lift:")
	parts := strings.Split(strings.TrimSuffix(above, "\n"), "\n\n")
	last := parts[len(parts)-1]
	for _, w := range []string{"CHECK THE TOKEN", "404", "token without rights"} {
		if !strings.Contains(last, w) {
			t.Errorf("no %q right above the first name, but %q, in %s", w, last, out)
		}
	}
	if out := asked("file://" + at("none.git")); strings.Contains(out, "CHECK THE TOKEN") {
		t.Errorf("a warning about the token where none was refused: %s", out)
	}
}

// The units that a person is asked of are those of the version that serve starts on without the git server, which can be older
// than main, and those of main.
func TestWhatStartsWithoutTheServer(t *testing.T) {
	t.Parallel()
	dir, state := filepath.Join(t.TempDir(), "system.git"), t.TempDir()
	if err := gitws.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	system := func(units string) map[string]string {
		return map[string]string{"system.yaml": "version: 1\ninstances: [{name: a}, {name: b}]\nassign: [" + units + "]\nroles: [{role: builder, on: a}]\n"}
	}
	seedRepo(t, dir, system("{unit: pump, on: a}, {unit: lift, on: a}"))
	old := gitOut(t, dir, "rev-parse", "main")
	seedRepo(t, dir, system("{unit: pump, on: b}, {unit: lift, on: a}, {unit: fan, on: a}"))
	head := gitOut(t, dir, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit-tree", "-p", old, "-m", "x\n\nReef-Request: r-20260101-0001\nReef-Approved-By: x", "main^{tree}")
	gitOut(t, dir, "update-ref", "refs/heads/main", head)
	repo, err := gitws.Open(t.Context(), dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	is := func(on string, units ...string) {
		t.Helper()
		if got, us, err := startsWithout(t.Context(), repo, state, "a", head, "", false); err != nil || got != on || !slices.Equal(us, units) {
			t.Errorf("%s %v %v", got, us, err)
		}
	}
	is(head, "fan", "lift")
	s, err := store.OpenState(state)
	if err != nil {
		t.Fatal(err)
	}
	const id = "r-20260101-0001"
	if err := s.Create(store.Request{ID: id, State: store.Queued}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(id, func(r *store.Request) error { r.Merge, r.Remote = head, &store.RemoteGate{Onto: old}; return nil }); err != nil {
		t.Fatal(err)
	}
	s.Close()
	is(old, "fan", "lift", "pump")
	// An earlier catch-up set main, and the person is asked of what starts then.
	if got, us, err := startsWithout(t.Context(), repo, state, "a", head, head, false); err != nil || got != head || !slices.Equal(us, []string{"fan", "lift"}) {
		t.Errorf("with a floor: %s %v %v", got, us, err)
	}
	// The git server answers and has nothing: then serve starts on main.
	if got, us, err := startsWithout(t.Context(), repo, state, "a", head, "", true); err != nil || got != head || !slices.Equal(us, []string{"fan", "lift"}) {
		t.Errorf("an empty server: %s %v %v", got, us, err)
	}
}
