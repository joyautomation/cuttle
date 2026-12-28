package main

// cuttle builder-key new|show: the key that a builder signs its go-aheads with.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/joyautomation/cuttle/internal/goahead"
)

func init() {
	register("builder-key", "make a builder's signing key, or check a copy of one (new, show)", func(args []string) int {
		return builderKey(args, os.Stdout, os.Stderr)
	})
}

func builderKey(args []string, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, "usage: cuttle builder-key new --name <instance> --out <file> [--system-from <the other builder's .pub file>]")
		fmt.Fprintln(stderr, "       cuttle builder-key show <file>   (a private or a .pub file; the private key is never printed)")
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "cuttle builder-key:", err)
		return 1
	}
	if len(args) == 0 {
		return usage()
	}
	switch args[0] {
	case "new":
		fs := flag.NewFlagSet("builder-key new", flag.ContinueOnError)
		fs.SetOutput(stderr)
		name := fs.String("name", "", "the instance that signs with it, as in system.yaml")
		out := fs.String("out", "", "the private key's new file (mode 0600); the public key goes to <file>.pub")
		from := fs.String("system-from", "", "the .pub file of the system's other builder: the second key must be for the same system")
		if fs.Parse(args[1:]) != nil || *name == "" || *out == "" || fs.NArg() > 0 {
			return usage()
		}
		system := ""
		if *from != "" {
			o, err := goahead.ReadPublic(*from)
			if err != nil {
				return fail(err)
			}
			if o.Builder == *name {
				return fail(fmt.Errorf("%s is the key of %s too: each builder has its own", *from, *name))
			}
			system = o.System
		}
		k, err := goahead.NewKey(*name, system)
		if err != nil {
			return fail(err)
		}
		if err := k.Write(*out); err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "private key: %s (keep it on %s, and one copy offline)\npublic key:  %s.pub (for every other instance)\n", *out, *name, *out)
		printKey(stdout, k.Public())
		return 0
	case "show":
		if len(args) != 2 {
			return usage()
		}
		k, err := goahead.ReadPublic(args[1])
		if err != nil {
			p, tooOpen, perr := goahead.CheckPrivate(args[1])
			if perr != nil {
				return fail(errors.Join(err, perr))
			}
			k = p
			fmt.Fprintln(stdout, "a private key, whole")
			if tooOpen != nil {
				fmt.Fprintln(stdout, "cuttle serve doesn't take it from here:", tooOpen)
			}
		} else {
			fmt.Fprintln(stdout, "a public key")
		}
		printKey(stdout, k)
		return 0
	}
	return usage()
}

func printKey(w io.Writer, k goahead.PublicKey) {
	fmt.Fprintf(w, "builder: %s\nsystem:  %s\nkey id:  %s\n", k.Builder, k.System, k.ID())
}
