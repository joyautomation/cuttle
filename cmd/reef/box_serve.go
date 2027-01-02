package main

// reef box-serve: the one address on the builder's machine that other boxes reach (package boxserve). And serve's side of it.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/joyautomation/reef/internal/boxserve"
	"github.com/joyautomation/reef/internal/boxserve/vouch"
)

func init() {
	register("box-serve", "hand the builder's git copy out to other boxes, to read only, and pass their reports on (key, pin)", func(args []string) int {
		return boxServe(args, os.Stdout, os.Stderr)
	})
}

// boxOwner is who has to own box-serve's settings and key: root. REEF_TEST_BOX_SERVE_OWNER, for tests only, names another
// user by number, who may then also write what box-serve only reads.
func boxOwner(stderr io.Writer) (int, error) {
	env := os.Getenv("REEF_TEST_BOX_SERVE_OWNER")
	if env == "" {
		return boxserve.Root, nil
	}
	n, err := strconv.Atoi(env)
	if err != nil || n <= 0 {
		return 0, errors.New("REEF_TEST_BOX_SERVE_OWNER must be a user's number, not root's")
	}
	fmt.Fprintf(stderr, "reef: WARNING TEST ONLY: user %d counts as the owner of box-serve's settings, from REEF_TEST_BOX_SERVE_OWNER\n", n)
	return n, nil
}

func boxServe(args []string, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, "usage: reef box-serve --settings <file>")
		fmt.Fprintln(stderr, "       reef box-serve key --out <file>   (makes the TLS key and prints its pin; the key is never printed)")
		fmt.Fprintln(stderr, "       reef box-serve pin --key <file>   (prints the pin of a key)")
		return 2
	}
	fail := func(code int, err error) int {
		fmt.Fprintln(stderr, "reef box-serve:", err)
		return code
	}
	word := ""
	if len(args) > 0 && (args[0] == "key" || args[0] == "pin") {
		word, args = args[0], args[1:]
	}
	name, what := "settings", "the settings file, which root owns and nobody else can change"
	switch word {
	case "key":
		name, what = "out", "the key's new file (mode 0600)"
	case "pin":
		name, what = "key", "the key's file"
	}
	fs := flag.NewFlagSet("box-serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String(name, "", what)
	if fs.Parse(args) != nil || *file == "" || fs.NArg() > 0 {
		return usage()
	}
	if word == "key" {
		p, err := boxserve.NewKey(*file)
		if err != nil {
			return fail(1, err)
		}
		fmt.Fprintln(stdout, p)
		return 0
	}
	owner, err := boxOwner(stderr)
	if err != nil {
		return fail(2, err)
	}
	if word == "pin" {
		_, p, err := boxserve.ReadKey(*file, owner)
		if err != nil {
			return fail(1, err)
		}
		fmt.Fprintln(stdout, p)
		return 0
	}

	s, err := boxserve.ReadSettings(*file, owner)
	if err != nil {
		return fail(2, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	b, err := boxserve.New(ctx, s, boxserve.Options{Owner: owner, Logf: func(format string, a ...any) { fmt.Fprintf(stderr, "reef box-serve: "+format+"\n", a...) }})
	if err != nil {
		return fail(2, err)
	}
	ln, err := net.Listen("tcp", s.Listen)
	if err != nil {
		return fail(1, err)
	}
	fmt.Fprintf(stderr, "reef box-serve: listening on https://%s, with the key %s\n", ln.Addr(), s.Pin)
	if err := b.Serve(ctx, ln); err != nil {
		return fail(1, err)
	}
	return 0
}

// besideBoxServe is the secret that serve shares with the box-serve whose settings are in file, unset for no file.
func besideBoxServe(file, runnerAddr string, signs bool) (none vouch.Secret, err error) {
	if file == "" {
		return none, nil
	}
	if !signs {
		return none, errors.New("--box-serve needs --signing-key: no instance reports to a builder that signs nothing")
	}
	owner, err := boxOwner(os.Stderr)
	if err != nil {
		return none, err
	}
	s, err := boxserve.ReadSettings(file, owner)
	if err != nil {
		return none, fmt.Errorf("--box-serve: %w", err)
	}
	if s.RunnerAddr != runnerAddr {
		return none, fmt.Errorf("--box-serve: the settings pass reports on to %s: give that as --runner-addr", s.RunnerAddr)
	}
	x, err := vouch.Read(s.Secret)
	if err != nil {
		return none, fmt.Errorf("--box-serve: %w", err)
	}
	return x, nil
}
