// Package runnertoken keeps the runner tokens: the file
// <state>/runners.json, which `reef runner-token` alone writes, and
// the Registry serve checks a bearer against on every runner call.
//
// It keeps the service tokens the same way, in a file of
// their own, <state>/services.json, written by `reef service-token`
// alone. A service token has its own prefix and file, so it is never a
// runner token, or the reverse.
//
// And the personal access tokens, in
// <state>/pats.json, written by `reef pat` alone. Each has an owner, who
// its holder's agent acts as, and always an expiry.
//
// And the instance tokens, in <state>/instances.json, written by
// `reef instance-token` alone. Each is named after the instance that reports with it.
//
// And the git tokens (git.go), in a folder of their own, as another user reads those.
//
// The file holds each token's SHA-256, never the token. It is mode 0600 but for the git tokens',
// written atomically (temp file, fsync, rename, fsync of the directory)
// under a lock file of its own. A revoked entry is kept, so an id is never
// reused.
package runnertoken

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/joyautomation/reef/internal/runnerapi"
)

// FileName is the token file's name in the state dir.
const FileName = "runners.json"

// ServiceFileName is the service token file's name in the state dir.
const ServiceFileName = "services.json"

// ServiceTokenPrefix starts every service token.
const ServiceTokenPrefix = "reef_svc_"

// PATFileName is the personal access token file's name in the state dir.
const PATFileName = "pats.json"

// PATPrefix starts every personal access token.
const PATPrefix = "reef_pat_"

// InstanceFileName is the instance token file's name in the state dir.
const InstanceFileName = "instances.json"

// InstancePrefix starts every instance token.
const InstancePrefix = "reef_inst_"

// How long a personal access token lives, in days. There is no token
// without an expiry.
const (
	DefaultPATDays = 90
	MaxPATDays     = 365
)

// kind is one token file: runners, services or personal access tokens.
// entryOK checks what an entry of it holds besides its id, name and hash.
type kind struct {
	file, prefix, idPrefix, what string
	entryOK                      func(Token) bool
	mode                         os.FileMode             // as it is written, 0: 0600
	fileOK                       func(os.FileInfo) error // nil: checkFile with mode
}

func (k kind) perm() os.FileMode {
	if k.mode == 0 {
		return 0o600
	}
	return k.mode
}

var (
	runners  = kind{file: FileName, prefix: runnerapi.TokenPrefix, idPrefix: "rt-", what: "runner", entryOK: runnerEntry}
	services = kind{file: ServiceFileName, prefix: ServiceTokenPrefix, idPrefix: "st-", what: "service", entryOK: serviceEntry}
	pats     = kind{file: PATFileName, prefix: PATPrefix, idPrefix: "pt-", what: "personal access", entryOK: patEntry}
	insts    = kind{file: InstanceFileName, prefix: InstancePrefix, idPrefix: "it-", what: "instance", entryOK: instanceEntry}
)

// runnerEntry: a runner token has a login mode, an owner, and a scope its
// mode allows: a pool token on a subscription fails the whole file, as any
// bad entry does (a hand-edited file).
func runnerEntry(t Token) bool {
	return t.Auth.Valid() && runnerapi.ScopeOf(t.Scope, t.Auth) != "" && ValidName(t.Owner) && checkLabels(t.Labels) == nil && t.ExpiresAt == nil && !t.Requests
}

// serviceEntry: a service token has no login mode, scope, owner or labels.
func serviceEntry(t Token) bool { return t.Owner == "" && bare(t) && t.ExpiresAt == nil }

// instanceEntry: as bare as a service's, but for Requests.
func instanceEntry(t Token) bool {
	t.Requests = false
	return serviceEntry(t)
}

// patEntry: a personal access token has an owner and an expiry, at most
// MaxPATDays after it was made, and nothing of a runner's. An owner Reef
// no longer knows is Lookup's to refuse: it is one token's, not the file's.
func patEntry(t Token) bool {
	return ValidName(t.Owner) && bare(t) && t.ExpiresAt != nil && t.ExpiresAt.After(t.CreatedAt) &&
		!t.ExpiresAt.After(t.CreatedAt.AddDate(0, 0, MaxPATDays))
}

