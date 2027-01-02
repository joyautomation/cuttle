package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/rollout"
	"github.com/joyautomation/reef/internal/runnertoken"
	"github.com/joyautomation/reef/internal/store"
)

// What tells a builder that its repo or its state folder is from a copy, while no git server can say so.

func copied(t *testing.T, from, to string) {
	t.Helper()
	if out, err := exec.Command("cp", "-a", from, to).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
}

// startsNone waits until the start x ends by itself, and no controller runs in state.
func (p *pair) startsNone(x *proc, state string, words ...string) {
	p.t.Helper()
	for end := time.Now().Add(60 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		n := runningIn(p.t, state)
		select {
		case <-x.done:
			if said := x.out.String(); n != 0 || !containsAll(said, words...) {
				p.t.Errorf("%d controllers run, or not said %q: %s", n, words, said)
			}
			return
		default:
		}
		if n > 0 || time.Now().After(end) {
			p.ends(x)
			p.t.Fatalf("%d controllers run: %s", n, x.out)
		}
	}
}

func containsAll(s string, words ...string) bool {
	for _, w := range words {
		if !strings.Contains(s, w) {
			return false
		}
	}
	return true
}

// A builder that was promoted keeps its repo in its state folder. The repo alone is put back from a copy, and the git server
// is silent.
func TestAPromotedBuildersRepoFromACopy(t *testing.T) {
	t.Setenv("REEF_TEST_ROLLOUT_TIMES", "window=2s,least=1s,grace=40s,look=200ms")
	p := newPair(t)
	key, f, onB := p.promoted()
	p.change(onB, 1, store.Applied)
	p.ends(f)
	runs := func(x *proc) {
		t.Helper()
		waitFor(t, "b's unit to run", 60*time.Second, func() bool {
			select {
			case <-x.done:
				t.Fatalf("it ended: %s", x.out)
			default:
			}
			return runningIn(t, p.state) == 1
		})
		p.ends(x)
	}
	runs(p.asBuilder(key))
	runs(p.asBuilder(key)) // a sound one starts again and again
	repo := filepath.Join(p.state, "follow", "system.git")
	copied(t, repo, repo+".copy")
	if err := os.RemoveAll(repo); err != nil {
		t.Fatal(err)
	}
	copied(t, repo+".copy", repo)
	if blindHere(repo) {
		t.Skip("NOT TESTED: this file system shows no copy")
	}
	moved(t, p.server, p.server+".away")
	p.startsNone(p.asBuilder(key), p.state, "from a copy", "reef builder catch-up")

	// The way out.
	moved(t, p.server+".away", p.server)
	p.asked(true, "b\n", "builder", "catch-up", "--repo", repo, "--state", p.state, "--remote", "file://"+p.server,
		"--remote-token-file", p.tokenFile, "--signing-key", key+".pub", "--builder-key", p.key+".pub")
	runs(p.asBuilder(key))
}

// The whole state folder of a promoted builder is put back from a copy, with its repo in it. It asks for both words, and
// starts nothing before.
func TestAPromotedBuildersWholeStateFromACopy(t *testing.T) {
	t.Setenv("REEF_TEST_ROLLOUT_TIMES", "window=2s,least=1s,grace=40s,look=200ms")
	p := newPair(t)
	key, f, onB := p.promoted()
	p.change(onB, 1, store.Applied)
	p.ends(f)
	up := func() {
		t.Helper()
		x := p.asBuilder(key)
		waitFor(t, "b's unit to run", 60*time.Second, func() bool {
			select {
			case <-x.done:
				t.Fatalf("it ended: %s", x.out)
			default:
			}
			return runningIn(t, p.state) == 1
		})
		p.ends(x)
	}
	up()
	copied(t, p.state, p.state+".copy")
	if err := os.RemoveAll(p.state); err != nil {
		t.Fatal(err)
	}
	copied(t, p.state+".copy", p.state)
	repo := filepath.Join(p.state, "follow", "system.git")
	if blindHere(repo) {
		t.Skip("NOT TESTED: this file system shows no copy")
	}
	x := p.asBuilder(key)
	p.startsNone(x, p.state, "reef instance confirm")
	p.asked(true, "b\n", "instance", "confirm", "--state", p.state)
	p.startsNone(p.asBuilder(key), p.state, "reef builder catch-up")
	p.asked(true, "b\n", "builder", "catch-up", "--repo", repo, "--state", p.state, "--remote", "file://"+p.server,
		"--remote-token-file", p.tokenFile, "--signing-key", key+".pub", "--builder-key", p.key+".pub")
	up()
}

// once starts a's serve, which may end by itself.
func (p *pair) once() *proc {
	p.t.Helper()
	lo := unitPorts()
	return start(p.t, "a once more", []string{"REEF_DEV_UNSAFE=1", "REEF_INSTANCE=a", "REEF_TOKEN=" + p.frontToken}, p.reef,
		append([]string{"serve", "--repo", p.repo, "--state", p.e2e.state, "--addr", strings.TrimPrefix(p.origin, "http://"), "--naut", p.naut,
			"--port-lo", fmt.Sprint(lo), "--port-hi", fmt.Sprint(lo + 20)}, p.build...)...)
}

