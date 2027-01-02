package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/store"
)

// What a promoted builder does at its starts afterwards, and what another one may sign meanwhile.

// promoteB runs reef builder promote for b, once.
func (p *pair) promoteB(key string) (int, string) {
	var out bytes.Buffer
	code := builderCmd(p.t.Context(), []string{"promote", "--state", p.state, "--signing-key", key, "--remote", "file://" + p.server,
		"--remote-token-file", p.tokenFile, "--by", "ann", "--remote-no-ci"}, strings.NewReader("b\n"), &out, &out)
	return code, out.String()
}

// carries has b know the key of b and those in more, and gives b's.
func (p *pair) carries(more ...string) (key string) {
	p.t.Helper()
	add := []string{"instance", "add", "b", "--repo", p.repo, "--signing-key", p.key + ".pub", "--out", filepath.Join(p.tmp, "b.join")}
	for _, n := range append(more, "b") {
		key = filepath.Join(filepath.Dir(p.key), n)
		p.run(true, "builder-key", "new", "--name", n, "--out", key, "--system-from", p.key+".pub")
		add = append(add, "--builder-key", key+".pub")
	}
	p.run(true, add...)
	p.join()
	return key
}

// unitOf is b's page, and whether its unit is well. The page answers while b starts, too.
func (p *pair) unitOf(c *client) (st api.InstanceStatus, commit string) {
	code, b := c.do("GET", "/_reef/api/instance", "", nil)
	if code != http.StatusOK || json.Unmarshal(b, &st) != nil || len(st.Units) != 1 || !st.Units[0].Healthy {
		return st, ""
	}
	return st, st.Units[0].Commit
}