func bare(t Token) bool { return t.Auth == "" && t.Scope == "" && len(t.Labels) == 0 && !t.Requests }

// Owner is the one login user (front.User), and a token's owner when
// add names none.
const Owner = "admin"

// knownUser reports whether name is a user Reef knows, so a token may
// be issued for them (the
// owner must be an existing user). Today the one login user; users.yaml
// replaces this. A test seam.
var knownUser = func(name string) bool { return name == Owner }

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ValidName reports whether s may name a runner: the unit-name pattern, at
// most 63 characters.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// Token is one entry of a token file.
type Token struct {
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Owner string         `json:"owner"`
	Auth  runnerapi.Auth `json:"auth"`
	// Scope is personal or pool; "" on a token
	// from before scopes, read as its mode had it (runnerapi.ScopeOf).
	Scope runnerapi.Scope `json:"scope,omitempty"`
	// Labels are what the admin says of the runner, matched against the system repo's
	// runner-labels.yaml. Left out when there are none: a reef from
	// before them reads this file strictly, and refuses it all for one
	// labelled token.
	Labels    []string   `json:"labels,omitempty"`
	SHA256    string     `json:"sha256"` // hex, of the whole token string
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	// ExpiresAt is a personal access token's, and no other's.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// Requests is an instance token's right to file requests and list its own, and no other
	// token's. Left out when it isn't given: a reef from before it refuses the whole file for it.
	Requests bool `json:"requests,omitempty"`
}

// Revoked reports whether t was revoked.
func (t Token) Revoked() bool { return t.RevokedAt != nil }

// Expired reports whether t has an expiry that is past at now.
func (t Token) Expired(now time.Time) bool { return t.ExpiresAt != nil && !now.Before(*t.ExpiresAt) }

// Caller is t as the runner API's caller.
func (t Token) Caller() runnerapi.Caller {
	return runnerapi.Caller{TokenID: t.ID, Name: t.Name, Owner: t.Owner, Auth: t.Auth, Scope: t.Scope, Labels: t.Labels}
}

// checkLabels refuses a token's bad or too many labels.
func checkLabels(ls []string) error {
	if len(ls) > runnerapi.MaxRunnerLabels {
		return fmt.Errorf("%d labels: a runner has at most %d", len(ls), runnerapi.MaxRunnerLabels)
	}
	for _, l := range ls {
		if !runnerapi.ValidRunnerLabel(l) {
			return fmt.Errorf("%q is not a label (lowercase letters, digits, dot, dash, underscore; at most 63)", l)
		}
	}
	return nil
}

// cleanLabels is ls sorted, each once; nil for none.
func cleanLabels(ls []string) []string {
	ls = slices.Compact(slices.Sorted(slices.Values(ls)))
	if len(ls) == 0 {
		return nil
	}
	return ls
}

type file struct {
	Tokens []Token `json:"tokens"`
}

// Hash is the lookup key of a bearer: its SHA-256, hex.
func Hash(bearer string) string {
	s := sha256.Sum256([]byte(bearer))
	return hex.EncodeToString(s[:])
}

// New makes a token: runnerapi.TokenPrefix and 32 random bytes, base64url.
func New() (string, error) { return newToken(runners) }

func newToken(k kind) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return k.prefix + base64.RawURLEncoding.EncodeToString(b), nil
}

func newID(k kind) (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return k.idPrefix + hex.EncodeToString(b), nil
}

// ErrNotOurs is the error for a token file that isn't a regular file of
// ours with mode 0600.
var ErrNotOurs = errors.New("the token file must be a regular file owned by this user, mode 0600")

// getuid is this user's uid; a test seam, since a test can't chown.
var getuid = os.Getuid

