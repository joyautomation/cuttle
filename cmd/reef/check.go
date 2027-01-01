package main

import (
	"fmt"
	"os"

	"github.com/joyautomation/reef/internal/runnerapi"
	"github.com/joyautomation/reef/internal/sandbox"
	"github.com/joyautomation/reef/internal/system"
)

// reef check: the system rules. The gate calls the same
// library (system.Check) on its export.
func init() { register("check", "check system.yaml and the rules across units", runCheck) }

// runCheck: exit 0 clean, 1 errors, 2 the check could not run. Warnings print
// but do not change the exit code.
func runCheck(args []string) int {
	if at, ok := os.LookupEnv(runnerapi.CheckEnv); ok || inSandbox() {
		return agentCheck(args, at)
	}
	dir := "."
	switch len(args) {
	case 0:
	case 1:
		dir = args[0]
	default:
		fmt.Fprintln(os.Stderr, "usage: reef check [dir]")
		return 2
	}
	fs, err := system.Check(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reef check:", err)
		return 2
	}
	for _, f := range fs {
		fmt.Println(f)
	}
	if system.Errors(fs) > 0 {
		return 1
	}
	fmt.Println("reef check: ok")
	return 0
}

// inSandbox is a variable so that a test can say so.
var inSandbox = sandbox.Inside

// agentCheck is reef check in an agent's sandbox. It judges the tree as the gate will, by
// the file at given (system.Given), or not at all: the agent must never take an "ok" from here
// for the gate's. So it never says one, and names what it didn't look at.
func agentCheck(args []string, given string) (code int) {
	nothing := func(format string, a ...any) int {
		fmt.Fprintf(os.Stderr, "reef check: NOTHING was checked: "+format+"\nReef runs its own checks on what you hand in: go by those.\n", a...)
		return 2
	}
	if len(args) > 0 {
		return nothing("run it as `reef check`, with nothing after it, from the root of the tree")
	}
	if given == "" {
		return nothing("this round didn't say what to check against")
	}
	g, err := system.ReadGiven(given)
	if g.Reef != "" && g.Reef != reefVersion() {
		return nothing("this is reef %s, and %s checks your work", reefVersion(), g.Reef)
	}
	if err != nil {
		return nothing("what to check against can't be read: %v", err)
	}
	defer func() { // the gate makes it an error too
		if x := recover(); x != nil {
			fmt.Printf("error reef/check-panic: reef check panicked: %v\n", x)
			code = 1
		}
	}()
	fs, err := system.CheckChange(".", g.Change("."))
	if err != nil {
		return nothing("%v", err)
	}
	for _, f := range fs {
		fmt.Println(f)
	}
	const rest = "naut check, naut test and Reef's other checks, such as those on removed tests, on the types of tags read from other units and on files outside units/, are not in this. Reef runs all of them on what you hand in, and those decide."
	if n := system.Errors(fs); n > 0 {
		fmt.Printf("reef check: %d of these are errors, which the checks refuse. %s\n", n, rest)
		return 1
	}
	fmt.Printf("reef check: no error by Reef's own rules (system.yaml, what is kept over a restart, the drawing of a mimic). %s\n", rest)
	return 0
}
