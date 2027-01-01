package main

// cuttle builder promote: an instance that follows becomes the builder. No command line reaches it yet: cuttle serve
// can't work as the builder on the state folder of an instance that followed.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/joyautomation/cuttle/internal/follow"
	"github.com/joyautomation/cuttle/internal/gitws"
	"github.com/joyautomation/cuttle/internal/goahead"
	"github.com/joyautomation/cuttle/internal/remote"
)

type promoteOpts struct{ state, key, url, tokenFile string }

func builderCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, "usage: cuttle builder promote --state <dir> --signing-key <file> --remote <url> --remote-token-file <file>   (on the instance that becomes the builder, with cuttle serve stopped)")
		return 2
	}
	if len(args) == 0 || args[0] != "promote" {
		return usage()
	}
	var o promoteOpts
	fs := flag.NewFlagSet("builder promote", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.state, "state", "", "this instance's state folder")
	fs.StringVar(&o.key, "signing-key", "", "this instance's own private key (cuttle builder-key new)")
	fs.StringVar(&o.url, "remote", "", "the git server, https://... or file:///...")
	fs.StringVar(&o.tokenFile, "remote-token-file", "", "the git server's token (ours, mode 0600), one that can push")
	if fs.Parse(args[1:]) != nil || fs.NArg() > 0 || o.state == "" || o.key == "" || o.url == "" || o.tokenFile == "" {
		return usage()
	}
	if err := promote(ctx, o, stdin, stdout, stderr); err != nil {
		fmt.Fprintln(stderr, "cuttle builder promote:", printable(err.Error()))
		return 1
	}
	return 0
}

// printable is s on one line and without control characters: a git server's words in it could repaint the lines above.
func printable(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }), " ")
}

func promote(ctx context.Context, o promoteOpts, stdin io.Reader, stdout, stderr io.Writer) error {
	if _, err := os.Stat(o.state); err != nil { // a wrong path makes no folder
		return fmt.Errorf("--state: %w", err)
	}
	state, lock, err := openState(o.state)
	if err != nil {
		return err
	}
	defer lock.Close()
	logf := func(format string, a ...any) {
		fmt.Fprintln(stderr, printable(strings.TrimPrefix(fmt.Sprintf(format, a...), "cuttle serve: ")))
	}
	dir := follow.OpenDir(state)
	f := &follow.Follower{Dir: dir, Logf: logf}
	if err := f.Open(); err != nil {
		return err
	}
	if err := keyPlaces([]string{o.key}, state); err != nil {
		return err
	}
	key, err := goahead.ReadPrivate(o.key)
	if err != nil {
		return err
	}
	scratch := filepath.Join(state, "remote")
	push, err := remote.New(remote.Config{NoCI: true, URL: o.url, TokenFile: o.tokenFile, GitDir: dir.Repo(), Scratch: scratch})
	if err != nil {
		return err
	}
	reader, err := remote.NewReader(o.url, o.tokenFile, dir.Repo(), scratch)
	if err != nil {
		return err
	}
	if !reader.LimitsHold(ctx) {
		logf(noLimits)
	}
	repo, err := gitws.OpenFollowing(ctx, dir.Repo(), filepath.Join(state, "git"), logf)
	if err != nil {
		return fmt.Errorf("this instance's own repo: %w", err)
	}
	f.Server, f.Repo = reader, repo
	r, already, err := f.Promote(ctx, key, repo, push, func(now goahead.Record) error {
		sayPromote(stdout, now, f.Name(), dir.Builders())
		fmt.Fprintf(stdout, "\nTo make %s the builder, type its name: ", f.Name())
		l, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && l == "" || strings.TrimSpace(l) != f.Name() {
			fmt.Fprintln(stdout)
			return errors.New("not confirmed: nothing was signed")
		}
		return nil
	})
	if err != nil {
		return err
	}
	if already {
		fmt.Fprintf(stdout, "%s is the builder already, since term %d. The newest go-ahead is its number %d.\n", r.Builder, r.Term, r.Number)
		return nil
	}
	fmt.Fprintf(stdout, "%s is the builder now: the git server has its go-ahead number %d (term %d), with the versions above.\n", r.Builder, r.Number, r.Term)
	return nil
}

// sayPromote is what a person reads before they make the instance me the builder. What matters most comes first.
func sayPromote(w io.Writer, now goahead.Record, me string, held []goahead.PublicKey) {
	for _, i := range now.Instances {
		if i.Commit != now.Instances[0].Commit {
			fmt.Fprint(w, "THE INSTANCES ARE ON DIFFERENT VERSIONS, see below: a change is halfway, or one of them was held back from it.\nEach stays where it is until a person decides.\n\n")
			break
		}
	}
	fmt.Fprintf(w, `The builder is %[1]s. If it can still be reached, look at its page first. From here nobody can see:
  - which requests are open there. They don't come along, and neither do its runners, services and agents.
  - whether a change is on its way there, or approved and not sent yet.
  - what the other instances really run. They report to %[1]s. Below is only what they may run.
Once %[2]s is the builder, %[1]s signs nothing more, if its cuttle serve was started with the public key of %[2]s
(--builder-key). If it wasn't, it calls this go-ahead somebody else's, and its log says how to put its own back: don't.

`, now.Builder, me)
	fmt.Fprintf(w, "The newest go-ahead on the git server: number %d (term %d) of %s, by %s\n", now.Number, now.Term, now.At, now.Builder)
	for _, i := range now.Instances {
		fmt.Fprintf(w, "  %s may run %s\n", i.Name, i.Commit)
	}
	fmt.Fprintf(w, "%s signs the next one with the same versions.\n\n", me)
	fmt.Fprintln(w, "The builders' keys that this instance holds:")
	for _, k := range held {
		fmt.Fprintf(w, "  %s (%s)\n", k.ID(), k.Builder)
	}
	fmt.Fprintf(w, "An instance that joined without the key of %s goes on with what it runs and obeys nothing that %s signs,\nuntil it joins again with a file that names it. This can't be seen from here either.\n", me, me)
}
