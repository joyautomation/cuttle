package gitws

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// allocated is how much memory f takes here, not in the git that it starts.
func allocated(f func()) uint64 {
	var was, is runtime.MemStats
	runtime.ReadMemStats(&was)
	f()
	runtime.ReadMemStats(&is)
	return is.TotalAlloc - was.TotalAlloc
}

func TestOutput(t *testing.T) {
	for _, c := range []struct {
		n, most    int
		drop       bool
		kept       int
		over, ends bool
	}{
		{5000, 0, false, 5000, false, false},
		{99, 100, false, 99, false, false},
		{100, 100, false, 100, false, false},
		{101, 100, false, 100, true, true},
		{100, 100, true, 100, false, false},
		{5000, 100, true, 100, true, false},
	} {
		o := Output{Most: c.most, Drop: c.drop}
		cmd := exec.Command("sh", "-c", fmt.Sprintf("head -c %d /dev/zero", c.n))
		cmd.Stdout = &o
		err := cmd.Run()
		if o.Len() != c.kept || o.Over != c.over || (err != nil) != c.ends || o.Cut != c.ends {
			t.Errorf("%+v: %d bytes, over %v, cut %v, %v", c, o.Len(), o.Over, o.Cut, err)
		}
	}
	// One that never ends is ended.
	o := Output{Most: 100}
	cmd := exec.Command("sh", "-c", "exec cat /dev/zero")
	cmd.Stdout = &o
	if err := cmd.Run(); err == nil || !o.Over {
		t.Errorf("%v, over %v", err, o.Over)
	}
	broken := Output{Most: 100}
	if _, err := broken.ReadFrom(io.MultiReader(strings.NewReader("x"), errReader{})); err == nil || !broken.Cut || broken.Over {
		t.Errorf("a read that broke: %v %+v", err, broken)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("broken") }

// raw makes a commit of a tree as git mktree takes it, which holds what no Cuttle makes.
func raw(t *testing.T, r *Repo, tree string, message string) string {
	t.Helper()
	id, err := r.run(ctx, nil, []byte(tree), "mktree", "--missing")
	if err != nil {
		t.Fatal(err)
	}
	c, err := r.run(ctx, nil, []byte(message), "commit-tree", strings.TrimSpace(string(id)), "-F", "-")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(c))
}

// A commit that a git server gave can hold anything. A go-ahead is two small files at its top, and for
// anything else no more is read than it takes to see that.
func TestReadGoAheadReadsNoMoreThanItsFiles(t *testing.T) {
	r, _ := newRepo(t, map[string]string{"system.yaml": "v1\n"})
	blob := func(n int) string {
		data := []byte(strings.Repeat("x", n))
		id := r.blobID(data)
		if err := r.writeBlob(ctx, data, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	small := blob(5)
	list := func(n int, line string) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, line+"\n", i)
		}
		return b.String()
	}
	sub, err := r.run(ctx, nil, []byte(list(100, "100644 blob "+small+"\tf%d")), "mktree")
	if err != nil {
		t.Fatal(err)
	}
	folder := strings.TrimSpace(string(sub))
	none, err := r.run(ctx, nil, nil, "mktree")
	if err != nil {
		t.Fatal(err)
	}
	empty := "040000 tree " + strings.TrimSpace(string(none)) + "\tx\n"
	const rec, sig = "100644 blob %s\tgo.json\n", "100644 blob %s\tgo.sig\n"
	two := fmt.Sprintf(rec+sig, small, small)
	for name, c := range map[string]struct {
		tree string
		ok   bool
	}{
		"the two files":            {two, true},
		"the largest that may be":  {fmt.Sprintf(rec+sig, blob(256<<10), blob(128)), true},
		"a record that is larger":  {fmt.Sprintf(rec+sig, blob(256<<10+1), small), false},
		"a signature too large":    {fmt.Sprintf(rec+sig, small, blob(129)), false},
		"a third file":             {two + "100644 blob " + small + "\tx\n", false},
		"an empty folder too":      {two + empty, false},
		"one file":                 {fmt.Sprintf(rec, small), false},
		"one file twice":           {fmt.Sprintf(rec+rec, small, small), false},
		"another name":             {fmt.Sprintf(rec, small) + "100644 blob " + small + "\tx\n", false},
		"one that can be run":      {fmt.Sprintf(rec, small) + "100755 blob " + small + "\tgo.sig\n", false},
		"a folder of its name":     {fmt.Sprintf(rec, small) + "040000 tree " + folder + "\tgo.sig\n", false},
		"many files":               {list(3000, "100644 blob "+small+"\tf%d"), false},
		"many folders, with files": {list(100, "040000 tree "+folder+"\td%d"), false},
	} {
		commit := raw(t, r, c.tree, "x")
		var got, sig []byte
		var err error
		took := allocated(func() { got, sig, err = r.ReadGoAhead(ctx, commit) })
		if c.ok && (err != nil || len(got) == 0 || len(sig) == 0) || !c.ok && (!errors.Is(err, errNotGoAhead) || got != nil || sig != nil) {
			t.Errorf("%s: %d and %d bytes, %v", name, len(got), len(sig), err)
		}
		if !c.ok && took > 300<<10 {
			t.Errorf("%s: it took %d KB", name, took>>10)
		}
	}
}

// A shell that can't set the limits doesn't run git, and says so by a code of its own.
func TestLimitsThatCannotBeSet(t *testing.T) {
	for _, c := range []struct{ memory, code int }{{ReadMemory, 1}, {-5, NotRun}} {
		name, before, err := Limits("false", c.memory, 0)
		if err != nil {
			t.Fatal(err)
		}
		var ee *exec.ExitError
		if err := exec.Command(name, before...).Run(); !errors.As(err, &ee) || ee.ExitCode() != c.code {
			t.Errorf("%d KB: %v, want code %d", c.memory, err, c.code)
		}
	}
}

