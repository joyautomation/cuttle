// Package gitws is the builder's git: the system repo, a bare repository
// that only the builder writes. It implements
// builder.Workspace.
//
// The rules it keeps:
//
//   - git never looks at the agent's tree. Ingest reads the tree itself,
//     with no-follow opens (walk.go), and hands git only bytes on stdin.
//   - Commits are built with plumbing (hash-object --no-filters, a
//     temporary index, write-tree, commit-tree), never add, commit or
//     archive. So no .gitignore, attribute, filter or hook of the repo's
//     own can drop, rewrite or run anything, and the export of a commit is
//     exactly its tree.
//   - Every git call gets explicit GIT_DIR and GIT_WORK_TREE (an empty dir
//     of the builder's own), an environment built from an allowlist, and
//     the -c flags
//   - Every commit message and trailer is Reef's own text.
package gitws

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/olddata"
)

// Limits on what ingest takes from an agent's tree.
const (
	DefaultMaxFile      = 8 << 20   // a file over this is refused
	DefaultMaxTotal     = 256 << 20 // a tree over this fails the ingest
	DefaultMaxYAML      = 32 << 20  // the units' YAML files together, see weight: each is parsed, some twice
	DefaultMaxFiles     = 20000     // a tree with more entries fails the ingest
	DefaultMaxDepth     = 32        // a directory deeper than this is refused
	DefaultMaxQuestions = 64 << 10  // QUESTIONS.md over this is refused
	maxUnified          = 512 << 10 // one file's diff text is cut here
	// DefaultIngestTimeout is for one tree of the agent's: many times what the largest takes.
	DefaultIngestTimeout = 3 * time.Minute
)

// MinGit is the oldest git with merge-tree --write-tree --merge-base.
var MinGit = [2]int{2, 40}

// hardening is passed as -c to every git call (and the rest of
// git's ways to run a program or read a file we didn't name).
var hardening = []string{
	"core.fsmonitor=false",
	"core.hooksPath=/dev/null",
	"core.symlinks=false",
	"safe.bareRepository=explicit",
	"core.attributesFile=/dev/null",
	"core.excludesFile=/dev/null",
	"core.protectNTFS=true",
	"core.protectHFS=true",
	"merge.renames=false",
	"merge.directoryRenames=false",
	"diff.renames=false",
	"core.untrackedCache=false",
	"core.pager=cat",
	"gc.auto=0",
	"maintenance.auto=false",
	"protocol.allow=never",
	"commit.gpgSign=false",
	"log.showSignature=false",
	"i18n.commitEncoding=UTF-8",
}

// Repo is the system repo.
type Repo struct {
	git     string // absolute path of the git binary
	dir     string // GIT_DIR: the bare repo
	scratch string // the builder's own: an empty work tree, a HOME, temp indexes
	hash    func() hasher

	MaxFile      int64
	MaxTotal     int64
	MaxYAML      int64
	MaxFiles     int
	MaxDepth     int
	MaxQuestions int64
	Now          func() time.Time
	// IngestTimeout is the most one Ingest may take.
	IngestTimeout time.Duration
	Logf          func(format string, a ...any) // what doesn't fail a call; nil: nowhere

	onSecondTry func() // tests only: called when a revert gets its second try

	noWork     bool // init only: git refuses a work tree with --bare
	readMemory int  // the most memory of a git that reads what a server gave, in KB (runFew)
	keepMemory int  // and of the one that packs a version (packKept)
	keepTime   time.Duration

	incoming bool // git also reads what a fetch has put into IncomingObjects (OpenFollowing)
	// emptyTree is the empty tree's id, the only source of attributes:
	// git reads a bare repo's from HEAD otherwise, and main's
	// .gitattributes could then mark a file -diff or merge=union.
	emptyTree string

	ingestMu sync.Mutex // one Ingest at a time: a failed write removes what it left

	mu sync.Mutex // serializes ref updates, and guards the next three
	// durable are commits that are on the disk with all that they need: setRef
	// put them there, or a ref named them before all of the repo was synced.
	durable map[string]bool
	// synced are the objects that setRef put there, file by file, each with its
	// file's time then: a file with another time isn't the one synced. A sync of the
	// whole disk is a weaker sign: a write that was lost may have been reported
	// to an earlier start.
	synced     map[string]time.Time
	syncFailed bool // a sync of the whole disk

	trace func(argv, env []string, dir string)
	sync  func(path string) (time.Time, error) // syncPath, or a test's

	stepMu    sync.Mutex
	undoSteps map[[2]string]builder.Replayed // by the commit undone on, and the one undone (revertAll)
}

