package main

// A builder whose repo is from a copy: its start, and reef builder catch-up.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/store"
)

// notStarted is before the reason of a start that ends before it touches a unit.
const notStarted = "No unit was started, and controllers that still run were left as they are. "

// own looks whether the builder's repo is from a copy, and keeps a new marker when nothing says so. Only where another
// instance may run units: with one alone, nobody else can have them. It asks no server.
func (b *building) own(ctx context.Context) error {
	head, err := b.deps.Repo.Head(ctx)
	if err == nil && !remote.Several(ctx, b.deps.Repo, head) {
		return nil
	}
	o := follow.OpenRepoMark(b.o.Repo, b.o.State)
	if why := o.Copied(); why != "" {
		return fmt.Errorf(notStarted+"This builder's system repo is from a copy: %s. Since then another instance may have got units that ran here. "+
			"Run reef builder catch-up, which asks the git server what is newer and asks you whether another machine runs as %s "+
			"(see \"Put a builder back from a copy\" in docs/Git-server.md, also for a git server that is gone for good)", why, b.o.Name)
	}
	if err := o.Renew(); err != nil { // the old one still holds
		b.tokens.Logf("reef serve: WARNING: the marker that tells a repo from a copy can't be renewed: %v", err)
	} else if o.Blind() {
		b.tokens.Logf("reef serve: WARNING: this file system doesn't show whether the system repo was put back from a copy. Before you put one back, read \"Put a builder back from a copy\" in docs/Git-server.md")
	}
	return nil
}

type catchUpOpts struct {
	repo, state, remote, tokenFile, key, name string
	others                                    stringList
	gone                                      bool
	step                                      func(string) // tests: called after each step that changes something
}

const catchUpUsage = `usage: reef builder catch-up --repo <repo> --state <dir> --remote <url> --remote-token-file <file> --signing-key <file>.pub
         [--builder-key <file>.pub]...
On a builder whose system repo or state folder was put back from a copy, with reef serve stopped. It takes over what the git
server has from this builder, and never signs or pushes. For a system that never had a signing key:
         reef builder catch-up --repo <repo> --state <dir> --name <this instance>
With --server-gone beside the first form, for a git server that is gone for good: it asks for each unit here whether that runs
nowhere else, and then reef serve starts them on the version that the copy has.`

func catchUpCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	o := catchUpOpts{step: func(string) {}}
	fs := flag.NewFlagSet("builder catch-up", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.repo, "repo", "", "the system repo, as for reef serve")
	fs.StringVar(&o.state, "state", "", "reef serve's state folder")
	fs.StringVar(&o.remote, "remote", "", "the git server, https://... or file:///...")
	fs.StringVar(&o.tokenFile, "remote-token-file", "", "the git server's token (ours, mode 0600); one that can only read is enough")
	fs.StringVar(&o.key, "signing-key", "", "this builder's public key, its .pub file")
	fs.Var(&o.others, "builder-key", "another builder's public key, its .pub file (repeat for each)")
	fs.StringVar(&o.name, "name", "", "this instance, where nothing was ever signed")
	fs.BoolVar(&o.gone, "server-gone", false, "the git server is gone for good: start the units on what the copy has, once you have typed each one's name")
	signs := func() bool { return o.remote != "" && o.tokenFile != "" && o.key != "" && o.name == "" }
	alone := func() bool {
		return o.name != "" && !o.gone && o.remote == "" && o.tokenFile == "" && o.key == "" && len(o.others) == 0
	}
	if fs.Parse(args) != nil || fs.NArg() > 0 || o.repo == "" || o.state == "" || !signs() && !alone() {
		fmt.Fprintln(stderr, catchUpUsage)
		return 2
	}
	if err := catchUp(ctx, o, stdin, stdout); err != nil {
		fmt.Fprintln(stderr, "reef builder catch-up:", printable(err.Error()))
		return 1
	}
	return 0
}