// promoted is b made the builder over a dead one, with a runner whose agent edits its unit. more: as for carries.
func (p *pair) promoted(more ...string) (key string, f *proc, onB *client) {
	t := p.t
	t.Helper()
	key = p.carries(more...)
	f, onB = p.follow()
	waitFor(t, "b to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 })
	syscall.Kill(-p.builder.cmd.Process.Pid, syscall.SIGKILL)
	<-p.builder.done
	if code, out := p.promoteB(key); code != 0 {
		t.Fatalf("%d %s\n%s", code, out, f.out)
	}
	p.run(true, "runner-token", "add", "--state", p.state, "--name", "r", "--out", filepath.Join(p.tmp, "runner.token"))
	p.script("agent-r", strings.ReplaceAll(agentEdits, "units/lift/", "units/well/"))
	p.frontToken = p.token
	return key, f, onB
}

// change has a change go through b, the builder, and gives its version once it ended in state.
func (p *pair) change(onB *client, n int, state store.State) (commit string) {
	t := p.t
	t.Helper()
	p.e2e.origin, p.session = p.bOrigin, nil
	r := start(t, "runner", nil, p.reef, "runner", "--server", p.bOrigin, "--token-file", filepath.Join(p.tmp, "runner.token"), "--naut", p.naut,
		"--state", filepath.Join(p.tmp, fmt.Sprint("r-state", n)), "--fake-agent", filepath.Join(p.bin, "agent-r"))
	before := gitOut(t, p.server, "rev-parse", "main")
	id, _ := p.approve(onB)
	var d api.Detail
	defer func() {
		if d.State != state {
			t.Logf("the change is %s on %s, main was %s: %+v", d.State, commit, before, d.Apply)
		}
	}()
	waitFor(t, "the change to end "+string(state), 60*time.Second, func() bool {
		d, commit = onB.detail(id), gitOut(t, p.server, "rev-parse", "main")
		return commit != before && d.State == state
	})
	p.ends(r)
	return commit
}

func (p *pair) ends(x *proc) {
	x.cmd.Process.Signal(syscall.SIGTERM)
	<-x.done
}

// refuses waits for a start that is to end by itself.
func (p *pair) refuses(x *proc) {
	p.t.Helper()
	select {
	case <-x.done:
	case <-time.After(30 * time.Second):
		p.t.Fatalf("it runs: %s", x.out)
	}
}

func moved(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

// Its key's disk is missing at a start, and the git server too. The unit runs the version that it ran, which a person can
// then leave. Once the key is back, b doesn't build over that person's word, and does by itself after it.
func TestAPromotedBuilderThatCantBuildAtAStart(t *testing.T) {
	t.Setenv("REEF_TEST_ROLLOUT_TIMES", "window=2s,least=1s,grace=40s,look=200ms")
	p := newPair(t)
	key, f, onB := p.promoted()
	before := gitOut(t, p.server, "rev-parse", "main")
	main := p.change(onB, 1, store.Applied)

	runs := func(what, want string, and func(st api.InstanceStatus) bool) {
		t.Helper()
		var st api.InstanceStatus
		var at string
		ok := false
		defer func() {
			if !ok {
				t.Logf("its unit runs %s, %+v\n%s", at, st.Follows, f.out)
			}
		}()
		waitFor(t, what, 90*time.Second, func() bool { st, at = p.unitOf(onB); return at != "" && and(st) })
		if at != want {
			t.Fatalf("%s: the unit runs %s, want %s", what, at, want)
		}
		ok = true
	}
	red := func(st api.InstanceStatus) bool { return st.Follows != nil && st.Follows.CantBuild != "" }

	p.ends(f)
	moved(t, key, key+".away")
	moved(t, p.server, p.server+".away")
	f, onB = p.follow()
	runs("b to say that it can't build, and to go by its own newest go-ahead", main, func(st api.InstanceStatus) bool {
		return red(st) && st.Follows.Commit == main && st.Follows.HeardAt == nil
	})
	moved(t, p.server+".away", p.server)
	runs("b to hear the git server", main, func(st api.InstanceStatus) bool { return red(st) && st.Follows.HeardAt != nil })
	runs("b to offer the way back", main, func(st api.InstanceStatus) bool { return st.Follows != nil && st.Follows.GoBack != nil })
	p.hold(onB, "go-back", main)
	runs("b to be held", before, func(st api.InstanceStatus) bool {
		return st.Follows != nil && st.Follows.Held != nil && st.Units[0].Commit != main
	})

	p.ends(f)
	moved(t, key+".away", key)
	f, onB = p.follow()
	runs("b to say who holds it", before, func(st api.InstanceStatus) bool {
		return red(st) && st.Follows.Held != nil && strings.Contains(st.Follows.CantBuild, "doesn't build yet") && strings.Contains(st.Follows.CantBuild, "Let go first")
	})
	time.Sleep(3 * askEach)
	runs("b to stay held, and to say so still", before, func(st api.InstanceStatus) bool {
		return red(st) && strings.Contains(st.Follows.CantBuild, "Let go first")
	})
	p.ends(f)
	// The way without --follow is no way around it.
	x := p.asBuilder(key)
	p.refuses(x)
	if out := x.out.String(); x.cmd.ProcessState.ExitCode() != 1 || !strings.Contains(out, "holds units here on an older version") || !strings.Contains(out, "No unit was started") {
		t.Errorf("without --follow: %v %s", x.cmd.ProcessState, out)
	}
	f, onB = p.follow()
	runs("b to be held again", before, red)
	p.hold(onB, "let-go", main)
	runs("b to build again by itself", main, func(st api.InstanceStatus) bool { return st.Follows == nil && st.Promoted != nil })
}

// The unit rolled back from a change that went through b. At a start at which b can't build, with the git server there, the
// change isn't tried on it again.
func TestAUnitThatStayedWhileAPromotedBuilderCantBuild(t *testing.T) {
	t.Setenv("REEF_TEST_ROLLOUT_TIMES", "window=2s,least=1s,grace=40s,look=200ms")
	p := newPair(t)
	key, f, onB := p.promoted()
	ran := p.change(onB, 1, store.Applied)
	p.change(onB, 2, store.ApplyFailed) // naut isn't well on two edits
	p.ends(f)
	moved(t, key, key+".away")
	f, onB = p.follow()
	waitFor(t, "b to say that it can't build", 90*time.Second, func() bool {
		st, at := p.unitOf(onB)
		return at != "" && st.Follows != nil && st.Follows.CantBuild != "" && st.Follows.HeardAt != nil
	})
	if _, at := p.unitOf(onB); at != ran {
		t.Errorf("it runs %s, and ran %s", at, ran)
	}
	waitFor(t, "b to say that the change isn't tried again", 30*time.Second, func() bool {
		return strings.Contains(f.out.String(), "not tried again: the unit didn't take it before")
	})
}

// stops has the nth git of b's from now on, whose words hold what, wait. held: one does. Call goOn then.
func (p *pair) stops(what string, nth int) (held func() bool, goOn func()) {
	p.t.Helper()
	at, in, n := filepath.Join(p.tmp, "stop"), filepath.Join(p.tmp, "stopped"), filepath.Join(p.tmp, "stops")
	os.Remove(in)
	os.Remove(n)
	git, err := exec.LookPath("git")
	if err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(at, nil, 0o600); err != nil {
		p.t.Fatal(err)
	}
	text := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\ncase \"$* \" in *%q*) echo >> %q; [ -e %q ] && [ $(wc -l < %q) -ge %d ] && { : > %q; while [ -e %q ]; do sleep 0.1; done; };; esac\nexec %q \"$@\"\n", p.gitLog, what, n, at, n, nth, in, at, git)
	tmp := filepath.Join(p.tmp, "gitbin", "git.new")
	if err := os.WriteFile(tmp, []byte(text), 0o755); err != nil {
		p.t.Fatal(err)
	}
	moved(p.t, tmp, filepath.Join(p.tmp, "gitbin", "git"))
	return func() bool { _, err := os.Stat(in); return err == nil }, func() { os.Remove(at) }
}

// signsNext puts the go-ahead after the server's on it, signed with key: for main, by the builder name.
func (p *pair) signsNext(key, name string, term uint64) string {
	t := p.t
	t.Helper()
	k, err := goahead.ReadPrivate(key)
	if err != nil {
		t.Fatal(err)
	}
	last := gitOut(t, p.server, "rev-parse", "refs/reef/go")
	raw, err := exec.Command("git", "-C", p.server, "cat-file", "blob", last+":go.json").Output()
	if err != nil {
		t.Fatal(err)
	}
	var r goahead.Record
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p.server, 0o700); err != nil { // it is opened as a repo of Reef's
		t.Fatal(err)
	}
	repo, err := gitws.OpenToRead(t.Context(), p.server, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main := gitOut(t, p.server, "rev-parse", "main")
	sum, err := repo.FilesSum(t.Context(), main)
	if err != nil {
		t.Fatal(err)
	}
	r.Term, r.Number, r.Builder, r.Prev, r.At = term, r.Number+1, name, goahead.Hash(raw), time.Now().UTC().Format(time.RFC3339)
	for i := range r.Instances {
		r.Instances[i].Commit, r.Instances[i].Files = main, sum
	}
	rec, sig, err := k.Sign(r)
	if err != nil {
		t.Fatal(err)
	}
	c, err := repo.WriteGoAhead(t.Context(), rec, sig, []string{last, main})
	if err != nil {
		t.Fatal(err)
	}
	gitOut(t, p.server, "update-ref", "refs/reef/go", c)
	return c
}

// serve is killed once its first go-ahead is on the git server and before that is saved. While its next start goes on
// with the promote, c takes over. b signs nothing over it.
func TestAThirdOneTakesOverBeforeAPromoteGoesOn(t *testing.T) {
	p := newPair(t)
	key := p.carries("c")
	f, onB := p.follow()
	waitFor(t, "b to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 })
	syscall.Kill(-p.builder.cmd.Process.Pid, syscall.SIGKILL)
	<-p.builder.done
	held, goOn := p.stops("update-ref --no-deref refs/reef/go ", 1)
	done := make(chan string, 1)
	go func() { _, out := p.promoteB(key); done <- out }()
	waitFor(t, "b's go-ahead to be there and not saved", 60*time.Second, held)
	f.cmd.Process.Kill()
	<-f.done
	for _, pid := range heldBy(t, filepath.Join(p.tmp, "stop")) {
		syscall.Kill(pid, syscall.SIGKILL)
	}
	goOn()

	held, goOn = p.stops("rev-parse --is-bare-repository", 2) // the first one is the follower's own
	f, onB = p.follow()
	waitFor(t, "b to go on with it", 60*time.Second, held)
	if b := p.status(onB).Follows.Builder; b != "b" {
		t.Fatalf("it goes on, and obeys %s", b)
	}
	c := p.signsNext(filepath.Join(filepath.Dir(p.key), "c"), "c", 3)
	goOn()
	<-done
	waitFor(t, "b to follow c", 60*time.Second, func() bool { return p.status(onB).Follows.Builder == "c" })
	time.Sleep(3 * askEach)
	if now := gitOut(t, p.server, "rev-parse", "refs/reef/go"); now != c {
		t.Errorf("b signed over c: %s", gitOut(t, p.server, "cat-file", "blob", now+":go.json"))
	}
	if n := p.status(onB).Follows; n.CantBuild+n.Trouble+n.Refused != "" {
		t.Errorf("b's page: %+v\n%s", n, f.out)
	}
}

// A promoted b can't build, so a person makes c the builder. b follows c, and says no more that nobody builds. Its own
// saved go-ahead doesn't make it the builder again, at a start with its key there and no git server.
func TestAPromotedBuilderThatWasReplaced(t *testing.T) {
	p := newPair(t)
	key := p.carries("c")
	f, onB := p.follow()
	waitFor(t, "b to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 })
	syscall.Kill(-p.builder.cmd.Process.Pid, syscall.SIGKILL)
	<-p.builder.done
	if code, out := p.promoteB(key); code != 0 {
		t.Fatalf("%d %s\n%s", code, out, f.out)
	}
	p.ends(f)
	moved(t, key, key+".away")
	f, onB = p.follow()
	waitFor(t, "b to say that it can't build", 60*time.Second, func() bool { return p.status(onB).Follows.CantBuild != "" })
	p.signsNext(filepath.Join(filepath.Dir(p.key), "c"), "c", 3)
	follows := func() bool {
		st, at := p.unitOf(onB)
		return at != "" && st.Follows != nil && st.Follows.Builder == "c" && st.Follows.CantBuild == ""
	}
	waitFor(t, "b to follow c, and to take the red line back", 80*time.Second, follows)
	p.ends(f)
	moved(t, key+".away", key)
	moved(t, p.server, p.server+".away")
	_, onB = p.follow()
	waitFor(t, "b to follow c without the git server", 60*time.Second, follows)
	time.Sleep(3 * askEach)
	if !follows() {
		t.Error("b is a builder again")
	}
}

// While a person reads what the command has found, and b waits for no git server meanwhile, the builder signs a change.
// b hears of it in the promote itself. Its unit had no turn with that version yet, so nothing is signed.
func TestAGoAheadLandsWhileAPromoteLooks(t *testing.T) {
	p := newPair(t)
	key := p.carries()
	f, onB := p.follow()
	waitFor(t, "b to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 })
	syscall.Kill(-p.builder.cmd.Process.Pid, syscall.SIGKILL)
	<-p.builder.done
	held, goOn := p.stops("rev-parse --is-bare-repository", 1) // of the promote: b has its own open
	type res struct {
		code int
		out  string
	}
	done := make(chan res, 1)
	go func() { code, out := p.promoteB(key); done <- res{code, out} }()
	waitFor(t, "the promote to begin", 60*time.Second, held)
	w := filepath.Join(p.tmp, "work") // a change on main, as the builder brings one
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", w, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if err := os.Mkdir(w, 0o755); err != nil {
		t.Fatal(err)
	}
	git("clone", "-q", p.server, ".")
	if err := os.WriteFile(filepath.Join(w, "units", "well", "programs", "main.st"), []byte("PROGRAM main\nEND_PROGRAM\n(* edited *)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("commit", "-qam", "a change")
	git("push", "-q", "origin", "HEAD:main")
	c := p.signsNext(p.key, "a", 1)
	goOn()
	if r := <-done; r.code != 1 || !strings.Contains(r.out, errNotYet.Error()) {
		t.Errorf("the command: %d %s\n%s", r.code, r.out, f.out)
	}
	if now := gitOut(t, p.server, "rev-parse", "refs/reef/go"); now != c {
		t.Error("b signed")
	}
	waitFor(t, "b to run the change, as one that follows", 60*time.Second, func() bool { return p.edits(onB) == 1 })
	if code, out := p.promoteB(key); code != 0 {
		t.Errorf("once it runs it: %d %s", code, out)
	}
}

// Before a change has a result, a start can't know from the requests what each unit ran.
func TestWhenAPromotedBuilderGoesByItsOwnRequests(t *testing.T) {
	t.Parallel()
	since := time.Now()
	whole := func() store.Request {
		return store.Request{Merge: "m", Decision: &store.Decision{At: since.Add(time.Hour)}, Apply: &contract.ApplyResult{Units: []contract.UnitApply{{Unit: "well"}}}}
	}
	if !brought(whole(), since) {
		t.Error("a change that units got")
	}
	for name, no := range map[string]func(r *store.Request){
		"not merged":                 func(r *store.Request) { r.Merge = "" },
		"killed in its apply":        func(r *store.Request) { r.Apply = nil },
		"an apply that didn't begin": func(r *store.Request) { r.Apply.Units = nil },
		"of an earlier time":         func(r *store.Request) { r.Decision.At = since.Add(-time.Hour) },
	} {
		r := whole()
		if no(&r); brought(r, since) {
			t.Error(name)
		}
	}
}

// otherRepo is a system repo that another plant's builder z was replaced in.
func (p *pair) otherRepo() string {
	p.t.Helper()
	k, err := goahead.NewKey("z", "")
	if err != nil {
		p.t.Fatal(err)
	}
	return signedRepo(p.t, k, "version: 1\ninstances: [{name: a}, {name: z}]\nassign: []\nroles: [{role: builder, on: z}]\n")
}

// A promoted b runs as an ordinary builder's service, and is replaced while it is down. It never followed c, so nothing
// older can start there: at each start its unit runs on, it signs nothing, and it says who builds.
func TestAPromotedBuilderAsAnOrdinaryServiceIsReplaced(t *testing.T) {
	t.Setenv("REEF_TEST_ROLLOUT_TIMES", "window=2s,least=1s,grace=40s,look=200ms")
	p := newPair(t)
	key, f, onB := p.promoted("c")
	main := p.change(onB, 1, store.Applied)
	p.ends(f)
	c := filepath.Join(filepath.Dir(p.key), "c")
	up := func(what string, and func(x *proc) bool) {
		t.Helper()
		x := p.asBuilder(key, "--builder-key", c+".pub")
		waitFor(t, what, 60*time.Second, func() bool {
			select {
			case <-x.done:
				t.Fatalf("%s: it ended: %s", what, x.out)
			default:
			}
			return strings.Contains(x.out.String(), "reef serve: instance b on ") && and(x)
		})
		b := p.login(p.bOrigin, p.token)
		waitFor(t, what+", with its unit on the change", 60*time.Second, func() bool { _, at := p.unitOf(b); return at == main })
		p.ends(x)
	}
	up("b as an ordinary builder", func(*proc) bool { return true })
	signed := p.signsNext(c, "c", 3)
	for _, n := range []string{"first", "second"} {
		up("b's "+n+" start after c took over", func(x *proc) bool { return strings.Contains(x.out.String(), "c is the builder now") })
		if now := gitOut(t, p.server, "rev-parse", "refs/reef/go"); now != signed {
			t.Errorf("the %s start: b signed over c", n)
		}
	}
}

// b's follow.json is damaged once it is the builder. With --follow or without, no unit starts, and b can make no file for
// itself. The one that it joined with first is the way out, also when it is old, and the git server is away.
func TestAPromotedBuilderWithDamagedStateJoinsAgain(t *testing.T) {
	t.Setenv("REEF_TEST_ROLLOUT_TIMES", "window=2s,least=1s,grace=40s,look=200ms")
	p := newPair(t)
	key, f, onB := p.promoted()
	main := p.change(onB, 1, store.Applied)
	p.ends(f)
	if err := os.WriteFile(filepath.Join(p.state, "follow", "follow.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused := func(want string) {
		t.Helper()
		x := p.asBuilder(key)
		p.refuses(x)
		if out := x.out.String(); x.cmd.ProcessState.ExitCode() != 1 || !strings.Contains(out, want) {
			t.Errorf("without --follow: %v, no %q in %s", x.cmd.ProcessState, want, out)
		}
	}
	refused("join with the one that it joined with before, and add --old-file. Its service needs --follow from then on. Then start it with --follow")
	f, onB = p.follow()
	waitFor(t, "b to say the same with --follow", 30*time.Second, func() bool {
		st := p.status(onB)
		return st.Follows != nil && strings.Contains(st.Follows.Waiting, "join with the one that it joined with before, and add --old-file")
	})
	p.ends(f)
	for _, k := range [][2]string{{key, p.key}, {p.key, key}} {
		if said := p.run(false, "instance", "add", "b", "--repo", filepath.Join(p.state, "follow", "system.git"), "--signing-key", k[0]+".pub",
			"--builder-key", k[1]+".pub", "--out", filepath.Join(p.tmp, "self.join")); !strings.Contains(said, "b is the builder") {
			t.Errorf("a file for itself: %s", said)
		}
	}

	join := filepath.Join(p.tmp, "b.join")
	b, err := os.ReadFile(join)
	if err != nil {
		t.Fatal(err)
	}
	old := regexp.MustCompile(`"made": "[^"]*"`).ReplaceAll(b, []byte(`"made": "2026-01-01T00:00:00Z"`))
	if bytes.Equal(old, b) {
		t.Fatalf("no date in %s", b)
	}
	if err := os.WriteFile(join, old, 0o600); err != nil {
		t.Fatal(err)
	}
	if said := p.asked(false, "", "instance", "join", join, "--state", p.state, "--old-file"); !strings.Contains(said, asksTaken+"b.") {
		t.Errorf("the state is damaged, and nobody was asked: %s", said)
	}
	p.asked(true, "b\n", "instance", "join", join, "--state", p.state, "--old-file")
	refused("this instance has obeyed no go-ahead since it joined")
	moved(t, p.server, p.server+".away")
	builds := func() bool {
		st, at := p.unitOf(onB)
		return at == main && st.Promoted != nil
	}
	f, onB = p.follow()
	waitFor(t, "b to build again, with its unit on the change", 60*time.Second, builds)
	p.ends(f)
	// Its service has to keep --follow, also once it has built.
	moved(t, p.server+".away", p.server)
	refused("Its service needs --follow: start it with that")
	_, onB = p.follow()
	waitFor(t, "b to build at the next start too", 60*time.Second, builds)
}