// Init creates an empty bare repo at dir with main as its default branch.
// It refuses a dir that exists and isn't empty.
func Init(ctx context.Context, dir string) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if ents, err := os.ReadDir(dir); err == nil && len(ents) > 0 {
		return fmt.Errorf("gitws: %s exists and isn't empty", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "reef-git-init-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	r := &Repo{git: git, dir: dir, scratch: tmp, noWork: true}
	if err := r.prepScratch(); err != nil {
		return err
	}
	_, err = r.run(ctx, nil, nil, "init", "--bare", "--quiet", "--initial-branch=main")
	return err
}

// Open opens the bare repo at dir. scratch is a directory of the
// builder's own (created if missing); the work tree git is pointed at is
// an empty dir inside it, so nothing in any checkout is ever read. logf
// becomes the repo's Logf. Only one process may have the repo open: Open
// removes what a power cut left empty.
func Open(ctx context.Context, dir, scratch string, logf func(format string, a ...any)) (*Repo, error) {
	r, err := OpenToRead(ctx, dir, scratch)
	if err != nil {
		return nil, err
	}
	r.Logf = logf
	r.dropBulkDirs() // of a stop: only one process has the repo open
	if err := r.dropEmpty(ctx); err != nil {
		return nil, err
	}
	// What the refs name may be from a Reef that didn't sync, seconds ago. An
	// error is no reason not to start: it can be an old one, of any program's
	// file on that disk. Then the first change syncs every object.
	if err := r.syncAll(ctx, ""); err != nil {
		r.logf("%v; what an older Reef wrote there in the last minute may not survive a power cut until a change goes through. "+
			"The first one syncs every object, which can take long", err)
	}
	return r, nil
}

// notOld refuses a repo that the old one wrote: it has its refs, or its records on main.
func (r *Repo) notOld(ctx context.Context) error {
	out, err := r.run(ctx, nil, nil, "for-each-ref", "--count=1", "--format=%(refname)", olddata.Refs)
	if err != nil {
		return err
	}
	if len(out) > 0 {
		return olddata.Repo(r.dir)
	}
	// An empty repo has no main yet.
	if out, err = r.run(ctx, nil, nil, "for-each-ref", "--format=%(objectname)", "refs/heads/main"); err != nil || len(out) == 0 {
		return err
	}
	if out, err = r.run(ctx, nil, nil, "ls-tree", "--name-only", "--full-tree", strings.TrimSpace(string(out)), "--", olddata.Dir); err != nil {
		return nil // a main that is damaged: Open says so, and what it can't read here is no reason not to start
	}
	if len(out) > 0 {
		return olddata.Repo(r.dir)
	}
	return nil
}

// OpenToRead is Open for a look at a repo that another process may have open: it changes
// nothing there, and the caller must not either.
func OpenToRead(ctx context.Context, dir, scratch string) (*Repo, error) {
	git, err := exec.LookPath("git")
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(git) {
		if git, err = filepath.Abs(git); err != nil {
			return nil, err
		}
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return nil, err
	}
	if err := ownDir(dir); err != nil {
		return nil, err
	}
	if scratch, err = filepath.Abs(scratch); err != nil {
		return nil, err
	}
	r := &Repo{git: git, dir: dir, scratch: scratch, readMemory: ReadMemory, keepMemory: keepMemory, keepTime: keepTime,
		MaxFile: DefaultMaxFile, MaxTotal: DefaultMaxTotal, MaxYAML: DefaultMaxYAML, MaxFiles: DefaultMaxFiles,
		MaxDepth: DefaultMaxDepth, MaxQuestions: DefaultMaxQuestions, IngestTimeout: DefaultIngestTimeout, Now: time.Now, sync: syncPath,
		durable: map[string]bool{}, synced: map[string]time.Time{}}
	if err := r.prepScratch(); err != nil {
		return nil, err
	}
	out, err := r.run(ctx, nil, nil, "version")
	if err != nil {
		return nil, err
	}
	if !versionOK(string(out)) {
		return nil, fmt.Errorf("gitws: need git %d.%d or later, have %q", MinGit[0], MinGit[1], strings.TrimSpace(string(out)))
	}
	out, err = r.run(ctx, nil, nil, "rev-parse", "--is-bare-repository")
	if err != nil {
		return nil, fmt.Errorf("gitws: %s is not a git repo: %w", dir, err)
	}
	// With GIT_WORK_TREE set, git calls it non-bare; check the layout.
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return nil, fmt.Errorf("gitws: %s has a .git: the system repo must be bare", dir)
	}
	_ = out
	if bare, err := r.line(ctx, "config", "--local", "--get", "core.bare"); err != nil || bare != "true" {
		return nil, fmt.Errorf("gitws: %s: core.bare must be true", dir)
	}
	if err := r.notOld(ctx); err != nil {
		return nil, err
	}
	// Attributes come from nowhere: refuse the one file git still reads.
	if st, err := os.Lstat(filepath.Join(dir, "info", "attributes")); err == nil && (st.Size() > 0 || !st.Mode().IsRegular()) {
		return nil, fmt.Errorf("gitws: %s has info/attributes: remove it", dir)
	}
	out, err = r.run(ctx, nil, nil, "rev-parse", "--show-object-format")
	if err != nil {
		return nil, err
	}
	switch f := strings.TrimSpace(string(out)); f {
	case "sha1":
		r.hash = newSHA1
	case "sha256":
		r.hash = newSHA256
	default:
		return nil, fmt.Errorf("gitws: object format %q", f)
	}
	empty, err := r.line(ctx, "hash-object", "-t", "tree", "/dev/null")
	if err != nil {
		return nil, err
	}
	if err := checkOID("empty tree", empty); err != nil {
		return nil, err
	}
	r.emptyTree = empty
	return r, nil
}

