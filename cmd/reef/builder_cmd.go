package main

// reef builder promote: an instance that follows becomes the builder, for when the builder is lost.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/serve"
)

func init() {
	register("builder", "make this instance the builder, for when the builder is lost (promote), or bring one up to date that was put back from a copy (catch-up)", func(args []string) int {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return builderCmd(ctx, args, os.Stdin, os.Stdout, os.Stderr)
	})
}

type promoteOpts struct {
	state, naut string
	builds      follow.Builds
	wait        time.Duration // for a serve to take it up
}

const promoteUsage = `usage: reef builder promote --state <dir> --by <your name> --signing-key <file> --remote <url> --remote-token-file <file>
         (--remote-ci-check <name>... [--remote-ci-api <url>] [--remote-ci-repo <owner/repo>] | --remote-no-ci)
On the instance that becomes the builder. Its reef serve can go on running, and its units do.`

func builderCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, promoteUsage)
		return 2
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, catchUpUsage)
	} else if args[0] == "catch-up" {
		return catchUpCmd(ctx, args[1:], stdin, stdout, stderr)
	}
	if len(args) == 0 || args[0] != "promote" {
		return usage()
	}
	o := promoteOpts{wait: 30 * time.Second}
	x := &o.builds
	fs := flag.NewFlagSet("builder promote", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.state, "state", "", "this instance's state folder")
	fs.StringVar(&o.naut, "naut", "naut", "the naut binary, when reef serve isn't running; else it is serve's")
	fs.StringVar(&x.By, "by", "", "who you are: the name is saved and shown, and nobody checks it")
	fs.StringVar(&x.SigningKey, "signing-key", "", "this instance's own private key (reef builder-key new)")
	fs.StringVar(&x.Remote, "remote", "", "the git server, https://... or file:///...")
	fs.StringVar(&x.TokenFile, "remote-token-file", "", "the git server's token (ours, mode 0600), one that can push")
	fs.Var((*stringList)(&x.Checks), "remote-ci-check", "a CI check that must pass before a change goes anywhere (repeat for each)")
	fs.StringVar(&x.CIAPI, "remote-ci-api", "", "the CI API base, as for reef serve")
	fs.StringVar(&x.CIRepo, "remote-ci-repo", "", "owner/repo on the CI API, as for reef serve")
	fs.BoolVar(&x.NoCI, "remote-no-ci", false, "the git server has no CI: wait for none")
	if fs.Parse(args[1:]) != nil || fs.NArg() > 0 || o.state == "" || x.By == "" || x.SigningKey == "" || x.Remote == "" || x.TokenFile == "" ||
		x.NoCI == (len(x.Checks) > 0) {
		return usage()
	}
	if err := promote(ctx, o, stdin, stdout, stderr); err != nil {
		fmt.Fprintln(stderr, "reef builder promote:", printable(err.Error()))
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
	for _, p := range []*string{&o.builds.SigningKey, &o.builds.TokenFile} { // serve runs in another folder
		abs, err := filepath.Abs(*p)
		if err != nil {
			return err
		}
		*p = abs
	}
	logf := func(format string, a ...any) {
		fmt.Fprintln(stderr, printable(strings.TrimPrefix(fmt.Sprintf(format, a...), "reef serve: ")))
	}
	state, lock, err := openState(o.state)
	if errors.Is(err, serve.ErrStateInUse) {
		if state, err = filepath.Abs(o.state); err == nil {
			state, err = filepath.EvalSymlinks(state)
		}
		if err != nil {
			return err
		}
		dir := follow.OpenDir(state)
		return confirmed(dir, stdin, stdout, func(seen string) (follow.Answer, error) { return asks(ctx, dir, o, seen, stderr) })
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	dir := follow.OpenDir(state)
	return confirmed(dir, stdin, stdout, func(seen string) (follow.Answer, error) { return alone(ctx, dir, state, o, seen, logf) })
}

// confirmed looks, has a person read what is there and type the instance's name, and then does it. do is the one
// step: with seen "" it only looks.
func confirmed(dir *follow.Dir, stdin io.Reader, stdout io.Writer, do func(seen string) (follow.Answer, error)) error {
	name, err := dir.Name()
	if err != nil {
		return err
	}
	a, err := do("")
	if err != nil {
		return err
	}
	if !a.Done {
		return errors.New(a.Text)
	}
	if a.Look == nil { // there is nothing to confirm
		fmt.Fprintln(stdout, printable(a.Text)+".")
		return nil
	}
	var now goahead.Record
	if err := json.Unmarshal(a.Look.Record, &now); err != nil || len(now.Instances) == 0 {
		return errors.New("what reef serve answered can't be read: is it of the same version as this command?")
	}
	sayPromote(stdout, now, name, dir.Builders())
	sayMain(stdout, *a.Look)
	fmt.Fprintf(stdout, "\nTo make %s the builder, type its name: ", name)
	l, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && l == "" || strings.TrimSpace(l) != name {
		fmt.Fprintln(stdout)
		return errors.New("not confirmed: nothing was signed")
	}
	if a, err = do(a.Look.Hash); err != nil {
		return err
	}
	if !a.Done {
		return errors.New(a.Text)
	}
	fmt.Fprintln(stdout, printable(a.Text)+", with the versions above.")
	fmt.Fprint(stdout, `
Now, on this machine:
  - No runner is connected, so requests wait. Make new tokens: reef runner-token add. The old builder's don't work here.
  - The other instances still report to the old builder. Make each a token here (reef instance-token add), and give it this one's address.
  - The service of reef serve can stay as it is, with --follow: each start sees that this instance is the builder.
`)
	return nil
}

// sayMain is what a person reads of the version that the next change goes on from.
func sayMain(w io.Writer, l follow.Look) {
	fmt.Fprintf(w, "\nThe next change goes on from the version %s, the newest one above.\n", l.Main)
	switch l.Server {
	case l.Main:
	case "":
		fmt.Fprintln(w, "The git server has no main. The first change puts one there.")
	default:
		fmt.Fprintf(w, "THE GIT SERVER'S MAIN IS ANOTHER ONE: %s. No instance may run that. Nothing here changes it, and a change\ncan't go there while that main has anything that the version above hasn't.\n", l.Server)
	}
	fmt.Fprintln(w, "Which checks of a CI the old builder waited for can't be seen from here: what you gave counts from now on.")
}

// asks has the serve that runs do it.
func asks(ctx context.Context, dir *follow.Dir, o promoteOpts, seen string, stderr io.Writer) (follow.Answer, error) {
	o.builds.At = time.Now().UTC().Truncate(time.Second)
	id, err := dir.Ask(follow.Ask{Seen: seen, Builds: o.builds})
	if err != nil {
		return follow.Answer{}, err
	}
	giveUp, say := time.Now().Add(o.wait), time.Now().Add(o.wait+time.Minute)
	for {
		if a, err := dir.Answered(id); errors.Is(err, follow.ErrNotTaken) {
			// It may have been in the middle of it.
			return follow.Answer{}, errors.New("reef serve ended or was started again before it answered. Run the same command again: it says who the builder is")
		} else if err != nil {
			return follow.Answer{}, err
		} else if a != nil {
			return *a, nil
		}
		if time.Now().After(say) {
			fmt.Fprintln(stderr, "reef serve is still at it. If it has ended, stop this with Ctrl-C and run the same command again.")
			say = say.Add(time.Minute)
		}
		// Once serve has it, its answer is waited for: it is at most some minutes of a git server.
		if (ctx.Err() != nil || time.Now().After(giveUp)) && dir.TakeBack(id) {
			if ctx.Err() != nil {
				return follow.Answer{}, errors.New("stopped: nothing was signed")
			}
			return follow.Answer{}, errors.New("the reef serve that runs on this state folder didn't take it up, and nothing was signed. Is it one with --follow, of this version?")
		}
		if ctx.Err() != nil {
			return follow.Answer{}, errors.New("stopped while reef serve was at it. Run the same command again: it says who the builder is")
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// alone does it while no serve runs: the next start of serve --follow sees that this instance is the builder.
func alone(ctx context.Context, dir *follow.Dir, state string, o promoteOpts, seen string, logf func(string, ...any)) (follow.Answer, error) {
	var none follow.Answer
	o.builds.At = time.Now().UTC().Truncate(time.Second)
	f := &follow.Follower{Dir: dir, Logf: logf}
	if err := f.Open(); err != nil {
		return none, err
	}
	p := builderParts{name: f.Name(), state: state, naut: o.naut, origin: "http://127.0.0.1", host: net.IPv4(127, 0, 0, 1), dir: dir}
	scratch := filepath.Join(state, "remote")
	reader, err := remote.NewReader(o.builds.Remote, o.builds.TokenFile, dir.Repo(), scratch)
	if err != nil {
		return none, err
	}
	repo, err := gitws.OpenFollowing(ctx, dir.Repo(), filepath.Join(state, "git"), logf)
	if err != nil {
		return none, fmt.Errorf("this instance's own repo: %w", err)
	}
	f.Server, f.Repo = reader, repo
	b, err := p.open(ctx, o.builds)
	if err != nil {
		return none, err
	}
	defer b.close()
	if seen != "" {
		if err := dir.SaveBuilds(o.builds); err != nil {
			return none, fmt.Errorf("what it builds with can't be saved, and nothing was signed: %w", err)
		}
	}
	rem := b.o.Remote.(*remote.Remote)
	if seen == "" && !reader.LimitsHold(ctx) {
		logf(noLimits)
	}
	var look *follow.Look
	r, already, err := f.Promote(ctx, b.o.Keys.key, repo, rem, func(found follow.Found) (err error) {
		look, err = before(ctx, rem, seen, found)
		return err
	})
	switch {
	case errors.Is(err, errLooked):
		return follow.Answer{Done: true, Look: look}, nil
	case err != nil:
		return none, err
	case already:
		if err := dir.SaveBuilds(mended(dir, o.builds)); err != nil {
			return none, err
		}
		return follow.Answer{Done: true, Text: fmt.Sprintf("%s is the builder already, since term %d, and from its next start it builds with the files and the CI that you gave now. The newest go-ahead is its number %d", r.Builder, r.Term, r.Number)}, nil
	}
	return follow.Answer{Done: true, Text: isNow(r)}, nil
}

func isNow(r goahead.Record) string {
	return fmt.Sprintf("%s is the builder now: the git server has its go-ahead number %d (term %d)", r.Builder, r.Number, r.Term)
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
Once %[2]s is the builder, %[1]s signs nothing more, if its reef serve was started with the public key of %[2]s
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
