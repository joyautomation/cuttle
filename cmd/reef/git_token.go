package main

// reef git-token add|list|revoke: the tokens with which boxes read the git copy over reef box-serve. Run as the user that
// runs reef serve: box-serve's own user can only read the list.

import (
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/joyautomation/reef/internal/boxserve"
	"github.com/joyautomation/reef/internal/runnertoken"
)

func init() {
	register("git-token", "issue, list or revoke the tokens that boxes read the git copy of reef box-serve with (add, list, revoke)", func(args []string) int {
		return gitToken(args, os.Stdout, os.Stderr)
	})
}

func gitToken(args []string, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, "usage: reef git-token add --box-serve <its settings file> --name <instance> --out <file>")
		fmt.Fprintln(stderr, "       reef git-token list --box-serve <its settings file>")
		fmt.Fprintln(stderr, "       reef git-token revoke --box-serve <its settings file> --name <instance>")
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	fs := flag.NewFlagSet("git-token "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("box-serve", "", "the settings file of reef box-serve")
	name := fs.String("name", "", "the instance's name, as in system.yaml")
	out := fs.String("out", "", "add: the file to write the token to (created, mode 0600; never printed)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *file == "" || fs.NArg() != 0 {
		return usage()
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "reef git-token %s: %v\n", args[0], err)
		return 1
	}
	owner, err := boxOwner(stderr)
	if err != nil {
		return fail(err)
	}
	s, err := boxserve.ReadSettings(*file, owner)
	if err != nil {
		return fail(err)
	}
	switch args[0] {
	case "add":
		if *name == "" || *out == "" {
			return usage()
		}
		t, err := runnertoken.AddGitFile(s.GitTokens, *name, *out, time.Now())
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "instance %s: token written to %s\nIt is secret. Carry it to %s, mode 0600, and give it to reef serve there with\n--follow https://%s/git/%s --follow-pin '%s' --follow-token-file <file>\n", t.Name, *out, t.Name, s.Listen, t.Name, s.Pin)
	case "list":
		ts, err := runnertoken.ListGit(s.GitTokens)
		if err != nil {
			return fail(err)
		}
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "INSTANCE\tCREATED\tREVOKED")
		for _, t := range ts {
			rev := "-"
			if t.RevokedAt != nil {
				rev = t.RevokedAt.Format(time.RFC3339)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\n", t.Name, t.CreatedAt.Format(time.RFC3339), rev)
		}
		w.Flush()
	case "revoke":
		if *name == "" {
			return usage()
		}
		if err := runnertoken.RevokeGit(s.GitTokens, *name, time.Now()); err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "instance %s: git token revoked. Its token for reports is another one: reef instance-token revoke\n", *name)
	default:
		return usage()
	}
	return 0
}
