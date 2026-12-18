package main

import (
	"fmt"
	"os"

	"github.com/joyautomation/cuttle/internal/system"
)

// cuttle check: the system rules. The gate calls the same
// library (system.Check) on its export.
func init() { register("check", "check system.yaml and the rules across units", runCheck) }

// runCheck: exit 0 clean, 1 errors, 2 the check could not run. Warnings print
// but do not change the exit code.
func runCheck(args []string) int {
	dir := "."
	switch len(args) {
	case 0:
	case 1:
		dir = args[0]
	default:
		fmt.Fprintln(os.Stderr, "usage: cuttle check [dir]")
		return 2
	}
	fs, err := system.Check(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cuttle check:", err)
		return 2
	}
	for _, f := range fs {
		fmt.Println(f)
	}
	if system.Errors(fs) > 0 {
		return 1
	}
	fmt.Println("cuttle check: ok")
	return 0
}