func (p *pair) signed() {
	p.t.Helper()
	waitFor(p.t, "a go-ahead on the git server", 30*time.Second, func() bool {
		return exec.Command("git", "--git-dir", p.server, "rev-parse", "-q", "--verify", "refs/reef/go").Run() == nil &&
			exec.Command("git", "--git-dir", p.repo, "rev-parse", "-q", "--verify", "refs/reef/go").Run() == nil
	})
}

// catchesUp runs catch-up with a's key.
func (p *pair) catchesUp(ok bool, word string, more ...string) string {
	p.t.Helper()
	return p.asked(ok, word, append([]string{"builder", "catch-up", "--repo", p.repo, "--state", p.e2e.state, "--remote", "file://" + p.server,
		"--remote-token-file", p.tokenFile, "--signing-key", p.key + ".pub"}, more...)...)
}

func (p *pair) runsAgain(units int) {
	p.t.Helper()
	p.startBuilder()
	waitFor(p.t, "a's units to run", 60*time.Second, func() bool { return runningIn(p.t, p.e2e.state) == units })
	p.ends(p.builder)
}

const oneInstanceSystem = "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\nroles: [{role: builder, on: a}]\n"

// The copy of the repo is from when the system had one instance. A start with two has kept a marker since.
func TestACopyFromWhenThereWasOneInstance(t *testing.T) {
	p := newPairWith(t, oneInstanceSystem, []string{"lift"}, nil)
	p.signed()
	p.ends(p.builder)
	record := filepath.Join(p.e2e.state, "builder-marker.json")
	if _, err := os.Lstat(record); err == nil {
		t.Error("one instance alone has a marker")
	}
	copied(t, p.repo, p.repo+".copy")
	if err := follow.OpenRepoMark(p.repo, p.e2e.state).Renew(true); err != nil { // as a start with two does
		t.Fatal(err)
	}
	p.runsAgain(1) // the record alone stops nothing
	if err := os.RemoveAll(p.repo); err != nil {
		t.Fatal(err)
	}
	copied(t, p.repo+".copy", p.repo)
	moved(t, p.server, p.server+".away")
	p.startsNone(p.once(), p.e2e.state, "from a copy")
	moved(t, p.server+".away", p.server)
	p.catchesUp(true, "a\n")
	p.runsAgain(1)
}

// The repo is made anew by a plain clone, so no go-ahead is saved in it. A name is no way past the git server, nor past the
// word for each unit.
func TestANameIsNoWordForABuilderThatSigns(t *testing.T) {
	p := newPair(t)
	p.signed()
	p.ends(p.builder)
	p.cloneAnew()
	moved(t, p.server, p.server+".away")
	p.startsNone(p.once(), p.e2e.state, "from a copy")
	name := []string{"builder", "catch-up", "--repo", p.repo, "--state", p.e2e.state, "--name", "a"}
	if said := p.asked(false, "a\n", name...); !containsAll(said, "has had a signing key here", "--server-gone") {
		t.Errorf("by name: %s", said)
	}
	p.startsNone(p.once(), p.e2e.state, "from a copy")
	if said := p.catchesUp(true, "lift\n", "--server-gone"); !strings.Contains(said, "lift runs nowhere else") {
		t.Errorf("with a word for each unit: %s", said)
	}
	p.runsAgain(1)
}

// cloneAnew has the builder's repo be a plain clone of the git server's.
func (p *pair) cloneAnew() {
	p.t.Helper()
	if err := os.RemoveAll(p.repo); err != nil {
		p.t.Fatal(err)
	}
	clone := exec.Command("git", "clone", "-q", "--bare", p.server, p.repo)
	clone.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "HOME=/nonexistent"}
	if out, err := clone.CombinedOutput(); err != nil {
		p.t.Fatalf("%v %s", err, out)
	}
	if err := os.Chmod(p.repo, 0o700); err != nil {
		p.t.Fatal(err)
	}
}