// What git itself needs to read a server's commit has a limit too. A right one is far below it.
func TestAGitThatReadsAServersCommitHasALimitOnMemory(t *testing.T) {
	r, c1 := newRepo(t, map[string]string{"system.yaml": "v1\n"})
	good, err := r.WriteGoAhead(ctx, []byte("rec\n"), []byte("sig\n"), []string{c1})
	if err != nil {
		t.Fatal(err)
	}
	r.readMemory = -5
	if _, _, err := r.ReadGoAhead(ctx, good); !errors.Is(err, ErrNotRun) {
		t.Errorf("a limit that can't be set: %v", err)
	}
	r.readMemory = 32 << 10
	big := raw(t, r, "", strings.Repeat("a", 64<<20))
	fetched := func(c string) (string, error) {
		if _, err := r.run(ctx, nil, nil, "update-ref", "--no-deref", Incoming, c); err != nil {
			t.Fatal(err)
		}
		return r.Fetched(ctx)
	}
	if _, _, err := r.ReadGoAhead(ctx, good); err != nil {
		t.Errorf("a right one: %v", err)
	}
	if p, err := r.Parents(ctx, good); err != nil || len(p) != 1 || p[0] != c1 {
		t.Errorf("its parents: %v %v", p, err)
	}
	if c, err := fetched(good); err != nil || c != good {
		t.Errorf("it is fetched: %s %v", c, err)
	}
	if _, _, err := r.ReadGoAhead(ctx, big); err == nil || !strings.Contains(err.Error(), "emory") {
		t.Errorf("one of 64 MB is read: %v", err)
	}
	if _, err := r.Parents(ctx, big); err == nil || !strings.Contains(err.Error(), "emory") {
		t.Errorf("and its parents: %v", err)
	}
	if _, err := r.runFew(ctx, 10, "rev-parse", "HEAD"); !errors.Is(err, ErrTooMuch) {
		t.Errorf("more than is taken: %v", err)
	}
}

// Of the parents no more are read than a go-ahead of the largest size can have.
func TestParentsAreBounded(t *testing.T) {
	r, c1 := newRepo(t, map[string]string{"system.yaml": "v1\n"})
	with := func(n int) string {
		tree, err := r.treeOf(ctx, c1)
		if err != nil {
			t.Fatal(err)
		}
		// git commit-tree leaves out a parent that comes twice, and git reads one that has it.
		data := "tree " + tree + "\n" + strings.Repeat("parent "+c1+"\n", n) + "author t <t@t> 1 +0000\ncommitter t <t@t> 1 +0000\n\nx\n"
		out, err := r.run(ctx, nil, []byte(data), "hash-object", "-w", "-t", "commit", "--literally", "--stdin")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if p, err := r.Parents(ctx, with(2000)); err != nil || len(p) != 2000 {
		t.Errorf("2000 parents: %d, %v", len(p), err)
	}
	if p, err := r.Parents(ctx, with(10000)); !errors.Is(err, ErrTooMuch) {
		t.Errorf("10000 parents: %d, %v", len(p), err)
	}
}

// Git reads the path as it is, whatever is in it.
func TestQuotePath(t *testing.T) {
	src, c := newRepo(t, assign("a"))
	for _, name := range []string{"plain", "a b:c", `q"b\s`, "é\u00a0", "\x01\x7f\n", "\xff"} {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(src.dir, "objects"), filepath.Join(dir, "objects")); err != nil {
			t.Fatal(err)
		}
		r, _ := newRepo(t, assign("b"))
		if _, err := r.run(ctx, []string{"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + QuotePath(filepath.Join(dir, "objects"))}, nil, "cat-file", "-e", c); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
}

// This machine holds git to its limit. A git that takes more than it may, as one does where the limit isn't held, is
// told.
func TestLimitsHold(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if !LimitsHold(ctx, git) {
		t.Error("the limit on memory isn't held here")
	}
	free := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(free, []byte("#!/bin/sh\n"+LiftMemory+"\nexec "+git+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if LimitsHold(ctx, free) {
		t.Error("a git with no limit isn't told")
	}
	if LimitsHold(ctx, "/bin/false") {
		t.Error("a git that fails anyway counts as one that is held")
	}
	over, cancel := context.WithCancel(ctx)
	cancel()
	if !LimitsHold(over, git) {
		t.Error("the end of Cuttle is taken for a machine without limits")
	}
}

// A git under limits is the process that Cuttle started, and not a child of it: so it leads the group that is ended with it.
func TestAGitUnderLimitsIsTheProcessItself(t *testing.T) {
	script := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(script, []byte("echo $$ $1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	name, args, err := Limits("sh", ReadMemory, 100)
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(name, append(args, script, "x")...)
	out, err := c.Output()
	if err != nil || string(out) != fmt.Sprintf("%d x\n", c.Process.Pid) {
		t.Errorf("%q %v, want the process %d", out, err, c.Process.Pid)
	}
}

// More errors than are kept don't end git.
func TestGitsErrorsAreCut(t *testing.T) {
	r, _ := newRepo(t, map[string]string{"system.yaml": "x"})
	r.git = filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(r.git, []byte("#!/bin/sh\nhead -c 1000000 /dev/zero | tr '\\0' e >&2 || exit 9\necho out\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := r.runFew(ctx, 100, "x")
	var ge *gitError
	if !errors.As(err, &ge) || ge.code != 7 || len(ge.stderr) != 100 || string(out) != "out\n" {
		t.Errorf("%q %.200v", out, err)
	}
}
