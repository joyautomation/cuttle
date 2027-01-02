package main

// reef instance add|join|confirm|let-go: how an instance comes to follow the builder, and to follow it again.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/olddata"
	"github.com/joyautomation/reef/internal/runnertoken"
	"github.com/joyautomation/reef/internal/system"
)

func init() {
	register("instance", "let another instance follow this builder (add on the builder; join, confirm, let-go on the instance)", func(args []string) int {
		return instanceCmd(args, os.Stdin, os.Stdout, os.Stderr)
	})
}

func instanceCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, "usage: reef instance add <name> --repo <system repo> --signing-key <file> [--builder-key <other builder's .pub file>] --out <file>   (on the builder)")
		fmt.Fprintln(stderr, "       reef instance join <file> --state <dir> [--new-keys] [--old-file] [--was-builder <system repo>]   (on the instance, with reef serve stopped)")
		fmt.Fprintln(stderr, "       reef instance confirm --state <dir> [--yes]   (on the instance, after its state was put back from a copy)")
		fmt.Fprintln(stderr, "       reef instance let-go --state <dir> --by <your name> [--yes]   (on the instance: ends a person's \"Go back\", when nobody can reach its page)")
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	verb, args := args[0], args[1:]
	what := ""
	if verb == "add" || verb == "join" {
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return usage()
		}
		what, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("instance "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var run func() error
	switch verb {
	case "add":
		repo := fs.String("repo", "", "the builder's system repo")
		key := fs.String("signing-key", "", "the builder's key, the private file or its .pub")
		out := fs.String("out", "", "the new file to carry to the instance")
		others := &stringList{}
		fs.Var(others, "builder-key", "the .pub file of another instance that may become the builder, also of this one (repeat for each)")
		run = func() error {
			if *repo == "" || *key == "" || *out == "" {
				return errUsage
			}
			return instanceAdd(what, *repo, append([]string{*key}, *others...), *out, stdout)
		}
	case "join":
		state := fs.String("state", "", "this instance's state folder")
		newKeys := fs.Bool("new-keys", false, "the builder has other keys than before, and I have checked their ids")
		oldFile := fs.Bool("old-file", false, "use a file that is more than a day old")
		was := fs.String("was-builder", "", "--state is the folder of the builder that this instance was until another one took over: its --repo")
		run = func() error {
			if *state == "" {
				return errUsage
			}
			return instanceJoin(what, *state, *was, follow.JoinOpts{NewKeys: *newKeys, OldFile: *oldFile, WasBuilder: *was != "", Now: time.Now()}, stdin, stdout)
		}
	case "confirm":
		state := fs.String("state", "", "this instance's state folder")
		yes := fs.Bool("yes", false, "don't ask: no other copy of this instance runs")
		run = func() error {
			if *state == "" {
				return errUsage
			}
			return instanceConfirm(*state, *yes, stdin, stdout)
		}
	case "let-go":
		state := fs.String("state", "", "this instance's state folder")
		by := fs.String("by", "", "who you are: it is saved with the time")
		yes := fs.Bool("yes", false, "don't ask")
		run = func() error {
			if *state == "" || *by == "" {
				return errUsage
			}
			return instanceLetGo(*state, *by, *yes, stdin, stdout)
		}
	default:
		return usage()
	}
	if fs.Parse(args) != nil || fs.NArg() > 0 {
		return usage()
	}
	switch err := run(); {
	case errors.Is(err, errUsage):
		return usage()
	case err != nil:
		fmt.Fprintf(stderr, "reef instance %s: %v\n", verb, err)
		return 1
	}
	return 0
}

var errUsage = errors.New("usage")

