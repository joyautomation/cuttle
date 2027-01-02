package boxserve

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/olddata"
	"github.com/joyautomation/reef/internal/remote"
)

// The git side: git upload-pack, which only ever reads, is started for each call. Git's own http-backend isn't used, as it
// takes pushes too.

const (
	gitMemory = 512 << 10 // KB, as a follower's own fetch has
	// maxAnswer is what one call gets at most. A follower takes no file over 2 GB, and a fetch is one file.
	maxAnswer = 2<<30 + 64<<20
	// maxAsked is the most of what git asks with, unpacked: the commits that it wants and those that it has.
	maxAsked = 4 << 20
	// maxSaid is the most of git's own errors that is kept.
	maxSaid = 4 << 10
)

// gitCopy is the bare repo that the builder pushes to.
type gitCopy struct {
	sh     string   // starts git under its limits
	before []string // what comes before git's own arguments
	dir    string
	more   []string // tests: more of git's environment
}

// openCopy checks the repo. own says that this user may be able to write to it, for a test.
func openCopy(dir string, own bool) (*gitCopy, error) {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("the git copy: %w", err)
	}
	if real != dir { // git compares safe.directory with the real path
		return nil, fmt.Errorf("the git copy %s has a link on the way: give %s", dir, real)
	}
	for _, name := range []string{"", "HEAD", "config", "objects", "refs", "packed-refs"} {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err != nil && name != "packed-refs" {
			return nil, fmt.Errorf("the git copy must be a bare repository that box-serve's user can read: %w", err)
		}
		if err := onlyRead(p); err != nil && !own {
			return nil, err
		}
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return nil, err
	}
	g := &gitCopy{dir: dir}
	g.sh, g.before, err = gitws.Limits(git, gitMemory, 0)
	return g, err
}

// onlyRead is an error when this user can write to p.
func onlyRead(p string) error {
	if unix.Access(p, unix.W_OK) == nil {
		return fmt.Errorf("box-serve's user can write to %s, and it must only be able to read there", p)
	}
	return nil
}

// args are git's arguments. The repo's own config is read before them, and where both say something, these count.
//
// Nothing is shown but main, the go-ahead and those from before Reef had its name, which a follower looks for to refuse
// the server. HEAD isn't either: it can point to any branch. Git gives out a commit by its id only when a ref that is
// shown has it. That holds for its old protocol alone, so a caller's wish for a newer one is never passed on (env).
func (g *gitCopy) args(more ...string) []string {
	a := append([]string{}, g.before...)
	for _, c := range []string{
		"safe.directory=" + g.dir,
		"safe.bareRepository=explicit", "core.hooksPath=/dev/null", "core.fsmonitor=false", "core.pager=cat",
		"protocol.allow=never", "gc.auto=0", "maintenance.auto=false", "credential.helper=",
		"pack.threads=1", "pack.windowMemory=64m", "pack.deltaCacheSize=32m",
		"uploadpack.allowTipSHA1InWant=false", "uploadpack.allowReachableSHA1InWant=false", "uploadpack.allowAnySHA1InWant=false",
		"uploadpack.allowFilter=false",
		"uploadpack.hideRefs=refs", "uploadpack.hideRefs=HEAD",
		"uploadpack.hideRefs=!" + remote.MainRef, "uploadpack.hideRefs=!" + remote.GoRef, "uploadpack.hideRefs=!" + olddata.Refs,
	} {
		a = append(a, "-c", c)
	}
	return append(append(a, "--no-pager", "upload-pack", "--strict", "--stateless-rpc"), append(more, g.dir)...)
}

// env is the whole environment of git: nothing is inherited, and nothing of a call is in it.
func (g *gitCopy) env() []string {
	return append([]string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "XDG_CONFIG_HOME=/nonexistent", "LC_ALL=C", "LANG=C",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_OPTIONAL_LOCKS=0"}, g.more...)
}

// run gives out what git says to in, until ctx ends. said is git's error, which can quote in.
func (g *gitCopy) run(ctx context.Context, in io.Reader, out io.Writer, more ...string) (said string, err error) {
	cmd := exec.CommandContext(ctx, g.sh, g.args(more...)...)
	errs := gitws.Output{Most: maxSaid, Drop: true}
	cmd.Env, cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = g.env(), "/", in, out, &errs
	err = remote.RunGroup(cmd)
	if err == nil {
		err = ctx.Err()
	}
	return strings.Join(strings.Fields(errs.String()), " "), err
}

// refs is the call for the list of refs, which comes first.
func (g *gitCopy) refs(ctx context.Context, out io.Writer) (said string, err error) {
	return g.run(ctx, nil, out, "--http-backend-info-refs")
}

// try has git list the refs, as for a box.
func (g *gitCopy) try(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if said, err := g.refs(ctx, io.Discard); err != nil {
		return fmt.Errorf("git can't hand out %s: %w: %s", g.dir, err, said)
	}
	return nil
}

var errTooLarge = errors.New("too large")

// asked reads what git asks with.
func asked(r *http.Request) ([]byte, error) {
	in, err := upTo(r.Body, maxAsked)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(r.Header.Get("Content-Encoding")) {
	case "", "identity":
		return in, nil
	case "gzip", "x-gzip":
		z, err := gzip.NewReader(bytes.NewReader(in))
		if err != nil {
			return nil, err
		}
		return upTo(z, maxAsked)
	}
	return nil, errors.New("an encoding that git doesn't use")
}

func upTo(r io.Reader, most int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, most+1))
	if err == nil && int64(len(b)) > most {
		err = errTooLarge
	}
	return b, err
}

// answer is where git's output goes: the head is written with its first byte, so that a git which says nothing can still
// be answered with an error. It takes no more than most, and nothing once it was ended.
type answer struct {
	w     http.ResponseWriter
	kind  string // the Content-Type
	first string // comes before what git says

	mu    sync.Mutex
	left  int64
	began bool
	done  bool
}

func (a *answer) Write(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.done {
		return 0, http.ErrHandlerTimeout
	}
	if a.left -= int64(len(p)); a.left < 0 {
		return 0, errTooLarge
	}
	if !a.began {
		a.began = true
		a.w.Header().Set("Content-Type", a.kind)
		a.w.Header().Set("Cache-Control", "no-store")
		if _, err := io.WriteString(a.w, a.first); err != nil {
			return 0, err
		}
	}
	return a.w.Write(p)
}

// end waits for a write that is under way, which cut has given up if need be, and lets none come after it.
func (a *answer) end(cut bool) (began bool) {
	if cut {
		http.NewResponseController(a.w).SetWriteDeadline(time.Now()) //nolint:errcheck // then it ends at its own deadline
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.done = true
	return a.began
}
