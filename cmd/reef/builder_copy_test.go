package main

import (
	"bytes"
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
)

// A builder whose repo or state folder was put back from a copy.

// copyOf keeps a copy of a's repo and state folder, and putBack puts them in the place of what is there.
func (p *pair) copyOf() (putBack func()) {
	p.t.Helper()
	dirs := []string{p.repo, p.e2e.state}
	for _, d := range dirs {
		if out, err := exec.Command("cp", "-a", d, d+".copy").CombinedOutput(); err != nil {
			p.t.Fatalf("%v %s", err, out)
		}
	}
	return func() {
		p.t.Helper()
		for _, d := range dirs {
			if err := os.RemoveAll(d); err != nil {
				p.t.Fatal(err)
			}
			if out, err := exec.Command("cp", "-a", d+".copy", d).CombinedOutput(); err != nil {
				p.t.Fatalf("%v %s", err, out)
			}
		}
	}
}

// endsWith is a start of the builder that must end by itself, with no controller started and these words.
func (p *pair) endsWith(words ...string) {
	p.t.Helper()
	x := start(p.t, "a from a copy", []string{"REEF_DEV_UNSAFE=1", "REEF_INSTANCE=a", "REEF_TOKEN=" + p.frontToken}, p.reef,
		append([]string{"serve", "--repo", p.repo, "--state", p.e2e.state, "--addr", strings.TrimPrefix(p.origin, "http://"), "--naut", p.naut}, p.build...)...)
	p.refuses(x)
	said := x.out.String()
	for _, w := range append(words, "No unit was started", "were left as they are", "reef builder catch-up") {
		if !strings.Contains(said, w) {
			p.t.Errorf("no %q in %s", w, said)
		}
	}
	if n := runningIn(p.t, p.e2e.state); n != 0 {
		p.t.Errorf("%d controllers run", n)
	}
}

