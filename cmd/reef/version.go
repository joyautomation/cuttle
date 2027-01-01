package main

import (
	"fmt"
	"os"
)

func init() {
	register("version", "print this binary's version", runVersion)
}

// runVersion prints the version that the runner reports.
func runVersion(args []string) int {
	if len(args) != 0 {
		fmt.Fprintln(os.Stderr, "usage: reef version")
		return 2
	}
	fmt.Println(reefVersion())
	return 0
}
