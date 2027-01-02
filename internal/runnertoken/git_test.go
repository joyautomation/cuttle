package runnertoken

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func gitDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.Chmod(d, 0o755); err != nil { // whatever the umask is
		t.Fatal(err)
	}
	return d
}

func TestGitTokens(t *testing.T) {
	d, now := gitDir(t), time.Now()
	g := OpenGitRegistry(d, true, t.Logf)
	is := func(bearer, want string) {
		t.Helper()
		got, err := g.Lookup(bearer)
		if want == "" && !errors.Is(err, ErrUnknown) || want != "" && (err != nil || got.Name != want) {
			t.Errorf("want %q: %q %v", want, got.Name, err)
		}
	}
	is("", "")
	a, ta, err := AddGit(d, "box-1", "", now)
	if err != nil || !strings.HasPrefix(a, GitPrefix) || len(a) != len(GitPrefix)+43 {
		t.Fatal(err, len(a))
	}
	b, tb, err := AddGit(d, "box-2", "", now)
	if err != nil {
		t.Fatal(err)
	}
	is(a, "box-1")
	is(b, "box-2")
	is(a+"x", "")
	is(Hash(a), "")

	// One live token for a name, and only the one that is named is replaced.
	for _, other := range []string{"", tb.ID} {
		if _, _, err := AddGit(d, "box-1", other, now); err == nil {
			t.Errorf("a second token, replacing %q", other)
		}
	}
	is(b, "box-2")
	a2, ta2, err := AddGit(d, "box-1", ta.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	is(a, "")
	is(a2, "box-1")
	if err := errors.Join(RevokeGitID(d, ta2.ID, now), RevokeGitID(d, ta.ID, now)); err != nil {
		t.Error(err)
	}
	is(a2, "")
	is(b, "box-2")
	if RevokeGitID(d, "gt-none", now) == nil || RevokeGit(d, "box-1", now) == nil {
		t.Error("a token that isn't there was revoked")
	}
	if err := RevokeGit(d, "box-2", now); err != nil {
		t.Error(err)
	}
	is(b, "")

	out := filepath.Join(t.TempDir(), "token")
	if _, err := AddGitFile(d, "box-1", out, now); err != nil {
		t.Fatal(err)
	}
	c, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	is(strings.TrimSpace(string(c)), "box-1")
	if l, err := ListGit(d); err != nil || len(l) != 4 {
		t.Errorf("the list: %v %v", l, err)
	}
	file, err := os.ReadFile(filepath.Join(d, GitFileName))
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []string{a, b, a2, strings.TrimSpace(string(c))} {
		if strings.Contains(string(file), strings.TrimPrefix(x, GitPrefix)) {
			t.Error("a token is in the file")
		}
	}
	if fi, err := os.Stat(filepath.Join(d, GitFileName)); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("box-serve couldn't read it: %v %v", fi.Mode(), err)
	}
}

// What the reader doesn't trust lets nobody in, and the log says why.
func TestGitTokensOfTheWrongHand(t *testing.T) {
	d := gitDir(t)
	a, _, err := AddGit(d, "box-1", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, GitFileName)
	var log []string
	logf := func(f string, a ...any) { log = append(log, f) }
	refused := func(what string, g *GitRegistry) {
		t.Helper()
		if _, err := g.Lookup(a); err == nil || errors.Is(err, ErrUnknown) || len(log) == 0 {
			t.Errorf("%s: %v, %d lines in the log", what, err, len(log))
		}
		log = nil
	}
	refused("the reader's own file", OpenGitRegistry(d, false, logf))
	g := OpenGitRegistry(d, true, t.Logf)
	for _, m := range []os.FileMode{0o664, 0o646} {
		if err := os.Chmod(p, m); err != nil {
			t.Fatal(err)
		}
		refused(m.String(), OpenGitRegistry(d, true, logf))
		if _, err := g.Lookup(a); err == nil {
			t.Errorf("%v: one that was open already still takes it", m)
		}
	}
	os.Chmod(p, 0o644)
	if _, err := g.Lookup(a); err != nil {
		t.Error("put right:", err)
	}
	if err := os.WriteFile(p, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused("half a file", OpenGitRegistry(d, true, logf))

	for _, m := range []os.FileMode{0o775, 0o757} {
		os.Chmod(d, m)
		if _, _, err := AddGit(d, "box-2", "", time.Now()); err == nil || !strings.Contains(err.Error(), "nobody else can write") {
			t.Errorf("a folder with mode %v: %v", m, err)
		}
	}
	os.Chmod(d, 0o755)
	getuid = func() int { return os.Getuid() + 1 }
	defer func() { getuid = os.Getuid }()
	if _, _, err := AddGit(d, "box-2", "", time.Now()); err == nil || !strings.Contains(err.Error(), "owned by this user") {
		t.Errorf("somebody else's folder: %v", err)
	}
}
