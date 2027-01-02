package main

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/joyautomation/reef/internal/pin"
)

// pinFlag is --follow-pin or --report-pin. One that is given counts also when it is empty, as from a variable that isn't
// set: it is refused, and never taken for none.
type pinFlag struct {
	name  string
	texts []string
	pin   pin.Pin // once check has passed
}

func addPinFlag(fs *flag.FlagSet, name, usage string) *pinFlag {
	f := &pinFlag{name: name}
	fs.Var(f, name, usage)
	return f
}

func (f *pinFlag) String() string { return "" }

// Set keeps s for check: the flag package would show a wrong one in its error, and it could be a token.
func (f *pinFlag) Set(s string) error { f.texts = append(f.texts, s); return nil }

func (f *pinFlag) given() bool { return len(f.texts) > 0 }

// check reads the pin. It is for the address url, which of is the flag of.
func (f *pinFlag) check(url, of string) (err error) {
	switch {
	case !f.given():
		return nil
	case len(f.texts) > 1:
		return fmt.Errorf("--%s is given twice: there is one key", f.name)
	case !strings.HasPrefix(strings.ToLower(url), "https://"):
		return fmt.Errorf("--%s is for an https:// %s only", f.name, of)
	}
	if f.pin, err = pin.Parse(f.texts[0]); err != nil {
		return errors.New("--" + f.name + " " + err.Error())
	}
	return nil
}
