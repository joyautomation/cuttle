package main

// reef instance-token add|list|revoke: the only writer of <state>/instances.json, on the
// builder. serve reads it, and never writes it. With an instance token an instance tells the
// builder what it runs. With one made with --requests it also files requests and lists its own.
// The right is never changed on a token: another token takes its place.

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/runnertoken"
)

func init() {
	register("instance-token", "issue, list or revoke the tokens that instances report to this builder with (add, list, revoke)", func(args []string) int {
		return instanceToken(args, os.Stdout, os.Stderr)
	})
}

func instanceToken(args []string, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, "usage: reef instance-token add --state <the builder's dir> --name <instance> --out <file> [--requests]")
		fmt.Fprintln(stderr, "       reef instance-token list --state <the builder's dir>")
		fmt.Fprintln(stderr, "       reef instance-token revoke --state <the builder's dir> --name <instance>")
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	fs := flag.NewFlagSet("instance-token "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	state := fs.String("state", "", "the builder's reef serve state directory")
	name := fs.String("name", "", "the instance's name, as in system.yaml")
	out := fs.String("out", "", "add: the file to write the token to (created, mode 0600; never printed)")
	requests := fs.Bool("requests", false, "add: people at that instance's pages may file requests with it too")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *state == "" || fs.NArg() != 0 {
		return usage()
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "reef instance-token %s: %v\n", args[0], err)
		return 1
	}
	if fi, err := os.Stat(*state); err != nil || !fi.IsDir() {
		fmt.Fprintf(stderr, "reef instance-token: --state %s is not a directory\n", *state)
		return 2
	}
	if err := tokenState(args[0], *state); err != nil {
		fmt.Fprintln(stderr, "reef instance-token:", err)
		return 1
	}
	// An instance that follows has no use for one: it is made where it is checked.
	if _, err := os.Lstat(*state + "/follow"); err == nil {
		if who, me, err := saidToBuild(context.Background(), *state); err != nil {
			fmt.Fprintf(stderr, "reef instance-token: %s is the state of an instance that joined another one, and whether it builds now isn't known: %v. Else run this on the builder\n", *state, err)
			return 2
		} else if who != me {
			fmt.Fprintf(stderr, "reef instance-token: %s is the state of an instance that follows: run this on the builder\n", *state)
			return 2
		}
	}
	switch args[0] {
	case "add":
		if *name == "" || *out == "" {
			return usage()
		}
		t, err := runnertoken.AddInstance(*state, *name, *requests, *out, time.Now())
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "instance %s: token written to %s\nIt is secret. Carry it to %s, mode 0600, and give it to reef serve --follow there with --report and --report-token-file.\n", t.Name, *out, t.Name)
		if t.Requests {
			fmt.Fprintf(stdout, "It may file requests here, up to %d a day, and list those. It approves nothing.\n", builder.MaxInstancePerDay)
		}
	case "list":
		ts, err := runnertoken.ListInstances(*state)
		if err != nil {
			return fail(err)
		}
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "INSTANCE\tREQUESTS\tCREATED\tREVOKED")
		for _, t := range ts {
			rev := "-"
			if t.RevokedAt != nil {
				rev = t.RevokedAt.Format(time.RFC3339)
			}
			may := "no"
			if t.Requests {
				may = "yes"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", t.Name, may, t.CreatedAt.Format(time.RFC3339), rev)
		}
		w.Flush()
	case "revoke":
		if *name == "" {
			return usage()
		}
		if err := runnertoken.RevokeInstance(*state, *name, time.Now()); err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "instance %s: token revoked\n", *name)
	default:
		return usage()
	}
	return 0
}

// saidToBuild is the instance that builds by what the instance with this state folder, me, has saved. It joined: it may
// have been made the builder since. serve may run meanwhile, the repo is only read.
func saidToBuild(ctx context.Context, state string) (who, me string, err error) {
	d := follow.OpenDir(state)
	if me, err = d.Name(); err != nil {
		return "", "", err
	}
	who, err = leaderOf(ctx, d.Repo())
	return who, me, err
}

// leaderOf is remote.Leader for a repo that serve may have open.
func leaderOf(ctx context.Context, repo string) (string, error) {
	r, err := savedIn(ctx, repo)
	return r.Builder, err
}

// savedIn is the newest go-ahead saved in repo, zero for none.
func savedIn(ctx context.Context, repo string) (none goahead.Record, err error) {
	err = readIn(ctx, repo, func(r *gitws.Repo) (err error) {
		none, err = remote.Saved(ctx, r)
		return err
	})
	return none, err
}

// ownIn is the last go-ahead that repo's own builder signed, zero for none: its go ref, beside that of a builder which
// replaced it. It isn't checked against a key.
func ownIn(ctx context.Context, repo string) (x goahead.Record, err error) {
	err = readIn(ctx, repo, func(r *gitws.Repo) error {
		refs, err := r.GoRefs(ctx)
		if err != nil || refs["go"] == "" {
			return err
		}
		data, _, err := r.ReadGoAhead(ctx, refs["go"])
		if err == nil {
			err = json.Unmarshal(data, &x)
		}
		if err != nil {
			return fmt.Errorf("the last go-ahead that %s's builder signed can't be read: %w", repo, err)
		}
		return nil
	})
	return x, err
}

// signedByOthers reports whether the newest go-ahead saved in repo isn't signed with any of these keys.
func signedByOthers(ctx context.Context, repo string, with []goahead.PublicKey) (others bool, err error) {
	keys, err := goahead.NewKeys(with...)
	if err != nil {
		return true, err
	}
	err = readIn(ctx, repo, func(r *gitws.Repo) error {
		refs, err := r.GoRefs(ctx)
		if err != nil {
			return err
		}
		rec, sig, err := r.ReadGoAhead(ctx, cmp.Or(refs["replaced-by"], refs["go"]))
		if err == nil {
			_, oerr := keys.Open(rec, sig)
			others = oerr != nil
		}
		return err
	})
	return others, err
}

func readIn(ctx context.Context, repo string, do func(r *gitws.Repo) error) error {
	scratch, err := os.MkdirTemp("", "reef-who-builds-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	r, err := gitws.OpenToRead(ctx, repo, scratch)
	if err != nil {
		return err
	}
	return do(r)
}
