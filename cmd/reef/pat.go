package main

// reef pat add|list|revoke: the only writer of
// <state>/pats.json. serve reads it, and never writes it. With a personal
// access token a person's own agent acts as them on the MCP server
// (/_reef/mcp), and never decides. There is no page that makes one: a
// stolen session must not become a lasting token.

import (
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/joyautomation/reef/internal/olddata"
	"github.com/joyautomation/reef/internal/runnertoken"
)

func init() {
	register("pat", "issue, list or revoke personal access tokens (add, list, revoke)", func(args []string) int {
		return pat(args, os.Stdout, os.Stderr)
	})
}

func pat(args []string, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintf(stderr, "usage: reef pat add --state <dir> --name <name> --out <file> [--owner %s] [--days %d]\n", runnertoken.Owner, runnertoken.DefaultPATDays)
		fmt.Fprintln(stderr, "       reef pat list --state <dir>")
		fmt.Fprintln(stderr, "       reef pat revoke --state <dir> --name <name>")
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	fs := flag.NewFlagSet("pat "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	state := fs.String("state", "", "the reef serve state directory")
	name := fs.String("name", "", "the token's name, such as the machine it is for (lowercase letters, digits and -): shown beside everything the agent does")
	out := fs.String("out", "", "add: the file to write the token to (created, mode 0600; never printed)")
	owner := fs.String("owner", "", "add: the person the agent acts as (default "+runnertoken.Owner+")")
	days := fs.Int("days", runnertoken.DefaultPATDays, fmt.Sprintf("add: the days until it expires, 1 to %d", runnertoken.MaxPATDays))
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *state == "" || fs.NArg() != 0 {
		return usage()
	}
	if fi, err := os.Stat(*state); err != nil || !fi.IsDir() {
		fmt.Fprintf(stderr, "reef pat: --state %s is not a directory\n", *state)
		return 2
	}
	if err := olddata.Take(*state, olddata.Serve); err != nil {
		fmt.Fprintln(stderr, "reef pat:", err)
		return 1
	}
	now := time.Now()
	switch args[0] {
	case "add":
		if *name == "" || *out == "" {
			return usage()
		}
		t, err := runnertoken.AddPAT(*state, *name, *owner, *days, *out, now)
		if err != nil {
			fmt.Fprintln(stderr, "reef pat add:", err)
			return 1
		}
		fmt.Fprintf(stdout, "%s: token written to %s\nan agent that holds it acts as %s, until %s\n", t.Name, *out, t.Owner, t.ExpiresAt.Format(time.RFC3339))
	case "list":
		ts, err := runnertoken.ListPATs(*state)
		if err != nil {
			fmt.Fprintln(stderr, "reef pat list:", err)
			return 1
		}
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tOWNER\tCREATED\tEXPIRES\tSTATE")
		for _, t := range ts {
			st := "live"
			switch {
			case t.Revoked():
				st = "revoked " + t.RevokedAt.Format(time.RFC3339)
			case t.Expired(now):
				st = "expired"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", t.Name, t.Owner, t.CreatedAt.Format(time.RFC3339), t.ExpiresAt.Format(time.RFC3339), st)
		}
		w.Flush()
	case "revoke":
		if *name == "" {
			return usage()
		}
		if err := runnertoken.RevokePAT(*state, *name, now); err != nil {
			fmt.Fprintln(stderr, "reef pat revoke:", err)
			return 1
		}
		fmt.Fprintf(stdout, "%s: token revoked\n", *name)
	default:
		return usage()
	}
	return 0
}
