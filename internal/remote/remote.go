// Package remote is CI/CD mode's remote: the customer's git
// remote and its CI. Reef pushes an approved change to a branch, reads
// the remote's CI result for that exact commit, and pushes main only after
// CI passed. It implements builder.Remote.
//
// The credential is one token, in a file that only serve reads (ours, mode
// 0600). It reaches git through an askpass helper that reads the file, so
// it is never in an argv, an environment, a repo, a log or an error: every
// text that leaves this package is scrubbed first. The remote step runs in
// serve's process, outside every sandbox.
package remote

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/olddata"
	"github.com/joyautomation/reef/internal/pin"
)

// Config is one remote.
type Config struct {
	URL       string   // https://host/owner/repo(.git) or file:///path/to/bare.git
	TokenFile string   // ours, mode 0600
	APIBase   string   // the CI API: https://api.github.com (plain http only on loopback)
	Repo      string   // owner/repo on the API; default: from the URL
	Checks    []string // the required check names: at least one
	GitDir    string   // the system repo (bare), the push's source
	Scratch   string   // a dir of serve's own, for the git HOME and the askpass script
	// NoCI is a git server without CI: nothing there is waited for. It goes with no
	// Checks, APIBase or Repo.
	NoCI       bool
	Exe        string // the reef binary, for askpass; default os.Executable
	Git        string // git binary; default from PATH
	GitTimeout time.Duration
	Pin        *pin.Pin // the key that the server must have, in place of a CA (pinned.go)
}

// Remote implements builder.Remote.
type Remote struct {
	cfg    Config
	url    *url.URL
	host   string
	scheme string
	ci     *ciClient
	git    string
	ask    string // the askpass script

	sign     *signing                // nil: no go-aheads (Sign)
	over     *atomic.Pointer[string] // TakenOver; the copies of a Remote share it
	unsigned *unsigned               // WithoutKey
	before   []string                // runLimited: what comes before git's own arguments
	memory   int                     // runLimited: the most memory of git, in KB
	most     int                     // the most bytes that are taken of what git prints
	look     int                     // the most memory of a git that asks for refs or reads a go-ahead, in KB
	fetch    int                     // and of one that fetches a whole version
	objects  string                  // Reader.Fetch and runPush: where git writes objects, "" for the repo's own folder
	pushLook time.Duration           // how often a push's folder is looked at
	pins     *pinTry                 // with a Pin: whether git keeps to it
	looked   *atomic.Bool            // the server was seen to have no go-ahead of the old name (lsRemote)

	trace func(argv, env []string) // tests: every git call
}

