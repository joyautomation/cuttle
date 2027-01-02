package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/joyautomation/reef/internal/designtree"
	"github.com/joyautomation/reef/internal/gap"
	"github.com/joyautomation/reef/internal/plainfs"
)

func init() {
	register("gap", "report what in a site design is not in place yet (docs/GAP-REPORT.md)", func(args []string) int {
		return runGap(args, os.Stdout, os.Stderr, time.Now)
	})
}

// runGap is gap with its dependencies passed in, so tests can drive it. The clock is read only
// when --at is absent.
func runGap(args []string, stdout, stderr io.Writer, now func() time.Time) int {
	fs := flag.NewFlagSet("gap", flag.ContinueOnError)
	fs.SetOutput(stderr)
	captures := fs.String("captures", "", "captures folder")
	results := fs.String("results", "", "results folder")
	atFlag := fs.String("at", "", "time to judge at, RFC 3339 (default: now)")
	asJSON := fs.Bool("json", false, "JSON output (reef.gap/v1)")
	// Allow flags after the design dir, as in the documented usage.
	var pos []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if len(pos) != 1 || *captures == "" || *results == "" {
		fmt.Fprintln(stderr, "usage: reef gap <design-dir> --captures <dir> --results <dir> [--at <time>] [--json]")
		return 2
	}
	at := now()
	if *atFlag != "" {
		t, err := time.Parse(time.RFC3339, *atFlag)
		if err != nil {
			fmt.Fprintf(stderr, "reef: --at: %v\n", err)
			return 2
		}
		at = t
	}
	// Each of the three may come from someone else, so none is read but through plainfs.
	var in [3]*plainfs.FS
	for i, d := range []string{pos[0], *captures, *results} {
		f, err := plainfs.Open(d)
		if err != nil {
			fmt.Fprintf(stderr, "reef: %s is not a directory\n", gap.Printable(d))
			return 2
		}
		defer f.Close()
		in[i] = f
	}
	rep, err := gap.Run(in[0], in[1], in[2], at, gap.MaxAges{}, gap.WithUnitTrees(designtree.ForDir(pos[0], in[0])))
	if err != nil {
		fmt.Fprintf(stderr, "reef: %v\n", err)
		return 2
	}
	if *asJSON {
		b, err := rep.JSON()
		if err != nil {
			fmt.Fprintf(stderr, "reef: %v\n", err)
			return 2
		}
		stdout.Write(b)
	} else {
		io.WriteString(stdout, rep.Text())
	}
	return rep.ExitCode()
}