// blindList is the list of who got a join file as a copy has it on a file system that shows none.
func (p *pair) blindList() {
	p.t.Helper()
	list := `{"kind": "reef builder, instances that got a join file", "v": 1, "instances": ["a"], "marker": {"name": ""}}`
	if err := os.WriteFile(filepath.Join(p.repo, "joined.json"), []byte(list), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func blindHere(repo string) bool { return follow.OpenRepoMark(repo, "").Blind() }

func TestABuilderPutBackFromACopy(t *testing.T) {
	p := newPair(t)
	p.ends(p.builder)
	putBack, first := p.copyOf(), gitOut(t, p.server, "rev-parse", "main")
	p.startBuilder()
	c := p.login(p.origin, p.frontToken)
	id, _ := p.approve(c)
	// It waits for b after that, which never joined.
	waitFor(t, "the change to be on the git server", 60*time.Second, func() bool { return gitOut(t, p.server, "rev-parse", "main") != first })
	p.ends(p.builder)
	main, goAhead := gitOut(t, p.server, "rev-parse", "main"), gitOut(t, p.server, "rev-parse", "refs/reef/go")
	p.add(true, "b", "b.join") // after the copy: its list doesn't know of it
	putBack()
	old := gitOut(t, p.repo, "rev-parse", "main")
	mayBeTaken := func(when string) {
		t.Helper()
		if said := p.add(true, "b", "b"+when+".join"); !strings.Contains(said, "may have joined as b before") {
			t.Errorf("%s: b counts as new: %s", when, said)
		}
	}
	if !blindHere(p.repo) {
		mayBeTaken("-copy")
	}
	if old == main {
		t.Fatal("the copy isn't older")
	}
	p.endsWith()

	runCatchUp := func(word string, more ...string) (string, error) {
		cmd := exec.Command(p.reef, append([]string{"builder", "catch-up", "--repo", p.repo, "--state", p.e2e.state, "--remote", "file://" + p.server,
			"--remote-token-file", p.tokenFile, "--signing-key", p.key + ".pub"}, more...)...)
		cmd.Stdin = strings.NewReader(word + "\n")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := runCatchUp("b")
	if err == nil || !strings.Contains(out, "not confirmed") || !strings.Contains(out, id) || !strings.Contains(out, main) {
		t.Errorf("%v %s", err, out)
	}
	if now := gitOut(t, p.repo, "rev-parse", "main"); now != old {
		t.Errorf("main moved to %s", now)
	}
	p.endsWith()
	p.blindList()
	// Killed at each step, it leaves a repo that no unit starts on, and the same command goes on.
	for _, at := range []string{"list", "kept", "go-ahead", "main"} {
		ended := make(chan bool)
		go func() {
			defer close(ended)
			var out bytes.Buffer
			err := catchUp(t.Context(), catchUpOpts{repo: p.repo, state: p.e2e.state, remote: "file://" + p.server, tokenFile: p.tokenFile, key: p.key + ".pub",
				step: func(s string) {
					if s == at {
						runtime.Goexit()
					}
				}}, strings.NewReader("a\n"), &out)
			t.Errorf("it went past %s: %v %s", at, err, out.String())
		}()
		<-ended
		mayBeTaken("-" + at)
		if at == "main" && blindHere(p.repo) {
			break // all is there, and only the marker asks for the word
		}
		p.endsWith()
	}
	if out, err = runCatchUp("a"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if now := gitOut(t, p.repo, "rev-parse", "main"); now != main {
		t.Errorf("main is %s and not %s", now, main)
	}
	if gitOut(t, p.server, "rev-parse", "main") != main || gitOut(t, p.server, "rev-parse", "refs/reef/go") != goAhead {
		t.Error("the git server was changed")
	}
	p.startBuilder()
	waitFor(t, "a's unit to run", 60*time.Second, func() bool { return runningIn(t, p.e2e.state) == 1 })
	if out, err := runCatchUp("a"); err == nil || !strings.Contains(out, "stop reef serve first") {
		t.Errorf("beside a serve: %v %s", err, out)
	}
	mayBeTaken("-after")
	// The store forgot the request, and main didn't: the next one gets an id of its own, and its change lands.
	next, _ := p.approve(p.login(p.origin, p.frontToken))
	if next == id {
		t.Errorf("%s was given twice", id)
	}
	waitFor(t, "the next change to be on the git server", 90*time.Second, func() bool { return gitOut(t, p.server, "rev-parse", "main") != main })
	if log := gitOut(t, p.server, "log", "--format=%(trailers:key=Reef-Request,valueonly)", main+"..main"); !strings.Contains(log, next) {
		t.Errorf("no %s in %s", next, log)
	}
	p.ends(p.builder)
}

// The git server doesn't answer: only the marker tells.
func TestABuilderFromACopyAndASilentServer(t *testing.T) {
	p := newPair(t)
	p.ends(p.builder)
	away := p.server + ".away"
	if err := os.Rename(p.server, away); err != nil {
		t.Fatal(err)
	}
	p.startBuilder() // no sign of a copy: it starts
	waitFor(t, "a's unit to run", 60*time.Second, func() bool { return runningIn(t, p.e2e.state) == 1 })
	p.ends(p.builder)
	if blindHere(p.repo) {
		t.Skip("this file system shows no copy")
	}
	putBack := p.copyOf()
	putBack()
	saved, _ := filepath.Glob(filepath.Join(p.e2e.state, "builder-marker.json"))
	if len(saved) != 1 {
		t.Fatal("a start kept no marker")
	}
	p.endsWith("from a copy")
	if err := os.Rename(away, p.server); err != nil {
		t.Fatal(err)
	}
	p.endsWith("from a copy") // the server alone isn't a person's word
	cmd := exec.Command(p.reef, "builder", "catch-up", "--repo", p.repo, "--state", p.e2e.state, "--remote", "file://"+p.server,
		"--remote-token-file", p.tokenFile, "--signing-key", p.key+".pub")
	cmd.Stdin = strings.NewReader("a\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	p.startBuilder()
	waitFor(t, "a's unit to run again", 60*time.Second, func() bool { return runningIn(t, p.e2e.state) == 1 })
	p.ends(p.builder)
}

// Another instance took over while the copy lay there. Only the marker tells, and the units start once a person has answered.
func TestAReplacedBuilderFromACopy(t *testing.T) {
	p := newPair(t)
	if blindHere(p.repo) {
		t.Skip("this file system shows no copy")
	}
	key := p.carries()
	f, onB := p.follow()
	waitFor(t, "b to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 })
	p.ends(p.builder)
	putBack := p.copyOf()
	if code, out := p.promoteB(key); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	defer p.ends(f)
	putBack()
	p.build = append(p.build, "--builder-key", key+".pub")
	p.endsWith("from a copy")
	var out bytes.Buffer
	if code := builderCmd(t.Context(), []string{"catch-up", "--repo", p.repo, "--state", p.e2e.state, "--remote", "file://" + p.server, "--remote-token-file", p.tokenFile,
		"--signing-key", p.key + ".pub", "--builder-key", key + ".pub"}, strings.NewReader("a\n"), &out, &out); code != 0 || !strings.Contains(out.String(), "b was made the builder since (term 2") {
		t.Fatalf("%d %s", code, out.String())
	}
	p.startBuilder()
	waitFor(t, "a's unit to run, and the page to know of b", 60*time.Second, func() bool {
		return runningIn(t, p.e2e.state) == 1 && strings.Contains(p.builder.out.String(), "b is the builder now")
	})
}

// One instance alone: nobody else can have its units, so they start, with a warning as before.
func TestAnOnlyInstanceFromACopyStarts(t *testing.T) {
	p := newPairWith(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\nroles: [{role: builder, on: a}]\n", []string{"lift"}, nil)
	waitFor(t, "a go-ahead", 30*time.Second, func() bool {
		return exec.Command("git", "--git-dir", p.repo, "rev-parse", "-q", "--verify", "refs/reef/go").Run() == nil
	})
	p.ends(p.builder)
	putBack, first := p.copyOf(), gitOut(t, p.server, "rev-parse", "main")
	p.startBuilder()
	p.approve(p.login(p.origin, p.frontToken))
	waitFor(t, "the change to be on the git server", 60*time.Second, func() bool { return gitOut(t, p.server, "rev-parse", "main") != first })
	p.ends(p.builder)
	putBack()
	p.startBuilder()
	waitFor(t, "a's unit to run", 60*time.Second, func() bool { return runningIn(t, p.e2e.state) == 1 })
	if said := p.builder.out.String(); !strings.Contains(said, "this Reef didn't make it") {
		t.Errorf("no warning: %s", said)
	}
}

// Without a server to ask, and where main here went its own way.
func TestCatchUpCommand(t *testing.T) {
	p := newPair(t)
	waitFor(t, "a go-ahead", 30*time.Second, func() bool {
		return exec.Command("git", "--git-dir", p.repo, "rev-parse", "-q", "--verify", "refs/reef/go").Run() == nil
	})
	p.ends(p.builder)
	says := func(code int, want, word string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		if got := builderCmd(t.Context(), append([]string{"catch-up", "--repo", p.repo, "--state", p.e2e.state}, args...), strings.NewReader(word), &out, &out); got != code || !strings.Contains(out.String(), want) {
			t.Errorf("%v: %d, no %q in %s", args, got, want, out.String())
		}
	}
	server := []string{"--remote", "file://" + p.server, "--remote-token-file", p.tokenFile, "--signing-key"}
	says(2, "usage: reef builder catch-up", "")
	says(2, "usage: reef builder catch-up", "", append(server, p.key+".pub", "--name", "a")...)
	says(1, "private", "", append(server, p.key)...) // it never needs what can sign
	says(1, "has signed go-aheads", "a\n", "--name", "a")
	says(1, "not confirmed", "", append(server, p.key+".pub")...)
	says(0, "has all that the git server's has", "a\n", append(server, p.key+".pub")...)

	// The server's main and go-ahead are newer, and main here has a change of its own.
	tree, old := gitOut(t, p.repo, "rev-parse", "main^{tree}"), gitOut(t, p.repo, "rev-parse", "main")
	commit := func(text string) string {
		return gitOut(t, p.repo, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit-tree", "-p", old, "-m", text, tree)
	}
	theirs, ours := commit("theirs"), commit("ours")
	p.signsAt(theirs, 6, strings.Repeat("0", 64))
	says(1, "aren't those that were signed", "a\n", append(server, p.key+".pub")...)
	goAhead := p.signsAt(theirs, 7, "")
	gitOut(t, p.repo, "update-ref", "refs/heads/main", ours)
	says(1, "so it can't be taken over", "a\n", append(server, p.key+".pub")...)
	if gitOut(t, p.repo, "rev-parse", "main") != ours || gitOut(t, p.repo, "rev-parse", "refs/reef/go") == goAhead {
		t.Error("something was taken over")
	}
	// The lines of the docs for either side: the change here stays and goes to the server, or the server's main is taken here.
	gitOut(t, p.repo, "push", "-q", "--force-with-lease=refs/heads/main:"+theirs, p.server, "refs/heads/main:refs/heads/main")
	before := gitOut(t, p.repo, "rev-parse", "refs/reef/go")
	says(0, "number 7", "a\n", append(server, p.key+".pub")...)
	if gitOut(t, p.repo, "rev-parse", "main") != ours || gitOut(t, p.server, "rev-parse", "main") != ours {
		t.Error("the change here didn't stay")
	}
	gitOut(t, p.repo, "update-ref", "refs/reef/go", before)
	gitOut(t, p.server, "update-ref", "refs/heads/main", theirs)
	gitOut(t, p.repo, "fetch", "-q", p.server, "+refs/heads/main:refs/heads/main")
	says(0, "number 7", "a\n", append(server, p.key+".pub")...)
	if gitOut(t, p.repo, "rev-parse", "main") != theirs {
		t.Error("the server's main wasn't taken")
	}
	gitOut(t, p.repo, "update-ref", "refs/reef/go", before)

	gitOut(t, p.repo, "update-ref", "refs/heads/main", old)
	says(0, "number 7", "a\n", append(server, p.key+".pub")...)
	if gitOut(t, p.repo, "rev-parse", "main") != theirs || gitOut(t, p.repo, "rev-parse", "refs/reef/go") != goAhead {
		t.Error("it wasn't taken over")
	}

	for _, r := range []string{"refs/reef/go", "refs/reef/pending"} {
		gitOut(t, p.repo, "update-ref", "-d", r)
	}
	says(1, "has had a signing key here", "a\n", "--name", "a")
}

// signsAt has a's key sign version for both instances, as the go-ahead number, and puts both on the git server. files is
// the sum that it names, "" for the right one.
func (p *pair) signsAt(version string, number uint64, files string) string {
	p.t.Helper()
	return p.signsFor(version, version, number, files)
}

// signsFor is signsAt with b on a version of its own, and with moves.
func (p *pair) signsFor(version, bs string, number uint64, files string, moves ...goahead.Move) string {
	t := p.t
	t.Helper()
	key, err := goahead.ReadPrivate(p.key)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := gitws.OpenToRead(t.Context(), p.repo, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatal(err)
	}
	sum, err := repo.FilesSum(t.Context(), version)
	if err != nil {
		t.Fatal(err)
	}
	files = cmp.Or(files, sum)
	sumB, err := repo.FilesSum(t.Context(), bs)
	if err != nil {
		t.Fatal(err)
	}
	if bs == version {
		sumB = files
	}
	prev := ""
	if p.goesOn {
		before, _, err := repo.ReadGoAhead(t.Context(), gitOut(t, p.server, "rev-parse", "refs/reef/go"))
		if err != nil {
			t.Fatal(err)
		}
		prev = goahead.Hash(before)
	}
	rec, sig, err := key.Sign(goahead.Record{Term: 1, Prev: prev, Number: number, At: "2026-01-02T03:04:05Z", Complete: true,
		Instances: []goahead.Instance{{Name: "a", Commit: version, Files: files}, {Name: "b", Commit: bs, Files: sumB}}, Moves: moves})
	if err != nil {
		t.Fatal(err)
	}
	oid, err := repo.WriteGoAhead(t.Context(), rec, sig, []string{version, bs})
	if err != nil {
		t.Fatal(err)
	}
	gitOut(t, p.repo, "push", "-q", "-f", p.server, oid+":refs/reef/go", version+":refs/heads/main")
	return oid
}
