package remote

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/gitws"
)

// pipe is git on the server's repo with input.
func (g *goFixture) pipe(input string, args ...string) string {
	g.t.Helper()
	c := exec.Command("git", args...)
	c.Dir = g.remote
	c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	c.Stdin = strings.NewReader(input)
	out, err := c.Output()
	if err != nil {
		g.t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// goAheadOf puts a commit of a tree, as git mktree takes it, where the server's go-ahead is.
func (g *goFixture) goAheadOf(tree, message string) string {
	g.t.Helper()
	c := g.pipe(message, "commit-tree", g.pipe(tree, "mktree"), "-F", "-")
	g.server("update-ref", goRef, c)
	return c
}

// A look takes no more of a server's commit than a go-ahead has: whatever else is in it, it is none.
func TestALookIsBounded(t *testing.T) {
	g := newGoFixture(t, oneInstance)
	list := func(n int, line string) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, line+"\n", i)
		}
		return b.String()
	}
	blob := g.pipe("x", "hash-object", "-w", "--stdin")
	folder := g.pipe(list(100, "100644 blob "+blob+"\tf%d"), "mktree")
	g.r.most = 64 << 10
	for name, tree := range map[string]string{
		"many files":                list(3000, "100644 blob "+blob+"\tf%d"),
		"many folders, with files":  list(100, "040000 tree "+folder+"\td%d"),
		"an empty folder too":       "100644 blob " + blob + "\tgo.json\n100644 blob " + blob + "\tgo.sig\n040000 tree " + g.pipe("", "mktree") + "\tx\n",
		"a folder for a file":       "100644 blob " + blob + "\tgo.json\n040000 tree " + folder + "\tgo.sig\n",
		"two folders with the rest": list(2, "040000 tree "+folder+"\td%d"),
	} {
		c := g.goAheadOf(tree, "x")
		var was, is runtime.MemStats
		runtime.ReadMemStats(&was)
		at, rec, sig, err := g.r.fetchGoAhead(ctx)
		runtime.ReadMemStats(&is)
		if at != c || rec != nil || sig != nil && name != "a folder for a file" || err != nil {
			t.Errorf("%s: at %s, %d and %d bytes, %v", name, at, len(rec), len(sig), err)
		}
		if took := is.TotalAlloc - was.TotalAlloc; took > 800<<10 {
			t.Errorf("%s: the look took %d KB", name, took>>10)
		}
	}
}

