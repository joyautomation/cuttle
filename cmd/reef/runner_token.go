package main

// reef runner-token add|label|list|revoke: the only writer of
// <state>/runners.json. serve reads it, and never writes it.
//
// It writes serve's own state dir (runners.json is 0600, the serve user's),
// so only the box's admin can run it: that is what keeps issuing a token,
// for any owner, admin-only, and labelling one too.

import (
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/joyautomation/reef/internal/olddata"
	"github.com/joyautomation/reef/internal/runnerapi"
	"github.com/joyautomation/reef/internal/runnertoken"
)

func init() {
	register("runner-token", "issue, label, list or revoke runner tokens (add, label, list, revoke)", func(args []string) int {
		return runnerToken(args, os.Stdout, os.Stderr)
	})
}

func runnerToken(args []string, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, "usage: reef runner-token add --state <dir> --name <name> --out <file> [--auth api-key|subscription] [--scope personal|pool] [--owner <user>] [--label <label>]...")
		fmt.Fprintln(stderr, "       reef runner-token label --state <dir> --name <name> --set <label>,<label>   (replaces them all; --set \"\" clears)")
		fmt.Fprintln(stderr, "       reef runner-token list --state <dir>")
		fmt.Fprintln(stderr, "       reef runner-token revoke --state <dir> --name <name>")
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	fs := flag.NewFlagSet("runner-token "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	state := fs.String("state", "", "the reef serve state directory")
	name := fs.String("name", "", "the runner's name (lowercase letters, digits and -)")
	out := fs.String("out", "", "add: the file to write the token to (created, mode 0600; never printed)")
	auth := fs.String("auth", string(runnerapi.AuthAPIKey), "add: the runner's login mode, api-key or subscription")
	scope := fs.String("scope", "", "add: personal (its owner's requests) or pool (anyone's; api-key only); default pool for api-key, personal for subscription")
	owner := fs.String("owner", "", "add: the user the runner works for; an existing user (default "+runnertoken.Owner+")")
	var labels []string
	fs.Func("label", "add: a label the runner has, matched against the system repo's runner-labels.yaml; repeat for more", func(s string) error {
		labels = append(labels, s)
		return nil
	})
	set := fs.String("set", "", "label: the runner's labels from now on, with commas between; \"\" for none")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	// --label on another command would be dropped without a word, and a
	// label command that forgot --set would clear them all.
	if given["label"] && args[0] != "add" || given["set"] != (args[0] == "label") {
		return usage()
	}
	if *state == "" || fs.NArg() != 0 {
		return usage()
	}
	if fi, err := os.Stat(*state); err != nil || !fi.IsDir() {
		fmt.Fprintf(stderr, "reef runner-token: --state %s is not a directory\n", *state)
		return 2
	}
	if err := tokenState(args[0], *state); err != nil {
		fmt.Fprintln(stderr, "reef runner-token:", err)
		return 1
	}
	now := time.Now()
	switch args[0] {
	case "add":
		if *name == "" || *out == "" {
			return usage()
		}
		t, err := runnertoken.Add(*state, runnertoken.Spec{Name: *name, Auth: runnerapi.Auth(*auth),
			Scope: runnerapi.Scope(*scope), Owner: *owner, Labels: labels}, *out, now)
		if err != nil {
			fmt.Fprintln(stderr, "reef runner-token add:", err)
			return 1
		}
		fmt.Fprintf(stdout, "runner %s (%s, %s, %s's): token written to %s\n", t.Name, t.Auth, t.Scope, t.Owner, *out)
	case "label":
		if *name == "" {
			return usage()
		}
		var ls []string
		if *set != "" {
			for _, l := range strings.Split(*set, ",") {
				ls = append(ls, strings.TrimSpace(l))
			}
			slices.Sort(ls)
			ls = slices.Compact(ls) // as they are kept
		}
		if err := runnertoken.SetLabels(*state, *name, ls); err != nil {
			fmt.Fprintln(stderr, "reef runner-token label:", err)
			return 1
		}
		if len(ls) == 0 {
			fmt.Fprintf(stdout, "runner %s: no labels, from its next take. Revoke the token to stop a round it holds now\n", *name)
		} else {
			fmt.Fprintf(stdout, "runner %s: labels %s, from its next take. Revoke the token to stop a round it holds now. A reef from before labels refuses every runner while one is set: clear them (--set \"\") before rolling serve back\n", *name, strings.Join(ls, ", "))
		}
	case "list":
		ts, err := runnertoken.List(*state)
		if err != nil {
			fmt.Fprintln(stderr, "reef runner-token list:", err)
			return 1
		}
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tAUTH\tSCOPE\tOWNER\tCREATED\tREVOKED\tLABELS")
		for _, t := range ts {
			rev := "-"
			if t.RevokedAt != nil {
				rev = t.RevokedAt.Format(time.RFC3339)
			}
			ls := "-"
			if len(t.Labels) > 0 {
				ls = strings.Join(t.Labels, ",")
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", t.Name, t.Auth, runnerapi.ScopeOf(t.Scope, t.Auth), t.Owner, t.CreatedAt.Format(time.RFC3339), rev, ls)
		}
		w.Flush()
	case "revoke":
		if *name == "" {
			return usage()
		}
		if err := runnertoken.Revoke(*state, *name, now); err != nil {
			fmt.Fprintln(stderr, "reef runner-token revoke:", err)
			return 1
		}
		fmt.Fprintf(stdout, "runner %s: token revoked (its lease ends within 5 s)\n", *name)
	default:
		return usage()
	}
	return 0
}

// tokenState looks at the state folder that a token command was given. A list marks nothing: it may be run by somebody
// who can only read there.
func tokenState(verb, state string) error {
	if verb == "list" {
		return olddata.Look(state)
	}
	return olddata.Take(state)
}
