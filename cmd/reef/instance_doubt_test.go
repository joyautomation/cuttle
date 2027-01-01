package main

// What reef instance join asks before it makes a second machine, or a copy, run as an instance.

import (
	"bytes"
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
	want := func(name string, signed, later bool) {
		t.Helper()
		if x, err := beforeList(t.Context(), r); err != nil || x.Signed != signed || x.Later != later || !slices.Equal(x.Named, []string{"a", "b"}) {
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

	// 3b: a join on a state that was put back from a copy.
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