// instanceAdd writes the file for name. serve may run meanwhile: of the repo's folder only the list of who got a file is
// written.
func instanceAdd(name, repo string, keyFiles []string, out string, stdout io.Writer) error {
	ctx := context.Background()
	var keys []goahead.PublicKey
	for i, p := range keyFiles {
		k, err := goahead.ReadPublic(p)
		if err != nil && i == 0 {
			var perr error
			if k, _, perr = goahead.CheckPrivate(p); perr != nil {
				return errors.Join(err, perr)
			}
		} else if err != nil {
			return err
		}
		if i == 0 && k.Builder == name { // one of the others may be its own: it can become the builder later
			return fmt.Errorf("%s is the builder: %s is its key. Only another instance can follow it", name, p)
		}
		keys = append(keys, k)
	}
	ks, err := goahead.NewKeys(keys...)
	if err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "reef-instance-add-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	r, err := gitws.OpenToRead(ctx, repo, scratch)
	if err != nil {
		return err
	}
	refs, err := r.GoRefs(ctx)
	if err != nil {
		return err
	}
	if refs["go"] == "" {
		return errors.New("this builder has no go-ahead on the git server yet: run reef serve with --remote and --signing-key, and merge a change")
	}
	record, sig, err := r.ReadGoAhead(ctx, refs["go"])
	if err != nil {
		return err
	}
	rec, err := ks.Open(record, sig)
	if err != nil {
		return err
	}
	if rec.Builder == name {
		return fmt.Errorf("%s is the builder: it signed the newest go-ahead on the git server, number %d. Only another instance can follow it", name, rec.Number)
	}
	in, ok := rec.For(name)
	if !ok {
		return fmt.Errorf("the newest go-ahead on the git server, number %d, doesn't name %s: first get %s into system.yaml, with a request", rec.Number, name, name)
	}
	// Whoever has the builder's role in system.yaml: after a promote that can be the old one, which follows now.
	if data, err := r.File(ctx, in.Commit, "system.yaml", 1<<20); err != nil {
		return err
	} else if _, err := system.Parse(data); err != nil {
		return err
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	done := false
	defer func() {
		f.Close()
		if !done {
			os.Remove(out)
		}
	}()
	first, err := follow.OpenGiven(repo).Give(name) // before there is a file that can be used
	if err != nil {
		return fmt.Errorf("no file was made: the list of the instances that got a join file, %s, can't be written (%w). Run reef instance add as the user that runs the builder's reef serve", filepath.Join(repo, "joined.json"), err)
	}
	j := follow.Join{First: first, System: rec.System, Instance: name, Builders: keys, Made: time.Now(),
		Last: follow.Last{Term: rec.Term, Number: rec.Number, Hash: goahead.Hash(record), Key: rec.Key}}
	b, err := j.Encode()
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	done = true
	fmt.Fprintf(stdout, "%s is for %s, and for one machine only: two that join with it would both run its units.\n", out, name)
	fmt.Fprintln(stdout, "Nothing in it is secret, but whoever can change it chooses whom the instance obeys. Carry it yourself,\nthen run on that machine: reef instance join", filepath.Base(out), "--state <dir>")
	printJoin(stdout, j)
	if !first {
		fmt.Fprintf(stdout, "\nAnother machine may have joined as %s before, as far as is known here. So the join asks for a word that it is off, unless it is run on the state folder that %s already has.\n", name, name)
	}
	fmt.Fprintf(stdout, "\nTo see on the builder's page what %s runs, make a token for it too:\n  reef instance-token add --state <the builder's state folder> --name %s --out %s.token\n", name, name, name)
	return nil
}

func printJoin(w io.Writer, j follow.Join) {
	fmt.Fprintf(w, "instance: %s\nsystem:   %s\nmade:     %s\nnumber:   %d\n", j.Instance, j.System, j.Made.UTC().Format(time.RFC3339), j.Last.Number)
	for _, k := range j.Builders {
		fmt.Fprintf(w, "key id:   %s (%s)\n", k.ID(), k.Builder)
	}
}

// instanceJoin: was is the system repo of the builder that this instance was, "" for one that never was.
func instanceJoin(file, state, was string, o follow.JoinOpts, stdin io.Reader, stdout io.Writer) error {
	j, err := follow.ReadJoin(file)
	if err != nil {
		return err
	}
	printJoin(stdout, j)
	// Not on a builder's folder, nor any other that holds something. That of a builder which was replaced is taken when a
	// person says so: the saved values of its controllers are in it.
	if err := olddata.Look(state); err != nil {
		return err
	}
	if was != "" {
		last, err := savedIn(context.Background(), was)
		_, named := last.For(j.Instance)
		switch {
		case err != nil:
			return err
		case last.Builder != "" && (last.System != j.System || !named): // a wrong path
			return fmt.Errorf("%s isn't the system repo of the builder that %s was: the newest go-ahead saved there is of another system, or doesn't name %s", was, j.Instance, j.Instance)
		case last.Builder == "" || last.Builder == j.Instance:
			return fmt.Errorf("%s is still the builder, by what is saved in %s. If another one took over, start reef serve here once as before, with --builder-key <the new builder's .pub file>: it sees that on the git server", j.Instance, was)
		}
		// A copy of another builder's repo says all of the above too.
		if own, err := ownIn(context.Background(), was); err != nil {
			return err
		} else if own.Builder != j.Instance || own.System != j.System {
			return fmt.Errorf("%s isn't the system repo of the builder that %s was: the last go-ahead that its own builder signed there isn't one of %s", was, j.Instance, j.Instance)
		}
		if _, err := os.Stat(filepath.Join(state, "serve.lock")); err != nil {
			return fmt.Errorf("--state %s isn't the state folder of a reef serve: %w", state, err)
		}
		// A copy of its folders on another machine says all of that too. So the word is asked for when the marker shows one,
		// or when another system's keys would have to vouch for what is saved.
		if o.WasDoubt.Copy = follow.OpenRepoMark(was, state).Copied(); o.WasDoubt.Copy == "" {
			if o.WasDoubt.Taken, err = signedByOthers(context.Background(), was, j.Builders); err != nil {
				return err
			}
		}
	} else if ents, err := os.ReadDir(state); err == nil {
		joined, other := false, false
		for _, e := range ents {
			joined = joined || e.Name() == "follow"
			other = other || e.Name() != olddata.Marker && e.Name() != "serve.lock" // those two are of a join that was cut off
		}
		if other && !joined {
			return fmt.Errorf("%s holds something else: give a new folder. If %s was the builder here until another one took over, add --was-builder <its --repo>", state, j.Instance)
		}
	}
	// Before the folder is made: a serve could start on it.
	if o.Answered, err = follow.OpenDir(state).Doubts(j, o); err != nil {
		return err
	}
	if err := sayOff(j.Instance, o.Answered, stdin, stdout); err != nil {
		return err
	}
	dir, lock, err := openState(state)
	if err != nil {
		return err
	}
	defer lock.Close()
	d := follow.OpenDir(dir)
	if _, err := os.Stat(filepath.Join(d.Repo(), "HEAD")); errors.Is(err, os.ErrNotExist) {
		if err := os.RemoveAll(d.Repo()); err != nil { // of a join that was cut off
			return err
		}
		if err := gitws.Init(context.Background(), d.Repo()); err != nil {
			return err
		}
	}
	done, err := d.Join(j, o)
	if err != nil {
		return err
	}
	if was != "" {
		// Only now: a join that was refused or cut off leaves the sign of a copy. If this instance is made the builder again, its
		// repo is another one, and the old record would call that a copy.
		if err := follow.OpenRepoMark(was, dir).Drop(); err != nil {
			return fmt.Errorf("%s has joined, and the marker of its time as the builder can't be removed: %w. Run the same command again", j.Instance, err)
		}
	}
	if was != "" {
		moved, err := runnertoken.SetAside(dir)
		if len(moved) > 0 {
			fmt.Fprintf(stdout, "\nThe tokens that runners, services and agents had here don't count any more, and their files were moved aside: %s. If %s is made the builder again, make new ones.\n", strings.Join(moved, ", "), j.Instance)
		}
		if err != nil {
			return fmt.Errorf("%s has joined, and the tokens of its time as the builder can't be moved aside: %w. Run the same command again", j.Instance, err)
		}
	}
	fmt.Fprintf(stdout, "\n%s has joined. It obeys no go-ahead older than number %d", j.Instance, done.Number)
	if done.Kept {
		fmt.Fprint(stdout, ", which was saved here and is newer than the file")
	}
	fmt.Fprintf(stdout, ".\nOne file is for one machine: no other one may join as %s, since both would run its units.", j.Instance)
	fmt.Fprintln(stdout, "\nCheck that the key ids above are the ones that reef instance add printed on the builder.")
	if done.Again {
		fmt.Fprintln(stdout, "Its sign-in token stays as it was.")
		return nil
	}
	tok, err := runnertoken.New()
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "\nThe sign-in token of this instance alone. It is shown once and saved nowhere: put it in reef serve's environment.\nREEF_TOKEN=%s\n", tok)
	return nil
}