func catchUp(ctx context.Context, o catchUpOpts, stdin io.Reader, stdout io.Writer) (err error) {
	for _, d := range []string{o.repo, o.state} { // a wrong path makes no folder
		if _, err := os.Stat(d); err != nil {
			return err
		}
	}
	state, lock, err := openState(o.state)
	if errors.Is(err, serve.ErrStateInUse) {
		return errors.New("stop reef serve first: it runs on this state folder. Nothing was changed")
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	repoDir, err := filepath.Abs(o.repo)
	if err != nil {
		return err
	}
	logf := func(f string, a ...any) {
		fmt.Fprintln(stdout, printable(strings.TrimPrefix(fmt.Sprintf(f, a...), "reef serve: ")))
	}
	repo, err := gitws.OpenFollowing(ctx, repoDir, filepath.Join(state, "git"), logf)
	if err != nil {
		return err
	}
	defer func() { // what wasn't taken
		ctx := context.WithoutCancel(ctx)
		err = errors.Join(err, repo.SweepFetch(ctx))
	}()
	if err := repo.SweepFetch(ctx); err != nil { // of one that was killed
		return err
	}
	head, err := repo.Head(ctx)
	if err != nil {
		return err
	}
	if o.gone {
		return serverGone(ctx, o, repo, repoDir, state, head, stdin, stdout)
	}
	var n remote.Newer
	name := o.name
	if name != "" {
		refs, err := repo.GoRefs(ctx)
		if err != nil {
			return err
		}
		if len(refs) > 0 {
			return errors.New("this builder has signed go-aheads: give --remote, --remote-token-file and --signing-key in place of --name")
		}
		if names, err := repo.InstancesAt(ctx, head); err != nil {
			return err
		} else if !slices.Contains(names, name) {
			return fmt.Errorf("--name: system.yaml has no instance %s", name)
		}
	} else if name, n, err = newer(ctx, o, repo, repoDir, state, head); err != nil {
		return err
	}
	if err := sayCatchUp(ctx, stdout, repo, state, name, head, n); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "\nNo other machine runs as %[1]s: the one that did is switched off, or its reef serve and its units are stopped for good.\nIf one still runs, two controllers will drive the same outputs. Type %[1]s: ", name)
	l, rerr := bufio.NewReader(stdin).ReadString('\n')
	if rerr != nil && l == "" || strings.TrimSpace(l) != name {
		fmt.Fprintln(stdout)
		return errors.New("not confirmed: nothing was taken over")
	}
	// In this order: killed at any step, the next start finds the git server ahead, or the old marker, and starts nothing. The
	// same command goes on from there. The list comes first: the copy's own one would call an instance new that joined since.
	if err := follow.OpenGiven(repoDir).Doubt(); err != nil {
		return fmt.Errorf("the list of the instances that got a join file: %w", err)
	}
	o.step("list")
	if n.Tip != "" {
		if err := repo.KeepGoAhead(ctx, n.Tip); err != nil {
			return err
		}
		o.step("kept")
		if err := repo.SetGoRef(ctx, "go", n.Tip); err != nil {
			return err
		}
		o.step("go-ahead")
	}
	if n.Main != "" {
		if err := repo.BringMain(ctx, n.Main); err != nil {
			return err
		}
		o.step("main")
	}
	if err := follow.OpenRepoMark(repoDir, state).Renew(); err != nil {
		return fmt.Errorf("your word can't be saved, so run the same command again: %w", err)
	}
	o.step("marker")
	fmt.Fprintln(stdout, "\nDone. Start reef serve again, as before. Nothing was signed, and nothing was sent to the git server.")
	return nil
}

// askedWith gives what the git server is asked with, and the keys given, with this builder's first.
func askedWith(o catchUpOpts, repoDir, state string) (own goahead.PublicKey, keys *goahead.Keys, r *remote.Reader, err error) {
	var all []goahead.PublicKey
	for _, p := range append([]string{o.key}, o.others...) {
		k, err := goahead.ReadPublic(p)
		if err != nil {
			return own, nil, nil, err
		}
		all = append(all, k)
	}
	if keys, err = goahead.NewKeys(all...); err != nil {
		return own, nil, nil, err
	}
	if r, err = remote.NewReader(o.remote, o.tokenFile, repoDir, filepath.Join(state, "remote")); err != nil {
		return own, nil, nil, errors.New(strings.ReplaceAll(err.Error(), "--follow", "--remote"))
	}
	return all[0], keys, r, nil
}