func (r *Repo) logf(format string, a ...any) {
	if r.Logf != nil {
		r.Logf(format, a...)
	}
}

// ownDir checks the system repo is a real directory of ours that no one
// else can write or read: owned by this uid, mode 0700.
func ownDir(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("gitws: %s is not a directory", dir)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || int(sys.Uid) != os.Getuid() {
		return fmt.Errorf("gitws: %s is not owned by this user", dir)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("gitws: %s must be mode 0700, is %v", dir, st.Mode().Perm())
	}
	return nil
}

func (r *Repo) work() string { return filepath.Join(r.scratch, "work") }
func (r *Repo) home() string { return filepath.Join(r.scratch, "home") }
func (r *Repo) tmp() string  { return filepath.Join(r.scratch, "tmp") }

// prepScratch makes the scratch dirs, and empties the work tree: it must
// hold nothing for git to read.
func (r *Repo) prepScratch() error {
	for _, d := range []string{r.scratch, r.home(), r.tmp()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(r.work()); err != nil {
		return err
	}
	return os.Mkdir(r.work(), 0o700)
}

var gitVersion = regexp.MustCompile(`git version (\d+)\.(\d+)`)

func versionOK(s string) bool {
	m := gitVersion.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	maj, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	return maj > MinGit[0] || maj == MinGit[0] && min >= MinGit[1]
}

// env is the whole environment of a git call: nothing is inherited.
func (r *Repo) env(extra []string) []string {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	date := strconv.FormatInt(now().Unix(), 10) + " +0000"
	env := []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + r.home(),
		"XDG_CONFIG_HOME=" + r.home(),
		"LC_ALL=C",
		"LANG=C",
		"TZ=UTC",
		"GIT_DIR=" + r.dir,
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_ATTR_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_LITERAL_PATHSPECS=1",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_AUTHOR_NAME=Reef",
		"GIT_AUTHOR_EMAIL=reef@localhost",
		"GIT_COMMITTER_NAME=Reef",
		"GIT_COMMITTER_EMAIL=reef@localhost",
		"GIT_AUTHOR_DATE=" + date,
		"GIT_COMMITTER_DATE=" + date,
	}
	if !r.noWork {
		env = append(env, "GIT_WORK_TREE="+r.work())
	}
	if r.emptyTree != "" {
		env = append(env, "GIT_ATTR_SOURCE="+r.emptyTree)
	}
	if r.incoming {
		env = append(env, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+QuotePath(IncomingObjects(r.dir)))
	}
	return append(env, extra...)
}

// gitError is a git call that exited non-zero.
type gitError struct {
	args   []string
	code   int
	stderr string
}