// sayOff has a person type name under what d says of another machine that may run as it.
func sayOff(name string, d follow.Doubt, stdin io.Reader, stdout io.Writer) error {
	switch {
	case d.Copy != "":
		fmt.Fprintf(stdout, "\nThis state folder is from a copy: %s. If another copy of %[2]s runs, two controllers will drive the same outputs.\n"+
			"No other copy of %[2]s runs. Type %[2]s: ", d.Copy, name)
	case d.Taken:
		fmt.Fprintf(stdout, "\nAnother machine, or another folder on this one, may have run as %[1]s. If it still runs, two controllers will drive the same outputs.\n"+
			"The machine that was %[1]s is switched off, or its reef serve and its units are stopped for good. Type %[1]s: ", name)
	default:
		return nil
	}
	l, err := bufio.NewReader(stdin).ReadString('\n')
	fmt.Fprintln(stdout)
	if err != nil && l == "" || strings.TrimSpace(l) != name {
		return errors.New("not confirmed: nothing was changed")
	}
	return nil
}

func instanceConfirm(state string, yes bool, stdin io.Reader, stdout io.Writer) error {
	if err := olddata.Look(state); err != nil {
		return err
	}
	d := follow.OpenDir(state)
	c, err := d.Copy()
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "instance: %s\nsaved:    go-ahead number %d", c.Instance, c.Number)
	if c.Commit != "" {
		fmt.Fprintf(stdout, " of %s, version %s", c.At, c.Commit)
	}
	fmt.Fprintln(stdout)
	if c.Why == "" {
		fmt.Fprintln(stdout, "Nothing here shows that this state folder is from a copy.")
	} else {
		fmt.Fprintln(stdout, "This state folder is from a copy:", c.Why+".")
	}
	fmt.Fprintln(stdout, "If another copy of this instance runs, two controllers will drive the same outputs.\nIf the git server doesn't answer, the units start on the version above, which can be older than what ran last.")
	if !yes {
		fmt.Fprintf(stdout, "No other copy of %s runs, and its units may start: type its name: ", c.Instance)
		l, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && l == "" || strings.TrimSpace(l) != c.Instance {
			return errors.New("not confirmed: nothing was changed")
		}
	}
	if err := d.Confirm(); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Confirmed. reef serve takes it up by itself, or when it starts.")
	return nil
}

