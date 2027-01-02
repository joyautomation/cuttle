package main

// CI/CD mode's flags and the askpass helper.

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/gatebrowser"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/sandbox"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/unitmoves"
)

func init() {
	register("git-askpass", "git's credential helper for --remote (run by git, not by hand)", func(args []string) int {
		if len(args) != 1 {
			return 2
		}
		if err := remote.Askpass(args[0], os.Getenv, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	})
}

// remoteFlags are serve's flags for CI/CD mode. With --remote unset, none
// of the others may be set: a half-configured second gate must not look
// like a configured one.
type remoteFlags struct {
	url, tokenFile, api, repo *string
	noCI                      *bool
	checks                    *stringList
	signingKey                *string
	builderKeys               *stringList
	poll, start, timeout      *time.Duration
}

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func addRemoteFlags(fs *flag.FlagSet) *remoteFlags {
	f := &remoteFlags{checks: &stringList{}, builderKeys: &stringList{}}
	f.url = fs.String("remote", "", "CI/CD mode: the git remote an approved change is pushed to, https://... or file:///...")
	f.tokenFile = fs.String("remote-token-file", "", "the remote's token (ours, mode 0600); never on a command line")
	f.api = fs.String("remote-ci-api", "", "the CI API base (default https://api.github.com, only when the remote is on github.com; required otherwise; plain http only on loopback)")
	f.repo = fs.String("remote-ci-repo", "", "owner/repo on the CI API (default: from the https URL)")
	fs.Var(f.checks, "remote-ci-check", "a CI check that must pass (repeat for each); at least one is required without --remote-no-ci")
	f.signingKey = fs.String("signing-key", "", "this builder's private key (reef builder-key new): every push of main then takes a signed go-ahead for the instances along. Needs --remote")
	fs.Var(f.builderKeys, "builder-key", "another builder's public key, its .pub file (repeat for each). Needs --signing-key")
	f.noCI = fs.Bool("remote-no-ci", false, "the git server has no CI: wait for none. Reef's own checks stay. Not with --remote-ci-*")
	f.poll = fs.Duration("remote-ci-poll", 10*time.Second, "how often CI is read")
	f.start = fs.Duration("remote-ci-start", 3*time.Minute, "a required check must appear within this")
	f.timeout = fs.Duration("remote-ci-timeout", 30*time.Minute, "CI must finish within this")
	return f
}

// build returns nil for no remote. It refuses anything fail-open.
func (f *remoteFlags) build(fs *flag.FlagSet, repo, state string) (builder.Remote, builder.RemoteTimes, error) {
	var times builder.RemoteTimes
	if *f.url == "" {
		var stray []string
		fs.Visit(func(x *flag.Flag) {
			if strings.HasPrefix(x.Name, "remote-") || x.Name == "signing-key" || x.Name == "builder-key" {
				stray = append(stray, "--"+x.Name)
			}
		})
		if len(stray) > 0 {
			return nil, times, fmt.Errorf("%s set without --remote", strings.Join(stray, ", "))
		}
		return nil, times, nil
	}
	if *f.noCI {
		var both []string
		fs.Visit(func(x *flag.Flag) {
			if strings.HasPrefix(x.Name, "remote-ci-") {
				both = append(both, "--"+x.Name)
			}
		})
		if len(both) > 0 {
			return nil, times, fmt.Errorf("--remote-no-ci says that the git server has no CI: give it or %s, not both", strings.Join(both, ", "))
		}
	}
	if *f.poll < 200*time.Millisecond || *f.poll > time.Minute {
		return nil, times, fmt.Errorf("--remote-ci-poll must be 200ms to 1m")
	}
	if *f.start < time.Second || *f.start > time.Hour || *f.timeout < *f.start || *f.timeout > 24*time.Hour {
		return nil, times, fmt.Errorf("--remote-ci-start must be 1s to 1h and --remote-ci-timeout from there to 24h")
	}
	gitDir, err := filepath.Abs(repo)
	if err != nil {
		return nil, times, err
	}
	r, err := remote.New(remote.Config{NoCI: *f.noCI, URL: *f.url, TokenFile: *f.tokenFile, APIBase: *f.api, Repo: *f.repo,
		Checks: *f.checks, GitDir: gitDir, Scratch: filepath.Join(state, "remote")})
	if err != nil {
		return nil, times, err
	}
	return r, builder.RemoteTimes{Poll: *f.poll, Start: *f.start, Timeout: *f.timeout}, nil
}

// signingKeys are the keys that serve was given. The zero value: none.
type signingKeys struct {
	key    *goahead.PrivateKey
	others []goahead.PublicKey
}

// otherKey is the error for another instance's key.
type otherKey struct{ of, name string }

func (e otherKey) Error() string {
	return fmt.Sprintf("--signing-key is the key of %s, and this instance is %s", e.of, e.name)
}

// keys reads the key files, for the instance name. state and repo are serve's own folders:
// a key in one of them, or where a sandbox can read, is refused.
func (f *remoteFlags) keys(name, repo, state string) (signingKeys, error) {
	var k signingKeys
	if *f.signingKey == "" {
		if len(*f.builderKeys) > 0 {
			return k, fmt.Errorf("--builder-key needs --signing-key, this builder's own key")
		}
		return k, nil
	}
	if err := keyPlaces(append([]string{*f.signingKey}, *f.builderKeys...), repo, state); err != nil {
		return k, err
	}
	key, err := goahead.ReadPrivate(*f.signingKey)
	if err != nil {
		return k, err
	}
	if key.Builder != name {
		return k, otherKey{key.Builder, name}
	}
	k.key = key
	for _, p := range *f.builderKeys {
		o, err := goahead.ReadPublic(p)
		if err != nil {
			return k, err
		}
		k.others = append(k.others, o)
	}
	_, err = goahead.NewKeys(append([]goahead.PublicKey{key.Public()}, k.others...)...)
	return k, err
}

// unlikeSaved is a line for the log of a builder's start where reef builder promote has saved what to build with, and
// these flags say something else. "" for none. The flags count.
func (f *remoteFlags) unlikeSaved(state string) string {
	was, err := follow.OpenDir(state).Builds()
	if err != nil { // none, or a start with --follow says what is wrong with it
		return ""
	}
	path := func(p string) string {
		if abs, err := filepath.Abs(p); err == nil && p != "" {
			return abs
		}
		return p
	}
	sorted := func(l []string) []string { return slices.Compact(slices.Sorted(slices.Values(l))) }
	var other []string
	for _, x := range []struct {
		flag string
		same bool
	}{
		{"--signing-key", path(*f.signingKey) == was.SigningKey},
		{"--remote", *f.url == was.Remote},
		{"--remote-token-file", path(*f.tokenFile) == was.TokenFile},
		{"--remote-no-ci", *f.noCI == was.NoCI},
		{"--remote-ci-check", slices.Equal(sorted(*f.checks), sorted(was.Checks))},
		{"--remote-ci-api", *f.api == was.CIAPI},
		{"--remote-ci-repo", *f.repo == was.CIRepo},
	} {
		if !x.same {
			other = append(other, x.flag)
		}
	}
	if len(other) == 0 {
		return ""
	}
	return fmt.Sprintf("what it builds with now isn't what was given to reef builder promote: %s. What this start was given counts. A start with --follow goes by what was given then", strings.Join(other, ", "))
}

// keyPlaces refuses a key file in one of own, serve's folders, or where a sandbox can read.
func keyPlaces(files []string, own ...string) error {
	away := append(own, sandbox.HostPaths()...)
	if root, err := gatebrowser.DefaultRoot(); err == nil {
		away = append(away, root)
	}
	for _, p := range files {
		if err := remote.KeyPlace(p, away); err != nil {
			return err
		}
	}
	return nil
}

// noLimits is for the log of a machine where remote.LimitsHold says no.
const noLimits = "reef serve: WARNING: this machine doesn't hold git to a limit on its memory. So the git server can make it take all there is: use one that you trust"

// giveKeys has rem sign with the keys from now on, for those that who allows. state is serve's state
// folder. Nothing is signed by it.
func giveKeys(rem builder.Remote, k signingKeys, who remote.Who, repo *gitws.Repo, state string, logf func(string, ...any)) error {
	r, ok := rem.(*remote.Remote)
	switch {
	case !ok: // no remote
		return nil
	case k.key == nil:
		r.WithoutKey(repo, logf)
		return nil
	}
	if err := r.Sign(repo, k.key, k.others, logf); err != nil {
		return err
	}
	r.Order(who)
	r.NoteMoves(func(x goahead.Record) error {
		return unitmoves.MarkFor(state, unitmoves.Box{Name: k.key.Builder, Had: func(unit string) bool { return hadHere(state, unit) }}, x)
	},
		func() ([]goahead.Move, error) { return unitmoves.Ordered(state) })
	return nil
}

// hadHere reports whether the unit ran here by the files of the state folder: what it took as an instance that follows,
// which a builder that was made one goes on with, or a run of it where no instance ever joined.
func hadHere(state, unit string) bool {
	if had, joined := follow.OpenDir(state).Had(unit); joined {
		return had
	}
	return serve.Ran(state, unit)
}

// startSigning looks once at what the git server has. That look can sign and push, so giveKeys was there before it.
// warn is for the log. An error ends serve.
func startSigning(ctx context.Context, rem builder.Remote, k signingKeys, repo *gitws.Repo, logf func(string, ...any)) (warn string, err error) {
	r, ok := rem.(*remote.Remote)
	if !ok {
		return "", nil // no remote
	}
	if !r.LimitsHold(ctx) {
		logf(noLimits)
	}
	head, err := repo.Head(ctx)
	if err != nil {
		return "", err
	}
	if k.key == nil {
		return r.StartWithoutKey(ctx, head)
	}
	ctx, cancel := context.WithTimeout(ctx, builder.StartProbe)
	defer cancel()
	return r.StartSigning(ctx, head)
}
