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

	"github.com/joyautomation/reef/internal/builder"
)

// A push that comes to Reef's own limit is tried again: the server has refused nothing, whatever it says of what
// broke off. The words of a server don't make a limit Reef's.
func TestReefsOwnLimitIsNoRefusal(t *testing.T) {
	t.Parallel()
	const rejected = "!\tabc:refs/heads/main\t[remote rejected] (unpacker error)"
	const ours = "Reef gives git at most 512 MB of memory"
	for name, c := range map[string]struct {
		says, prints string
		own          bool
	}{
		"git's own words":      {"fatal: Out of memory, malloc failed (tried to allocate 10 bytes)\nerror: remote unpack failed: eof before pack header\n" + rejected, "", true},
		"the server's words":   {"remote: this server is out of memory\nremote: fatal: Out of memory\n" + rejected, "", false},
		"a warning before it":  {"warning: suboptimal pack - out of memory\n" + rejected, "", false},
		"no thread":            {"error: cannot create async thread: Resource temporarily unavailable\nfatal: send-pack: unable to fork off sideband demultiplexer\n" + rejected, "", true},
		"no thread to pack":    {"fatal: unable to create thread: Resource temporarily unavailable\n" + rejected, "", true},
		"no mapped file":       {"fatal: mmap failed: Cannot allocate memory\n" + rejected, "", true},
		"no process":           {"error: cannot fork() for git-remote-https: Cannot allocate memory\n" + rejected, "", true},
		"no room to unpack":    {"fatal: inflateInit: out of memory (no message)\n" + rejected, "", true},
		"no library":           {"git-remote-https: error while loading shared libraries: libc.so.6: failed to map segment from shared object\n" + rejected, "", true},
		"a server that quotes": {"fatal: remote error: access denied: Out of memory", "", false},
		"a status of its own":  {"error: unable to parse remote unpack status: access denied: Cannot allocate memory", "", false},
		"a ref's status":       {"error: invalid ref status from remote: access denied: Out of memory", "", false},
		"its unpacker":         {"error: remote unpack failed: Out of memory\n" + rejected, "", false},
		"a server's error":     {"fatal: remote error: access denied\nfatal: Out of memory", "", false},
		"a server's status":    {"error: remote unpack failed: access denied\nfatal: Out of memory", "", false},
		"what git prints":      {"error: failed to push some refs", "!\tabc:refs/heads/main\t[remote rejected] (bad\nfatal: Out of memory)", false},
		"only what git prints": {"To https://git.example/x", "!\tabc:refs/heads/main\t[remote rejected] (bad\nfatal: Out of memory)", false},
	} {
		f := newFixture(t, nil)
		f.r.git = filepath.Join(t.TempDir(), "git")
		f.r.looked.Store(true) // the stand-in is for what comes after the look
		writeScript(t, f.r.git, "cat >&2 <<'END'\n"+c.says+"\nEND\ncat <<'END'\n"+c.prints+"\nEND\nexit 1\n")
		err := f.r.PushBranch(ctx, "r-20260101-0001", strings.Repeat("a", 40))
		var no *builder.RefusedError
		if err == nil || errors.As(err, &no) == c.own || strings.HasPrefix(err.Error(), ours) != c.own || strings.Contains(err.Error(), ours) != c.own {
			t.Errorf("%s: %T %v", name, err, err)
		}
	}
}

// A file that came to the limit on size is named as that, over https, where the limit is set. It is no refusal.
func TestAFileOverTheLimitIsNamed(t *testing.T) {
	t.Parallel()
	for scheme, want := range map[string]bool{"https": true, "file": false} {
		f := newFixture(t, nil)
		f.r.scheme = scheme
		f.r.git = filepath.Join(t.TempDir(), "git")
		f.r.looked.Store(true) // the stand-in is for what comes after the look
		writeScript(t, f.r.git, "echo 'error: git-http-push died of signal 25' >&2\nexit 1\n")
		err := f.r.PushBranch(ctx, "r-20260101-0001", strings.Repeat("a", 40))
		var no *builder.RefusedError
		if err == nil || errors.As(err, &no) || strings.HasPrefix(err.Error(), "Reef lets git write no file over 10 MB") != want {
			t.Errorf("%s: %T %v", scheme, err, err)
		}
	}
}

// A push for which this machine has no room is no refusal, though its words are those of one.
func TestAPushWithoutAFolderIsNoRefusal(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	f := newFixture(t, nil)
	if err := os.Chmod(f.r.cfg.Scratch, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(f.r.cfg.Scratch, 0o700) })
	err := f.r.PushBranch(ctx, "r-20260101-0001", strings.Repeat("a", 40))
	var no *builder.RefusedError
	var ge *gitErr
	if !errors.As(err, &ge) || errors.As(err, &no) || !ge.none || !strings.Contains(ge.text, "permission denied") {
		t.Errorf("%T %v", err, err)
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
	if err == nil || errors.As(err, &no) || !strings.HasPrefix(err.Error(), "Reef gives git at most 16 MB") {
		t.Errorf("%T %v", err, err)
	}
	f.r.fetch = fetchMemory
	if err := f.r.PushBranch(ctx, "r-20260101-0001", c); err != nil {
		t.Errorf("with the limit that Reef has: %v", err)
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
	f.r.looked.Store(true) // the stand-in is for what comes after the look
	up := filepath.Join(t.TempDir(), "up")
	writeScript(t, f.r.git, fmt.Sprintf("setsid sh -c 'echo > %s; sleep %d' &\nwhile [ ! -e %s ]; do sleep 0.01; done\necho '! [remote rejected] main' >&2\n",
		up, int(2*endGrace/time.Second)+1, up))
	err := f.r.PushBranch(ctx, "r-20260101-0001", strings.Repeat("a", 40))
	var ge *gitErr
	if !errors.As(err, &ge) || ge.code != -1 || !ge.none || !strings.Contains(ge.text, "[remote rejected]") {
		t.Errorf("%T %+v", err, err)
	}
}