// checkFile checks an open file (or lstat result) is ours, regular, and of k's mode.
func (k kind) checkFile(fi os.FileInfo) error {
	if k.fileOK != nil {
		return k.fileOK(fi)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || !ok || int(st.Uid) != getuid() || fi.Mode().Perm() != k.perm() {
		if k.perm() != 0o600 {
			return fmt.Errorf("the token file must be a regular file owned by this user, mode %04o", k.perm())
		}
		return ErrNotOurs
	}
	return nil
}

// read loads path. A missing file is no tokens.
func read(k kind, path string) (file, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return file{}, nil, nil
	}
	if err != nil {
		return file{}, nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return file{}, nil, err
	}
	if err := k.checkFile(fi); err != nil {
		return file{}, nil, err
	}
	var out file
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err := d.Decode(&out); err != nil {
		return file{}, nil, fmt.Errorf("%s doesn't parse: %w", k.file, err)
	}
	seen := map[string]bool{}
	for _, t := range out.Tokens {
		if t.ID == "" || seen[t.ID] || len(t.SHA256) != 64 || !k.entryOK(t) || !ValidName(t.Name) || !strings.HasPrefix(t.ID, k.idPrefix) {
			return file{}, nil, fmt.Errorf("%s: a bad entry (id %q)", k.file, t.ID)
		}
		seen[t.ID] = true
	}
	return out, fi, nil
}

