package main

// reef service-token add|list|revoke: the only writer
// of <state>/services.json. serve reads it, and never writes it. A
// service token may file requests and read its own; it never decides.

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
	register("service-token", "issue, list or revoke service tokens (add, list, revoke)", func(args []string) int {
		return serviceToken(args, os.Stdout, os.Stderr)
	})
}

func serviceToken(args []string, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, "usage: reef service-token add --state <dir> --name <name> --out <file>")
		fmt.Fprintln(stderr, "       reef service-token list --state <dir>")
		fmt.Fprintln(stderr, "       reef service-token revoke --state <dir> --name <name>")
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	fs := flag.NewFlagSet("service-token "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	state := fs.String("state", "", "the reef serve state directory")
	name := fs.String("name", "", "the service's name (lowercase letters, digits and -)")
	out := fs.String("out", "", "add: the file to write the token to (created, mode 0600; never printed)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *state == "" || fs.NArg() != 0 {
		return usage()
	}
	if fi, err := os.Stat(*state); err != nil || !fi.IsDir() {
		fmt.Fprintf(stderr, "reef service-token: --state %s is not a directory\n", *state)
		return 2
	}
	if err := olddata.Take(*state, olddata.Serve); err != nil {
		fmt.Fprintln(stderr, "reef service-token:", err)
		return 1
	}
	now := time.Now()
	switch args[0] {
	case "add":
		if *name == "" || *out == "" {
			return usage()
		}
		t, err := runnertoken.AddService(*state, *name, *out, now)
		if err != nil {
			fmt.Fprintln(stderr, "reef service-token add:", err)
			return 1
		}
		fmt.Fprintf(stdout, "service %s: token written to %s\n", t.Name, *out)
		// Requests are a service's by its name: a
		// name used before brings the old token's requests with it.
		if ts, err := runnertoken.ListServices(*state); err == nil {
			n := 0
			for _, x := range ts {
				if x.Name == t.Name {
					n++
				}
			}
			if n > 1 {
				fmt.Fprintf(stdout, "service %s: this name had a token before; the new token inherits the requests filed as service:%s\n", t.Name, t.Name)
			}
		}
	case "list":
		ts, err := runnertoken.ListServices(*state)
		if err != nil {
			fmt.Fprintln(stderr, "reef service-token list:", err)
			return 1
		}
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tCREATED\tREVOKED")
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
		if err := runnertoken.RevokeService(*state, *name, now); err != nil {
			fmt.Fprintln(stderr, "reef service-token revoke:", err)
			return 1
		}
		fmt.Fprintf(stdout, "service %s: token revoked\n", *name)
	default:
		return usage()
	}
	return 0
}
