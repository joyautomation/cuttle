package main

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/goahead"
	"github.com/joyautomation/cuttle/internal/store"
)

// A built cuttle serve with a signing key and a file:// git server, killed at every step
// of the push of main and started again. Each time the change is applied, main and its
// go-ahead are on the server together, a go-ahead that was saved is the one that lands,
// and no number is given out twice. At the end the private key is nowhere but in its file.
func TestServeKilledAtEachStepOfASignedPush(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}, {name: b}]\nassign: [{unit: lift, on: a}]\nroles: [{role: builder, on: a}]\n")
	e.script("naut", servingNaut(t))
	remoteDir := filepath.Join(e.tmp, "remote.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", remoteDir).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	gitOut(t, e.repo, "push", "-q", remoteDir, "main:main")

	// at names a step: a git of serve's whose arguments hold it, or a hook of the server's,
	// waits there for as long as the file is there, and says so in held.
	at, held := filepath.Join(e.tmp, "at"), filepath.Join(e.tmp, "held")
	wait := fmt.Sprintf(`: > %q; while [ -e %q ]; do sleep 0.1; done`, held, at)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(e.tmp, "gitbin")
	os.Mkdir(gitDir, 0o755)
	os.WriteFile(filepath.Join(gitDir, "git"), []byte(fmt.Sprintf("#!/bin/sh\nif [ -e %q ]; then p=$(cat %q); case \"$*\" in *\"$p\"*) %s;; esac; fi\nexec %q \"$@\"\n", at, at, wait, git)), 0o755)
	for _, h := range []string{"pre-receive", "post-receive"} {
		os.WriteFile(filepath.Join(remoteDir, "hooks", h), []byte(fmt.Sprintf(
			"#!/bin/sh\n[ -e %q ] && [ \"$(cat %q)\" = %s ] || exit 0\nwhile read o n r; do [ \"$r\" = refs/heads/main ] && { %s; }; done\nexit 0\n", at, at, h, wait)), 0o755)
	}

	keyDir := filepath.Join(e.tmp, "keys")
	os.Mkdir(keyDir, 0o700)
	keyFile := filepath.Join(keyDir, "a")
	if out, err := exec.Command(e.cuttle, "builder-key", "new", "--name", "a", "--out", keyFile).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	pub, err := goahead.ReadPublic(keyFile + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := goahead.NewKeys(pub)
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(e.tmp, "remote.token")
	if err := os.WriteFile(tokenFile, []byte(e2eToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := e.script("agent", "#!/bin/sh\ncat >/dev/null\ndate +%s%N >> units/lift/NOTES.md\necho '@cost 0.01'\n")
	var logs, cards bytes.Buffer
	up := func() *proc {
		e.session = nil // a new port each time
		return e.serve([]string{"CUTTLE_DEV_UNSAFE=1", "PATH=" + gitDir + ":" + os.Getenv("PATH")}, "--fake-agent", script,
			"--remote", "file://"+remoteDir, "--remote-token-file", tokenFile, "--remote-no-ci", "--signing-key", keyFile)
	}
	srv := up()
	const goRef = "refs/cuttle/go"
	ref := func(dir, name string) string { return gitOut(t, dir, "for-each-ref", "--format=%(objectname)", name) }
	read := func(dir, oid string) goahead.Record {
		t.Helper()
		rec, err := exec.Command("git", "--git-dir", dir, "cat-file", "blob", oid+":go.json").Output()
		if err != nil {
			t.Fatal(err)
		}
		sig, err := exec.Command("git", "--git-dir", dir, "cat-file", "blob", oid+":go.sig").Output()
		if err != nil {
			t.Fatal(err)
		}
		r, err := keys.Open(rec, sig)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	together := func(when string) goahead.Record {
		t.Helper()
		main, tip := ref(remoteDir, "refs/heads/main"), ref(remoteDir, goRef)
		if tip == "" {
			t.Fatalf("%s: no go-ahead on the server\n%s", when, srv.out.String())
		}
		r := read(remoteDir, tip)
		for _, n := range []string{"a", "b"} {
			if i, _ := r.For(n); i.Commit != main {
				t.Errorf("%s: %s may run %s, main is %s", when, n, i.Commit, main)
			}
		}
		return r
	}
	if r := together("at the start"); r.Number != 1 {
		t.Errorf("the first go-ahead: %+v", r)
	}

	var c *client
	var d api.Detail
	until := func(id, what string, ok func(api.Detail) bool) {
		t.Helper()
		waitFor(t, id+" "+what, 90*time.Second, func() bool {
			d = c.detail(id)
			b, _ := json.Marshal(d)
			cards.Write(b)
			return ok(d)
		})
	}
	made := map[uint64]string{}
	for i, step := range []struct {
		at      string
		saved   bool // the go-ahead is saved: that very one must land
		arrived bool // the server has it
	}{
		{"", true, true}, // no kill
		{"update-ref --no-deref refs/cuttle/pending", false, false},
		{"--no-follow-tags --atomic --force-with-lease=" + goRef, true, false}, // not the dry run before it
		{"pre-receive", true, false},
		{"post-receive", true, true},
		{"update-ref --no-deref " + goRef, true, true},
		{"update-ref --no-deref -d refs/cuttle/pending", true, true},
	} {
		before := ref(remoteDir, "refs/heads/main")
		var id string
		c, id = e.fileRequestText(fmt.Sprintf("edit %d", i))
		until(id, "in review", func(d api.Detail) bool { return d.State == store.Review })
		if step.at != "" {
			if err := os.WriteFile(at, []byte(step.at), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if st, b := c.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json",
			strings.NewReader(fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q}`, d.Round, d.Commit, d.Tree))); st != 200 {
			t.Fatalf("approve %s: %d %s", id, st, b)
		}
		pending := ""
		if step.at != "" {
			waitFor(t, "a stop at "+step.at, 90*time.Second, func() bool { _, err := os.Stat(held); return err == nil })
			syscall.Kill(-srv.cmd.Process.Pid, syscall.SIGKILL) // with its git and the hook
			<-srv.done
			logs.WriteString(srv.out.String())
			together("killed at " + step.at)
			if moved := ref(remoteDir, "refs/heads/main") != before; moved != step.arrived {
				t.Errorf("killed at %s: main on the server moved: %v", step.at, moved)
			}
			pending = ref(e.repo, "refs/cuttle/pending")
			if (pending != "") != step.saved {
				t.Errorf("killed at %s: saved %q", step.at, pending)
			}
			os.Remove(at)
			os.Remove(held)
			srv = up()
			c, _ = e.fileRequestText("only to sign in again")
		}
		until(id, "applied", func(d api.Detail) bool { return d.State == store.Applied || d.State == store.ApplyFailed })
		if d.State != store.Applied || !d.Remote.MainPushed || ref(remoteDir, "refs/heads/main") != d.Merge {
			t.Fatalf("after %q: %s %+v\n%s", step.at, d.State, d.Remote, srv.out.String())
		}
		r := together("after " + step.at)
		tip := ref(remoteDir, goRef)
		if pending != "" && tip != pending {
			t.Errorf("after %s: the server has %s, not the saved %s", step.at, tip, pending)
		}
		if was := made[r.Number]; was != "" {
			t.Errorf("after %q: number %d was given out before", step.at, r.Number)
		}
		made[r.Number] = tip
	}
	syscall.Kill(-srv.cmd.Process.Pid, syscall.SIGTERM)
	<-srv.done
	logs.WriteString(srv.out.String())

	// The private key is in its file, and nowhere else.
	var kf struct{ Private string }
	b, err := os.ReadFile(keyFile)
	if err != nil || json.Unmarshal(b, &kf) != nil {
		t.Fatal("the key file can't be read")
	}
	seed, err := base64.StdEncoding.DecodeString(kf.Private)
	if err != nil || len(seed) != 32 {
		t.Fatal("no key in the key file")
	}
	forms := [][]byte{seed, []byte(hex.EncodeToString(seed)), []byte(kf.Private[:42]), []byte(base64.URLEncoding.EncodeToString(seed)[:42])}
	clean := func(where string, data []byte) {
		for _, f := range forms {
			if bytes.Contains(data, f) {
				t.Errorf("the private key is in %s", where)
			}
		}
	}
	clean("the log", logs.Bytes())
	clean("a card", cards.Bytes())
	for _, dir := range []string{e.repo, remoteDir} {
		out, err := exec.Command("git", "--git-dir", dir, "cat-file", "--batch-all-objects", "--batch").Output()
		if err != nil {
			t.Fatal(err)
		}
		clean("the objects of "+dir, out)
	}
	n := 0
	for _, dir := range []string{e.state, e.repo, remoteDir} {
		err := filepath.WalkDir(dir, func(p string, x fs.DirEntry, err error) error {
			if err != nil || !x.Type().IsRegular() {
				return nil
			}
			if data, err := os.ReadFile(p); err == nil {
				n++
				clean(p, data)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if n < 50 {
		t.Errorf("only %d files were looked at", n)
	}
}

// serve without the key that it had runs the units and holds main back, in its own words.
func TestServeWithoutTheKeyItHad(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}, {name: b}]\nassign: [{unit: lift, on: a}]\nroles: [{role: builder, on: a}]\n")
	e.script("naut", servingNaut(t))
	remoteDir := filepath.Join(e.tmp, "remote.git")
	gitOut(t, e.repo, "clone", "-q", "--bare", e.repo, remoteDir)
	keyFile, tokenFile := filepath.Join(e.tmp, "a.key"), filepath.Join(e.tmp, "remote.token")
	if out, err := exec.Command(e.cuttle, "builder-key", "new", "--name", "a", "--out", keyFile).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	os.WriteFile(tokenFile, []byte(e2eToken+"\n"), 0o600)
	script := e.script("agent", "#!/bin/sh\ncat >/dev/null\ndate +%s%N >> units/lift/NOTES.md\necho '@cost 0.01'\n")
	up := func(more ...string) *proc {
		e.session = nil
		return e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, append([]string{"--fake-agent", script,
			"--remote", "file://" + remoteDir, "--remote-token-file", tokenFile, "--remote-no-ci"}, more...)...)
	}
	srv := up("--signing-key", keyFile)
	tip := func() string { return gitOut(t, remoteDir, "for-each-ref", "--format=%(objectname) %(refname)") }
	before := tip()
	if !strings.Contains(before, "refs/cuttle/go") {
		t.Fatalf("no go-ahead: %s\n%s", before, srv.out.String())
	}
	syscall.Kill(-srv.cmd.Process.Pid, syscall.SIGTERM)
	<-srv.done

	srv = up()
	const says = "Start it with the key again"
	if !strings.Contains(srv.out.String(), says) {
		t.Errorf("no warning:\n%s", srv.out.String())
	}
	c, id := e.fileRequestText("edit")
	var d api.Detail
	waitFor(t, "in review", 90*time.Second, func() bool { d = c.detail(id); return d.State == store.Review })
	if st, b := c.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json",
		strings.NewReader(fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q}`, d.Round, d.Commit, d.Tree))); st != 200 {
		t.Fatalf("approve: %d %s", st, b)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the request: %s, %+v, %+v", d.State, d.Flags, d.Remote)
		}
	})
	waitFor(t, "back in review", 40*time.Second, func() bool {
		d = c.detail(id)
		return d.State == store.Review && d.Remote != nil && strings.Contains(d.Remote.Detail, says)
	})
	if got := tip(); got != before {
		t.Errorf("something was pushed:\n%s\n%s", before, got)
	}
}

// The machine was restored from an older copy, and a revert waits: its card has no command,
// which would put the older main over the newer approved one.
func TestARestoredMachinesCardForcesNothing(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
	e.script("naut", servingNaut(t))
	remoteDir := filepath.Join(e.tmp, "remote.git")
	gitOut(t, e.repo, "clone", "-q", "--bare", e.repo, remoteDir)
	keyFile, tokenFile := filepath.Join(e.tmp, "a.key"), filepath.Join(e.tmp, "remote.token")
	if out, err := exec.Command(e.cuttle, "builder-key", "new", "--name", "a", "--out", keyFile).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	os.WriteFile(tokenFile, []byte(e2eToken+"\n"), 0o600)
	srv := e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", e.script("agent", agentEdits),
		"--remote", "file://"+remoteDir, "--remote-token-file", tokenFile, "--remote-no-ci", "--signing-key", keyFile)
	c, bad := e.fileRequestText("make the lift faster")
	var d api.Detail
	until := func(id, what string, ok func() bool) {
		t.Helper()
		waitFor(t, id+" "+what, 60*time.Second, func() bool { d = c.detail(id); return ok() })
	}
	review := func() bool { return d.State == store.Review }
	post := func(path, body string) []byte {
		t.Helper()
		st, b := c.do("POST", "/_cuttle/api/requests/"+path, "application/json", strings.NewReader(body))
		if st/100 != 2 {
			t.Fatalf("%s: %d %s", path, st, b)
		}
		return b
	}
	approve := func(id string) {
		t.Helper()
		until(id, "in review", review)
		post(id+"/approve", fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q}`, d.Round, d.Commit, d.Tree))
	}
	approve(bad)
	until(bad, "applied", func() bool { return d.State == store.Applied })
	var made api.CreateResponse
	if err := json.Unmarshal(post(bad+"/revert", "{}"), &made); err != nil {
		t.Fatal(err)
	}
	until(made.ID, "in review", review)

	// What the server has from after the copy: a newer main, and its go-ahead by this key.
	key, err := goahead.ReadPrivate(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(e.tmp, "wt")
	inWT := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", wt, "-c", "user.name=x", "-c", "user.email=x@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	put := func(ref string, files map[string][]byte) string {
		t.Helper()
		for n, b := range files {
			if err := os.WriteFile(filepath.Join(wt, n), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		inWT("add", "-A")
		inWT("commit", "-q", "-m", "x")
		inWT("push", "-q", "-f", "origin", "HEAD:"+ref)
		return inWT("rev-parse", "HEAD")
	}
	os.Mkdir(wt, 0o755)
	inWT("clone", "-q", remoteDir, ".")
	newer := put("refs/heads/main", map[string][]byte{"newer.txt": []byte("x\n")})
	rec, sig, err := key.Sign(goahead.Record{Term: 1, Number: 40, At: "2026-01-02T03:04:05Z", Complete: true,
		Instances: []goahead.Instance{{Name: "a", Commit: newer, Files: strings.Repeat("0", 64)}}})
	if err != nil {
		t.Fatal(err)
	}
	inWT("checkout", "-q", "--orphan", "go")
	inWT("rm", "-rfq", ".")
	put("refs/cuttle/go", map[string][]byte{"go.json": rec, "go.sig": sig})

	approve(made.ID)
	until(made.ID, "waits", func() bool { return d.Remote != nil && d.Remote.Trouble != "" })
	for range 3 { // and at the tries after it
		if d.State != store.Approved || d.Remote.Trouble != store.TroubleRefused || d.GitFix != "" || d.Remote.Theirs != "" ||
			!strings.Contains(d.Remote.Detail, "this Cuttle's own key") {
			t.Fatalf("%s %+v, commands %q\n%s", d.State, d.Remote, d.GitFix, srv.out.String())
		}
		time.Sleep(time.Second)
		d = c.detail(made.ID)
	}
	if got := gitOut(t, remoteDir, "rev-parse", "refs/heads/main"); got != newer {
		t.Errorf("main on the server is %s", got)
	}
}

// Several instances and a server that takes no go-aheads: serve says so and ends.
func TestServeRefusesAServerWithoutGoAheads(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}, {name: b}]\nassign: [{unit: lift, on: a}]\nroles: [{role: builder, on: a}]\n")
	remoteDir := filepath.Join(e.tmp, "remote.git")
	gitOut(t, e.repo, "clone", "-q", "--bare", e.repo, remoteDir)
	gitOut(t, remoteDir, "config", "receive.advertiseAtomic", "false")
	keyFile, tokenFile := filepath.Join(e.tmp, "a.key"), filepath.Join(e.tmp, "remote.token")
	if out, err := exec.Command(e.cuttle, "builder-key", "new", "--name", "a", "--out", keyFile).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	os.WriteFile(tokenFile, []byte(e2eToken+"\n"), 0o600)
	srv := start(t, "serve", []string{"CUTTLE_INSTANCE=a", "CUTTLE_TOKEN=" + e.frontToken}, e.cuttle, "serve", "--repo", e.repo, "--state", e.state,
		"--addr", fmt.Sprintf("127.0.0.1:%d", freePort(t)), "--naut", e.naut, "--remote", "file://"+remoteDir, "--remote-token-file", tokenFile, "--remote-no-ci", "--signing-key", keyFile)
	select {
	case <-srv.done:
	case <-time.After(60 * time.Second):
		t.Fatal("serve goes on")
	}
	if out := srv.out.String(); srv.cmd.ProcessState.ExitCode() != 1 || !strings.Contains(out, "no atomic push") || !strings.Contains(out, "several instances") {
		t.Errorf("%v\n%s", srv.cmd.ProcessState, out)
	}
}
