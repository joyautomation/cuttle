package remote

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
)

// A push that comes to Cuttle's own limit is tried again: the server has refused nothing, whatever it says of what
// broke off. The words of a server don't make a limit Cuttle's.
func TestCuttlesOwnLimitIsNoRefusal(t *testing.T) {
	t.Parallel()
	const rejected = "!\tabc:refs/heads/main\t[remote rejected] (unpacker error)"
	const ours = "Cuttle gives git at most 512 MB of memory"
	for name, c := range map[string]struct {
		says string
		own  bool
	}{
		"git's own words":     {"fatal: Out of memory, malloc failed (tried to allocate 10 bytes)\nerror: remote unpack failed: eof before pack header\n" + rejected, true},
		"the server's words":  {"remote: this server is out of memory\nremote: fatal: Out of memory\n" + rejected, false},
		"a warning before it": {"warning: suboptimal pack - out of memory\n" + rejected, false},
	} {
		f := newFixture(t, nil)
		f.r.git = filepath.Join(t.TempDir(), "git")
		writeScript(t, f.r.git, "cat >&2 <<'END'\n"+c.says+"\nEND\nexit 1\n")
		err := f.r.PushBranch(ctx, "r-20260101-0001", strings.Repeat("a", 40))
		var no *builder.RefusedError
		if err == nil || errors.As(err, &no) == c.own || strings.HasPrefix(err.Error(), ours) != c.own || strings.Contains(err.Error(), ours) != c.own {
			t.Errorf("%s: %T %v", name, err, err)
		}
	}
}

// With a limit that is too low for the push, the server is on this machine's disk and takes it for broken.
func TestAPushThatIsTooLargeIsNoRefusal(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	work := t.TempDir()
	git(t, work, "init", "-q", "-b", "x")
	if err := os.WriteFile(filepath.Join(work, "a"), bytes.Repeat([]byte("0123456789abcdef"), 2<<20), 0o600); err != nil { // 32 MB
		t.Fatal(err)
	}
	git(t, work, "add", "a")
	git(t, work, "commit", "-q", "-m", "large")
	git(t, work, "push", "-q", f.sys, "HEAD:refs/heads/large")
	c := git(t, work, "rev-parse", "HEAD")
	f.r.fetch = 16 << 10
	err := f.r.PushBranch(ctx, "r-20260101-0001", c)
	var no *builder.RefusedError
	if err == nil || errors.As(err, &no) || !strings.HasPrefix(err.Error(), "Cuttle gives git at most 16 MB") {
		t.Errorf("%T %v", err, err)
	}
	f.r.fetch = fetchMemory
	if err := f.r.PushBranch(ctx, "r-20260101-0001", c); err != nil {
		t.Errorf("with the limit that Cuttle has: %v", err)
	}
}

// A git that ended well while something that it left behind holds its output has no exit code. What it said is no
// refusal then: the push may have landed.
func TestAGitWithoutAnExitCodeIsNoRefusal(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("no setsid here")
	}
	f := newFixture(t, nil)
	f.r.git = filepath.Join(t.TempDir(), "git")
	up := filepath.Join(t.TempDir(), "up")
	writeScript(t, f.r.git, fmt.Sprintf("setsid sh -c 'echo > %s; sleep %d' &\nwhile [ ! -e %s ]; do sleep 0.01; done\necho '! [remote rejected] main' >&2\n",
		up, int(2*endGrace/time.Second)+1, up))
	err := f.r.PushBranch(ctx, "r-20260101-0001", strings.Repeat("a", 40))
	var ge *gitErr
	if !errors.As(err, &ge) || ge.code != -1 || !ge.none || !strings.Contains(ge.text, "[remote rejected]") {
		t.Errorf("%T %+v", err, err)
	}
}