// The git that reads from the server has a limit on its memory, in each thing that it does there. What a right
// server has is far below it, and the server's own side isn't held to it.
func TestTheGitThatReadsHasALimitOnMemory(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	dir := filepath.Join(t.TempDir(), "follow.git")
	if err := gitws.Init(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := gitws.OpenFollowing(ctx, dir, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	d, err := NewReader(g.r.cfg.URL, g.r.cfg.TokenFile, dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []*Remote{g.r, d.r} {
		r.look, r.fetch = 32<<10, 32<<10
	}
	if c := g.merge("f", "one"); g.r.PushMain(ctx, c) != nil {
		t.Fatal("not pushed")
	}
	// Main can be one that isn't here, with Reef's own below it.
	ours := g.at(mainRef)
	g.server("update-ref", mainRef, g.pipe("theirs", "commit-tree", ours+"^{tree}", "-p", ours, "-F", "-"))
	fetches := 0
	threads := func(argv, _ []string) {
		// A repo of its own is for what a server gave.
		all := strings.Join(argv, " ")
		if strings.Contains(all, " --git-dir=") && !strings.Contains(all, " init ") && !strings.Contains(all, "ulimit -S -d ") {
			t.Errorf("a git without a limit on its memory: %q", argv)
		}
		if slices.Contains(argv, "fetch") {
			if fetches++; !strings.Contains(strings.Join(argv, " "), " -c pack.threads=1 ") {
				t.Errorf("a fetch with a thread for each core: %q", argv)
			}
		}
	}
	g.r.trace, d.r.trace = threads, threads
	if at, rec, _, err := d.Look(ctx); err != nil || rec == nil || at != g.at(goRef) {
		t.Fatalf("a right go-ahead isn't read: %s %v", at, err)
	}
	if err := d.Fetch(ctx); err != nil {
		t.Fatalf("or fetched: %v", err)
	}
	if in, err := g.r.mainReached(ctx, ours, g.at(mainRef)); err != nil || !in {
		t.Fatalf("main holds Reef's own commit: %v %v", in, err)
	}
	const memory = "ut of memory"
	long := strings.Repeat("a", 64<<20)
	g.goAheadOf("", long)
	if _, _, _, err := d.Look(ctx); err == nil || !strings.Contains(err.Error(), memory) {
		t.Errorf("a look: %v", err)
	}
	if err := d.Fetch(ctx); err == nil || !strings.Contains(err.Error(), memory) || !strings.Contains(err.Error(), "at most 32 MB") {
		t.Errorf("a fetch: %v", err)
	}
	// And for main, by a builder that asks whether its own is there.
	tree := g.server("rev-parse", g.main+"^{tree}")
	g.server("update-ref", mainRef, g.pipe(long, "commit-tree", tree, "-p", g.main, "-F", "-"))
	_, err = g.r.mainReached(ctx, g.main, g.at(mainRef))
	var look *builder.LookError
	if !errors.As(err, &look) || look.Why != unfetched || !strings.Contains(look.Err.Error(), memory) {
		t.Errorf("a fetch of main: %+v", err)
	}
	if fetches != 6 {
		t.Errorf("%d fetches were looked at", fetches)
	}
}

// A server names as many refs as it likes.
func TestWhatTheServerNamesIsBounded(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, oneInstance)
	g.ok(g.r.CheckMain(ctx, g.main))
	var b strings.Builder
	for i := range 300 {
		fmt.Fprintf(&b, "create refs/x%d/%s %s\n", i, mainRef, g.main)
	}
	g.pipe(b.String(), "update-ref", "--stdin")
	var ran string
	g.r.trace = func(argv, _ []string) { ran = strings.Join(argv, " ") }
	if s, err := g.r.serverRefs(ctx); err != nil || s.main != g.main {
		t.Fatalf("%+v %v", s, err)
	}
	if !strings.Contains(ran, fmt.Sprintf("ulimit -S -d %d ", gitws.ReadMemory)) {
		t.Errorf("no limit on its memory: %s", ran)
	}
	g.r.trace = nil
	g.r.most = 4 << 10
	if s, err := g.r.serverRefs(ctx); err == nil || !strings.Contains(err.Error(), gitws.ErrTooMuch.Error()) || s != (refs{}) {
		t.Errorf("a cut answer was used: %+v %v", s, err)
	}
	var look *builder.LookError
	if _, err := g.r.Reached(ctx, g.main); !errors.As(err, &look) || look.Why != "Reef can't read what the git server answered" {
		t.Errorf("a look at what was reached: %+v", err)
	}
	if _, err := g.r.MainHolds(ctx, g.main); err == nil {
		t.Error("and for main alone")
	}
	if _, err := g.r.HeldHead(ctx, g.main); err == nil {
		t.Error("and at a start")
	}
}

// A push reads them too, all of them, before it sends anything.
func TestAPushHasALimitOnMemory(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	c := g.merge("f", "one")
	pushes := map[string]func() error{
		"of a branch":     func() error { return g.r.PushBranch(ctx, "r-20260101-0001", c) },
		"of a kept one":   func() error { return g.r.KeepBranch(ctx, "r-20260101-0002", c) },
		"that removes it": func() error { return g.r.DeleteBranch(ctx, "r-20260101-0002") },
		"that only asks":  func() error { return g.r.atomic(ctx, g.at(goRef)) },
		"of main":         func() error { return g.r.PushMain(ctx, c) },
	}
	order := []string{"of a branch", "of a kept one", "that removes it", "that only asks", "of main"}
	g.r.fetch = 32 << 10
	seen := 0
	g.r.trace = func(argv, env []string) {
		if slices.Contains(argv, "push") {
			if !slices.ContainsFunc(env, func(s string) bool {
				return strings.HasPrefix(s, "GIT_OBJECT_DIRECTORY="+filepath.Join(g.r.cfg.Scratch, "push-"))
			}) {
				t.Errorf("a push that could write to the system repo: %q", env)
			}
			if seen++; !strings.Contains(strings.Join(argv, " "), "ulimit -S -d 32768;") {
				t.Errorf("a push with no limit on its memory, or with one on the server's files: %q", argv)
			}
			if !strings.Contains(strings.Join(argv, " "), " -c pack.windowMemory=64m -c pack.deltaCacheSize=32m ") {
				t.Errorf("a push that packs with all the memory it may have: %q", argv)
			}
		}
	}
	for _, n := range order {
		if err := pushes[n](); err != nil {
			t.Errorf("a push %s: %v", n, err)
		}
	}
	if seen != len(order) {
		t.Errorf("%d pushes were looked at", seen)
	}
	// 40,000 refs, which take about 9 MB.
	var b strings.Builder
	b.WriteString("# pack-refs with: peeled fully-peeled sorted \n")
	for i := range 40_000 {
		fmt.Fprintf(&b, "%s refs/x/%05d\n", g.main, i)
	}
	if err := os.WriteFile(filepath.Join(g.remote, "packed-refs"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	g.r.trace = nil
	g.r.fetch = 6 << 10
	err := g.r.PushBranch(ctx, "r-20260101-0003", c)
	if err == nil || !strings.Contains(err.Error(), "ut of memory") || !strings.Contains(err.Error(), "at most 6 MB") {
		t.Errorf("too many refs: %v", err)
	}
	g.r.fetch = fetchMemory
	if err := pushes["of a branch"](); err != nil {
		t.Errorf("with the limit that Reef has: %v", err)
	}
}

// Git asks Reef for the token by a script, also a git under a limit that Reef couldn't start under.
func TestTheTokensScriptHasNoLimitOnMemory(t *testing.T) {
	t.Parallel()
	exe := filepath.Join(t.TempDir(), "exe")
	writeScript(t, exe, "echo \"$1 $(ulimit -S -d)\"\n")
	f := newFixture(t, func(c *Config) { c.Exe = exe })
	hard, err := exec.Command("sh", "-c", "ulimit -H -d").Output()
	if err != nil {
		t.Fatal(err)
	}
	sh, before, err := gitws.Limits(f.r.ask, 20<<10, 0)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(sh, append(before, "Password for x")...).CombinedOutput()
	if want := "git-askpass " + string(hard); err != nil || string(out) != want {
		t.Errorf("%q %v, want %q", out, err, want)
	}
	// So does the server's side, for one on this machine's disk.
	side := strings.Replace(strings.TrimPrefix(serverSide, "--upload-pack="), "git-upload-pack", "ulimit -S -d", 1)
	pushed := strings.Replace(strings.TrimPrefix(pushedSide, "--receive-pack="), "git-receive-pack", "ulimit -S -d", 1)
	for _, side := range []string{side, pushed} {
		if out, err := exec.Command(sh, "-c", before[1], "sh", "-c", side).Output(); err != nil || string(out) != string(hard) {
			t.Errorf("the server's side: %q %v, want %q", out, err, hard)
		}
	}
	if out, err := exec.Command(sh, "-c", before[1], "sh", "-c", "ulimit -S -d").Output(); err != nil || strings.TrimSpace(string(out)) != "20480" {
		t.Errorf("the limit isn't set: %q %v", out, err)
	}
}

// A git that couldn't be run says nothing of what it was asked, so its exit code is no answer.
func TestAGitThatDoesNotRunIsNoAnswer(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, oneInstance)
	fails := func(what string, memory int) {
		t.Helper()
		_, err := g.r.runLimited(ctx, memory, lookBlocks, "rev-parse", "HEAD")
		var ge *gitErr
		if !errors.As(err, &ge) || ge.code != -1 || unlessJunk(ctx, err) == nil {
			t.Errorf("%s: %+v", what, err)
		}
		// Whatever this machine says of it, the server has refused nothing.
		var no *builder.RefusedError
		if _, err := g.r.MainHolds(ctx, g.main); err == nil || errors.As(err, &no) {
			t.Errorf("%s, asked for main: %+v", what, err)
		}
		if err := g.r.PushBranch(ctx, "r-20260101-0001", g.main); err == nil || errors.As(err, &no) {
			t.Errorf("%s, for a push: %+v", what, err)
		}
	}
	look, fetch := g.r.look, g.r.fetch
	g.r.look, g.r.fetch = -5, -5
	fails("a limit that can't be set", -5)
	g.r.look, g.r.fetch = look, fetch
	g.r.git = filepath.Join(t.TempDir(), "none")
	fails("no git", g.r.look)
	if err := os.WriteFile(g.r.git, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fails("a git that can't be run", g.r.look)
}

// Only a git server on this machine's disk is told how to start its side: over https git warns of that in every
// message.
func TestTheServersSideIsForADiskOnly(t *testing.T) {
	t.Parallel()
	for url, want := range map[string]bool{"": true, "https://127.0.0.1:1/o/r": false} {
		f := newFixture(t, func(c *Config) {
			if url != "" {
				c.URL = url
			}
		})
		calls := map[string]func() error{
			"refs":   func() error { _, err := f.r.serverRefs(ctx); return err },
			"look":   func() error { _, _, _, err := f.r.fetchGoAhead(ctx); return err },
			"a push": func() error { return f.r.DeleteBranch(ctx, "r-20260101-0001") },
		}
		for what, call := range calls {
			told := false
			f.r.trace = func(argv, _ []string) {
				told = told || slices.Contains(argv, serverSide) || slices.Contains(argv, pushedSide)
			}
			err := call()
			if told != want || err != nil && strings.Contains(err.Error(), "warning:") {
				t.Errorf("%q, %s: told %v, %v", url, what, told, err)
			}
		}
	}
}

// A server's words come among git's errors, as many as it likes. They don't end git, and 64 KB of them are kept.
func TestGitsErrorsAreCut(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.r.git = filepath.Join(t.TempDir(), "git")
	f.r.looked.Store(true) // the stand-in is for what comes after the look
	for code, want := range map[int]int{0: 0, 7: maxErrors} {
		writeScript(t, f.r.git, fmt.Sprintf("head -c 20000000 /dev/zero | tr '\\0' e >&2 || exit 9\necho out\nexit %d\n", code))
		out, err := f.r.run(ctx, "x")
		var ge *gitErr
		if out != "out\n" || (err != nil) != (code != 0) {
			t.Errorf("exit %d: %q, %.200s", code, out, fmt.Sprint(err))
		}
		if errors.As(err, &ge) && (ge.code != code || strings.Count(ge.text, "e") != want) {
			t.Errorf("exit %d: exit %d with %d bytes", code, ge.code, len(ge.text))
		}
	}
}
