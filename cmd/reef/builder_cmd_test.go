package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/runnertoken"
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
		if code := instanceCmd(args, strings.NewReader("b\n"), &out, &out); code != 0 {
			t.Fatalf("%v: %s", args, out.String())
		}
	}
	naut := at("naut")
	if err := os.WriteFile(naut, []byte(fakeNaut), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(in, state, key string) (int, string) {
		var out bytes.Buffer
		code := builderCmd(t.Context(), []string{"promote", "--state", state, "--signing-key", key, "--remote", "file://" + server, "--remote-token-file", at("token"), "--by", "ann", "--remote-no-ci", "--naut", naut},
			strings.NewReader(in), &out, &out)
		return code, out.String()
	}
	refs := func() string {
		return gitOut(t, server, "for-each-ref") + gitOut(t, filepath.Join(at("s"), "follow", "system.git"), "for-each-ref", "refs/reef/go", "refs/reef/pending")
	}
	before := refs()

	for _, args := range [][]string{nil, {"x"}, {"promote"}, {"promote", "--state", at("s"), "--signing-key", at("b"), "--remote", "file://" + server, "--remote-token-file", at("token"), "--remote-no-ci"}, {"promote", "--state", at("s"), "--signing-key", at("b"), "--remote", "file://" + server, "--remote-token-file", at("token"), "--by", "ann"}} {
		var out bytes.Buffer
		if code := builderCmd(t.Context(), args, strings.NewReader("b\n"), &out, &out); code != 2 || !strings.Contains(out.String(), "usage: reef builder promote") {
			t.Errorf("%v: %d %s", args, code, out.String())
		}
	}
	for _, bad := range []struct{ state, key, say string }{
		{at("none"), at("b"), "no such file"},
		{at("s"), at("a"), "is the key of a, and this instance is b"},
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
	var late bytes.Buffer
	if err := promote(t.Context(), promoteOpts{state: at("s"), wait: 300 * time.Millisecond, builds: follow.Builds{By: "ann", SigningKey: at("b"), Remote: "file://" + server, TokenFile: at("token"), NoCI: true}},
		strings.NewReader("b\n"), &late, &late); err == nil || !strings.Contains(err.Error(), "didn't take it up, and nothing was signed") || late.Len() > 0 {
		t.Errorf("beside a serve that doesn't heed it: %v %s", err, late.String())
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

	// A CI that can't be asked is found before anything is signed, and before a name is asked for.
	var noCI bytes.Buffer
	if code := builderCmd(t.Context(), []string{"promote", "--state", at("s"), "--signing-key", at("b"), "--remote", "file://" + server, "--remote-token-file", at("token"), "--by", "ann", "--naut", naut,
		"--remote-ci-check", "gate", "--remote-ci-repo", "acme/plant", "--remote-ci-api", "http://127.0.0.1:1"}, strings.NewReader("b\n"), &noCI, &noCI); code != 1 || !strings.Contains(noCI.String(), "the CI can't be asked") || strings.Contains(noCI.String(), "type its name") {
		t.Errorf("without its CI: %d %s", code, noCI.String())
	}
	if now := refs(); now != before {
		t.Errorf("without its CI: %s", now)
	}

	// The builder isn't lost after all: it signs while the person reads. What they confirm is no longer what there is.
	own, err := gitws.Open(t.Context(), server, filepath.Join(dir, "scratch"), nil)
	if err != nil {
		t.Fatal(err)
	}
	var meanwhile bytes.Buffer
	signs := readerFunc(func(p []byte) (int, error) {
		had, err := own.GoRefs(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		data, _, err := own.ReadGoAhead(t.Context(), had["go"])
		var r goahead.Record
		if err != nil || json.Unmarshal(data, &r) != nil {
			t.Fatal(err)
		}
		rec, sig, err := a.Sign(goahead.Record{Term: r.Term, Number: r.Number + 1, Prev: goahead.Hash(data), Complete: true, At: time.Now().UTC().Format(time.RFC3339), Instances: r.Instances})
		if err != nil {
			t.Fatal(err)
		}
		oid, err := own.WriteGoAhead(t.Context(), rec, sig, []string{had["go"]})
		if err == nil {
			err = own.SetGoRef(t.Context(), "go", oid)
		}
		if err != nil {
			t.Fatal(err)
		}
		return copy(p, "b\n"), nil
	})
	if code := builderCmd(t.Context(), []string{"promote", "--state", at("s"), "--signing-key", at("b"), "--remote", "file://" + server, "--remote-token-file", at("token"), "--by", "ann", "--remote-no-ci", "--naut", naut},
		signs, &meanwhile, &meanwhile); code != 1 || !strings.Contains(meanwhile.String(), "another go-ahead by now, number 8 of a, and nothing was signed") {
		t.Errorf("a go-ahead while the person reads: %d %s", code, meanwhile.String())
	}

	// A server that refuses the push can't repaint what was said above its words, or add a line that looks like Reef's.
	hook := filepath.Join(server, "hooks", "pre-receive")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nprintf 'no\\033[2J\\rb is the builder now\\n' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	refusedBy, said := run("b\n", at("s"), at("b"))
	_, said, _ = strings.Cut(said, "type its name: ")
	said = regexp.MustCompile(`(?m)^gitws: syncing the disk of .*\n`).ReplaceAllString(said, "") // on some file systems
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
	for _, want := range []string{"The builder is a. If it can still be reached, look at its page first", "which requests are open there", "what the other instances really run", "if its reef serve was started with the public key of b",
		"number 8 (term 1)", "a may run " + gitOut(t, server, "rev-parse", "main"), a.ID() + " (a)", b.ID() + " (b)", "type its name: ", "b is the builder now: the git server has its go-ahead number 9 (term 2)"} {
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

	// Once more by somebody else, with another CI: that counts from now on, and who named it stays.
	dirB := follow.OpenDir(at("s"))
	was, err := dirB.Builds()
	if err != nil {
		t.Fatal(err)
	}
	var mend bytes.Buffer
	if code := builderCmd(t.Context(), []string{"promote", "--state", at("s"), "--signing-key", at("b"), "--remote", "file://" + server, "--remote-token-file", at("token"), "--by", "bob", "--naut", naut,
		"--remote-ci-check", "gate", "--remote-ci-repo", "acme/plant", "--remote-ci-api", "http://127.0.0.1:1"}, strings.NewReader(""), &mend, &mend); code != 0 {
		t.Errorf("mended: %d %s", code, mend.String())
	}
	if is, err := dirB.Builds(); err != nil || is.By != "ann" || !is.At.Equal(was.At) || is.NoCI || !slices.Equal(is.Checks, []string{"gate"}) {
		t.Errorf("saved after it: %+v %v", is, err)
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

// Three real Reefs, of which b becomes the builder while a, the old one, still runs. No controller is touched for it on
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
	p.naut = p.script("naut-stays", strings.Replace(servingNaut(t), "REEF_TEST_FAKE_NAUT=1 exec", "REEF_TEST_FAKE_NAUT_STAYS=1 REEF_TEST_FAKE_NAUT=1 exec", 1))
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
	if code := builderCmd(t.Context(), []string{"promote", "--state", p.state, "--signing-key", key, "--remote", "file://" + p.server, "--remote-token-file", p.tokenFile, "--by", "ann", "--remote-no-ci", "--naut", p.naut},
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
	st, said := onA.do("POST", "/_reef/api/requests/"+id+"/approve", "application/json", bytes.NewReader(body))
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
	if rec := gitOut(t, p.server, "cat-file", "blob", "refs/reef/go:go.json"); !strings.Contains(rec, `"builder":"b"`) {
		t.Errorf("the newest go-ahead: %s", rec)
	}
	same("after an approval on a")
}

// An instance becomes the builder while its serve and its controllers run: they are the same processes before and after
// it, and so at the next start, which is as a service does it, with --follow.
func TestAPromoteInPlace(t *testing.T) {
	p := newPair(t)
	key := filepath.Join(filepath.Dir(p.key), "b")
	p.run(true, "builder-key", "new", "--name", "b", "--out", key, "--system-from", p.key+".pub")
	p.run(true, "instance", "add", "b", "--repo", p.repo, "--signing-key", p.key+".pub", "--builder-key", key+".pub", "--out", filepath.Join(p.tmp, "b.join"))
	p.join()
	f, onB := p.follow()
	waitFor(t, "b to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 })
	runs := began(t, p.state)
	if len(runs) == 0 {
		t.Fatal("nothing runs on b")
	}
	same := func(when string) {
		t.Helper()
		if now := began(t, p.state); !slices.Equal(now, runs) {
			t.Errorf("%s: b runs %v, ran %v", when, now, runs)
		}
	}
	// The old builder is lost.
	syscall.Kill(-p.builder.cmd.Process.Pid, syscall.SIGKILL)
	<-p.builder.done

	command := func(in, token string) (int, string) {
		var out bytes.Buffer
		code := builderCmd(t.Context(), []string{"promote", "--state", p.state, "--signing-key", key, "--remote", "file://" + p.server,
			"--remote-token-file", token, "--by", "ann", "--remote-no-ci"}, strings.NewReader(in), &out, &out)
		return code, out.String()
	}
	refs := gitOut(t, p.server, "for-each-ref")
	if code, out := command("b\n", key); code != 1 || !strings.Contains(out, "token") {
		t.Errorf("with a wrong token file: %d %s", code, out)
	}
	if code, out := command("no\n", p.tokenFile); code != 1 || !strings.Contains(out, "not confirmed: nothing was signed") {
		t.Errorf("without a yes: %d %s", code, out)
	}
	if now := gitOut(t, p.server, "for-each-ref"); now != refs {
		t.Errorf("signed without a yes: %s", now)
	}
	if st := p.status(onB); st.Follows == nil || st.Follows.CantBuild != "" || p.edits(onB) != 0 {
		t.Errorf("it doesn't follow as before: %+v", st)
	}
	same("after two that were refused")

	code, out := command("b\n", p.tokenFile)
	if code != 0 || !strings.Contains(out, "b is the builder now") {
		t.Fatalf("%d %s\n%s", code, out, f.out)
	}
	status := func(c *client) (st api.InstanceStatus) {
		code, b := c.do("GET", "/_reef/api/instance", "", nil)
		if err := json.Unmarshal(b, &st); err != nil || code != http.StatusOK {
			t.Fatalf("instance: %d %s", code, b)
		}
		return st
	}
	runsAll := func(c *client) bool {
		us := status(c).Units
		return len(us) == 1 && us[0].Unit == "well" && us[0].Healthy && us[0].Commit == gitOut(t, p.server, "rev-parse", "main")
	}
	builds := func(c *client) bool {
		st := status(c)
		return st.Follows == nil && st.Promoted != nil && st.Promoted.By == "ann" && st.Promoted.NoCI
	}
	if !builds(onB) { // with the sign-in from before
		t.Errorf("b's page: %+v\n%s", status(onB), f.out)
	}
	same("after the promote")
	if code, out := command("", p.tokenFile); code != 0 || !strings.Contains(out, "b is the builder already") {
		t.Errorf("once more: %d %s", code, out)
	}
	if rec := gitOut(t, p.server, "cat-file", "blob", "refs/reef/go:go.json"); !strings.Contains(rec, `"builder":"b"`) || !strings.Contains(rec, `"term":2`) {
		t.Errorf("the newest go-ahead: %s", rec)
	}
	if got, want := gitOut(t, filepath.Join(p.state, "follow", "system.git"), "rev-parse", "main"), gitOut(t, p.server, "rev-parse", "main"); got != want {
		t.Errorf("b goes on from %s, the server has %s", got, want)
	}
	first := gitOut(t, p.server, "rev-parse", "refs/reef/go")

	// Its key is gone at a start: the unit runs, the page says that nobody builds, and the command puts it right.
	f.cmd.Process.Signal(syscall.SIGTERM)
	<-f.done
	moved := key + "-moved"
	if err := os.Rename(key, moved); err != nil {
		t.Fatal(err)
	}
	f, onB = p.follow()
	waitFor(t, "b to say that it can't build", 60*time.Second, func() bool {
		st := status(onB)
		return st.Follows != nil && strings.Contains(st.Follows.CantBuild, "it can't build") && strings.Contains(st.Follows.CantBuild, key) && runsAll(onB)
	})
	key = moved
	if code, out := command("", p.tokenFile); code != 0 {
		t.Errorf("put right: %d %s\n%s", code, out, f.out)
	}
	if !builds(onB) {
		t.Errorf("after it: %+v", status(onB))
	}

	// As the service starts it again. Nothing new is signed for that.
	f.cmd.Process.Signal(syscall.SIGTERM)
	<-f.done
	f, onB = p.follow()
	waitFor(t, "b to build again", 60*time.Second, func() bool { return builds(onB) })
	if !runsAll(onB) || len(began(t, p.state)) != len(runs) {
		t.Errorf("its units don't run as before: %+v\n%s", status(onB), f.out)
	}
	if now := gitOut(t, p.server, "rev-parse", "refs/reef/go"); now != first {
		t.Errorf("a start signed %s after %s", now, first)
	}
	f, onB = p.fromCopy(f)
	waitFor(t, "b to build from a copy", 90*time.Second, func() bool { return builds(onB) && runsAll(onB) })

	// As an ordinary builder it starts only once a change has gone through it.
	f.cmd.Process.Signal(syscall.SIGTERM)
	<-f.done
	x := p.asBuilder(key)
	select {
	case <-x.done:
	case <-time.After(60 * time.Second):
		t.Fatalf("it started:\n%s", x.out)
	}
	if code := x.cmd.ProcessState.ExitCode(); code != 1 || !strings.Contains(x.out.String(), "Start it with --follow as before until one has") || runningIn(t, p.state) != 0 {
		t.Errorf("%d %s", code, x.out)
	}
	if now := gitOut(t, p.server, "rev-parse", "refs/reef/go"); now != first {
		t.Errorf("it signed %s after %s", now, first)
	}
}

// Three real Reefs. b is held on an older version by a person, and can't become the builder until they let go. Then it
// does, while its serve runs, and c obeys it: each stays on its version, also where c never got the newest one.
func TestAThirdInstanceObeysOnePromotedInPlace(t *testing.T) {
	p := newPairWith(t, threeSystem, []string{"well"}, map[string]string{"units/tank/nautilus.yaml": "name: tank\n",
		"units/tank/programs/main.st": "PROGRAM main\nEND_PROGRAM\n"}) // the change leaves c's unit alone
	key := filepath.Join(filepath.Dir(p.key), "b")
	p.run(true, "builder-key", "new", "--name", "b", "--out", key, "--system-from", p.key+".pub")
	q := *p
	q.name, q.unit, q.state = "c", "tank", filepath.Join(p.tmp, "c-state")
	q.jar, _ = cookiejar.New(nil)
	for _, x := range []*pair{p, &q} {
		p.run(true, "instance", "add", x.name, "--repo", p.repo, "--signing-key", p.key+".pub", "--builder-key", key+".pub", "--out", filepath.Join(p.tmp, x.name+".join"))
		x.join()
	}
	p.staysWell()
	f, onB := p.follow()
	_, onC := q.follow()
	waitFor(t, "both to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 && q.edits(onC) == 0 })
	p.approve(p.login(p.origin, p.frontToken))
	waitFor(t, "b to run the change, and to offer the way back", 90*time.Second, func() bool { return p.edits(onB) == 1 && p.status(onB).Follows.GoBack != nil })
	left := p.status(onB).Follows.GoBack.Leaves
	p.hold(onB, "go-back", left)
	waitFor(t, "b to be back", 60*time.Second, func() bool { return p.edits(onB) == 0 && p.status(onB).Follows.Held != nil })
	syscall.Kill(-p.builder.cmd.Process.Pid, syscall.SIGKILL)
	<-p.builder.done

	command := func() (int, string) {
		var out bytes.Buffer
		code := builderCmd(t.Context(), []string{"promote", "--state", p.state, "--signing-key", key, "--remote", "file://" + p.server,
			"--remote-token-file", p.tokenFile, "--by", "ann", "--remote-no-ci"}, strings.NewReader("b\n"), &out, &out)
		return code, out.String()
	}
	onBoth := func() []string { return append(began(t, p.state), began(t, q.state)...) }
	refs, runs := gitOut(t, p.server, "for-each-ref"), onBoth()
	if code, out := command(); code != 1 || !strings.Contains(out, "holds units here on an older version") || !strings.Contains(out, "Let go first") {
		t.Errorf("while it is held: %d %s", code, out)
	}
	if now := gitOut(t, p.server, "for-each-ref"); now != refs {
		t.Errorf("signed while it is held: %s", now)
	}
	if now := onBoth(); !slices.Equal(now, runs) || p.status(onB).Follows.Held == nil || p.edits(onB) != 0 {
		t.Errorf("after it: %v ran, %v run, %+v", runs, now, p.status(onB).Follows)
	}

	p.hold(onB, "let-go", left)
	waitFor(t, "b to run the change again", 60*time.Second, func() bool { return p.edits(onB) == 1 && p.status(onB).Follows.Held == nil })
	runs = onBoth()
	var said string
	waitFor(t, "the promote", 60*time.Second, func() bool {
		code, out := command()
		if said = out; code != 0 && !strings.Contains(out, errNotYet.Error()) {
			t.Fatalf("%d %s\n%s", code, out, f.out)
		}
		return code == 0
	})
	if !strings.Contains(said, "b is the builder now") {
		t.Errorf("%s", said)
	}
	waitFor(t, "c to obey b", 30*time.Second, func() bool { return q.status(onC).Follows.Builder == "b" })
	time.Sleep(2 * time.Second) // ten looks of c's at the git server
	if now := onBoth(); !slices.Equal(now, runs) || q.edits(onC) != 0 {
		t.Errorf("after the promote: %v ran, %v run", runs, now)
	}
	if n := q.status(onC).Follows; n.Refused+n.Trouble+n.Waiting != "" {
		t.Errorf("c's page: %+v", n)
	}
}

// The front isn't on loopback, so the runners get a listener of their own, and another program has its address.
func TestAPromoteNeedsTheRunnersAddress(t *testing.T) {
	ip := nonLoopback()
	if ip == "" {
		t.Skip("this machine has only loopback")
	}
	p := newPair(t)
	p.on = ip
	key := filepath.Join(filepath.Dir(p.key), "b")
	p.run(true, "builder-key", "new", "--name", "b", "--out", key, "--system-from", p.key+".pub")
	p.run(true, "instance", "add", "b", "--repo", p.repo, "--signing-key", p.key+".pub", "--builder-key", key+".pub", "--out", filepath.Join(p.tmp, "b.join"))
	p.join()
	f, onB := p.follow()
	waitFor(t, "b to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 })
	runs := began(t, p.state)
	syscall.Kill(-p.builder.cmd.Process.Pid, syscall.SIGKILL)
	<-p.builder.done
	runners := "127.0.0.1" + p.bOrigin[strings.LastIndex(p.bOrigin, ":"):]
	other, err := net.Listen("tcp", runners)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	command := func() (int, string) {
		var out bytes.Buffer
		code := builderCmd(t.Context(), []string{"promote", "--state", p.state, "--signing-key", key, "--remote", "file://" + p.server,
			"--remote-token-file", p.tokenFile, "--by", "ann", "--remote-no-ci"}, strings.NewReader("b\n"), &out, &out)
		return code, out.String()
	}
	refs := gitOut(t, p.server, "for-each-ref")
	if code, out := command(); code != 1 || !strings.Contains(out, "the runners' address "+runners) || strings.Contains(out, "--runner-addr") || strings.Contains(out, "type its name") {
		t.Errorf("with the address taken: %d %s", code, out)
	}
	if now := gitOut(t, p.server, "for-each-ref"); now != refs {
		t.Errorf("signed all the same: %s", now)
	}
	if st := p.status(onB); st.Follows.Builder != "a" || p.edits(onB) != 0 {
		t.Errorf("it doesn't follow as before: %+v", st)
	}
	other.Close()
	if code, out := command(); code != 0 {
		t.Fatalf("once it is free: %d %s\n%s", code, out, f.out)
	}
	if now := began(t, p.state); !slices.Equal(now, runs) {
		t.Errorf("b runs %v, ran %v", now, runs)
	}
	resp, err := http.Post("http://"+runners+"/_reef/runner/v1/take", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a runner without a token: %d", resp.StatusCode)
	}
}

// A promoted builder does a builder's work: a request goes through it to the git server under its own go-ahead. Its next
// start, with --follow still, is that of a builder with merged changes, and keeps what its unit runs.
func TestAPromotedBuilderBuilds(t *testing.T) {
	t.Setenv("REEF_TEST_ROLLOUT_TIMES", "window=2s,least=1s,grace=40s,look=200ms")
	p := newPair(t)
	key := filepath.Join(filepath.Dir(p.key), "b")
	p.run(true, "builder-key", "new", "--name", "b", "--out", key, "--system-from", p.key+".pub")
	p.run(true, "instance", "add", "b", "--repo", p.repo, "--signing-key", p.key+".pub", "--builder-key", key+".pub", "--out", filepath.Join(p.tmp, "b.join"))
	p.join()
	p.staysWell()
	f, onB := p.follow()
	waitFor(t, "b to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 })
	syscall.Kill(-p.builder.cmd.Process.Pid, syscall.SIGKILL)
	<-p.builder.done
	var out bytes.Buffer
	if code := builderCmd(t.Context(), []string{"promote", "--state", p.state, "--signing-key", key, "--remote", "file://" + p.server,
		"--remote-token-file", p.tokenFile, "--by", "ann", "--remote-no-ci"}, strings.NewReader("b\n"), &out, &out); code != 0 {
		t.Fatalf("%d %s\n%s", code, out.String(), f.out)
	}
	before := gitOut(t, p.server, "rev-parse", "main")

	token := filepath.Join(p.tmp, "runner.token")
	p.run(true, "runner-token", "add", "--state", p.state, "--name", "r", "--out", token)
	start(t, "runner", nil, p.reef, "runner", "--server", p.bOrigin, "--token-file", token, "--naut", p.naut, "--state", filepath.Join(p.tmp, "r-state"),
		"--fake-agent", p.script("agent-r", strings.ReplaceAll(agentEdits, "units/lift/", "units/well/")))
	p.e2e.origin, p.frontToken = p.bOrigin, p.token // requests are filed on b now
	id, _ := p.approve(onB)
	waitFor(t, "the change on the git server", 90*time.Second, func() bool { return gitOut(t, p.server, "rev-parse", "main") != before })
	main := gitOut(t, p.server, "rev-parse", "main")
	rec := gitOut(t, p.server, "cat-file", "blob", "refs/reef/go:go.json")
	if !strings.Contains(rec, `"builder":"b"`) || !strings.Contains(rec, `"term":2`) || !strings.Contains(rec, main) {
		t.Errorf("the go-ahead of the change: %s", rec)
	}
	runs := func(c *client) bool {
		code, b := c.do("GET", "/_reef/api/instance", "", nil)
		var st api.InstanceStatus
		if code != http.StatusOK || json.Unmarshal(b, &st) != nil {
			return false
		}
		return st.Follows == nil && st.Promoted != nil && len(st.Units) == 1 && st.Units[0].Healthy && st.Units[0].Commit == main
	}
	waitFor(t, "b to run the change", 60*time.Second, func() bool { return runs(onB) && onB.detail(id).State == "applied" })

	f.cmd.Process.Signal(syscall.SIGTERM)
	<-f.done
	f, onB = p.follow()
	waitFor(t, "b to build again", 60*time.Second, func() bool { return runs(onB) })
	if d := onB.detail(id); d.State != "applied" {
		t.Errorf("after a start: %+v", d)
	}
	if now := gitOut(t, p.server, "cat-file", "blob", "refs/reef/go:go.json"); now != rec {
		t.Errorf("a start signed %s after %s", now, rec)
	}

	// And while the git server is away: what is saved says who builds.
	f.cmd.Process.Signal(syscall.SIGTERM)
	<-f.done
	if err := os.Rename(p.server, p.server+".away"); err != nil {
		t.Fatal(err)
	}
	f, onB = p.follow()
	waitFor(t, "b to build without the git server", 60*time.Second, func() bool { return runs(onB) })
	if err := os.Rename(p.server+".away", p.server); err != nil {
		t.Fatal(err)
	}
	f, onB = p.fromCopy(f)
	waitFor(t, "b to build from a copy", 60*time.Second, func() bool { return runs(onB) })

	// Who builds can't be read: the unit runs on, and the page says it, not the log each second.
	f.cmd.Process.Signal(syscall.SIGTERM)
	<-f.done
	own := filepath.Join(p.state, "follow", "system.git")
	good := gitOut(t, own, "rev-parse", "refs/reef/go")
	gitOut(t, own, "update-ref", "refs/reef/go", main)
	f, onB = p.follow()
	const unread = "Whether this instance is the builder can't be read"
	waitFor(t, "b to say that it can't read who builds", 60*time.Second, func() bool {
		st, at := p.unitOf(onB)
		return at == main && st.Follows != nil && strings.Contains(st.Follows.CantBuild, unread)
	})
	time.Sleep(3 * askEach)
	if n := strings.Count(f.out.String(), unread); n != 1 {
		t.Errorf("the log says it %d times", n)
	}
	f.cmd.Process.Signal(syscall.SIGTERM)
	<-f.done
	refused := func(why string) {
		t.Helper()
		x := p.asBuilder(key)
		select {
		case <-x.done:
		case <-time.After(30 * time.Second):
			t.Fatalf("it runs: %s", x.out)
		}
		if out := x.out.String(); !strings.Contains(out, why) || !strings.Contains(out, "No unit was started") || runningIn(t, p.state) != 0 {
			t.Errorf("no %q in %s", why, out)
		}
	}
	gitOut(t, own, "update-ref", "refs/reef/go", main) // b may have mended it: the git server has it
	refused("nobody can say which instance builds")
	gitOut(t, own, "update-ref", "refs/reef/go", good)
	with := filepath.Join(p.state, "follow", "builder.json")
	was, err := os.ReadFile(with)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(with, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("what reef builder promote saved here can't be read")
	if err := os.WriteFile(with, was, 0o600); err != nil {
		t.Fatal(err)
	}

	// And as an ordinary builder, by its own flags.
	x := p.asBuilder(key)
	waitFor(t, "b to start as an ordinary builder", 60*time.Second, func() bool { return strings.Contains(x.out.String(), "reef serve: instance b on ") })
	if out := x.out.String(); !strings.Contains(out, "isn't what was given to reef builder promote: --remote-token-file. What this start was given counts") {
		t.Errorf("its flags: %s", out)
	}
	onB = p.login(p.bOrigin, p.token)
	var st api.InstanceStatus
	waitFor(t, "its unit", 60*time.Second, func() bool {
		code, b := onB.do("GET", "/_reef/api/instance", "", nil)
		st = api.InstanceStatus{}
		return code == http.StatusOK && json.Unmarshal(b, &st) == nil && len(st.Units) == 1 && st.Units[0].Healthy && st.Units[0].Commit == main
	})
	if st.Follows != nil || onB.detail(id).State != "applied" {
		t.Errorf("as an ordinary builder: %+v", st)
	}
	p.e2e.origin, p.session = p.bOrigin, nil
	start(t, "runner", nil, p.reef, "runner", "--server", p.bOrigin, "--token-file", token, "--naut", p.naut, "--state", filepath.Join(p.tmp, "r2-state"),
		"--fake-agent", filepath.Join(p.bin, "agent-r"))
	p.approve(onB)
	waitFor(t, "its next change on the git server", 90*time.Second, func() bool { return gitOut(t, p.server, "rev-parse", "main") != main })
	if now := gitOut(t, p.server, "cat-file", "blob", "refs/reef/go:go.json"); !strings.Contains(now, `"builder":"b"`) || !strings.Contains(now, `"term":2`) {
		t.Errorf("the go-ahead of it: %s", now)
	}
}

// asBuilder starts b without --follow, over what it has as an instance that was promoted, with another token file.
func (p *pair) asBuilder(key string, more ...string) *proc {
	p.t.Helper()
	token := filepath.Join(p.tmp, "second.token")
	if err := os.WriteFile(token, []byte(e2eToken+"\n"), 0o600); err != nil {
		p.t.Fatal(err)
	}
	lo := unitPorts()
	return start(p.t, "b as a builder", []string{"REEF_INSTANCE=b", "REEF_TOKEN=" + p.token, "PATH=" + filepath.Join(p.tmp, "gitbin") + ":" + os.Getenv("PATH")}, p.reef, append([]string{"serve",
		"--repo", filepath.Join(p.state, "follow", "system.git"), "--state", p.state, "--addr", strings.TrimPrefix(p.bOrigin, "http://"), "--naut", p.naut,
		"--port-lo", fmt.Sprint(lo), "--port-hi", fmt.Sprint(lo + 20), "--remote", "file://" + p.server, "--remote-token-file", token,
		"--remote-no-ci", "--signing-key", key, "--builder-key", p.key + ".pub"}, more...)...)
}

// fromCopy puts a copy of b's state in its place, and starts it: nothing may run, or build, before a person says that
// no other copy does.
func (p *pair) fromCopy(f *proc) (*proc, *client) {
	p.t.Helper()
	f.cmd.Process.Signal(syscall.SIGTERM)
	<-f.done
	if out, err := exec.Command("cp", "-a", p.state, p.state+".copy").CombinedOutput(); err != nil {
		p.t.Fatalf("%v %s", err, out)
	}
	if err := errors.Join(os.RemoveAll(p.state), os.Rename(p.state+".copy", p.state)); err != nil {
		p.t.Fatal(err)
	}
	first := gitOut(p.t, p.server, "rev-parse", "refs/reef/go")
	f, c := p.follow()
	if out := p.run(false, "instance", "confirm", "--state", p.state); !strings.Contains(out, "is from a copy") { // nobody types the name
		p.t.Logf("this file system shows no copy: %s", out)
		return f, c
	}
	waitFor(p.t, "the page to say that it waits", 30*time.Second, func() bool { return strings.Contains(p.status(c).Follows.Waiting, "from a copy") })
	time.Sleep(3 * askEach) // it looks more than once whether it is to build
	if n := runningIn(p.t, p.state); n != 0 || p.status(c).Promoted != nil {
		p.t.Errorf("%d controllers run from a copy, and the page says %+v", n, p.status(c))
	}
	if now := gitOut(p.t, p.server, "rev-parse", "refs/reef/go"); now != first {
		p.t.Errorf("a copy signed %s after %s", now, first)
	}
	p.run(true, "instance", "confirm", "--state", p.state, "--yes")
	return f, c
}

// serve is killed at each step of a promote, and started again as its service does it. The controllers run on through the
// kill. Either nothing had arrived on the git server, and a is still the builder until the command is run again, or it
// had, and b builds by itself. Nobody signs twice.
func TestServeKilledAtEachStepOfAPromote(t *testing.T) {
	for _, x := range []struct {
		name, at string
		arrived  bool
	}{
		{"before it is saved", "update-ref --no-deref refs/reef/pending", false},
		{"before the push", "push --porcelain", false},
		{"in the server's hook", "pre-receive", false},
		{"before the server answers", "post-receive", true},
		{"before it is saved as the last one", "update-ref --no-deref refs/reef/go ", true},
		{"before it has a main", "update-ref --no-deref refs/heads/main ", true},
	} {
		t.Run(x.name, func(t *testing.T) {
			t.Parallel()
			p := newPair(t)
			key := filepath.Join(filepath.Dir(p.key), "b")
			p.run(true, "builder-key", "new", "--name", "b", "--out", key, "--system-from", p.key+".pub")
			p.run(true, "instance", "add", "b", "--repo", p.repo, "--signing-key", p.key+".pub", "--builder-key", key+".pub", "--out", filepath.Join(p.tmp, "b.join"))
			p.join()
			at, held := filepath.Join(p.tmp, "at"), filepath.Join(p.tmp, "held")
			wait := fmt.Sprintf(`: > %q; while [ -e %q ]; do sleep 0.1; done`, held, at)
			git, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			os.WriteFile(filepath.Join(p.tmp, "gitbin", "git"), []byte(fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\nif [ -e %q ]; then p=$(cat %q; echo x); p=${p%%x}; case \"$* \" in *--dry-run*) ;; *\"$p\"*) %s;; esac; fi\nexec %q \"$@\"\n", p.gitLog, at, at, wait, git)), 0o755)
			for _, h := range []string{"pre-receive", "post-receive"} {
				os.WriteFile(filepath.Join(p.server, "hooks", h), []byte(fmt.Sprintf(
					"#!/bin/sh\n[ -e %q ] && [ \"$(cat %q)\" = %s ] || exit 0\nwhile read o n r; do [ \"$r\" = refs/reef/go ] && { %s; }; done\nexit 0\n", at, at, h, wait)), 0o755)
			}
			p.naut = p.script("naut-stays", strings.Replace(servingNaut(t), "REEF_TEST_FAKE_NAUT=1 exec", "REEF_TEST_FAKE_NAUT_STAYS=1 REEF_TEST_FAKE_NAUT=1 exec", 1))
			t.Cleanup(func() {
				for _, pid := range pidsIn(t, p.state) {
					if n, err := strconv.Atoi(pid); err == nil {
						syscall.Kill(n, syscall.SIGKILL)
					}
				}
			})
			f, onB := p.follow()
			waitFor(t, "b to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 })
			runs := began(t, p.state)
			syscall.Kill(-p.builder.cmd.Process.Pid, syscall.SIGKILL)
			<-p.builder.done
			first := gitOut(t, p.server, "rev-parse", "refs/reef/go")

			command := func(in io.Reader) (int, string) {
				var out bytes.Buffer
				code := builderCmd(t.Context(), []string{"promote", "--state", p.state, "--signing-key", key, "--remote", "file://" + p.server,
					"--remote-token-file", p.tokenFile, "--by", "ann", "--remote-no-ci"}, in, &out, &out)
				return code, out.String()
			}
			// The hold is set once the command has looked and asks for the name: what it does from there on signs.
			type res struct {
				code int
				out  string
			}
			done := make(chan res, 1)
			go func() {
				code, out := command(readerFunc(func(b []byte) (int, error) {
					os.WriteFile(at, []byte(x.at), 0o600)
					return copy(b, "b\n"), nil
				}))
				done <- res{code, out}
			}()
			waitFor(t, "a stop there", 60*time.Second, func() bool {
				select {
				case r := <-done:
					t.Fatalf("no stop at %q: %d %s\n%s", x.at, r.code, r.out, f.out)
				default:
				}
				_, err := os.Stat(held)
				return err == nil
			})
			// serve alone: a hook that waits belongs to the git server, which goes on.
			f.cmd.Process.Kill()
			<-f.done
			if now := began(t, p.state); !slices.Equal(now, runs) {
				t.Errorf("after the kill b runs %v, ran %v", now, runs)
			}
			arrived := gitOut(t, p.server, "rev-parse", "refs/reef/go") != first
			if arrived != x.arrived {
				t.Errorf("the go-ahead has arrived: %v", arrived)
			}
			// What was held dies with its machine.
			for _, e := range heldBy(t, at) {
				syscall.Kill(e, syscall.SIGKILL)
			}
			os.Remove(at)

			f, onB = p.follow()
			select {
			case r := <-done:
				if r.code != 1 || !strings.Contains(r.out, "Run the same command again") {
					t.Errorf("the command: %d %s", r.code, r.out)
				}
			case <-time.After(30 * time.Second):
				t.Error("the command still waits")
			}
			state := func() (st api.InstanceStatus) {
				if code, b := onB.do("GET", "/_reef/api/instance", "", nil); code != http.StatusOK || json.Unmarshal(b, &st) != nil {
					t.Fatalf("instance: %d %s", code, b)
				}
				return st
			}
			well := func(st api.InstanceStatus) bool { return len(st.Units) == 1 && st.Units[0].Healthy }
			if !x.arrived {
				waitFor(t, "b to follow on", 60*time.Second, func() bool { st := state(); return st.Follows != nil && st.Follows.Builder == "a" && well(st) })
				waitFor(t, "the command to get through", 60*time.Second, func() bool {
					code, out := command(strings.NewReader("b\n"))
					if code != 0 && !strings.Contains(out, errNotYet.Error()) {
						t.Fatalf("once more: %d %s\n%s", code, out, f.out)
					}
					return code == 0
				})
			}
			waitFor(t, "b to build", 90*time.Second, func() bool {
				st := state()
				return st.Follows == nil && st.Promoted != nil && st.Promoted.By == "ann" && well(st)
			})
			rec := gitOut(t, p.server, "cat-file", "blob", "refs/reef/go:go.json")
			if !strings.Contains(rec, `"builder":"b"`) || !strings.Contains(rec, `"term":2`) || !strings.Contains(rec, `"number":2`) {
				t.Errorf("the newest go-ahead: %s", rec)
			}
			if got, want := gitOut(t, filepath.Join(p.state, "follow", "system.git"), "rev-parse", "main"), gitOut(t, p.server, "rev-parse", "main"); got != want {
				t.Errorf("b goes on from %s, the server has %s", got, want)
			}
		})
	}
}

const splitSystem = "version: 1\ninstances: [{name: a}, {name: b}, {name: c}, {name: d}]\n" +
	"assign: [{unit: lift, on: a}, {unit: well, on: b}, {unit: tank, on: c}, {unit: pump, on: d}]\nroles: [{role: builder, on: a}]\n"

// The git server is put back from a copy, and b becomes the builder over the old go-ahead there. c had obeyed a further,
// and d hadn't. The steps of docs/Git-server.md, "Some instances obey the old builder", bring all four together.
func TestTheWayOutOfASplit(t *testing.T) {
	t.Setenv("REEF_TEST_ROLLOUT_TIMES", "window=2s,least=1s,grace=40s,look=200ms")
	own := map[string]string{}
	for _, u := range []string{"well", "pump"} {
		own["units/"+u+"/nautilus.yaml"], own["units/"+u+"/programs/main.st"] = "name: "+u+"\n", "PROGRAM main\nEND_PROGRAM\n"
	}
	p := newPairWith(t, splitSystem, []string{"tank"}, own)
	p.staysWell()
	key := filepath.Join(filepath.Dir(p.key), "b")
	p.run(true, "builder-key", "new", "--name", "b", "--out", key, "--system-from", p.key+".pub")
	of := func(name, unit string) *pair {
		q := *p
		q.name, q.unit, q.state = name, unit, filepath.Join(p.tmp, name+"-state")
		q.jar, _ = cookiejar.New(nil)
		return &q
	}
	c, d := of("c", "tank"), of("d", "pump")
	for _, x := range []*pair{p, c, d} {
		p.run(true, "instance", "add", x.name, "--repo", p.repo, "--signing-key", p.key+".pub", "--builder-key", key+".pub", "--out", filepath.Join(p.tmp, x.name+".join"))
		x.join()
	}
	stop := func(x *proc) { x.cmd.Process.Signal(syscall.SIGTERM); <-x.done }
	fb, onB := p.follow()
	fc, onC := c.follow()
	fd, onD := d.follow()
	waitFor(t, "all to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 && c.edits(onC) == 0 && d.edits(onD) == 0 })

	// A change that c gets, and b and d don't hear of.
	stop(fb)
	stop(fd)
	if out, err := exec.Command("cp", "-a", p.server, p.server+".copy").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	p.approve(p.login(p.origin, p.frontToken))
	waitFor(t, "c to run the change", 90*time.Second, func() bool { return c.edits(onC) == 1 && c.status(onC).Follows.Number == 2 })
	stop(p.builder)
	if err := errors.Join(os.RemoveAll(p.server), os.Rename(p.server+".copy", p.server)); err != nil {
		t.Fatal(err)
	}
	fb, onB = p.follow()
	_, onD = d.follow()
	waitFor(t, "b and d to run again", 60*time.Second, func() bool { return p.edits(onB) == 0 && d.edits(onD) == 0 })
	var out bytes.Buffer
	if code := builderCmd(t.Context(), []string{"promote", "--state", p.state, "--signing-key", key, "--remote", "file://" + p.server,
		"--remote-token-file", p.tokenFile, "--by", "ann", "--remote-no-ci"}, strings.NewReader("b\n"), &out, &out); code != 0 {
		t.Fatalf("%d %s\n%s", code, out.String(), fb.out)
	}
	waitFor(t, "d to obey b", 60*time.Second, func() bool { return d.status(onD).Follows.Builder == "b" })
	waitFor(t, "c to refuse b", 60*time.Second, func() bool { n := c.status(onC).Follows; return n.Builder == "a" && n.Refused != "" })
	p.build = append(p.build, "--builder-key", key+".pub")
	p.startBuilder()
	takenOver := func(want string) func() bool {
		return func() bool {
			_, b := p.login(p.origin, p.frontToken).do("GET", "/_reef/api/instance", "", nil)
			var st api.InstanceStatus
			return json.Unmarshal(b, &st) == nil && strings.Contains(st.TakenOver, want)
		}
	}
	waitFor(t, "a to say that b took over an old go-ahead", 60*time.Second, takenOver("b was made the builder (term 2) over an old go-ahead"))

	// b signs past a's number with the change filed anew: a steps down at its next start, and c obeys it no more than before.
	token := filepath.Join(p.tmp, "runner.token")
	p.run(true, "runner-token", "add", "--state", p.state, "--name", "r", "--out", token)
	twice := "#!/bin/sh\ncat >/dev/null\nprintf '(* edited *)\\n(* edited *)\\n' >> units/tank/programs/main.st\necho '@cost 0.01'\n"
	start(t, "runner", nil, p.reef, "runner", "--server", p.bOrigin, "--token-file", token, "--naut", p.naut, "--state", filepath.Join(p.tmp, "r-state"),
		"--fake-agent", p.script("agent-r", twice))
	aOrigin, aToken := p.e2e.origin, p.frontToken
	p.e2e.origin, p.frontToken = p.bOrigin, p.token // the change is filed on b
	p.approve(onB)
	p.e2e.origin, p.frontToken = aOrigin, aToken
	waitFor(t, "d to hear of it", 90*time.Second, func() bool { return d.status(onD).Follows.Number == 3 })
	stop(p.builder) // it looks at the git server at a start, or when it has something to push
	p.startBuilder()
	waitFor(t, "a to step down", 60*time.Second, takenOver("b is the builder now (term 2)"))
	if n := c.status(onC).Follows; n.Builder != "a" || n.Refused == "" || c.edits(onC) != 1 {
		t.Errorf("c doesn't refuse b any more: %+v", n)
	}

	// c joins again with a file from b.
	files := func(name, pub string) string {
		at := filepath.Join(p.tmp, name+"-again.join")
		if said := p.run(true, "instance", "add", name, "--repo", filepath.Join(p.state, "follow", "system.git"), "--signing-key", key+".pub", "--builder-key", pub, "--out", at); !strings.Contains(said, "Another machine may have joined as "+name+" before") {
			t.Errorf("a promoted builder can't know whom the old one gave files: %s", said)
		}
		return at
	}
	again := files("c", p.key+".pub")
	stop(fc)
	if said := p.run(true, "instance", "join", again, "--state", c.state); !strings.Contains(said, "no go-ahead older than number 3") {
		t.Errorf("c's join: %s", said)
	}
	_, onC = c.follow()
	waitFor(t, "c to obey b", 60*time.Second, func() bool {
		n := c.status(onC).Follows
		return n.Builder == "b" && n.Refused == "" && c.edits(onC) == 2
	})

	// And a follows too.
	stop(p.builder)
	a := of("a", "lift")
	a.state = p.e2e.state
	a.token = regexp.MustCompile(`REEF_TOKEN=(\S+)`).FindStringSubmatch(p.run(true, "instance", "join", files("a", p.key+".pub"), "--state", a.state, "--was-builder", p.repo))[1]
	_, onA := a.follow()
	waitFor(t, "a to obey b", 60*time.Second, func() bool { return a.status(onA).Follows.Builder == "b" && a.edits(onA) == 0 })
}

// The old builder comes back while system.yaml still names it. It sends out nothing and says who builds, and joins over
// its own folder, where the values that its controllers saved are. Then it follows, and reports to the new builder.
func TestTheOldBuilderComesBack(t *testing.T) {
	p := newPairWith(t, followedSystem, []string{"well"}, map[string]string{"units/lift/nautilus.yaml": "name: lift\nretain:\n  file: retain.json\n"})
	key := filepath.Join(filepath.Dir(p.key), "b")
	p.run(true, "builder-key", "new", "--name", "b", "--out", key, "--system-from", p.key+".pub")
	p.run(true, "instance", "add", "b", "--repo", p.repo, "--signing-key", p.key+".pub", "--builder-key", key+".pub", "--out", filepath.Join(p.tmp, "b.join"))
	p.join()
	f, onB := p.follow()
	waitFor(t, "b to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 })
	token := func(ok bool, out string) string {
		return p.run(ok, "instance-token", "add", "--state", p.state, "--name", "a", "--out", filepath.Join(p.tmp, out))
	}
	if said := token(false, "early.token"); !strings.Contains(said, "run this on the builder") {
		t.Errorf("a token on one that follows: %s", said)
	}
	back := func(ok bool) string {
		return p.run(ok, "instance", "join", filepath.Join(p.tmp, "a.join"), "--state", p.e2e.state, "--was-builder", p.repo)
	}
	stop := func(x *proc) { x.cmd.Process.Signal(syscall.SIGTERM); <-x.done }
	stop(p.builder)
	var out bytes.Buffer
	if code := builderCmd(t.Context(), []string{"promote", "--state", p.state, "--signing-key", key, "--remote", "file://" + p.server,
		"--remote-token-file", p.tokenFile, "--by", "ann", "--remote-no-ci"}, strings.NewReader("b\n"), &out, &out); code != 0 {
		t.Fatalf("%d %s\n%s", code, out.String(), f.out)
	}
	token(true, "a.token")
	repoB := filepath.Join(p.state, "follow", "system.git")
	p.run(true, "instance", "add", "a", "--repo", repoB, "--signing-key", key+".pub", "--builder-key", p.key+".pub", "--out", filepath.Join(p.tmp, "a.join"))
	// Nobody on b knows to whom a gave files: a name that is new to b isn't the first one either.
	var list []byte
	waitFor(t, "b's list", 30*time.Second, func() bool {
		list, _ = os.ReadFile(filepath.Join(repoB, "joined.json"))
		return list != nil
	})
	if !strings.Contains(string(list), `"any": true`) {
		t.Errorf("b's list: %s", list)
	}
	if first, err := follow.OpenGiven(repoB).Give("new"); err != nil || first {
		t.Errorf("a new name on b: first %v, %v", first, err)
	}
	if said := back(false); !strings.Contains(said, "a is still the builder, by what is saved") {
		t.Errorf("a join before it knows: %s", said)
	}

	p.build = append(p.build, "--builder-key", key+".pub")
	p.startBuilder()
	waitFor(t, "a to see that it was replaced", 30*time.Second, func() bool { return strings.Contains(p.builder.out.String(), "b is the builder now (term 2)") })
	code, page := p.login(p.origin, p.frontToken).do("GET", "/_reef/api/instance", "", nil)
	if code != http.StatusOK || !strings.Contains(string(page), `"taken_over":"b is the builder now (term 2)`) {
		t.Errorf("a's page: %d %s", code, page)
	}
	// What lift saves last, in the folder that it runs in.
	lift := func() string {
		pids := pidsIn(t, p.e2e.state)
		if len(pids) != 1 {
			t.Fatalf("on a run %v", pids)
		}
		dir, err := os.Readlink("/proc/" + pids[0] + "/cwd")
		if err != nil {
			t.Fatal(err)
		}
		return filepath.Join(dir, "retain.json")
	}
	const values = `{"main.Level": 42}`
	if err := os.WriteFile(lift(), []byte(values), 0o600); err != nil {
		t.Fatal(err)
	}
	stop(p.builder)
	before := gitOut(t, p.server, "rev-parse", "refs/reef/go")
	if said := p.run(false, "instance", "join", filepath.Join(p.tmp, "a.join"), "--state", p.e2e.state); !strings.Contains(said, "--was-builder") {
		t.Errorf("a join over it: %s", said)
	}

	// Another repo than that of this folder's builder, which also says that b builds.
	if said := p.run(false, "instance", "join", filepath.Join(p.tmp, "a.join"), "--state", p.e2e.state, "--was-builder", p.otherRepo()); !strings.Contains(said, "isn't the system repo of the builder that a was") {
		t.Errorf("a join with another repo: %s", said)
	}
	// The repo of the builder that took over, or any copy of it: its own last go-ahead isn't one that a signed.
	if said := p.run(false, "instance", "join", filepath.Join(p.tmp, "a.join"), "--state", p.e2e.state, "--was-builder", repoB); !strings.Contains(said, "isn't the system repo of the builder that a was") {
		t.Errorf("a join with the new builder's repo: %s", said)
	}
	p.run(true, "runner-token", "add", "--state", p.e2e.state, "--name", "r", "--out", filepath.Join(p.tmp, "old.token"))

	joined := back(true)
	if old, _ := filepath.Glob(filepath.Join(p.e2e.state, "runners.json.replaced-*")); len(old) != 1 || !strings.Contains(joined, filepath.Base(old[0])) || !strings.Contains(joined, "make new ones") {
		t.Errorf("its old tokens: %v %s", old, joined)
	}
	if ts, err := runnertoken.List(p.e2e.state); err != nil || len(ts) != 0 {
		t.Errorf("they still count: %v %v", ts, err)
	}
	q := *p
	q.name, q.unit, q.state = "a", "lift", p.e2e.state
	q.token = regexp.MustCompile(`REEF_TOKEN=(\S+)`).FindStringSubmatch(joined)[1]
	q.tell = []string{"--report", p.bOrigin, "--report-token-file", filepath.Join(p.tmp, "a.token")}
	q.jar, _ = cookiejar.New(nil)
	fa, onA := q.follow()
	waitFor(t, "a to follow b", 60*time.Second, func() bool { st := q.status(onA); return st.Follows.Builder == "b" && q.edits(onA) == 0 })
	if b, err := os.ReadFile(lift()); err != nil || string(b) != values {
		t.Errorf("lift's saved values: %q %v", b, err)
	}
	waitFor(t, "b to hear a", 60*time.Second, func() bool {
		var st api.InstanceStatus
		_, b := onB.do("GET", "/_reef/api/instance", "", nil)
		return json.Unmarshal(b, &st) == nil && len(st.Instances) == 1 && st.Instances[0].Name == "a" && st.Instances[0].Heard == "now"
	})
	if now := gitOut(t, p.server, "rev-parse", "refs/reef/go"); now != before {
		t.Error("something was signed")
	}

	// As its service file said before: its units would go back to its old main. Damaged files open no way around that.
	stop(fa)
	plain := func(want string) {
		t.Helper()
		x := start(t, "a without --follow", []string{"REEF_INSTANCE=a", "REEF_TOKEN=" + p.frontToken}, p.reef, append([]string{"serve", "--repo", p.repo,
			"--state", p.e2e.state, "--addr", fmt.Sprintf("127.0.0.1:%d", freePort(t)), "--naut", p.naut}, p.build[2:]...)...)
		select {
		case <-x.done:
		case <-time.After(30 * time.Second):
			t.Fatalf("it runs: %s", x.out)
		}
		said := x.out.String()
		if !strings.Contains(said, want) || !strings.Contains(said, "tart it with --follow") || !strings.Contains(said, "No unit was started") {
			t.Errorf("no %q in %s", want, said)
		}
		if n := pidsIn(t, p.e2e.state); len(n) != 0 {
			t.Errorf("controllers run: %v", n)
		}
	}
	plain("this instance follows b")
	saved := filepath.Join(p.e2e.state, "follow", "follow.json")
	if err := os.WriteFile(saved, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	plain("with --follow none starts either until it has joined again")
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }

// heldBy is the shells that wait for the file at to go, and what they belong to on the git server's side.
func heldBy(t *testing.T, at string) (pids []int) {
	t.Helper()
	dir := filepath.Dir(at)
	all, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, f := range all {
		b, _ := os.ReadFile(f)
		cmd := strings.ReplaceAll(string(b), "\x00", " ")
		if !strings.Contains(cmd, dir) || !(strings.Contains(cmd, "gitbin/git") || strings.Contains(cmd, "receive-pack") || strings.Contains(cmd, "hooks/")) {
			continue
		}
		if n, err := strconv.Atoi(filepath.Base(filepath.Dir(f))); err == nil && n != os.Getpid() {
			pids = append(pids, n)
		}
	}
	return pids
}