var (
	idRe  = regexp.MustCompile(`^r-[0-9]{8}-[0-9]{4}$`)
	oidRe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// New checks the configuration and the token file, and sets up the git
// scratch. It refuses anything fail-open: no required check unless NoCI says so, a URL with a
// secret in it, a transport other than https or file, a token file others
// can read.
func New(cfg Config) (*Remote, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Path == "" {
		return nil, errors.New("remote: --remote must be an https:// or file:// URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(cfg.URL, " \t\r\n\\'\"`$;|&<>") {
		return nil, errors.New("remote: --remote must be a plain URL with no credentials, query or fragment: the token goes in --remote-token-file")
	}
	switch u.Scheme {
	case "https":
		if u.Host == "" {
			return nil, errors.New("remote: --remote has no host")
		}
	case "file":
		if u.Host != "" || !filepath.IsAbs(u.Path) {
			return nil, errors.New("remote: a file:// remote must be file:///absolute/path")
		}
	default:
		return nil, fmt.Errorf("remote: --remote scheme %q is not allowed (https or file only)", u.Scheme)
	}
	if cfg.NoCI && (len(cfg.Checks) > 0 || cfg.APIBase != "" || cfg.Repo != "") {
		return nil, errors.New("remote: --remote-no-ci says that the git server has no CI: give it, or the --remote-ci-* settings, not both")
	}
	if !cfg.NoCI && len(cfg.Checks) == 0 {
		return nil, errors.New("remote: CI/CD mode needs at least one --remote-ci-check: a CI that is not named can never pass. For a git server without CI, give --remote-no-ci")
	}
	for _, c := range cfg.Checks {
		if strings.TrimSpace(c) == "" || len(c) > 200 {
			return nil, errors.New("remote: --remote-ci-check is empty or too long")
		}
	}
	if cfg.GitDir == "" || cfg.Scratch == "" {
		return nil, errors.New("remote: git dir and scratch are required")
	}
	if _, err := readToken(cfg.TokenFile); err != nil {
		return nil, err
	}
	r := &Remote{over: new(atomic.Pointer[string]), cfg: cfg, url: u, host: u.Host, scheme: u.Scheme, most: maxOutput, look: gitws.ReadMemory, fetch: fetchMemory, pushLook: pushLook, looked: new(atomic.Bool)}
	if cfg.Pin != nil {
		r.pins = new(pinTry)
	}
	if cfg.Git == "" {
		if r.git, err = exec.LookPath("git"); err != nil {
			return nil, err
		}
	} else {
		r.git = cfg.Git
	}
	if r.cfg.GitTimeout == 0 {
		r.cfg.GitTimeout = 2 * time.Minute
	}
	if !cfg.NoCI {
		if err := r.setCI(u); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(filepath.Join(cfg.Scratch, "home"), 0o700); err != nil {
		return nil, err
	}
	sweepLooks(cfg.Scratch)
	if r.cfg.Exe == "" {
		if r.cfg.Exe, err = os.Executable(); err != nil {
			return nil, err
		}
	}
	// The askpass script holds paths only, never the token.
	r.ask = filepath.Join(cfg.Scratch, "askpass.sh")
	// It starts Reef, for a git that can be under a limit on memory that isn't meant for that.
	script := "#!/bin/sh\n" + gitws.LiftMemory + "\nexec " + shQuote(r.cfg.Exe) + " git-askpass \"$@\"\n"
	if err := os.WriteFile(r.ask, []byte(script), 0o700); err != nil {
		return nil, err
	}
	return r, nil
}

var lookRe = regexp.MustCompile(`^(?:look|push)-[0-9]+$`) // as scratchRepo and runPush name them

// sweepLooks removes what looks and pushes left in scratch that a kill of Reef cut off. Its caller holds
// the lock on the state folder, and none has begun. Only folders right in scratch go, and no link is
// followed. What can't be removed is left for the next start: it is in nobody's way.
func sweepLooks(scratch string) {
	if fi, err := os.Lstat(scratch); err != nil || !fi.IsDir() {
		return
	}
	root, err := os.OpenRoot(scratch)
	if err != nil {
		return
	}
	defer root.Close()
	ents, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return
	}
	for _, e := range ents {
		if e.IsDir() && lookRe.MatchString(e.Name()) {
			root.RemoveAll(e.Name())
		}
	}
}

// setCI takes the CI settings from the configuration, u being the remote's URL.
func (r *Remote) setCI(u *url.URL) error {
	if r.cfg.Repo == "" {
		parts := strings.Split(strings.Trim(strings.TrimSuffix(u.Path, ".git"), "/"), "/")
		if u.Scheme != "https" || len(parts) != 2 {
			return errors.New("remote: name the CI's repository with --remote-ci-repo owner/repo")
		}
		r.cfg.Repo = parts[0] + "/" + parts[1]
	}
	if !repoRe.MatchString(r.cfg.Repo) || strings.HasPrefix(r.cfg.Repo, ".") || strings.Contains(r.cfg.Repo, "/.") {
		return fmt.Errorf("remote: repository %q is not owner/repo", r.cfg.Repo)
	}
	// The token is a bearer for the CI API: it goes to GitHub's only when
	// the remote is GitHub's. Any other remote names its API.
	if r.cfg.APIBase == "" && !strings.EqualFold(u.Hostname(), "github.com") {
		return errors.New("remote: --remote-ci-api is required unless the remote's host is github.com (the token is never sent to another host)")
	}
	var err error
	if r.ci, err = newCI(r.cfg.APIBase, r.cfg.Repo, r.cfg.Checks, r.cfg.TokenFile); err != nil {
		return err
	}
	return nil
}

var repoRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}/[A-Za-z0-9._-]{1,100}$`)

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// readToken reads the token file: a regular file of ours, mode 0600, one
// token on one line.
func readToken(path string) (string, error) {
	if path == "" {
		return "", errors.New("remote: --remote-token-file is required")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("remote: token file: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	st, _ := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 || st == nil || int(st.Uid) != os.Getuid() {
		return "", fmt.Errorf("remote: token file %s must be a regular file of ours with mode 0600", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" || strings.ContainsAny(tok, " \t\r\n") {
		return "", errors.New("remote: the token file holds no single token")
	}
	return tok, nil
}

// scrub removes the token, and the forms it takes in a header or a URL,
// from text on its way to a log, an error or the card.
func scrub(s, tok string) string {
	if tok == "" {
		return s
	}
	for _, v := range []string{
		base64.StdEncoding.EncodeToString([]byte("x-access-token:" + tok)),
		base64.RawStdEncoding.EncodeToString([]byte("x-access-token:" + tok)),
		url.QueryEscape(tok), url.PathEscape(tok), tok,
	} {
		s = strings.ReplaceAll(s, v, "[token]")
	}
	return s
}

// scrubbed is s with the file's current token removed.
func (r *Remote) scrubbed(s string) string {
	tok, _ := readToken(r.cfg.TokenFile)
	return scrub(s, tok)
}

// env is the whole environment of a push: nothing is inherited, and the
// token is in none of it, only the path of the file askpass reads.
func (r *Remote) env() []string {
	env := []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + filepath.Join(r.cfg.Scratch, "home"),
		"XDG_CONFIG_HOME=" + filepath.Join(r.cfg.Scratch, "home"),
		"LC_ALL=C", "LANG=C",
		"GIT_DIR=" + r.cfg.GitDir,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=" + r.ask,
		"REEF_ASKPASS_FILE=" + r.cfg.TokenFile,
		"REEF_ASKPASS_HOST=" + r.host,
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_DEFAULT_REF_FORMAT=files", // of a new repo, as scratchRepo makes them: apart links to files
	}
	if r.objects != "" {
		env = append(env, "GIT_OBJECT_DIRECTORY="+r.objects,
			"GIT_ALTERNATE_OBJECT_DIRECTORIES="+gitws.QuotePath(filepath.Join(r.cfg.GitDir, "objects")))
	}
	return env
}

// args is a git command line: every transport off but the remote's own,
// no hooks, no credential helper, no config of anyone's.
func (r *Remote) args(a ...string) []string {
	out := []string{"--no-pager",
		"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-c", "safe.bareRepository=explicit", "-c", "credential.helper=",
		"-c", "protocol.allow=never", "-c", "protocol." + r.scheme + ".allow=always",
		"-c", "http.followRedirects=false", "-c", "gc.auto=0",
		"-c", "core.pager=cat",
		// None of these calls writes to the system repo. One that did would sync it (gitws.Durable).
		"-c", "core.fsync=objects,derived-metadata,reference", "-c", "core.fsyncMethod=fsync"}
	return append(append(out, r.pinArgs()...), a...)
}

// gitErr is a failed git call, its text scrubbed.
type gitErr struct {
	text string
	code int
	over bool // git printed more than is taken
	none bool // git didn't run: the text is this machine's, and no answer
	own  bool // git came to a limit of Reef's, on its memory or on what a push writes: no answer of the server's either
}

func (e *gitErr) Error() string { return e.text }

func (r *Remote) run(ctx context.Context, a ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.GitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.git, append(slices.Clone(r.before), r.args(a...)...)...)
	cmd.Env = r.env()
	if r.trace != nil {
		r.trace(append([]string{r.git}, cmd.Args[1:]...), cmd.Env)
	}
	cmd.Dir = r.cfg.Scratch
	out, errb := gitws.Output{Most: r.most}, gitws.Output{Most: maxErrors, Drop: true}
	cmd.Stdout, cmd.Stderr = &out, &errb
	// Git's https helper would outlive a git that was killed, with all that the server sent. A push that
	// is cut off so may have landed, as the server can have all of it by then, and does no harm: the remote
	// moves a ref only from where that push read it (see refusal).
	told, err := runGroup(cmd)
	if out.Over {
		return "", &gitErr{text: gitws.ErrTooMuch.Error(), code: -1, over: true}
	}
	if err != nil {
		code, none := -1, true
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code, none = ee.ExitCode(), false
		}
		if told {
			// Git may have ended because its helper did, which is no answer. It ran, though: Wait has
			// no ExitError for one that ended with 0 after it was told.
			code, none = -1, false
		}
		if r.before != nil && gitws.NoRun(code) {
			code, none = -1, true // the shell's: it says nothing of what git was asked
		}
		txt := strings.TrimSpace(errb.String() + "\n" + out.String())
		if txt == "" {
			txt = err.Error()
		}
		own := r.memory > 0 && outOfMemory(errb.String())
		if own { // first, as the card cuts the end
			txt = fmt.Sprintf("Reef gives git at most %d MB of memory to talk to a git server, whatever this machine has\n", r.memory>>10) + txt
		} else if r.memory > 0 && r.scheme != "file" && tooLarge(errb.String()) {
			txt = fmt.Sprintf("Reef lets git write no file over %d MB for what a git server sends\n", lookBlocks>>11) + txt
		}
		return out.String(), &gitErr{text: r.scrubbed(txt), code: code, none: none, own: own}
	}
	return out.String(), nil
}

// firstError is git's first line that says why it failed, in small letters. What a server said is never in front of it:
// it comes after "remote:", or in a line of git's that quotes it and after that, as it can have more lines, which look
// like git's. With such a line first there is none.
func firstError(errs string) string {
	for l := range strings.Lines(strings.ToLower(errs)) {
		if !strings.HasPrefix(l, "fatal:") && !strings.HasPrefix(l, "error:") &&
			!(strings.HasPrefix(l, "git") && strings.Contains(l, ": error while loading shared libraries:")) {
			continue
		}
		for _, quotes := range []string{"fatal: remote error:", "error: remote unpack", "error: unable to parse remote", "error: invalid ref status from remote"} {
			if strings.HasPrefix(l, quotes) {
				return ""
			}
		}
		return strings.TrimSpace(l)
	}
	return ""
}

// outOfMemory reports whether git ended for want of memory: for its data, a thread, a process, a mapped file or a library.
func outOfMemory(errs string) bool {
	l := firstError(errs)
	return slices.ContainsFunc([]string{"out of memory", "cannot allocate memory", "resource temporarily unavailable", "failed to map segment"},
		func(p string) bool { return strings.Contains(l, p) })
}

// tooLarge reports whether a helper of git ended as a file that it wrote came to the limit on size (SIGXFSZ).
func tooLarge(errs string) bool {
	l := firstError(errs)
	return strings.HasPrefix(l, "error: git-") && strings.HasSuffix(l, " died of signal 25")
}

// lsRemote asks the server for the refs of these names. git matches a name at the end of a ref's too, so the answer can have
// lines of other refs: pick by the whole name (serverRefs). Every look asks for
// the old go-aheads too, and refuses a server that has one: read by the new name alone it looks like one
// that never had any, and the next go-ahead would be number 1.
func (r *Remote) lsRemote(ctx context.Context, names ...string) (string, error) {
	at, done, err := r.apart(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	out, err := r.runLimited(ctx, r.look, lookBlocks, append(at, append([]string{"ls-remote", serverSide, r.cfg.URL, olddata.Refs + "*"}, names...)...)...)
	if err != nil {
		return "", refusal(err.(*gitErr))
	}
	for _, l := range strings.Split(out, "\n") {
		if _, name, _ := strings.Cut(l, "\t"); olddata.IsRef(name) {
			return "", stop("%s", olddata.Server(oneLine(r.scrubbed(name))))
		}
	}
	r.looked.Store(true)
	return out, nil
}

// refusal sorts git's failure text: what a retry can't fix is a refusal.
func refusal(e *gitErr) error {
	if e.none || e.own {
		return e
	}
	t := strings.ToLower(e.text)
	// Another push moved the ref between this one's read and its write: most likely our
	// own, which ended after its time was up. The next try reads the ref again.
	if strings.Contains(t, "cannot lock ref") && (strings.Contains(t, "but expected") || strings.Contains(t, "reference already exists")) {
		return e
	}
	for _, k := range []string{"authentication failed", "permission denied", "could not read username", "could not read password",
		"invalid username or password", "access denied", "returned error: 401", "returned error: 403", "returned error: 404",
		"repository not found", "[rejected]", "[remote rejected]", "non-fast-forward", "protected branch", "fetch first",
		"not authorized", "does not appear to be a git repository"} {
		if strings.Contains(t, k) {
			return &builder.RefusedError{Why: oneLine(tellingFirst(e.text))}
		}
	}
	return e
}

// tellingFirst puts git's text of a refusal in the order a person needs it, since the card
// cuts its end: the server's own lines, then what git says of each ref it didn't take, then
// the rest. Beside either of those, the lines that only name the server's address are left out.
func tellingFirst(text string) string {
	var server, rejected, rest, address []string
	for _, l := range strings.Split(text, "\n") {
		switch l = strings.TrimSpace(l); {
		case l == "remote:":
		case strings.HasPrefix(l, "remote:"):
			server = append(server, l)
		case strings.Contains(l, "[rejected]") || strings.Contains(l, "[remote rejected]"):
			rejected = append(rejected, l)
		case strings.HasPrefix(l, "error: failed to push some refs") || strings.HasPrefix(l, "To ") || l == "Done":
			address = append(address, l)
		default:
			rest = append(rest, l)
		}
	}
	out := slices.Concat(server, rejected, rest)
	if len(server)+len(rejected) == 0 {
		out = append(out, address...)
	}
	return strings.Join(out, "\n")
}

func oneLine(s string) string {
	return builder.CutText(strings.Join(strings.Fields(s), " "))
}

// CheckMain implements builder.Remote.
func (r *Remote) CheckMain(ctx context.Context, head string) error {
	// First whether this Reef is still the builder: when it isn't, a main that has moved
	// is the new builder's, and nobody must be told how to put Reef's own back.
	if r.sign == nil {
		if _, err := r.mayUnsigned(ctx, head); err != nil {
			return err
		}
	} else if saved, err := r.sign.store.GoRefs(ctx); err != nil {
		return err
	} else if err := steppedDown(ctx, r.sign.store, saved); err != nil {
		return err
	}
	_, err := r.HeldHead(ctx, head)
	if r.sign == nil {
		return err
	}
	var ref *builder.RefusedError
	if errors.As(err, &ref) && ref.Diverged {
		if terr := r.tookOver(ctx, head); terr != nil {
			return terr
		}
	}
	if err != nil {
		return err
	}
	return r.readyOr(ctx, head)
}

// HeldHead implements builder.Remote: the newest commit on Reef's main
// that the remote's main holds. It is head when the remote has it, the
// remote's own main when that is an ancestor of head (the commits after it
// are not pushed), and head for an empty remote (nothing was ever pushed to
// hold back). A remote main that is not an ancestor of head is a refusal
// (Diverged).
func (r *Remote) HeldHead(ctx context.Context, head string) (string, error) {
	if !oidRe.MatchString(head) {
		return "", errors.New("remote: bad head")
	}
	srv, err := r.serverRefs(ctx)
	if err != nil {
		return "", err
	}
	if srv.main == "" || srv.main == head { // "": an empty remote
		return head, nil
	}
	_, err = r.run(ctx, "merge-base", "--is-ancestor", srv.main, head)
	if err == nil {
		return srv.main, nil
	}
	if ge := err.(*gitErr); ge.code == 1 || ge.code == 128 {
		return "", diverged(srv.main)
	}
	return "", err
}

func diverged(theirs string) *builder.RefusedError {
	return &builder.RefusedError{Diverged: true, Theirs: theirs,
		Why: "the remote's main (" + theirs[:12] + ") holds commits Reef's main doesn't: someone changed it by hand"}
}

// MainHolds implements builder.Remote. A remote with no main holds nothing, and one whose
// main is a commit that Reef's repo lacks isn't known to hold it: both are a no.
func (r *Remote) MainHolds(ctx context.Context, commit string) (bool, error) {
	if !oidRe.MatchString(commit) {
		return false, errors.New("remote: bad commit")
	}
	srv, err := r.serverRefs(ctx)
	if err != nil {
		return false, err
	}
	if srv.main == "" {
		return false, nil
	}
	if srv.main == commit {
		return true, nil
	}
	_, err = r.run(ctx, "merge-base", "--is-ancestor", commit, srv.main)
	if err == nil {
		return true, nil
	}
	if ge := err.(*gitErr); ge.code == 1 || ge.code == 128 {
		return false, nil
	}
	return false, err
}

// PushBranch implements builder.Remote.
func (r *Remote) PushBranch(ctx context.Context, id, commit string) error {
	if !idRe.MatchString(id) || !oidRe.MatchString(commit) {
		return errors.New("remote: bad id or commit")
	}
	// reef/<id> is Reef's own namespace: a re-stage (a sibling commit
	// after a failed delete) may replace it. Main is never forced.
	return r.push(ctx, "+"+commit+":refs/heads/reef/"+id)
}

// KeepBranch implements builder.Remote.
func (r *Remote) KeepBranch(ctx context.Context, id, commit string) error {
	if !idRe.MatchString(id) || !oidRe.MatchString(commit) {
		return errors.New("remote: bad id or commit")
	}
	return r.push(ctx, commit+":refs/heads/reef/"+id)
}

// PushMain implements builder.Remote: fast-forward only, never forced. With a key, a
// go-ahead goes along (pushSigned). Without one, what a start with a key left behind can
// refuse it (mayPush).
func (r *Remote) PushMain(ctx context.Context, commit string) error {
	if !oidRe.MatchString(commit) {
		return errors.New("remote: bad commit")
	}
	if r.sign != nil {
		return r.pushSigned(ctx, commit)
	}
	if before, err := r.mayUnsigned(ctx, commit); err != nil {
		return err
	} else if before {
		return r.today(ctx, commit, "there is no --signing-key", r.unsigned.logf)
	}
	return r.push(ctx, commit+":refs/heads/main")
}

// DeleteBranch implements builder.Remote.
func (r *Remote) DeleteBranch(ctx context.Context, id string) error {
	if !idRe.MatchString(id) {
		return errors.New("remote: bad id")
	}
	err := r.push(ctx, ":refs/heads/reef/"+id)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "remote ref does not exist") {
		return nil
	}
	return err
}

func (r *Remote) push(ctx context.Context, refspec string) error {
	if !r.looked.Load() { // the look at the start can have failed
		if _, err := r.lsRemote(ctx, mainRef); err != nil {
			return err
		}
	}
	_, err := r.runPush(ctx, "--no-follow-tags", r.cfg.URL, refspec)
	if err != nil {
		return refusal(err.(*gitErr))
	}
	return nil
}

// HasCI implements builder.Remote.
func (r *Remote) HasCI() bool { return !r.cfg.NoCI }

// CI implements builder.Remote.
func (r *Remote) CI(ctx context.Context, commit string) (builder.CIResult, error) {
	if r.ci == nil {
		return builder.CIResult{}, errors.New("remote: this git server has no CI")
	}
	if !oidRe.MatchString(commit) {
		return builder.CIResult{}, errors.New("remote: bad commit")
	}
	return r.ci.read(ctx, commit)
}

var _ builder.Remote = (*Remote)(nil)
