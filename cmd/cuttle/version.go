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
		fmt.Fprintln(os.Stderr, "usage: cuttle version")
		return 2
	}
	fmt.Println(cuttleVersion())
	return 0
}
