package main

import (
	"fmt"
	"os"

	"github.com/joyautomation/cuttle/internal/sandbox"
)

func init() {
	register("sandbox-setup", "print the one-time setup the sandbox needs on Ubuntu 24.04 (docs/Ubuntu-setup.md)", func(args []string) int {
		if len(args) > 0 {
			fmt.Fprintln(os.Stderr, "cuttle sandbox-setup: it takes no arguments. It prints a script; docs/Ubuntu-setup.md says how to read it and run it")
			return 2
		}
		if _, err := os.Stdout.WriteString(sandbox.UbuntuSetup); err != nil {
			fmt.Fprintln(os.Stderr, "cuttle sandbox-setup:", err)
			return 1
		}
		return 0
	})
}
