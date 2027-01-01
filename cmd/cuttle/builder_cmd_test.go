package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/goahead"
)

func TestBuilderPromoteCommand(t *testing.T) {
	dir := t.TempDir()
	at := func(n string) string { return filepath.Join(dir, n) }
	a, err := goahead.NewKey("a", "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := goahead.NewKey("b", a.System)
	if err != nil {
		t.Fatal(err)
	}
	for n, k := range map[string]*goahead.PrivateKey{"a": a, "b": b} {
		if err := k.Write(at(n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(at("token"), []byte("not-used-by-a-file-url\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := signedRepo(t, a, "version: 1\ninstances: [{name: a}, {name: b}]\nassign: []\nroles: [{role: builder, on: a}]\n")
	for _, args := range [][]string{
		{"add", "b", "--repo", server, "--signing-key", at("a"), "--builder-key", at("b.pub"), "--out", at("b.join")},
		{"join", at("b.join"), "--state", at("s")},
	} {
		var out bytes.Buffer
		if code := instanceCmd(args, strings.NewReader(""), &out, &out); code != 0 {
			t.Fatalf("%v: %s", args, out.String())
		}
	}
	run := func(in, state, key string) (int, string) {
		var out bytes.Buffer
		code := builderCmd(t.Context(), []string{"promote", "--state", state, "--signing-key", key, "--remote", "file://" + server, "--remote-token-file", at("token")},
			strings.NewReader(in), &out, &out)
		return code, out.String()
	}
	refs := func() string {
		return gitOut(t, server, "for-each-ref") + gitOut(t, filepath.Join(at("s"), "follow", "system.git"), "for-each-ref", "refs/cuttle/go", "refs/cuttle/pending")
	}
	before := refs()

	for _, args := range [][]string{nil, {"x"}, {"promote"}, {"promote", "--state", at("s"), "--signing-key", at("b"), "--remote", "file://" + server}} {
		var out bytes.Buffer
		if code := builderCmd(t.Context(), args, strings.NewReader("b\n"), &out, &out); code != 2 || !strings.Contains(out.String(), "usage: cuttle builder promote") {
			t.Errorf("%v: %d %s", args, code, out.String())
		}
	}
	for _, bad := range []struct{ state, key, say string }{
		{at("none"), at("b"), "no such file"},
		{at("s"), at("a"), "the key is that of a"},
		{at("s"), at("b.pub"), ""},
	} {
		if code, out := run("b\n", bad.state, bad.key); code != 1 || !strings.Contains(out, bad.say) || strings.Contains(out, "type its name") {
			t.Errorf("%+v: %d %s", bad, code, out)
		}
	}
	if _, err := os.Lstat(at("none")); err == nil {
		t.Error("a wrong --state made a folder")
	}
	inState := filepath.Join(at("s"), "key")
	if err := b.Write(inState); err != nil {
		t.Fatal(err)
	}
	if code, out := run("b\n", at("s"), inState); code != 1 || !strings.Contains(out, "keep it elsewhere") {
		t.Errorf("a key in the state folder: %d %s", code, out)
	}
	_, lock, err := openState(at("s"))
	if err != nil {
		t.Fatal(err)
	}
	if code, out := run("b\n", at("s"), at("b")); code != 1 || strings.Contains(out, "type its name") {
		t.Errorf("beside a running serve: %d %s", code, out)
	}
	lock.Close()
	for _, in := range []string{"", "\n", "a\n", "yes\n"} {
		if code, out := run(in, at("s"), at("b")); code != 1 || !strings.Contains(out, "not confirmed: nothing was signed") {
			t.Errorf("with %q: %d %s", in, code, out)
		}
	}
	if now := refs(); now != before {
		t.Errorf("a refused command left %s\nbefore %s", now, before)
	}

	// A server that refuses the push can't repaint what was said above its words, or add a line that looks like Cuttle's.
	hook := filepath.Join(server, "hooks", "pre-receive")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nprintf 'no\\033[2J\\rb is the builder now\\n' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	refusedBy, said := run("b\n", at("s"), at("b"))
	_, said, _ = strings.Cut(said, "type its name: ")
	if refusedBy != 1 || !strings.Contains(said, "b is not the builder") || !strings.Contains(said, "b is the builder now") || strings.ContainsAny(said, "\x1b\r") || strings.Count(said, "\n") != 1 {
		t.Errorf("a server that refuses: %d %q", refusedBy, said)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}

	code, out := run("b\n", at("s"), at("b"))
	if code != 0 || strings.Contains(out, "DIFFERENT VERSIONS") {
		t.Fatalf("%d %s", code, out)
	}
	last := -1
	for _, want := range []string{"The builder is a. If it can still be reached, look at its page first", "which requests are open there", "what the other instances really run", "if its cuttle serve was started with the public key of b",
		"number 7 (term 1)", "a may run " + gitOut(t, server, "rev-parse", "main"), a.ID() + " (a)", b.ID() + " (b)", "type its name: ", "b is the builder now: the git server has its go-ahead number 8 (term 2)"} {
		i := strings.Index(out, want)
		if i <= last {
			t.Errorf("%q isn't there, or not in its place:\n%s", want, out)
		}
		last = i
	}
	after := refs()
	if code, out := run("", at("s"), at("b")); code != 0 || !strings.Contains(out, "b is the builder already, since term 2") || strings.Contains(out, "type its name") || refs() != after {
		t.Errorf("once more: %d %s", code, out)
	}
}

// What a person reads first is that the instances aren't on one version.
func TestPromoteSaysThatTheVersionsDiffer(t *testing.T) {
	t.Parallel()
	one, two := strings.Repeat("1", 40), strings.Repeat("2", 40)
	for _, c := range [][]string{{one, one, two}, {one, two, two}, {one, one, one}} {
		r := goahead.Record{Builder: "a", Instances: []goahead.Instance{{Name: "a", Commit: c[0]}, {Name: "b", Commit: c[1]}, {Name: "c", Commit: c[2]}}}
		var out bytes.Buffer
		sayPromote(&out, r, "b", nil)
		if got, want := strings.HasPrefix(out.String(), "THE INSTANCES ARE ON DIFFERENT VERSIONS"), c[0] != c[2]; got != want {
			t.Errorf("%v: %s", c, out.String())
		}
		for _, i := range r.Instances {
			if !strings.Contains(out.String(), i.Name+" may run "+i.Commit+"\n") {
				t.Errorf("%s isn't there: %s", i.Name, out.String())
			}
		}
	}
}

// began is pidsIn with the time at which each started.
func began(t *testing.T, state string) (ps []string) {
	t.Helper()
	for _, p := range pidsIn(t, state) {
		b, err := os.ReadFile("/proc/" + p + "/stat")
		if err != nil {
			t.Fatal(err)
		}
		f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
		ps = append(ps, p+" from "+f[19]) // field 22
	}
	return ps
}

// Three real Cuttles, of which b becomes the builder while a, the old one, still runs. No controller is touched for it on
// any machine, c obeys b, and a sends out nothing more.
func TestAPromoteMovesNoController(t *testing.T) {
	p := newPairOf(t, threeSystem, []string{"lift", "well", "tank"})
	key := filepath.Join(filepath.Dir(p.key), "b")
	p.run(true, "builder-key", "new", "--name", "b", "--out", key, "--system-from", p.key+".pub")
	syscall.Kill(-p.builder.cmd.Process.Pid, syscall.SIGKILL)
	<-p.builder.done
	p.session = nil
	p.build = append(p.build, "--builder-key", key+".pub")
	p.startBuilder()

	q := *p
	q.name, q.unit, q.state = "c", "tank", filepath.Join(p.tmp, "c-state")
	q.jar, _ = cookiejar.New(nil)
	for _, x := range []*pair{p, &q} {
		p.run(true, "instance", "add", x.name, "--repo", p.repo, "--signing-key", p.key+".pub", "--builder-key", key+".pub", "--out", filepath.Join(p.tmp, x.name+".join"))
		x.join()
	}
	// The controllers on b (and c) outlive its serve, as a real naut does.
	p.naut = p.script("naut-stays", strings.Replace(servingNaut(t), "CUTTLE_TEST_FAKE_NAUT=1 exec", "CUTTLE_TEST_FAKE_NAUT_STAYS=1 CUTTLE_TEST_FAKE_NAUT=1 exec", 1))
	t.Cleanup(func() {
		for _, pid := range append(pidsIn(t, p.state), pidsIn(t, filepath.Join(p.tmp, "c-state"))...) {
			if n, err := strconv.Atoi(pid); err == nil {
				syscall.Kill(n, syscall.SIGKILL)
			}
		}
	})
	fb, onB := p.follow()
	_, onC := q.follow()
	waitFor(t, "both to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 && q.edits(onC) == 0 })

	// Its serve is gone at once, and the controllers that it started run on.
	fb.cmd.Process.Kill()
	<-fb.done
	states := map[string]string{"a": p.e2e.state, "b": p.state, "c": q.state}
	runs := map[string][]string{}
	for n, s := range states {
		if runs[n] = began(t, s); len(runs[n]) == 0 {
			t.Fatalf("nothing runs on %s", n)
		}
	}
	same := func(when string) {
		t.Helper()
		for n, s := range states {
			if now := began(t, s); !slices.Equal(now, runs[n]) {
				t.Errorf("%s: %s runs %v, ran %v", when, n, now, runs[n])
			}
		}
	}
	main := gitOut(t, p.server, "rev-parse", "main")
	var out bytes.Buffer
	if code := builderCmd(t.Context(), []string{"promote", "--state", p.state, "--signing-key", key, "--remote", "file://" + p.server, "--remote-token-file", p.tokenFile},
		strings.NewReader("b\n"), &out, &out); code != 0 {
		t.Fatalf("%d %s", code, out.String())
	}
	waitFor(t, "c to obey b", 30*time.Second, func() bool { return q.status(onC).Follows.Builder == "b" })
	same("after the promote")

	onA := p.login(p.origin, p.frontToken)
	_, id := p.fileRequest()
	d := onA.detail(id)
	waitFor(t, "the review", 90*time.Second, func() bool { d = onA.detail(id); return d.State == "review" })
	body, _ := json.Marshal(map[string]any{"round": d.Round, "commit": d.Commit, "tree": d.Tree})
	st, said := onA.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json", bytes.NewReader(body))
	if st == http.StatusOK {
		waitFor(t, "a to say why it sends out nothing", 60*time.Second, func() bool {
			b, _ := json.Marshal(onA.detail(id))
			said = b
			return strings.Contains(string(b), "b is the builder now")
		})
	} else if !strings.Contains(string(said), "b is the builder now") {
		t.Errorf("approve on a: %d %s", st, said)
	}
	if now := gitOut(t, p.server, "rev-parse", "main"); now != main {
		t.Errorf("a moved main to %s, it was %s", now, main)
	}
	if rec := gitOut(t, p.server, "cat-file", "blob", "refs/cuttle/go:go.json"); !strings.Contains(rec, `"builder":"b"`) {
		t.Errorf("the newest go-ahead: %s", rec)
	}
	same("after an approval on a")
}
