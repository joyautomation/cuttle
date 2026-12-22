package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/joyautomation/cuttle/internal/gatebrowser"
)

func init() {
	register("gate-browser", "install the browser that the gate opens a unit's screens in", runGateBrowser)
}

func runGateBrowser(args []string) int {
	fs := flag.NewFlagSet("gate-browser install", flag.ContinueOnError)
	from := fs.String("from", "", "a zip on this machine, for one without internet; its checksum must match all the same")
	if len(args) == 0 || args[0] != "install" {
		fmt.Fprintln(os.Stderr, "usage: cuttle gate-browser install [--from <zip>]")
		return 2
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "cuttle gate-browser:", err)
		return 1
	}
	if fs.NArg() > 0 {
		fail(fmt.Errorf("unexpected arguments: %v", fs.Args()))
		return 2
	}
	pin, err := gatebrowser.Pinned()
	if err != nil {
		return fail(err)
	}
	root, err := gatebrowser.DefaultRoot()
	if err != nil {
		return fail(err)
	}
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) { // nohup
		sigs = append(sigs, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), sigs...)
	defer stop()
	in := gatebrowser.Installer{Pin: pin, Platform: gatebrowser.Platform(), Root: root,
		Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, "cuttle gate-browser: "+f+"\n", a...) }}
	dir, err := in.Install(ctx, *from)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(os.Stderr, "cuttle gate-browser: Chrome %s is in %s\n", pin.Version, dir)
	return 0
}