// For a builder that never had a key its name is enough. What the record says decides, and without its word the requests do.
func TestCatchUpByName(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "system.git")
	if err := gitws.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	seedRepo(t, dir, map[string]string{"system.yaml": followedSystem})
	for name, c := range map[string]struct {
		signs, damaged, remote bool
		id, want               string
		no                     bool
	}{
		"no key":                           {id: "a", want: "No go-ahead is saved in this repo. The git server was not asked."},
		"no key, with a git server":        {id: "a", remote: true, want: "Done."},
		"another name":                     {id: "c", want: "has no instance c", no: true},
		"a key":                            {id: "a", signs: true, want: "has had a signing key here", no: true},
		"no word of it":                    {id: "a", damaged: true, want: "Done."},
		"no word of it, with a git server": {id: "a", damaged: true, remote: true, want: "nothing here says that it never had a signing key", no: true},
	} {
		t.Run(name, func(t *testing.T) {
			state := t.TempDir()
			mark := follow.OpenRepoMark(dir, state)
			if err := mark.Renew(c.signs); err != nil {
				t.Fatal(err)
			}
			if err := mark.Renew(false); err != nil { // a start without the key
				t.Fatal(err)
			}
			record := filepath.Join(state, "builder-marker.json")
			if c.damaged {
				if err := os.WriteFile(record, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.remote {
				s, err := store.OpenState(state)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.Create(store.Request{ID: "r-20260101-0001", State: store.Queued, Remote: &store.RemoteGate{}}); err != nil {
					t.Fatal(err)
				}
				s.Close()
			}
			var out bytes.Buffer
			code := builderCmd(t.Context(), []string{"catch-up", "--repo", dir, "--state", state, "--name", c.id}, strings.NewReader(c.id+"\n"), &out, &out)
			if (code != 0) != c.no || !strings.Contains(out.String(), c.want) {
				t.Errorf("%d %s", code, out.String())
			}
			if c.damaged && c.no { // one word more for what nothing here says
				if why := mark.Copied(); why == "" {
					t.Error("refused, it took the sign away")
				}
				out.Reset()
				letsGo(t, state)
				if code := builderCmd(t.Context(), []string{"catch-up", "--repo", dir, "--state", state, "--name", c.id}, strings.NewReader(c.id+"\nno key\n"), &out, &out); code != 0 {
					t.Errorf("%d %s", code, out.String())
				}
				if why := mark.Copied(); why != "" {
					t.Error(why)
				}
			}
		})
	}
}

// The state folder alone is put back, from a copy made after the last start, and a unit has moved to another instance since.
// The requests in it know an older version, on which that unit is still here. One of them was halfway when the copy was made, at the
// units here or on its way to the other instances, or none was.
func TestTheStateFolderAloneFromACopy(t *testing.T) {
	for name, says := range map[string]string{"a request halfway": " is halfway here", "one on its way to b": " is on its way from one instance to the next here", "none halfway": ""} {
		t.Run(name, func(t *testing.T) { stateFromACopy(t, says) })
	}
}

func stateFromACopy(t *testing.T, says string) {
	halfway := says != ""
	p := newPair(t)
	p.signed()
	first := gitOut(t, p.server, "rev-parse", "main")
	id, _ := p.approve(p.login(p.origin, p.frontToken))
	waitFor(t, "the change to be on the git server", 60*time.Second, func() bool { return gitOut(t, p.server, "rev-parse", "main") != first })
	if strings.Contains(says, "on its way") { // b never joined
		c := p.login(p.origin, p.frontToken)
		waitFor(t, "it to stop at b", 60*time.Second, func() bool { return c.detail(id).Rollout.Stopped() })
	}
	p.ends(p.builder)
	p.runsAgain(1)
	request := filepath.Join(p.e2e.state, "requests", id+".json")
	if strings.Contains(says, "on its way") {
		r := readRequest(t, request)
		if r.State != store.Applied || !r.Rollout.Stopped() {
			t.Fatalf("%s, %+v: this isn't the case that it is for", r.State, r.Rollout)
		}
	} else {
		saysHalfway(t, request, halfway)
	}
	copied(t, p.e2e.state, p.e2e.state+".copy")

	p.liftGoesToB()
	if err := os.RemoveAll(p.e2e.state); err != nil {
		t.Fatal(err)
	}
	copied(t, p.e2e.state+".copy", p.e2e.state)
	if blindHere(p.repo) {
		t.Skip("NOT TESTED: this file system shows no copy")
	}
	moved(t, p.server, p.server+".away")
	p.startsNone(p.once(), p.e2e.state, "in the state folder, its files are copies")
	if halfway {
		if said := p.catchesUp(false, "lift\n", "--server-gone"); !strings.Contains(said, id+says) {
			t.Errorf("with the server gone: %s", said)
		}
	} else if said := p.catchesUp(false, "\n", "--server-gone"); !strings.Contains(said, "THE LAST GO-AHEAD KNOWN HERE HAS lift ON b") {
		t.Errorf("with the server gone: %s", said)
	}
	moved(t, p.server+".away", p.server)
	if halfway {
		said := p.catchesUp(false, "a\n")
		mv := mvLine.FindStringSubmatch(said)
		if mv == nil || !strings.Contains(said, id+says) || mv[1] != request {
			t.Fatalf("%s", said)
		}
		moved(t, mv[1], mv[2])
	}
	p.catchesUp(true, "a\n")
	// The start goes through with no unit of its own.
	p.startBuilder()
	waitFor(t, "the start to be through", 30*time.Second, func() bool {
		return strings.Contains(p.builder.out.String(), "reef serve: instance a on ")
	})
	for range 15 {
		if n := runningIn(t, p.e2e.state); n != 0 {
			t.Fatalf("%d controllers run, and lift is b's", n)
		}
		time.Sleep(200 * time.Millisecond)
	}
	p.ends(p.builder)
	// From then on the requests here choose no version either.
	moved(t, p.server, p.server+".away")
	p.startBuilder()
	waitFor(t, "the start without the git server to be through", 60*time.Second, func() bool {
		return strings.Contains(p.builder.out.String(), "reef serve: instance a on ")
	})
	for range 15 {
		if n := runningIn(t, p.e2e.state); n != 0 {
			t.Fatalf("with a silent git server %d controllers run, and lift is b's: %s", n, p.builder.out)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

var mvLine = regexp.MustCompile(`with: mv (\S+) (\S+)\. `)

// The request was in review when the state folder was copied, and was merged since; then its unit went to b. After catch-up
// somebody approves it once more, on the card that came back.
func TestARequestInReviewInAStateFromACopy(t *testing.T) {
	p := newPair(t)
	p.signed()
	first := gitOut(t, p.server, "rev-parse", "main")
	c := p.login(p.origin, p.frontToken)
	_, id := p.fileRequest()
	waitFor(t, "the review", 90*time.Second, func() bool { return c.detail(id).State == "review" })
	p.ends(p.builder)
	copied(t, p.e2e.state, p.e2e.state+".copy")
	p.startBuilder()
	p.approveID(p.login(p.origin, p.frontToken), id)
	waitFor(t, "the change to be on the git server", 60*time.Second, func() bool { return gitOut(t, p.server, "rev-parse", "main") != first })
	p.ends(p.builder)
	p.liftGoesToB()
	if err := os.RemoveAll(p.e2e.state); err != nil {
		t.Fatal(err)
	}
	copied(t, p.e2e.state+".copy", p.e2e.state)
	p.catchesUp(true, "a\n")
	p.startBuilder()
	c = p.login(p.origin, p.frontToken)
	p.approveID(c, id)
	waitFor(t, "the request to end", 30*time.Second, func() bool {
		if n := runningIn(t, p.e2e.state); n != 0 {
			t.Fatalf("%d controllers run, and lift is b's", n)
		}
		return c.detail(id).State == "apply-failed"
	})
	for range 15 {
		if n := runningIn(t, p.e2e.state); n != 0 {
			t.Fatalf("%d controllers run, and lift is b's", n)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if d := c.detail(id); d.Apply == nil || !strings.Contains(d.Apply.Error, "main has had this change already") {
		t.Errorf("its card says %+v", d.Apply)
	}
}

// liftGoesToB is made up: in real use it takes two approved changes, which take the unit out on a and put it in on b.
func (p *pair) liftGoesToB() {
	t := p.t
	t.Helper()
	old := gitOut(t, p.repo, "rev-parse", "main")
	sys := filepath.Join(t.TempDir(), "system.yaml")
	if err := os.WriteFile(sys, []byte(strings.Replace(followedSystem, "{unit: lift, on: a}", "{unit: lift, on: b}", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	tree := p.treeWith(old, "system.yaml", gitOut(t, p.repo, "hash-object", "-w", sys))
	main := gitOut(t, p.repo, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit-tree", "-p", old, "-m", "lift goes to b", tree)
	goAhead := p.signsAt(main, 9, "")
	gitOut(t, p.repo, "update-ref", "refs/heads/main", main)
	gitOut(t, p.repo, "update-ref", "refs/reef/go", goAhead)
}

// blinds takes away what shows a copy, as if the folders were from a disk image.
func (p *pair) blinds() {
	p.t.Helper()
	if err := follow.OpenRepoMark(p.repo, p.e2e.state).Drop(); err != nil {
		p.t.Fatal(err)
	}
}

// The state folder is from a copy, the repo is the live one, and lift went to b since. The copy is from before there was a record,
// or it was put back over the folder that was still there, with no start of serve after the copy but a change.
func TestAStateFolderThatShowsLess(t *testing.T) {
	for _, over := range []bool{false, true} {
		t.Run(map[bool]string{false: "from before the record", true: "over the one that is there"}[over], func(t *testing.T) {
			p := newPair(t)
			p.signed()
			state := p.e2e.state
			copied(t, state, state+".copy") // while serve runs: what it writes meanwhile is no part of this
			first := gitOut(t, p.server, "rev-parse", "main")
			p.approve(p.login(p.origin, p.frontToken))
			waitFor(t, "the change to be on the git server", 60*time.Second, func() bool { return gitOut(t, p.server, "rev-parse", "main") != first })
			p.ends(p.builder)
			p.liftGoesToB()
			if over { // cp writes into the files that are there, so they stay the same files
				if out, err := exec.Command("cp", "-a", state+".copy/.", state).CombinedOutput(); err != nil {
					t.Fatalf("%v %s", err, out)
				}
			} else {
				if err := os.RemoveAll(state); err != nil {
					t.Fatal(err)
				}
				copied(t, state+".copy", state)
				if err := os.Remove(filepath.Join(state, "builder-marker.json")); err != nil {
					t.Fatal(err)
				}
			}
			moved(t, p.server, p.server+".away")
			p.startsNone(p.once(), state, "from a copy")
		})
	}
}

func readRequest(t *testing.T, file string) (r store.Request) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// saysHalfway has the request in file be applying, with its push not noted yet, or applied: a serve that was told to end leaves
// either.
func saysHalfway(t *testing.T, file string, halfway bool) {
	t.Helper()
	b, err := os.ReadFile(file)
	var x map[string]any
	if err == nil {
		err = json.Unmarshal(b, &x)
	}
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := x["rollout"].(map[string]any); ok { // it has been everywhere, or its push isn't noted
		r["end"] = "done"
		delete(r, "stop")
	}
	if x["state"] = "applied"; halfway {
		x["state"] = "applying"
		delete(x, "apply")
	}
	x["remote"].(map[string]any)["main_pushed"] = !halfway
	if b, err = json.Marshal(x); err == nil {
		err = os.WriteFile(file, b, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// treeWith is the tree of commit with the file at path being blob.
func (p *pair) treeWith(commit, path, blob string) string {
	p.t.Helper()
	sh := exec.Command("sh", "-ec", `git read-tree "$1"; git update-index --add --cacheinfo "100644,$2,$3"; git write-tree`, "sh", commit, blob, path)
	sh.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_DIR=" + p.repo, "GIT_INDEX_FILE=" + filepath.Join(p.t.TempDir(), "index")}
	out, err := sh.Output()
	if err != nil {
		p.t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// Nothing shows the copy, as after a disk image, and catch-up is cut off after a step. Once it has begun to move refs, no
// start gets past it, also while the git server is silent.
func TestACatchUpThatWasCutOffHasToBeEnded(t *testing.T) {
	p := newPair(t)
	p.ends(p.builder)
	putBack, first := p.copyOf(), gitOut(t, p.server, "rev-parse", "main")
	p.startBuilder()
	p.approve(p.login(p.origin, p.frontToken))
	waitFor(t, "the change to be on the git server", 60*time.Second, func() bool { return gitOut(t, p.server, "rev-parse", "main") != first })
	p.ends(p.builder)
	main := gitOut(t, p.server, "rev-parse", "main")
	away := p.server + ".away"
	for _, at := range []string{"begun", "go-ahead", "main"} {
		putBack()
		if err := follow.OpenRepoMark(p.repo, p.e2e.state).Renew(true); err != nil {
			t.Fatal(err)
		}
		p.catchUpCutAt(at)
		moved(t, p.server, away)
		p.startsNone(p.once(), p.e2e.state, "reef builder catch-up was cut off here")
		if at == "go-ahead" { // the git server is gone for good meanwhile
			p.catchesUp(true, "lift\n", "--server-gone")
			p.runsAgain(1)
		}
		moved(t, away, p.server)
	}
	p.catchesUp(true, "a\n")
	if gitOut(t, p.repo, "rev-parse", "main") != main {
		t.Error("main wasn't taken")
	}
	p.runsAgain(1)
}

func (p *pair) catchUpCutAt(at string) {
	p.t.Helper()
	ended := make(chan bool)
	go func() {
		defer close(ended)
		var out bytes.Buffer
		err := catchUp(p.t.Context(), catchUpOpts{repo: p.repo, state: p.e2e.state, remote: "file://" + p.server, tokenFile: p.tokenFile, key: p.key + ".pub",
			step: func(s string) {
				if s == at {
					runtime.Goexit()
				}
			}}, strings.NewReader("a\n"), &out)
		p.t.Errorf("it went past %s: %v %s", at, err, out.String())
	}()
	<-ended
}

// main here has an approved change, and the git server has another version, which a's key signed. The lines of the docs put either
// side right, catch-up goes through, and serve starts on it, with both in step again.
func TestTheLinesForMainsThatParted(t *testing.T) {
	for _, here := range []bool{true, false} {
		t.Run(map[bool]string{true: "here is right", false: "the server is right"}[here], func(t *testing.T) {
			p := newPair(t)
			p.signed()
			first := gitOut(t, p.server, "rev-parse", "main")
			id, _ := p.approve(p.login(p.origin, p.frontToken))
			waitFor(t, "the change to be on the git server", 60*time.Second, func() bool { return gitOut(t, p.server, "rev-parse", "main") != first })
			p.ends(p.builder)
			ours := gitOut(t, p.repo, "rev-parse", "main")
			theirs := gitOut(t, p.repo, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit-tree", "-p", first, "-m", "theirs", first+"^{tree}")
			p.signsAt(theirs, 9, "")
			if said := p.catchesUp(false, "a\n"); !strings.Contains(said, "so it can't be taken over") {
				t.Fatalf("%s", said)
			}
			want := ours
			if here {
				gitOut(t, p.repo, "push", "-q", "--force-with-lease=refs/heads/main:"+theirs, p.server, "refs/heads/main:refs/heads/main")
			} else {
				want = theirs
				gitOut(t, p.repo, "fetch", "-q", p.server, "+refs/heads/main:refs/heads/main")
			}
			// b never joined, so the change is on its way still, and catch-up has its card moved away whichever side is right.
			said := p.catchesUp(false, "a\n")
			mv := mvLine.FindStringSubmatch(said)
			if mv == nil || !strings.Contains(said, id) {
				t.Fatalf("%s", said)
			}
			moved(t, mv[1], mv[2])
			p.catchesUp(true, "a\n")
			p.startBuilder()
			waitFor(t, "a's unit to run", 60*time.Second, func() bool { return runningIn(t, p.e2e.state) == 1 })
			// What it signs next follows the go-ahead that was taken over.
			waitFor(t, "both sides to be at the right one", 30*time.Second, func() bool {
				return gitOut(t, p.repo, "rev-parse", "main") == want && gitOut(t, p.server, "rev-parse", "main") == want &&
					gitOut(t, p.repo, "rev-parse", "refs/reef/go") == gitOut(t, p.server, "rev-parse", "refs/reef/go")
			})
			c, again := p.fileText("something else altogether")
			p.approveID(c, again)
			waitFor(t, "a further change to be sent", 60*time.Second, func() bool { return gitOut(t, p.server, "rev-parse", "main") != want })
			if n := gitOut(t, p.server, "merge-base", want, "main"); n != want {
				t.Errorf("the next change isn't on top of it: %s", n)
			}
			if out := p.builder.out.String(); strings.Contains(out, "remote refused") {
				t.Errorf("the git server refused something: %s", out)
			}
		})
	}
}

// One instance: the copy starts, with a warning, and a request made on it gets the id of one that the git server's main has.
// Catch-up names it and its file, and with the file out of the way all goes on.
func TestARequestMadeOnACopyBeforeCatchUp(t *testing.T) {
	p := newPairWith(t, oneInstanceSystem, []string{"lift"}, nil)
	p.signed()
	p.ends(p.builder)
	putBack, first := p.copyOf(), gitOut(t, p.server, "rev-parse", "main")
	p.startBuilder()
	id, _ := p.approve(p.login(p.origin, p.frontToken))
	waitFor(t, "the change to be on the git server", 60*time.Second, func() bool { return gitOut(t, p.server, "rev-parse", "main") != first })
	p.ends(p.builder)
	putBack()
	old := gitOut(t, p.repo, "rev-parse", "main")
	p.startBuilder()
	if _, again := p.fileText("something else altogether"); again != id {
		t.Fatalf("the test is wrong: %s, and the lost one is %s", again, id)
	}
	p.ends(p.builder)
	said := p.catchesUp(false, "a\n")
	mv := mvLine.FindStringSubmatch(said)
	if mv == nil || !strings.Contains(said, id+" here: it is another one") || gitOut(t, p.repo, "rev-parse", "main") != old {
		t.Fatalf("%s", said)
	}
	moved(t, mv[1], mv[2])
	p.catchesUp(true, "a\n")
	if mark := follow.OpenRepoMark(p.repo, p.e2e.state); mark.Kept() {
		t.Error("catch-up left a marker where one instance is alone")
	}
	p.startBuilder()
	if _, anew := p.fileText("something else altogether"); anew == id {
		t.Errorf("filed anew it gets the id %s again", anew)
	}
}

// Which request in the store is the merged one, from before its merge.
func TestWhichRequestWasMerged(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "system.git")
	if err := gitws.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	repo, err := gitws.Open(t.Context(), dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	const id = "r-20260101-0001"
	filed := time.Date(2026, 1, 1, 10, 0, 0, 5, time.UTC)
	approved := filed.Add(time.Hour)
	was := store.Request{ID: id, Title: "x", Text: "x", CreatedAt: filed, Decision: &store.Decision{Kind: store.Approve, At: approved}}
	merge := func(record string) builder.Merge {
		t.Helper()
		seedRepo(t, dir, map[string]string{"system.yaml": followedSystem, ".reef/requests/" + id + ".md": record})
		return builder.Merge{ID: id, Commit: gitOut(t, dir, "rev-parse", "main")}
	}
	whole := string(builder.Record(was))
	good := merge(whole)
	for name, c := range map[string]struct {
		m       builder.Merge
		filed   time.Time
		decided time.Time // zero: not
		updated time.Time
		want    string
	}{
		"queued when the copy was made":   {good, filed, time.Time{}, filed.Add(time.Minute), ""},
		"approved when it was made":       {good, filed, approved, approved.Add(time.Minute), ""},
		"went on here":                    {good, filed, time.Time{}, approved.Add(time.Minute), "went on here"},
		"approved here anew":              {good, filed, approved.Add(time.Minute), approved.Add(time.Minute), "went on here"},
		"another":                         {good, filed.Add(time.Second), time.Time{}, filed.Add(time.Minute), "another one"},
		"no time here":                    {good, time.Time{}, time.Time{}, filed, "another one"},
		"no time of the last change here": {good, filed, time.Time{}, time.Time{}, "went on here"},
		"no time there":                   {merge(strings.Replace(whole, `"at": "2026-01-01T10:00:00Z"`, `"at": ""`, 1)), filed, time.Time{}, filed, "can be another one"},
		"not approved there":              {merge(strings.Replace(whole, `"decision": {`, `"decided": {`, 1)), filed, time.Time{}, filed, "can be another one"},
		"no record":                       {builder.Merge{ID: "r-20260101-0002", Commit: good.Commit}, filed, time.Time{}, filed, "can be another one"},
	} {
		r := store.Request{ID: id, CreatedAt: c.filed, UpdatedAt: c.updated}
		if !c.decided.IsZero() {
			r.Decision = &store.Decision{At: c.decided}
		}
		if why := notMerged(t.Context(), repo, c.m, r); (why == "") != (c.want == "") || !strings.Contains(why, c.want) {
			t.Errorf("%s: %q", name, why)
		}
	}
}

// Who gets a first marker: a start where another instance may run units, by system.yaml or by the key of another builder.
func TestWhoKeepsAMarker(t *testing.T) {
	t.Parallel()
	other, err := goahead.NewKey("b", "")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		system string
		others []goahead.PublicKey
		want   bool
	}{
		"one":                     {oneInstanceSystem, nil, false},
		"one, with another's key": {oneInstanceSystem, []goahead.PublicKey{other.Public()}, true},
		"two":                     {followedSystem, nil, true},
	} {
		dir, state := filepath.Join(t.TempDir(), "system.git"), t.TempDir()
		if err := gitws.Init(t.Context(), dir); err != nil {
			t.Fatal(err)
		}
		seedRepo(t, dir, map[string]string{"system.yaml": c.system})
		repo, err := gitws.Open(t.Context(), dir, t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		b := &building{o: buildOpts{Name: "a", Repo: dir, State: state, Keys: signingKeys{key: other, others: c.others}}, deps: &deps{Repo: repo}, tokens: runnertoken.OpenRegistry(state)}
		if err := b.own(t.Context()); err != nil {
			t.Fatal(err)
		}
		m := follow.OpenRepoMark(dir, state)
		if signed, known := m.Signed(); m.Kept() != c.want || signed != c.want || known != c.want {
			t.Errorf("%s: kept %v, signed %v %v", name, m.Kept(), signed, known)
		}
	}
}

// The folders of a builder that was replaced are copied to another machine, or what is saved there is of no key that the file
// gives: --was-builder alone is no word that this is the machine that ran as it.
func TestACopyOfTheOldBuilderAsks(t *testing.T) {
	p := newPair(t)
	key, f, _ := p.promoted()
	p.build = append(p.build, "--builder-key", key+".pub")
	p.startBuilder()
	waitFor(t, "a to see that it was replaced", 30*time.Second, func() bool { return strings.Contains(p.builder.out.String(), "b is the builder now (term 2)") })
	p.ends(p.builder)
	p.ends(f)
	file := filepath.Join(p.tmp, "a.join")
	p.run(true, "instance", "add", "a", "--repo", filepath.Join(p.state, "follow", "system.git"), "--signing-key", key+".pub", "--builder-key", p.key+".pub", "--out", file)
	folders := func() (repo, state string) {
		t.Helper()
		dir := t.TempDir()
		repo, state = filepath.Join(dir, "repo.git"), filepath.Join(dir, "state")
		copied(t, p.repo, repo)
		copied(t, p.e2e.state, state)
		return repo, state
	}
	join := func(ok bool, word, file, repo, state string) string {
		t.Helper()
		return p.asked(ok, word, "instance", "join", file, "--state", state, "--was-builder", repo)
	}

	// Keys that don't fit, in the folders that a ran in.
	j, err := follow.ReadJoin(file)
	if err != nil {
		t.Fatal(err)
	}
	strange, err := goahead.NewKey("c", j.System)
	if err != nil {
		t.Fatal(err)
	}
	j.Builders = []goahead.PublicKey{strange.Public()}
	j.First, j.Last.Key = true, strange.ID() // not even a file that says so helps
	data, err := j.Encode()
	if err != nil {
		t.Fatal(err)
	}
	misfit := filepath.Join(p.tmp, "misfit.join")
	if err := os.WriteFile(misfit, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if said := join(false, "", misfit, p.repo, p.e2e.state); !strings.Contains(said, asksTaken+"a.") {
		t.Errorf("keys that don't fit: %s", said)
	}

	// No go-ahead at all is no sign that it was this instance.
	if said := join(false, "a\n", file, signedLess(t), p.e2e.state); !strings.Contains(said, "a is still the builder, by what is saved") {
		t.Errorf("no go-ahead saved: %s", said)
	}

	if blindHere(p.repo) {
		t.Skip("NOT TESTED: this file system shows no copy")
	}
	repo, state := folders()
	sign := func(when string, want bool) {
		t.Helper()
		if why := follow.OpenRepoMark(repo, state).Copied(); (why != "") != want {
			t.Errorf("%s: the sign is %q", when, why)
		}
	}
	if said := join(false, "b\n", file, repo, state); !strings.Contains(said, "This state folder is from a copy") {
		t.Errorf("a copy: %s", said)
	}
	sign("refused", true)
	for _, at := range []string{"marker written", "follow.json written", "state synced", "instance.json written", "instance.json renamed"} {
		ended := make(chan bool)
		go func() {
			defer close(ended)
			err := instanceJoin(file, state, repo, follow.JoinOpts{WasBuilder: true, Now: time.Now(), Step: func(s string) {
				if s == at {
					runtime.Goexit()
				}
			}}, strings.NewReader("a\n"), &bytes.Buffer{})
			t.Errorf("it went past %s: %v", at, err)
		}()
		<-ended
		sign("cut at "+at, true)
	}
	join(true, "a\n", file, repo, state)
	sign("joined", false)
	if follow.OpenRepoMark(repo, state).Kept() {
		t.Error("the record is left, and a later promote would take its repo for a copy")
	}
	join(true, "", file, p.repo, p.e2e.state) // where it ran nobody is asked
}

// signedLess is a system repo with no go-ahead saved.
func signedLess(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "system.git")
	if err := gitws.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	seedRepo(t, dir, map[string]string{"system.yaml": followedSystem})
	return dir
}

// A request that is halfway, whose merge is the newest version of main, goes on as after any end of serve.
func TestCatchUpOnMainItself(t *testing.T) {
	t.Parallel()
	dir, state := filepath.Join(t.TempDir(), "system.git"), t.TempDir()
	if err := gitws.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	seedRepo(t, dir, map[string]string{"system.yaml": followedSystem})
	const id = "r-20260101-0001"
	on := func(text string) string {
		c := gitOut(t, dir, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit-tree", "-p", "main", "-m", text, "main^{tree}")
		gitOut(t, dir, "update-ref", "refs/heads/main", c)
		return c
	}
	merge := on("x\n\nReef-Request: " + id + "\nReef-Approved-By: x")
	s, err := store.OpenState(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Create(store.Request{ID: id, State: store.Queued}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(id, func(r *store.Request) error { r.Merge, r.Remote = merge, &store.RemoteGate{}; return nil }); err != nil {
		t.Fatal(err)
	}
	s.Close()
	saysHalfway(t, filepath.Join(state, "requests", id+".json"), true)
	repo, err := gitws.Open(t.Context(), dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := overtaken(t.Context(), repo, state, merge); err != nil {
		t.Error(err)
	}
	if err := overtaken(t.Context(), repo, state, on("a newer one")); err == nil || !strings.Contains(err.Error(), id+" is halfway here (applying)") {
		t.Error(err)
	}
	// In work here still, it refuses for main's newest too: what is done for it from now on would be lost. Once it has ended it doesn't.
	for _, c := range []struct {
		to      store.State
		refuses bool
	}{{store.Review, true}, {store.Rejected, false}} {
		x := filepath.Join(state, "requests", id+".json")
		was, err := os.ReadFile(x)
		if err != nil {
			t.Fatal(err)
		}
		now := strings.NewReplacer(`"state":"applying"`, `"state":"`+string(c.to)+`"`, `"`+merge+`"`, `""`).Replace(string(was))
		if now == string(was) {
			t.Fatalf("%s", was)
		}
		if err := os.WriteFile(x, []byte(now), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := overtaken(t.Context(), repo, state, merge); (err != nil) != c.refuses || c.refuses && !strings.Contains(err.Error(), "It would count as merged") {
			t.Errorf("%s: %v", c.to, err)
		}
		if err := os.WriteFile(x, was, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// On its way to the instances it refuses whatever main has, also stopped, until that has ended.
	for _, stop := range []*store.RolloutStop{nil, {Stop: rollout.Stop{Why: rollout.ByHand}}} {
		for end, refuses := range map[store.RolloutEnd]bool{"": true, store.RolloutDone: false} {
			s, err := store.OpenState(state)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Update(id, func(r *store.Request) error {
				r.Rollout = &store.Rollout{Tries: []store.RolloutTry{{Commit: merge}}, Stop: stop, End: end}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			s.Close()
			if err := overtaken(t.Context(), repo, state, merge); (err != nil) != refuses || refuses && !strings.Contains(err.Error(), id+" is on its way") {
				t.Errorf("stop %v, end %q: %v", stop, end, err)
			}
		}
	}
}

// The state folder is put back from a copy that was made while a change was on its way, and b has had a newer one since, which is
// halfway itself. Nothing shows the copy, so serve starts: the change goes no further, and b keeps what it has. Then catch-up
// refuses until the card is away, and the next change brings everybody on.
func TestAChangeOnItsWayInACopyTakesNobodyBack(t *testing.T) {
	p := newTrio(t, true)
	// The first change is for b alone, and each later one for c too.
	p.script("agent", "#!/bin/sh\ncat >/dev/null\nw=units/well/programs/main.st\ngrep -q edited $w && echo '(* edited *)' >> units/tank/programs/main.st\n"+
		"echo '(* edited *)' >> $w\necho '@cost 0.01'\n")
	a := p.restart("10m")
	old, _ := p.approve(a)
	waitFor(t, "b to run the change", 90*time.Second, func() bool { return p.onB() == 1 })
	p.ends(p.builder)
	state, request := p.e2e.state, filepath.Join(p.e2e.state, "requests", old+".json")
	if r := readRequest(t, request); !r.Rollout.Open() || r.Rollout.Stopped() {
		t.Fatalf("%+v: this isn't the case that it is for", r.Rollout)
	}
	copied(t, state, state+".copy")
	a = p.restart("2s")
	waitFor(t, "its end", 60*time.Second, func() bool { return !a.detail(old).Rollout.Open() })
	a = p.restart("10m")
	p.approve(a)
	waitFor(t, "b to run the newer one", 90*time.Second, func() bool { return p.onB() == 2 })
	if n := p.onC(); n != 0 {
		t.Fatalf("c has %d edits: this isn't the case that it is for", n)
	}
	p.ends(p.builder)

	moved(t, state, state+".live")
	copied(t, state+".copy", state)
	p.blinds()
	signed := func() string { return gitOut(t, p.server, "rev-parse", "refs/reef/go") }
	was := signed()
	a = p.restart("2s")
	stops := func(when string) {
		t.Helper()
		waitFor(t, "it to stop, "+when, 60*time.Second, func() bool {
			if n := p.onB(); n == 1 {
				t.Fatalf("%s: b was taken back to the older change", when)
			}
			return a.detail(old).Rollout.Stopped()
		})
		if s := a.detail(old).Rollout.Stop; s.Box != "b" || s.Why != rollout.NotSigned || !strings.Contains(s.Said, "which is newer and has this change") {
			t.Errorf("%s: %+v", when, s)
		}
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			if n := p.onB(); n == 1 || signed() != was {
				t.Fatalf("%s: b has %d edits, and the go-ahead is %s, was %s", when, n, signed(), was)
			}
		}
	}
	stops("at the start")
	p.again(a, old)
	stops("when it is let go on")
	p.ends(p.builder)

	said := p.catchesUp(false, "a\n")
	mv := mvLine.FindStringSubmatch(said)
	if mv == nil || !strings.Contains(said, old+" is on its way from one instance to the next here") || mv[1] != request {
		t.Fatalf("%s", said)
	}
	moved(t, mv[1], mv[2])
	p.catchesUp(true, "a\n")
	a = p.restart("2s")
	p.approve(a)
	waitFor(t, "the next change to be everywhere", 2*time.Minute, func() bool {
		if n := p.onB(); n == 1 {
			t.Fatal("b was taken back to the older change")
		}
		return p.onB() == 3 && p.onC() == 2
	})
}
