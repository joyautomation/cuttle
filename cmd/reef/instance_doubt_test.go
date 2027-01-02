package main

// What reef instance join asks before it makes a second machine, or a copy, run as an instance.

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
)

const (
	asksTaken = "Another machine, or another folder on this one, may have run as "
	asksCopy  = "This state folder is from a copy: "
)

// asked is a command's answer to in on its stdin.
func (p *pair) asked(ok bool, in string, args ...string) string {
	p.t.Helper()
	c := exec.Command(p.reef, args...)
	c.Stdin = strings.NewReader(in)
	out, err := c.CombinedOutput()
	if ok != (err == nil) {
		p.t.Fatalf("reef %v, told %q: %v\n%s", args, in, err, out)
	}
	return string(out)
}

// letsGo waits until the lock of a state folder that a command here let go is free, before the next command takes it. A program that
// a test beside this one starts has each open file of this process until its exec is through, and the lock lasts as long. The
// unlocking here is for all who have the file, so it leaves nothing behind itself. A reef that runs by itself takes the lock once.
func letsGo(t *testing.T, state string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(state, "serve.lock"), os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return // no command came that far
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	waitFor(t, "the state folder's lock to be free", 10*time.Second, func() bool { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
}

// A repo from before the list of who was handed a file: anybody may have joined, so the join asks, and keeps nothing
// before the right name is typed.
func TestAJoinUnderANameThatMayBeTaken(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	at := func(n string) string { return filepath.Join(dir, n) }
	k, err := goahead.NewKey("a", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Write(at("a")); err != nil {
		t.Fatal(err)
	}
	repo := signedRepo(t, k, "version: 1\ninstances: [{name: a}, {name: b}]\nassign: []\nroles: [{role: builder, on: a}]\n")
	run := func(in string, args ...string) (int, string) {
		defer letsGo(t, at("s"))
		var out bytes.Buffer
		return instanceCmd(args, strings.NewReader(in), &out, &out), out.String()
	}
	if code, out := run("", "add", "b", "--repo", repo, "--signing-key", at("a"), "--out", at("b.join")); code != 0 {
		t.Fatal(out)
	}
	for _, in := range []string{"", "\n", "a\n", "yes\n", "B\n"} {
		if code, out := run(in, "join", at("b.join"), "--state", at("s")); code != 1 || !strings.Contains(out, asksTaken+"b.") || !strings.Contains(out, "nothing was changed") {
			t.Errorf("told %q: %d %s", in, code, out)
		}
		if _, err := os.Lstat(at("s")); err == nil {
			t.Fatalf("told %q: the state folder is there", in)
		}
	}
	if code, out := run("b\n", "join", at("b.join"), "--state", at("s")); code != 0 || !strings.Contains(out, asksTaken) {
		t.Fatalf("the right name: %d %s", code, out)
	}
	if code, out := run("", "join", at("b.join"), "--state", at("s")); code != 0 || strings.Contains(out, asksTaken) {
		t.Errorf("the same folder again: %d %s", code, out)
	}
	// Its state is lost: what it ran isn't known any more, nor whether it moved.
	if err := os.Remove(filepath.Join(at("s"), "follow", "follow.json")); err != nil {
		t.Fatal(err)
	}
	if code, out := run("", "join", at("b.join"), "--state", at("s")); code != 1 || !strings.Contains(out, asksTaken) {
		t.Errorf("the state is lost: %d %s", code, out)
	}
}

// add can't write the list in the repo's folder: it makes no file, and says why.
func TestAddCantWriteTheList(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("NOT TESTED: root writes anywhere")
	}
	dir := t.TempDir()
	k, err := goahead.NewKey("a", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Write(filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	repo := signedRepo(t, k, "version: 1\ninstances: [{name: a}, {name: b}]\nassign: []\nroles: [{role: builder, on: a}]\n")
	if err := os.Chmod(repo, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(repo, 0o700) })
	var out bytes.Buffer
	file := filepath.Join(dir, "b.join")
	if code := instanceCmd([]string{"add", "b", "--repo", repo, "--signing-key", filepath.Join(dir, "a"), "--out", file}, strings.NewReader(""), &out, &out); code == 0 ||
		!strings.Contains(out.String(), "as the user that runs the builder's reef serve") || strings.Contains(out.String(), "first") {
		t.Errorf("%d %s", code, out.String())
	}
	if _, err := os.Lstat(file); err == nil {
		t.Error("a file was made")
	}
}

// What a builder's first start with a list takes from its repo.
func TestTheListOfWhoGotAFile(t *testing.T) {
	t.Parallel()
	k, err := goahead.NewKey("a", "")
	if err != nil {
		t.Fatal(err)
	}
	dir := signedRepo(t, k, "version: 1\ninstances: [{name: a}, {name: b}]\nassign: []\nroles: [{role: builder, on: a}]\n")
	r, err := gitws.Open(t.Context(), dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := func(name string, signed, later bool, named ...string) {
		t.Helper()
		if named == nil {
			named = []string{"a", "b"}
		}
		if x, err := beforeList(t.Context(), r); err != nil || x.Signed != signed || x.Later != later || x.Alone || !slices.Equal(x.Named, named) {
			t.Errorf("%s: %+v %v", name, x, err)
		}
	}
	want("the system's first builder", true, false)
	refs, err := r.GoRefs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	main := gitOut(t, dir, "rev-parse", "main")
	data, sig, err := r.ReadGoAhead(t.Context(), refs["go"])
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		name   string
		record []byte
	}{
		{"another one came before", bytes.Replace(data, []byte(`"term":1`), []byte(`"term":2`), 1)},
		{"it can't be read", []byte("{")},
	} {
		if bytes.Equal(x.record, data) {
			t.Fatalf("no term in %s", data)
		}
		c, err := r.WriteGoAhead(t.Context(), x.record, sig, []string{main})
		if err == nil {
			err = r.SetGoRef(t.Context(), "go", c)
		}
		if err != nil {
			t.Fatal(err)
		}
		want(x.name, true, true)
	}

	// The go-ahead was fetched from the git server, and main here is older: who its versions name counts too.
	if err := r.SetGoRef(t.Context(), "go", refs["go"]); err != nil {
		t.Fatal(err)
	}
	seedRepo(t, dir, map[string]string{"system.yaml": "version: 1\ninstances: [{name: a}, {name: b}, {name: c}]\nassign: []\nroles: [{role: builder, on: a}]\n"})
	newer := gitOut(t, dir, "rev-parse", "main")
	gitOut(t, dir, "update-ref", "refs/heads/main", main)
	for _, x := range []struct {
		name    string
		record  []byte
		parents []string
		named   []string
	}{
		{"a version that main lacks", data, []string{newer}, []string{"a", "b", "c"}},
		{"a name in the go-ahead alone", bytes.Replace(data, []byte(`"name":"b"`), []byte(`"name":"d"`), 1), nil, []string{"a", "b", "d"}},
	} {
		if bytes.Equal(x.record, data) != (x.parents != nil) {
			t.Fatalf("no b in %s", data)
		}
		c, err := r.WriteGoAhead(t.Context(), x.record, sig, x.parents)
		if err == nil {
			err = r.SetGoRef(t.Context(), "replaced-by", c)
		}
		if err != nil {
			t.Fatal(err)
		}
		want(x.name, true, false, x.named...)
		if err := r.DropGoRef(t.Context(), "replaced-by"); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.DropGoRef(t.Context(), "go"); err != nil {
		t.Fatal(err)
	}
	want("no go-ahead yet", false, false)
}

// Real serves. The first file for a name asks nothing. The second one does, while the machine that took the first runs
// on: no second controller of its unit starts before a person has said that it is off.
func TestASecondMachineUnderTheSameName(t *testing.T) {
	t.Parallel()
	p := newPair(t)
	p.add(true, "b", "b.join")
	if said := p.join(); strings.Contains(said, asksTaken) || strings.Contains(said, asksCopy) {
		t.Fatalf("a new box was asked: %s", said)
	}
	f, c := p.follow()
	waitFor(t, "well to run", 60*time.Second, func() bool { u := p.status(c).Units; return len(u) == 1 && u[0].Healthy })
	p.add(true, "b", "second.join")
	second, state := filepath.Join(p.tmp, "second.join"), filepath.Join(p.tmp, "b-second")
	if said := p.asked(false, "", "instance", "join", second, "--state", state); !strings.Contains(said, asksTaken+"b.") {
		t.Errorf("%s", said)
	}
	if _, err := os.Lstat(state); err == nil {
		t.Error("the refused join left a state folder, which a serve could start on")
	}
	if n := runningIn(t, p.state); n != 1 {
		t.Errorf("%d controllers of the first", n)
	}
	p.asked(true, "b\n", "instance", "join", second, "--state", state)

	// A join on a state that was put back from a copy.
	f.stop(t, syscall.SIGTERM, false)
	if out, err := exec.Command("cp", "-a", p.state, p.state+".copy").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if said := p.asked(false, "", "instance", "confirm", "--state", p.state+".copy"); !strings.Contains(said, "is from a copy") {
		t.Skipf("NOT TESTED: this file system shows no copy: %s", said)
	}
	join := []string{"instance", "join", second, "--state", p.state + ".copy"}
	if said := p.asked(false, "", join...); !strings.Contains(said, asksCopy) {
		t.Errorf("a copy: %s", said)
	}
	if said := p.asked(false, "", "instance", "confirm", "--state", p.state+".copy"); !strings.Contains(said, "is from a copy") {
		t.Errorf("the sign of the copy is gone without a word: %s", said)
	}
	if said := p.asked(true, "b\n", join...); !strings.Contains(said, asksCopy) || !strings.Contains(said, "stays as it was") {
		t.Errorf("the right name: %s", said)
	}
	if said := p.asked(true, "", join...); strings.Contains(said, asksCopy) {
		t.Errorf("asked twice: %s", said)
	}
}

// Real serves, and the steps of docs/Git-server.md for a key that was stolen: the builder's repo is lost and made anew
// from the git server, which gives no go-ahead. No list is made before a go-ahead is saved here, also with the new key.
//   - The state folder has the marker of the old repo: no start gets as far as the units, with either key. With the
//     server's go-ahead removed, catch-up with the new key makes a list by which nobody is first.
//   - It has none: with the server's go-ahead taken over, a start with the new key makes the list with every name, and
//     signs and pushes nothing.
//
// Then the first go-ahead of the new key is signed, and a new file for an old name isn't the first one.
func TestTheListOfARepoMadeAnew(t *testing.T) {
	t.Parallel()
	for _, marker := range []bool{true, false} {
		t.Run(map[bool]string{true: "beside a marker", false: "without a marker"}[marker], func(t *testing.T) {
			t.Parallel()
			listOfARepoMadeAnew(t, marker)
		})
	}
}

// catchesUpWith is catch-up with the key that is given, as somebody does whose old one was stolen.
func (p *pair) catchesUpWith(ok bool, key string) string {
	p.t.Helper()
	return p.asked(ok, "a\n", "builder", "catch-up", "--repo", p.repo, "--state", p.e2e.state, "--remote", "file://"+p.server,
		"--remote-token-file", p.tokenFile, "--signing-key", key+".pub")
}

func listOfARepoMadeAnew(t *testing.T, marker bool) {
	p := newPair(t)
	list := filepath.Join(p.repo, "joined.json")
	if _, err := os.Lstat(list); err != nil {
		t.Fatalf("a new system has no list: %v", err)
	}
	p.ends(p.builder)
	p.cloneAnew()
	refuses := "from a copy"
	if !marker {
		if err := os.Remove(filepath.Join(p.e2e.state, "builder-marker.json")); err != nil {
			t.Fatal(err)
		}
		refuses = "this Reef didn't make it"
	}
	noList := func(when string) {
		t.Helper()
		if _, err := os.Lstat(list); err == nil {
			t.Fatalf("%s: a list was made before a go-ahead was saved here", when)
		}
	}
	p.endsWith(refuses)
	noList("the old key")

	// The key was stolen: a new one, and a start with it, as the docs say.
	key := filepath.Join(filepath.Dir(p.key), "a-new")
	p.run(true, "builder-key", "new", "--name", "a", "--out", key)
	i := slices.Index(p.build, "--signing-key")
	p.build = slices.Clone(p.build)
	p.build[i+1] = key
	if marker {
		p.endsWith(refuses)
		noList("the new key")
		if said := p.catchesUpWith(false, key); !strings.Contains(said, "isn't signed with a key that was given") {
			t.Errorf("before the go-ahead is removed: %s", said)
		}
	} else {
		p.startBuilder()
		noList("the new key")
		p.ends(p.builder)
		gitOut(t, p.repo, "fetch", "-q", p.server, "+refs/reef/go:refs/reef/go")
		refs := func(dir string) string {
			return gitOut(t, dir, "for-each-ref", "--format=%(objectname) %(refname)", "refs/reef", "refs/heads")
		}
		here, there := refs(p.repo), refs(p.server)
		p.startBuilder()
		p.ends(p.builder)
		if b, err := os.ReadFile(list); err != nil || !strings.Contains(string(b), `"a"`) || !strings.Contains(string(b), `"b"`) {
			t.Fatalf("%s %v", b, err)
		}
		if refs(p.repo) != here || refs(p.server) != there {
			t.Errorf("the start with the new key signed or pushed:\n%s\nwas\n%s\nserver\n%s\nwas\n%s", refs(p.repo), here, refs(p.server), there)
		}
	}

	// The go-ahead is removed here and on the server, with the lines of the docs.
	for _, r := range strings.Split(gitOut(t, p.repo, "for-each-ref", "--format=%(refname)", "refs/reef/go", "refs/reef/pending", "refs/reef/given-up"), "\n") {
		if r != "" {
			gitOut(t, p.repo, "update-ref", "-d", r)
		}
	}
	gitOut(t, p.repo, "push", "-q", p.server, ":refs/reef/go")
	nobodyFirst := func(when string) {
		t.Helper()
		if b, err := os.ReadFile(list); marker && (err != nil || !strings.Contains(string(b), `"any": true`)) {
			t.Fatalf("%s: %s %v", when, b, err)
		}
	}
	if marker {
		if said := p.catchesUpWith(true, key); !strings.Contains(said, "No go-ahead is saved in this repo, and the git server has none") {
			t.Errorf("%s", said)
		}
		nobodyFirst("after catch-up")
	}
	p.startBuilder()
	waitFor(t, "the first go-ahead of the new key", 30*time.Second, func() bool {
		return gitOut(t, p.server, "for-each-ref", "--format=%(objectname)", "refs/reef/go") != ""
	})
	nobodyFirst("after the first go-ahead")
	said := p.run(true, "instance", "add", "b", "--repo", p.repo, "--signing-key", key+".pub", "--out", filepath.Join(p.tmp, "b.join"))
	if !strings.Contains(said, "may have joined as b") {
		t.Errorf("b got its first file, says add: %s", said)
	}
	if said := p.asked(false, "", "instance", "join", filepath.Join(p.tmp, "b.join"), "--state", p.state); !strings.Contains(said, asksTaken+"b.") {
		t.Errorf("%s", said)
	}
}
