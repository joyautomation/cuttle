package main

import (
	"fmt"
	"os"

	"github.com/joyautomation/cuttle/internal/guestsetup"
)

func init() {
	register("guest-setup", "print the setup of a virtual machine for `cuttle runner`, on a Mac or on Hyper-V (docs/Remote-runner.md)", func(args []string) int {
		if len(args) > 0 {
			fmt.Fprintln(os.Stderr, "cuttle guest-setup: it takes no arguments. It prints a script; the script's first lines say how to run it")
			return 2
		}
		exe, err := os.Executable()
		var s string
		if err == nil {
			s, err = guestsetup.Script(exe)
		}
		if err == nil {
			_, err = os.Stdout.WriteString(s)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "cuttle guest-setup:", err)
			return 1
		}
		return 0
	})
}