// locked runs fn on the file under its lock file, and writes the result
// if fn returns true.
func locked(k kind, state string, fn func(*file) (bool, error)) error {
	lf, err := os.OpenFile(filepath.Join(state, k.file+".lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	path := filepath.Join(state, k.file)
	f, _, err := read(k, path)
	if err != nil {
		return err
	}
	write, err := fn(&f)
	if err != nil || !write {
		return err
	}
	if f.Tokens == nil {
		f.Tokens = []Token{}
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(state, ".tmp-"+strings.TrimSuffix(k.file, ".json")+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(k.perm()); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(state)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Spec is what add issues a runner token for.
type Spec struct {
	Name   string
	Auth   runnerapi.Auth
	Scope  runnerapi.Scope // "": what the mode had (api-key: pool, subscription: personal)
	Owner  string          // "": Owner
	Labels []string
}

// Add issues a runner token for s. It writes the token to out, created
// O_EXCL with mode 0600, and returns the entry. The token is printed
// nowhere. out is created before runners.json changes, and removed
// again if the entry can't be saved, so neither is left without the
// other. A pool token on a subscription is refused, as is an owner
// Reef doesn't know.
func Add(state string, s Spec, out string, now time.Time) (Token, error) {
	if !s.Auth.Valid() {
		return Token{}, fmt.Errorf("--auth must be %s or %s", runnerapi.AuthAPIKey, runnerapi.AuthSubscription)
	}
	if s.Scope != "" && !s.Scope.Valid() {
		return Token{}, fmt.Errorf("--scope must be %s or %s", runnerapi.ScopePersonal, runnerapi.ScopePool)
	}
	scope := runnerapi.ScopeOf(s.Scope, s.Auth)
	if scope == "" {
		return Token{}, fmt.Errorf("a pool runner uses an API key: a subscription runner is personal, and works only its owner's requests")
	}
	if s.Owner == "" {
		s.Owner = Owner
	}
	if !ValidName(s.Owner) || !knownUser(s.Owner) {
		return Token{}, fmt.Errorf("--owner %q is no user Reef knows", s.Owner)
	}
	if err := checkLabels(s.Labels); err != nil {
		return Token{}, fmt.Errorf("--label: %w", err)
	}
	return add(runners, state, Token{Name: s.Name, Auth: s.Auth, Scope: scope, Owner: s.Owner, Labels: cleanLabels(s.Labels)}, out, now)
}

// AddService issues a service token named name, as Add does a runner's:
// written to out (O_EXCL, 0600), printed nowhere, its hash in
// services.json. It has no login mode and no owner.
func AddService(state, name, out string, now time.Time) (Token, error) {
	return add(services, state, Token{Name: name}, out, now)
}

// AddPAT issues a personal access token named name for owner ("": Owner),
// good for days from now, as Add does a runner's: written to out (O_EXCL,
// 0600), printed nowhere, its hash in pats.json.
func AddPAT(state, name, owner string, days int, out string, now time.Time) (Token, error) {
	if owner == "" {
		owner = Owner
	}
	if !ValidName(owner) || !knownUser(owner) {
		return Token{}, fmt.Errorf("--owner %q is no user Reef knows", owner)
	}
	if days < 1 || days > MaxPATDays {
		return Token{}, fmt.Errorf("--days must be 1 to %d: every personal access token expires", MaxPATDays)
	}
	exp := now.UTC().AddDate(0, 0, days)
	return add(pats, state, Token{Name: name, Owner: owner, ExpiresAt: &exp}, out, now)
}

// AddInstance issues the token that the instance name reports with, as Add does a runner's:
// written to out (O_EXCL, 0600), printed nowhere, its hash in instances.json. requests gives it
// the right to file requests too. That is never changed on a token: another one takes its place.
func AddInstance(state, name string, requests bool, out string, now time.Time) (Token, error) {
	return add(insts, state, Token{Name: name, Requests: requests}, out, now)
}

// add issues a token of kind k as t says, which has no id, hash or time
// yet.
func add(k kind, state string, t Token, out string, now time.Time) (Token, error) {
	name := t.Name
	if !ValidName(name) {
		return Token{}, fmt.Errorf("the name must match %s", nameRE)
	}
	tok, err := newToken(k)
	if err != nil {
		return Token{}, err
	}
	of, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return Token{}, fmt.Errorf("--out: %w", err)
	}
	_, werr := of.WriteString(tok + "\n")
	if serr := of.Sync(); werr == nil {
		werr = serr
	}
	if cerr := of.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		t, werr = enter(k, state, t, tok, "", now)
	}
	if werr != nil {
		os.Remove(out)
		return Token{}, werr
	}
	return t, nil
}

// enter saves the entry t of the new token tok. A name has one live token at most. When that is the one with the id
// replaces, it is revoked in the same write; any other one is an error.
func enter(k kind, state string, t Token, tok, replaces string, now time.Time) (Token, error) {
	err := locked(k, state, func(f *file) (bool, error) {
		ids := map[string]bool{}
		at := now.UTC()
		for i, x := range f.Tokens {
			ids[x.ID] = true
			if x.Name != t.Name || x.Revoked() {
				continue
			}
			if x.ID != replaces {
				return false, fmt.Errorf("a %s named %q already has a token (revoke it first)", k.what, t.Name)
			}
			f.Tokens[i].RevokedAt = &at
		}
		id, err := newID(k)
		for err == nil && ids[id] {
			id, err = newID(k)
		}
		if err != nil {
			return false, err
		}
		t.ID, t.SHA256, t.CreatedAt = id, Hash(tok), at
		f.Tokens = append(f.Tokens, t)
		return true, nil
	})
	if err != nil {
		return Token{}, err
	}
	return t, nil
}

// SetLabels gives the unrevoked runner token named name these labels, in
// place of those it had; none clears them. The token itself stays, so the
// runner needs no new one.
func SetLabels(state, name string, labels []string) error {
	if err := checkLabels(labels); err != nil {
		return err
	}
	return locked(runners, state, func(f *file) (bool, error) {
		for i := range f.Tokens {
			if f.Tokens[i].Name == name && !f.Tokens[i].Revoked() {
				f.Tokens[i].Labels = cleanLabels(labels)
				return true, nil
			}
		}
		return false, fmt.Errorf("no unrevoked runner token named %q", name)
	})
}

// Revoke revokes the unrevoked token named name.
func Revoke(state, name string, now time.Time) error { return revoke(runners, state, name, now) }

// RevokeService revokes the unrevoked service token named name.
func RevokeService(state, name string, now time.Time) error {
	return revoke(services, state, name, now)
}

// RevokePAT revokes the unrevoked personal access token named name.
func RevokePAT(state, name string, now time.Time) error { return revoke(pats, state, name, now) }

// RevokeInstance revokes the unrevoked token of the instance name.
func RevokeInstance(state, name string, now time.Time) error { return revoke(insts, state, name, now) }

func revoke(k kind, state, name string, now time.Time) error {
	return locked(k, state, func(f *file) (bool, error) {
		for i := range f.Tokens {
			if f.Tokens[i].Name == name && !f.Tokens[i].Revoked() {
				at := now.UTC()
				f.Tokens[i].RevokedAt = &at
				return true, nil
			}
		}
		return false, fmt.Errorf("no unrevoked %s token named %q", k.what, name)
	})
}

// List returns every entry, revoked ones included.
func List(state string) ([]Token, error) {
	f, _, err := read(runners, filepath.Join(state, FileName))
	return f.Tokens, err
}

// ListServices returns every service token entry, revoked ones included.
func ListServices(state string) ([]Token, error) {
	f, _, err := read(services, filepath.Join(state, ServiceFileName))
	return f.Tokens, err
}

// ListPATs returns every personal access token entry, revoked and expired
// ones included.
func ListPATs(state string) ([]Token, error) {
	f, _, err := read(pats, filepath.Join(state, PATFileName))
	return f.Tokens, err
}

// ListInstances returns every instance token entry, revoked ones included.
func ListInstances(state string) ([]Token, error) {
	f, _, err := read(insts, filepath.Join(state, InstanceFileName))
	return f.Tokens, err
}

// Registry is serve's read-only view of a token file, plus serve's own
// in-memory development token (never written to disk, and kept apart so
// it survives a reload). It reloads the file when its identity (device,
// inode, size, mtime) changes. A file that fails its checks or doesn't
// parse fails closed: every lookup is refused, and Err says why.
type Registry struct {
	path string
	k    kind
	now  func() time.Time // a test seam, for a token's expiry

	mu      sync.Mutex
	loaded  bool
	ident   ident
	byHash  map[string]Token
	byID    map[string]Token
	err     error
	mem     map[string]Token // hash → the dev token
	Logf    func(format string, a ...any)
	loggedE string
}

// ident is what serve compares to see that the file changed: device,
// inode, size and mtime, plus mode and ctime, so a chmod that fixes
// a refused file is seen too.
type ident struct {
	dev, ino     uint64
	size         int64
	mtime, ctime int64
	mode         os.FileMode
	exists       bool
}

// OpenRegistry opens the registry for state. A bad file doesn't fail the
// open: it fails every lookup until it is fixed.
func OpenRegistry(state string) *Registry { return openRegistry(runners, state) }

// OpenServiceRegistry opens serve's view of services.json, as
// OpenRegistry does runners.json. Its Lookup accepts only a service token.
func OpenServiceRegistry(state string) *Registry { return openRegistry(services, state) }

// OpenPATRegistry opens serve's view of pats.json, as OpenRegistry does
// runners.json. Its Lookup accepts only a personal access token that hasn't
// expired and whose owner Reef knows.
func OpenPATRegistry(state string) *Registry { return openRegistry(pats, state) }

// OpenInstanceRegistry opens serve's view of instances.json, as OpenRegistry does
// runners.json. Its Lookup accepts only an instance token.
func OpenInstanceRegistry(state string) *Registry { return openRegistry(insts, state) }

func openRegistry(k kind, state string) *Registry {
	r := &Registry{path: filepath.Join(state, k.file), k: k, now: time.Now, mem: map[string]Token{}}
	r.Check()
	return r
}

// AddMemory registers a token that lives in this process only (serve's
// development runner). Its scope is the one its mode has.
func (r *Registry) AddMemory(name, token string, auth runnerapi.Auth, now time.Time) (Token, error) {
	if r.k.file != FileName {
		return Token{}, fmt.Errorf("no in-memory %s tokens", r.k.what)
	}
	scope := runnerapi.ScopeOf("", auth)
	if scope == "" {
		return Token{}, fmt.Errorf("no login mode %q", auth)
	}
	id, err := newID(r.k)
	if err != nil {
		return Token{}, err
	}
	t := Token{ID: "dev-" + id, Name: name, Owner: Owner, Auth: auth, Scope: scope, SHA256: Hash(token), CreatedAt: now.UTC()}
	r.mu.Lock()
	r.mem[t.SHA256] = t
	r.mu.Unlock()
	return t, nil
}

func identOf(fi os.FileInfo) ident {
	if fi == nil {
		return ident{}
	}
	id := ident{size: fi.Size(), mtime: fi.ModTime().UnixNano(), mode: fi.Mode(), exists: true}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		id.dev, id.ino, id.ctime = uint64(st.Dev), st.Ino, st.Ctim.Nano()
	}
	return id
}

// Check reloads the file if its identity changed. It returns the
// registry's error, if the file is bad.
func (r *Registry) Check() error {
	fi, lerr := os.Lstat(r.path)
	if errors.Is(lerr, os.ErrNotExist) {
		fi, lerr = nil, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	id := identOf(fi)
	if r.loaded && lerr == nil && id == r.ident {
		return r.err
	}
	r.loaded, r.ident = true, id
	if lerr != nil {
		return r.fail(lerr)
	}
	f, _, err := read(r.k, r.path)
	if err != nil {
		return r.fail(err)
	}
	r.byHash, r.byID, r.err, r.loggedE = map[string]Token{}, map[string]Token{}, nil, ""
	for _, t := range f.Tokens {
		r.byID[t.ID] = t
		if !t.Revoked() {
			r.byHash[t.SHA256] = t
		}
	}
	return nil
}

func (r *Registry) fail(err error) error {
	r.byHash, r.byID, r.err = map[string]Token{}, map[string]Token{}, err
	if msg := err.Error(); msg != r.loggedE && r.Logf != nil {
		r.loggedE = msg
		r.Logf("%s tokens: %s: %v; every %s call is refused until it is fixed", r.k.what, r.path, err, r.k.what)
	}
	return err
}

// ErrUnknown is Lookup's error for a bearer that names no live token.
var ErrUnknown = errors.New("unknown, expired or revoked token")

// Lookup checks a bearer: the file is reloaded if it changed, then the
// bearer's SHA-256 is looked up. The key is a hash of 256 random bits, so
// the map's timing tells nothing.
func (r *Registry) Lookup(bearer string) (Token, error) {
	if !strings.HasPrefix(bearer, r.k.prefix) {
		// The other kind's token, or none: its hash can't be in this
		// file anyway, but a prefix says so before the file is read.
		return Token{}, ErrUnknown
	}
	err := r.Check()
	h := Hash(bearer)
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.mem[h]; ok {
		return t, nil
	}
	if err != nil {
		return Token{}, err
	}
	if t, ok := r.byHash[h]; ok && r.good(t) {
		return t, nil
	}
	return Token{}, ErrUnknown
}

// good is what can change about a token while its file doesn't: it expires,
// or its owner is no user any more. Both are asked on every call. A runner
// token has no expiry, and its owner is checked when it is issued.
func (r *Registry) good(t Token) bool {
	return !t.Expired(r.now()) && (r.k.file != PATFileName || knownUser(t.Owner))
}

// Callers are the live runner tokens, as callers: every unrevoked one,
// and the in-memory one. With a broken file, only the last. The caller
// runs Check first when it wants a fresh read.
func (r *Registry) Callers() []runnerapi.Caller {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []runnerapi.Caller
	for _, m := range []map[string]Token{r.mem, r.byHash} {
		for _, t := range m {
			out = append(out, t.Caller())
		}
	}
	slices.SortFunc(out, func(a, b runnerapi.Caller) int { return strings.Compare(a.Name+"/"+a.TokenID, b.Name+"/"+b.TokenID) })
	return out
}

// Live reports whether the token with id is still good: known and
// unrevoked (the in-memory token always is), and the file not broken.
// The caller runs Check first when it wants a fresh read.
func (r *Registry) Live(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.mem {
		if t.ID == id {
			return true
		}
	}
	if r.err != nil {
		return false
	}
	t, ok := r.byID[id]
	return ok && !t.Revoked() && r.good(t)
}

// Named reports whether the name has a good token. The caller runs Check first when it wants a
// fresh read. With a broken file nobody has one.
func (r *Registry) Named(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.byHash {
		if t.Name == name && r.good(t) {
			return true
		}
	}
	return false
}
