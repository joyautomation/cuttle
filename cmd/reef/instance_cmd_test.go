package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
)

// signedRepo is a builder's system repo whose newest go-ahead, for system.yaml as given,
// k has signed.
func signedRepo(t *testing.T, k *goahead.PrivateKey, system string) string {
	t.Helper()
	ctx, dir := t.Context(), filepath.Join(t.TempDir(), "system.git")
	if err := gitws.Init(ctx, dir); err != nil {
		t.Fatal(err)
	}
	seedRepo(t, dir, map[string]string{"system.yaml": system})
	main := gitOut(t, dir, "rev-parse", "main")
	r, err := gitws.Open(ctx, dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	files, err := r.FilesSum(ctx, main)
	if err != nil {
		t.Fatal(err)
	}
	names, err := r.InstancesAt(ctx, main)
	if err != nil {
		t.Fatal(err)
	}
	rec := goahead.Record{V: goahead.Format, System: k.System, Term: 1, Number: 7, Builder: k.Builder, Key: k.ID(), Prev: strings.Repeat("1", 64),
		At: time.Now().UTC().Format(time.RFC3339), Complete: true, Moves: []goahead.Move{}}
	for _, n := range names {
		rec.Instances = append(rec.Instances, goahead.Instance{Name: n, Commit: main, Files: files})
	}
	b, sig, err := k.Sign(rec)
	if err != nil {
		t.Fatal(err)
	}
	c, err := r.WriteGoAhead(ctx, b, sig, []string{main})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.SetGoRef(ctx, "go", c); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestInstanceCommand(t *testing.T) {
	dir := t.TempDir()
	at := func(n string) string { return filepath.Join(dir, n) }
	key := func(name, system string) *goahead.PrivateKey {
		t.Helper()
		k, err := goahead.NewKey(name, system)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	a := key("a", "")
	c, thief, wrong := key("c", a.System), key("a", a.System), key("a", "")
	for n, k := range map[string]*goahead.PrivateKey{"a": a, "c": c, "thief": thief, "wrong": wrong} {
		if err := k.Write(at(n)); err != nil {
			t.Fatal(err)
		}
	}
	repo := signedRepo(t, a, "version: 1\ninstances: [{name: a}, {name: b}, {name: c}]\nassign: []\nroles: [{role: builder, on: a}]\n")
	run := func(in string, args ...string) (int, string) {
		var out bytes.Buffer
		return instanceCmd(args, strings.NewReader(in), &out, &out), out.String()
	}
	good := []string{"add", "b", "--repo", repo, "--signing-key", at("a"), "--builder-key", at("c.pub"), "--out", at("b.join")}
	before := gitOut(t, repo, "for-each-ref")
	code, said := run("", good...)
	if code != 0 || !strings.Contains(said, "for one machine only") || !strings.Contains(said, a.ID()) || !strings.Contains(said, c.ID()) || !strings.Contains(said, "number:   7") {
		t.Fatalf("add: %d %s", code, said)
	}
	if gitOut(t, repo, "for-each-ref") != before {
		t.Error("add changed the builder's repo")
	}
	if b, _ := os.ReadFile(at("b.join")); bytes.Contains(b, []byte("private")) {
		t.Error("the file has a private key in it")
	}

	add := func(name, key string, more ...string) []string {
		return append([]string{"add", name, "--repo", repo, "--signing-key", at(key), "--out", at("no.join")}, more...)
	}
	empty := at("empty.git")
	if err := gitws.Init(t.Context(), empty); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct {
		args []string
		code int
		say  string
	}{
		{nil, 2, "usage"}, {[]string{"x"}, 2, "usage"}, {[]string{"add"}, 2, "usage"}, {[]string{"add", "--repo", repo}, 2, "usage"},
		{[]string{"add", "b", "--repo", repo}, 2, "usage"}, {[]string{"join"}, 2, "usage"}, {[]string{"join", at("b.join")}, 2, "usage"},
		{[]string{"confirm"}, 2, "usage"}, {append(add("b", "a"), "more"), 2, "usage"},
		{good, 1, "exists"}, // never written over
		{add("a", "a"), 1, "a is the builder: "},
		{add("d", "a"), 1, "doesn't name d"},
		{add("b", "none"), 1, "no such file"},
		{add("b", "thief"), 1, ""},
		{add("b", "a", "--builder-key", at("wrong.pub")), 1, ""},
		{[]string{"add", "b", "--repo", empty, "--signing-key", at("a"), "--out", at("no.join")}, 1, "no go-ahead on the git server yet"},
		{[]string{"join", at("a.pub"), "--state", at("s")}, 1, ""},
		{[]string{"join", at("b.join"), "--state", dir}, 1, "holds something else"},
		{[]string{"confirm", "--state", at("s")}, 1, ""},
		{[]string{"let-go"}, 2, "usage"}, {[]string{"let-go", "--state", at("s")}, 2, "usage"},
		{[]string{"let-go", "--state", at("s"), "--by", "ann"}, 1, "isn't the state folder"},
	} {
		if code, out := run("", bad.args...); code != bad.code || !strings.Contains(out, bad.say) {
			t.Errorf("%v: %d %s", bad.args, code, out)
		}
	}
	for _, p := range []string{"no.join", "s"} {
		if _, err := os.Lstat(at(p)); err == nil {
			t.Errorf("a refused command left %s", p)
		}
	}

	// b has the role in system.yaml, as the builder before a had: a signs, so b can follow it.
	other := signedRepo(t, a, "version: 1\ninstances: [{name: a}, {name: b}]\nassign: []\nroles: [{role: builder, on: b}]\n")
	if code, out := run("", "add", "b", "--repo", other, "--signing-key", at("a"), "--out", at("old.join")); code != 0 {
		t.Errorf("the one with the role in system.yaml: %d %s", code, out)
	}

	// c has become the builder by its go-ahead, and system.yaml still says a. In whichever order the keys come.
	took := signedRepo(t, c, "version: 1\ninstances: [{name: a}, {name: c}]\nassign: []\nroles: [{role: builder, on: a}]\n")
	for _, k := range [][2]string{{"a", "c.pub"}, {"c", "a.pub"}} {
		if code, out := run("", "add", "c", "--repo", took, "--signing-key", at(k[0]), "--builder-key", at(k[1]), "--out", at("no.join")); code != 1 || !strings.Contains(out, "c is the builder: ") {
			t.Errorf("the builder by its go-ahead, %v: %d %s", k, code, out)
		}
	}
	if _, err := os.Lstat(at("no.join")); err == nil {
		t.Error("a file for the builder itself")
	}

	token := regexp.MustCompile(`(?m)^REEF_TOKEN=\S{20,}$`)
	code, first := run("b\n", "join", at("b.join"), "--state", at("b")) // a repo without a list: it asks
	if code != 0 || len(token.FindAllString(first, -1)) != 1 || !strings.Contains(first, a.ID()) || !strings.Contains(first, "no go-ahead older than number 7") || !strings.Contains(first, "One file is for one machine") {
		t.Fatalf("join: %d %s", code, first)
	}
	tok := strings.TrimPrefix(token.FindString(first), "REEF_TOKEN=")
	filepath.WalkDir(at("b"), func(p string, _ os.DirEntry, _ error) error {
		if b, err := os.ReadFile(p); err == nil && bytes.Contains(b, []byte(tok)) {
			t.Errorf("the token is in %s", p)
		}
		return nil
	})
	if code, out := run("", "join", at("b.join"), "--state", at("b")); code != 0 || token.MatchString(out) || !strings.Contains(out, "stays as it was") {
		t.Errorf("join again: %d %s", code, out)
	}
	if code, out := run("b\n", "join", at("b.join"), "--state", at("b2")); code != 0 || strings.Contains(out, tok) {
		t.Errorf("another folder has the same token: %d %s", code, out)
	}

	// While serve runs on the folder.
	_, lock, err := openState(at("b"))
	if err != nil {
		t.Fatal(err)
	}
	if code, out := run("", "join", at("b.join"), "--state", at("b")); code != 1 {
		t.Errorf("join beside a running serve: %d %s", code, out)
	}
	lock.Close()

	for _, in := range []string{"", "\n", "a\n", "yes\n"} {
		if code, out := run(in, "confirm", "--state", at("b")); code != 1 || !strings.Contains(out, "nothing was changed") {
			t.Errorf("confirm with %q: %d %s", in, code, out)
		}
	}
	for _, in := range []string{"b\n", "b"} {
		if code, out := run(in, "confirm", "--state", at("b")); code != 0 || !strings.Contains(out, "Nothing here shows") {
			t.Errorf("confirm with %q: %d %s", in, code, out)
		}
	}

	asked := filepath.Join(at("b"), "follow", "let-go.json")
	letGo := func(in string, more ...string) (int, string) {
		return run(in, append([]string{"let-go", "--state", at("b"), "--by", "ann"}, more...)...)
	}
	if code, out := letGo("b\n"); code != 1 || !strings.Contains(out, "nobody holds") {
		t.Errorf("let-go of nothing: %d %s", code, out)
	}
	if err := os.WriteFile(filepath.Join(at("b"), "follow", "back.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{"", "a\n", "yes\n"} {
		if code, out := letGo(in); code != 1 || !strings.Contains(out, "can't be read") || !strings.Contains(out, "nothing was changed") {
			t.Errorf("let-go with %q: %d %s", in, code, out)
		}
	}
	if _, err := os.Lstat(asked); err == nil {
		t.Error("asked without a yes")
	}
	_, lock, err = openState(at("b")) // serve runs
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	for _, x := range [][]string{{"b\n"}, {"", "--yes"}} {
		os.Remove(asked)
		code, out := letGo(x[0], x[1:]...)
		if b, err := os.ReadFile(asked); code != 0 || err != nil || !strings.Contains(string(b), `"by": "ann"`) {
			t.Errorf("let-go %q: %d %s, %s %v", x, code, out, b, err)
		}
	}
}