// instanceLetGo does what "Let go" on the instance's page does. serve may run meanwhile, and takes it up by itself.
func instanceLetGo(state, by string, yes bool, stdin io.Reader, stdout io.Writer) error {
	if err := olddata.Look(state); err != nil {
		return err
	}
	d := follow.OpenDir(state)
	h, err := d.Holds()
	if err != nil {
		return err
	}
	if h.Unread != "" {
		fmt.Fprintf(stdout, "instance: %s\nWhether a person holds its units on an older version can't be read: %s.\n", h.Instance, h.Unread)
	} else {
		fmt.Fprintf(stdout, "instance: %s\nheld by:  %s, since %s\nleft:     version %s\n", h.Instance, h.By, h.At.Format(time.RFC3339), h.Left)
		for _, u := range slices.Sorted(maps.Keys(h.Units)) {
			fmt.Fprintf(stdout, "unit:     %s stays on %s\n", u, h.Units[u])
		}
	}
	fmt.Fprintln(stdout, "Let go, and every unit here is brought to the newest approved version. Those that change for it restart.")
	if !yes {
		fmt.Fprintf(stdout, "To let go, type the name of the instance, %s: ", h.Instance)
		l, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && l == "" || strings.TrimSpace(l) != h.Instance {
			return errors.New("not let go: nothing was changed")
		}
	}
	if err := d.AskLetGo(h, by, time.Now()); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Asked. reef serve takes it up by itself at its next look at the git server, or when it starts, and its log says so.")
	return nil
}
