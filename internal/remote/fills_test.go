package remote

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/builder"
)

const endedBy = "Reef ended this push: git may write 64 MB in all"

// A git that writes more than a push may in all is ended, however small its files are, and whatever the server said
// until then is no answer.
func TestAPushThatFillsTheDiskIsEnded(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		writes string
		most   bool
	}{
		"large files":      {`for i in 1 2 3 4 5 6 7 8 9; do truncate -s 8M "$GIT_OBJECT_DIRECTORY/$i"; done`, true},
		"many small files": {`seq 1 17000 | split -a 4 -l 1 - "$GIT_OBJECT_DIRECTORY/pack/x"`, true},
		"less than that":   {`for i in 1 2 3 4 5 6 7; do truncate -s 8M "$GIT_OBJECT_DIRECTORY/$i"; done`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, nil)
			f.r.pushLook = 50 * time.Millisecond
			f.r.cfg.GitTimeout = time.Minute
			f.r.git = filepath.Join(t.TempDir(), "git")
			f.r.looked.Store(true) // the stand-in is for what comes after the look
			wait, mark := "sleep 1", "REEF_MARK="+t.TempDir()
			if c.most {
				wait = "sleep 300"
			}
			writeScript(t, f.r.git, "export "+mark+"\necho '!\tx:refs/heads/x\t[remote rejected] (permission denied)'\n"+c.writes+"\n"+wait+"\nexit 1\n")
			start := time.Now()
			err := f.r.PushBranch(ctx, "r-20260101-0001", strings.Repeat("a", 40))
			var no *builder.RefusedError
			if err == nil || errors.As(err, &no) == c.most || strings.HasPrefix(err.Error(), endedBy) != c.most {
				t.Errorf("%T %v", err, err)
			}
			var ge *gitErr
			if c.most && (!errors.As(err, &ge) || ge.code != -1 || !ge.own || strings.Contains(ge.text, "rejected")) {
				t.Errorf("%+v", ge)
			}
			if took := time.Since(start); took > 40*time.Second {
				t.Errorf("it took %v", took)
			}
			nobody(t, name, mark)
			if left, _ := filepath.Glob(filepath.Join(f.r.cfg.Scratch, "push-*")); len(left) > 0 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}

// What an honest push sends isn't written here, however much it is.
func TestALargePushIsNotEnded(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.r.pushLook = 5 * time.Millisecond
	work := t.TempDir()
	git(t, work, "init", "-q", "-b", "x")
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		b := make([]byte, 16<<20)
		rand.Read(b)
		if err := os.WriteFile(filepath.Join(work, n), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(t, work, "add", ".")
	git(t, work, "commit", "-q", "-m", "large")
	git(t, work, "push", "-q", f.sys, "HEAD:refs/heads/large")
	if err := f.r.PushBranch(ctx, "r-20260101-0001", git(t, work, "rev-parse", "HEAD")); err != nil {
		t.Error(err)
	}
}

// A push that landed and is ended after that is found to have landed: the server is asked.
func TestAPushThatIsEndedLateHasLanded(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, oneInstance)
	g.change("1")
	real := g.r.git
	g.r.pushLook = 50 * time.Millisecond
	g.r.git = filepath.Join(t.TempDir(), "git")
	late := filepath.Join(t.TempDir(), "late")
	writeScript(t, g.r.git, real+` "$@" || exit
case " $* " in *" push "*) echo >> `+late+`; truncate -s 65M "$GIT_OBJECT_DIRECTORY/x"; sleep 300;; esac
`)
	g.ok(g.r.CheckMain(ctx, g.main))
	main := g.merge("f", "2")
	g.ok(g.r.PushMain(ctx, main))
	g.has(main)
	if n, err := os.ReadFile(late); err != nil || len(n) == 0 {
		t.Errorf("the control: no push was ended late: %v", err)
	}
}
