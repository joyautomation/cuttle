package runnertoken

// The git tokens: what a box reads the builder's git copy with, over reef box-serve. Each is named after the instance on
// that box, and opens reading and nothing else.
//
// serve's user writes the file, and box-serve, another user, only reads it. So it isn't in serve's state folder, which no
// other user can enter, but in a folder of its own, and it can be read by all: it has hashes of 256 random bits.

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// GitFileName is the git token file's name in its folder.
const GitFileName = "git-tokens.json"

// GitPrefix starts every git token.
const GitPrefix = "reef_git_"

var gits = kind{file: GitFileName, prefix: GitPrefix, idPrefix: "gt-", what: "git", entryOK: serviceEntry, mode: 0o644}

// AddGit issues the git token of the instance name and returns it: it is kept nowhere, only its hash in dir. An instance
// has one live token at most. With replaces, the id of that one, it is revoked in the same write; with "" or the id of
// another one, a live token is an error.
func AddGit(dir, name, replaces string, now time.Time) (bearer string, t Token, err error) {
	if !ValidName(name) {
		return "", Token{}, fmt.Errorf("the name must match %s", nameRE)
	}
	if err := gitFolder(dir); err != nil {
		return "", Token{}, err
	}
	if bearer, err = newToken(gits); err != nil {
		return "", Token{}, err
	}
	if t, err = enter(gits, dir, Token{Name: name}, bearer, replaces, now); err != nil {
		return "", Token{}, err
	}
	return bearer, t, nil
}

// AddGitFile is AddGit for a person: the token goes to the new file out (O_EXCL, 0600), as with Add.
func AddGitFile(dir, name, out string, now time.Time) (Token, error) {
	if err := gitFolder(dir); err != nil {
		return Token{}, err
	}
	return add(gits, dir, Token{Name: name}, out, now)
}

// RevokeGit revokes the live git token of the instance name.
func RevokeGit(dir, name string, now time.Time) error {
	if err := gitFolder(dir); err != nil {
		return err
	}
	return revoke(gits, dir, name, now)
}

// RevokeGitID revokes the git token with this id. One that is revoked already stays as it is, and is no error.
func RevokeGitID(dir, id string, now time.Time) error {
	if err := gitFolder(dir); err != nil {
		return err
	}
	return locked(gits, dir, func(f *file) (bool, error) {
		for i := range f.Tokens {
			if f.Tokens[i].ID != id {
				continue
			}
			if f.Tokens[i].Revoked() {
				return false, nil
			}
			at := now.UTC()
			f.Tokens[i].RevokedAt = &at
			return true, nil
		}
		return false, errors.New("no git token with that id")
	})
}

// ListGit returns every git token entry, revoked ones included.
func ListGit(dir string) ([]Token, error) {
	f, _, err := read(gits, filepath.Join(dir, GitFileName))
	return f.Tokens, err
}

// gitFolder refuses a folder that isn't this user's, as the file would then be somebody else's than serve's, and one that
// others can write to, box-serve among them.
func gitFolder(dir string) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || !ok || int(st.Uid) != getuid() || fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s must be a folder that is owned by this user, the one that runs reef serve, and that nobody else can write to", dir)
	}
	return nil
}

// GitRegistry is box-serve's view of the git tokens: a Registry with a Lookup of its own.
type GitRegistry struct{ r *Registry }

// OpenGitRegistry opens the git tokens in dir, for a user that isn't their writer: a file that this user owns is refused,
// unless own says that it may be (a test has one user only).
func OpenGitRegistry(dir string, own bool, logf func(format string, a ...any)) *GitRegistry {
	k := gits
	k.fileOK = func(fi os.FileInfo) error {
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !fi.Mode().IsRegular() || !ok || fi.Mode().Perm()&0o022 != 0 || int(st.Uid) == getuid() && !own {
			return errors.New("it must be a regular file of another user, and nobody else may write to it")
		}
		return nil
	}
	r := &Registry{path: filepath.Join(dir, k.file), k: k, now: time.Now, mem: map[string]Token{}, Logf: logf}
	r.Check()
	return &GitRegistry{r}
}

// Lookup is the live token that bearer is, as the file has it now, or ErrUnknown. Any other error is the file's. The
// bearer's hash is compared with that of each live token, in a time that says nothing of how much of it was right.
func (g *GitRegistry) Lookup(bearer string) (Token, error) {
	err := g.r.Check()
	h := []byte(Hash(bearer))
	g.r.mu.Lock()
	defer g.r.mu.Unlock()
	if err != nil {
		return Token{}, err
	}
	var is Token
	for _, t := range g.r.byHash {
		if subtle.ConstantTimeCompare(h, []byte(t.SHA256)) == 1 {
			is = t
		}
	}
	if is.ID == "" {
		return Token{}, ErrUnknown
	}
	return is, nil
}