// newer looks at the git server, and fetches what the repo lacks, apart from the repo's own. What it gives is verified: the
// go-ahead by this builder's key, and main by the go-ahead.
func newer(ctx context.Context, o catchUpOpts, repo *gitws.Repo, repoDir, state, head string) (name string, n remote.Newer, err error) {
	own, keys, reader, err := askedWith(o, repoDir, state)
	if err != nil {
		return "", n, err
	}
	name = own.Builder
	if n, err = reader.Newer(ctx, repo, own, keys, head); err != nil {
		if _, _, gone := reader.Gone(ctx); gone == nil {
			err = fmt.Errorf("%w. Wait for the git server if it is only away. If it is gone for good, run the same command with --server-gone", err)
		}
		return "", n, err
	}
	if n.Tip != "" {
		if err := reader.Fetch(ctx); err != nil {
			return "", n, err
		}
		if at, err := repo.Fetched(ctx); err != nil {
			return "", n, err
		} else if at != n.Tip {
			return "", n, remote.ErrMoved
		}
	}
	if n.Main == "" {
		return name, n, nil
	}
	if in, err := repo.After(ctx, n.Main, head); err != nil {
		return "", n, err
	} else if !in {
		return "", n, fmt.Errorf("main here, %s, has changes that the git server's, %s, hasn't, so it can't be taken over: see \"Put a builder back from a copy\" in docs/Git-server.md", head, n.Main)
	}
	files, err := repo.FilesSum(ctx, n.Main)
	if err != nil {
		return "", n, err
	}
	for _, i := range n.Record.Instances {
		if i.Commit == n.Main && i.Files != files {
			return "", n, errors.New("the files of the git server's main aren't those that were signed")
		}
	}
	return name, n, nil
}

// sayCatchUp is what a person reads before they say that no other machine runs as name.
func sayCatchUp(ctx context.Context, w io.Writer, repo *gitws.Repo, state, name, head string, n remote.Newer) error {
	fmt.Fprintf(w, "instance: %s\n", name)
	switch {
	case n.Over:
		fmt.Fprintf(w, "%s was made the builder since (term %d, go-ahead number %d). Nothing is taken over from it here: this instance can follow it\n"+
			"(see \"Make it the builder, when the builder is lost\" in docs/Git-server.md). If you start it as before, its units start on %s, as in the copy.\n", n.Record.Builder, n.Record.Term, n.Record.Number, head)
		return nil
	case n.Record.Number == 0:
		fmt.Fprintf(w, "Nothing was ever signed here, so there is no go-ahead to compare. main is %s.\n", head)
		return nil
	}
	known := "none"
	if n.Known > 0 {
		known = fmt.Sprintf("number %d", n.Known)
	}
	fmt.Fprintf(w, "the last go-ahead known here: %s\nthe git server's, with this builder's key: number %d of %s\n", known, n.Record.Number, n.Record.At)
	halfway := false
	for _, i := range n.Record.Instances {
		fmt.Fprintf(w, "  %s may run %s\n", i.Name, i.Commit)
		halfway = halfway || i.Commit != n.Record.Instances[0].Commit
	}
	if halfway {
		fmt.Fprintf(w, "THE INSTANCES ARE ON DIFFERENT VERSIONS: a change was halfway. The units of %s start on main all the same, as the copy doesn't know of it.\n", name)
	}
	if n.Main == "" {
		fmt.Fprintf(w, "main here, %s, has all that the git server's has.\n", head)
		return nil
	}
	fmt.Fprintf(w, "main here: %s\nthe git server's: %s, which is taken over\n", head, n.Main)
	return missing(ctx, w, repo, state, head, n.Main)
}

// missing names the requests of the changes between the two versions, and what the request store here says of each.
func missing(ctx context.Context, w io.Writer, repo *gitws.Repo, state, from, to string) error {
	ms, err := repo.MergesBetween(ctx, from, to)
	if err != nil || len(ms) == 0 {
		return err
	}
	s, err := store.OpenState(state)
	if err != nil {
		return err
	}
	defer s.Close()
	all, err := s.List()
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "The requests of those changes, newest first:")
	for _, m := range ms {
		says := "not here any more: its card is lost, its change isn't"
		if i := slices.IndexFunc(all, func(r store.Request) bool { return r.ID == m.ID }); i >= 0 {
			says = "here as " + string(all[i].State) + ", from before it was merged"
		}
		fmt.Fprintf(w, "  %s (%s)\n", m.ID, says)
	}
	return nil
}