func (e *gitError) Error() string {
	return fmt.Sprintf("git %s: exit %d: %s", strings.Join(e.args, " "), e.code, strings.TrimSpace(e.stderr))
}

func exitCode(err error) int {
	var ge *gitError
	if errors.As(err, &ge) {
		return ge.code
	}
	return -1
}

// run runs one git command. extra adds to the environment (only
// GIT_INDEX_FILE and the dates are ever added).
func (r *Repo) run(ctx context.Context, extra []string, stdin []byte, args ...string) ([]byte, error) {
	var in io.Reader
	if stdin != nil {
		in = bytes.NewReader(stdin)
	}
	return r.runFrom(ctx, extra, in, args...)
}

// runFrom is run with stdin to be read as git takes it.
func (r *Repo) runFrom(ctx context.Context, extra []string, stdin io.Reader, args ...string) ([]byte, error) {
	return r.runAs(ctx, r.git, nil, 0, extra, stdin, args...)
}

// runAs is runFrom by the command name, with before ahead of git's own arguments, and with at most most bytes
// taken of what git prints, 0 for any number.
func (r *Repo) runAs(ctx context.Context, name string, before []string, most int, extra []string, stdin io.Reader, args ...string) ([]byte, error) {
	argv := r.argv(args...)
	cmd := exec.CommandContext(ctx, name, slices.Concat(before, argv)...)
	cmd.Env = r.env(extra)
	cmd.Dir = r.work()
	if r.trace != nil {
		r.trace(append([]string{r.git}, argv...), cmd.Env, cmd.Dir)
	}
	if stdin != nil {
		cmd.Stdin = stdin
	}
	// Told to end, git takes its locks away. One of a git that was killed would stop every later
	// write of that ref, or every removal of one. It is killed when it hasn't ended after waitDelay.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = waitDelay
	out, errb := Output{Most: most}, Output{Most: most, Drop: true}
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if out.Over {
		return nil, fmt.Errorf("gitws: git %s: %w", args[0], ErrTooMuch)
	}
	if out.Cut || errb.Cut {
		// Said here, since os/exec tells it only of a git that exited with 0, and some
		// callers take what git printed before it exited with 1 for an answer.
		return nil, fmt.Errorf("gitws: git %s: %w", strings.Join(args, " "), errors.Join(exec.ErrWaitDelay, ctx.Err()))
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if before != nil && NoRun(ee.ExitCode()) {
				return nil, fmt.Errorf("gitws: %w: %s", ErrNotRun, strings.TrimSpace(errb.String()))
			}
			return out.Bytes(), &gitError{args: args, code: ee.ExitCode(), stderr: errb.String()}
		}
		return nil, err
	}
	return out.Bytes(), nil
}

// waitDelay is how long whatever git started may hold git's output open once git has ended or was
// stopped. Longer than a busy machine needs to read the last of it. Variable for tests.
var waitDelay = 10 * time.Second

// argv is a git command line with the hardening flags.
func (r *Repo) argv(args ...string) []string {
	argv := []string{"--no-pager"}
	for _, h := range slices.Concat(hardening, Durable) {
		argv = append(argv, "-c", h)
	}
	if r.emptyTree != "" {
		argv = append(argv, "-c", "attr.tree="+r.emptyTree)
	}
	return append(argv, args...)
}

// line runs git and returns its output's first line.
func (r *Repo) line(ctx context.Context, args ...string) (string, error) {
	out, err := r.run(ctx, nil, nil, args...)
	if err != nil {
		return "", err
	}
	s, _, _ := strings.Cut(string(out), "\n")
	return strings.TrimSpace(s), nil
}

var oidPattern = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// checkOID refuses anything but a full object id before it reaches argv.
func checkOID(what, s string) error {
	if !oidPattern.MatchString(s) {
		return fmt.Errorf("gitws: %s %q is not an object id", what, s)
	}
	return nil
}

// tempIndex makes a temp index file path; the caller removes it.
func (r *Repo) tempIndex() (string, func(), error) {
	f, err := os.CreateTemp(r.tmp(), "index-")
	if err != nil {
		return "", nil, err
	}
	name := f.Name()
	f.Close()
	os.Remove(name) // git wants to create it
	return name, func() { os.Remove(name); os.Remove(name + ".lock") }, nil
}
